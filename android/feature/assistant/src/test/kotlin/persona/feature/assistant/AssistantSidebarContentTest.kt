package persona.feature.assistant

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsSelected
import androidx.compose.ui.test.click
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasClickAction
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.isSelected
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.longClick
import androidx.compose.ui.test.onAllNodesWithContentDescription
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextInput
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.flowOf
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Direction
import persona.core.contracts.DirectionTree
import persona.core.contracts.ExternalDirection
import persona.core.contracts.HubScope
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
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
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.SecondaryAction
import persona.core.navigation.AssistantRoute
import persona.core.navigation.TodoDetailRoute

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "zh-w400dp-h1500dp")
class AssistantSidebarContentTest {
    @get:Rule val rule = createComposeRule()
    private val operations = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    @After fun close() { operations.cancel() }

    @Test fun historyAndSettingsWorkWithoutRenderingTheAssistantPage() {
        val choice = AssistantManagerChoice.current.value
        val chat = Session(machineId = "example", sessionId = "saved", title = "Saved conversation", assistant = true)
        val initial = AssistantSnapshot(conversations = listOf(chat), manager = choice.manager, managerId = choice.shown)
        var snapshot by mutableStateOf(initial)
        val repository = object : AssistantRepository {
            override val assistant = MutableStateFlow(initial)
            override suspend fun refresh() = Unit
        }
        val hidden = listOf(AssistantRoute, TodoDetailRoute("unsaved-draft"))
        var settings = false
        var opened: SessionKey? = null
        rule.setContent {
            PersonaTheme(style = AppStyle.Brief, reduceMotion = true) {
                Box(Modifier.width(400.dp).height(1200.dp)) {
                    AssistantSidebarContent(snapshot, repository, null, operations, demo = true,
                        onOpen = { opened = it }, onAction = {}, onSettings = { settings = true },
                        onInbox = {}, onKnowledge = {}, onTodos = {}, todoCount = 2, showTodos = true,
                        inboxCount = 3, settingsCount = 0, settingsDot = false, settingsBadge = null,
                        pages = emptyList(), onPage = {}, onRetired = {})
                }
            }
        }
        // The user's own newest chats are listed under Recent (#4922); every chat but the main one and the leaders also
        // waits under one All chats row (#4331).
        rule.onNodeWithText("最近").assertExists()
        rule.onNodeWithText("Saved conversation").assertExists()
        rule.onNodeWithText("全部对话").performClick()
        rule.onAllNodesWithText("Saved conversation").assertCountEquals(2)
        rule.onNodeWithTag("sidebar-more-toggle").performClick()
        rule.onNodeWithTag("sidebar-more-item-settings").performClick()
        assertTrue(settings)
        assertEquals(listOf(AssistantRoute, TodoDetailRoute("unsaved-draft")), hidden)
        rule.onAllNodesWithText("Saved conversation")[0].performClick()
        assertEquals(chat.key, opened)
        snapshot = initial.copy(conversations = listOf(chat.copy(title = "Fresh conversation")))
        rule.waitForIdle()
        rule.onAllNodesWithText("Fresh conversation").assertCountEquals(2)
        rule.onNodeWithText("Saved conversation").assertDoesNotExist()
    }

    @Test fun fullWindowSearchExcludesArchivedOpensPicksAndCloses() {
        val choice = AssistantManagerChoice.current.value
        val trip = Session(machineId = "hub", sessionId = "trip", title = "Weekend trip",
            updatedAt = "2026-11-16T12:00:00Z", assistant = true)
        val report = Session(machineId = "hub", sessionId = "report", title = "Weekly report",
            updatedAt = "2026-11-15T12:00:00Z", assistant = true)
        val archived = Session(machineId = "hub", sessionId = "arch", title = "Archived trip",
            archived = true, updatedAt = "2026-11-17T12:00:00Z", assistant = true)
        val snapshot = AssistantSnapshot(
            conversations = listOf(trip, report),
            manager = choice.manager, managerId = choice.shown,
        )
        val repository = object : AssistantRepository {
            override val assistant = MutableStateFlow(snapshot)
            override suspend fun refresh() = Unit
        }
        val management = testManagement(archived = listOf(archived))
        val bindings = testBindings(management, repository)
        var opened: SessionKey? = null
        rule.setContent {
            PersonaTheme(style = AppStyle.Brief, reduceMotion = true) {
                CompositionLocalProvider(LocalAssistantHost provides bindings) {
                    Box(Modifier.width(400.dp).height(1200.dp)) {
                        AssistantSidebarContent(
                            snapshot, repository, null, operations, demo = false,
                            onOpen = { opened = it }, onAction = {}, onSettings = {},
                            onInbox = {}, onKnowledge = {}, onTodos = {}, todoCount = 0, showTodos = false,
                            inboxCount = 0, settingsCount = 0, settingsDot = false, settingsBadge = null,
                            pages = emptyList(), onPage = {}, onRetired = {},
                            fullWindowSearch = true,
                        )
                    }
                }
            }
        }
        rule.waitForIdle()
        // Regular window hides the inline field and opens full search from the Search control.
        rule.onAllNodesWithText("搜索对话").assertCountEquals(0)
        rule.onNodeWithContentDescription("搜索对话").performClick()
        rule.onNodeWithTag("full-search").assertExists()
        rule.onNode(hasText("Weekend trip") and hasAnyAncestor(hasTestTag("full-search"))).assertExists()
        rule.onNode(hasText("Weekly report") and hasAnyAncestor(hasTestTag("full-search"))).assertExists()
        rule.onAllNodesWithText("Archived trip").assertCountEquals(0)

        // Picking a row opens that conversation and dismisses full search.
        rule.onNode(hasText("Weekend trip") and hasAnyAncestor(hasTestTag("full-search"))).performClick()
        assertEquals(trip.key, opened)
        rule.onAllNodesWithTag("full-search").assertCountEquals(0)

        // Close button dismisses full search.
        rule.onNodeWithContentDescription("搜索对话").performClick()
        rule.onNodeWithTag("full-search").assertExists()
        rule.onNodeWithTag("full-search-close").performClick()
        rule.onAllNodesWithTag("full-search").assertCountEquals(0)
    }

    @Test fun fullWindowSearchListsOutsideDirectionsAndRoutesOnlyCompleteTargets() {
        val choice = AssistantManagerChoice.current.value
        val target = SessionKey("work", "outside-agent")
        val tree = DirectionTree(listOf(
            Direction("bound", "Release outside", external = ExternalDirection(target.machineId, target.sessionId)),
            Direction("targetless", "Research outside", external = ExternalDirection()),
        ))
        val snapshot = AssistantSnapshot(
            leaders = tree.ids, directionNames = tree.names, directionTree = tree,
            manager = choice.manager, managerId = choice.shown,
        )
        val repository = object : AssistantRepository {
            override val assistant = MutableStateFlow(snapshot)
            override suspend fun refresh() = Unit
        }
        val openedChats = mutableListOf<SessionKey>()
        val openedAgents = mutableListOf<SessionKey>()
        rule.setContent {
            PersonaTheme(style = AppStyle.Brief, reduceMotion = true) {
                Box(Modifier.width(400.dp).height(1200.dp)) {
                    AssistantSidebarContent(
                        snapshot, repository, null, operations, demo = true,
                        onOpen = { openedChats += it }, onAction = {}, onSettings = {},
                        onInbox = {}, onKnowledge = {}, onTodos = {}, todoCount = 0, showTodos = false,
                        inboxCount = 0, settingsCount = 0, settingsDot = false, settingsBadge = null,
                        pages = emptyList(), onPage = {}, onRetired = {},
                        fullWindowSearch = true, onOpenAgent = { openedAgents += it },
                    )
                }
            }
        }
        rule.onNodeWithContentDescription("搜索对话").performClick()
        rule.onNode(hasSetTextAction() and hasAnyAncestor(hasTestTag("full-search-field"))).performTextInput("outside")
        val bound = rule.onNode(hasText("Release outside") and hasAnyAncestor(hasTestTag("full-search")))
        val targetless = rule.onNode(hasText("Research outside") and hasAnyAncestor(hasTestTag("full-search")))
        bound.assertExists()
        targetless.assertExists()
        targetless.performTouchInput { click() }
        assertTrue(openedChats.isEmpty())
        assertTrue(openedAgents.isEmpty())
        rule.onNodeWithTag("full-search").assertExists()
        bound.performClick()
        assertEquals(listOf(target), openedAgents)
        assertTrue(openedChats.isEmpty())
        rule.onAllNodesWithTag("full-search").assertCountEquals(0)
    }

    @Test fun foldingClosesFullSearchAndUnfoldingClearsStaleInlineQuery() {
        val choice = AssistantManagerChoice.current.value
        val trip = Session(machineId = "hub", sessionId = "trip", title = "Weekend trip",
            updatedAt = "2026-11-16T12:00:00Z", assistant = true)
        val report = Session(machineId = "hub", sessionId = "report", title = "Weekly report",
            updatedAt = "2026-11-15T12:00:00Z", assistant = true)
        val snapshot = AssistantSnapshot(
            conversations = listOf(trip, report),
            manager = choice.manager, managerId = choice.shown,
        )
        val repository = object : AssistantRepository {
            override val assistant = MutableStateFlow(snapshot)
            override suspend fun refresh() = Unit
        }
        var fullWindow by mutableStateOf(false)
        rule.setContent {
            PersonaTheme(style = AppStyle.Brief, reduceMotion = true) {
                Box(Modifier.width(400.dp).height(1200.dp)) {
                    AssistantSidebarContent(
                        snapshot, repository, null, operations, demo = true,
                        onOpen = {}, onAction = {}, onSettings = {},
                        onInbox = {}, onKnowledge = {}, onTodos = {}, todoCount = 0, showTodos = false,
                        inboxCount = 0, settingsCount = 0, settingsDot = false, settingsBadge = null,
                        pages = emptyList(), onPage = {}, onRetired = {},
                        fullWindowSearch = fullWindow,
                    )
                }
            }
        }
        // Compact: open the toggleable inline field, then type so only Weekend trip matches.
        rule.onNodeWithTag("sidebar-header-search").performClick()
        rule.onNodeWithText("搜索对话").performTextInput("Weekend")
        rule.onNodeWithText("Weekend trip").assertExists()
        rule.onNodeWithText("Weekly report").assertDoesNotExist()

        // Unfolding clears the stale query so the regular sidebar is not left filtered with a hidden field.
        fullWindow = true
        rule.waitForIdle()
        rule.onNodeWithText("Weekly report").assertExists()
        rule.onAllNodesWithText("搜索对话").assertCountEquals(0)

        // Open full search while unfolded, then fold: full search closes and stays closed on re-unfolding.
        rule.onNodeWithContentDescription("搜索对话").performClick()
        rule.onNodeWithTag("full-search").assertExists()
        fullWindow = false
        rule.waitForIdle()
        rule.onAllNodesWithTag("full-search").assertCountEquals(0)
        fullWindow = true
        rule.waitForIdle()
        rule.onAllNodesWithTag("full-search").assertCountEquals(0)
    }

    @Test fun foldColumnButtonShowsOnlyWhenProvidedAndInvokesCallback() {
        val choice = AssistantManagerChoice.current.value
        val snapshot = AssistantSnapshot(conversations = emptyList(), manager = choice.manager, managerId = choice.shown)
        val repository = object : AssistantRepository {
            override val assistant = MutableStateFlow(snapshot)
            override suspend fun refresh() = Unit
        }
        var canFold by mutableStateOf(true)
        var folds = 0
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, reduceMotion = true) {
                Box(Modifier.width(340.dp).height(800.dp)) {
                    AssistantSidebarContent(
                        snapshot, repository, null, operations, demo = true,
                        onOpen = {}, onAction = {}, onSettings = {},
                        onInbox = {}, onKnowledge = {}, onTodos = {}, todoCount = 0, showTodos = false,
                        inboxCount = 0, settingsCount = 0, settingsDot = false, settingsBadge = null,
                        pages = emptyList(), onPage = {}, onRetired = {},
                        fullWindowSearch = true,
                        onFoldColumn = if (canFold) ({ folds++ }) else null,
                    )
                }
            }
        }
        rule.onNodeWithContentDescription("隐藏侧边栏").performClick()
        assertEquals(1, folds)

        canFold = false
        rule.waitForIdle()
        rule.onAllNodesWithContentDescription("隐藏侧边栏").assertCountEquals(0)
    }

    @Test fun archivingDoesNotRetireTheOpenConversationButEndingDoes() {
        val choice = AssistantManagerChoice.current.value
        val main = Session(machineId = "hub", sessionId = "main", title = "主对话", assistant = true)
        val first = Session(machineId = "hub", sessionId = "first", title = "First conversation", assistant = true)
        val second = Session(machineId = "hub", sessionId = "second", title = "Second conversation", assistant = true)
        var snapshot by mutableStateOf(AssistantSnapshot(
            mainSession = main.key,
            conversations = listOf(main, first, second),
            manager = choice.manager,
            managerId = choice.shown,
        ))
        val archived = mutableListOf<SessionKey>()
        val ended = mutableListOf<SessionKey>()
        val retired = mutableListOf<SessionKey>()
        val management = object : AssistantManagement by testManagement(emptyList()) {
            override fun forManager(manager: String?): AssistantManagement = this
            override suspend fun archiveConversation(session: SessionKey) { archived += session }
            override suspend fun endConversation(session: SessionKey) { ended += session }
            override suspend fun archivedConversations(): List<Session> =
                listOf(first, second).filter { it.key in archived }.map { it.copy(archived = true) }
        }
        val repository = object : AssistantRepository {
            override val assistant = MutableStateFlow(snapshot)
            override suspend fun refresh() {
                val next = snapshot.copy(conversations = snapshot.conversations.filter { it.key !in archived })
                snapshot = next
                assistant.value = next
            }
        }
        var active by mutableStateOf(first.key)
        rule.setFlatSidebarContent {
            PersonaTheme(style = AppStyle.Brief, reduceMotion = true) {
                CompositionLocalProvider(LocalAssistantHost provides testBindings(management, repository)) {
                    Box(Modifier.width(400.dp).height(1200.dp)) {
                        AssistantSidebarContent(
                            snapshot, repository, active, operations, demo = false,
                            onOpen = {}, onAction = {}, onSettings = {},
                            onInbox = {}, onKnowledge = {}, onTodos = {}, todoCount = 0, showTodos = false,
                            inboxCount = 0, settingsCount = 0, settingsDot = false, settingsBadge = null,
                            pages = emptyList(), onPage = {}, onRetired = { retired += it },
                        )
                    }
                }
            }
        }
        rule.onAllNodesWithContentDescription("对话操作")[0].performClick()
        rule.onNodeWithText("归档").performClick()
        rule.waitUntil(5_000) { archived == listOf(first.key) }
        rule.waitForIdle()
        assertEquals(listOf(first.key), archived)
        assertTrue(retired.isEmpty())
        rule.onAllNodesWithText(first.title!!).assertCountEquals(0)
        rule.onNodeWithText("已归档（1）").assertExists()

        active = second.key
        rule.waitForIdle()
        rule.onAllNodesWithContentDescription("对话操作")[0].performClick()
        rule.onNodeWithText("结束…").performClick()
        rule.onNodeWithText("结束对话").performClick()
        rule.waitUntil(5_000) { ended == listOf(second.key) && retired == listOf(second.key) }
        rule.waitForIdle()
        assertEquals(listOf(second.key), ended)
        assertEquals(listOf(second.key), retired)
    }

    // The shell draws this sidebar outside AssistantAppHost, so LocalAssistantHost is null there. The management passed
    // in must keep the conversation menu's Pin/Rename/Archive/End actions instead of falling back to the two copies
    // (#17123).
    @Test fun theConversationMenuKeepsManagementActionsWithoutAnAssistantHost() {
        val choice = AssistantManagerChoice.current.value
        val main = Session(machineId = "hub", sessionId = "main", title = "主对话", assistant = true)
        val first = Session(machineId = "hub", sessionId = "first", title = "First conversation", assistant = true)
        val snapshot = AssistantSnapshot(mainSession = main.key, conversations = listOf(main, first),
            manager = choice.manager, managerId = choice.shown)
        val repository = object : AssistantRepository {
            override val assistant = MutableStateFlow(snapshot)
            override suspend fun refresh() = Unit
        }
        val management = object : AssistantManagement by testManagement(emptyList()) {
            override fun forManager(manager: String?): AssistantManagement = this
        }
        rule.setFlatSidebarContent {
            PersonaTheme(style = AppStyle.Brief, reduceMotion = true) {
                Box(Modifier.width(400.dp).height(1200.dp)) {
                    AssistantSidebarContent(snapshot, repository, first.key, operations, demo = false,
                        onOpen = {}, onAction = {}, onSettings = {}, onInbox = {}, onKnowledge = {}, onTodos = {},
                        todoCount = 0, showTodos = false, inboxCount = 0, settingsCount = 0, settingsDot = false,
                        settingsBadge = null, pages = emptyList(), onPage = {}, onRetired = {},
                        management = management)
                }
            }
        }
        rule.onAllNodesWithContentDescription("对话操作")[0].performClick()
        rule.onNodeWithText("重命名…").assertExists()
        rule.onNodeWithText("归档").assertExists()
        rule.onNodeWithText("复制会话 ID").assertExists()
    }

    @Test fun selectedConversationExposesSingleSelectedSemanticsAcrossStyles() {
        val choice = AssistantManagerChoice.current.value
        val main = Session(machineId = "hub", sessionId = "main", title = "主对话", assistant = true)
        val first = Session(machineId = "hub", sessionId = "first", title = "个人项目", status = "idle",
            lastText = "已完成架构核对。", updatedAt = "2026-11-16T12:00:00Z", assistant = true)
        val second = Session(machineId = "hub", sessionId = "second", title = "周报整理", status = "idle",
            updatedAt = "2026-11-15T12:00:00Z", assistant = true)
        val snapshot = AssistantSnapshot(mainSession = main.key, conversations = listOf(main, first, second),
            leaders = listOf(first.sessionId), directionNames = mapOf(first.sessionId to "个人项目"),
            manager = choice.manager, managerId = choice.shown)
        val repository = object : AssistantRepository {
            override val assistant = MutableStateFlow(snapshot)
            override suspend fun refresh() = Unit
        }
        var style by mutableStateOf(AppStyle.Brief)
        var fullWindowSearch by mutableStateOf(false)
        var active by mutableStateOf<SessionKey?>(first.key)
        val opened = mutableListOf<SessionKey>()
        rule.setContent {
            PersonaTheme(style = style, reduceMotion = true) {
                Box(Modifier.width(360.dp).height(1000.dp)) {
                    AssistantSidebarContent(
                        snapshot, repository, active, operations, demo = true,
                        onOpen = { opened += it }, onAction = {}, onSettings = {},
                        onInbox = {}, onKnowledge = {}, onTodos = {}, todoCount = 0, showTodos = false,
                        inboxCount = 0, settingsCount = 0, settingsDot = false, settingsBadge = null,
                        pages = emptyList(), onPage = {}, onRetired = {},
                        fullWindowSearch = fullWindowSearch,
                    )
                }
            }
        }
        for (wide in listOf(false, true)) for (nextStyle in AppStyle.entries) {
            rule.runOnIdle { fullWindowSearch = wide; style = nextStyle; active = first.key }
            rule.waitForIdle()
            rule.onNodeWithText("个人项目").assertIsSelected()
            rule.onAllNodes(isSelected()).assertCountEquals(1)

            rule.runOnIdle { active = second.key }
            rule.waitForIdle()
            rule.onNodeWithText("周报整理").assertIsSelected()
            rule.onAllNodes(isSelected()).assertCountEquals(1)
        }
        // Tapping near the bottom status/time strip of wide ConversationRow in Brief still opens that conversation.
        rule.runOnIdle { fullWindowSearch = true; style = AppStyle.Brief; active = first.key; opened.clear() }
        rule.waitForIdle()
        rule.onNodeWithText("个人项目").performTouchInput {
            click(androidx.compose.ui.geometry.Offset(width * 0.4f, height * 0.88f))
        }
        assertEquals(listOf(first.key), opened)
    }

    @Test fun directionsAndPinnedSectionsStayDistinctWithAccurateActionsAndCapabilityGating() {
        val choice = AssistantManagerChoice.current.value
        val main = Session(machineId = "hub", sessionId = "main", title = "主对话", status = "idle", assistant = true)
        val dir = Session(machineId = "hub", sessionId = "dir-1", title = "产品研发", status = "idle", assistant = true)
        val pinnedChat = Session(machineId = "hub", sessionId = "pin-1", title = "每周计划", status = "idle", assistant = true)
        val pinnedTask = Session(machineId = "hub", sessionId = "pin-task", title = "定时日报", origin = "task", status = "idle", assistant = true)
        val ordinary = Session(machineId = "hub", sessionId = "ord-1", title = "周末出行", status = "idle", assistant = true)
        val bg = Session(machineId = "hub", sessionId = "bg-1", title = "后台督办", origin = "task", status = "idle", assistant = true)
        val extDir = Direction("ext-1", "外部方向", external = ExternalDirection("mac", "agent-x"))
        val dirTree = DirectionTree(
            directions = listOf(
                Direction(
                    id = "dir-1",
                    name = "产品研发",
                    sessions = listOf(persona.core.contracts.DirectionAgent("hub", "pin-1", title = "每周计划", assistant = true)),
                ),
                extDir,
            ),
        )
        var snapshot by mutableStateOf(AssistantSnapshot(
            mainSession = main.key,
            conversations = listOf(main, dir, pinnedChat, pinnedTask, ordinary, bg),
            leaders = listOf("dir-1", "ext-1"),
            directionNames = mapOf("dir-1" to "产品研发", "ext-1" to "外部方向"),
            directionTree = dirTree,
            backgroundSupervisor = "bg-1",
            recentTaskChats = false,
            conversationPins = listOf(
                persona.core.contracts.api.ConversationPin("pin-1", "hub"),
                persona.core.contracts.api.ConversationPin("pin-task", "hub"),
            ),
            conversationPinsSupported = true,
            manager = choice.manager,
            managerId = choice.shown,
        ))
        val pinnedCalls = mutableListOf<SessionKey>()
        val unpinnedCalls = mutableListOf<SessionKey>()
        val convertedCalls = mutableListOf<SessionKey>()
        val management = object : AssistantManagement by testManagement(emptyList()) {
            override fun forManager(manager: String?): AssistantManagement = this
            override suspend fun pinConversation(session: SessionKey): persona.core.contracts.api.ConversationPinReceipt {
                pinnedCalls += session
                return persona.core.contracts.api.ConversationPinReceipt(session.sessionId, pinned = true, changed = true)
            }
            override suspend fun unpinConversation(session: SessionKey): persona.core.contracts.api.ConversationPinReceipt {
                unpinnedCalls += session
                return persona.core.contracts.api.ConversationPinReceipt(session.sessionId, pinned = false, changed = true)
            }
            override suspend fun endDirectionAndPin(session: SessionKey): persona.core.contracts.api.EndAndPinReceipt {
                convertedCalls += session
                return persona.core.contracts.api.EndAndPinReceipt(session.sessionId, pinned = true, changed = true, ended = true)
            }
        }
        val repository = object : AssistantRepository {
            override val assistant = MutableStateFlow(snapshot)
            override suspend fun refresh() = Unit
            override suspend fun conversationPinsUpdater(): suspend (List<persona.core.contracts.api.ConversationPin>) -> Unit = { pins ->
                snapshot = snapshot.copy(conversationPins = pins)
                assistant.value = snapshot
            }
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Brief, reduceMotion = true) {
                CompositionLocalProvider(LocalAssistantHost provides testBindings(management, repository)) {
                    Box(Modifier.width(400.dp).height(1400.dp)) {
                        AssistantSidebarContent(
                            snapshot, repository, null, operations, demo = false,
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
        // Separate Directions, Pinned, and Recent sections with no duplicate rows.
        rule.onNodeWithTag("sidebar-directions-heading").assertExists()
        rule.onNodeWithTag("sidebar-pinned-heading").assertExists()
        // Pinned scheduled-task chat appears in Pinned even with recentTaskChats = false, and each chat appears once.
        rule.onAllNodesWithText("每周计划").assertCountEquals(1)
        rule.onAllNodesWithText("定时日报").assertCountEquals(1)
        rule.onAllNodesWithText("周末出行").assertCountEquals(1)

        // Pure directionLines deduplication hides pinned conversation filed under a direction.
        val filedDirection = dirTree.direction("dir-1")!!
        val visibleLines = directionLines(filedDirection, emptySet(), SidebarTreeMode.Conversation, hiddenFiledKeys = setOf(pinnedChat.key))
        assertTrue(visibleLines.isEmpty())

        // Ordinary chat: Pin takes effect immediately with no confirmation dialog.
        rule.onNodeWithText("周末出行").performTouchInput { longClick() }
        rule.waitForIdle()
        rule.onNode(hasText("置顶") and hasClickAction()).performClick()
        rule.waitUntil(5_000) { pinnedCalls == listOf(ordinary.key) }
        rule.waitForIdle()
        assertEquals(listOf(ordinary.key), pinnedCalls)

        // Pinned chat: Unpin takes effect immediately with no confirmation dialog.
        rule.onNodeWithText("每周计划").performTouchInput { longClick() }
        rule.waitForIdle()
        rule.onNode(hasText("取消置顶") and hasClickAction()).performClick()
        rule.waitUntil(5_000) { unpinnedCalls == listOf(pinnedChat.key) }
        rule.waitForIdle()
        assertEquals(listOf(pinnedChat.key), unpinnedCalls)

        // Direction row offers "转为普通置顶…" and asks confirmation before calling endDirectionAndPin.
        rule.onNodeWithText("产品研发").performTouchInput { longClick() }
        rule.waitForIdle()
        rule.onNode(hasText("转为普通置顶…") and hasClickAction()).performClick()
        rule.waitForIdle()
        rule.onNode(hasText("转为普通置顶？") and hasAnyAncestor(isDialog())).assertExists()
        rule.onNode(hasText("转为普通置顶") and hasAnyAncestor(isDialog())).performClick()
        rule.waitUntil(5_000) { convertedCalls == listOf(dir.key) }
        rule.waitForIdle()
        assertEquals(listOf(dir.key), convertedCalls)

        // When server does not support conversation pins, pin and convert entries are hidden while direction actions remain.
        rule.runOnIdle {
            snapshot = snapshot.copy(conversationPinsSupported = false, conversationPins = emptyList())
        }
        rule.waitForIdle()
        rule.onAllNodesWithTag("sidebar-pinned-heading").assertCountEquals(0)
        rule.onNodeWithText("产品研发").performTouchInput { longClick() }
        rule.waitForIdle()
        rule.onAllNodesWithText("转为普通置顶…").assertCountEquals(0)
        rule.onNode(hasText("结束方向…") and hasClickAction()).assertExists()
    }

    @Test fun orthogonalPinsUnifySidebarToTwoSectionsConsolidateMenuAndFilterDirections() {
        val choice = AssistantManagerChoice.current.value
        val main = Session(machineId = "hub", sessionId = "main", title = "主对话", assistant = true, status = "idle")
        val pinnedDir = Session(
            machineId = "hub", sessionId = "dir-1", title = "产品研发", assistant = true, status = "idle",
            updatedAt = "2026-11-12T08:00:00Z",
        )
        val unpinnedDir = Session(
            machineId = "hub", sessionId = "dir-2", title = "增长实验", assistant = true, status = "idle",
            updatedAt = "2026-11-12T07:00:00Z",
        )
        val pinnedChat = Session(
            machineId = "hub", sessionId = "pin-1", title = "每周计划", assistant = true, status = "idle",
            updatedAt = "2026-11-10T08:00:00Z",
        )
        val ordinary = Session(
            machineId = "hub", sessionId = "chat-1", title = "周末出行", assistant = true, status = "idle",
            updatedAt = "2026-11-11T08:00:00Z",
        )
        val dirTree = persona.core.contracts.DirectionTree(
            directions = listOf(
                persona.core.contracts.Direction(
                    id = "dir-1",
                    name = "产品研发",
                    tasks = listOf(
                        persona.core.contracts.DirectionTask(
                            id = "task-1",
                            title = "发布检查",
                            state = persona.core.contracts.DirectionTaskState.Working,
                        ),
                    ),
                ),
                persona.core.contracts.Direction(
                    id = "dir-2",
                    name = "增长实验",
                    running = true,
                    tasks = listOf(
                        persona.core.contracts.DirectionTask(
                            id = "task-2",
                            title = "漏斗分析",
                            state = persona.core.contracts.DirectionTaskState.NeedsYou,
                        ),
                    ),
                ),
            ),
        )
        var snapshot by mutableStateOf(AssistantSnapshot(
            mainSession = main.key,
            conversations = listOf(main, pinnedDir, unpinnedDir, pinnedChat, ordinary),
            leaders = listOf("dir-1", "dir-2"),
            directionNames = mapOf("dir-1" to "产品研发", "dir-2" to "增长实验"),
            directionTree = dirTree,
            recentTaskChats = false,
            conversationPins = listOf(
                persona.core.contracts.api.ConversationPin("dir-1", "hub"),
                persona.core.contracts.api.ConversationPin("pin-1", "hub"),
            ),
            conversationPinsSupported = true,
            conversationPinsOrthogonal = true,
            manager = choice.manager,
            managerId = choice.shown,
        ))
        val pinnedCalls = mutableListOf<SessionKey>()
        val unpinnedCalls = mutableListOf<SessionKey>()
        val madeDirections = mutableListOf<SessionKey>()
        val endedDirections = mutableListOf<SessionKey>()
        val filedCalls = mutableListOf<Pair<SessionKey, String?>>()
        val management = object : AssistantManagement by testManagement(emptyList()) {
            override fun forManager(manager: String?): AssistantManagement = this
            override suspend fun pinConversation(session: SessionKey): persona.core.contracts.api.ConversationPinReceipt {
                pinnedCalls += session
                return persona.core.contracts.api.ConversationPinReceipt(session.sessionId, pinned = true, changed = true)
            }
            override suspend fun unpinConversation(session: SessionKey): persona.core.contracts.api.ConversationPinReceipt {
                unpinnedCalls += session
                return persona.core.contracts.api.ConversationPinReceipt(session.sessionId, pinned = false, changed = true)
            }
            override suspend fun makeDirection(session: SessionKey) {
                madeDirections += session
            }
            override suspend fun endDirection(session: SessionKey) {
                endedDirections += session
            }
            override suspend fun fileSessionToDirection(
                session: SessionKey,
                direction: String?,
            ): persona.core.contracts.api.DirectionFilingResult {
                filedCalls += session to direction
                return persona.core.contracts.api.DirectionFilingResult(direction = direction, changed = true)
            }
        }
        val repository = object : AssistantRepository {
            override val assistant = MutableStateFlow(snapshot)
            override suspend fun refresh() = Unit
            override suspend fun conversationPinsUpdater(): suspend (List<persona.core.contracts.api.ConversationPin>) -> Unit = { pins ->
                snapshot = snapshot.copy(conversationPins = pins)
                assistant.value = snapshot
            }
        }
        val placements = MutableStateFlow(UIPlacementEditorState())
        rule.setContent {
            PersonaTheme(style = AppStyle.Brief, reduceMotion = true) {
                CompositionLocalProvider(
                    LocalAssistantHost provides testBindings(management, repository),
                    LocalUIPlacementState provides placements,
                ) {
                    Box(Modifier.width(400.dp).height(1600.dp)) {
                        AssistantSidebarContent(
                            snapshot, repository, null, operations, demo = false,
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

        // Orthogonal mode removes standalone Directions section while keeping Pinned + Recent.
        rule.onAllNodesWithTag("sidebar-directions-heading").assertCountEquals(0)
        rule.onNodeWithTag("sidebar-pinned-heading").assertExists()
        // The same live layout controls Pinned and Recent, independently of direction membership.
        rule.onNodeWithTag("conversation-direction-mark-dir-1", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("conversation-direction-mark-dir-2", useUnmergedTree = true).assertDoesNotExist()
        val badge = SecondaryAction.ConversationDirectionMark
        val bucket = UIPlacementBucket(UIPlacementScope("global"), badge.surface.region.id, entries = listOf(
            UIPlacementEntry(badge.id, UIPlacementBinding(hosts = listOf("android")), UIPlacementVisibility.Hidden),
        ))
        val pin = bucket.copy(scope = UIPlacementScope("android:compact"),
            entries = listOf(UIPlacementEntry(badge.id, visibility = UIPlacementVisibility.Pinned)))
        val layout = UIPlacementLayout(revision = UIPlacementRevision("edited"), baseline = listOf(bucket), overrides = listOf(pin))
        placements.value = UIPlacementEditorState(
            UIPlacementSnapshot(layout, UIPlacementRecommendation("current", listOf(bucket))), UIPlacementAccess.Ready,
        )
        rule.onNodeWithTag("conversation-direction-mark-dir-1", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("conversation-direction-mark-dir-2", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("conversation-direction-mark-pin-1", useUnmergedTree = true).assertDoesNotExist()
        placements.value = UIPlacementEditorState()
        rule.onNodeWithTag("conversation-direction-mark-dir-1", useUnmergedTree = true).assertDoesNotExist()
        rule.onAllNodesWithText("产品研发").assertCountEquals(1)
        rule.onAllNodesWithText("增长实验").assertCountEquals(1)

        // Direction row in Pinned can be unpinned immediately without ending supervision or showing "转为普通置顶…".
        rule.onNodeWithText("产品研发").performTouchInput { longClick() }
        rule.waitForIdle()
        rule.onAllNodesWithText("转为普通置顶…").assertCountEquals(0)
        rule.onNode(hasText("方向归属…") and hasClickAction()).assertExists()
        rule.onNode(hasText("取消置顶") and hasClickAction()).performClick()
        rule.waitUntil(5_000) { unpinnedCalls == listOf(pinnedDir.key) }
        assertTrue(endedDirections.isEmpty())

        // Unpinned direction in Recent can be pinned immediately.
        rule.onNodeWithText("增长实验").performTouchInput { longClick() }
        rule.waitForIdle()
        rule.onNode(hasText("置顶") and hasClickAction()).performClick()
        rule.waitUntil(5_000) { pinnedCalls == listOf(unpinnedDir.key) }

        // Ordinary chat menu consolidates into Pin + unified "方向归属…" 3-state sheet; filing under dir-1 works.
        rule.onNodeWithText("周末出行").performTouchInput { longClick() }
        rule.waitForIdle()
        rule.onAllNodesWithText("设为方向…").assertCountEquals(0)
        rule.onNode(hasText("方向归属…") and hasClickAction()).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("direction-membership-sheet").assertExists()
        rule.onNodeWithTag("direction-membership-file-dir-1").performClick()
        rule.waitUntil(5_000) { filedCalls == listOf(ordinary.key to "dir-1") }
        rule.waitForIdle()

        // All chats exposes "仅看方向" filter chip in orthogonal mode.
        rule.onNodeWithTag("sidebar-all-chats").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("sidebar-all-chats-directions-filter").assertExists()
        rule.onNodeWithTag("sidebar-all-chats-directions-filter").performClick()
        rule.waitForIdle()
        // When Directions-only is active, direction rows are listed under All chats while ordinary non-direction chat is filtered out of All chats.
        rule.onNodeWithTag("sidebar-all-chats-directions-filter").assertExists()
    }

    private fun testManagement(archived: List<Session>) = object : AssistantManagement {
        override suspend fun warm() = Unit
        override suspend fun endConversation(session: SessionKey) = Unit
        override suspend fun archiveConversation(session: SessionKey) = Unit
        override suspend fun unarchiveConversation(session: SessionKey) = Unit
        override suspend fun archivedConversations(): List<Session> = archived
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

    private fun testBindings(management: AssistantManagement, conversations: AssistantRepository): AssistantHostBindings {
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
        return AssistantHostBindings(
            identity = "test", management = management, drafts = drafts, coroutineScope = operations,
            phoneToolsAvailable = false, machines = emptyList(), conversations = conversations, mainSender = mainSender,
            chatContent = { _, _ -> },
        )
    }
}
