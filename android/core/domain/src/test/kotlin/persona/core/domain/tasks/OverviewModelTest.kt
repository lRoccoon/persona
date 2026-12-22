package persona.core.domain.tasks

import java.time.Instant
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Session
import persona.core.contracts.Supervision
import persona.core.contracts.TaskReview
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.TodoAsk
import persona.core.contracts.generated.OwnerAsk
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoStepCount
import persona.core.contracts.generated.TodoSummary
import persona.core.domain.inbox.InboxItem
import persona.core.domain.sort.AgentPreferences

class OverviewModelTest {

    @Test fun greetingBucketsCoverWholeDay() {
        assertEquals(OverviewGreetingBucket.LateNight, overviewGreetingBucket(2))
        assertEquals(OverviewGreetingBucket.Morning, overviewGreetingBucket(8))
        assertEquals(OverviewGreetingBucket.Noon, overviewGreetingBucket(12))
        assertEquals(OverviewGreetingBucket.Afternoon, overviewGreetingBucket(15))
        assertEquals(OverviewGreetingBucket.Evening, overviewGreetingBucket(21))
    }

    @Test fun needsYouDecisionsFilterSortAndGateQuickPick() {
        val quickTodo = Todo(
            id = "t-quick",
            title = "Pick deployment strategy",
            origin = "dir-1",
            supervision = Supervision(supervisor = "dir-1", state = "needs_user"),
            ask = TodoAsk(
                outcome = "decide",
                verdict = "needs_user",
                askedAt = "2026-12-03T08:00:00Z",
                question = "Blue-green or canary?",
                recommend = "Canary",
                options = listOf(
                    TodoDecisionOption(label = "Canary"),
                    TodoDecisionOption(label = "Blue-green"),
                ),
            ),
            view = TodoSummary(section = TodoListSection.NeedsYou, reason = TodoReason.OwnerDecides),
        )
        val riskyTodo = Todo(
            id = "t-risky",
            title = "Drop legacy table",
            supervision = Supervision(supervisor = "dir-2", state = "needs_user"),
            ask = TodoAsk(
                outcome = "decide",
                verdict = "needs_user",
                askedAt = "2026-12-03T07:00:00Z",
                question = "Confirm permanent deletion",
                whyOwner = "irreversible",
                options = listOf(TodoDecisionOption(label = "Delete")),
            ),
            view = TodoSummary(
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                asks = listOf(OwnerAsk(risk = "open")),
            ),
        )
        val briefingOnly = Todo(
            id = "t-brief",
            title = "Can wait for briefing",
            ask = TodoAsk(
                outcome = "decide",
                verdict = "needs_user",
                askedAt = "2026-12-03T06:00:00Z",
                forBriefing = true,
            ),
        )
        val doneTodo = Todo(
            id = "t-done",
            title = "Already finished",
            doneAt = "2026-12-03T08:30:00Z",
            supervision = Supervision(state = "needs_user"),
        )

        val decisions = overviewNeedsYouDecisions(
            todos = listOf(quickTodo, riskyTodo, briefingOnly, doneTodo),
            directionNames = mapOf("dir-1" to "Release Engineering"),
            conversationTitles = mapOf("dir-2" to "Database Cleanup"),
        )

        assertEquals(listOf("t-risky", "t-quick"), decisions.map { it.todo.id })
        assertFalse(decisions[0].canQuickPick)
        assertEquals("Database Cleanup", decisions[0].directionName)
        assertTrue(decisions[1].canQuickPick)
        val scoped = quickTodo.copy(ask = quickTodo.ask!!.copy(
            options = listOf(
                TodoDecisionOption(label = "Keep"),
                TodoDecisionOption(label = "Drop", dropsFindings = listOf("finding-1")),
            ),
        ))
        assertFalse(overviewNeedsYouDecisions(listOf(scoped)).single().canQuickPick)
        assertEquals("Release Engineering", decisions[1].directionName)
        assertEquals("Canary", decisions[1].recommend)
        assertEquals(listOf("Canary", "Blue-green"), decisions[1].options.map { it.label })
    }

    @Test fun buildsUnreadAndActiveAggregationsRespectingMutesAndQuiet() {
        val now = Instant.parse("2026-12-03T10:00:00Z").toEpochMilli()
        val unreadAgent = Session(
            machineId = "m1",
            sessionId = "s-unread",
            title = "Review PR #42",
            state = "unread",
            updatedAt = "2026-12-03T09:50:00Z",
        )
        val mutedAgent = Session(
            machineId = "m1",
            sessionId = "s-muted",
            title = "Noisy bot",
            state = "unread",
            updatedAt = "2026-12-03T09:55:00Z",
        )
        val workingAgent = Session(
            machineId = "m1",
            sessionId = "s-working",
            title = "Implement Overview",
            state = "working",
            updatedAt = "2026-12-03T09:58:00Z",
        )
        val activeTodo = Todo(
            id = "t-active",
            title = "Ship Android Overview",
            updatedAt = "2026-12-03T09:59:00Z",
            agents = listOf(TodoAgent(machineId = "m1", sessionId = "s-working")),
            view = TodoSummary(
                section = TodoListSection.Working,
                steps = TodoStepCount(done = 2, total = 5),
            ),
        )
        val justFinishedTodo = Todo(
            id = "t-finished",
            title = "Prepare release notes",
            doneAt = "2026-12-03T09:40:00Z",
            supervision = Supervision(reviews = listOf(TaskReview(at = "2026-12-03T09:40:00Z", verdict = "accepted"))),
        )
        val fyiInbox = OverviewInboxSource(
            item = InboxItem(id = "in-1", title = "Build succeeded", status = "fyi", updatedAt = "2026-12-03T09:45:00Z"),
            lark = true,
        )
        val needsYouInbox = OverviewInboxSource(
            item = InboxItem(id = "in-2", title = "Approve budget", status = "action", updatedAt = "2026-12-03T09:56:00Z"),
            lark = false,
        )

        val snapshot = buildOverviewSnapshot(
            todos = listOf(activeTodo, justFinishedTodo),
            sessions = listOf(unreadAgent, mutedAgent, workingAgent),
            inboxItems = listOf(fyiInbox, needsYouInbox),
            mutes = AgentPreferences(sessions = listOf("m1/s-muted")),
            machineNames = mapOf("m1" to "Mac Studio"),
            nowMs = now,
        )

        // Muted session and needs-you inbox item stay out of Unread; unread agent, FYI inbox, and just-finished todo appear.
        assertEquals(
            listOf("unread-agent:m1/s-unread", "unread-inbox:in-1", "unread-todo:t-finished"),
            snapshot.unread.map { it.key },
        )
        assertEquals("Mac Studio", (snapshot.unread.first() as OverviewUnreadItem.Agent).machineName)

        // Active contains working todo (with step count and bound agent) + working agent.
        assertEquals(
            listOf("active-todo:t-active", "active-agent:m1/s-working"),
            snapshot.active.map { it.key },
        )
        val todoRow = snapshot.active.first() as OverviewActiveItem.TodoActive
        assertEquals(2, todoRow.stepsDone)
        assertEquals(5, todoRow.stepsTotal)
        assertEquals("s-working", todoRow.agentKey?.sessionId)
    }
}
