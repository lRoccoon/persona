import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Close Space… (#19202): what the app asks the hub to close, how it shows the hub's preview and answer, and the
/// Archived Agents page it restores from (the rules are the hub's, `server/internal/assistant/space_close.go`).
@MainActor struct CloseSpaceTests {
    private func session(_ id: String, machine: String = "m", space: String? = "w1", workspace: String? = "w1", cwd: String = "/code/course",
                         state: String = "idle", updated: String = "2026-11-30T10:00:00Z") -> Session {
        var fields: [String: Any] = ["machine_id": machine, "session_id": id, "title": id, "cwd": cwd, "status": state == "offline" ? "offline" : "idle",
                                     "state": state, "updated_at": updated]
        if let space { fields["space_id"] = space; fields["space_name"] = "course"; fields["space_kind"] = "herdr" }
        if let workspace { fields["workspace_id"] = workspace }
        do { return try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: fields)) }
        catch { fatalError("bad fixture: \(error)") }
    }

    @Test func aSpaceNamesItsAgentsAndItsWorkspace() throws {
        let herdr = session("herdr"), outside = session("outside", space: nil, workspace: nil)
        // Pinned elsewhere in the list, but an Agent of the same workspace: the hub refuses a close that leaves it out.
        let pinned = session("pinned"), otherComputer = session("elsewhere", machine: "pc")
        let space = try #require(SpaceGroup.build([herdr, outside], byProject: true).first)
        let target = CloseSpaceTarget.of(space, all: [herdr, outside, pinned, otherComputer])
        #expect(Set(target.sessions) == ["herdr", "outside", "pinned"])
        #expect(target.workspaceID == "w1" && target.kind == "herdr")
        #expect(target.preview == SpaceCloseRequest(preview: true, sessions: target.sessions, workspaceID: "w1", kind: "herdr"))

        // A folder's own group has no workspace to close: only its Agents.
        let notes = session("notes", space: nil, workspace: nil, cwd: "/code/notes")
        let folder = try #require(SpaceGroup.build([notes], byProject: true).first)
        let folderTarget = CloseSpaceTarget.of(folder, all: [notes, herdr])
        #expect(folderTarget.sessions == ["notes"] && folderTarget.workspaceID == nil && folderTarget.kind == nil)
    }

    /// A herdr workspace also lists the folder's agy conversations on the Antigravity companion (#24961). When the row
    /// Close Space… opens from holds only those, its herdr Agent pinned and listed apart, the workspace's kind is still
    /// herdr, which the hub closes: "agy" made the hub keep the workspace.
    @Test func aWorkspacesKindComesFromAllItsAgents() throws {
        let herdr = session("herdr")
        let fields: [String: Any] = ["machine_id": "m", "session_id": "agy-1", "title": "agy-1", "cwd": "/code/course",
                                     "status": "idle", "state": "idle", "updated_at": "2026-11-30T10:00:00Z",
                                     "space_id": "w1", "space_name": "course", "space_kind": "agy",
                                     "source_kind": "runtime", "source_instance_id": "agy"]
        let companion = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: fields))
        let space = SpaceGroup(id: "m/w1", machineID: "m", spaceID: "w1", name: "course", index: 0, sessions: [companion])
        let target = CloseSpaceTarget.of(space, all: [companion, herdr])
        #expect(Set(target.sessions) == ["agy-1", "herdr"])
        #expect(target.workspaceID == "w1" && target.kind == "herdr")
    }

    @Test func theRequestEncodesOnlyWhatItSays() throws {
        let preview = try JSONSerialization.jsonObject(with: JSONEncoder().encode(SpaceCloseRequest(preview: true, sessions: ["a"], workspaceID: "w1", kind: "herdr"))) as? [String: Any]
        #expect(preview?["workspace_id"] as? String == "w1" && preview?["preview"] as? Bool == true && preview?["token"] == nil)
        let undo = try JSONSerialization.jsonObject(with: JSONEncoder().encode(SpaceCloseRequest(undoToken: "u"))) as? [String: Any]
        #expect(undo?.keys.sorted() == ["undo_token"])
    }

    @Test func theSheetSaysWhatHappens() {
        #expect(CloseSpaceWording.outcome(SpaceCloseAgent(sessionID: "a", outcome: "blocked", reason: "Working")) == "Working")
        #expect(CloseSpaceWording.outcome(SpaceCloseAgent(sessionID: "a", outcome: "close")) != CloseSpaceWording.outcome(SpaceCloseAgent(sessionID: "a", outcome: "archive")))
        let clean = SpaceCloseWorkspace(workspaceID: "w1", kind: "herdr", action: "close")
        #expect(CloseSpaceWording.dirty(clean) == nil)
        var dirty = clean
        dirty.dirty = 2
        #expect(CloseSpaceWording.dirty(dirty)?.contains("2") == true)
        #expect(CloseSpaceWording.workspace(SpaceCloseWorkspace(workspaceID: "w1", kind: "orca", action: "keep", reason: "Stays")) == "Stays")
        // Still open somewhere: the toast says why.
        let partly = SpaceCloseDone(agents: [SpaceCloseAgent(sessionID: "a", outcome: "refused", archived: true, reason: "Kept by its engine")])
        #expect(CloseSpaceWording.done(partly).contains("Kept by its engine"))
        #expect(!CloseSpaceWording.done(SpaceCloseDone(agents: [SpaceCloseAgent(sessionID: "a", outcome: "closed")])).isEmpty)
    }

    @Test func previewConfirmAndUndoGoToTheHub() async throws {
        let hub = FakeHub()
        let path = "/api/v1/machines/m/spaces/close"
        hub.on("POST", path) { req in
            let body = (try? JSONSerialization.jsonObject(with: req.body ?? Data())) as? [String: Any] ?? [:]
            if body["preview"] as? Bool == true {
                return Data(#"{"ready":true,"token":"t1","agents":[{"session_id":"herdr","title":"Setup","outcome":"close"}],"workspace":{"workspace_id":"w1","kind":"herdr","action":"close","dirty":1}}"#.utf8)
            }
            if body["token"] as? String == "t1" {
                return Data(#"{"agents":[{"session_id":"herdr","outcome":"closed","archived":true}],"workspace":{"workspace_id":"w1","action":"closed"},"undo_token":"u1"}"#.utf8)
            }
            return Data(#"{"restored":["herdr"]}"#.utf8)
        }
        var toasts: [Toast] = []
        var refreshed = 0
        let target = CloseSpaceTarget(machine: MachineRef(group: "", id: "m"), name: "course", sessions: ["herdr"], workspaceID: "w1", kind: "herdr")
        let model = CloseSpaceModel(target: target, deps: .init(api: { _ in hub.client }, refresh: { refreshed += 1 }, toast: { toasts.append($0) }))
        await model.load()
        guard case .loaded(let preview) = model.phase else { Issue.record("no preview: \(model.phase)"); return }
        #expect(preview.ready && preview.workspace?.dirty == 1 && preview.agents.first?.title == "Setup")
        #expect(await model.confirm())
        #expect(refreshed == 1)
        let undo = try #require(toasts.last?.action)
        undo.run()
        for _ in 0..<50 where hub.sent("POST", path).count < 3 { try await Task.sleep(for: .milliseconds(20)) }
        let bodies = hub.sent("POST", path).compactMap { ($0.body).flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] } }
        #expect(bodies.count == 3)
        #expect(bodies[1]["token"] as? String == "t1" && bodies.last?["undo_token"] as? String == "u1")
    }

    @Test func aHubWithoutTheRouteIsToldToUpdate() async {
        let hub = FakeHub() // no route: 404
        let target = CloseSpaceTarget(machine: MachineRef(group: "", id: "m"), name: "course", sessions: ["a"])
        let model = CloseSpaceModel(target: target, deps: .init(api: { _ in hub.client }, refresh: {}, toast: { _ in }))
        await model.load()
        #expect(model.phase == .failed(CloseSpaceModel.describe(APIError(status: 404, message: ""))))
    }

    @Test func archivedAgentsAreListedNewestFirstAndRestoredOneByOne() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/sessions/archived", json: #"{"sessions":[{"machine_id":"m","session_id":"old","title":"Old","cwd":"/a","status":"offline","state":"offline","updated_at":"2026-11-01T00:00:00Z","archived":true},{"machine_id":"m","session_id":"new","title":"New","cwd":"/b","status":"offline","state":"offline","updated_at":"2026-11-30T00:00:00Z","archived":true}]}"#)
        hub.on("POST", "/api/v1/sessions/m/new/unarchive", json: #"{"ok":true}"#)
        var refreshed = 0
        let model = ArchivedAgentsModel(deps: .init(hubs: { [(group: "", api: hub.client)] }, refresh: { refreshed += 1 }, toast: { _ in }))
        await model.load()
        guard case .loaded(let list) = model.state else { Issue.record("not loaded"); return }
        #expect(list.map(\.sessionID) == ["new", "old"])
        await model.restore(list[0])
        guard case .loaded(let left) = model.state else { Issue.record("not loaded"); return }
        #expect(left.map(\.sessionID) == ["old"] && refreshed == 1)
        #expect(hub.sent("POST", "/api/v1/sessions/m/new/unarchive").count == 1)
    }
}
