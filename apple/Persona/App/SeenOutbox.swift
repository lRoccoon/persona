import Foundation

/// The finished agents marked seen here that the hub has not taken yet (#1588). A `seen` over a socket that still says
/// connected but is gone (the hub restarted, the phone just came back) was lost without a word, and the next list from
/// the hub put every one of them back to Unread: Mark All as Read looked like it failed. A mark waits for a list to
/// prove recording (a later `seen_at`), then settles briefly so independently paged lists with the row from before the
/// look cannot flash Unread again. It is not resent after recording, and a new turn, work or a question ends it at once.
///
/// Only the hub's own times are compared with each other (its `seen_at`, the machine's `updated_at`): the phone's
/// clock only says when to try again and when to give up.
nonisolated struct SeenOutbox {
    /// How long a mark sent over the socket gets before it goes again over HTTP, which answers.
    static let confirmWithin: TimeInterval = 5
    /// Given up after this: the hub was out of reach all along.
    static let keepFor: TimeInterval = 10 * 60
    /// Once one list proves recording, older rows from independently paged lists stay held for this long (#12770).
    static let settleFor: TimeInterval = 15
    /// The machine touched the finished agent's transcript without a new turn (the hub's own slack is 2 s).
    static let sameTurn: TimeInterval = 2

    enum Route: Equatable { case socket, http }

    struct Mark: Equatable {
        let id: UInt64
        /// The hub's `seen_at` and the agent's `updated_at` when it was marked.
        var seenBefore: Date?
        var updatedBefore: Date?
        /// On the phone's clock.
        var markedAt: Date
        var sentAt: Date
        var route: Route = .socket
        /// The hub answered the HTTP request: nothing more to send, only the list to wait for.
        var answered = false
        /// Whether this session was `.unread` (not merely `just_finished`) when marked, so paged Unread counts know
        /// what the hub counted before local seen marks (#13524).
        var wasUnread = false
        /// The first list row that proved recording. Nothing is resent after this; only older rows are held.
        var recordedAt: Date?
        /// The user's Mark as read, not a chat being looked at: only these count while Manual mark as read is on (#7356).
        var manual = false
    }

    private static let policy = OutboxQueueEngine.ReceiptPolicy(
        confirmWithin: confirmWithin,
        keepFor: keepFor,
        settleFor: settleFor
    )

    private(set) var marks: [SessionKey: Mark] = [:]
    private var tokens = OutboxQueueEngine.TokenCounter()

    /// `session` as the app had it when the user looked at it. Unread and Just finished both wait for the hub.
    /// `manual`: the user's Mark as read, the only kind the hub records while Manual mark as read is on (#7356).
    mutating func mark(_ key: SessionKey, _ session: Session, at now: Date, manual: Bool = false) {
        guard session.needsSeen() else { return }
        marks[key] = Mark(id: tokens.next(), seenBefore: session.seenAt, updatedBefore: session.updatedAt, markedAt: now, sentAt: now,
                          wasUnread: session.state == .unread, manual: manual)
    }

    /// Whether the waiting mark for `key` is the user's Mark as read.
    func isManual(_ key: SessionKey) -> Bool { marks[key]?.manual ?? false }

    /// Manual mark as read turned on for `group` (#7356): the marks made by looking that the hub has not recorded go, since
    /// the hub ignores them now. A look the hub already recorded stays to settle as any recorded mark does: its read is
    /// real, and rows keep the hub's state, so nothing that was read turns Unread again. Returns the keys let go.
    mutating func dropLooks(group: String) -> [SessionKey] {
        let looked = marks.filter { $0.key.group == group && !$0.value.manual && $0.value.recordedAt == nil }.map(\.key)
        for key in looked { marks[key] = nil }
        return looked
    }

    @discardableResult mutating func sent(_ key: SessionKey, _ route: Route, at now: Date) -> UInt64? {
        guard var mark = marks[key] else { return nil }
        mark.sentAt = now
        mark.route = route
        mark.answered = false
        marks[key] = mark
        return mark.id
    }

    mutating func answered(_ key: SessionKey, markID: UInt64?) {
        guard let markID, marks[key]?.id == markID else { return }
        marks[key]?.answered = true
    }

    /// A forgotten pairing cannot leave receipts for the next owner of that local group.
    mutating func forget(groups: Set<String>? = nil) {
        guard let groups else { marks.removeAll(); return }
        marks = marks.filter { !groups.contains($0.key.group) }
    }

    /// Sent over the socket and not taken within `confirmWithin`: for HTTP now.
    func due(at now: Date) -> [SessionKey] {
        Array(marks.filter { _, m in
            Self.policy.isDue(route: m.route, retryRoute: .socket, sentAt: m.sentAt, answered: m.answered,
                              recordedAt: m.recordedAt, createdAt: m.markedAt, at: now)
        }.keys)
    }

    /// When the next one sent over the socket is due, if any.
    func nextDue(at now: Date) -> Date? {
        marks.values.compactMap {
            Self.policy.nextDueDate(route: $0.route, retryRoute: .socket, sentAt: $0.sentAt, answered: $0.answered,
                                    recordedAt: $0.recordedAt, createdAt: $0.markedAt, at: now)
        }.min()
    }

    /// Not answered yet in this group: sent again once its socket is back (an HTTP request that failed waits for that).
    func unanswered(group: String, at now: Date) -> [SessionKey] {
        Array(marks.filter { key, m in
            key.group == group && Self.policy.isUnanswered(answered: m.answered, recordedAt: m.recordedAt,
                                                           createdAt: m.markedAt, at: now)
        }.keys)
    }

    /// Lists from the hub landing: new activity ends a mark; the first proof of recording starts its settling window;
    /// rows keep the hub's state. Lists of other machines leave their marks alone. `dropMissing` is
    /// false for partial/paged landings (e.g. `roots=1` or child fetches) so marks on folded side sessions are not
    /// wiped by a root page (#13524).
    mutating func land(_ lists: [MachineRef: [Session]], at now: Date, dropMissing: Bool = true) -> [MachineRef: [Session]] {
        guard !marks.isEmpty else { return lists }
        var pending: [MachineRef: [String: (key: SessionKey, mark: Mark)]] = [:]
        for (key, mark) in marks {
            if expired(mark, now) { marks[key] = nil }
            else if lists[key.machineRef] != nil { pending[key.machineRef, default: [:]][key.sessionID] = (key, mark) }
        }

        for (machine, var remaining) in pending {
            guard let list = lists[machine] else { continue }
            for i in list.indices {
                if remaining.isEmpty { break }
                guard let (key, mark) = remaining.removeValue(forKey: list[i].sessionID) else { continue }
                let s = list[i]
                let recorded = (s.seenAt ?? .distantPast) > (mark.seenBefore ?? .distantPast)
                let newTurn = (s.updatedAt ?? .distantPast) > (mark.updatedBefore ?? .distantPast).addingTimeInterval(Self.sameTurn)
                if newTurn || s.agentView.phase == .working || s.agentView.phase == .needsYou {
                    marks[key] = nil
                } else if recorded {
                    if marks[key]?.recordedAt == nil { marks[key]?.recordedAt = now }
                }
                // A mark the hub has not recorded yet leaves the row as the hub sent it: no optimistic state
                // (docs/plans/plan-typed-core.md 2.4); the mark is sent again until it is recorded.
            }
            if dropMissing {
                for entry in remaining.values { marks[entry.key] = nil } // gone from this machine's list
            }
        }
        return lists
    }

    /// Apply and settle pending marks onto a partial list of rows (e.g. a parent's fetched child/side sessions) without
    /// dropping marks for unrelated sessions on the same machine (#13524).
    mutating func landRows(_ rows: [Session], at now: Date) -> [Session] {
        guard !marks.isEmpty, !rows.isEmpty else { return rows }
        let landed = land(Dictionary(grouping: rows, by: \.machineRef), at: now, dropMissing: false)
        let byKey = Dictionary(landed.values.flatMap { $0 }.map { ($0.key, $0) }, uniquingKeysWith: { a, _ in a })
        return rows.map { byKey[$0.key] ?? $0 }
    }

    private func expired(_ m: Mark, _ now: Date) -> Bool {
        Self.policy.isExpired(createdAt: m.markedAt, recordedAt: m.recordedAt, at: now)
    }
}
