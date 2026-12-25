package persona.feature.chat

import androidx.compose.runtime.*
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.api.*
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class UnlistedSessionTest {
    @get:Rule val rule = createComposeRule()
    private val history = Session("desk", "abcd1234", status = "offline", agent = "claude",
        unlisted = true, capabilities = SessionCapabilities(read = true, close = false, rename = false))

    @Test fun headerOmitsMutationsAndResumeEvenOnAMachineWithNoEngine() {
        val machine = Machine("desk", "Desk", online = true, engineHosts = emptyList())
        var session by mutableStateOf(history)
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                val scope = rememberCoroutineScope()
                val resources = LocalResources.current
                val chrome = remember { ChatChromeState(resources, null, scope, {}, {}) }
                ChatHeader(session, machine, listOf(session), chrome, null, false, onBack = {},
                    onOpenSession = {}, onConnectionDetails = {}, onOverlay = {}, onTerminal = {},
                    onResumeInTerminal = {}, onForkSession = {}, agentShares = { ShareModelApi() })
            }
        }
        rule.onNodeWithContentDescription("More actions").performClick()
        for (label in listOf("Delete chat", "Mute notifications", "Resume in Terminal", "Rename", "Close agent", "Share conversation")) {
            rule.onNodeWithText(label).assertDoesNotExist()
        }
        rule.runOnIdle { session = history.copy(unlisted = false, capabilities = SessionCapabilities(read = true, terminal = true)) }
        for (label in listOf("Delete chat", "Mute notifications", "Resume in Terminal", "No terminal engine on Desk", "Share conversation")) {
            rule.onNodeWithText(label).assertExists()
        }
    }

    @Test fun openHistorySurvivesListRefreshUntilReplacedOrClosed() {
        var listed by mutableStateOf(emptyList<Session>())
        var open by mutableStateOf(true)
        var home: ChildSessionHome? = null
        var reads = 0
        val actions = object : ChatActions {
            override suspend fun isMuted(session: Session) = false
            override suspend fun execute(session: Session, action: ChatAction) = error("unexpected write")
            override suspend fun verify(session: Session, action: ChatAction) = error("unexpected verification")
            override suspend fun lookupLink(session: Session): SessionLinkLookup {
                reads++
                return SessionLinkLookup(history)
            }
        }
        rule.setContent {
            if (open) {
                val page = rememberChildSessionHome(history.key, listed, actions, setOf("sessions_lookup"), true)
                SideEffect { home = page }
                DisposableEffect(Unit) { onDispose { home = null } }
            }
        }
        rule.runOnIdle {
            assertEquals(listOf(history), home?.rows)
            assertTrue(listed.isEmpty())
            listed = listOf(Session("desk", "other"))
        }
        rule.runOnIdle {
            assertEquals(listOf(history), home?.rows)
            assertEquals(1, reads)
            listed = listOf(history.copy(unlisted = false))
        }
        rule.runOnIdle {
            assertTrue(home!!.rows.isEmpty())
            open = false
        }
        rule.runOnIdle { assertNull(home); listed = emptyList(); open = true }
        rule.runOnIdle { assertEquals(2, reads); assertEquals(listOf(history), home?.rows); open = false }
        rule.runOnIdle { assertNull(home) }
    }
}
