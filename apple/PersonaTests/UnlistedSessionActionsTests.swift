import Foundation
import PersonaWire
import Testing
@testable import Persona

@MainActor @Suite(.serialized)
struct UnlistedSessionActionsTests {
    @Test(arguments: [true, false])
    func historyHasOnlyReadActionsUntilTheListSuppliesTheRow(assistant: Bool) async throws {
        let hub = FakeHub()
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        let registry = HubRegistry(hubs: [PairedHub(config: hub.client.config)])
        let app = AppModel(stateFolder: folder, readHubRegistry: { .registry(registry) })
        let link = try #require(app.link(""))
        link.transportForTests = hub.client.transport
        link.received(HubHello(features: ["sessions_lookup", RemovalRules.conversationFeature, MainConversationActions.compactFeature]))
        let settings = """
        {"machine_id":"box","launcher":"claude","cwd":"/work","main":"main",
         "conversation_pins_supported":true,"conversations":[]}
        """
        app.assistantSettingsSaved(try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(settings.utf8)))
        let key = SessionKey(machineID: "box", sessionID: "earlier")
        let path = "/api/v1/sessions/box/earlier"
        hub.on("GET", "/api/v1/sessions", json: #"{"sessions":[],"total":0,"revision":"r1","has_more":false}"#)
        hub.on("GET", path + "/info", json: """
        {"machine_id":"box","session_id":"earlier","status":"offline","state":"offline","archived":false,
         "assistant":\(assistant),"capabilities":{"read":true,"send":false}}
        """)
        app.openChat = key
        await app.refreshSessionDetail(key)
        let row = try #require(app.session(key))
        #expect(row.unlisted)
        #expect(!row.canDelete)
        #expect(!ConversationNotesLogic.isEligible(row, mainID: "main", backgroundSupervisor: nil))
        func noteEntryIDs(_ session: Session) -> [String] {
            ConversationNotesLogic.settingsEntries(
                pinnedIDs: [session.sessionID], leaderIDs: [], leaders: [], conversations: [session],
                directionNames: [:], mainID: "main", backgroundSupervisor: nil
            ).map(\.id)
        }
        if assistant { #expect(noteEntryIDs(row).isEmpty) }
        #expect(!app.canDeleteAssistantConversation(row))
        #expect(!row.canChangeModes)
        let history = AgentActionFacts(session: row, todoHub: true, autoRename: true, canShare: true)
        #expect(history.items.map(\.id) == [.copyDirectory])
        #expect(history.layout.last == nil)
        #expect(AssistantSessionAction.available(hasCompactionEndpoint: true, takesContextCommands: true,
                                                 canInterrupt: true, unlisted: row.unlisted) == [.info, .copyID])
        #expect(!AssistantTopBar.canPickDirectly(Launcher(name: "claude"), for: row))
        #expect(!app.canCompact(key))
        app.markSeen(key)
        #expect(app.seenMark(key) == nil)
        app.togglePin(key)
        #expect(!app.isPinned(key))
        app.toggleMute(key)
        #expect(!app.isMuted(key))
        let deleted = await app.deleteSession(key)
        #expect(!deleted)
        await app.archiveConversation(key, true)
        await app.pinConversation(key.sessionID, machineID: key.machineID)
        await app.unpinConversation(key.sessionID)
        #expect(hub.sent("DELETE", path).isEmpty)
        let conversation = "/api/v1/assistant/conversations/earlier"
        #expect(hub.sent("POST", conversation + "/archive").isEmpty)
        #expect(hub.sent("POST", conversation + "/pin").isEmpty)
        #expect(hub.sent("DELETE", conversation + "/pin").isEmpty)

        var listed = row
        listed.unlisted = false
        app.applySessions([key.machineRef: [listed]])
        let current = try #require(app.session(key))
        #expect(!current.unlisted)
        if assistant {
            #expect(ConversationNotesLogic.isEligible(current, mainID: "main", backgroundSupervisor: nil))
            #expect(noteEntryIDs(current) == [key.sessionID])
            #expect(app.canDeleteAssistantConversation(current))
            #expect(app.canCompact(key))
        } else {
            let actions = AgentActionFacts(session: current)
            #expect(actions.items.contains { $0.id == .pin })
            #expect(actions.layout.last?.id == .delete)
        }
    }
}
