package persona.feature.chat

import android.content.Context
import androidx.activity.ComponentActivity
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config

/** What takes a page away: not its slot leaving and re-entering composition; the host leaving the screen, unless the page is shown. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class ChatLinkWebSlotTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val link = "https://example.invalid/articles/original"
    private val context: Context get() = ApplicationProvider.getApplicationContext()
    private val pool = ChatWebViewPool(context, NoWebFeatures) { RecordingWebView(it) }

    @After fun close() = pool.destroy()

    @Test fun theHeldViewIsStillTheLiveOneWhenTheSlotComesBack() {
        val view = pool.acquire(link) as RecordingWebView
        val shown = mutableStateOf(true)
        rule.setContent { if (shown.value) ChatLinkWebSlot(view) }
        rule.runOnIdle { assertNotNull(view.parent) }

        rule.runOnIdle { shown.value = false }
        rule.waitForIdle()
        // The slot going away only detached the view: the pool still holds it and nothing destroyed it.
        rule.runOnIdle {
            assertEquals(0, view.destroyCalls)
            assertSame(view, pool.existing(link))
        }

        rule.runOnIdle { shown.value = true }
        rule.waitForIdle()
        rule.runOnIdle {
            assertNotNull(view.parent)
            assertEquals(0, view.destroyCalls)
            assertSame(view, pool.existing(link))
            assertEquals(listOf(link), view.loads)
        }
    }

    /** As while the resident connection's foreground service runs: the system sends no memory callback. */
    @Test fun offTheScreenOnlyTheShownPageStays() {
        val ahead = "https://example.invalid/articles/ahead"
        val scenario = rule.activityRule.scenario
        rule.setContent { ChatLinkHostEffects(pool, LocalContext.current, LocalLifecycleOwner.current.lifecycle, url = link) {} }
        val (shown, waiting) = rule.runOnIdle {
            val shown = pool.acquire(link) as RecordingWebView
            pool.activate(shown)
            pool.preload(ahead)
            shown to pool.existing(ahead) as RecordingWebView
        }

        scenario.moveToState(Lifecycle.State.STARTED)
        assertEquals(0, waiting.destroyCalls)

        scenario.moveToState(Lifecycle.State.CREATED)
        assertEquals(1, waiting.destroyCalls)
        assertNull(pool.existing(ahead))
        assertEquals(0, shown.destroyCalls)
        assertSame(shown, pool.existing(link))
    }
}
