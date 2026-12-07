package persona.feature.chat

import com.mikepenz.markdown.model.parseMarkdown
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.delay
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.intellij.markdown.ast.ASTNode
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.SessionPathStat
import persona.core.contracts.api.SessionPathStats
import persona.core.designsystem.PersonaGfmFlavourDescriptor
import java.util.concurrent.CountDownLatch
import java.util.concurrent.atomic.AtomicInteger
import java.lang.reflect.Modifier
import java.util.Collections
import java.util.IdentityHashMap

class ChatMarkdownCacheTest {
    private val parses = AtomicInteger()
    private val started = CompletableDeferred<Unit>()
    private val release = CountDownLatch(1)

    /** A cache whose parses count, and wait for [release] when [held]. */
    private fun cache(
        held: Boolean = false,
        maxCachedBytes: Long = ChatMarkdownCache.MAX_CACHED_BYTES,
    ) = ChatMarkdownCache(
        parseWhole = { markdown ->
            parses.incrementAndGet()
            started.complete(Unit)
            if (held) release.await()
            parseMarkdown(markdown, flavour = PersonaGfmFlavourDescriptor())
        },
        maxCachedBytes = maxCachedBytes,
    )

    @Test fun aRowAndThePrewarmAskingAtOnceShareOneParse() = runBlocking {
        val cache = cache(held = true)
        val first = async(Dispatchers.Default) { cache.parse("a1#0/0", "## Hello") }
        started.await()
        // Undispatched: it has asked, and waits, before the parse is let go.
        val second = async(start = CoroutineStart.UNDISPATCHED) { cache.parse("a1#0/0", "## Hello") }
        release.countDown()
        assertSame(first.await(), second.await())
        assertEquals(1, parses.get())
        assertSame(first.await(), cache.cachedRenderState("a1#0/0", "## Hello"))
    }

    @Test fun anInlineFirstFrameAndBackgroundPrewarmAlsoShareOneParse() = runBlocking {
        val cache = cache(held = true)
        val first = async(Dispatchers.Default) { cache.firstRenderStateNow("first", "# Hello") }
        started.await()
        val prewarm = async(start = CoroutineStart.UNDISPATCHED) { cache.parse("first", "# Hello") }
        release.countDown()
        assertSame(first.await(), prewarm.await())
        assertEquals(1, parses.get())
    }

    @Test fun aCallerThatLeavesDoesNotCancelTheParseForTheOthers() = runBlocking {
        val cache = cache(held = true)
        val leaving = async(Dispatchers.Default) { cache.parse("a1#0/0", "## Hello") }
        started.await()
        leaving.cancel()
        val staying = async(start = CoroutineStart.UNDISPATCHED) { cache.parse("a1#0/0", "## Hello") }
        release.countDown()
        assertFalse(staying.await().failed)
        assertEquals(1, parses.get())
        assertTrue(leaving.isCancelled)
        assertSame(staying.await(), cache.cachedRenderState("a1#0/0", "## Hello"))
    }

    @Test fun anIdKeepsOnlyItsLatestText() = runBlocking {
        val cache = cache()
        val first = cache.parse("a1#0/0", "one")
        assertSame(first, cache.parse("a1#0/0", "one"))
        cache.parse("a1#0/0", "two")
        assertNull(cache.cachedRenderState("a1#0/0", "one"))
        assertNotNull(cache.cachedRenderState("a1#0/0", "two"))
        assertEquals(2, parses.get())
    }

    @Test fun thePrewarmedRepliesStayWarmWithOtherTextsParsedBetween() = runBlocking {
        val cache = cache()
        val replies = (0 until 80).map { "a$it#0/0" to "## Reply $it\n\nwith **words**" }
        // A plan, a recap or thinking parsed between two prewarms (1, then 40 more).
        for ((round, others) in listOf(1, 40).withIndex()) {
            cache.keep(replies.map { it.first })
            replies.forEach { (id, text) -> cache.parse(id, text) }
            repeat(others) { cache.parse("other$round/$it", "text $it") }
            val before = parses.get()
            replies.forEach { (id, text) -> cache.parse(id, text) }
            assertEquals("misses after $others other texts", before, parses.get())
        }
        // The other texts keep to their budget, the least recently used going first.
        assertNull(cache.cachedRenderState("other1/7", "text 7"))
        assertNotNull(cache.cachedRenderState("other1/8", "text 8"))
        // Replies the prewarm no longer asks for go the same way.
        cache.keep(emptyList())
        repeat(ChatMarkdownCache.OTHERS) { cache.parse("more/$it", "more $it") }
        assertNull(cache.cachedRenderState(replies.last().first, replies.last().second))
        assertNotNull(cache.cachedRenderState("more/0", "more 0"))
    }

    @Test fun theRowFindsThePrewarmsParseOfItsLinkedPaths() = runBlocking {
        val cache = cache()
        val presence = PathPresence(this, { paths -> SessionPathStats(paths.map { SessionPathStat(it, "file") }) })
        val text = "Changed `src/a.ts:12`, see src/a.ts:40."
        presence.ask(PathLinks.asked(text))
        withTimeout(10_000) { while (!presence.linkable("src/a.ts")) delay(5) }
        val warmed = MarkdownText("a1#0/0", text)
        cache.parse(warmed.key, warmed.source(presence))
        // What ChatMarkdownBody parses the row as.
        val source = PathLinks.markdown(text, PathLinks.asked(text).filterTo(LinkedHashSet(), presence::linkable))
        assertNotEquals(text, source)
        assertNotNull(cache.cachedRenderState("a1#0/0", source)) // its first frame draws Markdown
        cache.parse("a1#0/0", source, streaming = false)
        cache.parse(warmed.key, warmed.source(presence)) // the next prewarm
        cache.parse("a1#0/0", source, streaming = false)
        assertEquals(1, parses.get())
        assertEquals(text, warmed.source(null)) // a page that opens no paths
    }

    @Test fun aStreamingReplyParsesItsTailAndWholeOnceItEnds() = runBlocking {
        val cache = cache()
        val text = ChatMarkdownStreamTest.reply(8_000) + "see https://example.com/x?q=1 and \$x^2\$ done"
        for (end in 40..text.length step 40) {
            val prefix = text.substring(0, end)
            val parsed = cache.parse("a1#0/0", prefix, streaming = true)
            assertEquals("the first $end characters", ChatMarkdownStreamTest.compileWhole(chatMarkdown(prefix)), parsed.blocks)
        }
        cache.parse("a1#0/0", text, streaming = true)
        cache.parse("a1#0/0", text) // the page's prewarm goes with the row
        assertEquals(1, parses.get())
        val final = cache.parse("a1#0/0", text, streaming = false)
        assertEquals(2, parses.get())
        assertEquals(ChatMarkdownStreamTest.compileWhole(chatMarkdown(text)), final.blocks)
        assertSame(final, cache.parse("a1#0/0", text))
        assertSame(final, cache.parse("a1#0/0", text, streaming = false))
        assertEquals(2, parses.get())
    }

    @Test fun aNewShortReplyParsesInPlaceForItsFirstFrame() = runBlocking {
        val cache = cache()
        val first = cache.firstRenderStateNow("a2#0/0", "# What", streaming = true)
        assertNotNull("a short new reply draws Markdown from its first frame", first)
        assertFalse(first!!.failed)
        assertEquals(1, parses.get())
        // The row's background parse of the same text finds it, and the next delta parses as before.
        assertSame(first, cache.parse("a2#0/0", "# What", streaming = true))
        assertEquals(1, parses.get())
        assertFalse(cache.parse("a2#0/0", "# What crypto", streaming = true).failed)
        // Only a reply with no parse yet, and only a short one, parses on the caller's thread.
        assertNull(cache.firstRenderStateNow("a2#0/0", "# What crypto problem", streaming = true))
        assertNull(cache.firstRenderStateNow("a3#0/0", "x".repeat(ChatMarkdownCache.FIRST_PARSE_INLINE_MAX + 1)))
    }

    @Test fun aReplyLargerThan64KiBStillKeepsItsCompiledBlocks() = runBlocking {
        val cache = cache()
        val text = ChatMarkdownStreamTest.reply(96 * 1024)
        val initial = cache.parse("long", text)
        assertTrue(initial.blocks.size > 100)
        assertTrue(cache.cachedBytes() in 1L..ChatMarkdownCache.MAX_CACHED_BYTES)
        assertSame(initial, cache.cachedRenderState("long", text))
        assertFalse("Compiled replies must not retain parser nodes", containsParserNode(initial))
        assertSame(initial.blocks.first(), cache.parse("long", text).blocks.first())
        assertEquals(1, parses.get())
    }

    @Test fun anEntryLargerThanTheEntireByteBudgetDoesNotEvictUsefulEntries() = runBlocking {
        val cache = cache(maxCachedBytes = 4_096)
        val short = cache.parse("short", "Hello")
        val text = ChatMarkdownStreamTest.reply(96 * 1024)
        assertFalse(cache.parse("long", text).failed)
        assertNull(cache.cachedRenderState("long", text))
        assertSame(short, cache.cachedRenderState("short", "Hello"))
        assertTrue(cache.cachedBytes() <= 4_096)
    }

    @Test fun compiledBlockWeightEvictsLeastRecentlyUsedPrewarmedEntries() = runBlocking {
        val light = "A paragraph with words."
        val heavier = "# Heading\n\nA paragraph with **words**."
        val probe = cache()
        probe.parse("a", light)
        val lightWeight = probe.cachedBytes()
        probe.parse("b", heavier)
        val pairWeight = probe.cachedBytes()
        val cache = cache(maxCachedBytes = pairWeight + lightWeight - 1)
        cache.keep(listOf("a", "b", "c"))
        cache.parse("a", light)
        cache.parse("b", heavier)
        cache.cachedRenderState("a", light)
        cache.parse("c", light)
        assertNull(cache.cachedRenderState("b", heavier))
        assertNotNull(cache.cachedRenderState("a", light))
        assertNotNull(cache.cachedRenderState("c", light))
        assertEquals(lightWeight * 2, cache.cachedBytes())
    }

    @Test fun historicalPrewarmDoesNotEvictTheNewestReply() = runBlocking {
        val recent = "The reply at the bottom."
        val history = ChatMarkdownStreamTest.reply(4_096)
        val probe = cache()
        probe.parse("recent", recent)
        probe.parse("history", history)
        val cache = cache(maxCachedBytes = probe.cachedBytes() - 1)

        assertTrue(cache.prewarm("recent", recent, streaming = false))
        assertFalse(cache.prewarm("history", history, streaming = false, preserveRecent = true))
        assertNotNull(cache.cachedRenderState("recent", recent))
        assertNull(cache.cachedRenderState("history", history))

        // Visiting the historical reply is an ordinary read with the full LRU budget.
        val visible = cache.parse("history", history)
        assertSame(visible, cache.cachedRenderState("history", history))
        assertNull(cache.cachedRenderState("recent", recent))
    }

    @Test fun anOlderJobCannotReplaceANewerSource() = runBlocking {
        val slow = CompletableDeferred<Unit>()
        val resumeSlow = CountDownLatch(1)
        val cache = ChatMarkdownCache(parseWhole = { markdown ->
            if (markdown == "Old content") {
                slow.complete(Unit)
                resumeSlow.await()
            }
            parseMarkdown(markdown, flavour = PersonaGfmFlavourDescriptor())
        })
        val old = async { cache.parse("reply", "Old content", streaming = true) }
        slow.await()
        try {
            val newer = cache.parse("reply", "New content", streaming = false)
            resumeSlow.countDown()
            assertFalse(old.await().failed)
            assertSame(newer, cache.cachedRenderState("reply", "New content"))
            assertNull(cache.cachedRenderState("reply", "Old content"))
        } finally {
            resumeSlow.countDown()
        }
    }
    @Test fun oldStructuralPrewarmCannotReplaceTheVisibleStreamsContinuation() = runBlocking {
        val old = "An earlier paragraph.\n\nThe tail"
        val newer = "A corrected paragraph.\n\nThe tail keeps growing"
        val started = CompletableDeferred<Unit>()
        val resume = CountDownLatch(1)
        val cache = ChatMarkdownCache(parseWhole = { markdown ->
            if (markdown == newer) {
                started.complete(Unit)
                resume.await()
            }
            parseMarkdown(markdown, flavour = PersonaGfmFlavourDescriptor())
        })
        cache.prewarm("reply", old, streaming = true)
        val visible = async { cache.parse("reply", newer, streaming = true) }
        try {
            withTimeout(10_000) { started.await() }
            cache.prewarm("reply", old, streaming = true)
            resume.countDown()
            val updated = visible.await()
            cache.prewarm("reply", old, streaming = true)
            assertSame(updated, cache.cachedRenderState("reply", newer))
            val next = cache.parse("reply", "$newer again", streaming = true)
            assertSame(updated.blocks.first(), next.blocks.first())
        } finally {
            resume.countDown()
        }
    }

    private fun containsParserNode(root: Any): Boolean {
        val seen = Collections.newSetFromMap(IdentityHashMap<Any, Boolean>())
        fun visit(value: Any?): Boolean {
            if (value == null || !seen.add(value)) return false
            return when (value) {
                is ASTNode -> true
                is Iterable<*> -> value.any(::visit)
                is Map<*, *> -> value.entries.any { visit(it.key) || visit(it.value) }
                is Array<*> -> value.any(::visit)
                else -> value.javaClass.name.startsWith("persona.") && value.javaClass.declaredFields
                    .filterNot { Modifier.isStatic(it.modifiers) }
                    .any { field ->
                        field.isAccessible = true
                        visit(field.get(value))
                    }
            }
        }
        return visit(root)
    }

}
