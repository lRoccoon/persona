#if os(iOS)
import Foundation
import Observation
import PersonaWire
import PersonalTodos
import TasksKernel
import TaskWorkspace

/// Why the kept personal list is only to look at, when no request failed.
private nonisolated struct NotConfirmed: LocalizedError {
    let offline: Bool
    var errorDescription: String? {
        offline ? String(localized: "Reconnect this assistant to view and update tasks. [Tasks Kernel]")
            : String(localized: "Task capabilities for this assistant couldn't be confirmed yet. Editing stays disabled until the assistant responds. [Tasks Kernel]")
    }
}

/// Page-scoped coordinator for TasksKernel (Core Tasks) and PersonalTodos.
/// Owns capability discovery, transport scoping, store lifecycle (rebuild on scope change, reset on leave),
/// and write commands. Keeps Core and Personal stores strictly isolated with zero shared item state.
/// The personal list starts from the copy this phone kept (`PersonalTodosKept`), to look at only, until the hub confirms
/// the module.
///
/// P3 compliance: all stored property defaults and `init()` are trivial (no calls or side effects).
@Observable
@MainActor
final class TasksKernelSession {
    struct Deps {
        var makeTransport: (TasksKernelScopeKey) -> TaskTransport?
        var toast: (Toast) -> Void
    }

    private(set) var discovery: TasksDiscovery? = nil
    private(set) var coreAccess: TaskReadAccess = .unannounced
    private(set) var personalAccess: TaskModuleAccess = .unannounced
    private(set) var workspaceAccess: TaskModuleAccess = .unannounced
    private(set) var resolvedManager: TaskManagerID? = nil
    private(set) var activeScope: TaskScope = .all
    private(set) var managerNames: [TaskManagerID: String] = [:]
    /// Whose hub, account and assistant everything here is for; nil before the page asked for one and after it was left.
    private(set) var scopeKey: TasksKernelScopeKey? = nil
    private(set) var discoveryLoaded = false
    private(set) var state: TasksKernelState = .capabilityUnknown

    private(set) var coreStore: CoreTasksStore? = nil
    /// Whether the Tasks list is searched on the managers (#24893, `TasksDiscovery.searches`); otherwise the page searches
    /// the rows it has loaded.
    var coreSearches: Bool { discovery?.searches(activeScope) ?? false }
    private(set) var personalStore: PersonalTodosStore? = nil
    private(set) var workspaceStore: TaskWorkspaceStore? = nil
    private(set) var workspaceTaskSummaries: [TaskID: TaskSummary] = [:]

    private(set) var coreTimeline: TaskLoadState<CoreTaskTimeline> = .idle
    private(set) var personalCalendar: TaskLoadState<PersonalTodoCalendar> = .idle

    private(set) var coreWriteBusy = false
    private(set) var personalWriteBusy = false

    @ObservationIgnored private var deps: Deps? = nil
    /// The kept list a scope opened with, before the session has one of its own for it (`personal(for:)`).
    @ObservationIgnored private var opened: (scope: TasksKernelScopeKey, store: PersonalTodosStore)? = nil
    /// The last `activate`, for asking the same again (`askAgain`).
    @ObservationIgnored private var asked: (() async -> Void)? = nil
    /// Why the module could not be confirmed for `scopeKey`.
    @ObservationIgnored private var unconfirmed: (any Error)? = nil
    /// The side on screen, whose list is read first.
    @ObservationIgnored private var side = TasksKernelSurface.core
    /// Nil for a page that keeps no copy of its own.
    @ObservationIgnored let kept: PersonalTodosKept?
    /// This session's page there (`PersonalTodosKept.open`).
    @ObservationIgnored private var visit: Int? = nil
    @ObservationIgnored private var transport: TaskTransport? = nil
    @ObservationIgnored private var coreClient: CoreTasksClient? = nil
    @ObservationIgnored private var personalClient: PersonalTodosClient? = nil
    @ObservationIgnored private var activationGeneration = 0
    @ObservationIgnored private var timelineGeneration = 0
    @ObservationIgnored private var calendarGeneration = 0
    @ObservationIgnored private var workspaceHydrateGeneration = 0

    /// The longest a page waits for the phone's own copy before it says that the assistant cannot be asked.
    @ObservationIgnored private let waitsForDisk: Duration

    init(kept: PersonalTodosKept? = nil, keeps: Bool = true, waitsForDisk: Duration = .milliseconds(500)) {
        self.kept = keeps ? kept ?? .shared : nil
        self.waitsForDisk = waitsForDisk
    }

    var isConfigured: Bool { deps != nil }

    func configure(_ deps: Deps) {
        self.deps = deps
    }

    /// The personal list to draw for `scope` in this very frame: what this session has for it, else the copy the phone kept
    /// for it. Never another hub's, account's or assistant's, also while `activate` has not moved on yet.
    func personal(for scope: TasksKernelScopeKey) -> PersonalTodosStore? {
        let isDecided = discoveryLoaded && (personalAccess == .available || personalAccess == .unavailable)
        if scopeKey == scope, personalStore != nil || isDecided { return personalStore }
        return keptStore(for: scope)
    }

    /// The store for the copy the phone kept, one for the visit. The disk may have been slower than the assistant's answer that it
    /// cannot be asked: the list comes then all the same, and says why it is not newer.
    private func keptStore(for scope: TasksKernelScopeKey) -> PersonalTodosStore? {
        if let opened, opened.scope == scope { return opened.store }
        guard let page = kept?.page(for: scope) else { return nil }
        let store = PersonalTodosStore(manager: page.manager, kept: page.page, readAt: page.readAt)
        if scopeKey == scope, discoveryLoaded, let unconfirmed { store.disconnect(unconfirmed) }
        store.onAsk = { [weak self] in await self?.askAgain(for: scope) }
        opened = (scope, store) // one for the visit: the list keeps its place when the hub's answer comes
        return store
    }

    /// Something of the kept list wants to be read (Retry, a pull, a to-do opened from it): the assistant is asked again, in
    /// place of an `activate` that may have ended with the page it was started from. Not for another scope than the last.
    private func askAgain(for scope: TasksKernelScopeKey) async {
        guard scopeKey == scope, !canWritePersonal(in: scope) else { return }
        await asked?()
    }

    /// The hub confirmed the module for `scope`: until then the kept list is only to look at.
    func canWritePersonal(in scope: TasksKernelScopeKey) -> Bool {
        scopeKey == scope && discoveryLoaded && personalAccess == .available && personalStore?.manager == resolvedManager
    }

    /// Reconciles the active Hub/credential/manager scope, runs `TasksDiscovery`, and refreshes stores: the list of the side
    /// shown (`first`) is read first, and the other one after it or as soon as it is shown (`shows`).
    func activate(
        scopeKey: TasksKernelScopeKey,
        helloFeatures: Set<String>,
        managerDisplayNames: [TaskManagerID: String] = [:],
        fallbackManagerID: TaskManagerID? = nil,
        first: TasksKernelSurface = .core
    ) async {
        activationGeneration &+= 1
        let generation = activationGeneration
        side = first
        asked = { [weak self] in
            guard let self else { return }
            await activate(scopeKey: scopeKey, helloFeatures: helloFeatures, managerDisplayNames: managerDisplayNames,
                           fallbackManagerID: fallbackManagerID, first: side)
        }

        let scopeChanged = self.scopeKey != scopeKey
        if scopeChanged {
            await teardownStoresOnly()
            guard generation == activationGeneration else { return }
            transport = nil
            coreClient = nil
            discovery = nil
            resolvedManager = nil
            self.scopeKey = scopeKey
            visit = kept?.open(scopeKey)
            activeScope = scopeKey.scope
            discoveryLoaded = false
            state = .capabilityUnknown
            coreAccess = .unannounced
            personalAccess = .unannounced
            workspaceAccess = .unannounced
        }

        if managerNames != managerDisplayNames {
            managerNames = managerDisplayNames
        }

        guard let transport = ensureTransport(for: scopeKey) else {
            discovery = nil
            resolvedManager = nil
            opened = nil
            coreAccess = .unavailable
            personalAccess = .unavailable
            workspaceAccess = .unavailable
            state = .upgradeRequired
            discoveryLoaded = true
            await teardownStoresOnly()
            return
        }

        // Every guard below: not while a newer call runs, nor after the page went to another scope.
        func current() -> Bool { generation == activationGeneration && self.scopeKey == scopeKey }
        let client = ensureCoreClient(transport: transport)

        // Read GET /api/v1/managers; older Hubs without roster fall back to hello features cleanly.
        let roster: TaskManagerRoster?
        var rosterError: (any Error)?
        do {
            roster = try await client.roster()
        } catch {
            if Task.isCancelled || error is CancellationError { return }
            roster = nil
            rosterError = error
        }
        guard current() else { return }

        let announcedHello = helloFeatures.isEmpty ? nil : helloFeatures
        let nextDiscovery = TasksDiscovery(helloFeatures: announcedHello, roster: roster)
        let effectiveManager: TaskManagerID? = switch scopeKey.scope {
        case .manager(let id): id
        case .all: roster?.defaultManager ?? fallbackManagerID
        }
        let missingScopedManager: Bool = {
            guard case .manager(let id) = scopeKey.scope, let roster else { return false }
            return !roster.managers.contains(where: { $0.id == id })
        }()
        let nextCoreAccess: TaskReadAccess = missingScopedManager ? .unannounced : nextDiscovery.core(for: scopeKey.scope)
        let nextPersonalAccess: TaskModuleAccess = missingScopedManager
            ? .unannounced
            : (effectiveManager.map { nextDiscovery.personalTodos(for: $0) } ?? .unannounced)
        let nextWorkspaceAccess: TaskModuleAccess = missingScopedManager
            ? .unannounced
            : (effectiveManager.map { nextDiscovery.taskWorkspace(for: $0) } ?? .unannounced)
        let nextState = TasksKernelRouting.resolveState(
            hasTransport: true,
            core: nextCoreAccess,
            personal: nextPersonalAccess
        )

        // Nothing to show but why it cannot be asked: the copy may still be on its way from the disk.
        if nextPersonalAccess != .available, nextPersonalAccess != .unavailable, personalStore == nil, keptStore(for: scopeKey) == nil {
            await kept?.warmed(within: waitsForDisk)
            guard current() else { return }
        }

        discovery = nextDiscovery
        resolvedManager = effectiveManager
        coreAccess = nextCoreAccess
        personalAccess = nextPersonalAccess
        workspaceAccess = nextWorkspaceAccess
        state = nextState
        if personalStore == nil, nextPersonalAccess != .unavailable { personalStore = keptStore(for: scopeKey) } // the list on screen goes on as this one
        opened = nil
        unconfirmed = rosterError ?? NotConfirmed(offline: nextPersonalAccess == .offline)
        discoveryLoaded = true

        // Whose list it is, once that is known: another assistant's goes, also while this one is away.
        let ticket = effectiveManager.flatMap { manager in
            if personalStore?.manager != manager { personalStore = nil }
            return visit.flatMap { kept?.confirm(manager, for: $0) }
        }

        // Personal To-dos store lifecycle (isolated from Core Tasks).
        if nextPersonalAccess == .available, let manager = effectiveManager {
            if personalClient == nil || personalStore == nil {
                let client = PersonalTodosClient(transport: transport, manager: manager)
                personalClient = client
                let store = personalStore ?? PersonalTodosStore(client: client)
                store.onAsk = { [weak self] in await self?.askAgain(for: scopeKey) }
                store.onRead = { [kept] in if let ticket { kept?.keep($0, with: ticket) } }
                store.connect(client)
                personalStore = store
            }
        } else {
            personalClient = nil
            personalCalendar = .idle
            if nextPersonalAccess == .unavailable || personalStore?.list.value == nil {
                // Off, or nothing to show.
                if nextPersonalAccess == .unavailable, let visit { kept?.isOff(for: visit) }
                personalStore = nil
            } else {
                // Not confirmed (the assistant is away, the roster could not be read): the list stays, and says so.
                if let unconfirmed { personalStore?.disconnect(unconfirmed) }
            }
        }

        if nextState != .active {
            await teardownCoreOnly()
            return
        }

        // Core Tasks store lifecycle (isolated from Personal To-dos).
        if nextCoreAccess.canRead {
            if coreStore == nil || coreStore?.scope != scopeKey.scope {
                await coreStore?.send(.reset)
                coreStore = CoreTasksStore(client: client, scope: scopeKey.scope, filter: TasksKernelFormat.rememberedTaskFilter)
            }
        } else if coreStore != nil {
            await coreStore?.send(.reset)
            coreStore = nil
        }

        for side in side == .personal ? [TasksKernelSurface.personal, .core] : [.core, .personal] {
            guard current() else { return }
            await read(side)
        }
        guard current() else { return }

        // Task Workspace store lifecycle (isolated from Core Tasks and Personal To-dos).
        // Mounted without an initial /board fetch; the Board view refreshes on demand.
        if nextWorkspaceAccess == .available, let manager = effectiveManager {
            if let existing = workspaceStore, existing.manager == manager {
                await existing.send(.setDiscovery(nextDiscovery))
            } else {
                await workspaceStore?.send(.reset)
                workspaceTaskSummaries = [:]
                let wClient = TaskWorkspaceClient(transport: transport, manager: manager)
                workspaceStore = TaskWorkspaceStore(client: wClient, discovery: nextDiscovery)
            }
        } else if workspaceStore != nil {
            await workspaceStore?.send(.reset)
            workspaceStore = nil
            workspaceTaskSummaries = [:]
        }
    }

    /// `side` is on screen now: its list is read if nobody asked for it yet, not after the other side's.
    func shows(_ side: TasksKernelSurface) async {
        self.side = side
        guard discoveryLoaded else { return }
        await read(side)
    }

    /// Reads a side's list unless it was read, or is being read, in this visit.
    private func read(_ side: TasksKernelSurface) async {
        switch side {
        case .personal:
            guard let store = personalStore, personalClient != nil, !store.isRead, !store.list.isLoading else { return }
            await store.send(.refresh)
        case .core:
            guard let store = coreStore, store.list.value == nil, !store.list.isLoading else { return }
            await store.send(.refresh)
        }
    }

    /// Releases all retained store data when leaving the page (P9, P11). What the page opens with next time is the one
    /// bounded copy in `PersonalTodosKept`, not these stores.
    func teardown() async {
        activationGeneration &+= 1
        await teardownStoresOnly()
        scopeKey = nil
        opened = nil
        asked = nil
        unconfirmed = nil
        transport = nil
        coreClient = nil
        discovery = nil
        resolvedManager = nil
        coreAccess = .unannounced
        personalAccess = .unannounced
        workspaceAccess = .unannounced
        state = .capabilityUnknown
        discoveryLoaded = false
    }

    private func teardownStoresOnly() async {
        let personal = personalStore
        personalStore = nil
        personalClient = nil
        calendarGeneration &+= 1
        personalCalendar = .idle
        await personal?.send(.reset)
        await teardownCoreOnly()
    }

    /// The Core Tasks side and its board.
    private func teardownCoreOnly() async {
        timelineGeneration &+= 1
        workspaceHydrateGeneration &+= 1
        await coreStore?.send(.reset)
        await workspaceStore?.send(.reset)
        coreStore = nil
        workspaceStore = nil
        workspaceTaskSummaries = [:]
        coreTimeline = .idle
    }

    private func ensureTransport(for scopeKey: TasksKernelScopeKey) -> TaskTransport? {
        if let transport, self.scopeKey == scopeKey { return transport }
        let created = deps?.makeTransport(scopeKey)
        self.transport = created
        return created
    }

    private func ensureCoreClient(transport: TaskTransport) -> CoreTasksClient {
        if let coreClient { return coreClient }
        let created = CoreTasksClient(transport: transport)
        self.coreClient = created
        return created
    }

    // MARK: - Core Tasks Commands & Cold Reads

    var canWriteCore: Bool {
        discoveryLoaded && state == .active && coreAccess.canWrite && resolvedManager != nil
    }

    func canWriteCoreTask(at address: TaskAddress) -> Bool {
        guard discoveryLoaded, state == .active, let discovery else { return false }
        return discovery.core(for: .manager(address.manager)).canWrite
    }

    func canWriteWorkspace(for manager: TaskManagerID) -> Bool {
        guard discoveryLoaded, state == .active, workspaceAccess == .available, let discovery else { return false }
        return discovery.core(for: .manager(manager)).canWrite
    }

    /// Stable account/Hub fingerprint for strict scope fencing of direction-level read-only panels.
    var accountScopeFingerprint: String? {
        guard let key = scopeKey else { return nil }
        return "\(key.group)|\(key.hubURL)|\(key.tokenFingerprint)"
    }

    /// Creates a read-only `TaskWorkspaceClient` bound to the active session transport and `manager`.
    func makeTaskWorkspaceClient(for manager: TaskManagerID) -> TaskWorkspaceClient? {
        guard let transport, workspaceAccess == .available else { return nil }
        return TaskWorkspaceClient(transport: transport, manager: manager)
    }

    /// Hydrates open Core `TaskSummary` rows for tasks referenced by the Task Workspace board when the active
    /// `CoreTasksStore` window does not already include them (for example when the list is filtered to Closed).
    func hydrateWorkspaceTasksIfNeeded(for board: TodoBoardProjection, manager: TaskManagerID) async {
        guard let client = coreClient else { return }
        let openIDs = TaskWorkspaceBoardProjection.openTaskIDs(in: board)
        guard !openIDs.isEmpty else { return }

        var known = Set(workspaceTaskSummaries.keys)
        if let rows = coreStore?.list.value?.rows {
            for row in rows where row.manager == manager {
                known.insert(row.id)
            }
        }
        guard !openIDs.isSubset(of: known) else { return }

        workspaceHydrateGeneration &+= 1
        let gen = workspaceHydrateGeneration
        do {
            let read = try await client.list(scope: .manager(manager), filter: .active, limit: 200)
            guard gen == workspaceHydrateGeneration, workspaceStore?.manager == manager else { return }
            if case .updated(let page, _) = read {
                var merged = workspaceTaskSummaries
                for task in page.tasks where task.manager == manager {
                    merged[task.id] = task
                }
                workspaceTaskSummaries = merged
            }
        } catch {
            // Board cards remain navigable and degrade cleanly if hydration is cancelled or unavailable.
        }
    }

    private func refreshWorkspaceIfLoaded() async {
        guard let store = workspaceStore, store.board.value != nil else { return }
        await store.send(.refresh)
    }

    func displayName(for manager: TaskManagerID) -> String {
        managerNames[manager] ?? manager.rawValue
    }

    func openCoreDetail(_ address: TaskAddress) async {
        guard let store = coreStore else { return }
        await store.send(.openDetail(address))
    }

    func closeCoreDetail() async {
        timelineGeneration &+= 1
        coreTimeline = .idle
        await coreStore?.send(.closeDetail)
    }

    private static func resolvedLoadState<T: Sendable>(_ error: any Error, previous: T?) -> TaskLoadState<T> {
        Task.isCancelled || error is CancellationError
            ? previous.map(TaskLoadState.loaded) ?? .idle
            : .failed(error, previous: previous)
    }

    private func performCoreWrite<T>(
        at address: TaskAddress,
        refreshDetail: Bool = true,
        closeDetailOnSuccess: Bool = false,
        refreshWorkspace: Bool = false,
        _ work: (CoreTasksClient) async throws -> T
    ) async throws -> T {
        guard canWriteCoreTask(at: address) else { throw TaskRequestError.invalidRevisionScope }
        guard let client = coreClient else { throw TaskRequestError.revisionUnavailable }
        coreWriteBusy = true
        defer { coreWriteBusy = false }
        let result = try await work(client)
        if closeDetailOnSuccess {
            await closeCoreDetail()
        } else if refreshDetail {
            await coreStore?.send(.openDetail(address))
        }
        await coreStore?.send(.refresh)
        if refreshWorkspace { await refreshWorkspaceIfLoaded() }
        return result
    }

    private func performPersonalWrite<T>(
        refreshingDetailFor id: PersonalTodoID? = nil,
        closeDetailOnSuccess: Bool = false,
        refreshCore: Bool = false,
        _ work: (PersonalTodosClient) async throws -> T
    ) async throws -> T {
        guard let client = personalClient else { throw TaskRequestError.invalidResponse }
        personalWriteBusy = true
        defer { personalWriteBusy = false }
        let result = try await work(client)
        if let id, personalStore?.selectedItem == id {
            await personalStore?.send(closeDetailOnSuccess ? .closeDetail : .openDetail(id))
        }
        await personalStore?.send(.refresh)
        if refreshCore { await coreStore?.send(.refresh) }
        return result
    }

    func loadCoreTimeline(for address: TaskAddress) async {
        guard let client = coreClient else { return }
        timelineGeneration &+= 1
        let gen = timelineGeneration
        let previous = coreTimeline.value?.id == address.id && coreTimeline.value?.manager == address.manager
            ? coreTimeline.value : nil
        coreTimeline = .loading(previous: previous)
        do {
            let timeline = try await client.timeline(address)
            guard gen == timelineGeneration else { return }
            coreTimeline = .loaded(timeline)
        } catch {
            guard gen == timelineGeneration else { return }
            coreTimeline = Self.resolvedLoadState(error, previous: previous)
        }
    }

    func captureManagerRevision(for manager: TaskManagerID) async throws -> TaskRevision {
        guard let client = coreClient else { throw TaskRequestError.revisionUnavailable }
        switch try await client.revision(scope: .manager(manager)) {
        case .updated(let revision, _):
            return revision
        case .notModified(let validators):
            guard let revision = validators.revision else { throw TaskRequestError.revisionUnavailable }
            return revision
        }
    }

    /// Creates a Core Task with a caller-owned `operationID` (reused across retries to guarantee idempotency).
    /// Throws on failure so the composer preserves the user's draft.
    func createCoreTask(title: String, notes: String?, operationID: String) async throws -> CoreTaskWritten {
        guard canWriteCore, let client = coreClient, let manager = resolvedManager else {
            throw TaskRequestError.invalidRevisionScope
        }
        coreWriteBusy = true
        defer { coreWriteBusy = false }
        let trimmedNotes = notes?.trimmingCharacters(in: .whitespacesAndNewlines)
        let input = CoreTaskCreate(
            title: title.trimmingCharacters(in: .whitespacesAndNewlines),
            notes: trimmedNotes?.isEmpty == false ? trimmedNotes : nil
        )
        let written = try await client.create(input, for: manager, operationID: operationID)
        await coreStore?.send(.refresh)
        await refreshWorkspaceIfLoaded()
        return written
    }

    /// Edits a Core Task against its owning manager's captured revision snapshot.
    /// Throws on conflict/error so the editor preserves the user's draft.
    func editCoreTask(
        _ input: CoreTaskEdit,
        at address: TaskAddress,
        expectedRevision: TaskRevision
    ) async throws -> CoreTaskWritten {
        try await performCoreWrite(at: address, refreshWorkspace: true) {
            try await $0.edit(input, at: address, expected: expectedRevision)
        }
    }

    func markCoreTaskSeen(_ seen: Bool, at address: TaskAddress) async throws -> CoreTaskWritten {
        try await performCoreWrite(at: address) {
            try await $0.markSeen(seen, at: address)
        }
    }

    func setCoreTaskQuiet(_ quiet: Bool, at address: TaskAddress) async throws -> CoreTaskWritten {
        try await performCoreWrite(at: address) {
            try await $0.setQuiet(quiet, at: address)
        }
    }

    func deleteCoreTask(_ address: TaskAddress, expectedRevision: TaskRevision) async throws {
        try await performCoreWrite(at: address, refreshDetail: false, closeDetailOnSuccess: true, refreshWorkspace: true) {
            try await $0.delete(address, expected: expectedRevision)
        }
    }

    /// Makes the task at `address` wait for `input` (#26743), then reads its page and the list again (both say what
    /// blocks it). Throws so Add Blocker keeps what the owner typed.
    func addCoreTaskBlocker(_ input: CoreTaskGateInput, to address: TaskAddress) async throws {
        try await performCoreWrite(at: address) {
            _ = try await $0.addGate(input, to: address)
        }
    }

    /// Marks a blocker the owner waits on as done (`done`), or removes one, then reads the page and the list again.
    func finishCoreTaskBlocker(_ gateID: String, done: Bool, at address: TaskAddress) async throws {
        try await performCoreWrite(at: address) {
            try await $0.finishGate(gateID, done: done, at: address)
        }
    }

    /// The open tasks Add Blocker offers on `manager` (#26743): with no words, the newest ones (`more`: the hub has more
    /// than one read holds); with words, the hub's own search, where the manager searches (nil otherwise: the picker
    /// keeps filtering what it has).
    func blockerCandidates(on manager: TaskManagerID, search: String = "") async throws -> (tasks: [TaskSummary], more: Bool)? {
        guard let client = coreClient else { throw TaskRequestError.invalidResponse }
        let words = search.trimmingCharacters(in: .whitespacesAndNewlines)
        let scope = TaskScope.manager(manager)
        if !words.isEmpty, discovery?.searches(scope) != true { return nil }
        let read = try await client.list(scope: scope, filter: .active, limit: words.isEmpty ? 200 : 20, search: words)
        guard case .updated(let page, _) = read else { return nil }
        return (page.tasks, page.nextCursor != nil)
    }

    /// The Personal To-dos module's switch on the assistant this place shows, for its page while the module is not up
    /// (#24893, `PersonalTodosStartingView`); nil before discovery picked an assistant.
    func personalModuleSwitch() -> PersonalTodosModuleSwitch? {
        guard let transport, let manager = resolvedManager else { return nil }
        return PersonalTodosModuleSwitch(transport: transport, manager: manager)
    }

    // MARK: - Personal To-dos Commands, Calendar & Delegation

    func loadPersonalCalendar(from: String, to: String, showDone: Bool) async {
        guard let client = personalClient else { return }
        calendarGeneration &+= 1
        let gen = calendarGeneration
        let previous = personalCalendar.value
        personalCalendar = .loading(previous: previous)
        do {
            let calendar = try await client.calendar(from: from, to: to, showDone: showDone)
            guard gen == calendarGeneration else { return }
            personalCalendar = .loaded(calendar)
        } catch {
            guard gen == calendarGeneration else { return }
            personalCalendar = Self.resolvedLoadState(error, previous: previous)
        }
    }

    func createPersonalTodo(_ input: PersonalTodoCreate) async throws -> PersonalTodoItem {
        try await performPersonalWrite { try await $0.create(input) }
    }

    func editPersonalTodo(_ id: PersonalTodoID, _ input: PersonalTodoEdit) async throws -> PersonalTodoItem {
        try await performPersonalWrite(refreshingDetailFor: id) { try await $0.edit(id, input) }
    }

    func togglePersonalTodoDone(_ item: PersonalTodoItem) async throws -> PersonalTodoItem {
        try await editPersonalTodo(item.id, PersonalTodoEdit(done: item.doneAt == nil))
    }

    func setPersonalTodoSomeday(_ id: PersonalTodoID, someday: Bool, until: String? = nil) async throws -> PersonalTodoItem {
        try await performPersonalWrite(refreshingDetailFor: id) {
            someday ? try await $0.markSomeday(id, until: until) : try await $0.clearSomeday(id)
        }
    }

    func restorePersonalTodo(_ id: PersonalTodoID) async throws -> PersonalTodoItem {
        try await performPersonalWrite(refreshingDetailFor: id) { try await $0.restore(id) }
    }

    func deletePersonalTodo(_ id: PersonalTodoID) async throws {
        try await performPersonalWrite(refreshingDetailFor: id, closeDetailOnSuccess: true) { try await $0.delete(id) }
    }

    /// Delegates a Personal To-do to the Assistant, returning the explicit Core `TaskAddress(manager:id:)`.
    /// Refreshes both isolated stores and opens the new Core Task detail.
    func delegatePersonalTodo(_ id: PersonalTodoID) async throws -> TaskAddress {
        try await performPersonalWrite(refreshingDetailFor: id, refreshCore: true) { try await $0.delegate(id) }
    }

    func sendPersonalTodoToMain(_ id: PersonalTodoID, text: String, clientID: String) async throws -> PersonalTodoHandoffResult {
        try await performPersonalWrite(refreshingDetailFor: id) { try await $0.sendToMain(id, text: text, clientID: clientID) }
    }

    func showToast(_ toast: Toast) {
        deps?.toast(toast)
    }
}
#endif
