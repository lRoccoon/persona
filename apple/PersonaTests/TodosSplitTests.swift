import Foundation
import PersonaNavigationSchedules
import PersonaWire
import PersonalTodos
import TasksKernel
import Testing
@testable import Persona

/// To-dos split into Personal To-dos and Tasks on the iPhone (#24893): the pages the sidebar and More list, the
/// Personal To-dos module's state on the assistant, and how its page reads a failure while the module is not up.
@MainActor
struct TodosSplitTests {
    private func keys(split: Bool, todos: Bool = true) -> [String] {
        SidebarNavigationCatalog.availablePages(hasMessages: false, hasStarred: false, hasTodos: todos, todosSplit: split,
                                                hasHealth: false, extensionPages: []).map(\.id.rawValue)
    }

    @Test func theHubsTaskKernelSplitsToDos() {
        #expect(TodosSplit.isOn(features: ["tasks_contracts_v1", "modules"]))
        #expect(!TodosSplit.isOn(features: ["modules", "module.personal-todos"]))
        #expect(!TodosSplit.isOn(features: []))
    }

    @Test func splitListsPersonalToDosAndTasksInToDosPlaceUnderTheWebsKeys() {
        let split = keys(split: true)
        #expect(!split.contains("todos"))
        #expect(split == ["inbox", "personal-todos", "tasks", "routines", "kb", "machines"])
        #expect(keys(split: false) == ["inbox", "todos", "routines", "kb", "machines"])
        // a hub without to-dos has neither
        #expect(!keys(split: true, todos: false).contains("tasks"))
    }

    @Test func theModulesStateSaysWhetherItIsOnAndRunning() throws {
        func state(_ json: String) throws -> PersonalTodosModuleSwitch.State {
            try JSONDecoder().decode(PersonalTodosModuleSwitch.State.self, from: Data(json.utf8))
        }
        let off = try state(#"{"enabled":[],"disabled":[],"opt_in":["personal-todos"],"loaded":[],"restart_required":false}"#)
        #expect(!off.isOn && !off.isLoaded)
        let waiting = try state(#"{"enabled":["personal-todos"],"loaded":[],"restart_required":true}"#)
        #expect(waiting.isOn && !waiting.isLoaded)
        let running = try state(#"{"loaded":["personal-todos"]}"#)
        #expect(running.isOn && running.isLoaded)
        let turnedOff = try state(#"{"disabled":["personal-todos"],"loaded":["personal-todos"]}"#)
        #expect(!turnedOff.isOn && turnedOff.isLoaded)
    }

    @Test func aRestartingAssistantIsWaitedForAndAnOlderOneToldToUpdate() {
        #expect(PersonalTodosStartingView.isOffline(TaskRequestError.http(status: 503, code: "assistant_offline", message: nil)))
        #expect(!PersonalTodosStartingView.isOffline(TaskRequestError.http(status: 409, code: "manager_quiesced", message: nil)))
        #expect(PersonalTodosStartingView.isUnsupported(TaskRequestError.http(status: 404, code: nil, message: nil)))
        #expect(!PersonalTodosStartingView.isUnsupported(TaskRequestError.http(status: 500, code: nil, message: nil)))
        #expect(!PersonalTodosStartingView.isUnsupported(TaskRequestError.invalidResponse))
    }

    @Test func aLinkedToDoOpensOnItsOwnSide() {
        var task = TodoItem(id: "todo_1", title: "Ship the report")
        task.itemType = .task
        var personal = TodoItem(id: "todo_2", title: "Pay the rent")
        personal.itemType = .personal
        #expect(TodosSurfaceRequest.side(of: task) == .core)
        #expect(TodosSurfaceRequest.side(of: personal) == .personal)
        // one this app has not read opens on Tasks, as the web does
        #expect(TodosSurfaceRequest.side(of: nil) == .core)
    }

    /// A saved key across the split (#24893): a pinned To-dos is Tasks while split, a pinned Tasks or Personal To-dos is
    /// To-dos once the Task Kernel is off, and a key no page answers to resolves to nothing.
    @Test func aSavedKeyNamesThePageInItsPlace() {
        func available(split: Bool, todos: Bool = true) -> [SidebarNavigationCatalog.PageItem] {
            SidebarNavigationCatalog.availablePages(hasMessages: false, hasStarred: false, hasTodos: todos, todosSplit: split,
                                                    hasHealth: false, extensionPages: [])
        }
        func resolve(_ key: String, split: Bool, todos: Bool = true) -> String? {
            SidebarNavigationCatalog.resolve(NavigationPageID(rawValue: key), in: available(split: split, todos: todos))?.id.rawValue
        }
        #expect(resolve("todos", split: true) == "tasks")
        #expect(resolve("tasks", split: false) == "todos")
        #expect(resolve("personal-todos", split: false) == "todos")
        #expect(resolve("tasks", split: true) == "tasks")
        #expect(resolve("personal-todos", split: true) == "personal-todos")
        #expect(resolve("inbox", split: true) == "inbox")
        #expect(resolve("health", split: true) == nil)
        #expect(resolve("p:gone/page", split: false) == nil)
        #expect(resolve("todos", split: true, todos: false) == nil)
        #expect(SidebarNavigationCatalog.todosSurface(for: SidebarNavigationCatalog.tasks) == .core)
        #expect(SidebarNavigationCatalog.todosSurface(for: SidebarNavigationCatalog.personalTodos) == .personal)
        #expect(SidebarNavigationCatalog.todosSurface(for: SidebarNavigationCatalog.todos) == nil)
    }
}
