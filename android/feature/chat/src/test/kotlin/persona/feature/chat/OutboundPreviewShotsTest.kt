package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Interaction
import persona.core.contracts.MessagePreview
import persona.core.contracts.MessagePreviewReply
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.OutboundDraftHash
import java.io.File

/**
 * Light and dark phone captures of an outward permission card carrying both `message_preview` (target, subject,
 * mentions, sender, attachments, reply, truncation) and `editable_text`: the preview body renders once with its
 * expand control and the editable section keeps the Edit text control. Written to `$PERSONA_SHOTS_DIR` (else
 * `build/outbound-preview-shots/`) to look at; never committed.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h850dp-xhdpi")
class OutboundPreviewShotsTest {
    @get:Rule val rule = createComposeRule()

    private fun out(): File = File(System.getenv("PERSONA_SHOTS_DIR") ?: "build/outbound-preview-shots").also { it.mkdirs() }

    private fun save(name: String) {
        rule.waitForIdle()
        val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
        val background = bitmap.getPixel(1, 1)
        var other = 0
        for (y in 0 until bitmap.height step 7) for (x in 0 until bitmap.width step 7) if (bitmap.getPixel(x, y) != background) other++
        assertTrue("$name drew nothing", other > 100)
        File(out(), "$name.png").outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
    }

    @Test
    fun phoneOutboundPreviewLightAndDark() {
        val editable = (1..8).joinToString("\n") { "Edited message line $it" }
        val card = Interaction(
            id = "shot-outbound", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "mail_send", outwardWrite = true,
            summary = "Send the release status email to the Operations team",
            editableText = editable,
            draftSha256 = OutboundDraftHash.sha256Hex(editable),
            messagePreview = MessagePreview(
                targetName = "Operations team",
                subject = "Release status for Friday",
                mentions = listOf("Alice", "Bob"),
                senderLabel = "Persona Bot",
                attachments = listOf("release-notes.pdf"),
                replyPreview = MessagePreviewReply(sender = "Ops", text = "Please send the final status before noon."),
                body = "Server preview body",
                truncated = true,
                truncationReason = "preview_cap",
                originalRunes = 1200,
            ),
        )
        var dark by mutableStateOf(false)
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true) {
                key(dark) {
                    Column(
                        Modifier.testTag("shot").width(400.dp)
                            .background(PersonaTheme.palette.background)
                            .padding(Tokens.Space.l),
                    ) {
                        InteractionForm(
                            interaction = card,
                            machine = null,
                            draft = AnswerDraft(),
                            update = {},
                            busy = false,
                            uncertain = false,
                            full = true,
                            onAnswer = { _, _, _ -> },
                            onTerminal = null,
                            onExpand = {},
                        )
                    }
                }
            }
        }
        for (isDark in listOf(false, true)) {
            dark = isDark
            rule.waitForIdle()
            val theme = if (isDark) "dark" else "light"
            rule.onNodeWithTag("outbound-preview-subject").assertExists()
            rule.onNodeWithTag("outbound-preview-body").assertExists()
            rule.onNodeWithTag("outbound-preview-expand").assertExists()
            save("phone-outbound-$theme")
            rule.onNodeWithTag("outbound-preview-expand").performClick()
            rule.waitForIdle()
            save("phone-outbound-expanded-$theme")
        }
    }
}
