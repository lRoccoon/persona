package persona.feature.chat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.domain.views.AssistantFences

class QuestionDisplayMarkdownTest {
    @Test fun ordinaryMarkdownAndCodeExamplesStayIntact() {
        val markdown = """
            #### Outline

            Review **this**, *this*, and ~~this~~.

            > Check `![example](https://example.com)` and `<b>text</b>`.

            1. Review the [reference](https://example.com/guide).
            2. Send a reply.

            ~~~~text
            ```mermaid
            ![example](https://example.com)
            <div>Example HTML</div>
            ```
            ~~~~
        """.trimIndent()
        assertEquals(markdown, questionDisplayMarkdown(markdown))
    }

    @Test fun stripsHtmlAndImagesAndKeepsDiagramsAsCode() {
        val markdown = """
            Keep <b>visible text</b> and [the guide](https://example.com/guide).

            ![inline image](https://example.com/image.png)
            ![reference image][image]

            <div>
            Hidden HTML
            </div>

            > ~~~~Mermaid theme
            > flowchart LR
            > ~~~~

            [image]: https://example.com/image.png
        """.trimIndent()
        val display = questionDisplayMarkdown(markdown)
        assertTrue(display.contains("visible text"))
        assertTrue(display.contains("[the guide](https://example.com/guide)"))
        assertTrue(display.contains("> ~~~~\n> flowchart LR\n> ~~~~"))
        assertFalse(display.contains("!["))
        assertFalse(display.contains("<b>"))
        assertFalse(display.contains("<div>"))
        assertFalse(display.contains("Hidden HTML"))
    }

    @Test fun removingInlineMarkupCannotPromoteTextToAnOpeningFence() {
        for (prefix in listOf("<i>", "![image](https://example.com/image.png)")) {
            val display = questionDisplayMarkdown(prefix + "```mermaid\nflowchart LR\n```")
            assertTrue(display.startsWith("\u2060```mermaid"))
        }
    }

    @Test fun headingsUseBodySizedEmphasis() {
        assertEquals("#### First", questionDisplayMarkdown("# First"))
        assertEquals("#### Second\n", questionDisplayMarkdown("Second\n------"))
    }

    @Test fun fencesIntroducedDuringChatPreprocessingStayInert() {
        val original = listOf("$$", "```", "```mermaid", "flowchart LR", "A --> B", "```", "$$").joinToString("\n")
        val preprocessed = chatMarkdown(original)
        assertTrue(preprocessed.startsWith("```math"))
        val display = questionDisplayMarkdown(preprocessed)
        assertTrue(display.contains("flowchart LR"))
        assertFalse(display.contains("```mermaid"))
        assertFalse(display.contains("```math"))
    }

    @Test fun fenceHintsFollowTheRenderersLanguageParsing() {
        assertEquals("```\nflowchart LR\n```", questionDisplayMarkdown("```~~~mermaid\nflowchart LR\n```"))
    }

    @Test fun anEmbeddedCardCannotSplitAnOuterCodeFenceAndActivateADiagram() {
        val markdown = """
            - ~~~~
              ```persona-view
              {"fallback":"Example only"}
              ```
              ```mermaid
              flowchart LR
              A --> B
              ```
              ~~~~
        """.trimIndent()
        assertTrue(AssistantFences.blocks(markdown).isNotEmpty())
        val display = questionDisplayMarkdown(chatMarkdown(markdown))
        assertEquals(display, chatMarkdown(display))
        assertTrue(AssistantFences.blocks(display).isEmpty())
        val render = checkNotNull(ChatMarkdownCache().firstRenderStateNow("example", display, streaming = false))
        assertFalse(render.failed)
        assertFalse(render.blocks.any { it.contentType in setOf(ChatMarkdownContentType.Card, ChatMarkdownContentType.Diagram) })
    }
}
