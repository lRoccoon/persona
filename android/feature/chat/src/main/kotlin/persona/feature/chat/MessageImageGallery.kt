package persona.feature.chat

import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.produceState
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.snapshotFlow
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.conflate
import kotlinx.coroutines.withContext
import persona.core.contracts.api.ReplyImageSource
import persona.core.designsystem.ViewerImage
import persona.core.domain.PathRefs

internal class MessageImageEntry(
    val canonicalKey: String,
    val picture: ReplyPicture,
    val ownReply: Boolean,
)

/**
 * Coordinates all images referenced across a single reply message (Markdown web/local images, backtick image paths,
 * and bare local image file chips) so tapping any thumbnail, inline path link, or image capsule opens [ChatImageViewer]
 * with the full deduplicated image list in message appearance order positioned at the tapped image.
 */
internal class MessageImageGallery(
    val entries: List<MessageImageEntry>,
    val inlineLocalCanons: Set<String>,
    val source: ReplyImageSource?,
    val localImages: LocalMarkdownImages?,
    val paths: PathPresence?,
    val throughHub: Boolean,
    val allowed: MutableMap<String, Boolean>,
    private val openImages: (List<ViewerImage>, Int) -> Unit,
) {
    val effectiveCwd: String get() = localImages?.effectiveCwd ?: "~"

    fun canonicalLocalKey(rawPath: String): String =
        "local:${LocalMarkdownPath.resolve(rawPath, effectiveCwd)}"

    fun canonicalKeyOf(picture: ReplyPicture): String =
        picture.localPath?.let(::canonicalLocalKey) ?: "web:${picture.url}"

    fun canLoad(picture: ReplyPicture, partOwnReply: Boolean): Boolean =
        if (picture.isLocal) localImages != null
        else source != null && ((throughHub && partOwnReply) || allowed[picture.url] == true)

    fun allow(picture: ReplyPicture) {
        if (!picture.isLocal) allowed[picture.url] = true
    }

    fun isLocalUnavailable(rawPath: String): Boolean {
        val kind = paths?.kind(rawPath)
        if (kind == "missing" || kind == "dir") return true
        return localImages?.failureOf(rawPath) != null
    }

    fun openPicture(picture: ReplyPicture): Boolean = openByCanonicalKey(canonicalKeyOf(picture))

    fun openLocalPath(rawPath: String): Boolean {
        if (localImages == null || !LocalMarkdownPath.isImagePath(rawPath) || isLocalUnavailable(rawPath)) return false
        return openByCanonicalKey(canonicalLocalKey(rawPath))
    }

    private fun openByCanonicalKey(targetCanonicalKey: String): Boolean {
        val available = entries.filter { entry ->
            val lp = entry.picture.localPath
            if (lp != null) localImages != null && !isLocalUnavailable(lp)
            else source != null
        }
        val targetIndex = available.indexOfFirst { it.canonicalKey == targetCanonicalKey }
        if (targetIndex < 0) return false
        val viewerImages = available.mapIndexed { i, entry ->
            toViewerImage(i, entry.picture, source, localImages, throughHub, canLoad(entry.picture, entry.ownReply))
        }
        openImages(viewerImages, targetIndex)
        return true
    }
}

internal val LocalMessageImageGallery = staticCompositionLocalOf<MessageImageGallery?> { null }

internal fun toViewerImage(
    index: Int,
    picture: ReplyPicture,
    source: ReplyImageSource?,
    localImages: LocalMarkdownImages?,
    throughHub: Boolean,
    allowedToLoad: Boolean,
): ViewerImage {
    val localPath = picture.localPath
    return if (localPath != null && localImages != null) {
        val label = picture.alt.ifEmpty { LocalMarkdownPath.fileName(localPath) }
        ViewerImage("local:${localImages.cacheKey(localPath)}", label, askToLoad = false) {
            localImages.bytes(localPath)
        }
    } else {
        ViewerImage("$index:${picture.url}", picture.alt.ifEmpty { picture.host }, askToLoad = !allowedToLoad) {
            checkNotNull(source) { "reply image source unavailable" }
                .load(picture.url, ReplyImageLayout.viewer, allowDirect = !throughHub)
        }
    }
}

internal class PreparedReplyImages(
    val gallery: MessageImageGallery?,
    val bottomFiles: List<String>,
)

@Composable
internal fun rememberPreparedReplyImages(
    model: MessageModel,
    ownReply: Boolean,
    actions: ChatRowActions?,
    messageId: String,
    background: Boolean,
): PreparedReplyImages {
    val source = actions?.replyImages
    val localImages = actions?.localImages
    val openImages = actions?.openImages
    if (openImages == null || (source == null && localImages == null)) {
        return PreparedReplyImages(null, model.files)
    }
    val allowLocal = localImages != null
    val cwd = localImages?.effectiveCwd ?: "~"
    val features by (source?.features ?: remember { MutableStateFlow(emptySet<String>()) }).collectAsStateWithLifecycle()
    val through = source != null && ReplyImageSource.FEATURE in features
    val allowed = remember(through, ownReply) { mutableStateMapOf<String, Boolean>() }

    val computed = if (background) {
        // Parsing the cross-part gallery must not rebuild a long reply's tree on the UI thread while it scrolls.
        key(messageId, allowLocal, cwd, ownReply) {
            val latest by rememberUpdatedState(model)
            val plan by produceState<MessageImagePlan?>(null) {
                snapshotFlow { latest }.conflate().collect {
                    value = withContext(Dispatchers.Default) { buildMessageImagePlan(it, allowLocal, cwd, ownReply) }
                }
            }
            plan
        }
    } else remember(model.parts, model.files, model.images, model.attached, allowLocal, cwd, ownReply) {
        buildMessageImagePlan(model, allowLocal, cwd, ownReply)
    }
    if (computed == null) return PreparedReplyImages(null, model.files)
    if (computed.entries.isEmpty()) {
        return PreparedReplyImages(null, computed.bottomFiles)
    }
    val gallery = remember(computed, source, localImages, actions.paths, through, allowed, openImages) {
        MessageImageGallery(
            entries = computed.entries,
            inlineLocalCanons = computed.inlineLocalCanons,
            source = source,
            localImages = localImages,
            paths = actions.paths,
            throughHub = through,
            allowed = allowed,
            openImages = openImages,
        )
    }
    return PreparedReplyImages(gallery, computed.bottomFiles)
}

internal class MessageImagePlan(
    val entries: List<MessageImageEntry>,
    val inlineLocalCanons: Set<String>,
    val bottomFiles: List<String>,
)

internal fun buildMessageImagePlan(
    model: MessageModel,
    allowLocal: Boolean,
    cwd: String,
    ownReply: Boolean,
): MessageImagePlan {
    val effectiveCwd = cwd.ifBlank { "~" }
    fun canonLocal(path: String): String = "local:${LocalMarkdownPath.resolve(path, effectiveCwd)}"

    data class Positioned(val order: Int, val entry: MessageImageEntry)

    val plain = model.plain
    val positioned = ArrayList<Positioned>()
    val seenKeys = HashSet<String>()
    val inlineLocalCanons = HashSet<String>()
    var baseOffset = 0

    for (part in model.parts) {
        val partText = when (part) {
            is MessagePart.Text -> part.text
            is MessagePart.Source -> keepLineBreaks(part.text)
        }
        val partOwn = part is MessagePart.Text && ownReply
        val doc = ReplyImageDocument.parse(partText, allowLocal = allowLocal, cwd = effectiveCwd)
        if (doc != null) {
            for (pic in doc.pictures) {
                val lp = pic.localPath
                val key = if (lp != null) canonLocal(lp).also { inlineLocalCanons += it } else "web:${pic.url}"
                if (seenKeys.add(key)) {
                    val needle = lp ?: pic.url
                    val localPos = partText.indexOf(needle).takeIf { it >= 0 } ?: 0
                    positioned += Positioned(baseOffset + localPos, MessageImageEntry(key, pic, partOwn))
                }
            }
        }
        baseOffset += partText.length + 2
    }

    // Non-image files (and any bare image paths not already rendered inline) keep their bottom file capsules/cards.
    val bottomFiles = if (!allowLocal || inlineLocalCanons.isEmpty()) {
        model.files
    } else {
        val excluded = HashSet<String>().apply {
            addAll(model.images)
            model.attached.forEach { add(it.path) }
        }
        val kept = model.files.filterTo(ArrayList()) { canonLocal(it) !in inlineLocalCanons }
        if (kept.size < 6 && model.files.size >= 6) {
            for (ref in PathRefs.find(plain, limit = 40)) {
                if (kept.size >= 6) break
                val p = ref.path
                if (p in excluded || p in kept || canonLocal(p) in inlineLocalCanons) continue
                kept += p
            }
        }
        kept.take(6)
    }

    // Include bare (un-backticked) local image paths from bottom file chips in the same ordered gallery.
    if (allowLocal) {
        for (filePath in bottomFiles) {
            if (!LocalMarkdownPath.isImagePath(filePath)) continue
            val key = canonLocal(filePath)
            if (seenKeys.add(key)) {
                val pos = plain.indexOf(filePath).takeIf { it >= 0 } ?: baseOffset
                val pic = ReplyPicture(url = filePath, alt = "", host = "", localPath = filePath, fromCodeSpan = false, standalone = false)
                positioned += Positioned(pos, MessageImageEntry(key, pic, ownReply))
            }
        }
    }

    positioned.sortBy { it.order }
    val entries = positioned.map { it.entry }

    return MessageImagePlan(entries, inlineLocalCanons, bottomFiles)
}
