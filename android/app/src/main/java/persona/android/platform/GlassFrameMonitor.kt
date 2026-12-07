package persona.android.platform

import android.os.Handler
import android.os.HandlerThread
import android.util.Log
import android.view.FrameMetrics
import android.view.Window
import androidx.activity.ComponentActivity
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleOwner
import persona.core.designsystem.GlassLevel
import persona.core.designsystem.GlassThrottle

/**
 * Lowers the glass style one step (refraction → blur → opaque) when drawing it keeps missing frames.
 * Frames only arrive while something moves, so the window is mostly scrolling and animation. Severe sustained jank
 * lowers after 120 frames; the looser 240-frame threshold keeps a few slow frames while a page opens from costing the effect.
 */
object GlassFrameMonitor {
    private const val WINDOW = 240
    private const val EARLY_WINDOW = 120
    private const val EARLY_JANK_SHARE = 0.60
    private const val JANK_SHARE = 0.30
    private const val IDLE_GAP_NS = 500_000_000L

    private fun budgetNs(refreshRate: Float) = (1_000_000_000.0 / refreshRate.coerceAtLeast(30f)).toLong()

    /** Rolling samples let a slow stretch follow a smooth one without waiting for the next batch. */
    internal class FrameWindow(refreshRate: Float) {
        private val samples = BooleanArray(WINDOW)
        private var budget = budgetNs(refreshRate)
        private var nextSample = 0
        private var frames = 0
        private var janky = 0
        private var earlyJanky = 0
        private var currentLevel = GlassLevel.Liquid
        private var currentEvaluation = 0L
        private var lastVsyncNs = 0L

        fun add(
            durationNs: Long,
            refreshRate: Float,
            level: GlassLevel = GlassLevel.Liquid,
            firstDraw: Boolean = false,
            evaluation: Long = 0,
            intendedVsyncNs: Long = 0,
        ): Boolean {
            val updated = budgetNs(refreshRate)
            val resumedAfterIdle = intendedVsyncNs > 0 && lastVsyncNs > 0 && intendedVsyncNs - lastVsyncNs >= IDLE_GAP_NS
            if (firstDraw || updated != budget || level != currentLevel || evaluation != currentEvaluation || resumedAfterIdle) {
                clear()
                budget = updated
                currentLevel = level
                currentEvaluation = evaluation
            }
            if (firstDraw || level == GlassLevel.Solid || durationNs <= 0) return false
            lastVsyncNs = maxOf(lastVsyncNs, intendedVsyncNs)

            val earlyExpiry = (nextSample + WINDOW - EARLY_WINDOW) % WINDOW
            if (frames >= EARLY_WINDOW && samples[earlyExpiry]) earlyJanky--
            if (frames == WINDOW && samples[nextSample]) janky--
            val slow = durationNs > budget * 3 / 2
            samples[nextSample] = slow
            if (slow) {
                earlyJanky++
                janky++
            }
            nextSample = (nextSample + 1) % WINDOW
            frames = minOf(frames + 1, WINDOW)
            val lower = (frames >= EARLY_WINDOW && earlyJanky > EARLY_WINDOW * EARLY_JANK_SHARE) ||
                (frames == WINDOW && janky > WINDOW * JANK_SHARE)
            if (lower) clear()
            return lower
        }

        fun clear() {
            nextSample = 0
            frames = 0
            janky = 0
            earlyJanky = 0
            lastVsyncNs = 0L
        }
    }

    fun attach(activity: ComponentActivity, deviceLevel: () -> GlassLevel, enabled: () -> Boolean) {
        val thread = HandlerThread("glass-frames").apply { start() }
        val handler = Handler(thread.looper)
        val window = FrameWindow(activity.display?.refreshRate ?: 60f)
        val listener = Window.OnFrameMetricsAvailableListener { _, metrics, _ ->
            if (!enabled()) {
                window.clear()
                return@OnFrameMetricsAvailableListener
            }
            val evaluation = GlassThrottle.evaluation
            val level = maxOf(deviceLevel(), GlassThrottle.ceiling.value)
            val lower = window.add(
                metrics.getMetric(FrameMetrics.TOTAL_DURATION),
                activity.display?.refreshRate ?: 60f,
                level,
                firstDraw = metrics.getMetric(FrameMetrics.FIRST_DRAW_FRAME) == 1L,
                evaluation = evaluation,
                intendedVsyncNs = metrics.getMetric(FrameMetrics.INTENDED_VSYNC_TIMESTAMP),
            )
            if (lower) {
                activity.runOnUiThread {
                    if (!activity.lifecycle.currentState.isAtLeast(Lifecycle.State.STARTED) ||
                        !enabled() || evaluation != GlassThrottle.evaluation
                    ) return@runOnUiThread
                    val device = deviceLevel()
                    if (maxOf(device, GlassThrottle.ceiling.value) == level) {
                        GlassThrottle.lower(device)
                        Log.i("PersonaGlass", "glass lowered by the current frame window")
                    }
                }
            }
        }
        activity.window.addOnFrameMetricsAvailableListener(listener, handler)
        activity.lifecycle.addObserver(object : DefaultLifecycleObserver {
            override fun onStop(owner: LifecycleOwner) {
                handler.post(window::clear)
            }

            override fun onDestroy(owner: LifecycleOwner) {
                activity.window.removeOnFrameMetricsAvailableListener(listener)
                thread.quitSafely()
            }
        })
    }
}
