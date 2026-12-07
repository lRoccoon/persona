package persona.feature.chat

import org.junit.Assert.assertEquals
import org.junit.Test

class ChatMarkdownPreprocessorTest {
    private val done = "Settled **text** with https://example.com and \$x+y\$.\n\n"

    @Test
    fun safeAppendScansOnlyAfterTheSettledBoundary() {
        val scans = mutableListOf<Pair<String, Int>>()
        val preprocessor = ChatMarkdownPreprocessor(onScan = { text, from -> scans.add(text to from) })

        assertEquals(chatMarkdown(done), preprocessor.rewrite(done))
        val appended = done + "Streaming **tail** with https://example.com/live."
        assertEquals(chatMarkdown(appended), preprocessor.rewrite(appended))
        assertEquals(listOf(done to 0, appended to done.length), scans)
    }

    @Test
    fun protectedContentFallsBackToTheWholeText() {
        listOf("```kotlin\nval x = 1\n```", "[link](https://example.com)", "\$\$\nx+y\n\$\$").forEach { suffix ->
            val scans = mutableListOf<Pair<String, Int>>()
            val preprocessor = ChatMarkdownPreprocessor(onScan = { text, from -> scans.add(text to from) })
            preprocessor.rewrite(done)

            val text = done + suffix
            assertEquals(suffix, chatMarkdown(text), preprocessor.rewrite(text))
            assertEquals(suffix, listOf(done to 0, text to 0), scans)
        }
    }

    @Test
    fun settledBlankLineSeparatorsSurviveTheSwitchToWholePreprocessing() {
        val preprocessor = ChatMarkdownPreprocessor()
        val source = "A finished paragraph.\n  \nNext paragraph.\n\n"
        val withFence = source + "```kotlin\nval x = 1\n```"
        assertEquals(chatMarkdown(source), preprocessor.rewrite(source))
        assertEquals(chatMarkdown(withFence), preprocessor.rewrite(withFence))
    }

    @Test
    fun nonAppendEditRebuildsTheBoundaryForTheNextAppend() {
        val scans = mutableListOf<Pair<String, Int>>()
        val preprocessor = ChatMarkdownPreprocessor(onScan = { text, from -> scans.add(text to from) })

        assertEquals(chatMarkdown(done), preprocessor.rewrite(done))
        val streaming = done + "Live tail."
        assertEquals(chatMarkdown(streaming), preprocessor.rewrite(streaming))
        val editedDone = done.replace("Settled", "Resettled")
        val edited = editedDone + "Live tail."
        assertEquals(chatMarkdown(edited), preprocessor.rewrite(edited))
        val appended = edited + " More."
        assertEquals(chatMarkdown(appended), preprocessor.rewrite(appended))
        assertEquals(listOf(done to 0, streaming to done.length, edited to 0, appended to editedDone.length), scans)
    }

    @Test fun aTrailingUrlCannotBeExtendedByAReusedPrefix() {
        val prefix = "```text\ncode\n```\nSee https://ex"
        val preprocessor = ChatMarkdownPreprocessor()
        assertEquals(chatMarkdown(prefix), preprocessor.rewrite(prefix))

        val full = prefix + "ample.com"
        assertEquals(chatMarkdown(full), preprocessor.rewrite(full))
    }

    @Test fun everyAppendSplitMatchesAWholeRewrite() {
        val samples = listOf(
            "```kotlin\nval url = \"https://example.com\"\n```\n\nSee https://example.com/docs for details.",
            "Before [docs](https://example.com) and `https://example.com` after.",
            "Inline `code` and <https://example.com> plus https://example.org/path?x=1&y=2.",
            "Math \$x+y\$ and \\[ z \\] plus https://example.net.",
            "An entity &amp; and https://example.com/path.",
            "\$\$x\$\$ \nstreaming after a display formula on the same line",
        )
        for (sample in samples) {
            for (split in 1 until sample.length) {
                val preprocessor = ChatMarkdownPreprocessor()
                preprocessor.rewrite(sample.substring(0, split))
                val full = sample
                assertEquals("split at $split of ${sample.length}: ${sample.take(split)}",
                    chatMarkdown(full), preprocessor.rewrite(full))
            }
        }
    }

    @Test fun wholeFallbackReusesPrefixOnlyForSuffixesThatCannotChangeMarkdownScanning() {
        val scans = mutableListOf<Pair<String, Int>>()
        val preprocessor = ChatMarkdownPreprocessor { text, from -> scans.add(text to from) }
        val code = "```kotlin\nval x = 1\n```"
        val prefix = done + code + "\n"
        val first = preprocessor.rewrite(prefix)
        val fullScans = scans.count { it.second == 0 }

        val plainSuffix = "more words"
        assertEquals(first + plainSuffix, preprocessor.rewrite(prefix + plainSuffix))
        assertEquals(fullScans, scans.count { it.second == 0 })

        val structuralSuffix = "\n)"
        val whole = prefix + plainSuffix + structuralSuffix
        assertEquals(chatMarkdown(whole), preprocessor.rewrite(whole))
        assertEquals(fullScans + 1, scans.count { it.second == 0 })
    }
}
