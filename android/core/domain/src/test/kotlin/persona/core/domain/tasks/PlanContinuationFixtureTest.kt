package persona.core.domain.tasks

import java.io.File
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.AgentState
import persona.core.contracts.FeedItem
import persona.core.contracts.PlanTask
import persona.core.contracts.Session
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.domain.lines.ChatLine

/** Replays spec/fixtures/plan-continuation/cases.json through the lines and cards an Assistant chat draws. */
class PlanContinuationFixtureTest {
    private val root = System.getProperty("persona.repo.root")?.let(::File)
        ?: generateSequence(File(".").canonicalFile) { it.parentFile }
            .first { File(it, "spec/fixtures/plan-continuation").isDirectory }
    private val json = Json { ignoreUnknownKeys = true }
    private val fixture = json.parseToJsonElement(File(root, "spec/fixtures/plan-continuation/cases.json").readText()).jsonObject
    private val conversation = fixture.getValue("conversation").jsonPrimitive.content

    private data class Card(val todo: String?, val agent: String?, val superseded: Boolean, val state: String?)

    private fun JsonElement.text(): String? = takeUnless { it is JsonNull }?.jsonPrimitive?.content

    private fun expected(card: JsonObject) = Card(
        card.getValue("todo").text(),
        card.getValue("agent").text(),
        card["superseded"]?.jsonPrimitive?.boolean ?: false,
        card["state"]?.text(),
    )

    /** The list is in and as new as any plan's write, so a to-do it lacks is settled as missing. */
    private val current = HandoffTodoSync(loaded = true, syncedWriteSeq = Long.MAX_VALUE, legacyRefetchDone = true,
        legacyElapsedMs = HANDOFF_TODO_LEGACY_GRACE_MS)

    /** [older]: the list has a history cursor, so a missing to-do's card keeps its link. */
    private fun drawn(plans: List<TaskPlan>, todos: List<Todo>, older: Boolean = false): Map<String, List<Card>> {
        val byId = plans.associateBy { it.id }
        val feed = plans.filter { it.conversation == conversation }
            .map { FeedItem("line-${it.id}", conversation, it.createdAt, "plan", it.id) }
        val hints = AssistantTaskCards.lines(emptyList(), feed, byId, todos, inline = true).filterIsInstance<ChatLine.Extra>()
            .mapNotNull { line -> (line.payload as? DispatchHint)?.let { line.id.removePrefix("dispatch-") to it.tasks } }.toMap()
        return feed.associate { item ->
            item.ref!! to hints[item.ref].orEmpty().flatMap { task ->
                taskHandoffs(todos.firstOrNull { it.id == task.todoId }, PlannedHandoff(
                    key = task.key!!, title = task.title, error = task.error, todoId = task.todoId,
                    todoWriteSeq = task.todoWriteSeq, tenure = task.tenure, successor = task.successor,
                ), feedWake(task.wake), byId, hasOlderTodos = older, sync = current)
            }.map { card ->
                Card(card.todoId ?: card.missingTodoId, card.sessionId, card.superseded, when {
                    card.sessionId != null -> null
                    card.failure != null -> "failed"
                    card.closedUnstarted -> "closed"
                    card.ended -> "missing"
                    else -> "starting"
                })
            }
        }
    }

    @Test fun sharedCases() {
        for (entry in fixture.getValue("cases").jsonArray) {
            val case = entry.jsonObject
            val plans = json.decodeFromJsonElement<List<TaskPlan>>(case.getValue("plans"))
            val todos = json.decodeFromJsonElement<List<Todo>>(case.getValue("todos"))
            val expected = case.getValue("expected").jsonObject.mapValues { (_, cards) -> cards.jsonArray.map { expected(it.jsonObject) } }
            for (older in listOf(false, true)) {
                assertEquals("${case.getValue("name").jsonPrimitive.content}, older=$older", expected, drawn(plans, todos, older))
            }
        }
    }

    /** The ids a cleared link is found by come from the hub only: an edited Start never sends them back. */
    @Test fun theKeptIdsAreNotSentBack() {
        val task = json.decodeFromString<PlanTask>("""{"title":"t","continues":"a","reuse_todo":"a","reserved_todo_id":"a"}""")
        assertEquals(listOf("a", "a", "a"), listOf(task.continues, task.reuseTodo, task.reservedTodoId))
        val sent = json.parseToJsonElement(json.encodeToString(PlanTask.serializer(), task)).jsonObject
        for (key in listOf("continues", "reuse_todo", "reserved_todo_id")) assertNull(key, sent[key]?.text())
    }

    /**
     * From launch to cancelled and off the list, for a to-do another conversation took over: this feed never gets that
     * plan, and the card is starting only before its to-do is named.
     */
    @Test fun aPlanTakenOverFromAnotherConversationIsNeverStartingAgain() {
        fun hour(h: Int, m: Int = 0) = "2026-11-10T%02d:%02d:00Z".format(h, m)
        val mark = 1_794_297_660_000
        fun plan(todoId: String?, seq: Long?) =
            TaskPlan("a", conversation, listOf(PlanTask("t", todoId = todoId, todoWriteSeq = seq, reservedTodoId = "t")), "started", hour(8))
        fun todo(vararg agents: TodoAgent, doneAt: String? = null) =
            Todo("t", "t", origin = conversation, planId = "a", agents = agents.toList(), doneAt = doneAt, cancelledAt = doneAt)
        fun card(plan: TaskPlan, todo: Todo?, older: Boolean = false): AgentHandoff {
            val line = FeedItem("line", conversation, plan.createdAt, "plan", plan.id)
            val task = AssistantTaskCards.lines(emptyList(), listOf(line), mapOf("a" to plan), listOfNotNull(todo), inline = true)
                .filterIsInstance<ChatLine.Extra>().mapNotNull { it.payload as? DispatchHint }.single().tasks.single()
            return taskHandoffs(todo, PlannedHandoff(key = task.key!!, title = task.title, todoId = task.todoId, todoWriteSeq = task.todoWriteSeq,
                tenure = task.tenure, successor = task.successor), feedWake(task.wake), mapOf("a" to plan), hasOlderTodos = older,
                sync = HandoffTodoSync(loaded = true, syncedWriteSeq = mark)).single()
        }
        fun session(state: String) = json.decodeFromString<Session>(
            """{"machine_id":"m","session_id":"first","state":"$state","status":"working"}""")
        val first = TodoAgent("m", "first", linkedAt = hour(8, 1))
        val letGo = first.copy(releasedAt = hour(12))
        val third = TodoAgent("m", "third", linkedAt = hour(12, 1))

        // launching: started, its to-do not made yet, so no mark
        val launching = card(plan(null, null), null)
        assertEquals(listOf(null, false), listOf(launching.missingTodoId, launching.ended))
        // running: the to-do's own state
        val running = card(plan("t", mark), todo(first))
        assertEquals("first" to false, running.sessionId to running.superseded)
        // taken over, then cancelled there: only its own Agent, done whatever that Agent does on another task
        val taken = plan(null, mark)
        for (held in listOf(todo(third, letGo), todo(third.copy(releasedAt = hour(13)), letGo, doneAt = hour(13)))) {
            val card = card(taken, held)
            assertEquals("first" to true, card.sessionId to card.superseded)
            for (state in listOf("working", "needs_you", "idle")) assertNull(card.earlierAgentState(session(state), closed = held.doneAt != null))
        }
        // it started no Agent: the task's newest one, with the to-do's state
        val bare = card(taken, todo(third))
        assertEquals("third" to false, bare.sessionId to bare.superseded)
        // reopened after enough later tasks closed: the list no longer has the row. With a history cursor the card keeps its
        // link, and still does not say the task closed before an Agent started
        for (older in listOf(false, true)) {
            val gone = card(taken, null, older)
            assertEquals(listOf("t", true, false), listOf(gone.missingTodoId, gone.ended, gone.closedUnstarted))
            assertEquals("t".takeIf { older }, gone.todoId)
        }
    }

    /** Before the takeover lets the Agent go, an earlier card still says when that Agent needs its owner. */
    @Test fun anEarlierPlansCardReportsOnlyItsOwnAgent() {
        fun session(state: String) = json.decodeFromString<Session>("""{"machine_id":"m","session_id":"s","state":"$state"}""")
        val card = AgentHandoff("k", "t", HandoffWake.Created, "m", "s", superseded = true)
        assertEquals(AgentState.Working, card.earlierAgentState(session("working"), closed = false))
        assertEquals(AgentState.NeedsYou, card.earlierAgentState(session("needs_you"), closed = false))
        for (state in listOf("idle", "unread", "offline")) assertNull(card.earlierAgentState(session(state), closed = false))
        assertNull(card.earlierAgentState(session("working"), closed = true))
        assertNull(card.earlierAgentState(null, closed = false))
    }

    /** An Agent the first plan failed to start is not why the plan that carried the to-do on has none yet. */
    @Test fun anEarlierPlansFailedStartIsNotTheNextOnes() {
        val failed = json.decodeFromString<Todo>("""{"id":"t","title":"t","plan_id":"a","agents":[
            {"machine_id":"m","session_id":"s","start_error":"offline","linked_at":"2026-11-10T08:01:00Z"}]}""")
        val plans = listOf(
            TaskPlan("a", conversation, listOf(PlanTask("t", reservedTodoId = "t")), "started", "2026-11-10T08:00:00Z"),
            TaskPlan("b", conversation, listOf(PlanTask("t", continues = "t", todoId = "t")), "started", "2026-11-10T09:00:00Z"),
        )
        assertEquals(mapOf("a" to emptyList(), "b" to listOf(Card("t", null, false, "starting"))), drawn(plans, listOf(failed)))
    }
}
