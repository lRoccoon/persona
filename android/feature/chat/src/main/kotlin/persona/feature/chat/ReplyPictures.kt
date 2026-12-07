package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.tween
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.selection.DisableSelection
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.ColorFilter
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.graphics.painter.BitmapPainter
import androidx.compose.ui.graphics.vector.rememberVectorPainter
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.PlaceholderVerticalAlign
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.rememberTextMeasurer
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.mikepenz.markdown.model.ImageData
import com.mikepenz.markdown.model.ImageTransformer
import com.mikepenz.markdown.model.ImageWidth
import com.mikepenz.markdown.model.PlaceholderConfig
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.conflate
import kotlinx.coroutines.withContext
import persona.core.contracts.api.ReplyImageSource
import persona.core.designsystem.*
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.R as DesignR

/** Only the reply's explicitly supplied author can opt into automatic loads. Other Markdown surfaces stay inert. */
@Composable
internal fun ReplyMarkdown(text: String, id: String, ownReply: Boolean, selectable: Boolean = false,
    viewKeys: ((Int) -> String)? = null, streaming: Boolean? = null) {
    ReadingContent {
        WithReplyMarkdownSource(text, id, ownReply) { markdown ->
            ChatMarkdown(markdown, id, selectable = selectable, viewKeys = viewKeys, streaming = streaming)
        }
    }
}

/** Prepare the gallery and its marker source once for all of a message part's visible blocks. */
@Composable
internal fun WithReplyMarkdownSource(text: String, id: String, ownReply: Boolean, content: @Composable (String) -> Unit) {
    val gallery = rememberReplyMarkdownGallery(text, id, ownReply)
    if (gallery == null) content(text)
    else CompositionLocalProvider(LocalReplyGallery provides gallery) { content(gallery.markdownFor(text)) }
}

@Composable
internal fun rememberReplyMarkdownGallery(text: String, id: String, ownReply: Boolean,
    messageGallery: MessageImageGallery? = LocalMessageImageGallery.current): ReplyGallery? {
    val actions = LocalChatRowActions.current ?: return null
    val source = actions.replyImages
    val localImages = actions.localImages
    val mayHave = remember(text, localImages) { ReplyImageDocument.mayContainPictures(text, allowLocal = localImages != null) }
    if ((source == null && localImages == null) || !mayHave || LocalInPicture.current) return null
    return rememberReplyGallery(text, id, source, localImages, actions.paths, ownReply, actions.openImages, actions.openPath, messageGallery)
}

/** Inbox, Lark and connector authors control this text. Each picture waits for the reader. */
@Composable
fun ExternalReplyMarkdown(text: String, source: ReplyImageSource, modifier: Modifier = Modifier) {
    var viewer by remember(source, text) { mutableStateOf<ViewerRequest?>(null) }
    Box(modifier) {
        WithReplyPictures(text, text, source, localImages = null, paths = null, ownReply = false,
            open = { images, index -> viewer = ViewerRequest(images, index) }, openPath = null) { markdown ->
            ReadingContent { ChatMarkdown(markdown, selectable = false) }
        }
    }
    viewer?.let { persona.feature.chat.media.ChatImageViewer(it.images, it.index, onDismiss = { viewer = null }) }
}

@Composable
private fun WithReplyPictures(text: String, id: String, source: ReplyImageSource?, localImages: LocalMarkdownImages?,
    paths: PathPresence?, ownReply: Boolean, open: (List<ViewerImage>, Int) -> Unit, openPath: ((String, Int?) -> Unit)?,
    content: @Composable (String) -> Unit) {
    val gallery = rememberReplyGallery(text, id, source, localImages, paths, ownReply, open, openPath, LocalMessageImageGallery.current)
    if (gallery == null) content(text)
    else CompositionLocalProvider(LocalReplyGallery provides gallery) { content(gallery.markdownFor(text)) }
}

@Composable
private fun rememberReplyGallery(text: String, id: String, source: ReplyImageSource?, localImages: LocalMarkdownImages?,
    paths: PathPresence?, ownReply: Boolean, open: (List<ViewerImage>, Int) -> Unit, openPath: ((String, Int?) -> Unit)?,
    messageGallery: MessageImageGallery?): ReplyGallery? =
    key(id, source, localImages, ownReply) {
        val allowLocal = localImages != null
        val cwd = localImages?.effectiveCwd.orEmpty()
        val latestText by rememberUpdatedState(text)
        val document by produceState<ReplyImageDocument?>(null, allowLocal, cwd) {
            snapshotFlow { latestText }.conflate().collect { sourceText ->
                value = withContext(Dispatchers.Default) { ReplyImageDocument.parse(sourceText, allowLocal = allowLocal, cwd = cwd) }
            }
        }
        val doc = document?.takeIf { text.startsWith(it.original) }
        if (doc == null) null
        else {
            val localPaths = remember(doc) { doc.pictures.mapNotNull(ReplyPicture::localPath).distinct() }
            if (paths != null && localPaths.isNotEmpty()) {
                LaunchedEffect(paths, localPaths) { paths.ask(localPaths) }
            }
            val features by (source?.features ?: remember { MutableStateFlow(emptySet<String>()) }).collectAsStateWithLifecycle()
            val through = source != null && ReplyImageSource.FEATURE in features
            val localAllowed = remember(through, ownReply) { mutableStateMapOf<String, Boolean>() }
            val allowed = messageGallery?.allowed ?: localAllowed
            val gallery = remember(source, localImages, paths, through, ownReply, allowed, open, openPath) {
                ReplyGallery(doc, source, localImages, paths, through, ownReply, allowed, open, openPath, messageGallery)
            }
            SideEffect { gallery.update(doc, messageGallery) }
            gallery
        }
    }

internal class ReplyGallery(
    document: ReplyImageDocument,
    val source: ReplyImageSource?,
    val localImages: LocalMarkdownImages?,
    val paths: PathPresence?,
    val throughHub: Boolean,
    private val ownReply: Boolean,
    private val allowed: MutableMap<String, Boolean>,
    private val open: (List<ViewerImage>, Int) -> Unit,
    val openPath: ((String, Int?) -> Unit)? = null,
    messageGallery: MessageImageGallery? = null,
) {
    var document by mutableStateOf(document)
        private set
    private var messageGallery by mutableStateOf(messageGallery)

    fun update(next: ReplyImageDocument, messageGallery: MessageImageGallery?) {
        document = next
        this.messageGallery = messageGallery
    }

    /** Reuse the prepared image prefix while a newer suffix is still being scanned off the UI thread. */
    fun markdownFor(text: String): String {
        val current = document
        return when {
            text == current.original -> current.markdown
            // If the author supplied this marker, keep the last prepared prefix until a fresh scan gives the
            // generated images a different marker. The author's literal fence must never resolve as a picture.
            text.startsWith(current.original) -> if (current.hasMarkerInAppend(text)) current.markdown
                else current.markdown + text.substring(current.original.length)
            else -> text
        }
    }

    val effectiveCwd: String get() = localImages?.effectiveCwd ?: "~"

    fun canLoad(picture: ReplyPicture): Boolean =
        if (picture.isLocal) localImages != null
        else source != null && ((throughHub && ownReply) || allowed[picture.url] == true)

    fun allow(picture: ReplyPicture) {
        if (!picture.isLocal) allowed[picture.url] = true
    }

    fun isLocalDegraded(picture: ReplyPicture): Boolean {
        val lp = picture.localPath ?: return false
        val kind = paths?.kind(lp)
        if (kind == "missing" || kind == "dir") return true
        return localImages?.failureOf(lp) != null
    }

    fun shouldShowDegradedRow(picture: ReplyPicture): Boolean {
        val lp = picture.localPath ?: return false
        if (!isLocalDegraded(picture)) return false
        if (localImages?.failureOf(lp) != null) return true
        val kind = paths?.kind(lp)
        return (kind == "missing" || kind == "dir") && (picture.standalone || !picture.fromCodeSpan)
    }

    fun linkableLocalPaths(): Set<String> {
        if (localImages == null) return emptySet()
        return document.pictures.mapNotNullTo(LinkedHashSet()) { pic ->
            pic.localPath?.takeUnless { isLocalDegraded(pic) }
        }
    }

    fun openLocalPath(rawPath: String): Boolean {
        messageGallery?.let { return it.openLocalPath(rawPath) }
        if (localImages == null || !LocalMarkdownPath.isImagePath(rawPath)) return false
        val current = document
        val idx = current.localIndexOf(rawPath, effectiveCwd) ?: return false
        val clicked = current.pictures[idx]
        if (isLocalDegraded(clicked)) return false
        show(clicked)
        return true
    }

    fun show(clicked: ReplyPicture) {
        if (messageGallery?.openPicture(clicked) == true) return

        fun canonKey(pic: ReplyPicture): String =
            pic.localPath?.let { "local:${LocalMarkdownPath.resolve(it, effectiveCwd)}" } ?: "web:${pic.url}"

        val current = document.pictures
        val deduped = ArrayList<ReplyPicture>(current.size)
        val seen = HashSet<String>()
        // A new document can replace an index while this item is still visible. Keep the clicked picture's identity.
        fun add(pic: ReplyPicture) {
            if (pic.localPath != null && (localImages == null || isLocalDegraded(pic))) return
            if (pic.localPath == null && source == null) return
            if (seen.add(canonKey(pic))) deduped += pic
        }
        current.forEach(::add)
        add(clicked)
        val targetKey = canonKey(clicked)
        val targetIndex = deduped.indexOfFirst { canonKey(it) == targetKey }.takeIf { it >= 0 } ?: return
        val images = deduped.mapIndexed { i, picture ->
            toViewerImage(i, picture, source, localImages, throughHub, canLoad(picture))
        }
        open(images, targetIndex)
    }
}

internal val LocalReplyGallery = staticCompositionLocalOf<ReplyGallery?> { null }

private sealed interface TileState {
    data object Loading : TileState
    data class Failed(val reason: String? = null) : TileState
    class Ready(val bitmap: Bitmap) : TileState
}

@Composable
private fun thumbnail(gallery: ReplyGallery, picture: ReplyPicture, size: Int, allowed: Boolean, attempt: Int): TileState {
    val localPath = picture.localPath
    val localImages = gallery.localImages
    if (localPath != null && localImages != null) {
        val resources = LocalResources.current
        val recordedFailure = localImages.failureOf(localPath)
        if (recordedFailure != null) return TileState.Failed(recordedFailure.reason)
        val cached = remember(localImages, localPath, size, attempt) {
            if (attempt == 0) localImages.cachedThumbnail(localPath, size) else null
        }
        if (cached != null) return TileState.Ready(cached)
        return key(localImages, localPath, size, attempt) {
            val state by produceState<TileState>(TileState.Loading) {
                value = try {
                    val bitmap = localImages.thumbnail(localPath, size, attempt)
                    localImages.clearFailure(localPath)
                    TileState.Ready(bitmap)
                } catch (e: CancellationException) {
                    throw e
                } catch (e: Throwable) {
                    val reason = LocalMarkdownImages.failureReason(resources, e)
                    localImages.recordFailure(localPath, attempt, reason)
                    TileState.Failed(reason)
                }
            }
            state
        }
    }
    return key(gallery.source, picture.url, size, allowed, attempt) {
        val state by produceState<TileState>(TileState.Loading) {
            val source = gallery.source
            if (allowed && source != null) value = try {
                val bytes = source.load(picture.url, size, allowDirect = !gallery.throughHub)
                TileState.Ready(withContext(Dispatchers.Default) { decodePicture(bytes, size) })
            } catch (e: CancellationException) {
                throw e
            } catch (_: Exception) {
                TileState.Failed()
            }
        }
        state
    }
}

internal const val BACKTICK_IMAGE_STRIP_TAG = "backtick-image-strip"

@Composable
internal fun ReplyPictureRun(gallery: ReplyGallery, pictures: List<ReplyPicture>) {
    val active = pictures.filterNot(gallery::isLocalDegraded)
    val degraded = pictures.filter(gallery::shouldShowDegradedRow)
    if (active.isEmpty() && degraded.isEmpty()) return
    val compactStrip = pictures.any(ReplyPicture::fromCodeSpan)
    DisableSelection {
        Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            if (active.isNotEmpty()) {
                if (compactStrip) {
                    val tileSize = Tokens.Size.box80
                    Row(
                        Modifier.fillMaxWidth().testTag(BACKTICK_IMAGE_STRIP_TAG).horizontalScroll(rememberScrollState()),
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                    ) {
                        for (picture in active) {
                            ReplyTile(
                                gallery = gallery,
                                picture = picture,
                                column = tileSize.value,
                                square = tileSize,
                            )
                        }
                    }
                } else {
                    BoxWithConstraints(Modifier.fillMaxWidth()) {
                        val column = minOf(maxWidth.value, ReplyImageLayout.maximumWidth)
                        if (active.size == 1) {
                            ReplyTile(gallery, active[0], column, square = null)
                        } else {
                            val count = active.size
                            val square = ReplyImageLayout.square(count, column).dp
                            val shown = active.take(ReplyImageLayout.mostShown)
                            Column(verticalArrangement = Arrangement.spacedBy(ReplyImageLayout.gap.dp)) {
                                for (row in shown.withIndex().chunked(ReplyImageLayout.columns(count))) {
                                    Row(horizontalArrangement = Arrangement.spacedBy(ReplyImageLayout.gap.dp)) {
                                        for ((index, picture) in row) ReplyTile(gallery, picture, column, square,
                                            more = if (index == shown.lastIndex) count - shown.size else 0)
                                    }
                                }
                            }
                        }
                    }
                }
            }
            degraded.forEach { picture -> DegradedLocalImageRow(gallery, picture) }
        }
    }
}

@Composable
private fun DegradedLocalImageRow(gallery: ReplyGallery, picture: ReplyPicture) {
    val localPath = picture.localPath ?: return
    val localImages = gallery.localImages
    val kind = gallery.paths?.kind(localPath)
    val failure = localImages?.failureOf(localPath)
    val fileName = LocalMarkdownPath.fileName(localPath)
    val displayPath = if (localPath != fileName) localPath else null
    val reason = when {
        kind == "dir" -> null
        failure != null -> failure.reason
        kind == "missing" -> stringResource(R.string.chat_local_image_not_found)
        else -> stringResource(R.string.chat_local_image_load_failed)
    }
    val retryLabel = stringResource(R.string.chat_delivery_retry)
    val openLabel = stringResource(R.string.chat_file_open)
    val copyLabel = stringResource(R.string.chat_file_copy_path)
    val pathCopied = stringResource(R.string.chat_file_path_copied)
    val copy = rememberCopy()
    val palette = PersonaTheme.palette
    val shape = PersonaTheme.shapes.controlShape
    val canOpenFile = gallery.openPath != null && kind != "missing"
    val triggerRetry: () -> Unit = {
        localImages?.retry(localPath)
        gallery.paths?.ask(listOf(localPath))
    }
    InterfaceContent {
        Row(
            Modifier.clip(shape).background(palette.sunken)
                .border(Tokens.Size.hairline, palette.line, shape)
                .combinedClickable(
                    role = Role.Button,
                    onClickLabel = if (canOpenFile) openLabel else retryLabel,
                    onLongClickLabel = copyLabel,
                    onLongClick = { copy(localPath, pathCopied) },
                    onClick = {
                        if (canOpenFile) gallery.openPath?.invoke(localPath, null)
                        else triggerRetry()
                    },
                )
                .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s),
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            JIcon(if (kind == "dir") PersonaIcons.folder else PersonaIcons.fileImage, tint = palette.ink3, size = Tokens.Size.iconXS)
            Column(Modifier.weight(1f, fill = false), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                Text(picture.alt.ifEmpty { fileName }, style = PersonaTheme.type.callout, color = palette.ink,
                    maxLines = 1, overflow = TextOverflow.MiddleEllipsis)
                val detail = listOfNotNull(displayPath, reason).joinToString(" · ")
                if (detail.isNotEmpty()) {
                    Text(detail, style = PersonaTheme.type.caption, color = palette.ink2,
                        maxLines = 1, overflow = TextOverflow.MiddleEllipsis)
                }
            }
            if (kind != "dir") {
                Text(
                    retryLabel,
                    style = PersonaTheme.type.caption,
                    color = palette.accent,
                    modifier = Modifier.clickable(role = Role.Button, onClick = triggerRetry),
                )
            }
        }
    }
}

@Composable
private fun ReplyTile(gallery: ReplyGallery, picture: ReplyPicture, column: Float, square: Dp?, more: Int = 0) {
    val localPath = picture.localPath
    val localImages = gallery.localImages
    val allowed = gallery.canLoad(picture)
    var webAttempt by remember(picture.url) { mutableIntStateOf(0) }
    val attempt = if (localPath != null && localImages != null) localImages.attemptOf(localPath) else webAttempt
    val longSide = square?.value ?: maxOf(ReplyImageLayout.height, column)
    val state = thumbnail(gallery, picture, ReplyImageLayout.request(longSide, LocalDensity.current.density), allowed, attempt)
    val bitmap = (state as? TileState.Ready)?.bitmap
    val failedState = state as? TileState.Failed
    val (tileWidth, tileHeight) = when {
        square != null -> square to square
        failedState != null -> Tokens.Size.box80 to Tokens.Size.box80
        else -> ReplyImageLayout.single(bitmap?.width, bitmap?.height, column).let { (w, h) -> w.dp to h.dp }
    }
    val load = stringResource(DesignR.string.designsystem_load_image)
    val retryLabel = stringResource(R.string.chat_delivery_retry)
    val label = picture.alt.ifEmpty { if (localPath != null) LocalMarkdownPath.fileName(localPath) else picture.host }
    val action = when {
        !allowed -> load
        failedState != null -> retryLabel
        bitmap != null -> label
        else -> null
    }
    val uri = LocalUriHandler.current
    val copy = rememberCopy()
    val original = stringResource(R.string.chat_reply_image_original)
    val openFileLabel = stringResource(R.string.chat_local_image_open_file)
    val copyPathLabel = stringResource(R.string.chat_file_copy_path)
    val pathCopied = stringResource(R.string.chat_file_path_copied)
    var menu by remember(picture.url) { mutableStateOf(false) }
    val palette = PersonaTheme.palette
    val shape = PersonaTheme.shapes.controlShape
    val triggerRetry: () -> Unit = {
        if (localPath != null && localImages != null) localImages.retry(localPath)
        else webAttempt++
    }
    Box(Modifier.size(tileWidth, tileHeight).clip(shape).background(palette.sunken)
        .border(Tokens.Size.hairline, palette.line, shape)
        .combinedClickable(role = Role.Button, onClickLabel = action,
            onLongClickLabel = if (localPath != null) openFileLabel else original,
            onLongClick = { menu = true },
            onClick = {
                when {
                    !allowed -> gallery.allow(picture)
                    failedState != null -> triggerRetry()
                    bitmap != null -> gallery.show(picture)
                }
            }).semantics { contentDescription = if (more > 0) "$label +$more" else label }, contentAlignment = Alignment.Center) {
        val opacity by animateFloatAsState(if (bitmap != null) 1f else 0f,
            animationSpec = if (PersonaTheme.reduceMotion) tween(Tokens.Motion.reduced) else SharedMotion.reveal(), label = "reply picture")
        if (bitmap != null) Image(bitmap.asImageBitmap(), null, Modifier.fillMaxSize().alpha(opacity), contentScale = ContentScale.Crop)
        else if (!allowed) InterfaceContent { Text(load, style = PersonaTheme.type.callout, color = palette.ink2) }
        else if (failedState != null) JIcon(PersonaIcons.photo, tint = palette.ink3)
        if (more > 0) Box(Modifier.fillMaxSize().background(palette.scrim), contentAlignment = Alignment.Center) {
            InterfaceContent { Text("+$more", style = PersonaTheme.type.title, color = palette.onMediaBackdrop) }
        }
        if (menu) InterfaceContent {
            val menuActions = if (localPath != null) {
                val sec = LocalMarkdownPath.fileName(localPath)
                buildList {
                    gallery.openPath?.let { open ->
                        add(JAction(openFileLabel, PersonaIcons.openExternal, section = sec) {
                            menu = false
                            open(localPath, null)
                        })
                    }
                    add(JAction(copyPathLabel, PersonaIcons.copy, section = if (gallery.openPath == null) sec else null) {
                        menu = false
                        copy(localPath, pathCopied)
                    })
                }
            } else {
                listOf(JAction(original, PersonaIcons.openExternal, section = picture.host) {
                    menu = false
                    uri.openUri(picture.url)
                })
            }
            if (menuActions.isNotEmpty()) JMenu(true, { menu = false }, menuActions)
        }
    }
}

/** The Markdown renderer keeps the image in the text's line using this fixed placeholder before and after loading. */
@Composable
internal fun rememberInlineReplyPictures(gallery: ReplyGallery?, body: TextStyle): ImageTransformer? {
    if (gallery == null) return null
    val measurer = rememberTextMeasurer()
    val density = LocalDensity.current
    // Some styles use the native font's metrics with an unspecified lineHeight.
    val height = remember(body, density, measurer) { with(density) {
        measurer.measure("M", style = body, maxLines = 1).size.height.toDp().value
    } }
    return remember(gallery, height) { InlineReplyPictures(gallery, height) }
}

private class InlineReplyPictures(private val gallery: ReplyGallery, private val height: Float) : ImageTransformer {
    @Composable
    override fun transform(link: String): ImageData? {
        val document = gallery.document
        val index = document.inline(link) ?: return null
        val picture = document.pictures[index]
        val allowed = gallery.canLoad(picture)
        var attempt by remember(picture.url) { mutableIntStateOf(0) }
        val density = LocalDensity.current
        val state = thumbnail(gallery, picture, ReplyImageLayout.request(height, density.density), allowed, attempt)
        val bitmap = (state as? TileState.Ready)?.bitmap
        val painter = if (bitmap == null) rememberVectorPainter(PersonaIcons.photo.regular)
            else remember(bitmap) { BitmapPainter(bitmap.asImageBitmap()) }
        val description = picture.alt.ifEmpty { picture.host }
        val load = stringResource(DesignR.string.designsystem_load_image)
        val retry = stringResource(R.string.chat_delivery_retry)
        val uri = LocalUriHandler.current
        val original = stringResource(R.string.chat_reply_image_original)
        var menu by remember(picture.url) { mutableStateOf(false) }
        if (menu) InterfaceContent {
            JMenu(true, { menu = false }, listOf(JAction(original, PersonaIcons.openExternal, section = picture.host) {
                menu = false
                uri.openUri(picture.url)
            }))
        }
        return ImageData(painter, Modifier.combinedClickable(role = Role.Button,
            onClickLabel = if (!allowed) load else if (state is TileState.Failed) retry else description,
            onLongClickLabel = original, onLongClick = { menu = true }, onClick = {
                when { !allowed -> gallery.allow(picture); state is TileState.Failed -> attempt++; bitmap != null -> gallery.show(picture) }
            }), contentDescription = description, colorFilter = if (bitmap == null) ColorFilter.tint(PersonaTheme.palette.ink3) else null)
    }

    override fun placeholderConfig(link: String, density: Density, containerSize: Size, imageWidth: ImageWidth, imageSize: Size,
        imageSizeChanged: ((String, Size) -> Unit)?): PlaceholderConfig {
        return PlaceholderConfig(Size(height, height), PlaceholderVerticalAlign.TextCenter)
    }
}
