package persona.feature.chat

import androidx.compose.runtime.Immutable
import com.mikepenz.markdown.model.ReferenceLinkHandler
import com.mikepenz.markdown.utils.getUnescapedTextInNode
import org.intellij.markdown.IElementType
import org.intellij.markdown.MarkdownElementTypes
import org.intellij.markdown.MarkdownTokenTypes
import org.intellij.markdown.ast.ASTNode
import org.intellij.markdown.ast.CompositeASTNode
import org.intellij.markdown.ast.LeafASTNode
import org.intellij.markdown.ast.findChildOfType
import org.intellij.markdown.flavours.gfm.GFMElementTypes
import org.intellij.markdown.parser.CancellationToken
import org.intellij.markdown.parser.MarkdownParser
import persona.core.designsystem.Fence
import persona.core.designsystem.MarkdownRenderer.Kind
import persona.core.designsystem.PersonaGfmFlavourDescriptor
import persona.core.designsystem.renderedFence
import persona.core.domain.views.AssistantFence
import persona.core.domain.views.AssistantFences
import java.io.ByteArrayOutputStream

internal enum class ChatMarkdownContentType {
    Paragraph, Heading, Code, Table, Quote, List, Divider, Math, Diagram, Pictures, Card, Other,
}

/**
 * The cached display input for one top-level block. Text and decorations that depend on the live theme, density,
 * selection mode or link handlers are bound in the row. No parser nodes or document-wide source are kept here.
 */
@Immutable
internal data class ChatMarkdownBlock(
    val offset: Int,
    val contentType: ChatMarkdownContentType,
    val content: ChatMarkdownBlockContent,
    val leadingSpacers: Int = 0,
    val trailingSpacers: Int = 0,
) {
    val fence: AssistantFence? get() = (content as? ChatMarkdownBlockContent.Card)?.fence
    val estimatedBytes: Long = 64 + content.estimatedBytes
}

@Immutable
internal sealed interface ChatMarkdownBlockContent {
    val estimatedBytes: Long

    data class Formatted(
        val source: String,
        val layout: MarkdownBlockLayout,
        val links: ResolvedMarkdownLinks,
    ) : ChatMarkdownBlockContent {
        override val estimatedBytes: Long = 48 + stringBytes(source) + layout.estimatedBytes + links.estimatedBytes
    }

    data class Fenced(val fence: Fence, val pictureMarker: String? = null) : ChatMarkdownBlockContent {
        override val estimatedBytes: Long =
            64 + stringBytes(fence.language) + stringBytes(fence.code) + (pictureMarker?.let(::stringBytes) ?: 0)
    }

    data class Indented(val code: String) : ChatMarkdownBlockContent {
        override val estimatedBytes: Long = 32 + stringBytes(code)
    }

    data class Card(val fence: AssistantFence) : ChatMarkdownBlockContent {
        override val estimatedBytes: Long = 80 + stringBytes(fence.language) + stringBytes(fence.raw)
    }
}

private fun stringBytes(text: String): Long = 48L + 2L * text.length

/** The few document references this block can use. Resolve them before rendering so scroll order cannot affect links. */
@Immutable
internal data class ResolvedMarkdownLinks(private val links: Map<String, String>) : ReferenceLinkHandler {
    override fun store(label: String, destination: String?) = Unit
    override fun find(label: String): String = links[label.lowercase()].orEmpty()

    val estimatedBytes: Long = 64 + links.entries.sumOf { (key, value) -> 64 + stringBytes(key) + stringBytes(value) }

    companion object {
        val Empty = ResolvedMarkdownLinks(emptyMap())
    }
}

/**
 * Theme-independent renderer instructions for paragraphs, headings, lists, quotes and tables. The stream of element
 * kinds, child counts and leaf ranges retains the syntax the Compose renderer needs without parent pointers, boxed
 * offsets or child lists. The visible row adapts these instructions to mikepenz's node API without parsing again.
 */
@Immutable
internal class MarkdownBlockLayout private constructor(
    private val kinds: List<IElementType>,
    private val instructions: ByteArray,
) {
    val estimatedBytes: Long = 80L + 8L * kinds.size + instructions.size

    fun rendererNode(): ASTNode {
        var position = 0

        fun read(): Int {
            var result = 0
            var shift = 0
            do {
                val byte = instructions[position++].toInt() and 0xff
                result = result or ((byte and 0x7f) shl shift)
                shift += 7
            } while (byte and 0x80 != 0)
            return result
        }

        fun node(): ASTNode {
            val type = kinds[read()]
            val children = read()
            return if (children == 0) {
                val start = read()
                LeafASTNode(type, start, start + read())
            } else CompositeASTNode(type, List(children) { node() })
        }

        return node()
    }

    override fun equals(other: Any?): Boolean = this === other ||
        other is MarkdownBlockLayout && kinds == other.kinds && instructions.contentEquals(other.instructions)

    override fun hashCode(): Int = 31 * kinds.hashCode() + instructions.contentHashCode()

    companion object {
        fun compile(root: ASTNode, links: MutableMap<String, String>, source: String, references: ReferenceLinkHandler): MarkdownBlockLayout {
            val kinds = LinkedHashMap<IElementType, Int>()
            val instructions = ByteArrayOutputStream()

            fun emit(value: Int) {
                var remaining = value
                while (remaining >= 0x80) {
                    instructions.write((remaining and 0x7f) or 0x80)
                    remaining = remaining ushr 7
                }
                instructions.write(remaining)
            }

            fun node(node: ASTNode) {
                val children = node.children
                emit(kinds.getOrPut(node.type) { kinds.size })
                emit(children.size)
                // The listener also checks an explicit destination against the reference table before opening it.
                if (node.type == MarkdownElementTypes.LINK_LABEL || node.type == MarkdownElementTypes.LINK_DESTINATION) {
                    val label = node.getUnescapedTextInNode(source)
                    val target = MarkdownReferenceLookup(label, explicit = node.type == MarkdownElementTypes.LINK_DESTINATION)
                        .resolve(references)
                    if (target.isNotEmpty()) links[label.lowercase()] = target
                }
                if (children.isEmpty()) {
                    emit(node.startOffset - root.startOffset)
                    emit(node.endOffset - node.startOffset)
                } else children.forEach(::node)
            }

            node(root)
            return MarkdownBlockLayout(kinds.keys.toList(), instructions.toByteArray())
        }
    }
}

/** Compile a complete parse or an offset-bearing streaming suffix. Only the returned blocks survive the parse. */
internal fun compileChatMarkdownBlocks(
    nodes: List<ASTNode>,
    source: String,
    referenceLinkHandler: ReferenceLinkHandler,
    cardIndex: Int = 0,
): List<ChatMarkdownBlock> {
    if (nodes.isEmpty()) return emptyList()
    val first = nodes.first().startOffset
    val from = source.lastIndexOfAny(charArrayOf('\n', '\r'), first - 1) + 1
    val end = nodes.last().endOffset
    val suffix = source.substring(from, end)
    val cards = if (AssistantFences.mentions(suffix)) {
        AssistantFences.blocks(suffix).map {
            it.copy(index = if (it.isView) cardIndex + it.index else it.index, start = it.start + from, end = it.end + from)
        }
    } else emptyList()
    if (cards.isEmpty()) return compileMarkdownSegment(nodes, source, referenceLinkHandler)

    val blocks = ArrayList<ChatMarkdownBlock>()
    var cursor = 0
    var segmentStart = from
    fun segment(end: Int) {
        val startNode = cursor
        while (cursor < nodes.size && nodes[cursor].endOffset <= end) cursor++
        val crossesStart = startNode > 0 && nodes[startNode - 1].endOffset > segmentStart
        val crossesEnd = cursor < nodes.size && nodes[cursor].startOffset < end
        // A hub-standalone fence can be inside a CommonMark list or HTML block. Cut it out the same way as the
        // earlier row renderer. A normal standalone fence already has its own AST node, so needs no extra parse.
        val children = if ((crossesStart || crossesEnd) && source.substring(segmentStart, end).isNotBlank()) {
            MarkdownParser(PersonaGfmFlavourDescriptor(), cancellationToken = CancellationToken.NonCancellable)
                .buildMarkdownTreeFromString(source.substring(segmentStart, end), segmentStart).children
        } else nodes.subList(startNode, cursor)
        blocks += compileMarkdownSegment(children, source, referenceLinkHandler)
    }
    for (card in cards) {
        segment(card.start)
        blocks += ChatMarkdownBlock(card.start, ChatMarkdownContentType.Card, ChatMarkdownBlockContent.Card(card))
        while (cursor < nodes.size && nodes[cursor].startOffset < card.end) cursor++
        segmentStart = card.end
    }
    segment(end)
    return blocks
}

private fun compileMarkdownSegment(
    nodes: List<ASTNode>,
    source: String,
    references: ReferenceLinkHandler,
): List<ChatMarkdownBlock> {
    val blocks = ArrayList<ChatMarkdownBlock>()
    var spacers = 0
    for (node in nodes) {
        if (node.type == MarkdownTokenTypes.EOL || node.type == MarkdownTokenTypes.WHITE_SPACE ||
            node.type == MarkdownElementTypes.LINK_DEFINITION
        ) {
            spacers++
            continue
        }
        val leading = if (blocks.isEmpty()) spacers else 0
        if (blocks.isNotEmpty() && spacers > 0) {
            val last = blocks.lastIndex
            blocks[last] = blocks[last].copy(trailingSpacers = spacers)
        }
        blocks += compileMarkdownBlock(node, source, references).copy(leadingSpacers = leading)
        spacers = 0
    }
    if (blocks.isNotEmpty() && spacers > 0) {
        val last = blocks.lastIndex
        blocks[last] = blocks[last].copy(trailingSpacers = spacers)
    }
    return blocks
}

private fun compileMarkdownBlock(node: ASTNode, source: String, references: ReferenceLinkHandler): ChatMarkdownBlock {
    val text = source.substring(node.startOffset, node.endOffset)
    val payload: ChatMarkdownBlockContent
    val type = when (node.type) {
        MarkdownElementTypes.CODE_FENCE -> {
            val fence = Fence.of(text)
            val pictureMarker = text.takeIf {
                it.startsWith("~~~persona-reply-images") &&
                    fence.language.removePrefix("persona-reply-images").all { suffix -> suffix == 'x' }
            }
            payload = ChatMarkdownBlockContent.Fenced(fence, pictureMarker)
            when {
                pictureMarker != null -> ChatMarkdownContentType.Pictures
                else -> when (renderedFence(fence.language)) {
                    Kind.InlineMath, Kind.DisplayMath -> ChatMarkdownContentType.Math
                    Kind.Mermaid -> ChatMarkdownContentType.Diagram
                    null -> ChatMarkdownContentType.Code
                }
            }
        }
        MarkdownElementTypes.CODE_BLOCK -> {
            payload = ChatMarkdownBlockContent.Indented(text.trimIndent())
            ChatMarkdownContentType.Code
        }
        else -> {
            val links = LinkedHashMap<String, String>()
            val layout = MarkdownBlockLayout.compile(node, links, source, references)
            payload = ChatMarkdownBlockContent.Formatted(text, layout, if (links.isEmpty()) ResolvedMarkdownLinks.Empty else ResolvedMarkdownLinks(links))
            when (node.type) {
                MarkdownElementTypes.PARAGRAPH -> ChatMarkdownContentType.Paragraph
                MarkdownElementTypes.ATX_1, MarkdownElementTypes.ATX_2, MarkdownElementTypes.ATX_3,
                MarkdownElementTypes.ATX_4, MarkdownElementTypes.ATX_5, MarkdownElementTypes.ATX_6,
                MarkdownElementTypes.SETEXT_1, MarkdownElementTypes.SETEXT_2 -> ChatMarkdownContentType.Heading
                GFMElementTypes.TABLE -> ChatMarkdownContentType.Table
                MarkdownElementTypes.BLOCK_QUOTE, GFMElementTypes.ALERT -> ChatMarkdownContentType.Quote
                MarkdownElementTypes.ORDERED_LIST, MarkdownElementTypes.UNORDERED_LIST -> ChatMarkdownContentType.List
                MarkdownTokenTypes.HORIZONTAL_RULE -> ChatMarkdownContentType.Divider
                MarkdownElementTypes.IMAGE -> ChatMarkdownContentType.Pictures
                else -> ChatMarkdownContentType.Other
            }
        }
    }
    return ChatMarkdownBlock(node.startOffset, type, payload)
}
