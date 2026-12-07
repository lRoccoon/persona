package persona.core.domain.models

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.ModelPick
import persona.core.contracts.ServiceTier
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AgentModel
import persona.core.contracts.api.AssistantLaunchers
import persona.core.contracts.api.LauncherDefault
import persona.core.contracts.api.LauncherModels

class PersonaModelPanelSpeedTest {
    private val codexTiers = listOf(
        ServiceTier("default", "Standard"),
        ServiceTier("priority", "Fast"),
        ServiceTier("ultrafast", "Ultrafast"),
    )

    private val info = AssistantLaunchers(
        launchers = listOf(
            AgentLauncher(name = "codex", displayName = "Codex", agentType = "codex"),
            AgentLauncher(name = "claude", displayName = "Claude", agentType = "claude"),
        ),
        default = LauncherDefault(provider = "codex", model = "gpt-5.4"),
    )

    private val codexList = ModelList(
        read = true,
        list = LauncherModels(
            agent = "codex",
            models = listOf(
                AgentModel(id = "gpt-5.4", name = "GPT-5.4", efforts = listOf("low", "medium", "high"), serviceTiers = codexTiers),
                AgentModel(id = "gpt-mini", name = "GPT Mini", efforts = listOf("low")),
            ),
        ),
    )

    private val claudeList = ModelList(
        read = true,
        list = LauncherModels(
            agent = "claude",
            models = listOf(AgentModel(id = "claude-sonnet", name = "Sonnet", efforts = listOf("low", "high"))),
        ),
    )

    private fun listFor(provider: String): ModelList = when (provider) {
        "codex" -> codexList
        "claude" -> claudeList
        else -> ModelList(read = true)
    }

    @Test fun liveAssistantSessionExposesSpeedOptionsAndPillBadgeOnlyWhenAdvertised() {
        val live = Session(
            machineId = "box",
            sessionId = "s-asst",
            assistant = true,
            agent = "codex",
            launcher = "codex",
            model = "gpt-5.4",
            status = "idle",
            state = "idle",
            capabilities = SessionCapabilities(read = true, send = true),
            serviceTier = "priority",
            serviceTiers = codexTiers,
        )
        val chat = PersonaModelPanel.Chat(session = live, isMain = true, kept = true)
        val setup = PersonaModelPanel.setup(chat, info)
        assertEquals("fast", setup.speed)

        val panel = PersonaModelPanel.panel(setup, info, ::listFor, typed = false, engine = "codex", running = true, session = live)
        val currentModel = panel.providers.first { it.id == "codex" }.models!!.first { it.id == "gpt-5.4" }
        assertEquals(listOf("standard", "fast", "ultrafast"), currentModel.speeds.map { it.id })
        assertEquals("fast", panel.state.current?.effectiveSpeed)
        assertEquals("fast", PersonaModelPanel.pill(chat, setup, info, codexList).setup.speed)

        // Older hub without service_tiers exposes no speed options on live model.
        val legacy = live.copy(serviceTier = null, serviceTiers = emptyList())
        val legacyChat = PersonaModelPanel.Chat(session = legacy, isMain = true, kept = true)
        val legacySetup = PersonaModelPanel.setup(legacyChat, info)
        val legacyPanel = PersonaModelPanel.panel(legacySetup, info, ::listFor, typed = false, engine = "codex", running = true, session = legacy)
        assertTrue(legacyPanel.providers.first { it.id == "codex" }.models!!.first { it.id == "gpt-5.4" }.speeds.isEmpty())
        assertNull(PersonaModelPanel.pill(legacyChat, legacySetup, info, codexList).setup.speed)
    }

    @Test fun newChatStarterGatesSpeedOnFeatureAndCodexModelSupport() {
        val supportedChat = PersonaModelPanel.Chat(
            session = null,
            isMain = false,
            kept = true,
            pagePick = ModelPick("codex", "gpt-5.4"),
            pageSpeed = "fast",
            startSpeedSupported = true,
        )
        val setup = PersonaModelPanel.setup(supportedChat, info)
        assertEquals("fast", setup.speed)
        val panel = PersonaModelPanel.panel(setup, info, ::listFor, typed = false, starting = true)
        assertTrue(panel.state.starting)
        val codexModels = panel.providers.first { it.id == "codex" }.models!!
        assertEquals(listOf("standard", "fast", "ultrafast"), codexModels.first { it.id == "gpt-5.4" }.speeds.map { it.id })
        assertTrue(codexModels.first { it.id == "gpt-mini" }.speeds.isEmpty())
        assertTrue(panel.providers.first { it.id == "claude" }.models!!.first().speeds.isEmpty())
        assertEquals("fast", panel.state.current?.effectiveSpeed)
        assertEquals("fast", PersonaModelPanel.pill(supportedChat, setup, info, codexList).setup.speed)

        // Unsupported model on starter clears pill speed badge even if pageSpeed was held.
        val miniChat = supportedChat.copy(pagePick = ModelPick("codex", "gpt-mini"))
        val miniSetup = PersonaModelPanel.setup(miniChat, info)
        assertNull(PersonaModelPanel.pill(miniChat, miniSetup, info, codexList).setup.speed)

        // Older hub without assistant_start_service_tier hides start speeds and omits badge.
        val oldHubChat = supportedChat.copy(startSpeedSupported = false)
        val oldSetup = PersonaModelPanel.setup(oldHubChat, info)
        assertNull(oldSetup.speed)
        val oldPanel = PersonaModelPanel.panel(oldSetup, info, ::listFor, typed = false, starting = false)
        assertTrue(oldPanel.providers.first { it.id == "codex" }.models!!.first { it.id == "gpt-5.4" }.speeds.isEmpty())
        assertNull(PersonaModelPanel.pill(oldHubChat, oldSetup, info, codexList).setup.speed)
    }
}
