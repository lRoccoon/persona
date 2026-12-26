#if os(iOS)
import Foundation
import Observation
import PersonaWire

struct ReactionScope: Hashable {
    let key: SessionKey
    let manager: String?
    let authority: ServerConfig
    let readOnly: Bool
}

/// A single main-actor writer owns the confirmed snapshot and the latest tap on each message.
/// Requests run outside the actor. Never hold a reference to a mutable row across suspension.
@Observable
final class MessageReactionStore {
    typealias Wire = MessageReactions
    struct Pair: Equatable {
        var owner: Wire.Row?
        var assistant: Wire.Row?
    }
    struct Display {
        let owner, assistant: String?
        let writable, pending: Bool
    }
    private struct Intent {
        let token = UUID()
        let key: String?
        let fingerprint: String
        let history: String
    }

    let scope: ReactionScope
    private let read: (String?) async throws -> Wire.Page
    private let write: (Wire.Change, Bool) async throws -> Wire.Receipt
    private let current: () -> Bool
    private var rows: [String: Pair] = [:]
    private var pending: [String: Intent] = [:]
    private(set) var history = ""
    private var writable = false
    private var seen: Int64 = -1
    private(set) var complete: Int64 = -1
    @ObservationIgnored private var loading = false
    @ObservationIgnored private var waiters: [CheckedContinuation<Bool, Never>] = []
    private var generation = 0
    var failed = false

    init(scope: ReactionScope, current: @escaping () -> Bool,
         read: @escaping (String?) async throws -> Wire.Page,
         write: @escaping (Wire.Change, Bool) async throws -> Wire.Receipt) {
        self.scope = scope
        self.current = current
        self.read = read
        self.write = write
    }

    convenience init(scope: ReactionScope, hub: HubLink, path: String) {
        let api = hub.api.manager(scope.manager).pinReactionAuthority()
        self.init(scope: scope, current: { [weak hub] in
            hub?.config.reactionAuthority == scope.authority && hub?.hello.readOnly == scope.readOnly &&
                hub?.features.contains(Wire.feature) == true
        }, read: { cursor in
            try await api.messageReactions(path, cursor: cursor)
        }, write: { change, remove in
            try await api.updateMessageReaction(path, change: change, remove: remove)
        })
    }

    /// A transcript may learn its history after the first reaction page has been requested.
    func matches(_ transcript: String?) -> Bool {
        history.isEmpty || transcript == nil || transcript == history
    }

    func display(_ id: String, _ fingerprint: String) -> Display {
        let pair = rows[id]
        let intent = pending[id]
        func matches(_ row: Wire.Row?) -> Bool { row == nil || (row?.source_fingerprint ?? "") == fingerprint }
        let eligible = current() && !history.isEmpty
        let optimistic = intent?.fingerprint == fingerprint && intent?.history == history
        let owner = optimistic ? intent?.key : (matches(pair?.owner) ? pair?.owner?.key : nil)
        return Display(owner: eligible ? owner : nil,
                       assistant: eligible && matches(pair?.assistant) ? pair?.assistant?.key : nil,
                       writable: eligible && !scope.readOnly && writable && matches(pair?.owner) &&
                           matches(pair?.assistant) && (intent == nil || optimistic),
                       pending: optimistic)
    }

    func invalidate(history: String? = nil, revision: Int64? = nil) {
        if let revision, revision <= complete, history == self.history { return }
        Task { await refresh() }
    }

    /// Each batch covers only callers already waiting when its first page was requested.
    /// A conflict during pagination needs another pass, even if the first pass succeeds.
    @discardableResult
    func refresh() async -> Bool {
        guard current() else { return false }
        return await withCheckedContinuation { continuation in
            waiters.append(continuation)
            guard !loading else { return }
            loading = true
            Task {
                while !waiters.isEmpty {
                    let batch = waiters
                    waiters.removeAll()
                    let applied = current() ? await snapshot() : false
                    for waiter in batch { waiter.resume(returning: applied) }
                }
                loading = false
            }
        }
    }

    private func deny(_ error: Error) -> Bool {
        guard let status = (error as? APIError)?.status, [401, 403, 404, 410].contains(status) else { return false }
        generation += 1
        writable = false
        history = ""
        rows.removeAll()
        pending.removeAll()
        seen = -1
        complete = -1
        return true
    }

    private func snapshot() async -> Bool {
        let epoch = generation
        attempts: for _ in 0..<3 {
            do {
                let first = try await read(nil)
                var page = first
                var batch = [String: Pair]()
                var cursors = Set<String>()
                var allowed = first.can_write
                while true {
                    guard current(), epoch == generation else { return false }
                    guard first.history == page.history, first.revision == page.revision else { continue attempts }
                    allowed = allowed && page.can_write
                    for row in page.items ?? [] {
                        switch row.actor {
                        case "owner": batch[row.item_id, default: Pair()].owner = row
                        case "assistant": batch[row.item_id, default: Pair()].assistant = row
                        default: continue
                        }
                    }
                    guard let cursor = page.next_cursor, !cursor.isEmpty else { break }
                    guard cursors.insert(cursor).inserted else { return false }
                    page = try await read(cursor)
                }
                guard first.history != history || first.revision >= seen else { continue }
                if history != first.history {
                    generation += 1
                    pending.removeAll()
                }
                history = first.history
                writable = allowed
                rows = batch
                seen = first.revision
                complete = first.revision
                return true
            } catch let error as APIError where error.status == 409 {
                continue
            } catch {
                if current(), epoch == generation { _ = deny(error) }
                return false
            }
        }
        return false
    }

    func choose(id: String, fingerprint: String, key: String) {
        let view = display(id, fingerprint)
        guard view.writable, Wire.verified(item: id, fingerprint: fingerprint) else { return }
        pending[id] = Intent(key: view.owner == key ? nil : key, fingerprint: fingerprint, history: history)
        if !view.pending {
            let version = generation
            Task { if version == generation { await flush(id) } }
        }
    }

    private func send(_ change: Wire.Change, remove: Bool) async throws -> Wire.Receipt {
        do { return try await write(change, remove) }
        catch {
            if let status = (error as? APIError)?.status, (400..<500).contains(status) { throw error }
            guard current(), writable, history == change.history, !Task.isCancelled else { throw CancellationError() }
            return try await write(change, remove)
        }
    }

    /// The writer owns all taps for this row until it exits. A history reset can already
    /// have started another writer, whose pending tap must survive this completion.
    private func activeWriter(_ id: String, version: Int) -> Bool {
        guard version == generation else { return false }
        guard current() else {
            pending[id] = nil
            return false
        }
        return true
    }

    private func flush(_ id: String) async {
        while let intent = pending[id] {
            let old = rows[id]?.owner
            guard intent.history == history, display(id, intent.fingerprint).writable,
                  old?.key != intent.key, let key = intent.key ?? old?.key else {
                pending[id] = nil
                return
            }
            let change = Wire.Change(history: history, item: id, key: key, fingerprint: intent.fingerprint,
                                     expected: old?.revision ?? 0)
            let version = generation
            do {
                let receipt = try await send(change, remove: intent.key == nil)
                guard activeWriter(id, version: version) else { return }
                guard receipt.history == history, receipt.item?.key == intent.key,
                      receipt.item.map({ $0.actor == "owner" && $0.item_id == id &&
                          ($0.source_fingerprint ?? "") == intent.fingerprint }) ?? true else {
                    throw CocoaError(.coderInvalidValue)
                }
                if receipt.revision > seen {
                    rows[id, default: Pair()].owner = receipt.item
                    seen = receipt.revision
                    if receipt.changed && !receipt.replayed && receipt.base_revision == complete && seen - 1 == complete {
                        complete = seen
                    }
                    if complete < seen { invalidate() }
                } else {
                    // Another row may have advanced the session revision. Only a full snapshot
                    // can distinguish that gap from an intervening edit to this owner slot.
                    await refresh()
                    guard activeWriter(id, version: version) else { return }
                    if complete >= receipt.revision {
                        if rows[id]?.owner != receipt.item {
                            pending[id] = nil
                            return
                        }
                    } else {
                        // Offline recovery: use the acknowledged item revision for the next CAS.
                        rows[id, default: Pair()].owner = receipt.item
                    }
                }
                if pending[id]?.token == intent.token {
                    pending[id] = nil
                    return
                }
            } catch {
                guard activeWriter(id, version: version) else { return }
                if deny(error) { return }
                let applied = await refresh()
                guard activeWriter(id, version: version) else { return }
                if pending[id]?.token == intent.token {
                    pending[id] = nil
                    if (!applied || rows[id]?.owner == old) && writable { failed = true }
                    return
                }
            }
        }
    }
}
#endif
