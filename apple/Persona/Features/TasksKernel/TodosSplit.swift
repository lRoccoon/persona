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
}

/// Which side of the To-dos place its sidebar entry asked for, once To-dos has split: Tasks or Personal To-dos.
@MainActor @Observable final class TodosSurfaceRequest {
    static let shared = TodosSurfaceRequest()
    var surface: TasksKernelSurface = .core

    /// The entry for `surface` was tapped: the place, open or opening, shows that side.
    func open(_ surface: TasksKernelSurface, then run: () -> Void) {
        self.surface = surface
        run()
    }
}
#endif
