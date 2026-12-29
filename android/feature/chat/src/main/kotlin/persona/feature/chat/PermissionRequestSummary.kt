package persona.feature.chat

import persona.core.designsystem.text
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import persona.core.contracts.Interaction
import persona.core.contracts.SettingsApprovalDiff
import persona.core.designsystem.JTextButton
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.PersonaTypography
import persona.core.designsystem.Tokens
import persona.core.designsystem.cardLinkAnnotatedString
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.OutboundBodySource
import persona.core.domain.answer.OutboundPreviewFoldLines
import persona.core.domain.answer.OutboundPreviewSummary
import persona.core.domain.answer.outboundPreviewSummary
import persona.core.domain.answer.permissionSummary

/**
 * Hoisted expansion and visual-overflow state of one outbound preview block (U1-V1/V2). The phone permission card
 * shares it with the Allow and Always action gates so neither can approve while the canonical body is still folded
 * or visually overflowing.
 */
@Stable
class OutboundPreviewExpandState internal constructor() {
    var expanded by mutableStateOf(false)
        internal set
    var hasVisualOverflow by mutableStateOf(false)
        internal set

    /** True while the canonical body is folded or visually overflowing and has not been expanded yet. */
    fun blocksReview(preview: OutboundPreviewSummary): Boolean =
        !expanded && (preview.bodyLines > OutboundPreviewFoldLines || hasVisualOverflow)
}

/** Remembers [OutboundPreviewExpandState] for one preview occurrence; a new card or body resets it. */
@Composable
fun rememberOutboundPreviewExpandState(interaction: Interaction): OutboundPreviewExpandState {
    val preview = remember(interaction) { interaction.outboundPreviewSummary() }
    return remember(interaction.id, interaction.createdAt, preview.body) { OutboundPreviewExpandState() }
}

/** True when the phone preview gate is open: no canonical preview body remains folded or visually overflowing. */
fun outboundPreviewApprovalGateOpen(interaction: Interaction, state: OutboundPreviewExpandState): Boolean {
    if (interaction.messagePreview == null) return true
    val preview = interaction.outboundPreviewSummary()
    if (preview.bodySource == OutboundBodySource.Absent || preview.body.isNullOrBlank()) return true
    return !state.blocksReview(preview)
}

/**
 * Whether a phone permission action passes the outbound preview gate. Allow, Always and OwnerReply all emit an
 * allow decision, so all three wait for full preview review. [previewShown] is false for card bodies that do not
 * render [OutboundPreviewBlock] (secret run/handoff or command input), so they never wait on a control the owner
 * cannot reach.
 */
fun phoneOutboundActionAllowed(
    interaction: Interaction,
    action: AnswerAction,
    state: OutboundPreviewExpandState,
    previewShown: Boolean = true,
): Boolean = when (action) {
    AnswerAction.Allow, AnswerAction.Always, AnswerAction.OwnerReply ->
        if (previewShown) outboundPreviewApprovalGateOpen(interaction, state) else true
    else -> true
}

/** Shared by the request inbox and the conversation authorization panel. */
@Composable
fun PermissionRequestSummary(request: Interaction, maxLines: Int = Int.MAX_VALUE, linkify: Boolean = true) {
    val diff = remember(request) { SettingsApprovalDiff.from(request) }
    if (diff != null) {
        SettingsApprovalDiffView(diff)
        return
    }
    val summary = remember(request) { request.permissionSummary() }
    val whole = request.showsWholeCardLinks
    val text = summary.text.text()
    val collapsedLines = if (summary.monospace) 2 else maxLines
    var expanded by remember(request.id, request.createdAt, text) { mutableStateOf(false) }
    var overflows by remember(text, collapsedLines) { mutableStateOf(false) }
    val toggleExpanded: () -> Unit = { expanded = !expanded }
    Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
        Text(
            if (summary.monospace || !linkify) AnnotatedString(text) else cardLinkAnnotatedString(text, whole = whole),
            style = PersonaTypography.cardBody,
            fontFamily = if (summary.monospace) FontFamily.Monospace else null,
            maxLines = if (expanded) Int.MAX_VALUE else collapsedLines,
            overflow = TextOverflow.Ellipsis,
            onTextLayout = { layout -> if (!expanded && layout.hasVisualOverflow) overflows = true },
            modifier = Modifier.testTag("permission-request-summary"),
        )
        if (overflows) {
            JTextButton(
                text = stringResource(
                    if (expanded) persona.core.designsystem.R.string.designsystem_show_less
                    else persona.core.designsystem.R.string.designsystem_show_full_text,
                ),
                onClick = toggleExpanded,
                modifier = Modifier.testTag("permission-summary-expand"),
            )
        }
        summary.description?.let {
            Text(
                if (linkify) cardLinkAnnotatedString(it, whole = whole) else AnnotatedString(it),
                style = PersonaTypography.meta,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

/**
 * Canonical outward message preview block (U1-V1/V3/V5/V6): target, mentions, sender, attachments, quoted reply,
 * the full body with explicit expand/collapse, and the truncation notice. The body is always `message_preview`
 * (or editable text through the separate editor), never the shortcut summary.
 */
@Composable
fun OutboundPreviewBlock(
    interaction: Interaction,
    modifier: Modifier = Modifier,
    expandState: OutboundPreviewExpandState = rememberOutboundPreviewExpandState(interaction),
) {
    val preview = remember(interaction) { interaction.outboundPreviewSummary() }
    val hasPreview = interaction.messagePreview != null
    if (!hasPreview) return
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val body = preview.body.orEmpty()
    val showsBody = preview.bodySource != OutboundBodySource.Absent && body.isNotBlank()
    val expanded = expandState.expanded
    val toggleExpanded: () -> Unit = { expandState.expanded = !expandState.expanded }
    Column(
        modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(Tokens.Radius.card))
            .background(palette.sunken)
            .padding(Tokens.Space.m)
            .testTag("outbound-preview"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        preview.targetText?.let { target ->
            Row(
                Modifier.fillMaxWidth().semantics(mergeDescendants = true) {}.testTag("outbound-preview-target"),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                Text(stringResource(R.string.chat_outbound_preview_to), style = type.caption, color = palette.ink3)
                Text(target, Modifier.weight(1f), style = type.callout.copy(fontWeight = FontWeight.Medium), color = palette.ink)
            }
        }
        preview.subject?.takeIf(String::isNotBlank)?.let { subject ->
            Row(
                Modifier.fillMaxWidth().semantics(mergeDescendants = true) {}.testTag("outbound-preview-subject"),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                Text(stringResource(R.string.chat_outbound_preview_subject), style = type.caption, color = palette.ink3)
                Text(subject, Modifier.weight(1f), style = type.callout.copy(fontWeight = FontWeight.Medium), color = palette.ink)
            }
        }
        if (preview.mentions.isNotEmpty()) {
            Row(
                Modifier.fillMaxWidth().semantics(mergeDescendants = true) {}.testTag("outbound-preview-mentions"),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                Text(stringResource(R.string.chat_outbound_preview_mentions), style = type.caption, color = palette.ink3)
                Text(
                    preview.mentions.joinToString(" ") { "@$it" },
                    Modifier.weight(1f), style = type.callout, color = palette.ink,
                )
            }
        }
        preview.senderLabel?.takeIf(String::isNotBlank)?.let { sender ->
            Row(
                Modifier.fillMaxWidth().semantics(mergeDescendants = true) {}.testTag("outbound-preview-sender"),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                Text(stringResource(R.string.chat_outbound_preview_sender), style = type.caption, color = palette.ink3)
                Text(sender, Modifier.weight(1f), style = type.callout, color = palette.ink)
            }
        }
        if (preview.attachments.isNotEmpty()) {
            Row(
                Modifier.fillMaxWidth().semantics(mergeDescendants = true) {}.testTag("outbound-preview-attachments"),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                Text(stringResource(R.string.chat_outbound_preview_attachments), style = type.caption, color = palette.ink3)
                Text(
                    preview.attachments.joinToString(", "),
                    Modifier.weight(1f), style = type.callout, color = palette.ink,
                )
            }
        }
        preview.replyPreview?.let { reply ->
            Row(
                Modifier.fillMaxWidth().semantics(mergeDescendants = true) {}.testTag("outbound-preview-reply"),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                Text(stringResource(R.string.chat_outbound_preview_reply), style = type.caption, color = palette.ink3)
                Text(reply, Modifier.weight(1f), style = type.callout, color = palette.ink2)
            }
        }
        if (showsBody) {
            Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                Text(stringResource(R.string.chat_outbound_preview_body), style = type.caption, color = palette.ink3)
                Text(
                    body,
                    style = type.body,
                    color = palette.ink,
                    maxLines = if (expanded) Int.MAX_VALUE else OutboundPreviewFoldLines,
                    overflow = TextOverflow.Ellipsis,
                    onTextLayout = { layout -> if (!expanded) expandState.hasVisualOverflow = layout.hasVisualOverflow },
                    modifier = Modifier.testTag("outbound-preview-body"),
                )
                if (expandState.hasVisualOverflow || preview.bodyLines > OutboundPreviewFoldLines || expanded) {
                    JTextButton(
                        text = stringResource(
                            if (expanded) persona.core.designsystem.R.string.designsystem_show_less
                            else persona.core.designsystem.R.string.designsystem_show_full_text,
                        ),
                        onClick = toggleExpanded,
                        modifier = Modifier.testTag("outbound-preview-expand"),
                    )
                }
            }
        }
        preview.truncationNotice?.let { notice ->
            Text(
                notice.text(),
                style = type.caption,
                color = palette.cautionText,
                modifier = Modifier.testTag("outbound-preview-truncation-notice"),
            )
        }
    }
}
