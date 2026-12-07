import Foundation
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
}
