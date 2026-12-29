import Foundation
import Observation
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct ChatStoreDerivedPipelineTests {
    private let t0 = Date(timeIntervalSince1970: 1_793_883_600)

    private func item(
        _ seq: Int,
        _ kind: ItemKind,
        role: String = "assistant",
        text: String? = nil,
        ts: Date? = nil,
        toolName: String? = nil,
        toolUseID: String? = nil,
        toolInput: JSONValue? = nil,
        fold: Fold? = nil
    ) -> Item {
        Item(
            id: "i\(seq)",
            seq: seq,
            ts: ts ?? t0.addingTimeInterval(Double(seq)),
            role: role,
            kind: kind,
            text: text,
            toolUseID: toolUseID,
            toolName: toolName,
            toolInput: toolInput,
            isError: nil,
            image: nil,
            fold: fold
        )
    }

    private func todoWriteItem(_ seq: Int, id: String, todos: [(String, String)]) -> Item {
        let array: [JSONValue] = todos.map { content, status in
            .object(["content": .string(content), "status": .string(status)])
        }
        return item(
            seq,
            .toolUse,
            role: "assistant",
            toolName: "TodoWrite",
            toolUseID: id,
            toolInput: .object(["todos": .array(array)])
        )
    }

    @Test func incrementalRebuildDerivesComputerWorkflowAndPlanMatchingFullRebuild() throws {
        let turn1Prompt = item(1, .text, role: "user", text: "First turn")
        let fold = item(
            2,
            .fold,
            ts: t0.addingTimeInterval(10),
            fold: Fold(
                items: 4,
                tools: 2,
                thoughts: 0,
                until: t0.addingTimeInterval(50),
                throughSeq: 5,
                throughID: "i5"
            )
        )
        let plan1 = todoWriteItem(6, id: "tw-1", todos: [("Step A", "completed"), ("Step B", "in_progress")])
        let computerUse = item(
            7,
            .toolUse,
            role: "assistant",
            ts: t0.addingTimeInterval(60),
            toolName: "mcp__persona__computer_run",
            toolUseID: "cu-1",
            toolInput: .object(["machine": .string("MacBook")])
        )
        let turn1Reply = item(8, .text, role: "assistant", text: "Done turn 1")

        let turn2Prompt = item(9, .text, role: "user", text: "Second turn")
        let turn2Reply = item(10, .text, role: "assistant", text: "Streaming turn 2")

        let initial = [turn1Prompt, fold, plan1, computerUse, turn1Reply, turn2Prompt]
        let first = ChatStore.rebuildWithDerived(initial, settled: nil)
        #expect(first.settled != nil)

        // Append turn 2 reply incrementally using settled prefix.
        let appended = initial + [turn2Reply]
        let incremental = ChatStore.rebuildWithDerived(appended, settled: first.settled)
        let full = ChatStore.rebuildWithDerived(appended, settled: nil)

        #expect(incremental.derived == full.derived)
        #expect(incremental.derived.latestComputerCall?.toolUseID == "cu-1")
        #expect(incremental.derived.latestComputerCall?.running == true)

        let run = WorkflowRun(taskID: "w1", toolUseID: "wf-1", startedAt: t0.addingTimeInterval(25))
        #expect(incremental.derived.workflowFoldIndex.foldsHoldingCalls(runs: [run]).map(\.id) == ["i2"])

        guard case .transcript(let plan) = incremental.derived.latestPlanSource else {
            Issue.record("Expected transcript plan from settled turn 1")
            return
        }
        #expect(plan?.callID == "i6")
        #expect(plan?.done == 1 && plan?.total == 2)

        // Appending a newer plan and workflow tool call in turn 2 updates both incrementally.
        let plan2 = todoWriteItem(11, id: "tw-2", todos: [("Step A", "completed"), ("Step B", "completed")])
        let wfCall = item(12, .toolUse, role: "assistant", toolName: "Workflow", toolUseID: "wf-1")
        let step3 = appended + [plan2, wfCall]
        let inc3 = ChatStore.rebuildWithDerived(step3, settled: incremental.settled)
        let full3 = ChatStore.rebuildWithDerived(step3, settled: nil)

        #expect(inc3.derived == full3.derived)
        #expect(inc3.derived.workflowFoldIndex.foldsHoldingCalls(runs: [run]).isEmpty)
        guard case .transcript(let updatedPlan) = inc3.derived.latestPlanSource else {
            Issue.record("Expected updated transcript plan from turn 2")
            return
        }
        #expect(updatedPlan?.callID == "i11")
        #expect(updatedPlan?.allDone == true)
    }

    @Test func chatStoreAsyncPipelineDoesNotInvalidateDerivedPropertiesOnUnrelatedText() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chatstore-derived-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(group: "", machineID: "mac", sessionID: "s-derived")
        let store = ChatStore(key: key, cacheFolder: dir)

        let p1 = item(1, .text, role: "user", text: "Start")
        let plan1 = todoWriteItem(2, id: "tw-1", todos: [("One", "in_progress"), ("Two", "pending")])
        store.merge([p1, plan1], backlog: true, hasMore: false)

        // Wait for async blocks rebuild to publish.
        for _ in 0..<50 where store.latestPlanSource == .transcript(nil) {
            try await Task.sleep(for: .milliseconds(10))
        }
        guard case .transcript(let initialPlan) = store.latestPlanSource else {
            Issue.record("Expected latestPlanSource published asynchronously")
            return
        }
        #expect(initialPlan?.callID == "i2")
        #expect(store.latestComputerCall == nil)
        #expect(store.workflowFoldIndex == .empty)

        // Track observation on all three derived properties while an unrelated assistant text lands.
        var invalidated = 0
        withObservationTracking {
            _ = store.latestComputerCall
            _ = store.workflowFoldIndex
            _ = store.latestPlanSource
        } onChange: {
            MainActor.assumeIsolated { invalidated += 1 }
        }

        let targetVersion = store.version + 1
        store.merge([item(3, .text, role: "assistant", text: "Working on it")], backlog: false)
        for _ in 0..<50 where store.version < targetVersion {
            try await Task.sleep(for: .milliseconds(10))
        }
        #expect(store.version >= targetVersion)
        #expect(invalidated == 0, "Unrelated assistant text must not invalidate unchanged derived properties")
    }

    @Test func codexThreadCellIsolatesUnrelatedSessionsAndResolvesReplacementThread() throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("codex-thread-cell-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let model = AppModel(stateFolder: dir)
        model.forgetRestoredForTests()

        func decodeSession(
            machineID: String,
            sessionID: String,
            paneID: String?,
            kind: String = "codex",
            awaitingFirstMessage: Bool = false,
            state: String = "working"
        ) throws -> Session {
            var json: [String: Any] = [
                "machine_id": machineID,
                "session_id": sessionID,
                "title": sessionID,
                "cwd": "/tmp",
                "status": state == "working" ? "working" : "idle",
                "state": state,
                "agent": kind,
                "awaiting_first_message": awaitingFirstMessage,
                "updated_at": "2027-01-15T08:00:00Z"
            ]
            if let paneID { json["pane_id"] = paneID }
            return try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: json))
        }

        let refA = MachineRef(group: "", id: "mac-a")
        let refB = MachineRef(group: "", id: "mac-b")
        let waiting = try decodeSession(machineID: "mac-a", sessionID: "wait-1", paneID: "pane-7", awaitingFirstMessage: true, state: "idle")
        model.applySessions([refA: [waiting]])

        var invalidations = 0
        withObservationTracking {
            let found = model.codexThread(replacing: waiting.key, paneID: "pane-7")
            #expect(found == nil)
        } onChange: {
            MainActor.assumeIsolated { invalidations += 1 }
        }

        // Unrelated session on another machine or different pane must not invalidate the waiting cell.
        let otherMachine = try decodeSession(machineID: "mac-b", sessionID: "other-b", paneID: "pane-7", awaitingFirstMessage: false, state: "working")
        let otherPane = try decodeSession(machineID: "mac-a", sessionID: "other-a", paneID: "pane-9", awaitingFirstMessage: false, state: "working")
        model.applySessions([refA: [waiting, otherPane], refB: [otherMachine]])
        #expect(invalidations == 0)
        #expect(model.codexThread(replacing: waiting.key, paneID: "pane-7") == nil)

        // When the live Codex replacement thread arrives in pane-7 on mac-a, the cell invalidates and resolves to it.
        let replacement = try decodeSession(machineID: "mac-a", sessionID: "codex-live-1", paneID: "pane-7", awaitingFirstMessage: false, state: "working")
        model.applySessions([refA: [waiting, otherPane, replacement], refB: [otherMachine]])
        #expect(invalidations == 1)
        #expect(model.codexThread(replacing: waiting.key, paneID: "pane-7") == replacement.key)
    }

    @Test func chatStoreMemoizesSessionChecklistPlanAndUpdatesOnlyOnChanges() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chatstore-session-plan-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(group: "", machineID: "mac", sessionID: "s-session-plan")
        let store = ChatStore(key: key, cacheFolder: dir)

        let taskCall = item(1, .toolUse, role: "assistant", toolName: "TaskCreate", toolUseID: "tc-1")
        let taskResult = item(2, .toolResult, role: "user", text: "Created task #1", toolUseID: "tc-1")
        store.merge([taskCall, taskResult], backlog: true, hasMore: false)
        for _ in 0..<50 where store.latestPlanSource != .session("i1") {
            try await Task.sleep(for: .milliseconds(10))
        }
        #expect(store.latestPlanSource == .session("i1"))
        #expect(store.latestPlan == nil)

        let checklist1 = try JSON.decoder.decode(SessionChecklist.self, from: Data("""
        {"done":1,"total":2,"current":"Write tests","items":[{"text":"Fix bug","status":"done"},{"text":"Write tests","status":"in_progress"}]}
        """.utf8))
        store.syncSessionChecklist(checklist1)
        #expect(store.latestPlan?.callID == "i1")
        #expect(store.latestPlan?.done == 1)
        #expect(store.latestPlan?.total == 2)
        #expect(store.latestPlan?.todos.map(\.status) == ["completed", "in_progress"])

        var invalidations = 0
        withObservationTracking {
            _ = store.latestPlan
        } onChange: {
            MainActor.assumeIsolated { invalidations += 1 }
        }
        // Re-syncing an identical checklist must not invalidate `latestPlan`.
        store.syncSessionChecklist(checklist1)
        #expect(invalidations == 0)

        // Updating the checklist updates `latestPlan` once.
        let checklist2 = try JSON.decoder.decode(SessionChecklist.self, from: Data("""
        {"done":2,"total":2,"items":[{"text":"Fix bug","status":"done"},{"text":"Write tests","status":"done"}]}
        """.utf8))
        store.syncSessionChecklist(checklist2)
        #expect(invalidations == 1)
        #expect(store.latestPlan?.allDone == true)
        #expect(store.latestPlan?.callID == "i1")

        // Switching to a transcript TodoWrite plan supersedes the session checklist immediately.
        let transcriptPlan = todoWriteItem(3, id: "tw-2", todos: [("Step 1", "completed"), ("Step 2", "pending")])
        store.merge([transcriptPlan], backlog: false)
        for _ in 0..<50 where store.latestPlan?.callID != "i3" {
            try await Task.sleep(for: .milliseconds(10))
        }
        #expect(store.latestPlan?.callID == "i3")
        #expect(store.latestPlan?.done == 1)
    }
}
