import Foundation
import PersonaWire
import Testing
#if os(iOS)
import TasksKernel
#endif
@testable import Persona

/// RFC #23350 Stage 3 / PR 3-D1 Apple integration tests:
/// `InboxItem` projection decoding, `InboxNow` Stage 2/3 formatting, `APIClient` multi-manager routing & entity-404
/// idempotency, `InboxStore` per-`(item, task)` lock + conflict refresh + verbatim error preservation, and hello/roster flags.
@MainActor
struct InboxTaskLinksTests {
    private static func baseItemJSON(
        id: String = "inbox-1",
        extra: String = ""
    ) -> String {
        let tail = extra.isEmpty ? "" : "," + extra
        return """
        {"id":"\(id)","source":"github","kind":"group","account":"gh","account_name":"GitHub","title":"PR #24986","preview":"Needs review","count":1\(tail)}
        """
    }

    // MARK: - InboxItem Projection Decoding & Waiting/Done Rules

    @Test func inboxItemDecodesLinkedTasksFollowTargetsAndThreadState() throws {
        let json = Self.baseItemJSON(
            extra: """
            "now":"waiting",
            "connector":{"thread":"nwverse/persona#24986","label":"PR","thread_state":"merged"},
            "follow":{
              "who":"Fallback label",
              "next":"Report summary",
              "check_at":"2026-01-02T09:00:00Z",
              "target_kind":"task",
              "task_id":"task-1",
              "note":"Watching CI"
            },
            "linked_tasks":[
              {
                "id":"task-1",
                "title":"Ship Stage 3",
                "phase":"doing",
                "via":"link",
                "following":true,
                "link_state":"confirmed",
                "progress_state":"waiting_on_you",
                "progress_summary":"Need sign-off",
                "progress_at":"2026-12-07T04:00:00Z",
                "leader_name":"Captain",
                "leader_machine_id":"mac-1",
                "leader_session_id":"sess-1",
                "status_line":"Waiting on you · Need sign-off"
              },
              {
                "id":"task-2",
                "title":"Candidate follow-up",
                "phase":"doing",
                "via":"link",
                "link_state":"suggested",
                "status_line":"Should not surface on row"
              }
            ],
            "linked_personal_todos":[{"id":"pt-1","title":"Check release notes","done":false}],
            "external_entities":[{"kind":"pull_request","label":"PR #24986","default_bind":true,"delivery_route":"agent_if_live"}]
            """
        )
        let item = try JSON.decoder.decode(InboxItem.self, from: Data(json.utf8))
        #expect(item.connector?.parsedThreadState == .merged)
        #expect(item.connector?.parsedThreadState?.isTerminal == true)
        #expect(item.isWaiting)
        #expect(!item.isDone)
        #expect(item.activeFollowTarget?.kind == .task(taskID: "task-1"))
        #expect(item.activeFollowTarget?.label == "Ship Stage 3")
        #expect(item.primaryConfirmedLinkedTask?.id == "task-1")
        #expect(item.partitionedLinkedTasks.confirmed.map(\.id) == ["task-1"])
        #expect(item.partitionedLinkedTasks.suggested.map(\.id) == ["task-2"])
        #expect(item.linkedPersonalTodos?.count == 1)
        #expect(item.externalEntities?.first?.deliveryRoute == .agentIfLive)

        // Marking done or moving now away from "waiting" suppresses stale follow immediately.
        var doneByNow = item
        doneByNow.now = "done_superseded"
        #expect(doneByNow.isDone)
        #expect(!doneByNow.isWaiting)
        #expect(doneByNow.activeFollowTarget == nil)

        var staleWaiting = item
        staleWaiting.doneAt = Date(timeIntervalSince1970: 1_767_268_800)
        #expect(staleWaiting.isDone)
        #expect(staleWaiting.effectiveNow == nil)
        #expect(!staleWaiting.isWaiting)
        #expect(staleWaiting.activeFollowTarget == nil)
        #expect(InboxNow.text(staleWaiting, lang: "en") == nil)
        #expect(InboxNow.symbol(for: staleWaiting) == nil)
    }

    // MARK: - InboxNow Stage 2/3 Keys & Structured Follow Formatting

    @Test func inboxNowFormatsStage2AndStage3KeysAcrossThreeLanguages() throws {
        var item = InboxItem(
            id: "n-stage3", source: "chat", kind: "group", account: "chat",
            accountName: "Team", title: "Release", preview: "Status", count: 1
        )
        item.now = "confirm_handoff"
        #expect(InboxNow.text(item, lang: "en") == "Waiting for you to confirm a handoff")
        #expect(InboxNow.text(item, lang: "zh-Hans") == "等待你确认转交")
        #expect(InboxNow.text(item, lang: "ja") == "引き継ぎの確認待ち")
        #expect(InboxNow.symbol(for: item) == .needsYou)

        item.now = "confirm_todo"
        #expect(InboxNow.text(item, lang: "en") == "Waiting for you to confirm a to-do")
        #expect(InboxNow.text(item, lang: "zh-Hans") == "等你确认加入待办")
        #expect(InboxNow.text(item, lang: "ja") == "ToDoの追加確認待ち")
        #expect(InboxNow.symbol(for: item) == .needsYou)

        item.now = "done_aged_out"
        #expect(item.isDone)
        #expect(InboxNow.text(item, lang: "en") == "Archived after inactivity")
        #expect(InboxNow.text(item, lang: "zh-Hans") == "因长时间无更新已归档")
        #expect(InboxNow.text(item, lang: "ja") == "更新がないためアーカイブ済み")
        #expect(InboxNow.symbol(for: item) == nil)

        // Structured follow(task) with check_at + next, and without check_at (avoids double colons).
        let checkAt = try #require(JSON.parseDate("2026-01-02T09:00:00Z"))
        item.now = "waiting"
        item.linkedTasks = [InboxLinkedTask(id: "t-1", title: "Ship build")]
        item.follow = InboxFollow(who: "Fallback", next: "Notify team", checkAt: checkAt, targetKind: .task, taskID: "t-1")
        #expect(InboxNow.text(item, lang: "en", time: "09:00") == "Waiting on task: Ship build · fallback check 09:00: Notify team")
        #expect(InboxNow.text(item, lang: "zh-Hans", time: "09:00") == "等待任务：Ship build · 09:00 兜底检查：Notify team")
        #expect(InboxNow.text(item, lang: "ja", time: "09:00") == "タスク待ち：Ship build · 09:00に予備確認：Notify team")

        item.follow?.checkAt = nil
        #expect(InboxNow.text(item, lang: "en") == "Waiting on task: Ship build · Notify team")

        // Structured follow(external_entity).
        item.follow = InboxFollow(who: "PR #24986", next: "Merge", checkAt: checkAt, targetKind: .externalEntity, externalRef: "github:pr/24986")
        #expect(InboxNow.text(item, lang: "en", time: "09:00") == "Waiting on external update: PR #24986 · fallback check 09:00: Merge")
    }

    // MARK: - APIClient Multi-Manager Routing & Entity-404 Idempotency

    @Test func apiClientDefaultManagerRoutingNeverLeaksShownManager() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/tasks/t%2F1/inbox-items/in%3A1/confirm", json: "{}")
        hub.on("DELETE", "/api/v1/tasks/t%2F1/inbox-items/in%3A1", json: "{}")
        hub.on("POST", "/api/v1/tasks/t%2F1/inbox-items/in%3A1/rebind", json: "{}")
        hub.on("DELETE", "/api/v1/assistant/external-source-bindings/bind%2F1", json: "{}")

        // Client is currently displaying another assistant ("mgr-shown").
        let showingOther = hub.client.showing("mgr-shown")

        // Passing manager == nil MUST clear shownManager and route to the default manager (no X-Persona-Manager header).
        try await showingOther.confirmInboxTaskLink(taskID: "t/1", inboxID: "in:1", manager: nil)
        try await showingOther.unlinkInboxTaskLink(taskID: "t/1", inboxID: "in:1", manager: nil)
        try await showingOther.rebindInboxTaskLink(taskID: "t/1", inboxID: "in:1", toTaskID: "t-2", manager: nil)
        try await showingOther.deleteExternalBinding("bind/1", manager: nil)

        #expect(hub.requests.count == 4)
        for req in hub.requests {
            #expect(req.headers[APIClient.managerHeader] == nil, "default manager route \(req.path) leaked \(String(describing: req.headers[APIClient.managerHeader]))")
        }

        // Passing an explicit manager targets that manager strictly.
        try await showingOther.deleteExternalBinding("bind/1", manager: "mgr-work")
        try await showingOther.confirmInboxTaskLink(taskID: "t/1", inboxID: "in:1", manager: "mgr-work")
        #expect(hub.requests[4].headers[APIClient.managerHeader] == "mgr-work")
        #expect(hub.requests[5].headers[APIClient.managerHeader] == "mgr-work")
    }

    @Test func removeEntityTaskLinkTreats404IdempotentlyAndBlocksMissingBindingID() async throws {
        let hub = FakeHub()
        hub.on("DELETE", "/api/v1/assistant/external-source-bindings/bind-404") { _ in
            throw APIError(status: 404, message: "binding already removed")
        }
        hub.on("DELETE", "/api/v1/tasks/t-1/inbox-items/in-1", json: "{}")

        // 1. Entity link missing binding_id fails closed before any network call.
        let missingBinding = InboxLinkedTask(id: "t-1", via: .entity, bindingID: nil, linkState: .confirmed)
        await #expect(throws: APIError.self) {
            try await hub.client.removeInboxTaskLink(missingBinding, inboxID: "in-1", manager: nil)
        }
        #expect(hub.requests.isEmpty)

        // 2. Entity link with binding_id treats 404 from deleteExternalBinding as idempotent and continues to unlink.
        let withBinding = InboxLinkedTask(id: "t-1", via: .entity, bindingID: "bind-404", linkState: .confirmed)
        try await hub.client.removeInboxTaskLink(withBinding, inboxID: "in-1", manager: nil)
        #expect(hub.requests.map { "\($0.method) \($0.path)" } == [
            "DELETE /api/v1/assistant/external-source-bindings/bind-404",
            "DELETE /api/v1/tasks/t-1/inbox-items/in-1",
        ])

        // 3. Non-404 error from deleteExternalBinding aborts without calling unlink and preserves verbatim server text.
        let hub500 = FakeHub()
        hub500.on("DELETE", "/api/v1/assistant/external-source-bindings/bind-500") { _ in
            throw APIError(status: 500, message: "database locked")
        }
        hub500.on("DELETE", "/api/v1/tasks/t-1/inbox-items/in-1", json: "{}")
        let failingEntity = InboxLinkedTask(id: "t-1", via: .entity, bindingID: "bind-500", linkState: .confirmed)
        do {
            try await hub500.client.removeInboxTaskLink(failingEntity, inboxID: "in-1", manager: nil)
            Issue.record("expected error")
        } catch let error as APIError {
            #expect(error.message == "database locked")
        }
        #expect(hub500.sent("DELETE", "/api/v1/tasks/t-1/inbox-items/in-1").isEmpty)
    }

    // MARK: - InboxStore Lock, Conflict Refresh & Verbatim Error Preservation

    @Test func storeConflictPreservesServerErrorRefreshesItemAndReleasesLock() async throws {
        let initial = try JSON.decoder.decode(
            InboxItem.self,
            from: Data(Self.baseItemJSON(
                id: "in-409",
                extra: #""linked_tasks":[{"id":"t-1","title":"Old","via":"link","link_state":"suggested"}]"#
            ).utf8)
        )
        let refreshedJSON = Self.baseItemJSON(
            id: "in-409",
            extra: #""linked_tasks":[{"id":"t-1","title":"Updated","via":"link","link_state":"confirmed","status_line":"Confirmed on hub"}]"#
        )

        let hub = FakeHub()
        hub.on("POST", "/api/v1/tasks/t-1/inbox-items/in-409/confirm") { _ in
            throw APIError(status: 409, message: "link already confirmed elsewhere")
        }
        hub.on("GET", "/api/v1/inbox/in-409", json: refreshedJSON)

        let store = InboxStore(saved: .init(items: [initial], cursor: nil, hub: nil), cacheFolder: nil)
        let task = try #require(initial.linkedTasks?.first)

        // Pass client showing another manager to confirm default-manager refresh also clears shownManager.
        let outcome = await store.confirmTaskLink(task, on: initial, api: hub.client.showing("mgr-other"))
        #expect(outcome?.succeeded == false)
        #expect(outcome?.errorMessage == "link already confirmed elsewhere")
        #expect(!store.isTaskLinkBusy(itemKey: initial.key, taskID: task.id))
        #expect(store.items.first?.linkedTasks?.first?.linkState == .confirmed)
        #expect(store.items.first?.linkedTasks?.first?.statusLine == "Confirmed on hub")
        #expect(hub.sent("GET", "/api/v1/inbox/in-409").first?.headers[APIClient.managerHeader] == nil)
    }

    @Test func storePerTaskLockPreventsDuplicateSameTaskWithoutBlockingOtherTask() async throws {
        let item = try JSON.decoder.decode(
            InboxItem.self,
            from: Data(Self.baseItemJSON(
                id: "in-lock",
                extra: #""linked_tasks":[{"id":"t-1","title":"One","via":"link","link_state":"suggested"},{"id":"t-2","title":"Two","via":"link","link_state":"suggested"}]"#
            ).utf8)
        )
        let hub = FakeHub()
        var resumeFirst: CheckedContinuation<Data, Error>?
        hub.onAsync("POST", "/api/v1/tasks/t-1/inbox-items/in-lock/confirm") { _ in
            try await withCheckedThrowingContinuation { cont in
                resumeFirst = cont
            }
        }
        hub.on("POST", "/api/v1/tasks/t-2/inbox-items/in-lock/confirm", json: "{}")
        hub.on("GET", "/api/v1/inbox/in-lock", json: Self.baseItemJSON(id: "in-lock"))

        let store = InboxStore(saved: .init(items: [item], cursor: nil, hub: nil), cacheFolder: nil)
        let t1 = try #require(item.linkedTasks?.first { $0.id == "t-1" })
        let t2 = try #require(item.linkedTasks?.first { $0.id == "t-2" })

        let firstCall = Task { await store.confirmTaskLink(t1, on: item, api: hub.client) }
        while resumeFirst == nil {
            await Task.yield()
        }
        #expect(store.isTaskLinkBusy(itemKey: item.key, taskID: "t-1"))
        #expect(!store.isTaskLinkBusy(itemKey: item.key, taskID: "t-2"))

        // Duplicate call for t-1 is skipped while in flight.
        let duplicate = await store.confirmTaskLink(t1, on: item, api: hub.client)
        #expect(duplicate == nil)

        // Distinct task t-2 on the same inbox item proceeds independently.
        let second = await store.confirmTaskLink(t2, on: item, api: hub.client)
        #expect(second?.succeeded == true)

        resumeFirst?.resume(returning: Data("{}".utf8))
        let first = await firstCall.value
        #expect(first?.succeeded == true)
        #expect(!store.isTaskLinkBusy(itemKey: item.key, taskID: "t-1"))
    }

    // MARK: - Hello ReadOnly & Manager tasks_inbox_v1 Decoding

    @Test func decodesHelloReadOnlyAndManagerTasksInboxCapability() throws {
        let roHello = ServerEvent.decode(Data(#"{"type":"hello","features":["tasks_inbox_v1"],"read_only":true}"#.utf8))
        guard case .hello(let hello)? = roHello else {
            Issue.record("expected hello event")
            return
        }
        #expect(hello.readOnly == true)
        #expect(hello.features == ["tasks_inbox_v1"])

        let manager = try JSON.decoder.decode(
            HubManager.self,
            from: Data(#"{"id":"mgr-1","name":"Work","online":true,"tasks_inbox_v1":true}"#.utf8)
        )
        #expect(manager.tasksInbox == true)

        let olderManager = try JSON.decoder.decode(
            HubManager.self,
            from: Data(#"{"id":"mgr-old","name":"Old","online":true}"#.utf8)
        )
        #expect(olderManager.tasksInbox == nil)
    }

    // MARK: - Pass 1 Review Regression Coverage (P0-1, P0-2, P0-3, P1-2, P1-3, P1-4, P1-5, P2-2, P2-3)

    @Test func viewerRoleFailsClosedForNonFullStaleConfigAndDisconnectedLinks() throws {
        let cfgA = ServerConfig(url: try #require(URL(string: "https://hub-a.invalid")), token: "tok-a")
        let cfgB = ServerConfig(url: try #require(URL(string: "https://hub-b.invalid")), token: "tok-b")
        let fullFeatures: Set<String> = [InboxProjectionWire.tasksInboxCapability, InboxProjectionWire.devicePrefsFeature]
        let nonFullFeatures: Set<String> = [InboxProjectionWire.tasksInboxCapability]

        // 1. Connected roleFull principal with matching config + device_prefs_v1 -> "full".
        #expect(AppModel.resolveInboxViewerRole(
            isDemo: false, state: .connected, surfaceCapabilitiesConfig: cfgA, activeConfig: cfgA,
            hello: HubHello(features: Array(fullFeatures), readOnly: false), features: fullFeatures
        ) == "full")

        // 2. Read-only principal -> "read_only" (fails canGovern).
        let readOnlyRole = AppModel.resolveInboxViewerRole(
            isDemo: false, state: .connected, surfaceCapabilitiesConfig: cfgA, activeConfig: cfgA,
            hello: HubHello(features: Array(fullFeatures), readOnly: true), features: fullFeatures
        )
        #expect(readOnlyRole == "read_only")
        #expect(!InboxProjectionLogic.canGovern(.init(helloFeatures: fullFeatures, viewerRole: readOnlyRole)))

        // 3. Answer / scoped token has tasks_inbox_v1 WITHOUT device_prefs_v1 -> nil (fail-closed).
        let answerScopedRole = AppModel.resolveInboxViewerRole(
            isDemo: false, state: .connected, surfaceCapabilitiesConfig: cfgA, activeConfig: cfgA,
            hello: HubHello(features: Array(nonFullFeatures), readOnly: false), features: nonFullFeatures
        )
        #expect(answerScopedRole == nil)
        #expect(!InboxProjectionLogic.canGovern(.init(helloFeatures: nonFullFeatures, viewerRole: answerScopedRole)))

        // 4. Stale surfaceCapabilitiesConfig != link.config -> nil (fail-closed).
        #expect(AppModel.resolveInboxViewerRole(
            isDemo: false, state: .connected, surfaceCapabilitiesConfig: cfgA, activeConfig: cfgB,
            hello: HubHello(features: Array(fullFeatures), readOnly: false), features: fullFeatures
        ) == nil)

        // 5. Disconnected (.idle / .connecting / .failed) -> nil (fail-closed).
        for disconnected in [LiveConnection.State.idle, .connecting, .failed("offline")] {
            #expect(AppModel.resolveInboxViewerRole(
                isDemo: false, state: disconnected, surfaceCapabilitiesConfig: cfgA, activeConfig: cfgA,
                hello: HubHello(features: Array(fullFeatures), readOnly: false), features: fullFeatures
            ) == nil)
        }

        // 6. Demo link resolves to "full".
        #expect(AppModel.resolveInboxViewerRole(
            isDemo: true, state: .idle, surfaceCapabilitiesConfig: nil, activeConfig: .demo,
            hello: HubHello(), features: []
        ) == "full")
    }

    @Test func openLeaderSessionWithNilPushPreservesAssistantTabAndCrossManagerOwner() throws {
        let model = AppModel()
        model.selectedTab = .chats
        let key = SessionKey(machineID: "mac-1", sessionID: "leader-sess-9")
        let inHubKey = model.inHub(key)

        // Unloaded session with manager: true and non-default owner -> Assistant tab + owner recorded.
        InboxEventOpen.session(key, manager: true, owner: "mgr-work", model: model, push: nil)
        #expect(model.selectedTab == .assistant)
        #expect(model.assistantCurrent == inHubKey)
        #expect(model.assistantItemManagers[inHubKey] == "mgr-work")

        // Even when the session is already loaded in AppModel, manager: true still routes via openAssistantConversation and preserves owner.
        model.selectedTab = .chats
        let loaded = try JSON.decoder.decode(
            Session.self,
            from: Data(#"{"machine_id":"mac-1","session_id":"leader-sess-9","title":"Leader","assistant":true,"manager":"mgr-work"}"#.utf8)
        )
        model.handle(.sessions(machineID: "mac-1", [loaded]), group: inHubKey.group)
        #expect(model.session(inHubKey) != nil)
        InboxEventOpen.session(key, manager: true, owner: "mgr-work", model: model, push: nil)
        #expect(model.selectedTab == .assistant)
        #expect(model.assistantCurrent == inHubKey)
        #expect(model.assistantItemManagers[inHubKey] == "mgr-work")
    }

    @Test func legacyTodoFallbackRejectsCrossManagerIDCollision() throws {
        let todoWork = try JSON.decoder.decode(
            TodoItem.self,
            from: Data(#"{"id":"todo-42","title":"Work task","manager":"mgr-work"}"#.utf8)
        )
        let sameMgr: (String?, String?) -> Bool = { $0 == $1 }
        #expect(InboxLinkedWorkRouting.matchesLegacyTodo(id: "todo-42", itemManager: "mgr-work", todos: [todoWork], sameManager: sameMgr))
        #expect(!InboxLinkedWorkRouting.matchesLegacyTodo(id: "todo-42", itemManager: "mgr-home", todos: [todoWork], sameManager: sameMgr))
        #expect(!InboxLinkedWorkRouting.matchesLegacyTodo(id: "todo-missing", itemManager: "mgr-work", todos: [todoWork], sameManager: sameMgr))
    }

    @Test func doneHistoryDetailResolvesAndRefreshesInStoreHistory() async throws {
        let initial = try JSON.decoder.decode(
            InboxItem.self,
            from: Data(Self.baseItemJSON(
                id: "done-hist-1",
                extra: #""done_at":"2026-12-01T00:00:00Z","linked_tasks":[{"id":"t-1","title":"Old","via":"link","link_state":"suggested"}]"#
            ).utf8)
        )
        let refreshedJSON = Self.baseItemJSON(
            id: "done-hist-1",
            extra: #""done_at":"2026-12-01T00:00:00Z","linked_tasks":[{"id":"t-1","title":"Old","via":"link","link_state":"confirmed"}]"#
        )
        let hub = FakeHub()
        hub.on("POST", "/api/v1/tasks/t-1/inbox-items/done-hist-1/confirm", json: "{}")
        hub.on("GET", "/api/v1/inbox/done-hist-1", json: refreshedJSON)

        let store = InboxStore(saved: .init(items: [], cursor: nil, hub: nil), cacheFolder: nil, history: [initial])
        let task = try #require(initial.linkedTasks?.first)
        let outcome = await store.confirmTaskLink(task, on: initial, api: hub.client)
        #expect(outcome?.succeeded == true)
        #expect(outcome?.refreshedItem?.linkedTasks?.first?.linkState == .confirmed)
        #expect(store.history.first?.linkedTasks?.first?.linkState == .confirmed)

        let resolved = InboxDetailView.resolveCurrent(item: initial, items: store.items, history: store.history)
        #expect(resolved.linkedTasks?.first?.linkState == .confirmed)
    }

    @Test func store401ShortCircuitsRefreshTrimsManagerAndPrioritizesBusinessError() async throws {
        let item = try JSON.decoder.decode(
            InboxItem.self,
            from: Data(Self.baseItemJSON(
                id: "in-401",
                extra: #""linked_tasks":[{"id":"t-1","title":"Task","via":"link","link_state":"suggested"}]"#
            ).utf8)
        )
        let hub = FakeHub()
        hub.on("POST", "/api/v1/tasks/t-1/inbox-items/in-401/confirm") { _ in
            throw APIError(status: 401, message: "session token expired")
        }
        hub.on("GET", "/api/v1/inbox/in-401", json: Self.baseItemJSON(id: "in-401"))

        let store = InboxStore(saved: .init(items: [item], cursor: nil, hub: nil), cacheFolder: nil)
        let task = try #require(item.linkedTasks?.first)
        let outcome = await store.confirmTaskLink(task, on: item, api: hub.client, targetManager: "  mgr-work  ")
        #expect(outcome?.succeeded == false)
        #expect(outcome?.errorMessage == "session token expired")
        #expect(outcome?.refreshedItem == nil)
        #expect(!store.isTaskLinkBusy(itemKey: item.key, taskID: task.id))
        // 401 must NOT trigger follow-up GET /api/v1/inbox/in-401 refresh.
        #expect(hub.sent("GET", "/api/v1/inbox/in-401").isEmpty)
        // Explicit targetManager must be trimmed before writing X-Persona-Manager.
        #expect(hub.sent("POST", "/api/v1/tasks/t-1/inbox-items/in-401/confirm").first?.headers[APIClient.managerHeader] == "mgr-work")

        // userMessage and businessMessage take precedence even when raw message is empty.
        let userMsgErr = APIError(status: 409, message: "", fields: ["user_message": "Friendly server message"])
        #expect(InboxStore.preservedTaskLinkErrorMessage(for: userMsgErr) == "Friendly server message")
        let bizErr = APIError(status: 503, message: "", fields: ["code": "assistant_offline"])
        #expect(!InboxStore.preservedTaskLinkErrorMessage(for: bizErr).isEmpty)
        #expect(InboxStore.preservedTaskLinkErrorMessage(for: bizErr) != "This task link action is not valid [Inbox Task Links]")
    }

    @Test func rebindCandidatesFilterCurrentTaskAndStoreRebindCallsEndpoint() async throws {
        let filtered = InboxLinkedWorkRouting.rebindCandidates(
            from: [
                .init(id: "t-current", title: "Current", subtitle: nil),
                .init(id: "t-next", title: "  Next task  ", subtitle: nil),
                .init(id: "t-next", title: "Duplicate", subtitle: nil),
                .init(id: "   ", title: "Blank", subtitle: nil),
            ],
            excludingTaskID: "t-current"
        )
        #expect(filtered.map(\.id) == ["t-next"])
        #expect(filtered.first?.title == "Next task")

        let item = try JSON.decoder.decode(
            InboxItem.self,
            from: Data(Self.baseItemJSON(
                id: "in-rebind",
                extra: #""linked_tasks":[{"id":"t-current","title":"Old","via":"link","link_state":"confirmed"}]"#
            ).utf8)
        )
        let refreshedJSON = Self.baseItemJSON(
            id: "in-rebind",
            extra: #""linked_tasks":[{"id":"t-next","title":"Next task","via":"link","link_state":"confirmed"}]"#
        )
        let hub = FakeHub()
        var rebindBody: Data?
        hub.on("POST", "/api/v1/tasks/t-current/inbox-items/in-rebind/rebind") { req in
            rebindBody = req.body
            return Data("{}".utf8)
        }
        hub.on("GET", "/api/v1/inbox/in-rebind", json: refreshedJSON)

        let store = InboxStore(saved: .init(items: [item], cursor: nil, hub: nil), cacheFolder: nil)
        let task = try #require(item.linkedTasks?.first)
        let outcome = await store.rebindTaskLink(task, to: "t-next", on: item, api: hub.client)
        #expect(outcome?.succeeded == true)
        #expect(String(decoding: try #require(rebindBody), as: UTF8.self) == #"{"to_task_id":"t-next"}"#)
        #expect(store.items.first?.linkedTasks?.first?.id == "t-next")
    }

    @Test func nMinus1RowPreservesStatusLineAndWhitespaceFollowWhoFallsBackCleanly() {
        // P1-4: On N-1 Hub (now == nil), InboxRow renders no follow text, so renderedFollow: nil keeps statusLine visible.
        let task = InboxLinkedTask(id: "t-1", phase: "doing", linkState: .confirmed, progressState: .working, statusLine: "Follow up Friday")
        let row = InboxProjectionLogic.rowLinkedTaskStatusLine(
            linkedTasks: [task],
            isDone: false,
            renderedNow: nil,
            renderedFollow: nil
        )
        #expect(row?.statusLine == "Follow up Friday")

        // P2-3: Whitespace-only follow.who falls back to "Waiting for a reply" instead of "Waiting for    ".
        var item = InboxItem(
            id: "ws-who", source: "chat", kind: "group", account: "chat",
            accountName: "Team", title: "Release", preview: "Status", count: 1
        )
        item.now = "waiting"
        item.follow = InboxFollow(who: "   \t  ", next: "   ")
        #expect(InboxNow.text(item, lang: "en") == "Waiting for a reply")
        #expect(InboxNow.text(item, lang: "zh-Hans") == "等对方回复")
        #expect(InboxNow.text(item, lang: "ja") == "相手の返信待ち")

        // P2-2: All 5 terminal thread states produce a badge; non-terminal & unknown produce nil.
        for terminal in [InboxConnectorThreadState.merged, .closed, .resolved, .approved, .completed] {
            #expect(InboxTaskProgressPresentation.threadStateChip(for: terminal) != nil, "\(terminal.rawValue)")
        }
        for nonTerminal in [InboxConnectorThreadState.open, .draft, .unknown("locked")] {
            #expect(InboxTaskProgressPresentation.threadStateChip(for: nonTerminal) == nil, "\(nonTerminal.rawValue)")
        }
    }

    // MARK: - Pass 2 Review Regression Coverage (P1-1, P1-3, P1-5)

    @Test func kernelScopePreservesExplicitManagerWhenRosterIsNil() {
        #if os(iOS)
        let explicitNoRoster = InboxLinkedWorkRouting.kernelScope(
            itemManager: "  mgr-work  ",
            roster: nil,
            currentAssistantID: "mgr-home"
        )
        #expect(explicitNoRoster.scope == .manager(TaskManagerID("mgr-work")))
        #expect(explicitNoRoster.fallbackManager == TaskManagerID("mgr-work"))

        let implicitNoRoster = InboxLinkedWorkRouting.kernelScope(
            itemManager: nil,
            roster: nil,
            currentAssistantID: "mgr-home"
        )
        #expect(implicitNoRoster.scope == .all)
        #expect(implicitNoRoster.fallbackManager == TaskManagerID("mgr-home"))

        let roster = ManagerRoster(managers: [
            HubManager(id: "assistant", name: "Home", online: true, isDefault: true),
            HubManager(id: "mgr-work", name: "Work", online: true),
        ])
        let withRoster = InboxLinkedWorkRouting.kernelScope(
            itemManager: "mgr-work",
            roster: roster,
            currentAssistantID: "assistant"
        )
        #expect(withRoster.scope == .manager(TaskManagerID("mgr-work")))
        #expect(withRoster.fallbackManager == TaskManagerID("mgr-work"))
        #endif
    }

    @Test func rebindTargetManagerErrorFallbackAndLegacyPersonalFilter() throws {
        #if os(iOS)
        // Rebind target manager never falls back to `.all`; uses explicit -> current -> assistant.
        #expect(InboxLinkedWorkRouting.rebindTargetManager(itemManager: "  mgr-work ", roster: nil, currentAssistantID: "mgr-home") == TaskManagerID("mgr-work"))
        #expect(InboxLinkedWorkRouting.rebindTargetManager(itemManager: nil, roster: nil, currentAssistantID: "mgr-home") == TaskManagerID("mgr-home"))
        #expect(InboxLinkedWorkRouting.rebindTargetManager(itemManager: nil, roster: nil, currentAssistantID: nil) == TaskManagerID(ManagerRoster.assistant))

        // Only 404/405/501 fall back to legacy TodoStore; 401/503/network errors surface inline with Retry.
        #expect(InboxLinkedWorkRouting.shouldFallbackToLegacyRebindList(for: TaskRequestError.http(status: 404, code: nil, message: "not found")))
        #expect(InboxLinkedWorkRouting.shouldFallbackToLegacyRebindList(for: TaskRequestError.http(status: 405, code: nil, message: nil)))
        #expect(InboxLinkedWorkRouting.shouldFallbackToLegacyRebindList(for: TaskRequestError.http(status: 501, code: nil, message: nil)))
        #expect(!InboxLinkedWorkRouting.shouldFallbackToLegacyRebindList(for: TaskRequestError.http(status: 401, code: nil, message: "token expired")))
        #expect(!InboxLinkedWorkRouting.shouldFallbackToLegacyRebindList(for: TaskRequestError.http(status: 503, code: nil, message: "offline")))
        #expect(!InboxLinkedWorkRouting.shouldFallbackToLegacyRebindList(for: TaskRequestError.invalidResponse))
        #expect(!InboxLinkedWorkRouting.shouldFallbackToLegacyRebindList(for: URLError(.notConnectedToInternet)))

        // Preserves verbatim TaskRequestError message.
        #expect(InboxLinkedWorkRouting.rebindLoadErrorMessage(for: TaskRequestError.http(status: 503, code: nil, message: "manager offline")) == "manager offline")
        #endif

        // Legacy fallback excludes .personal to-dos, done items, cross-manager items, and the current task.
        let personal = try JSON.decoder.decode(TodoItem.self, from: Data(#"{"id":"t-personal","title":"Groceries","item_type":"personal","manager":"mgr-work"}"#.utf8))
        let crossManager = try JSON.decoder.decode(TodoItem.self, from: Data(#"{"id":"t-other-mgr","title":"Home task","item_type":"task","manager":"mgr-home"}"#.utf8))
        let doneTask = try JSON.decoder.decode(TodoItem.self, from: Data(#"{"id":"t-done","title":"Done task","done_at":"2026-12-01T00:00:00Z","manager":"mgr-work"}"#.utf8))
        let currentTask = try JSON.decoder.decode(TodoItem.self, from: Data(#"{"id":"t-current","title":"Current","manager":"mgr-work"}"#.utf8))
        let validTask = try JSON.decoder.decode(TodoItem.self, from: Data(#"{"id":"t-valid","title":"Ship PR","item_type":"task","manager":"mgr-work"}"#.utf8))

        let filtered = InboxLinkedWorkRouting.legacyRebindCandidates(
            from: [personal, crossManager, doneTask, currentTask, validTask],
            itemManager: "mgr-work",
            excludingTaskID: "t-current",
            sameManager: { $0 == $1 }
        )
        #expect(filtered.map(\.id) == ["t-valid"])
    }

    @Test func usesCollapsibleSourceMatchesSlotShowsSourceAndContentTypes() {
        #expect(InboxDetailView.usesCollapsibleSource(hasDoc: false, hasConnector: false, hasMoment: false, hasNativeSource: true, showsSlotSource: false))
        #expect(!InboxDetailView.usesCollapsibleSource(hasDoc: false, hasConnector: false, hasMoment: false, hasNativeSource: true, showsSlotSource: true))
        #expect(!InboxDetailView.usesCollapsibleSource(hasDoc: true, hasConnector: false, hasMoment: false, hasNativeSource: true, showsSlotSource: false))
        #expect(!InboxDetailView.usesCollapsibleSource(hasDoc: false, hasConnector: true, hasMoment: false, hasNativeSource: true, showsSlotSource: false))
        #expect(!InboxDetailView.usesCollapsibleSource(hasDoc: false, hasConnector: false, hasMoment: true, hasNativeSource: true, showsSlotSource: false))
        #expect(!InboxDetailView.usesCollapsibleSource(hasDoc: false, hasConnector: false, hasMoment: false, hasNativeSource: false, showsSlotSource: false))
    }
}
