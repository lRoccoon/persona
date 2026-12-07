package persona.feature.chat

import com.mikepenz.markdown.model.ReferenceLinkHandler
import com.mikepenz.markdown.model.ReferenceLinkHandlerImpl
import com.mikepenz.markdown.utils.getUnescapedTextInNode
import org.intellij.markdown.MarkdownElementTypes
import org.intellij.markdown.MarkdownTokenTypes
import org.intellij.markdown.ast.ASTNode
import org.intellij.markdown.ast.findChildOfType
import org.intellij.markdown.parser.CancellationToken
import org.intellij.markdown.parser.MarkdownParser
import persona.core.designsystem.PersonaGfmFlavourDescriptor
import com.mikepenz.markdown.model.State as MarkdownResult

/** Link destinations already have a target. An autolink lookup pointing back to that target changes nothing. */
internal data class MarkdownReferenceLookup(val label: String, val explicit: Boolean) {
    fun resolve(handler: ReferenceLinkHandler): String {
        val target = handler.find(label)
        return if (explicit && target == label) "" else target
    }
}

/** Offsets are in the rewritten Markdown, before it is compiled into a block's local render input. */
internal class ChatMarkdownContinuation(
    val markdown: String,
    val boundary: Int,
    val links: Map<String, String?>,
    val references: Map<MarkdownReferenceLookup, String>,
) {
    val estimatedBytes: Long
        get() = 96L + markdown.length * 2L + links.entries.sumOf { (label, url) ->
            112L + label.length * 2L + (url?.length ?: 0) * 2L
        } + references.entries.sumOf { (query, url) ->
            144L + query.label.length * 2L + url.length * 2L
        }
}

internal class ChatMarkdownStep(
    val render: ChatMarkdownRenderState,
    val continuation: ChatMarkdownContinuation? = null,
)

/**
 * Compiles an append from the last settled boundary. Parser nodes are local to a step: only compiled block values,
 * the rewritten source offset, and the link lookup data needed for future tails can leave it.
 */
internal class ChatMarkdownStream(private val whole: (String) -> MarkdownResult) {
    fun parse(markdown: String, streaming: Boolean, previous: ChatMarkdownStep? = null): ChatMarkdownStep {
        val from = previous?.continuation
        if (streaming && from != null && markdown.regionMatches(0, from.markdown, 0, from.boundary)) {
            step(from, previous.render, markdown)?.let { return it }
        }
        val result = whole(markdown) as? MarkdownResult.Success
            ?: return ChatMarkdownStep(ChatMarkdownRenderState(emptyList(), failed = true))
        val nodes = result.node.children
        val compiled = compileChatMarkdownBlocks(nodes, markdown, result.referenceLinkHandler)
        val blocks = reuse(compiled, previous?.render?.blocks.orEmpty())
        val continuation = if (streaming && nodes.none(::definesLinks)) {
            continuation(markdown, nodes, result.referenceLinkHandler).takeUnless { it.cutsCard(blocks) }
        } else null
        return ChatMarkdownStep(ChatMarkdownRenderState(blocks, settledCount(blocks, continuation)), continuation)
    }

    private fun step(
        from: ChatMarkdownContinuation,
        previous: ChatMarkdownRenderState,
        markdown: String,
    ): ChatMarkdownStep? {
        val nodes = try {
            MarkdownParser(PersonaGfmFlavourDescriptor(), cancellationToken = CancellationToken.NonCancellable)
                .buildMarkdownTreeFromString(markdown.subSequence(from.boundary, markdown.length), from.boundary).children
        } catch (_: IllegalArgumentException) {
            return null
        }
        if (nodes.any(::definesLinks)) return null
        val linkMap = LinkedHashMap(from.links)
        nodes.forEach { lookUpLinks(linkMap, it, markdown) }
        val handler = ReferenceLinkHandlerImpl().apply { linkMap.forEach { (label, destination) -> store(label, destination) } }
        // Inline link labels are also in mikepenz's lookup table. A rewritten tail can therefore invalidate a
        // settled block even without a reference definition. Rebuild only when a lookup actually changes.
        if (from.references.any { (query, old) -> query.resolve(handler) != old }) return null
        val settled = previous.blocks.take(previous.settledCount)
        val compiled = compileChatMarkdownBlocks(nodes, markdown, handler, settled.count { it.fence?.isView == true })
        val blocks = settled + reuse(compiled, previous.blocks, settled.size)
        val next = continuation(markdown, nodes, handler, from).takeUnless { it.cutsCard(compiled) }
        return ChatMarkdownStep(ChatMarkdownRenderState(blocks, settledCount(blocks, next), whole = false), next)
    }

    private fun continuation(
        markdown: String,
        nodes: List<ASTNode>,
        handler: ReferenceLinkHandler,
        from: ChatMarkdownContinuation? = null,
    ): ChatMarkdownContinuation {
        val start = from?.boundary ?: 0
        val boundary = settledBoundary(markdown, nodes, start)
        if (boundary == start) {
            return ChatMarkdownContinuation(markdown, boundary, from?.links.orEmpty(), from?.references.orEmpty())
        }
        val links = LinkedHashMap(from?.links.orEmpty())
        val references = LinkedHashMap(from?.references.orEmpty())
        nodes.takeWhile { it.startOffset < boundary }.forEach {
            lookUpLinks(links, it, markdown)
            collectQueries(references, it, markdown, handler)
        }
        return ChatMarkdownContinuation(markdown, boundary, links, references)
    }

    private fun ChatMarkdownContinuation.cutsCard(blocks: List<ChatMarkdownBlock>): Boolean =
        blocks.any { it.fence?.let { fence -> fence.start < boundary && fence.end > boundary } == true }

    private fun settledBoundary(markdown: String, nodes: List<ASTNode>, start: Int): Int {
        var boundary = start
        var block: ASTNode? = null
        for (node in nodes) {
            if (node.type == MarkdownTokenTypes.EOL || node.type == MarkdownTokenTypes.WHITE_SPACE) continue
            val before = block
            block = node
            if (before == null || !settles(before)) continue
            val line = markdown.lastIndexOf('\n', node.startOffset - 1) + 1
            if (line > boundary && blank(markdown, before.endOffset, line)) boundary = line
        }
        return boundary
    }

    private fun settledCount(blocks: List<ChatMarkdownBlock>, continuation: ChatMarkdownContinuation?): Int =
        continuation?.let { next ->
            val firstTail = blocks.indexOfFirst { it.offset >= next.boundary }
            if (firstTail == -1) blocks.size else firstTail
        } ?: 0

    private fun reuse(
        compiled: List<ChatMarkdownBlock>,
        old: List<ChatMarkdownBlock>,
        offset: Int = 0,
    ): List<ChatMarkdownBlock> = compiled.mapIndexed { index, block ->
        old.getOrNull(offset + index)?.takeIf { it == block } ?: block
    }

    private companion object {
        /** Blocks a blank line closes for good: nothing after one can join it or reach back into it. */
        fun settles(node: ASTNode) = when (node.type) {
            MarkdownElementTypes.PARAGRAPH, MarkdownElementTypes.ATX_1, MarkdownElementTypes.ATX_2, MarkdownElementTypes.ATX_3,
            MarkdownElementTypes.ATX_4, MarkdownElementTypes.ATX_5, MarkdownElementTypes.ATX_6, MarkdownElementTypes.SETEXT_1,
            MarkdownElementTypes.SETEXT_2, MarkdownTokenTypes.HORIZONTAL_RULE -> true
            MarkdownElementTypes.CODE_FENCE -> node.children.any { it.type == MarkdownTokenTypes.CODE_FENCE_END }
            else -> false
        }

        /** Whether [from] until [to] holds only spaces, tabs and line feeds, two or more of them line feeds. */
        fun blank(markdown: String, from: Int, to: Int): Boolean {
            var feeds = 0
            for (i in from until to) when (markdown[i]) {
                '\n' -> feeds++
                ' ', '\t' -> {}
                else -> return false
            }
            return feeds >= 2
        }

        fun definesLinks(node: ASTNode): Boolean =
            node.type == MarkdownElementTypes.LINK_DEFINITION || node.children.any(::definesLinks)

        fun collectQueries(
            queries: MutableMap<MarkdownReferenceLookup, String>,
            node: ASTNode,
            content: String,
            handler: ReferenceLinkHandler,
        ) {
            if (node.type == MarkdownElementTypes.LINK_LABEL || node.type == MarkdownElementTypes.LINK_DESTINATION) {
                val query = MarkdownReferenceLookup(node.getUnescapedTextInNode(content),
                    explicit = node.type == MarkdownElementTypes.LINK_DESTINATION)
                queries[query] = query.resolve(handler)
            }
            node.children.forEach { collectQueries(queries, it, content, handler) }
        }

        /** Same depth-first link lookup as mikepenz's parseMarkdown. */
        fun lookUpLinks(links: MutableMap<String, String?>, node: ASTNode, content: String) {
            val label = when (node.type) {
                MarkdownElementTypes.LINK_DEFINITION -> node.findChildOfType(MarkdownElementTypes.LINK_LABEL)?.getUnescapedTextInNode(content)
                MarkdownElementTypes.INLINE_LINK -> node.findChildOfType(MarkdownElementTypes.LINK_TEXT)?.getUnescapedTextInNode(content)
                MarkdownElementTypes.AUTOLINK ->
                    (node.children.firstOrNull { it.type.name == MarkdownElementTypes.AUTOLINK.name } ?: node).getUnescapedTextInNode(content)
                else -> null
            }
            if (label != null) {
                links[label.lowercase()] = if (node.type == MarkdownElementTypes.AUTOLINK) label
                    else node.findChildOfType(MarkdownElementTypes.LINK_DESTINATION)?.getUnescapedTextInNode(content)
            }
            node.children.forEach { lookUpLinks(links, it, content) }
        }
    }
}
