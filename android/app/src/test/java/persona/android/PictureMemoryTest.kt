package persona.android

import android.app.Application
import android.content.ComponentCallbacks2
import android.content.Context
import android.graphics.Bitmap
import android.os.Looper
import androidx.activity.ComponentActivity
import androidx.lifecycle.ProcessLifecycleOwner
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import coil3.ImageLoader
import coil3.asImage
import coil3.memory.MemoryCache
import java.time.Duration
import kotlinx.coroutines.runBlocking
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import org.robolectric.util.ReflectionHelpers
import org.robolectric.util.ReflectionHelpers.ClassParameter
import persona.core.designsystem.FileThumbnails
import persona.core.designsystem.MarkdownRenderer
import persona.feature.chat.ChatImageLoaders

/** Which decoded pictures the process still holds once the app has left the screen, and after the system's memory callbacks. */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], application = Application::class)
class PictureMemoryTest {
    private val app = ApplicationProvider.getApplicationContext<Application>()

    @Before fun fill() {
        MarkdownRenderer.put(MarkdownRenderer.Kind.Mermaid, "flowchart TD", dark = false, points = 12f, density = 1f, bitmap = picture())
        runBlocking { val _ = FileThumbnails.picture("page", 64) { png } }
        assertEquals(listOf("diagram", "thumbnail"), held())
    }

    @After fun forget() {
        app.unregisterComponentCallbacks(PictureMemory)
        ProcessLifecycleOwner.get().lifecycle.removeObserver(PictureMemory)
        MarkdownRenderer.trimMemory()
        FileThumbnails.clear()
    }

    private fun picture() = Bitmap.createBitmap(8, 8, Bitmap.Config.ARGB_8888)
    private val png = java.io.ByteArrayOutputStream().also { picture().compress(Bitmap.CompressFormat.PNG, 100, it) }.toByteArray()
    private fun held() = listOfNotNull(
        "diagram".takeIf { MarkdownRenderer.cached(MarkdownRenderer.Kind.Mermaid, "flowchart TD", dark = false, points = 12f, density = 1f) != null },
        "thumbnail".takeIf { FileThumbnails.cached("page") != null },
    )
    private fun chatLoader() = ImageLoader.Builder(app).build().also {
        it.memoryCache?.set(MemoryCache.Key("image"), MemoryCache.Value(picture().asImage()))
    }
    private fun settle() = shadowOf(Looper.getMainLooper()).idleFor(Duration.ofSeconds(2))

    /** As while the resident connection's foreground service runs: the system sends no memory callback. */
    @Test fun offTheScreenWhatIsAlsoOnDiskGoesWithoutAMemoryCallback() {
        // androidx.startup does this once a process, for the application of whichever test came first.
        ReflectionHelpers.callInstanceMethod<Unit>(ProcessLifecycleOwner.Companion, "init\$lifecycle_process",
            ClassParameter.from(Context::class.java, app))
        val chat = ChatImageLoaders()
        val chatImages = checkNotNull(chat.get("pairing", this, ::chatLoader).memoryCache)
        PictureMemory.start(app) { chat.trimMemory() }
        val activity = Robolectric.buildActivity(ComponentActivity::class.java).setup()
        settle()
        assertEquals("on the screen", listOf("diagram", "thumbnail"), held())
        activity.recreate()
        settle()
        assertEquals("turned", listOf("diagram", "thumbnail"), held())
        activity.pause()
        settle()
        assertEquals("behind another window", listOf("diagram", "thumbnail"), held())
        assertTrue(chatImages.size > 0)
        activity.stop()
        settle()
        assertEquals("off the screen", listOf("thumbnail"), held())
        assertEquals("chat images off the screen", 0L, chatImages.size)
        activity.destroy()
    }

    @Test fun atUiHiddenOnlyWhatIsAlsoOnDiskGoes() {
        PictureMemory.start(app) {}
        app.onTrimMemory(ComponentCallbacks2.TRIM_MEMORY_UI_HIDDEN)
        assertEquals(listOf("thumbnail"), held())
    }

    @Test fun whenTheSystemMayReclaimTheProcessEveryPictureGoes() {
        PictureMemory.start(app) {}
        app.onTrimMemory(ComponentCallbacks2.TRIM_MEMORY_BACKGROUND)
        assertEquals(emptyList<String>(), held())
    }

    @Test fun shortOfMemoryEveryPictureGoes() {
        PictureMemory.start(app) {}
        app.onLowMemory()
        assertEquals(emptyList<String>(), held())
    }

    @Test @Config(application = PersonaApp::class) fun theAppStartsIt() {
        try {
            app.onTrimMemory(ComponentCallbacks2.TRIM_MEMORY_UI_HIDDEN)
            assertEquals(listOf("thumbnail"), held())
        } finally {
            app.onTerminate()
        }
    }

    @Test @Config(application = PersonaApp::class) fun theAppsChatImagesGoToo() {
        val app = app as PersonaApp
        try {
            val chat = ReflectionHelpers.getField<ChatImageLoaders>(app.chatData.storage, "imageLoaders")
            val chatImages = checkNotNull(chat.get("pairing", this, ::chatLoader).memoryCache)
            assertTrue(chatImages.size > 0)
            PictureMemory.onStop(ProcessLifecycleOwner.get())
            assertEquals(0L, chatImages.size)
        } finally {
            app.onTerminate()
        }
    }
}
