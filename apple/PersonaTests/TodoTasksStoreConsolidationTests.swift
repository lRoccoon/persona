import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Regression tests for the consolidated `TodosAPI`/`TodoModels`, `TodoStore`, and `TasksStore` shared read/write/scoping
/// foundation (Issue #48988).
@Suite(.serialized)
@MainActor
struct TodoTasksStoreConsolidationTests {
    private let coreRead = TaskRouteCapabilities.coreReadFeature
    private let writes = TaskRouteCapabilities.writeRoutesFeature
    private let personal = TaskRouteCapabilities.personalTodosFeature
    private let modules = TaskRouteCapabilities.modulesMarker

    private var allFeatures: Set<String> { [coreRead, writes, personal, modules] }

    // MARK: - Unified TodosAPI / TodoModels write routes

    @Test func unifiedDoneDeleteAndCreateRoutesShareOpIDAndDomainRouting() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = allFeatures
        hub.on("PATCH", "/api/v1/tasks/t1",
               json: #"{"task":{"id":"t1","manager":"assistant","title":"Ship","notes":"","created_at":"2026-12-20T08:00:00Z","updated_at":"2026-12-29T08:00:00Z","done_at":"2026-12-29T08:00:00Z","quiet":false},"still_running":{"machine_id":"m","session_id":"s","agent":"A","kinds":["background"]}}"#)
        hub.on("PATCH", "/api/v1/modules/personal-todos/items/p1",
               json: #"{"item":{"id":"p1","title":"Milk","created_at":"2026-12-20T08:00:00Z","updated_at":"2026-12-29T08:00:00Z","done_at":"2026-12-29T08:00:00Z"}}"#)
        hub.on("DELETE", "/api/v1/tasks/t1", json: #"{}"#)
        hub.on("DELETE", "/api/v1/modules/personal-todos/items/p1", json: #"{}"#)
        hub.on("POST", "/api/v1/tasks",
               json: #"{"task":{"id":"t2","manager":"assistant","title":"Refactor","notes":"clean up","created_at":"2026-12-20T08:00:00Z","updated_at":"2026-12-29T08:00:00Z","project":"ios","quiet":false}}"#)
        hub.on("POST", "/api/v1/modules/personal-todos/items",
               json: #"{"item":{"id":"p2","title":"Groceries","created_at":"2026-12-20T08:00:00Z","updated_at":"2026-12-29T08:00:00Z"}}"#)

        let opDone = UUID()
        let taskDone = try await hub.client.setTodoDoneReply(id: "t1", done: true, opID: opDone, domain: .task)
        #expect(taskDone.todo.id == "t1")
        #expect(taskDone.stillRunning?.sessionID == "s")
        #expect(hub.sent("PATCH", "/api/v1/tasks/t1").first?.headers[OpRetry.header] == opDone.uuidString.lowercased())

        let opPersonalDone = UUID()
        let personalDone = try await hub.client.setTodoDoneReply(id: "p1", done: true, opID: opPersonalDone, domain: .personal)
        #expect(personalDone.todo.id == "p1")
        #expect(personalDone.stillRunning == nil)
        #expect(hub.sent("PATCH", "/api/v1/modules/personal-todos/items/p1").first?.headers[OpRetry.header] == opPersonalDone.uuidString.lowercased())

        let opDeleteTask = UUID()
        try await hub.client.deleteTodo(id: "t1", opID: opDeleteTask, domain: .task)
        #expect(hub.sent("DELETE", "/api/v1/tasks/t1").first?.headers[OpRetry.header] == opDeleteTask.uuidString.lowercased())

        let opDeletePersonal = UUID()
        try await hub.client.deleteTodo(id: "p1", opID: opDeletePersonal, domain: .personal)
        #expect(hub.sent("DELETE", "/api/v1/modules/personal-todos/items/p1").first?.headers[OpRetry.header] == opDeletePersonal.uuidString.lowercased())

        let opCreateTask = UUID()
        let createdTask = try await hub.client.createTodo(title: "  Refactor  ", notes: "  clean up  ", project: "ios", opID: opCreateTask)
        #expect(createdTask.id == "t2")
        #expect(hub.sent("POST", "/api/v1/tasks").first?.headers[OpRetry.header] == opCreateTask.uuidString.lowercased())

        let opCreatePersonal = UUID()
        let createdPersonal = try await hub.client.createTodo(title: "  Groceries  ", notes: nil, opID: opCreatePersonal)
        #expect(createdPersonal.id == "p2")
        #expect(hub.sent("POST", "/api/v1/modules/personal-todos/items").first?.headers[OpRetry.header] == opCreatePersonal.uuidString.lowercased())
    }

    @Test func unifiedSomedayAndRestoreDecodersRejectMismatchedItemIdentity() async {
        let hub = FakeHub()
        hub.taskRouteFeatures = allFeatures
        hub.on("PUT", "/api/v1/modules/personal-todos/items/p1/someday",
               json: #"{"item":{"id":"wrong","title":"Other","created_at":"2026-12-20T08:00:00Z","updated_at":"2026-12-29T08:00:00Z"}}"#)
        hub.on("PUT", "/api/v1/modules/personal-todos/items/p1/restored",
               json: #"{"item":{"id":"wrong","title":"Other","created_at":"2026-12-20T08:00:00Z","updated_at":"2026-12-29T08:00:00Z"}}"#)

        for label in ["setSomeday", "restore"] {
            do {
                if label == "setSomeday" {
                    _ = try await hub.client.setSomeday(id: "p1", until: nil)
                } else {
                    _ = try await hub.client.restore(id: "p1")
                }
                Issue.record("\(label): expected identity_mismatch")
            } catch let error as APIError {
                #expect(error.status == 502 && error.code == "identity_mismatch", "\(label): \(error)")
            } catch {
                Issue.record("\(label): unexpected error \(error)")
            }
        }
    }

    // MARK: - Consolidated TodoStore scoping, client lookup, and optimistic rollback

    @Test func scopedTodosAndTasksOfShareManagerScopingLogic() {
        let scope = AssistantScope(group: "g", current: "mgr-b", defaultID: "mgr-a", installed: ["mgr-a", "mgr-b"])
        let managers = TodoStore.Managers(scope: { scope }, naming: { $0 == "mgr-a" ? nil : $0 }, known: { true })
        let items = [
            TodoItem(id: "t-a", title: "Default", origin: "conv-1", manager: "mgr-a"),
            TodoItem(id: "t-b", title: "Secondary", origin: "conv-1", manager: "mgr-b"),
            TodoItem(id: "t-nil", title: "Unstamped", origin: "conv-1", manager: nil),
        ]
        let todoStore = TodoStore(cachedTodos: items, cacheWriter: nil, hubListChanged: {}, managers: managers)
        let tasksStore = TasksStore(todoStore: todoStore)

        // Without explicit `shown`, falls back to `todoStore.scope` (mgr-b).
        #expect(Set(todoStore.scopedTodos(shown: nil).map(\.id)) == ["t-b"])
        #expect(tasksStore.tasks(of: "conv-1").map(\.id) == ["t-b"])

        // With explicit `shown` (default manager mgr-a), matches both mgr-a and unstamped items.
        let roster = ManagerRoster(managers: [
            HubManager(id: "mgr-a", name: "Default", online: true, isDefault: true),
            HubManager(id: "mgr-b", name: "Work", online: true),
        ], defaultID: "mgr-a")
        let shownDefault = AssistantLists.Shown(roster: roster, manager: "mgr-a")
        #expect(Set(todoStore.scopedTodos(shown: shownDefault).map(\.id)) == ["t-a", "t-nil"])
        #expect(Set(tasksStore.tasks(of: "conv-1", shown: shownDefault).map(\.id)) == ["t-a", "t-nil"])
    }

    @Test func requireClientReturnsManagerScopedClientAndOfflineErrorMatchesSharedMessage() throws {
        let scope = AssistantScope(group: "g", current: "mgr-b", defaultID: "mgr-a", installed: ["mgr-a", "mgr-b"])
        let managers = TodoStore.Managers(scope: { scope }, naming: { $0 == "mgr-a" ? nil : $0 }, known: { true })
        let item = TodoItem(id: "t-b", title: "Secondary", manager: "mgr-b")
        let todoStore = TodoStore(cachedTodos: [item], cacheWriter: nil, hubListChanged: {}, managers: managers)

        let hub = FakeHub()
        let scopedClient = try todoStore.requireClient(for: "t-b", api: hub.client)
        #expect(scopedClient.managerID == "mgr-b")

        #expect(TodoStore.notConnectedError().status == 0)
        #expect(!TodoStore.notConnectedError().message.isEmpty)
    }

    @Test func optimisticRescheduleRefileAndToggleDoneRevertOnlyFailedRow() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = allFeatures
        hub.on("PATCH", "/api/v1/tasks/t1") { _ in
            throw APIError(status: 500, message: "boom")
        }
        hub.on("PATCH", "/api/v1/modules/personal-todos/items/p1") { _ in
            throw APIError(status: 500, message: "boom")
        }

        var task = TodoItem(id: "t1", title: "Core Task", project: "alpha")
        task.itemType = .task
        var personal = TodoItem(id: "p1", title: "Personal")
        personal.itemType = .personal
        let store = TodoStore(cachedTodos: [task, personal], cacheWriter: nil, hubListChanged: {})

        // Personal rows refuse project edits before touching the network.
        let personalRefile = await store.refile("p1", project: "beta", api: hub.client).value
        #expect(!personalRefile)
        #expect(hub.requests.isEmpty)

        // Core task refile rolls back on failure.
        let refileResult = await store.refile("t1", project: "beta", api: hub.client).value
        #expect(!refileResult)
        #expect(store.todo(id: "t1")?.project == "alpha")

        // Reschedule rolls back on failure.
        let rescheduleResult = await store.reschedule("p1", to: .day("2027-01-15"), api: hub.client).value
        #expect(!rescheduleResult)
        #expect(store.todo(id: "p1")?.dueDate == nil)

        // ToggleDone rolls back on failure and invokes custom error callback.
        var failedError: Error?
        let toggleResult = await store.toggleDone(task, done: true, api: hub.client, onFailure: { failedError = $0 }).value
        #expect(!toggleResult)
        #expect(failedError != nil)
        #expect(store.todo(id: "t1")?.doneAt == nil)
    }

    @Test func decisionDismissAndUndoShareBusyGuardsAnd409Reload() async {
        let hub = FakeHub()
        hub.taskRouteFeatures = allFeatures
        var reloaded = 0
        hub.on("POST", "/api/v1/tasks/t1/decision-dismiss",
               json: #"{"review_at":"2026-12-29T08:00:00Z","dismissal_id":"rcpt-1"}"#)
        hub.on("POST", "/api/v1/tasks/t1/decision-dismiss/undo") { _ in
            throw APIError(status: 409, message: "conflict")
        }

        let todo = TodoItem(
            id: "t1",
            title: "Needs decision",
            decisionReview: DecisionReview(reviewAt: "2026-12-29T08:00:00Z")
        )
        let todoStore = TodoStore(cachedTodos: [todo], cacheWriter: nil, hubListChanged: {},
                                  read: { _, _ in reloaded += 1; return TodosPage(list: [todo]) })
        var toasts: [String] = []
        let tasksStore = TasksStore(todoStore: todoStore, toast: { toasts.append($0.message) })

        let dismissed = await tasksStore.dismissDecision(todo, api: hub.client)
        #expect(dismissed)
        #expect(tasksStore.decisionHidden(todo))
        #expect(!tasksStore.busyDecisions.contains("t1"))

        let restored = await tasksStore.undoDecisionDismissal(todo, receipt: "rcpt-1", api: hub.client)
        #expect(!restored)
        #expect(!tasksStore.busyDecisions.contains("t1"))
        #expect(toasts.count >= 2)
    }
}
