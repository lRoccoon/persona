package persona.core.designsystem

import android.os.Build
import android.text.TextUtils
import android.view.inputmethod.ExtractedText
import android.view.inputmethod.ExtractedTextRequest
import android.view.inputmethod.InputConnection
import android.view.inputmethod.InputConnectionWrapper
import android.view.inputmethod.SurroundingText
import android.view.inputmethod.TextAttribute
import androidx.annotation.RequiresApi
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.platform.InterceptPlatformTextInput
import androidx.compose.ui.platform.PlatformTextInputInterceptor
import androidx.compose.ui.platform.PlatformTextInputMethodRequest
import androidx.compose.ui.platform.PlatformTextInputSession

private val LocalImeInputCompatInstalled = staticCompositionLocalOf { false }

private object ImeInputCompatInterceptor : PlatformTextInputInterceptor {
    override suspend fun interceptStartInputMethod(
        request: PlatformTextInputMethodRequest,
        nextHandler: PlatformTextInputSession,
    ): Nothing {
        val wrapped = PlatformTextInputMethodRequest { outAttributes ->
            val connection = request.createInputConnection(outAttributes)
            if (connection is ComposeImeInputConnection) connection else ComposeImeInputConnection(connection)
        }
        nextHandler.startInputMethod(wrapped)
    }
}

/**
 * Installs an Android [InputConnection] compatibility layer over all descendant Compose text fields so IMEs that perform
 * batched writes followed by cursor/surrounding-text queries (such as WeType's auto-spacing around English/digits)
 * observe live buffer mutations and real non-negative `SurroundingText` offsets instead of stale pre-batch or `-1` values.
 */
@Composable
internal fun ImeInputCompatHost(content: @Composable () -> Unit) {
    if (LocalImeInputCompatInstalled.current) {
        content()
    } else {
        CompositionLocalProvider(LocalImeInputCompatInstalled provides true) {
            InterceptPlatformTextInput(ImeInputCompatInterceptor, content)
        }
    }
}

/**
 * In-flight mirror of Android `Editable` buffer state used during an IME batch edit (`beginBatchEdit`..`endBatchEdit`).
 *
 * Compose's `RecordingInputConnection` and `DefaultImeEditCommandScope` defer applying edit commands until `batchDepth`
 * returns to `0`, leaving queries inside a batch reading stale pre-batch text and selection. Mirroring mutations here
 * keeps in-batch reads consistent with Android `EditText`'s `EditableInputConnection`.
 */
internal class ImeBatchBuffer(
    initialText: CharSequence,
    initialSelectionStart: Int,
    initialSelectionEnd: Int,
    initialCompositionStart: Int = -1,
    initialCompositionEnd: Int = -1,
) {
    private val buffer = StringBuilder(initialText)

    var selectionStart: Int
        private set

    var selectionEnd: Int
        private set

    var compositionStart: Int
        private set

    var compositionEnd: Int
        private set

    init {
        val len = buffer.length
        val s0 = initialSelectionStart.coerceIn(0, len)
        val s1 = initialSelectionEnd.coerceIn(0, len)
        selectionStart = minOf(s0, s1)
        selectionEnd = maxOf(s0, s1)
        if (initialCompositionStart >= 0 && initialCompositionEnd >= 0) {
            val c0 = initialCompositionStart.coerceIn(0, len)
            val c1 = initialCompositionEnd.coerceIn(0, len)
            if (c0 != c1) {
                compositionStart = minOf(c0, c1)
                compositionEnd = maxOf(c0, c1)
            } else {
                compositionStart = -1
                compositionEnd = -1
            }
        } else {
            compositionStart = -1
            compositionEnd = -1
        }
    }

    val length: Int get() = buffer.length

    val text: String get() = buffer.toString()

    val hasComposition: Boolean
        get() = compositionStart >= 0 && compositionEnd > compositionStart && compositionEnd <= buffer.length

    fun commitText(text: CharSequence, newCursorPosition: Int) {
        val str = text.toString()
        val repStart = if (hasComposition) compositionStart else selectionStart
        val repEnd = if (hasComposition) compositionEnd else selectionEnd
        val _ = buffer.replace(repStart, repEnd, str)
        compositionStart = -1
        compositionEnd = -1
        val newCursor = repStart + str.length
        val target = if (newCursorPosition > 0) {
            newCursor + newCursorPosition - 1
        } else {
            newCursor + newCursorPosition - str.length
        }
        val clamped = target.coerceIn(0, buffer.length)
        selectionStart = clamped
        selectionEnd = clamped
    }

    fun setComposingText(text: CharSequence, newCursorPosition: Int) {
        val str = text.toString()
        val repStart = if (hasComposition) compositionStart else selectionStart
        val repEnd = if (hasComposition) compositionEnd else selectionEnd
        val _ = buffer.replace(repStart, repEnd, str)
        if (str.isNotEmpty()) {
            compositionStart = repStart
            compositionEnd = repStart + str.length
        } else {
            compositionStart = -1
            compositionEnd = -1
        }
        val newCursor = repStart + str.length
        val target = if (newCursorPosition > 0) {
            newCursor + newCursorPosition - 1
        } else {
            newCursor + newCursorPosition - str.length
        }
        val clamped = target.coerceIn(0, buffer.length)
        selectionStart = clamped
        selectionEnd = clamped
    }

    fun setComposingRegion(start: Int, end: Int) {
        val a = start.coerceIn(0, buffer.length)
        val b = end.coerceIn(0, buffer.length)
        if (a == b) {
            compositionStart = -1
            compositionEnd = -1
        } else {
            compositionStart = minOf(a, b)
            compositionEnd = maxOf(a, b)
        }
    }

    fun finishComposingText() {
        compositionStart = -1
        compositionEnd = -1
    }

    fun setSelection(start: Int, end: Int): Boolean {
        if (start < 0 || end < 0 || start > buffer.length || end > buffer.length) {
            return false
        }
        selectionStart = minOf(start, end)
        selectionEnd = maxOf(start, end)
        return true
    }

    fun deleteSurroundingText(beforeLength: Int, afterLength: Int) {
        if (beforeLength < 0 || afterLength < 0) return
        val end = (selectionEnd.toLong() + afterLength.toLong()).coerceAtMost(buffer.length.toLong()).toInt()
        if (end > selectionEnd) deleteRange(selectionEnd, end)
        val start = (selectionStart.toLong() - beforeLength.toLong()).coerceAtLeast(0L).toInt()
        if (selectionStart > start) deleteRange(start, selectionStart)
    }

    fun deleteSurroundingTextInCodePoints(beforeLength: Int, afterLength: Int) {
        if (beforeLength < 0 || afterLength < 0) return
        var beforeLenInChars = 0
        for (i in 0 until beforeLength) {
            beforeLenInChars++
            if (selectionStart > beforeLenInChars) {
                val lead = buffer[selectionStart - beforeLenInChars - 1]
                val trail = buffer[selectionStart - beforeLenInChars]
                if (Character.isSurrogatePair(lead, trail)) {
                    beforeLenInChars++
                }
            } else {
                beforeLenInChars = selectionStart
                break
            }
        }
        var afterLenInChars = 0
        for (i in 0 until afterLength) {
            afterLenInChars++
            if (selectionEnd + afterLenInChars < buffer.length) {
                val lead = buffer[selectionEnd + afterLenInChars - 1]
                val trail = buffer[selectionEnd + afterLenInChars]
                if (Character.isSurrogatePair(lead, trail)) {
                    afterLenInChars++
                }
            } else {
                afterLenInChars = buffer.length - selectionEnd
                break
            }
        }
        if (afterLenInChars > 0) deleteRange(selectionEnd, selectionEnd + afterLenInChars)
        if (beforeLenInChars > 0) deleteRange(selectionStart - beforeLenInChars, selectionStart)
    }

    private fun deleteRange(delStart: Int, delEnd: Int) {
        if (delStart >= delEnd) return
        val _ = buffer.delete(delStart, delEnd)
        selectionStart = adjustIndexAfterDelete(selectionStart, delStart, delEnd)
        selectionEnd = adjustIndexAfterDelete(selectionEnd, delStart, delEnd)
        if (hasComposition) {
            val cs = adjustIndexAfterDelete(compositionStart, delStart, delEnd)
            val ce = adjustIndexAfterDelete(compositionEnd, delStart, delEnd)
            if (cs == ce) {
                compositionStart = -1
                compositionEnd = -1
            } else {
                compositionStart = cs
                compositionEnd = ce
            }
        }
    }

    fun textBeforeCursor(maxChars: Int): String {
        require(maxChars >= 0) { "maxChars must be non-negative: $maxChars" }
        if (maxChars == 0) return ""
        val start = (selectionStart.toLong() - maxChars.toLong()).coerceAtLeast(0L).toInt()
        return buffer.substring(start, selectionStart)
    }

    fun textAfterCursor(maxChars: Int): String {
        require(maxChars >= 0) { "maxChars must be non-negative: $maxChars" }
        if (maxChars == 0) return ""
        val end = (selectionEnd.toLong() + maxChars.toLong()).coerceAtMost(buffer.length.toLong()).toInt()
        return buffer.substring(selectionEnd, end)
    }

    fun selectedText(): String? =
        if (selectionStart == selectionEnd) null else buffer.substring(selectionStart, selectionEnd)

    fun cursorCapsMode(reqModes: Int): Int =
        TextUtils.getCapsMode(buffer, selectionStart, reqModes)

    fun toExtractedText(baseOffset: Int = 0): ExtractedText {
        val str = buffer.toString()
        return ExtractedText().apply {
            text = str
            startOffset = baseOffset
            partialStartOffset = -1
            partialEndOffset = str.length
            selectionStart = this@ImeBatchBuffer.selectionStart
            selectionEnd = this@ImeBatchBuffer.selectionEnd
            flags = if ('\n' in str) 0 else ExtractedText.FLAG_SINGLE_LINE
        }
    }

    @RequiresApi(Build.VERSION_CODES.S)
    fun toSurroundingText(beforeLength: Int, afterLength: Int, baseOffset: Int = 0): SurroundingText {
        require(beforeLength >= 0 && afterLength >= 0) {
            "beforeLength and afterLength must be non-negative: before=$beforeLength, after=$afterLength"
        }
        val startPos = (selectionStart.toLong() - beforeLength.toLong()).coerceAtLeast(0L).toInt()
        val endPos = (selectionEnd.toLong() + afterLength.toLong()).coerceAtMost(buffer.length.toLong()).toInt()
        return SurroundingText(
            buffer.substring(startPos, endPos),
            selectionStart - startPos,
            selectionEnd - startPos,
            baseOffset + startPos,
        )
    }

    private fun adjustIndexAfterDelete(index: Int, delStart: Int, delEnd: Int): Int = when {
        index <= delStart -> index
        index >= delEnd -> index - (delEnd - delStart)
        else -> delStart
    }
}

/**
 * Wraps Compose's `InputConnection` to behave like `BaseInputConnection`/`EditableInputConnection` for IME queries:
 * 1. Computes `getSurroundingText` with the real non-negative `offset` instead of `InputConnection.super`'s `-1`.
 * 2. Serves live buffer reads inside `beginBatchEdit`..`endBatchEdit` before Compose flushes its queued commands.
 * 3. Ignores out-of-bounds/negative `setSelection` calls instead of clamping them to `0` or `length`.
 */
internal class ComposeImeInputConnection(
    delegate: InputConnection,
) : InputConnectionWrapper(delegate, false) {
    internal val wrappedDelegate: InputConnection = delegate

    private data class DelegateSnapshot(
        val text: String,
        val selectionStart: Int,
        val selectionEnd: Int,
        val baseOffset: Int,
        val compositionStart: Int = -1,
        val compositionEnd: Int = -1,
    )

    private var batchDepth = 0
    private var batchBuffer: ImeBatchBuffer? = null
    private var batchBaseOffset = 0

    // Preserve Compose RecordingInputConnection's extractedTextMonitorMode across internal snapshot reads and
    // subsequent non-monitor IME queries (RecordingInputConnection overwrites monitorMode on flags=0).
    private var monitorEnabled = false
    private var monitorRequest: ExtractedTextRequest? = null

    private var trackedText: String? = null
    private var trackedSelStart = -1
    private var trackedSelEnd = -1
    private var trackedCompStart = -1
    private var trackedCompEnd = -1

    private fun clearTrackedComposition() {
        trackedText = null
        trackedSelStart = -1
        trackedSelEnd = -1
        trackedCompStart = -1
        trackedCompEnd = -1
    }

    private val hasTrackedComposition: Boolean
        get() = trackedText != null && trackedCompStart >= 0 && trackedCompEnd > trackedCompStart

    private fun queryDelegateExtractedText(request: ExtractedTextRequest?, flags: Int): ExtractedText? {
        val wantsMonitor = (flags and InputConnection.GET_EXTRACTED_TEXT_MONITOR) != 0
        val effectiveReq = if (monitorEnabled && !wantsMonitor) monitorRequest ?: request else request
        val effectiveFlags = if (monitorEnabled) flags or InputConnection.GET_EXTRACTED_TEXT_MONITOR else flags
        return super.getExtractedText(effectiveReq, effectiveFlags)
    }

    private fun readDelegateSnapshot(): DelegateSnapshot? {
        val extracted = queryDelegateExtractedText(ExtractedTextRequest(), 0)
        if (extracted != null && extracted.text != null && extracted.partialStartOffset < 0) {
            val text = extracted.text.toString()
            val len = text.length
            val s0 = extracted.selectionStart.coerceIn(0, len)
            val s1 = extracted.selectionEnd.coerceIn(0, len)
            return DelegateSnapshot(
                text = text,
                selectionStart = minOf(s0, s1),
                selectionEnd = maxOf(s0, s1),
                baseOffset = extracted.startOffset.coerceAtLeast(0),
            )
        }
        val before = super.getTextBeforeCursor(FALLBACK_CONTEXT_CHARS, 0) ?: return null
        val selected = super.getSelectedText(0)
        val after = super.getTextAfterCursor(FALLBACK_CONTEXT_CHARS, 0) ?: return null
        val beforeStr = before.toString()
        val selectedStr = selected?.toString().orEmpty()
        val afterStr = after.toString()
        return DelegateSnapshot(
            text = beforeStr + selectedStr + afterStr,
            selectionStart = beforeStr.length,
            selectionEnd = beforeStr.length + selectedStr.length,
            baseOffset = 0,
        )
    }

    private fun snapshotWithTrackedComposition(): DelegateSnapshot? {
        val snapshot = readDelegateSnapshot() ?: return null
        val tText = trackedText
        if (tText != null &&
            snapshot.text == tText &&
            snapshot.selectionStart == trackedSelStart &&
            snapshot.selectionEnd == trackedSelEnd &&
            trackedCompStart in 0..<trackedCompEnd &&
            trackedCompEnd <= snapshot.text.length
        ) {
            return snapshot.copy(compositionStart = trackedCompStart, compositionEnd = trackedCompEnd)
        }
        clearTrackedComposition()
        return snapshot
    }

    private fun syncTrackedCompositionAfterCommit(expected: ImeBatchBuffer?) {
        if (expected == null || !expected.hasComposition) {
            clearTrackedComposition()
            return
        }
        val after = readDelegateSnapshot()
        if (after != null &&
            after.text == expected.text &&
            after.selectionStart == expected.selectionStart &&
            after.selectionEnd == expected.selectionEnd
        ) {
            trackedText = after.text
            trackedSelStart = after.selectionStart
            trackedSelEnd = after.selectionEnd
            trackedCompStart = expected.compositionStart
            trackedCompEnd = expected.compositionEnd
        } else {
            clearTrackedComposition()
        }
    }

    private inline fun mirrorOutsideBatchIfTracking(mutate: (ImeBatchBuffer) -> Unit, forward: () -> Boolean): Boolean {
        val base = if (hasTrackedComposition) snapshotWithTrackedComposition() else null
        val result = forward()
        if (result && base != null) {
            val expected = ImeBatchBuffer(
                initialText = base.text,
                initialSelectionStart = base.selectionStart,
                initialSelectionEnd = base.selectionEnd,
                initialCompositionStart = base.compositionStart,
                initialCompositionEnd = base.compositionEnd,
            )
            mutate(expected)
            syncTrackedCompositionAfterCommit(expected)
        } else {
            clearTrackedComposition()
        }
        return result
    }

    override fun beginBatchEdit(): Boolean {
        if (batchDepth == 0) {
            val snapshot = snapshotWithTrackedComposition()
            if (!super.beginBatchEdit()) return false
            batchDepth = 1
            if (snapshot != null) {
                batchBaseOffset = snapshot.baseOffset
                batchBuffer = ImeBatchBuffer(
                    initialText = snapshot.text,
                    initialSelectionStart = snapshot.selectionStart,
                    initialSelectionEnd = snapshot.selectionEnd,
                    initialCompositionStart = snapshot.compositionStart,
                    initialCompositionEnd = snapshot.compositionEnd,
                )
            } else {
                batchBaseOffset = 0
                batchBuffer = null
            }
            return true
        }
        if (!super.beginBatchEdit()) return false
        batchDepth++
        return true
    }

    override fun endBatchEdit(): Boolean {
        if (batchDepth <= 0) {
            batchDepth = 0
            batchBuffer = null
            batchBaseOffset = 0
            return super.endBatchEdit()
        }
        batchDepth--
        return if (batchDepth == 0) {
            val expected = batchBuffer
            batchBuffer = null
            batchBaseOffset = 0
            val result = super.endBatchEdit()
            syncTrackedCompositionAfterCommit(expected)
            result
        } else {
            super.endBatchEdit()
        }
    }

    override fun closeConnection() {
        batchDepth = 0
        batchBuffer = null
        batchBaseOffset = 0
        clearTrackedComposition()
        super.closeConnection()
    }

    override fun commitText(text: CharSequence?, newCursorPosition: Int): Boolean {
        if (text == null) return true
        val active = batchBuffer
        if (batchDepth > 0 && active != null) {
            active.commitText(text, newCursorPosition)
        } else {
            clearTrackedComposition()
        }
        return super.commitText(text, newCursorPosition)
    }

    @RequiresApi(Build.VERSION_CODES.TIRAMISU)
    override fun commitText(
        text: CharSequence,
        newCursorPosition: Int,
        textAttribute: TextAttribute?,
    ): Boolean {
        val active = batchBuffer
        if (batchDepth > 0 && active != null) {
            active.commitText(text, newCursorPosition)
        } else {
            clearTrackedComposition()
        }
        return super.commitText(text, newCursorPosition, textAttribute)
    }

    override fun setComposingText(text: CharSequence?, newCursorPosition: Int): Boolean {
        if (text == null) return true
        val active = batchBuffer
        if (batchDepth > 0 && active != null) {
            active.setComposingText(text, newCursorPosition)
            return super.setComposingText(text, newCursorPosition)
        }
        val base = snapshotWithTrackedComposition()
        val result = super.setComposingText(text, newCursorPosition)
        if (result && base != null) {
            val expected = ImeBatchBuffer(
                initialText = base.text,
                initialSelectionStart = base.selectionStart,
                initialSelectionEnd = base.selectionEnd,
                initialCompositionStart = base.compositionStart,
                initialCompositionEnd = base.compositionEnd,
            )
            expected.setComposingText(text, newCursorPosition)
            syncTrackedCompositionAfterCommit(expected)
        } else {
            clearTrackedComposition()
        }
        return result
    }

    @RequiresApi(Build.VERSION_CODES.TIRAMISU)
    override fun setComposingText(
        text: CharSequence,
        newCursorPosition: Int,
        textAttribute: TextAttribute?,
    ): Boolean {
        val active = batchBuffer
        if (batchDepth > 0 && active != null) {
            active.setComposingText(text, newCursorPosition)
            return super.setComposingText(text, newCursorPosition, textAttribute)
        }
        val base = snapshotWithTrackedComposition()
        val result = super.setComposingText(text, newCursorPosition, textAttribute)
        if (result && base != null) {
            val expected = ImeBatchBuffer(
                initialText = base.text,
                initialSelectionStart = base.selectionStart,
                initialSelectionEnd = base.selectionEnd,
                initialCompositionStart = base.compositionStart,
                initialCompositionEnd = base.compositionEnd,
            )
            expected.setComposingText(text, newCursorPosition)
            syncTrackedCompositionAfterCommit(expected)
        } else {
            clearTrackedComposition()
        }
        return result
    }

    override fun setComposingRegion(start: Int, end: Int): Boolean {
        val active = batchBuffer
        if (batchDepth > 0 && active != null) {
            active.setComposingRegion(start, end)
            return super.setComposingRegion(start, end)
        }
        val base = snapshotWithTrackedComposition()
        val result = super.setComposingRegion(start, end)
        if (result && base != null) {
            val expected = ImeBatchBuffer(
                initialText = base.text,
                initialSelectionStart = base.selectionStart,
                initialSelectionEnd = base.selectionEnd,
                initialCompositionStart = base.compositionStart,
                initialCompositionEnd = base.compositionEnd,
            )
            expected.setComposingRegion(start, end)
            syncTrackedCompositionAfterCommit(expected)
        } else {
            clearTrackedComposition()
        }
        return result
    }

    @RequiresApi(Build.VERSION_CODES.TIRAMISU)
    override fun setComposingRegion(start: Int, end: Int, textAttribute: TextAttribute?): Boolean {
        val active = batchBuffer
        if (batchDepth > 0 && active != null) {
            active.setComposingRegion(start, end)
            return super.setComposingRegion(start, end, textAttribute)
        }
        val base = snapshotWithTrackedComposition()
        val result = super.setComposingRegion(start, end, textAttribute)
        if (result && base != null) {
            val expected = ImeBatchBuffer(
                initialText = base.text,
                initialSelectionStart = base.selectionStart,
                initialSelectionEnd = base.selectionEnd,
                initialCompositionStart = base.compositionStart,
                initialCompositionEnd = base.compositionEnd,
            )
            expected.setComposingRegion(start, end)
            syncTrackedCompositionAfterCommit(expected)
        } else {
            clearTrackedComposition()
        }
        return result
    }

    override fun finishComposingText(): Boolean {
        val active = batchBuffer
        if (batchDepth > 0 && active != null) {
            active.finishComposingText()
        } else {
            clearTrackedComposition()
        }
        return super.finishComposingText()
    }

    override fun deleteSurroundingText(beforeLength: Int, afterLength: Int): Boolean {
        val safeBefore = beforeLength.coerceAtLeast(0)
        val safeAfter = afterLength.coerceAtLeast(0)
        val active = batchBuffer
        if (batchDepth > 0 && active != null) {
            active.deleteSurroundingText(safeBefore, safeAfter)
            return super.deleteSurroundingText(safeBefore, safeAfter)
        }
        return mirrorOutsideBatchIfTracking(
            mutate = { it.deleteSurroundingText(safeBefore, safeAfter) },
            forward = { super.deleteSurroundingText(safeBefore, safeAfter) },
        )
    }

    override fun deleteSurroundingTextInCodePoints(beforeLength: Int, afterLength: Int): Boolean {
        val safeBefore = beforeLength.coerceAtLeast(0)
        val safeAfter = afterLength.coerceAtLeast(0)
        val active = batchBuffer
        if (batchDepth > 0 && active != null) {
            active.deleteSurroundingTextInCodePoints(safeBefore, safeAfter)
            return super.deleteSurroundingTextInCodePoints(safeBefore, safeAfter)
        }
        return mirrorOutsideBatchIfTracking(
            mutate = { it.deleteSurroundingTextInCodePoints(safeBefore, safeAfter) },
            forward = { super.deleteSurroundingTextInCodePoints(safeBefore, safeAfter) },
        )
    }

    override fun setSelection(start: Int, end: Int): Boolean {
        val active = batchBuffer
        if (batchDepth > 0 && active != null) {
            // Match BaseInputConnection.setSelection: ignore out-of-bounds/negative indices instead of clamping.
            if (!active.setSelection(start, end)) return true
            return super.setSelection(start, end)
        }
        if (start < 0 || end < 0) return true
        val snapshot = snapshotWithTrackedComposition()
        if (snapshot != null &&
            (start > snapshot.text.length || end > snapshot.text.length)
        ) {
            return true
        }
        return mirrorOutsideBatchIfTracking(
            mutate = { val _ = it.setSelection(start, end) },
            forward = { super.setSelection(start, end) },
        )
    }

    @RequiresApi(Build.VERSION_CODES.UPSIDE_DOWN_CAKE)
    override fun replaceText(
        start: Int,
        end: Int,
        text: CharSequence,
        newCursorPosition: Int,
        textAttribute: TextAttribute?,
    ): Boolean {
        require(start >= 0 && end >= 0) { "start and end must be non-negative: start=$start, end=$end" }
        if (!beginBatchEdit()) return false
        return try {
            val _ = finishComposingText()
            val len = batchBuffer?.length ?: readDelegateSnapshot()?.text?.length
            val cStart = len?.let { start.coerceAtMost(it) } ?: start
            val cEnd = len?.let { end.coerceAtMost(it) } ?: end
            val _ = setSelection(minOf(cStart, cEnd), maxOf(cStart, cEnd))
            commitText(text, newCursorPosition, textAttribute)
        } finally {
            val _ = endBatchEdit()
        }
    }

    override fun performContextMenuAction(id: Int): Boolean {
        if (id == android.R.id.selectAll) {
            val active = batchBuffer
            if (batchDepth > 0 && active != null) {
                val _ = active.setSelection(0, active.length)
                return super.performContextMenuAction(id)
            }
            val base = if (hasTrackedComposition) snapshotWithTrackedComposition() else null
            val result = super.performContextMenuAction(id)
            if (base != null) {
                val expected = ImeBatchBuffer(
                    initialText = base.text,
                    initialSelectionStart = base.selectionStart,
                    initialSelectionEnd = base.selectionEnd,
                    initialCompositionStart = base.compositionStart,
                    initialCompositionEnd = base.compositionEnd,
                )
                val _ = expected.setSelection(0, expected.length)
                syncTrackedCompositionAfterCommit(expected)
            }
            return result
        }
        return super.performContextMenuAction(id)
    }

    override fun getTextBeforeCursor(n: Int, flags: Int): CharSequence? {
        require(n >= 0) { "n must be non-negative: $n" }
        val active = batchBuffer
        if (batchDepth > 0 && active != null) {
            return active.textBeforeCursor(n)
        }
        return super.getTextBeforeCursor(n, flags)
    }

    override fun getTextAfterCursor(n: Int, flags: Int): CharSequence? {
        require(n >= 0) { "n must be non-negative: $n" }
        val active = batchBuffer
        if (batchDepth > 0 && active != null) {
            return active.textAfterCursor(n)
        }
        return super.getTextAfterCursor(n, flags)
    }

    override fun getSelectedText(flags: Int): CharSequence? {
        val active = batchBuffer
        if (batchDepth > 0 && active != null) {
            return active.selectedText()
        }
        return super.getSelectedText(flags)
    }

    override fun getCursorCapsMode(reqModes: Int): Int {
        val active = batchBuffer
        if (batchDepth > 0 && active != null) {
            return active.cursorCapsMode(reqModes)
        }
        return super.getCursorCapsMode(reqModes)
    }

    override fun getExtractedText(request: ExtractedTextRequest?, flags: Int): ExtractedText? {
        val wantsMonitor = (flags and InputConnection.GET_EXTRACTED_TEXT_MONITOR) != 0
        if (wantsMonitor) {
            monitorEnabled = true
            monitorRequest = request
        }
        val active = batchBuffer
        if (batchDepth > 0 && active != null) {
            if (wantsMonitor) {
                val _ = super.getExtractedText(request, flags)
            }
            return active.toExtractedText(batchBaseOffset)
        }
        return queryDelegateExtractedText(request, flags)
    }

    @RequiresApi(Build.VERSION_CODES.S)
    override fun getSurroundingText(beforeLength: Int, afterLength: Int, flags: Int): SurroundingText? {
        require(beforeLength >= 0 && afterLength >= 0) {
            "beforeLength and afterLength must be non-negative: before=$beforeLength, after=$afterLength"
        }
        val active = batchBuffer
        if (batchDepth > 0 && active != null) {
            return active.toSurroundingText(beforeLength, afterLength, batchBaseOffset)
        }
        val snapshot = readDelegateSnapshot() ?: return super.getSurroundingText(beforeLength, afterLength, flags)
        return ImeBatchBuffer(
            initialText = snapshot.text,
            initialSelectionStart = snapshot.selectionStart,
            initialSelectionEnd = snapshot.selectionEnd,
        ).toSurroundingText(beforeLength, afterLength, snapshot.baseOffset)
    }

    companion object {
        private const val FALLBACK_CONTEXT_CHARS = 1_000_000
    }
}
