import Foundation
import PersonaWire
import PersonalTodos
import TasksKernel
import Testing
@testable import Persona

/// Unit tests for the iOS TasksKernel & Personal To-dos integration layer (#23382, Refs #19908):
/// thin `TaskTransport` adapter, capability negotiation & fallback, store lifecycle (scope switch + teardown),
/// Core write commands, Personal To-dos CRUD/calendar/delegation, and Labs toggle.
@MainActor
struct TasksKernelSessionTests {
    private actor MockHTTP {
        struct Captured: Sendable {
            let method: String
            let url: URL
            let managerHeader: String?
            let opID: String?
            let ifNoneMatch: String?
            let body: Data?
        }

        private(set) var requests: [Captured] = []
        private var handlers: [String: @Sendable (URLRequest) throws -> (Int, [String: String], Data)] = [:]

        func on(_ method: String, _ path: String, status: Int = 200, headers: [String: String] = [:], json: String) {
            let key = "\(method) \(path)"
            let data = Data(json.utf8)
            handlers[key] = { _ in (status, headers, data) }
        }

        func on(_ method: String, _ path: String, handler: @escaping @Sendable (URLRequest) throws -> (Int, [String: String], Data)) {
            handlers["\(method) \(path)"] = handler
        }

        func handle(_ request: URLRequest) throws -> (Data, HTTPURLResponse) {
            let method = request.httpMethod ?? "GET"
            let url = request.url ?? URL(string: "https://hub.example")!
            requests.append(Captured(
                method: method,
                url: url,
                managerHeader: request.value(forHTTPHeaderField: "X-Persona-Manager"),
                opID: request.value(forHTTPHeaderField: "X-Persona-Op-Id"),
                ifNoneMatch: request.value(forHTTPHeaderField: "If-None-Match"),
                body: request.httpBody
            ))
            let key = "\(method) \(url.path)"
            guard let handler = handlers[key] else {
                let response = HTTPURLResponse(url: url, statusCode: 404, httpVersion: nil, headerFields: nil)!
                return (Data(#"{"code":"not_found","error":"unhandled route"}"#.utf8), response)
            }
            let (status, headers, data) = try handler(request)
            let response = HTTPURLResponse(url: url, statusCode: status, httpVersion: nil, headerFields: headers)!
            return (data, response)
        }

        func makeTransport() -> TaskTransport {
            TaskTransport(baseURL: URL(string: "https://hub.example")!) { request in
                try await self.handle(request)
            }
        }
    }

    private static let fullRosterJSON = #"""
    {
      "default": "assistant",
      "managers": [
        {
          "id": "assistant",
          "online": true,
          "tasks_contracts_v1": true,
          "tasks_write_routes_v1": true,
          "module_features": ["modules", "module.personal-todos"]
        },
        {
          "id": "work",
          "online": true,
          "tasks_contracts_v1": true,
          "tasks_write_routes_v1": true,
          "module_features": ["modules", "module.personal-todos"]
        }
      ]
    }
    """#

    private static let legacyRosterJSON = #"""
    {
      "default": "assistant",
      "managers": [
        {
          "id": "assistant",
          "online": true
        }
      ]
    }
    """#

    private static let coreListJSON = #"""
    {
      "tasks": [
        {
          "id": "task_1",
          "manager": "assistant",
          "title": "Review release checklist",
          "phase": "needs_you",
          "updated_at": "2026-12-05T10:00:00Z"
        }
      ],
      "counts": { "open": 1, "closed": 0, "needs_you": 1 }
    }
    """#

    private static let coreDetailJSON = #"""
    {
      "task": {
        "id": "task_1",
        "manager": "assistant",
        "title": "Review release checklist",
        "phase": "needs_you",
        "updated_at": "2026-12-05T10:00:00Z",
        "notes": "Check dark mode",
        "created_at": "2026-12-05T09:00:00Z",
        "quiet": false,
        "agents": []
      },
      "criteria": [],
      "rounds": [],
      "decisions": []
    }
    """#

    private static let personalListJSON = #"""
    {
      "items": [
        {
          "id": "pt_1",
          "title": "Buy coffee beans",
          "created_at": "2026-12-05T08:00:00Z",
          "updated_at": "2026-12-05T08:30:00Z",
          "due_date": "2026-12-06",
          "priority": "high"
        }
      ]
    }
    """#

    @Test func transportAdapterPreservesManagerHeaderAndAuthorizesRequests() async throws {
        let baseConfig = ServerConfig(url: URL(string: "https://hub.example/sub")!, token: "secret-token")
        let tunnelConfig = ServerConfig(url: URL(string: "https://tunnel.example/base")!, token: "routed-token")
        var api = APIClient(config: baseConfig)
        api.requestRoute = { tunnelConfig }

        actor Box {
            var seen: [URLRequest] = []
            func append(_ req: URLRequest) { seen.append(req) }
        }
        let box = Box()

        let transport = TasksKernelTransportAdapter.make(api: api) { req in
            await box.append(req)
            let response = HTTPURLResponse(
                url: req.url!,
                statusCode: 200,
                httpVersion: nil,
                headerFields: ["X-Persona-Tasks-Revision": "rev-1"]
            )!
            return (Data(#"{"revision":"rev-1"}"#.utf8), response)
        }

        let client = CoreTasksClient(transport: transport)
        // Fleet read omits X-Persona-Manager.
        _ = try await client.revision(scope: .all)
        // Manager-scoped read preserves X-Persona-Manager.
        _ = try await client.revision(scope: .manager(TaskManagerID("work")))

        let captured = await box.seen
        #expect(captured.count == 2)
        #expect(captured[0].url?.absoluteString == "https://tunnel.example/base/api/v1/tasks/revision")
        #expect(captured[0].value(forHTTPHeaderField: "Authorization") == "Bearer routed-token")
        #expect(captured[0].value(forHTTPHeaderField: "X-Persona-Manager") == nil)
        #expect(captured[1].value(forHTTPHeaderField: "X-Persona-Manager") == "work")
    }

    @Test func discoveryActivatesIsolatedStoresAndFallsBackOnLegacyHub() async {
        let mock = MockHTTP()
        await mock.on("GET", "/api/v1/managers", json: Self.fullRosterJSON)
        await mock.on("GET", "/api/v1/tasks", headers: ["X-Persona-Tasks-Revision": "rev-a"], json: Self.coreListJSON)
        await mock.on("GET", "/api/v1/modules/personal-todos/items", json: Self.personalListJSON)

        let session = TasksKernelSession()
        session.configure(.init(makeTransport: { _ in TaskTransport(baseURL: URL(string: "https://hub.example")!) { req in
            try await mock.handle(req)
        }}, toast: { _ in }))

        let scopeA = TasksKernelScopeKey(
            group: "",
            hubURL: "https://hub.example",
            tokenFingerprint: "tok-a",
            scope: .manager(TaskManagerID("assistant"))
        )
        await session.activate(
            scopeKey: scopeA,
            helloFeatures: ["tasks_contracts_v1", "tasks_write_routes_v1", "modules", "module.personal-todos"]
        )

        #expect(session.discoveryLoaded)
        #expect(!session.isFallbackToLegacy)
        #expect(session.coreAccess == .readWrite)
        #expect(session.personalAccess == .available)
        #expect(session.coreStore?.list.value?.rows.map(\.id) == [TaskID("task_1")])
        #expect(session.personalStore?.list.value?.map(\.id) == [PersonalTodoID("pt_1")])

        // Scope switch resets old stores and falls back cleanly on a legacy Hub without tasks_contracts_v1.
        let legacyMock = MockHTTP()
        await legacyMock.on("GET", "/api/v1/managers", json: Self.legacyRosterJSON)
        session.configure(.init(makeTransport: { _ in TaskTransport(baseURL: URL(string: "https://old.example")!) { req in
            try await legacyMock.handle(req)
        }}, toast: { _ in }))

        let legacyScope = TasksKernelScopeKey(
            group: "old",
            hubURL: "https://old.example",
            tokenFingerprint: "tok-old",
            scope: .manager(TaskManagerID("assistant"))
        )
        await session.activate(scopeKey: legacyScope, helloFeatures: [])

        #expect(session.discoveryLoaded)
        #expect(session.isFallbackToLegacy)
        #expect(session.coreStore == nil)
        #expect(session.personalStore == nil)
    }

    @Test func coreWritesAndPersonalDelegationTargetExplicitManagerAddress() async throws {
        let mock = MockHTTP()
        await mock.on("GET", "/api/v1/managers", json: Self.fullRosterJSON)
        await mock.on("GET", "/api/v1/tasks", headers: ["X-Persona-Tasks-Revision": "rev-1"], json: Self.coreListJSON)
        await mock.on("GET", "/api/v1/tasks/revision", headers: ["X-Persona-Tasks-Revision": "rev-1"], json: #"{"revision":"rev-1"}"#)
        await mock.on("GET", "/api/v1/tasks/task_1", json: Self.coreDetailJSON)
        await mock.on("POST", "/api/v1/tasks", json: #"""
        {"task":{"id":"task_2","manager":"assistant","title":"Ship PR 2","notes":"","quiet":false,"created_at":"2026-12-05T10:00:00Z","updated_at":"2026-12-05T10:00:00Z"}}
        """#)
        await mock.on("PUT", "/api/v1/tasks/task_1/seen", json: #"""
        {"task":{"id":"task_1","manager":"assistant","title":"Review release checklist","notes":"Check dark mode","quiet":false,"created_at":"2026-12-05T09:00:00Z","updated_at":"2026-12-05T10:05:00Z","seen_at":"2026-12-05T10:05:00Z"}}
        """#)
        await mock.on("PUT", "/api/v1/tasks/task_1/quiet", json: #"""
        {"task":{"id":"task_1","manager":"assistant","title":"Review release checklist","notes":"Check dark mode","quiet":true,"created_at":"2026-12-05T09:00:00Z","updated_at":"2026-12-05T10:06:00Z"}}
        """#)
        await mock.on("GET", "/api/v1/modules/personal-todos/items", json: Self.personalListJSON)
        await mock.on("POST", "/api/v1/modules/personal-todos/items/pt_1/delegate", json: #"{"task_id":"task_delegated"}"#)
        await mock.on("GET", "/api/v1/modules/personal-todos/calendar", json: #"""
        {"time_zone":"Asia/Shanghai","entries":[{"id":"pt_1","title":"Buy coffee beans","day":"2026-12-06","all_day":true,"done":false,"reminding":false}]}
        """#)

        let session = TasksKernelSession()
        session.configure(.init(makeTransport: { _ in TaskTransport(baseURL: URL(string: "https://hub.example")!) { req in
            try await mock.handle(req)
        }}, toast: { _ in }))

        let scopeKey = TasksKernelScopeKey(
            group: "",
            hubURL: "https://hub.example",
            tokenFingerprint: "tok-1",
            scope: .manager(TaskManagerID("assistant"))
        )
        await session.activate(scopeKey: scopeKey, helloFeatures: ["tasks_contracts_v1", "tasks_write_routes_v1", "modules", "module.personal-todos"])

        // Create Core Task with idempotent operationID.
        let created = try await session.createCoreTask(title: "Ship PR 2", notes: nil, operationID: "op-123")
        #expect(created.id == TaskID("task_2"))
        let postReq = await mock.requests.first { $0.method == "POST" && $0.url.path == "/api/v1/tasks" }
        #expect(postReq?.opID == "op-123")
        #expect(postReq?.managerHeader == "assistant")

        // Seen & Quiet writes.
        let address = TaskAddress(manager: TaskManagerID("assistant"), id: TaskID("task_1"))
        _ = try await session.markCoreTaskSeen(true, at: address)
        _ = try await session.setCoreTaskQuiet(true, at: address)

        // Personal Calendar load.
        await session.loadPersonalCalendar(from: "2026-12-05", to: "2026-12-12", showDone: false)
        #expect(session.personalCalendar.value?.entries.count == 1)

        // Personal To-do delegation returns explicit Core TaskAddress in same manager.
        let delegatedAddress = try await session.delegatePersonalTodo(PersonalTodoID("pt_1"))
        #expect(delegatedAddress == TaskAddress(manager: TaskManagerID("assistant"), id: TaskID("task_delegated")))

        // Teardown releases retained stores and resets discovery.
        await session.teardown()
        #expect(session.coreStore == nil)
        #expect(session.personalStore == nil)
        #expect(!session.discoveryLoaded)
    }

    /// One switch splits To-dos (#24893, K1): turning it on turns Personal To-dos on and restarts the assistant, then
    /// says it is ready once the module runs; one the owner turned off stays off and nothing restarts.
    @Test(arguments: [false, true]) func labModelTurningOnStartsPersonalToDos(ownerTurnedItOff: Bool) async {
        let mock = MockHTTP()
        await mock.on("GET", "/api/v1/assistant", json: #"{"tasks_kernel":false}"#)
        await mock.on("PUT", "/api/v1/assistant", json: #"{"tasks_kernel":true}"#)
        let restarted = Restarted()
        await mock.on("GET", "/api/v1/assistant/modules") { _ in
            let loaded = restarted.value ? #"["personal-todos"]"# : "[]"
            let disabled = ownerTurnedItOff ? #"["personal-todos"]"# : "[]"
            return (200, ["Content-Type": "application/json"], Data(#"{"enabled":[],"disabled":\#(disabled),"loaded":\#(loaded)}"#.utf8))
        }
        await mock.on("PUT", "/api/v1/assistant/modules", json: #"{"enabled":["personal-todos"],"loaded":[]}"#)
        await mock.on("POST", "/api/v1/managers/assistant/restart") { _ in
            restarted.set()
            return (200, ["Content-Type": "application/json"], Data(#"{"ok":true,"manager":"assistant"}"#.utf8))
        }
        let lab = TasksKernelLabModel()
        lab.configure(.init(
            managerID: { TaskManagerID("assistant") },
            makeTransport: { TaskTransport(baseURL: URL(string: "https://hub.example")!) { req in try await mock.handle(req) } },
            toast: { _ in }
        ))
        await lab.load()
        await lab.setEnabled(true)

        let requests = await mock.requests.map { "\($0.method) \($0.url.path)" }
        if ownerTurnedItOff {
            #expect(lab.split == .idle)
            #expect(!requests.contains("POST /api/v1/managers/assistant/restart"))
            #expect(!requests.contains("PUT /api/v1/assistant/modules"))
        } else {
            #expect(lab.split == .ready)
            #expect(requests.contains("PUT /api/v1/assistant/modules"))
            #expect(requests.contains("POST /api/v1/managers/assistant/restart"))
        }
    }

    /// Whether the mock assistant was restarted, read and set from the mock's handlers.
    private final class Restarted: @unchecked Sendable {
        private let lock = NSLock()
        private var restarted = false
        var value: Bool { lock.withLock { restarted } }
        func set() { lock.withLock { restarted = true } }
    }

    @Test func labModelReadsDefaultOnAndCanOptOutWithoutStartingPersonalToDos() async {
        let mock = MockHTTP()
        await mock.on("GET", "/api/v1/assistant", json: #"{"tasks_kernel":true}"#)
        await mock.on("PUT", "/api/v1/assistant", json: #"{"tasks_kernel":false}"#)

        let lab = TasksKernelLabModel()
        lab.configure(.init(
            managerID: { TaskManagerID("assistant") },
            makeTransport: { TaskTransport(baseURL: URL(string: "https://hub.example")!) { req in
                try await mock.handle(req)
            }},
            toast: { _ in }
        ))

        await lab.load()
        #expect(lab.isSupported)
        #expect(lab.isEnabled)

        await lab.setEnabled(false)
        #expect(!lab.isEnabled)
        #expect(lab.savedNotice)
        #expect(lab.split == .idle)

        let requests = await mock.requests
        #expect(requests.map { "\($0.method) \($0.url.path)" } == ["GET /api/v1/assistant", "PUT /api/v1/assistant"])
        #expect(requests.last?.managerHeader == "assistant")
    }

    @Test func labModelReportsUnsupportedWhenTheHubOmitsTheSetting() async {
        let oldMock = MockHTTP()
        await oldMock.on("GET", "/api/v1/assistant", json: #"{}"#)
        let oldLab = TasksKernelLabModel()
        oldLab.configure(.init(
            managerID: { TaskManagerID("assistant") },
            makeTransport: { TaskTransport(baseURL: URL(string: "https://old.example")!) { req in
                try await oldMock.handle(req)
            }},
            toast: { _ in }
        ))
        await oldLab.load()
        #expect(!oldLab.isSupported)
        #expect(!oldLab.isEnabled)
    }

    @Test func routingAndFormattingHelpersStayDeterministic() {
        #expect(TasksKernelRouting.shouldFallbackToLegacy(core: .unavailable, personal: .unavailable))
        #expect(!TasksKernelRouting.shouldFallbackToLegacy(core: .readOnly, personal: .unavailable))
        #expect(!TasksKernelRouting.shouldFallbackToLegacy(core: .offline, personal: .unavailable))
        #expect(!TasksKernelRouting.shouldFallbackToLegacy(core: .unavailable, personal: .available))

        #expect(TasksKernelRouting.helloLacksContracts(["sessions_list"]))
        #expect(!TasksKernelRouting.helloLacksContracts(["tasks_contracts_v1"]))
        #expect(!TasksKernelRouting.helloLacksContracts([]))

        let calendar = Calendar(identifier: .gregorian)
        let date = TasksKernelFormat.parseCivilDate("2026-12-05", calendar: calendar)!
        #expect(TasksKernelFormat.civilDateString(from: date, calendar: calendar) == "2026-12-05")
    }

    /// An idle task's chip says why it is idle when the hub says (#24266); a task nobody has started, an older hub and a
    /// reason this build does not know keep the phase's word, and another phase never reads the reason.
    @Test func idleTaskStatusSaysWhy() {
        func title(_ phase: CoreTaskPhase, _ reason: CoreTaskIdleReason?) -> String {
            TasksKernelFormat.statusTitle(TaskSummary(phase: phase, idle: reason.map { CoreTaskIdle(reason: $0) }))
        }
        let idle = TasksKernelFormat.phaseTitle(.idle)
        #expect(title(.idle, .stopped) == String(localized: "Nobody is working on this"))
        #expect(title(.idle, .startFailed) == String(localized: "Didn't Start"))
        #expect(title(.idle, .queued) == String(localized: "Queued [Tasks Kernel]"))
        #expect(title(.idle, .finished) == StateName.followUp.text)
        #expect(title(.idle, .computerOffline) == String(localized: "Computer Offline [Tasks Kernel]"))
        #expect(title(.idle, .notStarted) == idle)
        #expect(title(.idle, nil) == idle)
        #expect(title(.idle, .unknown("later_reason")) == idle)
        #expect(title(.working, .stopped) == TasksKernelFormat.phaseTitle(.working))
        #expect(title(.idle, .stopped) != idle)
    }
}
