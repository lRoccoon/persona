package persona.core.domain.inbox

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.InboxFollow
import persona.core.contracts.InboxLinkedTask
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.domain.ServerWordedRefusalCodes

class InboxTaskProjectionTest {
    private fun task(
        id: String,
        title: String = "Task $id",
        phase: String = "active",
        via: String = "link",
        bindingId: String? = null,
        following: Boolean = false,
        linkState: String = "confirmed",
        progressState: String? = null,
        progressAt: String? = null,
        leaderMachineId: String? = null,
        leaderSessionId: String? = null,
        statusLine: String? = "Status $id",
    ) = InboxLinkedTask(
        id = id,
        title = title,
        phase = phase,
        via = via,
        bindingId = bindingId,
        following = following,
        linkState = linkState,
        progressState = progressState,
        progressAt = progressAt,
        leaderMachineId = leaderMachineId,
        leaderSessionId = leaderSessionId,
        statusLine = statusLine,
    )

    @Test fun primaryConfirmedTaskProgressFollowsAllFiveDeterministicTiers() {
        // Skips suggested, unknown link_state, and blank status_line.
        assertNull(
            primaryConfirmedTaskProgress(
                listOf(
                    task("s1", linkState = "suggested", progressState = "waiting_on_you"),
                    task("u1", linkState = "future_state", progressState = "waiting_on_you"),
                    task("b1", statusLine = "   "),
                ),
            ),
        )

        // Tier 1: non-terminal phase beats terminal (done / cancelled) regardless of urgency.
        val tier1 = primaryConfirmedTaskProgress(
            listOf(
                task("done-urgent", phase = "done", progressState = "waiting_on_you", following = true),
                task("cancel-urgent", phase = "cancelled", progressState = "stuck", following = true),
                task("active-plain", phase = "active", progressState = null, following = false),
            ),
        )
        assertEquals("active-plain", tier1?.id)

        // Tier 2: waiting_on_you > stuck > done_for_review > working > other.
        val order = listOf("other", "working", "done_for_review", "stuck", "waiting_on_you")
        for (i in 0 until order.lastIndex) {
            val lower = task("low", progressState = order[i], following = true, progressAt = "2026-12-07T12:00:00Z")
            val higher = task("high", progressState = order[i + 1], following = false, progressAt = "2026-12-01T00:00:00Z")
            assertEquals("high", primaryConfirmedTaskProgress(listOf(lower, higher))?.id)
        }

        // Tier 3: following == true beats following == false.
        val tier3 = primaryConfirmedTaskProgress(
            listOf(
                task("not-following", progressState = "working", following = false, progressAt = "2026-12-07T12:00:00Z"),
                task("following", progressState = "working", following = true, progressAt = "2026-12-01T00:00:00Z"),
            ),
        )
        assertEquals("following", tier3?.id)

        // Tier 4: newer progress_at beats older / absent.
        val tier4 = primaryConfirmedTaskProgress(
            listOf(
                task("missing-at", progressState = "working", following = true, progressAt = null),
                task("older", progressState = "working", following = true, progressAt = "2026-12-06T00:00:00Z"),
                task("newer", progressState = "working", following = true, progressAt = "2026-12-07T00:00:00Z"),
            ),
        )
        assertEquals("newer", tier4?.id)

        // Tier 5: exact tie preserves original input order.
        val tier5 = primaryConfirmedTaskProgress(
            listOf(
                task("first", progressState = "working", following = true, progressAt = "2026-12-07T00:00:00Z"),
                task("second", progressState = "working", following = true, progressAt = "2026-12-07T00:00:00Z"),
            ),
        )
        assertEquals("first", tier5?.id)
    }

    @Test fun leaderSessionTargetValidationRejectsTraversalAndControlCharacters() {
        val valid = resolveLeaderSessionTarget(task("t1", leaderMachineId = " mac-1 ", leaderSessionId = " sess-1 "))
        assertEquals(LeaderSessionTarget("mac-1", "sess-1"), valid)

        val invalidCases = listOf(
            "" to "sess-1",
            "mac-1" to "   ",
            "." to "sess-1",
            ".." to "sess-1",
            "mac-1" to ".",
            "mac-1" to "..",
            "mac\n1" to "sess-1",
            "mac-1" to "sess\t1",
            "mac-1" to "sess\u0000",
            "mac-1" to "sess\u007F",
        )
        for ((m, s) in invalidCases) {
            assertNull("Expected invalid ($m, $s)", resolveLeaderSessionTarget(task("bad", leaderMachineId = m, leaderSessionId = s)))
        }
    }

    @Test fun governanceGatesAreFailClosedAndRespectEntityBindingConstraint() {
        val roster = ManagerRoster(
            managers = listOf(
                HubManager(id = "assistant", online = true, isDefault = true, tasksInboxV1 = true),
                HubManager(id = "offline", online = false, tasksInboxV1 = true),
                HubManager(id = "older", online = true, tasksInboxV1 = false),
            ),
            defaultId = "assistant",
        )
        assertTrue(supportsTasksInbox(emptySet(), roster, null))
        assertFalse(supportsTasksInbox(setOf(CAPABILITY_TASKS_INBOX), roster, "offline"))
        assertFalse(supportsTasksInbox(setOf(CAPABILITY_TASKS_INBOX), roster, "older"))
        assertTrue(supportsTasksInbox(setOf(CAPABILITY_TASKS_INBOX), null, null))
        assertFalse(supportsTasksInbox(emptySet(), null, null))

        // Fail-closed viewerRole and readOnly gating.
        assertTrue(canGovernInboxTaskLinks(tasksInboxAvailable = true, viewerRole = "full", readOnly = false))
        assertFalse(canGovernInboxTaskLinks(tasksInboxAvailable = false, viewerRole = "full", readOnly = false))
        assertFalse(canGovernInboxTaskLinks(tasksInboxAvailable = true, viewerRole = null, readOnly = false))
        assertFalse(canGovernInboxTaskLinks(tasksInboxAvailable = true, viewerRole = "readonly", readOnly = false))
        assertFalse(canGovernInboxTaskLinks(tasksInboxAvailable = true, viewerRole = "full", readOnly = true))

        // Entity link without binding_id permits neither unlink nor stop following.
        val entityNoBinding = inboxTaskLinkGovernance(task("e1", via = "entity", bindingId = " "), canGovern = true)
        assertFalse(entityNoBinding.canUnlink)
        assertFalse(entityNoBinding.canStopFollowing)
        assertFalse(entityNoBinding.canConfirm)
        assertFalse(entityNoBinding.canDismiss)
        assertFalse(entityNoBinding.hasAnyAction)

        // Entity link with binding_id permits stop following only.
        val entityWithBinding = inboxTaskLinkGovernance(task("e2", via = "entity", bindingId = "b-1"), canGovern = true)
        assertTrue(entityWithBinding.canStopFollowing)
        assertFalse(entityWithBinding.canUnlink)

        // Suggested link permits confirm + dismiss; confirmed non-entity permits unlink.
        val suggested = inboxTaskLinkGovernance(task("s1", via = "link", linkState = "suggested"), canGovern = true)
        assertTrue(suggested.canConfirm)
        assertTrue(suggested.canDismiss)
        assertFalse(suggested.canUnlink)

        val confirmed = inboxTaskLinkGovernance(task("c1", via = "link", linkState = "confirmed"), canGovern = true)
        assertTrue(confirmed.canUnlink)
        assertFalse(confirmed.canConfirm)
        assertFalse(confirmed.canStopFollowing)
    }

    @Test fun doneWaitingThreadStateAndFollowTargetMatchContract() {
        assertTrue(isInboxItemDone("2026-12-07T00:00:00Z", null))
        assertTrue(isInboxItemDone(null, "done_superseded"))
        assertTrue(isInboxItemDone(null, "done_aged_out"))
        assertFalse(isInboxItemDone(null, "waiting"))

        // Waiting strictly gated: done or non-waiting `now` never renders stale follow.
        assertTrue(isInboxItemWaiting(isDone = false, now = "waiting", hasSuggestion = false, handlingState = "looking"))
        assertFalse(isInboxItemWaiting(isDone = true, now = "waiting", hasSuggestion = false, handlingState = "waiting"))
        assertFalse(isInboxItemWaiting(isDone = false, now = "confirm_reply", hasSuggestion = true, handlingState = "waiting"))
        assertFalse(isInboxItemWaiting(isDone = false, now = "needs_you", hasSuggestion = false, handlingState = "waiting"))
        assertTrue(isInboxItemWaiting(isDone = false, now = null, hasSuggestion = false, handlingState = "waiting"))
        assertFalse(isInboxItemWaiting(isDone = false, now = null, hasSuggestion = true, handlingState = "waiting"))

        assertEquals(InboxTerminalThreadState.Merged, terminalThreadState("MERGED"))
        assertEquals(InboxTerminalThreadState.Closed, terminalThreadState("closed"))
        assertNull(terminalThreadState("open"))
        assertNull(terminalThreadState("unknown"))

        val linked = listOf(task("t-9", title = "Deploy PR #9"))
        assertEquals(
            InboxFollowTarget.Task("t-9", "Deploy PR #9"),
            resolveInboxFollowTarget(InboxFollow(targetKind = "task", taskId = "t-9", who = "Fallback"), linked),
        )
        assertEquals(
            InboxFollowTarget.ExternalEntity("github:org/repo#9", "PR #9"),
            resolveInboxFollowTarget(InboxFollow(targetKind = "external_entity", externalRef = "github:org/repo#9", who = "PR #9"), linked),
        )
        assertNull(resolveInboxFollowTarget(InboxFollow(targetKind = "task", taskId = " "), linked))
        assertNull(resolveInboxFollowTarget(InboxFollow(targetKind = "external_entity", externalRef = ""), linked))
        assertNull(resolveInboxFollowTarget(InboxFollow(targetKind = "counterparty", who = "Alex"), linked))

        assertTrue("task_not_found" in ServerWordedRefusalCodes)
        assertTrue("inbox_item_not_found" in ServerWordedRefusalCodes)
        assertTrue("inbox_item_changed" in ServerWordedRefusalCodes)
        assertTrue("tasks_contracts_unavailable" in ServerWordedRefusalCodes)
    }
}
