import Foundation
import Observation
import PersonaWire

/// Session lookup index, side-session fold state, and bounded per-key `@Observable` cell caches extracted from `AppModel`.
///
/// Views looking up a single session, space, workflow run, folded child list, side-session group, or live Codex
/// replacement read only that key's `@Observable` cell, preventing unrelated session pushes from invalidating their
/// `body` (docs/apple/performance.md P5, P11).
final class SessionRegistry {
    /// Complete session lookup table by `SessionKey` (unobserved; actions read `latest(_:)`, views read per-key cells).
    var index: [SessionKey: Session] = [:]
    /// The side-session fold of the lists as they are now (`SideFold`, #7944).
    var sideFold = SideFold.Result()
    /// The hub groups whose hub folds side sessions, as the lists were last folded for.
    var sideFoldGroups: Set<String> = []
    #if DEBUG
    var sampleSides: [Session] = []
    #endif

    /// Maximum entries kept per observation cell dictionary for inactive keys before LRU eviction runs.
    var cellCacheLimit = AppModel.maxCachedCells

    private var cellTouchTick: UInt64 = 0
    private var sessionCells: [SessionKey: SessionCell] = [:]
    private var sessionCellUse: [SessionKey: UInt64] = [:]
    private var sessionLineCells: [SessionKey: SessionCell] = [:]
    private var sessionLineCellUse: [SessionKey: UInt64] = [:]
    private var sideCells: [SessionKey: SidesCell] = [:]
    private var sideCellUse: [SessionKey: UInt64] = [:]
    private var workflowCells: [WorkflowCallKey: WorkflowCell] = [:]
    private var workflowCellUse: [WorkflowCallKey: UInt64] = [:]
    private var spaceCells: [String: SpaceCell] = [:]
    private var spaceCellUse: [String: UInt64] = [:]
    private var childFoldCells: [SessionKey: ChildFoldCell] = [:]
    private var childFoldCellUse: [SessionKey: UInt64] = [:]
    private var codexThreadCells: [CodexWaitingKey: CodexThreadCell] = [:]
    private var codexThreadCellUse: [CodexWaitingKey: UInt64] = [:]
    private var liveRetryCells: [SessionKey: SessionLiveRetryCell] = [:]
    private var liveCompactionCells: [SessionKey: SessionLiveCompactionCell] = [:]

    func latest(_ key: SessionKey) -> Session? { index[key] }

    func hasChildFoldCell(for key: SessionKey) -> Bool { childFoldCells[key] != nil }

    func session(_ key: SessionKey, protected: () -> Set<SessionKey>) -> Session? {
        touchCell(key, in: &sessionCellUse)
        if let cell = sessionCells[key] { return cell.value }
        let cell = SessionCell(index[key])
        sessionCells[key] = cell
        trimSessionKeyedCellsIfNeeded(&sessionCells, uses: &sessionCellUse, keeping: key, protected: protected)
        return cell.value
    }

    func sessionWithLine(_ key: SessionKey, protected: () -> Set<SessionKey>) -> Session? {
        touchCell(key, in: &sessionLineCellUse)
        if let cell = sessionLineCells[key] { return cell.value }
        let cell = SessionCell(index[key])
        sessionLineCells[key] = cell
        trimSessionKeyedCellsIfNeeded(&sessionLineCells, uses: &sessionLineCellUse, keeping: key, protected: protected)
        return cell.value
    }

    func sides(of key: SessionKey, protected: () -> Set<SessionKey>) -> SideSessions {
        touchCell(key, in: &sideCellUse)
        if let cell = sideCells[key] { return cell.value }
        let cell = SidesCell(SideSessions(sideFold, parent: key))
        sideCells[key] = cell
        trimSessionKeyedCellsIfNeeded(&sideCells, uses: &sideCellUse, keeping: key, protected: protected)
        return cell.value
    }

    func workflow(_ key: SessionKey, call: String, protected: () -> Set<SessionKey>) -> WorkflowRun? {
        let k = WorkflowCallKey(session: key, call: call)
        touchCell(k, in: &workflowCellUse)
        if let cell = workflowCells[k] { return cell.value }
        let cell = WorkflowCell(index[key]?.workflows?.first { $0.toolUseID == call })
        workflowCells[k] = cell
        trimWorkflowCellsIfNeeded(keeping: k, protected: protected)
        return cell.value
    }

    func codexThread(
        replacing waitingSession: SessionKey,
        paneID: String,
        resolve: () -> SessionKey?,
        protected: () -> Set<SessionKey>
    ) -> SessionKey? {
        let k = CodexWaitingKey(waitingSession: waitingSession, paneID: paneID)
        touchCell(k, in: &codexThreadCellUse)
        if let cell = codexThreadCells[k] { return cell.value }
        let cell = CodexThreadCell(resolve())
        codexThreadCells[k] = cell
        trimCodexThreadCellsIfNeeded(keeping: k, protected: protected)
        return cell.value
    }

    func childRows(
        _ parent: SessionKey,
        compute: () -> [Session],
        protected: () -> Set<SessionKey>
    ) -> [Session] {
        touchCell(parent, in: &childFoldCellUse)
        if let cell = childFoldCells[parent] { return cell.rows }
        let cell = ChildFoldCell(compute())
        childFoldCells[parent] = cell
        trimSessionKeyedCellsIfNeeded(&childFoldCells, uses: &childFoldCellUse, keeping: parent, protected: protected)
        return cell.rows
    }

    func spaceSessions(
        for space: String,
        initial: () -> [Session],
        protected: () -> Set<SessionKey>
    ) -> [Session] {
        touchCell(space, in: &spaceCellUse)
        if let cell = spaceCells[space] { return cell.value }
        let cell = SpaceCell(initial())
        spaceCells[space] = cell
        trimSpaceCellsIfNeeded(keeping: space, protected: protected)
        return cell.value
    }

    func liveRetry(_ key: SessionKey) -> SessionLiveRetryPresentation? {
        if let cell = liveRetryCells[key] { return cell.value }
        let cell = SessionLiveRetryCell()
        liveRetryCells[key] = cell
        return cell.value
    }

    func liveCompaction(_ key: SessionKey) -> SessionLiveCompactionPresentation? {
        if let cell = liveCompactionCells[key] { return cell.value }
        let cell = SessionLiveCompactionCell()
        liveCompactionCells[key] = cell
        return cell.value
    }

    func updateLiveStatus(_ key: SessionKey, _ live: SessionLive?, working: Bool, subscribed: Bool) {
        let next = SessionLiveRetryPresentation.of(live, working: working, subscribed: subscribed)
        let cell = liveRetryCells[key] ?? SessionLiveRetryCell()
        liveRetryCells[key] = cell
        if cell.value != next { cell.value = next }
        let compaction = SessionLiveCompactionPresentation.of(live, subscribed: subscribed)
        let compactionCell = liveCompactionCells[key] ?? SessionLiveCompactionCell()
        liveCompactionCells[key] = compactionCell
        if compactionCell.value != compaction { compactionCell.value = compaction }
    }

    func clearLiveStatus(_ key: SessionKey) {
        liveRetryCells[key] = nil
        liveCompactionCells[key] = nil
    }

    func hasLiveCompaction(_ key: SessionKey) -> Bool {
        liveCompactionCells[key]?.value != nil
    }

    /// Updates a single session detail row and its per-session cells; returns `true` when key presence changed.
    @discardableResult
    func publishDetail(_ row: Session?, for key: SessionKey) -> Bool {
        let hadRow = index[key] != nil
        index[key] = row
        if let cell = sessionCells[key], !Session.sameForItsPage(cell.value, row) { cell.value = row }
        if let cell = sessionLineCells[key], !Session.sameApartFromTicks(cell.value, row) { cell.value = row }
        return (row != nil) != hadRow
    }

    /// Synchronizes all active per-key cells after a full `sessionsChanged()` rebuild.
    func syncAllCells(
        allSessions: [Session],
        resolveCodexThread: (SessionKey, String) -> SessionKey?,
        liveBySpace: ([Session]) -> [String: [Session]],
        sameForTheirPages: ([Session], [Session]) -> Bool
    ) {
        for (key, cell) in sideCells {
            let now = SideSessions(sideFold, parent: key)
            if cell.value != now { cell.value = now }
        }
        for (key, cell) in sessionCells where !Session.sameForItsPage(cell.value, index[key]) {
            cell.value = index[key]
        }
        for (key, cell) in sessionLineCells where !Session.sameApartFromTicks(cell.value, index[key]) {
            cell.value = index[key]
        }
        for (key, cell) in workflowCells {
            let run = index[key.session]?.workflows?.first { $0.toolUseID == key.call }
            if cell.value != run { cell.value = run }
        }
        if !codexThreadCells.isEmpty {
            for (k, cell) in codexThreadCells {
                let next = resolveCodexThread(k.waitingSession, k.paneID)
                if cell.value != next { cell.value = next }
            }
        }
        if !spaceCells.isEmpty {
            let watched = allSessions.filter { $0.spaceKey.map { spaceCells[$0] != nil } ?? false }
            let spaces = liveBySpace(watched)
            for (space, cell) in spaceCells where !sameForTheirPages(cell.value, spaces[space] ?? []) {
                cell.value = spaces[space] ?? []
            }
        }
    }

    /// Updates `sessionLineCells` for the O(1) single-session fast path.
    func syncFastPathLineCell(_ new: Session) {
        if let cell = sessionLineCells[new.key], !Session.sameApartFromTicks(cell.value, new) {
            cell.value = new
        }
    }

    func refreshChildFold(_ parent: SessionKey, rows: () -> [Session]) {
        guard let cell = childFoldCells[parent] else { return }
        let next = rows()
        if cell.rows != next { cell.rows = next }
    }

    func refreshAllChildFolds(rows: (SessionKey) -> [Session]) {
        for parent in childFoldCells.keys {
            refreshChildFold(parent) { rows(parent) }
        }
    }

    /// Releases observation cells for inactive sessions under memory pressure while keeping active sessions intact.
    func pruneInactive(protected active: Set<SessionKey>) {
        let activeSpaces = Set(active.compactMap { index[$0]?.spaceKey })
        trimCellDictionary(&sessionCells, uses: &sessionCellUse, limit: 0, protected: { active.contains($0) }, isLive: { index[$0] != nil })
        trimCellDictionary(&sessionLineCells, uses: &sessionLineCellUse, limit: 0, protected: { active.contains($0) }, isLive: { index[$0] != nil })
        trimCellDictionary(&sideCells, uses: &sideCellUse, limit: 0, protected: { active.contains($0) }, isLive: { index[$0] != nil })
        trimCellDictionary(&workflowCells, uses: &workflowCellUse, limit: 0, protected: { active.contains($0.session) }, isLive: { index[$0.session] != nil })
        trimCellDictionary(&spaceCells, uses: &spaceCellUse, limit: 0, protected: { activeSpaces.contains($0) }, isLive: { _ in false })
        trimCellDictionary(&childFoldCells, uses: &childFoldCellUse, limit: 0, protected: { active.contains($0) }, isLive: { index[$0] != nil })
        trimCellDictionary(&codexThreadCells, uses: &codexThreadCellUse, limit: 0, protected: { active.contains($0.waitingSession) }, isLive: { index[$0.waitingSession] != nil })
        liveRetryCells = liveRetryCells.filter { active.contains($0.key) }
        liveCompactionCells = liveCompactionCells.filter { active.contains($0.key) }
    }

    func forget(groups gone: Set<String>) {
        sessionCells = sessionCells.filter { !gone.contains($0.key.group) }
        sessionCellUse = sessionCellUse.filter { !gone.contains($0.key.group) }
        sessionLineCells = sessionLineCells.filter { !gone.contains($0.key.group) }
        sessionLineCellUse = sessionLineCellUse.filter { !gone.contains($0.key.group) }
        sideCells = sideCells.filter { !gone.contains($0.key.group) }
        sideCellUse = sideCellUse.filter { !gone.contains($0.key.group) }
        workflowCells = workflowCells.filter { !gone.contains($0.key.session.group) }
        workflowCellUse = workflowCellUse.filter { !gone.contains($0.key.session.group) }
        childFoldCells = childFoldCells.filter { !gone.contains($0.key.group) }
        childFoldCellUse = childFoldCellUse.filter { !gone.contains($0.key.group) }
        codexThreadCells = codexThreadCells.filter { !gone.contains($0.key.waitingSession.group) }
        codexThreadCellUse = codexThreadCellUse.filter { !gone.contains($0.key.waitingSession.group) }
        liveRetryCells = liveRetryCells.filter { !gone.contains($0.key.group) }
        liveCompactionCells = liveCompactionCells.filter { !gone.contains($0.key.group) }
        let liveSpaces = Set(index.values.compactMap(\.spaceKey))
        spaceCells = spaceCells.filter { liveSpaces.contains($0.key) }
        spaceCellUse = spaceCellUse.filter { liveSpaces.contains($0.key) }
    }

    func clearAll() {
        sessionCells.removeAll()
        sessionCellUse.removeAll()
        sessionLineCells.removeAll()
        sessionLineCellUse.removeAll()
        sideCells.removeAll()
        sideCellUse.removeAll()
        workflowCells.removeAll()
        workflowCellUse.removeAll()
        spaceCells.removeAll()
        spaceCellUse.removeAll()
        childFoldCells.removeAll()
        childFoldCellUse.removeAll()
        codexThreadCells.removeAll()
        codexThreadCellUse.removeAll()
        liveRetryCells.removeAll()
        liveCompactionCells.removeAll()
    }

    #if DEBUG
    var cellCountsForTests: (session: Int, sessionLine: Int, side: Int, workflow: Int, space: Int, childFold: Int) {
        (sessionCells.count, sessionLineCells.count, sideCells.count, workflowCells.count, spaceCells.count, childFoldCells.count)
    }
    #endif

    // MARK: Bounded LRU trimming

    private func touchCell<Key: Hashable>(_ key: Key, in uses: inout [Key: UInt64]) {
        cellTouchTick &+= 1
        uses[key] = cellTouchTick
    }

    private func trimCellDictionary<Key: Hashable, Cell>(
        _ cells: inout [Key: Cell],
        uses: inout [Key: UInt64],
        limit: Int,
        protected: (Key) -> Bool,
        isLive: (Key) -> Bool
    ) {
        guard cells.count > limit else { return }
        let removable = cells.keys.filter { !protected($0) }
        let excess = cells.count - limit
        guard excess > 0, !removable.isEmpty else { return }
        let dropCount = min(excess, removable.count)
        let ordered = removable.sorted { a, b in
            let aLive = isLive(a)
            let bLive = isLive(b)
            if aLive != bLive { return !aLive }
            return uses[a, default: 0] < uses[b, default: 0]
        }
        for key in ordered.prefix(dropCount) {
            cells[key] = nil
            uses[key] = nil
        }
    }

    private func trimSessionKeyedCellsIfNeeded<Cell>(
        _ cells: inout [SessionKey: Cell],
        uses: inout [SessionKey: UInt64],
        keeping newest: SessionKey,
        protected: () -> Set<SessionKey>
    ) {
        guard cells.count > cellCacheLimit else { return }
        let active = protected()
        trimCellDictionary(
            &cells,
            uses: &uses,
            limit: cellCacheLimit,
            protected: { $0 == newest || active.contains($0) },
            isLive: { index[$0] != nil }
        )
    }

    private func trimWorkflowCellsIfNeeded(keeping newest: WorkflowCallKey, protected: () -> Set<SessionKey>) {
        guard workflowCells.count > cellCacheLimit else { return }
        let active = protected()
        trimCellDictionary(
            &workflowCells,
            uses: &workflowCellUse,
            limit: cellCacheLimit,
            protected: { $0 == newest || active.contains($0.session) },
            isLive: { index[$0.session] != nil }
        )
    }

    private func trimCodexThreadCellsIfNeeded(keeping newest: CodexWaitingKey, protected: () -> Set<SessionKey>) {
        guard codexThreadCells.count > cellCacheLimit else { return }
        let active = protected()
        trimCellDictionary(
            &codexThreadCells,
            uses: &codexThreadCellUse,
            limit: cellCacheLimit,
            protected: { $0 == newest || active.contains($0.waitingSession) },
            isLive: { index[$0.waitingSession] != nil }
        )
    }

    private func trimSpaceCellsIfNeeded(keeping newest: String, protected: () -> Set<SessionKey>) {
        guard spaceCells.count > cellCacheLimit else { return }
        let activeSpaces = Set(protected().compactMap { index[$0]?.spaceKey })
        let liveSpaces = Set(index.values.compactMap(\.spaceKey))
        trimCellDictionary(
            &spaceCells,
            uses: &spaceCellUse,
            limit: cellCacheLimit,
            protected: { $0 == newest || activeSpaces.contains($0) },
            isLive: { liveSpaces.contains($0) }
        )
    }
}

// MARK: - AppModel Session Registry Forwarding

extension AppModel {
    /// A session whose `delta` is an agent's message as it shows (a Claude session Persona started, a runtime's), not
    /// the headless assistant's whole reply: a listed session that is not the assistant's, or a chat already given one.
    func streamsAgentReplies(_ key: SessionKey) -> Bool {
        existingChat(key)?.liveIsAgents == true || session(key).map { !$0.assistant } ?? false
    }

    /// One session, for views about it: its `rev`, `updatedAt` and last line may be older than the list's
    /// (`SessionCell`). An action that sends what the session is now reads `latest(_:)`.
    func session(_ key: SessionKey) -> Session? {
        sessionRegistry.session(key, protected: protectedSessionKeys)
    }

    /// The current model retry in one chat, derived when its live event arrives rather than in the composer's body.
    func liveRetry(_ key: SessionKey) -> SessionLiveRetryPresentation? {
        sessionRegistry.liveRetry(key)
    }

    /// How a main-loop compaction shows in one chat's running work line.
    func liveCompaction(_ key: SessionKey) -> SessionLiveCompactionPresentation? {
        sessionRegistry.liveCompaction(key)
    }

    func updateLiveStatus(_ key: SessionKey, _ live: SessionLive?, working: Bool, subscribed: Bool) {
        sessionRegistry.updateLiveStatus(key, live, working: working, subscribed: subscribed)
    }

    /// One session for a view that shows what it says or does now (a task card): like `session(_:)`, and also drawn again
    /// when its last line or step changes; only `rev` and `updatedAt` may be older than the list's.
    func sessionWithLine(_ key: SessionKey) -> Session? {
        sessionRegistry.sessionWithLine(key, protected: protectedSessionKeys)
    }

    /// One session as the hub last sent it, all of it, without watching it: for an action when it is tapped.
    func latest(_ key: SessionKey) -> Session? {
        sessionRegistry.latest(key)
    }

    /// The workflow run the Workflow call `call` of session `key` launched (#3436): drawn again when that run changes,
    /// not with the rest of the session nor its other runs.
    func workflow(_ key: SessionKey, call: String) -> WorkflowRun? {
        sessionRegistry.workflow(key, call: call, protected: protectedSessionKeys)
    }

    /// The live Codex thread that replaced a waiting `awaitingFirstMessage` session in `paneID` on the same machine:
    /// observed through a dedicated per-(session, pane) cell so `ChatView` never reads `sessionsByMachine` directly (#48751).
    func codexThread(replacing waitingSession: SessionKey, paneID: String) -> SessionKey? {
        sessionRegistry.codexThread(
            replacing: waitingSession,
            paneID: paneID,
            resolve: { self.resolveCodexThread(replacing: waitingSession, paneID: paneID) },
            protected: protectedSessionKeys
        )
    }

    func resolveCodexThread(replacing waitingSession: SessionKey, paneID: String) -> SessionKey? {
        sessionsByMachineNow[waitingSession.machineRef]?.first {
            $0.paneID == paneID && $0.sessionID != waitingSession.sessionID && $0.isCodex && $0.awaitingFirstMessage != true && $0.state.isLive
        }?.key
    }

    /// A parent's side sessions, for views about it (its chat's chip, ⋯ and sheet).
    func sides(of key: SessionKey) -> SideSessions {
        sessionRegistry.sides(of: key, protected: protectedSessionKeys)
    }

    /// The side session whose chat shows a card; nil for a card that is no side's.
    func sideChat(of ix: Interaction) -> SessionKey? {
        SideFold.chat(ix, fold: sessionRegistry.sideFold, on: sessionRegistry.sideFoldGroups.contains(ix.group))
    }

    /// The parent whose chat a folded side session lives in; nil for any other session.
    func sideParent(of key: SessionKey) -> SessionKey? {
        sessionRegistry.sideFold.home[key]
    }

    /// Other live agents in the same space as this session (herdr tabs of one workspace), slot order, a tab's agents in
    /// pane order.
    func siblings(of key: SessionKey) -> [Session] {
        guard let s = session(key), let space = s.spaceKey else { return [] }
        var tabs = sessionRegistry.spaceSessions(
            for: space,
            initial: { Self.liveBySpace(self.sessionsNow.filter { $0.spaceKey == space })[space] ?? [] },
            protected: protectedSessionKeys
        )
        // The open one wins its pane, over the latest the space keeps.
        if s.state.isLive, let pane = s.paneID, let i = tabs.firstIndex(where: { $0.paneID == pane }), tabs[i].key != key {
            tabs[i] = s
            tabs.sort(by: Self.slotOrder)
        }
        return tabs
    }

    /// Each space's live agents, one per pane: a pane can briefly be listed under two session ids (/clear, a resume, a
    /// stale entry) and showed up twice in the strip. The latest wins (the open one, in `siblings(of:)`), slot order.
    static func liveBySpace(_ sessions: [Session]) -> [String: [Session]] {
        var byPane: [String: [String: Session]] = [:]
        var rest: [String: [Session]] = [:]
        for c in sessions where c.state.isLive {
            guard let space = c.spaceKey else { continue }
            guard let pane = c.paneID else { rest[space, default: []].append(c); continue }
            if let had = byPane[space]?[pane], (had.updatedAt ?? .distantPast) >= (c.updatedAt ?? .distantPast) { continue }
            byPane[space, default: [:]][pane] = c
        }
        var out: [String: [Session]] = [:]
        for space in Set(byPane.keys).union(rest.keys) {
            out[space] = (Array((byPane[space] ?? [:]).values) + (rest[space] ?? [])).sorted(by: slotOrder)
        }
        return out
    }

    /// Tab order, as in herdr; the agents of one tab together, in the order of their panes (#2320).
    static func slotOrder(_ a: Session, _ b: Session) -> Bool { TabPanes.inTabOrder(a, b) }

    /// The same tabs, as far as the views about one session show them (`Session.sameForItsPage`).
    static func sameForTheirPages(_ a: [Session], _ b: [Session]) -> Bool {
        a.count == b.count && zip(a, b).allSatisfy { $0.key == $1.key && Session.sameForItsPage($0, $1) }
    }

    /// Releases observation cells for inactive sessions under memory pressure while keeping active sessions intact.
    func pruneInactiveCells() {
        let active = protectedSessionKeys()
        sessionRegistry.pruneInactive(protected: active)
        interactionStore.pruneInactiveCells(protected: active, isLive: { sessionRegistry.index[$0] != nil })
    }

    func forgetCells(inGroups gone: Set<String>) {
        sessionRegistry.forget(groups: gone)
        interactionStore.forgetCells(inGroups: gone)
    }

    func clearAllCells() {
        sessionRegistry.clearAll()
        interactionStore.clearAllCells()
    }

    #if DEBUG
    struct CellCacheCounts: Equatable {
        let session: Int
        let sessionLine: Int
        let side: Int
        let workflow: Int
        let space: Int
        let childFold: Int
        let interaction: Int
    }

    var cellCacheCountsForTests: CellCacheCounts {
        let counts = sessionRegistry.cellCountsForTests
        return CellCacheCounts(
            session: counts.session,
            sessionLine: counts.sessionLine,
            side: counts.side,
            workflow: counts.workflow,
            space: counts.space,
            childFold: counts.childFold,
            interaction: interactionStore.cellCountForTests
        )
    }
    #endif
}

// MARK: - Session Registry Cell & Projection Types

/// One session's latest state, observed on its own (`AppModel.session(_:)`). Its `rev`, `updatedAt` and last line are
/// as of its last other change: a push of only those (most of a working agent's) draws nothing that reads the cell
/// (`Session.sameForItsPage`); what shows them reads the lists (`allSessions`, `AgentsFeed.Row`), what sends them
/// `AppModel.latest(_:)`.
@Observable final class SessionCell {
    var value: Session?
    init(_ value: Session?) { self.value = value }
}

struct CodexWaitingKey: Hashable {
    var waitingSession: SessionKey
    var paneID: String
}

/// One Codex waiting session's replacement live thread, observed on its own (`AppModel.codexThread(replacing:paneID:)`).
@Observable final class CodexThreadCell {
    var value: SessionKey?
    init(_ value: SessionKey?) { self.value = value }
}

/// A workflow run as `AppModel.workflow(_:call:)` hands it out.
@Observable final class WorkflowCell {
    var value: WorkflowRun?
    init(_ value: WorkflowRun?) { self.value = value }
}

/// Which Workflow call of which session a `WorkflowCell` follows.
nonisolated struct WorkflowCallKey: Hashable, Sendable {
    var session: SessionKey
    var call: String
}

/// A space's live agents as `AppModel.siblings(of:)` hands them out.
@Observable final class SpaceCell {
    var value: [Session]
    init(_ value: [Session]) { self.value = value }
}

/// One parent's folded children, as `AppModel.childRows(_:)` hands them out. A push about any other agent leaves it.
@Observable final class ChildFoldCell {
    var rows: [Session]
    init(_ rows: [Session]) { self.rows = rows }
}

/// A link to a folded child, once per open. `token` changes when the same child is opened again, so the card opens
/// again; an ordinary open has none. Carries the full `SessionKey` when known so cross-machine children sharing a
/// `sessionID` never collide.
struct ChildReveal: Equatable {
    var key: SessionKey?
    var sessionID: String
    var token: Int

    init(key: SessionKey, token: Int) {
        self.key = key
        self.sessionID = key.sessionID
        self.token = token
    }

    init(sessionID: String, token: Int) {
        self.key = nil
        self.sessionID = sessionID
        self.token = token
    }

    func matches(_ candidate: SessionKey) -> Bool {
        if let key { return key == candidate }
        return candidate.sessionID == sessionID
    }
}

/// Pure classification for `AppModel.sessionsChanged(from:)` O(1) incremental fast path.
nonisolated enum SessionIncrementalUpdate {
    case unchanged
    case singleUpdate(old: Session, new: Session)
    case fullRebuild

    static func classify(from previous: [MachineRef: [Session]],
                         to current: [MachineRef: [Session]],
                         foldsSidesGroups: Set<String>) -> Self {
        guard previous.count == current.count else { return .fullRebuild }
        var changed: (old: Session, new: Session)?
        for (machine, newList) in current {
            guard let oldList = previous[machine] else { return .fullRebuild }
            if oldList == newList { continue }
            guard oldList.count == newList.count else { return .fullRebuild }
            for i in newList.indices where oldList[i] != newList[i] {
                guard changed == nil else { return .fullRebuild }
                changed = (oldList[i], newList[i])
            }
        }
        guard let (old, new) = changed else { return .unchanged }
        let folds = foldsSidesGroups.contains(new.group)
        return canFastPath(old: old, new: new, foldsSides: folds) ? .singleUpdate(old: old, new: new) : .fullRebuild
    }

    static func canFastPath(old: Session, new: Session, foldsSides: Bool) -> Bool {
        guard old.key == new.key, !old.assistant, !new.assistant else { return false }
        if foldsSides,
           SideFold.isSideRow(old) || SideFold.isSideRow(new)
            || (old.children?.sides ?? 0) > 0 || (new.children?.sides ?? 0) > 0 {
            return false
        }
        // Tick-only (`rev`, `updatedAt`) is always safe; preview/activityAt-only changes are safe when fields read
        // by `SideFold`, `DockAgent.going`, `countBadges`, `sessionCells`, `workflowCells`, and `spaceCells` are equal.
        if Session.sameApartFromTicks(old, new) { return true }
        guard Session.sameForItsPage(old, new) else { return false }
        return old.activity == new.activity
            && old.activitySummary == new.activitySummary
            && old.activityOriginal == new.activityOriginal
            && old.checklist == new.checklist
            && old.subagents == new.subagents
    }
}

/// The Persona conversations of one group, newest first: open and archived (`AppModel.assistantConversations`), and
/// apart from them the health space's open ones (Health, docs/assistant/health.md) and the other spaces' (#13500), which
/// the sidebar never lists.
nonisolated struct AssistantLists: Equatable {
    let group: String
    let shown: Shown?
    let open: [Session]
    let archived: [Session]
    let health: [Session]
    /// The open conversations of the domain spaces (every space but health's), the default manager's.
    let spaces: [Session]

    /// The manager the Persona page shows on a hub with several, and the roster that says whose a conversation is
    /// (sessions carry their computer's `manager`): the lists are that manager's, and the health space the default's.
    struct Shown: Equatable, Sendable {
        var roster: ManagerRoster
        var manager: String

        /// Whether an item stamped `owner` belongs to the shown manager (unstamped items belong to the default manager).
        func owns(_ owner: String?) -> Bool {
            roster.owner(owner) == manager
        }
    }

    /// `shown`: nil with one manager, every conversation listed.
    init(_ sessions: [Session], group: String, shown: Shown? = nil) {
        self.group = group
        self.shown = shown
        // A side chat is its conversation's, in no list of its own, as on the web (lib/side-chat.ts).
        let all = sessions.filter { $0.assistant && !$0.isAsideChat && $0.deleted != true && $0.group == group }
            .sorted { ($0.updatedAt ?? .distantPast) > ($1.updatedAt ?? .distantPast) }
        func owned(_ s: Session, by manager: (Shown) -> String) -> Bool { shown.map { $0.roster.owner(s.manager) == manager($0) } ?? true }
        let mine = all.filter { !$0.inSpace && owned($0, by: \.manager) }
        open = mine.filter { $0.archived != true }
        archived = mine.filter { $0.archived == true }
        health = all.filter { $0.isHealth && $0.archived != true && owned($0, by: \.roster.defaultID) }
        spaces = all.filter { $0.isDomainSpace && $0.archived != true && owned($0, by: \.roster.defaultID) }
    }
}
