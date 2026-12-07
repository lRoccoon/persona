package persona.core.data

import java.nio.file.Files
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.async
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.job
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.Interaction
import persona.core.contracts.InboxEvent
import persona.core.contracts.ManagersEvent
import persona.core.contracts.ServerEvent
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.InboxAssistantConnection
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InboxBulkAction
import persona.core.contracts.api.InboxDoneTarget
import persona.core.contracts.api.InboxFolded
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.MailReplyTarget
import persona.core.contracts.api.ManagerPins
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.SessionsRepository
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.inbox.InboxFoldedState
import persona.core.inbox.InboxItemKey
import persona.core.inbox.ReplyDelivery
import persona.core.inbox.ReplyDraft
import persona.core.inbox.ReplyRequest
import persona.core.inbox.ReplyTarget

/**
 * The Inbox follows the hub's list with `since` (docs/protocol/protocol.md "Inbox delta") as the iOS and web apps do.
 * Before, every inbox event downloaded and decoded the whole list: megabytes on a busy hub, mostly done items kept for
 * undo, and one of the allocations a phone ran out of heap on.
 */
class InboxDeltaTest {
    @Test fun anAnswerWithoutADeltaIsTheWholeList() {
        val whole = listOf(item("a", "2026-12-01T10:00:00Z"), item("b", "2026-12-01T09:00:00Z"))
        val body = buildJsonObject { put("cursor", "c1"); put("items", JsonArray(whole)) }
        assertEquals(whole, inboxList(body, held = listOf(item("old", "2026-12-01T08:00:00Z"))))
        assertEquals(whole, inboxList(body, held = null))
    }

    @Test fun aDeltaChangesRemovesAndAddsByManagerAndIdInTheHubsOrder() {
        val held = listOf(
            item("a", "2026-12-01T10:00:00Z"),
            item("b", "2026-12-01T09:00:00Z"),
            item("c", "2026-12-01T08:00:00Z"),
            item("a", "2026-12-01T07:00:00Z", manager = "second"),
        )
        val changedB = item("b", "2026-12-01T11:00:00+08:00", title = "b changed")
        val body = buildJsonObject {
            put("cursor", "c2"); put("delta", true)
            put("items", JsonArray(listOf(changedB, item("new", "2026-12-01T09:30:00Z"), item("z", "2026-12-01T12:00:00Z", manager = "second"))))
            put("removed", JsonArray(listOf(buildJsonObject { put("id", "c") }, buildJsonObject { put("id", "a"); put("manager", "elsewhere") })))
        }
        val list = inboxList(body, held)
        assertEquals(
            "each manager's items together, newest first; an id is the same item only under the same manager",
            listOf("a" to "", "new" to "", "b" to "", "z" to "second", "a" to "second"),
            list.map { it.string("id") to it.string("manager") },
        )
        assertEquals("b changed", list.single { it.string("id") == "b" }.string("title"))
        assertSame("an unchanged item is the one held", held[0], list[0])
    }

    @Test fun refreshesAskWithTheCursorAndApplyTheDelta() = runTest {
        val transport = DeltaTransport()
        val directory = Files.createTempDirectory("inbox-delta-test").toFile()
        val owner = CoroutineScope(coroutineContext + SupervisorJob())
        try {
            val repository = repository(transport, directory, owner)
            runCurrent()

            transport.answer = buildJsonObject {
                put("cursor", "c1")
                put("items", JsonArray(listOf(item("a", "2026-12-01T10:00:00Z"), item("b", "2026-12-01T09:00:00Z"))))
            }
            repository.refresh()
            transport.answer = buildJsonObject {
                put("cursor", "c2"); put("delta", true)
                put("items", JsonArray(listOf(item("c", "2026-12-01T11:00:00Z"))))
                put("removed", JsonArray(listOf(buildJsonObject { put("id", "b") })))
            }
            repository.refresh()
            assertEquals(listOf("a", "c"), repository.snapshot.value.records.map { it.item.id }.sorted())

            // An older hub or manager answers without a cursor: the next read asks for the whole list again.
            transport.answer = buildJsonObject { put("items", JsonArray(listOf(item("d", "2026-12-01T12:00:00Z")))) }
            repository.refresh()
            repository.refresh()
            assertEquals(listOf("0", "c1", "c2", "0"), transport.asked)
            assertEquals(listOf("d"), repository.snapshot.value.records.map { it.item.id })
        } finally {
            owner.coroutineContext.job.cancelAndJoin()
            directory.deleteRecursively()
        }
    }

    @Test fun foldedLoadsOnDemandAndSubsequentDeltasKeepItsItemsActionable() = withHub { transport, _, repository ->
        val visible = item("a", "2026-12-01T10:00:00Z")
        val alreadyVisible = item("handed-off", "2026-12-01T09:00:00Z", status = "noise")
        transport.answer = withWaiting(whole("omit-2", visible, alreadyVisible), 5)
        repository.refresh()
        assertEquals(listOf(InboxFolded.Omit to "0", InboxFolded.Omit to "c1"), transport.reads)
        assertEquals("Omit can still return handed-off Folded items", InboxFoldedState.Omitted, repository.snapshot.value.folded)
        assertEquals(5, repository.snapshot.value.triage?.waiting)

        val folded = item("folded", "2026-12-01T08:00:00Z", manager = "second", status = "noise", version = "18")
        transport.answer = withWaiting(whole("all-1", visible, alreadyVisible, folded), 5)
        repository.loadFolded()
        assertEquals(InboxFolded.Include to "0", transport.reads.last())
        assertEquals(InboxFoldedState.Loaded, repository.snapshot.value.folded)
        assertEquals(5, repository.snapshot.value.triage?.waiting)

        val changedFolded = JsonObject(folded + ("version" to JsonPrimitive("19")))
        transport.answer = withWaiting(JsonObject(delta("all-2") + ("items" to JsonArray(listOf(changedFolded)))), 2)
        repository.refresh()
        assertEquals(InboxFolded.Include to "all-1", transport.reads.last())
        assertEquals(2, repository.snapshot.value.triage?.waiting)
        val row = repository.snapshot.value.records.single { it.hubItemId == "folded" }
        assertEquals("19", row.item.version)
        assertEquals("noise", row.item.section)
        val done = JsonObject(changedFolded + ("done_at" to JsonPrimitive("2026-12-01T12:00:00Z")))
        transport.bulkAnswer = { _, _ -> buildJsonObject { put("changed", JsonArray(listOf(done))) } }
        val result = repository.bulk(listOf(InboxDoneTarget(row.item.id, row.item.version)), InboxBulkAction.Dismiss)
        assertEquals(listOf(row.item.id), result.changed)
        assertEquals(
            Triple("second", InboxBulkAction.Dismiss, listOf(InboxDoneTarget("folded", "19"))),
            transport.bulkCalls.single(),
        )
        assertTrue(repository.snapshot.value.records.single { it.item.id == row.item.id }.item.isDone)

        val afterBulk = transport.reads.toList()
        repository.loadFolded()
        assertEquals("Folded stays loaded for this pairing", afterBulk, transport.reads)
    }

    @Test fun foldedFailureKeepsTheOmitCursorAndIsOnlyRetriedByDemand() = withHub { transport, hub, repository ->
        val a = item("a", "2026-12-01T10:00:00Z")
        val folded = item("folded", "2026-12-01T08:00:00Z", status = "noise")
        val before = repository.snapshot.value
        transport.answer = whole("uncommitted-all", a, folded)
        val pending = CompletableDeferred<Unit>()
        val began = CompletableDeferred<Unit>()
        val failure = java.io.IOException("metadata read interrupted")
        transport.before = { began.complete(Unit); pending.await() }
        transport.mutesFailure = failure
        val loading = async { runCatching { repository.loadFolded() } }
        began.await()
        assertEquals(InboxFoldedState.Loading, repository.snapshot.value.folded)
        assertEquals(before.records, repository.snapshot.value.records)
        pending.complete(Unit)
        assertSame(failure, loading.await().exceptionOrNull())
        assertEquals(InboxFoldedState.Failed, repository.snapshot.value.folded)
        assertEquals(before.records, repository.snapshot.value.records)
        assertNull("a failed Folded load does not set the main Inbox error", repository.snapshot.value.error)

        transport.before = {}
        transport.mutesFailure = null
        transport.answer = delta("omit-2")
        hub.events.emit(InboxEvent())
        repository.snapshot.first { it.refreshes > before.refreshes }
        assertEquals(InboxFolded.Omit to "c1", transport.reads.last())
        assertEquals(InboxFoldedState.Failed, repository.snapshot.value.folded)

        transport.answer = whole("all-2", a, folded)
        repository.loadFolded()
        assertEquals(InboxFolded.Include to "0", transport.reads.last())
        transport.answer = delta("all-3")
        repository.refresh()
        assertEquals(InboxFolded.Include to "all-2", transport.reads.last())
        assertEquals(listOf("a", "folded"), repository.snapshot.value.records.map { it.hubItemId })
    }

    @Test fun largeFoldedBulkBatchesByManagerAndOnlyUndoesAcceptedItems() = withHub { transport, _, repository ->
        val noise = List(2_001) { index ->
            item("folded-$index", "2026-12-01T08:00:00Z", manager = "second", status = "noise", version = "19")
        }.associateBy { it.string("id") }
        transport.answer = whole("all-1", *noise.values.toTypedArray())
        repository.loadFolded()
        val rows = repository.snapshot.value.records
        transport.bulkAnswer = { items, action ->
            if (action == InboxBulkAction.Dismiss && items.first().id == "folded-1000") throw java.io.IOException("Batch unavailable")
            val changed = items.map { target ->
                val row = noise.getValue(target.id)
                if (action == InboxBulkAction.Reopen) row
                else JsonObject(row + ("done_at" to JsonPrimitive("2026-12-01T12:00:00Z")))
            }
            buildJsonObject { put("changed", JsonArray(changed)) }
        }

        val result = repository.bulk(rows.map { InboxDoneTarget(it.item.id, it.item.version) }, InboxBulkAction.Dismiss)
        val dismissCalls = transport.bulkCalls.toList()
        assertEquals(listOf(1_000, 1_000, 1), dismissCalls.map { it.third.size })
        assertTrue(dismissCalls.all { (manager, action, _) -> manager == "second" && action == InboxBulkAction.Dismiss })
        assertEquals(noise.keys.toList(), dismissCalls.flatMap { it.third }.map { it.id })
        assertTrue(dismissCalls.flatMap { it.third }.all { it.version == "19" })
        assertEquals(1_001, result.changed.size)
        assertEquals(1_000, result.failed.size)
        assertEquals(result.changed.toSet(), repository.snapshot.value.records.filter { it.item.isDone }.map { it.item.id }.toSet())

        repository.bulk(result.changed.map { InboxDoneTarget(it) }, InboxBulkAction.Reopen)
        val undo = transport.bulkCalls.drop(dismissCalls.size)
        assertEquals(listOf(1_000, 1), undo.map { it.third.size })
        assertTrue(undo.all { (manager, action, _) -> manager == "second" && action == InboxBulkAction.Reopen })
        assertEquals(noise.keys.take(1_000) + noise.keys.last(), undo.flatMap { it.third }.map { it.id })
        assertTrue(repository.snapshot.value.records.none { it.item.isDone })
    }

    @Test fun anUndoForAVanishedFoldedItemStillNamesItsManager() = withHub { transport, _, repository ->
        val shared = "shared-id"
        val own = item(shared, "2026-12-01T09:00:00Z", manager = "assistant", status = "noise", version = "19")
        val other = item(shared, "2026-12-01T08:00:00Z", manager = "second", status = "noise", version = "19")
        transport.answer = whole("all-1", own, other)
        repository.loadFolded()
        val target = repository.snapshot.value.records.single { it.manager == "second" }.item
        val unstamped = JsonObject(other - "manager")
        transport.bulkAnswer = { _, action ->
            val changed = if (action == InboxBulkAction.Reopen) unstamped
            else JsonObject(unstamped + ("done_at" to JsonPrimitive("2026-12-01T12:00:00Z")))
            buildJsonObject { put("changed", JsonArray(listOf(changed))) }
        }
        val dismissed = repository.bulk(listOf(InboxDoneTarget(target.id, target.version)), InboxBulkAction.Dismiss)
        assertEquals(listOf(target.id), dismissed.changed)
        transport.answer = whole("all-2", own)
        repository.refresh()
        assertEquals("assistant", repository.snapshot.value.records.single().manager)

        val reopened = repository.bulk(dismissed.changed.map { InboxDoneTarget(it) }, InboxBulkAction.Reopen)
        assertEquals(listOf(target.id), reopened.changed)
        assertEquals(Triple("second", InboxBulkAction.Reopen, listOf(InboxDoneTarget(shared))), transport.bulkCalls.last())
        assertEquals("assistant", repository.snapshot.value.records.single().manager)
    }

    @Test fun capturedManagerKeepsBareUndoOnTheBuiltInAssistantAfterDefaultMoves() = withHub { transport, _, repository ->
        try {
            val shared = "shared-id"
            val mine = item(shared, "2026-12-01T09:00:00Z", manager = "assistant", status = "noise", version = "19")
            val other = item(shared, "2026-12-01T08:00:00Z", manager = "second", status = "noise", version = "19")
            AssistantManagerChoice.choose("example-hub", null, "assistant")
            transport.answer = whole("all-1", mine, other)
            repository.loadFolded()
            val record = repository.snapshot.value.records.single { it.manager == "assistant" }
            val target = InboxDoneTarget(record.item.id, record.item.version, record.manager)
            assertEquals(shared, target.id)

            val unstamped = JsonObject(mine - "manager")
            transport.bulkAnswer = { _, action ->
                val changed = if (action == InboxBulkAction.Reopen) unstamped
                else JsonObject(unstamped + ("done_at" to JsonPrimitive("2026-12-01T12:00:00Z")))
                buildJsonObject { put("changed", JsonArray(listOf(changed))) }
            }
            val dismissed = repository.bulk(listOf(target), InboxBulkAction.Dismiss)
            assertEquals(listOf(shared), dismissed.changed)

            AssistantManagerChoice.choose("example-hub", null, "second")
            transport.answer = whole("all-2", other)
            repository.refresh()
            val undo = dismissed.changed.map { target.copy(id = it, version = null) }
            val reopened = repository.bulk(undo, InboxBulkAction.Reopen)
            assertEquals(listOf(shared), reopened.changed)
            assertEquals(Triple("assistant", InboxBulkAction.Reopen, listOf(InboxDoneTarget(shared))), transport.bulkCalls.last())
            assertEquals("second", repository.snapshot.value.records.single().manager)
        } finally {
            AssistantManagerChoice.reset()
            AssistantManagerChoice.forgetItems()
        }
    }

    @Test fun queuedReplyToAnOmittedFoldedItemNeverUsesTheDefaultDuplicate() = withHub { transport, hub, repository ->
        val shared = "shared-mail"
        val visible = item(shared, "2026-12-01T10:00:00Z", manager = "assistant")
        val hidden = item(shared, "2026-12-01T09:00:00Z", manager = "second", status = "noise")
        transport.answer = whole("omit-2", visible)
        repository.refresh()
        val target = ReplyTarget.Inbox(InboxItemKey.of(shared, "second"))
        val reply = ReplyRequest("These words go to the folded item", "folded-reply")
        hub.state.value = ConnectionState.Connecting
        runCurrent()
        assertTrue(runCatching { repository.reply(target, reply) }.exceptionOrNull() is java.io.IOException)
        assertEquals(ReplyDelivery.WaitingForNetwork, repository.replyStatus(target, reply.clientId))
        assertTrue(transport.replyCalls.isEmpty())

        val sent = CompletableDeferred<Unit>()
        transport.replyAnswer = {
            sent.complete(Unit)
            buildJsonObject { put("item", JsonObject(hidden - "manager" + ("done_at" to JsonPrimitive("2026-12-01T12:00:00Z")))) }
        }
        hub.state.value = ConnectionState.Online
        sent.await()
        repository.replyUpdates(target).first { repository.replyStatus(target, reply.clientId) == ReplyDelivery.Sent }
        assertEquals(listOf(shared to "second"), transport.replyCalls)
        assertEquals("assistant", repository.snapshot.value.records.single().manager)
        assertTrue(repository.snapshot.value.records.none { it.item.isDone })
    }

    @Test fun bareQueuedReplyKeepsItsCapturedOwnerAcrossRestartAndDefaultChange() = runTest {
        val original = DeltaTransport()
        val directory = Files.createTempDirectory("inbox-folded-bare-reply-test").toFile()
        val firstOwner = CoroutineScope(coroutineContext + SupervisorJob())
        val nextOwner = CoroutineScope(coroutineContext + SupervisorJob())
        try {
            val hub = Hub()
            val shared = "shared-mail"
            val builtin = item(shared, "2026-12-01T10:00:00Z", manager = "assistant", status = "noise")
            val duplicate = item(shared, "2026-12-01T09:00:00Z", manager = "second")
            val target = ReplyTarget.Inbox(shared)
            val saved = ReplyRequest("Send to the original conversation", "known-reply")
            val legacy = ReplyRequest("A reply saved before owner stamping", "legacy-reply")
            val journal = InboxReplyJournal(directory, original.scope)
            AssistantManagerChoice.choose("example-hub", null, "assistant")
            hub.state.value = ConnectionState.Connecting
            val first = repository(original, directory, firstOwner, hub)
            first.snapshot.first { it.contentSource != null }
            // Load the item once, then enqueue both the actual request and its owning assistant before restart.
            original.answer = whole("all-1", builtin, duplicate)
            hub.state.value = ConnectionState.Online
            first.snapshot.first { it.refreshes > 0 }
            first.loadFolded()
            hub.state.value = ConnectionState.Connecting
            runCurrent()
            journal.update(original.scope) { it.enqueue(InboxPendingReply(target, legacy, state = "waitingForNetwork")) }
            assertTrue(runCatching { first.reply(target, saved) }.exceptionOrNull() is java.io.IOException)
            firstOwner.coroutineContext.job.cancelAndJoin()
            assertEquals("assistant", journal.read(original.scope).outbox.single { it.request.clientId == saved.clientId }.manager)

            // Simulate an older pending row whose owner cannot be determined after the default moves.
            AssistantManagerChoice.choose("example-hub", null, "second")
            val reopened = DeltaTransport().apply {
                answer = whole("omit-2", JsonObject(duplicate - "manager"))
                replyAnswer = {
                    val acknowledged = JsonObject(builtin - "manager" + ("done_at" to JsonPrimitive("2026-12-01T12:00:00Z")))
                    buildJsonObject { put("item", acknowledged) }
                }
            }
            val next = repository(reopened, directory, nextOwner, hub)
            next.snapshot.first { it.contentSource != null }
            hub.state.value = ConnectionState.Online
            next.replyUpdates(target).first { next.replyStatus(target, saved.clientId) == ReplyDelivery.Sent }

            assertEquals(listOf(shared to "assistant"), reopened.replyCalls)
            assertEquals(ReplyDelivery.WaitingForNetwork, next.replyStatus(target, legacy.clientId))
            val kept = next.snapshot.value.records.single()
            assertNull(kept.manager)
            assertEquals("action", kept.item.section)
            assertTrue(!kept.item.isDone)
        } finally {
            firstOwner.coroutineContext.job.cancelAndJoin()
            nextOwner.coroutineContext.job.cancelAndJoin()
            AssistantManagerChoice.reset()
            AssistantManagerChoice.forgetItems()
            directory.deleteRecursively()
        }
    }

    @Test fun bareMailReplyFromAPinnedPageKeepsItsOwnerWhenQueuedWithoutARow() = withHub { transport, hub, repository ->
        val id = "unlisted-mail"
        val target = ReplyTarget.Inbox(id)
        val mail = MailReplyTarget(42, "v1")
        val reply = ReplyRequest("Reply to the pinned message", "pinned-mail-reply", mailTarget = mail)
        val pins = checkNotNull(ManagerPins.of(listOf(listOf("inbox", id)), "second"))
        hub.state.value = ConnectionState.Connecting
        runCurrent()
        val failure = runCatching { withContext(pins) { repository.reply(target, reply) } }.exceptionOrNull()
        assertTrue(failure is java.io.IOException)
        assertEquals(ReplyDelivery.WaitingForNetwork, repository.replyStatus(target, reply.clientId))
        assertTrue(transport.mailReplyCalls.isEmpty())

        hub.state.value = ConnectionState.Online
        repository.replyUpdates(target).first { repository.replyStatus(target, reply.clientId) == ReplyDelivery.Sent }
        assertEquals(listOf(Triple(id, "second", mail)), transport.mailReplyCalls)
    }

    @Test fun aRejectedListDoesNotRetryOnEveryPushAndManualRetryStartsDeltas() = runTest {
        val transport = DeltaTransport()
        val hub = Hub()
        val rejection = HubFailure(HubError.Protocol, code = "response_too_large", retryable = false)
        transport.before = { throw rejection }
        val directory = Files.createTempDirectory("inbox-delta-recovery-test").toFile()
        val owner = CoroutineScope(coroutineContext + SupervisorJob())
        try {
            val repository = repository(transport, directory, owner, hub)
            repository.snapshot.first { it.error != null }
            repeat(3) {
                hub.events.emit(InboxEvent())
                advanceTimeBy(1_001)
                runCurrent()
            }
            assertEquals(listOf(InboxFolded.Omit to "0"), transport.reads)

            transport.before = {}
            transport.answer = whole("omit-1", item("a", "2026-12-01T10:00:00Z"))
            repository.refresh()
            assertNull(repository.snapshot.value.error)
            assertEquals(InboxFolded.Omit to "0", transport.reads.last())
            transport.answer = delta("omit-2")
            val refreshes = repository.snapshot.value.refreshes
            hub.events.emit(InboxEvent())
            repository.snapshot.first { it.refreshes > refreshes }
            assertEquals(InboxFolded.Omit to "omit-1", transport.reads.last())
        } finally {
            owner.coroutineContext.job.cancelAndJoin()
            directory.deleteRecursively()
        }
    }

    @Test fun anOmittedItemKeepsItsVersionedDraftUntilItIsSeenAgain() = withHub { transport, _, repository ->
        val target = ReplyTarget.Inbox("a")
        val draft = ReplyDraft("Keep these words", "draft-id")
        repository.saveDraft(target, draft)
        transport.answer = JsonObject(delta("omit-2") + ("removed" to JsonArray(listOf(buildJsonObject { put("id", "a") }))))
        repository.refresh()
        assertTrue(repository.snapshot.value.records.none { it.hubItemId == "a" })
        assertEquals(draft, repository.readDraft(target))

        val folded = item("a", "2026-12-01T10:00:00Z", status = "noise")
        transport.answer = whole("all-1", folded)
        repository.loadFolded()
        assertEquals(draft, repository.readDraft(target))
        val newerAgent = buildJsonObject { put("draft", "New reply suggestion") }
        val changed = JsonObject(folded + ("agent" to newerAgent))
        transport.answer = JsonObject(delta("all-2") + ("items" to JsonArray(listOf(changed))))
        repository.refresh()
        assertNull("a changed, observed reply version invalidates the older draft", repository.readDraft(target))
    }

    @Test fun cachedFoldedRowsAreReadableWithoutMakingTheFirstNetworkReadFull() = runTest {
        val transport = DeltaTransport()
        val hub = Hub().apply { state.value = ConnectionState.Connecting }
        val directory = Files.createTempDirectory("inbox-cached-folded-test").toFile()
        val owner = CoroutineScope(coroutineContext + SupervisorJob())
        try {
            val snapshots = ListSnapshotStore(directory.resolve("lists"))
            val key = "${transport.scope}:inbox"
            val cached = item("cached", "2026-12-01T08:00:00Z", status = "noise")
            snapshots.write(key, buildJsonObject { put("items", JsonArray(listOf(cached))) }.toString())
            val repository = repository(transport, directory, owner, hub, snapshots)
            repository.snapshot.first { it.records.singleOrNull()?.hubItemId == "cached" }
            assertEquals(InboxFoldedState.Omitted, repository.snapshot.value.folded)
            assertTrue(transport.reads.isEmpty())

            val visible = item("visible", "2026-12-01T10:00:00Z")
            transport.answer = whole("omit-1", visible)
            hub.state.value = ConnectionState.Online
            repository.snapshot.first { it.refreshes > 0 }
            assertEquals(InboxFolded.Omit to "0", transport.reads.single())
            transport.answer = delta("omit-2")
            repository.refresh()
            assertEquals(InboxFolded.Omit to "omit-1", transport.reads.last())
            assertEquals(listOf(visible), snapshots.readInbox(key)?.array("items"))
        } finally {
            owner.coroutineContext.job.cancelAndJoin()
            directory.deleteRecursively()
        }
    }

    /**
     * A non-default manager disconnects: the merged answer to `since` then asks only the managers still connected, so its
     * delta never removes the departed one's items (docs/protocol/protocol.md "Merged lists", "Inbox delta"). The roster
     * push must make the next read a whole list.
     */
    @Test fun aManagersPushMakesTheNextReadWholeSoADepartedManagersItemsGo() = withHub { transport, hub, repository ->
        assertEquals(listOf("0"), transport.asked)
        assertEquals(listOf("a", "b"), repository.snapshot.value.records.map { it.hubItemId }.sorted())

        // What a delta from the remaining manager says: nothing of its own changed, nothing about the other one.
        transport.answer = delta("c2")
        repository.refresh()
        assertEquals(listOf("a", "b"), repository.snapshot.value.records.map { it.hubItemId }.sorted())

        hub.events.emit(ManagersEvent)
        runCurrent()
        transport.answer = whole("c3", item("a", "2026-12-01T10:00:00Z"))
        repository.refresh()
        assertEquals(listOf("0", "c1", "0"), transport.asked)
        assertEquals(listOf("a"), repository.snapshot.value.records.map { it.hubItemId })
        transport.answer = delta("c4")
        repository.refresh()
        assertEquals("deltas resume from the whole list", "c3", transport.asked.last())
    }

    @Test fun aListReadWhileTheManagersChangeIsNotFollowed() = withHub { transport, hub, repository ->
        val gate = CompletableDeferred<Unit>()
        transport.answer = delta("c2")
        transport.before = { gate.await() }
        val reading = launch { repository.refresh() }
        runCurrent()
        assertEquals("c1", transport.asked.last())
        hub.events.emit(ManagersEvent)
        gate.complete(Unit)
        reading.join()
        transport.before = {}
        transport.answer = whole("c3", item("a", "2026-12-01T10:00:00Z"))
        repository.refresh()
        assertEquals("the cursor of a list read across the change is not used", "0", transport.asked.last())
    }

    @Test fun aLostConnectionMakesTheNextReadWhole() = withHub { transport, hub, repository ->
        transport.answer = whole("c2", item("a", "2026-12-01T10:00:00Z"))
        hub.state.value = ConnectionState.Connecting
        runCurrent()
        val before = repository.snapshot.value.refreshes
        hub.state.value = ConnectionState.Online // reconnecting reads the list
        repository.snapshot.first { it.refreshes > before }
        assertEquals("managers may have changed while the phone was away", listOf("0", "0"), transport.asked)
        assertEquals(listOf("a"), repository.snapshot.value.records.map { it.hubItemId })
    }

    /**
     * #21189: the hub pushes `managers` whenever a manager's "Needs you" count moves, nearly every Inbox change, and
     * dropping the cursor on each made almost every read the whole list (2.37 MB, 2,155 times a day on one phone). The
     * cursor stays while the managers the merged list asks are the same.
     */
    @Test fun aManagersPushThatChangesNoManagerKeepsTheCursor() = withHub(listOf("assistant", "second")) { transport, hub, repository ->
        assertEquals("a whole list notes whom it asked", 1, transport.managerReads)
        repeat(3) { hub.events.emit(ManagersEvent) }
        runCurrent()
        transport.answer = delta("c2")
        repository.refresh()
        transport.answer = delta("c3")
        repository.refresh()
        assertEquals(listOf("0", "c1", "c2"), transport.asked)
        assertEquals("one roster read for the pushes, none once they are settled", 2, transport.managerReads)
        assertEquals(listOf("a", "b"), repository.snapshot.value.records.map { it.hubItemId }.sorted())
    }

    @Test fun aManagersPushThatChangesTheManagersMakesTheNextReadWhole() = withHub(listOf("assistant", "second")) { transport, hub, repository ->
        transport.managers = listOf("assistant")
        hub.events.emit(ManagersEvent)
        runCurrent()
        transport.answer = whole("c2", item("a", "2026-12-01T10:00:00Z"))
        repository.refresh()
        assertEquals(listOf("0", "0"), transport.asked)
        assertEquals(listOf("a"), repository.snapshot.value.records.map { it.hubItemId })
        // The new managers are noted with the list they asked for.
        hub.events.emit(ManagersEvent)
        runCurrent()
        transport.answer = delta("c3")
        repository.refresh()
        assertEquals("c2", transport.asked.last())
    }

    @Test fun managersThatCannotBeReadMakeTheNextReadWhole() = withHub(listOf("assistant", "second")) { transport, hub, repository ->
        transport.managersFailure = IllegalStateException("roster unavailable")
        hub.events.emit(ManagersEvent)
        runCurrent()
        transport.answer = whole("c2", item("a", "2026-12-01T10:00:00Z"))
        repository.refresh()
        assertEquals(listOf("0", "0"), transport.asked)
    }

    @Test fun aLostConnectionWithTheSameManagersKeepsTheCursor() = withHub(listOf("assistant", "second")) { transport, hub, repository ->
        transport.answer = delta("c2")
        hub.state.value = ConnectionState.Connecting
        runCurrent()
        val before = repository.snapshot.value.refreshes
        hub.state.value = ConnectionState.Online
        repository.snapshot.first { it.refreshes > before }
        assertEquals(listOf("0", "c1"), transport.asked)
        assertEquals(listOf("a", "b"), repository.snapshot.value.records.map { it.hubItemId }.sorted())
    }

    private fun withHub(managers: List<String>? = null, block: suspend TestScope.(DeltaTransport, Hub, RealInboxRepository) -> Unit) = runTest {
        val transport = DeltaTransport().apply {
            answer = whole("c1", item("a", "2026-12-01T10:00:00Z"), item("b", "2026-12-01T09:00:00Z", manager = "second"))
            this.managers = managers
        }
        val hub = Hub()
        val directory = Files.createTempDirectory("inbox-delta-hub-test").toFile()
        val owner = CoroutineScope(coroutineContext + SupervisorJob())
        try {
            val repository = repository(transport, directory, owner, hub)
            // Online: the first list. A refresh crosses real IO threads (the reply journal), so wait for it to publish.
            repository.snapshot.first { it.refreshes > 0 }
            block(transport, hub, repository)
        } finally {
            owner.coroutineContext.job.cancelAndJoin()
            directory.deleteRecursively()
        }
    }

    private fun repository(
        transport: DeltaTransport, directory: java.io.File, owner: CoroutineScope, hub: Hub? = null,
        snapshots: ListSnapshotStore? = null,
    ) =
        RealInboxRepository(
            object : InboxAssistantConnection { override val current = MutableStateFlow<InboxAssistantTransport?>(transport) },
            InboxReplyJournal(directory, transport.scope),
            object : SessionsRepository {
                override val machines = MutableStateFlow<List<Machine>>(emptyList())
                override val sessions = MutableStateFlow<List<Session>>(emptyList())
                override suspend fun refresh() = Unit
            },
            object : InteractionCenter {
                override val pending = MutableStateFlow<List<Interaction>>(emptyList())
                override suspend fun refresh() = Unit
                override suspend fun resolve(id: String, resolution: Resolution) = Unit
            }, owner, hubConnection = hub, snapshots = snapshots,
        ) { _, _ -> error("unused") }

    private class Hub : HubConnection {
        override val state = MutableStateFlow(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private class DeltaTransport : InboxAssistantTransport {
        override val scope = "delta/test"
        val reads = mutableListOf<Pair<InboxFolded, String>>()
        val asked get() = reads.map { it.second }
        var answer = JsonObject(emptyMap())
        var before: suspend () -> Unit = {}
        var mutesFailure: Exception? = null
        var bulkAnswer: (List<InboxDoneTarget>, InboxBulkAction) -> JsonObject = { _, _ -> JsonObject(emptyMap()) }
        val bulkCalls = mutableListOf<Triple<String, InboxBulkAction, List<InboxDoneTarget>>>()
        var replyAnswer: () -> JsonObject = { JsonObject(emptyMap()) }
        val replyCalls = mutableListOf<Pair<String?, String?>>()
        val mailReplyCalls = mutableListOf<Triple<String, String?, MailReplyTarget>>()
        /** Null: unknown, as a transport or hub without the roster. */
        var managers: List<String>? = null
        var managersFailure: Exception? = null
        var managerReads = 0
        override suspend fun inboxManagers(): List<String>? {
            managerReads++
            managersFailure?.let { throw it }
            return managers
        }
        override suspend fun inbox() = error("the list is asked with since")
        override suspend fun inbox(since: String) = inbox(since, InboxFolded.Omit)
        override suspend fun inbox(since: String, folded: InboxFolded): JsonObject {
            reads += folded to since
            val answered = answer
            before()
            return answered
        }
        override suspend fun mutes() = buildJsonObject {
            mutesFailure?.let { throw it }
            put("spaces", JsonArray(emptyList())); put("sessions", JsonArray(emptyList())); put("allowed", JsonArray(emptyList()))
        }
        override suspend fun bulk(items: List<InboxDoneTarget>, action: InboxBulkAction): JsonObject {
            bulkCalls += Triple(currentCoroutineContext()[RequestManager]?.id.orEmpty(), action, items)
            return bulkAnswer(items, action)
        }
        override suspend fun setDone(itemId: String, done: Boolean) = JsonObject(emptyMap())
        override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String): JsonObject {
            replyCalls += itemId to currentCoroutineContext()[RequestManager]?.id
            return replyAnswer()
        }
        override suspend fun replyMail(itemId: String, text: String, clientId: String, target: MailReplyTarget): JsonObject {
            mailReplyCalls += Triple(itemId, currentCoroutineContext()[RequestManager]?.id, target)
            return replyAnswer()
        }
        override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?) = JsonObject(emptyMap())
        override suspend fun assistant() = JsonObject(emptyMap())
        override suspend fun createConversation(main: Boolean) = JsonObject(emptyMap())
        override suspend fun pins() = JsonObject(emptyMap())
        override suspend fun media(ref: String) = ByteArray(0)
        override suspend fun setDone(items: List<InboxDoneTarget>, done: Boolean) = JsonObject(emptyMap())
    }

    private companion object {
        fun whole(cursor: String, vararg items: JsonObject) = buildJsonObject {
            put("cursor", cursor); put("items", JsonArray(items.toList()))
        }
        fun delta(cursor: String) = buildJsonObject {
            put("cursor", cursor); put("delta", true); put("items", JsonArray(emptyList())); put("removed", JsonArray(emptyList()))
        }
        fun withWaiting(body: JsonObject, waiting: Int) = JsonObject(body + ("triage" to buildJsonObject {
            put("state", "paused"); put("waiting", waiting)
        }))
        fun item(
            id: String, updated: String, manager: String? = null, title: String = id, status: String = "action", version: String? = null,
        ) = buildJsonObject {
            put("id", id); put("title", title); put("status", status); put("updated_at", updated)
            manager?.let { put("manager", it) }
            version?.let { put("version", it) }
        }
    }
}
