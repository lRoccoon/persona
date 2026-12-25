package persona.feature.chat

import java.util.UUID
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.buffer
import kotlinx.coroutines.flow.emptyFlow
import kotlinx.coroutines.flow.getAndUpdate
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.merge
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.flow.onStart
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import persona.core.contracts.MessageReactionsEvent
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.MessageReaction
import persona.core.contracts.api.MessageReactionsApi
import persona.core.contracts.api.ReactionCache
import persona.core.contracts.api.ReactionChange
import persona.core.contracts.api.ReactionPage
import persona.core.contracts.api.ReactionReceipt
import persona.core.contracts.api.StarredSource
import persona.core.contracts.api.isVerifiedReactionSource

internal class ReactionIntent(
    val fingerprint: String,
    val key: String?,
    val removalTarget: MessageReaction?,
)
internal data class ReactionView(val owner: String?, val assistant: String?, val writable: Boolean, val pending: Boolean)

internal data class ReactionState(
    val rows: Map<Pair<String, String>, MessageReaction> = emptyMap(),
    val pending: Map<String, ReactionIntent> = emptyMap(),
    val writable: Boolean = false,
) {
    fun view(source: StarredSource): ReactionView {
        val id = source.itemId
        val fingerprint = source.sourceFingerprint.orEmpty()
        val owner = rows[id to "owner"]
        val assistant = rows[id to "assistant"]
        val intent = pending[id]
        val matches = listOfNotNull(owner?.fingerprint, assistant?.fingerprint, intent?.fingerprint).all { it == fingerprint }
        return ReactionView(
            if (intent?.fingerprint == fingerprint) intent.key else owner?.takeIf { it.fingerprint == fingerprint }?.key,
            assistant?.takeIf { it.fingerprint == fingerprint }?.key,
            writable && matches && source.isVerifiedReactionSource,
            intent != null,
        )
    }
}

/** Main-thread intents, one network transaction at a time. Broadcast reads cannot overtake a write receipt. */
internal class MessageReactionStore(
    private val api: MessageReactionsApi,
    private val cache: ReactionCache?,
    private val expectedHistory: String?,
    private val scope: CoroutineScope,
    private val failed: () -> Unit,
) {
    private val mutable = MutableStateFlow(ReactionState())
    val state = mutable.asStateFlow()
    private val transaction = Mutex()
    private var history: String? = null
    private var seen = -1L
    internal var completeRevision = -1L
        private set

    suspend fun observe(events: Flow<MessageReactionsEvent>, reconnects: Flow<Unit> = emptyFlow()) {
        if (!expectedHistory.isNullOrBlank()) {
            bestEffort { cache?.read() }?.takeIf { it.history == expectedHistory }?.let { publish(it.copy(canWrite = false)) }
        }
        // Buffer both streams without conflation. A covered revision must never replace a mandatory read.
        merge(events, reconnects.map { null }).onStart { emit(null) }.buffer().collect { event ->
            transaction.withLock {
                if (event == null || event.history != history || event.revision > completeRevision) refresh()
            }
        }
    }

    private fun publish(page: ReactionPage) {
        history = page.history
        seen = page.revision
        completeRevision = seen
        val rows = page.items.associateBy { it.itemId to it.actor }
        mutable.update { it.copy(rows = rows, writable = page.canWrite) }
    }

    private suspend fun reset(expiredHistory: String? = null) {
        history = null
        seen = -1
        completeRevision = -1
        mutable.value = ReactionState()
        bestEffort { cache?.clear(expiredHistory) }
    }

    private suspend fun refresh() {
        repeat(3) {
            try {
                val first = api.read(null)
                if (!first.canWrite) mutable.update { it.copy(writable = false) }
                val rows = first.items.toMutableList()
                var cursor = first.nextCursor
                val cursors = mutableSetOf<String>()
                while (!cursor.isNullOrEmpty()) {
                    if (!cursors.add(cursor)) return@repeat
                    val next = api.read(cursor)
                    if (!next.canWrite) mutable.update { it.copy(writable = false) }
                    if (next.history != first.history || next.revision != first.revision || next.canWrite != first.canWrite) return@repeat
                    rows.addAll(next.items)
                    cursor = next.nextCursor
                }
                if (!expectedHistory.isNullOrBlank() && first.history != expectedHistory) return reset(expectedHistory)
                if (first.history == history && first.revision < seen) return@repeat
                if (history != null && history != first.history) reset(history)
                val page = first.copy(items = rows, nextCursor = null)
                publish(page)
                bestEffort { cache?.replace(page) }
                return
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                when ((e as? HubCodedFailure)?.status) {
                    409 -> return@repeat
                    401, 403, 404, 410 -> return reset()
                    else -> return
                }
            }
        }
    }

    fun choose(source: StarredSource, key: String) {
        val id = source.itemId
        val previous = mutable.getAndUpdate { current ->
            val view = current.view(source)
            if (!view.writable) return
            val selected = key.takeUnless { it == view.owner }
            // A removal is consent to delete the displayed row, never a replacement from another device.
            val removal = if (selected == null) current.rows[id to "owner"] else null
            val intent = ReactionIntent(source.sourceFingerprint.orEmpty(), selected, removal)
            current.copy(pending = current.pending + (id to intent))
        }
        if (id in previous.pending) return
        scope.launch { transaction.withLock { flush(id) } }
    }

    private suspend fun flush(id: String) {
        var previous: ReactionReceipt? = null
        while (true) {
            val intent = state.value.pending[id] ?: return
            val pending: ReactionIntent?
            val failure = try {
                previous = writeIntent(id, intent, previous)
                null
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                previous = null
                e
            } finally {
                // A replacement queued before cleanup belongs to this worker. Later taps start their own.
                pending = mutable.getAndUpdate {
                    if (it.pending[id] === intent) it.copy(pending = it.pending - id) else it
                }.pending[id]
            }
            if (failure != null) {
                failed()
                if ((failure as? HubCodedFailure)?.status in listOf(401, 403, 404, 410)) reset() else refresh()
            }
            if (pending == null || pending === intent) return
        }
    }

    private suspend fun writeIntent(id: String, intent: ReactionIntent, previous: ReactionReceipt?): ReactionReceipt? {
        val generation = history ?: return null
        val slot = id to "owner"
        val current = state.value
        if (!current.writable) return null
        val old = current.rows[slot]
        // Only a further queued tap depends on our predecessor still being current.
        if (previous != null && (generation != previous.history || old != previous.item)) return null
        if (old != null && old.fingerprint != intent.fingerprint) return null
        val assistant = current.rows[id to "assistant"]
        if (assistant != null && assistant.fingerprint != intent.fingerprint) return null
        if (intent.key == old?.key) return null
        if (intent.key == null && old != intent.removalTarget && old != previous?.item) return null
        val change = ReactionChange(generation, id, UUID.randomUUID().toString(),
            intent.key ?: requireNotNull(old).key, old?.revision ?: 0, intent.fingerprint)
        val result = try {
            api.write(change, intent.key == null)
        } catch (e: Exception) {
            if (e is CancellationException || ((e as? HubCodedFailure)?.status ?: 500) < 500) throw e
            api.write(change, intent.key == null)
        }
        check(result.history == generation)
        val item = result.item
        check(item?.key == intent.key && (item == null ||
            item.itemId == id && item.actor == "owner" && item.fingerprint == intent.fingerprint))
        // Only a contiguous change advances the complete snapshot. Keep the confirmed slot
        // through a failed gap repair without treating the other slots as current.
        val contiguous = seen == completeRevision && result.changed && !result.replayed && result.baseRevision == completeRevision &&
            result.revision == completeRevision + 1
        if (result.revision >= seen) {
            seen = result.revision
            mutable.update { state ->
                state.copy(rows = if (item == null) state.rows - slot else state.rows + (slot to item))
            }
        }
        if (contiguous) {
            completeRevision = result.revision
            val page = ReactionPage(generation, completeRevision, true, state.value.rows.values.toList())
            bestEffort { cache?.replace(page) }
        } else {
            refresh()
        }
        return result
    }

    private suspend fun <T> bestEffort(block: suspend () -> T): T? = try {
        block()
    } catch (e: CancellationException) {
        throw e
    } catch (_: Exception) {
        null
    }
}
