package persona.feature.assistant

import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasAnyDescendant
import androidx.compose.ui.test.hasClickAction
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.longClick
import androidx.compose.ui.test.onAllNodesWithContentDescription
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.test.swipeLeft
import androidx.compose.ui.unit.dp
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.flowOf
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
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduledTask
import persona.core.designsystem.AppStyle
import persona.core.designsystem.JShellDrawer
import persona.core.designsystem.LocalHomeDrawer
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.SwipeRowMark
import persona.core.navigation.AppTab
import persona.core.navigation.Navigator

/**
 * Leader (常驻) conversations must not register left-swipe archive (`SwipeRowMark`) so swiping left over the pinned
 * section closes the sidebar drawer smoothly, while keeping long-press / `⋯` menu archive behind an explicit
 * confirmation `JDialog` across both `AssistantSidebarContent` and `AssistantScreen`.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "zh-w400dp-h1500dp")
class LeaderArchiveGuardTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    @After fun close() { scope.cancel() }

    private val main = Session(machineId = "hub", sessionId = "main", title = "主对话", status = "idle", assistant = true)
    private val lead = Session(machineId = "hub", sessionId = "lead-a", title = "增长会话", status = "idle", assistant = true)
    private val chat = Session(machineId = "hub", sessionId = "chat-b", title = "周末安排", status = "idle", assistant = true)
    private val chat2 = Session(machineId = "hub", sessionId = "chat-c", title = "日常速记", status = "idle", assistant = true)

    private val drafts = object : DraftRepository {
        override fun observe(key: DraftKey): Flow<DraftSnapshot> =
            flowOf(DraftSnapshot(HubScope("hub", "gen"), key))
        override suspend fun read(key: DraftKey): DraftSnapshot =
            DraftSnapshot(HubScope("hub", "gen"), key)
        override suspend fun save(key: DraftKey, text: String, expectedVersion: Long): DraftSnapshot =
            DraftSnapshot(HubScope("hub", "gen"), key, text, expectedVersion + 1)
    }

    private val mainSender = object : MainConversationSender {
        override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
        override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?) =
            error("Unexpected send")
    }

    private val navigator = object : Navigator {
        override fun navigate(key: NavKey) = Unit
        override fun back() = Unit
        override fun selectTab(tab: AppTab) = Unit
    }

    private fun hasSwipeRowMark() = SemanticsMatcher.keyIsDefined(SwipeRowMark)

    @Test fun leaderRowHasNoSwipeRowMarkAndSwipeLeftDoesNotArchiveInNarrowDrawer() {
        val archived = mutableListOf<Session>()
        val groups = ConversationGroups(
            main = main,
            directions = listOf(lead),
            others = listOf(chat),
            names = mapOf(lead.sessionId to "增长方向"),
            recent = listOf(chat),
        )
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, reduceMotion = true) {
                CompositionLocalProvider(LocalHomeDrawer provides true) {
                    Box(Modifier.width(340.dp).height(1000.dp)) {
                        AssistantDrawer(
                            query = "", onQuery = {}, groups = groups, active = main.key, hasMain = true,
                            onEnd = null, onMain = {}, onOpen = {}, onInfo = {}, onNew = {}, onSettings = {},
                            onArchive = { archived += it }, onLeader = {},
                        )
                    }
                }
            }
        }
        rule.onAllNodes(hasSwipeRowMark() and hasAnyDescendant(hasText("增长方向"))).assertCountEquals(0)
        rule.onAllNodes(hasSwipeRowMark() and hasAnyDescendant(hasText("周末安排"))).assertCountEquals(1)

        rule.onNode(hasText("增长方向") and hasClickAction()).performTouchInput { swipeLeft() }
        rule.waitForIdle()
        assertEquals(emptyList<Session>(), archived)

        rule.onNode(hasText("周末安排") and hasClickAction()).performTouchInput { swipeLeft() }
        rule.waitForIdle()
        assertEquals(listOf(chat), archived)
    }

    @Test fun leaderRowHasNoSwipeRowMarkAndSwipeLeftDoesNotArchiveInWideAndHomeDrawers() {
        val archived = mutableListOf<Session>()
        val groups = ConversationGroups(
            main = main,
            directions = listOf(lead),
            others = listOf(chat),
            names = mapOf(lead.sessionId to "增长方向"),
            recent = listOf(chat),
        )
        var homeDrawer by mutableStateOf(false)
        rule.setContent {
            PersonaTheme(style = AppStyle.Brief, reduceMotion = true) {
                CompositionLocalProvider(LocalHomeDrawer provides homeDrawer) {
                    Box(Modifier.width(340.dp).height(1000.dp)) {
                        AssistantDrawer(
                            query = "", onQuery = {}, groups = groups, active = main.key, hasMain = true,
                            onEnd = null, onMain = {}, onOpen = {}, onInfo = {}, onNew = {}, onSettings = {},
                            onArchive = { archived += it }, onLeader = {}, fullWindowSearch = true,
                        )
                    }
                }
            }
        }
        // Standard wide list (compact = false, LocalHomeDrawer = false)
        rule.onAllNodes(hasSwipeRowMark() and hasAnyDescendant(hasText("增长方向"))).assertCountEquals(0)
        rule.onAllNodes(hasSwipeRowMark() and hasAnyDescendant(hasText("周末安排"))).assertCountEquals(1)
        rule.onNode(hasText("增长方向") and hasClickAction()).performTouchInput { swipeLeft() }
        rule.waitForIdle()
        assertEquals(emptyList<Session>(), archived)
        rule.onNode(hasText("周末安排") and hasClickAction()).performTouchInput { swipeLeft() }
        rule.waitForIdle()
        assertEquals(listOf(chat), archived)

        // Wide home drawer (compact = false, LocalHomeDrawer = true)
        archived.clear()
        rule.runOnIdle { homeDrawer = true }
        rule.waitForIdle()
        rule.onAllNodes(hasSwipeRowMark() and hasAnyDescendant(hasText("增长方向"))).assertCountEquals(0)
        rule.onAllNodes(hasSwipeRowMark() and hasAnyDescendant(hasText("周末安排"))).assertCountEquals(1)
        rule.onNode(hasText("增长方向") and hasClickAction()).performTouchInput { swipeLeft() }
        rule.waitForIdle()
        assertEquals(emptyList<Session>(), archived)
        rule.onNode(hasText("周末安排") and hasClickAction()).performTouchInput { swipeLeft() }
        rule.waitForIdle()
        assertEquals(listOf(chat), archived)
    }

    @Test fun leaderRowInSearchResultsHasNoSwipeRowMarkEvenWhenDirectionsFilteredOut() {
        val archived = mutableListOf<Session>()
        val directionName = "增长方向"
        val snapshot = AssistantSnapshot(
            mainSession = main.key,
            conversations = listOf(main, lead, chat),
            leaders = listOf(lead.sessionId),
            directionNames = mapOf(lead.sessionId to directionName),
        )
        // A message-body search query does not match lead's title/lastText, so groups.directions is empty, yet
        // groups.leaderIds retains lead.sessionId for server-returned search rows (`found != null`).
        val groups = conversationGroups(snapshot, query = "数据库迁移", words = ConversationWords("主对话", "新对话", "后台任务"))
        assertTrue(groups.directions.isEmpty())
        assertTrue(lead.sessionId in groups.leaderIds)
        val found = listOf(FoundChat(lead, null), FoundChat(chat, null))

        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, reduceMotion = true) {
                CompositionLocalProvider(LocalHomeDrawer provides true) {
                    Box(Modifier.width(340.dp).height(1000.dp)) {
                        AssistantDrawer(
                            query = "数据库迁移", onQuery = {}, groups = groups, active = main.key, hasMain = true,
                            onEnd = null, onMain = {}, onOpen = {}, onInfo = {}, onNew = {}, onSettings = {},
                            onArchive = { archived += it }, onLeader = {}, found = found,
                        )
                    }
                }
            }
        }
        val leaderRow = rule.onNode(hasText(directionName) and hasClickAction()).assertExists()
        rule.onAllNodes(hasSwipeRowMark() and hasAnyDescendant(hasText(directionName))).assertCountEquals(0)
        rule.onAllNodes(hasSwipeRowMark() and hasAnyDescendant(hasText("周末安排"))).assertCountEquals(1)

        leaderRow.performTouchInput { swipeLeft() }
        rule.waitForIdle()
        assertEquals(emptyList<Session>(), archived)

        rule.onNode(hasText("周末安排") and hasClickAction()).performTouchInput { swipeLeft() }
        rule.waitForIdle()
        assertEquals(listOf(chat), archived)
    }

    @Test fun sidebarHostMenuArchiveOnLeaderConfirmsBeforeCallingApiAndDirectArchivesOrdinary() {
        val choice = AssistantManagerChoice.current.value
        val archived = mutableListOf<SessionKey>()
        var snapshot by mutableStateOf(
            AssistantSnapshot(
                mainSession = main.key,
                conversations = listOf(main, lead, chat),
                manager = choice.manager,
                managerId = choice.shown,
                leaders = listOf(lead.sessionId),
                directionNames = mapOf(lead.sessionId to "增长方向"),
            ),
        )
        val repository = object : AssistantRepository {
            override val assistant = MutableStateFlow(snapshot)
            override suspend fun refresh() {
                val next = snapshot.copy(
                    conversations = snapshot.conversations.filter { it.key !in archived },
                    leaders = snapshot.leaders.filter { id -> archived.none { it.sessionId == id } },
                )
                snapshot = next
                assistant.value = next
            }
        }
        val management = FakeManagement(onArchive = { archived += it })
        val bindings = AssistantHostBindings(
            identity = "test", management = management, drafts = drafts, coroutineScope = scope,
            phoneToolsAvailable = false, machines = emptyList(), conversations = repository, mainSender = mainSender,
            chatContent = { _, _ -> },
        )
        rule.setContent {
            PersonaTheme(style = AppStyle.Brief, reduceMotion = true) {
                CompositionLocalProvider(LocalAssistantHost provides bindings) {
                    Box(Modifier.width(400.dp).height(1200.dp)) {
                        AssistantSidebarContent(
                            snapshot, repository, main.key, scope, demo = false,
                            onOpen = {}, onAction = {}, onSettings = {},
                            onInbox = {}, onKnowledge = {}, onTodos = {}, todoCount = 0, showTodos = true,
                            inboxCount = 0, settingsCount = 0, settingsDot = false, settingsBadge = null,
                            pages = emptyList(), onPage = {}, onRetired = {},
                        )
                    }
                }
            }
        }
        // Leader menu archive opens confirmation dialog and does NOT call archive API yet.
        rule.onNode(hasText("增长方向") and hasClickAction()).performTouchInput { longClick() }
        rule.onNodeWithText("归档").performClick()
        rule.onNode(hasText("归档这个方向？") and hasAnyAncestor(isDialog())).assertExists()
        rule.onNode(hasText("增长方向", substring = true) and hasAnyAncestor(isDialog())).assertExists()
        rule.onNode(hasText("同时结束这个方向", substring = true) and hasAnyAncestor(isDialog())).assertExists()
        rule.onNode(hasText("进行中的任务将尝试交回主对话跟进，不会关闭或删除", substring = true) and hasAnyAncestor(isDialog())).assertExists()
        rule.onNode(hasText("取消归档", substring = true) and hasAnyAncestor(isDialog())).assertExists()
        assertEquals(emptyList<SessionKey>(), archived)

        // Cancel dismisses dialog and calls nothing.
        rule.onNode(hasText("取消") and hasAnyAncestor(isDialog())).performClick()
        rule.waitForIdle()
        rule.onAllNodes(isDialog()).assertCountEquals(0)
        assertEquals(emptyList<SessionKey>(), archived)

        // Reopen and confirm: calls archive API once.
        rule.onNode(hasText("增长方向") and hasClickAction()).performTouchInput { longClick() }
        rule.onNodeWithText("归档").performClick()
        rule.onNode(hasText("归档") and hasAnyAncestor(isDialog())).performClick()
        rule.waitForIdle()
        assertEquals(listOf(lead.key), archived)
        rule.onAllNodes(isDialog()).assertCountEquals(0)

        // Ordinary non-leader menu archive calls archive API directly without any confirmation dialog.
        rule.onNode(hasText("周末安排") and hasClickAction()).performTouchInput { longClick() }
        rule.onNodeWithText("归档").performClick()
        rule.waitForIdle()
        rule.onAllNodes(isDialog()).assertCountEquals(0)
        assertEquals(listOf(lead.key, chat.key), archived)
    }

    @Test fun sidebarHostDismissesStaleLeaderArchiveDialogAndPreventsDuplicateRequests() {
        val choice = AssistantManagerChoice.current.value
        val archived = mutableListOf<SessionKey>()
        val gate = CompletableDeferred<Unit>()
        var snapshot by mutableStateOf(
            AssistantSnapshot(
                mainSession = main.key,
                conversations = listOf(main, lead, chat),
                manager = choice.manager,
                managerId = choice.shown,
                leaders = listOf(lead.sessionId),
                directionNames = mapOf(lead.sessionId to "增长方向"),
            ),
        )
        var active by mutableStateOf<SessionKey?>(main.key)
        val sidebarHost = AssistantSidebarHost().apply { opened.value = true }
        val repository = object : AssistantRepository {
            override val assistant = MutableStateFlow(snapshot)
            override suspend fun refresh() = Unit
        }
        val management = FakeManagement(onArchive = {
            archived += it
            gate.await()
        })
        val bindings = AssistantHostBindings(
            identity = "test", management = management, drafts = drafts, coroutineScope = scope,
            phoneToolsAvailable = false, machines = emptyList(), conversations = repository, mainSender = mainSender,
            chatContent = { _, _ -> },
        )
        rule.setContent {
            PersonaTheme(style = AppStyle.Brief, reduceMotion = true) {
                CompositionLocalProvider(
                    LocalAssistantHost provides bindings,
                    LocalAssistantSidebarHost provides sidebarHost,
                ) {
                    Box(Modifier.width(400.dp).height(1200.dp)) {
                        AssistantSidebarContent(
                            snapshot, repository, active, scope, demo = false,
                            onOpen = {}, onAction = {}, onSettings = {},
                            onInbox = {}, onKnowledge = {}, onTodos = {}, todoCount = 0, showTodos = true,
                            inboxCount = 0, settingsCount = 0, settingsDot = false, settingsBadge = null,
                            pages = emptyList(), onPage = {}, onRetired = {},
                        )
                    }
                }
            }
        }

        // 1. Active conversation switch clears pending dialog.
        rule.onNode(hasText("增长方向") and hasClickAction()).performTouchInput { longClick() }
        rule.onNodeWithText("归档").performClick()
        rule.onNode(hasText("归档这个方向？") and hasAnyAncestor(isDialog())).assertExists()
        rule.runOnIdle { active = chat.key }
        rule.waitForIdle()
        rule.onAllNodes(isDialog()).assertCountEquals(0)
        assertEquals(emptyList<SessionKey>(), archived)

        // 2. Closing the drawer clears pending dialog.
        rule.onNode(hasText("增长方向") and hasClickAction()).performTouchInput { longClick() }
        rule.onNodeWithText("归档").performClick()
        rule.onNode(hasText("归档这个方向？") and hasAnyAncestor(isDialog())).assertExists()
        rule.runOnIdle { sidebarHost.opened.value = false }
        rule.waitForIdle()
        rule.onAllNodes(isDialog()).assertCountEquals(0)
        assertEquals(emptyList<SessionKey>(), archived)
        rule.runOnIdle { sidebarHost.opened.value = true }
        rule.waitForIdle()

        // 3. Unpinning externally clears pending dialog.
        rule.onNode(hasText("增长方向") and hasClickAction()).performTouchInput { longClick() }
        rule.onNodeWithText("归档").performClick()
        rule.onNode(hasText("归档这个方向？") and hasAnyAncestor(isDialog())).assertExists()
        rule.runOnIdle { snapshot = snapshot.copy(leaders = emptyList()) }
        rule.waitForIdle()
        rule.onAllNodes(isDialog()).assertCountEquals(0)
        assertEquals(emptyList<SessionKey>(), archived)

        // 4. Confirming invokes archive API only once even while request is in flight.
        rule.runOnIdle { snapshot = snapshot.copy(leaders = listOf(lead.sessionId)) }
        rule.waitForIdle()
        rule.onNode(hasText("增长方向") and hasClickAction()).performTouchInput { longClick() }
        rule.onNodeWithText("归档").performClick()
        rule.onNode(hasText("归档") and hasAnyAncestor(isDialog())).performClick()
        rule.waitForIdle()
        assertEquals(listOf(lead.key), archived)
        rule.onAllNodes(isDialog()).assertCountEquals(0)
        gate.complete(Unit)
        rule.waitForIdle()
        assertEquals(listOf(lead.key), archived)
    }

    @Test fun assistantScreenHostProtectsLeaderAndKeepsOrdinarySwipeAndDirectMenuArchive() {
        val hub = ScreenHub()
        rule.setFlatSidebarContent {
            AssistantScreen(
                navigator = navigator,
                repository = hub,
                messageSender = hub,
                startConversation = { error("Unexpected creation") },
                requestedSession = main.key,
                management = hub,
                composerService = null,
                chatContent = { Text("chat:${it.sessionId}") },
            )
        }
        rule.onNodeWithText("chat:main").assertExists()
        rule.onNodeWithContentDescription("对话列表").performClick()
        rule.waitForIdle()

        // Leader has no SwipeRowMark; ordinary chats keep SwipeRowMark.
        rule.onAllNodes(hasSwipeRowMark() and hasAnyDescendant(hasText("增长方向"))).assertCountEquals(0)
        rule.onAllNodes(hasSwipeRowMark() and hasAnyDescendant(hasText("周末安排"))).assertCountEquals(1)
        rule.onAllNodes(hasSwipeRowMark() and hasAnyDescendant(hasText("日常速记"))).assertCountEquals(1)

        // Menu archive on leader opens confirmation dialog; cancel calls nothing.
        rule.onAllNodesWithContentDescription("对话操作")[0].performClick()
        rule.onNodeWithText("归档").performClick()
        rule.onNode(hasText("归档这个方向？") and hasAnyAncestor(isDialog())).assertExists()
        rule.onNode(hasText("进行中的任务将尝试交回主对话跟进，不会关闭或删除", substring = true) and hasAnyAncestor(isDialog())).assertExists()
        rule.onNode(hasText("取消") and hasAnyAncestor(isDialog())).performClick()
        rule.waitForIdle()
        assertEquals(emptyList<SessionKey>(), hub.archived)

        // Confirm archives leader once.
        rule.onAllNodesWithContentDescription("对话操作")[0].performClick()
        rule.onNodeWithText("归档").performClick()
        rule.onNode(hasText("归档") and hasAnyAncestor(isDialog())).performClick()
        rule.waitForIdle()
        assertEquals(listOf(lead.key), hub.archived)

        // Ordinary chat left-swipe still archives directly without confirmation dialog.
        rule.onNode(hasText("周末安排") and hasClickAction()).performTouchInput { swipeLeft() }
        rule.waitForIdle()
        assertEquals(listOf(lead.key, chat.key), hub.archived)

        // Ordinary chat menu archive still archives directly without confirmation dialog.
        rule.onAllNodesWithContentDescription("对话操作")[0].performClick()
        rule.onNodeWithText("归档").performClick()
        rule.waitForIdle()
        assertEquals(listOf(lead.key, chat.key, chat2.key), hub.archived)
    }

    @Test fun leftSwipeOnLeaderRowClosesShellDrawerWhileOrdinaryRowArchives() {
        val archived = mutableListOf<Session>()
        var opened by mutableStateOf(true)
        val groups = ConversationGroups(
            main = main,
            directions = listOf(lead),
            others = listOf(chat),
            names = mapOf(lead.sessionId to "增长方向"),
            recent = listOf(chat),
        )
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, reduceMotion = true) {
                Box(Modifier.width(400.dp).height(900.dp)) {
                    JShellDrawer(
                        opened = opened,
                        onDismiss = { opened = false },
                        onOpen = { opened = true },
                        dragEnabled = true,
                        drawer = {
                            AssistantDrawer(
                                query = "", onQuery = {}, groups = groups, active = main.key, hasMain = true,
                                onEnd = null, onMain = {}, onOpen = {}, onInfo = {}, onNew = {}, onSettings = {},
                                onArchive = { archived += it }, onLeader = {},
                            )
                        },
                    ) {
                        Box(Modifier.fillMaxSize())
                    }
                }
            }
        }
        rule.waitForIdle()
        // Swiping left on the leader row closes the drawer instead of archiving.
        rule.onNode(hasText("增长方向") and hasClickAction()).performTouchInput { swipeLeft() }
        rule.waitForIdle()
        assertFalse("left swipe on leader row must close the shell drawer", opened)
        assertEquals(emptyList<Session>(), archived)

        // Reopen the drawer: swiping left on an ordinary row archives it and leaves the drawer open.
        rule.runOnIdle { opened = true }
        rule.waitForIdle()
        rule.onNode(hasText("周末安排") and hasClickAction()).performTouchInput { swipeLeft() }
        rule.waitForIdle()
        assertTrue("left swipe on ordinary row keeps the drawer open", opened)
        assertEquals(listOf(chat), archived)
    }

    private class FakeManagement(
        private val onArchive: suspend (SessionKey) -> Unit,
    ) : AssistantManagement {
        override fun forManager(manager: String?): AssistantManagement = this
        override suspend fun warm() = Unit
        override suspend fun endConversation(session: SessionKey) = error("Unexpected end")
        override suspend fun archiveConversation(session: SessionKey) = onArchive(session)
        override suspend fun unarchiveConversation(session: SessionKey) = error("Unexpected unarchive")
        override suspend fun archivedConversations(): List<Session> = emptyList()
        override suspend fun renameConversation(session: SessionKey, title: String) = error("Unexpected rename")
        override suspend fun tasks(): List<ScheduledTask> = emptyList()
        override suspend fun saveTask(task: ScheduledTask): ScheduledTask = error("Unexpected save")
        override suspend fun deleteTask(id: String) = error("Unexpected delete")
        override suspend fun runTask(id: String): SessionKey = error("Unexpected run")
        override suspend fun freshTask(id: String): ScheduledTask = error("Unexpected fresh")
        override suspend fun runs(): List<Run> = emptyList()
        override suspend fun notes() = AssistantNotes()
        override suspend fun setNotes(text: String) = error("Unexpected notes")
        override suspend fun memory(): List<MemoryFile> = emptyList()
        override suspend fun saveMemory(name: String, content: String) = error("Unexpected memory")
        override suspend fun deleteMemory(name: String) = error("Unexpected memory")
    }

    private inner class ScreenHub : AssistantRepository, MessageSender, AssistantManagement {
        override val assistant = MutableStateFlow(
            AssistantSnapshot(
                mainSession = main.key,
                conversations = listOf(main, lead, chat, chat2),
                leaders = listOf(lead.sessionId),
                directionNames = mapOf(lead.sessionId to "增长方向"),
            ),
        )
        override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
        val archived = mutableListOf<SessionKey>()
        override suspend fun archiveConversation(session: SessionKey) { archived += session }
        override suspend fun archivedConversations(): List<Session> =
            listOf(lead, chat, chat2).filter { it.key in archived }.map { it.copy(archived = true) }
        override suspend fun refresh() {
            assistant.value = assistant.value.copy(
                conversations = assistant.value.conversations.filter { it.key !in archived },
                leaders = assistant.value.leaders.filter { id -> archived.none { it.sessionId == id } },
            )
        }
        override suspend fun warm() = Unit
        override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) =
            error("Unexpected send")
        override suspend fun endConversation(session: SessionKey) = error("Unexpected end")
        override suspend fun tasks(): List<ScheduledTask> = emptyList()
        override suspend fun saveTask(task: ScheduledTask): ScheduledTask = error("Unexpected save")
        override suspend fun deleteTask(id: String) = error("Unexpected delete")
        override suspend fun runTask(id: String): SessionKey = error("Unexpected run")
        override suspend fun freshTask(id: String): ScheduledTask = error("Unexpected fresh")
        override suspend fun runs(): List<Run> = emptyList()
        override suspend fun notes() = AssistantNotes()
        override suspend fun setNotes(text: String) = error("Unexpected notes")
        override suspend fun memory(): List<MemoryFile> = emptyList()
        override suspend fun saveMemory(name: String, content: String) = error("Unexpected memory")
        override suspend fun deleteMemory(name: String) = error("Unexpected memory")
    }
}
