import Foundation
import Observation
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct AppModelSessionInteractionDomainTests {
    private func decodeSession(
        group: String = "",
        machineID: String = "mac",
        sessionID: String,
        title: String? = nil,
        status: String = "idle",
        state: String = "idle",
        rev: Int = 1,
        lastText: String? = nil,
        spaceID: String? = nil,
        workflowCall: String? = nil,
        workflowStatus: String = "running"
    ) throws -> Session {
        var json: [String: Any] = [
            "machine_id": machineID,
            "session_id": sessionID,
            "title": title ?? "Session \(sessionID)",
            "cwd": "/tmp",
            "status": status,
            "state": state,
            "rev": rev,
            "updated_at": "2027-01-15T08:00:0\(min(rev, 9))Z"
        ]
        if let lastText { json["last_text"] = lastText }
        if let spaceID { json["space_id"] = spaceID }
        if let workflowCall {
            json["workflows"] = [[
                "task_id": "wf-\(workflowCall)",
                "name": "Build",
                "status": workflowStatus,
                "tool_use_id": workflowCall
            ]]
        }
        var session = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: json))
        session.group = group
        return session
    }

    private func decodeInteraction(
        id: String,
        group: String = "",
        machineID: String = "mac",
        sessionID: String,
        kind: String = "permission",
        createdAt: String = "2027-01-15T08:00:05Z",
        requestHomeSessionID: String? = nil,
        foldedSide: String? = nil
    ) throws -> Interaction {
        var json: [String: Any] = [
            "id": id,
            "machine_id": machineID,
            "session_id": sessionID,
            "kind": kind,
            "tool_name": "Bash",
            "created_at": createdAt
        ]
        if let requestHomeSessionID { json["folded_under"] = requestHomeSessionID }
        if let foldedSide { json["folded_side"] = foldedSide }
        var ix = try JSON.decoder.decode(Interaction.self, from: JSONSerialization.data(withJSONObject: json))
        ix.group = group
        return ix
    }

    @Test func sessionRegistryIsolatesPerKeyCellsAndTickUpdates() throws {
        let registry = SessionRegistry()
        let keyA = SessionKey(group: "", machineID: "mac", sessionID: "sA")
        let keyB = SessionKey(group: "", machineID: "mac", sessionID: "sB")

        let a1 = try decodeSession(sessionID: "sA", rev: 1, lastText: "step 1", workflowCall: "call-1", workflowStatus: "running")
        let b1 = try decodeSession(sessionID: "sB", rev: 1, lastText: "other")
        registry.index = [keyA: a1, keyB: b1]

        // Read both cells + sessionLine + workflow cell.
        #expect(registry.session(keyA, protected: { [] })?.sessionID == "sA")
        #expect(registry.session(keyB, protected: { [] })?.sessionID == "sB")
        #expect(registry.sessionWithLine(keyA, protected: { [] })?.lastText == "step 1")
        #expect(registry.workflow(keyA, call: "call-1", protected: { [] })?.status == "running")

        // Observe session B's cell and session A's page cell while updating A's lastText only.
        var invalidatedB = 0
        var invalidatedAPage = 0
        var invalidatedALine = 0
        withObservationTracking {
            _ = registry.session(keyB, protected: { [] })
        } onChange: {
            MainActor.assumeIsolated { invalidatedB += 1 }
        }
        withObservationTracking {
            _ = registry.session(keyA, protected: { [] })
        } onChange: {
            MainActor.assumeIsolated { invalidatedAPage += 1 }
        }
        withObservationTracking {
            _ = registry.sessionWithLine(keyA, protected: { [] })
        } onChange: {
            MainActor.assumeIsolated { invalidatedALine += 1 }
        }

        let a2 = try decodeSession(sessionID: "sA", rev: 2, lastText: "step 2", workflowCall: "call-1", workflowStatus: "running")
        registry.index[keyA] = a2
        registry.syncAllCells(
            allSessions: [a2, b1],
            resolveCodexThread: { _, _ in nil },
            liveBySpace: AppModel.liveBySpace,
            sameForTheirPages: AppModel.sameForTheirPages
        )

        #expect(invalidatedB == 0, "updating session A must not invalidate session B's cell")
        #expect(invalidatedAPage == 0, "lastText/rev-only change must not invalidate page SessionCell")
        #expect(invalidatedALine == 1, "lastText change must invalidate sessionLineCell")
        #expect(registry.sessionWithLine(keyA, protected: { [] })?.lastText == "step 2")

        // Updating A's workflow status invalidates only the workflow cell, leaving B untouched.
        var invalidatedWorkflow = 0
        withObservationTracking {
            _ = registry.workflow(keyA, call: "call-1", protected: { [] })
        } onChange: {
            MainActor.assumeIsolated { invalidatedWorkflow += 1 }
        }
        let a3 = try decodeSession(sessionID: "sA", rev: 3, lastText: "step 2", workflowCall: "call-1", workflowStatus: "done")
        registry.index[keyA] = a3
        registry.syncAllCells(
            allSessions: [a3, b1],
            resolveCodexThread: { _, _ in nil },
            liveBySpace: AppModel.liveBySpace,
            sameForTheirPages: AppModel.sameForTheirPages
        )
        #expect(invalidatedWorkflow == 1)
        #expect(registry.workflow(keyA, call: "call-1", protected: { [] })?.status == "done")
        #expect(invalidatedB == 0)
    }

    @Test func sessionRegistryPrunesInactiveAndForgetsRemovedGroups() throws {
        let registry = SessionRegistry()
        registry.cellCacheLimit = 2

        let g1a = try decodeSession(group: "g1", sessionID: "a")
        let g1b = try decodeSession(group: "g1", sessionID: "b")
        let g1c = try decodeSession(group: "g1", sessionID: "c")
        let g2a = try decodeSession(group: "g2", sessionID: "keep")
        registry.index = [g1a.key: g1a, g1b.key: g1b, g1c.key: g1c, g2a.key: g2a]

        let protected: Set<SessionKey> = [g1a.key]
        _ = registry.session(g1a.key, protected: { protected })
        _ = registry.session(g1b.key, protected: { protected })
        _ = registry.session(g1c.key, protected: { protected })
        #expect(registry.cellCountsForTests.session == 2)

        _ = registry.session(g2a.key, protected: { protected })
        registry.forget(groups: ["g1"])
        #expect(registry.cellCountsForTests.session == 1)

        registry.pruneInactive(protected: [])
        #expect(registry.cellCountsForTests.session == 0)
    }

    @Test func interactionStoreIsolatesPerSessionCellsAndTracksOccurrences() throws {
        let store = InteractionStore()
        var indexedSessions: Set<SessionKey> = []
        store.sessionExists = { indexedSessions.contains($0) }

        let keyA = SessionKey(group: "", machineID: "mac", sessionID: "sA")
        let keyB = SessionKey(group: "", machineID: "mac", sessionID: "sB")

        var invalidatedA = 0
        withObservationTracking {
            _ = store.interactions(for: keyA, protected: { [] }, isLive: { indexedSessions.contains($0) })
        } onChange: {
            MainActor.assumeIsolated { invalidatedA += 1 }
        }

        // Card on session B must not invalidate session A's cell.
        let cardB = try decodeInteraction(id: "ix-b", sessionID: "sB", createdAt: "2027-01-15T08:00:02Z")
        store.interactions[cardB.uid] = cardB
        #expect(invalidatedA == 0)
        #expect(store.interactions(for: keyB, protected: { [] }, isLive: { _ in false }).map(\.id) == ["ix-b"])

        // Occurrence replay guard: an ended occurrence blocks same/earlier timestamps, allows strictly later.
        let oldOccurrence = try decodeInteraction(id: "ix-reuse", sessionID: "sA", createdAt: "2027-01-15T08:00:05.000Z")
        let newerOccurrence = try decodeInteraction(id: "ix-reuse", sessionID: "sA", createdAt: "2027-01-15T08:00:05.500Z")
        store.markEndedInteraction(oldOccurrence)
        #expect(store.endedInteraction(oldOccurrence))
        #expect(!store.endedInteraction(newerOccurrence))

        // Delegated question answers & reanswer merging.
        let question = try decodeInteraction(id: "ix-q", sessionID: "sA", kind: "question", createdAt: "2027-01-15T08:01:00Z")
        store.keepDelegated(question, AssistantAnswer(answers: ["q1": "yes"], reason: "clear"))
        #expect(store.delegated(for: keyA).map(\.id) == [question.uid])
        store.noteReanswer(question.uid, ["q1": "no"])
        store.noteReanswer(question.uid, ["q2": "maybe"])
        #expect(store.reanswered[question.uid] == ["q1": "no", "q2": "maybe"])
        store.dropDelegated(question.uid)
        #expect(store.delegated(for: keyA).isEmpty)

        // Folded home visibility updates once session index contains parent.
        let parent = SessionKey(group: "", machineID: "mac", sessionID: "parent")
        let folded = try decodeInteraction(id: "ix-f", sessionID: "child", requestHomeSessionID: "parent")
        store.interactions[folded.uid] = folded
        #expect(store.interactions(for: parent, protected: { [] }, isLive: { indexedSessions.contains($0) }).isEmpty)

        indexedSessions.insert(parent)
        store.refreshInteractionCells()
        #expect(store.interactions(for: parent, protected: { [] }, isLive: { indexedSessions.contains($0) }).map(\.id) == ["ix-f"])
    }

    @Test func appModelSyncsSessionRegistryAndInteractionStore() throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("appmodel-session-interaction-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let model = AppModel(stateFolder: dir)
        model.forgetRestoredForTests()

        let ref = MachineRef(group: "", id: "mac")
        let s1 = try decodeSession(sessionID: "s1", spaceID: "sp1")
        let s2 = try decodeSession(sessionID: "s2", spaceID: "sp2")
        model.applySessions([ref: [s1, s2]])

        #expect(model.session(s1.key)?.sessionID == "s1")
        #expect(model.latest(s1.key)?.sessionID == "s1")
        #expect(model.sessionRegistry.latest(s1.key)?.sessionID == "s1")

        let card = try decodeInteraction(id: "ix-1", sessionID: "s1")
        model.handle(.interaction(card), group: "")
        #expect(model.interactions[card.uid]?.id == "ix-1")
        #expect(model.interactionStore.interactions[card.uid]?.id == "ix-1")
        #expect(model.interactions(for: s1.key).map(\.id) == ["ix-1"])
        #expect(model.interactions(for: s2.key).isEmpty)

        model.handle(.interactionResolved(card.id, assistant: nil), group: "")
        #expect(model.interactions(for: s1.key).isEmpty)
        #expect(model.interactionStore.endedInteractionIDs.contains(card.uid))
    }
}
