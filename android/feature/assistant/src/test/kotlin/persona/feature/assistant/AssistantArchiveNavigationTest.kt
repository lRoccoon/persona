package persona.feature.assistant

import androidx.activity.ComponentActivity
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.isSelected
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithContentDescription
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.longClick
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.*
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.FeedbackAction
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.feedbackType
import persona.core.navigation.AppTab
import persona.core.navigation.Navigator

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "zh-w400dp-h900dp-xhdpi")
class AssistantArchiveNavigationTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val main = Session(machineId = "hub", sessionId = "main", title = "主对话")
    private val first = Session(machineId = "hub", sessionId = "a", title = "第一个任务")
    private val second = Session(machineId = "hub", sessionId = "b", title = "第二个任务")
    private val navigations = mutableListOf<Any>()
    private val notices = mutableListOf<Pair<String, persona.core.designsystem.FeedbackStyle>>()
    private val undoActions = mutableListOf<FeedbackAction>()
    private val haptics = mutableListOf<androidx.compose.ui.hapticfeedback.HapticFeedbackType>()
    private val navigator = object : Navigator {
        override fun navigate(key: NavKey) { navigations += key }
        override fun back() { navigations += "back" }
        override fun selectTab(tab: AppTab) { navigations += tab }
    }

    private fun show(active: Session = main): Hub {
        val hub = Hub()
        val error = mutableStateOf("")
        rule.setFlatSidebarContent {
            CompositionLocalProvider(LocalAppFeedback provides object : AppFeedback {
                override fun failure(failure: Throwable, operation: Boolean): Boolean {
                    error.value = failure.message.orEmpty()
                    return true
                }
                override fun notice(message: String) = false
                override fun notice(message: String, style: persona.core.designsystem.FeedbackStyle): Boolean {
                    notices += message to style
                    return true
                }
                override fun notice(
                    message: String, action: FeedbackAction, style: persona.core.designsystem.FeedbackStyle,
                ): Boolean {
                    notices += message to style
                    undoActions += action
                    // Decline to present the action so the page's real toast host renders the tappable Undo button.
                    return false
                }
            }, androidx.compose.ui.platform.LocalHapticFeedback provides object : androidx.compose.ui.hapticfeedback.HapticFeedback {
                override fun performHapticFeedback(hapticFeedbackType: androidx.compose.ui.hapticfeedback.HapticFeedbackType) {
                    haptics += hapticFeedbackType
                }
            }) {
                AssistantScreen(navigator, hub, hub, startConversation = { error("Unexpected creation") },
                    requestedSession = active.key, management = hub, composerService = null,
                    chatContent = { Text("chat:${it.sessionId}") })
                if (error.value.isNotEmpty()) Text(error.value)
            }
        }
        rule.onNodeWithText("chat:${active.sessionId}").assertExists()
        rule.onNodeWithContentDescription("对话列表").performClick()
        return hub
    }

    private fun archiveFirst() {
        rule.onAllNodesWithContentDescription("对话操作")[0].performClick()
        rule.onNodeWithText("归档").performClick()
        rule.onNode(hasText("归档这个方向？") and hasAnyAncestor(isDialog())).assertExists()
        rule.onNode(hasText("归档") and hasAnyAncestor(isDialog())).performClick()
        rule.onNodeWithText("对话列表").assertExists()
    }

    @Test fun archivingTwoConversationsKeepsTheListOpen() {
        val hub = show()
        archiveFirst()
        rule.onAllNodesWithText(first.title!!).assertCountEquals(0)
        rule.onNodeWithText(second.title!!).assertExists()
        rule.onNodeWithText("chat:main").assertExists()
        archiveFirst()
        rule.onAllNodesWithText(second.title!!).assertCountEquals(0)
        rule.onNodeWithText("chat:main").assertExists()
        assertEquals(listOf(first.key, second.key), hub.archived)
        assertTrue(navigations.isEmpty())
    }

    @Test fun archivingAnotherConversationKeepsTheActiveOne() {
        val hub = show(first)
        rule.onAllNodesWithContentDescription("对话操作")[1].performClick()
        rule.onNodeWithText("归档").performClick()
        rule.onNode(hasText("归档这个方向？") and hasAnyAncestor(isDialog())).assertExists()
        rule.onNode(hasText("归档") and hasAnyAncestor(isDialog())).performClick()
        assertEquals(listOf(second.key), hub.archived)
        rule.onNode(hasText(first.title!!) and hasAnyAncestor(isDialog())).assertExists()
        rule.onAllNodesWithText(second.title!!).assertCountEquals(0)
        rule.onNodeWithText("已归档（1）").assertExists()
        rule.onNodeWithText("chat:a").assertExists()
        rule.onAllNodesWithText("chat:main").assertCountEquals(0)
        assertTrue(navigations.isEmpty())
    }

    // A tap now, "Archived" success with an Undo action immediately (#33698, DESIGN_SYSTEM.md 4.3).
    @Test fun archivingIsFeltAndSaysArchived() {
        show()
        haptics.clear()
        archiveFirst()
        rule.runOnIdle {
            assertTrue(persona.core.designsystem.Haptic.Tap.feedbackType() in haptics)
            assertEquals(listOf("已归档" to persona.core.designsystem.FeedbackStyle.Success), notices)
            assertEquals(listOf("撤销"), undoActions.map { it.label })
        }
        // The fallback toast renders the same Undo label as a real button.
        rule.onNodeWithText("撤销").assertExists()
    }

    // Archiving the open chat moves to the adjacent next one; Undo restores the row and switches back (#33698).
    @Test fun archivingTheActiveConversationMovesToNextAndUndoReturns() {
        val hub = show(first)
        archiveFirst()
        rule.onAllNodesWithText(first.title!!).assertCountEquals(0)
        rule.onNodeWithText("已归档（1）").assertExists()
        assertEquals(listOf(first.key), hub.archived)
        rule.onNodeWithText("chat:b").assertExists()
        rule.onAllNodesWithText("chat:a").assertCountEquals(0)

        // The narrow list is a modal sheet over the page toast; dismiss it so the Undo button is directly targetable.
        rule.runOnIdle { rule.activity.onBackPressedDispatcher.onBackPressed() }
        rule.waitForIdle()
        rule.onNodeWithText("撤销").performClick()
        rule.waitForIdle()
        assertEquals(listOf(first.key), hub.unarchived)
        assertTrue(hub.archived.isEmpty())
        rule.onNodeWithText("chat:a").assertExists()
        rule.onNodeWithContentDescription("对话列表").performClick()
        rule.waitForIdle()
        rule.onNode(hasText(first.title!!) and hasAnyAncestor(isDialog()) and isSelected()).assertExists()
    }

    // Archiving the last open chat has no adjacent next: it lands on Main and Undo returns (#33698).
    @Test fun archivingTheLastConversationOpensMainAndUndoReturns() {
        val hub = show(second)
        // Archive the active second chat directly from its row action (it is a leader, so confirm first).
        rule.onAllNodesWithContentDescription("对话操作")[1].performClick()
        rule.onNodeWithText("归档").performClick()
        rule.onNode(hasText("归档这个方向？") and hasAnyAncestor(isDialog())).assertExists()
        rule.onNode(hasText("归档") and hasAnyAncestor(isDialog())).performClick()
        rule.waitForIdle()
        assertEquals(listOf(second.key), hub.archived)
        rule.onNodeWithText("chat:main").assertExists()
        rule.onAllNodesWithText("chat:b").assertCountEquals(0)

        rule.runOnIdle { rule.activity.onBackPressedDispatcher.onBackPressed() }
        rule.waitForIdle()
        rule.onNodeWithText("撤销").performClick()
        rule.waitForIdle()
        assertEquals(listOf(second.key), hub.unarchived)
        rule.onNodeWithText("chat:b").assertExists()
        rule.onNodeWithContentDescription("对话列表").performClick()
        rule.waitForIdle()
        rule.onNode(hasText(second.title!!) and hasAnyAncestor(isDialog()) and isSelected()).assertExists()
    }

    @Test fun endingTheActiveConversationStillOpensTheMainOneWithoutClosingTheList() {
        val hub = show(first)
        rule.onAllNodesWithContentDescription("对话操作")[0].performClick()
        rule.onNodeWithText("结束…").performClick()
        rule.onNodeWithText("结束对话").performClick()
        assertEquals(listOf(first.key), hub.ended)
        rule.runOnIdle { rule.activity.onBackPressedDispatcher.onBackPressed() }
        rule.onAllNodesWithText("chat:a").assertCountEquals(0)
        rule.onNodeWithText("chat:main").assertExists()
        assertTrue(navigations.isEmpty())
    }

    @Test fun aFailedActiveArchiveKeepsTheListAndSelectionAndAllowsRetry() {
        val hub = show(first)
        hub.fail = true
        archiveFirst()
        rule.onNode(hasText(first.title!!) and hasAnyAncestor(isDialog())).assertExists()
        rule.onNodeWithText("归档失败").assertExists()
        rule.onNodeWithText("chat:a").assertExists()
        assertTrue(hub.archived.isEmpty())
        assertTrue(navigations.isEmpty())
        rule.runOnIdle { rule.activity.onBackPressedDispatcher.onBackPressed() }
        rule.onNodeWithText("chat:a").assertExists()
        rule.onNodeWithContentDescription("对话列表").performClick()
        hub.fail = false
        archiveFirst()
        rule.onAllNodesWithText(first.title!!).assertCountEquals(0)
        assertEquals(listOf(first.key), hub.archived)
        assertTrue(navigations.isEmpty())
    }

    @Test fun theMainConversationStillHasNoArchiveAction() {
        show()
        rule.onNodeWithTag("sidebar-header-main").performTouchInput { longClick() }
        rule.onAllNodesWithText("归档").assertCountEquals(0)
    }

    private inner class Hub : AssistantRepository, MessageSender, AssistantManagement {
        override val assistant = MutableStateFlow(AssistantSnapshot(main.key, listOf(main, first, second), leaders = listOf(first.sessionId, second.sessionId)))
        override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
        val archived = mutableListOf<SessionKey>()
        val unarchived = mutableListOf<SessionKey>()
        val ended = mutableListOf<SessionKey>()
        var fail = false
        override suspend fun archiveConversation(session: SessionKey) {
            check(!fail) { "归档失败" }
            archived += session
        }
        override suspend fun unarchiveConversation(session: SessionKey) {
            archived.remove(session)
            unarchived += session
        }
        override suspend fun archivedConversations(): List<Session> =
            listOf(first, second).filter { it.key in archived }.map { it.copy(archived = true) }
        override suspend fun refresh() {
            assistant.value = assistant.value.copy(conversations = listOf(main, first, second).filter { it.key !in archived })
        }
        override suspend fun warm() = Unit
        override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) = error("Unexpected send")
        override suspend fun endConversation(session: SessionKey) { ended += session }
        override suspend fun tasks(): List<ScheduledTask> = emptyList()
        override suspend fun saveTask(task: ScheduledTask) = error("Unexpected save")
        override suspend fun deleteTask(id: String) = error("Unexpected delete")
        override suspend fun runTask(id: String): SessionKey = error("Unexpected run")
        override suspend fun freshTask(id: String): ScheduledTask = error("Unexpected fresh")
        override suspend fun runs(): List<Run> = emptyList()
        override suspend fun notes() = AssistantNotes()
        override suspend fun setNotes(text: String) = error("Unexpected notes")
        override suspend fun memory(): List<MemoryFile> = emptyList()
        override suspend fun saveMemory(name: String, content: String) = error("Unexpected memory")
        override suspend fun deleteMemory(name: String) = error("Unexpected delete")
    }
}
