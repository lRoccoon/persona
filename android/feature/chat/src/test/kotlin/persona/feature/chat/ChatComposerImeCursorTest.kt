package persona.feature.chat

import android.view.View
import android.view.inputmethod.EditorInfo
import android.view.inputmethod.ExtractedTextRequest
import android.view.inputmethod.InputConnection
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.requestFocus
import androidx.compose.ui.text.TextRange
import androidx.compose.ui.text.input.TextFieldValue
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.SessionKey
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w640dp-h800dp-xhdpi")
class ChatComposerImeCursorTest {
    @get:Rule val rule = createComposeRule()

    @Test fun batchEditAutoSpaceViaExtractedTextAndTextBeforeCursorKeepsCursorAfterInsertedToken() {
        val scenarios = listOf(
            Scenario("上海 123", 1, " abc ", "上 abc 海 123", 5, useExtracted = true),
            Scenario("今天上海 123", 3, " abc ", "今天上 abc 海 123", 7, useExtracted = true),
            Scenario("上海 123", 1, " 4 ", "上 4 海 123", 3, useExtracted = true),
            Scenario("上海 123", 1, " abc ", "上 abc 海 123", 5, useExtracted = false),
            Scenario("今天上海 123", 3, " abc ", "今天上 abc 海 123", 7, useExtracted = false),
            Scenario("上海 123", 1, " 4 ", "上 4 海 123", 3, useExtracted = false),
        )
        var caseIndex by mutableStateOf(0)
        var currentState by mutableStateOf(
            ChatComposerState().apply { value = TextFieldValue(scenarios[0].initialText, TextRange(scenarios[0].initialPos)) },
        )
        var hostView: View? = null
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                hostView = LocalView.current
                key(caseIndex) {
                    ChatComposer(
                        session = SessionKey("box", "s1"),
                        state = currentState,
                        working = false,
                        sending = false,
                        canClear = false,
                        service = null,
                        onSend = {},
                        onCommand = {},
                        onNotice = {},
                    )
                }
            }
        }

        for (idx in scenarios.indices) {
            val scenario = scenarios[idx]
            rule.runOnIdle {
                caseIndex = idx
                currentState = ChatComposerState().apply {
                    value = TextFieldValue(scenario.initialText, TextRange(scenario.initialPos))
                }
            }
            rule.waitForIdle()
            rule.onNode(hasSetTextAction()).requestFocus()
            rule.waitForIdle()
            val ic = rule.runOnIdle {
                checkNotNull(hostView?.onCreateInputConnection(EditorInfo())) {
                    "Expected active InputConnection for ChatComposer case $idx"
                }
            }
            rule.runOnIdle {
                assertTrue(ic.beginBatchEdit())
                assertTrue(ic.commitText(scenario.insert, 1))
                if (scenario.useExtracted) {
                    val extracted = ic.getExtractedText(ExtractedTextRequest(), 0)!!
                    val cursor = extracted.startOffset + extracted.selectionStart
                    assertTrue(ic.setSelection(cursor - 1, cursor - 1))
                } else {
                    val before = ic.getTextBeforeCursor(100, 0)!!.toString()
                    assertTrue(ic.setSelection(before.length - 1, before.length - 1))
                }
                assertFalse(ic.endBatchEdit())
            }
            rule.waitForIdle()
            assertEquals(scenario.expectedText, currentState.value.text)
            assertEquals(TextRange(scenario.expectedCursor), currentState.value.selection)
        }
    }

    @Test fun negativeSetSelectionNeverJumpsComposerCursorToStart() {
        val state = ChatComposerState().apply { value = TextFieldValue("上海 123", TextRange(1)) }
        var hostView: View? = null
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                hostView = LocalView.current
                ChatComposer(
                    session = SessionKey("box", "s1"),
                    state = state,
                    working = false,
                    sending = false,
                    canClear = false,
                    service = null,
                    onSend = {},
                    onCommand = {},
                    onNotice = {},
                )
            }
        }
        rule.onNode(hasSetTextAction()).requestFocus()
        rule.waitForIdle()
        val ic = rule.runOnIdle {
            checkNotNull(hostView?.onCreateInputConnection(EditorInfo())) {
                "Expected active InputConnection for ChatComposer"
            }
        }
        rule.runOnIdle {
            assertTrue(ic.commitText(" abc ", 1))
        }
        rule.waitForIdle()
        assertEquals("上 abc 海 123", state.value.text)
        assertEquals(TextRange(6), state.value.selection)

        rule.runOnIdle {
            assertTrue(ic.setSelection(-2, -2))
            assertTrue(ic.setSelection(-1, -1))
        }
        rule.waitForIdle()
        assertEquals(TextRange(6), state.value.selection)
    }

    private data class Scenario(
        val initialText: String,
        val initialPos: Int,
        val insert: String,
        val expectedText: String,
        val expectedCursor: Int,
        val useExtracted: Boolean,
    )
}
