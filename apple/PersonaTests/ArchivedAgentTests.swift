import Foundation
import PersonaWire
import Testing
@testable import Persona

@MainActor @Suite(.serialized)
struct ArchivedAgentTests {
    private let key = SessionKey(machineID: "example", sessionID: "a0bc1234-7168-4d06-9823-29ac54dce000")
    private let sessions = "/api/v1/sessions"

    private var row: String {
        """
        {"machine_id":"\(key.machineID)","session_id":"\(key.sessionID)","title":"Release notes","archived":true,
         "archive_source":{"kind":"user","action":"archive_close","client":"ios-app","device":"Example device"}}
        """
    }

    @Test(arguments: ["persona://session", "https://fake.invalid/s"])
    func aColdLinkReadsArchivedDetailAndTranscript(base: String) async throws {
        let hub = FakeHub()
        hub.on("GET", sessions) { request in
            #expect(request.query == ["summary": "0", "machine_id": self.key.machineID,
                                      "session_id": self.key.sessionID, "include_archived": "1"])
            return Data(#"{"sessions":[\#(self.row)],"total":1,"revision":"r1","has_more":false}"#.utf8)
        }
        let itemsPath = "\(sessions)/\(key.machineID)/\(key.sessionID)/items"
        hub.on("GET", itemsPath, json: #"{"items":[{"id":"m1","seq":1,"role":"user","kind":"text","text":"Draft release notes"}],"has_more":false,"to_seq":1}"#)
        let app = try makeApp(hub)
        #expect(app.allSessions.isEmpty)
        #expect(app.latest(key) == nil)
        let url = try #require(URL(string: "\(base)/\(key.machineID)/\(key.sessionID)?at=m1"))
        #expect(app.openOwnLink(url) == .opened)
        #expect(app.openChat == key)
        #expect(app.messageJump?.item == "m1")

        await app.refreshSessionDetail(key)
        await app.loadInitial(key)
        #expect(app.session(key)?.isArchivedAgent == true)
        #expect(app.session(key)?.canSend == false)
        #expect(app.missingSessionReason(key) == nil)
        #expect(app.chat(key).items.contains { $0.id == "m1" })
        #expect(hub.sent("GET", "\(sessions)/\(key.machineID)/\(key.sessionID)/info").isEmpty)

        let active = try decode(#"{"machine_id":"example","session_id":"active","title":"Active"}"#)
        app.applySessions([key.machineRef: [active]])
        #expect(app.allSessions.map(\.key) == [active.key])
        #expect(app.session(key)?.archiveSource?.kind == .user)
    }

    @Test(arguments: [true, false])
    func aColdShortLinkResolvesOnItsOwnMachineBeforeOpening(lookup: Bool) async throws {
        let hub = FakeHub()
        hub.on("GET", sessions, json: #"{"sessions":[],"total":0,"revision":"r1","has_more":false}"#)
        hub.on("GET", sessions + "/example/a0bc1234/info") { _ in
            throw APIError(status: 404, message: "", rawBody: Data(#"{"code":"not_found"}"#.utf8))
        }
        hub.on("GET", sessions + "/archived") { request in
            #expect(request.query["machine_id"] == self.key.machineID)
            let other = self.row.replacingOccurrences(of: #""machine_id":"example""#, with: #""machine_id":"other""#)
            return Data(#"{"sessions":[\#(other),\#(self.row)]}"#.utf8)
        }
        let app = try makeApp(hub, exactLookup: lookup)
        let url = try #require(URL(string: "persona://session/example/a0bc1234?at=m1"))
        #expect(app.openOwnLink(url) == .opened)
        await app.archivedLinkLookup?.value
        #expect(app.openChat == key)
        #expect(app.messageJump?.key == key)
        #expect(app.session(key)?.isArchivedAgent == true)
        #expect(app.allSessions.isEmpty)

        let archived = try decode(row)
        let collision = try decode(row.replacingOccurrences(of: key.sessionID, with: "a0bc1234-7168-4d06-9823-29ac54dce001"))
        let prefix = SessionKey(machineID: key.machineID, sessionID: "a0bc1234")
        #expect(AppModel.archivedLinkMatch(prefix, in: [archived, collision]) == nil)
        let exact = try decode(row.replacingOccurrences(of: key.sessionID, with: prefix.sessionID))
        #expect(AppModel.archivedLinkMatch(prefix, in: [archived, exact])?.key == exact.key)
    }

    @Test(arguments: [true, false])
    func anOlderHubFallsBackToInfoForAnArchivedRow(exactLookup: Bool) async throws {
        let hub = FakeHub()
        hub.on("GET", sessions) { request in
            #expect(request.query["session_id"] == self.key.sessionID)
            #expect(request.query["include_archived"] == nil)
            return Data(#"{"sessions":[],"total":0,"revision":"r1","has_more":false}"#.utf8)
        }
        let infoPath = "\(sessions)/\(key.machineID)/\(key.sessionID)/info"
        hub.on("GET", infoPath, json: row.replacingOccurrences(of: #""machine_id":"example","#, with: ""))
        let app = try makeApp(hub, archives: false, exactLookup: exactLookup)
        app.openChat = key
        await app.refreshSessionDetail(key)
        #expect(app.session(key)?.isArchivedAgent == true)
        #expect(app.session(key)?.group == key.group)
        #expect(app.missingSessionReason(key) == nil)
        #expect(hub.sent("GET", infoPath).count == 1)
        #expect(hub.sent("GET", sessions).count == (exactLookup ? 1 : 0))
    }

    @Test func rankedSearchOptsIntoArchivesAndKeepsServerOrder() async throws {
        let hub = FakeHub()
        hub.on("GET", sessions) { request in
            #expect(request.query == ["search": "release", "summary": "1", "roots": "1", "limit": "50", "include_archived": "1"])
            return Data(#"{"sessions":[\#(self.row),{"machine_id":"example","session_id":"active","title":"Release follow-up"}],"search_hits":{}}"#.utf8)
        }
        var client = hub.client
        client.group = "team"
        client.sessionsSearch = true
        client.agentSessionArchives = true
        client.sessionsHierarchy = true
        let answer = try await client.searchAgentSessions("release", limit: 50)
        let matches = try #require(answer)
        #expect(matches.map(\.sessionID) == [key.sessionID, "active"])
        #expect(matches.map(\.isArchivedAgent) == [true, false])
        #expect(matches.allSatisfy { $0.group == "team" })

        hub.on("GET", sessions, json: #"{"sessions":[]}"#)
        #expect(try await client.searchAgentSessions("release", limit: 50) == nil)
    }

    @Test func archiveSourceMapsHubValuesToLocalizedLabels() throws {
        let archived = try decode(row)
        #expect(archived.archiveSource?.action == .archiveClose)
        #expect(archived.archiveSourceLabel == String(localized: "Closed and archived manually") + " · iOS · Example device")
        let cases = [
            (#"{"kind":"user","action":"force_archive"}"#, String(localized: "Force-archived manually")),
            (#"{"kind":"space_close"}"#, String(localized: "Archived when the space closed")),
            (#"{"kind":"assistant","tool":"agent_archive"}"#, String(localized: "Archived by the assistant")),
            (#"{"kind":"idle_api"}"#, String(localized: "Archived while idle")),
            (#"{"kind":"auto_closed"}"#, String(localized: "Automatically archived after closing")),
            (#"{"kind":"task_retired"}"#, String(localized: "Automatically archived after the task finished")),
            (#"{"kind":"auto_active"}"#, String(localized: "Automatically restored on new activity")),
            (#"{"kind":"future_kind"}"#, String(localized: "Not recorded [Archive Source]")),
        ]
        for (json, label) in cases {
            let source = try JSON.decoder.decode(AgentArchiveSource.self, from: Data(json.utf8))
            #expect(source.localizedLabel == label)
        }
        #expect(try decode(#"{"session_id":"old","archived":true}"#).archiveSourceLabel == String(localized: "Not recorded [Archive Source]"))
    }

    private func makeApp(_ hub: FakeHub, archives: Bool = true, exactLookup: Bool = true) throws -> AppModel {
        let app = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: UUID().uuidString))
        var client = hub.client
        client.sessionLookup = exactLookup
        client.agentSessionArchives = archives
        app.apiForTests = client
        app.linkHooksForTests = (transport: try #require(client.transport), socket: { SyncSocket() })
        app.connectOnly(ServerConfig(url: hub.url, token: "fixture"))
        return app
    }

    private func decode(_ json: String) throws -> Session {
        try JSON.decoder.decode(Session.self, from: Data(json.utf8))
    }
}
