package persona.feature.chat

import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Item
import persona.core.contracts.SessionKey
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.api.StarredConversation
import persona.core.contracts.api.StarredIndex
import persona.core.contracts.api.StarredList
import persona.core.contracts.api.StarredMessagesApi
import persona.core.contracts.api.StarredReference
import persona.core.contracts.api.StarredSnapshot
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
class StarredMessageMenuTest {
    @get:Rule val rule = createComposeRule()

    private class FakeStarredApi : StarredMessagesApi {
        val stars = mutableListOf<StarredSnapshot>()
        override suspend fun index() = StarredIndex(
            refs = stars.map {
                StarredReference(it.id!!, it.machineId, it.sessionId, it.itemId, it.conversation, it.sourceFingerprint)
            },
            canWrite = true,
        )
        override suspend fun list() = StarredList(stars.toList(), canWrite = true)
        override suspend fun add(star: StarredSnapshot): StarredSnapshot {
            val saved = star.bounded().copy(id = "sm-${stars.size + 1}", starredAt = "2026-11-22T02:00:00Z")
            stars.add(0, saved)
            return saved
        }
        override suspend fun remove(id: String): StarredSnapshot? {
            val found = stars.firstOrNull { it.id == id } ?: return null
            stars.remove(found)
            return found
        }
        var fingerprint: String? = null
        override suspend fun fullItem(session: SessionKey, itemId: String) =
            Item(id = itemId, role = "assistant", kind = "text", text = "Full", sourceFingerprint = fingerprint)
    }

    @Test fun storeVerifiesSegmentedOriginalBeforeJumping() = runBlocking {
        val api = FakeStarredApi()
        val store = StarredMessagesStore(api, offered = true)
        val chat = StarredChatContext(SessionKey("m", "s"), StarredConversation.Agent, "", "")
        val proof = "segment:abc:" + "a".repeat(32)
        val item = Item("segment:abc:line3#0", role = "user", kind = "text", text = "Prompt", sourceFingerprint = proof)
        val source = checkNotNull(chat.source(item))
        store.loadIndex()
        val draft = checkNotNull(chat.draft(item, MessageTarget(item.id, "Prompt", user = true, starItem = item)))
        assertTrue(store.add(draft).isSuccess)
        store.loadIndex()
        assertEquals("sm-1", store.state.value.referenceId(source))
        api.fingerprint = proof
        assertEquals(StarredOriginal.Verified, store.verifyOriginal(source))
        api.fingerprint = "segment:abc:" + "b".repeat(32)
        assertEquals(StarredOriginal.Unavailable, store.verifyOriginal(source))
        assertNull(store.state.value.referenceId(source.copy(sourceFingerprint = api.fingerprint)))
    }

    @Test fun messageActionsIncludeStarAndUnstarOnlyWhenAvailableAndNotPending() {
        val target = MessageTarget("m1", "Hello", user = false)
        assertEquals(
            listOf(MessageAction.Copy, MessageAction.Select, MessageAction.Quote, MessageAction.Share, MessageAction.Star, MessageAction.Context),
            messageActions(target, writes = true, forward = false, extras = MessageExtras(star = false)),
        )
        assertEquals(
            listOf(MessageAction.Copy, MessageAction.Select, MessageAction.Quote, MessageAction.Share, MessageAction.Unstar, MessageAction.Context),
            messageActions(target, writes = true, forward = false, extras = MessageExtras(star = true)),
        )
        assertEquals(
            listOf(MessageAction.Copy, MessageAction.Select, MessageAction.Share),
            messageActions(target.copy(pending = DeliveryState.Queued), writes = true, forward = false, extras = MessageExtras(star = false)),
        )
    }

    @Test fun storeAndChatMarkTrackStarredMessageState() {
        val api = FakeStarredApi()
        val store = StarredMessagesStore(api, offered = true)
        runBlocking { store.loadIndex() }
        val item = Item(id = "msg-42", role = "assistant", kind = "text", text = "Important release checklist")
        val chat = StarredChatContext(
            key = SessionKey("server", "s1"),
            conversation = StarredConversation.Assistant,
            title = "Release Notes",
            speaker = "Persona",
        )
        val menu = MessageMenuState()
        val target = MessageTarget(item.id, item.text!!, user = false, starItem = item)
        var toggled: Pair<String, Boolean>? = null

        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(
                    LocalStarredMessagesStore provides store,
                    LocalStarredChatContext provides chat,
                ) {
                    val starredState by store.state.collectAsState()
                    StarredChatMark(item)
                    MessageMenuSheet(
                        menu = menu,
                        writes = true,
                        onQuote = {},
                        onEdit = {},
                        onContext = {},
                        onForward = null,
                        onNotice = {},
                        star = starredState.referenceId(chat.source(item)!!) != null,
                        onStar = { picked, starred -> toggled = picked.id to starred },
                    )
                }
            }
        }

        rule.runOnIdle { menu.open(target) }
        rule.onNodeWithText("Star").assertIsDisplayed().performClick()
        assertEquals("msg-42" to false, toggled)

        runBlocking {
            val draft = chat.draft(item, target)!!
            assertTrue(store.add(draft).isSuccess)
        }
        rule.waitForIdle()
        rule.onNodeWithTag("chat-starred-mark-msg-42").assertIsDisplayed()

        rule.runOnIdle { menu.open(target) }
        rule.onNodeWithText("Unstar").assertIsDisplayed().performClick()
        assertEquals("msg-42" to true, toggled)
    }

    @Test fun starredChatContextResolvesSettledCanonicalIdAndSkipsUnsettledDrafts() {
        val api = FakeStarredApi()
        val store = StarredMessagesStore(api, offered = true)
        val draftId = "realtime-delta:server/s1:1#0"
        val canonicalId = "segment:reply-9#0"
        val item = Item(id = draftId, role = "assistant", kind = "text", text = "Streamed checklist")
        val target = MessageTarget(item.id, item.text!!, user = false, starItem = item, canonicalId = canonicalId)

        val unsettledChat = StarredChatContext(
            key = SessionKey("server", "s1"),
            conversation = StarredConversation.Assistant,
            title = "Release Notes",
            speaker = "Persona",
        )
        assertNull(unsettledChat.source(item))

        val settledChat = unsettledChat.copy(canonicalItemIds = mapOf(draftId to canonicalId))
        assertEquals(canonicalId, settledChat.source(item)?.itemId)
        val draft = settledChat.draft(item, target)!!
        assertEquals(canonicalId, draft.itemId)

        runBlocking {
            store.loadIndex()
            assertTrue(store.add(draft).isSuccess)
        }
        assertEquals(canonicalId, api.stars.single().itemId)

        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(
                    LocalStarredMessagesStore provides store,
                    LocalStarredChatContext provides settledChat,
                ) {
                    StarredChatMark(item)
                }
            }
        }
        rule.onNodeWithTag("chat-starred-mark-$canonicalId").assertIsDisplayed()
    }
}
