import SwiftUI
import PersonaWire

/// A task's detail, risen from the bottom like a link (docs/assistant/unified-entry.md「Task details」): opens full, pulled down to
/// 0.6 the conversation behind stays usable. Its agent's page is the Agents page's own chat (`ChatView(style: .dev)`),
/// so everything that page does works here. That chat's header is the sheet's only one (`HostedChat`, #3255): ✕, the
/// task's title over the agent's state and place, and ⋯ with the task's own actions; no strip of the space's other
/// agents (「在 Agents 里打开」 in ⋯ has them). A task with several agents switches between them from the title's ⌄.
/// An agent no task stands for (the main conversation's dock, #1113) opens in the same sheet under its own title. In
/// regular width (iPad) the same page is pushed into the detail column instead (`detailPresentation`, #2816), its ✕ a ‹.
struct TaskDetailSheet: View {
    private var todoID: String?
    private var agentKey: SessionKey?
    @State private var detent: PresentationDetent = .large
    @State private var picked: SessionKey?
    @State private var removing: TodoItem?
    @State private var showTodoDetail = false
    @Environment(\.dismiss) private var dismiss
    /// Pushed into the chat's stack (regular width): its back goes back, and the agent's page is the column's.
    @Environment(\.detailPushed) private var pushed
    private var store: TasksStore { .shared }

    init(todoID: String, initialAgent: SessionKey? = nil) {
        self.todoID = todoID
        _picked = State(initialValue: initialAgent)
    }
    init(agent: SessionKey) { agentKey = agent }

    /// What an agent no task stands for says about itself (in ⋯, and the header while it has no page).
    static var agentNote: String { String(localized: "Agent · Not started from a chat") }

    var body: some View {
        DetailStack {
            Group {
                if let agentKey {
                    agentContent(agentKey)
                } else if let todo = todoID.flatMap({ store.todos[$0] }) {
                    content(todo)
                } else {
                    // Its own header with the way out (#9971): pushed, the page had hidden the bar and drew none, so
                    // nothing led back.
                    VStack(spacing: 0) {
                        header(title: String(localized: "Task"), line: nil) { EmptyView() } menu: { EmptyView() }
                        Divider()
                        EmptyStateView(symbol: Theme.Icon.todo, title: String(localized: "This task is gone"), message: String(localized: "It may have been deleted."))
                            .frame(maxWidth: .infinity, maxHeight: .infinity)
                    }
                }
            }
            // No bar from here: the agent's page says it itself (hidden under its own header, shown while its buttons
            // are the system's, in iPhone Duo's side column, `ChatView.sideBars`); hidden from here, its Back went with
            // it and nothing led back (#2625). The page's own headers below hide it where they are.
        }
        .confirmTaskRemoval($removing)
        .tabActiveTask(id: todoID.flatMap { store.todos[$0] } != nil) {
            guard let todo = todoID.flatMap({ store.todos[$0] }) else { return }
            await store.loadStartRemedy(todo)
        }
        .detailPresentation(isPresented: $showTodoDetail) {
            if let todoID {
                DetailStack {
                    TodoDetailView(todoID: todoID).sheetDone { showTodoDetail = false }
                }
            }
        }
        .presentationDetents([.fraction(0.6), .large], selection: $detent)
        .presentationDragIndicator(.visible)
        .presentationBackgroundInteraction(.enabled(upThrough: .fraction(0.6)))
        #if os(iOS)
        // A sheet has no edge-back of its own: a rightward swipe from the leading edge closes it like ✕ (#5603). The
        // gesture runs beside the page's own, so taps, scrolling and selection inside it are not taken.
        // Not when pushed: the stack's own swipes go back there, and a drag over the whole page took the swipe back from
        // anywhere from it (#9971).
        .simultaneousGesture(DragGesture(minimumDistance: Theme.Size.edgeBackZone / 2).onEnded { drag in
            if !pushed && Self.edgeSwipeCloses(start: drag.startLocation, translation: drag.translation) { dismiss() }
        }, including: pushed ? .subviews : .all)
        #endif
    }

    /// Whether a drag is the edge swipe that closes the sheet: it starts at the leading edge, goes mostly right.
    static func edgeSwipeCloses(start: CGPoint, translation: CGSize) -> Bool {
        start.x <= Theme.Size.edgeBackZone
            && translation.width >= Theme.Size.edgeBackDistance
            && translation.width > abs(translation.height) * 2
    }

    @ViewBuilder private func content(_ todo: TodoItem) -> some View {
        let sessions = store.sessions(todo)
        let key = DispatchedTasks.selectedAgent(picked, available: sessions.map(\.key), lead: store.leadSession(todo)?.key)
        let state = store.state(todo)
        // Top-aligned: when the agent's page asks for more than the sheet has (several tall cards waiting), what gives
        // is its bottom, never the header with its close.
        GeometryReader { geo in
        VStack(spacing: 0) {
            if let key {
                agentPage(key, host: hosted(title: todo.title, note: nil, agents: sessions, menu: AnyView(taskMenu(todo, state: state)),
                                            showsLinkedTodo: false))
            } else {
                // No active agent session: show superseded/start-failure diagnostics, an answerable ask/decision,
                // or the task's actual non-agent status (only showing "Starting the agent" while starting).
                let noAgent = Self.resolveNoAgentContent(
                    todo: todo,
                    state: state,
                    view: store.views[todo.id],
                    superseded: store.supersededInfo(for: todo),
                    startFailure: store.startFailure(todo),
                    isStarting: store.isStarting(todo)
                )
                header(title: todo.title, line: nil, showsMenu: true) { TaskMark(state: state).scaledFrame(width: Theme.Size.markM) } menu: {
                    taskMenu(todo, state: state)
                }
                Divider()
                Group {
                    switch noAgent {
                    case .superseded(let superseded):
                        ScrollView {
                            VStack(alignment: .leading, spacing: Theme.Space.m) {
                                Text(superseded.text)
                                    .font(Theme.Font.secondary)
                                    .foregroundStyle(.secondary)
                                    .fixedSize(horizontal: false, vertical: true)
                                if let targetID = superseded.todoID {
                                    Button {
                                        store.openCoveringTodo(id: targetID)
                                    } label: {
                                        Label(String(localized: "View Task [To-dos Superseded]"), systemImage: Theme.Icon.open)
                                            .font(Theme.Font.secondaryStrong)
                                            .foregroundStyle(Theme.accent)
                                    }
                                    .buttonStyle(.plain)
                                    .accessibilityIdentifier("task.superseded.open.\(targetID)")
                                }
                            }
                            .padding(Theme.Space.page)
                            .frame(maxWidth: .infinity, alignment: .leading)
                        }
                        .accessibilityIdentifier("task.superseded")
                    case .startFailure(let failure):
                        ScrollView {
                            VStack(alignment: .leading, spacing: Theme.Space.m) {
                                let summary = store.startFailureSummary(todo) ?? failure
                                ReadinessCard(title: String(localized: "The agent didn't start"), detail: summary, tone: .danger,
                                              details: summary == failure ? [] : [failure])
                                if let task = store.planTask(todo) { TaskShellQuestion(todo: todo, task: task) }
                                TaskRetryButtons(todo: todo, remove: { store.askRemove(todo, pending: $removing) })
                            }
                            .padding(Theme.Space.page)
                            .frame(maxWidth: .infinity, alignment: .leading)
                        }
                    case .openAsk(let ask):
                        ScrollView {
                            TodoAskRow(
                                todo: todo,
                                ask: ask,
                                group: AppModel.shared.hub?.group ?? "",
                                open: { showTodoDetail = true },
                                showsTitle: false,
                                openedChat: { dismiss() }
                            )
                            .padding(Theme.Space.page)
                            .frame(maxWidth: .infinity, alignment: .leading)
                        }
                        .accessibilityIdentifier("task.open-ask")
                    case .starting:
                        EmptyStateView(symbol: Theme.Icon.working, title: String(localized: "Starting the agent"), message: String(localized: "Once it's up, its chat appears here."))
                            .accessibilityIdentifier("task.starting")
                    case .cancelled(let reason):
                        EmptyStateView(
                            symbol: Theme.Icon.denied,
                            title: String(localized: "Canceled"),
                            message: reason ?? String(localized: "This task was canceled. Open To-Do Details to review it."),
                            action: (String(localized: "To-Do Details"), { showTodoDetail = true }),
                            actionLook: .link
                        )
                        .accessibilityIdentifier("task.canceled")
                    case .done(let reason):
                        EmptyStateView(
                            symbol: Theme.Icon.success,
                            title: String(localized: "Done"),
                            message: reason ?? String(localized: "This task is complete. Open To-Do Details to review it."),
                            action: (String(localized: "To-Do Details"), { showTodoDetail = true }),
                            actionLook: .link
                        )
                        .accessibilityIdentifier("task.done")
                    case .waiting(let detail):
                        EmptyStateView(
                            symbol: Theme.Icon.time,
                            title: String(localized: "Task Waiting [State Names]"),
                            message: detail ?? String(localized: "This task is waiting before work continues. Open To-Do Details to inspect it."),
                            action: (String(localized: "To-Do Details"), { showTodoDetail = true }),
                            actionLook: .link
                        )
                        .accessibilityIdentifier("task.waiting")
                    case .working:
                        EmptyStateView(
                            symbol: Theme.Icon.inProgress,
                            title: String(localized: "In Progress"),
                            message: String(localized: "Work is continuing in subtasks. Open To-Do Details to inspect progress."),
                            action: (String(localized: "To-Do Details"), { showTodoDetail = true }),
                            actionLook: .link
                        )
                        .accessibilityIdentifier("task.working")
                    case .notStarted:
                        EmptyStateView(
                            symbol: Theme.Icon.todo,
                            title: String(localized: "Not started"),
                            message: String(localized: "No agent is running for this task yet. Open To-Do Details to view or start it."),
                            action: (String(localized: "To-Do Details"), { showTodoDetail = true }),
                            actionLook: .link
                        )
                        .accessibilityIdentifier("task.not-started")
                    case .noActiveAgent:
                        EmptyStateView(
                            symbol: Theme.Icon.agents,
                            title: String(localized: "No agents running"),
                            message: String(localized: "Open To-Do Details to review this task or start a new agent."),
                            action: (String(localized: "To-Do Details"), { showTodoDetail = true }),
                            actionLook: .link
                        )
                        .accessibilityIdentifier("task.no-active-agent")
                    }
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .frame(width: geo.size.width, height: geo.size.height, alignment: .top) // the sheet's height, not the page's wish
        .clipped()
        }
    }

    @ViewBuilder private func taskMenu(_ todo: TodoItem, state: TaskState) -> some View {
        Button { showTodoDetail = true } label: {
            Label("To-Do Details", systemImage: Theme.Icon.todo)
        }
        .accessibilityIdentifier("task.todo-detail")
        if state.isRemovable { TaskRemoveMenuItem(todo: todo, state: state, pending: $removing) }
    }

    /// The page's header while it has no agent's page under it (`DetailHeader`).
    private func header<Mark: View, Items: View>(title: String, line: String?, showsMenu: Bool = false,
                                                 @ViewBuilder mark: () -> Mark,
                                                 @ViewBuilder menu: () -> Items) -> some View {
        DetailHeader(title: title, showsMenu: showsMenu, mark: mark(), menu: menu()) {
            if let line { AgentMarkLine(text: line) }
        }
    }
}

extension TaskDetailSheet {
    /// What `TaskDetailSheet` shows when a task has no active Agent session (`key == nil`).
    nonisolated enum NoAgentContent: Equatable, Sendable {
        case superseded(TodoSupersededInfo)
        case startFailure(String)
        case openAsk(TodoAsk)
        case starting
        case cancelled(reason: String?)
        case done(reason: String?)
        case waiting(detail: String?)
        case working
        case notStarted
        case noActiveAgent
    }

    /// Pure routing for the no-agent branch of `TaskDetailSheet`: keeps superseded and start-failure diagnostics
    /// first, surfaces an answerable ask before empty placeholders, and limits `"Starting the agent"` to active starts.
    nonisolated static func resolveNoAgentContent(
        todo: TodoItem,
        state: TaskState,
        view: TodoSummary?,
        superseded: TodoSupersededInfo?,
        startFailure: String?,
        isStarting: Bool
    ) -> NoAgentContent {
        if let superseded {
            return .superseded(superseded)
        }
        let failure = startFailure ?? todo.agents.compactMap(\.startError).first { !$0.isEmpty }
        if let failure, !failure.isEmpty {
            return .startFailure(failure)
        }
        if todo.isCancelled || view?.reason == .canceled {
            let reason = todo.cancellationReason?.trimmingCharacters(in: .whitespacesAndNewlines)
            return .cancelled(reason: reason?.isEmpty == false ? reason : nil)
        }
        if todo.effectiveDoneAt(view: view) != nil || state == .done {
            let reason = todo.doneReason?.trimmingCharacters(in: .whitespacesAndNewlines)
            return .done(reason: reason?.isEmpty == false ? reason : nil)
        }
        if let ask = todo.openAsk {
            return .openAsk(ask)
        }
        if isStarting {
            return .starting
        }
        if state == .waiting || todo.wait != nil {
            let detail = [todo.wait?.reason, todo.wait?.waitingOn]
                .compactMap { $0?.trimmingCharacters(in: .whitespacesAndNewlines) }
                .first { !$0.isEmpty }
            return .waiting(detail: detail)
        }
        if state == .working {
            return .working
        }
        if state == .notStarted {
            return .notStarted
        }
        return .noActiveAgent
    }

    /// The agent's page under its own title, said in ⋯ to be an agent of its own.
    @ViewBuilder private func agentContent(_ key: SessionKey) -> some View {
        let session = AppModel.shared.session(key)
        GeometryReader { geo in
        VStack(spacing: 0) {
            if session != nil {
                agentPage(key, host: hosted(title: nil, note: Self.agentNote, agents: [], menu: nil))
            } else {
                header(title: String(localized: "Agent"), line: Self.agentNote) { EmptyView() } menu: { EmptyView() }
                Divider()
                EmptyStateView(symbol: Theme.Icon.agents, title: String(localized: "This agent is gone"), message: String(localized: "It may have been closed."))
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .frame(width: geo.size.width, height: geo.size.height, alignment: .top)
        .clipped()
        }
    }

    /// What the agent's page takes from the sheet for its header (`HostedChat`).
    private func hosted(title: String?, note: String?, agents: [Session], menu: AnyView?, showsLinkedTodo: Bool = true) -> HostedChat {
        HostedChat(title: title, note: note, closes: !pushed, leave: { dismiss() }, agents: agents,
                   select: { picked = $0 }, menu: menu, showsLinkedTodo: showsLinkedTodo,
                   openInAgents: { key in
                       // The sheet (or the pushed page) goes, and the Agents page opens on the agent.
                       TaskNavigationRouter.shared.clearDetail()
                       AppModel.shared.open(key)
                   },
                   expand: pushed ? nil : { TaskNavigationRouter.shared.expand($0) })
    }

    /// The agent's own page (the Agents page's chat), its header the sheet's. Pushed, it is the detail column's page
    /// as it is beside the Agents list (`SplitDetail`): the tab bar stays, and its leading button goes back.
    @ViewBuilder private func agentPage(_ key: SessionKey, host: HostedChat) -> some View {
        if pushed {
            ChatView(key: key, style: .dev).id(key)
                .environment(\.splitDetail, SplitDetail(isFirstPage: true))
                .environment(\.hostedChat, host)
        } else {
            ChatView(key: key, style: .dev).id(key)
                .environment(\.hostedChat, host)
        }
    }
}

/// The Agents mark and a line after it, tight: what says an agent is no task's on the board and in its sheet.
private struct AgentMarkLine: View {
    var text: String

    var body: some View {
        HStack(spacing: Theme.Space.xs) {
            ThemedIcon(Theme.Icon.agents)
            Text(text).lineLimit(1)
        }
        .font(Theme.Font.caption)
        .foregroundStyle(.secondary)
    }
}

/// All: the conversation's tasks by where they are — waiting for the user, going on, done, stopped.
struct TaskBoardSheet: View {
    var conversation: String
    /// The conversation's session key, so multi-manager hubs scope tasks and agents to the viewed conversation's
    /// manager rather than the global switcher pick.
    var key: SessionKey? = nil
    /// The manager this conversation was opened for before its session is listed (`ChatView.itemManager`).
    var itemManager: String? = nil
    @State private var removing: TodoItem?
    @Environment(\.dismiss) private var dismiss
    private var store: TasksStore { .shared }

    @MainActor static func boardContent(
        conversation: String,
        key: SessionKey? = nil,
        itemManager: String? = nil,
        store: TasksStore = .shared,
        model: AppModel = .shared
    ) -> (rows: [(todo: TodoItem, state: TaskState)], agents: [DockAgent]) {
        let shown = model.assistantShown(for: key, itemManager: itemManager)
        let rows = store.tasks(of: conversation, shown: shown).map { (todo: $0, state: store.state($0)) }
        let agents = store.agents(of: conversation, shown: shown, model: model)
        return (rows, agents)
    }

    var body: some View {
        NavigationStack {
            let board = Self.boardContent(conversation: conversation, key: key, itemManager: itemManager, store: store)
            let rows = board.rows
            let agents = board.agents
            List {
                if rows.isEmpty && agents.isEmpty {
                    EmptyStateView(symbol: Theme.Icon.todo, title: String(localized: "No tasks yet"), message: String(localized: "Tell Persona what needs doing in a chat, and it'll turn it into a task."))
                        .listRowBackground(Color.clear)
                }
                section(StateName.needsYou.text, rows.filter { $0.state == .needsYou }, agents: agents.filter(\.isWaiting))
                section(StateName.working.text, rows.filter { $0.state == .working || $0.state == .waiting || $0.state == .notStarted }, agents: agents.filter { !$0.isWaiting })
                section(StateName.unread.text, rows.filter { $0.state == .unread })
                section(StateName.followUp.text, rows.filter { $0.state == .followup })
                section(String(localized: "Done [Task Sheets f28461]"), rows.filter { $0.state == .done })
                section(String(localized: "Didn't Start"), rows.filter { $0.state == .failed })
            }
            .themedGroupedPage()
            .navigationTitle("Tasks")
            .navigationBarTitleDisplayMode(.inline)
            .pageToolbar {
                SheetClose(id: "tasks-board-close") { dismiss() }
            }
        }
        .confirmTaskRemoval($removing)
        .presentationDetents([.large])
        .presentationDragIndicator(.visible)
    }

    /// A section's tasks, then (in the main conversation) the agents no task stands for in the same state.
    @ViewBuilder private func section(_ title: String, _ rows: [(todo: TodoItem, state: TaskState)], agents: [DockAgent] = []) -> some View {
        if !rows.isEmpty || !agents.isEmpty {
            Section {
                ForEach(rows, id: \.todo.id) { row in
                    if let ask = row.todo.openAsk {
                        TodoAskRow(todo: row.todo, ask: ask, group: AppModel.shared.hub?.group ?? "", open: {
                            TaskNavigationRouter.shared.deferTaskAfterBoard(row.todo.id)
                        }, openedChat: { TaskNavigationRouter.shared.closeBoard() })
                    } else {
                        Button {
                            TaskNavigationRouter.shared.openAfterBoard = row.todo.id // opened once the board is down (one sheet at a time)
                            TaskNavigationRouter.shared.showBoard = false
                        } label: {
                            HStack(spacing: Theme.Space.m) {
                                TaskMark(state: row.state).scaledFrame(width: Theme.Size.markM)
                                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                    Text(row.todo.title).font(Theme.Font.body).lineLimit(1)
                                    Text(subtitle(row.todo)).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                                }
                                Spacer(minLength: Theme.Space.s)
                                ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
                            }
                            .contentShape(.rect)
                        }
                        .buttonStyle(.plain)
                        // The Agents page's Close, for a task: swiped from the trailing edge, only when nothing of it runs.
                        .swipeActions(edge: .trailing) {
                            if row.state.isRemovable {
                                Button { store.askRemove(row.todo, pending: $removing) } label: {
                                    Label("Remove [Task Sheets 6135d4]", systemImage: Theme.Icon.delete)
                                }
                                .tint(Theme.danger)
                            }
                        }
                        .contextMenu { TaskRemoveMenuItem(todo: row.todo, state: row.state, pending: $removing) }
                    }
                }
                ForEach(agents) { agent in agentRow(agent) }
            } header: {
                Text("\(title) · \(rows.count + agents.count)")
            }
        }
    }

    private func agentRow(_ agent: DockAgent) -> some View {
        Button {
            TaskNavigationRouter.shared.openAgentAfterBoard = agent.key // opened once the board is down (one sheet at a time)
            TaskNavigationRouter.shared.showBoard = false
        } label: {
            HStack(spacing: Theme.Space.m) {
                StatusDot(state: agent.state, size: Theme.Size.dotL).scaledFrame(width: Theme.Size.markM)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(agent.title).font(Theme.Font.body).lineLimit(1)
                    AgentMarkLine(text: agentSubtitle(agent))
                }
                Spacer(minLength: Theme.Space.s)
                ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
            }
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("task-board.agent")
    }

    /// Where the agent is and what it said last, like a task's line: machine · project · agent · last words; while it
    /// waits for the user, what it asks instead (#3998).
    private func agentSubtitle(_ agent: DockAgent) -> String {
        let model = AppModel.shared
        let session = model.session(agent.key)
        let asks = session?.state == .needsYou ? TaskAsk.line(model.pendingInteractions.filter { $0.sessionKey == agent.key }) : nil
        let last = asks ?? session?.lastText?.trimmingCharacters(in: .whitespacesAndNewlines)
        return [model.machine(agent.key.machineRef)?.name ?? agent.key.machineID, session?.folderName, session?.agentLabel, last]
            .compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · ")
    }

    private func subtitle(_ todo: TodoItem) -> String {
        if let superseded = store.supersededInfo(for: todo) { return superseded.text }
        let lead = store.leadSession(todo)
        let place = TaskPlace.line(todo, lead: lead)
        if let failure = store.startFailure(todo) { return place.isEmpty ? failure : place + " · " + failure }
        // Waiting for the user: what it asks (#3998), before its last words.
        if store.state(todo) == .needsYou, let asks = TaskAsk.line(store.interactions(todo)) {
            return place.isEmpty ? asks : place + " · " + asks
        }
        // Nobody is working on it (#3618): the hub's finding first, where the line is not cut, then where it ran.
        if store.state(todo) != .needsYou, let nobody = todo.orphanedLine {
            return place.isEmpty ? nobody : nobody + " · " + place
        }
        guard let now = TaskNow(lead: lead, working: store.state(todo) == .working) else { return place }
        return place + " · " + now.text
    }
}
