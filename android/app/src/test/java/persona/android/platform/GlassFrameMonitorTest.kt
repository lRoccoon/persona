package persona.android.platform

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.designsystem.GlassLevel

class GlassFrameMonitorTest {
    @Test fun requiresMoreThanSixtyPercentSlowFramesInTheFirst120() {
        val atBoundary = GlassFrameMonitor.FrameWindow(refreshRate = 60f)
        val aboveBoundary = GlassFrameMonitor.FrameWindow(refreshRate = 60f)
        for (window in listOf(atBoundary, aboveBoundary)) {
            repeat(72) { assertFalse(window.add(SLOW, 60f)) }
            repeat(47) { assertFalse(window.add(SMOOTH, 60f)) }
        }

        assertFalse(atBoundary.add(SMOOTH, 60f))
        assertTrue(aboveBoundary.add(SLOW, 60f))
    }

    @Test fun requiresMoreThanThirtyPercentSlowFramesInTheLast240() {
        val atBoundary = GlassFrameMonitor.FrameWindow(refreshRate = 60f)
        val aboveBoundary = GlassFrameMonitor.FrameWindow(refreshRate = 60f)
        for (window in listOf(atBoundary, aboveBoundary)) {
            repeat(72) { assertFalse(window.add(SLOW, 60f)) }
            repeat(167) { assertFalse(window.add(SMOOTH, 60f)) }
        }

        assertFalse(atBoundary.add(SMOOTH, 60f))
        assertTrue(aboveBoundary.add(SLOW, 60f))
    }

    @Test fun respondsToSustainedJankAfterAHealthyStretchWithoutWaitingForAnotherBatch() {
        val window = GlassFrameMonitor.FrameWindow(refreshRate = 60f)
        repeat(150) { assertFalse(window.add(SMOOTH, 60f)) }
        repeat(72) { assertFalse(window.add(SLOW, 60f)) }

        assertTrue(window.add(SLOW, 60f))
    }

    @Test fun oldSlowSamplesExpireFromTheRollingWindow() {
        val window = GlassFrameMonitor.FrameWindow(refreshRate = 60f)
        repeat(72) { assertFalse(window.add(SLOW, 60f)) }
        repeat(240) { assertFalse(window.add(SMOOTH, 60f)) }
        repeat(72) { assertFalse(window.add(SLOW, 60f)) }

        assertTrue(window.add(SLOW, 60f))
    }

    @Test fun idleGapSeparatesSlowBurstsFromSustainedJank() {
        val window = GlassFrameMonitor.FrameWindow(refreshRate = 60f)
        var vsyncNs = SLOW
        repeat(80) {
            assertFalse(window.add(SLOW, 60f, intendedVsyncNs = vsyncNs))
            vsyncNs += SLOW
        }

        vsyncNs += 500_000_000L
        repeat(119) {
            assertFalse(window.add(SLOW, 60f, intendedVsyncNs = vsyncNs))
            vsyncNs += SLOW
        }
        assertTrue(window.add(SLOW, 60f, intendedVsyncNs = vsyncNs))
    }

    @Test fun refreshRateDropImmediatelyClearsTheWindowAndAcceptsNormal60HzFrames() {
        val window = GlassFrameMonitor.FrameWindow(refreshRate = 120f)
        repeat(119) { assertFalse(window.add(SMOOTH, 120f)) }

        repeat(240) { assertFalse(window.add(SMOOTH, 60f)) }
    }

    @Test fun firstDrawAndBriefPageTransitionDoNotLowerGlass() {
        val window = GlassFrameMonitor.FrameWindow(refreshRate = 60f)
        repeat(119) { assertFalse(window.add(SLOW, 60f)) }
        assertFalse(window.add(SLOW, 60f, firstDraw = true))

        repeat(30) { assertFalse(window.add(SLOW, 60f)) }
        repeat(240) { assertFalse(window.add(SMOOTH, 60f)) }
    }

    @Test fun solidEffectiveLevelDiscardsSamplesAndDoesNotCountNewOnes() {
        val window = GlassFrameMonitor.FrameWindow(refreshRate = 60f)
        repeat(119) { assertFalse(window.add(SLOW, 60f)) }
        repeat(240) { assertFalse(window.add(SLOW, 60f, level = GlassLevel.Solid)) }

        repeat(119) { assertFalse(window.add(SLOW, 60f)) }
        assertTrue(window.add(SLOW, 60f))
    }

    @Test fun aFreshEvaluationOrAnActivityStopDiscardsThePreviousWindow() {
        val window = GlassFrameMonitor.FrameWindow(refreshRate = 60f)
        repeat(119) { assertFalse(window.add(SLOW, 60f)) }
        repeat(119) { assertFalse(window.add(SLOW, 60f, evaluation = 1)) }

        window.clear()

        repeat(119) { assertFalse(window.add(SLOW, 60f, evaluation = 1)) }
        assertTrue(window.add(SLOW, 60f, evaluation = 1))
    }

    private companion object {
        const val SMOOTH = 17_000_000L
        const val SLOW = 34_000_000L
    }
}
