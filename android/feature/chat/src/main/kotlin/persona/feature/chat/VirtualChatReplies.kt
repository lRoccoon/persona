package persona.feature.chat

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.foundation.text.selection.DisableSelection
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.Dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.filterNotNull
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.withTimeoutOrNull
import persona.core.chatlist.ChatListState
import persona.core.contracts.Item
import persona.core.designsystem.*
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.toolViews
import persona.core.domain.views.AssistantFences

internal const val VIRTUAL_REPLY_CHARS = 4_096

private const val REPLY_BLOCK_PREFIX = "reply-block:"
internal fun replyBlockKey(lineKey: String, part: Int, blockIndex: Int): String =
    "$REPLY_BLOCK_PREFIX$lineKey:$part:$blockIndex"

/** All items belonging to a reply use its logical line for navigation and read receipts. */
internal fun transcriptLineKey(key: Any): Any = if (key is String && key.startsWith(REPLY_BLOCK_PREFIX)) {
    key.removePrefix(REPLY_BLOCK_PREFIX).substringBeforeLast(':').substringBeforeLast(':')
} else key

internal fun ChatLine.replyItem(): Item? =
    (this as? ChatLine.Row)?.row?.takeIf { it.type == "reply" }?.item?.item

internal fun Item.isLongReply(overrideText: String?): Boolean =
    (overrideText ?: text.orEmpty()).length >= VIRTUAL_REPLY_CHARS || (fullSize ?: 0) >= VIRTUAL_REPLY_CHARS

@Composable
internal fun savedReplyBlock(chatList: ChatListState): String? {
    val saved by remember(chatList) {
        derivedStateOf { if (chatList.restored) null else chatList.position.rowId }
    }
    return saved?.takeIf { transcriptLineKey(it) != it }
}

internal enum class ReplySection { Leading, Source, Block, Plain, Trailing, ToolView, Whole }

@Immutable
internal data class ReplyTile(val key: String, val contentType: String, val section: ReplySection,
    val part: Int = 0, val block: Int = 0, val first: Boolean = true, val last: Boolean = true,
    val cardGap: Boolean = false, val viewIndex: Int? = null)

/** Keep layout keys for the loaded window and keep compiled content only while the reply is near the viewport.
 * The byte-bounded Markdown cache owns reusable compiled content after the viewport moves on. */
@Stable
internal class VirtualChatReplies {
    private data class Plan(val itemId: String, val tiles: List<ReplyTile>)
    private val plans = mutableStateMapOf<String, Plan>()
    private val active = mutableStateMapOf<String, MutableState<ReplyBody>>()
    private val expanded = mutableStateMapOf<String, String>()
    private val navigationRequests = mutableStateMapOf<String, Int>()
    val disclosures = mutableStateMapOf<String, Long>()
    val navigationKeys: Set<String> get() = navigationRequests.keys.toSet()
    val hasPlans: Boolean get() = plans.isNotEmpty()

    fun firstKey(lineKey: String, itemId: String): String? =
        plans[lineKey]?.takeIf { it.itemId == itemId }?.tiles?.firstOrNull()?.key

    suspend fun prepareNavigation(lineKey: String, itemId: String, viewIndex: Int? = null): String {
        fun destination(): String? = plans[lineKey]?.takeIf { it.itemId == itemId }?.tiles?.let { tiles ->
            tiles.firstOrNull { viewIndex != null && it.viewIndex == viewIndex }?.key ?: tiles.firstOrNull()?.key
        }
        destination()?.let { return it }
        navigationRequests[lineKey] = (navigationRequests[lineKey] ?: 0) + 1
        try {
            return withTimeoutOrNull(2_000) {
                snapshotFlow { destination() }.filterNotNull().first()
            } ?: lineKey
        } finally {
            val count = navigationRequests[lineKey] ?: 1
            if (count == 1) navigationRequests.remove(lineKey) else navigationRequests[lineKey] = count - 1
        }
    }

    fun hasPlan(lineKey: String, item: Item): Boolean = plans[lineKey]?.itemId == item.id
    fun fullText(item: Item): String? = expanded[item.id]
    fun showFullText(item: Item, text: String) { expanded[item.id] = text }
    fun body(lineKey: String): ReplyBody? = active[lineKey]?.value

    fun publish(lineKey: String, body: ReplyBody) {
        plans[lineKey] = Plan(body.item.id, body.tiles)
        val entry = active[lineKey]
        if (entry == null) active[lineKey] = mutableStateOf(body) else entry.value = body
    }

    fun release(lineKey: String, itemId: String) {
        if (body(lineKey)?.item?.id == itemId) active.remove(lineKey)
        expanded.remove(itemId)
    }
    fun prune(lines: List<ChatLine>, excludedKeys: Set<String>) {
        val keys = lines.mapTo(hashSetOf(), ChatLine::contentKey)
        keys.removeAll(excludedKeys)
        plans.keys.retainAll(keys)
        disclosures.keys.retainAll { storageKey ->
            transcriptLineKey(storageKey.substringBeforeLast('/')) in keys
        }
        val ids = lines.mapNotNullTo(hashSetOf()) { it.replyItem()?.id }
        expanded.keys.retainAll(ids)
    }

    fun expandKeys(baseline: List<String>, lines: List<ChatLine>, selection: MessageTarget?, picking: Boolean): List<String> {
        if (plans.isEmpty()) return baseline
        val linesByKey = lines.associateBy(ChatLine::contentKey)
        return buildList {
            baseline.forEach { key ->
                val tiles = linesByKey[key]?.let { tiles(it, selection, picking) }
                if (tiles == null) add(key) else tiles.forEach { add(it.key) }
            }
        }
    }

    /** Newest first, matching ChatList's reverse layout. The tail keeps the original message key. */
    fun tiles(line: ChatLine, selection: MessageTarget?, picking: Boolean): List<ReplyTile>? {
        val item = line.replyItem() ?: return null
        val plan = plans[line.contentKey]?.takeIf { it.itemId == item.id } ?: return null
        val selected = selection?.takeIf { it.id == item.id }
        if (selected != null || picking) {
            return listOf(ReplyTile(selected?.selectionRowKey ?: line.contentKey, "reply-whole", ReplySection.Whole))
        }
        return plan.tiles.asReversed()
    }
}

@Composable
internal fun PrepareVisibleReplies(
    layout: VirtualChatReplies, list: LazyListState, lines: List<ChatLine>, restoreLineKey: String?,
    liveText: Map<String, StateFlow<String>>, updates: Map<String, ChatTextUpdate>, streamingIds: Set<String>,
    closeoutId: String?, excluded: (ChatLine, Item) -> Boolean,
) {
    val excludedKeys = remember(lines, excluded) {
        lines.mapNotNullTo(hashSetOf()) { line ->
            line.replyItem()?.takeIf { excluded(line, it) }?.let { line.contentKey }
        }
    }
    LaunchedEffect(layout, lines, excludedKeys) { if (layout.hasPlans) layout.prune(lines, excludedKeys) }
    val candidates by remember(lines, liveText, updates, streamingIds, excludedKeys, layout) {
        derivedStateOf(structuralEqualityPolicy()) {
            buildMap {
                for (line in lines) {
                    val item = line.replyItem() ?: continue
                    val link = line.contentKey
                    if (link in excludedKeys) continue
                    val update = updates[item.id]
                    if (item.isLongReply(update?.text) || update?.streaming == true || item.id in streamingIds ||
                        item.id in liveText || layout.hasPlan(link, item)) put(link, line)
                }
            }
        }
    }
    // The ordinary short transcript need not observe lazy viewport changes during IME drags or scrolling.
    if (candidates.isEmpty()) return
    val visible by remember(list, candidates) {
        derivedStateOf(structuralEqualityPolicy()) {
            list.layoutInfo.visibleItemsInfo.mapNotNullTo(linkedSetOf()) {
                (transcriptLineKey(it.key) as? String)?.takeIf(candidates::containsKey)
            }
        }
    }
    val navigation = layout.navigationKeys
    for (lineKey in remember(visible, restoreLineKey, navigation) { visible + listOfNotNull(restoreLineKey) + navigation }) {
        val line = candidates[lineKey] ?: continue
        val item = line.replyItem() ?: continue
        val stream = liveText[item.id]
        val external = updates[item.id]
        val streaming = external?.streaming ?: (stream != null || item.id in streamingIds)
        val initial = external?.text ?: item.text.orEmpty()
        if (!streaming && initial.length < VIRTUAL_REPLY_CHARS && (item.fullSize ?: 0) < VIRTUAL_REPLY_CHARS &&
            !layout.hasPlan(lineKey, item)) continue
        key(lineKey, item.id) {
            val text = rememberCoalescedReply(stream.takeIf { external == null }, initial)
            if (text != null && (item.isLongReply(text) || layout.hasPlan(lineKey, item))) {
                val body = rememberReplyBody(item, line, ChatTextUpdate(text, streaming),
                    layout.fullText(item), closeoutId == line.id && !streaming)
                if (body != null) SideEffect { layout.publish(lineKey, body) }
                DisposableEffect(layout, lineKey) { onDispose { layout.release(lineKey, item.id) } }
            }
        }
    }
}

/** Wait for the live source so a stale structural row cannot replace the current reading keys. */
@Composable
private fun rememberCoalescedReply(stream: StateFlow<String>?, initial: String): String? {
    if (stream == null) return initial
    return key(stream) {
        val frames = remember {
            kotlinx.coroutines.flow.flow {
                stream.collect {
                    withFrameNanos { }
                    emit(stream.value)
                }
            }
        }
        frames.collectAsStateWithLifecycle<String?>(initialValue = null).value
    }
}

internal data class ReplyPartBody(
    val part: MessagePart, val cacheId: String, val gallery: ReplyGallery?,
    val blocks: List<ChatMarkdownBlock>, val firstCard: Int, val settledCount: Int, val incremental: Boolean,
)

internal data class ReplyBody(
    val item: Item, val line: ChatLine, val presentation: MessagePresentation, val streaming: Boolean, val hidden: Boolean,
    val parts: List<ReplyPartBody>, val tiles: List<ReplyTile>,
)

@Composable
private fun rememberReplyBody(item: Item, line: ChatLine, update: ChatTextUpdate, fullText: String?,
    hideCloseout: Boolean): ReplyBody? {
    val lineKey = line.contentKey
    val viewCount = if (LocalViewBlocks.current != null) remember(line) { line.toolViews().size } else 0
    val hidden = hideCloseout && onlyCloseout(fullText ?: update.text, cut = item.fullSize != null && fullText == null)
    val presentation = rememberMessagePresentation(item, false, update.takeIf { it.streaming || it.text != item.text },
        fullText, hideCloseout, backgroundImages = true)
    if (hidden) return ReplyBody(item, line, presentation, false, true, emptyList(),
        replyTiles(lineKey, emptyList(), leading = false, viewCount = viewCount))

    val parts = mutableListOf<ReplyPartBody>()
    var firstCard = 0
    for ((index, part) in presentation.model.parts.withIndex()) {
        key(index) {
            val id = "${item.id}/$index"
            val text = when (part) {
                is MessagePart.Text -> part.text
                is MessagePart.Source -> keepLineBreaks(part.text)
            }
            val gallery = rememberReplyMarkdownGallery(text, id, presentation.ownReply && part is MessagePart.Text,
                presentation.images.gallery)
            val compiled = rememberPreparedChatMarkdown(gallery?.markdownFor(text) ?: text, id,
                update.streaming && part is MessagePart.Text, gallery)
            if (compiled != null || text.isBlank()) {
                val blocks = compiled?.blocks.orEmpty()
                parts += ReplyPartBody(part, id, gallery, blocks, firstCard, compiled?.settledCount ?: 0, compiled?.whole == false)
                if (part is MessagePart.Text && index != presentation.model.parts.lastIndex) firstCard += remember(part.text) {
                    if (!AssistantFences.mentions(part.text)) 0 else AssistantFences.blocks(part.text).count { it.isView }
                }
            }
        }
    }
    if (parts.size != presentation.model.parts.size) return null
    val leading = presentation.model.contexts.isNotEmpty() || presentation.model.attached.isNotEmpty()
    val planner = remember(lineKey) { ReplyTilePlanner(lineKey) }
    val tiles = planner.update(parts, leading, viewCount)
    return remember(item, line, presentation, update.streaming, parts, tiles) {
        ReplyBody(item, line, presentation, update.streaming, false, parts, tiles)
    }
}

/** Most deltas only change one unfinished block. Reuse the entire key plan if its shape did not change. */
private class ReplyTilePlanner(private val lineKey: String) {
    private var plainPrefix: ChatMarkdownBlock? = null
    private var size = 0
    private var settled = 0
    private var tail: Pair<ChatMarkdownContentType, Int?>? = null
    private var leading = false
    private var viewCount = 0
    private var tiles = emptyList<ReplyTile>()

    fun update(parts: List<ReplyPartBody>, hasLeading: Boolean, views: Int): List<ReplyTile> {
        val plain = parts.singleOrNull()?.takeIf { it.part is MessagePart.Text }
        val blocks = plain?.blocks.orEmpty()
        val first = blocks.firstOrNull()
        val last = blocks.lastOrNull()
        val lastType = last?.let { it.contentType to it.fence?.index }
        val settledCount = plain?.settledCount ?: 0
        val reusable = plain?.incremental == true && first != null && first === plainPrefix &&
            size == blocks.size && settled >= blocks.lastIndex && settledCount >= blocks.lastIndex &&
            tail == lastType && leading == hasLeading && viewCount == views
        settled = settledCount
        if (reusable) return tiles
        plainPrefix = first
        size = blocks.size
        tail = lastType
        leading = hasLeading
        viewCount = views
        return replyTiles(lineKey, parts, hasLeading, views).also { tiles = it }
    }
}

private fun replyTiles(lineKey: String, parts: List<ReplyPartBody>, leading: Boolean, viewCount: Int): List<ReplyTile> = buildList {
    if (leading) add(ReplyTile(replyBlockKey(lineKey, -1, 0), "reply-leading", ReplySection.Leading))
    parts.forEachIndexed { partIndex, part ->
        if (part.part is MessagePart.Source) add(ReplyTile(
            replyBlockKey(lineKey, partIndex, -1), "reply-source", ReplySection.Source,
            partIndex, last = part.blocks.isEmpty() && part.part.text.isBlank(),
        ))
        if (part.blocks.isEmpty() && part.part.plainText().isNotBlank()) add(ReplyTile(
            replyBlockKey(lineKey, partIndex, 0), "reply-plain", ReplySection.Plain, partIndex,
            first = part.part is MessagePart.Text,
        ))
        part.blocks.forEachIndexed { index, block ->
            add(ReplyTile(replyBlockKey(lineKey, partIndex, index), "reply-${block.contentType}", ReplySection.Block,
                partIndex, index, first = index == 0 && part.part is MessagePart.Text, last = index == part.blocks.lastIndex,
                cardGap = index > 0 && (block.fence != null || part.blocks[index - 1].fence != null),
                viewIndex = if (part.part is MessagePart.Text) block.fence?.takeIf { it.isView }?.let { part.firstCard + it.index } else null))
        }
    }
    add(ReplyTile(lineKey, "reply-trailing", ReplySection.Trailing))
    repeat(viewCount) { index ->
        add(ReplyTile(replyBlockKey(lineKey, -2, index), "reply-tool-view", ReplySection.ToolView, block = index))
    }
}

private fun MessagePart.plainText(): String = when (this) {
    is MessagePart.Source -> text
    is MessagePart.Text -> text
}

@Composable
internal fun ReplyLoadingPreview(text: String) {
    val preview = remember(text) { text.take(160).substringBefore('\n').takeUnless { it.startsWith("```") }.orEmpty() }
    if (preview.isEmpty()) VirtualReplyPlaceholder()
    else ReadingContent { Text(preview, style = PersonaTheme.type.body, color = PersonaTheme.palette.ink, maxLines = 3) }
}

@Composable
internal fun VirtualReplyPlaceholder() {
    // Give the reverse list a real estimate before its first layout so it only requests the viewport's tiles.
    Spacer(Modifier.fillMaxWidth().height(Tokens.MinTouch.android))
}

private val wordSections = setOf(ReplySection.Block, ReplySection.Source, ReplySection.Plain)

/** The render inputs of this tile only. An append can replace the message menu target without touching settled words. */
@Immutable
private data class ReplyTileWords(
    val id: String,
    val cacheId: String,
    val canonicalId: String,
    val firstCard: Int,
    val sourceName: String?,
    val plain: String?,
    val block: ChatMarkdownBlock?,
    val gallery: ReplyGallery?,
    val streaming: Boolean,
)

private fun ReplyBody.words(tile: ReplyTile): ReplyTileWords? {
    val part = parts.getOrNull(tile.part) ?: return null
    return ReplyTileWords(item.id, part.cacheId, presentation.target.canonicalId, part.firstCard,
        (part.part as? MessagePart.Source)?.name, part.part.plainText().takeIf { tile.section == ReplySection.Plain },
        part.blocks.getOrNull(tile.block).takeIf { tile.section == ReplySection.Block }, part.gallery, streaming)
}

@Composable
internal fun VirtualReplyTile(lineKey: String, itemId: String, tile: ReplyTile, layout: VirtualChatReplies,
    selectionGeometry: ReplySelectionGeometry?) {
    if (tile.section in wordSections) {
        val words by remember(layout, lineKey, itemId, tile) {
            derivedStateOf(structuralEqualityPolicy()) {
                layout.body(lineKey)?.takeIf { it.item.id == itemId }?.words(tile)
            }
        }
        val current = words
        if (current == null) {
            VirtualReplyPlaceholder()
        } else {
            Box(Modifier.fillMaxWidth().messageMenu(current.id, canQuote = true) {
                layout.body(lineKey)?.presentation?.target?.copy(selectionRowKey = tile.key)
            }) {
                ReplyWordsTile(current, tile)
            }
        }
        return
    }
    val body = layout.body(lineKey)?.takeIf { it.item.id == itemId }
    if (body == null) {
        VirtualReplyPlaceholder()
        return
    }
    if (tile.section == ReplySection.ToolView) {
        ReplyToolView(body, tile)
        return
    }
    if (body.hidden) return
    val target = body.presentation.target.copy(selectionRowKey = tile.key)
    CompositionLocalProvider(LocalMessageImageGallery provides body.presentation.images.gallery) {
        if (tile.section == ReplySection.Whole) {
            Column(Modifier.fillMaxWidth()) {
                PickableMessageColumn(target, Modifier.fillMaxWidth().messageMenu(target)) {
                    Box(Modifier.trackReplySelection(selectionGeometry, body.tiles.firstOrNull { it.section == ReplySection.Leading }?.key)) {
                        Column { MessageLeading(body.presentation, body.item, false) }
                    }
                    SelectableWords(target) {
                        Column(Modifier.fillMaxWidth()) {
                            for (partTile in body.tiles) if (partTile.section in wordSections) {
                                val words = body.words(partTile) ?: continue
                                key(partTile.key) {
                                    Box(Modifier.trackReplySelection(selectionGeometry, partTile.key)) { ReplyWordsWithDisclosures(layout, words, partTile) }
                                }
                            }
                        }
                    }
                    Box(Modifier.trackReplySelection(selectionGeometry, lineKey)) {
                        Column { MessageTrailing(body.presentation, body.item, false, body.streaming) { layout.showFullText(body.item, it) } }
                    }
                }
                ReplyActionFooter(body.item, target, body.streaming, usage = LocalReplyUsage.current[body.item.id])
                body.tiles.filter { it.section == ReplySection.ToolView }.forEach { ReplyToolView(body, it) }
            }
        } else {
            Column(Modifier.fillMaxWidth()) {
                Column(Modifier.fillMaxWidth().messageMenu(target)) {
                    if (tile.section == ReplySection.Leading) MessageLeading(body.presentation, body.item, false)
                    else MessageTrailing(body.presentation, body.item, false, body.streaming) { layout.showFullText(body.item, it) }
                }
                if (tile.section == ReplySection.Trailing) {
                    ReplyActionFooter(body.item, target, body.streaming, usage = LocalReplyUsage.current[body.item.id])
                }
            }
        }
    }
}

@Composable
private fun ReplyToolView(body: ReplyBody, tile: ReplyTile) {
    val renderer = LocalViewBlocks.current ?: return
    val views = remember(body.line) { body.line.toolViews() }
    views.getOrNull(tile.block)?.let { view ->
        DisableSelection {
            Box(Modifier.fillMaxWidth().padding(top = Tokens.Space.s)) { InterfaceContent { renderer.toolView(view) } }
        }
    }
}

@Composable
private fun ReplyWordsWithDisclosures(layout: VirtualChatReplies, words: ReplyTileWords, tile: ReplyTile) {
    val disclosures = remember(layout, tile.key, words.id) { ReplyDisclosures(layout.disclosures, tile.key) }
    CompositionLocalProvider(LocalReplyDisclosures provides disclosures) { ReplyWordsTile(words, tile) }
}

@Composable
private fun ReplyWordsTile(words: ReplyTileWords, tile: ReplyTile) {
    val position = GroupPosition(tile.first, tile.last)
    val content: @Composable () -> Unit = {
        if (tile.section == ReplySection.Source) {
            val name = words.sourceName.orEmpty().ifBlank { stringResource(R.string.chat_content_other_session) }
            Text(stringResource(R.string.chat_content_from, name), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2)
        } else ReadingContent {
            CompositionLocalProvider(LocalReplyGallery provides words.gallery, LocalReplyStreaming provides words.streaming) {
                if (words.plain != null) ChatLinkText(words.plain, Modifier.fillMaxWidth(), PersonaTheme.type.body)
                else Box(Modifier.fillMaxWidth().padding(top = if (tile.cardGap) Tokens.Space.s else Dp(0f))) {
                    val viewKeys = remember(words.canonicalId, words.firstCard, words.sourceName) {
                        if (words.sourceName != null) null
                        else ({ n: Int -> AssistantFences.key(words.canonicalId, words.firstCard + n) })
                    }
                    words.block?.let { DrawChatMarkdownBlock(it, words.cacheId, viewKeys = viewKeys) }
                }
            }
        }
    }
    if (words.sourceName != null) {
        JGroupItem(position, showTopDivider = false) {
            Column(Modifier.fillMaxWidth().padding(start = replySourcePadding, end = replySourcePadding,
                top = if (tile.first) replySourcePadding else Dp(0f), bottom = if (tile.last) replySourcePadding else Dp(0f))) {
                content()
            }
        }
    } else AssistantAnswerFrame(boxed = true, position = position, content = content)
}
