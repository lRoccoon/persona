package persona.core.domain.models

import java.lang.reflect.Modifier
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.BackgroundTask
import persona.core.contracts.JsonCodec
import persona.core.contracts.ListeningPort
import persona.core.contracts.ModelPick
import persona.core.contracts.ModelRefusal
import persona.core.contracts.ModelRestore
import persona.core.contracts.PendingSwitch
import persona.core.contracts.ServiceTier
import persona.core.contracts.Session
import persona.core.contracts.SessionCompaction
import persona.core.contracts.Subagent
import persona.core.contracts.UndeliveredMessage
import persona.core.contracts.Workflow
import persona.core.domain.sort.ownQueued

/**
 * A summary row landing on a conversation the app holds (#5055, riba2534's note on #5055; iOS `preservingDetails`):
 * what it leaves out stays, what it carries (the model, the effort, `model_pick`) is its own.
 */
class SummaryRowsTest {
    private val full = Session(machineId = "mac", sessionId = "c1", assistant = true, launcher = "team", permissionMode = "plan",
        pendingPermissionMode = "default", bypassAvailable = true, bypassPending = true,
        effort = "high", model = "sonnet", compaction = SessionCompaction("done"), modelPick = ModelPick("team", "sonnet"),
        pendingSwitch = PendingSwitch("work"), runtime = "agentsdk")

    @Test fun listedSummaryReplacesHistoryOrigin() {
        val summary = Session("mac", "c1", waiting = false)
        val history = full.copy(unlisted = true)
        assertSame(summary, summary.keepingDetails(history))
        val hidden = summary.copy(hiddenInAgents = true).keepingDetails(history)
        assertFalse(hidden.unlisted)
        assertTrue(hidden.hiddenInAgents)
        assertFalse(summary.keepingDetails(hidden).hiddenInAgents)
    }

    @Test fun aSummaryKeepsTheChatsDetailsAndBringsItsOwnPick() {
        val summary = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false, model = "opus", effort = "low",
            modelPick = ModelPick("claude", "opus"))
        val merged = summary.keepingDetails(full)
        assertEquals("team", merged.launcher)
        assertEquals("plan", merged.permissionMode)
        assertNull(merged.pendingPermissionMode)
        assertEquals(true, merged.bypassAvailable)
        assertEquals(false, merged.bypassPending)
        val queuedSummary = summary.copy(pendingPermissionMode = "acceptEdits").keepingDetails(full)
        assertEquals("acceptEdits", queuedSummary.pendingPermissionMode)
        assertEquals(SessionCompaction("done"), merged.compaction)
        assertEquals("agentsdk", merged.runtime)
        assertEquals(PendingSwitch("work"), merged.pendingSwitch)
        assertEquals("opus", merged.model)
        assertEquals("low", merged.effort)
        assertEquals(ModelPick("claude", "opus"), merged.modelPick)
    }

    @Test fun suggestionTextAndRiskAlwaysComeFromTheSameRow() {
        for (oldRisk in listOf(false, true)) {
            val old = full.copy(suggestion = "Review the old plan", suggestionRisky = oldRisk)
            val summary = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false)
            val inherited = summary.keepingDetails(old)
            assertEquals("Review the old plan", inherited.suggestion)
            assertEquals("inherited text keeps inherited risk", oldRisk, inherited.suggestionRisky)
        }
        val old = full.copy(suggestion = "Review the old plan", suggestionRisky = true)
        for (newRisk in listOf(false, true)) {
            val summary = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false,
                suggestion = "Review the new plan", suggestionRisky = newRisk)
            val merged = summary.keepingDetails(old)
            assertEquals("Review the new plan", merged.suggestion)
            assertEquals("new text brings its own risk", newRisk, merged.suggestionRisky)
        }
    }

    @Test fun aSummaryWithoutAPickMeansItFollowsTheDefault() {
        val summary = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false)
        assertNull(summary.keepingDetails(full).modelPick)
        assertEquals("high", summary.keepingDetails(full).effort)
    }

    @Test fun aCompleteRowOrNoneHeldIsTakenAsItIs() {
        val complete = Session(machineId = "mac", sessionId = "c1", assistant = true)
        assertSame(complete, complete.keepingDetails(full))
        val summary = complete.copy(waiting = true)
        assertSame(summary, summary.keepingDetails(null))
        assertSame(summary, summary.keepingDetails(full.copy(sessionId = "other")))
    }

    @Test fun aSummaryKeepsUndeliveredButACompleteEmptyListClearsIt() {
        val kept = UndeliveredMessage("kept", "words", at = "2026-11-17T10:00:00Z", state = "waiting")
        val detailed = full.copy(undelivered = listOf(kept))
        val summary = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false)
        assertEquals(listOf(kept), summary.keepingDetails(detailed).undelivered)
        val complete = Session(machineId = "mac", sessionId = "c1", assistant = true)
        assertTrue(complete.keepingDetails(detailed).undelivered.isNullOrEmpty())
    }

    @Test fun codedStartDetailsNeverCrossAChangedRawError() {
        val oldArgs = mapOf("where" to "terminal", "launcher" to "work")
        val old = full.copy(startError = "The old launcher is missing", startErrorCode = "launcher_missing", startErrorArgs = oldArgs)
        val unchanged = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false,
            startError = old.startError).keepingDetails(old)
        assertEquals("launcher_missing", unchanged.startErrorCode)
        assertEquals(oldArgs, unchanged.startErrorArgs)

        val changed = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false,
            startError = "The checkout path is taken").keepingDetails(old)
        assertNull(changed.startErrorCode)
        assertNull(changed.startErrorArgs)

        val newCode = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false,
            startError = "The checkout path is taken", startErrorCode = "worktree_path_taken").keepingDetails(old)
        assertEquals("worktree_path_taken", newCode.startErrorCode)
        assertNull("a new code never inherits the old code's arguments", newCode.startErrorArgs)

        val newArgs = mapOf("path" to "/worktrees/task")
        val newPair = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false,
            startError = "The checkout path is taken", startErrorCode = "worktree_path_taken", startErrorArgs = newArgs)
            .keepingDetails(old)
        assertEquals("worktree_path_taken", newPair.startErrorCode)
        assertEquals(newArgs, newPair.startErrorArgs)
    }

    @Test fun clearingAStartFailureDoesNotReviveItsCodeOnLaterSummaryRows() {
        val old = full.copy(startError = "The launcher is missing", startErrorCode = "launcher_missing",
            startErrorArgs = mapOf("where" to "terminal", "launcher" to "work"))
        val cleared = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false)
            .keepingDetails(old)
        assertNull(cleared.startError)
        assertNull(cleared.startErrorCode)
        assertNull(cleared.startErrorArgs)

        val laterSummary = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false)
            .keepingDetails(cleared)
        assertNull(laterSummary.startErrorCode)
        assertNull(laterSummary.startErrorArgs)

        val completeClear = Session(machineId = "mac", sessionId = "c1", assistant = true).keepingDetails(old)
        val afterCompleteClear = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false)
            .keepingDetails(completeClear)
        assertNull(afterCompleteClear.startErrorCode)
        assertNull(afterCompleteClear.startErrorArgs)
    }

    @Test fun summaryRowPreservesServiceTierAndServiceTiersFromCompleteRow() {
        val tiers = listOf(
            persona.core.contracts.ServiceTier("default", "Standard"),
            persona.core.contracts.ServiceTier("priority", "Fast"),
        )
        val old = full.copy(serviceTier = "priority", serviceTiers = tiers)
        val kept = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false).keepingDetails(old)
        assertEquals("priority", kept.serviceTier)
        assertEquals(tiers, kept.serviceTiers)
    }

    @Test fun summaryRowKeepsAndClearsAutoDegraded() {
        val old = full.copy(permissionMode = "bypassPermissions", autoDegraded = true)
        val stillDegraded = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false, autoDegraded = true)
            .keepingDetails(old)
        assertEquals("bypassPermissions", stillDegraded.permissionMode)
        assertEquals(true, stillDegraded.autoDegraded)

        val cleared = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false, autoDegraded = false)
            .keepingDetails(old)
        assertEquals(false, cleared.autoDegraded)
    }

    @Test fun summaryRowKeepsQueuedAndQueuedRelayedPaired() {
        val relays = (1..4).map { "来自「示例对话」（不唤醒）：第 $it 条" }
        val relayedOnly = full.copy(status = "idle", queued = relays, queuedRelayed = 4)
        val summary = Session(machineId = "mac", sessionId = "c1", assistant = true, status = "working", waiting = false)
        val mergedRelayed = summary.keepingDetails(relayedOnly)
        assertEquals(relays, mergedRelayed.queued)
        assertEquals(4, mergedRelayed.queuedRelayed)
        assertEquals("relayed-only backlog must never become ownQueued", 0, mergedRelayed.ownQueued)

        val mixed = full.copy(status = "working", queued = listOf("own-1") + relays.take(2), queuedRelayed = 2)
        val mergedMixed = summary.keepingDetails(mixed)
        assertEquals(mixed.queued, mergedMixed.queued)
        assertEquals(2, mergedMixed.queuedRelayed)
        assertEquals(1, mergedMixed.ownQueued)

        // When a summary row explicitly carries queued, it brings its own queuedRelayed rather than inheriting stale counts.
        val explicitOwn = summary.copy(queued = listOf("fresh-own"), queuedRelayed = null).keepingDetails(relayedOnly)
        assertEquals(listOf("fresh-own"), explicitOwn.queued)
        assertNull(explicitOwn.queuedRelayed)
        assertEquals(1, explicitOwn.ownQueued)

        val explicitEmpty = summary.copy(queued = emptyList(), queuedRelayed = null).keepingDetails(relayedOnly)
        assertEquals(emptyList<String>(), explicitEmpty.queued)
        assertNull(explicitEmpty.queuedRelayed)
        assertEquals(0, explicitEmpty.ownQueued)

        // A complete row clears both queued and queuedRelayed.
        val completeCleared = Session(machineId = "mac", sessionId = "c1", assistant = true, status = "working")
            .keepingDetails(relayedOnly)
        assertNull(completeCleared.queued)
        assertNull(completeCleared.queuedRelayed)
        assertEquals(0, completeCleared.ownQueued)
    }

    @Test fun summaryRowPreservesTagsWhenOmittedAndUpdatesWhenCarried() {
        val old = full.copy(tags = listOf("work", "urgent"))

        // Older hubs omit tags on summary rows; keep the conversation's existing tags so sidebar groups never flicker (#38511).
        val omitted = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false)
            .keepingDetails(old)
        assertEquals(listOf("work", "urgent"), omitted.tags)

        // Newer hubs carry tags on summary rows; the summary's own tags win.
        val updated = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false, tags = listOf("release"))
            .keepingDetails(old)
        assertEquals(listOf("release"), updated.tags)

        // An explicit empty tag list on a summary row clears the prior tags.
        val clearedInSummary = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false, tags = emptyList())
            .keepingDetails(old)
        assertEquals(emptyList<String>(), clearedInSummary.tags)

        // A complete row clears tags when omitted.
        val clearedComplete = Session(machineId = "mac", sessionId = "c1", assistant = true)
            .keepingDetails(old)
        assertNull(clearedComplete.tags)

        // Wire-decoded summary rows: clearing the last tag on another client arrives as "tags":[] and clears cached
        // tags without resurrection; a legacy hub omitting "tags" decodes null and preserves cached tags (#38511).
        val decodedCleared = JsonCodec.decodeFromString(
            Session.serializer(),
            """{"machine_id":"mac","session_id":"c1","assistant":true,"waiting":false,"tags":[]}""",
        ).keepingDetails(old)
        assertEquals(emptyList<String>(), decodedCleared.tags)

        val decodedLegacyOmitted = JsonCodec.decodeFromString(
            Session.serializer(),
            """{"machine_id":"mac","session_id":"c1","assistant":true,"waiting":false}""",
        ).keepingDetails(old)
        assertEquals(listOf("work", "urgent"), decodedLegacyOmitted.tags)

        val decodedUpdated = JsonCodec.decodeFromString(
            Session.serializer(),
            """{"machine_id":"mac","session_id":"c1","assistant":true,"waiting":false,"tags":["release"]}""",
        ).keepingDetails(old)
        assertEquals(listOf("release"), decodedUpdated.tags)
    }

    @Test fun summaryRowPreservesChannelsAndGuestWithoutRevivingClearedCompleteRow() {
        val old = full.copy(channels = listOf("feishu", "wechat"), guest = true)

        val omitted = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false)
            .keepingDetails(old)
        assertEquals(listOf("feishu", "wechat"), omitted.channels)
        assertTrue(omitted.guest)

        val updatedChannels = Session(machineId = "mac", sessionId = "c1", assistant = true, waiting = false,
            channels = listOf("wechat")).keepingDetails(old)
        assertEquals(listOf("wechat"), updatedChannels.channels)

        val completeCleared = Session(machineId = "mac", sessionId = "c1", assistant = true)
            .keepingDetails(old)
        assertEquals(emptyList<String>(), completeCleared.channels)
        assertFalse(completeCleared.guest)
    }

    @Test fun everySessionFieldIsExplicitlyClassifiedForKeepingDetails() {
        // Every instance field on Session must be explicitly classified as either preserved from the held row when
        // omitted on a summary row, or taken directly from the summary row (preventing silent field drops, #38511).
        val preservedFromOld = setOf(
            "launcher",
            "requestedModel",
            "permissionMode",
            "bypassAvailable",
            "effort",
            "efforts",
            "serviceTier",
            "serviceTiers",
            "ultracode",
            "background",
            "subagents",
            "workflows",
            "queued",
            "queuedRelayed",
            "withdrawnQueuedIds",
            "ports",
            "suggestion",
            "suggestionRisky",
            "codexRoute",
            "codexRouteNote",
            "runtime",
            "runtimeFallback",
            "modelFallback",
            "modelRestore",
            "compaction",
            "asks",
            "pendingSwitch",
            "startErrorCode",
            "startErrorArgs",
            "undelivered",
            "tags",
            "channels",
            "guest",
        )
        val takenFromSummary = setOf(
            // Identity, ownership, host, and capabilities
            "machineId", "sessionId", "manager", "executionMachineId", "host", "driver",
            "capabilities", "attached", "canFork", "startedByPersona", "assistant",
            "hiddenByDirectory", "hiddenInAgents", "unlisted", "archived", "archiveChangedAt", "archiveSource", "deleted",
            "space", "origin", "originRef", "openedBy", "readOnlyReason",
            // Display, workspace, and grouping
            "title", "cwd", "workspaceCwd", "repoRoot", "worktree", "branch",
            "agent", "agentLabelHint", "agentSurface", "agentName",
            "spaceKind", "spaceId", "spaceName", "spaceIndex", "spaceRole",
            "slotId", "slotName", "slotIndex", "paneId", "paneIndex", "tabId", "workspaceId",
            // Source and session hierarchy
            "sourceKind", "sourceThreadId", "sourceInstanceId",
            "parentThreadId", "parentSessionId", "parentMachineId", "rootSessionId",
            "isSubagent", "agentIntroduced", "askingParentSessionId",
            "foldedUnder", "foldedUnderMachineId", "a2aTaskId", "subagentOrigin",
            "foldedAs", "foldedSide", "children", "parentAgentId", "startedAt", "engineHistory",
            // State, freshness, errors, and progress
            "status", "state", "view", "updatedAt", "stateSince", "seenAt",
            "lastText", "activity", "activityAt", "rev", "pendingInteractions",
            "awaitsReply", "backgroundWorking", "backgroundWaiting",
            "starting", "awaitingFirstMessage", "quiet", "pendingPermissionMode", "bypassPending", "autoDegraded",
            "startError",
            "turnError", "turnErrorKind", "turnErrorCode", "turnErrorResetsAt", "turnErrorResumes",
            // Model, context, and bounded task summaries
            "model", "modelPick", "contextTokens", "contextWindow",
            "work", "todo", "plan", "goal", "loop",
            // Summary-only scalar fields
            "waiting", "backgroundCountHint", "runningSubagents", "runningWorkflowsCount",
            "backgroundTasksCount", "workflowProgress",
            // Deliberately not inherited from old on summary rows to avoid stale/ghost transient state
            "backgroundEnded", "ultracodeNote", "ultracodePending", "ultracodeLostAt",
            "attentionReason", "failureReason", "externalUrl",
            "switching", "pendingInput",
        )

        val instanceFields = Session::class.java.declaredFields
            .filterNot { Modifier.isStatic(it.modifiers) || it.isSynthetic }
        val fieldByName = instanceFields.associateBy { it.name }
        val actualFields = fieldByName.keys

        val overlap = preservedFromOld intersect takenFromSummary
        assertTrue("Session fields classified in both sets: $overlap", overlap.isEmpty())
        val unclassified = actualFields - (preservedFromOld + takenFromSummary)
        assertTrue(
            "Unclassified Session fields (decide whether keepingDetails preserves them): $unclassified",
            unclassified.isEmpty(),
        )
        val stale = (preservedFromOld + takenFromSummary) - actualFields
        assertTrue("Stale Session fields in classification: $stale", stale.isEmpty())

        // Behavioral verification: every field in preservedFromOld is actually retained when a summary row omits it.
        val oldWithAllPreserved = Session(
            machineId = "mac",
            sessionId = "c1",
            assistant = true,
            launcher = "team",
            requestedModel = "sonnet",
            permissionMode = "plan",
            bypassAvailable = true,
            effort = "high",
            efforts = listOf("low", "high"),
            serviceTier = "priority",
            serviceTiers = listOf(ServiceTier("priority", "Fast")),
            ultracode = true,
            background = listOf(BackgroundTask(id = "bg1", kind = "shell")),
            subagents = listOf(Subagent(id = "sub1", running = true)),
            workflows = listOf(Workflow(taskId = "wf1", running = true)),
            queued = listOf("queued-1"),
            queuedRelayed = 1,
            withdrawnQueuedIds = listOf("msg-1"),
            ports = listOf(ListeningPort(port = 3000)),
            suggestion = "Next step",
            suggestionRisky = true,
            codexRoute = "terminal",
            codexRouteNote = "attached",
            runtime = "agentsdk",
            runtimeFallback = "cli",
            modelFallback = ModelRefusal(subtype = "model_refusal_fallback"),
            modelRestore = ModelRestore(state = "next_start"),
            compaction = SessionCompaction(state = "done"),
            asks = "Proceed?",
            pendingSwitch = PendingSwitch(launcher = "work"),
            startError = "Launcher missing",
            startErrorCode = "launcher_missing",
            startErrorArgs = mapOf("launcher" to "team"),
            undelivered = listOf(UndeliveredMessage(id = "u1", text = "hi", at = "2026-12-22T10:00:00Z", state = "waiting")),
            tags = listOf("work"),
            channels = listOf("feishu"),
            guest = true,
        )
        val summary = Session(
            machineId = "mac",
            sessionId = "c1",
            assistant = true,
            waiting = false,
            startError = oldWithAllPreserved.startError,
        )
        val merged = summary.keepingDetails(oldWithAllPreserved)
        for (name in preservedFromOld) {
            val field = fieldByName.getValue(name).apply { isAccessible = true }
            val oldValue = field.get(oldWithAllPreserved)
            val summaryValue = field.get(summary)
            val mergedValue = field.get(merged)
            assertNotEquals("Fixture must set a non-default value for Session.$name", summaryValue, oldValue)
            assertEquals("keepingDetails must preserve Session.$name from old when omitted on summary", oldValue, mergedValue)
        }
    }
}
