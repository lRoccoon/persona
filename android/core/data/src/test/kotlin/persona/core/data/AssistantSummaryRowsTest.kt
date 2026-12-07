package persona.core.data

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.test.advanceTimeBy
import persona.core.contracts.Hello
import persona.core.contracts.JsonCodec
import persona.core.contracts.Machine
import persona.core.contracts.ModelPick
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionRowEvent
import persona.core.contracts.SessionsListEvent
import persona.core.contracts.api.InboxAssistantConnection
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.SessionsRepository
import persona.core.domain.sort.ownQueued

/**
 * Summary rows landing on Persona's conversations (#5055, riba2534's note on #5055): the launcher, the permission mode
 * and the compaction the conversation had stay, its `model_pick` is the summary's (absent: it follows the default again).
 * And a new chat's start carries the model and effort picked on the new-chat page.
 */
@OptIn(kotlinx.coroutines.ExperimentalCoroutinesApi::class)
class AssistantSummaryRowsTest {
    private class Transport : InboxAssistantTransport {
        val created = mutableListOf<ModelPick?>()
        override val scope = "scope"
        override suspend fun assistant() = buildJsonObject {
            put("machine_id", "mac"); put("main", "main")
            put("conversations", buildJsonArray {
                add(JsonCodec.parseToJsonElement("""{"machine_id":"mac","session_id":"c1","assistant":true,"launcher":"team",
                    "permission_mode":"plan","effort":"high","model":"sonnet","compaction":{"state":"done"},
                    "model_pick":{"launcher":"team","model":"sonnet"}}"""))
                add(JsonCodec.parseToJsonElement("""{"machine_id":"mac","session_id":"gone","assistant":true,"deleted":true}"""))
            })
        }
        override suspend fun createConversation(main: Boolean) = create(null)
        override suspend fun createConversationOf(manager: String?, main: Boolean, pick: ModelPick) = create(pick)
        private fun create(pick: ModelPick?): JsonObject {
            created += pick
            return buildJsonObject { put("session", buildJsonObject { put("machine_id", "mac"); put("session_id", "n${created.size}"); put("assistant", true) }) }
        }
        override suspend fun pins() = buildJsonObject { put("sessions", buildJsonArray { }) }
        override suspend fun inbox() = error("unused")
        override suspend fun setDone(itemId: String, done: Boolean) = error("unused")
        override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String) = error("unused")
        override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?) = error("unused")
        override suspend fun mutes() = error("unused")
        override suspend fun media(ref: String) = error("unused")
    }

    private class Sessions : SessionsRepository {
        override val machines: StateFlow<List<Machine>> = MutableStateFlow(emptyList())
        override val sessions = MutableStateFlow<List<Session>>(emptyList())
        override suspend fun refresh() {}
    }

    @Test fun aSummaryRowKeepsTheConversationsDetailsAndBringsItsPick() = runTest {
        val transport = Transport()
        val sessions = Sessions()
        val connection = object : InboxAssistantConnection { override val current = MutableStateFlow<InboxAssistantTransport?>(transport) }
        val repository = RealAssistantRepository(connection, sessions, backgroundScope)
        runCurrent()
        repository.refresh()
        runCurrent()
        fun conversation() = repository.assistant.value.conversations.single { it.sessionId == "c1" }
        assertEquals("team", conversation().launcher)

        // a paged list's summary: the model and the pick it carries, nothing of the chat's details
        sessions.sessions.value = listOf(JsonCodec.decodeFromString("""{"machine_id":"mac","session_id":"c1","assistant":true,"waiting":false,
            "model":"opus","effort":"low","model_pick":{"launcher":"claude","model":"opus"}}"""))
        runCurrent()
        assertEquals("team", conversation().launcher)
        assertEquals("plan", conversation().permissionMode)
        assertEquals("done", conversation().compaction?.state)
        assertEquals("opus" to "low", conversation().model to conversation().effort)
        assertEquals(ModelPick("claude", "opus"), conversation().modelPick)

        // Follow default on another device: the next summary has no pick
        sessions.sessions.value = listOf(JsonCodec.decodeFromString("""{"machine_id":"mac","session_id":"c1","assistant":true,"waiting":false}"""))
        runCurrent()
        assertNull(conversation().modelPick)
        assertEquals("team", conversation().launcher)
    }

    @Test fun aNewChatStartsOnThePickedSetup() = runTest {
        val transport = Transport()
        val connection = object : InboxAssistantConnection { override val current = MutableStateFlow<InboxAssistantTransport?>(transport) }
        val repository = RealAssistantRepository(connection, Sessions(), backgroundScope)
        runCurrent()
        repository.startConversation(ModelPick("team", "sonnet", "low"))
        repository.startConversation()
        assertEquals(listOf(ModelPick("team", "sonnet", "low"), null), transport.created)
        repository.assistant.first { it.conversations.any { c -> c.sessionId == "n1" } }
    }

    @Test fun compactionRunningConvergesToDoneOnSessionsListHintAndHelloReconnect() = runTest {
        var payload = """{"machine_id":"mac","session_id":"c1","assistant":true,"status":"idle","state":"idle",
            "compaction":{"state":"running","started_at":"2026-11-28T10:00:00Z"}}"""
        val transport = object : InboxAssistantTransport {
            override val scope = "scope"
            override suspend fun assistant() = buildJsonObject {
                put("machine_id", "mac"); put("main", "c1")
                put("conversations", buildJsonArray { add(JsonCodec.parseToJsonElement(payload)) })
            }
            override suspend fun createConversation(main: Boolean) = error("unused")
            override suspend fun pins() = buildJsonObject { put("sessions", buildJsonArray { }) }
            override suspend fun inbox() = error("unused")
            override suspend fun setDone(itemId: String, done: Boolean) = error("unused")
            override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String) = error("unused")
            override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?) = error("unused")
            override suspend fun mutes() = error("unused")
            override suspend fun media(ref: String) = error("unused")
        }
        val sessions = Sessions()
        val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
        val connection = object : InboxAssistantConnection { override val current = MutableStateFlow<InboxAssistantTransport?>(transport) }
        val repository = RealAssistantRepository(connection, sessions, backgroundScope, events = events)
        runCurrent()
        assertEquals("running", repository.assistant.value.conversations.single().compaction?.state)

        // Hub settles compaction to done; paged sessions_list only emits summary rows (compaction omitted) + SessionsListEvent.
        payload = """{"machine_id":"mac","session_id":"c1","assistant":true,"status":"idle","state":"idle",
            "compaction":{"state":"done","started_at":"2026-11-28T10:00:00Z","finished_at":"2026-11-28T10:00:12Z"}}"""
        sessions.sessions.value = listOf(JsonCodec.decodeFromString("""{"machine_id":"mac","session_id":"c1","assistant":true,"waiting":false,"status":"idle","state":"idle"}"""))
        events.tryEmit(SessionsListEvent("rev-2"))
        advanceTimeBy(400)
        runCurrent()
        assertEquals("done", repository.assistant.value.conversations.single().compaction?.state)

        // Next compaction starts, finishes while offline, and reconnect delivers Hello on the same transport.
        payload = """{"machine_id":"mac","session_id":"c1","assistant":true,"status":"idle","state":"idle",
            "compaction":{"state":"running","started_at":"2026-11-28T10:05:00Z"}}"""
        repository.refresh()
        runCurrent()
        assertEquals("running", repository.assistant.value.conversations.single().compaction?.state)

        payload = """{"machine_id":"mac","session_id":"c1","assistant":true,"status":"idle","state":"idle",
            "compaction":{"state":"done","started_at":"2026-11-28T10:05:00Z","finished_at":"2026-11-28T10:05:15Z"}}"""
        events.tryEmit(Hello(protocol = 1, serverVersion = "1.0"))
        advanceTimeBy(400)
        runCurrent()
        assertEquals("done", repository.assistant.value.conversations.single().compaction?.state)
    }

    @Test fun completeSessionRowEventUpdatesCompactionImmediately() = runTest {
        val transport = Transport()
        val sessions = Sessions()
        val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
        val connection = object : InboxAssistantConnection { override val current = MutableStateFlow<InboxAssistantTransport?>(transport) }
        val repository = RealAssistantRepository(connection, sessions, backgroundScope, events = events)
        runCurrent()
        val runningRow = JsonCodec.decodeFromString<Session>(
            """{"machine_id":"mac","session_id":"c1","assistant":true,"compaction":{"state":"running","started_at":"2026-11-28T11:00:00Z"}}""",
        )
        events.tryEmit(SessionRowEvent(runningRow))
        runCurrent()
        assertEquals("running", repository.assistant.value.conversations.single().compaction?.state)

        val doneRow = JsonCodec.decodeFromString<Session>(
            """{"machine_id":"mac","session_id":"c1","assistant":true,"compaction":{"state":"done","started_at":"2026-11-28T11:00:00Z","finished_at":"2026-11-28T11:00:09Z"}}""",
        )
        events.tryEmit(SessionRowEvent(doneRow))
        runCurrent()
        assertEquals("done", repository.assistant.value.conversations.single().compaction?.state)
    }

    @Test fun relayedQueueStaysPairedAcrossSummaryAndClearsOnDetailRefresh() = runTest {
        var payload = """{"machine_id":"mac","session_id":"c1","assistant":true,"status":"idle","state":"idle",
            "queued":["来自「示例」（不唤醒）：1","来自「示例」（不唤醒）：2","来自「示例」（不唤醒）：3","来自「示例」（不唤醒）：4"],
            "queued_relayed":4}"""
        val transport = object : InboxAssistantTransport {
            override val scope = "scope"
            override suspend fun assistant() = buildJsonObject {
                put("machine_id", "mac"); put("main", "c1")
                put("conversations", buildJsonArray { add(JsonCodec.parseToJsonElement(payload)) })
            }
            override suspend fun createConversation(main: Boolean) = error("unused")
            override suspend fun pins() = buildJsonObject { put("sessions", buildJsonArray { }) }
            override suspend fun inbox() = error("unused")
            override suspend fun setDone(itemId: String, done: Boolean) = error("unused")
            override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String) = error("unused")
            override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?) = error("unused")
            override suspend fun mutes() = error("unused")
            override suspend fun media(ref: String) = error("unused")
        }
        val sessions = Sessions()
        val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
        val connection = object : InboxAssistantConnection { override val current = MutableStateFlow<InboxAssistantTransport?>(transport) }
        val repository = RealAssistantRepository(connection, sessions, backgroundScope, events = events)
        runCurrent()
        val initial = repository.assistant.value.conversations.single()
        assertEquals(4, initial.queued?.size)
        assertEquals(4, initial.queuedRelayed)
        assertEquals(0, initial.ownQueued)

        // Hub consumes all 4 quiet relays and starts working; summary row omits queued and queued_relayed.
        payload = """{"machine_id":"mac","session_id":"c1","assistant":true,"status":"working","state":"working"}"""
        sessions.sessions.value = listOf(
            JsonCodec.decodeFromString("""{"machine_id":"mac","session_id":"c1","assistant":true,"waiting":false,"status":"working","state":"working"}"""),
        )
        runCurrent()
        // Before the debounced /api/v1/assistant refresh finishes, relayed backlog must never turn into ownQueued.
        val duringSummary = repository.assistant.value.conversations.single()
        assertEquals(4, duringSummary.queuedRelayed)
        assertEquals(0, duringSummary.ownQueued)

        // Debounced detail refresh fetches the cleared complete row and removes the stale queue.
        advanceTimeBy(400)
        runCurrent()
        val settled = repository.assistant.value.conversations.single()
        assertNull(settled.queued)
        assertNull(settled.queuedRelayed)
        assertEquals(0, settled.ownQueued)
    }

    @Test fun deletedTombstonesAreDroppedOnDecodeLiveUpdatesAndCompleteRowEvents() = runTest {
        val transport = Transport()
        val sessions = Sessions()
        val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
        val connection = object : InboxAssistantConnection { override val current = MutableStateFlow<InboxAssistantTransport?>(transport) }
        val repository = RealAssistantRepository(connection, sessions, backgroundScope, events = events)
        runCurrent()
        repository.refresh()
        runCurrent()
        assertEquals(listOf("c1"), repository.assistant.value.conversations.map { it.sessionId })

        sessions.sessions.value = listOf(JsonCodec.decodeFromString("""{"machine_id":"mac","session_id":"c1","assistant":true,"deleted":true}"""))
        runCurrent()
        assertEquals(emptyList<String>(), repository.assistant.value.conversations.map { it.sessionId })

        // Re-populate via refresh and verify a complete SessionRowEvent with deleted=true removes it immediately too.
        repository.refresh()
        runCurrent()
        assertEquals(listOf("c1"), repository.assistant.value.conversations.map { it.sessionId })
        val deletedRow = JsonCodec.decodeFromString<Session>(
            """{"machine_id":"mac","session_id":"c1","assistant":true,"deleted":true}""",
        )
        events.tryEmit(SessionRowEvent(deletedRow))
        runCurrent()
        assertEquals(emptyList<String>(), repository.assistant.value.conversations.map { it.sessionId })
    }
}
