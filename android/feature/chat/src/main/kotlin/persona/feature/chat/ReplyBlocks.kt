package persona.feature.chat

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.wrapContentHeight
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.clipToBounds
import androidx.compose.ui.draw.drawWithContent
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.BlendMode
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.CompositingStrategy
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.LinkAnnotation
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.withLink
import androidx.compose.ui.text.withStyle
import androidx.compose.ui.unit.em
import androidx.compose.ui.unit.isSpecified
import com.mikepenz.markdown.model.MarkdownAnnotator
import com.mikepenz.markdown.model.markdownAnnotator
import org.intellij.markdown.MarkdownElementTypes
import org.intellij.markdown.ast.ASTNode
import org.intellij.markdown.ast.findChildOfType
import org.intellij.markdown.ast.getTextInNode
import org.intellij.markdown.flavours.gfm.GFMElementTypes
import persona.core.designsystem.InterfaceContent
import persona.core.designsystem.JIcon
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JTextButton
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.RichTextTokens
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PhIcons

/** The reply around it is still being written (#2984): its quotes do not fold yet; they would fold and open as the
 *  words came. */
internal val LocalReplyStreaming = staticCompositionLocalOf { false }

/** A code block's title bar, as Telegram draws it (#2984): the fence's language on the left (none when it names none),
 *  Copy on the right, which takes the whole block. On the block's own well, so bar and code read as one block. */
@Composable
internal fun CodeBar(language: String, onCopy: () -> Unit) {
    val palette = PersonaTheme.palette
    Column(Modifier.fillMaxWidth().background(palette.codeHeader)) {
        Row(Modifier.fillMaxWidth().padding(start = Tokens.Space.m),
            verticalAlignment = Alignment.CenterVertically) {
            Text(language, Modifier.weight(1f), style = PersonaTheme.type.caption, color = palette.ink2, maxLines = 1)
            JTextButton(stringResource(R.string.chat_content_copy), onCopy, icon = PhIcons.Copy)
        }
        if (palette.codeHeader.alpha > 0f && palette.codeBorder.alpha > 0f) {
            Box(Modifier.fillMaxWidth().height(RichTextTokens.codeHeaderDivider).background(palette.codeBorder))
        }
    }
}

/** A code span's words: the backticks off, and the one space CommonMark takes off each end. */
internal fun codeSpanWords(span: String): String {
    val inner = span.trim('`')
    return if (inner.length > 2 && inner.startsWith(" ") && inner.endsWith(" ") && inner.isNotBlank()) inner.substring(1, inner.length - 1) else inner
}

private val LINKS = setOf(MarkdownElementTypes.INLINE_LINK, MarkdownElementTypes.FULL_REFERENCE_LINK,
    MarkdownElementTypes.SHORT_REFERENCE_LINK, MarkdownElementTypes.AUTOLINK)

private val CJK_SCRIPTS = setOf(Character.UnicodeScript.HAN, Character.UnicodeScript.HIRAGANA,
    Character.UnicodeScript.KATAKANA, Character.UnicodeScript.HANGUL, Character.UnicodeScript.BOPOMOFO)

internal fun isCjkCodeNeighbor(point: Int): Boolean =
    Character.isLetter(point) && Character.UnicodeScript.of(point) in CJK_SCRIPTS

private fun ASTNode.codeAt(offset: Int): ASTNode? {
    if (type == MarkdownElementTypes.CODE_SPAN && startOffset == offset) return this
    return children.firstOrNull { offset >= it.startOffset && offset < it.endOffset }?.codeAt(offset)
}

/** The Markdown renderer still owns the enclosing link. Only unlinked code gets a Copy action and neutral fill. */
internal fun copyingCode(
    root: ASTNode?,
    ink: Color,
    copy: ((String) -> Unit)?,
    inlineCodeBackground: Color = Color.Unspecified,
): MarkdownAnnotator = markdownAnnotator { content, child ->
    if (child.type != MarkdownElementTypes.CODE_SPAN) return@markdownAnnotator false
    // The renderer copies link labels into a detached tree. Recover their original context by source offset.
    val original = if (root != null && generateSequence(child) { it.parent }.last() !== root) {
        root.codeAt(child.startOffset) ?: child
    } else child
    val ancestors = generateSequence(original.parent) { it.parent }.toList()
    val link = ancestors.firstOrNull { it.type in LINKS }
    val hasHighlight = ancestors.any { it.type == GFMElementTypes.HIGHLIGHT }
    val customInk = hasHighlight || ancestors.any { it.type == MarkdownElementTypes.BLOCK_QUOTE }
    val style = SpanStyle(
        fontFamily = FontFamily.Monospace,
        fontSize = 0.94.em,
        color = if (link != null || customInk) Color.Unspecified else ink,
        background = if (link == null && !hasHighlight) inlineCodeBackground else Color.Unspecified,
    )
    val words = codeSpanWords(child.getTextInNode(content).toString())

    // PathLinks wraps a bare path span in a synthetic link. Use the original span's neighbors outside that wrapper.
    val pathLink = link?.takeIf {
        it.type == MarkdownElementTypes.INLINE_LINK && child.startOffset == it.startOffset + 1 &&
            content.getOrNull(child.endOffset) == ']' &&
            it.findChildOfType(MarkdownElementTypes.LINK_DESTINATION)?.let { dest ->
                content.startsWith(PathLinks.SCHEME, dest.startOffset)
            } == true
    }
    val start = pathLink?.startOffset ?: child.startOffset
    val end = pathLink?.endOffset ?: child.endOffset
    if (start > 0 && isCjkCodeNeighbor(content.codePointBefore(start))) append('\u2009')
    if (copy != null && link == null) {
        withLink(LinkAnnotation.Clickable("copy-code") { copy(words) }) { withStyle(style) { append(words) } }
    } else {
        withStyle(style) { append(words) }
    }
    if (end < content.length && isCjkCodeNeighbor(content.codePointAt(end))) append('\u2009')
    true
}

/** A reply's quote, as Telegram draws it (#2984): a leading bar on a quiet card, with an optional quote mark at
 *  its top end (omitted in Brief). A long one (more than about four lines of [lineStyle]) is folded with its end faded:
 *  a tap opens it, its chevron folds it again. */
@Composable
internal fun ReplyQuote(lineStyle: TextStyle, disclosureKey: String? = null, content: @Composable () -> Unit) {
    val palette = PersonaTheme.palette
    val streaming = LocalReplyStreaming.current
    // about four lines: the style's line height, else its font size and the line spacing a paragraph has (1.25)
    val body = PersonaTheme.type.body
    val line = listOf(lineStyle.lineHeight, body.lineHeight).firstOrNull { it.isSpecified }
        ?: (listOf(lineStyle.fontSize, body.fontSize).first { it.isSpecified } * 1.25f)
    val fold = with(LocalDensity.current) { (line * 4).toDp() + Tokens.Space.m }
    val foldPx = with(LocalDensity.current) { fold.roundToPx() }
    var full by remember { mutableIntStateOf(0) }
    val disclosure = rememberReplyDisclosure(disclosureKey)
    val open = disclosure.open
    val folds = !streaming && full > foldPx + with(LocalDensity.current) { Tokens.Space.xl.roundToPx() }
    val folded = folds && !open
    val expand = stringResource(R.string.chat_content_quote_more)
    val collapse = stringResource(R.string.chat_content_quote_less)
    val quoteRadius = RichTextTokens.styleQuoteRadius
    val quoteBarWidth = RichTextTokens.styleQuoteBar
    val showQuoteMark = palette.quoteMark.alpha > 0f
    // The library indents the quote's words (ChatMarkdown's `blockQuote` padding) and draws a hairline at their left
    // edge: the card's own bar is drawn over it.
    Box(Modifier.fillMaxWidth().clip(RoundedCornerShape(quoteRadius)).background(palette.quoteFill)
        .drawWithContent {
            drawContent()
            drawRect(palette.quoteBar, size = Size(quoteBarWidth.toPx(), size.height))
        }) {
        Box(Modifier.fillMaxWidth()
            .padding(
                end = if (showQuoteMark || folds) Tokens.Space.xxl else Tokens.Space.m,
                top = Tokens.Space.s,
                bottom = Tokens.Space.s,
            )
            .then(if (folded) Modifier.heightIn(max = fold).clipToBounds().fade(palette.ink).clickable(onClickLabel = expand) { disclosure.setOpen(true) }
                .semantics { contentDescription = expand } else Modifier)) {
            Box(Modifier.wrapContentHeight(Alignment.Top, unbounded = true).onSizeChanged { full = it.height }) { content() }
        }
        if (showQuoteMark) {
            JIcon(PhIcons.Quotes, null, Modifier.align(Alignment.TopEnd).padding(Tokens.Space.s), size = Tokens.Space.l,
                tint = palette.quoteMark, decorative = true)
        }
        if (folds) InterfaceContent {
            JIconButton(if (open) PhIcons.CaretUp else PhIcons.CaretDown, if (open) collapse else expand,
                { disclosure.setOpen(!open) }, Modifier.align(Alignment.BottomEnd))
        }
    }
}

/** The end of a folded quote fades out: a mask, so any opaque [solid] does. */
private fun Modifier.fade(solid: Color): Modifier = graphicsLayer(compositingStrategy = CompositingStrategy.Offscreen).drawWithContent {
    drawContent()
    drawRect(Brush.verticalGradient(0.6f to solid, 1f to solid.copy(alpha = 0f)), blendMode = BlendMode.DstIn)
}
