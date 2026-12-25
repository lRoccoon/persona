package persona.feature.assistant

import android.content.res.Configuration
import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithContentDescription
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.After
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantNotes
import persona.core.contracts.api.AssistantRepository
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.DraftSnapshot
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduledTask
import persona.core.contracts.api.MainConversationSender
import persona.core.designsystem.LocalManagerRoster
import persona.core.designsystem.PersonaTheme
import persona.core.navigation.AppTab
import persona.core.navigation.Navigator
import java.io.File

/**
 * Light/dark evidence for the fast, reversible archive flow (#33698): before archiving the open Trip plan, right after
 * it (row gone, pane on Main, "Archived" + Undo toast), and after tapping Undo (row and Trip plan restored). PNGs are
 * written to `build/assistant-archive-undo-shots/` (or `-Dpersona.archiveUndoShots=<dir>`) and are never committed.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1200dp-xhdpi")
class AssistantArchiveUndoShotsTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val main = SessionKey("mac", "main")
    private val side = SessionKey("mac", "side")
    private val navigator = object : Navigator {
        override fun navigate(key: NavKey) = Unit
        override fun back() = Unit
        override fun selectTab(tab: AppTab) = Unit
    }

    @Before fun setup() = AssistantManagerChoice.choose("hub", null, "assistant")
    @After fun cleanup() = AssistantManagerChoice.reset()

    private class Hub(main: SessionKey) : AssistantRepository, MessageSender, MainConversationSender, AssistantManagement {
        private val all = listOf(
            Session(machineId = "mac", sessionId = "main", title = "Main chat", assistant = true),
            Session(machineId = "mac", sessionId = "side", title = "Trip plan", assistant = true),
        )
        override val assistant = MutableStateFlow(AssistantSnapshot(mainSession = main, conversations = all, managerId = "assistant"))
        override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
        val archived = mutableListOf<SessionKey>()
        val unarchived = mutableListOf<SessionKey>()
        override suspend fun refresh() {
            assistant.value = assistant.value.copy(conversations = all.filter { it.key !in archived })
        }
        override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?) = Unit
        override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) = Unit
        override suspend fun archiveConversation(session: SessionKey) { archived += session }
        override suspend fun unarchiveConversation(session: SessionKey) {
            archived.remove(session)
            unarchived += session
        }
        override suspend fun endConversation(session: SessionKey) = Unit
        override suspend fun archivedConversations(): List<Session> =
            all.filter { it.key in archived }.map { it.copy(archived = true) }
        override suspend fun warm() = Unit
        override suspend fun tasks(): List<ScheduledTask> = emptyList()
        override suspend fun saveTask(task: ScheduledTask): ScheduledTask = task
        override suspend fun deleteTask(id: String) = Unit
        override suspend fun runTask(id: String): SessionKey = error("Unexpected run")
        override suspend fun freshTask(id: String): ScheduledTask = error("Unexpected fresh")
        override suspend fun runs(): List<Run> = emptyList()
        override suspend fun notes() = AssistantNotes()
        override suspend fun setNotes(text: String) = error("Unexpected notes")
        override suspend fun memory(): List<MemoryFile> = emptyList()
        override suspend fun saveMemory(name: String, content: String) = error("Unexpected memory")
        override suspend fun deleteMemory(name: String) = error("Unexpected delete")
        suspend fun start() = SessionKey("mac", "new")
    }

    @Test fun archiveUndoBeforeAfterLightAndDark() {
        var dark by mutableStateOf(false)
        var round by mutableIntStateOf(0)
        var hub by mutableStateOf(Hub(main))
        rule.setFlatSidebarContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true) {
                val configuration = Configuration(LocalConfiguration.current).apply {
                    uiMode = (uiMode and Configuration.UI_MODE_NIGHT_MASK.inv()) or
                        if (dark) Configuration.UI_MODE_NIGHT_YES else Configuration.UI_MODE_NIGHT_NO
                }
                CompositionLocalProvider(
                    LocalConfiguration provides configuration,
                    LocalManagerRoster provides ManagerRoster(listOf(
                        HubManager("assistant", "Helper", online = true, isDefault = true),
                    ), "assistant"),
                ) {
                    Box(Modifier.testTag("shot").width(400.dp).height(1200.dp)
                        .background(PersonaTheme.palette.background)) {
                        key(round) {
                            AssistantScreen(
                                navigator, hub, hub, hub::start, composerService = null,
                                mainConversationSender = hub, management = hub, requestedSession = side,
                                chatContent = { key -> StandInChat(key) },
                            )
                        }
                    }
                }
            }
        }

        fun reset(isDark: Boolean) {
            dark = isDark
            hub = Hub(main)
            round++
            rule.waitForIdle()
            rule.onNodeWithText("Plan a weekend in the mountains").assertExists()
        }

        for (isDark in listOf(false, true)) {
            val theme = if (isDark) "dark" else "light"
            reset(isDark)

            openList()
            captureAllWindows("archive-undo-$theme-1-before")

            rule.onAllNodesWithContentDescription("Chat actions")[0].performClick()
            rule.onNodeWithText("Archive").performClick()
            rule.waitUntil(5_000) { hub.archived == listOf(side) }
            rule.waitForIdle()
            rule.onNodeWithText("Archived").assertExists()
            rule.onNodeWithText("Undo").assertExists()
            // The active archived chat had no next sibling, so the pane moved to Main.
            rule.onNodeWithText("What's on my calendar today?").assertExists()

            // The narrow conversation list is a modal sheet over the page toast; dismiss it so the Undo notice is
            // fully visible and targetable in the composite capture.
            rule.runOnIdle { rule.activity.onBackPressedDispatcher.onBackPressed() }
            rule.waitForIdle()
            captureAllWindows("archive-undo-$theme-2-archived-toast")

            rule.onNodeWithText("Undo").performClick()
            rule.waitUntil(5_000) { hub.unarchived == listOf(side) }
            rule.waitForIdle()
            rule.onNodeWithText("Plan a weekend in the mountains").assertExists()
            captureAllWindows("archive-undo-$theme-3-restored")
        }
    }

    private fun openList() {
        rule.onNodeWithContentDescription("Chats").performClick()
        rule.waitForIdle()
    }

    private fun captureAllWindows(name: String) {
        rule.waitForIdle()
        val bitmap = rule.runOnIdle { captureWindows() }
        val out = File(System.getProperty("persona.archiveUndoShots") ?: "build/assistant-archive-undo-shots").also { it.mkdirs() }
        File(out, "$name.png").outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
    }

    @Suppress("UNCHECKED_CAST")
    private fun captureWindows(): Bitmap {
        val global = Class.forName("android.view.WindowManagerGlobal")
        val instance = global.getMethod("getInstance").invoke(null)
        val views = global.getDeclaredField("mViews").apply { isAccessible = true }.get(instance) as List<android.view.View>
        val bitmap = Bitmap.createBitmap(views.first().width, views.first().height, Bitmap.Config.ARGB_8888)
        val canvas = android.graphics.Canvas(bitmap)
        views.forEach { view ->
            val position = IntArray(2).also { view.getLocationOnScreen(it) }
            canvas.save(); canvas.translate(position[0].toFloat(), position[1].toFloat()); view.draw(canvas); canvas.restore()
        }
        return bitmap
    }

    @Composable
    private fun StandInChat(key: SessionKey) {
        val isSide = key.sessionId == "side"
        val title = if (isSide) "Trip plan" else "Main chat"
        val question = if (isSide) "Plan a weekend in the mountains" else "What's on my calendar today?"
        val answer = if (isSide) "Here is a two-day plan with a cabin near the trailhead."
        else "Two meetings: design review at 10:00 and a 1:1 at 15:30."
        Column(Modifier.fillMaxSize().padding(16.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            Text(title, Modifier.align(Alignment.CenterHorizontally), style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink3)
            Text(question, style = PersonaTheme.type.body, color = PersonaTheme.palette.ink)
            Text(answer, style = PersonaTheme.type.body, color = PersonaTheme.palette.ink)
            Box(Modifier.fillMaxWidth().weight(1f))
            Box(Modifier.fillMaxWidth().height(48.dp).background(PersonaTheme.palette.surface))
        }
    }
}
