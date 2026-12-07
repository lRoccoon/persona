#if os(iOS)
import PersonaWire
import PersonalTodos
import SwiftUI
import TasksKernel

/// Top-level entry surface for the To-dos place on iOS (#23382, Refs #19908).
/// Negotiates Core Tasks (`tasks_contracts_v1`) and Personal To-dos (`module.personal-todos`) via `TasksDiscovery`:
/// - Renders separate Core Tasks and Personal To-dos views when supported.
/// - Smoothly falls back to legacy `TodosView` on older Hubs without `tasks_contracts_v1`.
/// - Rebuilds transport and stores when Hub, credentials, or manager scope changes, and resets them on leave.
struct TasksKernelPlaceView: View {
    var openLegacyDetail: (TodoDetailRoute) -> Void

    @State private var session = TasksKernelSession()
    @State private var surface: TasksKernelSurface = .core
    @State private var showCreateCore = false
    @State private var showCreatePersonal = false
    @State private var pushedCoreTask: CoreTaskDetailRoute? = nil
    @State private var pushedPersonalTodo: PersonalTodoDetailRoute? = nil
    @State private var scopeSnapshot: HostScopeSnapshot? = nil
    @State private var visitToken = 0
    /// The side the sidebar's entry asked for, once To-dos has split (#24893).
    @State private var requested = TodosSurfaceRequest.shared

    /// To-dos has split: the sidebar opens each side, and this page has no switch between them (`TodosSplit`).
    private var split: Bool { scopeSnapshot?.todosSplit == true }

    private var showsSurfaceSwitcher: Bool {
        !split && session.coreAccess.canRead && session.personalAccess == .available
    }

    private var effectiveSurface: TasksKernelSurface {
        if split { return requested.surface }
        if showsSurfaceSwitcher { return surface }
        if !session.coreAccess.canRead && session.personalAccess == .available { return .personal }
        return .core
    }

    private var navigationTitleText: String {
        if showsSurfaceSwitcher {
            return effectiveSurface == .personal
                ? String(localized: "Personal To-dos [Tasks Kernel]")
                : String(localized: "Tasks [Tasks Kernel]")
        }
        if effectiveSurface == .personal {
            return String(localized: "Personal To-dos [Tasks Kernel]")
        }
        return String(localized: "Tasks [Tasks Kernel]")
    }

    var body: some View {
        Group {
            if usesLegacyToDos {
                TodosView(openDetail: openLegacyDetail)
            } else if !session.discoveryLoaded {
                discoveringView
            } else if session.isFallbackToLegacy {
                TodosView(openDetail: openLegacyDetail)
            } else {
                kernelWorkspace
            }
        }
        .background {
            TasksKernelScopeWatcher { snapshot in
                if scopeSnapshot != snapshot {
                    scopeSnapshot = snapshot
                }
            }
        }
        .task(id: "\(scopeSnapshot?.reloadToken ?? "none")|\(visitToken)") {
            guard let snapshot = scopeSnapshot else { return }
            configureLiveSession()
            await session.activate(
                scopeKey: snapshot.scopeKey,
                helloFeatures: snapshot.helloFeatures,
                managerDisplayNames: snapshot.managerNames,
                fallbackManagerID: snapshot.fallbackManagerID
            )
            #if DEBUG
            applyDebugLaunchTarget()
            #endif
        }
        .onTabVisibility(
            appear: {
                if !session.discoveryLoaded {
                    visitToken &+= 1
                }
            },
            disappear: {
                // Keep stores alive while a detail view is pushed on top of this stack;
                // reset and release retained data when truly leaving the page (P9, P11).
                guard pushedCoreTask == nil && pushedPersonalTodo == nil else { return }
                Task { await session.teardown() }
            }
        )
    }

    private var usesLegacyToDos: Bool {
        guard let snapshot = scopeSnapshot, !snapshot.todosSplit else { return false }
        return snapshot.rosterHasAnyKernelHint || TasksKernelRouting.helloLacksContracts(snapshot.helloFeatures)
    }

    private var discoveringView: some View {
        VStack(spacing: Theme.Space.m) {
            RowProgress()
            Text("Checking task capabilities… [Tasks Kernel]")
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .themedGroupedPage()
        .detailTitle(String(localized: "Tasks [Tasks Kernel]"))
        .navigationBarTitleDisplayMode(.inline)
    }

    private var kernelWorkspace: some View {
        VStack(spacing: Theme.Space.flush) {
            if showsSurfaceSwitcher {
                SegmentedChoice(
                    String(localized: "Workspace [Tasks Kernel]"),
                    [
                        (value: TasksKernelSurface.core, label: String(localized: "Tasks [Tasks Kernel]")),
                        (value: TasksKernelSurface.personal, label: String(localized: "Personal [Tasks Kernel]")),
                    ],
                    selection: $surface
                )
                .padding(.horizontal, Theme.Space.page)
                .padding(.top, Theme.Space.s)
                .accessibilityIdentifier("tasksKernel.surfaceSwitcher")
            }

            if effectiveSurface == .personal, let personalStore = session.personalStore {
                PersonalTodosView(
                    store: personalStore,
                    session: session,
                    openDetail: { itemID in
                        pushedPersonalTodo = PersonalTodoDetailRoute(itemID: itemID)
                    },
                    showCoreTask: { address in
                        openDelegatedCoreTask(address)
                    },
                    showCreate: $showCreatePersonal
                )
            } else if effectiveSurface == .personal, split {
                // Personal To-dos' module is not up yet: how far it is, not To-dos (#24893)
                PersonalTodosStartingView(moduleSwitch: session.personalModuleSwitch(), onUp: { visitToken &+= 1 })
            } else if session.coreAccess == .offline {
                offlineView
            } else if let coreStore = session.coreStore {
                CoreTasksListView(
                    store: coreStore,
                    session: session,
                    openDetail: { address in
                        pushedCoreTask = CoreTaskDetailRoute(address: address)
                    },
                    showCreate: $showCreateCore
                )
            } else {
                TodosView(openDetail: openLegacyDetail)
            }
        }
        .themedGroupedPage()
        .detailTitle(navigationTitleText)
        .navigationBarTitleDisplayMode(.inline)
        .pageToolbar {
            if effectiveSurface == .personal, session.personalStore != nil {
                ToolbarItem(placement: .primaryAction) {
                    Button {
                        Haptics.tap()
                        showCreatePersonal = true
                    } label: {
                        ThemedIcon(Theme.Icon.add)
                    }
                    .accessibilityLabel(String(localized: "New Personal To-Do [Tasks Kernel]"))
                    .accessibilityIdentifier("tasksKernel.personal.toolbar.add")
                }
            } else if effectiveSurface == .core, session.canWriteCore {
                ToolbarItem(placement: .primaryAction) {
                    Button {
                        Haptics.tap()
                        showCreateCore = true
                    } label: {
                        ThemedIcon(Theme.Icon.add)
                    }
                    .accessibilityLabel(String(localized: "New Task [Tasks Kernel]"))
                    .accessibilityIdentifier("tasksKernel.core.toolbar.add")
                }
            }
        }
        .navigationDestination(item: $pushedCoreTask) { route in
            CoreTaskDetailView(address: route.address, session: session)
        }
        .navigationDestination(item: $pushedPersonalTodo) { route in
            if let personalStore = session.personalStore {
                PersonalTodoDetailView(itemID: route.itemID, store: personalStore, session: session)
            }
        }
        // a to-do a link asked for, pushed once the workspace (and its destinations) is up and its side can show it
        .task(id: detailReadiness) { pushRequestedDetail() }
        .accessibilityIdentifier("tasksKernel.workspace")
    }

    private var offlineView: some View {
        ScrollView {
            EmptyStateView(
                symbol: Theme.Icon.offline,
                title: String(localized: "Assistant Offline [Tasks Kernel]"),
                message: String(localized: "Reconnect this assistant to view and update tasks. [Tasks Kernel]"),
                action: (title: String(localized: "Retry [Tasks Kernel]"), run: {
                    guard let snapshot = scopeSnapshot else { return }
                    Task {
                        await session.activate(
                            scopeKey: snapshot.scopeKey,
                            helloFeatures: snapshot.helloFeatures,
                            managerDisplayNames: snapshot.managerNames,
                            fallbackManagerID: snapshot.fallbackManagerID
                        )
                    }
                }),
                tint: Theme.caution
            )
            .padding(Theme.Space.xl)
        }
        .themedGroupedPage()
        .accessibilityIdentifier("tasksKernel.core.offline")
    }

    /// What decides whether a requested to-do can be pushed now: the request, and what the side needs to show it.
    private var detailReadiness: String {
        "\(requested.detail ?? "")|\(requested.surface.rawValue)|\(session.resolvedManager?.rawValue ?? "")|\(session.personalStore != nil)"
    }

    /// A to-do a link, the widget or Overview asked for (`TodosSurfaceRequest.detail`): pushed on its side from the
    /// workspace itself (its destinations are there), once the side can show it — Tasks once the place knows its
    /// assistant, Personal To-dos once its module is up (until then its page says how far it is, and the request
    /// waits). Taken only once pushed.
    private func pushRequestedDetail() {
        guard split, let id = requested.detail, session.discoveryLoaded else { return }
        switch requested.surface {
        case .core:
            guard let manager = session.resolvedManager else { return }
            requested.detail = nil
            pushedCoreTask = CoreTaskDetailRoute(address: TaskAddress(manager: manager, id: TaskID(id)))
        case .personal:
            guard session.personalStore != nil else { return }
            requested.detail = nil
            pushedPersonalTodo = PersonalTodoDetailRoute(itemID: PersonalTodoID(rawValue: id))
        }
    }

    private func openDelegatedCoreTask(_ address: TaskAddress) {
        if showsSurfaceSwitcher {
            surface = .core
        }
        pushedCoreTask = CoreTaskDetailRoute(address: address)
    }

    private func configureLiveSession() {
        session.configure(.init(
            makeTransport: { _ in
                guard let api = AppModel.shared.api else { return nil }
                return TasksKernelTransportAdapter.make(api: api)
            },
            toast: { AppModel.shared.toast = $0 }
        ))
    }

    #if DEBUG
    private func applyDebugLaunchTarget() {
        let defaults = UserDefaults.standard
        if defaults.bool(forKey: "openPersonalTodos") {
            // split, Personal To-dos' side whether or not its module is up (its page says how far it is)
            if split { requested.surface = .personal } else if session.personalAccess == .available { surface = .personal }
        }
        if let raw = defaults.string(forKey: "openCoreTask"), !raw.isEmpty {
            let parts = raw.split(separator: ":", maxSplits: 1).map(String.init)
            if parts.count == 2 {
                pushedCoreTask = CoreTaskDetailRoute(address: TaskAddress(manager: TaskManagerID(parts[0]), id: TaskID(parts[1])))
            } else if let manager = session.resolvedManager {
                pushedCoreTask = CoreTaskDetailRoute(address: TaskAddress(manager: manager, id: TaskID(raw)))
            }
        }
    }
    #endif
}

/// Narrow value snapshot of host connection, manager scope, hello features, and settings revision.
private nonisolated struct HostScopeSnapshot: Equatable, Sendable {
    let scopeKey: TasksKernelScopeKey
    let helloFeatures: Set<String>
    let managerNames: [TaskManagerID: String]
    let fallbackManagerID: TaskManagerID?
    let rosterHasAnyKernelHint: Bool
    let todosSplit: Bool
    let hasPersonalTodos: Bool
    let settingsRevision: Int
    let rosterSignature: String

    var reloadToken: String {
        "\(scopeKey.group)|\(scopeKey.hubURL)|\(scopeKey.tokenFingerprint)|\(scopeKey.scope)|\(helloFeatures.sorted().joined(separator: ","))|\(settingsRevision)|\(rosterSignature)|\(todosSplit)|\(hasPersonalTodos)"
    }
}

/// Dedicated zero-layout reader so `TasksKernelPlaceView` does not directly observe unrelated `AppModel` properties (P5).
private struct TasksKernelScopeWatcher: View {
    @Environment(AppModel.self) private var app
    let onChange: (HostScopeSnapshot?) -> Void

    private var snapshot: HostScopeSnapshot? {
        guard let hub = app.hub else { return nil }
        let roster = app.managerRoster
        let scope: TaskScope
        if let roster, roster.isMulti {
            scope = .manager(TaskManagerID(roster.owner(app.assistantManagerID)))
        } else if let current = app.currentAssistant?.id, !current.isEmpty {
            scope = .manager(TaskManagerID(current))
        } else {
            scope = .all
        }

        var names: [TaskManagerID: String] = [:]
        var signatureParts: [String] = []
        if let roster {
            for m in roster.installed {
                names[TaskManagerID(m.id)] = m.name
                signatureParts.append("\(m.id):\(m.online ? 1 : 0):\(m.isDefault ? 1 : 0)")
            }
        }
        let fallbackManager = (app.currentAssistant?.id ?? roster?.defaultID).map { TaskManagerID($0) }
        let features = app.hubFeatures
        let hasRosterHint = roster != nil && !roster!.installed.isEmpty
        return HostScopeSnapshot(
            scopeKey: TasksKernelScopeKey(group: hub.group, config: hub.config, scope: scope),
            helloFeatures: features,
            managerNames: names,
            fallbackManagerID: fallbackManager,
            rosterHasAnyKernelHint: hasRosterHint,
            todosSplit: TodosSplit.isOn(in: app),
            hasPersonalTodos: TodosSplit.hasPersonalTodos(in: app),
            settingsRevision: app.assistantSettingsRevision,
            rosterSignature: signatureParts.joined(separator: ";")
        )
    }

    var body: some View {
        Color.clear
            .onChange(of: snapshot, initial: true) { _, next in
                onChange(next)
            }
    }
}
#endif
