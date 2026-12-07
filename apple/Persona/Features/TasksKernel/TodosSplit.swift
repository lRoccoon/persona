#if os(iOS)
import Observation

/// To-dos split into Personal To-dos and Tasks (#24893), as the web does it (`web/src/lib/todos-split.ts`): once the
/// hub announces the Task Kernel contracts (Labs › Task Kernel on), the sidebar and the More page list Personal To-dos
/// and Tasks in To-dos' place, under the same page keys as the web, and each opens the To-dos place on its own side
/// with no switch between them there. Personal To-dos is there from the first moment: until its module is up, its page
/// says how far it is (`PersonalTodosStartingView`), never To-dos again. With the Task Kernel off, To-dos stays.
enum TodosSplit {
    /// Whether To-dos has split, from the hub's features.
    nonisolated static func isOn(features: Set<String>) -> Bool {
        features.contains("tasks_contracts_v1")
    }

    /// Opens to-do `id` on its own side of the To-dos place when To-dos has split, for a link to it; false otherwise,
    /// for the caller to open its detail as it always has.
    @MainActor static func openTodo(_ id: String, model: AppModel = .shared) -> Bool {
        guard isOn(features: model.hubFeatures) else { return false }
        TodosSurfaceRequest.shared.open(todo: id) { model.showShellPage(.todos) }
        return true
    }
}

/// Which side of the To-dos place its sidebar entry asked for, once To-dos has split: Tasks or Personal To-dos; and a
/// to-do a link, the widget or Overview opened there, pushed once the place can (`TasksKernelPlaceView`).
@MainActor @Observable final class TodosSurfaceRequest {
    static let shared = TodosSurfaceRequest()
    var surface: TasksKernelSurface = .core
    /// A to-do to open on `surface`'s side, taken by the place when it pushes it.
    var detail: String?

    /// The entry for `surface` was tapped: the place, open or opening, shows that side.
    func open(_ surface: TasksKernelSurface, then run: () -> Void) {
        self.surface = surface
        run()
    }

    /// One to-do, on the side it belongs to: a task on Tasks, any other on Personal To-dos (`side(of:)`).
    func open(todo id: String, then run: () -> Void) {
        surface = Self.side(of: TodoStore.shared.todo(id: id))
        detail = id
        run()
    }

    /// Personal To-dos' calendar: the Overview's calendar card, the To-dos widgets.
    func openCalendar(then run: () -> Void) {
        surface = .personal
        StoredValue(wrappedValue: TodosViewMode.list, "todos.view").wrappedValue = .calendar
        run()
    }

    /// The side a to-do belongs to: an Agent's task on Tasks, a personal one on Personal To-dos; one this app has not
    /// read on Tasks, as the web opens it (`web/src/lib/todos-split.ts`).
    nonisolated static func side(of todo: TodoItem?) -> TasksKernelSurface {
        guard let todo else { return .core }
        return todo.isAgentTask ? .core : .personal
    }
}
#endif
