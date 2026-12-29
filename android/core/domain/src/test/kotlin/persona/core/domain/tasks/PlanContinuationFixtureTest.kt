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
import persona.core.contracts.FeedItem
import persona.core.contracts.PlanTask
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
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

    private fun drawn(plans: List<TaskPlan>, todos: List<Todo>): Map<String, List<Card>> {
        val byId = plans.associateBy { it.id }
        val feed = plans.filter { it.conversation == conversation }
            .map { FeedItem("line-${it.id}", conversation, it.createdAt, "plan", it.id) }
        val hints = AssistantTaskCards.lines(emptyList(), feed, byId, todos, inline = true).filterIsInstance<ChatLine.Extra>()
            .mapNotNull { line -> (line.payload as? DispatchHint)?.let { line.id.removePrefix("dispatch-") to it.tasks } }.toMap()
        return feed.associate { item ->
            item.ref!! to hints[item.ref].orEmpty().flatMap { task ->
                taskHandoffs(todos.firstOrNull { it.id == task.todoId }, PlannedHandoff(
                    key = task.key!!, title = task.title, error = task.error, todoId = task.todoId,
                    tenure = task.tenure, successor = task.successor,
                ), feedWake(task.wake), byId)
            }.map { card ->
                Card(card.todoId ?: card.missingTodoId, card.sessionId, card.superseded, when {
                    card.sessionId != null -> null
                    card.failure != null -> "failed"
                    card.missingTodoId != null -> "missing"
                    card.ended -> "closed"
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
            assertEquals(case.getValue("name").jsonPrimitive.content, expected, drawn(plans, todos))
        }
    }

    /** The ids a cleared link is found by come from the hub only: an edited Start never sends them back. */
    @Test fun theKeptIdsAreNotSentBack() {
        val task = json.decodeFromString<PlanTask>("""{"title":"t","continues":"a","reuse_todo":"a","reserved_todo_id":"a"}""")
        assertEquals(listOf("a", "a", "a"), listOf(task.continues, task.reuseTodo, task.reservedTodoId))
        val sent = json.parseToJsonElement(json.encodeToString(PlanTask.serializer(), task)).jsonObject
        for (key in listOf("continues", "reuse_todo", "reserved_todo_id")) assertNull(key, sent[key]?.text())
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
