package persona.core.designsystem

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.*
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h800dp-xhdpi")
class MessageReactionsTest {
    @get:Rule val rule = createComposeRule()

    @Test fun catalogAndPickerInBothThemes() {
        val catalog = ReactionCatalog(RuntimeEnvironment.getApplication().assets)
        assertEquals(7, catalog.quick.size)
        assertEquals(15, catalog.all.size)
        assertEquals(reactionNames.keys, catalog.icons.keys)
        var dark by mutableStateOf(false)
        var choice: String? = null
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Glass) {
                Column(Modifier.fillMaxWidth().background(PersonaTheme.palette.background)
                    .padding(Tokens.Space.s).testTag("reactions"), verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                    MessageReactionStrip("heart", null, false) { choice = null }
                    MessageReactionStrip("get", "clap", false, null)
                    MessageReactionPicker("done") { choice = it }
                }
            }
        }
        rule.waitUntil(10000) { rule.onAllNodesWithContentDescription("All reactions").fetchSemanticsNodes().isNotEmpty() }
        val badge = rule.onNodeWithContentDescription("You · Heart")
        badge.assertWidthIsAtLeast(Tokens.MinTouch.android).assertHeightIsAtLeast(Tokens.MinTouch.android)
        fun capture(stage: String) {
            for (mode in listOf(false, true)) {
                dark = mode
                rule.waitForIdle()
                rule.onNodeWithContentDescription("Persona · Applause").assertIsDisplayed()
                System.getenv("PERSONA_SHOTS_DIR")?.let { dir ->
                    val image = rule.onNodeWithTag("reactions").captureToImage().asAndroidBitmap()
                    File(dir, "reactions$stage-${if (mode) "dark" else "light"}.png").outputStream().use {
                        image.compress(Bitmap.CompressFormat.PNG, 100, it)
                    }
                }
            }
        }
        capture("-quick")
        rule.onNodeWithContentDescription("Like").performClick()
        assertEquals("thumbs_up", choice)
        rule.onNodeWithContentDescription("You · Heart").performClick()
        assertEquals(null, choice)
        rule.onNodeWithContentDescription("All reactions").performClick()
        rule.onNodeWithContentDescription("Thanks").performClick()
        assertEquals("thanks", choice)
        capture("")
    }
}
