package persona.core.designsystem

import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.first

/** How long the ambient light keeps moving after the last input that reached the app: five seconds. */
internal const val AmbientIdleAfterNanos = 5_000_000_000L
internal const val GlassScrollSettleMillis = 200L

/**
 * The ambient light's timeline. The light holds still while scrolling and after [idleAfterNanos] without
 * input, and resumes from the same phase. All panes read one clock and draw the same phase.
 *
 * Light time = `at - offset`, never below [floor]. Stopping holds `at` at the deadline; resuming adds the pause to
 * `offset` and keeps the stopped value as [floor], so a frame stamped slightly before the input that resumed it
 * cannot step the light back. [now] and the frame times passed to [activeNanos] share a monotonic timeline.
 */
internal class AmbientClock(
    private val idleAfterNanos: Long = AmbientIdleAfterNanos,
    private val now: () -> Long = System::nanoTime,
) {
    private var lastInput = now()
    private var offset = 0L
    private var floor = Long.MIN_VALUE
    private var scrollPausedAt = 0L
    private var scrollingCount = 0
    var isScrolling by mutableStateOf(false)
        private set
    /** Bumped each time the clock resumes, for the light's loops parked in [awaitActivity]. */
    private val wakes = MutableStateFlow(0)

    /** Input reached the app at [at]: keep moving, or carry on from where the light stopped. */
    @Synchronized
    fun touch(at: Long = now()) {
        val deadline = lastInput + idleAfterNanos
        if (!isScrolling && at >= deadline) {
            floor = deadline - offset
            offset += at - deadline
            wakes.value += 1
        }
        if (at > lastInput) lastInput = at
    }

    /** A scroll holds the clock until its last observer settles or leaves composition. */
    internal suspend fun trackScroll(scrolling: Flow<Boolean>) {
        var paused = false
        try {
            scrolling.collectLatest { active ->
                if (active && !paused) {
                    pauseForScroll()
                    paused = true
                } else if (!active && paused) {
                    delay(GlassScrollSettleMillis)
                    resumeAfterScroll()
                    paused = false
                }
            }
        } finally {
            if (paused) resumeAfterScroll()
        }
    }

    @Synchronized
    private fun pauseForScroll() {
        if (scrollingCount++ == 0) {
            scrollPausedAt = minOf(now(), lastInput + idleAfterNanos)
            isScrolling = true
        }
    }

    @Synchronized
    private fun resumeAfterScroll() {
        if (--scrollingCount == 0) {
            val at = now()
            floor = maxOf(floor, scrollPausedAt - offset)
            offset += at - scrollPausedAt
            lastInput = maxOf(lastInput, at)
            isScrolling = false
            wakes.value += 1
        }
    }

    /** Whether the light's current phase is held. */
    @Synchronized
    fun isIdle(at: Long): Boolean = isScrolling || at >= lastInput + idleAfterNanos

    /** Nanoseconds of light time at the clock reading [at]. */
    @Synchronized
    fun activeNanos(at: Long): Long {
        val stop = if (isScrolling) scrollPausedAt else lastInput + idleAfterNanos
        return maxOf(floor, minOf(at, stop) - offset)
    }

    /** Returns when the clock is moving. Requests no frames. */
    suspend fun awaitActivity() {
        while (true) {
            val seen = wakes.value
            if (!isIdle(now())) return
            wakes.first { it != seen }
        }
    }

    companion object {
        /** The app's one clock: every [AmbientLight] reads it and the activities report input to it. */
        val Shared = AmbientClock()
    }
}

/**
 * Input reached the app (a touch, a key, a mouse wheel or touchpad, the app coming to the front): the ambient light
 * keeps moving for another five seconds, or starts again from where it stopped. Activities that show pages call it.
 */
fun keepAmbientLightMoving() = AmbientClock.Shared.touch()
