package persona.feature.settings

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.graphics.compositeOver
import androidx.compose.ui.graphics.toArgb
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.api.VisualAnswersDensity
import persona.core.designsystem.AppStyle
import persona.core.designsystem.AssistantVisualSettings
import persona.core.designsystem.LocalAssistantVisualSettings
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import java.io.File
import kotlin.math.abs
import kotlin.math.roundToInt

/**
 * Verifies that [AssistantFallback] and compact visual card summaries render inside a standalone card container
 * (`JGroupItem(..., separate = true)`) with distinct surface fill, rounded corners, and horizontal inner padding
 * across Brief, Glass, and Board in both light and dark themes.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "zh-w400dp-h1200dp-mdpi")
class AssistantFallbackSurfaceTest {
    @get:Rule val rule = createComposeRule()

    private val looks = AppStyle.entries.flatMap { style -> listOf(false, true).map { dark -> style to dark } }

    private fun repoFile(relativePath: String): String =
        generateSequence(File(System.getProperty("persona.repo.root") ?: System.getProperty("user.dir")).absoluteFile) { it.parentFile }
            .map { File(it, relativePath) }
            .first { it.exists() }
            .readText()

    private fun assertColorClose(label: String, expected: Int, actual: Int, tolerance: Int = 2) {
        val er = android.graphics.Color.red(expected)
        val eg = android.graphics.Color.green(expected)
        val eb = android.graphics.Color.blue(expected)
        val ar = android.graphics.Color.red(actual)
        val ag = android.graphics.Color.green(actual)
        val ab = android.graphics.Color.blue(actual)
        assertTrue(
            "$label expected=#${Integer.toHexString(expected)} actual=#${Integer.toHexString(actual)}",
            abs(er - ar) <= tolerance && abs(eg - ag) <= tolerance && abs(eb - ab) <= tolerance,
        )
    }

    @Test fun assistantFallbackRendersSeparateCardSurfaceAndPaddingAcrossStylesAndThemes() {
        var style by mutableStateOf(AppStyle.Brief)
        var dark by mutableStateOf(false)
        var paletteBg = Color.Unspecified
        var paletteSurface = Color.Unspecified
        val fallbackText = "Structured view unavailable; showing plain summary."

        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                paletteBg = PersonaTheme.palette.background
                paletteSurface = PersonaTheme.palette.surface
                Box(
                    Modifier
                        .testTag("scene")
                        .width(320.dp)
                        .background(PersonaTheme.palette.background)
                        .padding(Tokens.Space.l),
                ) {
                    AssistantFallback(fallbackText, Modifier.testTag("card"))
                }
            }
        }

        for ((s, d) in looks) {
            style = s
            dark = d
            rule.waitForIdle()
            val key = "${s.name.lowercase()}-${if (d) "dark" else "light"}"
            val expectedBg = paletteBg.toArgb()
            val expectedSurface = paletteSurface.compositeOver(paletteBg).toArgb()
            assertNotEquals("$key surface must differ from background", expectedBg, expectedSurface)

            rule.onNodeWithText(fallbackText).assertIsDisplayed()
            val sceneNode = rule.onNodeWithTag("scene").fetchSemanticsNode()
            val cardNode = rule.onNodeWithTag("card").fetchSemanticsNode()
            val textNode = rule.onNodeWithText(fallbackText).fetchSemanticsNode()

            val horizontalInsetStart = textNode.boundsInRoot.left - cardNode.boundsInRoot.left
            val horizontalInsetEnd = cardNode.boundsInRoot.right - textNode.boundsInRoot.right
            assertTrue("$key start padding must be >= 15dp (was $horizontalInsetStart)", horizontalInsetStart >= 15f)
            assertTrue("$key end padding must be >= 15dp (was $horizontalInsetEnd)", horizontalInsetEnd >= 15f)

            val bitmap = rule.onNodeWithTag("scene").captureToImage().asAndroidBitmap()
            val cardLeft = (cardNode.boundsInRoot.left - sceneNode.boundsInRoot.left).roundToInt()
            val cardTop = (cardNode.boundsInRoot.top - sceneNode.boundsInRoot.top).roundToInt()
            val cardMidY = ((cardNode.boundsInRoot.top + cardNode.boundsInRoot.bottom) / 2f - sceneNode.boundsInRoot.top).roundToInt()

            // Outer margin uses page background.
            assertColorClose("$key outer background", expectedBg, bitmap.getPixel(2, cardMidY))
            // Rounded card top-left corner remains background outside the curve.
            assertColorClose("$key rounded corner clip", expectedBg, bitmap.getPixel(cardLeft, cardTop))
            // Interior horizontal padding lane renders the card surface fill, distinct from page background.
            val interiorPixel = bitmap.getPixel(cardLeft + 6, cardMidY)
            assertColorClose("$key card surface fill", expectedSurface, interiorPixel)
            assertNotEquals("$key interior must contrast with background", expectedBg, interiorPixel)
        }
    }

    @Test fun assistantFallbackShowsPlaceholderCardInBriefLightAndDark() {
        var dark by mutableStateOf(false)
        var paletteBg = Color.Unspecified
        var paletteSurface = Color.Unspecified

        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Brief) {
                paletteBg = PersonaTheme.palette.background
                paletteSurface = PersonaTheme.palette.surface
                Box(
                    Modifier
                        .testTag("placeholder-scene")
                        .width(320.dp)
                        .background(PersonaTheme.palette.background)
                        .padding(Tokens.Space.l),
                ) {
                    AssistantFallback(null, Modifier.testTag("placeholder-card"))
                }
            }
        }

        for (d in listOf(false, true)) {
            dark = d
            rule.waitForIdle()
            val key = if (d) "dark" else "light"
            val expectedBg = paletteBg.toArgb()
            val expectedSurface = paletteSurface.compositeOver(paletteBg).toArgb()

            val sceneNode = rule.onNodeWithTag("placeholder-scene").fetchSemanticsNode()
            val cardNode = rule.onNodeWithTag("placeholder-card").fetchSemanticsNode()
            val bitmap = rule.onNodeWithTag("placeholder-scene").captureToImage().asAndroidBitmap()
            val cardLeft = (cardNode.boundsInRoot.left - sceneNode.boundsInRoot.left).roundToInt()
            val cardMidY = ((cardNode.boundsInRoot.top + cardNode.boundsInRoot.bottom) / 2f - sceneNode.boundsInRoot.top).roundToInt()

            val interiorPixel = bitmap.getPixel(cardLeft + 6, cardMidY)
            assertColorClose("placeholder-$key surface", expectedSurface, interiorPixel)
            assertNotEquals("placeholder-$key contrasts with background", expectedBg, interiorPixel)
        }
    }

    @Test fun briefFallbacksForStreamingBrokenJsonAndTextOnlyAllRenderSurfaceCards() {
        val validCard = repoFile("schema/extension/examples/assistant/decision.json")
        val brokenJson = """{"fallback":"Broken view fallback text","sections":"not-an-array"}"""
        val streamingJson = """{"fallback":"Streaming view fallback text","sections":[{"items":[{"type":"te"""
        var dark by mutableStateOf(false)
        var paletteBg = Color.Unspecified
        var paletteSurface = Color.Unspecified

        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Brief) {
                paletteBg = PersonaTheme.palette.background
                paletteSurface = PersonaTheme.palette.surface
                Column(
                    Modifier
                        .testTag("paths-scene")
                        .width(320.dp)
                        .background(PersonaTheme.palette.background)
                        .padding(Tokens.Space.l),
                ) {
                    AssistantBlock("b/0", brokenJson, complete = true, modifier = Modifier.testTag("broken"))
                    AssistantBlock("s/0", streamingJson, complete = false, modifier = Modifier.testTag("stream"))
                    CompositionLocalProvider(
                        LocalAssistantVisualSettings provides AssistantVisualSettings(density = VisualAnswersDensity.TextOnly),
                    ) {
                        AssistantBlock("t/0", validCard, complete = true, modifier = Modifier.testTag("textonly"))
                    }
                }
            }
        }

        for (d in listOf(false, true)) {
            dark = d
            rule.waitForIdle()
            val key = if (d) "dark" else "light"
            val expectedBg = paletteBg.toArgb()
            val expectedSurface = paletteSurface.compositeOver(paletteBg).toArgb()
            val sceneNode = rule.onNodeWithTag("paths-scene").fetchSemanticsNode()
            val bitmap = rule.onNodeWithTag("paths-scene").captureToImage().asAndroidBitmap()

            rule.onNodeWithText("Broken view fallback text").assertIsDisplayed()
            rule.onNodeWithText("Streaming view fallback text").assertIsDisplayed()

            for (tag in listOf("broken", "stream", "textonly")) {
                val cardNode = rule.onNodeWithTag(tag).fetchSemanticsNode()
                val cardLeft = (cardNode.boundsInRoot.left - sceneNode.boundsInRoot.left).roundToInt()
                val cardMidY = ((cardNode.boundsInRoot.top + cardNode.boundsInRoot.bottom) / 2f - sceneNode.boundsInRoot.top).roundToInt()
                val interiorPixel = bitmap.getPixel(cardLeft + 6, cardMidY)
                assertColorClose("$tag-$key surface", expectedSurface, interiorPixel)
                assertNotEquals("$tag-$key must not blend into background", expectedBg, interiorPixel)
            }
        }
    }

    @Test fun compactVisualCardSummaryRendersSeparateSurfaceAndPaddingAcrossStylesAndThemes() {
        val matrixRaw = repoFile("schema/extension/examples/View.v14-matrix-grid.json")
        var style by mutableStateOf(AppStyle.Brief)
        var dark by mutableStateOf(false)
        var paletteBg = Color.Unspecified
        var paletteSurface = Color.Unspecified

        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                paletteBg = PersonaTheme.palette.background
                paletteSurface = PersonaTheme.palette.surface
                Box(
                    Modifier
                        .testTag("compact-scene")
                        .width(320.dp)
                        .background(PersonaTheme.palette.background)
                        .padding(Tokens.Space.l),
                ) {
                    CompositionLocalProvider(
                        LocalAssistantVisualSettings provides AssistantVisualSettings(density = VisualAnswersDensity.Compact),
                    ) {
                        AssistantBlock("compact/0", matrixRaw, complete = true, modifier = Modifier.testTag("compact-card"))
                    }
                }
            }
        }

        for ((s, d) in looks) {
            style = s
            dark = d
            rule.waitForIdle()
            val key = "${s.name.lowercase()}-${if (d) "dark" else "light"}"
            val expectedBg = paletteBg.toArgb()
            val expectedSurface = paletteSurface.compositeOver(paletteBg).toArgb()

            val sceneNode = rule.onNodeWithTag("compact-scene").fetchSemanticsNode()
            val cardNode = rule.onNodeWithTag("compact-card").fetchSemanticsNode()
            val fallbackNode = rule.onNodeWithText(
                "2x2 tiled matrix layout showing tile [0,0]..[1,1] with local tile size slider and reset button.",
            ).fetchSemanticsNode()
            val horizontalInsetStart = fallbackNode.boundsInRoot.left - cardNode.boundsInRoot.left
            assertTrue("compact-$key start padding must be >= 15dp (was $horizontalInsetStart)", horizontalInsetStart >= 15f)

            val bitmap = rule.onNodeWithTag("compact-scene").captureToImage().asAndroidBitmap()
            val cardLeft = (cardNode.boundsInRoot.left - sceneNode.boundsInRoot.left).roundToInt()
            val cardTop = (cardNode.boundsInRoot.top - sceneNode.boundsInRoot.top).roundToInt()
            val cardMidY = ((cardNode.boundsInRoot.top + cardNode.boundsInRoot.bottom) / 2f - sceneNode.boundsInRoot.top).roundToInt()

            assertColorClose("compact-$key corner clip", expectedBg, bitmap.getPixel(cardLeft, cardTop))
            val interiorPixel = bitmap.getPixel(cardLeft + 6, cardMidY)
            assertColorClose("compact-$key surface fill", expectedSurface, interiorPixel)
            assertNotEquals("compact-$key contrasts with background", expectedBg, interiorPixel)
        }
    }

    @Test fun compactVisualCardSummaryExpandsInBrief() {
        val matrixRaw = repoFile("schema/extension/examples/View.v14-matrix-grid.json")
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Brief) {
                Box(Modifier.width(320.dp).background(PersonaTheme.palette.background).padding(Tokens.Space.l)) {
                    CompositionLocalProvider(
                        LocalAssistantVisualSettings provides AssistantVisualSettings(density = VisualAnswersDensity.Compact),
                    ) {
                        AssistantBlock("compact-expand/0", matrixRaw, complete = true)
                    }
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithText("展开").assertIsDisplayed().performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Reset Tile").assertIsDisplayed()
    }
}
