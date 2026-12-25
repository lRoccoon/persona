package persona.feature.chat

import java.io.IOException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.emptyFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.test.runTest
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.MessageReactionsEvent
import persona.core.contracts.api.*

class MessageReactionStoreTest {
    private val source = StarredSource("m", "s", "id", StarredConversation.Assistant)
    private class Failure(override val status: Int) : IOException(), HubCodedFailure {
        override val code = if (status == 409) "stale_snapshot" else null
    }

    private class Api : MessageReactionsApi {
        val reads = mutableListOf<String?>()
        val writes = mutableListOf<Pair<ReactionChange, Boolean>>()
        var page: suspend (String?) -> ReactionPage = { ReactionPage("h", 0, true, emptyList()) }
        var write: suspend (ReactionChange) -> ReactionReceipt = { error("Unexpected write") }
        override suspend fun read(cursor: String?): ReactionPage {
            reads.add(cursor)
            return page(cursor)
        }
        override suspend fun write(change: ReactionChange, remove: Boolean): ReactionReceipt {
            writes.add(change to remove)
            return write(change)
        }
    }

    @Test fun anExpiredPaneCannotEvictTheNextHistoryButRevokedAccessClearsEveryHistory() = runTest {
        val api = Api()
        val cleared = mutableListOf<String?>()
        val cache = object : ReactionCache {
            override suspend fun read() = ReactionPage("next", 1, false, emptyList())
            override suspend fun clear(history: String?) { cleared.add(history) }
            override suspend fun replace(page: ReactionPage) = error("Unexpected snapshot")
        }
        val store = MessageReactionStore(api, cache, "old", this) { fail() }
        api.page = { ReactionPage("next", 1, true, emptyList()) }
        store.observe(emptyFlow())
        assertEquals(listOf("old"), cleared)
        assertEquals(ReactionState(), store.state.value)
        api.page = { throw Failure(403) }
        store.observe(emptyFlow())
        assertEquals(listOf("old", null), cleared)
    }

    @Test fun staleCursorRestartsAndOldHubCannotRetainWritableRows() = runTest {
        val api = Api()
        val store = MessageReactionStore(api, null, "h", this) { fail() }
        val owner = MessageReaction("id", "owner", "yes", 2)
        val assistant = owner.copy(actor = "assistant", key = "ok")
        api.page = {
            when (api.reads.size) {
                1 -> ReactionPage("h", 1, true, listOf(owner.copy(key = "no")), "old")
                2 -> throw Failure(409)
                3 -> ReactionPage("h", 3, true, listOf(owner), "next")
                else -> ReactionPage("h", 3, true, listOf(assistant))
            }
        }
        store.observe(emptyFlow())
        assertEquals(listOf(null, "old", null, "next"), api.reads)
        assertEquals(ReactionView("yes", "ok", true, false), store.state.value.view(source))
        assertFalse(store.state.value.view(source.copy(sourceFingerprint = "other")).writable)
        api.page = { throw Failure(404) }
        store.observe(emptyFlow())
        assertEquals(ReactionState(), store.state.value)
    }

    @Test fun queuedTapsFollowOnlyTheirConfirmedPredecessorAndRetryReusesOperation() = runTest {
        val api = Api()
        val store = MessageReactionStore(api, null, "h", this) { fail() }
        store.observe(emptyFlow())
        val started = CompletableDeferred<Unit>()
        val release = CompletableDeferred<Unit>()
        api.write = {
            when (api.writes.size) {
                1 -> throw IOException()
                2 -> {
                    started.complete(Unit)
                    release.await()
                    ReactionReceipt("h", 1, 0, true, false, MessageReaction("id", "owner", it.key, 1))
                }
                else -> ReactionReceipt("h", 2, 1, true, false)
            }
        }
        store.choose(source, "yes")
        started.await()
        store.choose(source, "heart")
        store.choose(source, "heart")
        assertEquals(ReactionView(null, null, true, true), store.state.value.view(source))
        release.complete(Unit)
        testScheduler.advanceUntilIdle()
        assertEquals(3, api.writes.size)
        assertEquals(api.writes[0], api.writes[1])
        val (last, remove) = api.writes.last()
        assertTrue(remove)
        assertEquals("yes", last.key)
        assertEquals(1L, last.expectedItemRevision)
        assertNotEquals(last.opId, api.writes.first().first.opId)
        assertEquals(2L, store.completeRevision)
        assertEquals(ReactionView(null, null, true, false), store.state.value.view(source))
    }

    @Test fun gapAndReplayRequireACompleteReadAndInvalidationSkipsCoveredRevisions() = runTest {
        val api = Api()
        val store = MessageReactionStore(api, null, "h", this) { fail() }
        store.observe(emptyFlow())
        val item = MessageReaction("id", "owner", "get", 4)
        api.write = { ReactionReceipt("h", 4, 3, true, true, item) }
        api.page = {
            assertEquals(0L, store.completeRevision)
            ReactionPage("h", 4, true, listOf(item, item.copy(actor = "assistant", key = "heart")))
        }
        store.choose(source, "get")
        testScheduler.advanceUntilIdle()
        assertEquals(4L, store.completeRevision)
        assertEquals("heart", store.state.value.view(source).assistant)
        api.page = { ReactionPage("h", 4, false, listOf(item)) }
        store.observe(flowOf(MessageReactionsEvent("m", "s", "h", 4)))
        assertEquals(3, api.reads.size)
        store.choose(source, "no")
        assertEquals(1, api.writes.size)
        api.page = { ReactionPage("new", 6, true, emptyList()) }
        store.observe(emptyFlow())
        assertEquals(ReactionState(), store.state.value)
    }

    @Test fun aConflictNeverDeletesARecreatedSlot() = runTest {
        val api = Api()
        var failures = 0
        val store = MessageReactionStore(api, null, "h", this) { failures++ }
        val old = MessageReaction("id", "owner", "yes", 1)
        api.page = { ReactionPage("h", 1, true, listOf(old)) }
        store.observe(emptyFlow())
        api.write = { throw Failure(409) }
        api.page = { ReactionPage("h", 3, true, listOf(old.copy(revision = 3))) }
        store.choose(source, "yes")
        testScheduler.advanceUntilIdle()
        assertEquals(1, failures)
        val (change, remove) = api.writes.single()
        assertTrue(remove)
        assertEquals(1L, change.expectedItemRevision)
        assertEquals(3L, store.completeRevision)
        assertEquals(ReactionView("yes", null, true, false), store.state.value.view(source))
    }

    @Test fun queuedChoiceReadsTheSlotAfterAnInFlightRefresh() = runTest {
        val api = Api()
        val store = MessageReactionStore(api, null, "h", this) { fail() }
        val events = MutableSharedFlow<MessageReactionsEvent>(extraBufferCapacity = 4)
        val release = CompletableDeferred<Unit>()
        val newer = MessageReaction("id", "owner", "yes", 7)
        api.page = {
            if (api.reads.size == 1) ReactionPage("h", 0, true, emptyList())
            else {
                release.await()
                ReactionPage("h", 7, true, listOf(newer))
            }
        }
        api.write = {
            assertEquals(7L, it.expectedItemRevision)
            ReactionReceipt("h", 8, 7, true, false, newer.copy(key = it.key, revision = 8))
        }
        backgroundScope.launch { store.observe(events) }
        testScheduler.runCurrent()
        events.emit(MessageReactionsEvent("m", "s", "h", 7))
        testScheduler.runCurrent()
        assertEquals(2, api.reads.size)
        store.choose(source, "heart")
        testScheduler.runCurrent()
        assertTrue(api.writes.isEmpty())
        release.complete(Unit)
        testScheduler.runCurrent()
        assertEquals("heart", api.writes.single().first.key)
        assertEquals(ReactionView("heart", null, true, false), store.state.value.view(source))
    }

    @Test fun anInFlightRefreshCannotRetargetRemovalToAReplacementEvenWithTheSameKey() = runTest {
        for (replacement in listOf("heart", "yes")) {
            val api = Api()
            val store = MessageReactionStore(api, null, "h", this) { fail() }
            val events = MutableSharedFlow<MessageReactionsEvent>(extraBufferCapacity = 1)
            val release = CompletableDeferred<Unit>()
            val original = MessageReaction("id", "owner", "yes", 1)
            api.page = {
                if (api.reads.size == 1) ReactionPage("h", 1, true, listOf(original))
                else {
                    release.await()
                    ReactionPage("h", 7, true, listOf(original.copy(key = replacement, revision = 7)))
                }
            }
            backgroundScope.launch { store.observe(events) }
            testScheduler.runCurrent()
            events.emit(MessageReactionsEvent("m", "s", "h", 7))
            testScheduler.runCurrent()
            store.choose(source, "yes")
            testScheduler.runCurrent()
            release.complete(Unit)
            testScheduler.runCurrent()
            assertTrue(api.writes.isEmpty())
            assertEquals(ReactionView(replacement, null, true, false), store.state.value.view(source))
        }
    }

    @Test fun gapRepairKeepsConfirmedReceiptOnOutageAndAcceptsNewerRemoteEdits() = runTest {
        for (outage in listOf(true, false)) {
            val api = Api()
            val store = MessageReactionStore(api, null, "h", this) { fail() }
            store.observe(emptyFlow())
            val item = MessageReaction("id", "owner", "yes", 3)
            api.write = { ReactionReceipt("h", 3, 2, true, !outage, item) }
            api.page = {
                if (outage) throw Failure(503)
                ReactionPage("h", 4, true, listOf(item.copy(key = "heart", revision = 4)))
            }
            store.choose(source, "yes")
            testScheduler.advanceUntilIdle()
            assertEquals(if (outage) 0L else 4L, store.completeRevision)
            assertEquals(ReactionView(if (outage) "yes" else "heart", null, true, false), store.state.value.view(source))
            api.page = { ReactionPage("h", 2, true, emptyList()) }
            store.observe(emptyFlow())
            assertNotNull(store.state.value.view(source).owner)
        }
    }

    @Test fun failedWriteCannotClearANewerIntentEvenWhenItsKeyIsTheSame() = runTest {
        val api = Api()
        var failures = 0
        val store = MessageReactionStore(api, null, "h", this) { failures++ }
        store.observe(emptyFlow())
        val release = CompletableDeferred<Unit>()
        api.write = {
            if (api.writes.size == 1) {
                release.await()
                throw Failure(409)
            }
            ReactionReceipt("h", 1, 0, true, false, MessageReaction("id", "owner", it.key, 1))
        }
        store.choose(source, "yes")
        testScheduler.runCurrent()
        store.choose(source, "heart")
        store.choose(source, "yes")
        release.complete(Unit)
        testScheduler.advanceUntilIdle()
        assertEquals(1, failures)
        assertEquals(listOf("yes", "yes"), api.writes.map { it.first.key })
        assertNotEquals(api.writes.first().first.opId, api.writes.last().first.opId)
        assertEquals(ReactionView("yes", null, true, false), store.state.value.view(source))
    }

    @Test fun transientWriteAndReadFailureDoesNotRevokePermission() = runTest {
        val api = Api()
        var failures = 0
        val store = MessageReactionStore(api, null, "h", this) { failures++ }
        store.observe(emptyFlow())
        api.write = { throw IOException() }
        api.page = { throw Failure(502) }
        store.choose(source, "ok")
        testScheduler.advanceUntilIdle()
        assertEquals(1, failures)
        assertEquals(ReactionView(null, null, true, false), store.state.value.view(source))
        api.write = { ReactionReceipt("h", 1, 0, true, false, MessageReaction("id", "owner", it.key, 1)) }
        store.choose(source, "yes")
        testScheduler.advanceUntilIdle()
        assertEquals(ReactionView("yes", null, true, false), store.state.value.view(source))
        api.write = { throw Failure(403) }
        store.choose(source, "ok")
        testScheduler.advanceUntilIdle()
        assertEquals(ReactionState(), store.state.value)
    }

    @Test fun reconnectSurvivesCoveredEventsDuringAWrite() = runTest {
        val api = Api()
        val store = MessageReactionStore(api, null, "h", this) { fail() }
        val events = MutableSharedFlow<MessageReactionsEvent>(extraBufferCapacity = 4)
        val reconnects = MutableSharedFlow<Unit>(extraBufferCapacity = 1)
        backgroundScope.launch { store.observe(events, reconnects) }
        testScheduler.runCurrent()
        val release = CompletableDeferred<Unit>()
        api.write = {
            release.await()
            ReactionReceipt("h", 1, 0, true, false, MessageReaction("id", "owner", it.key, 1))
        }
        store.choose(source, "get")
        testScheduler.runCurrent()
        api.page = { ReactionPage("h", 5, false, emptyList()) }
        events.emit(MessageReactionsEvent("m", "s", "h", 1))
        testScheduler.runCurrent()
        reconnects.emit(Unit)
        testScheduler.runCurrent()
        events.emit(MessageReactionsEvent("m", "s", "h", 0))
        testScheduler.runCurrent()
        release.complete(Unit)
        testScheduler.runCurrent()
        assertEquals(2, api.reads.size)
        assertEquals(5L, store.completeRevision)
        assertFalse(store.state.value.writable)
    }
}
