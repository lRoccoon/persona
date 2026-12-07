package persona.core.data

import java.nio.file.Files
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.job
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import persona.core.contracts.Hello
import persona.core.contracts.InboxLinkedTask
import persona.core.contracts.Interaction
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.InboxActionsTransport
import persona.core.contracts.api.InboxAssistantConnection
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InboxDoneTarget
import persona.core.contracts.api.InboxItemContext
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.MailReplyTarget
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.SessionsRepository
import persona.core.contracts.api.SocketHello
import persona.core.inbox.InboxTaskLinkKey

@OptIn(ExperimentalCoroutinesApi::class)
class InboxTaskLinkGovernanceRepositoryTest {
    @Test fun entityUnlinkTreatsBinding404AsIdempotentAndRefreshesItemProjection() = runTest {
        val fixture = Fixture(this, initialItemJson(linkedTasks = listOf(entityTaskJson("t1", "b1"))))
        try {
            fixture.repository.refresh()
            assertEquals("merged", fixture.repository.snapshot.value.records.single().connector?.threadState)

            // Binding already gone (404): MUST proceed to unlink and refresh projection.
            fixture.actions.deleteBindingFailure = TestCodedFailure(404, "binding_not_found", "already removed")
            fixture.transport.itemPayload = initialItemJson(linkedTasks = emptyList())

            fixture.repository.unlinkTaskLink(
                "item-1",
                InboxLinkedTask(id = "t1", via = "entity", bindingId = "b1"),
            )

            assertEquals(listOf("b1" to null), fixture.actions.deleteBindingCalls)
            assertEquals(listOf(Triple("t1", "item-1", null)), fixture.actions.unlinkCalls)
            assertEquals(1, fixture.transport.itemReads)
            assertTrue(fixture.repository.snapshot.value.records.single().event.linkedTasks.isEmpty())
            assertTrue(fixture.repository.taskLinkInFlight.value.isEmpty())
        } finally {
            fixture.close()
        }
    }

    @Test fun entityUnlinkWithoutBindingIdFailsClosedWithoutNetworkCalls() = runTest {
        val fixture = Fixture(this, initialItemJson(linkedTasks = listOf(entityTaskJson("t1", null))))
        try {
            fixture.repository.refresh()
            try {
                fixture.repository.unlinkTaskLink("item-1", InboxLinkedTask(id = "t1", via = "entity", bindingId = " "))
                fail("Expected IllegalStateException")
            } catch (_: IllegalStateException) {
            }
            assertTrue(fixture.actions.deleteBindingCalls.isEmpty())
            assertTrue(fixture.actions.unlinkCalls.isEmpty())
            assertTrue(fixture.repository.taskLinkInFlight.value.isEmpty())
        } finally {
            fixture.close()
        }
    }

    @Test fun conflict409RefreshesProjectionWhile401PropagatesImmediatelyWithoutRefresh() = runTest {
        val fixture = Fixture(this, initialItemJson(linkedTasks = listOf(suggestedTaskJson("t1"))))
        try {
            fixture.repository.refresh()

            // 409 conflict: refreshes item projection AND rethrows original error.
            fixture.actions.confirmFailure = TestCodedFailure(409, "inbox_item_changed", "Link already updated")
            fixture.transport.itemPayload = initialItemJson(linkedTasks = emptyList())
            try {
                fixture.repository.confirmTaskLink("item-1", InboxLinkedTask(id = "t1", linkState = "suggested"))
                fail("Expected 409 failure")
            } catch (err: TestCodedFailure) {
                assertEquals("inbox_item_changed", err.code)
            }
            assertEquals(1, fixture.transport.itemReads)
            assertTrue(fixture.repository.snapshot.value.records.single().event.linkedTasks.isEmpty())
            assertTrue(fixture.repository.taskLinkInFlight.value.isEmpty())

            // 401 auth failure: propagates immediately WITHOUT calling item refresh.
            fixture.actions.confirmFailure = TestCodedFailure(401, "pairing_expired", "Unauthorized")
            try {
                fixture.repository.confirmTaskLink("item-1", InboxLinkedTask(id = "t1", linkState = "suggested"))
                fail("Expected 401 failure")
            } catch (err: TestCodedFailure) {
                assertEquals(401, err.status)
            }
            assertEquals(1, fixture.transport.itemReads)
            assertTrue(fixture.repository.taskLinkInFlight.value.isEmpty())
        } finally {
            fixture.close()
        }
    }

    @Test fun perTaskLinkInFlightLockIsolatesTasksAndAlwaysUnlocksInFinally() = runTest {
        val fixture = Fixture(this, initialItemJson(linkedTasks = listOf(suggestedTaskJson("t1"), suggestedTaskJson("t2"))))
        try {
            fixture.repository.refresh()
            val gate = CompletableDeferred<Unit>()
            fixture.actions.confirmGates["t1"] = gate

            val first = async {
                fixture.repository.confirmTaskLink("item-1", InboxLinkedTask(id = "t1", linkState = "suggested"))
            }
            runCurrent()
            assertEquals(setOf(InboxTaskLinkKey("item-1", "t1")), fixture.repository.taskLinkInFlight.value)

            // Duplicate call for the same (item-1, t1) is skipped while in-flight.
            fixture.repository.confirmTaskLink("item-1", InboxLinkedTask(id = "t1", linkState = "suggested"))
            assertEquals(1, fixture.actions.confirmCalls.count { it.first == "t1" })

            // Different task t2 on the same inbox item runs independently!
            fixture.repository.confirmTaskLink("item-1", InboxLinkedTask(id = "t2", linkState = "suggested"))
            assertEquals(1, fixture.actions.confirmCalls.count { it.first == "t2" })

            gate.complete(Unit)
            first.await()
            assertTrue(fixture.repository.taskLinkInFlight.value.isEmpty())
        } finally {
            fixture.close()
        }
    }

    @Test fun viewerRoleRespectsHelloReadOnlyGraceReconnectAndTransient503Recovery() = runTest {
        // Initial transient 503 returns null (fail-closed) and recovers on subsequent refresh().
        val fixture = Fixture(this, initialItemJson(linkedTasks = emptyList()), initialRole = null)
        try {
            runCurrent()
            assertNull(fixture.repository.viewerRole.value)

            fixture.actions.role = "full"
            fixture.repository.refresh()
            runCurrent()
            assertEquals("full", fixture.repository.viewerRole.value)

            // Read-only hello forces readonly immediately.
            fixture.hub.lastHello = Hello(hubId = "h-ro", readOnly = true)
            fixture.hub.currentHello.value = SocketHello(2L, Hello(hubId = "h-ro", readOnly = true))
            runCurrent()
            assertEquals("readonly", fixture.repository.viewerRole.value)

            // Online grace-period reconnect (#1574) / switch from a read-only group to a full group:
            // state stays Online while currentHello drops to null -> new non-readOnly generation;
            // stale lastHello.readOnly MUST NOT poison the new full generation.
            fixture.hub.currentHello.value = null
            runCurrent()
            assertNull(fixture.repository.viewerRole.value)

            fixture.hub.currentHello.value = SocketHello(3L, Hello(hubId = "h-full", readOnly = false))
            runCurrent()
            assertEquals("full", fixture.repository.viewerRole.value)

            // Disconnect resets to null (fail-closed).
            fixture.hub.state.value = ConnectionState.Connecting
            runCurrent()
            assertNull(fixture.repository.viewerRole.value)
        } finally {
            fixture.close()
        }
    }

    @Test fun taskLinkLockTokensIsolateAcrossTransportSwitch() = runTest {
        val fixture = Fixture(this, initialItemJson(linkedTasks = listOf(suggestedTaskJson("t1"))))
        try {
            fixture.repository.refresh()
            val gate1 = CompletableDeferred<Unit>()
            fixture.actions.confirmGates["t1"] = gate1

            val oldCall = async {
                runCatching {
                    fixture.repository.confirmTaskLink("item-1", InboxLinkedTask(id = "t1", linkState = "suggested"))
                }
            }
            runCurrent()
            assertEquals(setOf(InboxTaskLinkKey("item-1", "t1")), fixture.repository.taskLinkInFlight.value)

            // Switch transport: clears old in-flight state and starts a brand-new call for the same key.
            val replacement = FakeTransport(initialItemJson(linkedTasks = listOf(suggestedTaskJson("t1"))))
            val gate2 = CompletableDeferred<Unit>()
            fixture.actions.confirmGates["t1"] = gate2
            fixture.connectionFlow.value = replacement
            runCurrent()
            assertTrue(fixture.repository.taskLinkInFlight.value.isEmpty())

            val newCall = async {
                fixture.repository.confirmTaskLink("item-1", InboxLinkedTask(id = "t1", linkState = "suggested"))
            }
            runCurrent()
            assertEquals(setOf(InboxTaskLinkKey("item-1", "t1")), fixture.repository.taskLinkInFlight.value)

            // Completing the stale call MUST NOT release the new transport's lock!
            gate1.complete(Unit)
            oldCall.await()
            assertEquals(setOf(InboxTaskLinkKey("item-1", "t1")), fixture.repository.taskLinkInFlight.value)

            gate2.complete(Unit)
            newCall.await()
            assertTrue(fixture.repository.taskLinkInFlight.value.isEmpty())
        } finally {
            fixture.close()
        }
    }

    @Test fun stampedManagerResistsDefaultDriftAndRefreshFailureSchedulesReconciliation() = runTest {
        try {
            AssistantManagerChoice.choose("h1", null, "assistant")
            val stampedItem = buildJsonObject {
                put("id", "item-1")
                put("manager", "assistant")
                put("source", "github")
                put("kind", "thread")
                put("title", "PR #1")
                put("preview", "Ready")
                put("status", "working")
                put("linked_tasks", buildJsonArray { add(suggestedTaskJson("t1")) })
            }
            val fixture = Fixture(this, stampedItem)
            try {
                fixture.repository.refresh()
                val appItemId = fixture.repository.snapshot.value.records.single().item.id
                // Default manager shifts to another manager before the governance write fires.
                AssistantManagerChoice.choose("h1", null, "m-other")
                fixture.transport.itemFailure = TestCodedFailure(500, "internal", "transient")

                fixture.repository.confirmTaskLink(appItemId, InboxLinkedTask(id = "t1", linkState = "suggested"))
                assertEquals(listOf(Triple("t1", "item-1", "assistant")), fixture.actions.confirmCalls)
                assertEquals(listOf("assistant"), fixture.transport.itemReadManagers)

                // Transient item read failure schedules reconciliation so the list refreshes automatically.
                val inboxReadsBefore = fixture.transport.inboxReads
                fixture.transport.itemFailure = null
                advanceTimeBy(1_500L)
                runCurrent()
                assertTrue(fixture.transport.inboxReads > inboxReadsBefore)
            } finally {
                fixture.close()
            }
        } finally {
            AssistantManagerChoice.reset()
        }
    }

    private fun entityTaskJson(id: String, bindingId: String?) = buildJsonObject {
        put("id", id)
        put("title", "Entity task")
        put("phase", "active")
        put("via", "entity")
        bindingId?.let { put("binding_id", it) }
        put("following", true)
        put("link_state", "confirmed")
    }

    private fun suggestedTaskJson(id: String) = buildJsonObject {
        put("id", id)
        put("title", "Suggested $id")
        put("phase", "active")
        put("via", "link")
        put("link_state", "suggested")
    }

    private fun initialItemJson(linkedTasks: List<JsonObject>): JsonObject = buildJsonObject {
        put("id", "item-1")
        put("source", "github")
        put("kind", "thread")
        put("title", "PR #1")
        put("preview", "Ready")
        put("status", "working")
        put("connector", buildJsonObject {
            put("thread", "org/repo#1")
            put("thread_state", "merged")
        })
        put("linked_tasks", buildJsonArray { linkedTasks.forEach(::add) })
    }

    private class TestCodedFailure(
        override val status: Int?,
        override val code: String?,
        message: String,
    ) : Exception(message), HubCodedFailure

    private class FakeActions(var role: String?) : InboxActionsTransport {
        val confirmCalls = mutableListOf<Triple<String, String, String?>>()
        val unlinkCalls = mutableListOf<Triple<String, String, String?>>()
        val deleteBindingCalls = mutableListOf<Pair<String, String?>>()
        val confirmGates = mutableMapOf<String, CompletableDeferred<Unit>>()
        var confirmFailure: Throwable? = null
        var deleteBindingFailure: Throwable? = null

        override suspend fun collectNow() = Unit
        override suspend fun context(itemId: String) = InboxItemContext("")
        override suspend fun viewerRole(): String? = role

        override suspend fun confirmInboxTaskLink(taskId: String, inboxId: String, manager: String?) {
            confirmCalls += Triple(taskId, inboxId, manager)
            confirmGates[taskId]?.await()
            confirmFailure?.let { throw it }
        }

        override suspend fun unlinkInboxTaskLink(taskId: String, inboxId: String, manager: String?) {
            unlinkCalls += Triple(taskId, inboxId, manager)
        }

        override suspend fun deleteExternalBinding(bindingId: String, manager: String?) {
            deleteBindingCalls += bindingId to manager
            deleteBindingFailure?.let { throw it }
        }
    }

    private class FakeHubConnection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>()
        override var lastHello: Hello? = null
        override val currentHello = MutableStateFlow<SocketHello?>(SocketHello(1L, Hello(hubId = "h1", readOnly = false)))
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private class FakeTransport(var itemPayload: JsonObject) : InboxAssistantTransport {
        override val scope = "tasklink/test"
        var inboxReads = 0
        var itemReads = 0
        val itemReadManagers = mutableListOf<String?>()
        var itemFailure: Throwable? = null
        override suspend fun inbox(): JsonObject {
            inboxReads++
            return buildJsonObject { put("items", JsonArray(listOf(itemPayload))) }
        }
        override suspend fun item(itemId: String): JsonObject {
            itemReads++
            itemReadManagers += currentCoroutineContext()[RequestManager]?.id
            itemFailure?.let { throw it }
            return itemPayload
        }
        override suspend fun mutes() = buildJsonObject {
            put("spaces", JsonArray(emptyList()))
            put("sessions", JsonArray(emptyList()))
            put("allowed", JsonArray(emptyList()))
        }
        override suspend fun setDone(itemId: String, done: Boolean) = JsonObject(emptyMap())
        override suspend fun setDone(items: List<InboxDoneTarget>, done: Boolean) = JsonObject(emptyMap())
        override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String) = JsonObject(emptyMap())
        override suspend fun replyMail(itemId: String, text: String, clientId: String, target: MailReplyTarget) = JsonObject(emptyMap())
        override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?) = JsonObject(emptyMap())
        override suspend fun assistant() = JsonObject(emptyMap())
        override suspend fun createConversation(main: Boolean) = JsonObject(emptyMap())
        override suspend fun pins() = JsonObject(emptyMap())
        override suspend fun media(ref: String) = ByteArray(0)
        override suspend fun bulk(items: List<InboxDoneTarget>, action: persona.core.contracts.api.InboxBulkAction) = JsonObject(emptyMap())
    }

    private class Fixture(testScope: TestScope, itemJson: JsonObject, initialRole: String? = "full") {
        private val dir = Files.createTempDirectory("inbox-task-link-test").toFile()
        private val repoScope = CoroutineScope(testScope.coroutineContext + SupervisorJob())
        val transport = FakeTransport(itemJson)
        val connectionFlow = MutableStateFlow<InboxAssistantTransport?>(transport)
        val actions = FakeActions(initialRole)
        val hub = FakeHubConnection()
        val repository = RealInboxRepository(
            connection = object : InboxAssistantConnection {
                override val current = connectionFlow
            },
            journal = InboxReplyJournal(dir, transport.scope),
            sessions = object : SessionsRepository {
                override val sessions = MutableStateFlow(emptyList<Session>())
                override val machines = MutableStateFlow(emptyList<Machine>())
                override suspend fun refresh() = Unit
            },
            interactions = object : InteractionCenter {
                override val pending = MutableStateFlow(emptyList<Interaction>())
                override suspend fun refresh() = Unit
                override suspend fun resolve(id: String, resolution: Resolution) = Unit
            },
            scope = repoScope,
            hubConnection = hub,
            actions = actions,
            download = { _, _ -> "" },
        )

        init { testScope.runCurrent() }

        suspend fun close() {
            repoScope.coroutineContext.job.cancelAndJoin()
            dir.deleteRecursively()
        }
    }
}
