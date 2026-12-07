package persona.feature.assistant.settings

import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasNoClickAction
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.test.performTextClearance
import androidx.compose.ui.test.performTextInput
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.AutoSupervisionMode
import persona.core.contracts.api.OrchestrationPolicy
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.StandingMemoryBytes
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalManagerRoster
import persona.core.designsystem.PersonaTheme

/**
 * Compose UI regression tests for automatic supervision mode (#16475) and standing memory budget (#17862)
 * in Settings › Assistant across modern hubs, legacy boolean-only hubs, older hubs, unknown values, and all three styles.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h2600dp")
class AssistantHubPreferencesTest {
    @get:Rule val rule = createComposeRule()
    @After fun reset() = AssistantManagerChoice.reset()

    private val roster = ManagerRoster(
        listOf(HubManager("assistant", "Personal", online = true, isDefault = true)),
        "assistant",
    )

    @Test fun modernHubShowsBothPickersAndSavesChoicesAcrossAllThreeStyles() {
        val values = mutableMapOf(
            "assistant" to AssistantConfig(
                manager = "assistant",
                machineId = "server",
                mainSupervisesOwnTasks = false,
                autoSupervisionMode = AutoSupervisionMode.All,
                autoSupervisionMessages = true,
                memoryExtensionStandingBytes = StandingMemoryBytes.Kb4,
                orchestrationPolicy = OrchestrationPolicy.Guided,
                interjectBackground = false,
            ),
        )
        var style by mutableStateOf(AppStyle.Glass)
        rule.setContent {
            CompositionLocalProvider(LocalManagerRoster provides roster) {
                PersonaTheme(style = style, reduceMotion = true) {
                    AssistantSettingsScreen(AssistantSettingsManagerTest.Hub(values), emptyList(), onBack = {})
                }
            }
        }
        AssistantManagerChoice.choose("hub", null, "assistant")
        rule.waitForIdle()

        // Verify both rows render cleanly across Glass, Brief, and Board.
        for (s in AppStyle.entries) {
            rule.runOnIdle { style = s }
            rule.waitForIdle()
            rule.onNodeWithTag("assistant-standing-memory").performScrollTo().assertIsDisplayed()
            rule.onNodeWithTag("assistant-supervision-mode").performScrollTo().assertIsDisplayed()
            rule.onNodeWithTag("assistant-orchestration-policy").performScrollTo().assertIsDisplayed()
            rule.onNodeWithTag("assistant-follow-up-behavior").performScrollTo().assertIsDisplayed()
        }

        // Standing memory: 4 KB (default) -> 16 KB
        rule.onNodeWithTag("assistant-standing-memory").performScrollTo()
        rule.onNodeWithText("4 KB (default)").assertExists()
        rule.onNodeWithTag("assistant-standing-memory").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("8 KB").assertExists()
        rule.onNodeWithText("16 KB").performClick()
        rule.waitForIdle()
        assertEquals(StandingMemoryBytes.Kb16, values.getValue("assistant").memoryExtensionStandingBytes)
        rule.onNodeWithText("16 KB").assertExists()

        // Supervision mode: All (default) -> Results and decisions only -> Off
        rule.onNodeWithTag("assistant-supervision-mode").performScrollTo()
        rule.onNodeWithText("All (default)").assertExists()
        rule.onNodeWithTag("assistant-supervision-mode").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Results and decisions only").performClick()
        rule.waitForIdle()
        assertEquals(AutoSupervisionMode.Outcomes, values.getValue("assistant").autoSupervisionMode)
        rule.onNodeWithText("Results and decisions only").assertExists()

        rule.onNodeWithTag("assistant-supervision-mode").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Off").performClick()
        rule.waitForIdle()
        assertEquals(AutoSupervisionMode.Off, values.getValue("assistant").autoSupervisionMode)
        assertEquals(false, values.getValue("assistant").autoSupervisionMessages)

        // Orchestration policy: Guided (default) -> Model-led
        rule.onNodeWithTag("assistant-orchestration-policy").performScrollTo()
        rule.onNodeWithText("Guided (default)").assertExists()
        rule.onNodeWithTag("assistant-orchestration-policy").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Model-led").performClick()
        rule.waitForIdle()
        assertEquals(OrchestrationPolicy.ModelLed, values.getValue("assistant").orchestrationPolicy)
        rule.onNodeWithText("Model-led").assertExists()

        // Follow-up behavior: Queue (default) -> Send immediately
        rule.onNodeWithTag("assistant-follow-up-behavior").performScrollTo()
        rule.onNodeWithText("Queue (default)").assertExists()
        rule.onNodeWithTag("assistant-follow-up-behavior").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Send immediately").performClick()
        rule.waitForIdle()
        assertEquals(true, values.getValue("assistant").interjectBackground)
        rule.onNodeWithText("Send immediately").assertExists()
    }

    @Test fun legacyHubOffersTwoSupervisionChoicesAndHidesStandingMemory() {
        val values = mutableMapOf(
            "assistant" to AssistantConfig(
                manager = "assistant",
                machineId = "server",
                autoSupervisionMessages = true,
            ),
        )
        rule.setContent {
            CompositionLocalProvider(LocalManagerRoster provides roster) {
                PersonaTheme(reduceMotion = true) {
                    AssistantSettingsScreen(AssistantSettingsManagerTest.Hub(values), emptyList(), onBack = {})
                }
            }
        }
        AssistantManagerChoice.choose("hub", null, "assistant")
        rule.waitForIdle()

        rule.onNodeWithTag("assistant-standing-memory").assertDoesNotExist()
        rule.onNodeWithTag("assistant-supervision-mode").performScrollTo().performClick()
        rule.waitForIdle()
        assertEquals(0, rule.onAllNodesWithText("Results and decisions only").fetchSemanticsNodes().size)
        rule.onNodeWithText("Off").performClick()
        rule.waitForIdle()
        assertNull(values.getValue("assistant").autoSupervisionMode)
        assertEquals(false, values.getValue("assistant").autoSupervisionMessages)
    }

    @Test fun olderHubOmittingBothFieldsHidesBothControls() {
        val values = mutableMapOf(
            "assistant" to AssistantConfig(manager = "assistant", machineId = "server"),
        )
        rule.setContent {
            CompositionLocalProvider(LocalManagerRoster provides roster) {
                PersonaTheme(reduceMotion = true) {
                    AssistantSettingsScreen(AssistantSettingsManagerTest.Hub(values), emptyList(), onBack = {})
                }
            }
        }
        AssistantManagerChoice.choose("hub", null, "assistant")
        rule.waitForIdle()

        rule.onNodeWithTag("assistant-supervision-mode").assertDoesNotExist()
        rule.onNodeWithTag("assistant-standing-memory").assertDoesNotExist()
        rule.onNodeWithTag("assistant-orchestration-policy").assertDoesNotExist()
        rule.onNodeWithTag("assistant-follow-up-behavior").assertDoesNotExist()
    }

    @Test fun digestSwitchAndMinutesWriteThroughAndOlderHubHidesThem() {
        val values = mutableMapOf(
            "assistant" to AssistantConfig(
                manager = "assistant", machineId = "server", autoSupervisionMode = AutoSupervisionMode.All,
                supervisionDigestEnabled = false, supervisionBatchMinutes = 10,
                supervisionTodoIntervalMinutes = 10, supervisionDedupWindowMinutes = 30,
            ),
        )
        rule.setContent {
            CompositionLocalProvider(LocalManagerRoster provides roster) {
                PersonaTheme(reduceMotion = true) {
                    AssistantSettingsScreen(AssistantSettingsManagerTest.Hub(values), emptyList(), onBack = {})
                }
            }
        }
        AssistantManagerChoice.choose("hub", null, "assistant")
        rule.waitForIdle()
        rule.onNodeWithTag("assistant-supervision-digest").performScrollTo().assertIsDisplayed()
        rule.onNodeWithTag("assistant-digest-batch").assertDoesNotExist()
        rule.onNodeWithTag("assistant-supervision-digest").performClick()
        rule.waitForIdle()
        assertEquals(true, values.getValue("assistant").supervisionDigestEnabled)
        rule.onNodeWithTag("assistant-digest-batch").performScrollTo().performClick()
        rule.waitForIdle()
        val minutesInput = rule.onNode(hasSetTextAction() and hasAnyAncestor(hasTestTag("assistant-digest-minutes-input")))
        minutesInput.performTextClearance()
        minutesInput.performTextInput("15")
        rule.onNodeWithTag("assistant-digest-minutes-save").performClick()
        rule.waitForIdle()
        assertEquals(15, values.getValue("assistant").supervisionBatchMinutes)
    }

    @Test fun unknownFutureValuesStayVisibleWithoutCoercionAndAllowSwitchingToKnownOptions() {
        val values = mutableMapOf(
            "assistant" to AssistantConfig(
                manager = "assistant",
                machineId = "server",
                autoSupervisionMode = AutoSupervisionMode.Unknown("digest_only"),
                memoryExtensionStandingBytes = StandingMemoryBytes.Unknown(32768),
                orchestrationPolicy = OrchestrationPolicy.Unknown("custom_future"),
            ),
        )
        rule.setContent {
            CompositionLocalProvider(LocalManagerRoster provides roster) {
                PersonaTheme(reduceMotion = true) {
                    AssistantSettingsScreen(AssistantSettingsManagerTest.Hub(values), emptyList(), onBack = {})
                }
            }
        }
        AssistantManagerChoice.choose("hub", null, "assistant")
        rule.waitForIdle()

        rule.onNodeWithTag("assistant-standing-memory").performScrollTo()
        rule.onNodeWithText("32768").assertExists()
        rule.onNodeWithTag("assistant-standing-memory").performClick()
        rule.waitForIdle()
        rule.onNode(hasText("32768") and hasNoClickAction()).assertExists()
        rule.onNodeWithText("8 KB").assertIsEnabled().performClick()
        rule.waitForIdle()
        assertEquals(StandingMemoryBytes.Kb8, values.getValue("assistant").memoryExtensionStandingBytes)

        rule.onNodeWithTag("assistant-supervision-mode").performScrollTo()
        rule.onNodeWithText("digest_only").assertExists()
        rule.onNodeWithTag("assistant-supervision-mode").performClick()
        rule.waitForIdle()
        rule.onNode(hasText("digest_only") and hasNoClickAction()).assertExists()
        rule.onNodeWithText("All (default)").assertIsEnabled().performClick()
        rule.waitForIdle()
        assertEquals(AutoSupervisionMode.All, values.getValue("assistant").autoSupervisionMode)

        rule.onNodeWithTag("assistant-orchestration-policy").performScrollTo()
        rule.onNodeWithText("custom_future").assertExists()
        rule.onNodeWithTag("assistant-orchestration-policy").performClick()
        rule.waitForIdle()
        rule.onNode(hasText("custom_future") and hasNoClickAction()).assertExists()
        rule.onNodeWithText("Model-led").assertIsEnabled().performClick()
        rule.waitForIdle()
        assertEquals(OrchestrationPolicy.ModelLed, values.getValue("assistant").orchestrationPolicy)
    }
}
