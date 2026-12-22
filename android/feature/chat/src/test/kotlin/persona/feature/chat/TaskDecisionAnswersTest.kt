package persona.feature.chat

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.unit.Density
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assert
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertHeightIsAtLeast
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertTextEquals
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasClickAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.robolectric.annotation.GraphicsMode
import org.junit.Assert.assertFalse
import androidx.compose.ui.text.TextLayoutResult
import androidx.compose.ui.semantics.SemanticsActions
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoExecutionPermission
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Supervision
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.api.AskAnswer
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.tasks.TasksStore
import java.time.Instant

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w360dp-h800dp-xhdpi")
class TaskDecisionAnswersTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)

    @After fun close() {
        scope.cancel()
    }

    private val askedAt = Instant.now().minusSeconds(600).toString()

    private val connection = object : HubConnection {
        override val state = MutableStateFlow<ConnectionState>(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private class FakeTasksApi(
        private val rows: List<Todo>,
        private val onAnswer: suspend (String, String, AskAnswer) -> Unit = { _, _, _ -> },
    ) : TasksApi {
        val answers = mutableListOf<Pair<String, AskAnswer>>()

        override suspend fun taskAgent(key: SessionKey): Session? = null
        override suspend fun todos(): List<Todo> = rows
        override suspend fun patchTodo(id: String, title: String?, notes: String?, done: Boolean?): Todo = error("unused")
        override suspend fun answerTask(todoId: String, askedAt: String, answer: AskAnswer) {
            onAnswer(todoId, askedAt, answer)
            answers += todoId to answer
        }
        override suspend fun feed(conversation: String, since: String?) = FeedResponse(emptyList())
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation() = "main"
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }

    private fun todoWithAsk(
        whyOwner: String = "priority",
        options: List<TodoDecisionOption> = listOf(
            TodoDecisionOption(label = "Accept and close task directly", leadsTo = "Closes the task and records the verified result"),
            TodoDecisionOption(label = "Keep task open for follow-up", leadsTo = "Leaves the task open so another round can continue"),
            TodoDecisionOption(label = "Cancel release"),
        ),
    ): Pair<Todo, TodoAsk> {
        val ask = TodoAsk(
            outcome = "decide",
            verdict = "Needs your decision",
            recommend = options.first().label,
            askedAt = askedAt,
            question = "How should we finish this task?",
            whyOwner = whyOwner,
            options = options,
            responses = listOf("decide_yourself", "explain_first"),
        )
        val todo = Todo(
            id = "todo-decision-1",
            title = "Release verification",
            origin = "main",
            createdAt = askedAt,
            updatedAt = askedAt,
            supervision = Supervision(state = "needs_user"),
            ask = ask,
        )
        return todo to ask
    }

    private fun hostFor(api: TasksApi, onAskDirection: ((String, String) -> Unit)? = null): AssistantTaskHost {
        val tasks = TasksStore(api, connection, scope).also { it.reloadTodos() }
        return AssistantTaskHost(
            tasks = tasks,
            conversation = "main",
            sessions = emptyList(),
            machineName = { it },
            onOpen = {},
            onError = {},
            say = {},
            onAskDecisionInChat = onAskDirection,
        )
    }

    @GraphicsMode(GraphicsMode.Mode.NATIVE)
    @Config(qualifiers = "en-w320dp-h640dp-xhdpi")
    @Test fun allFindingIdsWrapBeforeExpansionEvenWithExecutionPermission() {
        val ids = List(30) { "finding-" + it.toString().padStart(40, '0') }
        val notice = "Scope: " + ids.joinToString()
        val (todo, ask) = todoWithAsk(options = listOf(
            TodoDecisionOption(
                label = "Long option ".repeat(15), leadsTo = "$notice\nStop",
                dropsFindings = ids, findingDropNotice = notice,
                executionPermission = TodoExecutionPermission(mode = "auto", source = "agent"),
            ),
            TodoDecisionOption(label = "Keep"),
        ))
        val host = hostFor(FakeTasksApi(listOf(todo)))
        rule.setContent {
            CompositionLocalProvider(LocalDensity provides Density(LocalDensity.current.density, 2f)) {
                PersonaTheme(reduceMotion = true) {
                    Column(Modifier.verticalScroll(rememberScrollState())) {
                        TaskDecisionAnswers(todo, ask.copy(question = "Choose\n\n$notice"), host)
                    }
                }
            }
        }
        rule.onNodeWithTag("decision-question").assertTextEquals("Choose")
        val scope = rule.onNodeWithTag("decision-drops-0", useUnmergedTree = true)
        scope.assertTextEquals(ids.joinToString("\n"))
        val layouts = mutableListOf<TextLayoutResult>()
        assertTrue(scope.fetchSemanticsNode().config[SemanticsActions.GetTextLayoutResult].action!!(layouts))
        assertFalse(layouts.single().hasVisualOverflow)
        assertTrue(layouts.single().lineCount > ids.size)
    }

    @Test fun clickingFirstOptionRowSubmitsFirstOptionAndDisablesRowsAfterward() {
        val (todo, ask) = todoWithAsk()
        val api = FakeTasksApi(listOf(todo))
        val host = hostFor(api)

        rule.setContent {
            PersonaTheme {
                TaskDecisionAnswers(todo = todo, ask = ask, host = host)
            }
        }

        rule.onNodeWithTag("decision-leads-0")
            .assertIsDisplayed()
            .assertIsEnabled()
            .assert(SemanticsMatcher.expectValue(SemanticsProperties.Role, Role.Button))
            .performClick()
        rule.waitForIdle()

        assertEquals(listOf(todo.id to AskAnswer.Option("Accept and close task directly")), api.answers)
        rule.onNodeWithTag("decision-done", useUnmergedTree = true).assertTextEquals("Answered: Accept and close task directly")
        rule.onNodeWithTag("decision-leads-0").assertIsNotEnabled()
        rule.onNodeWithTag("decision-leads-1").assertIsNotEnabled()
    }

    @Test fun clickingSecondOptionRowSubmitsSecondOptionWhilePreservingBottomActionBar() {
        val (todo, ask) = todoWithAsk()
        val api = FakeTasksApi(listOf(todo))
        val host = hostFor(api)

        rule.setContent {
            PersonaTheme {
                TaskDecisionAnswers(todo = todo, ask = ask, host = host)
            }
        }

        // Bottom quick-action bar remains intact (recommended primary button, Other…, and More answers menu).
        rule.onNode(hasText("Accept and close task directly") and hasClickAction() and hasAnyAncestor(hasTestTag("decision-answers")))
            .assertIsDisplayed()
        rule.onNodeWithText("Other…", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithContentDescription("More answers").assertIsDisplayed()

        // Tapping the second option row directly answers with the second option without opening the overflow menu.
        rule.onNodeWithTag("decision-leads-1")
            .assertIsDisplayed()
            .assertIsEnabled()
            .assert(SemanticsMatcher.expectValue(SemanticsProperties.Role, Role.Button))
            .performClick()
        rule.waitForIdle()

        assertEquals(listOf(todo.id to AskAnswer.Option("Keep task open for follow-up")), api.answers)
        rule.onNodeWithTag("decision-done", useUnmergedTree = true).assertTextEquals("Answered: Keep task open for follow-up")
    }

    @Test fun confirmsOptionsArmsOptionRowBeforeSubmittingAndSwitchesCleanly() {
        val (todo, ask) = todoWithAsk(whyOwner = "irreversible")
        val api = FakeTasksApi(listOf(todo))
        val host = hostFor(api)

        rule.setContent {
            PersonaTheme {
                TaskDecisionAnswers(todo = todo, ask = ask, host = host)
            }
        }

        // First tap on the second option arms it without submitting.
        rule.onNodeWithTag("decision-leads-1").performClick()
        rule.waitForIdle()

        assertTrue(api.answers.isEmpty())
        rule.onNodeWithTag("decision-leads-confirm-1", useUnmergedTree = true)
            .assertIsDisplayed()
            .assertTextEquals("Tap again to confirm")
        rule.onNodeWithTag("decision-leads-1")
            .assert(SemanticsMatcher.expectValue(SemanticsProperties.StateDescription, "Tap again to confirm"))
        rule.onAllNodesWithTag("decision-leads-confirm-0", useUnmergedTree = true).assertCountEquals(0)

        // Tapping another option switches armed state to that option without submitting.
        rule.onNodeWithTag("decision-leads-0").performClick()
        rule.waitForIdle()

        assertTrue(api.answers.isEmpty())
        rule.onAllNodesWithTag("decision-leads-confirm-1", useUnmergedTree = true).assertCountEquals(0)
        rule.onNodeWithTag("decision-leads-confirm-0", useUnmergedTree = true)
            .assertIsDisplayed()
            .assertTextEquals("Tap again to confirm")
        rule.onNode(hasText("Confirm: Accept and close task directly") and hasClickAction()).assertIsDisplayed()

        // Second tap on the armed row submits the answer and clears the armed prompt.
        rule.onNodeWithTag("decision-leads-0").performClick()
        rule.waitForIdle()

        assertEquals(listOf(todo.id to AskAnswer.Option("Accept and close task directly")), api.answers)
        rule.onAllNodesWithTag("decision-leads-confirm-0", useUnmergedTree = true).assertCountEquals(0)
        rule.onNodeWithTag("decision-done", useUnmergedTree = true).assertTextEquals("Answered: Accept and close task directly")
    }

    @Test fun disabledStateBlocksClicksOnOptionRows() {
        val (todo, ask) = todoWithAsk()
        val api = FakeTasksApi(listOf(todo))
        val host = hostFor(api)

        rule.setContent {
            PersonaTheme {
                TaskDecisionAnswers(todo = todo, ask = ask, host = host, enabled = false)
            }
        }

        rule.onNodeWithTag("decision-leads-0").assertIsNotEnabled()
        rule.onNodeWithTag("decision-leads-1").assertIsNotEnabled()
        rule.onNodeWithTag("decision-leads-0").performClick()
        rule.onNodeWithTag("decision-leads-1").performClick()
        rule.waitForIdle()

        assertTrue(api.answers.isEmpty())
    }

    @Test fun sendingStateDisablesOptionRowsWhileRequestIsInFlight() {
        val gate = CompletableDeferred<Unit>()
        val (todo, ask) = todoWithAsk()
        val api = FakeTasksApi(listOf(todo), onAnswer = { _, _, _ -> gate.await() })
        val host = hostFor(api)

        rule.setContent {
            PersonaTheme {
                TaskDecisionAnswers(todo = todo, ask = ask, host = host)
            }
        }

        rule.onNodeWithTag("decision-leads-0").performClick()
        rule.waitForIdle()

        // While sending is in flight, option rows are disabled and ignore further taps.
        rule.onNodeWithTag("decision-leads-0").assertIsNotEnabled()
        rule.onNodeWithTag("decision-leads-1").assertIsNotEnabled()
        rule.onNodeWithTag("decision-leads-1").performClick()
        rule.waitForIdle()

        gate.complete(Unit)
        rule.waitForIdle()

        assertEquals(listOf(todo.id to AskAnswer.Option("Accept and close task directly")), api.answers)
    }

    @Test fun optionRowsMeetMinimumTouchHeightEvenWithoutLeadsTo() {
        val (todo, ask) = todoWithAsk()
        val api = FakeTasksApi(listOf(todo))
        val host = hostFor(api)

        rule.setContent {
            PersonaTheme {
                TaskDecisionAnswers(todo = todo, ask = ask, host = host)
            }
        }

        rule.onNodeWithTag("decision-leads-0").assertHeightIsAtLeast(Tokens.MinTouch.android)
        rule.onNodeWithTag("decision-leads-1").assertHeightIsAtLeast(Tokens.MinTouch.android)
        rule.onNodeWithTag("decision-leads-2").assertHeightIsAtLeast(Tokens.MinTouch.android)
    }

    @GraphicsMode(GraphicsMode.Mode.NATIVE)
    @Test fun longDecisionTextShowsExpandToggleAndExpandsFullTextInPlace() {
        val longQuestion = List(8) { "Paragraph ${it + 1}: detailed context explaining why this decision matters before proceeding." }
            .joinToString("\n\n")
        val longLeads = "Choosing this option migrates all existing records overnight, verifies checksums after each batch, and keeps rollback snapshots available for 7 days."
        val ask = TodoAsk(
            outcome = "decide",
            verdict = "Needs your decision",
            question = longQuestion,
            background = "Origin: main chat · " + "Detailed background summary. ".repeat(8),
            askedAt = askedAt,
            whyOwner = "priority",
            options = listOf(
                TodoDecisionOption(label = "Approve migration", leadsTo = longLeads),
                TodoDecisionOption(label = "Defer to next week", leadsTo = "Keeps current schema unchanged until next release window."),
            ),
            costOfWaiting = "Blocks downstream cleanup tasks until a direction is chosen.",
        )
        val todo = Todo(
            id = "todo_expand",
            title = "Long decision card",
            origin = "main",
            createdAt = askedAt,
            updatedAt = askedAt,
            supervision = Supervision(supervisor = "main", state = "needs_user"),
            ask = ask,
        )
        val api = FakeTasksApi(listOf(todo))
        val host = hostFor(api)
        val expandedEvents = mutableListOf<Boolean>()

        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                TaskDecisionAnswers(
                    todo = todo,
                    ask = ask,
                    host = host,
                    onExpandedChange = { expandedEvents += it },
                )
            }
        }
        rule.waitForIdle()

        fun questionOverflows(): Boolean {
            val layouts = mutableListOf<TextLayoutResult>()
            assertTrue(rule.onNodeWithTag("decision-question").fetchSemanticsNode()
                .config[SemanticsActions.GetTextLayoutResult].action!!(layouts))
            return layouts.single().hasVisualOverflow
        }

        assertTrue("expected long question to overflow when collapsed", questionOverflows())
        rule.onNodeWithTag("decision-expand-toggle").assertIsDisplayed().assertTextEquals("Show full text")

        rule.onNodeWithTag("decision-expand-toggle").performClick()
        rule.waitForIdle()

        assertFalse("expected full question to fit without overflow when expanded", questionOverflows())
        rule.onNodeWithTag("decision-expand-toggle").assertTextEquals("Show less")
        assertTrue("expected onExpandedChange(true)", expandedEvents.lastOrNull() == true)
        assertTrue("toggling expand should not submit an answer", api.answers.isEmpty())

        rule.onNodeWithTag("decision-expand-toggle").performClick()
        rule.waitForIdle()

        assertTrue("expected question to re-clamp after collapsing", questionOverflows())
        assertTrue("expected onExpandedChange(false)", expandedEvents.lastOrNull() == false)
    }

    @Test fun askInDirectionOpensTargetWithDecisionQuoteAndDoesNotAnswer() {
        val (todo, baseAsk) = todoWithAsk()
        val ask = baseAsk.copy(
            card = persona.core.contracts.generated.PendingCard(
                actions = listOf(
                    persona.core.contracts.generated.PendingCardAction(
                        key = persona.core.contracts.generated.PendingCardActionKey.AskInDirection,
                        target = "dir-leader",
                    ),
                ),
            ),
        )
        val picked = mutableListOf<Pair<String, String>>()
        val api = FakeTasksApi(listOf(todo))
        val host = hostFor(api) { target, quote -> picked += target to quote }

        rule.setContent {
            PersonaTheme {
                TaskDecisionAnswers(todo = todo, ask = ask, host = host)
            }
        }

        rule.onNodeWithContentDescription("More answers").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Ask in direction chat").assertIsDisplayed().performClick()
        rule.waitForIdle()

        assertEquals(1, picked.size)
        assertEquals("dir-leader", picked.first().first)
        assertTrue(picked.first().second.contains("任务「Release verification」"))
        assertTrue(picked.first().second.contains("How should we finish this task?"))
        assertTrue(picked.first().second.contains("Accept and close task directly"))
        // Opening a discussion never answers the decision.
        assertTrue(api.answers.isEmpty())
    }

    @Test fun askInDirectionHiddenWithoutHubTargetOrHostCallback() {
        val (todo, ask) = todoWithAsk()
        val api = FakeTasksApi(listOf(todo))
        val host = hostFor(api)

        rule.setContent {
            PersonaTheme {
                TaskDecisionAnswers(todo = todo, ask = ask, host = host)
            }
        }

        rule.onNodeWithContentDescription("More answers").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Ask in direction chat").assertDoesNotExist()
    }

    @GraphicsMode(GraphicsMode.Mode.NATIVE)
    @Test fun shortDecisionTextDoesNotShowExpandToggle() {
        val (todo, ask) = todoWithAsk()
        val api = FakeTasksApi(listOf(todo))
        val host = hostFor(api)

        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                TaskDecisionAnswers(todo = todo, ask = ask, host = host)
            }
        }
        rule.waitForIdle()

        rule.onNodeWithTag("decision-expand-toggle").assertDoesNotExist()
    }
}
