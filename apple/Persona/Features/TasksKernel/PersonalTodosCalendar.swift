#if os(iOS)
import PersonaWire
import PersonalTodos
import SwiftUI
import TasksKernel

/// Personal To-dos as the to-dos calendar (#24892): `TodoCalendarView`, the calendar the To-dos page draws (Day,
/// Multi-Day, Month, Year, lunar dates, the phone's events, dragging, a day's card), over the module's calendar
/// (`GET /calendar`, docs/assistant/todos.md "Personal to-dos module") for the range it draws, as the web's Personal
/// To-dos calendar reads it. Its writes go through the module: a tick sets done, a move sets the due date with Undo, a
/// finger held on an empty slot opens the Personal To-do editor there; a to-do opens on its own page. A schedule-only
/// item (a task with a personal schedule) is moved here and opened rather than ticked: its completion is the task's.
struct PersonalTodosCalendar: View {
    let session: TasksKernelSession
    let store: PersonalTodosStore
    @Binding var mode: TodoCalendarMode
    @Binding var anchor: Date
    /// The page's "+" taps: New To-Do due on the day shown (`TodoCalendarView.newToDo`).
    var newToDo: Int
    let openDetail: (PersonalTodoID) -> Void
    let showList: () -> Void

    /// Saved here but not read back yet: drawn as saved meanwhile (`PersonalCalendarItems`).
    @State private var pending = PersonalCalendarItems.Pending()

    var body: some View {
        let range = TodoCalendarView.shownRange(mode, anchor: anchor)
        let read = Read(from: TodosLogic.dayKey(range.start), to: TodosLogic.dayKey(range.end), revision: storeRevision)
        let calendar = session.personalCalendar.value
        let items = calendar.map { PersonalCalendarItems.todos($0, pending: pending) } ?? []
        VStack(spacing: Theme.Space.flush) {
            if case .failed(let error, _) = session.personalCalendar {
                NoticeBanner(text: TasksKernelFormat.errorMessage(error), tone: .danger, symbol: Theme.Icon.error) {
                    Button(String(localized: "Retry [Tasks Kernel]")) {
                        Task { await load(read) }
                    }
                }
                .padding(.horizontal, Theme.Space.page)
                .accessibilityIdentifier("tasksKernel.personal.calendar.error")
            }
            TodoCalendarView(
                todos: items, mode: $mode, anchor: $anchor,
                open: { openDetail(PersonalTodoID(rawValue: $0)) }, showList: showList,
                state: { $0.isDone ? .done : .notStarted },
                tick: tick, newToDo: newToDo,
                host: TodoCalendarHost(write: write, newToDo: { slot in
                    AnyView(PersonalTodoEditorSheet(mode: .create, session: session, due: slot))
                }))
        }
        // the range drawn, read again after any change to the personal to-dos (the list's refresh after each write)
        .task(id: read) { await load(read) }
        .accessibilityIdentifier("tasksKernel.personal.calendar")
    }

    /// What is read: the range drawn, and the personal to-dos as the list last read them (a write refreshes the list).
    private struct Read: Equatable {
        var from: String
        var to: String
        var revision: PersonalCalendarItems.Revision
    }

    private var storeRevision: PersonalCalendarItems.Revision {
        PersonalCalendarItems.Revision(store.list.value ?? [])
    }

    private func load(_ read: Read) async {
        await session.loadPersonalCalendar(from: read.from, to: read.to, showDone: true)
        if let calendar = session.personalCalendar.value { pending.settle(with: calendar) }
    }

    /// A to-do's tick: done or open again; a schedule-only item opens, its completion being the task's.
    private func tick(_ todo: TodoItem) {
        let id = PersonalTodoID(rawValue: todo.id)
        guard !PersonalCalendarItems.isScheduleOnly(todo.id, in: session.personalCalendar.value) else { return openDetail(id) }
        Haptics.tap()
        let done = !todo.isDone
        pending.done[todo.id] = done
        Task {
            do {
                _ = try await session.editPersonalTodo(id, PersonalTodoEdit(done: done))
            } catch {
                pending.done[todo.id] = nil
                session.showToast(Toast(TasksKernelFormat.errorMessage(error), style: .error))
            }
        }
    }

    /// A move (a drop, Change Due Date…): drawn there at once, saved through the module, put back if it fails.
    private func write(_ todo: TodoItem, _ due: APIClient.TodoPlanChange.Due) -> Task<Bool, Never> {
        pending.due[todo.id] = due
        let plan = PersonalCalendarItems.plan(due)
        return Task {
            do {
                _ = try await session.editPersonalTodo(PersonalTodoID(rawValue: todo.id), PersonalTodoEdit(plan: plan))
                return true
            } catch {
                pending.due[todo.id] = nil
                session.showToast(Toast(TasksKernelFormat.errorMessage(error), style: .error))
                return false
            }
        }
    }
}

/// The module's calendar entries as the calendar's to-dos (#24892), and what was saved here and not read back yet.
enum PersonalCalendarItems {
    /// Ticks and moves saved from the calendar, drawn as saved until a read has them.
    struct Pending: Equatable {
        var done: [String: Bool] = [:]
        var due: [String: APIClient.TodoPlanChange.Due] = [:]

        /// Drops what a read has caught up with, and what it no longer lists (moved out of the range read).
        mutating func settle(with calendar: PersonalTodoCalendar) {
            let read = Dictionary(calendar.entries.map { ($0.id.rawValue, $0) }, uniquingKeysWith: { first, _ in first })
            done = done.filter { id, value in read[id].map { $0.done != value } ?? false }
            due = due.filter { id, value in read[id].map { PersonalCalendarItems.due(of: $0) != value } ?? false }
        }
    }

    /// A task with a personal schedule (`schedule_only`): moved here, completed on the task.
    static func isScheduleOnly(_ id: String, in calendar: PersonalTodoCalendar?) -> Bool {
        calendar?.entries.first { $0.id.rawValue == id }?.scheduleOnly == true
    }

    /// What the list last read, so the calendar is read again after a write anywhere on the page: how many, and the
    /// latest change.
    struct Revision: Equatable {
        var count: Int
        var latest: Date?

        init(_ items: [PersonalTodoItem]) {
            count = items.count
            latest = items.map(\.updatedAt).max()
        }
    }

    /// Each entry as a to-do due on its day (an all-day one) or at its moment, done or not, with its reminder mark;
    /// what was saved here and not read back drawn as saved.
    static func todos(_ calendar: PersonalTodoCalendar, pending: Pending = Pending()) -> [TodoItem] {
        calendar.entries.map { entry in
            let id = entry.id.rawValue
            let done = pending.done[id] ?? entry.done
            var todo = TodoItem(id: id, title: entry.title, doneAt: done ? (entry.dueAt ?? .distantPast) : nil)
            switch pending.due[id] ?? due(of: entry) {
            case .at(let at): todo.dueAt = at
            case .day(let day): todo.dueDate = day
            case .none: break
            }
            // the mark of an armed reminder; its time is on the to-do's page
            if entry.reminding && !done { todo.remindAt = entry.dueAt ?? .distantFuture }
            return todo
        }
    }

    static func due(of entry: PersonalTodoCalendar.Entry) -> APIClient.TodoPlanChange.Due {
        if !entry.allDay, let at = entry.dueAt { return .at(at) }
        return .day(entry.day)
    }

    /// A move as the module's edit: the one due field set, the other cleared.
    static func plan(_ due: APIClient.TodoPlanChange.Due) -> PersonalTodoPlan {
        switch due {
        case .at(let at): PersonalTodoPlan(dueAt: .set(TasksKernelFormat.rfc3339String(from: at)), dueDate: .clear)
        case .day(let day): PersonalTodoPlan(dueAt: .clear, dueDate: .set(day))
        case .none: PersonalTodoPlan(dueAt: .clear, dueDate: .clear)
        }
    }
}
#endif
