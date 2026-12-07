package persona.feature.chat

import android.content.ClipboardManager
import android.content.Context
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.input.key.Key
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.ExperimentalTestApi
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isRoot
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.longClick
import androidx.compose.ui.test.onFirst
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performKeyInput
import androidx.compose.ui.test.performScrollToKey
import androidx.compose.ui.test.performTouchInput
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import com.mikepenz.markdown.model.parseMarkdown
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatRepository
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.ExtensionView
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.SessionsRepository
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalViewBlocks
import persona.core.designsystem.PersonaGfmFlavourDescriptor
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.ViewBlocks
import persona.core.domain.lines.ChatLine
import java.util.concurrent.ConcurrentLinkedQueue

/** Exercise the production reader and its reverse list with a single reply larger than the old cache cutoff. */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
@OptIn(ExperimentalTestApi::class)
class LongReplyVirtualizationUiTest {
    @get:Rule val rule = createComposeRule()

    private val sessionKey = SessionKey("computer", "conversation")
    private val question = Item("question", 1, role = "user", kind = "text", text = "Show the sections.")
    private val replyId = "reply"
    private val sectionCount = 144
    private val tail = "The current reply tail."
    private val source = (0 until sectionCount).joinToString("\n\n", postfix = "\n\n$tail") { section ->
        "${sectionLabel(section)} " + "The archive contains sample notes. ".repeat(15).trimEnd()
    }
    private val cardSource = "```persona-view\n{}\n```"
    private val reply = Item(replyId, 2, role = "assistant", kind = "text", text = source)
    private var cardCompositions = 0
    private val views = ViewBlocks(parse = { _, _ -> null }, draw = {},
        block = { key, _, complete ->
            if (complete) {
                SideEffect { cardCompositions++ }
                Text("Rendered card $key")
            }
        },
        toolView = { view -> Text(view.title.orEmpty()) },
    )
    private val liveText = MutableStateFlow(source)
    private val snapshot = MutableStateFlow(ChatSnapshot(loading = false, items = listOf(question, reply)))
    private val repository = object : ChatRepository {
        override fun observe(session: SessionKey) = snapshot
        override suspend fun loadOlder(session: SessionKey) = Unit
        override suspend fun expandFold(session: SessionKey, fromSeq: Int, toSeq: Int) = emptyList<Item>()
    }
    private val sessions = object : SessionsRepository {
        override val machines = MutableStateFlow(listOf(Machine(sessionKey.machineId, "Computer", online = true)))
        override val sessions = MutableStateFlow(listOf(
            Session(sessionKey.machineId, sessionKey.sessionId, title = "Notes", status = "idle", agent = "codex"),
        ))
        override suspend fun refresh() = Unit
    }
    private val sender = object : MessageSender {
        override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
        override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) = Unit
    }
    private val interactions = object : InteractionCenter {
        override val pending = MutableStateFlow(emptyList<Interaction>())
        override suspend fun refresh() = Unit
        override suspend fun resolve(id: String, resolution: Resolution) = Unit
    }

    private val list get() = rule.onNodeWithTag("chat-message-list")

    private fun sectionLabel(index: Int) = "Archive section ${index + 1}."

    private fun replyLine(streaming: Boolean = false): String =
        ChatTimeline().lines(listOf(question, reply), live = streaming, open = emptySet())
            .lines.filterIsInstance<ChatLine.Row>().single { it.row.item?.id == replyId }.contentKey

    private fun block(index: Int, streaming: Boolean = false): String = replyBlockKey(replyLine(streaming), 0, index)

    private fun indexOf(key: String): Int =
        list.fetchSemanticsNode().config.getOrNull(SemanticsProperties.IndexForKey)?.invoke(key) ?: -1

    private fun waitForBlock(key: String) = rule.waitUntil(10_000) { indexOf(key) >= 0 }

    private fun show(style: ChatRenderStyle) {
        assertTrue(source.encodeToByteArray().size > 65_536)
        rule.setContent {
            PersonaTheme(style = AppStyle.Brief, reduceMotion = true) {
                CompositionLocalProvider(LocalViewBlocks provides views) {
                    ChatScreen(sessionKey, repository, sender, interactions, sessions, onBack = {},
                        renderStyle = style, embedded = true, showTopBar = false)
                }
            }
        }
    }

    @Test fun aColdStreamingReplyPreservesItsPlanBeforeTheFirstLiveFrame() {
        val stale = "The initial reply text."
        val parsed = ConcurrentLinkedQueue<String>()
        val cache = ChatMarkdownCache(maxCachedBytes = 1_024, parseWhole = { text ->
            parsed.add(text)
            parseMarkdown(text, flavour = PersonaGfmFlavourDescriptor())
        })
        val lines = ChatTimeline().lines(listOf(question, reply.copy(text = stale)), live = true, open = emptySet()).lines
        val line = lines.single { it.replyItem()?.id == replyId }
        val anchor = replyBlockKey(line.contentKey, 0, 72)
        val preparing = mutableStateOf(true)
        val within = "Reply in the viewport"
        val away = "Reply outside the viewport"
        val holders = mapOf(replyId to liveText)
        val streaming = setOf(replyId)
        val layout = VirtualChatReplies()
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(LocalChatMarkdownCache provides cache) {
                    val list = rememberLazyListState()
                    Text(if (preparing.value) within else away)
                    PrepareVisibleReplies(layout, list, lines, line.contentKey.takeIf { preparing.value }, holders,
                        emptyMap(), streaming, closeoutId = null) { _, _ -> false }
                }
            }
        }
        fun move(visible: Boolean) {
            rule.runOnIdle { preparing.value = visible }
            Snapshot.sendApplyNotifications()
            rule.mainClock.advanceTimeByFrame()
            rule.onNodeWithText(if (visible) within else away).assertIsDisplayed()
        }
        rule.waitUntil(10_000) { layout.body(line.contentKey) != null }
        move(visible = false)
        rule.runOnIdle {
            assertEquals(null, layout.body(line.contentKey))
            assertTrue(layout.tiles(line, selection = null, picking = false).orEmpty().any { it.key == anchor })
            assertEquals(0L, cache.cachedBytes())
            liveText.value = "$source Appended."
        }
        move(visible = true)
        rule.waitUntil(10_000) { layout.body(line.contentKey) != null }
        rule.runOnIdle {
            assertTrue(layout.tiles(line, selection = null, picking = false).orEmpty().any { it.key == anchor })
            assertEquals(listOf(source, "$source Appended."), parsed.toList())
        }
    }

    @Test fun distantReplyBlocksAreSeparateLazyRowsAndCanBeRevisitedByKey() {
        val first = block(0)
        val middle = block(72)
        val last = block(sectionCount)
        val sourceWithCard = "$source\n\n$cardSource"
        val attachedTitle = "Attached archive card"
        snapshot.value = snapshot.value.copy(items = listOf(
            question, reply.copy(text = sourceWithCard, toolViews = listOf(ExtensionView(title = attachedTitle))),
        ))
        show(ChatRenderStyle.Assistant)
        waitForBlock(first)
        val middleIndex = indexOf(middle)
        assertTrue("The reverse list has a separate item for every paragraph", indexOf(first) - indexOf(last) >= sectionCount)
        list.performScrollToKey(replyBlockKey(replyLine(), -2, 0))
        rule.onNodeWithText(attachedTitle).assertIsDisplayed()
        list.performScrollToKey(block(sectionCount + 1))
        rule.onNodeWithText("Rendered card $replyId/0").assertIsDisplayed()
        list.performScrollToKey(last)
        rule.onNodeWithText(tail).assertIsDisplayed()
        rule.onNodeWithText(sectionLabel(0), substring = true).assertDoesNotExist()

        list.performScrollToKey(first)
        rule.onNodeWithText(sectionLabel(0), substring = true).assertIsDisplayed()
        rule.onNodeWithText(tail).assertDoesNotExist()

        list.performScrollToKey(middle)
        val middleBlock = rule.onNodeWithText(sectionLabel(72), substring = true).assertIsDisplayed()
        assertEquals(middleIndex, indexOf(middle))

        // The action remains attached to the whole reply, even when opened on an interior lazy item.
        middleBlock.performTouchInput { longClick() }
        val context = ApplicationProvider.getApplicationContext<Context>()
        rule.onNodeWithText(context.getString(R.string.chat_menu_copy)).performClick()
        val clipboard = context.getSystemService(ClipboardManager::class.java)
        rule.runOnIdle { assertEquals(sourceWithCard, clipboard.primaryClip?.getItemAt(0)?.text?.toString()) }

        rule.runOnIdle { clipboard.clearPrimaryClip() }
        // Pick a visible block other than the scroll target. The key used by the reverse list may be different.
        list.performScrollToKey(block(73))
        middleBlock.assertIsDisplayed().performTouchInput { longClick() }
        rule.onNodeWithText(context.getString(R.string.chat_menu_select)).performClick()
        rule.mainClock.advanceTimeBy(300)
        middleBlock.assertIsDisplayed()
        rule.onAllNodes(isRoot()).onFirst().performKeyInput {
            keyDown(Key.CtrlLeft)
            keyDown(Key.C)
            keyUp(Key.C)
            keyUp(Key.CtrlLeft)
        }
        rule.runOnIdle {
            val selected = clipboard.primaryClip?.getItemAt(0)?.text?.toString().orEmpty()
            assertTrue("Selection includes the first block above the viewport", selected.startsWith(sectionLabel(0)))
            assertTrue("Selection includes the tail below the viewport", selected.endsWith(tail))
            assertEquals(sectionCount, Regex("Archive section [0-9]+\\.").findAll(selected).count())
        }
    }

    @Test fun liveTailUpdatesKeepTheReaderAtTheSameSettledBlock() {
        val prefix = source.removeSuffix(tail) + "$cardSource\n\n"
        liveText.value = prefix + tail
        snapshot.value = snapshot.value.copy(
            streamingItemIds = setOf(replyId), liveText = mapOf(replyId to liveText),
        )
        val nearTail = block(sectionCount - 1, streaming = true)
        val liveTail = block(sectionCount + 1, streaming = true)
        show(ChatRenderStyle.Agent)
        waitForBlock(liveTail)
        list.performScrollToKey(liveTail)
        rule.onNodeWithText(tail).assertIsDisplayed()
        rule.onNodeWithText("Rendered card $replyId/0").assertIsDisplayed()
        val settled = rule.onNodeWithText(sectionLabel(sectionCount - 1), substring = true).assertIsDisplayed()
        val before = settled.fetchSemanticsNode()
        val initialCardCompositions = rule.runOnIdle { cardCompositions }
        val nearTailIndex = indexOf(nearTail)
        val finalTail = "$tail Final."
        rule.runOnIdle {
            liveText.value = "$prefix$tail First update."
            liveText.value = "$prefix$tail Second update."
            liveText.value = prefix + finalTail
        }
        val updated = hasText(finalTail)
        rule.waitUntil(10_000) { rule.onAllNodes(updated).fetchSemanticsNodes().isNotEmpty() }
        rule.onNode(updated).assertIsDisplayed()
        val after = settled.fetchSemanticsNode()
        assertEquals(before.id, after.id)
        assertEquals(before.boundsInRoot, after.boundsInRoot)
        assertEquals(nearTailIndex, indexOf(nearTail))
        rule.runOnIdle { assertEquals(initialCardCompositions, cardCompositions) }

        val completedTail = "$finalTail Done."
        rule.runOnIdle {
            snapshot.value = ChatSnapshot(
                loading = false,
                items = listOf(question, reply.copy(text = prefix + completedTail)),
            )
        }
        rule.waitUntil(10_000) { rule.onAllNodes(hasText(completedTail)).fetchSemanticsNodes().isNotEmpty() }
        assertEquals(before.id, settled.fetchSemanticsNode().id)
        assertEquals(nearTailIndex, indexOf(nearTail))
    }
}
