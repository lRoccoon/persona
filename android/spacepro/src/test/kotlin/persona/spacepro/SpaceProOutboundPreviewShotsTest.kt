package persona.spacepro

import android.content.ComponentName
import android.graphics.Bitmap
import android.graphics.Canvas
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.ProvidableCompositionLocal
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import com.pico.spatial.ui.design.ColorScheme
import com.pico.spatial.ui.design.LocalContentColor
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Interaction
import persona.core.contracts.MessagePreview
import persona.core.contracts.MessagePreviewReply
import persona.core.domain.tasks.SessionReviewPresentation
import persona.spacepro.state.SpatialTypographyScale
import persona.spacepro.state.SpatialUiState
import persona.spacepro.ui.LocalSpatialPalette
import persona.spacepro.ui.LocalSpatialReduceMotion
import persona.spacepro.ui.LocalSpatialTypographyScale
import persona.spacepro.ui.PendingApprovalList
import persona.spacepro.ui.SpatialPalettes
import persona.spacepro.ui.rememberSpatialAnswerDrafts
import java.io.File

/**
 * Light and dark SpacePro captures of a long single-paragraph outward preview, collapsed and expanded: the visual
 * overflow shows the expand control and keeps Allow and Always disabled until expanded. Written to
 * `$PERSONA_SHOTS_DIR` (else `build/outbound-preview-shots/`) to look at; never committed.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w720dp-h1100dp-xhdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SpaceProOutboundPreviewShotsTest {
    init {
        val app = RuntimeEnvironment.getApplication()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
    }

    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    /** The PICO design library keeps its color-scheme local internal; the test theme provides the same palette. */
    @Suppress("UNCHECKED_CAST")
    private val picoColorSchemeLocal: ProvidableCompositionLocal<ColorScheme> by lazy {
        Class.forName("com.pico.spatial.ui.design.ColorSchemeKt")
            .getMethod("getLocalColorScheme")
            .invoke(null) as ProvidableCompositionLocal<ColorScheme>
    }

    private fun out(): File = File(System.getenv("PERSONA_SHOTS_DIR") ?: "build/outbound-preview-shots").also { it.mkdirs() }

    /**
     * `captureToImage` waits for a hardware redraw that the PICO spatial Compose host never delivers under Robolectric;
     * draw the same activity view hierarchy into a software bitmap instead.
     */
    private fun save(name: String) {
        rule.waitForIdle()
        rule.runOnUiThread {
            val view = rule.activity.window.decorView
            val bitmap = Bitmap.createBitmap(view.width, view.height, Bitmap.Config.ARGB_8888)
            view.draw(Canvas(bitmap))
            val background = bitmap.getPixel(1, 1)
            var other = 0
            for (y in 0 until bitmap.height step 7) {
                for (x in 0 until bitmap.width step 7) {
                    if (bitmap.getPixel(x, y) != background) other++
                }
            }
            assertTrue("$name drew nothing", other > 100)
            File(out(), "$name.png").outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
        }
    }

    @Test
    fun spaceProSingleParagraphCollapsedAndExpandedLightAndDark() {
        val paragraph = (1..8).joinToString(" ") {
            "The final release status confirms every open item is tracked and the Operations team can circulate it."
        }
        val card = Interaction(
            id = "shot-spacepro-outbound", machineId = "hub", sessionId = "session", kind = "permission",
            toolName = "mail_send", outwardWrite = true,
            summary = "Send the release status email to the Operations team",
            messagePreview = MessagePreview(
                targetName = "Operations team",
                subject = "Release status for Friday",
                mentions = listOf("Alice", "Bob"),
                senderLabel = "Persona Bot",
                attachments = listOf("release-notes.pdf"),
                replyPreview = MessagePreviewReply(sender = "Ops", text = "Please send the final status before noon."),
                body = paragraph,
                truncated = true,
                truncationReason = "preview_cap",
                originalRunes = 2600,
            ),
        )
        val state = SpatialUiState(pendingInteractions = listOf(card))
        var dark by mutableStateOf(false)
        rule.setContent {
            // The headset PicoTheme wrapper needs PICO platform classes unavailable to Robolectric; provide the
            // same palette-driven composition locals directly for the light and dark captures.
            val palette = if (dark) SpatialPalettes.Dark else SpatialPalettes.Light
            CompositionLocalProvider(
                LocalSpatialPalette provides palette,
                LocalSpatialReduceMotion provides true,
                LocalSpatialTypographyScale provides SpatialTypographyScale.Standard,
                picoColorSchemeLocal provides palette.picoColorScheme,
                LocalContentColor provides palette.primaryInk,
            ) {
                key(dark) {
                    Box(
                        Modifier.fillMaxSize()
                            .background(palette.canvasSurface),
                    ) {
                        val drafts = rememberSpatialAnswerDrafts(state)
                        PendingApprovalList(
                            state = state,
                            drafts = drafts,
                            interactions = listOf(card),
                            focusedOccurrence = SessionReviewPresentation.occurrenceKey(card),
                            onMarkPlanRead = {},
                            onResolve = { _, _, _ -> },
                        )
                    }
                }
            }
        }
        for (isDark in listOf(false, true)) {
            dark = isDark
            rule.waitForIdle()
            val theme = if (isDark) "dark" else "light"
            rule.onNodeWithTag("spacepro-outbound-subject").assertExists()
            rule.onNodeWithTag("spacepro-outbound-body").assertExists()
            rule.onNodeWithTag("spacepro-outbound-expand").assertExists()
            save("spacepro-outbound-$theme")
            rule.onNodeWithTag("spacepro-outbound-expand").performClick()
            rule.waitForIdle()
            save("spacepro-outbound-expanded-$theme")
        }
    }
}
