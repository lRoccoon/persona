package persona.core.designsystem

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Test

class SheetSettleTest {
    @Test fun keyboardFramesNeverResettleTheSheet() {
        val settle = SheetSettle()
        assertEquals(true, settle.grew(1600))
        // The keyboard slides in (the sheet's window shrinks frame by frame), then out again to the opened height.
        val frames = (1600 downTo 900 step 50) + (900..1600 step 50)
        assertEquals(emptyList<Int>(), frames.filter(settle::grew))
    }

    @Test fun contentThatLoadsMoreResettlesOncePerNewHeight() {
        val settle = SheetSettle()
        assertEquals(listOf(400, 900), listOf(400, 400, 380, 900, 900, 700, 900).filter(settle::grew))
    }

    @Test fun zeroHeightBeforeFirstLayoutDoesNotSettle() {
        assertEquals(false, SheetSettle().grew(0))
    }

    @Test fun initialZeroRequestNeverExpands() = runTest {
        var frames = 0
        var expands = 0
        settleExpandedSheet(
            request = 0,
            awaitFrame = { frames += 1 },
            isAnimationRunning = MutableStateFlow(false),
            shouldExpand = { true },
            expand = { expands += 1 },
        )
        assertEquals(0, frames)
        assertEquals(0, expands)
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test fun imeDismissalGrowthCoalescesAndWaitsForIdleAnimationBeforeExpandingOnce() = runTest {
        val settle = SheetSettle()
        val animating = MutableStateFlow(true)
        var targetExpanded = true
        var expands = 0
        var request = 0
        var effect: Job? = null
        var nextFrame = CompletableDeferred<Unit>()

        // Opening a sheet while the keyboard is up grows available height frame by frame as the keyboard closes.
        for (height in 900..1600 step 100) {
            if (settle.grew(height) && targetExpanded) {
                request += 1
                val currentRequest = request
                val frameGate = CompletableDeferred<Unit>()
                nextFrame = frameGate
                effect?.cancel()
                effect = launch {
                    settleExpandedSheet(
                        request = currentRequest,
                        awaitFrame = { frameGate.await() },
                        isAnimationRunning = animating,
                        shouldExpand = { targetExpanded },
                        expand = { expands += 1 },
                    )
                }
                runCurrent()
            }
        }

        assertEquals(8, request)
        assertEquals(0, expands)

        // Layout frames finish coalescing, but the sheet's opening animation is still in flight.
        val _ = nextFrame.complete(Unit)
        runCurrent()
        assertEquals(0, expands)

        // Once the opening animation stops, expand() runs exactly once from rest.
        animating.value = false
        runCurrent()
        assertEquals(1, expands)
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test fun dismissalDuringInFlightAnimationSkipsQueuedExpand() = runTest {
        val animating = MutableStateFlow(true)
        var targetExpanded = true
        var expands = 0
        val job = launch {
            settleExpandedSheet(
                request = 1,
                awaitFrame = {},
                isAnimationRunning = animating,
                shouldExpand = { targetExpanded },
                expand = { expands += 1 },
            )
        }
        runCurrent()
        assertEquals(0, expands)

        targetExpanded = false
        animating.value = false
        runCurrent()
        job.join()
        assertEquals(0, expands)
    }
}
