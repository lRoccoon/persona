package persona.core.designsystem

import android.view.View
import android.view.inputmethod.BaseInputConnection
import android.view.inputmethod.EditorInfo
import android.view.inputmethod.ExtractedText
import android.view.inputmethod.ExtractedTextRequest
import android.view.inputmethod.InputConnection
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.InterceptPlatformTextInput
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.platform.PlatformTextInputMethodRequest
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.requestFocus
import androidx.compose.ui.text.TextRange
import androidx.compose.ui.text.input.TextFieldValue
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w640dp-h800dp-xhdpi")
class ImeInputCompatTest {
    @get:Rule val rule = createComposeRule()

    private fun mountBasicField(
        initial: TextFieldValue,
        wrapped: Boolean = true,
        nestedTheme: Boolean = false,
        onRawIntercepted: ((InputConnection) -> Unit)? = null,
    ): Pair<() -> TextFieldValue, () -> InputConnection> {
        var fieldValue by mutableStateOf(initial)
        var hostView: View? = null
        rule.setContent {
            val field: @androidx.compose.runtime.Composable () -> Unit = {
                hostView = LocalView.current
                BasicTextField(
                    value = fieldValue,
                    onValueChange = { fieldValue = it },
                    modifier = Modifier.testTag("ime-test-field"),
                )
            }
            val themed: @androidx.compose.runtime.Composable () -> Unit = {
                if (wrapped) {
                    PersonaTheme(darkTheme = false, reduceMotion = true) {
                        if (nestedTheme) {
                            PersonaTheme(darkTheme = false, reduceMotion = true) {
                                field()
                            }
                        } else {
                            field()
                        }
                    }
                } else {
                    field()
                }
            }
            if (onRawIntercepted != null) {
                InterceptPlatformTextInput(
                    interceptor = { request, nextHandler ->
                        val capturingRequest = PlatformTextInputMethodRequest { outAttrs ->
                            val conn = request.createInputConnection(outAttrs)
                            onRawIntercepted(conn)
                            conn
                        }
                        nextHandler.startInputMethod(capturingRequest)
                    },
                    content = themed,
                )
            } else {
                themed()
            }
        }
        rule.onNode(hasSetTextAction()).requestFocus()
        rule.waitForIdle()
        val ic = rule.runOnIdle {
            checkNotNull(hostView?.onCreateInputConnection(EditorInfo())) {
                "Expected active InputConnection after focusing BasicTextField"
            }
        }
        return { fieldValue } to { ic }
    }

    @Test fun batchBufferAppliesComposeEditingSemanticsAndReadsLiveState() {
        val buffer = ImeBatchBuffer("上海 123", 1, 1)
        buffer.commitText(" abc ", 1)
        assertEquals("上 abc 海 123", buffer.text)
        assertEquals(6, buffer.selectionStart)
        assertEquals(6, buffer.selectionEnd)
        assertEquals("上 abc ", buffer.textBeforeCursor(100))
        assertEquals("海 123", buffer.textAfterCursor(100))
        assertNull(buffer.selectedText())

        val st0 = buffer.toSurroundingText(0, 0)
        assertEquals("", st0.text.toString())
        assertEquals(0, st0.selectionStart)
        assertEquals(6, st0.offset)

        val st1 = buffer.toSurroundingText(1, 1)
        assertEquals(" 海", st1.text.toString())
        assertEquals(1, st1.selectionStart)
        assertEquals(5, st1.offset)

        assertTrue(buffer.setSelection(5, 5))
        assertEquals(5, buffer.selectionStart)
        assertFalse(buffer.setSelection(-1, -1))
        assertFalse(buffer.setSelection(99, 99))
        assertEquals(5, buffer.selectionStart)

        // newCursorPosition <= 0 places cursor relative to start of inserted text
        buffer.commitText("XY", 0)
        assertEquals("上 abcXY 海 123", buffer.text)
        assertEquals(5, buffer.selectionStart)

        // Negative newCursorPosition moves back from start of inserted text (cursor lands at 4, before 'c')
        buffer.commitText("Z", -1)
        assertEquals("上 abcZXY 海 123", buffer.text)
        assertEquals(4, buffer.selectionStart)

        // Composing text and region
        buffer.setComposingText("nihao", 1)
        assertEquals("上 abnihaocZXY 海 123", buffer.text)
        assertEquals(4, buffer.compositionStart)
        assertEquals(9, buffer.compositionEnd)
        buffer.finishComposingText()
        assertFalse(buffer.hasComposition)

        buffer.setComposingRegion(6, 2)
        assertEquals(2, buffer.compositionStart)
        assertEquals(6, buffer.compositionEnd)
        buffer.commitText("!", 1)
        assertEquals("上 !haocZXY 海 123", buffer.text)
        assertEquals(3, buffer.selectionStart)
        assertFalse(buffer.hasComposition)
    }

    @Test fun batchBufferDeletesSurroundingTextAndSurrogateCodePoints() {
        val buf = ImeBatchBuffer("a😀b😀c", 3, 3)
        buf.deleteSurroundingTextInCodePoints(1, 1)
        assertEquals("a😀c", buf.text)
        assertEquals(1, buf.selectionStart)

        val buf2 = ImeBatchBuffer("abcdef", 3, 3)
        buf2.setComposingRegion(1, 5)
        buf2.deleteSurroundingText(1, 1)
        assertEquals("abef", buf2.text)
        assertEquals(2, buf2.selectionStart)
        assertEquals(1, buf2.compositionStart)
        assertEquals(3, buf2.compositionEnd)
    }

    @Test fun rawComposeInputConnectionReproducesAutoSpaceCursorJumpWithoutCompatHost() {
        val (readValue, getIc) = mountBasicField(
            initial = TextFieldValue("上海 123", TextRange(1)),
            wrapped = false,
        )
        val ic = getIc()

        // Outside batch: raw Compose InputConnection inherits InputConnection.super.getSurroundingText -> offset = -1
        val rawSurrounding = ic.getSurroundingText(0, 0, 0)
        assertNotNull(rawSurrounding)
        assertEquals(-1, rawSurrounding!!.offset)

        // Inside batch: raw Compose InputConnection defers commitText, so getExtractedText returns stale cursor 1.
        // Stepping back 1 (1 - 1 = 0) jumps the cursor to index 0!
        rule.runOnIdle {
            assertTrue(ic.beginBatchEdit())
            assertTrue(ic.commitText(" abc ", 1))
            val staleExtracted = ic.getExtractedText(ExtractedTextRequest(), 0)
            assertEquals(1, staleExtracted.selectionStart)
            assertTrue(ic.setSelection(staleExtracted.selectionStart - 1, staleExtracted.selectionStart - 1))
            assertFalse(ic.endBatchEdit())
        }
        rule.waitForIdle()
        assertEquals("上 abc 海 123", readValue().text)
        assertEquals(TextRange(0), readValue().selection)

        // Raw Compose also clamps negative setSelection(-1, -1) to 0 when cursor is at 5
        rule.runOnIdle {
            assertTrue(ic.setSelection(5, 5))
        }
        rule.waitForIdle()
        assertEquals(TextRange(5), readValue().selection)
        rule.runOnIdle {
            assertTrue(ic.setSelection(-1, -1))
        }
        rule.waitForIdle()
        assertEquals(TextRange(0), readValue().selection)
    }

    @Test fun inBatchAutoSpaceViaExtractedTextSurroundingTextAndTextBeforeCursorPreservesCursor() {
        val cases = listOf(
            Tuple5("上海 123", 1, " abc ", "上 abc 海 123", 5),
            Tuple5("今天上海 123", 3, " abc ", "今天上 abc 海 123", 7),
            Tuple5("上海 123", 1, " 4 ", "上 4 海 123", 3),
            Tuple5("今天上海 123", 3, " abc ", "今天上 abc 海 123", 7),
            Tuple5("上海 123", 1, " abc ", "上 abc 海 123", 6),
        )
        var caseIndex by mutableStateOf(0)
        var fieldValue by mutableStateOf(TextFieldValue(cases[0].first, TextRange(cases[0].second)))
        var hostView: View? = null
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                hostView = LocalView.current
                key(caseIndex) {
                    BasicTextField(
                        value = fieldValue,
                        onValueChange = { fieldValue = it },
                        modifier = Modifier.testTag("ime-test-field"),
                    )
                }
            }
        }

        for (idx in cases.indices) {
            val c = cases[idx]
            rule.runOnIdle {
                caseIndex = idx
                fieldValue = TextFieldValue(c.first, TextRange(c.second))
            }
            rule.waitForIdle()
            rule.onNode(hasSetTextAction()).requestFocus()
            rule.waitForIdle()
            val ic = rule.runOnIdle {
                checkNotNull(hostView?.onCreateInputConnection(EditorInfo())) {
                    "Expected active InputConnection for case $idx"
                }
            }

            rule.runOnIdle {
                assertTrue(ic.beginBatchEdit())
                assertTrue(ic.commitText(c.third, 1))
                when (idx) {
                    0, 1, 2 -> {
                        val extracted = ic.getExtractedText(ExtractedTextRequest(), 0)!!
                        val cursor = extracted.startOffset + extracted.selectionStart
                        assertTrue(ic.setSelection(cursor - 1, cursor - 1))
                    }
                    3 -> {
                        val before = ic.getTextBeforeCursor(100, 0)!!.toString()
                        assertEquals("今天上 abc ", before)
                        assertTrue(ic.setSelection(before.length - 1, before.length - 1))
                    }
                    4 -> {
                        val s1 = ic.getSurroundingText(1, 1, 0)!!
                        assertEquals(" 海", s1.text.toString())
                        assertEquals(1, s1.selectionStart)
                    }
                }
                assertFalse(ic.endBatchEdit())
            }
            rule.waitForIdle()
            assertEquals(c.fourth, fieldValue.text)
            assertEquals(TextRange(c.fifth), fieldValue.selection)
        }
    }

    @Test fun composeImeInputConnectionGetSurroundingTextReturnsRealNonNegativeOffset() {
        val backing = ImeBatchBuffer("上海 123", 1, 1)
        val recordedSelections = mutableListOf<Pair<Int, Int>>()
        val fakeDelegate = object : BaseInputConnection(View(RuntimeEnvironment.getApplication()), false) {
            override fun beginBatchEdit(): Boolean = true
            override fun endBatchEdit(): Boolean = false
            override fun commitText(text: CharSequence?, newCursorPosition: Int): Boolean {
                backing.commitText(text ?: return true, newCursorPosition)
                return true
            }

            override fun setSelection(start: Int, end: Int): Boolean {
                recordedSelections += start to end
                return backing.setSelection(start, end)
            }

            override fun getExtractedText(request: ExtractedTextRequest?, flags: Int): ExtractedText =
                backing.toExtractedText()
        }
        val wrapped = ComposeImeInputConnection(fakeDelegate)

        // Outside batch
        assertTrue(wrapped.commitText(" abc ", 1))
        val out0 = wrapped.getSurroundingText(0, 0, 0)!!
        assertEquals(6, out0.offset)
        assertEquals(0, out0.selectionStart)
        val out1 = wrapped.getSurroundingText(1, 1, 0)!!
        assertEquals(" 海", out1.text.toString())
        assertEquals(1, out1.selectionStart)
        assertEquals(5, out1.offset)
        val outCursor = out1.offset + out1.selectionStart
        assertTrue(wrapped.setSelection(outCursor - 1, outCursor - 1))
        assertEquals(5 to 5, recordedSelections.last())

        // Inside batch (even if delegate has not flushed yet)
        val deferredDelegate = object : BaseInputConnection(View(RuntimeEnvironment.getApplication()), false) {
            private val snapshot = ImeBatchBuffer("上海 123", 1, 1)
            override fun beginBatchEdit(): Boolean = true
            override fun endBatchEdit(): Boolean = false
            override fun commitText(text: CharSequence?, newCursorPosition: Int): Boolean = true
            override fun setSelection(start: Int, end: Int): Boolean {
                recordedSelections += start to end
                return true
            }

            override fun getExtractedText(request: ExtractedTextRequest?, flags: Int): ExtractedText =
                snapshot.toExtractedText()
        }
        val wrappedBatch = ComposeImeInputConnection(deferredDelegate)
        assertTrue(wrappedBatch.beginBatchEdit())
        assertTrue(wrappedBatch.commitText(" abc ", 1))
        val in0 = wrappedBatch.getSurroundingText(0, 0, 0)!!
        assertEquals(6, in0.offset)
        assertEquals(0, in0.selectionStart)
        val in1 = wrappedBatch.getSurroundingText(1, 1, 0)!!
        assertEquals(" 海", in1.text.toString())
        assertEquals(1, in1.selectionStart)
        assertEquals(5, in1.offset)
        val inCursor = in1.offset + in1.selectionStart
        assertTrue(wrappedBatch.setSelection(inCursor - 1, inCursor - 1))
        assertFalse(wrappedBatch.endBatchEdit())
        assertEquals(5 to 5, recordedSelections.last())
    }

    @Test fun activeComposingTextBeforeBatchIsReplacedAndCursorStaysAfterInsertedToken() {
        val (readValue, getIc) = mountBasicField(TextFieldValue("上海 123", TextRange(1)))
        val ic = getIc()

        rule.runOnIdle {
            assertTrue(ic.setComposingText("abc", 1))
        }
        rule.waitForIdle()
        assertEquals("上abc海 123", readValue().text)
        assertEquals(TextRange(1, 4), readValue().composition)

        rule.runOnIdle {
            assertTrue(ic.beginBatchEdit())
            assertTrue(ic.commitText(" abc ", 1))
            val extracted = ic.getExtractedText(ExtractedTextRequest(), 0)!!
            assertEquals(6, extracted.selectionStart)
            val cursor = extracted.startOffset + extracted.selectionStart
            assertTrue(ic.setSelection(cursor - 1, cursor - 1))
            assertFalse(ic.endBatchEdit())
        }
        rule.waitForIdle()
        assertEquals("上 abc 海 123", readValue().text)
        assertEquals(TextRange(5), readValue().selection)
        assertNull(readValue().composition)
    }

    @Test fun outOfBoundsAndNegativeSetSelectionAreIgnored() {
        val (readValue, getIc) = mountBasicField(TextFieldValue("上 abc 海 123", TextRange(5)))
        val ic = getIc()

        rule.runOnIdle {
            assertTrue(ic.setSelection(-1, -1))
            assertTrue(ic.setSelection(99, 99))
            assertTrue(ic.beginBatchEdit())
            assertTrue(ic.setSelection(-2, -2))
            assertTrue(ic.setSelection(99, 99))
            assertFalse(ic.endBatchEdit())
        }
        rule.waitForIdle()
        assertEquals(TextRange(5), readValue().selection)
    }

    @Test fun extractedTextMonitorModeIsPreservedAcrossQueries() {
        val recordedFlags = mutableListOf<Int>()
        val recordedTokens = mutableListOf<Int>()
        val spyDelegate = object : BaseInputConnection(View(RuntimeEnvironment.getApplication()), false) {
            override fun getExtractedText(request: ExtractedTextRequest?, flags: Int): ExtractedText {
                recordedFlags += flags
                recordedTokens += (request?.token ?: -1)
                return ExtractedText().apply {
                    text = "上海 123"
                    startOffset = 0
                    partialStartOffset = -1
                    partialEndOffset = 6
                    selectionStart = 1
                    selectionEnd = 1
                }
            }
        }
        val wrapped = ComposeImeInputConnection(spyDelegate)
        val req = ExtractedTextRequest().apply { token = 42 }
        val first = wrapped.getExtractedText(req, InputConnection.GET_EXTRACTED_TEXT_MONITOR)
        assertEquals("上海 123", first?.text?.toString())

        val s = wrapped.getSurroundingText(1, 1, 0)
        assertEquals(0, s?.offset)
        val second = wrapped.getExtractedText(ExtractedTextRequest().apply { token = 7 }, 0)
        assertEquals("上海 123", second?.text?.toString())

        assertTrue(recordedFlags.all { (it and InputConnection.GET_EXTRACTED_TEXT_MONITOR) != 0 })
        assertTrue(recordedTokens.all { it == 42 })
    }

    @Test fun nestedPersonaThemeDoesNotDoubleWrapInputConnection() {
        var captured: InputConnection? = null
        val _ = mountBasicField(
            initial = TextFieldValue("上海 123", TextRange(1)),
            wrapped = true,
            nestedTheme = true,
            onRawIntercepted = { captured = it },
        )
        assertTrue(captured is ComposeImeInputConnection)
        assertFalse((captured as ComposeImeInputConnection).wrappedDelegate is ComposeImeInputConnection)
    }

    private data class Tuple5<A, B, C, D, E>(
        val first: A,
        val second: B,
        val third: C,
        val fourth: D,
        val fifth: E,
    )
}
