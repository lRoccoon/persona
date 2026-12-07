package persona.feature.chat

import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.snapshotFlow
import androidx.compose.runtime.withFrameNanos
import kotlinx.coroutines.flow.conflate

/** Immutable inputs for the visible Markdown blocks. The settled prefix keeps its block instances on each append. */
internal class ChatMarkdownRenderState(
    val blocks: List<ChatMarkdownBlock>,
    val settledCount: Int = 0,
    val whole: Boolean = true,
    val failed: Boolean = false,
)

private data class MarkdownInput(val source: String, val streaming: Boolean?)

/**
 * Retain the last rendered blocks while compiling a delta. Conflate updates while a parse runs and sample the newest
 * source on the next frame before the next streaming parse. Settlement and ordinary edits need no frame delay.
 */
@Composable
internal fun rememberChatMarkdownRenderState(
    cache: ChatMarkdownCache,
    id: String,
    source: String,
    streaming: Boolean?,
): ChatMarkdownRenderState? {
    val input = MarkdownInput(source, streaming)
    val latest = rememberUpdatedState(input)
    val render = remember(cache, id) {
        mutableStateOf(cache.cachedRenderState(id, source) ?: cache.firstRenderStateNow(id, source, streaming))
    }
    LaunchedEffect(cache, id) {
        var parsed: MarkdownInput? = null
        snapshotFlow { latest.value }.conflate().collect { emitted ->
            if (emitted == parsed) return@collect
            if (emitted.streaming == true) withFrameNanos { }
            val next = latest.value
            if (next == parsed) return@collect
            val result = cache.parseRenderState(id, next.source, next.streaming)
            if (latest.value.streaming == next.streaming) render.value = result
            parsed = next
        }
    }
    return render.value
}
