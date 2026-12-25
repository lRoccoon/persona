package persona.core.data

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.yield
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.HeldAgentMessage
import persona.core.contracts.HubScope
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionCompaction
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionRowEvent
import persona.core.contracts.UndeliveredReason
import persona.core.contracts.api.ChatComposerService
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ComposerDelivery
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.api.InboxAssistantConnection
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.contracts.api.SessionListCounts
import persona.core.contracts.api.SessionListFilter
import persona.core.contracts.api.SessionListPage
import persona.core.contracts.mergeUndeliveredMessages
import persona.core.domain.shownUndelivered
import java.io.File
import java.util.UUID

@OptIn(ExperimentalCoroutinesApi::class)
class OptimisticUndeliveredTest {
    private val scope = HubScope("hub", "gen")
    private val sessionKey = SessionKey("mac", "conv-1")

    private class AssistantTransport(
        var conversationJson: String,
        var refreshGate: CompletableDeferred<Unit>? = null,
    ) : InboxAssistantTransport {
        override val scope = "hub/gen"
        override suspend fun assistant(): JsonObject {
            refreshGate?.await()
            return buildJsonObject {
                put("machine_id", "mac")
                put("main", "conv-1")
                put("conversations", buildJsonArray { add(JsonCodec.parseToJsonElement(conversationJson)) })
            }
        }
        override suspend fun createConversation(main: Boolean) = error("unused")
        override suspend fun pins() = buildJsonObject { put("sessions", JsonArray(emptyList())) }
        override suspend fun inbox() = error("unused")
        override suspend fun setDone(itemId: String, done: Boolean) = error("unused")
        override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String) = error("unused")
        override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?) = error("unused")
        override suspend fun mutes() = error("unused")
        override suspend fun media(ref: String) = error("unused")
    }

    @Test fun compactionPlainTextAttachmentAndRetryHaveZeroDisappearanceOrDuplicateGap() = runTest {
        val connection = FakeConnection()
        val initialSession = Session(
            machineId = sessionKey.machineId,
            sessionId = sessionKey.sessionId,
            title = "Main",
            assistant = true,
            compaction = SessionCompaction(state = "running"),
        )
        val chatTransport = FakeChatTransport().apply { list = listOf(initialSession) }
        val sessionsRepo = HubSessionsRepository(chatTransport, connection, backgroundScope)
        sessionsRepo.refresh()
        runCurrent()
        val assistantTransport = AssistantTransport(
            """{"machine_id":"mac","session_id":"conv-1","assistant":true,"compaction":{"state":"running"}}"""
        )
        val assistantConnection = object : InboxAssistantConnection {
            override val current = MutableStateFlow<InboxAssistantTransport?>(assistantTransport)
        }
        val assistantRepo = RealAssistantRepository(assistantConnection, sessionsRepo, backgroundScope, events = connection.events)
        runCurrent()
        assistantRepo.refresh()
        runCurrent()

        val store = MemoryOutboxStore()
        val baseTransport = object : MessageTransport {
            override val readyToSend = MutableStateFlow(true)
            override val supportsClientOps = true
            override suspend fun send(request: MessageRequest): MessageTransportResult = error("Composer owns send")
            override suspend fun onUndelivered(session: SessionKey, kept: HeldAgentMessage) {
                sessionsRepo.showHeld(session, kept)
            }
        }
        val sender = OutboxMessageSender(scope, store, baseTransport, backgroundScope)
        val behaviors = ArrayDeque<suspend (MessageRequest) -> MessageTransportResult>()
        val refusedRequests = mutableMapOf<String, MessageRequest>()
        val composer = sender.connectComposer { transport ->
            object : MessageTransport by transport, ChatComposerService {
                override val deliveries = MutableStateFlow<Map<String, ComposerDelivery>>(emptyMap())

                override suspend fun send(request: MessageRequest): MessageTransportResult {
                    val result = behaviors.removeFirst().invoke(request)
                    if (result is MessageTransportResult.HubError && result.code == "input_draft") {
                        refusedRequests[request.clientMessageId] = request
                    }
                    return result
                }

                override suspend fun upload(session: SessionKey, name: String, file: File): String = "/tmp/$name"
                override suspend fun upload(session: SessionKey, name: String, file: File, destination: String): String = "/tmp/$name"
                override suspend fun interrupt(session: SessionKey) = Unit

                override suspend fun retryRefused(clientMessageId: String, clearDraft: Boolean): ComposerDelivery {
                    val original = refusedRequests.getValue(clientMessageId)
                    val retry = original.copy(opId = "retry-${UUID.randomUUID()}")
                    sender.beginComposerRetry(clientMessageId, retry.opId)
                    sender.recordComposerDelivery(clientMessageId, ComposerDelivery(DeliveryState.Sending), retry.opId, null)
                    yield()
                    val result = behaviors.removeFirst().invoke(retry)
                    val outcome = ComposerDelivery(if (result == MessageTransportResult.Kept) DeliveryState.Held else DeliveryState.Sent)
                    sender.recordComposerDelivery(clientMessageId, outcome, retry.opId, result)
                    return outcome
                }
            }
        }

        // Observe every combined emission to prove there is NEVER an empty frame (0 bubbles) or duplicate (> expected).
        val visibleCounts = mutableListOf<Int>()
        val collector = backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) {
            combine(sender.outbox, sessionsRepo.sessions, sessionsRepo.optimisticUndelivered) { outbox, rows, optimistic ->
                val baseRow = rows.firstOrNull { it.key == sessionKey }
                val effective = baseRow?.copy(undelivered = mergeUndeliveredMessages(baseRow.undelivered, optimistic[sessionKey]))
                val drawnOutbox = outbox.filter { it.session == sessionKey }
                val drawnKept = shownUndelivered(effective, emptyList(), drawnOutbox)
                drawnOutbox.size + drawnKept.size
            }.collect { count ->
                if (count > 0 || visibleCounts.isNotEmpty()) visibleCounts += count
            }
        }

        // 1. Plain text send during compaction -> 202 delivered=later (computer null).
        behaviors += { req ->
            val kept = HeldAgentMessage(req.opId, req.text, state = "waiting", reason = UndeliveredReason.QUEUED)
            sessionsRepo.showHeld(req.session, kept)
            MessageTransportResult.Kept
        }
        sender.send(sessionKey, "plain compact msg", "msg-1")
        runCurrent()

        assertTrue("Message must never vanish between outbox hide and optimistic kept: $visibleCounts", visibleCounts.none { it == 0 })
        assertTrue("Message must never render duplicate bubbles: $visibleCounts", visibleCounts.none { it > 1 })
        assertTrue(sender.outbox.value.none { it.clientMessageId == "msg-1" })
        assertEquals(listOf("msg-1"), sessionsRepo.sessions.value.single().undelivered?.map { it.id })
        assertEquals(listOf("msg-1"), assistantRepo.assistant.value.conversations.single().undelivered?.map { it.id })

        // 2. Upload image/attachment + send during compaction -> both queued messages visible with zero drop or duplicate.
        val temp = File.createTempFile("opt-att", ".png").apply { writeText("png"); deleteOnExit() }
        val uploaded = composer.upload(sessionKey, "doc.png", temp, "attachment")
        val attachmentText = "<attached_file path=\"$uploaded\" name=\"doc.png\" kind=\"file\"/>\n\nwith image"
        visibleCounts.clear()
        behaviors += { req ->
            val kept = HeldAgentMessage(req.opId, req.text, images = 1, state = "waiting", reason = UndeliveredReason.QUEUED)
            sessionsRepo.showHeld(req.session, kept)
            MessageTransportResult.Kept
        }
        sender.send(sessionKey, attachmentText, "msg-2")
        runCurrent()

        assertTrue("Attachment send must never vanish or duplicate: $visibleCounts", visibleCounts.all { it in 1..2 })
        assertEquals(listOf("msg-1", "msg-2"), sessionsRepo.sessions.value.single().undelivered?.map { it.id })
        assertEquals(1, sessionsRepo.sessions.value.single().undelivered?.last()?.images)
        assertEquals(listOf("msg-1", "msg-2"), assistantRepo.assistant.value.conversations.single().undelivered?.map { it.id })

        // 3. Refusal (409 input_draft) -> retryRefused with fresh opId -> 202 delivered=later -> zero disappearance & zero duplicate.
        behaviors += { MessageTransportResult.HubError(code = "input_draft", delivered = "none") }
        sender.send(sessionKey, "retry compact msg", "msg-3")
        runCurrent()
        assertEquals(DeliveryState.Refused, sender.outbox.value.single { it.clientMessageId == "msg-3" }.state)

        visibleCounts.clear()
        behaviors += { req ->
            val kept = HeldAgentMessage(req.opId, req.text, state = "waiting", reason = UndeliveredReason.QUEUED)
            sessionsRepo.showHeld(req.session, kept)
            MessageTransportResult.Kept
        }
        val retryOutcome = composer.retryRefused("msg-3", clearDraft = true)
        runCurrent()
        assertEquals(DeliveryState.Held, retryOutcome.state)
        assertTrue("Retry with fresh opId must never vanish or duplicate: $visibleCounts", visibleCounts.all { it == 3 })
        assertTrue(sender.outbox.value.none { it.clientMessageId == "msg-3" })
        val afterRetry = sessionsRepo.sessions.value.single().undelivered.orEmpty()
        assertEquals(3, afterRetry.size)
        assertEquals("retry compact msg", afterRetry.last().text)
        assertTrue("Retried entry uses its fresh opId", afterRetry.last().id.startsWith("retry-"))
        assertEquals(afterRetry.map { it.id }, assistantRepo.assistant.value.conversations.single().undelivered?.map { it.id })

        // 4. Authoritative WS SessionRowEvent deduplicates cleanly, then clears all when compaction drains them.
        val retryOpId = afterRetry.last().id
        val authoritative = Session(
            machineId = sessionKey.machineId,
            sessionId = sessionKey.sessionId,
            title = "Main",
            assistant = true,
            undelivered = listOf(
                HeldAgentMessage("msg-1", "plain compact msg", state = "waiting", reason = UndeliveredReason.AWAITING_RECEIPT),
                HeldAgentMessage("msg-2", attachmentText, images = 1, state = "waiting", reason = UndeliveredReason.QUEUED),
                HeldAgentMessage(retryOpId, "retry compact msg", state = "waiting", reason = UndeliveredReason.QUEUED),
            ),
        )
        val history = authoritative.copy(unlisted = true, undelivered = null)
        sessionsRepo.reconcileUndelivered(listOf(history), sessionsRepo.optimisticUndeliveredVersion())
        assertEquals(3, sessionsRepo.optimisticUndelivered.value[sessionKey]?.size)
        connection.events.emit(SessionRowEvent(authoritative))
        runCurrent()
        assertEquals(3, sessionsRepo.sessions.value.single().undelivered?.size)
        assertEquals(UndeliveredReason.AWAITING_RECEIPT, sessionsRepo.sessions.value.single().undelivered?.first()?.reason)
        assertTrue("Optimistic buffer cleared after authoritative SessionRowEvent", sessionsRepo.optimisticUndelivered.value.isEmpty())
        assertEquals(3, assistantRepo.assistant.value.conversations.single().undelivered?.size)

        // Compaction completes & hub drains queue: authoritative row with undelivered=null leaves zero ghosts.
        connection.events.emit(SessionRowEvent(authoritative.copy(undelivered = null)))
        runCurrent()
        assertTrue(sessionsRepo.sessions.value.single().undelivered.isNullOrEmpty())
        assertTrue(assistantRepo.assistant.value.conversations.single().undelivered.isNullOrEmpty())

        collector.cancel()
        sender.close()
    }

    @Test fun pagedSummaryModePreservesExistingQueuedAndReconcilesWithoutClobberingInFlightSend() = runTest {
        val connection = FakeConnection()
        val summaryRow = Session(
            machineId = sessionKey.machineId,
            sessionId = sessionKey.sessionId,
            title = "Main",
            assistant = true,
            waiting = false,
            undelivered = null,
        )
        val pagedTransport = object : ChatTransport by FakeChatTransport() {
            override suspend fun sessionPage(filter: SessionListFilter, cursor: String?, since: String?) =
                SessionListPage(sessions = listOf(summaryRow), revision = "r1", hasMore = false, total = 1)
            override suspend fun sessionCounts(filter: SessionListFilter) =
                SessionListCounts(total = 1, revision = "r1")
        }
        val sessionsRepo = HubSessionsRepository(pagedTransport, connection, backgroundScope)
        sessionsRepo.refresh()
        runCurrent()
        assertTrue("Repository must be in Mode.Paged", sessionsRepo.listStatus.value.paged)

        val refreshGate = CompletableDeferred<Unit>()
        val assistantTransport = AssistantTransport(
            """{"machine_id":"mac","session_id":"conv-1","assistant":true,"compaction":{"state":"running"},"undelivered":[{"id":"msg-1","text":"first queued","state":"waiting","reason":"queued"}]}""",
        )
        val assistantConnection = object : InboxAssistantConnection {
            override val current = MutableStateFlow<InboxAssistantTransport?>(assistantTransport)
        }
        val assistantRepo = RealAssistantRepository(assistantConnection, sessionsRepo, backgroundScope, events = connection.events)
        runCurrent()
        assistantRepo.refresh()
        runCurrent()
        assertEquals(listOf("msg-1"), assistantRepo.assistant.value.conversations.single().undelivered?.map { it.id })

        // Start a refresh that is in-flight BEFORE msg-2 is queued.
        assistantTransport.refreshGate = refreshGate
        val inFlightRefresh = backgroundScope.launch { assistantRepo.refresh() }
        runCurrent()

        // Queue msg-2 while summary row is in HubSessionsRepository (Mode.Paged) and refresh is in-flight.
        val secondQueued = HeldAgentMessage("msg-2", "second queued", state = "waiting", reason = UndeliveredReason.QUEUED)
        sessionsRepo.showHeld(sessionKey, secondQueued)
        runCurrent()

        // Summary row itself is NOT corrupted with a partial [msg-2] list; RealAssistantRepository merges [msg-1, msg-2].
        assertEquals(null, sessionsRepo.sessions.value.single().undelivered)
        assertEquals(listOf(secondQueued), sessionsRepo.optimisticUndelivered.value[sessionKey])
        assertEquals(listOf("msg-1", "msg-2"), assistantRepo.assistant.value.conversations.single().undelivered?.map { it.id })

        // When the stale in-flight refresh completes with only [msg-1], msg-2 MUST survive (version > optimisticBefore).
        refreshGate.complete(Unit)
        inFlightRefresh.join()
        runCurrent()
        assertEquals(listOf("msg-1", "msg-2"), assistantRepo.assistant.value.conversations.single().undelivered?.map { it.id })

        // A subsequent refresh after hub drains both clears optimisticUndelivered completely (zero ghosts).
        assistantTransport.refreshGate = null
        assistantTransport.conversationJson = """{"machine_id":"mac","session_id":"conv-1","assistant":true,"compaction":{"state":"done"}}"""
        assistantRepo.refresh()
        runCurrent()
        assertTrue(sessionsRepo.optimisticUndelivered.value.isEmpty())
        assertTrue(assistantRepo.assistant.value.conversations.single().undelivered.isNullOrEmpty())

        // Blank id is safely ignored.
        sessionsRepo.showHeld(sessionKey, HeldAgentMessage("   ", "bad"))
        assertTrue(sessionsRepo.optimisticUndelivered.value.isEmpty())
    }
}
