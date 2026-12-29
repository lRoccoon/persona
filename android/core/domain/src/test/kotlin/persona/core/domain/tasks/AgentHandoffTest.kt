package persona.core.domain.tasks

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.PlanTask
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent

/** One card per Agent a dispatch started or a task took over (#5110, the web's taskHandoffs). */
class AgentHandoffTest {
    private val at = "2026-11-10T08:00:00Z"
    private fun agent(id: String, title: String = id, linkedAt: String = at, error: String? = null) =
        TodoAgent("computer", id, linkedAt = linkedAt, title = title, startError = error)
    private fun todo(id: String = "task", title: String = "Example task", agents: List<TodoAgent> = emptyList(), doneAt: String? = null, startError: String? = null) =
        Todo(id, title, origin = "main", createdAt = at, doneAt = doneAt, startError = startError, agents = agents)

    @Test fun aTaskWithAnAgentIsOneNewCard() {
        val cards = taskHandoffs(todo(agents = listOf(agent("agent", "Example Agent"))), null, HandoffWake.Created, emptyMap())
        assertEquals(1, cards.size)
        assertEquals("computer/agent", cards[0].key)
        assertEquals("Example Agent", cards[0].agentTitle)
        assertEquals(HandoffWake.Created, cards[0].wake)
        assertEquals("task", cards[0].todoId)
    }

    @Test fun wakeActiveAndResumedStayOnTheCard() {
        assertEquals(HandoffWake.Active, feedWake("active"))
        assertEquals(HandoffWake.Resumed, feedWake("resumed"))
        assertEquals(HandoffWake.Created, feedWake(null))
        assertEquals(HandoffWake.Created, feedWake("created"))
        val active = taskHandoffs(todo(agents = listOf(agent("agent"))), null, feedWake("active"), emptyMap())
        assertEquals(HandoffWake.Active, active.single().wake)
    }

    @Test fun anAgentLinkedLaterIsNotOnThisHandoff() {
        val later = agent("next", "Next Agent", linkedAt = "2026-11-10T09:00:00Z")
        val cards = taskHandoffs(todo(agents = listOf(agent("agent"), later)), null, HandoffWake.Active, emptyMap())
        assertEquals(listOf("computer/agent"), cards.map { it.key })
    }

    @Test fun agentsLinkedTogetherAreBothCards() {
        val second = agent("next", linkedAt = "2026-11-10T08:01:00Z")
        val cards = taskHandoffs(todo(agents = listOf(agent("agent"), second)), null, HandoffWake.Created, emptyMap())
        assertEquals(listOf("computer/agent", "computer/next"), cards.map { it.key })
    }

    @Test fun beforeAnAgentIsUpTheCardIsTheTask() {
        val cards = taskHandoffs(todo(), PlannedHandoff("task-event", "Example task", todoId = "task"), HandoffWake.Created, emptyMap())
        assertEquals("todo:task", cards.single().key)
        assertEquals("Example task", cards.single().title)
        assertNull(cards.single().sessionId)
        assertEquals(false, cards.single().ended)
        assertEquals("task", cards.single().todoId)
    }

    @Test fun theBindingSurvivesLinkingAndKeepsTheReportedAgentSeparate() {
        val binding = HandoffBinding("Review", "codex", "codex")
        val planned = PlannedHandoff("plan/0", "Example task", todoId = "task", binding = binding)
        val waiting = taskHandoffs(todo(), planned, HandoffWake.Created, emptyMap()).single()
        assertEquals(binding, waiting.binding)
        assertNull(waiting.reportedAgent)
        assertNull(waiting.sessionId)

        val linked = taskHandoffs(todo(agents = listOf(agent("agent").copy(agent = "claude"))),
            planned, HandoffWake.Created, emptyMap()).single()
        assertEquals(binding, linked.binding)
        assertEquals("claude", linked.reportedAgent)
        assertEquals("agent", linked.sessionId)
    }

    @Test fun aTaskThatDidNotStartSaysWhyAndOneRemovedSinceIsGone() {
        val plan = TaskPlan("plan", "main", listOf(
            PlanTask("Broken task", todoId = "broken"),
            PlanTask("Removed task", todoId = "removed"),
        ), "started", at)
        val broken = taskHandoffs(
            todo("broken", "Broken task", doneAt = at, startError = "launcher missing"),
            PlannedHandoff("plan/0", "Broken task", todoId = "broken"),
            HandoffWake.Created, mapOf(plan.id to plan),
        )
        assertEquals("launcher missing", broken.single().failure)
        assertEquals(false, broken.single().ended)
        val removed = taskHandoffs(null, PlannedHandoff("plan/1", "Removed task", todoId = "removed"), HandoffWake.Created, mapOf(plan.id to plan), loaded = true,
            sync = HandoffTodoSync(loaded = true, legacyRefetchDone = true, legacyElapsedMs = HANDOFF_TODO_LEGACY_GRACE_MS))
        assertEquals(true, removed.single().ended)
        assertNull(removed.single().todoId)
        assertEquals("Removed task", removed.single().title)
        val loading = taskHandoffs(null, PlannedHandoff("plan/1", "Removed task", todoId = "removed"), HandoffWake.Created, emptyMap(), loaded = false)
        assertEquals(false, loading.single().ended)
    }

    @Test fun aFailedStartOnTheAgentRowIsTheReason() {
        val cards = taskHandoffs(todo(agents = listOf(agent("agent", error = "no launcher"))), null, HandoffWake.Created, emptyMap())
        assertEquals("no launcher", cards.single().failure)
        assertNull(cards.single().sessionId)
    }

    @Test fun aTaskOutsideTheWindowStillHasAReachableDetail() {
        val planned = PlannedHandoff("older", "Older task", todoId = "older")
        val cards = taskHandoffs(null, planned, HandoffWake.Created, emptyMap(), hasOlderTodos = true)
        assertEquals("older", cards.single().todoId)
        // read again and still not listed: the link stays, and the card cannot say how the task ended
        val settled = taskHandoffs(null, planned, HandoffWake.Created, emptyMap(), hasOlderTodos = true,
            sync = HandoffTodoSync(loaded = true, legacyRefetchDone = true, legacyElapsedMs = HANDOFF_TODO_LEGACY_GRACE_MS)).single()
        assertEquals("older", settled.todoId)
        assertEquals(listOf(true, false), listOf(settled.ended, settled.closedUnstarted))
    }

    @Test fun aClosedTaskWithNoAgentSaysItEnded() {
        val cards = taskHandoffs(todo(doneAt = at), null, HandoffWake.Created, emptyMap())
        assertEquals(true, cards.single().ended)
        assertEquals(true, cards.single().closedUnstarted)
        assertEquals("task", cards.single().todoId)
    }

    @Test fun theCurrentTodoCanClearAPlanPrerequisiteWait() {
        val planned = PlannedHandoff("plan/0", "Send report", todoId = "task",
            prerequisiteWait = PrerequisiteWait(listOf("Write report")))
        val pending = taskHandoffs(null, planned, HandoffWake.Created, emptyMap(), loaded = false).single()
        assertEquals(listOf("Write report"), pending.prerequisiteWait?.titles)

        val current = todo().copy(prerequisites = emptyList())
        val cleared = taskHandoffs(current, planned, HandoffWake.Created, emptyMap()).single()
        assertNull(cleared.prerequisiteWait)
    }

    @Test fun olderHubsUseLoadedOpenPrerequisitesAndKeepUnknownBlockersUnnamed() {
        val oldTask = todo().copy(after = listOf("open", "complete"), prerequisiteBlockers = listOf("unloaded"))
        val open = todo("open", "Write report")
        val complete = todo("complete", "Read notes", doneAt = at)
        assertEquals(listOf("Write report"), oldTask.prerequisiteWait(mapOf(open.id to open, complete.id to complete))?.titles)
        assertEquals(emptyList<String>(), oldTask.prerequisiteWait(mapOf(complete.id to complete))?.titles)
        assertNull(oldTask.copy(prerequisiteBlockers = null).prerequisiteWait(mapOf(open.id to open.copy(doneAt = at))))
    }

    @Test fun aShortIdKeepsALongOneToCindyShape() {
        assertEquals("0f3c2a91…7ed0", shortSessionId("0f3c2a91-5d7e-4b8a-9c11-2e4f6a8b7ed0"))
        assertEquals("short-id", shortSessionId("short-id"))
    }
}
