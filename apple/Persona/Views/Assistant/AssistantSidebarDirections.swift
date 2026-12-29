import SwiftUI

extension View {
    /// Center the drawer's trailing marks in the same column as the separately tappable direction toggle.
    func sidebarTrailingSlot(_ enabled: Bool = true) -> some View {
        padding(.trailing, enabled ? Theme.Space.s : 0)
            .scaledFrame(minWidth: enabled ? Theme.Size.tapTarget : nil)
    }
}

// Direction rows (#4331, #4352, docs/apple/sidebar.md "Directions, pinned chats, and sidebar tag groups").
// A direction’s conversation row gets a chevron for open to-dos or visible filed sessions.
// It expands to show open to-dos and their states. Each to-do expands to Agents, and each Agent to sub-Agents.
// The hub supplies the tree and counts (`AppModel.directionTree`). AssistantSidebar.swift places these rows.
// Main Chat represents the secretary group.
// Ordinary pinned conversations (#31269) are not directions: when the sidebar conversation tree is enabled, they use
// `home == .conversation` like other ordinary chats and never enter `DirectionFiledRows`.
// With the hub's `direction_sessions` (#11516) the open row also lists the live sessions filed there, then All ›,
// which opens the page of everything under it (DirectionPage.swift).

/// One direction under Pinned: `head` (the leader conversation's own row, counts included) with a chevron on the
/// right when it has open to-dos or (with `direction_sessions`) live filed sessions, and while open those rows. Folded
/// at first; this device remembers it per direction. Without a tree (an older hub, another manager's page, or before it
/// is read) or without expandable rows, only `head`, as the sidebar drew it before.
struct AssistantSidebarDirection<Head: View>: View {
    enum Home { case pinned, main, conversation }

    var direction: DirectionTree.Direction?
    var home: Home
    /// The direction's name as its row says it, for VoiceOver.
    var name: String
    var isShell: Bool
    var onOpenAgent: (SessionKey) -> Void
    var onOpenChat: ((SessionKey) -> Void)?
    /// Whether the head is the open conversation, and the fill the sidebar marks that with.
    var selected: Bool
    var selectedFill: Color
    /// The head row, told whether to draw its own selected and hover shade: not while the chevron sits beside it,
    /// where this view draws one shade across both.
    var head: (Bool) -> Head
    /// The leader conversation: All › opens the page over it (#11516).
    var lead: SessionKey?
    /// Whether the direction header row may be dragged to reorder within Directions (#26887).
    var canMove = false
    /// The Main row in the wide sidebar is fixed above its list. Its children can scroll separately when they overflow.
    var fixedHeader: Bool
    /// Regular-width expanded Duo / iPad sidebar tree style (aligned with Web `SidebarTree.tsx`):
    /// leading fold chevron, `[☑] title + [💬] chat shortcut + state word` on single-agent pinned tasks, and
    /// main-canvas navigation (no modal `.sheet`). Strictly false on compact / outer cover screens.
    var regularTreeStyle = false
    var activeTodoID: String? = nil
    var activeAgentKey: SessionKey? = nil
    var onOpenTodo: ((String, String?) -> Void)? = nil
    var onOpenTaskAgent: ((SessionKey, String, String, String?) -> Void)? = nil
    @Environment(AppModel.self) private var model
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @StoredValue private var open: Bool
    @State private var openTasks: Set<String> = []
    @State private var openAgents: Set<String> = []
    @State private var shownTodo: TodoDetailRoute?

    init(direction: DirectionTree.Direction?, id: String, name: String, isShell: Bool, openAgent: @escaping (SessionKey) -> Void,
         selected: Bool = false, selectedFill: Color = .clear, lead: SessionKey? = nil, canMove: Bool = false,
         home: Home = .pinned, openChat: ((SessionKey) -> Void)? = nil, fixedHeader: Bool = false,
         regularTreeStyle: Bool = false, activeTodoID: String? = nil, activeAgentKey: SessionKey? = nil,
         openTodo: ((String, String?) -> Void)? = nil,
         openTaskAgent: ((SessionKey, String, String, String?) -> Void)? = nil,
         @ViewBuilder head: @escaping (_ drawsShade: Bool) -> Head) {
        self.direction = direction
        self.name = name
        self.isShell = isShell
        self.onOpenAgent = openAgent
        self.onOpenChat = openChat
        self.selected = selected
        self.selectedFill = selectedFill
        self.lead = lead
        self.canMove = canMove
        self.home = home
        self.fixedHeader = fixedHeader
        self.regularTreeStyle = regularTreeStyle
        self.activeTodoID = activeTodoID
        self.activeAgentKey = activeAgentKey
        self.onOpenTodo = openTodo
        self.onOpenTaskAgent = openTaskAgent
        self.head = head
        _open = StoredValue(wrappedValue: false, Self.foldKey(id))
    }

    /// Where this device keeps whether a direction is open.
    nonisolated static func foldKey(_ id: String) -> String { "assistant.direction.open." + id }

    /// Whether a pinned direction row has expandable children (open to-dos, or live filed sessions when
    /// `direction_sessions` is active). Kept pure so callers and tests share one rule.
    static func showsDisclosure(
        _ direction: DirectionTree.Direction?,
        showsFiled: Bool,
        liveFiledRows: [DirectionFilings.Row]
    ) -> Bool {
        guard let direction else { return false }
        return !direction.tasks.isEmpty || (showsFiled && !liveFiledRows.isEmpty)
    }

    /// Whether a pinned direction row should render its expanded children: only when it still has disclosure content
    /// and is open, so an earlier persisted `open == true` never leaves an empty expansion behind.
    static func showsChildren(
        _ direction: DirectionTree.Direction?,
        open: Bool,
        showsFiled: Bool,
        liveFiledRows: [DirectionFilings.Row]
    ) -> Bool {
        open && showsDisclosure(direction, showsFiled: showsFiled, liveFiledRows: liveFiledRows)
    }

    /// Live filed rows for `direction` when `home == .pinned` and `direction_sessions` is active. Reading
    /// `filedLive(direction.id)` here scopes observation to this direction's own `FiledBox` (P5), never the sidebar.
    private func pinnedFilingState(_ direction: DirectionTree.Direction) -> (shows: Bool, rows: [DirectionFilings.Row]) {
        let filings = DirectionFilings.shared
        let shows = filings.shows(model)
        guard shows else { return (false, []) }
        let rows = filings.rows(filings.filedLive(direction.id), in: direction.id, group: model.hub?.group ?? "",
                                live: true)
        return (true, rows)
    }

    /// Whether this direction currently holds the active main-canvas to-do or Agent chat (keeps it unfolded at regular width).
    private func holdsActiveItem(_ direction: DirectionTree.Direction) -> Bool {
        guard regularTreeStyle else { return false }
        if let activeTodoID, direction.tasks.contains(where: { $0.id == activeTodoID }) { return true }
        if let activeAgentKey {
            for task in direction.tasks {
                if task.agentLines().contains(where: { model.inHub($0.node.key(group: "")) == activeAgentKey }) {
                    return true
                }
            }
            if direction.sessions.contains(where: { model.inHub($0.key(group: "")) == activeAgentKey }) {
                return true
            }
        }
        return false
    }

    var body: some View {
        let pinnedState = home == .pinned ? direction.map(pinnedFilingState) : nil
        let discloses: Bool = {
            if let direction, let pinnedState {
                return Self.showsDisclosure(direction, showsFiled: pinnedState.shows, liveFiledRows: pinnedState.rows)
            }
            return direction != nil
        }()
        let isExpanded = open
        // The one card presenter for every to-do row below: on the head, which stays while the tree replaces the
        // to-dos (one accepted or closed leaves it) or the direction folds, so an open card is not torn down under
        // the owner. At regular width (`onOpenTodo != nil`), to-dos open directly in the main canvas instead of a sheet.
        headRow(discloses: discloses, expanded: isExpanded)
            .moveDisabled(!canMove)
            .sheet(item: $shownTodo) { r in
                NavigationStack {
                    TodoDetailView(todoID: r.id).sheetDone { shownTodo = nil }
                }
            }
            .onAppear {
                if let direction, holdsActiveItem(direction), !open { open = true }
            }
            .onChange(of: activeTodoID) { _, _ in
                if let direction, holdsActiveItem(direction), !open { open = true }
            }
            .onChange(of: activeAgentKey) { _, key in
                guard regularTreeStyle, let direction else { return }
                if holdsActiveItem(direction), !open { open = true }
                guard let key else { return }
                for task in direction.tasks where SidebarConversationTaskPresentation.hasMultipleEffectiveAgents(task) {
                    let primary = SidebarConversationTaskPresentation.primaryAgent(task) {
                        model.session(model.inHub($0.key(group: "")))
                    }
                    let primaryKey = primary.map { model.inHub($0.key(group: "")) }
                    if primaryKey != key,
                       SidebarConversationTaskPresentation.effectiveAgentLines(task).contains(where: {
                           model.inHub($0.node.key(group: "")) == key
                       }) {
                        openTasks.insert(task.id)
                    }
                }
            }
        if let direction, isExpanded, discloses {
            if let pinnedState {
                DirectionFiledRows(direction: direction, name: name, inset: taskInset, lead: lead,
                                   shows: pinnedState.shows, rows: pinnedState.rows,
                                   activeAgentKey: regularTreeStyle ? activeAgentKey : nil,
                                   openAgent: onOpenAgent) {
                    taskRows(direction.tasks, directionID: direction.id)
                }
                .moveDisabled(true)
            } else if fixedHeader {
                ViewThatFits(in: .vertical) {
                    VStack(spacing: 0) { conversationChildren(direction) }
                    ScrollView {
                        LazyVStack(spacing: 0) { conversationChildren(direction) }
                    }
                }
                .frame(maxHeight: Theme.Size.box240)
            } else {
                conversationChildren(direction).moveDisabled(true)
            }
        }
    }

    private func conversationChildren(_ direction: DirectionTree.Direction) -> some View {
        Group {
            taskRows(direction.tasks, directionID: direction.id)
            ForEach(SidebarConversationTaskPresentation.looseAgents(direction)) { agent in
                let node = DirectionTree.AgentNode(machineID: agent.machineID, sessionID: agent.sessionID,
                                                  title: agent.title, state: agent.state)
                DirectionAgentRow(line: .init(node: node, depth: 0), inset: taskInset, unfolded: false,
                                  selected: regularTreeStyle && activeAgentKey == model.inHub(node.key(group: "")),
                                  toggle: {}, open: agent.assistant == true ? onOpenChat ?? onOpenAgent : onOpenAgent)
            }
        }
    }

    /// Opens a direction to-do in the main canvas at regular width (`onOpenTodo`), or as a modal `.sheet` on compact.
    private func openTask(_ task: DirectionTree.TaskNode, directionID: String?) {
        if let onOpenTodo {
            onOpenTodo(task.id, directionID)
        } else {
            shownTodo = TodoDetailRoute(id: task.id)
        }
    }

    @ViewBuilder private func taskRows(_ tasks: [DirectionTree.TaskNode], directionID: String?) -> some View {
        ForEach(tasks) { task in
            if regularTreeStyle {
                let primary = SidebarConversationTaskPresentation.primaryAgent(task) {
                    model.session(model.inHub($0.key(group: "")))
                }
                let primaryKey = primary.map { model.inHub($0.key(group: "")) }
                let canUnfold = SidebarConversationTaskPresentation.hasMultipleEffectiveAgents(task)
                let isTaskExpanded = openTasks.contains(task.id)
                DirectionTaskRow(
                    task: task,
                    inset: taskInset,
                    unfolded: isTaskExpanded,
                    regularTreeStyle: true,
                    canUnfold: canUnfold,
                    selected: activeTodoID == task.id,
                    singleAgentSelected: primaryKey != nil && activeAgentKey == primaryKey,
                    toggle: { openTasks.formSymmetricDifference([task.id]) },
                    open: { openTask(task, directionID: directionID) },
                    openSingleAgent: primaryKey.map { key in
                        {
                            if let onOpenTaskAgent {
                                onOpenTaskAgent(key, task.id, task.displayTitle, directionID)
                            } else {
                                onOpenAgent(key)
                            }
                        }
                    }
                )
                if canUnfold, isTaskExpanded {
                    ForEach(SidebarConversationTaskPresentation.effectiveAgentLines(task, opened: openAgents)) { line in
                        let lineKey = model.inHub(line.node.key(group: ""))
                        DirectionAgentRow(line: line, inset: taskInset, unfolded: openAgents.contains(line.id),
                                          selected: activeAgentKey == lineKey,
                                          toggle: { openAgents.formSymmetricDifference([line.id]) },
                                          open: { key in
                                              if let onOpenTaskAgent {
                                                  onOpenTaskAgent(key, task.id, task.displayTitle, directionID)
                                              } else {
                                                  onOpenAgent(key)
                                              }
                                          })
                    }
                }
            } else {
                let shortcut = home == .pinned ? nil : SidebarConversationTaskPresentation.singleAgent(task)
                let shortcutKey = shortcut.map { model.inHub($0.key(group: "")) }
                if home == .conversation, let shortcut {
                    DirectionAgentRow(line: .init(node: shortcut, depth: 0), inset: taskInset, unfolded: false,
                                      selected: false,
                                      toggle: {}, open: onOpenAgent, backingTask: task,
                                      onOpenTask: { openTask(task, directionID: directionID) })
                } else {
                    let isTaskExpanded = openTasks.contains(task.id)
                    DirectionTaskRow(
                        task: task,
                        inset: taskInset,
                        unfolded: isTaskExpanded,
                        regularTreeStyle: false,
                        selected: false,
                        singleAgentSelected: false,
                        toggle: { openTasks.formSymmetricDifference([task.id]) },
                        open: { openTask(task, directionID: directionID) },
                        openSingleAgent: shortcutKey.map { key in { onOpenAgent(key) } }
                    )
                    if shortcut == nil, isTaskExpanded {
                        ForEach(task.agentLines(opened: openAgents)) { line in
                            DirectionAgentRow(line: line, inset: taskInset, unfolded: openAgents.contains(line.id),
                                              selected: false,
                                              toggle: { openAgents.formSymmetricDifference([line.id]) },
                                              open: onOpenAgent)
                        }
                    }
                }
            }
        }
    }

    /// The head, and when this row discloses its chevron beside it, not inside it: the head keeps its own tap (the
    /// conversation), menu, swipe and counts. The selected and hover shade then spans both, as wide as every other
    /// row's. Without expandable content, `head(true)` draws its own shade across the full row.
    @ViewBuilder private func headRow(discloses: Bool, expanded: Bool) -> some View {
        if let direction, discloses {
            if regularTreeStyle && home == .pinned {
                HStack(spacing: Theme.Space.xxs) {
                    leadingToggle(direction, expanded: expanded)
                    head(false)
                }
                .background {
                    if selected {
                        RoundedRectangle(cornerRadius: Theme.Sidebar.radius, style: .continuous).fill(selectedFill)
                    }
                }
            } else {
                head(false)
                    .safeAreaInset(edge: .trailing, spacing: 0) { toggle(direction, expanded: expanded) }
                    .background {
                        if selected {
                            RoundedRectangle(cornerRadius: Theme.Sidebar.radius, style: .continuous).fill(selectedFill)
                        }
                    }
            }
        } else {
            head(true)
        }
    }

    /// Leading fold chevron for regular-width pinned direction rows (aligned with Web `SidebarDirectionRow`).
    private func leadingToggle(_ direction: DirectionTree.Direction, expanded: Bool) -> some View {
        Button {
            withAnimation(reduceMotion ? nil : Theme.Motion.state) { open.toggle() }
        } label: {
            DisclosureChevron(open: expanded)
                .font(Theme.Font.labelStrong).foregroundStyle(.secondary)
                .scaledFrame(width: Theme.Size.wellXS, height: Theme.Sidebar.row)
                .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .padding(.leading, Theme.Space.s)
        .accessibilityLabel([name, direction.counts.label ?? ""].filter { !$0.isEmpty }
            .joined(separator: String(localized: ", ", comment: "Separator between the parts of a VoiceOver label")))
        .accessibilityValue(expanded ? String(localized: "Expanded") : String(localized: "Collapsed [Assistant Sidebar e64447]"))
        .accessibilityIdentifier("sidebar-direction-toggle")
    }

    /// The row's right end: the chevron that folds the direction (the counts stay in the head, as #4331 drew them).
    private func toggle(_ direction: DirectionTree.Direction, expanded: Bool) -> some View {
        Button {
            withAnimation(reduceMotion ? nil : Theme.Motion.state) { open.toggle() }
        } label: {
            // The head opens the direction's conversation: its fold is the in-place ⌄ / ⌃ (3.10.1).
            DisclosureChevron(open: expanded, style: .besideNavigation)
                .font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
                .sidebarTrailingSlot()
                .padding(.vertical, Theme.Sidebar.rowPadding)
                .scaledFrame(minHeight: Theme.Sidebar.row)
                .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .layoutPriority(1)
        .accessibilityLabel([name, direction.counts.label ?? ""].filter { !$0.isEmpty }
            .joined(separator: String(localized: ", ", comment: "Separator between the parts of a VoiceOver label")))
        .accessibilityValue(expanded ? String(localized: "Expanded") : String(localized: "Collapsed [Assistant Sidebar e64447]"))
        .accessibilityIdentifier(home == .pinned ? "sidebar-direction-toggle" : "sidebar-conversation-tree-toggle")
    }

    /// Set in from the direction's row as Auto Chats' sources are.
    private var taskInset: CGFloat {
        if regularTreeStyle && home == .pinned { return Theme.Space.xxl }
        return isShell ? Theme.Space.xl : Theme.Space.m + Theme.Sidebar.mark + Theme.Space.m
    }
}

/// A to-do of a direction under its sidebar row (#4352), and on the page's In Progress (#11516): its title and its
/// state; a tap opens its card. Its Agents fold out from the chevron on the right.
struct DirectionTaskRow: View {
    let task: DirectionTree.TaskNode
    /// How far its words are set in.
    var inset: CGFloat
    var unfolded: Bool
    var regularTreeStyle: Bool = false
    /// Overrides whether the leading disclosure chevron is shown in `regularTreeStyle` (so multi-agent to-dos can
    /// expose both a one-tap `[💬]` button for the primary active agent and a leading `>` to inspect other agents).
    var canUnfold: Bool? = nil
    var selected: Bool = false
    var singleAgentSelected: Bool = false
    var toggle: () -> Void
    var open: () -> Void
    var openSingleAgent: (() -> Void)? = nil

    var body: some View {
        if regularTreeStyle {
            regularBody
        } else {
            compactBody
        }
    }

    /// Regular-width Web-aligned layout (`SidebarTree.tsx` `TreeTodoRows`):
    /// `[▸?] [☑] Title   [💬]   State` with crisp aligned trailing status column and highlight states.
    private var regularBody: some View {
        let title = task.displayTitle
        let stateInfo = DirectionTreeRegularPresentation.stateDisplay(for: task)
        let unfolds = canUnfold ?? (openSingleAgent == nil && !task.agents.isEmpty)
        return HStack(spacing: Theme.Space.xs) {
            if unfolds {
                Button {
                    withAnimation(Theme.Motion.state) { toggle() }
                } label: {
                    DisclosureChevron(open: unfolded)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(.secondary)
                        .scaledFrame(width: Theme.Space.l, height: Theme.Sidebar.row)
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityLabel(String(localized: "Agents of \(title)"))
                .accessibilityValue(unfolded ? String(localized: "Expanded") : String(localized: "Collapsed [Assistant Sidebar e64447]"))
                .accessibilityIdentifier("sidebar-direction-task-toggle")
            }
            Button(action: open) {
                HStack(spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.todo)
                        .font(Theme.Font.caption)
                        .foregroundStyle((selected || singleAgentSelected) ? Theme.accent : .secondary)
                    Text(title)
                        .font((selected || singleAgentSelected) ? Theme.Font.secondaryMedium : Theme.Font.secondary)
                        .foregroundStyle(Color.primary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.vertical, Theme.Sidebar.rowPadding)
                .scaledFrame(minHeight: Theme.Sidebar.row)
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityLabel([title, stateInfo.text]
                .joined(separator: String(localized: ", ", comment: "Separator between the parts of a VoiceOver label")))
            .accessibilityHint(String(localized: "View to-do details"))
            .accessibilityAddTraits((selected || singleAgentSelected) ? .isSelected : [])
            .accessibilityIdentifier("sidebar-direction-task")

            if let openSingleAgent {
                Button(action: openSingleAgent) {
                    ThemedIcon(Theme.Icon.conversation)
                        .font(Theme.Font.caption)
                        .foregroundStyle(singleAgentSelected ? Theme.accent : .secondary)
                        .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                        .background {
                            if singleAgentSelected {
                                RoundedRectangle(cornerRadius: Theme.Radius.badge, style: .continuous)
                                    .fill(Theme.accentTint)
                            }
                        }
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityLabel(String(localized: "sidebar.taskTree.openAgent", defaultValue: "Open Agent for \(title)"))
                .accessibilityAddTraits(singleAgentSelected ? .isSelected : [])
                .accessibilityIdentifier("sidebar-conversation-task-agent")
            } else if task.agents.count > 1 {
                Text("\(task.agents.count)")
                    .font(Theme.Font.label)
                    .monospacedDigit()
                    .foregroundStyle(.tertiary)
                    .padding(.horizontal, Theme.Space.xs)
            }

            Text(stateInfo.text)
                .font(Theme.Font.caption)
                .foregroundStyle(stateInfo.tone)
                .lineLimit(1)
                .fixedSize(horizontal: true, vertical: false)
                .scaledFrame(minWidth: Theme.Size.box56, alignment: .trailing)
        }
        .padding(.leading, unfolds ? max(Theme.Space.s, inset - Theme.Space.l) : inset)
        .padding(.trailing, Theme.Space.m)
        .background {
            if selected || singleAgentSelected {
                SidebarSelectedShade()
            }
        }
    }

    private var compactBody: some View {
        let title = task.displayTitle
        return HStack(spacing: Theme.Space.xs) {
            Button(action: open) {
                HStack(spacing: Theme.Space.s) {
                    Text(title).font(Theme.Font.secondary).foregroundStyle(Color.primary).lineLimit(1)
                    Spacer(minLength: Theme.Space.xs)
                    DirectionTaskStateWord(state: task.state)
                }
                .padding(.leading, inset)
                .padding(.vertical, Theme.Sidebar.rowPadding)
                .scaledFrame(minHeight: Theme.Sidebar.row)
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityLabel([title, task.state.text]
                .joined(separator: String(localized: ", ", comment: "Separator between the parts of a VoiceOver label")))
            .accessibilityHint(String(localized: "View to-do details"))
            .accessibilityIdentifier("sidebar-direction-task")
            if let openSingleAgent {
                DirectionTreeLink(symbol: Theme.Icon.conversation,
                                  label: String(localized: "sidebar.taskTree.openAgent", defaultValue: "Open Agent for \(title)"),
                                  id: "sidebar-conversation-task-agent", open: openSingleAgent)
            } else if task.agents.isEmpty {
                Color.clear.scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.dot).accessibilityHidden(true)
            } else {
                DirectionFoldButton(unfolded: unfolded, label: String(localized: "Agents of \(title)"),
                                    id: "sidebar-direction-task-toggle", toggle: toggle)
            }
        }
        .padding(.trailing, Theme.Space.m)
    }
}

/// An Agent of a to-do (or a sub-Agent, a level further in) under a direction's sidebar row, and on the page's In
/// Progress: its live state, its title; a tap opens its session. Its own view, so only it follows its session (P5).
struct DirectionAgentRow: View {
    @Environment(AppModel.self) private var model
    let line: DirectionTree.AgentLine
    var inset: CGFloat
    var unfolded: Bool
    var selected: Bool = false
    var toggle: () -> Void
    var open: (SessionKey) -> Void
    var backingTask: DirectionTree.TaskNode? = nil
    var onOpenTask: (() -> Void)? = nil

    var body: some View {
        let key = model.inHub(SessionKey(machineID: line.node.machineID, sessionID: line.node.sessionID))
        let session = model.session(key)
        let state = backingTask?.state == .needsYou ? AgentState.needsYou : session?.state ?? line.node.agentState
        let title = !line.node.title.isEmpty ? line.node.title
            : session?.displayTitle ?? (line.node.agent.isEmpty ? String(localized: "Agent") : line.node.agent)
        return HStack(spacing: Theme.Space.xs) {
            Button {
                open(key)
            } label: {
                DirectionSessionLine(state: state, title: title, word: state.label, tone: state.tone.text)
                    .padding(.leading, inset + (backingTask == nil ? Theme.Space.l * CGFloat(line.depth + 1) : 0))
                    .padding(.vertical, Theme.Sidebar.rowPadding)
                    .scaledFrame(minHeight: Theme.Sidebar.row)
                    .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityElement(children: .ignore)
            .accessibilityLabel([title, state.label]
                .joined(separator: String(localized: ", ", comment: "Separator between the parts of a VoiceOver label")))
            .accessibilityAddTraits(selected ? [.isButton, .isSelected] : .isButton)
            .accessibilityAction { open(key) }
            .accessibilityIdentifier("sidebar-direction-agent")
            if let onOpenTask {
                DirectionTreeLink(symbol: Theme.Icon.todo, label: String(localized: "View to-do details"),
                                  id: "sidebar-conversation-agent-task", open: onOpenTask)
            } else if line.hasChildren {
                DirectionFoldButton(unfolded: unfolded, label: String(localized: "Subagents of \(title)"),
                                    id: "sidebar-direction-agent-toggle", toggle: toggle)
            } else {
                Color.clear.scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.dot).accessibilityHidden(true)
            }
        }
        .padding(.trailing, Theme.Space.m)
        .background {
            if selected {
                SidebarSelectedShade()
            }
        }
    }
}

private struct DirectionTreeLink: View {
    var symbol: String
    var label: String
    var id: String
    var open: () -> Void

    var body: some View {
        Button(action: open) {
            ThemedIcon(symbol).font(Theme.Font.labelStrong).foregroundStyle(.secondary)
                .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Sidebar.row)
                .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(label)
        .accessibilityIdentifier(id)
    }
}

/// What a session's row under a direction says (an Agent of a to-do, a filed session): its state's dot, its title,
/// and its state in words, not the dot's color alone (HIG-040).
struct DirectionSessionLine: View {
    var state: AgentState
    var title: String
    var word: String?
    var tone: Color

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            StatusDot(state: state)
            Text(title).font(Theme.Font.secondary).foregroundStyle(Color.primary).lineLimit(1)
            Spacer(minLength: Theme.Space.xs)
            if let word {
                Text(word).font(Theme.Font.caption).foregroundStyle(tone).lineLimit(1)
            }
        }
    }
}

/// A chevron that folds what is under a row, with a 44 pt target, spoken as what it folds (a to-do's Agents, an
/// Agent's subagents: not the row's bare title, which its open button already says) and expanded / collapsed.
struct DirectionFoldButton: View {
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    var unfolded: Bool
    var label: String
    var id: String
    var toggle: () -> Void

    var body: some View {
        Button {
            withAnimation(reduceMotion ? nil : Theme.Motion.state) { toggle() }
        } label: {
            DisclosureChevron(open: unfolded, style: .besideNavigation)
                .font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
                .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Sidebar.row)
                .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(label)
        .accessibilityValue(unfolded ? String(localized: "Expanded") : String(localized: "Collapsed [Assistant Sidebar e64447]"))
        .accessibilityIdentifier(id)
    }
}

/// Keep the conversation's name readable when the breakdown cannot fit. The containing button speaks every count.
struct SidebarConversationAttention: View {
    let counts: DirectionTree.Counts
    let label: String

    var body: some View {
        ViewThatFits(in: .horizontal) {
            Text(label).font(Theme.Font.label.monospacedDigit()).foregroundStyle(.secondary).fixedSize()
            CountBadge(count: SidebarConversationTaskPresentation.attentionTotal(counts),
                       look: counts.needsYou > 0 ? .needs : .neutral)
        }
        .accessibilityHidden(true)
    }
}

nonisolated enum SidebarConversationTaskPresentation {
    private struct RequestID: Hashable {
        let manager: String
        let id: String
    }

    static func hasChildren(_ node: DirectionTree.Direction) -> Bool {
        !node.tasks.isEmpty || !node.sessions.isEmpty
    }

    /// Whether `sessionID` is an in-session subagent (`<parent>@<agent>`, aligned with Web `splitSubagentLink`).
    /// In-session subagents render as cards inside their parent chat rather than standalone rows in the direction tree.
    static func isInSessionSubagent(_ sessionID: String) -> Bool {
        guard let at = sessionID.firstIndex(of: "@") else { return false }
        return at > sessionID.startIndex && sessionID.index(after: at) < sessionID.endIndex
    }

    /// Prunes in-session `<parent>@<agent>` subagents (and their subtrees) from `nodes`, matching Web `directionAgentNodes`.
    static func effectiveAgentNodes(_ nodes: [DirectionTree.AgentNode]) -> [DirectionTree.AgentNode] {
        var out: [DirectionTree.AgentNode] = []
        for node in nodes {
            if isInSessionSubagent(node.sessionID) { continue }
            var copy = node
            copy.children = effectiveAgentNodes(node.children)
            out.append(copy)
        }
        return out
    }

    /// Flattened effective independent Agent lines (excluding `<parent>@<agent>` in-session subagents).
    static func effectiveAgentLines(_ task: DirectionTree.TaskNode, opened: Set<String>? = nil) -> [DirectionTree.AgentLine] {
        let pruned = effectiveAgentNodes(task.agents)
        var out: [DirectionTree.AgentLine] = []
        var seen: Set<String> = []
        func walk(_ nodes: [DirectionTree.AgentNode], depth: Int) {
            for n in nodes where !seen.contains(n.id) {
                seen.insert(n.id)
                out.append(DirectionTree.AgentLine(node: n, depth: depth))
                if opened?.contains(n.id) ?? true { walk(n.children, depth: depth + 1) }
            }
        }
        walk(pruned, depth: 0)
        return out
    }

    /// Whether a to-do has 2+ distinct effective independent Agents (after pruning in-session `<parent>@<agent>` subagents).
    static func hasMultipleEffectiveAgents(_ task: DirectionTree.TaskNode) -> Bool {
        let valid = effectiveAgentLines(task, opened: nil)
            .filter { !$0.node.machineID.isEmpty && !$0.node.sessionID.isEmpty }
        return valid.count > 1
    }

    static func singleAgent(_ task: DirectionTree.TaskNode) -> DirectionTree.AgentNode? {
        let filtered = effectiveAgentNodes(task.agents)
        guard filtered.count == 1, let agent = filtered.first, agent.children.isEmpty,
              !agent.machineID.isEmpty, !agent.sessionID.isEmpty else { return nil }
        return agent
    }

    /// Picks the best one-tap Agent for a to-do in regular-width expanded trees:
    /// prefers `needsYou > working > unread > idle > offline/unknown`, breaking ties by newest `updatedAt` and then
    /// latest appearance in the hub tree (so handoff/rework tasks open the current replacement Agent without unfolding).
    static func primaryAgent(
        _ task: DirectionTree.TaskNode,
        sessionFor: ((DirectionTree.AgentNode) -> Session?)? = nil
    ) -> DirectionTree.AgentNode? {
        let candidates = effectiveAgentLines(task, opened: nil)
            .map(\.node)
            .filter { !$0.machineID.isEmpty && !$0.sessionID.isEmpty }
        guard !candidates.isEmpty else { return nil }
        if candidates.count == 1 { return candidates[0] }
        func priority(_ state: AgentState) -> Int {
            switch state {
            case .needsYou: 0
            case .working: 1
            case .unread: 2
            case .idle: 3
            case .offline, .unknown: 4
            }
        }
        var bestIdx = 0
        var bestSession = sessionFor?(candidates[0])
        var bestRank = priority(bestSession?.state ?? candidates[0].agentState)
        var bestUpdated = bestSession?.updatedAt
        for idx in 1..<candidates.count {
            let node = candidates[idx]
            let session = sessionFor?(node)
            let rank = priority(session?.state ?? node.agentState)
            let updated = session?.updatedAt
            let wins: Bool
            if rank != bestRank {
                wins = rank < bestRank
            } else if let u = updated, let b = bestUpdated, u != b {
                wins = u > b
            } else if updated != nil && bestUpdated == nil {
                wins = true
            } else if updated == nil && bestUpdated != nil {
                wins = false
            } else {
                wins = true // prefer later agent in wire order (newer handoff/run)
            }
            if wins {
                bestIdx = idx
                bestSession = session
                bestRank = rank
                bestUpdated = updated
            }
        }
        return candidates[bestIdx]
    }

    static func looseAgents(_ node: DirectionTree.Direction) -> [DirectionTree.FiledSession] {
        guard !node.sessions.isEmpty else { return [] }
        var shown = Set(agentIDs(node.tasks))
        return node.sessions.filter { session in
            !session.machineID.isEmpty && !session.sessionID.isEmpty && shown.insert(session.id).inserted
        }
    }

    static func countsWithLooseRequests(_ node: DirectionTree.Direction) -> DirectionTree.Counts {
        var counts = node.counts
        counts.needsYou += looseAgents(node).lazy.filter { $0.ownState == .needsYou }.count
        return counts
    }

    /// The hub gives each task one home. A request from a listed Agent contributes through that home, including
    /// when the request also appears in Main. Mirror cards share the authoritative request's identity.
    static func mainCounts(_ main: DirectionTree.Direction, conversations: [DirectionTree.Direction],
                           requests: [Interaction], pending: Int) -> DirectionTree.Counts {
        var counts = countsWithLooseRequests(main)
        guard !requests.isEmpty else {
            counts.needsYou = max(counts.needsYou, pending)
            return counts
        }
        var represented = Set(agentIDs(main.tasks.filter { $0.state == .needsYou }))
        represented.formUnion(main.sessions.filter { $0.ownState == .needsYou }.map(\.id))
        for conversation in conversations {
            represented.formUnion(agentIDs(conversation.tasks))
            represented.formUnion(conversation.sessions.map(\.id))
        }
        var alreadyCounted = Set<RequestID>()
        for request in requests where represented.contains(request.machineID + "/" + request.sessionID) {
            alreadyCounted.insert(requestID(request))
        }
        for request in requests where Supervision.directUserRequest(request) {
            if alreadyCounted.insert(requestID(request)).inserted {
                counts.needsYou += 1
            }
        }
        return counts
    }

    private static func requestID(_ request: Interaction) -> RequestID {
        RequestID(manager: request.manager ?? "", id: request.isDisplayMirror ? request.mirrorOf ?? request.id : request.id)
    }

    private static func agentIDs(_ tasks: [DirectionTree.TaskNode]) -> [String] {
        tasks.flatMap { $0.agentLines().map(\.id) }
    }

    static func reviewing(_ counts: DirectionTree.Counts) -> Int {
        max(0, counts.review - counts.userCheck)
    }

    static func attentionTotal(_ counts: DirectionTree.Counts) -> Int {
        counts.needsYou + counts.stuck + reviewing(counts) + counts.userCheck
    }

    static func attentionLabel(_ counts: DirectionTree.Counts) -> String? {
        let stuck = counts.stuck
        let review = reviewing(counts)
        let userCheck = counts.userCheck
        let words = [
            DirectionCountsText.label(needsYou: counts.needsYou),
            stuck > 0 ? String(localized: "sidebar.taskTree.stuck", defaultValue: "\(stuck) stuck") : nil,
            review > 0 ? String(localized: "sidebar.taskTree.review", defaultValue: "\(review) in review") : nil,
            userCheck > 0 ? String(localized: "sidebar.taskTree.userCheck", defaultValue: "\(userCheck) to verify") : nil
        ].compactMap { $0 }
        return words.isEmpty ? nil : words.joined(separator: String(localized: ", [List Separator]"))
    }
}

/// What an open direction row lists under its head (#4352, #11516): its to-dos (`tasks`), then, while the hub files
/// sessions (`DirectionFilings.shows`), the live sessions filed there and All ›, which opens the page. Only rendered
/// while the direction has open to-dos or live filed rows, so no empty placeholder or standalone All › appears.
struct DirectionFiledRows<Tasks: View>: View {
    /// The phone's shell: All › first puts its Assistant page in front, which takes the ask (and is built by it).
    @Environment(\.shell) private var shell
    let direction: DirectionTree.Direction
    /// The direction's name as its row says it: All › is spoken as whose it is.
    var name: String
    var inset: CGFloat
    var lead: SessionKey?
    var shows: Bool
    var rows: [DirectionFilings.Row]
    var activeAgentKey: SessionKey? = nil
    var onOpenAgent: (SessionKey) -> Void
    let tasks: Tasks

    init(direction: DirectionTree.Direction, name: String, inset: CGFloat, lead: SessionKey?,
         shows: Bool, rows: [DirectionFilings.Row], activeAgentKey: SessionKey? = nil,
         openAgent: @escaping (SessionKey) -> Void,
         @ViewBuilder tasks: () -> Tasks) {
        self.direction = direction
        self.name = name
        self.inset = inset
        self.lead = lead
        self.shows = shows
        self.rows = rows
        self.activeAgentKey = activeAgentKey
        self.onOpenAgent = openAgent
        self.tasks = tasks()
    }

    var body: some View {
        tasks
        if shows {
            ForEach(rows) { row in
                DirectionFiledRow(row: row, inset: inset, selected: activeAgentKey == row.key, open: onOpenAgent)
            }
            allRow
        }
    }

    /// All ›: the page of everything under this direction, pushed over its leader conversation (#11516).
    private var allRow: some View {
        Button {
            guard let lead else { return }
            // As the drawer's other picks (`ShellView`): the Assistant page in front, built if it was not yet, so the
            // ask is taken now and not when Assistant is next shown.
            shell?.select(0, animated: false)
            DirectionPages.shared.open(direction.id, over: lead, fromSidebar: true)
        } label: {
            HStack(spacing: Theme.Space.xs) {
                Text("All").font(Theme.Font.secondary).lineLimit(1)
                ThemedIcon(Theme.Icon.forward).font(Theme.Font.caption)
                Spacer(minLength: 0)
            }
            .foregroundStyle(.secondary)
            .padding(.leading, inset)
            .padding(.vertical, Theme.Sidebar.rowPadding)
            .scaledFrame(minHeight: Theme.Sidebar.row)
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .padding(.trailing, Theme.Space.m)
        .accessibilityLabel(String(localized: "Tasks and Chats [Direction Page]"))
        .accessibilityValue(name)
        // Voice Control says what it sees: "Tap All".
        .accessibilityInputLabels([Text("All"), Text("Tasks and Chats [Direction Page]")])
        .accessibilityIdentifier("sidebar-direction-all")
    }
}

/// A live session filed under a direction, drawn as an Agent row is (its state's dot, title and state word); a tap
/// closes the drawer and opens it. While its move is out it says Moving… in place of its state.
struct DirectionFiledRow: View {
    @Environment(AppModel.self) private var model
    let row: DirectionFilings.Row
    var inset: CGFloat
    var selected: Bool = false
    var open: (SessionKey) -> Void

    var body: some View {
        let session = model.session(row.key)
        let state = session?.state ?? row.session.ownState ?? .unknown
        let title = DirectionPageLogic.title(row.session, session: session)
        let word = row.moving ? String(localized: "Moving… [Move To]") : state.label
        HStack(spacing: Theme.Space.xs) {
            Button { open(row.key) } label: {
                DirectionSessionLine(state: state, title: title, word: word,
                                     tone: row.moving ? Color.secondary : state.tone.text)
                    .padding(.leading, inset)
                    .padding(.vertical, Theme.Sidebar.rowPadding)
                    .scaledFrame(minHeight: Theme.Sidebar.row)
                    .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityElement(children: .ignore)
            .accessibilityLabel([title, word]
                .joined(separator: String(localized: ", ", comment: "Separator between the parts of a VoiceOver label")))
            .accessibilityAddTraits(selected ? [.isButton, .isSelected] : .isButton)
            .accessibilityIdentifier("sidebar-direction-filed")
            Color.clear.scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.dot).accessibilityHidden(true)
        }
        .padding(.trailing, Theme.Space.m)
        .background {
            if selected {
                SidebarSelectedShade()
            }
        }
    }
}
