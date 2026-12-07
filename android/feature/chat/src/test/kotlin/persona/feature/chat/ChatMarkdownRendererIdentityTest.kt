package persona.feature.chat

import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotSame
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test

class ChatMarkdownRendererIdentityTest {
    @Test fun aStreamKeepsTheSettledBlockAndUpdatesOnlyItsTail() = runBlocking {
        val cache = ChatMarkdownCache()
        val id = "reply/identity"
        val settled = "A **settled** paragraph.\n\n"
        val initialText = settled + "The tail"
        val appendedText = initialText + " keeps growing"
        val initial = cache.parseRenderState(id, initialText, streaming = true)
        val appended = cache.parseRenderState(id, appendedText, streaming = true)

        assertTrue(initial.whole)
        assertFalse(appended.whole)
        assertSame(initial.blocks.first(), appended.blocks.first())
        assertNotSame(initial.blocks.last(), appended.blocks.last())

        val final = cache.parseRenderState(id, appendedText, streaming = false)
        assertTrue(final.whole)
        assertSame(appended.blocks.first(), final.blocks.first())
        assertSame(appended.blocks.last(), final.blocks.last())
        assertSame(final, cache.cachedRenderState(id, appendedText))
    }

    @Test fun anEditRebuildsOnlyTheBlocksThatChanged() = runBlocking {
        val cache = ChatMarkdownCache()
        val id = "reply/edit"
        val initial = cache.parseRenderState(id, "A first paragraph.\n\nThe tail.", streaming = true)
        val edited = cache.parseRenderState(id, "A fixed paragraph.\n\nThe tail.", streaming = true)
        assertTrue(edited.whole)
        assertNotSame(initial.blocks.first(), edited.blocks.first())
        assertSame(initial.blocks.last(), edited.blocks.last())
    }
}
