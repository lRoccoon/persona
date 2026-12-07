package persona.feature.chat

import android.content.Context
import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.hasScrollToNodeAction
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.test.performScrollToNode
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.FeedItem
import persona.core.contracts.GroupKeys
import persona.core.contracts.Interaction
import persona.core.contracts.FeedResponse
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Supervision
import persona.core.contracts.TaskPlan
import persona.core.contracts.TaskProgress
import persona.core.contracts.TaskReview
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.TodoPRStatus
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.TodoID
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoSummary
import persona.core.contracts.generated.TodoWait
import persona.core.contracts.generated.TodoWaitKind
import persona.core.designsystem.AppStyle
import persona.core.designsystem.AppStyleStore
import persona.core.designsystem.LocalAppStyleStore
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.OverviewStep
import persona.core.domain.tasks.TasksStore
import persona.core.domain.tasks.TodoRestStatus
import persona.core.domain.tasks.TriageStatus
import java.time.Instant

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp")
class AssistantRunningOverviewTrayTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private lateinit var scope: CoroutineScope
    private val nowIso = Instant.now().toString()

    @Before
    fun setUp() {
        scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        rule.activity.getSharedPreferences("persona-appearance", Context.MODE_PRIVATE).edit().clear().commit()
        rule.activity.getSharedPreferences(RunningTrayModeStore.PREFS_NAME, Context.MODE_PRIVATE).edit().clear().commit()
    }

    @After
    fun tearDown() {
        scope.cancel()
        rule.activity.getSharedPreferences("persona-appearance", Context.MODE_PRIVATE).edit().clear().commit()
        rule.activity.getSharedPreferences(RunningTrayModeStore.PREFS_NAME, Context.MODE_PRIVATE).edit().clear().commit()
    }

    private fun hostFor(
        todos: List<Todo>,
        sessions: List<Session>,
        onOpen: (SessionKey) -> Unit,
    ): AssistantTaskHost {
        val api = object : TasksApi {
            override val features: StateFlow<Set<String>> = MutableStateFlow(emptySet())
            override suspend fun todos(): List<Todo> = todos
            override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
            override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
            override suspend fun retryTask(todoId: String): Todo = error("unused")
            override suspend fun answerTaskStart(todoId: String, choice: String): Todo = error("unused")
            override suspend fun removeTask(todoId: String) = Unit
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
            override suspend fun today(conversation: String): FeedItem = error("unused")
            override suspend fun mainConversation(): String = "main"
            override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
        }
        val connection = object : HubConnection {
            override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
            override val events = MutableSharedFlow<ServerEvent>()
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = true
        }
        val tasks = TasksStore(api, connection, scope).also {
            it.mainConversation.value = "main"
            it.load("main")
            it.reloadTodos()
        }
        return AssistantTaskHost(
            tasks = tasks,
            conversation = "main",
            sessions = sessions,
            machineName = { "Computer" },
            onOpen = onOpen,
            onError = {},
            say = {},
            pending = emptyList(),
            sheet = mutableStateOf(null),
        )
    }

    @Test
    fun `switches between details and overview, persists choice, expands steps, and opens bound agent`() {
        val opened = mutableListOf<SessionKey>()
        val workerSession = Session(
            machineId = "box",
            sessionId = "worker-1",
            title = "Build worker",
            cwd = "/demo",
            state = "working",
            status = "working",
            activity = "Running unit tests",
            updatedAt = nowIso,
        )
        val standaloneSession = Session(
            machineId = "box",
            sessionId = "standalone-1",
            title = "Inspect logs",
            cwd = "/demo",
            state = "working",
            status = "working",
            activity = "Checking metrics",
            updatedAt = nowIso,
        )
        val concern = Todo(
            id = "concern-1",
            title = "Ship tray overview",
            kind = "concern",
            origin = "main",
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val doneStep = Todo(
            id = "step-done",
            title = "Design domain model",
            origin = "main",
            partOf = "concern-1",
            doneAt = nowIso,
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val activeStep = Todo(
            id = "step-active",
            title = "Build Compose UI",
            origin = "main",
            partOf = "concern-1",
            createdAt = nowIso,
            updatedAt = nowIso,
            agents = listOf(TodoAgent(machineId = "box", sessionId = "worker-1", title = "Build worker", linkedAt = nowIso)),
            supervision = Supervision(progress = TaskProgress(text = "Wiring toggle bar")),
        )
        val externalPr = Todo(
            id = "todo-external",
            title = "Upstream cleanup PR",
            origin = "main",
            createdAt = nowIso,
            updatedAt = nowIso,
            prUrl = "https://github.com/org/repo/pull/42",
            prStatus = TodoPRStatus(url = "https://github.com/org/repo/pull/42", state = "open", review = "required", checkedAt = nowIso),
        )

        val host = hostFor(
            todos = listOf(concern, doneStep, activeStep, externalPr),
            sessions = listOf(workerSession, standaloneSession),
            onOpen = { opened += it },
        )
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState()

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 540.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                    )
                }
            }
        }
        rule.waitForIdle()

        // Open Running tray: default mode is Details
        rule.onNodeWithTag("assistant-entry-running").performClick()
        rule.waitForIdle()
        assertEquals(AssistantTray.Running, trayState.expanded)
        rule.onNodeWithTag("assistant-running-mode-toggle").assertIsDisplayed()
        rule.onNodeWithTag("assistant-progress-todo:step-active").assertIsDisplayed()

        // Switch to Overview mode and verify SharedPreferences persistence
        rule.onNodeWithText("Overview", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        assertEquals(RunningTrayMode.Overview, RunningTrayModeStore(rule.activity).read())

        // Overview summary and grouped top-level item
        rule.onNodeWithTag("assistant-overview-summary").assertIsDisplayed()
        rule.onNodeWithText("Ship tray overview", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithText("1 / 2", useUnmergedTree = true).assertIsDisplayed()

        // Expand top-level item to inspect steps and click direct Agent button
        rule.onNodeWithTag("assistant-overview-toggle-concern-1").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("assistant-overview-step-step-active").performScrollTo().assertIsDisplayed()
        rule.onNodeWithTag("assistant-overview-agent-step-active").performScrollTo().performClick()
        rule.waitForIdle()
        assertEquals(listOf(SessionKey("box", "worker-1")), opened)

        // Collapse item so lower sections fit cleanly, then click standalone agent
        rule.onNodeWithTag("assistant-overview-toggle-concern-1").performScrollTo().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("assistant-agent-standalone-1").performScrollTo().assertIsDisplayed()
        rule.onNodeWithTag("assistant-agent-standalone-1").performClick()
        rule.waitForIdle()
        assertEquals(listOf(SessionKey("box", "worker-1"), SessionKey("box", "standalone-1")), opened)

        // Passive open-PR wait now lives in the dedicated Parked entry instead of inflating In progress
        rule.onNodeWithTag("assistant-entry-parked").performClick()
        rule.waitForIdle()
        assertEquals(AssistantTray.Parked, trayState.expanded)
        rule.onNodeWithTag("assistant-parked-row-todo-external").assertIsDisplayed()
    }

    @Test
    fun `overview mode keeps open-PR task in external group when display mirror card has group-suffixed machineId`() {
        val groupedMachine = GroupKeys.machine("box", "g12345678")
        val prSession = Session(
            machineId = "box",
            sessionId = "pr-worker",
            title = "PR worker",
            cwd = "/demo",
            state = "idle",
            status = "done",
            updatedAt = nowIso,
        )
        val externalPr = Todo(
            id = "todo-external-mirror",
            title = "External PR with mirror",
            origin = "main",
            createdAt = nowIso,
            updatedAt = nowIso,
            agents = listOf(TodoAgent(machineId = "box", sessionId = "pr-worker", title = "PR worker", linkedAt = nowIso)),
            prUrl = "https://github.com/org/repo/pull/77",
            prStatus = TodoPRStatus(url = "https://github.com/org/repo/pull/77", state = "open", review = "required", checkedAt = nowIso),
        )
        val mirrorCard = Interaction(
            id = "ix-mirror-ui",
            machineId = groupedMachine,
            sessionId = "pr-worker",
            kind = "permission",
            delegating = false,
            mirrorOf = "ix-source",
            createdAt = nowIso,
        )
        val host = hostFor(
            todos = listOf(externalPr),
            sessions = listOf(prSession),
            onOpen = {},
        )
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState()

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true) {
                    AssistantTrays(
                        host, trayState, listOf(mirrorCard), emptyList(), { 540.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                    )
                }
            }
        }
        rule.waitForIdle()

        // Must stay in the dedicated Parked tray despite the display mirror_of card (never NeedsYou or Running)
        rule.onAllNodes(hasText("1") and hasAnyAncestor(hasTestTag("assistant-entry-parked")), useUnmergedTree = true)
            .assertCountEquals(1)
        rule.onNodeWithTag("assistant-entry-parked").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("assistant-parked-row-todo-external-mirror").assertIsDisplayed()
    }

    @Test
    fun `renders queued state and after prerequisite hints in both details and overview without counting 48h shelved`() {
        val staleIso = Instant.now().minusSeconds(49 * 3600L).toString()
        val workerSession = Session(
            machineId = "box",
            sessionId = "worker-queued-test",
            title = "Backend worker",
            cwd = "/demo",
            state = "working",
            status = "working",
            activity = "Building API",
            updatedAt = nowIso,
        )
        val activeTask = Todo(
            id = "todo-active-q",
            title = "Build API endpoint",
            origin = "main",
            agents = listOf(TodoAgent(machineId = "box", sessionId = "worker-queued-test", title = "Backend worker")),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val queuedAfterTask = Todo(
            id = "todo-queued-after",
            title = "Update Android drawer",
            origin = "main",
            after = listOf("todo-active-q"),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val parkedExternalTask = Todo(
            id = "todo-external-q",
            title = "Upstream PR merge",
            origin = "main",
            supervision = Supervision(state = "parked"),
            prStatus = TodoPRStatus(url = "https://example.test/pr/42", state = "open", checks = "passing", review = "required"),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val shelvedTask = Todo(
            id = "todo-shelved-q",
            title = "Stale 48h task",
            origin = "main",
            createdAt = staleIso,
            updatedAt = staleIso,
        )

        val host = hostFor(
            todos = listOf(activeTask, queuedAfterTask, parkedExternalTask, shelvedTask),
            sessions = listOf(workerSession),
            onOpen = {},
        )
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState()

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 640.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                    )
                }
            }
        }
        rule.waitForIdle()

        // Open In progress tray (defaults to Details)
        rule.onNodeWithTag("assistant-entry-running").performClick()
        rule.waitForIdle()

        // Details shows Queued section with prerequisite hint, while 48h shelved stays folded separately
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("assistant-details-queued-header"))
        rule.onNodeWithTag("assistant-details-queued-header").assertIsDisplayed()
        rule.onNodeWithText("Queued (1)", useUnmergedTree = true).assertIsDisplayed()
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("assistant-progress-todo:todo-queued-after"))
        rule.onNodeWithTag("assistant-progress-todo:todo-queued-after").assertIsDisplayed()
        rule.onNodeWithText("Update Android drawer", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithText("Waiting on Build API endpoint", useUnmergedTree = true).assertIsDisplayed()

        // Scroll back to mode toggle and switch to Overview
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("assistant-running-mode-toggle"))
        rule.onNodeWithText("Overview", useUnmergedTree = true).performClick()
        rule.waitForIdle()

        rule.onNodeWithTag("assistant-overview-summary").assertIsDisplayed()
        rule.onNodeWithText("In progress: 1 · Queued: 1", useUnmergedTree = true).assertIsDisplayed()
        rule.onAllNodes(hasText("1") and hasAnyAncestor(hasTestTag("assistant-entry-parked")), useUnmergedTree = true)
            .assertCountEquals(1)
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("assistant-overview-item-todo-queued-after"))
        rule.onNodeWithTag("assistant-overview-queued-header").assertIsDisplayed()
        rule.onNodeWithTag("assistant-overview-item-todo-queued-after").assertIsDisplayed()
        rule.onNodeWithText("Waiting on Build API endpoint", useUnmergedTree = true).assertIsDisplayed()
    }

    @Test
    fun `single-step tasks distinguish projected queue from Not started`() {
        val projectedQueuedTask = Todo(
            id = "todo-queued-plain",
            title = "Prepare release checklist",
            origin = "main",
            view = TodoSummary(section = TodoListSection.Waiting, reason = TodoReason.Queued),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val undispatchedTask = Todo(
            id = "todo-undispatched",
            title = "Draft release notes",
            origin = "main",
            createdAt = nowIso,
            updatedAt = nowIso,
        )

        val host = hostFor(
            todos = listOf(projectedQueuedTask, undispatchedTask),
            sessions = emptyList(),
            onOpen = {},
        )
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState()

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 640.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                    )
                }
            }
        }
        rule.waitForIdle()

        rule.onNodeWithTag("assistant-entry-running").performClick()
        rule.waitForIdle()
        val detailsTag = "assistant-progress-todo:todo-undispatched"
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag(detailsTag))
        rule.onAllNodes(hasText("Not started") and hasAnyAncestor(hasTestTag(detailsTag)), useUnmergedTree = true)
            .assertCountEquals(1)
        rule.onNodeWithText("Overview", useUnmergedTree = true).performClick()
        rule.waitForIdle()

        val overviewTag = "assistant-overview-item-todo-undispatched"
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag(overviewTag))
        rule.onAllNodes(hasText("Not started") and hasAnyAncestor(hasTestTag(overviewTag)), useUnmergedTree = true)
            .assertCountEquals(1)
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("assistant-overview-item-todo-queued-plain"))
        rule.onNodeWithTag("assistant-overview-item-todo-queued-plain").assertIsDisplayed()
        rule.onAllNodes(
            hasText("Queued") and hasAnyAncestor(hasTestTag("assistant-overview-item-todo-queued-plain")),
            useUnmergedTree = true,
        ).assertCountEquals(1)
    }

    @Test
    fun `running tray preserves background records and shelved without quiet schedules or inflated badge`() {
        val staleIso = Instant.now().minusSeconds(60 * 3600).toString()
        val activeSession = Session(
            machineId = "m1",
            sessionId = "s-active-bg",
            title = "Active runner",
            state = "working",
            status = "working",
            activity = "Checking build",
        )
        val activeTask = Todo(
            id = "todo-active-bg",
            title = "Build release artifact",
            origin = "main",
            agents = listOf(TodoAgent("m1", "s-active-bg")),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val queuedTask = Todo(
            id = "todo-queued-bg",
            title = "Deploy staging build",
            origin = "main",
            after = listOf("todo-active-bg"),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val externalTask = Todo(
            id = "todo-external-bg",
            title = "Wait for upstream merge",
            origin = "main",
            supervision = Supervision(state = "parked"),
            prStatus = TodoPRStatus(url = "https://example.test/pr/43", state = "open", checks = "passing", review = "required"),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val shelvedTask = Todo(
            id = "todo-shelved-bg",
            title = "Old archived spike",
            origin = "main",
            createdAt = staleIso,
            updatedAt = staleIso,
        )

        val host = hostFor(
            todos = listOf(activeTask, queuedTask, externalTask, shelvedTask),
            sessions = listOf(activeSession),
            onOpen = {},
        )
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState()
        var backgroundClicks = 0

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true, style = AppStyle.Glass) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 640.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                        backgroundRecords = true, onBackground = { backgroundClicks++ },
                    )
                }
            }
        }
        rule.waitForIdle()

        // Running badge counts active + queued only (2), excluding parked, shelved, and backgroundRecords; Parked gets its own badge (1)
        rule.onAllNodes(hasText("2") and hasAnyAncestor(hasTestTag("assistant-entry-running")), useUnmergedTree = true)
            .assertCountEquals(1)
        rule.onAllNodes(hasText("1") and hasAnyAncestor(hasTestTag("assistant-entry-parked")), useUnmergedTree = true)
            .assertCountEquals(1)

        rule.onNodeWithTag("assistant-entry-running").performClick()
        rule.waitForIdle()

        // Details mode keeps active, queued, shelved, and background records — with no quiet schedules header
        rule.onNodeWithText("2 items", useUnmergedTree = true).assertIsDisplayed()
        rule.onAllNodesWithText("Supervision and schedules", substring = true, useUnmergedTree = true).assertCountEquals(0)
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("assistant-tray-shelved"))
        rule.onNodeWithTag("assistant-tray-shelved").assertIsDisplayed()
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("assistant-tray-background"))
        rule.onNodeWithTag("assistant-tray-background").assertIsDisplayed()
        rule.onNodeWithText("Background records", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithTag("assistant-tray-background").performClick()
        rule.waitForIdle()
        assertEquals(1, backgroundClicks)

        // Overview mode also preserves shelved and background records after active/queued/external sections
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("assistant-running-mode-toggle"))
        rule.onNodeWithText("Overview", useUnmergedTree = true).performClick()
        rule.waitForIdle()

        rule.onNodeWithText("In progress: 1 · Queued: 1", useUnmergedTree = true).assertIsDisplayed()
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("assistant-tray-shelved"))
        rule.onNodeWithTag("assistant-tray-shelved").assertIsDisplayed()
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("assistant-tray-background"))
        rule.onNodeWithTag("assistant-tray-background").assertIsDisplayed()
        rule.onNodeWithTag("assistant-tray-background").performClick()
        rule.waitForIdle()
        assertEquals(2, backgroundClicks)
    }

    @Test
    fun `running tray empty state respects actionable background records entry without leaving a blank drawer`() {
        val host = hostFor(
            todos = emptyList(),
            sessions = emptyList(),
            onOpen = {},
        )
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState().apply { expanded = AssistantTray.Running }
        val callbackState = mutableStateOf<(() -> Unit)?>(null)
        var backgroundClicks = 0
        callbackState.value = { backgroundClicks++ }

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true, style = AppStyle.Brief) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 540.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                        backgroundRecords = true, onBackground = callbackState.value,
                    )
                }
            }
        }
        rule.waitForIdle()

        // Actionable backgroundRecords row renders without a quiet schedules header and stays clickable
        rule.onNodeWithText("0 items", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithTag("assistant-tray-background").assertIsDisplayed()
        rule.onAllNodesWithText("Supervision and schedules", substring = true, useUnmergedTree = true).assertCountEquals(0)
        rule.onNodeWithTag("assistant-tray-background").performClick()
        rule.waitForIdle()
        assertEquals(1, backgroundClicks)

        // When onBackground is absent, the tray falls back to No tasks in progress rather than rendering a blank drawer
        callbackState.value = null
        rule.waitForIdle()
        rule.onAllNodesWithTag("assistant-tray-background").assertCountEquals(0)
        rule.onNodeWithText("No tasks in progress", useUnmergedTree = true).assertIsDisplayed()

        // Truly empty tray also shows No tasks in progress in Overview mode
        rule.onNodeWithText("Overview", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithText("No tasks in progress", useUnmergedTree = true).assertIsDisplayed()
    }

    @Test
    fun `running tray hides empty state when only not-started personal tasks exist in both details and overview modes`() {
        val personalFirst = Todo(
            id = "t-personal-only-1",
            title = "Renew passport",
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val personalSecond = Todo(
            id = "t-personal-only-2",
            title = "Book dentist",
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val host = hostFor(
            todos = listOf(personalFirst, personalSecond),
            sessions = emptyList(),
            onOpen = {},
        )
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState().apply { expanded = AssistantTray.Running }

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true, style = AppStyle.Brief) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 540.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                        backgroundRecords = false, onBackground = null,
                    )
                }
            }
        }
        rule.waitForIdle()

        // Drawer header excludes untouched personal tasks (runningCount == 0), yet renders Not started · 2 without empty copy
        rule.onNodeWithText("0 items", useUnmergedTree = true).assertIsDisplayed()

        // Details mode (default)
        rule.onNodeWithTag("assistant-running-not-started-header").assertIsDisplayed()
        rule.onNodeWithText("Not started \u00b7 2", useUnmergedTree = true).assertIsDisplayed()
        rule.onAllNodesWithText("No tasks in progress", useUnmergedTree = true).assertCountEquals(0)
        rule.onNodeWithTag("assistant-running-not-started-toggle").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("assistant-not-started-t-personal-only-1").assertIsDisplayed()
        rule.onNodeWithTag("assistant-not-started-t-personal-only-2").assertIsDisplayed()
        rule.onAllNodesWithText("No tasks in progress", useUnmergedTree = true).assertCountEquals(0)

        // Overview mode
        rule.onNodeWithText("Overview", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("assistant-running-not-started-header").assertIsDisplayed()
        rule.onNodeWithText("Not started \u00b7 2", useUnmergedTree = true).assertIsDisplayed()
        rule.onAllNodesWithText("No tasks in progress", useUnmergedTree = true).assertCountEquals(0)
    }

    @Test
    fun `overview parent summary shows root child wait reason instead of sibling after and expanded steps show wait reason and sibling queue`() {
        val parent = Todo(
            id = "c-wait-chain",
            title = "Ship overview wait fix",
            kind = "concern",
            origin = "main",
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val rootStep = Todo(
            id = "step-root-wait",
            title = "PR-1: Domain filtering",
            partOf = "c-wait-chain",
            origin = "main",
            supervision = Supervision(state = "parked"),
            wait = TodoWait(
                kind = TodoWaitKind.ExternalEvent,
                reason = "Waiting for upstream CI approval session_id=ses_99887766\nExtra details",
            ),
            view = TodoSummary(section = TodoListSection.Waiting, reason = TodoReason.Parked),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val siblingStep = Todo(
            id = "step-sibling-after",
            title = "PR-2: Drawer UI polish",
            partOf = "c-wait-chain",
            origin = "main",
            after = listOf("step-root-wait"),
            prerequisiteBlockers = listOf("step-root-wait"),
            wait = TodoWait(
                kind = TodoWaitKind.TodoHandoff,
                handoffTodoId = TodoID("step-root-wait"),
                waitingOn = "PR-1: Domain filtering",
                reason = "Waiting on PR-1: Domain filtering",
            ),
            view = TodoSummary(section = TodoListSection.Waiting, reason = TodoReason.Parked),
            createdAt = nowIso,
            updatedAt = nowIso,
        )

        val host = hostFor(
            todos = listOf(parent, rootStep, siblingStep),
            sessions = emptyList(),
            onOpen = {},
        )
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState().apply { expanded = AssistantTray.Running }

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true, style = AppStyle.Glass) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 640.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                    )
                }
            }
        }
        rule.waitForIdle()

        // Switch to Overview mode and open the external-waiting group
        rule.onNodeWithText("Overview", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("assistant-overview-external-toggle").performClick()
        rule.waitForIdle()

        // Parent summary shows root child's sanitized external wait reason (never hijacked by sibling after)
        rule.onNodeWithTag("assistant-overview-item-c-wait-chain").assertIsDisplayed()
        rule.onNodeWithText("Waiting for upstream CI approval", useUnmergedTree = true).assertIsDisplayed()
        rule.onAllNodesWithText("Waiting on PR-1: Domain filtering", useUnmergedTree = true).assertCountEquals(0)
        rule.onAllNodesWithText("ses_99887766", substring = true, useUnmergedTree = true).assertCountEquals(0)

        // Expand parent steps: root step displays its external wait reason (not Not started/Waiting),
        // while sibling step keeps its Queued · Waiting on PR-1 status
        rule.onNodeWithTag("assistant-overview-toggle-c-wait-chain").performClick()
        rule.waitForIdle()

        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("assistant-overview-step-step-root-wait"))
        rule.onNodeWithTag("assistant-overview-step-step-root-wait").assertIsDisplayed()
        rule.onAllNodes(
            hasText("Waiting for upstream CI approval") and hasAnyAncestor(hasTestTag("assistant-overview-step-step-root-wait")),
            useUnmergedTree = true,
        ).assertCountEquals(1)
        rule.onAllNodes(
            hasText("Not started") and hasAnyAncestor(hasTestTag("assistant-overview-step-step-root-wait")),
            useUnmergedTree = true,
        ).assertCountEquals(0)

        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("assistant-overview-step-step-sibling-after"))
        rule.onNodeWithTag("assistant-overview-step-step-sibling-after").assertIsDisplayed()
        rule.onAllNodes(
            hasText("Queued \u00b7 Waiting on PR-1: Domain filtering") and hasAnyAncestor(hasTestTag("assistant-overview-step-step-sibling-after")),
            useUnmergedTree = true,
        ).assertCountEquals(1)
    }

    @Test
    fun `formatOverviewStepStatus formats external wait reasons, PR blockers, parked review notes, and strips internal IDs`() {
        fun makeStep(
            todo: Todo,
            status: TriageStatus = TriageStatus.NotStarted,
            restStatus: TodoRestStatus? = null,
            waiting: Boolean = false,
            queued: Boolean = false,
            waitingOnTitles: List<String> = emptyList(),
            passiveExternal: Boolean = false,
            externalWaitReason: String? = null,
        ) = OverviewStep(
            todo = todo,
            done = false,
            cancelled = false,
            status = status,
            restStatus = restStatus,
            waiting = waiting,
            queued = queued,
            waitingOnTitles = waitingOnTitles,
            activity = null,
            supervisorReview = false,
            supervisorHandling = false,
            agentKey = null,
            agentTitle = null,
            passiveExternal = passiveExternal,
            externalWaitReason = externalWaitReason,
        )

        val steps = listOf(
            makeStep(
                todo = Todo(
                    id = "s-ext-reason",
                    title = "External event",
                    wait = TodoWait(kind = TodoWaitKind.ExternalEvent, reason = "Waiting on upstream deploy machine_id=host-99\nDetail"),
                ),
                restStatus = TodoRestStatus.Parked,
                passiveExternal = true,
            ) to "Waiting on upstream deploy",
            makeStep(
                todo = Todo(
                    id = "s-person",
                    title = "Person reply",
                    wait = TodoWait(kind = TodoWaitKind.PersonReply, waitingOn = "Alex"),
                ),
                restStatus = TodoRestStatus.Parked,
                passiveExternal = true,
            ) to "Waiting on Alex to reply",
            makeStep(
                todo = Todo(
                    id = "s-raw-target",
                    title = "Sanitized target",
                    wait = TodoWait(kind = TodoWaitKind.ExternalEvent, waitingOn = "ses_12345678", reason = "Waiting for review"),
                ),
                passiveExternal = true,
            ) to "Waiting for review",
            makeStep(
                todo = Todo(
                    id = "s-followup-wait",
                    title = "Follow-up parked",
                    wait = TodoWait(kind = TodoWaitKind.Parked, reason = "Hold for release window"),
                ),
                status = TriageStatus.FollowUp,
                passiveExternal = true,
            ) to "Hold for release window",
            makeStep(
                todo = Todo(
                    id = "s-waiting-with-reason",
                    title = "Waiting with reason",
                    wait = TodoWait(kind = TodoWaitKind.ExternalEvent, reason = "Waiting on staging lock"),
                ),
                status = TriageStatus.Waiting,
                waiting = true,
                passiveExternal = true,
            ) to "Waiting on staging lock",
            makeStep(
                todo = Todo(id = "s-waiting-plain", title = "Plain waiting"),
                status = TriageStatus.Waiting,
                waiting = true,
            ) to "Waiting",
            makeStep(
                todo = Todo(
                    id = "s-parked-note",
                    title = "Parked note",
                    supervision = Supervision(
                        state = "parked",
                        reviews = listOf(TaskReview(at = nowIso, verdict = "parked", note = "Paused until Monday")),
                    ),
                ),
                restStatus = TodoRestStatus.Parked,
                passiveExternal = true,
                externalWaitReason = "Paused until Monday",
            ) to "Paused until Monday",
            makeStep(
                todo = Todo(id = "s-pr-review", title = "Open PR"),
                restStatus = TodoRestStatus.PrInReview,
                passiveExternal = true,
            ) to "PR waiting for review",
            makeStep(
                todo = Todo(id = "s-queued", title = "Sibling queued"),
                queued = true,
                waitingOnTitles = listOf("PR-1: Domain API"),
            ) to "Queued \u00b7 Waiting on PR-1: Domain API",
        )

        val actual = mutableListOf<String>()
        rule.setContent {
            actual.clear()
            PersonaTheme(reduceMotion = true) {
                for ((step, _) in steps) {
                    actual += formatOverviewStepStatus(step)
                }
            }
        }
        rule.waitForIdle()

        assertEquals(steps.map { it.second }, actual)
    }
}
