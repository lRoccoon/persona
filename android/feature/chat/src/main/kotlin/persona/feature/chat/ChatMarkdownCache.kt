package persona.feature.chat

import com.mikepenz.markdown.model.parseMarkdown
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import persona.core.designsystem.MathMarkdown
import persona.core.designsystem.PersonaGfmFlavourDescriptor
import persona.core.domain.views.AssistantFences
import com.mikepenz.markdown.model.State as MarkdownResult

/** Rewrite formulas and bare links outside standalone cards, whose raw data the hub also reads. */
internal fun chatMarkdown(text: String): String {
    fun rewrite(markdown: String) = ChatLinks.markdown(MathMarkdown.rewrite(markdown))
    val cards = if (AssistantFences.mentions(text)) AssistantFences.blocks(text) else emptyList()
    if (cards.isEmpty()) return rewrite(text)
    return buildString(text.length) {
        var start = 0
        for (card in cards) {
            append(rewrite(text.substring(start, card.start)))
            append(text, card.start, card.end)
            start = card.end
        }
        append(rewrite(text.substring(start)))
    }
}

/**
 * The page's compiled Markdown blocks, keyed by text part. One background job handles concurrent requests for the
 * same input. It can finish when a cell leaves the viewport, and neither the cache nor its streaming continuation
 * retains the parser tree.
 *
 * Byte accounting charges block artifacts, original source, and any active continuation. Prewarm membership protects
 * replies from the count limit for incidental entries. The byte budget applies to every entry in LRU order. A reply
 * larger than the complete budget is still rendered for its caller.
 */
internal class ChatMarkdownCache(
    parseWhole: (String) -> MarkdownResult = { parseMarkdown(it, flavour = PersonaGfmFlavourDescriptor()) },
    private val scope: CoroutineScope = CoroutineScope(SupervisorJob() + Dispatchers.Default.limitedParallelism(2)),
    private val maxCachedBytes: Long = MAX_CACHED_BYTES,
) {
    private class Entry(
        val text: String,
        val streaming: Boolean,
        val step: ChatMarkdownStep,
        val preprocessor: ChatMarkdownPreprocessor?,
        val bytes: Long,
    )

    private data class Parse(val id: String, val text: String, val streaming: Boolean)
    private class Request(
        val parse: Parse,
        val previous: Entry?,
        val preprocessor: ChatMarkdownPreprocessor?,
        var preserveRecent: Boolean,
    )

    /** Least recently used first. */
    private val entries = LinkedHashMap<String, Entry>(128, 0.75f, true)
    private var bytes = 0L
    private val historyWarmBytes = maxCachedBytes - maxCachedBytes / 4
    private var kept: Set<String> = emptySet()
    private val latest = HashMap<String, Request>()
    private val running = HashMap<Parse, Deferred<ChatMarkdownRenderState>>()
    private val stream = ChatMarkdownStream(parseWhole)

    init {
        require(maxCachedBytes > 0)
    }

    @Synchronized fun cachedRenderState(id: String, text: String) =
        entries[id]?.takeIf { it.text == text }?.step?.render

    @Synchronized fun cachedBytes(): Long = bytes

    /** The ids the page prewarms, exempt from the count limit for incidental entries. */
    @Synchronized fun keep(ids: Collection<String>) {
        kept = ids.toHashSet()
        trim()
    }

    private fun trim() {
        var others = entries.keys.count { it !in kept }
        val other = entries.entries.iterator()
        while (others > OTHERS && other.hasNext()) {
            val candidate = other.next()
            if (candidate.key !in kept) {
                bytes -= candidate.value.bytes
                other.remove()
                others--
            }
        }
        val all = entries.entries.iterator()
        while (bytes > maxCachedBytes && all.hasNext()) {
            bytes -= all.next().value.bytes
            all.remove()
        }
    }

    suspend fun parse(id: String, text: String, streaming: Boolean? = null) = parseRenderState(id, text, streaming)

    /** Evictable foreground headroom stays available when prewarming history behind the newest reply. */
    suspend fun prewarm(id: String, text: String, streaming: Boolean, preserveRecent: Boolean = false): Boolean {
        renderState(id, text, streaming, prewarm = true, preserveRecent = preserveRecent) ?: return false
        return synchronized(this) { entry(id, touch = false)?.text == text }
    }

    /** Show formatted text on a new short reply's first frame, unless its prewarm is already compiling it. */
    fun firstRenderStateNow(id: String, text: String, streaming: Boolean? = null): ChatMarkdownRenderState? {
        if (text.length > FIRST_PARSE_INLINE_MAX) return null
        val deferred = CompletableDeferred<ChatMarkdownRenderState>()
        val key = Parse(id, text, streaming == true)
        val request = synchronized(this) {
            if (id in entries || id in latest || key in running) return null
            running[key] = deferred
            request(key)
        }
        return try {
            compute(request).also { deferred.complete(it) }
        } catch (failure: Throwable) {
            deferred.completeExceptionally(failure)
            throw failure
        } finally {
            synchronized(this) { finish(request, deferred) }
        }
    }

    /** A caller passing null (prewarm) follows the last explicit streaming mode. */
    suspend fun parseRenderState(id: String, text: String, streaming: Boolean? = null): ChatMarkdownRenderState =
        checkNotNull(renderState(id, text, streaming, prewarm = false))

    private suspend fun renderState(
        id: String,
        text: String,
        streaming: Boolean?,
        prewarm: Boolean,
        preserveRecent: Boolean = false,
    ): ChatMarkdownRenderState? {
        val deferred = synchronized(this) {
            val entry = entry(id, touch = !preserveRecent)
            val active = latest[id]
            val streamMode = streaming ?: active?.parse?.streaming ?: entry?.streaming ?: false
            val key = Parse(id, text, streamMode)
            // The reader owns deltas. Background prewarm may still see an earlier structural snapshot of this reply.
            if (prewarm && streamMode) {
                if (active != null && active.parse != key) return null
                if (active == null && entry?.streaming == true && entry.text != text) return null
            }
            if (entry != null && entry.text == text && entry.streaming == streamMode) {
                // An explicit final state may come back to a text already compiled before an in-flight delta.
                if (streaming != null && active?.parse != key) latest.remove(id)
                return entry.step.render
            }
            running[key]?.let { job ->
                if (!preserveRecent && active?.parse == key) active.preserveRecent = false
                job
            } ?: run {
                if (preserveRecent && bytes - (entry?.bytes ?: 0L) >= historyWarmBytes) return null
                val request = request(key, preserveRecent)
                scope.async(start = CoroutineStart.LAZY) { compute(request) }.also { job ->
                    running[key] = job
                    job.invokeOnCompletion {
                        synchronized(this) { finish(request, job) }
                    }
                    job.start()
                }
            }
        }
        return deferred.await()
    }

    private fun finish(request: Request, deferred: Deferred<ChatMarkdownRenderState>) {
        running.remove(request.parse, deferred)
        latest.remove(request.parse.id, request)
    }

    private fun entry(id: String, touch: Boolean): Entry? =
        if (touch) entries[id] else entries.entries.firstOrNull { it.key == id }?.value

    private fun request(parse: Parse, preserveRecent: Boolean = false): Request {
        val previous = entry(parse.id, touch = !preserveRecent)
        // A preprocessor mutated by an in-flight request must stay with that request, even if it is superseded.
        val preprocessor = if (!parse.streaming) null
            else previous?.preprocessor?.takeIf { parse.id !in latest } ?: ChatMarkdownPreprocessor()
        return Request(parse, previous, preprocessor, preserveRecent).also { latest[parse.id] = it }
    }

    private fun compute(request: Request): ChatMarkdownRenderState {
        val (id, text, streaming) = request.parse
        val preprocessor = request.preprocessor
        val markdown = preprocessor?.rewrite(text) ?: chatMarkdown(text)
        val step = stream.parse(markdown, streaming, request.previous?.step)
        val weight = 160L + id.length * 2L + text.length * 2L +
            step.render.blocks.sumOf { 8L + it.estimatedBytes } +
            (step.continuation?.estimatedBytes ?: 0L) + (preprocessor?.estimatedBytes ?: 0L)
        synchronized(this) {
            val oldBytes = entry(id, touch = false)?.bytes ?: 0L
            val fitsWarmBudget = !request.preserveRecent || bytes - oldBytes + weight <= historyWarmBytes
            if (latest[id] === request && fitsWarmBudget) {
                entries.remove(id)?.let { bytes -= it.bytes }
                if (weight <= maxCachedBytes) {
                    entries[id] = Entry(text, streaming, step, preprocessor, weight)
                    bytes += weight
                    trim()
                }
            }
        }
        return step.render
    }

    companion object {
        const val OTHERS = 32
        const val FIRST_PARSE_INLINE_MAX = 2_000
        const val MAX_CACHED_BYTES = 12L * 1024 * 1024
    }
}
