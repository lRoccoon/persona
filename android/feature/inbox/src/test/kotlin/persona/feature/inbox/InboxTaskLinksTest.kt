package persona.feature.inbox

import android.content.Context
import android.content.res.Configuration
import android.content.res.Resources
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.test.core.app.ApplicationProvider
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import persona.core.contracts.InboxEventFields
import persona.core.contracts.InboxFollow
import persona.core.contracts.InboxHandling
import persona.core.contracts.InboxLinkedTask
import persona.core.designsystem.AppStyle
import persona.core.designsystem.InboxNowIcon
import persona.core.designsystem.InlineTone
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.inboxNowIcon
import persona.core.designsystem.operationFeedback
import persona.core.domain.inbox.InboxFollowTarget
import persona.core.domain.inbox.InboxItem
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.inbox.InboxRecord
import persona.core.navigation.RouteSource
import java.time.Instant
import java.time.ZoneOffset
import java.util.Locale

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class InboxTaskLinksTest {
    @get:Rule val composeRule = createComposeRule()
    private val clock = Instant.parse("2026-01-01T12:00:00Z")
    private val zone = ZoneOffset.UTC

    private fun resourcesFor(locale: Locale): Resources {
        val context = ApplicationProvider.getApplicationContext<Context>()
        val config = Configuration(context.resources.configuration).apply {
            setLocale(locale)
            setLayoutDirection(locale)
        }
        return context.createConfigurationContext(config).resources
    }

    @Test fun formatsNewNowKeysAndStructuredFollowTargetsAcrossAllThreeLocales() {
        val locales = listOf(
            "en" to Locale.ENGLISH,
            "zh" to Locale.SIMPLIFIED_CHINESE,
            "ja" to Locale.JAPANESE,
        )
        for ((tag, locale) in locales) {
            val res = resourcesFor(locale)
            assertTrue(tag, inboxNowText(InboxEventFields(now = "confirm_handoff"), res, locale, clock, zone)!!.isNotBlank())
            assertTrue(tag, inboxNowText(InboxEventFields(now = "confirm_todo"), res, locale, clock, zone)!!.isNotBlank())
            assertTrue(tag, inboxNowText(InboxEventFields(now = "done_aged_out"), res, locale, clock, zone)!!.isNotBlank())
            assertTrue(tag, inboxNowText(InboxEventFields(now = "done_superseded"), res, locale, clock, zone)!!.isNotBlank())

            // Task follow without check_at avoids consecutive colons.
            val taskEvent = InboxEventFields(
                now = "waiting",
                follow = InboxFollow(targetKind = "task", taskId = "t1", next = "Verify rollout"),
                linkedTasks = listOf(InboxLinkedTask(id = "t1", title = "Release v2")),
            )
            val taskText = inboxNowText(taskEvent, res, locale, clock, zone)!!
            assertTrue(tag, "Release v2" in taskText)
            assertTrue(tag, " · Verify rollout" in taskText)

            // External entity follow with check_at includes fallback check + next.
            val extEvent = InboxEventFields(
                now = "waiting",
                follow = InboxFollow(
                    targetKind = "external_entity",
                    externalRef = "github:org/repo#42",
                    who = "PR #42",
                    checkAt = "2026-01-02T09:00:00Z",
                    next = "Check CI",
                ),
            )
            val extText = inboxNowText(extEvent, res, locale, clock, zone)!!
            assertTrue(tag, "PR #42" in extText)
            assertTrue(tag, "09:00" in extText)
            assertTrue(tag, "Check CI" in extText)
        }
        assertEquals(Status.NeedsYou, inboxNowStatus("confirm_handoff"))
        assertEquals(Status.NeedsYou, inboxNowStatus("confirm_todo"))
        assertEquals(Status.Idle, inboxNowStatus("done_aged_out"))
        assertEquals(InboxNowIcon(InlineTone.Caution, null), inboxNowIcon("confirm_handoff"))
        assertEquals(InboxNowIcon(InlineTone.Caution, null), inboxNowIcon("confirm_todo"))
    }

    @Test fun rowTaskProgressHidesSuggestedDoneDuplicatesAndWaitingOnTask() {
        val res = resourcesFor(Locale.ENGLISH)
        val confirmed = InboxLinkedTask(
            id = "t1",
            title = "Ship feature",
            phase = "active",
            via = "link",
            linkState = "confirmed",
            progressState = "working",
            statusLine = "Working · Running integration tests",
        )
        val suggested = confirmed.copy(id = "t2", linkState = "suggested", statusLine = "Suggested line")
        val base = InboxRecord(
            InboxItem("item-1"),
            event = InboxEventFields(now = "needs_you", linkedTasks = listOf(suggested, confirmed)),
        )

        // Open item selects confirmed task, never suggested.
        assertEquals("t1", inboxRowTaskProgress(base, done = false, nowText = "Needs you")?.id)
        // Optimistic done hides task progress.
        assertNull(inboxRowTaskProgress(base, done = true, nowText = null))
        // Terminal done_* hides task progress.
        assertNull(
            inboxRowTaskProgress(
                base.copy(event = base.event.copy(now = "done_superseded")),
                done = false,
                nowText = null,
            ),
        )
        // Deduplicates when statusLine equals rendered nowText.
        assertNull(inboxRowTaskProgress(base, done = false, nowText = "Working · Running integration tests"))
        // Deduplicates when active waiting-on-task follow line is shown.
        val waitingOnTask = base.copy(
            event = base.event.copy(
                now = "waiting",
                follow = InboxFollow(targetKind = "task", taskId = "t1"),
            ),
        )
        assertNull(inboxRowTaskProgress(waitingOnTask, done = false, nowText = "Waiting on task: Ship feature"))

        // N-1 hub (`now == null`, `handling.state == "waiting"`, `follow.targetKind == "task"`):
        // the list row does NOT render a waiting-on-task `nowText`, so task progress MUST stay visible!
        val nMinusOneWaiting = base.copy(
            event = base.event.copy(
                now = null,
                handling = InboxHandling(state = "waiting"),
                follow = InboxFollow(targetKind = "task", taskId = "t1"),
            ),
        )
        assertEquals("t1", inboxRowTaskProgress(nMinusOneWaiting, done = false, nowText = null)?.id)

        // Effective done recognizes `done_aged_out` and `done_superseded` even without `done_at`,
        // while honoring an explicit optimistic toggle.
        val agedOutNoDoneAt = InboxRecord(InboxItem("item-aged"), event = InboxEventFields(now = "done_aged_out"))
        val supersededNoDoneAt = InboxRecord(InboxItem("item-sup"), event = InboxEventFields(now = "done_superseded"))
        assertTrue(inboxRecordIsDone(agedOutNoDoneAt))
        assertTrue(inboxRecordIsDone(supersededNoDoneAt))
        assertFalse(inboxRecordIsDone(agedOutNoDoneAt, optimisticDone = false))
        assertFalse(inboxRecordIsDone(base))
        assertTrue(inboxRecordIsDone(base, optimisticDone = true))

        // Non-waiting or done item never exposes stale follow target.
        assertNull(inboxActiveFollowTarget(base.copy(event = base.event.copy(follow = InboxFollow(targetKind = "task", taskId = "t1"))), done = false))
        assertNull(inboxActiveFollowTarget(waitingOnTask, done = true))
        assertEquals(InboxFollowTarget.Task("t1", "Ship feature"), inboxActiveFollowTarget(waitingOnTask, done = false))

        // Done item with stale waiting now returns null; done item with done_by=superseded surfaces superseded copy.
        assertNull(inboxNowForRow(waitingOnTask, res, Locale.ENGLISH, clock, zone, done = true))
        val supersededFallback = InboxRecord(
            InboxItem("item-2", doneAt = "2026-01-01T10:00:00Z"),
            event = InboxEventFields(doneBy = "superseded"),
        )
        assertEquals("Replaced by a newer item", inboxNowForRow(supersededFallback, res, Locale.ENGLISH, clock, zone))
    }

    @Test fun operationFeedbackPreservesTaskLinkRefusalMessagesVerbatimAndLeaderRouteKeepsInboxSource() {
        val res = resourcesFor(Locale.ENGLISH)
        val cases = listOf(
            Triple(404, "task_not_found", "Task no longer exists"),
            Triple(404, "inbox_item_not_found", "Inbox item not found"),
            Triple(409, "inbox_item_changed", "Inbox link changed concurrently"),
            Triple(409, "tasks_contracts_unavailable", "Task contracts are unavailable"),
        )
        for ((status, code, msg) in cases) {
            val failure = HubFailure(HubError.Server, message = msg, status = status, code = code)
            assertEquals(msg, operationFeedback(failure).text.resolve(res))
        }

        val route = inboxConversationRoute("mac-1", "sess-leader", "item-1")
        assertEquals("mac-1", route.machineId)
        assertEquals("sess-leader", route.sessionId)
        assertNull(route.kind)
        assertEquals(RouteSource.InboxItem("item-1"), route.source)
    }

    @Test fun activeFollowCardIgnoresSuggestedTaskLinkMetadataAndRendersConfirmedLink() {
        val target = InboxFollowTarget.Task(taskId = "task-wait", label = "Ship release")
        val suggestedTask = InboxLinkedTask(
            id = "task-wait",
            title = "Ship release",
            phase = "active",
            via = "link",
            linkState = "suggested",
            progressState = "working",
            statusLine = "Unconfirmed status",
            progressSummary = "Unconfirmed summary",
            leaderName = "Unconfirmed Leader",
        )
        val unknownStateTask = suggestedTask.copy(linkState = "pending_future")
        val confirmedTask = suggestedTask.copy(
            linkState = "confirmed",
            statusLine = "Confirmed status",
            progressSummary = "Confirmed summary",
            leaderName = "Release Lead",
        )

        fun recordWith(task: InboxLinkedTask) = InboxRecord(
            InboxItem("item-wait"),
            event = InboxEventFields(
                now = "waiting",
                follow = InboxFollow(targetKind = "task", taskId = "task-wait"),
                linkedTasks = listOf(task),
            ),
        )

        // Pure helper excludes suggested and unknown non-confirmed links, accepts confirmed.
        assertNull(activeFollowConfirmedTask(recordWith(suggestedTask), target))
        assertNull(activeFollowConfirmedTask(recordWith(unknownStateTask), target))
        assertEquals("task-wait", activeFollowConfirmedTask(recordWith(confirmedTask), target)?.id)

        // Compose UI: suggested link matching follow.task_id must NOT leak statusLine, progressSummary, or leaderName.
        val shownRecord = mutableStateOf(recordWith(suggestedTask))
        composeRule.setContent {
            CompositionLocalProvider(
                LocalInboxClock provides { clock },
                LocalInboxZone provides zone,
            ) {
                PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                    InboxActiveFollowCard(
                        record = shownRecord.value,
                        target = target,
                        stateLineShowsWaiting = true,
                        onOpenTask = {},
                    )
                }
            }
        }
        composeRule.onNodeWithText("Ship release").assertExists()
        composeRule.onAllNodesWithText("Unconfirmed status").assertCountEquals(0)
        composeRule.onAllNodesWithText("Unconfirmed summary").assertCountEquals(0)
        composeRule.onAllNodesWithText("Unconfirmed Leader").assertCountEquals(0)

        // Even when statusLine is absent, progressSummary on a suggested link must still NOT render.
        shownRecord.value = recordWith(suggestedTask.copy(statusLine = null))
        composeRule.waitForIdle()
        composeRule.onAllNodesWithText("Unconfirmed summary").assertCountEquals(0)
        composeRule.onAllNodesWithText("Unconfirmed Leader").assertCountEquals(0)

        // Confirmed link matching follow.task_id renders statusLine and leaderName normally.
        shownRecord.value = recordWith(confirmedTask)
        composeRule.waitForIdle()
        composeRule.onNodeWithText("Confirmed status").assertExists()
        composeRule.onNodeWithText("Release Lead").assertExists()
    }
}
