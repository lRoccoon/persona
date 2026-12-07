package persona.feature.chat

import java.util.IdentityHashMap

/**
 * Applies the existing math/URL preprocessing to safe settled blocks and the growing tail. Constructs whose protected
 * spans can cross a block boundary keep the current whole-text behavior. [onScan] reports complete text and the suffix
 * start actually used for that rewrite (zero for a whole fallback).
 */
internal class ChatMarkdownPreprocessor(
    private val onScan: (text: String, from: Int) -> Unit = { _, _ -> },
) {
    private class Analysis(val safe: Boolean, val rewritten: String)

    private val stream = AssistantAncillaryStream { _, _ -> }
    private val analyses = IdentityHashMap<AssistantRenderedBlock, Analysis>()
    private var previous: String? = null
    private var previousFallback: String? = null

    // Allow the cache to account for source copies, block analyses and positioned ancillary matches.
    @get:Synchronized
    var estimatedBytes: Long = 0
        private set

    @Synchronized fun rewrite(text: String): String {
        val previousText = previous
        val append = previousText?.let(text::startsWith) == true
        val suffix = if (append) text.substring(previousText.length) else null
        val snapshot = stream.update(text, linkable = emptySet())
        val blocks = snapshot.blocks
        estimatedBytes = 384L + 8L * text.length + blocks.sumOf { block ->
            256L + 6L * block.text.length +
                160L * (block.files.size + block.refs.size + block.edits.size + block.cards.size + block.ports.size)
        }
        analyses.keys.retainAll(blocks)
        val current = blocks.map { block ->
            analyses.getOrPut(block) {
                val safe = !block.text.contains("$$") && !block.text.contains("\\[") &&
                    '`' !in block.text && '~' !in block.text && '[' !in block.text && '<' !in block.text
                Analysis(safe, if (safe) chatMarkdown(block.text) else "")
            }
        }
        val safe = current.all(Analysis::safe)
        previous = text
        if (!safe) {
            val reused = if (append) previousFallback else null
            // A newline finalizes the preceding lines. Ending after a URL/entity/space is not enough: appending to the
            // same line can extend a token or reclassify a whole-line display formula, changing the earlier rewrite.
            val lineBoundary = append && previousText.endsWith('\n')
            if (reused != null && lineBoundary && suffix != null && !canChangeWholeTextRewrite(suffix)) {
                previousFallback = reused + suffix
                onScan(text, text.length)
                return previousFallback!!
            }
            val rewritten = chatMarkdown(text)
            previousFallback = rewritten
            onScan(text, 0)
            return rewritten
        }
        previousFallback = null
        onScan(text, if (append) blocks.lastOrNull()?.start ?: 0 else 0)
        // Keep the exact separators: when a later fence requires whole preprocessing, its prefix must still
        // match the offsets already used by the stream.
        return buildString(text.length) {
            var cursor = 0
            for (block in blocks) {
                append(text, cursor, block.start)
                append(analyses.getValue(block).rewritten)
                cursor = block.start + block.text.length
            }
            append(text, cursor, text.length)
        }
    }

    /**
     * Whether appended characters can alter link protection, code fences or math rewriting. Plain word and line
     * suffixes cannot reach those scanners, so the already transformed prefix can be reused exactly.
     */
    private fun canChangeWholeTextRewrite(suffix: String): Boolean {
        if (suffix.contains("http", ignoreCase = true)) return true
        return suffix.any { it in "\$\\`~[]()<>" }
    }
}
