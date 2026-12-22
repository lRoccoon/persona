package persona.spacepro

import android.content.ComponentName
import androidx.activity.ComponentActivity
import androidx.compose.foundation.ScrollState
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.text.TextLayoutResult
import androidx.compose.ui.unit.Density
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoExecutionPermission
import persona.core.domain.tasks.structuredQuestion
import persona.spacepro.state.SpatialTodosModel
import persona.spacepro.state.SpatialTypographyScale
import persona.spacepro.ui.LocalSpatialTypographyScale
import persona.spacepro.ui.SpatialTodoOption

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w320dp-h640dp-xhdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SpaceProFindingScopeTest {
    // Register the Compose test host without launching the headset-only spatial application.
    init {
        val app = RuntimeEnvironment.getApplication()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
    }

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

    @Test fun expandedOptionsWrapAtLargeTypeAndKeepTheOriginalAnswer() {
        val options = SpatialTodosModel.answerOptions(ask)
        val answers = mutableListOf<String>()
        assertEquals("Review the list", ask.structuredQuestion)
        val scroll = ScrollState(0)
        rule.setContent {
            CompositionLocalProvider(
                LocalDensity provides Density(LocalDensity.current.density, 2f),
                LocalSpatialTypographyScale provides SpatialTypographyScale.Comfortable,
            ) {
                FlowRow(Modifier.verticalScroll(scroll)) {
                    options.forEach { opt ->
                        SpatialTodoOption(opt, armed = false, busy = false) { answers.add(opt.label) }
                    }
                }
            }
        }
        assertWrapped(label, 2)
        assertWrapped(ids.joinToString("\n"), ids.size)
        assertTrue(answers.isEmpty())
        // Drive the scroll state directly. PICO's fling handler requires headset OS classes.
        rule.runOnIdle { scroll.dispatchRawDelta(scroll.maxValue.toFloat()) }
        rule.onNodeWithText("Drop findings").assertIsDisplayed().performClick()
        assertEquals(listOf(label), answers)
    }

    @Test fun blockedResendRetainsOnlyTheChosenScopeAndBatchCannotSkipReview() {
        val blocked = ask.copy(delivery = "blocked", chosen = label)
        assertEquals(listOf(option), SpatialTodosModel.answerOptions(blocked))
        assertEquals("Other", SpatialTodosModel.answerOptions(blocked.copy(chosen = "Other")).single().label)
        val scoped = ask.copy(options = listOf(option.copy(executionPermission = null)))
        assertTrue(SpatialTodosModel.batchableDecisions(listOf(Todo(id = "t1", ask = scoped))).isEmpty())
    }
}
