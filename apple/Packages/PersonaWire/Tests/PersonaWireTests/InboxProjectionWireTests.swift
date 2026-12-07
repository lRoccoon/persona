import Foundation
import Testing

@testable import PersonaWire

@Suite struct InboxProjectionWireTests {
    // MARK: - Wire Constants

    @Test func wireConstantsMatchServerContract() {
        #expect(InboxProjectionWire.tasksInboxCapability == "tasks_inbox_v1")
        #expect(InboxProjectionWire.devicePrefsFeature == "device_prefs_v1")
        #expect(InboxProjectionWire.externalBindingsPath == "/api/v1/assistant/external-source-bindings")
    }

    // MARK: - InboxLinkedTask 18-Field Decode & N-1 Tolerance

    @Test func linkedTaskDecodesAll18FieldsAndRoundTrips() throws {
        let json = """
        {
          "id": "task-101",
          "title": "Fix checkout crash",
          "phase": "doing",
          "via": "link",
          "binding_id": "bind-7",
          "following": true,
          "link_id": "lnk-9",
          "link_state": "confirmed",
          "source_kind": "judge",
          "confidence": "high",
          "progress_state": "waiting_on_you",
          "progress_summary": "Awaiting prod approval",
          "progress_on": "checkout-worker",
          "progress_at": "2026-12-07T04:15:30.123456Z",
          "leader_name": "Release Captain",
          "leader_machine_id": "mac-prod-1",
          "leader_session_id": "sess-99",
          "status_line": "Waiting on you · Awaiting prod approval"
        }
        """
        let decoded = try JSON.decoder.decode(InboxLinkedTask.self, from: Data(json.utf8))
        #expect(decoded.id == "task-101")
        #expect(decoded.title == "Fix checkout crash")
        #expect(decoded.phase == "doing")
        #expect(decoded.via == .link)
        #expect(decoded.bindingID == "bind-7")
        #expect(decoded.following == true)
        #expect(decoded.linkID == "lnk-9")
        #expect(decoded.linkState == .confirmed)
        #expect(decoded.sourceKind == .judge)
        #expect(decoded.confidence == .high)
        #expect(decoded.progressState == .waitingOnYou)
        #expect(decoded.progressSummary == "Awaiting prod approval")
        #expect(decoded.progressOn == "checkout-worker")
        #expect(decoded.progressAt == "2026-12-07T04:15:30.123456Z")
        #expect(decoded.progressAtDate != nil)
        #expect(decoded.leaderName == "Release Captain")
        #expect(decoded.leaderMachineID == "mac-prod-1")
        #expect(decoded.leaderSessionID == "sess-99")
        #expect(decoded.statusLine == "Waiting on you · Awaiting prod approval")
        #expect(decoded.isConfirmed)
        #expect(!decoded.isSuggested)
        #expect(!decoded.isTerminalPhase)
        #expect(decoded.leaderSessionTarget == InboxLeaderSessionTarget(
            machineID: "mac-prod-1",
            sessionID: "sess-99",
            leaderName: "Release Captain"
        ))

        let encoded = try JSON.encoder.encode(decoded)
        let roundTripped = try JSON.decoder.decode(InboxLinkedTask.self, from: encoded)
        #expect(roundTripped == decoded)
    }

    @Test func linkedTaskNMinus1OmissionAndUnknownEnumsDegradeSafely() throws {
        // Older hub sends Stage 1 minimal fields without link_state or Stage 3 progress fields.
        let minimalJSON = """
        {
          "id": "task-old",
          "title": "Legacy linked task",
          "phase": "doing",
          "via": "forward"
        }
        """
        let minimal = try JSON.decoder.decode(InboxLinkedTask.self, from: Data(minimalJSON.utf8))
        #expect(minimal.id == "task-old")
        #expect(minimal.via == .forward)
        #expect(minimal.linkState == .confirmed)
        #expect(minimal.isConfirmed)
        #expect(!minimal.isSuggested)
        #expect(minimal.following == false)
        #expect(minimal.progressState == nil)
        #expect(minimal.statusLine == nil)
        #expect(minimal.leaderSessionTarget == nil)

        // Newer hub sends unknown future enum values + Go zero-time progress_at.
        let futureJSON = """
        {
          "id": "task-future",
          "title": "Future enum task",
          "phase": "queued",
          "via": "automation_v2",
          "link_state": "archived_v2",
          "source_kind": "calendar_sync",
          "confidence": "very_high",
          "progress_state": "paused_by_budget",
          "progress_at": "0001-01-01T00:00:00Z"
        }
        """
        let future = try JSON.decoder.decode(InboxLinkedTask.self, from: Data(futureJSON.utf8))
        #expect(future.via == .unknown("automation_v2"))
        #expect(future.linkState == .unknown("archived_v2"))
        #expect(!future.isConfirmed)
        #expect(!future.isSuggested)
        #expect(future.sourceKind == .unknown("calendar_sync"))
        #expect(future.confidence == .unknown("very_high"))
        #expect(future.progressState == .unknown("paused_by_budget"))
        #expect(future.progressState?.urgencyRank == 0)
        #expect(future.progressAt == nil)
        #expect(future.progressAtDate == nil)

        // Entity link with suggested link_state is never treated as suggested.
        let entitySuggested = InboxLinkedTask(id: "t-ent", title: "Bound", via: .entity, linkState: .suggested)
        #expect(!entitySuggested.isSuggested)
        #expect(!entitySuggested.isConfirmed)
    }

    @Test func personalTodoExternalEntityFollowAndThreadStateDecodeTolerantly() throws {
        let todoJSON = #"{"id":"pt-1","title":"Renew passport","done":true}"#
        let todo = try JSON.decoder.decode(InboxLinkedPersonalTodo.self, from: Data(todoJSON.utf8))
        #expect(todo == InboxLinkedPersonalTodo(id: "pt-1", title: "Renew passport", done: true))

        let entityJSON = """
        {
          "ref": {
            "provider": "github",
            "channel": "gh-main",
            "container": {"kind": "repo", "id": "nwverse/persona"},
            "item": {"kind": "pr", "id": "24986"}
          },
          "kind": "pull_request",
          "label": "PR #24986",
          "name": "Harmony Stage 3-D3",
          "detail": "open",
          "default_bind": true,
          "delivery_route": "agent_if_live"
        }
        """
        let entity = try JSON.decoder.decode(InboxExternalEntity.self, from: Data(entityJSON.utf8))
        #expect(entity.ref?.provider == "github")
        #expect(entity.ref?.item?.id == "24986")
        #expect(entity.defaultBind == true)
        #expect(entity.deliveryRoute == .agentIfLive)

        let unknownRouteJSON = ##"{"kind":"issue","label":"#1","delivery_route":"future_route"}"##
        let unknownEntity = try JSON.decoder.decode(InboxExternalEntity.self, from: Data(unknownRouteJSON.utf8))
        #expect(unknownEntity.deliveryRoute == .unknown("future_route"))

        // Follow with Stage 2 fields + RFC3339 check_at.
        let followJSON = """
        {
          "who": "Build task",
          "next": "Report release status",
          "check_at": "2026-12-08T10:30:00Z",
          "target_kind": "task",
          "task_id": "task-42",
          "note": "Triggered automatically",
          "checks": 1,
          "due": false
        }
        """
        let follow = try JSON.decoder.decode(InboxFollow.self, from: Data(followJSON.utf8))
        #expect(follow.targetKind == .task)
        #expect(follow.taskID == "task-42")
        #expect(follow.note == "Triggered automatically")
        #expect(follow.checks == 1)
        #expect(follow.due == false)
        #expect(follow.checkAt != nil)

        // Legacy N-1 follow with empty target_kind and Go zero-time check_at.
        let legacyFollowJSON = #"{"who":"Alex","target_kind":"","check_at":"0001-01-01T00:00:00Z"}"#
        let legacyFollow = try JSON.decoder.decode(InboxFollow.self, from: Data(legacyFollowJSON.utf8))
        #expect(legacyFollow.who == "Alex")
        #expect(legacyFollow.targetKind == .unspecified)
        #expect(legacyFollow.checkAt == nil)

        // Thread state parsing & terminal classification (aligned with server ExternalEntityState + draft).
        #expect(InboxConnectorThreadState.parse("open") == .open)
        #expect(InboxConnectorThreadState.parse("MERGED") == .merged)
        #expect(InboxConnectorThreadState.parse("closed") == .closed)
        #expect(InboxConnectorThreadState.parse("resolved") == .resolved)
        #expect(InboxConnectorThreadState.parse("approved") == .approved)
        #expect(InboxConnectorThreadState.parse("completed") == .completed)
        #expect(InboxConnectorThreadState.parse("draft") == .draft)
        #expect(InboxConnectorThreadState.parse("locked") == .unknown("locked"))
        #expect(InboxConnectorThreadState.parse("   ") == nil)
        #expect(InboxConnectorThreadState.merged.isTerminal)
        #expect(InboxConnectorThreadState.closed.isTerminal)
        #expect(InboxConnectorThreadState.resolved.isTerminal)
        #expect(InboxConnectorThreadState.approved.isTerminal)
        #expect(InboxConnectorThreadState.completed.isTerminal)
        #expect(!InboxConnectorThreadState.open.isTerminal)
        #expect(!InboxConnectorThreadState.draft.isTerminal)
        #expect(!InboxConnectorThreadState.unknown("locked").isTerminal)
    }

    // MARK: - 5-Level Deterministic Primary Confirmed Task Selection

    @Test func primaryConfirmedExcludesSuggestedUnknownAndRanksStatusLineFirst() {
        let excludedOnly = [
            InboxLinkedTask(id: "t-sugg", title: "Suggested", phase: "doing", following: true, linkState: .suggested, progressState: .waitingOnYou, statusLine: "Waiting on you"),
            InboxLinkedTask(id: "t-unk", title: "Unknown", phase: "doing", linkState: .unknown("future"), progressState: .waitingOnYou, statusLine: "Waiting on you"),
            InboxLinkedTask(id: "   ", title: "Blank ID", phase: "doing", linkState: .confirmed, progressState: .waitingOnYou, statusLine: "Should be skipped"),
        ]
        #expect(InboxProjectionLogic.primaryConfirmedLinkedTask(excludedOnly) == nil)

        // Confirmed task with non-empty status_line outranks confirmed task with blank status_line.
        let blankUrgent = InboxLinkedTask(id: "t-blank", title: "Blank line", phase: "doing", following: true, linkState: .confirmed, progressState: .waitingOnYou, statusLine: "   ")
        let nonBlankWorking = InboxLinkedTask(id: "t-line", title: "Has line", phase: "doing", following: false, linkState: .confirmed, progressState: .working, statusLine: "Running tests")
        #expect(InboxProjectionLogic.primaryConfirmedLinkedTask([blankUrgent, nonBlankWorking])?.id == "t-line")

        // When ALL confirmed tasks have blank status_line, primaryConfirmedLinkedTask still returns the highest-priority
        // confirmed task (HarmonyOS #24986 parity), while rowLinkedTaskStatusLine suppresses blank lines.
        let blankLower = InboxLinkedTask(id: "t-blank-low", title: "Lower", phase: "doing", linkState: .confirmed, progressState: .working, statusLine: nil)
        #expect(InboxProjectionLogic.primaryConfirmedLinkedTask([blankLower, blankUrgent])?.id == "t-blank")
        #expect(InboxProjectionLogic.rowLinkedTaskStatusLine(linkedTasks: [blankLower, blankUrgent], isDone: false) == nil)
    }

    @Test func primaryConfirmedPrefersNonTerminalOverTerminalPhase() {
        let terminalUrgent = InboxLinkedTask(
            id: "t-done", title: "Done task", phase: "done", following: true, linkState: .confirmed,
            progressState: .waitingOnYou, progressAt: "2026-12-07T12:00:00Z", statusLine: "Done status"
        )
        let cancelledUrgent = InboxLinkedTask(
            id: "t-cancel", title: "Cancelled task", phase: "cancelled", following: true, linkState: .confirmed,
            progressState: .stuck, progressAt: "2026-12-07T12:00:00Z", statusLine: "Cancelled status"
        )
        let activeWorking = InboxLinkedTask(
            id: "t-active", title: "Active task", phase: "doing", following: false, linkState: .confirmed,
            progressState: .working, progressAt: "2026-12-06T08:00:00Z", statusLine: "Working on build"
        )
        #expect(InboxProjectionLogic.primaryConfirmedLinkedTask([terminalUrgent, cancelledUrgent, activeWorking])?.id == "t-active")
        // If all tasks are terminal, fallback still selects deterministically by urgency.
        #expect(InboxProjectionLogic.primaryConfirmedLinkedTask([cancelledUrgent, terminalUrgent])?.id == "t-done")
    }

    @Test func primaryConfirmedRanksProgressUrgencyDeterministically() {
        let unknown = InboxLinkedTask(id: "t-unk", phase: "doing", progressState: .unknown("custom"), statusLine: "Custom")
        let noState = InboxLinkedTask(id: "t-nil", phase: "doing", progressState: nil, statusLine: "Plain")
        let working = InboxLinkedTask(id: "t-work", phase: "doing", progressState: .working, statusLine: "Working")
        let review = InboxLinkedTask(id: "t-rev", phase: "doing", progressState: .doneForReview, statusLine: "Ready for review")
        let stuck = InboxLinkedTask(id: "t-stuck", phase: "doing", progressState: .stuck, statusLine: "Stuck")
        let waiting = InboxLinkedTask(id: "t-wait", phase: "doing", progressState: .waitingOnYou, statusLine: "Waiting on you")

        #expect(InboxProjectionLogic.primaryConfirmedLinkedTask([unknown, noState, working, review, stuck, waiting])?.id == "t-wait")
        #expect(InboxProjectionLogic.primaryConfirmedLinkedTask([unknown, working, review, stuck])?.id == "t-stuck")
        #expect(InboxProjectionLogic.primaryConfirmedLinkedTask([unknown, working, review])?.id == "t-rev")
        #expect(InboxProjectionLogic.primaryConfirmedLinkedTask([unknown, noState, working])?.id == "t-work")
        #expect(InboxProjectionLogic.primaryConfirmedLinkedTask([unknown, noState])?.id == "t-unk")
    }

    @Test func primaryConfirmedTieBreaksByFollowingProgressAtAndInputOrder() {
        // Level 3: following == true beats following == false even with older progress_at.
        let nonFollowingNewer = InboxLinkedTask(
            id: "t-1", phase: "doing", following: false, progressState: .working,
            progressAt: "2026-12-07T12:00:00Z", statusLine: "Working A"
        )
        let followingOlder = InboxLinkedTask(
            id: "t-2", phase: "doing", following: true, progressState: .working,
            progressAt: "2026-12-06T08:00:00Z", statusLine: "Working B"
        )
        #expect(InboxProjectionLogic.primaryConfirmedLinkedTask([nonFollowingNewer, followingOlder])?.id == "t-2")

        // Level 4: newer progress_at wins when following is equal (including fractional seconds).
        let earlier = InboxLinkedTask(
            id: "t-early", phase: "doing", following: true, progressState: .working,
            progressAt: "2026-12-07T10:00:00.100Z", statusLine: "Early"
        )
        let later = InboxLinkedTask(
            id: "t-late", phase: "doing", following: true, progressState: .working,
            progressAt: "2026-12-07T10:00:00.900Z", statusLine: "Late"
        )
        let absent = InboxLinkedTask(
            id: "t-none", phase: "doing", following: true, progressState: .working,
            progressAt: nil, statusLine: "No time"
        )
        #expect(InboxProjectionLogic.primaryConfirmedLinkedTask([absent, earlier, later])?.id == "t-late")
        #expect(InboxProjectionLogic.primaryConfirmedLinkedTask([absent, earlier])?.id == "t-early")

        // Level 5: stable original input order on exact tie.
        let first = InboxLinkedTask(
            id: "t-first", phase: "doing", following: true, progressState: .working,
            progressAt: "2026-12-07T10:00:00Z", statusLine: "First"
        )
        let second = InboxLinkedTask(
            id: "t-second", phase: "doing", following: true, progressState: .working,
            progressAt: "2026-12-07T10:00:00Z", statusLine: "Second"
        )
        #expect(InboxProjectionLogic.primaryConfirmedLinkedTask([first, second])?.id == "t-first")
        #expect(InboxProjectionLogic.primaryConfirmedLinkedTask([second, first])?.id == "t-second")
    }

    @Test func rowLinkedTaskStatusLineDeduplicatesAndHidesWhenDone() {
        let confirmed = InboxLinkedTask(
            id: "t-1", phase: "doing", linkState: .confirmed,
            progressState: .working, statusLine: "Running unit tests"
        )
        #expect(InboxProjectionLogic.rowLinkedTaskStatusLine(linkedTasks: [confirmed], isDone: false)?.statusLine == "Running unit tests")
        #expect(InboxProjectionLogic.rowLinkedTaskStatusLine(linkedTasks: [confirmed], isDone: true) == nil)
        #expect(InboxProjectionLogic.rowLinkedTaskStatusLine(linkedTasks: [confirmed], isDone: false, renderedNow: "Running unit tests") == nil)
        #expect(InboxProjectionLogic.rowLinkedTaskStatusLine(linkedTasks: [confirmed], isDone: false, renderedNow: "Task · Running unit tests") == nil)
        #expect(InboxProjectionLogic.rowLinkedTaskStatusLine(linkedTasks: [confirmed], isDone: false, renderedFollow: "Waiting: Running unit tests") == nil)
        #expect(InboxProjectionLogic.rowLinkedTaskStatusLine(linkedTasks: [confirmed], isDone: false, renderedNow: "AI is looking")?.statusLine == "Running unit tests")
    }

    @Test func partitionLinkedTasksDeduplicatesAndSeparatesConfirmedAndSuggested() {
        let tasks = [
            InboxLinkedTask(id: "t-1", title: "Confirmed first", linkState: .confirmed),
            InboxLinkedTask(id: "t-2", title: "Suggested", linkState: .suggested),
            InboxLinkedTask(id: "t-1", title: "Duplicate ignored", linkState: .suggested),
            InboxLinkedTask(id: "t-3", title: "Unknown state excluded", linkState: .unknown("future")),
            InboxLinkedTask(id: "", title: "Blank ID excluded", linkState: .confirmed),
        ]
        let parts = InboxProjectionLogic.partitionLinkedTasks(tasks)
        #expect(parts.confirmed.map(\.id) == ["t-1"])
        #expect(parts.suggested.map(\.id) == ["t-2"])
    }

    // MARK: - Leader Session Deep-Link Target Validation

    @Test func leaderSessionTargetAcceptsValidAndRejectsUnsafeCoordinates() {
        let valid = InboxLeaderSessionTarget.resolve(machineID: "mac-1", sessionID: "sess-abc", leaderName: "  Ada ")
        #expect(valid == InboxLeaderSessionTarget(machineID: "mac-1", sessionID: "sess-abc", leaderName: "Ada"))

        // Missing or blank segments.
        #expect(InboxLeaderSessionTarget.resolve(machineID: nil, sessionID: "sess-1") == nil)
        #expect(InboxLeaderSessionTarget.resolve(machineID: "mac-1", sessionID: nil) == nil)
        #expect(InboxLeaderSessionTarget.resolve(machineID: "   ", sessionID: "sess-1") == nil)
        #expect(InboxLeaderSessionTarget.resolve(machineID: "mac-1", sessionID: "") == nil)

        // Dot traversal segments.
        #expect(InboxLeaderSessionTarget.resolve(machineID: ".", sessionID: "sess-1") == nil)
        #expect(InboxLeaderSessionTarget.resolve(machineID: "..", sessionID: "sess-1") == nil)
        #expect(InboxLeaderSessionTarget.resolve(machineID: "mac-1", sessionID: ".") == nil)
        #expect(InboxLeaderSessionTarget.resolve(machineID: "mac-1", sessionID: "..") == nil)

        // Control characters (ASCII NUL, LF, CR, DEL, U+2028, U+2029).
        #expect(InboxLeaderSessionTarget.resolve(machineID: "mac\u{0000}1", sessionID: "sess-1") == nil)
        #expect(InboxLeaderSessionTarget.resolve(machineID: "mac-1", sessionID: "sess\n1") == nil)
        #expect(InboxLeaderSessionTarget.resolve(machineID: "mac-1", sessionID: "sess\r1") == nil)
        #expect(InboxLeaderSessionTarget.resolve(machineID: "mac\u{007F}1", sessionID: "sess-1") == nil)
        #expect(InboxLeaderSessionTarget.resolve(machineID: "mac-1", sessionID: "sess\u{2028}1") == nil)
        #expect(InboxLeaderSessionTarget.resolve(machineID: "mac-1", sessionID: "sess\u{2029}1") == nil)
    }

    // MARK: - TaskInboxRoutes Path Construction & Percent-Encoding

    @Test func taskInboxRoutesMatchServerRoutesAndEncodeSegmentsStrictly() throws {
        let confirm = TaskInboxRoutes.confirm(taskID: "task-1", inboxID: "inbox-2")
        #expect(confirm.method == .post)
        #expect(confirm.percentEncodedPath == "/api/v1/tasks/task-1/inbox-items/inbox-2/confirm")
        #expect(confirm.rebindBody == nil)

        let unlink = TaskInboxRoutes.unlink(taskID: "task-1", inboxID: "inbox-2")
        #expect(unlink.method == .delete)
        #expect(unlink.percentEncodedPath == "/api/v1/tasks/task-1/inbox-items/inbox-2")

        let rebind = TaskInboxRoutes.rebind(taskID: "task-1", inboxID: "inbox-2", toTaskID: "  task-9  ")
        #expect(rebind.method == .post)
        #expect(rebind.percentEncodedPath == "/api/v1/tasks/task-1/inbox-items/inbox-2/rebind")
        #expect(rebind.rebindBody == TaskInboxRebindBody(toTaskID: "task-9"))
        let bodyJSON = String(decoding: try JSON.encoder.encode(rebind.rebindBody), as: UTF8.self)
        #expect(bodyJSON == #"{"to_task_id":"task-9"}"#)

        let deleteBinding = TaskInboxRoutes.deleteExternalBinding(id: "bind/1?x=2#frag%20")
        #expect(deleteBinding.method == .delete)
        #expect(deleteBinding.percentEncodedPath == "/api/v1/assistant/external-source-bindings/bind%2F1%3Fx%3D2%23frag%2520")

        // Reserved characters & dot segments in task/inbox IDs are strictly percent-encoded.
        let encoded = TaskInboxRoutes.confirm(taskID: "a/b?c#d e", inboxID: "..")
        #expect(encoded.percentEncodedPath == "/api/v1/tasks/a%2Fb%3Fc%23d%20e/inbox-items/%2E%2E/confirm")

        let dot = TaskInboxRoutes.unlink(taskID: ".", inboxID: "chat:group/42")
        #expect(dot.percentEncodedPath == "/api/v1/tasks/%2E/inbox-items/chat%3Agroup%2F42")

        // Segment validity guard.
        #expect(TaskInboxRoutes.isValidSegment("task-1"))
        #expect(!TaskInboxRoutes.isValidSegment(""))
        #expect(!TaskInboxRoutes.isValidSegment("   "))
        #expect(!TaskInboxRoutes.isValidSegment("bad\nid"))
        #expect(!TaskInboxRoutes.isValidSegment("bad\u{2028}id"))
    }

    // MARK: - Governance Gate (tasks_inbox_v1 + viewerRole == "full" + entity binding)

    @Test func governanceGateFailsClosedOnMissingCapabilityOrNonFullRole() {
        let roster = [
            InboxManagerCapabilityEntry(id: "mgr-main", online: true, tasksInbox: true),
            InboxManagerCapabilityEntry(id: "mgr-old", online: true, tasksInbox: false),
            InboxManagerCapabilityEntry(id: "mgr-off", online: false, tasksInbox: true),
        ]

        // Full role + online capable manager -> allowed.
        let ok = InboxTaskGovernanceContext(
            helloFeatures: [InboxProjectionWire.tasksInboxCapability],
            roster: roster,
            defaultManager: "mgr-main",
            targetManager: "mgr-main",
            viewerRole: "full"
        )
        #expect(InboxProjectionLogic.canGovern(ok))

        // Nil / empty / whitespace / read_only / answer_only / scoped roles -> strictly denied (fail-closed).
        for role in [nil, "", "   ", "read_only", "readonly", "answer", "answer_only", "scoped"] {
            let denied = InboxTaskGovernanceContext(
                helloFeatures: [InboxProjectionWire.tasksInboxCapability],
                roster: roster,
                defaultManager: "mgr-main",
                targetManager: "mgr-main",
                viewerRole: role
            )
            #expect(!InboxProjectionLogic.canGovern(denied), "role \(String(describing: role)) must fail closed")
        }

        // Manager without tasks_inbox_v1, offline manager, or explicit manager missing from roster -> denied.
        let oldMgr = InboxTaskGovernanceContext(helloFeatures: [InboxProjectionWire.tasksInboxCapability], roster: roster, defaultManager: "mgr-main", targetManager: "mgr-old", viewerRole: "full")
        let offMgr = InboxTaskGovernanceContext(helloFeatures: [InboxProjectionWire.tasksInboxCapability], roster: roster, defaultManager: "mgr-main", targetManager: "mgr-off", viewerRole: "full")
        let missingMgr = InboxTaskGovernanceContext(helloFeatures: [InboxProjectionWire.tasksInboxCapability], roster: roster, defaultManager: "mgr-main", targetManager: "mgr-ghost", viewerRole: "full")
        #expect(!InboxProjectionLogic.canGovern(oldMgr))
        #expect(!InboxProjectionLogic.canGovern(offMgr))
        #expect(!InboxProjectionLogic.canGovern(missingMgr))

        // Single-manager fallback when roster is empty relies on helloFeatures.
        let singleCapable = InboxTaskGovernanceContext(helloFeatures: [InboxProjectionWire.tasksInboxCapability], roster: [], viewerRole: "full")
        let singleIncapable = InboxTaskGovernanceContext(helloFeatures: [], roster: [], viewerRole: "full")
        #expect(InboxProjectionLogic.canGovern(singleCapable))
        #expect(!InboxProjectionLogic.canGovern(singleIncapable))
    }

    @Test func resolveViewerRoleFailsClosedForReadOnlyAnswerScopedStaleConfigAndDisconnected() {
        let fullFeatures: Set<String> = [InboxProjectionWire.tasksInboxCapability, InboxProjectionWire.devicePrefsFeature]
        let nonFullFeatures: Set<String> = [InboxProjectionWire.tasksInboxCapability]

        // Demo always resolves to full.
        #expect(InboxProjectionLogic.resolveViewerRole(
            isDemo: true, isConnected: false, capabilitiesMatchConfig: false, readOnly: true, helloFeatures: []
        ) == "full")

        // Connected full principal with matching config and device_prefs_v1 -> "full".
        #expect(InboxProjectionLogic.resolveViewerRole(
            isDemo: false, isConnected: true, capabilitiesMatchConfig: true, readOnly: false, helloFeatures: fullFeatures
        ) == "full")

        // Read-only token -> "read_only" even if features include device_prefs_v1.
        #expect(InboxProjectionLogic.resolveViewerRole(
            isDemo: false, isConnected: true, capabilitiesMatchConfig: true, readOnly: true, helloFeatures: fullFeatures
        ) == "read_only")

        // Answer / scoped tokens receive tasks_inbox_v1 without device_prefs_v1 -> nil (fail-closed).
        #expect(InboxProjectionLogic.resolveViewerRole(
            isDemo: false, isConnected: true, capabilitiesMatchConfig: true, readOnly: false, helloFeatures: nonFullFeatures
        ) == nil)

        // Disconnected or stale surfaceCapabilitiesConfig -> nil (fail-closed).
        #expect(InboxProjectionLogic.resolveViewerRole(
            isDemo: false, isConnected: false, capabilitiesMatchConfig: true, readOnly: false, helloFeatures: fullFeatures
        ) == nil)
        #expect(InboxProjectionLogic.resolveViewerRole(
            isDemo: false, isConnected: true, capabilitiesMatchConfig: false, readOnly: false, helloFeatures: fullFeatures
        ) == nil)
    }

    @Test func resolveActionsEnforcesEntityBindingIdAndLinkStateRules() {
        let entityNoBinding = InboxLinkedTask(id: "t-1", via: .entity, bindingID: nil, linkState: .confirmed)
        let entityBlankBinding = InboxLinkedTask(id: "t-2", via: .entity, bindingID: "   ", linkState: .confirmed)
        let entityWithBinding = InboxLinkedTask(id: "t-3", via: .entity, bindingID: "bind-9", linkState: .confirmed)
        let confirmedLink = InboxLinkedTask(id: "t-4", via: .link, linkState: .confirmed)
        let suggestedLink = InboxLinkedTask(id: "t-5", via: .link, linkState: .suggested)
        let unknownState = InboxLinkedTask(id: "t-6", via: .link, linkState: .unknown("future"))

        // Entity link missing binding_id allows NEITHER unlink NOR stopFollowing.
        let noBindActions = InboxProjectionLogic.resolveActions(for: entityNoBinding, canGovern: true)
        #expect(!noBindActions.canUnlink)
        #expect(!noBindActions.canStopFollowing)
        #expect(!noBindActions.canRebind)
        #expect(!noBindActions.hasAnyAction)

        let blankBindActions = InboxProjectionLogic.resolveActions(for: entityBlankBinding, canGovern: true)
        #expect(!blankBindActions.hasAnyAction)

        // Entity link WITH binding_id allows stopFollowing only.
        let withBindActions = InboxProjectionLogic.resolveActions(for: entityWithBinding, canGovern: true)
        #expect(withBindActions.canStopFollowing)
        #expect(!withBindActions.canUnlink)
        #expect(!withBindActions.canRebind)
        #expect(!withBindActions.canConfirm)

        // Confirmed non-entity link allows unlink and rebind.
        let confirmedActions = InboxProjectionLogic.resolveActions(for: confirmedLink, canGovern: true)
        #expect(confirmedActions.canUnlink)
        #expect(confirmedActions.canRebind)
        #expect(!confirmedActions.canConfirm)
        #expect(!confirmedActions.canStopFollowing)

        // Suggested non-entity link allows confirm, dismiss, and rebind.
        let suggestedActions = InboxProjectionLogic.resolveActions(for: suggestedLink, canGovern: true)
        #expect(suggestedActions.canConfirm)
        #expect(suggestedActions.canDismiss)
        #expect(suggestedActions.canRebind)
        #expect(!suggestedActions.canUnlink)
        #expect(!suggestedActions.canStopFollowing)

        // Unknown link_state or canGovern == false yields no actions.
        #expect(!InboxProjectionLogic.resolveActions(for: unknownState, canGovern: true).hasAnyAction)
        #expect(!InboxProjectionLogic.resolveActions(for: confirmedLink, canGovern: false).hasAnyAction)
        #expect(!InboxProjectionLogic.resolveActions(for: suggestedLink, canGovern: false).hasAnyAction)
        #expect(!InboxProjectionLogic.resolveActions(for: entityWithBinding, canGovern: false).hasAnyAction)
    }

    // MARK: - Waiting, Done & Structured Follow Target Parity

    @Test func doneAndWaitingRulesSuppressStaleFollow() {
        let doneDate = Date(timeIntervalSince1970: 1_767_268_800)

        // isDone accepts either done_at != nil or now.hasPrefix("done_").
        #expect(InboxProjectionLogic.isDone(doneAt: doneDate, now: "waiting"))
        #expect(InboxProjectionLogic.isDone(doneAt: nil, now: "done_superseded"))
        #expect(InboxProjectionLogic.isDone(doneAt: nil, now: "done_aged_out"))
        #expect(!InboxProjectionLogic.isDone(doneAt: nil, now: "waiting"))
        #expect(!InboxProjectionLogic.isDone(doneAt: nil, now: nil))

        // effectiveNowKey clears stale "waiting" once done.
        #expect(InboxProjectionLogic.effectiveNowKey(doneAt: doneDate, now: "waiting") == nil)
        #expect(InboxProjectionLogic.effectiveNowKey(doneAt: doneDate, now: "done_superseded") == "done_superseded")
        #expect(InboxProjectionLogic.effectiveNowKey(doneAt: nil, now: "waiting") == "waiting")

        // isWaiting matches Web InboxEvent.tsx:363 strictly.
        #expect(InboxProjectionLogic.isWaiting(doneAt: nil, now: "waiting", hasEffectiveNow: true, hasSuggestion: false, handlingState: "waiting"))
        #expect(!InboxProjectionLogic.isWaiting(doneAt: nil, now: "looking", hasEffectiveNow: true, hasSuggestion: false, handlingState: "waiting"))
        #expect(!InboxProjectionLogic.isWaiting(doneAt: doneDate, now: "waiting", hasEffectiveNow: false, hasSuggestion: false, handlingState: "waiting"))
        #expect(!InboxProjectionLogic.isWaiting(doneAt: nil, now: "done_superseded", hasEffectiveNow: true, hasSuggestion: false, handlingState: "waiting"))
        // N-1 fallback (no effective now): waiting only when !hasSuggestion && handlingState == "waiting".
        #expect(InboxProjectionLogic.isWaiting(doneAt: nil, now: nil, hasEffectiveNow: false, hasSuggestion: false, handlingState: "waiting"))
        #expect(!InboxProjectionLogic.isWaiting(doneAt: nil, now: nil, hasEffectiveNow: false, hasSuggestion: true, handlingState: "waiting"))

        // Structured follow target only resolves when isWaiting == true.
        let taskFollow = InboxFollow(who: "Fallback name", next: "Summarize PR", checkAt: doneDate, targetKind: .task, taskID: "t-7", note: "Watch CI")
        let linked = [InboxLinkedTask(id: "t-7", title: "Ship Stage 3")]
        let resolvedTask = InboxProjectionLogic.resolveFollowTarget(follow: taskFollow, linkedTasks: linked, isWaiting: true)
        #expect(resolvedTask?.kind == .task(taskID: "t-7"))
        #expect(resolvedTask?.label == "Ship Stage 3")
        #expect(resolvedTask?.next == "Summarize PR")
        #expect(resolvedTask?.note == "Watch CI")
        #expect(InboxProjectionLogic.resolveFollowTarget(follow: taskFollow, linkedTasks: linked, isWaiting: false) == nil)

        // External entity target falls back from who -> externalRef.
        let extFollow = InboxFollow(who: nil, next: nil, targetKind: .externalEntity, externalRef: "github:nwverse/persona#24986")
        let resolvedExt = InboxProjectionLogic.resolveFollowTarget(follow: extFollow, linkedTasks: [], isWaiting: true)
        #expect(resolvedExt?.kind == .externalEntity(ref: "github:nwverse/persona#24986"))
        #expect(resolvedExt?.label == "github:nwverse/persona#24986")

        // Counterparty / empty / unknown follow targets yield nil structured target.
        let counterparty = InboxFollow(who: "Alex", targetKind: .counterparty)
        #expect(InboxProjectionLogic.resolveFollowTarget(follow: counterparty, linkedTasks: [], isWaiting: true) == nil)
    }
}
