package persona.feature.chat

import com.mikepenz.markdown.model.parseMarkdown
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.designsystem.PersonaGfmFlavourDescriptor
import kotlin.random.Random
import com.mikepenz.markdown.model.State as MarkdownResult

/** At each prefix of each sample, the incrementally compiled blocks match the whole parse. */
class ChatMarkdownStreamTest {
    private fun parseWhole(text: String) = parseMarkdown(text, flavour = PersonaGfmFlavourDescriptor())

    @Test fun everyPrefixOfEverySampleCompilesAsAWholeParse() {
        for ((name, text) in corpus) {
            val stream = ChatMarkdownStream(::parseWhole)
            var previous: ChatMarkdownStep? = null
            for (end in 0..text.length) {
                val prefix = text.substring(0, end)
                val actual = stream.parse(prefix, streaming = true, previous = previous)
                assertEquals("$name, the first $end characters", compileWhole(prefix), actual.render.blocks)
                previous = actual
            }
        }
    }

    @Test fun aStreamCutAnywhereGoesOnToTheWholeText() {
        for ((name, text) in corpus) {
            val whole = compileWhole(text)
            for (end in cuts(text)) {
                val stream = ChatMarkdownStream(::parseWhole)
                val first = stream.parse(text.substring(0, end), streaming = true)
                assertEquals("$name after the first $end characters", whole,
                    stream.parse(text, streaming = true, previous = first).render.blocks)
            }
        }
    }

    @Test fun aLongReplyParsesOnlyItsTailWhileItStreams() {
        var whole = 0
        val stream = ChatMarkdownStream { whole++; parseWhole(it) }
        val text = reply(16_000)
        var parsed = 0L
        var previous: ChatMarkdownStep? = null
        for (end in 40..text.length step 40) {
            val step = stream.parse(text.substring(0, end), streaming = true, previous = previous)
            parsed += end - if (step.render.whole) 0 else previous!!.continuation!!.boundary
            previous = step
        }
        assertEquals(1, whole)
        // A boundary that stopped moving would make each step parse nearly all of the text again (3.2 million).
        assertTrue("$parsed characters parsed", parsed < 31_000)
    }

    @Test fun anEditOrALinkDefinitionParsesTheWholeText() {
        var whole = 0
        val stream = ChatMarkdownStream { whole++; parseWhole(it) }
        val text = reply(4_000).substringBeforeLast("## Section")
        var step = stream.parse(text, streaming = true)
        step = stream.parse(text + "more", streaming = true, previous = step)
        assertEquals(1, whole)
        step = stream.parse("## Changed" + text.substring(10) + "more", streaming = true, previous = step)
        assertEquals(2, whole)
        val defined = text + "[r]: https://example.com/r\n\n"
        step = stream.parse(defined, streaming = true, previous = step)
        val linked = defined + "[a link][r]"
        step = stream.parse(linked, streaming = true, previous = step)
        assertEquals(4, whole)
        assertEquals(compileWhole(linked), step.render.blocks)
    }

    @Test fun aLateReferenceDefinitionResolvesAnEarlierBlock() {
        val stream = ChatMarkdownStream(::parseWhole)
        val prefix = "[An earlier link][first]\n\nA second block.\n\n"
        val before = stream.parse(prefix, streaming = true)
        val defined = prefix + "[first]: https://example.com/first"
        val after = stream.parse(defined, streaming = true, previous = before)
        assertTrue(after.render.whole)
        assertEquals(compileWhole(defined), after.render.blocks)
        assertTrue(before.render.blocks.first() != after.render.blocks.first())
    }

    @Test fun standaloneCardsKeepTheirRawPayloadAndOrdinalAcrossTheStream() {
        val stream = ChatMarkdownStream(::parseWhole)
        val code = "````text\n```persona-view\nExample\n```\n````\n\n"
        val firstCard = "```persona-view\n{\"fallback\":\"A card\"}\n```\n\n"
        val prefix = code + firstCard + "A short paragraph.\n\n"
        val tail = "```persona-view\n{\"fallback\":\"https://example.com/preview\"}"
        val partial = chatMarkdown(prefix + tail)
        val first = stream.parse(partial, streaming = true)
        val full = chatMarkdown(prefix + tail + "\n```\n\nAfter the card.")
        val final = stream.parse(full, streaming = true, previous = first)

        assertEquals(listOf(0, 1), final.render.blocks.mapNotNull { it.fence?.index })
        assertEquals(listOf(true, false), first.render.blocks.mapNotNull { it.fence?.complete })
        assertEquals("{\"fallback\":\"https://example.com/preview\"}", first.render.blocks.last().fence?.raw)
        assertEquals(compileWhole(full), final.render.blocks)
    }

    companion object {
        internal fun compileWhole(source: String): List<ChatMarkdownBlock> {
            val result = parseMarkdown(source, flavour = PersonaGfmFlavourDescriptor()) as? MarkdownResult.Success
                ?: return emptyList()
            return compileChatMarkdownBlocks(result.node.children, source, result.referenceLinkHandler)
        }

        /** Where [aStreamCutAnywhereGoesOnToTheWholeText] cuts [text] (a whole parse at every cut of every text is O(n²)):
         * at each line's end and its first six places, which hold the indent and the marker that decide its block
         * (`10. `, a fence, `<!--`, `[r1]:`), and at every fifth character between. */
        fun cuts(text: String) = (0..text.length).filter { it % 5 == 0 || it - text.lastIndexOf('\n', it - 1) <= 6 || text.getOrNull(it) == '\n' }

        /** The bench's reply (ChatMarkdownBench): headings, a paragraph with links and code, a list and a fence, again. */
        fun reply(size: Int) = buildString {
            while (length < size) append("## Section\n\nSome **bold** words, `code`, a [link](https://example.com/x) and more text here.\n\n- item one\n- item two\n\n```kotlin\nval x = 1\nprintln(x)\n```\n\n")
        }.take(size)

        private val words = listOf("alpha", "beta", "gamma", "**bold**", "*em*", "_em_", "`code`", "``a ` b``", "[link](https://example.com/a)",
            "<https://example.com/b>", "https://example.com/c?q=1", "www.example.com", "me@example.com", "international", "snake_case",
            "~~gone~~", "\$x^2\$", "\\*", "&amp;", "<b>tag</b>", "[ref][r1]", "[short]", "![img](https://example.com/i.png)", "1.", "-", "#",
            "|", "*", "**open", "`open", "[open", "](x)", "<!--", "-->")

        /** A reply of about [size] characters from block kinds a reply has, at random but the same each run. */
        fun sample(seed: Int, size: Int, definitions: Boolean): String {
            val r = Random(seed)
            fun line() = (1..r.nextInt(2, 12)).joinToString(" ") { words.random(r) }
            fun lines(n: Int) = (1..n).joinToString("\n") { line() }
            val blocks = mutableListOf<() -> String>(
                { "#".repeat(r.nextInt(1, 7)) + " " + line() },
                { line() + "\n" + "=".repeat(r.nextInt(1, 6)) },
                { line() + "\n---" },
                { lines(r.nextInt(1, 4)) },
                { lines(r.nextInt(1, 3)) + "  \nhard break\\\nline" },
                { "```" + listOf("", "kotlin", "go", "json").random(r) + "\n" + lines(r.nextInt(1, 4)) + "\n```" },
                { "~~~\n" + lines(2) + "\n~~~" },
                { "````md\n```\ninner\n```\n````" },
                { "- " + line() + "\n  - " + line() + "\n    1. " + line() + "\n- " + line() + "\n\n  " + line() },
                { "1. " + line() + "\n2. " + line() + "\n   ```\n   code\n   ```\n3. " + line() },
                { "* " + line() + "\n\n* " + line() },
                { "| a | b |\n| - | :-: |\n| " + words.random(r) + " | 2 |\n| x | " + words.random(r) + " |" },
                { "$$\n\\frac{a}{b}\n$$" },
                { "> " + line() + "\n> " + line() + "\n>\n> - " + line() },
                { "> [!NOTE]\n> " + line() },
                { "<div>\n<p>" + line() + "</p>\n</div>" },
                { "<!-- a comment\n\nacross a blank line -->" },
                { "<details><summary>more</summary>\n\n" + line() + "\n\n</details>" },
                { "    indented code\n    " + line() },
                { listOf("***", "- - -", "___").random(r) },
                { "<pre>\n" + line() + "\n\n" + line() + "\n</pre>" },
            )
            if (definitions) blocks += { "[r1]: https://example.com/r1 \"title\"" }
            val gaps = listOf("\n\n", "\n\n", "\n\n", "\n", "\n\n\n", "\n  \n", "\n\t\n")
            return buildString {
                while (length < size) append(blocks.random(r)()).append(gaps.random(r))
            }
        }

        /** Markdown from the chat's tests (PathLinks, ChatLinks, ReceiptMarkdown, MathMarkdown), then generated replies. */
        val corpus: List<Pair<String, String>> = listOf(
            "path links" to "Changed `src/a.ts:12`, see src/a.ts:40 and ~/notes/ and /tmp/other/x.md.\n\n```\ncat src/a.ts\n```\n\n" +
                "[link](https://example.com/src/a.ts) <https://example.com/src/a.ts>",
            "path links, linked" to "Changed [`src/a.ts:12`](persona-path:src%2Fa.ts#L12), see [src/a.ts:40](persona-path:src%2Fa.ts#L40) and " +
                "[~/notes/](persona-path:%7E%2Fnotes%2F) and /tmp/other/x.md.\n\n```\ncat src/a.ts\n```\n\n" +
                "[link](https://example.com/src/a.ts) <https://example.com/src/a.ts>",
            "indented code" to "Caption\n\n    cat src/a.ts\n",
            "chat links" to "[site](https://example.com/a) `https://example.com/code`\n```\nhttps://example.com/fence\n```\n<https://example.com/plain>.",
            "receipt" to "## Cause\nThe hub and node are out of sync\n\n**Web changes**\n- **Bottom collapse button**：Change to `Collapse`\n  - Call `POST /api/v1/sessions/{mid}/{sid}/interrupt`\n1. Second item",
            "receipt quote" to "> See [PR](https://github.com/o/r/pull/7) and <https://example.com>, ~~old~~ *new*\n```go\nx := 1\n```\n---\n| a | b |\n| - | - |\n| 1 | 2 |",
            "math" to "Before\n```math\na^2 + b^2 = c^2\n```\nAfter\n\nThe area is ![\\pi r^2](persona-math:%5Cpi%20r%5E2), the perimeter.\n\nUse `\$x\$` to write the formula\n```\n$$\nnot math\n$$\n```\n    \$y$ indented code",
            "reply" to reply(2_400),
            // A list goes on after a blank line: "10" is a paragraph until its "." makes it the list's third item.
            "list goes on" to "1. one\n2. two\n\n10. ten\n\nafter",
            // Only a blank line settles a paragraph: "***" under it is a rule until a letter makes it emphasis in it.
            "one line feed" to "Done.\n***Note*** this line goes on the paragraph.\n\nafter",
            "single tilde ranges" to "First paragraph.\n\nRemaining ~14~16 ms gap.\n\nPatch A (-15~18 ms) + Patch B (-5~7 ms) and ~~removed~~.",
        ) + (1..4).map { "sample $it" to sample(it, 2_000 + 500 * it, definitions = false) } +
            (5..6).map { "sample $it" to sample(it, 2_000, definitions = true) }
    }
}
