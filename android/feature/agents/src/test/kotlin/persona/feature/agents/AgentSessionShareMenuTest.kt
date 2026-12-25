package persona.feature.agents

import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Session
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility.Hidden
import persona.core.designsystem.JAction
import persona.core.designsystem.PersonaTheme
import persona.core.domain.sort.AgentSession
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.SecondaryAction.AgentFork
import persona.core.moduleapi.SecondaryAction.AgentShare

/** Verifies Share conversation is first in an Agent's More menu (#26554, DESIGN_SYSTEM.md §4.9). */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
class AgentSessionShareMenuTest {
    @get:Rule val rule = createComposeRule()

    @Test fun historyOnlyMenusNeverOfferPinMuteArchiveDeleteOrFork() {
        val row = AgentSession(Session("desk", "history", status = "offline", unlisted = true))
        var live: List<JAction>? = null
        var stopped: List<JAction>? = null
        var opened = false
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                live = AgentSessionMenuItems(
                    row, pinned = false, muted = false, busy = false, onOpen = {}, onPin = {}, onMute = {},
                    onRead = {}, onRename = {}, onStopLoop = {}, onHandoff = {}, onClose = {}, onDelete = {},
                    archive = JAction("Archive") {},
                )
                stopped = agentStoppedSessionMenuItems(
                    row, shareAction = {}, hubOnline = true, forkOnline = true, busy = false,
                    takeoverActions = emptyList(), forkAction = {}, archiveAction = JAction("Archive") {},
                    showDelete = true, onOpen = { opened = true }, onDelete = {},
                )
            }
        }
        rule.waitForIdle()
        assertTrue(live!!.isEmpty())
        stopped!!.single().onClick()
        assertTrue(opened)
    }

    @Test fun shareConversationIsFirstInLiveAndStoppedAgentMenus() {
        val liveSession = Session(
            machineId = "mac",
            sessionId = "s1",
            title = "Release work",
            status = "idle",
            paneId = "w1:p1",
            manager = "assistant",
        )
        val stoppedSession = liveSession.copy(sessionId = "s2", status = "ended", paneId = null)
        var liveItems: List<JAction> = emptyList()
        var stoppedItems: List<JAction> = emptyList()
        var shared = false
        val placements = MutableStateFlow(UIPlacementEditorState())

        rule.setContent {
            CompositionLocalProvider(LocalUIPlacementState provides placements) {
                PersonaTheme(reduceMotion = true) {
                    liveItems = AgentSessionMenuItems(
                        row = AgentSession(liveSession),
                        pinned = false,
                        muted = false,
                        busy = false,
                        onOpen = {},
                        onPin = {},
                        onMute = {},
                        onRead = {},
                        onRename = {},
                        onStopLoop = {},
                        onHandoff = {},
                        onClose = {},
                        onShare = { shared = true },
                        onFork = {},
                    )
                    stoppedItems = agentStoppedSessionMenuItems(
                        row = AgentSession(stoppedSession),
                        shareAction = { shared = true },
                        hubOnline = true,
                        forkOnline = true,
                        busy = false,
                        takeoverActions = emptyList(),
                        forkAction = {},
                        archiveAction = null,
                        showDelete = false,
                        onOpen = {},
                        onDelete = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        assertEquals("Share conversation", liveItems.first().label)
        assertTrue(liveItems.first().enabled)
        assertEquals("Share conversation", stoppedItems.first().label)
        liveItems.first().onClick()
        assertTrue(shared)

        val baseline = listOf(UIPlacementBucket(UIPlacementScope("global"), AgentShare.surface.region.id,
            entries = listOf(AgentShare, AgentFork).map { UIPlacementEntry(it.id, UIPlacementBinding(hosts = listOf("android")), Hidden) }))
        val before = listOf(liveItems, stoppedItems).map { items -> items.map { it.label } }
        placements.value = UIPlacementEditorState(UIPlacementSnapshot(
            UIPlacementLayout(revision = UIPlacementRevision("accepted"), baseline = baseline),
            UIPlacementRecommendation("current", baseline),
        ), UIPlacementAccess.Ready)
        rule.waitForIdle()
        val hidden = setOf("Share conversation", "Branch to new chat")
        assertTrue(before.all { it.containsAll(hidden) })
        assertEquals(before.map { it - hidden }, listOf(liveItems, stoppedItems).map { items -> items.map { it.label } })
    }
}
