package persona.feature.chat

import com.mikepenz.markdown.model.State
import com.mikepenz.markdown.model.parseMarkdown
import org.intellij.markdown.ast.ASTNode
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.designsystem.PersonaGfmFlavourDescriptor

class ChatMarkdownBlockTest {
    @Test fun compiledLayoutPreservesTheRendererInputsForEachTopLevelBlock() {
        val source = """
            # A heading with `inline code`

            A **strong** word and [a reference][docs], an inline ![formula](persona-math:x), and <https://example.com/>.

            > A quote with *emphasis* and a nested list.
            >
            > - a nested item

            1. A numbered item
               - A nested item with `code`
            2. A second item

            | Left | Right |
            | ---- | ----- |
            | `code` | [docs] |

            ---

            [docs]: https://example.com/docs
        """.trimIndent()
        val parsed = parse(source)
        val blocks = compile(parsed)
        assertEquals(
            listOf(ChatMarkdownContentType.Heading, ChatMarkdownContentType.Paragraph, ChatMarkdownContentType.Quote,
                ChatMarkdownContentType.List, ChatMarkdownContentType.Table, ChatMarkdownContentType.Divider),
            blocks.map { it.contentType },
        )
        for (block in blocks) {
            val input = block.content as ChatMarkdownBlockContent.Formatted
            val original = parsed.node.children.first { it.startOffset == block.offset && it.endOffset > it.startOffset }
            assertEquals(source.substring(original.startOffset, original.endOffset), input.source)
            assertEquals(original.shape(block.offset), input.layout.rendererNode().shape(0))
        }
        val paragraph = blocks[1].content as ChatMarkdownBlockContent.Formatted
        val table = blocks[4].content as ChatMarkdownBlockContent.Formatted
        assertEquals("https://example.com/docs", paragraph.links.find("[docs]"))
        assertEquals("https://example.com/docs", table.links.find("[DOCS]"))
        paragraph.links.store("[docs]", "https://example.org/other")
        assertEquals("https://example.com/docs", paragraph.links.find("[docs]"))
    }

    @Test fun fencesCompileToTypedPayloadsAndOnlyStandaloneCardsGetAViewKey() {
        val source = """
            ````markdown
            ```persona-view
            {"fallback":"Example"}
            ```
            ````

            ```math
            x^2
            ```

            ```mermaid
            graph TD; A-->B
            ```

            ~~~persona-reply-imagesx
            3
            ~~~

            - A list with a hub-standalone fence
              ~~~Persona-View
              {"fallback":"First actual card"}
              ~~~

            ```persona-card
            {"fallback":"Legacy card"}
            ```

            ```persona-view
            {"fallback":"A streaming card","url":"https://example.com/"}
        """.trimIndent()
        val blocks = compile(parse(chatMarkdown(source)))
        assertEquals(
            listOf(ChatMarkdownContentType.Code, ChatMarkdownContentType.Math, ChatMarkdownContentType.Diagram,
                ChatMarkdownContentType.Pictures, ChatMarkdownContentType.List, ChatMarkdownContentType.Card,
                ChatMarkdownContentType.Card, ChatMarkdownContentType.Card),
            blocks.map { it.contentType },
        )
        assertTrue((blocks.first().content as ChatMarkdownBlockContent.Fenced).fence.code.contains("Example"))
        assertEquals("x^2", (blocks[1].content as ChatMarkdownBlockContent.Fenced).fence.code)
        assertEquals(listOf(0, -1, 1), blocks.mapNotNull { it.fence?.index })
        assertTrue(blocks[5].fence!!.complete)
        assertFalse(blocks.last().fence!!.complete)
        assertTrue(blocks.last().fence!!.raw.contains("\"url\":\"https://example.com/\""))
        assertNotNull((blocks[3].content as ChatMarkdownBlockContent.Fenced).pictureMarker)
    }

    @Test fun pathLinksDoNotRewriteStandaloneCardPayloads() {
        val card = "````persona-view\n{\"fallback\":\"``` uses examples/inside.md\"}\n````"
        val source = "See examples/outside.md.\n\n" + card
        val outside = "See [examples/outside.md](persona-path:examples%2Foutside.md).\n\n"
        assertEquals(listOf("examples/outside.md"), PathLinks.asked(source))
        assertEquals(outside + card, PathLinks.markdown(source, setOf("examples/inside.md", "examples/outside.md")))
    }

    private fun parse(source: String): State.Success =
        parseMarkdown(source, flavour = PersonaGfmFlavourDescriptor()) as State.Success

    private fun compile(result: State.Success): List<ChatMarkdownBlock> =
        compileChatMarkdownBlocks(result.node.children, result.content, result.referenceLinkHandler)

    private fun ASTNode.shape(base: Int): List<Any> =
        listOf(type, startOffset - base, endOffset - base, children.map { it.shape(base) })
}
