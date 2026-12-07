package persona.feature.chat

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.EnterTransition
import androidx.compose.animation.ExitTransition
import androidx.compose.animation.expandVertically
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.shrinkVertically
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.style.TextOverflow
import persona.core.designsystem.JIcon
import persona.core.designsystem.MessageContextGroup
import persona.core.domain.AttachedFile
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.SharedMotion
import persona.core.designsystem.Tokens
import persona.core.domain.lines.ChatLine
import persona.core.domain.views.PersonaActionTag

/**
 * Where a message sent from a card sits against the card it answers (plan B, docs/assistant/assistant-views.md "Card
 * replies in the chat", web `lib/card-reply-place.ts`). Presentation only: the message, what the model reads and what
 * chat search finds stay the hub's text.
 */
internal data class CardReplyPlace(
    /** The card is right above: the line before is the reply that drew it, nothing in between. */
    val attached: Boolean,
    /** The line holding the card, when it is in the loaded lines: the receipt scrolls back to it. */
    val cardLine: String?,
)

/** The text item a card key names (`<item id>/<n>`, [persona.core.domain.views.AssistantFences.key]). */
internal fun cardItemOf(view: String): String = view.substringBeforeLast('/', view).ifEmpty { view }

/**
 * Each card answer's place, by its message id. [lines] in chat order, oldest first; [canonical] maps a display item id
 * to the transcript id the card was keyed with ([LocalCanonicalItemIds]).
 */
internal fun cardReplyPlaces(lines: List<ChatLine>, canonical: (String) -> String = { it }): Map<String, CardReplyPlace> {
    val replies = lines.withIndex().mapNotNull { (index, line) ->
        val item = (line as? ChatLine.Row)?.takeIf { it.row.type == "user" }?.row?.item?.item ?: return@mapNotNull null
        val tag = PersonaActionTag.split(item.text.orEmpty())?.second ?: return@mapNotNull null
        Triple(index, item.id, cardItemOf(tag.view))
    }
    if (replies.isEmpty()) return emptyMap()
    fun holds(line: ChatLine?, card: String): Boolean {
        val item = (line as? ChatLine.Row)?.takeIf { it.row.type == "reply" }?.row?.item?.item ?: return false
        return item.id == card || canonical(item.id) == card
    }
    return replies.associate { (index, id, card) ->
        val owner = lines.firstOrNull { holds(it, card) }
        id to CardReplyPlace(attached = holds(lines.getOrNull(index - 1), card), cardLine = owner?.contentKey)
    }
}

/** The chat's card answers' places (the chat page provides them; none: every card answer is a receipt with no jump). */
internal val LocalCardReplyPlaces = staticCompositionLocalOf<Map<String, CardReplyPlace>> { emptyMap() }

/** Scrolls to a card within its logical line; null where the chat cannot jump. */
internal val LocalCardReplyJump = staticCompositionLocalOf<((lineKey: String, viewKey: String) -> Unit)?> { null }

/** One line naming what was chosen: the reply's first words, then the form's values not already in them. */
internal fun cardReplySummary(text: String, values: Map<String, String>): String {
    val first = text.lineSequence().map(String::trim).firstOrNull(String::isNotEmpty).orEmpty()
    val rest = values.values.map(String::trim).filter { it.isNotEmpty() && !first.contains(it) }
    return (listOf(first) + rest).filter(String::isNotEmpty).joinToString(" · ")
}

/** A card's answer as the chat draws it: what it carries (contexts, files, photos) above, then [CardReplyNote]. */
@Composable
internal fun CardReplyMessage(id: String, text: String, tag: PersonaActionTag, contexts: List<persona.core.domain.MessageContext>,
    attached: List<AttachedFile>, photos: List<String>, files: List<String>, images: (@Composable () -> Unit)?) {
    val place = LocalCardReplyPlaces.current[id]
    val jump = LocalCardReplyJump.current
    val extras = images != null || photos.isNotEmpty() || attached.isNotEmpty() || contexts.isNotEmpty() || files.isNotEmpty()
    Column(Modifier.fillMaxWidth(), horizontalAlignment = Alignment.End) {
        if (extras) {
            val opener = LocalUriHandler.current
            MessageContextGroup(contexts, "$id/contexts", opener::openUri)
            AttachedFileCards(attached)
            images?.invoke()
            if (photos.isNotEmpty()) AttachedPhotoRow(photos)
            FileChips(files, alignEnd = true)
        }
        CardReplyNote(text, tag, attached = place?.attached == true && !extras,
            onJump = place?.cardLine?.let { line -> jump?.let { go -> { go(line, tag.view) } } })
    }
}

/**
 * A card's answer without a bubble: right under its card ([attached]) one quiet line, "Chosen · Show full text";
 * anywhere else a one-line receipt on the right naming the choice, with a way back to the card when it is loaded
 * ([onJump]). Either opens to the whole text the hub sent and the form's values. Same on Glass, Brief and Board.
 */
@Composable
internal fun CardReplyNote(text: String, tag: PersonaActionTag, attached: Boolean, onJump: (() -> Unit)?, modifier: Modifier = Modifier) {
    var open by rememberSaveable(tag.view, tag.action) { mutableStateOf(false) }
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val summary = cardReplySummary(text, tag.values)
    val state = stringResource(if (open) R.string.chat_card_reply_hide else R.string.chat_card_reply_show)
    val toggle = Modifier.clickable(role = Role.Button, onClickLabel = state) { open = !open }.semantics { stateDescription = state }
    Column(modifier.fillMaxWidth(), horizontalAlignment = if (attached) Alignment.Start else Alignment.End) {
        if (attached) {
            Row(Modifier.clip(RoundedCornerShape(Tokens.Radius.badge)).then(toggle).height(Tokens.Size.iconXS)
                .padding(horizontal = Tokens.Space.xxs).testTag("card-reply-attached"),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs), verticalAlignment = Alignment.CenterVertically) {
                JIcon(PersonaIcons.done, decorative = true, size = Tokens.Size.markXS, tint = palette.accent)
                Text(stringResource(if (open) R.string.chat_card_reply_chosen_hide else R.string.chat_card_reply_chosen_show), style = type.micro, color = palette.ink3, maxLines = 1)
                JIcon(if (open) PersonaIcons.collapse else PersonaIcons.expand, decorative = true, size = Tokens.Size.markXS, tint = palette.ink3)
            }
        } else {
            Row(Modifier.padding(start = Tokens.Space.xl), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                verticalAlignment = Alignment.CenterVertically) {
                Row(Modifier.weight(1f, fill = false).clip(CircleShape).background(palette.userBubble)
                    .border(Tokens.Size.hairline, palette.line, CircleShape).then(toggle).height(Tokens.Size.wellXS)
                    .padding(horizontal = Tokens.Space.m).testTag("card-reply-receipt"),
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs), verticalAlignment = Alignment.CenterVertically) {
                    JIcon(PersonaIcons.done, decorative = true, size = Tokens.Size.markXS, tint = palette.accent)
                    Text(stringResource(R.string.chat_card_reply_receipt), style = type.micro, color = palette.ink2, maxLines = 1)
                    if (summary.isNotEmpty()) Text("· $summary", Modifier.weight(1f, fill = false).testTag("card-reply-summary"),
                        style = type.micro, color = palette.ink, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    JIcon(if (open) PersonaIcons.collapse else PersonaIcons.expand, decorative = true, size = Tokens.Size.markXS, tint = palette.ink2)
                }
                if (onJump != null) {
                    Box(Modifier.size(Tokens.Size.wellXS).clip(CircleShape)
                        .clickable(role = Role.Button, onClickLabel = stringResource(R.string.chat_card_reply_go_to_card), onClick = onJump)
                        .testTag("card-reply-jump"), contentAlignment = Alignment.Center) {
                        JIcon(PersonaIcons.queueUp, stringResource(R.string.chat_card_reply_go_to_card), size = Tokens.Size.markS, tint = palette.ink3)
                    }
                }
            }
        }
        val reduceMotion = PersonaTheme.reduceMotion
        AnimatedVisibility(open,
            enter = if (reduceMotion) EnterTransition.None else fadeIn(SharedMotion.reveal()) + expandVertically(SharedMotion.reveal(), expandFrom = Alignment.Top),
            exit = if (reduceMotion) ExitTransition.None else fadeOut(SharedMotion.reveal()) + shrinkVertically(SharedMotion.reveal(), shrinkTowards = Alignment.Top)) {
            SelectionContainer {
                Column(Modifier.padding(top = Tokens.Space.xs).widthIn(max = Tokens.Size.readable).clip(RoundedCornerShape(Tokens.Radius.control))
                    .background(palette.sunken).border(Tokens.Size.hairline, palette.line, RoundedCornerShape(Tokens.Radius.control))
                    .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s).testTag("card-reply-detail"),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                    if (text.isNotBlank()) Text(text, style = type.caption, color = palette.ink)
                    if (tag.values.isNotEmpty()) Column(Modifier.testTag("card-reply-values")) {
                        tag.values.entries.sortedBy { it.key }.forEach { (name, value) ->
                            Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                                Text(name, style = type.micro, color = palette.ink3)
                                Text(value, style = type.micro, color = palette.ink2)
                            }
                        }
                    }
                }
            }
        }
    }
}
