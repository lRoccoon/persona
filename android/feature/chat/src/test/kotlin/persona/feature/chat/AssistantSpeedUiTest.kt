package persona.feature.chat

import androidx.compose.foundation.layout.Box
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.test.assertContentDescriptionContains
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasContentDescription
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onFirst
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.ModelPick
import persona.core.contracts.ServiceTier
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AgentModel
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantLaunchers
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantNotes
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.LauncherDefault
import persona.core.contracts.api.LauncherModels
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduledTask
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalHubFeatures
import persona.core.designsystem.ModelPillWidth
import persona.core.designsystem.PersonaTheme
import persona.core.domain.models.PersonaModelPanel

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class AssistantSpeedUiTest {
    @get:Rule val rule = createComposeRule()

    private val codexTiers = listOf(
        ServiceTier("default", "Standard"),
        ServiceTier("priority", "Fast"),
        ServiceTier("ultrafast", "Ultrafast"),
    )

    private class FakeManagement(
        private val tiers: List<ServiceTier>,
    ) : AssistantManagement {
        override suspend fun warm() {}
        override suspend fun config() = AssistantConfig(machineId = "box", launcher = "codex", main = "asst-1")
        override suspend fun assistantLauncherList(machineId: String, refresh: Boolean) = AssistantLaunchers(
            launchers = listOf(
                AgentLauncher(name = "codex", displayName = "Codex", agentType = "codex"),
                AgentLauncher(name = "claude", displayName = "Claude", agentType = "claude"),
            ),
            default = LauncherDefault(provider = "codex", model = "gpt-5.4"),
        )
        override suspend fun mainAssistantLauncherList(machineId: String, refresh: Boolean) = assistantLauncherList(machineId, refresh)
        override suspend fun launcherModels(machineId: String, launcher: String): LauncherModels? = when (launcher) {
            "codex" -> LauncherModels(
                agent = "codex",
                models = listOf(
                    AgentModel(id = "gpt-5.4", name = "GPT-5.4", efforts = listOf("low", "medium", "high"), serviceTiers = tiers),
                ),
            )
            "claude" -> LauncherModels(
                agent = "claude",
                models = listOf(
                    AgentModel(id = "claude-sonnet", name = "Sonnet", efforts = listOf("low", "high")),
                ),
            )
            else -> null
        }
        override suspend fun endConversation(session: SessionKey) {}
        override suspend fun tasks(): List<ScheduledTask> = emptyList()
        override suspend fun saveTask(task: ScheduledTask) = task
        override suspend fun deleteTask(id: String) {}
        override suspend fun runTask(id: String) = SessionKey("box", "run")
        override suspend fun freshTask(id: String) = ScheduledTask(id = id)
        override suspend fun runs(): List<Run> = emptyList()
        override suspend fun notes() = AssistantNotes(machineId = "box")
        override suspend fun setNotes(text: String) {}
        override suspend fun memory(): List<MemoryFile> = emptyList()
        override suspend fun saveMemory(name: String, content: String) {}
        override suspend fun deleteMemory(name: String) {}
    }

    private class RecordingActions : ChatActions {
        val asked = mutableListOf<ChatAction>()
        override suspend fun isMuted(session: Session) = false
        override suspend fun execute(session: Session, action: ChatAction): ChatActionResult {
            asked += action
            return ChatActionResult.Done
        }
        override suspend fun verify(session: Session, action: ChatAction): ChatActionResult = ChatActionResult.Done
    }

    @Test fun liveCodexAssistantPillSendsStandaloneServiceTierAndWaitsForPush() {
        val base = Session(
            machineId = "box",
            sessionId = "asst-1",
            assistant = true,
            agent = "codex",
            launcher = "codex",
            model = "gpt-5.4",
            status = "idle",
            state = "idle",
            capabilities = SessionCapabilities(read = true, send = true),
            serviceTier = null,
            serviceTiers = codexTiers,
        )
        var session by mutableStateOf(base)
        val sentTiers = mutableListOf<String>()

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                CompositionLocalProvider(LocalHubFeatures provides setOf(PersonaModelPanel.MODEL_PICK)) {
                    Box {
                        PersonaModelPill(
                            session = session,
                            machineId = "box",
                            management = FakeManagement(codexTiers),
                            width = ModelPillWidth.Compact,
                            pagePick = null,
                            onPagePick = {},
                            onNotice = {},
                            onServiceTier = { tier, done ->
                                sentTiers += tier
                                done(true)
                            },
                        )
                    }
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("model-pill").performClick()
        rule.waitForIdle()
        rule.onAllNodes(hasContentDescription("Customize") and hasAnyAncestor(isDialog())).onFirst().performClick()
        rule.waitForIdle()

        rule.onNodeWithTag("model-panel-speed").assertIsDisplayed()
        rule.onNodeWithTag("speed-option-fast").performClick()
        rule.waitForIdle()
        assertEquals(listOf("priority"), sentTiers)
        rule.onNodeWithTag("pill-speed-fast", useUnmergedTree = true).assertDoesNotExist()

        rule.runOnUiThread { session = base.copy(serviceTier = "priority") }
        rule.waitForIdle()
        rule.onNodeWithTag("pill-speed-fast", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("model-pill").assertContentDescriptionContains("Fast", substring = true)

        rule.onNodeWithTag("speed-option-standard").performClick()
        rule.waitForIdle()
        assertEquals(listOf("priority", "default"), sentTiers)
    }

    @Test fun newChatStarterGatesStartSpeedOnFeatureAndClearsOnNonCodexOrReset() {
        var features by mutableStateOf(setOf(PersonaModelPanel.MODEL_PICK, PersonaModelPanel.START_SERVICE_TIER))
        var pagePick by mutableStateOf<ModelPick?>(null)
        var pageTier by mutableStateOf<String?>(null)

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                CompositionLocalProvider(LocalHubFeatures provides features) {
                    Box {
                        PersonaModelPill(
                            session = null,
                            machineId = "box",
                            management = FakeManagement(codexTiers),
                            width = ModelPillWidth.Compact,
                            pagePick = pagePick,
                            onPagePick = { pagePick = it },
                            onNotice = {},
                            pageServiceTier = pageTier,
                            onPageServiceTier = { pageTier = it },
                            startSpeedSupported = true,
                        )
                    }
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("model-pill").performClick()
        rule.waitForIdle()
        rule.onAllNodes(hasContentDescription("Customize") and hasAnyAncestor(isDialog())).onFirst().performClick()
        rule.waitForIdle()

        rule.onNodeWithTag("model-panel-speed").assertIsDisplayed()
        rule.onNodeWithTag("speed-option-fast").performClick()
        rule.waitForIdle()
        assertEquals("priority", pageTier)
        assertEquals("codex", pagePick?.launcher)
        rule.onNodeWithTag("pill-speed-fast", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("model-pill").assertContentDescriptionContains("Fast", substring = true)

        rule.onNodeWithTag("speed-option-ultrafast").performClick()
        rule.waitForIdle()
        assertEquals("ultrafast", pageTier)

        // Switching to a Claude model clears Codex start speed.
        rule.onNode(hasContentDescription("Back") and hasAnyAncestor(isDialog())).performClick()
        rule.waitForIdle()
        rule.onNode(hasText("Sonnet") and hasAnyAncestor(isDialog())).performClick()
        rule.waitForIdle()
        assertEquals("claude", pagePick?.launcher)
        assertNull(pageTier)

        // Older hub without assistant_start_service_tier hides starter speed section.
        rule.runOnUiThread {
            features = setOf(PersonaModelPanel.MODEL_PICK)
            pagePick = ModelPick("codex", "gpt-5.4")
        }
        rule.waitForIdle()
        rule.onNodeWithTag("model-pill").performClick()
        rule.waitForIdle()
        rule.onAllNodes(hasContentDescription("Customize") and hasAnyAncestor(isDialog())).onFirst().performClick()
        rule.waitForIdle()
        assertTrue(rule.onAllNodes(hasTestTag("model-panel-speed")).fetchSemanticsNodes().isEmpty())
    }

    @Test fun briefAndBoardModeSheetExposesLiveAssistantSpeed() {
        val actions = RecordingActions()
        val session = Session(
            machineId = "box",
            sessionId = "asst-brief",
            assistant = true,
            agent = "codex",
            launcher = "codex",
            model = "gpt-5.4",
            status = "idle",
            state = "idle",
            capabilities = SessionCapabilities(read = true, send = true),
            serviceTiers = codexTiers,
        )
        assertTrue(SessionModes.hasModeSheet(session, hasWorktrees = false))

        var style by mutableStateOf(AppStyle.Brief)
        var openRequested by mutableStateOf(true)
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = style) {
                val scope = rememberCoroutineScope()
                val res = LocalResources.current
                val chrome = remember { ChatChromeState(res, actions, scope, {}, {}) }
                Box {
                    ChatModeBar(
                        session = session,
                        state = chrome,
                        online = true,
                        openRequested = openRequested,
                        onOpenHandled = { openRequested = false },
                    )
                }
            }
        }
        for (nextStyle in listOf(AppStyle.Brief, AppStyle.Board)) {
            actions.asked.clear()
            rule.runOnUiThread {
                style = nextStyle
                openRequested = true
            }
            rule.waitForIdle()
            rule.onNode(hasTestTag("mode-sheet-speed-fast") and hasAnyAncestor(isDialog()))
                .assertIsDisplayed()
                .performClick()
            rule.waitForIdle()
            assertEquals(listOf(ChatAction.Modes(serviceTier = "priority")), actions.asked)
        }
    }
}
