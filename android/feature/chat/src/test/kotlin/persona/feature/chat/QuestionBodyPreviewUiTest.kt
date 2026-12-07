package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsNotDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.getBoundsInRoot
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.height
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.Question
import persona.core.contracts.QuestionOption
import persona.core.contracts.Resolution
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalViewBlocks
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.ViewBlocks
import persona.core.domain.answer.AnswerDraft
import java.io.File

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-mdpi", application = QuestionTestApplication::class)
class QuestionBodyPreviewUiTest {
    @get:Rule val rule = createComposeRule()

    @Test fun activeCardExpandsAndKeepsOptionsReachableAcrossAppearances() {
        val answers = mutableListOf<Resolution>()
        val card = card()
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        var fontScale by mutableStateOf(1f)
        rule.setContent {
            val density = LocalDensity.current.density
            CompositionLocalProvider(LocalDensity provides Density(density, fontScale)) {
                PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                    key(style, dark, fontScale) {
                        Column(Modifier.width(400.dp).background(PersonaTheme.palette.background)
                            .padding(Tokens.Space.m).testTag("question-preview-shot")) {
                            InteractionPanel(listOf(card), null, 640.dp, null, emptySet(),
                                { _, resolution -> answers += resolution }, null, {})
                        }
                    }
                }
            }
        }
        for (chosenStyle in AppStyle.entries) for (night in listOf(false, true)) for (scale in listOf(1f, 2f)) {
            style = chosenStyle
            dark = night
            fontScale = scale
            val name = "${chosenStyle.key}-${if (night) "dark" else "light"}-${scale.toInt()}x"
            val preview = rule.onNodeWithTag("question-body-preview")
            val tail = rule.onNodeWithText(LastParagraph)
            val evidence = rule.onNodeWithText(Evidence)
            val option = rule.onNodeWithText("1. Approve")
            val lastOption = rule.onNodeWithText("2. Suggest changes")
            val showFull = rule.onNodeWithText("Show full")
            val showLess = rule.onNodeWithText("Show less")

            rule.onNode(hasText("Approve this outline?") and hasAnyAncestor(hasTestTag("interaction-card-body")))
                .assertIsDisplayed()
            rule.onNodeWithText(Headline).assertDoesNotExist()
            assertTrue(preview.getBoundsInRoot().height <= Tokens.Size.box150)
            assertEquals("Collapsed", showFull.fetchSemanticsNode().config[SemanticsProperties.StateDescription])
            assertTrue(showFull.getBoundsInRoot().height >= Tokens.MinTouch.android)
            tail.assertIsNotDisplayed()
            option.performScrollTo().assertIsDisplayed()
            assertTrue(preview.getBoundsInRoot().bottom <= evidence.getBoundsInRoot().top)
            assertTrue(evidence.getBoundsInRoot().bottom <= option.getBoundsInRoot().top)
            lastOption.performScrollTo().assertIsDisplayed()
            save("collapsed-$name")

            showFull.performScrollTo()
            val before = showFull.getBoundsInRoot().top
            showFull.performClick()
            showLess.assertIsDisplayed()
            assertEquals(before, showLess.getBoundsInRoot().top)
            assertEquals("Expanded", showLess.fetchSemanticsNode().config[SemanticsProperties.StateDescription])
            assertTrue(preview.getBoundsInRoot().height > Tokens.Size.box150)
            save("expanded-$name")
            tail.performScrollTo().assertIsDisplayed()
            option.performScrollTo().assertIsDisplayed()
            lastOption.performScrollTo().assertIsDisplayed()
            if (scale == 2f) save("expanded-options-$name")
            showLess.performScrollTo().performClick()
            showFull.assertIsDisplayed()
            tail.assertIsNotDisplayed()
            option.performScrollTo().performClick()
            rule.runOnIdle { assertEquals(mapOf(Headline to "Approve"), answers.removeAt(0).answers) }
        }
    }

    @Test fun readOnlyCardShowsMarkdownAndLiteralBodiesWithoutActivatingEmbeddedCards() {
        val rich = card().questions!!.single().copy(body = """
            **Draft** for the workshop.

            ```persona-view
            {"fallback":"Embedded example"}
            ```

            ```mermaid
            flowchart LR
            ```

            <div>
            Hidden HTML
            </div>
        """.trimIndent() + "\n\n" + Quote + "\n\n" + Body)
        val plain = Question("Next question?", body = "**Literal text**", bodyFormat = "unknown")
        val blank = Question("Last question?", body = " \n ", bodyFormat = "markdown")
        val card = card().copy(questions = listOf(rich, plain, blank))
        val blocks = ViewBlocks(parse = { _, _ -> null }, draw = {},
            block = { _, _, _ -> Text("Live card control") },
            picture = { _, _, _, _ -> Text("Picture card renderer") })
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(LocalViewBlocks provides blocks) {
                    InteractionForm(card, null, AnswerDraft(), {}, busy = false, uncertain = false, full = true,
                        onAnswer = { _, _, _ -> error("A read-only question cannot answer") }, onTerminal = null,
                        onExpand = {}, readOnly = true)
                }
            }
        }
        rule.onNodeWithText("Approve this outline?").assertIsDisplayed()
        rule.onNodeWithText("Show full").performClick()
        rule.onNodeWithText("Draft for the workshop.").assertIsDisplayed()
        rule.onNodeWithText("flowchart LR").performScrollTo().assertIsDisplayed()
        rule.onNodeWithText(QuoteEnd).performScrollTo().assertIsDisplayed()
        rule.onNodeWithText("Live card control").assertDoesNotExist()
        rule.onNodeWithText("Picture card renderer").assertDoesNotExist()
        rule.onNodeWithText("Hidden HTML", substring = true).assertDoesNotExist()
        rule.onNodeWithTag("rendered-mermaid").assertDoesNotExist()
        rule.onNodeWithText("Copy").assertDoesNotExist()
        rule.onNodeWithText("Approve").performScrollTo().assertIsDisplayed()
        rule.onNodeWithText("**Literal text**").performScrollTo().assertIsDisplayed()
        rule.onNodeWithText("Last question?").performScrollTo().assertIsDisplayed()
        assertEquals(2, rule.onAllNodes(hasTestTag("question-body-preview")).fetchSemanticsNodes().size)
        rule.onNodeWithText("Show less").performScrollTo().performClick()
        rule.onNodeWithText(LastParagraph).assertIsNotDisplayed()
    }

    private fun save(name: String) {
        val directory = System.getenv("PERSONA_QUESTION_PREVIEW_SHOTS")?.let(::File) ?: return
        directory.mkdirs()
        val bitmap = rule.onNodeWithTag("question-preview-shot").captureToImage().asAndroidBitmap()
        File(directory, "$name.png").outputStream().use { assertTrue(bitmap.compress(Bitmap.CompressFormat.PNG, 100, it)) }
    }

    private fun card() = Interaction(
        id = "question-preview", kind = "question", format = "markdown",
        questions = listOf(Question(Headline, options = listOf(QuestionOption("Approve"), QuestionOption("Suggest changes")),
            body = Body, bodyFormat = " markdown ")),
        contextView = JsonCodec.parseToJsonElement("""{"fallback":"$Evidence"}"""),
    )

    private companion object {
        const val Headline = "Approve **this outline**?"
        const val Evidence = "The room is available on Saturday."
        const val LastParagraph = "Send the revised outline to the group."
        const val QuoteEnd = "End of the quoted notes."
        val Quote = ((1..8).map { "> Workshop note $it." } + "> $QuoteEnd").joinToString("\n>\n")
        val Body = listOf("**Goal:** Help new volunteers get started.",
            "Welcome the group and introduce each activity.",
            "Walk through a sample task with a partner.",
            "Let everyone choose a short task to try.",
            "Ask what would help on their first day.",
            "Share the notes with anyone who could not attend.",
            LastParagraph).joinToString("\n\n")
    }
}
