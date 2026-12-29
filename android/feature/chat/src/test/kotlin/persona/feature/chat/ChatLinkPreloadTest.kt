package persona.feature.chat

import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.currentStateAsState
import androidx.lifecycle.compose.rememberLifecycleOwner
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.util.ReflectionHelpers
import persona.core.contracts.LarkFeatures

/** The pages loaded ahead for a chat's links, in a real activity: it leaves the screen and comes back, or only the chat's tab does. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class ChatLinkPreloadTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val link = "https://example.invalid/articles/ahead"
    private val made = mutableListOf<RecordingWebView>()
    private val tabShown = mutableStateOf(true)
    private val scenario get() = rule.activityRule.scenario
    private val pool by lazy {
        ChatWebViewPool(rule.activity, NoWebFeatures) { context -> RecordingWebView(context).also { made += it } }.also {
            // Loading ahead waits for the engine, which starts on a thread of its own; here it counts as started.
            val _ = ReflectionHelpers.getField<CompletableDeferred<Unit>>(it, "startup").complete(Unit)
        }
    }

    @Before fun open() = rule.setContent {
        // As the shell's tabs do (ShellTabLifecycle): a hidden tab's page stays composed, and its lifecycle stops.
        val tab = rememberLifecycleOwner(maxLifecycle = if (tabShown.value) Lifecycle.State.RESUMED else Lifecycle.State.CREATED)
        CompositionLocalProvider(LocalLifecycleOwner provides tab) {
            ChatLinkHostEffects(pool, rule.activity, tab.lifecycle, url = null) {}
            val state by tab.lifecycle.currentStateAsState()
            ChatLinkPrefetch(listOf(link), isScrolling = false, scrolling = null, state, pool, mutableStateOf(null), LarkFeatures.All, manager = null)
        }
    }

    @After fun close() = pool.destroy()

    private fun loadedAhead(): RecordingWebView {
        rule.waitUntil("a page loaded ahead", 5_000) { pool.existing(link) != null }
        return pool.existing(link) as RecordingWebView
    }

    private fun showTab(shown: Boolean) {
        rule.runOnIdle { tabShown.value = shown }
        rule.mainClock.advanceTimeBy(5_000)
        rule.waitForIdle()
    }

    @Test fun offTheScreenNothingIsKeptOrLoadedAheadUntilTheAppIsBack() {
        val first = loadedAhead()

        // Leaving pauses the activity some time before it stops it, which begins the wait before loading anew.
        scenario.moveToState(Lifecycle.State.STARTED)
        rule.mainClock.advanceTimeBy(300)
        assertEquals(0, first.destroyCalls)
        scenario.moveToState(Lifecycle.State.CREATED)
        assertEquals(1, first.destroyCalls)
        rule.mainClock.advanceTimeBy(5_000)
        rule.waitForIdle()
        assertNull(pool.existing(link))

        scenario.moveToState(Lifecycle.State.RESUMED)
        assertEquals(0, loadedAhead().destroyCalls)
    }

    @Test fun aHiddenTabKeepsThePageUntilTheAppLeavesTheScreen() {
        val first = loadedAhead()

        repeat(3) {
            showTab(false)
            showTab(true)
        }
        assertSame(first, pool.existing(link))
        assertEquals(0, first.destroyCalls)
        assertEquals(1, made.size)

        showTab(false)
        scenario.moveToState(Lifecycle.State.CREATED)
        assertEquals(1, first.destroyCalls)
        scenario.moveToState(Lifecycle.State.RESUMED)
        showTab(false)
        assertNull(pool.existing(link))

        showTab(true)
        assertEquals(0, loadedAhead().destroyCalls)
        assertEquals(2, made.size)
    }
}
