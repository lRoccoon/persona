package persona.feature.chat

import org.intellij.markdown.MarkdownElementTypes
import org.intellij.markdown.ast.ASTNode
import org.intellij.markdown.ast.findChildOfType
import org.intellij.markdown.parser.CancellationToken
import org.intellij.markdown.parser.MarkdownParser
import persona.core.contracts.api.ReplyImageSource
import persona.core.designsystem.PersonaGfmFlavourDescriptor
import java.net.URI
import java.util.TreeMap

internal data class ReplyPicture(
    val url: String,
    val alt: String,
    val host: String,
    val localPath: String? = null,
    val fromCodeSpan: Boolean = false,
    val standalone: Boolean = true,
) {
    val isLocal: Boolean get() = localPath != null
}

/**
 * Replaces parsed web and (when enabled) local-path Markdown images and backtick image file paths with
 * grouped picture runs. Code fences, indented code blocks, linked pictures and quoted text retain their Markdown.
 */
internal class ReplyImageDocument private constructor(
    val original: String,
    val markdown: String,
    val pictures: List<ReplyPicture>,
    private val marker: String,
    private val groups: List<List<Int>>,
) {
    fun groupIndices(fence: String): List<Int>? {
        val lines = fence.lineSequence().map { it.trim() }.iterator()
        if (!lines.hasNext() || lines.next() != "~~~$marker" || !lines.hasNext()) return null
        return lines.next().toIntOrNull()?.let(groups::getOrNull)
    }

    fun picturesIn(fence: String): List<ReplyPicture>? = groupIndices(fence)?.map(pictures::get)

    /** The original omitted this marker, but an append can supply it or complete it across the old end. */
    fun hasMarkerInAppend(text: String): Boolean =
        text.indexOf(marker, (original.length - marker.length + 1).coerceAtLeast(0)) >= 0

    fun group(fence: String): IntRange? =
        groupIndices(fence)?.takeIf { it.isNotEmpty() }?.let { it.first()..it.last() }

    fun inline(link: String): Int? = link.removePrefix("$marker:").takeIf { it != link }
        ?.toIntOrNull()?.takeIf { it in pictures.indices }

    fun localIndexOf(rawPath: String, cwd: String): Int? {
        val target = LocalMarkdownPath.resolve(rawPath, cwd.ifBlank { "~" })
        val idx = pictures.indexOfFirst { pic ->
            pic.localPath != null && LocalMarkdownPath.resolve(pic.localPath, cwd.ifBlank { "~" }) == target
        }
        return idx.takeIf { it >= 0 }
    }

    private sealed interface RawOccurrence {
        val start: Int
        val end: Int

        data class MarkdownImg(override val start: Int, override val end: Int, val picture: ReplyPicture) : RawOccurrence

        data class BacktickImg(
            override val start: Int,
            override val end: Int,
            val localPath: String,
            val inTopParagraph: Boolean,
            val blockEnd: Int,
        ) : RawOccurrence
    }

    private data class SpanMatch(val start: Int, val end: Int, val pictureIndex: Int, val picture: ReplyPicture)

    companion object {
        fun mayContainPictures(text: String, allowLocal: Boolean): Boolean =
            text.contains("![") || (allowLocal && text.contains('`') && LocalMarkdownPath.containsImageExtension(text))

        fun parse(text: String, allowLocal: Boolean = false, cwd: String = ""): ReplyImageDocument? {
            if (!mayContainPictures(text, allowLocal)) return null
            val root = MarkdownParser(PersonaGfmFlavourDescriptor(), cancellationToken = CancellationToken.NonCancellable)
                .buildMarkdownTreeFromString(text, 0)
            val rawOccurrences = mutableListOf<RawOccurrence>()

            fun collect(node: ASTNode, topBlock: ASTNode) {
                when (node.type) {
                    MarkdownElementTypes.IMAGE -> {
                        val link = node.findChildOfType(MarkdownElementTypes.INLINE_LINK) ?: return
                        val destination = link.findChildOfType(MarkdownElementTypes.LINK_DESTINATION) ?: return
                        val rawDest = text.substring(destination.startOffset, destination.endOffset).removeSurrounding("<", ">")
                        val alt = link.findChildOfType(MarkdownElementTypes.LINK_TEXT)?.let {
                            text.substring(it.startOffset, it.endOffset).removeSurrounding("[", "]")
                        }.orEmpty()
                        val web = ChatLinks.webUrl(rawDest)
                        if (web != null) {
                            rawOccurrences.add(RawOccurrence.MarkdownImg(node.startOffset, node.endOffset, ReplyPicture(web, alt, URI(web).host)))
                        } else if (allowLocal) {
                            val local = LocalMarkdownPath.parseLocalPath(rawDest) ?: return
                            rawOccurrences.add(RawOccurrence.MarkdownImg(node.startOffset, node.endOffset, ReplyPicture(local.path, alt, "", localPath = local.path)))
                        }
                    }
                    MarkdownElementTypes.CODE_SPAN -> if (allowLocal) {
                        val span = text.substring(node.startOffset, node.endOffset)
                        val localPath = LocalMarkdownPath.codeSpanImagePath(codeSpanWords(span)) ?: return
                        rawOccurrences.add(
                            RawOccurrence.BacktickImg(
                                start = node.startOffset,
                                end = node.endOffset,
                                localPath = localPath,
                                inTopParagraph = topBlock.type == MarkdownElementTypes.PARAGRAPH,
                                blockEnd = topBlock.endOffset,
                            ),
                        )
                    }
                    MarkdownElementTypes.INLINE_LINK, MarkdownElementTypes.BLOCK_QUOTE, MarkdownElementTypes.CODE_FENCE,
                    MarkdownElementTypes.CODE_BLOCK -> Unit
                    else -> node.children.forEach { collect(it, topBlock) }
                }
            }

            for (top in root.children) {
                when (top.type) {
                    MarkdownElementTypes.BLOCK_QUOTE, MarkdownElementTypes.CODE_FENCE, MarkdownElementTypes.CODE_BLOCK -> Unit
                    else -> collect(top, top)
                }
            }
            if (rawOccurrences.isEmpty()) return null

            val effectiveCwd = cwd.ifBlank { "~" }
            fun canon(path: String): String = LocalMarkdownPath.resolve(path, effectiveCwd)

            val markdownLocalCanons = HashSet<String>()
            val markdownLocalAlts = HashMap<String, String>()
            for (occ in rawOccurrences) {
                if (occ is RawOccurrence.MarkdownImg && occ.picture.localPath != null) {
                    val c = canon(occ.picture.localPath)
                    markdownLocalCanons += c
                    if (occ.picture.alt.isNotEmpty() && c !in markdownLocalAlts) {
                        markdownLocalAlts[c] = occ.picture.alt
                    }
                }
            }

            // Deduplicate backtick images against explicit Markdown images and earlier backtick mentions.
            val seenBacktickCanons = HashSet<String>()
            val activeOccurrences = ArrayList<RawOccurrence>(rawOccurrences.size)
            for (occ in rawOccurrences) {
                when (occ) {
                    is RawOccurrence.MarkdownImg -> activeOccurrences += occ
                    is RawOccurrence.BacktickImg -> {
                        val c = canon(occ.localPath)
                        if (c !in markdownLocalCanons && seenBacktickCanons.add(c)) {
                            activeOccurrences += occ
                        }
                    }
                }
            }
            if (activeOccurrences.isEmpty()) return null

            // Determine which active backtick occurrences sit on standalone image-only lines inside top-level paragraphs.
            val standaloneBackticks = HashSet<Int>()
            var idx = 0
            while (idx < activeOccurrences.size) {
                val first = activeOccurrences[idx]
                val lineStart = text.lastIndexOf('\n', first.start - 1) + 1
                val lineEnd = text.indexOf('\n', first.end).takeIf { it >= 0 } ?: text.length
                var last = idx
                while (last + 1 < activeOccurrences.size && activeOccurrences[last + 1].start < lineEnd) last++
                val lineSlice = activeOccurrences.subList(idx, last + 1)
                if (lineSlice.any { it is RawOccurrence.BacktickImg }) {
                    val allEligible = lineSlice.all { token ->
                        when (token) {
                            is RawOccurrence.BacktickImg -> token.inTopParagraph
                            is RawOccurrence.MarkdownImg -> token.picture.isLocal
                        }
                    }
                    val beforeBlank = text.substring(lineStart, lineSlice.first().start).isBlank()
                    val afterBlank = text.substring(lineSlice.last().end, lineEnd).isBlank()
                    val betweenBlank = (0 until lineSlice.size - 1).all { k ->
                        text.substring(lineSlice[k].end, lineSlice[k + 1].start).isBlank()
                    }
                    if (allEligible && beforeBlank && afterBlank && betweenBlank) {
                        for (token in lineSlice) {
                            if (token is RawOccurrence.BacktickImg) standaloneBackticks += token.start
                        }
                    }
                }
                idx = last + 1
            }

            // Build ordered picture list (deduplicating local paths by canonical resolved path when allowLocal is true).
            val pictures = ArrayList<ReplyPicture>(activeOccurrences.size)
            val localIndexByCanon = HashMap<String, Int>()
            val occPictureIndex = IntArray(rawOccurrences.size)
            val activeStarts = activeOccurrences.mapTo(HashSet(activeOccurrences.size)) { it.start }
            for ((rawIdx, occ) in rawOccurrences.withIndex()) {
                when (occ) {
                    is RawOccurrence.MarkdownImg -> {
                        val lp = occ.picture.localPath
                        if (lp == null || !allowLocal) {
                            occPictureIndex[rawIdx] = pictures.size
                            pictures += occ.picture
                        } else {
                            val c = canon(lp)
                            val existing = localIndexByCanon[c]
                            if (existing == null) {
                                occPictureIndex[rawIdx] = pictures.size
                                localIndexByCanon[c] = pictures.size
                                pictures += occ.picture.copy(alt = occ.picture.alt.ifEmpty { markdownLocalAlts[c].orEmpty() })
                            } else {
                                occPictureIndex[rawIdx] = existing
                            }
                        }
                    }
                    is RawOccurrence.BacktickImg -> {
                        val c = canon(occ.localPath)
                        val existing = localIndexByCanon[c]
                        if (existing == null) {
                            occPictureIndex[rawIdx] = pictures.size
                            localIndexByCanon[c] = pictures.size
                            pictures += ReplyPicture(
                                url = occ.localPath,
                                alt = markdownLocalAlts[c].orEmpty(),
                                host = "",
                                localPath = occ.localPath,
                                fromCodeSpan = c !in markdownLocalCanons,
                                standalone = occ.start in standaloneBackticks,
                            )
                        } else {
                            occPictureIndex[rawIdx] = existing
                        }
                    }
                }
            }

            // Partition active occurrences into span replacements vs block-end insertions.
            val matches = ArrayList<SpanMatch>()
            val blockInsertions = TreeMap<Int, MutableList<Int>>()
            val emittedMarkdownLocal = HashSet<String>()
            for ((rawIdx, occ) in rawOccurrences.withIndex()) {
                val picIdx = occPictureIndex[rawIdx]
                if (occ is RawOccurrence.MarkdownImg && (occ.picture.localPath == null || !allowLocal)) {
                    matches += SpanMatch(occ.start, occ.end, picIdx, pictures[picIdx])
                } else if (occ is RawOccurrence.MarkdownImg && occ.picture.localPath != null) {
                    val c = canon(occ.picture.localPath)
                    if (emittedMarkdownLocal.add(c)) {
                        matches += SpanMatch(occ.start, occ.end, picIdx, pictures[picIdx])
                    } else {
                        // Duplicate local Markdown image: strip duplicate syntax without adding a second tile.
                        matches += SpanMatch(occ.start, occ.end, -1, pictures[picIdx])
                    }
                } else if (occ is RawOccurrence.BacktickImg && occ.start in activeStarts) {
                    if (occ.start in standaloneBackticks) {
                        matches += SpanMatch(occ.start, occ.end, picIdx, pictures[picIdx])
                    } else {
                        val nextStandaloneLineStart = activeOccurrences
                            .firstOrNull { it is RawOccurrence.BacktickImg && it.start > occ.end && it.end <= occ.blockEnd && it.start in standaloneBackticks }
                            ?.let { text.lastIndexOf('\n', it.start - 1).takeIf { nl -> nl >= occ.end } }
                        val insertionAt = nextStandaloneLineStart ?: occ.blockEnd
                        blockInsertions.getOrPut(insertionAt) { ArrayList() }.add(picIdx)
                    }
                }
            }

            // Generated markers never collide with examples or links the author supplied.
            var marker = "persona-reply-images"
            while (text.contains(marker)) marker += "x"
            val groups = mutableListOf<List<Int>>()
            val out = StringBuilder(text.length + 64)
            var cursor = 0
            val insertionEntries = blockInsertions.entries.toList()
            var insertionPtr = 0

            fun appendStandaloneFence(indices: List<Int>) {
                if (indices.isEmpty()) return
                if (out.isNotEmpty() && out.last() != '\n') out.append('\n')
                if (out.length >= 2 && out[out.length - 2] != '\n') out.append('\n')
                out.append("~~~").append(marker).append('\n')
                    .append(groups.size).append("\n~~~\n\n")
                groups.add(indices)
            }

            fun flushInsertionsUpTo(limit: Int) {
                while (insertionPtr < insertionEntries.size && insertionEntries[insertionPtr].key <= limit) {
                    val (offset, indices) = insertionEntries[insertionPtr++]
                    if (offset > cursor) {
                        out.append(text, cursor, offset)
                        cursor = offset
                    }
                    appendStandaloneFence(indices)
                }
            }

            var index = 0
            while (index < matches.size) {
                val found = matches[index]
                flushInsertionsUpTo(found.start)
                if (found.pictureIndex < 0) {
                    out.append(text, cursor, found.start)
                    cursor = found.end
                    index++
                    continue
                }
                val lineStart = text.lastIndexOf('\n', found.start - 1) + 1
                val lineEnd = text.indexOf('\n', found.end).takeIf { it >= 0 } ?: text.length
                // All pictures of the same kind on an otherwise empty line form one block (including a line within a paragraph).
                var last = index
                while (last + 1 < matches.size && matches[last + 1].start < lineEnd &&
                    matches[last + 1].pictureIndex >= 0 &&
                    matches[last + 1].picture.isLocal == found.picture.isLocal &&
                    text.substring(matches[last].end, matches[last + 1].start).isBlank()
                ) last++
                val alone = lineStart >= cursor &&
                    text.substring(lineStart, found.start).isBlank() &&
                    text.substring(matches[last].end, lineEnd).isBlank()
                if (!alone) {
                    if (found.picture.isLocal) {
                        // Lift local inline images into their own block while preserving surrounding text,
                        // so failures surface the complete reason and manual Retry (aligned with iOS PR #12102).
                        val before = text.substring(cursor, found.start).trimEnd(' ', '\t')
                        out.append(before)
                        if (out.isNotEmpty() && out.last() != '\n') out.append('\n')
                        out.append("\n~~~").append(marker).append('\n')
                            .append(groups.size).append("\n~~~\n\n")
                        groups.add(listOf(found.pictureIndex))
                        var nextCursor = found.end
                        while (nextCursor < text.length && (text[nextCursor] == ' ' || text[nextCursor] == '\t')) nextCursor++
                        cursor = nextCursor
                    } else {
                        out.append(text, cursor, found.start)
                        out.append("![").append(found.picture.alt).append("](").append(marker).append(':').append(found.pictureIndex).append(')')
                        cursor = found.end
                    }
                    index++
                    continue
                }
                var end = lineEnd
                while (last + 1 < matches.size) {
                    val next = matches[last + 1]
                    if (next.pictureIndex < 0 || next.picture.isLocal != found.picture.isLocal) break
                    if (insertionPtr < insertionEntries.size && insertionEntries[insertionPtr].key < next.start) break
                    if (!text.substring(end, next.start).isBlank()) break
                    val nextEnd = text.indexOf('\n', next.end).takeIf { it >= 0 } ?: text.length
                    var nextLast = last + 1
                    while (nextLast + 1 < matches.size && matches[nextLast + 1].start < nextEnd &&
                        matches[nextLast + 1].pictureIndex >= 0 &&
                        matches[nextLast + 1].picture.isLocal == found.picture.isLocal &&
                        text.substring(matches[nextLast].end, matches[nextLast + 1].start).isBlank()
                    ) nextLast++
                    if (!text.substring(matches[nextLast].end, nextEnd).isBlank()) break
                    last = nextLast
                    end = nextEnd
                }
                out.append(text, cursor, lineStart).append("~~~").append(marker).append('\n')
                    .append(groups.size).append("\n~~~")
                groups.add((index..last).map { matches[it].pictureIndex })
                cursor = end
                index = last + 1
            }
            flushInsertionsUpTo(text.length)
            if (cursor < text.length) out.append(text, cursor, text.length)
            if (groups.isEmpty() && pictures.all { it.isLocal }) return null
            return ReplyImageDocument(text, out.toString(), pictures, marker, groups)
        }
    }
}

internal object ReplyImageLayout {
    const val viewer = ReplyImageSource.MAX_SIZE
    const val height = 240f
    const val maximumWidth = 480f
    const val gap = 4f
    const val mostShown = 6

    fun request(points: Float, density: Float) = ReplyImageSource.sizeFor(points * density.coerceAtLeast(1f))

    fun single(width: Int?, pixelsHigh: Int?, column: Float): Pair<Float, Float> {
        if (width == null || pixelsHigh == null) return minOf(column, height * 4 / 3) to height
        if (width <= column && pixelsHigh <= height) return width.toFloat() to pixelsHigh.toFloat()
        return minOf(column, maxOf(height * 3 / 4, height * width / pixelsHigh)) to height
    }

    fun columns(count: Int) = if (count == 2 || count == 4) 2 else 3
    fun square(count: Int, width: Float): Float {
        val across = if (count == 2) 2 else 3
        return ((minOf(width, maximumWidth) - gap * (across - 1)) / across).coerceAtLeast(1f)
    }
}
