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
    private func catalog(todosSplit: Bool, hasPersonalTodos: Bool, hasTodos: Bool = true) -> [SidebarNavigationCatalog.PageItem] {
        SidebarNavigationCatalog.availablePages(
            hasMessages: false,
            hasStarred: false,
            hasTodos: hasTodos,
            todosSplit: todosSplit,
            hasPersonalTodos: hasPersonalTodos,
            hasHealth: false,
            extensionPages: []
        )
    }

    @Test func theHubsTaskKernelSplitsToDos() {
        #expect(TodosSplit.isOn(features: ["tasks_contracts_v1", "modules"]))
        #expect(!TodosSplit.isOn(features: ["modules", "module.personal-todos"]))
        #expect(!TodosSplit.isOn(features: []))
    }

    @Test func onlyTheLoadedModuleFlagEnablesPersonalToDosInNavigation() {
        #expect(TodosSplit.hasPersonalTodos(features: ["tasks_contracts_v1", "modules", "module.personal-todos"]))
        #expect(!TodosSplit.hasPersonalTodos(features: ["tasks_contracts_v1", "modules"]))
        #expect(!TodosSplit.hasPersonalTodos(features: []))
    }

    @Test func liveAssistantCapabilitiesSupersedeTheConnectionHello() throws {
        let enabled = try JSONDecoder().decode(HubManager.self, from: Data(
            #"{"id":"assistant","online":true,"tasks_contracts_v1":true,"module_features":["modules","module.personal-todos"]}"#.utf8
        ))
        let disabled = try JSONDecoder().decode(HubManager.self, from: Data(
            #"{"id":"assistant","online":true,"module_features":["modules"]}"#.utf8
        ))
        let staleHello: Set<String> = ["tasks_contracts_v1", "modules", "module.personal-todos"]
        #expect(TodosSplit.isOn(features: [], assistant: enabled))
        #expect(TodosSplit.hasPersonalTodos(features: [], assistant: enabled))
        #expect(!TodosSplit.isOn(features: staleHello, assistant: disabled))
        #expect(!TodosSplit.hasPersonalTodos(features: staleHello, assistant: disabled))
        #expect(!TodosSplit.hasPersonalTodos(features: staleHello, isDefaultAssistant: false))
    }

    @Test func splitListsOnlyTasksWhilePersonalToDosIsUnavailable() {
        let expected = ["inbox", "tasks", "routines", "kb", "machines"]
        #expect(catalog(todosSplit: true, hasPersonalTodos: false).map(\.id.rawValue) == expected)
        #expect(catalog(todosSplit: true, hasPersonalTodos: false, hasTodos: false).map(\.id.rawValue) == expected)
    }

    @Test func splitListsPersonalToDosAndTasksUnderTheWebsKeysWhenTheModuleLoads() {
        let split = catalog(todosSplit: true, hasPersonalTodos: true)
        #expect(split.map(\.id.rawValue) == ["inbox", "personal-todos", "tasks", "routines", "kb", "machines"])
    }

    @Test func turningOffTheSplitRestoresTheLegacyCatalog() {
        let legacy = catalog(todosSplit: false, hasPersonalTodos: true)
        #expect(legacy.map(\.id.rawValue) == ["inbox", "todos", "routines", "kb", "machines"])
        let unsupported = catalog(todosSplit: false, hasPersonalTodos: false, hasTodos: false)
        #expect(unsupported.map(\.id.rawValue) == ["inbox", "routines", "kb", "machines"])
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

    @Test func aCalendarLinkSelectsThePersonalSideBeforeOpening() {
        let request = TodosSurfaceRequest()
        let mode = StoredValue(wrappedValue: TodosViewMode.list, "todos.view")
        let previousMode = mode.wrappedValue
        defer { mode.wrappedValue = previousMode }
        mode.wrappedValue = .list

        var opened = false
        request.openCalendar {
            opened = true
            #expect(request.surface == .personal)
            #expect(mode.wrappedValue == .calendar)
        }
        #expect(opened)
    }

    /// A saved key across the split (#24893): a pinned To-dos is Tasks while split, a pinned Tasks or Personal To-dos is
    /// To-dos once the Task Kernel is off, and a key no page answers to resolves to nothing.
    @Test func aSavedKeyNamesThePageInItsPlace() {
        func resolve(_ key: String, split: Bool, hasPersonalTodos: Bool = false) -> String? {
            let available = catalog(todosSplit: split, hasPersonalTodos: hasPersonalTodos)
            return SidebarNavigationCatalog.resolve(NavigationPageID(rawValue: key), in: available)?.id.rawValue
        }
        #expect(resolve("todos", split: true) == "tasks")
        #expect(resolve("tasks", split: false) == "todos")
        #expect(resolve("personal-todos", split: false) == "todos")
        #expect(resolve("tasks", split: true) == "tasks")
        #expect(resolve("personal-todos", split: true, hasPersonalTodos: true) == "personal-todos")
        #expect(resolve("personal-todos", split: true) == nil)
        #expect(resolve("inbox", split: true) == "inbox")
        #expect(resolve("health", split: true) == nil)
        #expect(resolve("p:gone/page", split: false) == nil)
        #expect(SidebarNavigationCatalog.todosSurface(for: SidebarNavigationCatalog.tasks) == .core)
        #expect(SidebarNavigationCatalog.todosSurface(for: SidebarNavigationCatalog.personalTodos) == .personal)
        #expect(SidebarNavigationCatalog.todosSurface(for: SidebarNavigationCatalog.todos) == nil)
    }
}
