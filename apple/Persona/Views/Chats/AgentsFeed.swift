import SwiftUI
import PersonaWire

/// Keeps the row the reader is on where it is on screen when the Agents list's structure lands at rest (#339): a space
/// moving up above it, a card put in at the top. The list keeps its offset, so without this everything below the
/// change slid by its height, and the reader's row went off and another space took its place.
/// - At the very top nothing is kept: what came in shows there.
/// - Not while a finger or a glide moves the list: the change waits for it then (`AgentsFeed.hold`), except what is
///   critical, which may move the list (docs/apple/ios-state.md「Timely」).
@MainActor final class ReaderAnchor {
    /// The list's window band as shown (below the bars), and whether it is at its very top; nil without a list.
    var shown: () -> (band: ClosedRange<CGFloat>, atTop: Bool)? = { nil }
    /// Scrolls the list by that many points (down for more); the list keeps it within its content.
    var scroll: (CGFloat) -> Void = { _ in }
    /// A finger or a glide is moving the list.
    var moving: () -> Bool = { false }
    /// Scrolls the list to a row with that point of it at the same point of the list (0 top, 1 bottom).
    var reveal: (String, CGFloat) -> Void = { _, _ in }
    /// Each drawn row's top in the window, as last laid out.
    private var tops: [String: CGFloat] = [:]
    private var kept: (id: String, top: CGFloat, at: CGFloat, until: Date)?
    /// The row being read since the list last rested from a scroll: kept again for the next change while it shows,
    /// so a row that drifted a little does not hand the place over to its neighbour.
    private var reading: String?

    func row(_ id: String, top: CGFloat) {
        tops[id] = top
        // Every report while it is kept: the list lays out the rows around it again a moment after the change (their
        // real heights), not only once.
        guard let k = kept, k.id == id else { return }
        guard Date.now < k.until else { kept = nil; return }
        guard abs(top - k.top) >= 0.5, !moving() else { return }
        scroll(top - k.top)
    }

    /// A row off screen. The one being kept, taken off by the change (its space went far down): brought back near
    /// where it was, then put exactly where it was once it reports where it is (`row`).
    func gone(_ id: String) {
        tops[id] = nil
        guard let k = kept, k.id == id, Date.now < k.until, !moving() else { return }
        DispatchQueue.main.async { [self] in
            guard let k = kept, k.id == id, tops[id] == nil, !moving() else { return }
            reveal(id, k.at)
        }
    }

    /// What the list shows is about to change: the row being read is the one to keep where it is.
    func willChange() {
        kept = nil
        guard !moving(), let (band, atTop) = shown(), !atTop else { return }
        let mid = (band.lowerBound + band.upperBound) / 2
        // The row being read if it shows, else the row the middle line falls in: the lowest one starting above it
        // (else the first below it).
        let inBand = tops.filter { band.contains($0.value) }
        guard let (id, top) = reading.flatMap({ r in inBand[r].map { (r, $0) } })
            ?? inBand.filter({ $0.value <= mid }).max(by: { $0.value < $1.value }) ?? inBand.min(by: { $0.value < $1.value })
        else { return }
        reading = id
        let at = (top - band.lowerBound) / (band.upperBound - band.lowerBound)
        kept = (id, top, at, .now + 1) // laid out on the next frames; a later move is not this change's
    }

    /// A fold's header was tapped: it stays where it is while its section opens or folds under it. Opening Seen at the
    /// bottom of By Status (59 rows) made the list measure the rows above anew, and the header went ~3000 pt off the top
    /// (#2062).
    func keep(_ id: String) {
        kept = nil
        guard let top = tops[id], let (band, _) = shown(), band.contains(top) else { return }
        reading = id
        kept = (id, top, (top - band.lowerBound) / (band.upperBound - band.lowerBound), .now + 1)
    }

    /// A finger or a glide took over: what moves now is theirs, and what is read afterwards is wherever it stops.
    func cancel() {
        kept = nil
        reading = nil
    }
}



/// What the Agents list shows of the hub (docs/apple/ios-state.md): the agents, the questions and the machines, passed on
/// from the model as they change, except while the list is held (`Hold`: scrolled, or out of sight); then what came
/// meanwhile lands at once when it lets go.
///
/// Its own object: the list reads only this, so holding is a flag nobody observes. A busy hub pushes the agents every
/// two seconds, and any update of a `List` mid-glide (the same rows or not) has it measure its rows anew: the content
/// jumped by their difference from its estimate. Holding by the list's own state drew it again at every scroll's start.
///
/// How long anything waits is `Hold`'s (docs/apple/ios-state.md「Timely」); what may not wait is this feed's: what needs the
/// user, or says something is wrong, is never held: a question or approval coming or going, an agent starting or
/// stopping to need the user, one going offline, a machine going offline or failing. It lands at once, even mid-glide,
/// alone (`landCritical`): the list may still move under the finger (a card put in at the top, a space moving up),
/// which is the price of showing it now.
@MainActor @Observable final class AgentsFeed {
    #if DEBUG
    /// The controlled UI driver must cancel/hold the same reader as a real gesture; never retained by the probe.
    @ObservationIgnored static weak var pagingProbe: AgentsFeed?
    #endif
    /// The agents as the list's structure last changed (`shape`): the body reads this, each row its own `Row`.
    private(set) var sessions: [Session] = []
    private(set) var interactions: [Interaction] = []
    private(set) var machines: [Machine] = []
    /// Structural inputs only: row text/ticks do not advance this key (`AgentListProjectionCache.Key`). Critical,
    /// appended-page and partition landings derive at once (`immediateRevision`); other revisions, including what a
    /// released hold lands, are prepared off the main actor.
    private(set) var revision: UInt64 = 0
    @ObservationIgnored private(set) var immediateRevision: UInt64 = 0
    /// A capped scrolling landing may publish only within the activity that authorized it.
    @ObservationIgnored private var landedRevision: UInt64 = 0
    @ObservationIgnored private var landedActivity: UInt64?
    @ObservationIgnored private var partitions: [AgentListProjectionCache.Partition] = []
    @ObservationIgnored let projection = AgentListProjectionCache()
    /// Following a model: until then the list reads the model itself.
    private(set) var following = false
    /// The row being read, kept in place when what the list shows changes.
    @ObservationIgnored let reader = ReaderAnchor()
    /// Scrolled or out of sight: the list says which (`Hold.set`), the hold says when what waits lands.
    @ObservationIgnored let hold = Hold("Agents list")
    @ObservationIgnored private weak var model: AppModel?
    @ObservationIgnored private var watching = false
    /// What the rows show: the latest that landed (`sessions` may be older in what only rows show).
    @ObservationIgnored private var shown: [Session] = []
    @ObservationIgnored private var shaped = Shape()
    @ObservationIgnored private var rows: [String: Row] = [:]
    /// The list filters by the agents' last lines while it is searched: they are structure then.
    @ObservationIgnored var searching = false {
        didSet { if searching != oldValue { restructure(force: true) } }
    }
    /// Only the flat timeline follows activity time while an agent is working.
    @ObservationIgnored var recent = false {
        didSet { if recent != oldValue { restructure(force: true) } }
    }
    init() {
        hold.land = { [weak self] in self?.land() }
    }

    func follow(_ model: AppModel) {
        guard self.model == nil else { return }
        self.model = model
        #if DEBUG
        Self.pagingProbe = self
        #endif
        model.sessionLists.bind(model)
        pull()
        immediateRevision = revision
        following = true
    }

    func hasPartitions(_ partitions: [AgentListProjectionCache.Partition]) -> Bool { self.partitions == partitions }

    /// One agent as its row shows it. The row reads this: a change only rows show (the last line, the time, a new
    /// step) draws that row again, not the list.
    @Observable final class Row {
        /// The agent as the row shows it: its `rev` and `updatedAt` are as of its last other change.
        fileprivate(set) var session: Session
        /// When it last moved, for the row's time alone: a working agent's moves on every step.
        let time: AgentTime
        init(_ session: Session) {
            self.session = session
            time = AgentTime(session.updatedAt)
        }
    }

    func row(_ s: Session) -> Row {
        if let r = rows[s.id] { return r }
        let r = Row(s)
        rows[s.id] = r
        return r
    }

    /// Copies what changed.
    private func pull() {
        hold.landed()
        guard let model, let (s, i, m) = current() else { return }
        let nextPartitions = AgentListProjectionCache.partitions(model)
        let switched = nextPartitions != partitions
        let immediate = switched || Self.critical(s, i, m) != Self.critical(shown, interactions, machines) ||
            (model.sessionLists.paged && Self.appendsPage(s, after: shown))
        if switched {
            // A removed/replaced credential partition never retains old rows behind a hidden/scrolling hold.
            partitions = nextPartitions
            projection.invalidate()
            shown = []
            if !sessions.isEmpty { reader.willChange(); sessions = [] }
            shaped = Shape()
            rows = [:]
            revision &+= 1
        }
        show(s)
        if i != interactions {
            reader.willChange()
            interactions = i
            // A waiting child's words land on the parent row. The session list itself did not change.
            applyFoldedRows(s)
        }
        if !Self.sameListing(m, machines) { reader.willChange(); machines = m; revision &+= 1 }
        if immediate { immediateRevision = revision }
    }

    /// The same machines as the list shows them: a machine's heartbeat (`lastSeen`, on every push of a busy hub) is
    /// shown only on the machines page, and drew the whole list again each time (#1495).
    nonisolated static func sameListing(_ a: [Machine], _ b: [Machine]) -> Bool { AppModel.sameApartFromHeartbeat(a, b) }

    /// The rows that changed get their agent; the list gets the new list only if its structure changed.
    private func show(_ s: [Session]) {
        guard s != shown else { return }
        shown = s
        reader.willChange() // a row above the one being read may grow or shrink (its last line), not only the structure
        applyFoldedRows(s)
        restructure(force: false)
    }

    /// The row shows the folded copy: a waiting child makes the parent Needs You, and says what that child asks.
    /// The stored list stays the hub's own rows, so the chat page and the structure's equality are unchanged.
    private func applyFoldedRows(_ s: [Session]) {
        let sideFolded = SideFold.fold(s, groups: model?.sideFoldGroups ?? []).listed
        let folded = Dictionary(ChildSessions.fold(sideFolded, asks: ChildSessions.asks(interactions)).map { ($0.id, $0) },
                                uniquingKeysWith: { a, _ in a })
        for x in s {
            let display = folded[x.id] ?? x
            if let r = rows[x.id] {
                if !Session.sameApartFromTicks(r.session, display) { r.session = display }
                if r.time.updatedAt != x.updatedAt { r.time.updatedAt = x.updatedAt }
            } else {
                rows[x.id] = Row(display)
            }
        }
        if rows.count > s.count {
            let ids = Set(s.map(\.id))
            rows = rows.filter { ids.contains($0.key) }
        }
    }

    private func restructure(force: Bool) {
        let shape = Self.shape(shown, searching: searching, recent: recent)
        guard force || shape != shaped else { return }
        shaped = shape
        revision &+= 1
        if shown != sessions { reader.willChange(); sessions = shown }
    }

    /// What the list's structure reads of the agents: the agents with what only rows show taken out, and the order
    /// their times put them in.
    struct Shape: Equatable {
        var sessions: [Session] = []
        /// The agents' ids, latest first by the selected time: what decides the order of rows and of
        /// spaces, without the time itself, which moves on every step of a working agent and which only rows (and a
        /// quiet space's line, from the rows') show.
        var byTime: [String] = []
    }

    /// What the list's structure reads of the agents (the groups, the order, the folds, the counts, the headers; the
    /// last lines while searching), with what only rows show taken out (docs/apple/ios-state.md「Step 3」).
    /// - The time: only the order it puts agents in (`Shape.byTime`); a minute passing changes nothing else.
    /// - Subagents and background work: only whether any runs (a row with one stays out of the idle fold).
    nonisolated static func shape(_ list: [Session], searching: Bool, recent: Bool = false) -> Shape {
        let byTime: [String]
        if recent {
            byTime = AgentListOrder.recent(list).map(\.id)
        } else {
            let dated: [(id: String, at: Date)] = list.map { (id: $0.id, at: $0.sortDate) }
            let ordered = dated.sorted { $0.at != $1.at ? $0.at > $1.at : $0.id < $1.id }
            byTime = ordered.map(\.id)
        }
        return Shape(sessions: list.map { s in
            var x = s
            x.rev = nil
            x.suggestion = nil
            x.suggestionRisky = false
            x.ports = nil
            x.queued = nil
            x.permissionMode = nil
            x.effort = nil
            x.model = nil
            x.requestedModel = nil
            x.seenAt = nil
            if !searching { x.lastText = nil; x.asks = nil } // an Awaiting Reply row's question: only rows show it
            x.updatedAt = nil
            x.subagents = (s.subagents ?? []).contains(where: \.running) ? [] : nil
            x.background = (s.background ?? []).isEmpty ? nil : []
            x.workflows = s.runningWorkflows.isEmpty ? nil : []
            x.listWorkflowProgress = nil // a summary row's run: its counts move on every step, only rows show them
            return x
        }, byTime: byTime)
    }

    /// When an agent last moved, as its row shows it (nil before the list has seen it): a quiet space's line reads
    /// its agents' times from here, not from the list's structure.
    func time(_ id: String) -> Date? { rows[id]?.time.updatedAt }

    /// The model's now, watching it for the next change if nothing is watching yet (`withObservationTracking` tells
    /// once; watched again at every change, held or not, never twice at a time).
    private func current() -> ([Session], [Interaction], [Machine])? {
        guard let model else { return nil }
        guard !watching else { return (model.sessionLists.sessions, model.scopedInteractions, model.scopedMachines()) }
        watching = true
        return withObservationTracking {
            let _ = AgentListProjectionCache.partitions(model)
            return (model.sessionLists.sessions, model.scopedInteractions, model.scopedMachines())
        } onChange: { [weak self] in
            Task { @MainActor in // told before the change: read it after
                self?.watching = false
                self?.changed()
            }
        }
    }

    /// What was held lands now, while the list may still be held.
    private func land() {
        #if (os(iOS) || os(visionOS)) && (DEBUG || PERF_SIGNPOST)
        if hold.held { PerfScroll.mark("Agents list lands while held") }
        PerfScroll.shared.released()
        #endif
        pull()
        landedRevision = revision
        landedActivity = hold.reasons == [.scrolling] ? hold.activity : nil
        projection.resume()
    }

    /// Only the scrolling cap can authorize a held publication, and not after another gesture or visibility edge.
    func mayPublish(_ revision: UInt64) -> Bool {
        if revision <= landedRevision, hold.reasons == [.scrolling], landedActivity == hold.activity { return true }
        return !hold.wait()
    }

    private func changed() {
        if let model, AgentListProjectionCache.partitions(model) != partitions { return pull() }
        guard hold.wait() else { return pull() }
        guard let (s, i, m) = current() else { return }
        // A newly fetched page is not a live insertion: append every row now, not only urgent rows (which left gaps
        // such as 49 → 52 during a glide until the scroll hold released). Existing rows keep their identities.
        if model?.sessionLists.paged == true, Self.appendsPage(s, after: shown) { return pull() }
        if Self.critical(s, i, m) != Self.critical(shown, interactions, machines) { landCritical(s, i, m) }
    }

    nonisolated static func appendsPage(_ next: [Session], after old: [Session]) -> Bool {
        next.count > old.count && zip(next, old).allSatisfy { $0.key == $1.key }
    }

    /// While held, only what must show at once, onto the rows as shown: the states of the agents that start or stop
    /// needing the user or go offline, the questions, the machines. Last lines, times and order wait for the rest:
    /// landing all of it mid-glide changed the rows' heights under the finger (the list jumped by 100 pt and more).
    private func landCritical(_ s: [Session], _ i: [Interaction], _ m: [Machine]) {
        #if (os(iOS) || os(visionOS)) && (DEBUG || PERF_SIGNPOST)
        PerfScroll.mark("Agents list lands what is critical while held")
        PerfScroll.shared.released()
        #endif
        func urgent(_ x: Session) -> Bool { x.state == .needsYou || x.state == .offline }
        let now = Dictionary(s.map { ($0.id, $0) }, uniquingKeysWith: { a, _ in a })
        let listed = Set(shown.map(\.id))
        var next = shown.compactMap { old -> Session? in
            guard let new = now[old.id] else { return urgent(old) ? nil : old } // gone: the rest goes when it lands
            guard new.state != old.state, urgent(new) || urgent(old) else { return old }
            var x = old
            x.state = new.state
            x.pendingInteractions = new.pendingInteractions
            return x
        }
        next += s.filter { urgent($0) && !listed.contains($0.id) }
        show(next)
        if i != interactions { reader.willChange(); interactions = i }
        if !Self.sameListing(m, machines) { reader.willChange(); machines = m; revision &+= 1 }
        immediateRevision = revision
        if next == s { hold.landed() }
    }

    /// What must show at once: who needs the user, which questions wait, what is offline or failing.
    nonisolated static func critical(_ sessions: [Session], _ interactions: [Interaction], _ machines: [Machine]) -> Set<String> {
        var out = Set<String>()
        for s in sessions where s.state == .needsYou || s.state == .offline { out.insert("\(s.state.rawValue) \(s.id)") }
        for i in interactions { out.insert("ask " + i.uid) }
        for m in machines where !m.online || !(m.error ?? "").isEmpty { out.insert("down \(m.ref.path) \(m.error ?? "")") }

        return out
    }
}
