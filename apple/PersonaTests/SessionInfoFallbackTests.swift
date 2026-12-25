import Foundation
import PersonaWire
import Testing
@testable import Persona

@MainActor @Suite(.serialized)
struct SessionInfoFallbackTests {
    private let key = SessionKey(machineID: "box", sessionID: "abcd1234")
    private let list = "/api/v1/sessions"
    private let info = "/api/v1/sessions/box/abcd1234/info"
    private let history = """
        {"machine_id":"box","session_id":"abcd1234","archived":false,"status":"offline","manager":"other",
         "title":"History","agent":"claude","can_fork":true,"capabilities":{"read":true,"send":false}}
        """

    private func model(_ hub: FakeHub, lookup: Bool = true) -> AppModel {
        let app = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: UUID().uuidString))
        var api = hub.client
        api.sessionLookup = lookup
        api.agentSessionArchives = true
        app.apiForTests = api
        hub.on("GET", list, json: #"{"sessions":[],"has_more":false,"revision":"r1","total":0}"#)
        hub.on("GET", info, json: history)
        hub.on("GET", list + "/archived", json: """
            {"sessions":[{"session_id":"abcd1234-other","machine_id":"box","archived":true}]}
            """)
        return app
    }

    private func live() throws -> Session {
        try JSON.decoder.decode(Session.self, from: Data("""
            {"machine_id":"box","session_id":"abcd1234","manager":"other","status":"idle","title":"Live"}
            """.utf8))
    }

    @Test(arguments: [true, false])
    func onlyConfirmedMissesOpenTheOtherArchive(lookup: Bool) async throws {
        for (status, body) in [
            (404, ""), (404, "[]"), (404, "{broken"), (404, #"{"code":""}"#), (404, #"{"code":null}"#),
            (404, #"{"reason":"no_transcript"}"#), (404, #"{"code":"not_found","confirmed_missing":false}"#),
            (404, #"{"code":"session_hidden"}"#), (404, #"{"code":"conversation_deleted"}"#),
            (410, #"{"code":"conversation_deleted"}"#), (405, ""), (501, ""), (500, "{}")
        ] {
            let hub = FakeHub()
            let app = model(hub, lookup: lookup)
            hub.on("GET", info) { _ in throw APIError(status: status, message: "", rawBody: Data(body.utf8)) }
            app.openLinkedAgent(key, item: nil)
            await app.archivedLinkLookup?.value
            #expect(!hub.sent("GET", info).isEmpty)
            #expect(hub.sent("GET", list + "/archived").isEmpty, "\(status) \(body)")
            #expect(app.openChat == nil || app.openChat == key)
        }
    }

    @Test(arguments: [405, 501])
    func unsupportedInfoUsesCompleteIdentityOnLaterPages(status: Int) async throws {
        for lookup in [true, false] {
            let hub = FakeHub()
            let app = model(hub, lookup: lookup)
            hub.on("GET", info) { _ in throw APIError(status: status, message: "") }
            hub.on("GET", list) { request in
                if request.query["session_id"] != nil { return Data(#"{"sessions":[]}"#.utf8) }
                if request.query["cursor"] == "next" {
                    return Data(#"{"sessions":[{"machine_id":"box","session_id":"abcd1234","title":"Here"}]}"#.utf8)
                }
                return Data("""
                    {"sessions":[{"machine_id":"other","session_id":"abcd1234"},
                    {"machine_id":"box","session_id":"abcd1234-other"}],"has_more":true,"next_cursor":"next"}
                    """.utf8)
            }
            app.openChat = key
            await app.refreshSessionDetail(key)
            #expect(app.session(key)?.title == "Here")
            #expect(app.session(key)?.unlisted == false)
            #expect(hub.sent("GET", list + "/archived").isEmpty)
        }
    }

    @Test func historySurvivesFilteredLandingsOnlyWhileHeld() async throws {
        let hub = FakeHub()
        let app = model(hub)
        app.openChat = key
        await app.refreshSessionDetail(key)
        let row = try #require(app.session(key))
        #expect(row.unlisted && row.canRead && !row.canSend && !row.canTerminal && !row.canChangeModes)
        #expect(!row.isCompleteRow)
        #expect(row.canFork == false && row.capabilities?.model == false)
        #expect(app.allSessions.isEmpty)
        app.landCompleteSessionList([], group: "", manager: "main")
        #expect(app.latest(key)?.unlisted == true)
        #expect(app.allSessions.isEmpty)
        #expect(app.sessionsByMachine[key.machineRef]?.isEmpty != false)
        app.openChat = nil
        #expect(app.session(key) == nil)
        app.openChat = key
        await app.refreshSessionDetail(key)
        let listed = try live()
        app.applySessions([key.machineRef: [listed]])
        #expect(app.session(key) == listed)
        app.landCompleteSessionList([], group: "", manager: "main")
        #expect(app.allSessions == [listed])
        app.openChat = nil
        #expect(app.latest(key) == listed)
    }

    @Test(arguments: [true, false], ["session_hidden", "not_found"])
    func mismatchedTombstonesAndMissingHistoryKeepTheOutbox(machine: Bool, code: String) async throws {
        let hub = FakeHub()
        let app = model(hub)
        app.openChat = key
        let pending = PendingMessage(text: "local", images: [])
        app.chat(key).pending = [pending]
        let identity = machine ? #""machine_id":"other","session_id":"abcd1234""# : #""machine_id":"box","session_id":"other""#
        hub.on("GET", info, json: #"{\#(identity),"deleted":true,"status":"deleted"}"#)
        await app.refreshSessionDetail(key)
        #expect(!app.isDeletedConversation(key))
        #expect(app.latest(key) == nil)
        hub.on("GET", info, json: history)
        await app.refreshSessionDetail(key)
        #expect(app.latest(key)?.unlisted == true)
        hub.on("GET", info) { _ in
            throw APIError(status: 404, message: "", rawBody: Data(#"{"code":"\#(code)"}"#.utf8))
        }
        await app.refreshSessionDetail(key)
        #expect(app.latest(key) == nil)
        #expect(!app.isDeletedConversation(key))
        #expect(app.chat(key).pending.map(\.id) == [pending.id])
    }

    @Test(arguments: [true, false])
    func tombstonesRequireBothStatusAndIdentity(onList: Bool) async throws {
        for (status, extra, deleted) in [(404, "", true), (410, "", true), (500, "", false),
                                         (404, #","session_id":"other""#, false), (410, #","machine_id":"other""#, false)] {
            let hub = FakeHub()
            let app = model(hub)
            app.openChat = key
            let pending = PendingMessage(text: "local", images: [])
            app.chat(key).pending = [pending]
            hub.on("GET", onList ? list : info) { _ in
                throw APIError(status: status, message: "", rawBody: Data(#"{"code":"conversation_deleted"\#(extra)}"#.utf8))
            }
            await app.refreshSessionDetail(key)
            #expect(app.isDeletedConversation(key) == deleted)
            if !deleted { #expect(app.chat(key).pending.map(\.id) == [pending.id]) }
        }
    }

    @Test func anotherManagersLandingCannotInvalidateTheHeldRowsLookup() async throws {
        let hub = FakeHub()
        let app = model(hub)
        let listed = try live()
        app.openChat = key
        app.applySessions([key.machineRef: [listed]])
        app.landCompleteSessionList([], group: "", manager: "main")
        var other = listed
        other.sessionID = "another"
        other.manager = "main"
        hub.on("GET", info) { _ in
            app.landCompleteSessionList([other], group: "", manager: "main")
            throw APIError(status: 404, message: "", rawBody: Data(#"{"code":"session_hidden"}"#.utf8))
        }
        await app.refreshSessionDetail(key)
        #expect(app.latest(key) == nil)
        #expect(app.allSessions == [other])
    }

    @Test(arguments: [true, false])
    func shortLinkCannotRestoreHistoryAfterRemoval(pushFirst: Bool) async throws {
        let hub = FakeHub()
        let app = model(hub)
        let listed = try live()
        hub.on("GET", info) { _ in
            if pushFirst { app.applySessions([self.key.machineRef: [listed]]) }
            app.handle(.sessionsDelta(machineID: "box", upsert: [], remove: [self.key.sessionID]), group: "")
            app.landPendingSessions()
            hub.on("GET", self.info) { _ in
                throw APIError(status: 404, message: "", rawBody: Data(#"{"code":"session_hidden"}"#.utf8))
            }
            return Data(self.history.utf8)
        }
        app.openLinkedAgent(key, item: nil)
        await app.archivedLinkLookup?.value
        #expect(app.openChat == key)
        #expect(app.latest(key) == nil)
        #expect(app.allSessions.isEmpty)
        #expect(hub.sent("GET", list + "/archived").isEmpty)
    }

    @Test(arguments: ["unsubscribe", "push", "pushThenHide", "remove"])
    func lateHistoryCannotReplaceANewerDecision(event: String) async throws {
        let hub = FakeHub()
        let app = model(hub)
        let owner = UUID()
        let listed = try live()
        app.chat(key).apply([], span: ItemSpan(history: "old", from: nil, to: 0), backlog: true, hasMore: false)
        app.openChat = key
        // The fake transport runs this transition inside the request, before returning its obsolete row.
        hub.on("GET", info) { _ in
            if event == "unsubscribe" {
                app.subscribe(self.key, by: owner)
                app.unsubscribe(self.key, by: owner)
            } else if event == "remove" {
                app.handle(.sessionsDelta(machineID: "box", upsert: [], remove: [self.key.sessionID]), group: "")
            } else {
                app.handle(.sessions(machineID: "box", [listed]), group: "")
                app.landPendingSessions()
                if event == "pushThenHide" { app.applySessions([self.key.machineRef: []]) }
            }
            return Data(self.history.utf8)
        }
        await app.refreshSessionDetail(key)
        #expect(!hub.sent("GET", info).isEmpty)
        #expect(app.latest(key) == (event == "push" ? listed : nil))
    }
}
