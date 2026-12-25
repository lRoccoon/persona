package persona.feature.chat

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.HeldAgentMessage
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionCompaction
import persona.core.contracts.SessionKey
import persona.core.contracts.UndeliveredReason
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.ChatRepository
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.Interaction
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.Resolution
import persona.core.contracts.api.SessionsRepository
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalHubFeatures
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class OptimisticKeptChatTest {
    @get:Rule val rule = createComposeRule()

    private val key = SessionKey("mac", "assistant-1")

    private class FakeOptimisticSessions(initial: List<Session>) : SessionsRepository {
        override val machines = MutableStateFlow(listOf(Machine("mac", "Mac", online = true)))
        override val sessions = MutableStateFlow(initial)
        private var version = 0L
        private val entries = mutableMapOf<SessionKey, List<Pair<HeldAgentMessage, Long>>>()
        override val optimisticUndelivered = MutableStateFlow<Map<SessionKey, List<HeldAgentMessage>>>(emptyMap())
        override fun optimisticUndeliveredVersion(machineId: String?): Long = version
        override suspend fun refresh() = Unit

        fun addOptimistic(session: SessionKey, message: HeldAgentMessage) {
            if (message.id.isBlank()) return
            val existing = entries[session].orEmpty()
            if (existing.any { it.first.id.equals(message.id, ignoreCase = true) }) return
            entries[session] = existing + (message to ++version)
            optimisticUndelivered.value = entries.mapValues { (_, list) -> list.map { it.first } }
        }

        override suspend fun reconcileUndelivered(rows: List<Session>, upToVersion: Long) {
            for (row in rows) {
                if (row.waiting != null) continue
                val existing = entries[row.key] ?: continue
                val ids = row.undelivered.orEmpty().mapTo(HashSet()) { it.id.lowercase() }
                val remaining = existing.filterNot { (msg, v) -> v <= upToVersion || msg.id.lowercase() in ids }
                if (remaining.isEmpty()) entries.remove(row.key) else entries[row.key] = remaining
            }
            optimisticUndelivered.value = entries.mapValues { (_, list) -> list.map { it.first } }
        }
    }

    @Test fun compactionTextAndAttachmentTransitionFromOutboxToOptimisticKeptAndConvergeWithoutGapOrDuplicate() {
        val summaryRow = Session(
            machineId = key.machineId,
            sessionId = key.sessionId,
            title = "Assistant",
            assistant = true,
            waiting = false,
            compaction = SessionCompaction(state = "running"),
        )
        val firstAuthoritative = HeldAgentMessage(
            id = "m-existing",
            text = "Already queued",
            state = "waiting",
            reason = UndeliveredReason.QUEUED,
        )
        var completeFromServer = summaryRow.copy(waiting = null, undelivered = listOf(firstAuthoritative))
        val sessions = FakeOptimisticSessions(listOf(summaryRow))
        val snapshot = MutableStateFlow(ChatSnapshot(loading = false))
        val chats = object : ChatRepository {
            override fun observe(session: SessionKey) = snapshot
            override suspend fun loadOlder(session: SessionKey) = Unit
            override suspend fun expandFold(session: SessionKey, fromSeq: Int, toSeq: Int): List<Item> = emptyList()
        }
        val outboxFlow = MutableStateFlow(
            listOf(OutboxMessage("m-new", key, "Queued with photo", DeliveryState.Sending))
        )
        val sender = object : MessageSender {
            override val outbox = outboxFlow
            override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) = Unit
        }
        val interactions = object : InteractionCenter {
            override val pending = MutableStateFlow(emptyList<Interaction>())
            override suspend fun refresh() = Unit
            override suspend fun resolve(id: String, resolution: Resolution) = error("unused")
        }
        val actions = object : ChatActions {
            override suspend fun isMuted(session: Session): Boolean = false
            override suspend fun execute(session: Session, action: ChatAction): ChatActionResult = error("unused")
            override suspend fun verify(session: Session, action: ChatAction): ChatActionResult = error("unused")
            override suspend fun completeRow(session: Session): Session = completeFromServer
        }

        rule.setContent {
            CompositionLocalProvider(LocalHubFeatures provides setOf("sessions_lookup")) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    Box(Modifier.fillMaxSize()) {
                        ChatScreen(
                            key,
                            chats,
                            sender,
                            interactions,
                            sessions,
                            onBack = {},
                            chrome = ChatChromeBindings(actions = actions),
                            renderStyle = ChatRenderStyle.Assistant,
                        )
                    }
                }
            }
        }
        rule.waitForIdle()

        // Existing queued message from completeRow + live Sending outbox message are both visible.
        rule.onNodeWithTag("undelivered-m-existing").assertExists()
        rule.onNodeWithText("Queued with photo").assertExists()
        rule.onAllNodesWithTag("undelivered-m-new").assertCountEquals(0)

        // HTTP 202 delivered=later arrives: optimistic entry added BEFORE outbox hides -> zero duplicate while both exist.
        val optimisticNew = HeldAgentMessage(
            id = "m-new",
            text = "Queued with photo",
            images = 1,
            state = "waiting",
            reason = UndeliveredReason.QUEUED,
        )
        rule.runOnIdle { sessions.addOptimistic(key, optimisticNew) }
        rule.waitForIdle()
        rule.onAllNodesWithTag("undelivered-m-new").assertCountEquals(0)
        rule.onNodeWithTag("undelivered-m-existing").assertExists()

        // Outbox transitions m-new to Kept (hidden): optimistic undelivered bubble appears immediately without vanishing!
        rule.runOnIdle { outboxFlow.value = emptyList() }
        rule.waitForIdle()
        rule.onAllNodesWithTag("undelivered-m-new").assertCountEquals(1)
        rule.onNodeWithTag("undelivered-m-existing").assertExists()
        rule.onNodeWithText("Queued with photo").assertExists()

        // Authoritative refresh confirms both, then compaction finishes and transcript echoes land -> zero ghost bubbles.
        completeFromServer = summaryRow.copy(waiting = null, undelivered = listOf(firstAuthoritative, optimisticNew))
        rule.runOnIdle { sessions.sessions.value = listOf(summaryRow.copy(rev = 2)) }
        rule.waitForIdle()
        rule.onAllNodesWithTag("undelivered-m-new").assertCountEquals(1)
        assertTrue(sessions.optimisticUndelivered.value.isEmpty())

        completeFromServer = summaryRow.copy(waiting = null, undelivered = null, compaction = SessionCompaction(state = "done"))
        rule.runOnIdle {
            snapshot.value = ChatSnapshot(
                loading = false,
                items = listOf(
                    Item(id = "e1", seq = 1, role = "user", kind = "text", text = "Already queued", clientMsgId = "m-existing"),
                    Item(id = "e2", seq = 2, role = "user", kind = "text", text = "Queued with photo", clientMsgId = "m-new"),
                ),
            )
            sessions.sessions.value = listOf(summaryRow.copy(rev = 3))
        }
        rule.waitForIdle()
        rule.onAllNodesWithTag("undelivered-m-existing").assertCountEquals(0)
        rule.onAllNodesWithTag("undelivered-m-new").assertCountEquals(0)
    }

    @Test fun sessionDetailReadReconcilesOnlyEntriesUpToCapturedVersion() = runBlocking {
        val summary = Session(key.machineId, key.sessionId, assistant = true, waiting = false)
        val sessions = FakeOptimisticSessions(listOf(summary))
        val first = HeldAgentMessage("m1", "first", state = "waiting", reason = UndeliveredReason.QUEUED)
        val second = HeldAgentMessage("m2", "second", state = "waiting", reason = UndeliveredReason.QUEUED)
        sessions.addOptimistic(key, first)

        val observations = SessionDetailObservations(key)
        val actions = object : ChatActions {
            override suspend fun isMuted(session: Session): Boolean = false
            override suspend fun execute(session: Session, action: ChatAction): ChatActionResult = error("unused")
            override suspend fun verify(session: Session, action: ChatAction): ChatActionResult = error("unused")
            override suspend fun completeRow(session: Session): Session {
                // Simulate a second message arriving while completeRow HTTP is in flight.
                sessions.addOptimistic(key, second)
                return summary.copy(waiting = null, undelivered = listOf(first))
            }
        }

        observations.read(summary, actions, trackSwitch = false, sessions = sessions)
        assertEquals(listOf(second), sessions.optimisticUndelivered.value[key])
        val effective = sessionWithDetail(summary, null, null, observations.completeRow)
            .withOptimisticUndelivered(sessions.optimisticUndelivered.value[key].orEmpty())
        assertEquals(listOf("m1", "m2"), effective.undelivered?.map { it.id })
    }

    @Test fun historyPreservesHeldMessagesAndCannotConfirmASwitch() = runBlocking {
        val listed = Session(key.machineId, key.sessionId)
        val sessions = FakeOptimisticSessions(emptyList())
        val held = HeldAgentMessage("held", "waiting", state = "waiting", reason = UndeliveredReason.QUEUED)
        sessions.addOptimistic(key, held)
        val observations = SessionDetailObservations(key)
        var response = listed.copy(unlisted = true)
        val actions = object : ChatActions {
            override suspend fun isMuted(session: Session) = false
            override suspend fun execute(session: Session, action: ChatAction) = error("unused")
            override suspend fun verify(session: Session, action: ChatAction) = error("unused")
            override suspend fun completeRow(session: Session): Session = response
        }
        observations.read(listed, actions, trackSwitch = true, sessions)
        assertEquals(response, observations.completeRow)
        assertEquals(null, observations.switch)
        assertEquals(listOf(held), sessions.optimisticUndelivered.value[key])
        response = listed
        observations.read(listed, actions, trackSwitch = true, sessions)
        assertEquals(listed, observations.completeRow)
        assertEquals(1L, observations.switch?.version)
        assertTrue(sessions.optimisticUndelivered.value.isEmpty())
        response = listed.copy(unlisted = true)
        observations.read(listed, actions, trackSwitch = true, sessions)
        assertEquals(listed, observations.completeRow)
        assertEquals(1L, observations.switch?.version)
    }
}
