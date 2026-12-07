import Foundation
import Testing
@testable import Persona
import PersonaWire

@MainActor
struct DestructiveManagementTests {
    private let machinePath = "/api/v1/machines/box"
    private let conversationPath = "/api/v1/assistant/conversations/chat"

    @Test(arguments: [true, false])
    func machineDeleteDecodesRestartAndUsesTheDeviceRoute(restart: Bool) async throws {
        let hub = FakeHub()
        hub.on("DELETE", machinePath, json: #"{"ok":true,"restart":{"required":\#(restart),"reasons":[]}}"#)
        let result = try await hub.client.removeMachine("box")
        #expect(result.restartRequired == restart)
        let request = try #require(hub.sent("DELETE", machinePath).first)
        #expect(request.body == nil)
    }

    @Test func conversationDeleteSendsTheFullIdentity() async throws {
        let hub = FakeHub()
        hub.on("DELETE", conversationPath, json: #"{"ok":true,"deleted":true}"#)
        let key = SessionKey(group: "second", machineID: "org/box", sessionID: "chat")
        try await hub.client.showing("another-assistant").deleteAssistantConversation(key)
        let request = try #require(hub.sent("DELETE", conversationPath).first)
        #expect(request.query == ["machine_id": key.machineID])
        let body = try JSON.decoder.decode([String: String].self, from: #require(request.body))
        #expect(body == request.query)
        #expect(request.headers[APIClient.managerHeader] == nil)
    }

    @Test(arguments: [404, 410])
    func anExplicitTombstoneIsIdempotent(status: Int) async throws {
        let hub = FakeHub()
        hub.on("DELETE", conversationPath) { _ in
            throw APIError(status: status, message: "Conversation deleted", fields: ["code": "conversation_deleted"])
        }
        try await hub.client.deleteAssistantConversation(SessionKey(machineID: "box", sessionID: "chat"))
    }

    private func row(_ id: String = "chat", group: String = "", fields: String = "") throws -> Session {
        var row = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"\#(id)","assistant":true\#(fields)}"#.utf8))
        row.group = group
        return row
    }

    private func fixture() throws -> (model: AppModel, first: FakeHub, second: FakeHub, folder: URL, defaults: UserDefaults) {
        let first = FakeHub(url: "https://first.invalid"), second = FakeHub(url: "https://second.invalid")
        let folder = FileManager.default.temporaryDirectory.appending(path: "removal-" + UUID().uuidString)
        let defaults = try #require(UserDefaults(suiteName: folder.lastPathComponent))
        let registry = HubRegistry(hubs: [
            PairedHub(config: first.client.config),
            PairedHub(config: second.client.config, group: "second")
        ])
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(registry) }, hubSelectionDefaults: defaults)
        try #require(model.link("")).transportForTests = first.client.transport
        try #require(model.link("second")).transportForTests = second.client.transport
        return (model, first, second, folder, defaults)
    }

    @Test func machineEligibilityUsesItsOwnHubAndLinkState() throws {
        let f = try fixture()
        let box = Machine(id: "box", name: "Box", kind: "ssh", online: false)
        let hub = Machine(id: "center", name: "Center", kind: "hub", online: true)
        var switching = Machine(id: "switching", name: "Switching", kind: "ssh", online: true)
        switching.linkSwitch = MachineLinkSwitch(available: false, phase: "installing")
        f.model.link("")?.received(HubHello(features: [RemovalRules.machineFeature]))
        f.model.replaceMachines("", [box])
        f.model.replaceMachines("second", [box, hub, switching])
        let secondBox = MachineRef(group: "second", id: "box")
        #expect(f.model.canRemoveMachine(box.ref))
        #expect(!f.model.canRemoveMachine(secondBox))
        f.model.link("second")?.received(HubHello(features: [RemovalRules.machineFeature]))
        #expect(f.model.canRemoveMachine(secondBox))
        #expect(!f.model.canRemoveMachine(MachineRef(group: "second", id: hub.id)))
        #expect(!f.model.canRemoveMachine(MachineRef(group: "second", id: switching.id)))
        #expect(!f.model.canRemoveMachine(MachineRef(group: "second", id: "missing")))
    }

    @Test(arguments: [true, false])
    func machineRemovalRefreshesAndClearsOnlyTheTargetGroup(restart: Bool) async throws {
        let f = try fixture()
        let box = Machine(id: "box", name: "Box", kind: "link", online: true)
        f.second.on("DELETE", machinePath, json: #"{"ok":true,"restart":{"required":\#(restart)}}"#)
        let kept = #"{"id":"box","name":"Box","kind":"link","online":true}"#
        f.second.on("GET", "/api/v1/machines", json: #"{"machines":[\#(restart ? kept : "")]}"#)
        f.model.link("second")?.received(HubHello(features: [RemovalRules.machineFeature]))
        f.model.replaceMachines("", [box])
        f.model.replaceMachines("second", [box])
        let ref = MachineRef(group: "second", id: box.id)
        @StoredValue("dev.machineFilter", store: f.defaults) var machineFilter = ""
        machineFilter = ref.path
        f.model.pairingEngineMachine = ref
        f.model.openChat = SessionKey(group: ref.group, machineID: ref.id, sessionID: "agent")

        let result = try await f.model.removeMachine(ref)

        #expect(result.restartRequired == restart)
        #expect(f.second.sent("DELETE", machinePath).count == 1)
        #expect(f.second.sent("GET", "/api/v1/machines").count == 1)
        #expect(f.first.sent("DELETE", machinePath).isEmpty)
        #expect(f.first.sent("GET", "/api/v1/machines").isEmpty)
        #expect(f.model.machine(box.ref)?.name == box.name)
        #expect((f.model.machine(ref) != nil) == restart)
        #expect(machineFilter.isEmpty)
        #expect(f.model.pairingEngineMachine == nil)
        #expect(f.model.openChat == nil)
    }

    @Test func linkSwitchRefusalPreservesTheMachineAndItsSelection() async throws {
        let f = try fixture()
        let box = Machine(id: "box", name: "Box", kind: "ssh", online: true)
        f.first.on("DELETE", machinePath) { _ in
            throw APIError(status: 409, message: "Hub refusal", fields: ["code": "link_switch_in_progress"])
        }
        f.model.link("")?.received(HubHello(features: [RemovalRules.machineFeature]))
        f.model.replaceMachines("", [box])
        f.model.pairingEngineMachine = box.ref
        do {
            _ = try await f.model.removeMachine(box.ref)
            Issue.record("The hub refused removal")
        } catch let error as APIError {
            #expect(error.status == 409)
            #expect(error.code == "link_switch_in_progress")
            #expect(error.localizedDescription == String(localized: "This computer is already switching to Persona Link."))
        }
        #expect(f.model.machine(box.ref) != nil)
        #expect(f.model.pairingEngineMachine == box.ref)
        #expect(f.first.sent("GET", "/api/v1/machines").isEmpty)
    }

    @Test(arguments: [
        #","starting":true"#, #","waiting":true"#, #","pending_interactions":1"#,
        #","queued":["draft"]"#, #","queued_relayed":1"#, #","compaction":{"state":"running"}"#,
        #","background_working":true"#, #","background_waiting":true"#, #","status":"working""#,
        #","status":"blocked""#, #","state":"working""#, #","state":"needs_you""#
    ])
    func everyBusySignalBlocksConversationDeletion(fields: String) throws {
        #expect(!RemovalRules.conversation(try row(fields: fields), features: [RemovalRules.conversationFeature],
                                           mainID: "main", backgroundSupervisor: "background"))
    }

    @Test func onlyIdentifiedOrdinaryOrArchivedAssistantChatsAreEligible() throws {
        let feature: Set<String> = [RemovalRules.conversationFeature]
        let chat = try row()
        #expect(RemovalRules.conversation(chat, features: feature, mainID: "main", backgroundSupervisor: "background"))
        #expect(!RemovalRules.conversation(chat, features: [], mainID: nil, backgroundSupervisor: nil))
        #expect(!RemovalRules.conversation(chat, features: feature, mainID: chat.sessionID, backgroundSupervisor: nil))
        #expect(!RemovalRules.conversation(chat, features: feature, mainID: nil, backgroundSupervisor: chat.sessionID))

        let archived = try row(fields: #","archived":true,"deleted":false"#)
        #expect(archived.deleted == false)
        #expect(chat.deleted == nil)
        #expect(RemovalRules.conversation(archived, features: feature, mainID: nil, backgroundSupervisor: nil))
        let tombstone = try row(fields: #","deleted":true"#)
        #expect(tombstone.deleted == true)
        #expect(!RemovalRules.conversation(tombstone, features: feature, mainID: nil, backgroundSupervisor: nil))

        var placeholder = chat
        placeholder.machineID = ""
        #expect(!RemovalRules.conversation(placeholder, features: feature, mainID: nil, backgroundSupervisor: nil))
        placeholder = try row(" ")
        #expect(!RemovalRules.conversation(placeholder, features: feature, mainID: nil, backgroundSupervisor: nil))
        var agent = chat
        agent.assistant = false
        #expect(!RemovalRules.conversation(agent, features: feature, mainID: nil, backgroundSupervisor: nil))
    }

    @Test(arguments: ["not_found", "conversation_protected", "conversation_busy"])
    func unrelatedRefusalsKeepTheirStatusAndHubWording(code: String) async throws {
        let hub = FakeHub()
        let status = ["not_found": 404, "conversation_protected": 400, "conversation_busy": 409][code]!
        hub.on("DELETE", conversationPath) { _ in
            throw APIError(status: status, message: "Hub explanation", fields: ["code": code])
        }
        do {
            try await hub.client.deleteAssistantConversation(SessionKey(machineID: "box", sessionID: "chat"))
            Issue.record("Expected the hub's refusal")
        } catch let error as APIError {
            #expect(error.status == status)
            #expect(error.code == code)
            #expect(error.localizedDescription == "Hub explanation")
        }
    }

    @Test func ambiguousSuccessDoesNotConfirmRemoval() async {
        let hub = FakeHub()
        hub.on("DELETE", machinePath, json: #"{"ok":false}"#)
        hub.on("DELETE", conversationPath, json: #"{"ok":true,"deleted":false}"#)
        await #expect(throws: RemovalError.unconfirmed) { _ = try await hub.client.removeMachine("box") }
        await #expect(throws: RemovalError.unconfirmed) {
            try await hub.client.deleteAssistantConversation(SessionKey(machineID: "box", sessionID: "chat"))
        }
    }

    @Test func nonCurrentHubDeletionLeavesTheOpenChatAndItsDraftAlone() async throws {
        let f = try fixture()
        let first = try row(), second = try row(group: "second")
        f.model.applySessions([first.machineRef: [first], second.machineRef: [second]])
        f.model.link("")?.received(HubHello(features: [RemovalRules.conversationFeature]))
        #expect(!f.model.canDeleteAssistantConversation(second))
        await #expect(throws: RemovalError.conversationUnavailable) {
            try await f.model.deleteAssistantConversation(second)
        }
        f.model.link("second")?.received(HubHello(features: [RemovalRules.conversationFeature]))
        f.model.assistantCurrent = first.key
        f.model.drafts = [first.key: "keep", second.key: "discard"]
        f.second.on("DELETE", conversationPath) { _ in
            throw APIError(status: 404, message: "Deleted", fields: ["code": "conversation_deleted"])
        }

        try await f.model.deleteAssistantConversation(second)

        #expect(f.first.sent("DELETE", conversationPath).isEmpty)
        #expect(f.second.sent("DELETE", conversationPath).count == 1)
        #expect(f.model.assistantCurrent == first.key)
        #expect(f.model.latest(first.key) != nil)
        #expect(f.model.latest(second.key) == nil)
        #expect(f.model.drafts == [first.key: "keep"])
    }

    @Test func deletingTheOpenChatDropsItsCacheAndFallsBackToRoutedMain() async throws {
        let f = try fixture()
        f.model.link("")?.received(HubHello(features: [RemovalRules.conversationFeature]))
        f.first.on("GET", "/api/v1/assistant", json: #"{"machine_id":"box","main_machine_id":"main-box","main":"main","background_supervisor":"background","launcher":"claude","cwd":"/work","conversations":[],"timezone_picked":true}"#)
        f.first.on("DELETE", conversationPath, json: #"{"ok":true,"deleted":true}"#)
        await f.model.refreshAssistant()
        let main = SessionKey(machineID: "main-box", sessionID: "main")
        let chat = try row()
        #expect(f.model.assistantMain == main)
        #expect(!f.model.canDeleteAssistantConversation(try row("main")))
        #expect(!f.model.canDeleteAssistantConversation(try row("background")))
        f.model.applySessions([chat.machineRef: [chat]])
        f.model.assistantCurrent = chat.key
        f.model.drafts[chat.key] = "unsent"
        f.model.composerFocus = chat.key
        _ = f.model.chat(chat.key)
        ChatCache.queueSave(chat.key, items: [], hasMore: false, history: "old", covered: 1, clearFloorSeq: 1, in: f.folder)
        #expect(ChatCache.load(chat.key, in: f.folder) != nil)

        try await f.model.deleteAssistantConversation(chat)

        #expect(f.model.assistantCurrent == main)
        #expect(f.model.latest(chat.key) == nil)
        #expect(f.model.existingChat(chat.key) == nil)
        #expect(f.model.drafts[chat.key] == nil)
        #expect(f.model.composerFocus == nil)
        #expect(ChatCache.load(chat.key, in: f.folder) == nil)
    }

    @Test func deletionLeavesNewerNavigationAlone() async throws {
        let f = try fixture()
        f.model.link("")?.received(HubHello(features: [RemovalRules.conversationFeature]))
        let chat = try row()
        let later = try row("later")
        f.model.assistantCurrent = chat.key
        f.first.on("DELETE", conversationPath) { _ in
            f.model.assistantCurrent = later.key
            return Data(#"{"ok":true,"deleted":true}"#.utf8)
        }
        try await f.model.deleteAssistantConversation(chat)
        #expect(f.model.assistantCurrent == later.key)
    }

    @Test func deletingTheFormerMainReadsTheCurrentMainRoute() async throws {
        let f = try fixture()
        f.first.on("GET", "/api/v1/assistant", json: #"{"machine_id":"box","main":"chat","launcher":"claude","cwd":"/work","conversations":[],"timezone_picked":true}"#)
        await f.model.refreshAssistant()
        let former = try row()
        f.model.assistantCurrent = former.key
        #expect(f.model.assistantMain == former.key)
        f.first.on("GET", "/api/v1/assistant", json: #"{"machine_id":"box","main":"new-main","launcher":"claude","cwd":"/work","conversations":[],"timezone_picked":true}"#)

        f.model.handle(.conversationDeleted(former.key), group: "")

        let main = SessionKey(machineID: "box", sessionID: "new-main")
        try await waitForRefreshTest { f.model.assistantCurrent == main }
        #expect(f.model.assistantMain == main)
    }

    @Test func assistantListsExcludeOpenArchivedAndSpaceTombstones() throws {
        let open = try row("open")
        let archived = try row("archive", fields: #","archived":true"#)
        let tombstones = [
            try row("deleted-open", fields: #","deleted":true"#),
            try row("deleted-archive", fields: #","deleted":true,"archived":true"#),
            try row("deleted-health", fields: #","deleted":true,"space":"health""#),
            try row("deleted-project", fields: #","deleted":true,"space":"project""#)
        ]
        let lists = AssistantLists([open, archived] + tombstones, group: "")
        #expect(lists.open == [open])
        #expect(lists.archived == [archived])
        #expect(lists.health.isEmpty)
        #expect(lists.spaces.isEmpty)
    }

    @Test func fetchedSpaceRowsRespectLiveDeletionAndWireTombstones() async throws {
        let f = try fixture()
        f.first.on("GET", "/api/v1/assistant", json: #"{"machine_id":"box","launcher":"claude","cwd":"/work","conversations":[{"session_id":"chat","assistant":true},{"session_id":"gone","assistant":true,"deleted":true}]}"#)
        var deps = AssistantDeps(api: { f.first.client }, report: { _ in }, toast: { _ in }, open: { _ in })
        deps.conversationIsDeleted = { f.model.isDeletedConversation($0) }
        let space = SpaceHomeModel(slug: "project", deps: deps)
        let health = HealthModel(deps: deps)
        await space.loadConversations()
        await health.load(machine: "box")
        let chat = try row()
        #expect(space.fetched.map(\.key) == [chat.key])
        #expect(health.fetched.map(\.key) == [chat.key])

        f.model.handle(.conversationDeleted(chat.key), group: "")

        #expect(space.fetched.isEmpty)
        #expect(health.fetched.isEmpty)
    }

    @Test(arguments: [
        #"{"type":"sessions","machine_id":"box","sessions":[{"session_id":"chat","assistant":true,"deleted":true}]}"#,
        #"{"type":"sessions_delta","machine_id":"box","upsert":[{"session_id":"chat","assistant":true,"deleted":true}],"remove":[]}"#,
        #"{"type":"conversation_deleted","machine_id":"box","session_id":"chat"}"#
    ])
    func liveTombstonesWinOverQueuedAndLateSnapshots(event: String) throws {
        let f = try fixture()
        let first = try row(), second = try row(group: "second")
        f.model.applySessions([first.machineRef: [first], second.machineRef: [second]])
        f.model.handle(.sessions(machineID: "box", [second]), group: "second")
        let push = try #require(ServerEvent.decode(Data(event.utf8)))
        f.model.handle(push.stamped("second"), group: "second")
        f.model.handle(.sessionsDelta(machineID: "box", upsert: [second], remove: []), group: "second")
        f.model.landPendingSessions()
        f.model.landCompleteSessionList([second], group: "second")
        f.model.handle(.delta(second.key, text: "late"), group: "second")
        #expect(f.model.latest(first.key) == first)
        #expect(f.model.latest(second.key) == nil)
        #expect(f.model.existingChat(second.key) == nil)
        #expect(f.model.isDeletedConversation(second.key))
    }

    @Test func archiveResponseCannotRestoreADeletedConversation() async throws {
        let f = try fixture()
        let tombstone = try row(fields: #","deleted":true"#)
        let chat = try row()
        f.model.applySessions([chat.machineRef: [chat]])
        f.first.on("POST", conversationPath + "/archive") { _ in
            f.model.landCompleteSessionList([tombstone], group: "")
            throw APIError(status: 410, message: "Deleted", fields: ["code": "conversation_deleted"])
        }
        await f.model.archiveConversation(chat.key, true)
        #expect(f.model.latest(chat.key) == nil)
        #expect(f.model.archivedConversations.isEmpty)
        #expect(f.model.isDeletedConversation(chat.key))
        #expect(f.model.toast == nil)
    }

    @Test func aRestoredSnapshotDoesNotPublishTombstonesOrTheirDrafts() async throws {
        let f = try fixture()
        let tombstone = try row(fields: #","deleted":true"#)
        let other = try row("other")
        let snapshot = AppModel.DevSnapshot(machines: [], sessions: [tombstone, other], interactions: [], assistant: nil)
        let name = AppModel.snapshotName("")
        let folder = f.folder
        await Task.detached { StateCache.saveNow(name, snapshot, in: folder) }.value
        f.model.drafts = [tombstone.key: "discard", other.key: "keep"]

        f.model.restoreSaved()

        #expect(f.model.assistantConversations.map(\.key) == [other.key])
        #expect(f.model.latest(tombstone.key) == nil)
        #expect(f.model.drafts == [other.key: "keep"])
    }
}
