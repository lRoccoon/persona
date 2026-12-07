import BeautifulUI
import SwiftUI

public struct TodoDetailRoute: Codable, Hashable, Sendable, Identifiable {
    public var id: String
    public init(id: String) { self.id = id }
}

struct TodosView: View {
    /// Programmatic opens share the stack's value-based path with rows and lineage links; a view-based destination
    /// would sit above values pushed from its detail (docs/lessons/ios.md).
    var openDetail: (TodoDetailRoute) -> Void
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var store = TodoStore.shared
    /// The knowledge-base projects Group By › Project names its sections after.
    @State private var projects = TodoProjects.shared
    @State private var query = ""
    @State private var showCreate = false
    @State private var creatingTitle = ""
    @State private var creatingNotes = ""
    /// The New To-Do sheet's notes mic (#2188).
    @State private var dictation = Dictation()
    /// Folded sections the user opened (Shelved, Done and Cancelled start folded), and merged rows opened to their members.
    @State private var unfolded: Set<TodoSection> = []
    @State private var openedGroups: Set<String> = []
    /// Restores from Shelved kept on this device (`TodoRestores`), and the moment the sections are read at: a minute's
    /// tick moves to-dos across the 24 h / 48 h lines while the page stays open.
    @State private var restored = TodoRestores.load()
    @State private var clock = Date.now
    /// List or calendar, and the calendar's day / week / month (#2029): each device keeps its own.
    @StoredValue("todos.view") private var viewMode = TodosViewMode.list
    @StoredValue("todos.calendar.mode") private var calendarMode = TodoCalendarMode.day
    @StoredValue("todos.scope") private var scope = TodoScope.all
    /// The list's filter by due date and its order inside each section (#3740): each device keeps its own, like the
    /// view above. DEBUG screenshots set them with `-todos.filter week` / `-todos.sort due`.
    @StoredValue("todos.filter") private var listFilter = TodoListFilter.all
    @StoredValue("todos.sort") private var listSort = TodoListSort.recent
    /// The list by status section (default) or by Pinned direction (#4352); a hub without the direction tree offers only
    /// the first.
    @StoredValue("todos.grouping") private var grouping = TodosGrouping.status
    @State private var calendarAnchor = Date.now
    /// The "+" taps in the calendar: the calendar opens New To-Do, over a day's card when one is up (#21698).
    @State private var calendarAdds = 0
    /// The to-do whose Delete To-Do asks first (the row's menu).
    @State private var deleting: TodoItem?
    /// Selecting several (#23288, the web's #21999 / #22000): the picked rows; nil while not selecting. The bar's Change
    /// Date › Pick a Date… sheet and Delete's question are for the picked to-dos (`TodoBulk.swift`).
    @State private var picked: TodoPicks?
    @State private var pickingDay = false
    @State private var confirmingBulkDelete = false
    /// The bar's writes and their Undo; to-dos whose delete waits out its Undo are left out of the page.
    @State private var bulk = TodoBulkActions.shared
    @Environment(\.tabIsActive) private var inFront

    /// What the list draws: the to-dos by status section (#3206, docs/assistant/todo-status-sop.md), related ones merged
    /// into one row. A search and the filter (#3740) narrow the to-dos first, then the sections place what is left.
    private func listState(all: [TodoItem], searched: [TodoItem]) -> TodoFilteredList {
        TodoListLogic.list(all, searched: searched, filter: listFilter,
                           lookup: TodosLogic.makeSessionLookup(AppModel.shared.allSessions(inFront: inFront)),
                           now: clock, restored: restored, calendar: TodoCalendar.userCalendar, views: store.views)
    }

    private func matchesQuery(_ todo: TodoItem) -> Bool {
        if query.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { return true }
        let q = query.localizedLowercase
        if todo.title.localizedLowercase.contains(q) { return true }
        if let notes = todo.notes, notes.localizedLowercase.contains(q) { return true }
        return false
    }

    var body: some View {
        // a batch's deletes wait out their Undo on this device: their rows are gone from the page meanwhile (#23288)
        let held = bulk.holding
        let all = held.isEmpty ? store.scopedTodos : store.scopedTodos.filter { !held.contains($0.id) }
        let scoped = viewMode == .list && scope != .all ? all.filter(scope.matches) : all
        let searched = viewMode == .list ? scoped.filter(matchesQuery) : []
        let state = viewMode == .list ? listState(all: all, searched: searched) : nil
        // selecting: what the bar acts on, worked out once a draw
        let chosen = picked.flatMap { p in state.map { selection(p, in: $0.result) } }
        VStack(spacing: Theme.Space.flush) {
            TodosModeBar(view: $viewMode, mode: $calendarMode, grouping: $grouping,
                         groupings: TodosGrouping.offered(hasTree: model.directionTree != nil, hasDue: store.due != nil)) {
                if viewMode == .list { listControls(searched) }
            }
            // selecting acts on the list's rows: the calendar, the grouping and the filter wait until it ends
            .disabled(picked != nil)
            if let state {
                list(state, searched: searched, scopeIsEmpty: scope != .all && scoped.isEmpty)
                    // Toasts at the list's foot, as in the Inbox (#19082): under the top bar an Undo covered List |
                    // Calendar and the filter. Above the selection bar while it is up.
                    .toastsAtBottom()
                    // Selecting: the bar at the foot, opaque, the list's last row scrolling up clear of it (#23288).
                    .safeAreaInset(edge: .bottom, spacing: Theme.Space.flush) {
                        if let chosen { selectionBar(chosen) }
                    }
            } else {
                TodoCalendarView(todos: all, mode: $calendarMode, anchor: $calendarAnchor,
                                 open: { openDetail(TodoDetailRoute(id: $0)) }, showList: { viewMode = .list },
                                 newToDo: calendarAdds, scope: scope, onCreated: showCreatedOutsideScope)
            }
        }
        .themedGroupedPage()
        .detailTitle(String(localized: "To-dos"))
        .navigationBarTitleDisplayMode(.inline)
        .pageToolbar {
            if let chosen {
                selectingToolbar(chosen)
            } else {
                #if os(iOS)
                ToolbarItem(placement: .primaryAction) { scopeMenu }
                #endif
                ToolbarItem(placement: .primaryAction) {
                    Button {
                        if viewMode == .calendar {
                            calendarAdds += 1
                        } else {
                            creatingTitle = ""
                            creatingNotes = ""
                            showCreate = true
                        }
                    } label: {
                        ThemedIcon(Theme.Icon.add)
                    }
                    .accessibilityLabel("New To-Do")
                }
            }
        }
        // selecting: the bar at the bottom is the selection's, not the tabs', as in the Inbox (#2059)
        .toolbar(picked == nil ? .automatic : .hidden, for: .tabBar)
        .sheet(isPresented: $showCreate) {
            createSheet
        }
        .sheet(isPresented: $pickingDay) {
            TodoBulkDaySheet(count: chosen?.todos.count ?? 0) { day in changeDue(chosen?.todos ?? [], to: day) }
        }
        .accessibleConfirmationDialog(String(localized: "Delete \(chosen?.todos.count ?? 0) To-dos?"),
                                      isPresented: $confirmingBulkDelete, titleVisibility: .visible, hasCancel: true) {
            Button("Delete", role: .destructive) { deletePicked(chosen?.todos ?? []) }
                .accessibilityIdentifier("todos.bulk.deleteConfirm")
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("Their linked agent sessions won't be deleted.")
        }
        .task {
            await store.refresh()
            #if DEBUG
            // `-showDoneTodos YES`: the Done section starts open (screenshots of done todos).
            if UserDefaults.standard.bool(forKey: "showDoneTodos") { unfolded = [.other, .shelved, .done] }
            if let match = UserDefaults.standard.string(forKey: "openTodoTitled"),
               let todo = store.scopedTodos.first(where: { $0.title.contains(match) }) {
                openDetail(TodoDetailRoute(id: todo.id))
            }
            #endif
        }
        // Another assistant is current: the list is its to-dos now, and one being written is the one before's.
        .onChange(of: model.assistantSwitches) {
            showCreate = false
            openedGroups = []
            picked = nil
        }
        // read when the page opens, and for the assistant made current (a project made meanwhile shows up)
        .task(id: model.assistantSwitches) { await projects.load(model.api?.currentAssistantSettings()) }
    }

    private func list(_ state: TodoFilteredList, searched: [TodoItem], scopeIsEmpty: Bool) -> some View {
        let result = state.result
        let calendar = TodoCalendar.userCalendar
        let shown = TodosGrouping.resolved(grouping, hasTree: model.directionTree != nil, hasDue: store.due != nil)
        let directions = shown == .direction
            ? model.directionTree.map { visibleDirections($0, searched: searched, calendar: calendar) }
            : nil
        let emptyDirections = directions?.isEmpty == true && result.groups(.done).isEmpty && result.groups(.cancelled).isEmpty
        return List {
            // The search field, and what the filter leaves out of Needs you, right under the bar: no band of section
            // spacing between them and the first section (#3712).
            Section {
                searchRow
                if state.hiddenWaiting > 0 {
                    NoticeBanner(text: String(localized: "\(state.hiddenWaiting) more waiting on you, not in \(listFilter.title)"),
                                 tone: .caution, symbol: Theme.Icon.needsYou) {
                        Button("Show All") { withAnimation(Theme.Motion.state) { listFilter = .all } }
                            .accessibilityIdentifier("todos.filter.showAll")
                    }
                    .padding(.horizontal, Theme.Space.page)
                    .padding(.vertical, Theme.Space.xs)
                    .accessibilityIdentifier("todos.filter.hiddenWaiting")
                }
            }
            .listRowBackground(Color.clear)
            .listRowInsets(EdgeInsets())
            .listRowSeparator(.hidden)
            .listSectionSpacing(.custom(Theme.Space.s))

            if result.isEmpty || (scope != .all && emptyDirections) {
                emptySection(resetScope: scopeIsEmpty || (scope != .all && emptyDirections))
            } else {
                if let directions {
                    directionSections(directions, result: result, activeSubtasks: state.activeSubtasks, calendar: calendar)
                } else if shown == .project {
                    projectSections(result, activeSubtasks: state.activeSubtasks)
                } else if shown == .due, let due = store.due {
                    // By Due Date (#19376): the hub's buckets, then Done and Cancelled as by Pinned (no directions)
                    let triage = TodoDueGroups.triage(result)
                    TodoDueSections(sections: TodoDueGroups.sections(due, searched: searched, filter: listFilter,
                                                                     narrowed: searched.count != store.todos.count,
                                                                     now: clock, calendar: calendar)) { todo in
                        todoRow(todo, triage: triage[todo.id], activeSubtaskState: state.activeSubtasks[todo.id])
                    }
                    directionSections([], result: result, activeSubtasks: state.activeSubtasks, calendar: calendar)
                } else {
                    ForEach(TodoSection.allCases, id: \.self) { section in
                        let groups = TodoListLogic.sorted(result.groups(section), by: listSort, calendar: calendar)
                        if !groups.isEmpty {
                            let folded = section.startsFolded && !isUnfolded(section)
                            // The to-dos its rows list, a merged row's related ones too: the number says what is under it.
                            sectionView(section, groups: groups, count: groups.reduce(0) { $0 + $1.members.count },
                                        folded: folded, activeSubtasks: state.activeSubtasks)
                                .listSectionSpacing(folded ? .custom(Theme.Space.flush) : .compact)
                        }
                    }
                }
            }
        }
        .themedPage()
        // The first row close to the bar, as the Agents list keeps it: not the grouped list's first-section margin.
        .contentMargins(.top, Theme.Space.xs, for: .scrollContent)
        .refreshable {
            await store.refresh()
        }
        .todoDueBoundaryRead(shown == .due ? store.due?.nextBoundary : nil) { await store.refresh() }
        .accessibleConfirmationDialog("Delete To-Do", isPresented: Binding(get: { deleting != nil }, set: { if !$0 { deleting = nil } }),
                                      titleVisibility: .visible, hasCancel: true, presenting: deleting) { todo in
            Button("Delete", role: .destructive) { delete(todo) }
                .accessibilityIdentifier("todos.delete.confirm")
            Button("Cancel", role: .cancel) {}
        } message: { _ in
            Text("Delete this to-do? Its linked agent sessions won't be deleted.")
        }
        .task(id: inFront) {
            // a minute's tick moves to-dos across the 24 h / 48 h lines while the page is in front
            while inFront, !Task.isCancelled {
                try? await Task.sleep(for: .seconds(60))
                clock = .now
            }
        }
    }

    /// Beside List | Calendar in the list view (#3740): the filter shown as a chip that clears it, and one button whose
    /// menu picks the filter and the order. Both start as All and Recent Activity, the list as it always was.
    @ViewBuilder private func listControls(_ searched: [TodoItem]) -> some View {
        // To-dos the search leaves, per filter: what the menu says under each (no sections worked out for it)
        let counts = TodoListLogic.counts(searched, now: clock, calendar: TodoCalendar.userCalendar)
        if listFilter != .all {
            FilterChip(title: listFilter.title, symbol: Theme.Icon.close, on: true) { listFilter = .all }
                .accessibilityLabel(String(localized: "Clear the \(listFilter.title) filter"))
                .accessibilityIdentifier("todos.filter.clear")
        }
        Menu {
            // Selecting several (#23288): from here with nothing picked; a row's menu starts it with that row picked
            Section {
                Button { startSelecting() } label: { Label("Select", systemImage: Theme.Icon.pickRows) }
                    .accessibilityIdentifier("todos.selectMenu")
            }
            Section("Show") {
                // a toggle per choice: the menu's own checkmark and its "selected" for VoiceOver; the count as the subtitle
                ForEach(TodoListFilter.allCases, id: \.self) { f in
                    Toggle(isOn: choice(f == listFilter) { listFilter = f }) {
                        Text(f.title)
                        Text("\(counts[f] ?? 0) to-dos")
                    }
                    .accessibilityIdentifier("todos.filter.\(f.rawValue)")
                }
            }
            Section("Sort By") {
                ForEach(TodoListSort.allCases, id: \.self) { o in
                    Toggle(o.title, isOn: choice(o == listSort) { listSort = o })
                        .accessibilityIdentifier("todos.sort.\(o.rawValue)")
                }
            }
        } label: {
            ThemedIcon(listFilter == .all && listSort == .recent ? Theme.Icon.filter : Theme.Icon.filterActive)
                .font(Theme.Font.title)
                .tapTargetFrame()
        }
        .accessibilityLabel(String(localized: "Filter and sort"))
        .accessibilityValue(Text(verbatim: [listFilter.title, listSort.title]
            .joined(separator: String(localized: ", ", comment: "Separator between parts of an accessibility label"))))
        .accessibilityIdentifier("todos.filter")
    }

    private var scopeMenu: some View {
        Menu {
            Picker(String(localized: "To-do type [To-dos Scope]"), selection: $scope) {
                ForEach(TodoScope.allCases, id: \.self) { option in
                    Text(verbatim: option.title).tag(option)
                }
            }
        } label: {
            HStack(spacing: Theme.Space.xs) {
                Text(verbatim: scope.title).lineLimit(1)
                ThemedIcon(Theme.Icon.choices).font(Theme.Font.label)
            }
            .tapTargetHeight()
        }
        .accessibilityLabel(Text("To-do type [To-dos Scope]"))
        .accessibilityValue(Text(verbatim: scope.title))
        .accessibilityIdentifier("todos.scope")
    }

    /// A menu toggle that picks one choice: on while chosen; a tap chooses it (tapping the chosen one keeps it).
    private func choice(_ on: Bool, pick: @escaping () -> Void) -> Binding<Bool> {
        Binding(get: { on }, set: { _ in withAnimation(Theme.Motion.state) { pick() } })
    }

    private func visibleDirections(_ tree: DirectionTree, searched: [TodoItem],
                                   calendar: Calendar) -> [DirectionTodoSections.Section] {
        let ids = Set(searched.map(\.id))
        return DirectionTodoSections.build(tree, todos: store.byID) { todo in
            ids.contains(todo.id) && TodoListLogic.matches(todo, listFilter, now: clock, calendar: calendar)
        }
    }

    /// By Pinned direction (#4352), in the hub's order; then Done and Cancelled as by status.
    @ViewBuilder private func directionSections(_ directions: [DirectionTodoSections.Section], result: TodoTriageResult,
                                                activeSubtasks: [String: TaskState], calendar: Calendar) -> some View {
        let triage = result.sections.values.joined().reduce(into: [String: TodoTriage]()) { all, g in
            all.merge(g.triage) { first, _ in first }
        }
        ForEach(directions) { d in
            Section {
                ForEach(d.todos) { todo in todoRow(todo, triage: triage[todo.id], activeSubtaskState: activeSubtasks[todo.id]) }
            } header: {
                HStack(spacing: Theme.Space.s) {
                    Text(model.directionTitle(d.direction))
                        .font(Theme.Font.sectionHeader)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                    Spacer(minLength: Theme.Space.s)
                    DirectionCountsLine(direction: d.direction)
                }
                .accessibilityElement(children: .combine)
                .accessibilityAddTraits(.isHeader)
                .accessibilityIdentifier("todos.direction")
            }
        }
        let done = TodoListLogic.sorted(result.groups(.done), by: listSort, calendar: calendar)
        if !done.isEmpty {
            let folded = TodoSection.done.startsFolded && !isUnfolded(.done)
            sectionView(.done, groups: done, count: done.reduce(0) { $0 + $1.members.count },
                        folded: folded, activeSubtasks: activeSubtasks)
                .listSectionSpacing(folded ? .custom(Theme.Space.flush) : .compact)
        }
        let cancelled = TodoListLogic.sorted(result.groups(.cancelled), by: listSort, calendar: calendar)
        if !cancelled.isEmpty {
            let folded = TodoSection.cancelled.startsFolded && !isUnfolded(.cancelled)
            sectionView(.cancelled, groups: cancelled, count: cancelled.reduce(0) { $0 + $1.members.count },
                        folded: folded, activeSubtasks: activeSubtasks)
                .listSectionSpacing(folded ? .custom(Theme.Space.flush) : .compact)
        }
    }

    /// By project (#7077, the web's grouping by project): a section per knowledge-base project with open to-dos, where its
    /// most pressing one comes in the list, then Unsorted; then Done and Cancelled, folded, as by status. The search and
    /// the filter narrow them as they narrow the sections.
    @ViewBuilder private func projectSections(_ result: TodoTriageResult, activeSubtasks: [String: TaskState]) -> some View {
        let calendar = TodoCalendar.userCalendar
        let open = TodoSection.allCases.filter { $0 != .done }.flatMap { section in
            TodoListLogic.sorted(result.groups(section), by: listSort, calendar: calendar).flatMap(\.members)
        }
        let triage = result.sections.values.joined().reduce(into: [String: TodoTriage]()) { all, g in
            all.merge(g.triage) { first, _ in first }
        }
        ForEach(TodoProjectLogic.sections(open, projects: projects.list)) { p in
            Section {
                ForEach(p.todos) { todo in todoRow(todo, triage: triage[todo.id], activeSubtaskState: activeSubtasks[todo.id]) }
            } header: {
                SectionHeader(title: p.title, count: p.todos.count, tone: StatusPalette.idle)
                    .font(Theme.Font.sectionHeader)
                    .textCase(nil)
                    .lineLimit(1)
                    .accessibilityElement(children: .combine)
                    .accessibilityAddTraits(.isHeader)
                    .accessibilityIdentifier("todos.project")
            }
        }
        let done = TodoListLogic.sorted(result.groups(.done), by: listSort, calendar: calendar)
        if !done.isEmpty {
            let folded = TodoSection.done.startsFolded && !isUnfolded(.done)
            sectionView(.done, groups: done, count: done.reduce(0) { $0 + $1.members.count },
                        folded: folded, activeSubtasks: activeSubtasks)
                .listSectionSpacing(folded ? .custom(Theme.Space.flush) : .compact)
        }
        let cancelled = TodoListLogic.sorted(result.groups(.cancelled), by: listSort, calendar: calendar)
        if !cancelled.isEmpty {
            let folded = TodoSection.cancelled.startsFolded && !isUnfolded(.cancelled)
            sectionView(.cancelled, groups: cancelled, count: cancelled.reduce(0) { $0 + $1.members.count },
                        folded: folded, activeSubtasks: activeSubtasks)
                .listSectionSpacing(folded ? .custom(Theme.Space.flush) : .compact)
        }
    }

    /// A folded section (Shelved, Done, Cancelled) is open when the user opened it, or while searching.
    private func isUnfolded(_ section: TodoSection) -> Bool {
        unfolded.contains(section) || !query.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    @ViewBuilder private func sectionView(_ section: TodoSection, groups: [TodoTriageGroup], count: Int, folded: Bool,
                                          activeSubtasks: [String: TaskState]) -> some View {
        let title = section.title(rules: groups.flatMap { $0.triage.values.map(\.rule) })
        Section {
            if !folded {
                if section == .shelved {
                    Text("No progress for 48 hours and nothing running. Not counted as open; nothing was deleted.")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
                ForEach(groups) { group in
                    groupRows(group, activeSubtasks: activeSubtasks)
                }
            }
        } header: {
            // The Agents list's state header (#3712): the name, and the count in the state's color. Folding ones are a
            // FoldButton, spoken as "name, expanded / collapsed, N to-dos".
            if section.startsFolded {
                FoldButton(title: title, folded: folded, detail: String(localized: "\(count) to-dos")) {
                    withAnimation(Theme.Motion.state) {
                        if unfolded.contains(section) { unfolded.remove(section) } else { unfolded.insert(section) }
                    }
                } label: {
                    SectionHeader(title: title, count: count, tone: section.tone)
                }
                .font(Theme.Font.sectionHeader)
                .textCase(nil)
                .accessibilityIdentifier("todos.section.\(section.rawValue)")
            } else {
                SectionHeader(title: title, count: count, tone: section.tone)
                    .font(Theme.Font.sectionHeader)
                    .textCase(nil)
                    .accessibilityElement(children: .combine)
                    .accessibilityAddTraits(.isHeader)
                    .accessibilityIdentifier("todos.section.\(section.rawValue)")
            }
        }
    }

    /// A row: the group's lead, its "N related" inside it (under its words, #3712), and the others under it when open,
    /// a level in with a line down their side.
    @ViewBuilder private func groupRows(_ group: TodoTriageGroup, activeSubtasks: [String: TaskState]) -> some View {
        let opened = openedGroups.contains(group.key)
        let related = group.related.isEmpty ? nil : TodoRelatedToggle(count: group.related.count, open: opened, key: group.key) {
            withAnimation(Theme.Motion.state) {
                if opened { openedGroups.remove(group.key) } else { openedGroups.insert(group.key) }
            }
        }
        todoRow(group.lead, triage: group.triage[group.lead.id], activeSubtaskState: activeSubtasks[group.lead.id], related: related)
        if opened {
            ForEach(group.related) { member in
                todoRow(member, triage: group.triage[member.id], activeSubtaskState: activeSubtasks[member.id])
                    .padding(.leading, Theme.Space.xl)
                    .overlay(alignment: .leading) { Rectangle().fill(.separator).frame(width: Theme.Size.rule) }
            }
        }
    }

    @ViewBuilder private func todoRow(_ todo: TodoItem, triage: TodoTriage?, activeSubtaskState: TaskState? = nil,
                                      related: TodoRelatedToggle? = nil) -> some View {
        if let picked {
            pickRow(todo, triage: triage, activeSubtaskState: activeSubtaskState, related: related, on: picked.has(todo.id))
        } else {
            linkRow(todo, triage: triage, activeSubtaskState: activeSubtaskState, related: related)
        }
    }

    /// A row while selecting (#23288): its pick mark where the tick is, as the Inbox marks its rows (#2059), and a tap
    /// anywhere on it picks or unpicks it; nothing in it opens or acts, and it does not swipe.
    private func pickRow(_ todo: TodoItem, triage: TodoTriage?, activeSubtaskState: TaskState?, related: TodoRelatedToggle?,
                         on: Bool) -> some View {
        // the row's own buttons stand down; the whole row, around them, takes the tap (the Inbox's way)
        HStack(spacing: Theme.Space.flush) {
            TodoRow(todo: todo, triage: triage, activeSubtaskState: activeSubtaskState, now: clock, onToggleDone: {},
                    related: related, picked: on)
                .allowsHitTesting(false)
        }
        .contentShape(.rect)
        .onTapGesture { togglePick(todo.id) }
            .accessibilityElement(children: .combine)
            .accessibilityAddTraits(on ? [.isButton, .isSelected] : .isButton)
            .accessibilityIdentifier("todos.pick.\(todo.id)")
    }

    private func linkRow(_ todo: TodoItem, triage: TodoTriage?, activeSubtaskState: TaskState?,
                         related: TodoRelatedToggle?) -> some View {
        // a failed start waiting on the owner reads open: its checkbox and swipe close it (#3713)
        let open = TodoTriageLogic.checksAsOpen(todo, triage)
        // Got It only when Seen really files the row; acceptance is a separate action (#5707, #5732).
        let seen: (() -> Void)? = triage?.section == .justDone && TodoTriageLogic.seenCanFile(todo) && model.hubFeatures.contains(TodoSeen.feature)
            ? { markSeen(todo, after: triage?.last ?? .distantPast) } : nil
        return NavigationLink(value: TodoDetailRoute(id: todo.id)) {
            TodoRow(todo: todo, triage: triage, activeSubtaskState: activeSubtaskState, now: clock,
                    onToggleDone: { store.toggleDone(todo, done: open) },
                    onRestore: triage?.section == .shelved ? { restore(todo) } : nil, onSeen: seen, related: related)
        }
        .swipeActions(edge: .leading) {
            if triage?.section == .shelved {
                Button {
                    restore(todo)
                } label: {
                    Label("Restore", systemImage: Theme.Icon.restoreShelved)
                }
                .tint(Theme.accent)
            } else if !open {
                Button {
                    TodoDoneUndo.set(todo, done: false)
                } label: {
                    Label("Reopen", systemImage: Theme.Icon.undo)
                }
                .tint(Theme.accent)
            } else {
                Button {
                    TodoDoneUndo.set(todo, done: true)
                } label: {
                    Label("Done [Extension System Presentation c0b3fb]", systemImage: Theme.Icon.done)
                }
                .tint(Theme.positive)
            }
            // after the full swipe's action, which stays what it was
            if let seen {
                Button(action: seen) {
                    Label("Got It [To-do Seen]", systemImage: Theme.Icon.seen)
                }
                .tint(Theme.accent)
            }
        }
        // Never a delete at one swipe (HIG-004, #18014): an open to-do is closed, with Undo in the toast; Delete To-Do
        // is in the row's menu and on its page, and asks first.
        .swipeActions(edge: .trailing) {
            if open, todo.doneAt == nil {
                Button {
                    TodoDoneUndo.set(todo, done: true)
                } label: {
                    Label("Done [Extension System Presentation c0b3fb]", systemImage: Theme.Icon.done)
                }
                .tint(Theme.positive)
            }
        }
        .contextMenu {
            Button { startSelecting(todo.id) } label: { Label("Select", systemImage: Theme.Icon.pickRows) }
                .accessibilityIdentifier("todos.select")
            Divider()
            Button(role: .destructive) {
                deleting = todo
            } label: {
                Label("Delete To-Do", systemImage: Theme.Icon.delete)
            }
            .accessibilityIdentifier("todos.delete")
        }
        // VoiceOver: the row opens the to-do; its "N related" is an action of its own, not lost inside the row
        .modifier(RelatedAction(related: related))
        // The link merges its children and would otherwise take the "N related" button's identifier too
        .accessibilityIdentifier("todos.row.\(todo.id)")
    }

    /// Got It (#5707, docs/assistant/todo-status-sop.md "Seen"): filed under Check and Close at once, still open (#19378),
    /// or Other open for an open concern (#3582); the hub keeps the mark for every device, and the toast's Undo takes it off.
    private func markSeen(_ todo: TodoItem, after: Date) {
        let id = todo.id
        let openConcern = todo.isConcern && todo.doneAt == nil
        Haptics.success()
        Task {
            do { try await store.setSeen(id: id, true, after: after) } catch {
                AppModel.shared.toast = Toast(openConcern
                    ? String(localized: "Couldn't move it to Other open: \(error.localizedDescription)")
                    : String(localized: "Couldn't move it to Check and Close: \(error.localizedDescription)"), style: .error)
            }
        }
        AppModel.shared.toast = Toast(openConcern ? String(localized: "Moved to Other open") : String(localized: "Moved to Check and Close"),
                                      style: .success,
                                      action: Toast.Action(title: String(localized: "Undo")) {
            Task {
                do { try await TodoStore.shared.setSeen(id: id, false) } catch {
                    AppModel.shared.toast = Toast(String(localized: "Couldn't put it back: \(error.localizedDescription)"), style: .error)
                }
            }
        })
    }

    // MARK: Selecting several (#23288)

    /// What the bar acts on: the picked rows the list draws, and of them what Complete closes (the open ones, concerns
    /// left to their report) and how many concerns it leaves.
    private struct Selection {
        var todos: [TodoItem]
        var completing: [TodoItem]
        var concerns: Int
    }

    private func selection(_ picked: TodoPicks, in result: TodoTriageResult) -> Selection {
        let groups = TodoSection.allCases.flatMap { result.groups($0) }
        let todos = picked.chosen(groups.flatMap(\.members))
        let triage = groups.reduce(into: [String: TodoTriage]()) { all, g in all.merge(g.triage) { first, _ in first } }
        let plan = TodoBulkPlan.completing(todos) { TodoTriageLogic.checksAsOpen($0, triage[$0.id]) }
        return Selection(todos: todos, completing: plan.todos, concerns: plan.concerns)
    }

    /// The top bar says how many are picked, with Done (it ends selecting); the bar at the list's foot, in place of the
    /// tabs, holds Complete, Change Date and Delete (the web's bar, `TodoBulkBar`; `selectionBar`).
    @ToolbarContentBuilder private func selectingToolbar(_ s: Selection) -> some ToolbarContent {
        ToolbarItem(placement: .principal) {
            Text("\(s.todos.count) Selected")
                .font(Theme.Font.heading)
                .lineLimit(1)
                .accessibilityIdentifier("todos.selectedCount")
        }
        ToolbarItem(placement: .topBarTrailing) {
            Button("Done [To-dos Select]") { withAnimation(Theme.Motion.standard) { picked = nil } }
                .accessibilityIdentifier("todos.selectDone")
        }
    }

    /// The bar in place of the tabs while selecting: Complete, Change Date and Delete on an opaque ground with a hairline
    /// over it, so the rows scrolling under it never show through (a toolbar's glass let the titles under it read
    /// through the words). One row of the three, measured together: words where they fit, icons (still named for
    /// VoiceOver) where they do not (large text, a long language).
    private func selectionBar(_ s: Selection) -> some View {
        ViewThatFits(in: .horizontal) {
            pickedBar(s, words: true)
            pickedBar(s, words: false)
        }
        .scaledFrame(minHeight: Theme.Size.tapTarget)
        .padding(.horizontal, Theme.Space.page)
        .padding(.vertical, Theme.Space.xs)
        .frame(maxWidth: .infinity)
        .background(Theme.groupedPage.ignoresSafeArea(edges: .bottom))
        .overlay(alignment: .top) { Divider() }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("todos.bulk.bar")
    }

    private func pickedBar(_ s: Selection, words: Bool) -> some View {
        HStack(spacing: Theme.Space.l) {
            Button { complete(s) } label: { barLabel("Complete [To-dos Select]", Theme.Icon.done, words: words) }
                .disabled(s.completing.isEmpty && s.concerns == 0)
                .accessibilityIdentifier("todos.bulk.complete")
            Spacer(minLength: 0)
            Menu { dueChoices(s) } label: { barLabel("Change Date [To-dos Select]", Theme.Icon.dueDate, words: words) }
                .disabled(s.todos.isEmpty)
                .accessibilityIdentifier("todos.bulk.due")
            Spacer(minLength: 0)
            Button { confirmingBulkDelete = true } label: { barLabel("Delete", Theme.Icon.delete, words: words) }
                .tint(Theme.danger)
                .disabled(s.todos.isEmpty)
                .accessibilityIdentifier("todos.bulk.delete")
        }
        .lineLimit(1)
        .buttonStyle(.borderless)
    }

    @ViewBuilder private func barLabel(_ title: LocalizedStringKey, _ icon: String, words: Bool) -> some View {
        if words {
            Text(title)
        } else {
            Label(title, systemImage: icon).labelStyle(.iconOnly)
        }
    }

    /// Change Date's choices (the web's): today, tomorrow and next week, each with its day under it, Pick a Date… for
    /// any other day, and No Due Date. A to-do due at a time keeps its time on the new day (`TodoBulkPlan.due`).
    @ViewBuilder private func dueChoices(_ s: Selection) -> some View {
        let days = TodoBulkPlan.quickDays(now: clock, calendar: TodoCalendar.userCalendar)
        let weekday = Date.FormatStyle.dateTime.weekday(.wide)
        Button { changeDue(s.todos, to: days.today) } label: { Text("Today"); Text(days.today.formatted(weekday)) }
            .accessibilityIdentifier("todos.bulk.today")
        Button { changeDue(s.todos, to: days.tomorrow) } label: { Text("Tomorrow"); Text(days.tomorrow.formatted(weekday)) }
            .accessibilityIdentifier("todos.bulk.tomorrow")
        Button { changeDue(s.todos, to: days.nextWeek) } label: {
            Text("Next Week [To-dos Select]")
            Text(days.nextWeek.formatted(.dateTime.weekday(.wide).month(.abbreviated).day()))
        }
        .accessibilityIdentifier("todos.bulk.nextWeek")
        Button { pickingDay = true } label: { Text("Pick a Date… [To-dos Select]") }
            .accessibilityIdentifier("todos.bulk.pickDay")
        Divider()
        Button { changeDue(s.todos, to: nil) } label: { Text("No Due Date") }
            .disabled(!s.todos.contains { $0.dueAt != nil || $0.dueDate != nil })
            .accessibilityIdentifier("todos.bulk.noDate")
    }

    private func startSelecting(_ first: String? = nil) {
        withAnimation(Theme.Motion.standard) { picked = TodoPicks(first) }
    }

    private func togglePick(_ id: String) {
        picked?.toggle(id)
        Haptics.tap()
    }

    /// Each action ends selecting once it is asked for, as the Inbox's do; its toast holds the Undo.
    private func complete(_ s: Selection) {
        bulk.complete(s.completing, concerns: s.concerns)
        if !s.completing.isEmpty { withAnimation(Theme.Motion.standard) { picked = nil } }
    }

    private func changeDue(_ todos: [TodoItem], to day: Date?) {
        guard !todos.isEmpty else { return }
        bulk.changeDue(todos, to: day, calendar: TodoCalendar.userCalendar)
        withAnimation(Theme.Motion.standard) { picked = nil }
    }

    /// Delete, once its question said what goes: the rows leave at once and their deletes wait out the Undo.
    private func deletePicked(_ todos: [TodoItem]) {
        guard !todos.isEmpty else { return }
        withAnimation(Theme.Motion.standard) { picked = nil }
        Task { await bulk.delete(todos) }
    }

    /// Delete To-Do, once its confirmation said what goes (the row's menu; the swipe never deletes).
    private func delete(_ todo: TodoItem) {
        let id = todo.id
        Task { do { try await store.delete(id: id) } catch { TodoStore.reportWriteFailure(error) } }
    }

    /// Restore from Shelved: counts as activity now, so it goes back to its section until another 48 hours pass.
    private func restore(_ todo: TodoItem) {
        withAnimation(Theme.Motion.layout) {
            clock = .now
            restored = TodoRestores.restore([todo.id], now: clock)
        }
    }

    private var searchRow: some View {
        HStack(spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.search)
                .font(Theme.Font.secondaryMedium)
                .foregroundStyle(.secondary)
            TextField(String(localized: "Search to-dos"), text: $query)
                .textFieldStyle(.plain)
            if !query.isEmpty {
                Button { query = "" } label: {
                    ThemedIcon(Theme.Icon.clear).foregroundStyle(.tertiary)
                }
                .buttonStyle(.plain)
            }
        }
        .padding(.horizontal, Theme.Space.m)
        .scaledFrame(height: Theme.Size.avatar)
        .background(Theme.Fill.chip, in: .capsule)
        .padding(.horizontal, Theme.Space.page)
        .padding(.vertical, Theme.Space.xs)
    }

    @ViewBuilder private func emptySection(resetScope: Bool) -> some View {
        Section {
            // The hub's merged list has nothing of an assistant that is offline: said so, not offered as a first to-do.
            if let offline = model.assistantManagerOffline {
                AssistantOfflineNotice(manager: offline, surface: Theme.groupedPage)
            } else if !query.isEmpty {
                EmptyStateView(symbol: Theme.Icon.todo, title: String(localized: "No matching to-dos"),
                               message: String(localized: "Try a different search"))
            } else if resetScope {
                EmptyStateView(symbol: Theme.Icon.todo, title: String(localized: "No matching to-dos"),
                               message: String(localized: "Try another filter."),
                               action: (String(localized: "Show All"), { scope = .all }))
            } else if listFilter != .all {
                // the filter left nothing (#3740): say which, and the way back to every to-do
                EmptyStateView(symbol: Theme.Icon.dueDate, title: listFilter.emptyTitle, message: String(localized: "Try another filter."),
                               action: (String(localized: "Show All"), { withAnimation(Theme.Motion.state) { listFilter = .all } }))
            } else {
                EmptyStateView(
                    symbol: Theme.Icon.todo,
                    title: String(localized: "No to-dos yet"),
                    message: String(localized: "Write down something to do, hand it to an agent, and track its progress."),
                    action: (String(localized: "New To-Do"), { showCreate = true })
                )
            }
        }
        .listRowBackground(Color.clear)
        .listRowSeparator(.hidden)
    }

    private var createSheet: some View {
        NavigationStack {
            Form {
                Section {
                    TextField(String(localized: "Title"), text: $creatingTitle)
                        .lineLimit(1)
                        .onSubmit { add() }
                    HStack(alignment: .top, spacing: Theme.Space.s) {
                        TextField(String(localized: "Notes (sent along when handed to an agent)"), text: $creatingNotes, axis: .vertical)
                            .lineLimit(3...8)
                        FieldMicButton(dictation: dictation, text: $creatingNotes, id: "todo.new.notes.mic")
                            .font(Theme.Font.body)
                            .foregroundStyle(Theme.accent)
                    }
                }
            }
            .themedPage()
            .onDisappear(perform: stopDictation) // cancelled, swiped away or added
            .navigationTitle("New To-Do")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose { showCreate = false }
                SheetConfirm(id: "todo.create.add", name: String(localized: "Add [Beautiful U I Bridge 7a8a11]"),
                             disabled: creatingTitle.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty) { add() }
            }
        }
        .presentationDetents([.medium])
    }

    private func add() {
        let t = creatingTitle.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !t.isEmpty else { return }
        stopDictation() // what is saved is what the field shows
        let n = creatingNotes.trimmingCharacters(in: .whitespacesAndNewlines)
        // The sheet closes only once the todo is saved: a failed save keeps the typed title and notes.
        Task {
            do {
                let todo = try await store.create(title: t, notes: n.isEmpty ? nil : n)
                showCreate = false
                showCreatedOutsideScope(todo)
            } catch {
                AppModel.shared.show(error)
            }
        }
    }

    private func showCreatedOutsideScope(_ todo: TodoItem) {
        guard !scope.matches(todo) else { return }
        model.toast = Toast(String(localized: "Added to to-dos"), style: .success,
                            action: Toast.Action(title: String(localized: "Show All")) { scope = .all })
    }

    /// Ends dictation, and a start still asking for permission with it (#3407).
    private func stopDictation() {
        dictation.stop()
    }
}

private extension TodoSection {
    /// The header's count color: the state the section is named after, as Android's section headers and the web's
    /// tinted titles do; the rest plain.
    var tone: StatusTone {
        switch self {
        case .waiting: StatusPalette.needsYou
        case .working: StatusPalette.working
        case .justDone: StatusPalette.unread
        case .pr: StatusTone(dot: Theme.accent, text: Theme.accent)
        case .check, .other, .shelved, .done, .cancelled: StatusPalette.idle
        }
    }
}

private extension TodoListFilter {
    /// The list's empty state when this filter leaves nothing.
    var emptyTitle: String {
        switch self {
        case .all: String(localized: "No to-dos yet")
        case .noDue: String(localized: "Every to-do has a due date")
        case .today: String(localized: "Nothing due today")
        case .week: String(localized: "Nothing due this week")
        case .month: String(localized: "Nothing due this month")
        }
    }
}

/// A merged row's "N related" as a VoiceOver action on the row (the row's own activation opens the to-do).
private struct RelatedAction: ViewModifier {
    var related: TodoRelatedToggle?

    func body(content: Content) -> some View {
        if let related {
            content.accessibilityAction(named: Text("\(related.count) related"), related.toggle)
        } else {
            content
        }
    }
}

/// A merged row's "N related" (#3712): drawn inside its lead's row, under its words, so it reads as that row's.
struct TodoRelatedToggle {
    var count: Int
    var open: Bool
    var key: String
    var toggle: () -> Void
}

struct TodoRow: View {
    @Environment(AppModel.self) private var model
    @Environment(\.tabIsActive) private var inFront
    @Environment(\.openURL) private var openURL
    var todo: TodoItem
    /// Its place on the list by status (#3206); nil where the row is drawn outside it.
    var triage: TodoTriage? = nil
    /// Rolled-up active state from open `part_of` subtasks or the server step view when this to-do has no direct agents.
    var activeSubtaskState: TaskState? = nil
    /// Current clock supplied by the list for formatting waiting timestamps without reading `Date.now` per row.
    var now: Date = .now
    var onToggleDone: () -> Void
    /// Set for a shelved row: one tap brings it back.
    var onRestore: (() -> Void)? = nil
    /// Set for a Just finished row while the hub keeps seen marks: Got It files it under Done (#5707).
    var onSeen: (() -> Void)? = nil
    /// Set for a merged row's lead: its "N related", which opens the others under it.
    var related: TodoRelatedToggle? = nil
    /// Set while the list is selecting (#23288): whether the row is picked; its mark takes the tick's place.
    var picked: Bool? = nil

    var body: some View {
        let lookup = TodosLogic.makeSessionLookup(AppModel.shared.allSessions(inFront: inFront))
        let effectiveSubtaskState = !todo.isDone && !todo.isCancelled
            ? (activeSubtaskState ?? TodoStore.shared.views[todo.id]?.activeStepTaskState) : nil
        let hasActiveSubtasks = effectiveSubtaskState != nil
        let rawStatus = TodosLogic.todoStatus(todo, lookup: lookup)
        let status: TaskState = (rawStatus == .notStarted && hasActiveSubtasks) ? (effectiveSubtaskState ?? .working) : rawStatus
        let urgent = TodosLogic.mostUrgentAgent(todo, lookup: lookup)
        let activeAgents = todo.agents.filter { $0.releasedAt == nil }
        let lead = TodosLogic.taskLeadAgent(todo, lookup: lookup)
        let ultracode = Ultracode.todoShown(todo, lookup: lookup)
        // a failed start waiting on the owner reads open, not done, and says why in red (#3713, DESIGN_SYSTEM 5.6)
        let shownDone = !TodoTriageLogic.checksAsOpen(todo, triage)
        let failedOpen = !shownDone && todo.failedToStart

        HStack(alignment: .top, spacing: Theme.Space.m) {
            if let picked {
                ThemedIcon(picked ? Theme.Icon.successFilled : Theme.Icon.unchecked)
                    .font(Theme.Font.title)
                    .foregroundStyle(picked ? Theme.accent : Color.secondary)
                    .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
            } else {
                Button(action: onToggleDone) {
                    ThemedIcon(shownDone ? Theme.Icon.successFilled : Theme.Icon.unchecked)
                        .font(Theme.Font.title)
                        .foregroundStyle(shownDone ? Theme.positive : .secondary)
                }
                .buttonStyle(.plain)
                .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
            }

            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(alignment: .firstTextBaseline) {
                    let title = UltracodeMark.after(todo.title, on: ultracode, font: Theme.Font.labelStrong)
                        .font(Theme.Font.bodyStrong)
                        .foregroundStyle(shownDone ? Color.secondary : Color.primary)
                        .strikethrough(shownDone)
                        .lineLimit(2)
                        .animation(UltracodeMark.motion, value: ultracode)
                    if todo.isConcern {
                        let tag = Chip(text: String(localized: "Concern"), look: .neutral, compact: true)
                            .accessibilityLabel(String(localized: "Concern"))
                        // Keep a short title and its tag together; a longer one keeps its two lines above the tag (#3582).
                        ViewThatFits(in: .horizontal) {
                            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.sm) {
                                title.lineLimit(1)
                                tag
                            }
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                title
                                tag
                            }
                        }
                    } else {
                        title
                    }
                    Spacer(minLength: Theme.Space.xs)
                    if let d = todo.updatedAt ?? todo.createdAt {
                        Text(WhenText.text(of: d))
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                }

                statusLine(status: status, urgent: urgent,
                           activeAgents: triage?.section == .pr ? [] : activeAgents,
                           lead: triage?.section == .pr ? nil : lead, onSeen: onSeen)

                // Nobody is working on it (#3618): under its state, where its supervision shows.
                OrphanedLine(todo: todo, state: status)

                if let wait = todo.wait {
                    TodoWaitLine(wait: wait, now: now)
                }

                TodoPlanLine(todo: todo)

                if triage?.section == .pr, let pr = todo.prLink {
                    HStack(spacing: Theme.Space.s) {
                        Button {
                            openURL(pr)
                        } label: {
                            Label(todo.prLabel ?? String(localized: "View PR"), systemImage: Theme.Icon.pullRequest)
                                .lineLimit(1)
                        }
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(Theme.accent)
                        .buttonStyle(.borderless)
                        if let last = triage?.last, last > .distantPast {
                            Text("Last moved \(WhenText.text(of: last))")
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                                .lineLimit(1)
                        }
                    }
                }
                // A held delivery stays before the Agent it names (#10904); every other row keeps the original order.
                if triage?.section == .pr {
                    HStack(spacing: Theme.Space.sm) { agentWords(activeAgents: activeAgents, lead: lead) }
                }

                if let onRestore {
                    Button(action: onRestore) {
                        Label("Restore", systemImage: Theme.Icon.restoreShelved)
                            .lineLimit(1)
                    }
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(Theme.accent)
                    .buttonStyle(.borderless)
                    .accessibilityIdentifier("todos.restore")
                }

                if failedOpen, let error = todo.startError {
                    Text("Failed to start: \(error)")
                        .font(Theme.Font.caption)
                        .foregroundStyle(Theme.danger)
                        .lineLimit(2)
                } else if let reason = todo.closedReason {
                    Text(reason)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                } else if todo.wait != nil {
                    EmptyView()
                } else if let summary = mostUrgentSummary(urgent: urgent) {
                    Text(summary)
                        .font(Theme.Font.caption)
                        .foregroundStyle(urgent?.status == .needsYou ? StatusPalette.needsYou.text : .secondary)
                        .lineLimit(2)
                } else if let notes = todo.notes, !notes.isEmpty {
                    Text(notes)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                } else if !hasActiveSubtasks {
                    Text("Not handed to an agent yet")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }

                if let related {
                    Button(action: related.toggle) {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(related.open ? Theme.Icon.expand : Theme.Icon.disclosure)
                                .font(Theme.Font.label)
                            Text("\(related.count) related")
                                .lineLimit(1)
                        }
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(.secondary)
                        .scaledFrame(minHeight: Theme.Size.tapTarget, alignment: .leading)
                        .contentShape(.rect)
                    }
                    .buttonStyle(.borderless)
                    .accessibilityValue(related.open ? Text("Expanded") : Text("Collapsed"))
                    .accessibilityIdentifier("todos.related.\(related.key)")
                }
            }
            .padding(.vertical, Theme.Space.xs)
        }
    }

    /// Got It ends the status line when the words and chip fit whole. Otherwise only Got It moves to the trailing end
    /// of the next line; the status keeps the wrapping it has without the button. MeasuredOnce avoids remeasuring the
    /// candidates whenever the row moves on screen (#7148, docs/apple/performance.md P7).
    @ViewBuilder private func statusLine(status: TaskState, urgent: TodoMostUrgent?, activeAgents: [TodoItem.Agent], lead: Session?,
                                        onSeen: (() -> Void)?) -> some View {
        let words = statusWords(status: status, urgent: urgent, activeAgents: activeAgents, lead: lead)
        if let onSeen {
            ViewThatFits(in: .horizontal) {
                MeasuredOnce {
                    HStack(spacing: Theme.Space.sm) {
                        words.fixedSize(horizontal: true, vertical: false)
                        Spacer(minLength: Theme.Space.xs)
                        seenButton(onSeen)
                    }
                }
                MeasuredOnce {
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        HStack(spacing: Theme.Space.sm) { words }
                        HStack {
                            Spacer()
                            seenButton(onSeen)
                        }
                    }
                }
            }
        } else {
            HStack(spacing: Theme.Space.sm) { words }
        }
    }

    /// The status line's words: the state, its lead Agent, the review. Unknown rows keep the Agent count (#10904).
    @ViewBuilder private func statusWords(status: TaskState, urgent: TodoMostUrgent?, activeAgents: [TodoItem.Agent], lead: Session?) -> some View {
        let dotState: AgentState = urgent?.status ?? (status == .working || status == .waiting ? .working : status == .done ? .idle : .unknown)
        StatusDot(state: dotState, size: Theme.Size.dotS, waiting: urgent == nil && status == .waiting)
        Text(todo.statusLabel(status))
            .font(Theme.Font.labelStrong)
            .foregroundStyle(todo.shownState(status).todoTone.text)
        agentWords(activeAgents: activeAgents, lead: lead)
        // An accepted open concern waits for its report in its open state, without an Accepted tag (#3582).
        if !todo.isDone && !(todo.isConcern && todo.reviewState == .accepted) { ReviewChip(todo: todo, compact: true) }
    }

    @ViewBuilder private func agentWords(activeAgents: [TodoItem.Agent], lead: Session?) -> some View {
        if let lead {
            Text(verbatim: "· \(agentMetadata(lead))")
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .lineLimit(1)
            if activeAgents.count > 1 {
                Text(String(localized: "+\(activeAgents.count - 1)"))
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .fixedSize()
            }
        } else if !activeAgents.isEmpty {
            Text("· \(activeAgents.count) agents")
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .lineLimit(1)
        }
    }

    /// The lead Agent's computer and model as the existing machine and model pickers name them; no list read is started.
    private func agentMetadata(_ lead: Session) -> String {
        let computer = model.namedMachine(lead.machineRef)?.name ?? lead.machineID
        var modelName: String?
        if lead.model?.isEmpty == false, let list = RunningModelLists.shared.models(lead.key, lead), !list.isEmpty {
            let id = PromptItems.runningModelID(lead.model, list: list)
            modelName = list.first { $0.id == id }.map(PromptItems.menuName)
        }
        modelName = modelName ?? SessionModes.modelName(lead.model)
        let effort = SessionModes.effortLabel(lead.effort).flatMap { $0.isEmpty ? nil : $0 }
        return [computer, modelName, effort].compactMap { $0 }.joined(separator: " · ")
    }

    /// Got It (#5707) at the end of the status line, under the time (#6578): a compact accent chip, as the minutes' time
    /// chip, whose capsule hangs over the line so the row is as tall as without it, hit like a finger-sized row
    /// (`tapTargetOutset`). A borderless button in the row: its tap stays its own and never opens the to-do.
    private func seenButton(_ action: @escaping () -> Void) -> some View {
        Button(action: action) {
            Chip(text: String(localized: "Got It [To-do Seen]"), symbol: Theme.Icon.seen, look: .tint(Theme.accent), compact: true)
                .padding(.vertical, -Chip.compactInset)
                .tapTargetOutset()
        }
        .buttonStyle(.borderless)
        .accessibilityLabel(todo.isConcern && todo.doneAt == nil
            ? Text("Got It: move \(todo.title) to Other open")
            : Text("Got It: move \(todo.title) to Check and Close"))
        .accessibilityIdentifier("todos.seen.\(todo.id)")
    }

    private func mostUrgentSummary(urgent: TodoMostUrgent?) -> String? {
        guard let urgent else { return nil }
        if urgent.isFailed, let err = urgent.agent.startError, !err.isEmpty {
            return String(localized: "Failed to start: \(err)")
        }
        if let s = urgent.session {
            if let last = s.lastText, !last.isEmpty {
                return Fmt.plain(last)
            }
            return s.displayTitle
        }
        if let t = urgent.agent.title, !t.isEmpty {
            return t
        }
        return nil
    }
}
