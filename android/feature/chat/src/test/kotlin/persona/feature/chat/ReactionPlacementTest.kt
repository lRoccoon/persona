package persona.feature.chat

import androidx.compose.foundation.layout.Column
import androidx.compose.runtime.*
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.*
import persona.core.contracts.api.*
import persona.core.contracts.api.MessageReaction
import persona.core.contracts.generated.*
import persona.core.designsystem.LocalLargeWindowInput
import persona.core.designsystem.PersonaTheme
import persona.core.moduleapi.UIPlacementFormFactor

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w800dp-h980dp-xhdpi")
class ReactionPlacementTest {
    @get:Rule val rule = createComposeRule()

    private val hello = Hello(features = listOf("message_reactions"))
    private val connection = object : HubConnection {
        override val state = MutableStateFlow(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
        override val currentHello = MutableStateFlow<SocketHello?>(SocketHello(1, hello))
        override fun send(message: JsonObject) = true
        override fun reconnect() = Unit
    }

    private fun layout(choice: UIPlacementVisibility): UIPlacementEditorState {
        val entry = UIPlacementEntry(MessageFooterAction.React.id, UIPlacementBinding(hosts = listOf("android")), choice)
        val baseline = listOf(UIPlacementBucket(UIPlacementScope("global"), MessageFooterAction.region.id, entries = listOf(entry)))
        return UIPlacementEditorState(
            UIPlacementSnapshot(UIPlacementLayout(baseline = baseline), UIPlacementRecommendation(baseline = baseline)),
            UIPlacementAccess.Ready,
        )
    }

    private var reads = 0
    private fun service(): ReactionService {
        val api = object : MessageReactionsApi {
            override suspend fun read(cursor: String?): ReactionPage {
                reads++
                return ReactionPage("h", reads.toLong(), true, listOf(MessageReaction("i", "assistant", "get", 1)))
            }
            override suspend fun write(change: ReactionChange, remove: Boolean): ReactionReceipt = error("Unexpected write")
        }
        val cache = object : ReactionCache {
            override suspend fun read(): ReactionPage? = null
            override suspend fun replace(page: ReactionPage) = Unit
            override suspend fun clear(history: String?) = Unit
        }
        return ReactionService(connection, "hub", { key, manager ->
            assertEquals(SessionKey("m", "s"), key)
            assertEquals("work", manager)
            api
        }, { _, _ -> cache })
    }

    @Test fun onlyAnAcceptedLayoutKeepsReadOnlyReactionsAcrossDisconnect() {
        val service = service()
        var state by mutableStateOf(layout(UIPlacementVisibility.Hidden))
        var history by mutableStateOf("h")
        var chat: ChatReactions? = null
        rule.setContent {
            val current = rememberChatReactions(service, SessionKey("m~g12345678", "s"), history, "work",
                AssistantManagerChoice.Choice(hubId = "hub"), true, ConversationShell(state, UIPlacementFormFactor.Compact)) { fail() }
            SideEffect { chat = current }
        }
        rule.runOnIdle {
            assertNull(chat)
            assertEquals(0, reads)
            state = layout(UIPlacementVisibility.More)
        }
        rule.runOnIdle { assertEquals(1L, chat?.store?.completeRevision) }
        rule.runOnIdle {
            assertTrue(chat!!.writable)
            connection.events.tryEmit(MessageReactionsEvent("m", "s", "h", 2))
            connection.events.tryEmit(MessageReactionsEvent("m", "s", "h", 2, "other"))
        }
        rule.runOnIdle {
            assertEquals(1, reads)
            connection.events.tryEmit(MessageReactionsEvent("m", "s", "h", 2, "work"))
        }
        rule.runOnIdle { assertEquals(2L, chat?.store?.completeRevision) }
        rule.runOnIdle {
            connection.currentHello.value = null
            state = UIPlacementEditorState()
        }
        rule.runOnIdle {
            assertFalse(chat!!.writable)
            assertEquals("get", chat!!.store.state.value.rows["i" to "assistant"]?.key)
            history = "next"
        }
        rule.runOnIdle { assertNull(chat) }
    }

    @Test fun segmentedTranscriptItemSupportsBothStarsAndReactions() {
        val context = StarredChatContext(SessionKey("m", "s"), StarredConversation.Assistant, "", "")
        val proof = "a".repeat(32)
        val item = Item("segment:abc:line10#0", role = "user", kind = "text", sourceFingerprint = "segment:abc:$proof")
        val source = StarredSource("m", "s", item.id, StarredConversation.Assistant, item.sourceFingerprint)
        assertEquals(source, context.source(item))
        assertEquals(source, context.reactionSource(item))

        val bare = item.copy(sourceFingerprint = proof)
        assertNull(context.source(bare))
        assertNull(context.source(item.copy(sourceFingerprint = "segment:xyz:$proof")))
        assertNull(context.source(item.copy(sourceFingerprint = null)))
        assertNull(context.reactionSource(bare))
        assertNull(context.reactionSource(item.copy(sourceFingerprint = "segment:xyz:$proof")))
    }

    @Test fun readOnlyConnectionsShowRowsWithoutMutationsAndDefaultManagerAcceptsUnstampedEvents() {
        connection.currentHello.value = SocketHello(1, hello.copy(readOnly = true))
        val service = service()
        var state by mutableStateOf(layout(UIPlacementVisibility.Pinned).copy(access = UIPlacementAccess.ReadOnly))
        var chat: ChatReactions? = null
        rule.setContent {
            val current = rememberChatReactions(service, SessionKey("m", "s"), "h", "work",
                AssistantManagerChoice.Choice(hubId = "hub", defaultId = "work"), true,
                ConversationShell(state, UIPlacementFormFactor.Compact)) { fail() }
            SideEffect { chat = current }
        }
        rule.runOnIdle {
            assertFalse(chat!!.writable)
            assertEquals("get", chat!!.store.state.value.rows["i" to "assistant"]?.key)
            connection.events.tryEmit(MessageReactionsEvent("m", "s", "h", 2))
        }
        rule.runOnIdle {
            assertEquals(2, reads)
            state = layout(UIPlacementVisibility.Hidden).copy(access = UIPlacementAccess.ReadOnly)
        }
        rule.runOnIdle {
            assertNull(chat)
            state = UIPlacementEditorState(access = UIPlacementAccess.ReadOnly)
        }
        rule.runOnIdle {
            assertEquals(3, reads)
            assertFalse(chat!!.writable)
        }
    }

    @Test fun summarySurvivesSelectionAndPinnedPickerIsSeparateFromMoreAndPointerMenu() {
        val service = service()
        val key = SessionKey("m", "s")
        val menu = MessageMenuState()
        val item = Item("i", role = "assistant", kind = "text", text = "Hello")
        val target = MessageTarget("i", "Hello", false, starItem = item)
        var card by mutableStateOf(false)
        val shell = ConversationShell(layout(UIPlacementVisibility.Pinned), UIPlacementFormFactor.Regular)
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                val current = rememberChatReactions(service, key, "h", "work",
                    AssistantManagerChoice.Choice(hubId = "hub"), true, shell) { fail() }
                CompositionLocalProvider(
                    LocalConversationShell provides shell,
                    LocalMessageReactions provides current,
                    LocalLargeWindowInput provides true,
                    LocalStarredChatContext provides StarredChatContext(key, StarredConversation.Assistant, "", ""),
                    LocalChatRowActions provides ChatRowActions(
                        key, { it.text.orEmpty() }, openPath = null, photos = null, pictures = { emptyList() },
                        openImages = { _, _ -> }, menu = menu, retryLineId = null, onRetry = {},
                    ),
                ) {
                    Column {
                        ReplyActionFooter(item, if (card) target.copy(text = "") else target, false, null)
                        MessageMenuSheet(menu, writes = true, onQuote = {}, onEdit = {}, onContext = {},
                            onNotice = {}, onForward = null)
                    }
                }
            }
        }
        val label = "Persona · Got it"
        rule.waitForIdle()
        rule.waitUntil(10000) { rule.onAllNodesWithContentDescription(label).fetchSemanticsNodes().isNotEmpty() }
        rule.runOnIdle { menu.forwardPick.start(target) }
        rule.onNodeWithContentDescription(label).assertIsDisplayed()
        rule.onNodeWithTag("reply-action-bar-i").assertDoesNotExist()
        rule.runOnIdle { menu.forwardPick.end(); menu.select(target) }
        rule.onNodeWithContentDescription(label).assertIsDisplayed()
        rule.runOnIdle { menu.endSelection(); card = true }
        rule.onNodeWithContentDescription(label).assertIsDisplayed()
        rule.runOnIdle { card = false }
        rule.onNodeWithTag("reply-action-i-react").performClick()
        rule.onNodeWithContentDescription("All reactions").assertIsDisplayed()
        rule.runOnIdle { assertTrue(menu.reactionsOnly); menu.close() }
        rule.onNodeWithTag("reply-action-i-more").performClick()
        rule.onNodeWithContentDescription("All reactions").assertDoesNotExist()
        rule.runOnIdle { menu.openAt(target, Offset(40f, 40f)) }
        rule.onNode(isPopup()).assertExists()
        rule.onNodeWithContentDescription("All reactions").assertIsDisplayed().performClick()
        rule.onNodeWithContentDescription("Thanks").assertIsDisplayed()
    }
}
