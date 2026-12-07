import EventKit
import SwiftUI

/// The to-dos page's two views (#2029): the list, or the calendar of the to-dos that have a due date.
enum TodosViewMode: String, CaseIterable {
    case list, calendar
}

/// How the to-dos list is grouped (#4352): by status section (the default), by the hub's due buckets (#19376, offered
/// only while the list's board carries them), by knowledge-base project (#7077, the web's grouping by project), or by
/// Pinned direction from the hub's direction tree, offered only by a hub that has one.
enum TodosGrouping: String, CaseIterable {
    case status, due, project, direction

    var title: String {
        switch self {
        case .status: String(localized: "Status")
        case .due: String(localized: "Due Date [To-dos Grouping]")
        case .project: String(localized: "Project")
        case .direction: String(localized: "Directions")
        }
    }

    /// The Group By menu's mark for it, as the Agents page's groupings have one each.
    var symbol: String {
        switch self {
        case .status: Theme.Icon.byState
        case .due: Theme.Icon.dueDate
        case .project: Theme.Icon.space
        case .direction: Theme.Icon.pin
        }
    }

    /// The grouping the list shows: the stored choice, but by status for Directions from a hub without the tree, and
    /// for By Due Date from a hub whose list has no due buckets (an older hub, or before the list is read), whatever was
    /// chosen against another hub.
    static func resolved(_ stored: TodosGrouping, hasTree: Bool, hasDue: Bool = false) -> TodosGrouping {
        switch stored {
        case .direction where !hasTree, .due where !hasDue: .status
        default: stored
        }
    }

    /// What the Group By menu offers: By Due Date only with the hub's due buckets, Directions only with its tree.
    static func offered(hasTree: Bool, hasDue: Bool = false) -> [TodosGrouping] {
        allCases.filter { ($0 != .due || hasDue) && ($0 != .direction || hasTree) }
    }
}

/// The top of the to-dos page: List | Calendar, and in the calendar Day | Week | Month; in the list, its grouping when
/// `grouping` is given. Each device keeps its choice.
struct TodosModeBar<ListControls: View>: View {
    @Binding var view: TodosViewMode
    @Binding var mode: TodoCalendarMode
    var grouping: Binding<TodosGrouping>? = nil
    /// The groupings the menu offers (the Mac's list keeps status and directions).
    var groupings: [TodosGrouping] = [.status, .direction]
    /// The list view's own controls at the trailing end, where the calendar has its day / week / month (the phone's
    /// filter and sort, #3740).
    @ViewBuilder var listControls: ListControls
    /// The calendar's options (Show Done): not for a calendar of open to-dos alone (To-dos' Upcoming, #10465).
    var options = true
    @StoredValue("todos.calendar.showDone") private var showDone = true
    @StoredValue("todos.calendar.monthStyle") private var monthStyle = TodoCalendarMonthStyle.stacked
    /// A phone's calendar goes up and down its levels as the system Calendar does (#18857), with a menu for the day
    /// level's one day or few; a wider one keeps the segmented Day · Week · Month · Year, as the iPad's Calendar.
    @Environment(\.horizontalSizeClass) private var sizeClass

    private var viewChoice: some View {
        SegmentedChoice(String(localized: "View"), [(value: TodosViewMode.list, label: String(localized: "List")), (value: .calendar, label: String(localized: "Calendar"))], selection: $view)
            .labelsHidden()
            .fixedSize()
            .accessibilityIdentifier("todos.view")
    }

    @ViewBuilder private var modeChoice: some View {
        if sizeClass == .compact {
            if mode == .day || mode == .week { dayLevelMenu }
            if mode == .month { monthStyleMenu }
        } else {
            if mode == .month { monthStyleMenu }
            SegmentedChoice(String(localized: "Calendar"), TodoCalendarMode.allCases.map { (value: $0, label: $0.label) }, selection: $mode)
                .labelsHidden()
                .fixedSize()
                .accessibilityIdentifier("todo.calendar.mode")
        }
    }

    /// The month's style (#18857, the system Calendar's month menu): stacked lines, compact dots, or dots over a list.
    private var monthStyleMenu: some View {
        Menu {
            Picker(String(localized: "Month"), selection: $monthStyle) {
                ForEach(TodoCalendarMonthStyle.allCases, id: \.self) { style in
                    Text(style.label).tag(style)
                }
            }
        } label: {
            HStack(spacing: Theme.Space.xs) {
                Text(monthStyle.label)
                    .lineLimit(1)
                ThemedIcon(Theme.Icon.choices)
                    .font(Theme.Font.label)
            }
        }
        .menuStyle(.button)
        .themedButton()
        .accessibilityIdentifier("todo.calendar.monthStyle")
    }

    /// One day or a few (#18857, the system Calendar's Single Day · Multi-Day): a phone's day level.
    private var dayLevelMenu: some View {
        Menu {
            Picker(String(localized: "Calendar"), selection: $mode) {
                Text(TodoCalendarMode.day.dayLevelLabel).tag(TodoCalendarMode.day)
                Text(TodoCalendarMode.week.dayLevelLabel).tag(TodoCalendarMode.week)
            }
        } label: {
            HStack(spacing: Theme.Space.xs) {
                Text(mode.dayLevelLabel)
                    .lineLimit(1)
                ThemedIcon(Theme.Icon.choices)
                    .font(Theme.Font.label)
            }
        }
        .menuStyle(.button)
        .themedButton()
        .accessibilityIdentifier("todo.calendar.dayLevel")
    }

    private var optionsMenu: some View {
        Menu {
            Toggle(String(localized: "Show Done"), isOn: $showDone)
        } label: {
            ThemedIcon(Theme.Icon.options)
        }
        .menuStyle(.button)
        .themedButton()
        .accessibilityLabel(Text("Calendar Options"))
        .accessibilityIdentifier("todo.calendar.options")
    }

    var body: some View {
        if view == .calendar {
            // At the interface's largest size the three controls do not fit one row: the day / week / month choice drops under.
            ViewThatFits(in: .horizontal) {
                bar
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    HStack(spacing: Theme.Space.m) {
                        viewChoice
                        Spacer(minLength: Theme.Space.s)
                        if options { optionsMenu }
                    }
                    modeChoice
                }
                .padding(.horizontal, Theme.Space.page)
                .padding(.vertical, Theme.Space.xs)
            }
        } else {
            bar
        }
    }

    private var bar: some View {
        HStack(spacing: Theme.Space.m) {
            viewChoice
            Spacer(minLength: Theme.Space.s)
            if view == .list, let grouping {
                // A grouping control, not a filter chip (docs/design/DESIGN_SYSTEM.md "List controls").
                Menu {
                    Picker("Group By", selection: grouping) {
                        ForEach(groupings, id: \.self) { g in Text(g.title).tag(g) }
                    }
                } label: {
                    // A button's text is never cut: when the word does not fit, the mark alone stands for it.
                    ViewThatFits(in: .horizontal) {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(grouping.wrappedValue.symbol)
                            Text(grouping.wrappedValue.title).lineLimit(1)
                        }
                        ThemedIcon(grouping.wrappedValue.symbol)
                    }
                }
                .menuStyle(.button)
                .themedButton()
                .accessibilityLabel(Text("Group By"))
                .accessibilityValue(Text(grouping.wrappedValue.title))
                .accessibilityIdentifier("todos.grouping")
            }
            if view == .calendar {
                modeChoice
                if options { optionsMenu }
            } else {
                listControls
            }
        }
        .padding(.horizontal, Theme.Space.page)
        .padding(.vertical, Theme.Space.xs)
    }
}

extension TodosModeBar where ListControls == EmptyView {
    init(view: Binding<TodosViewMode>, mode: Binding<TodoCalendarMode>, grouping: Binding<TodosGrouping>? = nil, options: Bool = true) {
        self.init(view: view, mode: mode, grouping: grouping, listControls: { EmptyView() }, options: options)
    }
}

extension TodoCalendarMode {
    var label: String {
        switch self {
        case .day: String(localized: "Day")
        case .week: String(localized: "Week")
        case .month: String(localized: "Month")
        case .year: String(localized: "Year")
        }
    }

    /// A phone's day level (#18857): one day, or a few (the week's mode there).
    var dayLevelLabel: String {
        self == .week ? String(localized: "Multi-Day [To-dos Calendar]") : String(localized: "Single Day [To-dos Calendar]")
    }
}

/// The to-dos as a calendar (#2029, docs/assistant/todos.md "Calendar"): a day, a week or a month of those with a due
/// date, drawn as the list draws them (state, overdue, done, priority, reminder). Tapping one opens it, a finger held
/// on the empty axis makes a new one due there (#18857); those without a due date are counted under it, a tap from the
/// list. On iOS a to-do is moved by dragging it to another time or day (#2045, `TodoCalendarDrag.swift`).
struct TodoCalendarView: View {
    @Environment(\.tabIsActive) private var inFront
    @Environment(\.locale) private var locale
    @Environment(\.displayScale) private var displayScale
    /// One device pixel: the calendar's edges.
    private var pixel: CGFloat { 1 / displayScale }
    var todos: [TodoItem]
    @Binding var mode: TodoCalendarMode
    /// The day shown, or one of the week or month shown (the page's "+" makes a to-do due on it).
    @Binding var anchor: Date
    /// Opens a to-do: the phone pushes its page, the Mac shows it beside the calendar.
    var open: (String) -> Void
    /// Back to the list ("N without a due date").
    var showList: () -> Void
    /// Where each to-do stands, for its colour: given by the V1 list from the hub's view (#10465, Upcoming's calendar);
    /// nil works it out from its Agents' sessions, as the to-dos page always has.
    var state: ((TodoItem) -> TaskState)? = nil
    /// A finger held on an empty slot (#18857): given by the V1 list, whose New To-Do saves on the device first (#10465);
    /// nil opens the calendar's own sheet (`TodoQuickAddSheet`), as the to-dos page always has.
    var add: ((TodoCalendarSlot) -> Void)? = nil
    /// A to-do's tick (#18857): given by the V1 list, whose tick has its own Undo and asks before stopping an Agent;
    /// nil marks it done or open again here with Undo in the toast, as the to-dos list's swipe does.
    var tick: ((TodoItem) -> Void)? = nil
    /// The page's "+" taps: New To-Do due on the day shown, or over a day's card on its day (#21698; the page can't show
    /// a sheet while the card is up).
    var newToDo = 0
    var scope = TodoScope.all
    var onCreated: ((TodoItem) -> Void)? = nil
    /// A page whose to-dos are not the to-dos store's (Personal To-dos, #24892): saves a moved one itself
    /// (`TodoCalendarWrite`), makes a new one with its own sheet in place of `TodoQuickAddSheet` (a finger held on an
    /// empty slot, the page's "+", a day's card's "+"), and has a day's card open one on its own page: the card closes
    /// and `open` opens it. Nil for the to-dos page's calendars, which keep the store, the sheet and the card's page.
    var host: TodoCalendarHost? = nil

    private var visibleTodos: [TodoItem] { scope == .all ? todos : todos.filter(scope.matches) }

    @StoredValue("todos.calendar.showDone") private var showDone = true
    @StoredValue("todos.calendar.monthStyle") private var monthStyle = TodoCalendarMonthStyle.stacked
    /// The phone's calendar events, once turned on in Settings › Phone Data (#18857, `PhoneCalendarEvents`): read for the
    /// range shown, again when the phone's calendar changes; never asked for here.
    @StoredValue(PhoneCalendarEvents.enabledKey) private var showEvents = false
    @State private var phoneEvents: [CalendarEntry] = []
    @State private var calendarChanges = 0
    /// An event tapped: what it is, read only.
    @State private var shownEvent: CalendarEntry?
    /// The month in sight while the months scroll: the Back above names its year (the anchor stays the picked day).
    @State private var monthInSight: Date?
    @State private var adding: TodoCalendarSlot?
    /// A to-do whose due date is set from its "Change Due Date…" (#2045).
    @State private var rescheduling: TodoItem?
    /// A to-do is being dragged: a sideways move carries it, it doesn't turn the page.
    @State private var carrying = false
    /// A new to-do is being placed or the axis pinched: the pages hold still too.
    @State private var pageHeld = false
    /// The levels' zoom (#18857): where the level below sits in the one above, and which way the change goes.
    @State private var zoom = CalendarZoom()
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    /// Today's taps: the axis scrolls back to the moment even when today is already shown.
    @State private var todayTaps = 0
    /// Where the day's or the week's axis is scrolled, shared by its pages (#18857): a day turned in keeps the hours.
    @State private var axisY: CGFloat?
    /// The day level last shown, a day or a few days (a week on an iPad): what a day picked in the month opens in.
    @StoredValue("todos.calendar.dayLevel") private var dayLevel = TodoCalendarMode.day
    /// A phone's month, Stacked and Compact (#21698): a day tapped opens its card, which lists it whole.
    @State private var cardShown = false
    @State private var card = CalendarDayPick(day: .now)
    @State private var cardDetent: PresentationDetent = .medium
    /// The card's top in the window at half height, measured once it is up: the months keep the picked week above it.
    @State private var cardTop: CGFloat?
    /// An Agent opened from a to-do's page in the card: opened once the card has gone.
    @State private var cardAgent: SessionKey?
    /// A to-do tapped in the card of a page that opens it on its own page (`host`): opened once the card has gone.
    @State private var cardTodo: String?
    /// The page's "+" with the card up: New To-Do over it.
    @State private var cardAdding: TodoCalendarSlot?
    #if DEBUG
    /// The `-openRescheduleTitled` sheet came up (then it isn't asked for again).
    @State private var debugRescheduleShown = false
    /// `-calendarStartsAt` was applied (once: the UI tests' taps change the level after it).
    @State private var debugStarted = false
    #endif

    private let calendar = TodoCalendar.userCalendar

    var body: some View {
        GeometryReader { geo in
            let wide = geo.size.width >= Theme.CalendarGrid.wide
            VStack(spacing: Theme.Space.flush) {
                header(wide: wide)
                // one level at a time, each zooming out of or into its place in the other (`CalendarZoom`)
                ZStack {
                    content(wide: wide)
                        .id(mode)
                        .transition(.calendarZoom(zoom))
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
                .clipped()
                    .background(Theme.CalendarGrid.ground)
                    .overlay(alignment: .top) {
                        Rectangle().fill(Theme.CalendarGrid.line).frame(height: pixel)
                    }
                undatedBar
            }
        }
        .onChange(of: mode, initial: true) { _, mode in
            if mode == .day || mode == .week { dayLevel = mode }
            // the card is the month's
            if mode != .month { cardShown = false }
        }
        #if DEBUG
        // `-calendarStartsAt day|week|month|year`: the UI tests' first level, as if picked (not the argument domain's
        // value of the stored mode, which a tap could not change)
        .onAppear {
            guard !debugStarted else { return }
            debugStarted = true
            // `-calendarMonthStyle stacked|compact|list`: the month's style the tests start from
            if let style = UserDefaults.standard.string(forKey: "calendarMonthStyle").flatMap(TodoCalendarMonthStyle.init) {
                monthStyle = style
            }
            if let level = UserDefaults.standard.string(forKey: "calendarStartsAt").flatMap(TodoCalendarMode.init) { mode = level }
        }
        #endif
        .sheet(item: $adding) { slot in
            if let host { host.newToDo(slot) } else { TodoQuickAddSheet(slot: slot, onCreated: onCreated) }
        }
        .sheet(isPresented: $cardShown, onDismiss: cardGone) {
            dayCard
        }
        .onChange(of: newToDo) {
            if cardShown { cardAdding = TodoCalendarSlot(day: card.day, time: nil) } else { adding = TodoCalendarSlot(day: anchor, time: nil) }
        }
        // another assistant made current: the to-dos are its now, and one being written was the one before's
        .onChange(of: AppModel.shared.assistantSwitches) {
            adding = nil
            cardShown = false
        }
        .sheet(item: $shownEvent) { event in
            CalendarEventSheet(event: event)
        }
        .task(id: EventsRead(range: showEvents && mode != .year ? shownRange : nil, changes: calendarChanges)) {
            guard showEvents, mode != .year else {
                phoneEvents = []
                return
            }
            let read = await PhoneCalendarEvents.shared.entries(in: shownRange)
            if !Task.isCancelled { phoneEvents = read }
        }
        .onReceive(NotificationCenter.default.publisher(for: .EKEventStoreChanged)) { _ in
            if showEvents { calendarChanges += 1 }
        }
        .sheet(item: $rescheduling) { todo in
            TodoRescheduleSheet(todo: todo, write: host?.write)
                #if DEBUG
                .onAppear {
                    debugRescheduleShown = true
                    CalendarDragTrace.shared.note("sheet shown") // i18n-ignore: DEBUG trace
                }
                .onDisappear { CalendarDragTrace.shared.note("sheet gone") } // i18n-ignore: DEBUG trace
                #endif
        }
        #if DEBUG
        // `-openRescheduleTitled <text>`: the first to-do whose title has it opens its "Change Due Date…" (the UI test
        // of the way without dragging, screenshots). A sheet asked for during the page's push or the switch to the
        // calendar can be dropped: it is asked for again until it is up. Each way out is in the drag trace.
        .task(id: todos.count) {
            guard let match = UserDefaults.standard.string(forKey: "openRescheduleTitled") else { return }
            let trace = CalendarDragTrace.shared
            guard !debugRescheduleShown else { return trace.note("sheet: shown before") } // i18n-ignore: DEBUG trace
            guard let todo = todos.first(where: { $0.title.contains(match) }) else {
                return trace.note("sheet: no to-do of \(todos.count)") // i18n-ignore: DEBUG trace
            }
            for attempt in 1...10 {
                try? await Task.sleep(for: .milliseconds(800))
                if Task.isCancelled { return trace.note("sheet: stopped at \(attempt)") } // i18n-ignore: DEBUG trace
                guard !debugRescheduleShown else { return }
                trace.note("sheet asked \(attempt)") // i18n-ignore: DEBUG trace
                rescheduling = nil
                try? await Task.sleep(for: .milliseconds(100))
                rescheduling = todo
            }
        }
        #endif
    }

    // MARK: What is shown

    /// The entries of what is shown and of the pages either side: for a day or a few days the weeks around (the strip
    /// turns a week), for a month the months around, for a year the years around.
    private var entries: [CalendarEntry] {
        let source = TodoEntrySource(todos: visibleTodos, state: state ?? sessionState, showDone: showDone)
        let range = shownRange
        let todos = source.entries(in: range, calendar: calendar, now: .now)
        // the phone's events (#18857), read for this range in `.task` (a mode or day changed meanwhile: the ones in it)
        guard showEvents, mode != .year else { return todos }
        return todos + phoneEvents.filter { $0.start < range.end && ($0.end ?? $0.start) > range.start }
    }

    private var shownRange: DateInterval { Self.shownRange(mode, anchor: anchor, calendar: calendar) }

    /// What a calendar at `mode` around `anchor` draws, the pages either side included: what a page that reads its
    /// to-dos by dates reads (Personal To-dos, #24892).
    static func shownRange(_ mode: TodoCalendarMode, anchor: Date, calendar: Calendar = TodoCalendar.userCalendar) -> DateInterval {
        let unit: TodoCalendarMode = mode == .day ? .week : mode
        let pages = switch mode {
        case .year: TodoCalendarYear.around
        case .month: Theme.CalendarGrid.monthSpan
        default: 1
        }
        let before = TodoCalendar.range(unit, anchor: TodoCalendar.step(anchor, mode: unit, by: -pages, calendar: calendar), calendar: calendar)
        let after = TodoCalendar.range(unit, anchor: TodoCalendar.step(anchor, mode: unit, by: pages, calendar: calendar), calendar: calendar)
        return DateInterval(start: before.start, end: after.end)
    }

    /// What the phone's events are read for: the range shown (none for the year, which counts to-dos, or while they are
    /// off), and the phone's calendar's changes counted.
    private struct EventsRead: Equatable {
        var range: DateInterval?
        var changes: Int
    }

    /// What a finger held on an empty slot makes: the caller's New To-Do, else the calendar's own sheet.
    private func addAt(_ slot: TodoCalendarSlot) {
        if let add { add(slot) } else { adding = slot }
    }

    /// Each to-do's state from its Agents' sessions (every session read, so only without `state`).
    private var sessionState: (TodoItem) -> TaskState {
        let lookup = TodosLogic.makeSessionLookup(AppModel.shared.allSessions(inFront: inFront))
        let all = todos
        let views = TodoStore.shared.views
        return { TodosLogic.resolvedTodoStatus($0, in: all, lookup: lookup, views: views) }
    }

    @ViewBuilder private func content(wide: Bool) -> some View {
        let compact = !wide
        let entries = entries
        switch mode {
        case .day:
            VStack(spacing: Theme.Space.flush) {
                TodoCalendarWeekStrip(anchor: anchor, entries: entries, shown: [anchor], pick: { go(to: $0) },
                                      turn: { turn(weeks: $0) })
                    .padding(.top, Theme.Space.s)
                CalendarDateLine(day: anchor)
                CalendarPager(enabled: !carrying && !pageHeld, turn: { turn(by: $0, compact: compact) }) { i in
                    let day = calendar.startOfDay(for: TodoCalendar.step(anchor, mode: .day, by: i, calendar: calendar))
                    TodoCalendarTimeline(
                        days: [day], entries: TodoCalendar.on(day, entries, calendar: calendar),
                        narrow: false, showsDayHeader: false, open: openEntry, pickDay: { go(to: $0) }, add: addAt,
                        moves: moves, tick: tickEntry, refocus: todayTaps, axisY: $axisY, leads: i == 0,
                        holdPage: { pageHeld = $0 })
                }
            }
        case .week:
            // a phone's few days (the system Calendar's Multi-Day), under the week's strip; an iPad's whole week
            VStack(spacing: Theme.Space.flush) {
                if compact {
                    TodoCalendarWeekStrip(anchor: anchor, entries: entries,
                                          shown: TodoCalendar.days(.week, anchor: anchor, calendar: calendar, compact: true),
                                          pick: { go(to: $0) }, turn: { turn(weeks: $0) })
                }
                CalendarPager(enabled: !carrying && !pageHeld, turn: { turn(by: $0, compact: compact) }) { i in
                    let around = TodoCalendar.step(anchor, mode: .week, by: i, calendar: calendar, compact: compact)
                    TodoCalendarTimeline(
                        days: TodoCalendar.days(.week, anchor: around, calendar: calendar, compact: compact), entries: entries,
                        narrow: false, showsDayHeader: true, open: openEntry, pickDay: { show(.day, $0) }, add: addAt,
                        moves: moves, tick: tickEntry, refocus: todayTaps, axisY: $axisY, leads: i == 0,
                        holdPage: { pageHeld = $0 })
                }
            }
            .padding(.top, Theme.Space.s)
        case .month:
            // a phone's Stacked and Compact open a day's card (#21698); an iPad's month opens its day level
            TodoCalendarMonth(anchor: anchor, entries: entries, wide: wide, style: monthStyle, refocus: todayTaps,
                              open: openEntry, pickDay: { day, place in
                                  if monthStyle == .list { go(to: day) } else if wide { zoomIn(dayLevel, day, from: place) } else {
                                      showCard(CalendarDayPick(day: day, place: place))
                                  }
                              }, shown: { monthInSight = $0 }, tick: tickEntry, moves: moves,
                              picked: cardShown ? card.day : nil,
                              pickLine: wide ? nil : { day, e in
                                  showCard(CalendarDayPick(day: day, focus: e.id,
                                                           place: zoom.place(of: day, inMonthStyle: monthStyle, calendar: calendar)))
                              },
                              cover: cardShown && cardDetent == .medium ? cardTop : nil)
                .padding(.top, Theme.Space.s)
        case .year:
            TodoCalendarYear(anchor: anchor, entries: entries, refocus: todayTaps) { month, place in zoomIn(.month, month, from: place) }
        }
    }

    // MARK: A day's card (#21698)

    /// The card of a day of a phone's month: half the screen, the months above it still scrolled and tapped (another
    /// day changes what it lists), dragged up to the whole screen, down to close.
    private var dayCard: some View {
        TodoCalendarDayCard(
            day: card.day, entries: TodoCalendar.on(card.day, entries, calendar: calendar), todos: todos, focus: card.focus,
            tick: tickEntry, reschedules: moves != nil, host: host,
            openOutside: host == nil ? nil : { id in
                cardTodo = id
                cardShown = false
            },
            showDay: {
                let picked = card
                cardShown = false
                zoomIn(dayLevel, picked.day, from: picked.place)
            },
            close: { cardShown = false },
            onOpenAgent: { key in
                cardAgent = key
                cardShown = false
            },
            detent: $cardDetent, adding: $cardAdding, onCreated: onCreated,
            top: { y in if cardTop == nil, cardDetent == .medium { cardTop = y } })
        .presentationDetents([.medium, .large], selection: $cardDetent)
        .presentationDragIndicator(.visible)
        .presentationBackgroundInteraction(.enabled(upThrough: .medium))
        .presentationContentInteraction(.resizes)
    }

    /// A day tapped in a phone's month, or one of its lines: its card, open already or rising.
    private func showCard(_ pick: CalendarDayPick) {
        card = pick
        cardShown = true
    }

    /// The card has gone: at half height again next time, measured again; an Agent opened in it opens now, and a
    /// to-do a page opens on its own page (`host`).
    private func cardGone() {
        cardDetent = .medium
        cardTop = nil
        if let id = cardTodo {
            cardTodo = nil
            open(id)
        }
        guard let key = cardAgent else { return }
        cardAgent = nil
        openTodoAgentChat(key, in: AppModel.shared, push: nil)
    }

    private func openEntry(_ entry: CalendarEntry) {
        switch entry.source {
        case .todo(let id): open(id)
        case .event: shownEvent = entry
        }
    }

    /// A to-do's tick: done, or open again once done (#18857).
    private func tickEntry(_ entry: CalendarEntry) {
        guard case .todo(let id) = entry.source,
              let todo = todos.first(where: { $0.id == id }) ?? TodoStore.shared.todo(id: id) else { return }
        if let tick { return tick(todo) }
        Haptics.tap()
        TodoDoneUndo.set(todo, done: !entry.done)
    }

    // MARK: Moving one (#2045)

    /// What the grids do with a to-do moved on them: iOS and iPadOS only (the Mac app is frozen).
    private var moves: CalendarMoves? {
        #if os(iOS)
        return CalendarMoves(
            drop: { entry, drop in
                guard case .todo(let id) = entry.source, TodoCalendar.moves(entry, to: drop, calendar: calendar) else { return }
                let due = TodoCalendar.due(drop, calendar: calendar)
                if let host, let todo = todos.first(where: { $0.id == id }) {
                    TodoCalendarMove.save(todo, to: due, write: host.write)
                } else {
                    TodoCalendarMove.save(id, to: due)
                }
            },
            reschedule: { entry in
                guard case .todo(let id) = entry.source else { return }
                rescheduling = host == nil ? TodoStore.shared.todo(id: id) : todos.first { $0.id == id }
            },
            carrying: { carrying = $0 })
        #else
        return nil
        #endif
    }

    // MARK: Moving around

    /// The period's row (#18857): on a phone the system Calendar's Back to the level above ("‹ November", "‹ 2026";
    /// the year's own name at the top), and Today; on an iPad the period's title, a tap on it going up a level, with
    /// Today and previous / next, as the system Calendar there.
    private func header(wide: Bool) -> some View {
        HStack(spacing: Theme.Space.s) {
            let title = TodoCalendar.title(mode, anchor: anchor, calendar: calendar, locale: locale, compact: !wide)
            if !wide {
                // the year has its own name over its months; the months' Back names the year of the one in sight
                if let up = TodoCalendar.upTitle(mode, anchor: mode == .month ? monthInSight ?? anchor : anchor,
                                                 calendar: calendar, locale: locale) {
                    Button(action: goUp) {
                        HStack(spacing: Theme.Space.xxs) {
                            ThemedIcon(Theme.Icon.back)
                                .font(Theme.Font.bodyStrong)
                            Text(up)
                                .font(Theme.Font.heading)
                        }
                        .lineLimit(1)
                        .foregroundStyle(Theme.accent)
                        .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .scaledFrame(minHeight: Theme.Size.tapTarget)
                    .accessibilityLabel(String(localized: "Back to \(up) [To-dos Calendar]"))
                    .accessibilityIdentifier("todo.calendar.up")
                }
            } else if mode != .year {
                // the year has its own name over its months
                Button(action: goUp) {
                    ViewThatFits(in: .horizontal) {
                        Text(title).font(Theme.Font.title)
                        Text(title).font(Theme.Font.heading).minimumScaleFactor(0.6)
                    }
                    .lineLimit(1)
                    .foregroundStyle(Color.primary)
                }
                .buttonStyle(.plain)
                .accessibilityElement(children: .ignore)
                .accessibilityLabel(title)
                .accessibilityAddTraits(.isHeader)
                .accessibilityIdentifier("todo.calendar.title")
            }
            Spacer(minLength: Theme.Space.s)
            Button {
                go(to: .now)
                todayTaps += 1
            } label: {
                Text("Today").lineLimit(1)
            }
            .themedButton()
            .accessibilityIdentifier("todo.calendar.today")
            if wide {
                Button { step(-1, wide: wide) } label: { ThemedIcon(Theme.Icon.back) }
                    .themedButton()
                    .accessibilityLabel(Text("Previous"))
                    .accessibilityIdentifier("todo.calendar.previous")
                Button { step(1, wide: wide) } label: { ThemedIcon(Theme.Icon.forward) }
                    .themedButton()
                    .accessibilityLabel(Text("Next"))
                    .accessibilityIdentifier("todo.calendar.next")
            }
        }
        .padding(.horizontal, Theme.Space.page)
        .padding(.vertical, Theme.Space.xs)
    }

    /// Up a level: a day's or a few days' month, a month's year (the year of the month in sight), closing into its
    /// place there.
    private func goUp() {
        guard let up = mode.up else { return }
        let from = mode == .month ? monthInSight ?? anchor : anchor
        zoom.anchor = up == .year ? zoom.place(ofMonth: from, calendar: calendar)
            : zoom.place(of: from, inMonthStyle: monthStyle, calendar: calendar)
        zoom.way = reduceMotion ? 0 : -1
        withAnimation(Theme.Motion.layout) {
            if mode == .month, let month = monthInSight { anchor = month }
            monthInSight = nil
            mode = up
        } completion: {
            zoom.way = 0
        }
    }

    /// Down a level from the place tapped in the one shown: a year's month, a month's day.
    private func zoomIn(_ level: TodoCalendarMode, _ day: Date, from place: UnitPoint) {
        zoom.anchor = place
        zoom.way = reduceMotion ? 0 : 1
        withAnimation(Theme.Motion.layout) {
            anchor = day
            mode = level
        } completion: {
            zoom.way = 0
        }
    }

    private func step(_ n: Int, wide: Bool) {
        go(to: TodoCalendar.step(anchor, mode: mode, by: n, calendar: calendar, compact: !wide))
    }

    /// A page turned by a swipe: already in place, so without animation (`CalendarPager`).
    private func turn(by n: Int, compact: Bool) {
        anchor = TodoCalendar.step(anchor, mode: mode, by: n, calendar: calendar, compact: compact)
    }

    /// The strip swiped to another week: the same weekday there.
    private func turn(weeks n: Int) {
        anchor = TodoCalendar.step(anchor, mode: .week, by: n, calendar: calendar)
    }

    private func go(to day: Date) {
        withAnimation(Theme.Motion.layout) { anchor = day }
    }

    private func show(_ mode: TodoCalendarMode, _ day: Date) {
        withAnimation(Theme.Motion.layout) {
            anchor = day
            self.mode = mode
        }
    }


    // MARK: Without a due date

    @ViewBuilder private var undatedBar: some View {
        let count = TodoCalendar.undatedCount(visibleTodos, calendar: calendar)
        if count > 0 {
            Button(action: showList) {
                HStack(spacing: Theme.Space.sm) {
                    ThemedIcon(Theme.Icon.listView)
                        .foregroundStyle(.secondary)
                    Text("\(count) without a due date")
                        .foregroundStyle(.secondary)
                    Text("See List")
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(Theme.accent)
                }
                .font(Theme.Font.caption)
                .lineLimit(1)
                .padding(.horizontal, Theme.Space.page)
                .padding(.vertical, Theme.Space.s)
                .frame(maxWidth: .infinity)
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .background(Theme.CalendarGrid.ground)
            .overlay(alignment: .top) {
                Rectangle().fill(Theme.CalendarGrid.line).frame(height: pixel)
            }
            .accessibilityIdentifier("todo.calendar.undated")
            .debugDragTrace()
        }
    }
}

/// A page's own ways with the calendar's to-dos (`TodoCalendarView.host`), for to-dos that are not the to-dos
/// store's: Personal To-dos (#24892).
struct TodoCalendarHost {
    /// Saves a moved to-do's due date (`TodoCalendarWrite`).
    var write: TodoCalendarWrite
    /// The sheet that makes a new to-do due at a slot.
    var newToDo: (TodoCalendarSlot) -> AnyView
}

/// A new to-do made on the calendar: due where it was tapped (a moment, or the day), a title to type; the rest is set
/// on its page.
struct TodoQuickAddSheet: View {
    var onCreated: ((TodoItem) -> Void)?
    @Environment(\.dismiss) private var dismiss
    @State private var store = TodoStore.shared
    var slot: TodoCalendarSlot

    @State private var title = ""
    @State private var allDay: Bool
    @State private var due: Date
    @State private var saving = false
    @FocusState private var typing: Bool

    init(slot: TodoCalendarSlot, onCreated: ((TodoItem) -> Void)? = nil) {
        self.slot = slot
        self.onCreated = onCreated
        _allDay = State(initialValue: slot.time == nil)
        _due = State(initialValue: slot.time ?? Calendar.current.date(bySettingHour: TodoCalendar.morning + 1, minute: 0, second: 0, of: slot.day) ?? slot.day)
    }

    private var trimmed: String { title.trimmingCharacters(in: .whitespacesAndNewlines) }

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    TextField(String(localized: "Title"), text: $title)
                        .lineLimit(1)
                        .focused($typing)
                        .onSubmit(add)
                        .accessibilityIdentifier("todo.calendar.newTitle")
                }
                Section {
                    FormDatePicker("Due", selection: $due, displayedComponents: allDay ? [.date] : [.date, .hourAndMinute],
                                   identifier: "todo.calendar.newDue")
                    Toggle(String(localized: "All Day"), isOn: $allDay)
                        .accessibilityIdentifier("todo.calendar.newAllDay")
                } footer: {
                    Text("Set a reminder, the priority and notes on the to-do's page.")
                }
            }
            .themedPage()
            .navigationTitle("New To-Do")
            #if os(iOS)
            .navigationBarTitleDisplayMode(.inline)
            #endif
            .toolbar {
                SheetClose { dismiss() }
                SheetConfirm(id: "todo.calendar.newAdd", name: String(localized: "Add [Beautiful U I Bridge 7a8a11]"),
                             disabled: trimmed.isEmpty || saving, action: add)
            }
        }
        .formSheetDetents([.medium])
        .onAppear { typing = true }
    }

    private func add() {
        guard !trimmed.isEmpty, !saving else { return }
        saving = true
        let when: APIClient.TodoPlanChange.Due = allDay ? .day(TodoPlanText.day(due)) : .at(due)
        // The sheet closes only once the to-do is saved: a failed save keeps what was typed.
        Task {
            do {
                let todo = try await store.create(title: trimmed, due: when)
                dismiss()
                onCreated?(todo)
            } catch {
                saving = false
                AppModel.shared.show(error)
            }
        }
    }
}
