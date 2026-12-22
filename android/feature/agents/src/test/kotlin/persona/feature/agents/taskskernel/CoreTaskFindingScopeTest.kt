package persona.feature.agents.taskskernel

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.text.TextLayoutResult
import androidx.compose.ui.unit.Density
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.TodoAsk
import persona.core.contracts.generated.TodoAskAnswer
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoExecutionPermission
import persona.core.designsystem.PersonaTheme

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w320dp-h640dp-xhdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class CoreTaskFindingScopeTest {
    @get:Rule val rule = createComposeRule()

    private val ids = List(30) { "finding-${it.toString().padStart(40, '0')}" }
    private val label = "Review this option carefully ".repeat(8).trim()
    private val notice = "Findings: ${ids.joinToString()}"
    private val option = TodoDecisionOption(
        label = label, dropsFindings = ids, findingDropNotice = notice,
        executionPermission = TodoExecutionPermission(mode = "auto", source = "agent", revision = "r1"),
    )
    private val ask = TodoAsk(
        outcome = "decide", askedAt = "2026-12-20T09:00:00Z", headline = "Choose an option",
        question = "Review the list\n\n$notice", options = listOf(TodoDecisionOption(label = "Keep"), option),
    )

    private fun assertWrapped(text: String, lines: Int) {
        val node = rule.onNodeWithText(text, useUnmergedTree = true)
        val layouts = mutableListOf<TextLayoutResult>()
        assertTrue(node.fetchSemanticsNode().config[SemanticsActions.GetTextLayoutResult].action!!(layouts))
        assertFalse(layouts.single().hasVisualOverflow)
        assertTrue(layouts.single().lineCount > lines)
    }

    @Test fun headlineAndPermissionDoNotHideTheScopeOrChangeTheAnswer() {
        val answers = mutableListOf<TodoAskAnswer>()
        rule.setContent {
            CompositionLocalProvider(LocalDensity provides Density(LocalDensity.current.density, 2f)) {
                PersonaTheme(reduceMotion = true) {
                    Column(Modifier.verticalScroll(rememberScrollState())) {
                        CoreTaskAskCard(
                            ask = ask, canWrite = true, canDismiss = false, busy = false,
                            onAccept = { error("Expected a decision") },
                            onAnswerAsk = { _, answer -> answers.add(answer) },
                            onAnswerAskText = { _, _ -> false }, onDismissDecision = {},
                        )
                    }
                }
            }
        }
        rule.onNodeWithText("Choose an option").assertIsDisplayed()
        rule.onNodeWithText(notice, substring = true).assertDoesNotExist()
        assertWrapped(label, 2)
        assertWrapped(ids.joinToString("\n"), ids.size)
        assertTrue(answers.isEmpty())
        rule.onNodeWithTag("core-detail-ask-option-1").performScrollTo().assertIsDisplayed().performClick()
        assertEquals(TodoAskAnswer(option = label, executionMode = "auto", executionRevision = "r1"), answers.single())
    }
}
