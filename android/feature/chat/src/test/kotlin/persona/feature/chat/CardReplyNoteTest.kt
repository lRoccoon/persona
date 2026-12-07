package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Item
import persona.core.contracts.api.DeliveryState
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.ChatRow
import persona.core.domain.lines.LineItem
import java.io.File

/**
 * Plan B card answers (docs/assistant/assistant-views.md "Card replies in the chat"): where each sits against its card,
 * the quiet line under the card, the one-line receipt elsewhere, opening to the whole text and values, the way back to
 * the card, and the bubbles that stay (one still in the outbox, an ordinary message), on Glass, Brief and Board, light
 * and dark. PNGs in `build/card-reply-shots/` (or `-Dpersona.shots=<dir>`).
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1400dp-xhdpi")
class CardReplyNoteTest {
    @get:Rule val rule = createComposeRule()

    private fun tag(view: String, action: String, values: Map<String, String> = emptyMap()) =
        "\n<persona-action view=\"$view\" action=\"$action\">{\"values\":{" +
            values.entries.joinToString(",") { "\"${it.key}\":\"${it.value}\"" } + "}}</persona-action>"
    private val form = "Book it\nDate: 2026-12-24\nGuests: 3" + tag("a1/0", "submit", mapOf("date" to "2026-12-24", "guests" to "3"))
    private val choice = "Choose B: dedupe the queue" + tag("a3/0", "choose-b")
    private fun item(id: String, role: String, text: String) = Item(id, role = role, kind = "text", text = text, ts = "2026-12-07T10:00:00Z")
    private fun row(id: String, type: String, text: String) =
        ChatLine.Row(ChatRow(type, LineItem(item(id, if (type == "user") "user" else "assistant", text))))
    private val card = "Pick one:\n\n```persona-view\n{}\n```"

    @Test fun placesEachCardAnswerAgainstItsCard() {
        val lines = listOf(row("u0", "user", "Plan dinner"), row("a1", "reply", card), row("u2", "user", form))
        assertEquals(CardReplyPlace(attached = true, cardLine = "a1"), cardReplyPlaces(lines)["u2"])
        // other words in between: a receipt that still goes back to the card
        val later = lines + listOf(row("a3", "reply", "Done."), row("u4", "user", form))
        assertEquals(CardReplyPlace(attached = false, cardLine = "a1"), cardReplyPlaces(later)["u4"])
        // the card's page not loaded
        assertEquals(CardReplyPlace(attached = false, cardLine = null), cardReplyPlaces(listOf(row("u2", "user", form)))["u2"])
        // a streamed reply keyed by its transcript id
        val streamed = listOf(row("live-1", "reply", card), row("u2", "user", form))
        assertEquals(true, cardReplyPlaces(streamed) { if (it == "live-1") "a1" else it }["u2"]?.attached)
        // ordinary messages, even one that mentions the tag mid-text, are not card answers
        val plain = listOf(row("a1", "reply", card), row("u2", "user", "see <persona-action view=\"a1/0\" action=\"x\">{}</persona-action> here\nok"))
        assertTrue(cardReplyPlaces(plain).isEmpty())
        assertEquals("item#0", cardItemOf("item#0/2"))
        assertEquals("Book it · 2026-12-24 · 3", cardReplySummary("Book it\nDate: x", mapOf("d" to "2026-12-24", "g" to "3")))
        assertEquals("Choose B", cardReplySummary("Choose B", emptyMap()))
    }

    @Test fun attachedLineOpensToTheWholeTextAndValues() {
        rule.setContent { Scene(AppStyle.Glass, false, mapOf("u2" to CardReplyPlace(true, "a1"))) { MergedUserBubble(listOf(item("u2", "user", form))) } }
        rule.onNodeWithTag("card-reply-attached").assertIsDisplayed()
        rule.onNodeWithText("Chosen · Show full text").assertIsDisplayed()
        assertTrue(rule.onAllNodesWithTag("card-reply-detail").fetchSemanticsNodes().isEmpty())
        rule.onNodeWithTag("card-reply-attached").performClick()
        rule.onNodeWithText("Chosen · Hide").assertIsDisplayed()
        rule.onNodeWithTag("card-reply-detail").assertIsDisplayed()
        rule.onNodeWithTag("card-reply-values").assertIsDisplayed()
        rule.onNodeWithText("Guests: 3", substring = true).assertIsDisplayed()
        rule.onNodeWithTag("card-reply-attached").performClick()
        rule.waitForIdle()
        assertTrue(rule.onAllNodesWithTag("card-reply-detail").fetchSemanticsNodes().isEmpty())
    }

    @Test fun receiptNamesTheChoiceAndGoesBackToTheCard() {
        var jumped: String? = null
        rule.setContent {
            Scene(AppStyle.Brief, false, mapOf("u2" to CardReplyPlace(false, "a1")), jump = { jumped = it }) { MergedUserBubble(listOf(item("u2", "user", form))) }
        }
        rule.onNodeWithTag("card-reply-receipt").assertIsDisplayed()
        rule.onNodeWithText("Answered on a card").assertIsDisplayed()
        rule.onNodeWithText("· Book it · 2026-12-24 · 3").assertIsDisplayed()
        rule.onNodeWithTag("card-reply-jump").performClick()
        assertEquals("a1", jumped)
        rule.onNodeWithTag("card-reply-receipt").performClick()
        rule.onNodeWithTag("card-reply-detail").assertIsDisplayed()
    }

    @Test fun noJumpWithoutTheCardAndAttachmentsMakeAReceipt() {
        rule.setContent {
            Scene(AppStyle.Board, false, mapOf("u2" to CardReplyPlace(false, null)), jump = {}) {
                MergedUserBubble(listOf(item("u2", "user", form)))
            }
        }
        rule.onNodeWithTag("card-reply-receipt").assertIsDisplayed()
        assertTrue(rule.onAllNodesWithTag("card-reply-jump").fetchSemanticsNodes().isEmpty())
    }

    @Test fun outboxAndOrdinaryMessagesKeepTheirBubble() {
        rule.setContent {
            Scene(AppStyle.Glass, false, mapOf("u2" to CardReplyPlace(true, "a1"), "u3" to CardReplyPlace(true, "a1"))) {
                MergedUserBubble(listOf(item("u2", "user", form)), pending = DeliveryState.Rejected, faded = true)
                MergedUserBubble(listOf(item("u3", "user", "Just a normal message")))
            }
        }
        assertTrue(rule.onAllNodesWithTag("card-reply-attached").fetchSemanticsNodes().isEmpty())
        assertTrue(rule.onAllNodesWithTag("card-reply-receipt").fetchSemanticsNodes().isEmpty())
        rule.onNodeWithText("Book it", substring = true).assertIsDisplayed()
        rule.onNodeWithText("From a card").assertIsDisplayed()
        rule.onNodeWithText("Just a normal message").assertIsDisplayed()
    }

    @Config(qualifiers = "zh-w400dp-h1400dp-xhdpi")
    @Test fun drawsInEveryStyleLightAndDark() {
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        val places = mapOf("u2" to CardReplyPlace(true, "a1"), "u4" to CardReplyPlace(false, "a3"), "u5" to CardReplyPlace(true, "a1"))
        rule.setContent {
            Scene(style, dark, places, jump = {}) {
                FakeCard("A card the assistant drew")
                MergedUserBubble(listOf(item("u2", "user", form)))
                MergedUserBubble(listOf(item("u4", "user", choice)))
                FakeCard("Another card, answered")
                MergedUserBubble(listOf(item("u5", "user", form)))
                MergedUserBubble(listOf(item("u6", "user", "这是一条普通消息，不受影响")))
            }
        }
        // open the last one: the expanded state in every shot
        rule.onAllNodesWithTag("card-reply-attached")[1].performClick()
        for (s in AppStyle.entries) for (d in listOf(false, true)) {
            style = s; dark = d
            rule.waitForIdle()
            val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
            File(out(), "card-reply-${s.name.lowercase()}-${if (d) "dark" else "light"}.png").outputStream()
                .use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
        }
    }

    private fun out(): File = File(System.getProperty("persona.shots") ?: "build/card-reply-shots").also { it.mkdirs() }

    @androidx.compose.runtime.Composable
    private fun FakeCard(title: String) {
        Column(Modifier.fillMaxWidth().border(Tokens.Size.hairline, PersonaTheme.palette.line, RoundedCornerShape(Tokens.Radius.card))
            .padding(Tokens.Space.m)) {
            Text(title, style = PersonaTheme.type.body, color = PersonaTheme.palette.ink)
        }
    }

    @androidx.compose.runtime.Composable
    private fun Scene(style: AppStyle, dark: Boolean, places: Map<String, CardReplyPlace>, jump: ((String) -> Unit)? = null,
        content: @androidx.compose.runtime.Composable () -> Unit) {
        PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
            CompositionLocalProvider(LocalCardReplyPlaces provides places, LocalCardReplyJump provides jump?.let { go -> { line, _ -> go(line) } }) {
                Column(Modifier.testTag("shot").width(400.dp).background(PersonaTheme.palette.background).padding(Tokens.Space.l),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) { content() }
            }
        }
    }
}
