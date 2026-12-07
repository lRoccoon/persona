import SwiftUI

/// A day of the month as a card from the bottom (#21698): on a phone, a tap on a day of the Stacked or Compact month
/// lists all of that day's to-dos and the phone's events whole, as the system Calendar lists a picked day under its month
/// and Android's month opens its day's sheet. It rises half the screen high with the months still scrolled and tapped
/// above it (another day changes what it lists), is dragged up to the whole screen and down to close. A to-do's ring
/// ticks it with Undo, a row opens the to-do in the card (its Back comes back to the day), an event its read-only card;
/// Show Day opens the day's time axis, as a tap on the day did before.
struct TodoCalendarDayCard: View {
    var day: Date
    /// The day's to-dos and events, in the month's order.
    var entries: [CalendarEntry]
    /// The to-dos they come from: a row's project and Agent.
    var todos: [TodoItem]
    /// The line tapped in the month: marked and brought into sight.
    var focus: String?
    var tick: ((CalendarEntry) -> Void)?
    /// "Change Due Date…" for VoiceOver and Switch Control (#2045); nil where nothing is moved.
    var reschedules: Bool
    /// The page's own save and New To-Do sheet (`TodoCalendarView.host`); nil for the to-dos store's.
    var host: TodoCalendarHost? = nil
    /// A to-do of a page that opens it on its own page (`TodoCalendarView.host`): the card closes first. Nil opens it
    /// in the card.
    var openOutside: ((String) -> Void)? = nil
    var showDay: () -> Void
    var close: () -> Void
    /// An Agent opened from a to-do's page in the card: the card goes first. Not `openAgent`: a stored property's name
    /// stays in the Release binary, and that is a DEBUG launch switch (#8306).
    var onOpenAgent: (SessionKey) -> Void
    @Binding var detent: PresentationDetent
    /// The page's "+" while the card is up: New To-Do due on its day, over it.
    @Binding var adding: TodoCalendarSlot?
    var onCreated: ((TodoItem) -> Void)?
    /// The card's top in the window, measured once it is up (the months keep the picked week above it).
    var top: (CGFloat) -> Void

    @State private var path: [TodoDetailRoute] = []
    @State private var shownEvent: CalendarEntry?
    @State private var rescheduling: TodoItem?
    @State private var projects = TodoProjects.shared
    private let calendar = TodoCalendar.userCalendar

    var body: some View {
        NavigationStack(path: $path) {
            ScrollViewReader { proxy in
                ScrollView(.vertical) {
                    list
                }
                .scrollIndicators(.hidden)
                .onAppear { if let focus { proxy.scrollTo(focus, anchor: .center) } }
                .onChange(of: focus) { _, line in
                    guard let line else { return }
                    withAnimation(Theme.Motion.layout) { proxy.scrollTo(line, anchor: .center) }
                }
            }
            .themedPage()
            .navigationTitle(title)
            .navigationSubtitleWhenSupported(CalendarLunar.date(day) ?? "")
            #if os(iOS)
            .navigationBarTitleDisplayMode(.inline)
            #endif
            .toolbar {
                SheetClose(action: close)
                ToolbarItem(placement: .primaryAction) {
                    Button(action: showDay) {
                        Text("Show Day [To-dos Calendar]")
                            .lineLimit(1)
                    }
                    .accessibilityIdentifier("todo.calendar.showDay")
                }
            }
            .navigationDestination(for: TodoDetailRoute.self) { route in
                TodoDetailView(todoID: route.id, onOpenAgent: onOpenAgent)
            }
        }
        // a to-do's page wants the whole screen; another day picked lists that day
        .onChange(of: path.isEmpty) { _, empty in if !empty { detent = .large } }
        .onChange(of: day) { path = [] }
        .sheet(item: $shownEvent) { event in
            CalendarEventSheet(event: event)
        }
        .sheet(item: $rescheduling) { todo in
            TodoRescheduleSheet(todo: todo, write: host?.write)
        }
        .sheet(item: $adding) { slot in
            if let host { host.newToDo(slot) } else { TodoQuickAddSheet(slot: slot, onCreated: onCreated) }
        }
        .onGeometryChange(for: CGFloat.self) { $0.frame(in: .global).minY } action: { top($0) } // perf-ok: only y, taken once per card (TodoCalendarView.cardTop)
        .accessibilityIdentifier("todo.calendar.dayCard")
    }

    /// "Wednesday, December 9", the year too when it is not this one.
    private var title: String {
        let thisYear = calendar.isDate(day, equalTo: .now, toGranularity: .year)
        return day.formatted(thisYear ? .dateTime.month(.wide).day().weekday(.wide)
                             : .dateTime.year().month(.wide).day().weekday(.wide))
    }

    @ViewBuilder private var list: some View {
        if entries.isEmpty {
            Text("Nothing due this day [To-dos Calendar]")
                .font(Theme.Font.body)
                .foregroundStyle(.secondary)
                .frame(maxWidth: .infinity)
                .padding(.top, Theme.Space.xl)
        } else {
            LazyVStack(alignment: .leading, spacing: Theme.Space.flush) {
                ForEach(entries) { e in
                    let todo = todo(of: e)
                    CalendarDayCardRow(
                        entry: e, project: todo?.project.flatMap { $0.isEmpty ? nil : TodoProjectLogic.name($0, in: projects.list) },
                        agent: todo.flatMap(Self.agent), focused: e.id == focus, tick: tick,
                        open: { open(e) },
                        reschedule: reschedules && !e.isEvent ? { rescheduling = todo } : nil)
                        .id(e.id)
                    if e.id != entries.last?.id {
                        Divider()
                            .padding(.leading, Theme.Space.page)
                    }
                }
            }
            .padding(.vertical, Theme.Space.xs)
        }
    }

    private func todo(of entry: CalendarEntry) -> TodoItem? {
        guard case .todo(let id) = entry.source else { return nil }
        return todos.first { $0.id == id }
    }

    private func open(_ entry: CalendarEntry) {
        switch entry.source {
        case .todo(let id): if let openOutside { openOutside(id) } else { path.append(TodoDetailRoute(id: id)) }
        case .event: shownEvent = entry
        }
    }

    /// Who works on it, as the session's own title names it (docs/design/DESIGN_SYSTEM.md 5.6): the Agent linked last,
    /// "+N" for the others; how many when that title only repeats the to-do's, or there is none.
    static func agent(_ todo: TodoItem) -> String? {
        let active = todo.agents.filter(\.isActive).sorted { ($0.linkedAt ?? .distantPast) > ($1.linkedAt ?? .distantPast) }
        guard let lead = active.first else { return nil }
        let title = (lead.title ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !title.isEmpty, title != todo.title else { return String(localized: "\(active.count) agents") }
        return active.count > 1 ? title + " " + String(localized: "+\(active.count - 1)") : title
    }
}

/// The day of a phone's month whose card is open (#21698): the line tapped there, if one was, and where the day was
/// tapped (Show Day opens the day level out of it).
struct CalendarDayPick: Equatable {
    var day: Date
    var focus: String? = nil
    var place = UnitPoint.center
}

/// A row of a day's card (#21698): the to-do's ring (an event's mark), its whole title, when (red once overdue), and
/// under it the state's dot and word with its project and Agent, as the list's row says them; marked when it is the
/// line tapped in the month.
struct CalendarDayCardRow: View {
    var entry: CalendarEntry
    var project: String?
    var agent: String?
    var focused = false
    var tick: ((CalendarEntry) -> Void)?
    var open: () -> Void
    var reschedule: (() -> Void)?

    var body: some View {
        let look = CalendarEntryLook(entry: entry)
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.m) {
            if entry.isEvent {
                CalendarEventMark(entry: entry)
                    .scaledFrame(width: Theme.Size.iconS)
            } else if let tick {
                CalendarTick(entry: entry) { tick(entry) }
                    .scaledFrame(width: Theme.Size.iconS)
            }
            Button(action: open) {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                        Text(entry.title)
                            .font(Theme.Font.bodyStrong)
                            .foregroundStyle(entry.done ? Color.secondary : Color.primary)
                            .strikethrough(entry.done)
                            .lineLimit(3)
                            .multilineTextAlignment(.leading)
                        Spacer(minLength: Theme.Space.s)
                        Text(entry.allDay ? String(localized: "All Day") : look.time)
                            .font(Theme.Font.caption)
                            .foregroundStyle(entry.overdue ? Theme.danger : Color.secondary)
                            .monospacedDigit()
                            .lineLimit(1)
                            .fixedSize()
                    }
                    details
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityElement(children: .ignore)
            .accessibilityLabel([look.spoken, project ?? "", agent ?? ""].filter { !$0.isEmpty }.joined(separator: ", "))
            .accessibilityAddTraits(focused ? [.isButton, .isSelected] : .isButton)
            .accessibilityIdentifier("todo.calendar.dayCardEntry")
            .modifier(RescheduleAction(reschedule: reschedule))
        }
        .padding(.horizontal, Theme.Space.page)
        .padding(.vertical, Theme.Space.m)
        .background(focused ? Theme.accent.opacity(Theme.CalendarGrid.tint) : Color.clear)
        .opacity(look.fade)
    }

    /// The line under the title: a to-do's state, project and Agent, high priority and a reminder; an event's calendar.
    @ViewBuilder private var details: some View {
        if entry.isEvent {
            if let name = entry.calendarName, !name.isEmpty {
                Text(name)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
        } else {
            let rest = [project, agent].compactMap { $0 }
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.sm) {
                Circle().fill(entry.state.todoTone.dot)
                    .scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
                (Text(entry.stateLabel).font(Theme.Font.labelStrong).foregroundStyle(entry.state.todoTone.text)
                 + Text(rest.isEmpty ? "" : " · " + rest.joined(separator: " · ")).font(Theme.Font.caption).foregroundStyle(.secondary))
                    .lineLimit(2)
                CalendarEntryMarks(entry: entry)
                    .font(Theme.Font.label)
            }
        }
    }
}

/// "Change Due Date…" on a row of the day's card for VoiceOver and Switch Control, as on the day's and the week's lines.
private struct RescheduleAction: ViewModifier {
    var reschedule: (() -> Void)?

    func body(content: Content) -> some View {
        if let reschedule {
            content.accessibilityAction(named: Text("Change Due Date…"), reschedule)
        } else {
            content
        }
    }
}
