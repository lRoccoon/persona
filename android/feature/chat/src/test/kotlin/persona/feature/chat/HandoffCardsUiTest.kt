package persona.feature.chat

import androidx.compose.foundation.layout.Column
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertHasClickAction
import androidx.compose.ui.test.assertHeightIsAtLeast
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onFirst
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.time.Instant
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.PlanTask
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.TaskPlan
import persona.core.contracts.TaskPrerequisite
import persona.core.contracts.generated.TodoID
import persona.core.contracts.TaskResolvedLaunch
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoHistoryCursor
import persona.core.contracts.api.TodoListSnapshot
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.lines.ChatLine
import persona.core.domain.tasks.AssistantExtra
import persona.core.domain.tasks.AssistantTaskCards
import persona.core.domain.tasks.DispatchHint
import persona.core.domain.tasks.TasksStore

/**
 * The cards the conversation draws, through [DispatchHandoffCards]: a to-do still on its way is starting, a plan's
 * task stays New, and a failed start says to open the task when its error names no known cause (#5110, #8312).
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en")
class HandoffCardsUiTest {
    @get:Rule val rule = createComposeRule()

    private class Connection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private class Api : TasksApi {
        var rows = emptyList<Todo>()
        val gate = CompletableDeferred<Unit>()
        var items = emptyList<FeedItem>()
        /** The whole list answer, for a test that needs its write mark or history cursor. */
        var snapshot: TodoListSnapshot? = null
        /** The one closed row an exact read finds outside the list. */
        var older: Todo? = null
        override suspend fun todos(): List<Todo> { gate.await(); return rows }
        override suspend fun todoList() = snapshot ?: TodoListSnapshot(todos())
        override suspend fun todo(id: String) = older?.takeIf { it.id == id }
        override suspend fun feed(conversation: String, since: String?) = FeedResponse(items)
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }

    private fun hint(lines: List<ChatLine>) =
        lines.filterIsInstance<ChatLine.Extra>().mapNotNull { it.payload as? DispatchHint }.single()

    @Test fun theCardsFollowTheStoreNotAPrebuiltList() {
        val at = "2026-11-12T10:00:00Z"
        val plan = TaskPlan("p", "main", listOf(PlanTask("Planned work", todoId = "planned")), "started", at)
        val active = FeedItem("task-planned", "main", at, "task", "planned", body = buildJsonObject { put("wake", "active") })
        val planned = hint(AssistantTaskCards.lines(emptyList(),
            listOf(FeedItem("plan", "main", at, "plan", "p"), active), mapOf("p" to plan),
            listOf(Todo("planned", "Planned work", origin = "main", planId = "p"))))
        val resumed = FeedItem("task-alone", "main", at, "task", "alone", body = buildJsonObject { put("wake", "resumed") })
        val alone = hint(AssistantTaskCards.lines(emptyList(), listOf(resumed), emptyMap(),
            listOf(Todo("alone", "Already running", origin = "main"))))
        val broken = hint(AssistantTaskCards.lines(emptyList(),
            listOf(FeedItem("task-broken", "main", at, "task", "broken")), emptyMap(),
            listOf(Todo("broken", "Broken task", origin = "main", startError = "launcher missing"))))
        val api = Api()
        val scope = CoroutineScope(Dispatchers.Unconfined)
        val store = TasksStore(api, Connection(), scope)
        store.reloadTodos()
        val host = AssistantTaskHost(store, "main", emptyList(), { it }, {}, { throw it }, {})
        rule.setContent {
            PersonaTheme {
                Column {
                    DispatchHandoffCards(planned, host)
                    DispatchHandoffCards(alone, host)
                    DispatchHandoffCards(broken, host)
                }
            }
        }
        rule.onAllNodesWithText("Starting the agent").assertCountEquals(3)
        rule.onNodeWithText("This task no longer exists").assertDoesNotExist()
        rule.onAllNodesWithText("NEW").assertCountEquals(2)
        rule.onNodeWithText("RESUMED").assertIsDisplayed()

        api.rows = listOf(
            Todo("planned", "Planned work", origin = "main", planId = "p"),
            Todo("alone", "Already running", origin = "main"),
            Todo("broken", "Broken task", origin = "main", startError = "launcher missing"),
        )
        api.items = listOf(FeedItem("receipt", "main", at, "receipt", "broken", body = buildJsonObject { put("state", "failed") }))
        api.gate.complete(Unit)
        store.load("main")
        rule.waitForIdle()

        rule.onNodeWithText("This task no longer exists").assertDoesNotExist()
        rule.onNodeWithText("launcher missing").assertDoesNotExist()
        rule.onNodeWithText("Didn't start. Open it for details.").assertIsDisplayed()
        rule.onAllNodesWithText("Starting the agent").assertCountEquals(2)
        rule.onAllNodesWithText("NEW").assertCountEquals(2)
        rule.onNodeWithText("RESUMED").assertIsDisplayed()
        rule.onNodeWithText("ALREADY ACTIVE").assertDoesNotExist()
    }

    /** #11854: each plan that ran the to-do keeps its own Agent, and none stays at "Starting" once a later one took over. */
    @Test fun earlierPlansOfAContinuedTaskShowTheirOwnAgentsAndNeverStarting() {
        fun hour(h: Int, m: Int = 0) = "2026-11-10T%02d:%02d:00Z".format(h, m)
        fun agent(id: String, linked: String, released: String?) = TodoAgent("m", id, title = id, linkedAt = linked, releasedAt = released)
        val task = PlanTask("Example task", continues = "t", reuseTodo = "t")
        val plans = listOf(
            TaskPlan("a", "main", listOf(PlanTask("Example task", reservedTodoId = "t")), "started", hour(8)),
            TaskPlan("b", "main", listOf(task), "started", hour(9)),
            TaskPlan("c", "main", listOf(task.copy(todoId = "t")), "started", hour(12)),
        ).associateBy { it.id }
        val feed = plans.values.map { FeedItem("line-${it.id}", "main", it.createdAt, "plan", it.id) }
        val todo = Todo("t", "Example task", origin = "main", planId = "a", doneAt = hour(13), cancelledAt = hour(13), agents = listOf(
            agent("third agent", hour(12, 1), hour(13)), agent("second agent", hour(9, 1), hour(12)), agent("first agent", hour(8, 1), hour(9))))
        val api = Api()
        val store = TasksStore(api, Connection(), CoroutineScope(Dispatchers.Unconfined))
        val host = AssistantTaskHost(store, "main", emptyList(), { it }, {}, { throw it }, {})
        store.reloadTodos()
        api.rows = listOf(todo)
        api.gate.complete(Unit)
        rule.setContent {
            PersonaTheme {
                Column {
                    AssistantTaskCards.lines(emptyList(), feed, plans, listOf(todo), inline = true).filterIsInstance<ChatLine.Extra>()
                        .mapNotNull { it.payload as? DispatchHint }.forEach { DispatchHandoffCards(it, host) }
                }
            }
        }
        for (title in listOf("first agent", "second agent", "third agent")) rule.onAllNodesWithText(title).assertCountEquals(1)
        rule.onNodeWithText("Starting the agent").assertDoesNotExist()
        // the earlier two say when their own Agent stopped and that it is done, though its session has left the list
        rule.onAllNodesWithText("last active", substring = true, ignoreCase = true).assertCountEquals(2)
        rule.onAllNodesWithText("Done").assertCountEquals(2)
    }

    /** #11854: a plan another conversation took the to-do from is done, though its Agent now works on something else. */
    @Test fun anAgentLetGoOfIsDoneOnItsOldCard() {
        val at = "2026-11-10T08:00:00Z"
        val plan = TaskPlan("a", "main", listOf(PlanTask("Example task", todoWriteSeq = 5, reservedTodoId = "t")), "started", at)
        val todo = Todo("t", "Example task", origin = "main", planId = "a", agents = listOf(
            TodoAgent("m", "third", title = "third agent", linkedAt = "2026-11-10T12:01:00Z"),
            TodoAgent("m", "first", title = "first agent", linkedAt = "2026-11-10T08:01:00Z", releasedAt = "2026-11-10T12:00:00Z")))
        val api = Api()
        val store = TasksStore(api, Connection(), CoroutineScope(Dispatchers.Unconfined))
        val busy = Session("m", "first", title = "first agent", status = "working", state = "working", updatedAt = Instant.now().toString())
        val host = AssistantTaskHost(store, "main", listOf(busy), { it }, {}, { throw it }, {})
        store.reloadTodos()
        api.rows = listOf(todo)
        api.gate.complete(Unit)
        val drawn = hint(AssistantTaskCards.lines(emptyList(), listOf(FeedItem("line", "main", at, "plan", "a")), mapOf("a" to plan), listOf(todo), inline = true))
        rule.setContent { PersonaTheme { DispatchHandoffCards(drawn, host) } }
        rule.onNodeWithText("first agent").assertIsDisplayed()
        rule.onNodeWithText("Done").assertIsDisplayed()
        for (other in listOf("Working", "third agent", "Starting the agent")) rule.onNodeWithText(other).assertDoesNotExist()
    }

    /**
     * #11854, the whole way: launching, running, taken over from another conversation, cancelled there, then out of the
     * list behind newer closed tasks. The list then has a history cursor, which keeps the card's link for an exact read:
     * that must not make it say the task closed before an Agent started.
     */
    @Test fun aTakenOverPlansCardFromLaunchUntilItsTaskLeavesTheList() {
        fun hour(h: Int, m: Int = 0) = "2026-11-10T%02d:%02d:00Z".format(h, m)
        fun plan(todoId: String?, seq: Long?) = TaskPlan("a", "main",
            listOf(PlanTask("Example task", todoId = todoId, todoWriteSeq = seq, reservedTodoId = "t")), "started", hour(8))
        val first = TodoAgent("m", "first", title = "first agent", linkedAt = hour(8, 1))
        val letGo = first.copy(releasedAt = hour(12))
        val third = TodoAgent("m", "third", title = "third agent", linkedAt = hour(12, 1))
        val running = Todo("t", "Example task", origin = "main", planId = "a", agents = listOf(first))
        val cancelled = running.copy(doneAt = hour(13), cancelledAt = hour(13), agents = listOf(third.copy(releasedAt = hour(13)), letGo))
        val api = Api()
        val store = TasksStore(api, Connection(), CoroutineScope(Dispatchers.Unconfined))
        val host = AssistantTaskHost(store, "main", emptyList(), { it }, {}, { throw it }, {})
        var current by mutableStateOf(plan(null, null))
        fun serve(vararg rows: Todo, cursor: String? = null) {
            api.snapshot = TodoListSnapshot(rows.toList(), closedCursors = listOfNotNull(cursor?.let { TodoHistoryCursor(null, it) }), todoWriteSeq = 5)
            store.reloadTodos()
            rule.waitForIdle()
        }
        val unstarted = listOf("Starting the agent", "Closed before an Agent started", "This task no longer exists")
        fun says(vararg words: String) {
            for (word in words) rule.onNodeWithText(word).assertIsDisplayed()
            for (word in unstarted - words.toSet()) rule.onNodeWithText(word).assertDoesNotExist()
        }
        rule.setContent {
            val todos by store.todos.collectAsStateWithLifecycle()
            PersonaTheme {
                DispatchHandoffCards(hint(AssistantTaskCards.lines(emptyList(), listOf(FeedItem("line", "main", hour(8), "plan", "a")),
                    mapOf("a" to current), todos, inline = true)), host)
            }
        }
        serve()
        says("Example task", "Starting the agent")
        current = plan("t", 5)
        serve(running)
        says("first agent")
        current = plan(null, 5)
        serve(running.copy(agents = listOf(third, letGo)))
        says("first agent", "Done")
        serve(cancelled)
        says("first agent", "Done")

        serve(cursor = "older")
        says("Example task", "This task no longer exists")
        // so does a plan nothing took over, whose link the hub never cleared
        current = plan("t", 5)
        rule.waitForIdle()
        says("Example task", "This task no longer exists")
        current = plan(null, 5)
        rule.waitForIdle()
        rule.onNodeWithText("This task no longer exists").performClick()
        assertEquals(TaskSheet.Task("t"), host.sheet.value)
        // what the task's page reads once it is open brings the row back, and with it the card's own Agent
        api.older = cancelled
        runBlocking { store.readTodo("t") }
        rule.waitForIdle()
        says("first agent", "Done")
    }

    @Test fun waitingOnPrerequisitesAppearsOnBothCardsAndClearsWhenTheyFinish() {
        val at = Instant.now().toString()
        val blocker = TaskPrerequisite(TodoID("draft"), "Draft the notes", done = false)
        val review = Todo("review", "Review the notes", origin = "main", planId = "plan",
            prerequisites = listOf(blocker))
        val plan = TaskPlan("plan", "main",
            listOf(PlanTask(review.title, todoId = review.id, prerequisites = listOf(blocker))), "started", at)
        val planItem = FeedItem("plan-feed", "main", at, "plan", plan.id)
        val taskItem = FeedItem("task-feed", "main", at, "task", review.id)
        val dispatch = hint(AssistantTaskCards.lines(emptyList(), listOf(planItem, taskItem), mapOf(plan.id to plan), listOf(review)))
        val api = Api()
        val store = TasksStore(api, Connection(), CoroutineScope(Dispatchers.Unconfined))
        val host = AssistantTaskHost(store, "main", emptyList(), { it }, {}, { throw it }, {})
        store.reloadTodos()
        rule.setContent {
            PersonaTheme {
                Column {
                    DispatchHandoffCards(dispatch, host)
                    AssistantExtraLine(AssistantExtra.Feed(taskItem), host)
                }
            }
        }
        val waitText = "Waiting for Draft the notes"
        rule.onNodeWithText(waitText).assertIsDisplayed()
        rule.onNodeWithText("Starting the agent").assertDoesNotExist()

        api.rows = listOf(review)
        api.gate.complete(Unit)
        rule.onAllNodesWithText(waitText).assertCountEquals(2)
        rule.onNodeWithText("Starting the agent").assertDoesNotExist()

        api.rows = listOf(review.copy(prerequisites = listOf(blocker.copy(done = true))))
        store.reloadTodos()
        rule.onAllNodesWithText("Starting the agent").onFirst().assertIsDisplayed()
        rule.onNodeWithText(waitText).assertDoesNotExist()
    }

    @Test fun anUnknownRoleWithoutACatalogRendersOneHandleMention() {
        val at = "2026-11-12T10:00:00Z"
        val feed = FeedItem("direct", "main", at, "task", "direct-task", body = buildJsonObject {
            put("preset", "write")
            put("agent", "opencode")
        })
        val hint = hint(AssistantTaskCards.lines(emptyList(), listOf(feed), emptyMap(),
            listOf(Todo("direct-task", "Draft a test outline", origin = "main"))))
        val api = Api()
        val store = TasksStore(api, Connection(), CoroutineScope(Dispatchers.Unconfined))
        store.reloadTodos()
        rule.setContent {
            PersonaTheme {
                // No LocalCollaborationRoles: the catalog is still unknown, so the handle is the only identity.
                val host = AssistantTaskHost(store, "main", emptyList(), { it }, {}, { throw it }, {},
                    collaborationRolesEnabled = true)
                DispatchHandoffCards(hint, host)
            }
        }
        rule.onNodeWithText("@write · OpenCode").assertIsDisplayed()
        rule.onAllNodesWithText("@@write").assertCountEquals(0)
    }

    @Test fun dispatchReceiptsShowTheBindingWhileStartingAndPreferTheAgentThatLinked() {
        val at = "2026-11-12T10:00:00Z"
        val plan = TaskPlan("p", "main", listOf(PlanTask("Review launch notes", todoId = "planned",
            resolved = TaskResolvedLaunch(preset = "review", presetDisplayName = "Review", agent = "codex"))), "started", at)
        val feed = listOf(
            FeedItem("planned", "main", at, "plan", "p"),
            FeedItem("direct", "main", "2026-11-12T10:01:00Z", "task", "direct-task", body = buildJsonObject {
                put("preset", "write")
                put("preset_display_name", "Write")
                put("agent", "opencode")
            }),
            FeedItem("unmatched", "main", "2026-11-12T10:02:00Z", "task", "unmatched-task", body = buildJsonObject {
                put("agent", "agy")
            }),
        )
        val todos = listOf(Todo("planned", "Review launch notes", origin = "main", planId = "p"),
            Todo("direct-task", "Draft a test outline", origin = "main"),
            Todo("unmatched-task", "Summarize feedback", origin = "main"))
        val hints = AssistantTaskCards.lines(emptyList(), feed, mapOf("p" to plan), emptyList(), inline = true)
            .filterIsInstance<ChatLine.Extra>().mapNotNull { it.payload as? DispatchHint }
        val api = Api()
        val store = TasksStore(api, Connection(), CoroutineScope(Dispatchers.Unconfined))
        store.reloadTodos()
        var sessions by mutableStateOf(emptyList<Session>())
        var labsOn by mutableStateOf(true)
        var style by mutableStateOf(AppStyle.Glass)
        rule.setContent {
            PersonaTheme(style = style) {
                val host = AssistantTaskHost(store, "main", sessions, { it }, {}, { throw it }, {},
                    collaborationRolesEnabled = labsOn)
                Column { hints.forEach { DispatchHandoffCards(it, host) } }
            }
        }
        for (appearance in listOf(AppStyle.Glass, AppStyle.Brief, AppStyle.Board)) {
            rule.runOnIdle { style = appearance }
            rule.onNodeWithText("@Review · Codex").assertIsDisplayed()
            rule.onNodeWithText("@Write · OpenCode").assertIsDisplayed()
            rule.onNodeWithText("Antigravity").assertIsDisplayed()
            rule.onAllNodesWithText("Starting the agent").assertCountEquals(3)
            // The direct-start event carries the launch binding. Its title comes from the to-do.
            rule.onAllNodesWithText("Task").assertCountEquals(2)
        }
        api.rows = todos
        api.gate.complete(Unit)
        rule.onNodeWithText("Draft a test outline").assertIsDisplayed()
        rule.onAllNodesWithTag("handoff-card").onFirst().assertHasClickAction().assertHeightIsAtLeast(Tokens.MinTouch.android)

        val linked = TodoAgent("test-computer", "test-session", agent = "claude")
        api.rows = listOf(todos.first().copy(agents = listOf(linked))) + todos.drop(1)
        store.reloadTodos()
        rule.onNodeWithText("@Review · Claude Code").assertIsDisplayed()
        rule.onAllNodesWithText("Starting the agent").assertCountEquals(2)

        rule.runOnIdle { sessions = listOf(Session("test-computer", "test-session", launcher = "codex")) }
        rule.onNodeWithText("@Review · Claude Code").assertIsDisplayed()
        rule.runOnIdle { sessions = listOf(Session("test-computer", "test-session", agent = "gemini")) }
        rule.onNodeWithText("@Review · Gemini CLI").assertIsDisplayed()
        rule.onNodeWithText("@Review · Codex").assertDoesNotExist()
        rule.runOnIdle { labsOn = false }
        rule.onNodeWithText("@Review · Gemini CLI").assertDoesNotExist()
        rule.onNodeWithText("@Write · OpenCode").assertDoesNotExist()
        rule.onNodeWithText("Antigravity").assertDoesNotExist()
        rule.onAllNodesWithText("Starting the agent").assertCountEquals(2)
    }
}
