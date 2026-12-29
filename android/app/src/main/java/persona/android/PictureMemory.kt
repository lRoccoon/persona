package persona.android

import android.app.Application
import android.content.ComponentCallbacks2
import android.content.res.Configuration
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import androidx.lifecycle.ProcessLifecycleOwner
import persona.core.designsystem.FileThumbnails
import persona.core.designsystem.MarkdownRenderer
import persona.feature.chat.ChatPictureMemory

/**
 * The decoded pictures kept for scrolling back give way when nobody looks at them (#48554). Once the app has left the screen
 * go those the phone also has on disk; when the system may reclaim the process or is short of memory, also those a computer
 * would have to send again. What a page shows, it holds itself.
 *
 * The app's own lifecycle says when it has left the screen: Android sends TRIM_MEMORY_UI_HIDDEN and TRIM_MEMORY_BACKGROUND
 * only to processes less important than one with a foreground service, which the resident connection is. While it runs, the
 * pictures a computer would have to send again normally stay until [onLowMemory].
 */
internal object PictureMemory : ComponentCallbacks2, DefaultLifecycleObserver {
    private var trimChatImages: () -> Unit = {}

    /** [trimChatImages] lets go of the chats' decoded images, whose loaders the app's chat storage owns. */
    fun start(app: Application, trimChatImages: () -> Unit) {
        this.trimChatImages = trimChatImages
        app.registerComponentCallbacks(this)
        ProcessLifecycleOwner.get().lifecycle.addObserver(this)
    }

    /** The app has left the screen. Coil clears the chats' images itself, but only at TRIM_MEMORY_BACKGROUND or low memory. */
    override fun onStop(owner: LifecycleOwner) {
        trimStored()
        trimChatImages()
    }

    override fun onTrimMemory(level: Int) {
        if (level < ComponentCallbacks2.TRIM_MEMORY_UI_HIDDEN) return
        trimStored()
        if (level < ComponentCallbacks2.TRIM_MEMORY_BACKGROUND) return
        FileThumbnails.trimMemory()
        ChatPictureMemory.trimPhotos()
    }

    private fun trimStored() {
        MarkdownRenderer.trimMemory()
        ChatPictureMemory.trimReplyPictures()
    }

    override fun onConfigurationChanged(newConfig: Configuration) = Unit

    @Deprecated("Superseded by onTrimMemory")
    override fun onLowMemory() = onTrimMemory(ComponentCallbacks2.TRIM_MEMORY_BACKGROUND)
}
