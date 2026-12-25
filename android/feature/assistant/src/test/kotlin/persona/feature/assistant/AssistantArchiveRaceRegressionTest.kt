package persona.feature.assistant

import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.hasClickAction
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithContentDescription
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.test.swipeLeft
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.IOException
import java.util.concurrent.atomic.AtomicBoolean
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runTest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.HubScope
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.AssistantNotes
import persona.core.contracts.api.AssistantRepository
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.DraftKey
import persona.core.contracts.api.DraftRepository
import persona.core.contracts.api.DraftSnapshot
import persona.core.contracts.api.MainConversationSender
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduledTask
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.AppStyle
import persona.core.designsystem.FeedbackAction
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.JToastState
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.LocalHomeDrawer
import persona.core.designsystem.PersonaTheme

@OptIn(ExperimentalCoroutinesApi::class)
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1200dp-xhdpi")
class AssistantArchiveRaceRegressionTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()
    private val uiScope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)

    @After
    fun tearDown() {
        uiScope.cancel()
    }

    private val main = Session(machineId = "hub", sessionId = "main", title = "Main chat", assistant = true)
    private val first = Session(machineId = "hub", sessionId = "a", title = "First task", assistant = true)
    private val second = Session(machineId = "hub", sessionId = "b", title = "Second task", assistant = true)
    private val old = Session(machineId = "hub", sessionId = "old", title = "Old chat", archived = true, assistant = true)
    private val older = Session(machineId = "hub", sessionId = "older", title = "Older chat", archived = true, assistant = true)

    @Test
    fun loadArchivedIgnoresOutOfOrderStaleResponses() = runTest {
        var calls = 0
        val slowFirstCall = CompletableDeferred<List<Session>>()
        val fastSecondCall = CompletableDeferred<List<Session>>()
        val management = object : BaseFakeManagement() {
            override suspend fun archivedConversations(): List<Session> = when (++calls) {
                1 -> slowFirstCall.await()
                else -> fastSecondCall.await()
            }
        }
        val repository = object : AssistantRepository {
            override val assistant = MutableStateFlow(AssistantSnapshot(main.key, listOf(main)))
            override suspend fun refresh() = Unit
        }
        val history = ConversationHistory(management, repository)

        val firstLoad = async { history.loadArchived() }
        runCurrent()
        val secondLoad = async { history.loadArchived() }
        runCurrent()

        // Newer call finishes first after `older` was unarchived.
        fastSecondCall.complete(listOf(old))
        secondLoad.await()
        assertEquals(listOf(old.key), history.archived?.map { it.key })

        // Older in-flight call finishes late with stale list still containing `older`: must be ignored.
        slowFirstCall.complete(listOf(old, older))
        firstLoad.await()
        assertEquals(listOf(old.key), history.archived?.map { it.key })
    }

    @Test
    fun unarchiveKeepsRestoringUntilSnapshotAndArchivedListConverge() = runTest {
        var archivedList = listOf(old, older)
        val snapshotState = MutableStateFlow(AssistantSnapshot(main.key, listOf(main)))
        val repository = object : AssistantRepository {
            override val assistant = snapshotState
            override suspend fun refresh() {
                // Simulate refresh returning before snapshot converges.
            }
        }
        val management = object : BaseFakeManagement() {
            override suspend fun unarchiveConversation(session: SessionKey) = Unit
            override suspend fun archivedConversations(): List<Session> = archivedList
        }
        val history = ConversationHistory(management, repository)
        history.loadArchived()
        assertEquals(listOf(old.key, older.key), history.shownArchived(openKeys(snapshotState.value.conversations)).map { it.key })

        // Unarchive succeeds on hub, but both snapshot and archivedConversations() still lag on 1st read.
        val result = history.unarchive(older.key)
        assertTrue(result.isSuccess)
        assertTrue(older.key in history.restoring)
        assertEquals(listOf(old.key), history.shownArchived(openKeys(snapshotState.value.conversations)).map { it.key })

        // Once archived list omits `older` AND open snapshot includes `older`, `restoring` clears cleanly.
        archivedList = listOf(old)
        snapshotState.value = AssistantSnapshot(main.key, listOf(main, older.copy(archived = false)))
        history.loadArchived()
        history.settle(snapshotState.value.conversations + archivedList, snapshotState.value.conversations)
        assertFalse(older.key in history.restoring)
        assertEquals(listOf(old.key), history.shownArchived(openKeys(snapshotState.value.conversations)).map { it.key })
    }

    @Test
    fun inFlightUndoFailureRefreshesAndConvergesRepositoryBackToServerArchivedState() = runTest {
        // The archive POST is still in flight when Undo lands; the archive then succeeds while the replacement
        // unarchive fails. Reproduces the #33698 P0-1 drift where the failed unarchive fence rolls the row back to
        // its original archived=false value and the archive coroutine skipped its refresh because undo was requested.
        val archiveGate = CompletableDeferred<Unit>()
        val errors = mutableListOf<Throwable>()
        val management = object : BaseFakeManagement() {
            override suspend fun archiveConversation(session: SessionKey) {
                archiveGate.await()
            }
            override suspend fun unarchiveConversation(session: SessionKey) {
                throw IOException("unarchive down")
            }
        }
        val repository = DriftArchiveRepository(
            initial = AssistantSnapshot(main.key, listOf(main, first)),
            archivedKey = first.key,
        )
        var hideCount = 0
        var commitCount = 0
        val interaction = ConversationArchiveCoordinator.Interaction(
            hide = { hideCount += 1 },
            reveal = {},
            commit = { commitCount += 1 },
            isActive = { true },
            moveAway = { second.key },
            moveBack = {},
        )
        val coordinator = ConversationArchiveCoordinator(
            scope = this,
            repository = repository,
            management = management,
            haptics = {},
            feedback = null,
            toast = JToastState(),
            presentError = { errors += it },
        )

        val handle = coordinator.archive(first.key, "Archived", "Undo", interaction)
        runCurrent()
        coordinator.undo(handle)
        runCurrent()
        archiveGate.complete(Unit)
        runCurrent()
        advanceUntilIdle()

        assertEquals(1, errors.size)
        // The failure path must re-read the hub instead of trusting the rolled-back fence projection.
        assertTrue(repository.refreshCount >= 1)
        val row = repository.assistant.value.conversations.first { it.key == first.key }
        assertTrue("local snapshot must converge to the hub's archived state, not archived=false drift", row.archived)
        // Initial hide plus the failure re-hide; the archive never committed because undo owned it, so the failure
        // convergence commits the mask exactly once.
        assertEquals(2, hideCount)
        assertEquals(1, commitCount)
    }

    @Test
    fun sidebarArchiveRefreshErrorDoesNotBounceRowOrShowFailureAfterArchiveSucceeded() {
        val choice = AssistantManagerChoice.current.value
        var snapshot by mutableStateOf(
            AssistantSnapshot(
                mainSession = main.key,
                conversations = listOf(main, first),
                manager = choice.manager,
                managerId = choice.shown,
            ),
        )
        val archivedCalls = mutableListOf<SessionKey>()
        val notices = mutableListOf<Pair<String, FeedbackStyle>>()
        val failures = mutableListOf<Throwable>()
        val management = object : BaseFakeManagement() {
            override suspend fun archiveConversation(session: SessionKey) {
                archivedCalls += session
            }
            override suspend fun archivedConversations(): List<Session> =
                if (first.key in archivedCalls) listOf(first.copy(archived = true)) else emptyList()
        }
        val repository = object : AssistantRepository {
            override val assistant = MutableStateFlow(snapshot)
            override suspend fun refresh() {
                throw IOException("transient refresh failure")
            }
        }
        val feedback = object : AppFeedback {
            override fun failure(failure: Throwable, operation: Boolean): Boolean {
                failures += failure
                return true
            }
            override fun notice(message: String): Boolean = false
            override fun notice(message: String, style: FeedbackStyle): Boolean {
                notices += message to style
                return true
            }
            override fun notice(message: String, action: FeedbackAction, style: FeedbackStyle): Boolean {
                notices += message to style
                return true
            }
        }
        val drafts = object : DraftRepository {
            override fun observe(key: DraftKey): Flow<DraftSnapshot> =
                flowOf(DraftSnapshot(HubScope("hub", "gen"), key))
            override suspend fun read(key: DraftKey): DraftSnapshot =
                DraftSnapshot(HubScope("hub", "gen"), key)
            override suspend fun save(key: DraftKey, text: String, expectedVersion: Long): DraftSnapshot =
                DraftSnapshot(HubScope("hub", "gen"), key, text, expectedVersion + 1)
        }
        val mainSender = object : MainConversationSender {
            override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
            override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?) = Unit
        }
        val bindings = AssistantHostBindings(
            identity = "test", management = management, drafts = drafts, coroutineScope = uiScope,
            phoneToolsAvailable = false, machines = emptyList(), conversations = repository, mainSender = mainSender,
            chatContent = { _, _ -> },
        )
        rule.setFlatSidebarContent {
            PersonaTheme(style = AppStyle.Glass, reduceMotion = true) {
                CompositionLocalProvider(
                    LocalAssistantHost provides bindings,
                    LocalAppFeedback provides feedback,
                ) {
                    Box(Modifier.width(400.dp).height(1200.dp)) {
                        AssistantSidebarContent(
                            snapshot, repository, main.key, uiScope, demo = false,
                            onOpen = {}, onAction = {}, onSettings = {},
                            onInbox = {}, onKnowledge = {}, onTodos = {}, todoCount = 0, showTodos = false,
                            inboxCount = 0, settingsCount = 0, settingsDot = false, settingsBadge = null,
                            pages = emptyList(), onPage = {}, onRetired = {},
                        )
                    }
                }
            }
        }

        rule.onAllNodesWithContentDescription("Chat actions")[0].performClick()
        rule.onNodeWithText("Archive").performClick()
        rule.waitForIdle()

        // Archive POST succeeded: row stays hidden even though refresh() threw, and no failure toast/banner appears.
        assertEquals(listOf(first.key), archivedCalls)
        assertTrue(failures.isEmpty())
        assertEquals(listOf("Archived" to FeedbackStyle.Success), notices)
        rule.onAllNodesWithText(first.title!!).assertCountEquals(0)

        // When snapshot later converges without `first`, row remains archived cleanly.
        rule.runOnIdle {
            val converged = snapshot.copy(conversations = listOf(main))
            snapshot = converged
            repository.assistant.value = converged
        }
        rule.waitForIdle()
        rule.onAllNodesWithText(first.title!!).assertCountEquals(0)
    }

    @Test
    fun sidebarCommitArchivingClearsMaskImmediatelyWhenFenceAlreadyProjectedArchived() {
        // Third-round review P1: the standalone sidebar's commit hook called commitArchiving(key) without the current
        // open list, so a fence that had already projected archived=true only moved the key to settledArchiving while
        // the optimistic archiving mask stayed set. A later remote unarchive (another device) then left the row hidden
        // forever and the second archive gesture was swallowed by the `key in history.archiving` guard.
        val choice = AssistantManagerChoice.current.value
        val snapshotState = MutableStateFlow(
            AssistantSnapshot(
                mainSession = main.key,
                conversations = listOf(main, first),
                manager = choice.manager,
                managerId = choice.shown,
            ),
        )
        val archivedCalls = mutableListOf<SessionKey>()
        val refreshEntered = AtomicBoolean(false)
        val refreshGate = CompletableDeferred<Unit>()
        val management = object : BaseFakeManagement() {
            override suspend fun archiveConversation(session: SessionKey) {
                archivedCalls += session
            }
        }
        // Mirrors RealAssistantRepository's fence: beginConversationArchive projects the archive immediately. The
        // refresh parks on a gate so the test releases it only after the archive POST is recorded, then lets the
        // transient failure surface; convergence already matches the fence projection.
        val repository = object : AssistantRepository {
            override val assistant = snapshotState
            override suspend fun refresh() {
                refreshEntered.set(true)
                refreshGate.await()
                throw IOException("transient refresh failure")
            }
            override suspend fun beginConversationArchive(
                session: SessionKey, archived: Boolean,
            ): suspend (Boolean) -> Unit {
                snapshotState.value = snapshotState.value.copy(
                    conversations = snapshotState.value.conversations.map { row ->
                        if (row.key == session) row.copy(archived = archived) else row
                    },
                )
                return { _ -> }
            }
        }
        val feedback = object : AppFeedback {
            override fun failure(failure: Throwable, operation: Boolean): Boolean = true
            override fun notice(message: String): Boolean = true
            override fun notice(message: String, style: FeedbackStyle): Boolean = true
            override fun notice(message: String, action: FeedbackAction, style: FeedbackStyle): Boolean = true
        }
        val drafts = object : DraftRepository {
            override fun observe(key: DraftKey): Flow<DraftSnapshot> =
                flowOf(DraftSnapshot(HubScope("hub", "gen"), key))
            override suspend fun read(key: DraftKey): DraftSnapshot =
                DraftSnapshot(HubScope("hub", "gen"), key)
            override suspend fun save(key: DraftKey, text: String, expectedVersion: Long): DraftSnapshot =
                DraftSnapshot(HubScope("hub", "gen"), key, text, expectedVersion + 1)
        }
        val mainSender = object : MainConversationSender {
            override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
            override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?) = Unit
        }
        val bindings = AssistantHostBindings(
            identity = "test", management = management, drafts = drafts, coroutineScope = uiScope,
            phoneToolsAvailable = false, machines = emptyList(), conversations = repository, mainSender = mainSender,
            chatContent = { _, _ -> },
        )
        rule.setFlatSidebarContent {
            PersonaTheme(style = AppStyle.Glass, reduceMotion = true) {
                CompositionLocalProvider(
                    LocalAssistantHost provides bindings,
                    LocalAppFeedback provides feedback,
                ) {
                    val snapshot by repository.assistant.collectAsState()
                    Box(Modifier.width(400.dp).height(1200.dp)) {
                        AssistantSidebarContent(
                            snapshot, repository, main.key, uiScope, demo = false,
                            onOpen = {}, onAction = {}, onSettings = {},
                            onInbox = {}, onKnowledge = {}, onTodos = {}, todoCount = 0, showTodos = false,
                            inboxCount = 0, settingsCount = 0, settingsDot = false, settingsBadge = null,
                            pages = emptyList(), onPage = {}, onRetired = {},
                        )
                    }
                }
            }
        }

        rule.waitForIdle()
        rule.onAllNodesWithContentDescription("Chat actions")[0].performClick()
        rule.onNodeWithText("Archive").performClick()
        rule.waitUntil(5_000) { refreshEntered.get() }
        assertEquals(listOf(first.key), archivedCalls)

        // Release refresh; the already-projected archived snapshot converges and commit() clears the mask with the
        // current open list. Pump the main queue so the whole chain, including the main-dispatcher commit, settles.
        refreshGate.complete(Unit)
        rule.waitForIdle()
        rule.waitForIdle()
        rule.onAllNodesWithText(first.title!!).assertCountEquals(0)

        // Another device restores the conversation. The row must reappear immediately instead of staying masked.
        rule.runOnIdle {
            snapshotState.value = AssistantSnapshot(
                mainSession = main.key,
                conversations = listOf(main, first.copy(archived = false, updatedAt = "2026-12-23T12:00:00Z")),
                manager = choice.manager,
                managerId = choice.shown,
            )
        }
        rule.waitUntil(5_000) {
            rule.onAllNodesWithText(first.title!!).fetchSemanticsNodes().size == 1
        }
        rule.onAllNodesWithText(first.title!!).assertCountEquals(1)

        // The archiving guard must no longer swallow the second gesture: archiving the reappeared row emits again.
        rule.onAllNodesWithContentDescription("Chat actions")[0].performClick()
        rule.onNodeWithText("Archive").performClick()
        rule.waitUntil(5_000) { archivedCalls.size == 2 }
        assertEquals(listOf(first.key, first.key), archivedCalls)
    }

    @Test
    fun sidebarArchiveWhileSecondaryPageInFrontDoesNotOpenOrSwitchPage() {
        val choice = AssistantManagerChoice.current.value
        val snapshot = AssistantSnapshot(
            mainSession = main.key,
            conversations = listOf(main, first),
            manager = choice.manager,
            managerId = choice.shown,
        )
        val opened = mutableListOf<SessionKey>()
        val actions = mutableListOf<AssistantSidebarAction>()
        val archivedCalls = mutableListOf<SessionKey>()
        val management = object : BaseFakeManagement() {
            override suspend fun archiveConversation(session: SessionKey) {
                archivedCalls += session
            }
        }
        val repository = object : AssistantRepository {
            override val assistant = MutableStateFlow(snapshot)
            override suspend fun refresh() = Unit
        }
        val feedback = object : AppFeedback {
            override fun failure(failure: Throwable, operation: Boolean): Boolean = false
            override fun notice(message: String): Boolean = true
            override fun notice(message: String, style: FeedbackStyle): Boolean = true
            override fun notice(message: String, action: FeedbackAction, style: FeedbackStyle): Boolean = true
        }
        val drafts = object : DraftRepository {
            override fun observe(key: DraftKey): Flow<DraftSnapshot> =
                flowOf(DraftSnapshot(HubScope("hub", "gen"), key))
            override suspend fun read(key: DraftKey): DraftSnapshot =
                DraftSnapshot(HubScope("hub", "gen"), key)
            override suspend fun save(key: DraftKey, text: String, expectedVersion: Long): DraftSnapshot =
                DraftSnapshot(HubScope("hub", "gen"), key, text, expectedVersion + 1)
        }
        val mainSender = object : MainConversationSender {
            override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
            override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?) = Unit
        }
        val bindings = AssistantHostBindings(
            identity = "test", management = management, drafts = drafts, coroutineScope = uiScope,
            phoneToolsAvailable = false, machines = emptyList(), conversations = repository, mainSender = mainSender,
            chatContent = { _, _ -> },
        )
        rule.setFlatSidebarContent {
            PersonaTheme(style = AppStyle.Glass, reduceMotion = true) {
                CompositionLocalProvider(
                    LocalAssistantHost provides bindings,
                    LocalAppFeedback provides feedback,
                ) {
                    Box(Modifier.width(400.dp).height(1200.dp)) {
                        // The Inbox place is in front, not the conversation page.
                        AssistantSidebarContent(
                            snapshot, repository, first.key, uiScope, demo = false,
                            onOpen = { opened += it }, onAction = { actions += it }, onSettings = {},
                            onInbox = {}, onKnowledge = {}, onTodos = {}, todoCount = 0, showTodos = false,
                            inboxCount = 0, settingsCount = 0, settingsDot = false, settingsBadge = null,
                            pages = emptyList(), onPage = {}, onRetired = {},
                            shadedPlace = AssistantSidebarShade.Inbox,
                        )
                    }
                }
            }
        }

        rule.onAllNodesWithContentDescription("Chat actions")[0].performClick()
        rule.onNodeWithText("Archive").performClick()
        rule.waitForIdle()

        // The archive write still happens, but no navigation must move the user off the Inbox page.
        assertEquals(listOf(first.key), archivedCalls)
        assertTrue(opened.isEmpty())
        assertTrue(actions.isEmpty())
    }

    @Test
    fun failedUndoSettlesThenReArchiveCommitsTheNewMaskWithoutStaleError() = runTest {
        // Continuous archive -> undo (unarchive fails against the drifted fence) -> re-archive. The first failure
        // reconciles to the hub's archived state; the second archive is a fresh generation that owns its own mask.
        val errors = mutableListOf<Throwable>()
        val management = object : BaseFakeManagement() {
            override suspend fun unarchiveConversation(session: SessionKey) {
                throw IOException("unarchive down")
            }
        }
        val repository = DriftArchiveRepository(
            initial = AssistantSnapshot(main.key, listOf(main, first)),
            archivedKey = first.key,
        )
        var hideOne = 0
        var revealOne = 0
        var commitOne = 0
        val interactionOne = ConversationArchiveCoordinator.Interaction(
            hide = { hideOne += 1 },
            reveal = { revealOne += 1 },
            commit = { commitOne += 1 },
            isActive = { false },
            moveAway = { second.key },
            moveBack = {},
        )
        val coordinator = ConversationArchiveCoordinator(
            scope = this,
            repository = repository,
            management = management,
            haptics = {},
            feedback = null,
            toast = JToastState(),
            presentError = { errors += it },
        )

        val handleOne = coordinator.archive(first.key, "Archived", "Undo", interactionOne)
        runCurrent()
        advanceUntilIdle()
        coordinator.undo(handleOne)
        runCurrent()
        advanceUntilIdle()

        assertEquals(1, errors.size)
        // Archive commit plus the failed-undo authoritative convergence commit.
        assertEquals(2, commitOne)
        assertEquals(1, revealOne)

        var hideTwo = 0
        var revealTwo = 0
        var commitTwo = 0
        val interactionTwo = ConversationArchiveCoordinator.Interaction(
            hide = { hideTwo += 1 },
            reveal = { revealTwo += 1 },
            commit = { commitTwo += 1 },
            isActive = { false },
            moveAway = { null },
            moveBack = {},
        )
        coordinator.archive(first.key, "Archived again", "Undo", interactionTwo)
        runCurrent()
        advanceUntilIdle()

        assertEquals(1, hideTwo)
        assertEquals(1, commitTwo)
        assertEquals(0, revealTwo)
        // The re-archive succeeds and must not surface another stale failure.
        assertEquals(1, errors.size)
    }

    @Test
    fun sidebarConversationRowSupportsGentleRevealTapCollapseAndFullSwipeArchive() {
        val archived = mutableListOf<Session>()
        val openedChats = mutableListOf<Any>()
        val groups = ConversationGroups(
            main = main,
            directions = emptyList(),
            others = listOf(first, second),
            names = emptyMap(),
            recent = listOf(first, second),
        )
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, reduceMotion = true) {
                CompositionLocalProvider(LocalHomeDrawer provides true) {
                    Box(Modifier.width(340.dp).height(1000.dp)) {
                        AssistantDrawer(
                            query = "", onQuery = {}, groups = groups, active = main.key, hasMain = true,
                            onEnd = null, onMain = {}, onOpen = { openedChats.add(it) }, onInfo = {},
                            onNew = {}, onSettings = {}, onArchive = { archived.add(it) }, onLeader = {},
                        )
                    }
                }
            }
        }

        // 1. Gentle swipe left reveals the Archive button without archiving or opening the conversation. Moved slowly so
        // it stays below the decisive high-speed flick threshold (#33698).
        rule.onNode(hasText(first.title!!) and hasClickAction()).performTouchInput {
            val y = centerY
            down(Offset(width * 0.80f, y))
            repeat(6) { moveBy(Offset(-width * 0.35f / 6f, 0f), delayMillis = 100) }
            up()
        }
        rule.waitForIdle()
        assertTrue(archived.isEmpty())
        assertTrue(openedChats.isEmpty())
        rule.onAllNodes(hasText("Archive") and hasClickAction()).assertCountEquals(1)

        // 2. Tapping the shifted row body collapses the button without opening the chat or archiving.
        rule.onNode(hasText(first.title!!) and hasClickAction()).performTouchInput {
            val pos = Offset(right * 0.30f, centerY)
            down(pos)
            up()
        }
        rule.waitForIdle()
        assertTrue(archived.isEmpty())
        assertTrue(openedChats.isEmpty())
        rule.onAllNodes(hasText("Archive") and hasClickAction()).assertCountEquals(0)

        // 3. Gentle swipe left again and tapping the revealed Archive button archives the conversation.
        rule.onNode(hasText(first.title!!) and hasClickAction()).performTouchInput {
            val y = centerY
            down(Offset(width * 0.80f, y))
            repeat(6) { moveBy(Offset(-width * 0.35f / 6f, 0f), delayMillis = 100) }
            up()
        }
        rule.waitForIdle()
        rule.onNode(hasText("Archive") and hasClickAction()).performClick()
        rule.waitForIdle()
        assertEquals(listOf(first), archived)
        assertTrue(openedChats.isEmpty())

        // 4. Deep full swipe left on the second row triggers archive directly.
        rule.onNode(hasText(second.title!!) and hasClickAction()).performTouchInput { swipeLeft() }
        rule.waitForIdle()
        assertEquals(listOf(first, second), archived)
    }

    /**
     * Semantic stand-in for [persona.core.data.RealAssistantRepository]'s archive fence rollback: a replacement
     * unarchive intent inherits the original pre-archive row, and a `false` finisher restores it with
     * `archived = false` even though the hub already archived the conversation. [refresh] re-reads the hub, where the
     * archive has landed.
     */
    private class DriftArchiveRepository(
        initial: AssistantSnapshot,
        private val archivedKey: SessionKey,
    ) : AssistantRepository {
        override val assistant = MutableStateFlow(initial)
        var refreshCount = 0
        private var originalPrior: Session? = null

        override suspend fun refresh() {
            refreshCount += 1
            assistant.value = assistant.value.copy(
                conversations = assistant.value.conversations.map {
                    if (it.key == archivedKey) it.copy(archived = true) else it
                },
            )
        }

        override suspend fun beginConversationArchive(
            session: SessionKey,
            archived: Boolean,
        ): suspend (Boolean) -> Unit {
            val current = assistant.value.conversations.firstOrNull { it.key == session }
            // The first (archive) fence captures the server row; a chained undo fence inherits that same original
            // prior instead of the optimistic projection, matching RealAssistantRepository.
            if (originalPrior == null) originalPrior = current?.copy(archived = false)
            assistant.value = assistant.value.copy(
                conversations = assistant.value.conversations.map {
                    if (it.key == session) it.copy(archived = archived) else it
                },
            )
            return { succeeded ->
                if (!succeeded) {
                    val restore = originalPrior ?: current
                    assistant.value = assistant.value.copy(
                        conversations = assistant.value.conversations.map {
                            if (it.key == session && restore != null) restore else it
                        },
                    )
                }
            }
        }
    }

    private open class BaseFakeManagement : AssistantManagement {
        override fun forManager(manager: String?): AssistantManagement = this
        override suspend fun warm() = Unit
        override suspend fun endConversation(session: SessionKey) = Unit
        override suspend fun archiveConversation(session: SessionKey) = Unit
        override suspend fun unarchiveConversation(session: SessionKey) = Unit
        override suspend fun archivedConversations(): List<Session> = emptyList()
        override suspend fun renameConversation(session: SessionKey, title: String) = Unit
        override suspend fun tasks(): List<ScheduledTask> = emptyList()
        override suspend fun saveTask(task: ScheduledTask): ScheduledTask = task
        override suspend fun deleteTask(id: String) = Unit
        override suspend fun runTask(id: String): SessionKey = SessionKey("hub", "task")
        override suspend fun freshTask(id: String): ScheduledTask = error("Unexpected")
        override suspend fun runs(): List<Run> = emptyList()
        override suspend fun notes() = AssistantNotes()
        override suspend fun setNotes(text: String) = Unit
        override suspend fun memory(): List<MemoryFile> = emptyList()
        override suspend fun saveMemory(name: String, content: String) = Unit
        override suspend fun deleteMemory(name: String) = Unit
    }
}
