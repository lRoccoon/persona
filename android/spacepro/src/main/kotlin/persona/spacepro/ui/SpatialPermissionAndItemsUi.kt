package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.rotate
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TextField
import persona.core.contracts.Interaction
import persona.core.contracts.SenderOption
import persona.core.contracts.api.ItemsErrorKind
import persona.core.contracts.generated.VoiceAutoFixCode
import persona.core.contracts.generated.VoiceLintEditReason
import persona.core.contracts.generated.VoiceLintReport
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerBuilder
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.OutboundDraftHash
import persona.core.domain.answer.OutboundPreviewFoldLines
import persona.core.domain.answer.OutboundPreviewSummary
import persona.core.domain.answer.OutboundSenderState
import persona.core.domain.answer.hasCanonicalOutboundBody
import persona.core.domain.answer.hasEditableText
import persona.core.domain.answer.hasSenderOptions
import persona.core.domain.answer.hasVoiceGateMetadata
import persona.core.domain.answer.hasVoiceLintDiagnostics
import persona.core.domain.answer.offersAlways
import persona.core.domain.answer.outboundPreviewSummary
import persona.core.domain.answer.requiresFullPreviewReview
import persona.spacepro.R
import persona.spacepro.state.SessionItemsLoadState
import persona.spacepro.state.SpatialApprovalReceipt

/**
 * Spatial permission controls supporting `sender_options` (strict Non-Auto-Promotion), `editable_text`,
 * outbound message previews (U1-V1/V2/V5), outbound voice-gate diagnostics (`lint_report` / `draft_sha256` /
 * `ack_hard_blocks` / `edit_reason`), optional deny reason (`message`), and `offersAlways` suppression.
 */
@Composable
internal fun SpatialPermissionControls(
    interaction: Interaction,
    isPrimaryCard: Boolean,
    ackResetGeneration: Int = 0,
    outwardPreviewExpanded: Boolean = false,
    outwardPreviewOverflows: Boolean = false,
    onResolve: (AnswerAction, AnswerDraft) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val occurrenceKey = listOf(
        interaction.machineId,
        interaction.sessionId,
        interaction.id,
        interaction.createdAt,
        interaction.senderOptions,
        interaction.defaultSender,
        interaction.editableText,
        interaction.lintReport,
        interaction.draftSha256,
    )
    var selectedSender by remember(occurrenceKey) { mutableStateOf<String?>(null) }
    var editedText by remember(occurrenceKey) { mutableStateOf<String?>(null) }
    var editOpen by remember(occurrenceKey) { mutableStateOf(false) }
    var denyReason by remember(occurrenceKey) { mutableStateOf("") }
    // Keyed on (occurrenceKey, ackResetGeneration) so a 400/409 refusal resets explicit hard-block
    // acknowledgement even when the server keeps the same Interaction, while preserving edits/sender/reason.
    var ackHardBlocks by remember(occurrenceKey, ackResetGeneration) { mutableStateOf(false) }
    var editReason by remember(occurrenceKey) { mutableStateOf<VoiceLintEditReason?>(null) }

    val textEdited = interaction.hasEditableText &&
        OutboundDraftHash.isTextChanged(interaction.editableText, editedText)
    val showEditReasonChips = (interaction.hasEditableText || interaction.hasVoiceGateMetadata) &&
        (textEdited || denyReason.isNotBlank())
    val draft = AnswerDraft(
        message = denyReason,
        selectedSender = selectedSender,
        editedText = editedText,
        ackHardBlocks = ackHardBlocks,
        editReason = if (showEditReasonChips) editReason else null,
    )
    val senderState = OutboundSenderState.resolve(interaction.senderOptions, interaction.defaultSender, selectedSender)
    val canAllow = AnswerBuilder.build(interaction, AnswerAction.Allow, draft).allowed &&
        spatialOutboundAllowGate(interaction, outwardPreviewExpanded, outwardPreviewOverflows)
    val canAlways = interaction.offersAlways && !textEdited &&
        AnswerBuilder.build(interaction, AnswerAction.Always, draft).allowed &&
        spatialOutboundAllowGate(interaction, outwardPreviewExpanded, outwardPreviewOverflows)
    val canDeny = AnswerBuilder.build(interaction, AnswerAction.Deny, draft).allowed

    Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
        if (interaction.hasVoiceLintDiagnostics) {
            interaction.lintReport?.let { report ->
                SpatialVoiceLintBanner(
                    occurrenceKey = occurrenceKey,
                    report = report,
                    acked = ackHardBlocks,
                    edited = textEdited,
                    onAckChange = { ackHardBlocks = it },
                )
            }
        }

        if (interaction.hasSenderOptions) {
            SpatialSenderPicker(
                state = senderState,
                onSelect = { key -> selectedSender = key },
            )
        }

        if (interaction.hasEditableText && interaction.fields.isNullOrEmpty()) {
            val original = interaction.editableText.orEmpty()
            val currentText = editedText ?: original
            if (!editOpen && editedText == null) {
                // The full body is readable before editing; "Edit text" only unlocks the field (U1-V1). When the
                // card also carries `message_preview`, SpatialOutboundPreview already renders this body once, so
                // only the control is repeated here.
                if (interaction.messagePreview == null) {
                    Text(
                        text = original,
                        style = spatialBodyStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                        modifier = Modifier.fillMaxWidth().testTag("spacepro-permission-editable-body"),
                    )
                }
                Button(
                    onClick = { editOpen = true },
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget().testTag("spacepro-permission-edit-toggle"),
                ) {
                    Text(text = stringResource(R.string.spacepro_edit_text), style = spatialMetaStyle(), maxLines = 1)
                }
            } else {
                TextField(
                    value = currentText,
                    onValueChange = { next ->
                        val nextChanged = OutboundDraftHash.isTextChanged(original, next)
                        editedText = if (nextChanged) next else null
                        ackHardBlocks = false
                        if (!nextChanged && denyReason.isBlank()) {
                            editReason = null
                        }
                    },
                    modifier = Modifier
                        .fillMaxWidth()
                        .defaultMinSize(minHeight = SpatialTokens.HitMin)
                        .testTag("spacepro-permission-edit-input"),
                    placeholder = { Text(text = stringResource(R.string.spacepro_edit_text_label), style = spatialMetaStyle()) },
                )
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    val status = when {
                        currentText.isBlank() -> stringResource(R.string.spacepro_edit_text_empty)
                        textEdited -> stringResource(R.string.spacepro_edit_text_changed)
                        else -> null
                    }
                    if (status != null) {
                        Text(
                            text = status,
                            style = spatialMetaStyle(),
                            color = if (currentText.isBlank()) palette.dangerAccent else PicoTheme.colorScheme.labelSecondary,
                        )
                    }
                    if (textEdited) {
                        Button(
                            onClick = {
                                editedText = null
                                ackHardBlocks = false
                                if (denyReason.isBlank()) {
                                    editReason = null
                                }
                            },
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget().testTag("spacepro-permission-edit-reset"),
                        ) {
                            Text(text = stringResource(R.string.spacepro_edit_text_reset), style = spatialMetaStyle(), maxLines = 1)
                        }
                    }
                }
            }
        }

        if (interaction.fields.isNullOrEmpty()) {
            TextField(
                value = denyReason,
                onValueChange = { next ->
                    if (next.length <= 4000) {
                        denyReason = next
                        if (!textEdited && next.isBlank()) {
                            editReason = null
                        }
                    }
                },
                modifier = Modifier
                    .fillMaxWidth()
                    .defaultMinSize(minHeight = SpatialTokens.HitMin)
                    .testTag("spacepro-permission-deny-reason"),
                placeholder = { Text(text = stringResource(R.string.spacepro_deny_reason_label), style = spatialMetaStyle()) },
                singleLine = true,
            )
            if (denyReason.isNotEmpty()) {
                Text(
                    text = stringResource(R.string.spacepro_clear_deny_reason),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
            }
            if (showEditReasonChips) {
                SpatialEditReasonChips(
                    selected = editReason,
                    onSelect = { reason -> editReason = if (editReason == reason) null else reason },
                )
            }
        }

        // Destructive Deny separated by >= 24 dp from Approve / Allow (zero accidental approvals!)
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Button(
                onClick = { onResolve(AnswerAction.Deny, draft) },
                enabled = canDeny,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget().testTag("spacepro-permission-deny"),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.dangerContainer,
                    contentColor = palette.dangerAccent,
                ),
            ) { Text(text = stringResource(R.string.spacepro_deny), style = spatialBodyStyle(), maxLines = 1) }

            Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap))
            Spacer(modifier = Modifier.weight(1f))

            Button(
                onClick = { onResolve(AnswerAction.Allow, draft) },
                enabled = canAllow,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget().testTag("spacepro-permission-allow"),
                colors = if (isPrimaryCard) {
                    ButtonDefaults.buttonColors(
                        containerColor = PicoTheme.colorScheme.fillPrimary,
                        contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                    )
                } else {
                    ButtonDefaults.buttonColors(
                        containerColor = palette.cautionContainer,
                        contentColor = palette.cautionText,
                    )
                },
            ) { Text(text = stringResource(R.string.spacepro_allow), style = spatialBodyStyle(), maxLines = 1) }
        }

        if (interaction.offersAlways && !textEdited) {
            Button(
                onClick = { onResolve(AnswerAction.Always, draft) },
                enabled = canAlways,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget().testTag("spacepro-permission-always"),
            ) { Text(text = stringResource(R.string.spacepro_always_allow), style = spatialBodyStyle(), maxLines = 1) }
        }
    }
}

/** Outward full-preview gate for SpacePro: canonical body required; folded or visually overflowing previews need explicit expand. */
internal fun spatialOutboundAllowGate(
    interaction: Interaction,
    previewExpanded: Boolean,
    previewOverflows: Boolean = false,
): Boolean {
    if (!interaction.requiresFullPreviewReview) return true
    if (!interaction.hasCanonicalOutboundBody) return false
    if (interaction.messagePreview == null) return true
    val summary = interaction.outboundPreviewSummary()
    val bodyFolded = summary.bodyLines > OutboundPreviewFoldLines || previewOverflows
    return !bodyFolded || previewExpanded
}

@Composable
internal fun SpatialOutboundPreview(
    preview: OutboundPreviewSummary,
    expanded: Boolean,
    onToggleExpanded: () -> Unit,
    modifier: Modifier = Modifier,
    onVisualOverflowChange: (Boolean) -> Unit = {},
) {
    val palette = LocalSpatialPalette.current
    if (preview.targetText == null && preview.subject.isNullOrBlank() && preview.body.isNullOrBlank() &&
        preview.mentions.isEmpty() && preview.attachments.isEmpty() && preview.replyPreview == null &&
        !preview.truncated) return
    val body = preview.body.orEmpty()
    var hasVisualOverflow by remember(preview) { mutableStateOf(false) }
    Column(
        modifier.fillMaxWidth().testTag("spacepro-outbound-preview"),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        preview.targetText?.let { target ->
            Row(
                modifier = Modifier.fillMaxWidth().testTag("spacepro-outbound-target"),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Text(stringResource(R.string.spacepro_preview_to), style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)
                Text(target, style = spatialBodyStyle(), color = PicoTheme.colorScheme.labelPrimary)
            }
        }
        preview.subject?.takeIf(String::isNotBlank)?.let { subject ->
            Row(
                modifier = Modifier.fillMaxWidth().semantics(mergeDescendants = true) {}.testTag("spacepro-outbound-subject"),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Text(stringResource(R.string.spacepro_preview_subject), style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)
                Text(subject, style = spatialBodyStyle(), color = PicoTheme.colorScheme.labelPrimary)
            }
        }
        if (preview.mentions.isNotEmpty()) {
            Row(
                modifier = Modifier.fillMaxWidth().testTag("spacepro-outbound-mentions"),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Text(stringResource(R.string.spacepro_preview_mentions), style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)
                Text(preview.mentions.joinToString(" ") { "@$it" }, style = spatialBodyStyle(), color = PicoTheme.colorScheme.labelPrimary)
            }
        }
        preview.senderLabel?.takeIf(String::isNotBlank)?.let { sender ->
            Row(
                modifier = Modifier.fillMaxWidth().testTag("spacepro-outbound-sender"),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Text(stringResource(R.string.spacepro_preview_sender), style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)
                Text(sender, style = spatialBodyStyle(), color = PicoTheme.colorScheme.labelPrimary)
            }
        }
        if (preview.attachments.isNotEmpty()) {
            Row(
                modifier = Modifier.fillMaxWidth().testTag("spacepro-outbound-attachments"),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Text(stringResource(R.string.spacepro_preview_attachments), style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)
                Text(preview.attachments.joinToString(", "), style = spatialBodyStyle(), color = PicoTheme.colorScheme.labelPrimary)
            }
        }
        preview.replyPreview?.let { reply ->
            Row(
                modifier = Modifier.fillMaxWidth().testTag("spacepro-outbound-reply"),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Text(stringResource(R.string.spacepro_preview_reply), style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)
                Text(reply, style = spatialBodyStyle(), color = PicoTheme.colorScheme.labelPrimary)
            }
        }
        if (body.isNotBlank()) {
            Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                Text(stringResource(R.string.spacepro_preview_body), style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)
                Text(
                    text = body,
                    style = spatialBodyStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                    maxLines = if (expanded) Int.MAX_VALUE else OutboundPreviewFoldLines,
                    overflow = TextOverflow.Ellipsis,
                    onTextLayout = { result ->
                        if (!expanded) {
                            hasVisualOverflow = result.hasVisualOverflow
                            onVisualOverflowChange(result.hasVisualOverflow)
                        }
                    },
                    modifier = Modifier.fillMaxWidth().testTag("spacepro-outbound-body"),
                )
                if (preview.bodyLines > OutboundPreviewFoldLines || hasVisualOverflow || expanded) {
                    Button(
                        onClick = onToggleExpanded,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget().testTag("spacepro-outbound-expand"),
                    ) {
                        Text(
                            text = stringResource(
                                if (expanded) R.string.spacepro_preview_show_less else R.string.spacepro_preview_show_full,
                            ),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }
            }
        }
        if (preview.truncated) {
            val reason = when (preview.truncationReason) {
                "transport_cap" -> stringResource(R.string.spacepro_preview_truncation_transport_cap)
                "preview_cap" -> stringResource(R.string.spacepro_preview_truncation_preview_cap)
                "summary_cap" -> stringResource(R.string.spacepro_preview_truncation_summary_cap)
                "card_cap" -> stringResource(R.string.spacepro_preview_truncation_card_cap)
                else -> null
            }
            val count = preview.originalRunes?.takeIf { it > 0 }
            val notice = when {
                reason != null && count != null -> stringResource(R.string.spacepro_preview_truncated_reason, reason, count)
                count != null -> stringResource(R.string.spacepro_preview_truncated_count, count)
                else -> stringResource(R.string.spacepro_preview_truncated_generic)
            }
            Text(
                text = notice,
                style = spatialMetaStyle(),
                color = palette.cautionText,
                modifier = Modifier.testTag("spacepro-outbound-truncation-notice"),
            )
        }
    }
}

@Composable
private fun SpatialVoiceLintBanner(
    occurrenceKey: Any,
    report: VoiceLintReport,
    acked: Boolean,
    edited: Boolean,
    onAckChange: (Boolean) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val hardBlocks = report.hardBlocks.orEmpty()
    val softHints = report.softHints.orEmpty()
    val autoFixes = report.autoFixes.orEmpty()
    if (hardBlocks.isEmpty() && softHints.isEmpty() && autoFixes.isEmpty()) return

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .testTag("spacepro-voice-lint-banner"),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        if (hardBlocks.isNotEmpty()) {
            val cardShape = RoundedCornerShape(SpatialTokens.ControlRadius)
            val ackShape = RoundedCornerShape(SpatialTokens.ControlRadius)
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(cardShape)
                    .background(palette.dangerContainer)
                    .border(1.dp, palette.dangerAccent, cardShape)
                    .padding(horizontal = 16.dp, vertical = 14.dp)
                    .testTag("spacepro-voice-lint-hard-blocks"),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_voice_lint_hard_block_title, hardBlocks.size),
                    style = spatialBodyStyle(),
                    color = palette.dangerAccent,
                )
                hardBlocks.forEach { block ->
                    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                        Text(
                            text = block.msg.ifBlank { block.code.raw },
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelPrimary,
                        )
                        val source = block.sourceClause?.takeIf { it.isNotBlank() }
                        val out = block.outClause?.takeIf { it.isNotBlank() }
                        if (source != null || out != null) {
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                            ) {
                                if (source != null) {
                                    SpatialVoiceLintClauseBox(
                                        label = stringResource(R.string.spacepro_voice_lint_source_label),
                                        text = source,
                                        labelColor = PicoTheme.colorScheme.labelSecondary,
                                        modifier = Modifier.weight(1f).testTag("spacepro-voice-lint-source-clause"),
                                    )
                                }
                                if (out != null) {
                                    SpatialVoiceLintClauseBox(
                                        label = stringResource(R.string.spacepro_voice_lint_draft_label),
                                        text = out,
                                        labelColor = palette.dangerAccent,
                                        modifier = Modifier.weight(1f).testTag("spacepro-voice-lint-out-clause"),
                                    )
                                }
                            }
                        }
                    }
                }
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .defaultMinSize(minHeight = SpatialTokens.HitMin)
                        .clip(ackShape)
                        .background(palette.terminalSurface)
                        .border(1.dp, if (acked) palette.dangerAccent else palette.subtleBorder, ackShape)
                        .toggleable(value = acked, role = Role.Checkbox, onValueChange = onAckChange)
                        .padding(horizontal = 14.dp, vertical = 10.dp)
                        .testTag("spacepro-voice-lint-ack"),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    val boxShape = RoundedCornerShape(6.dp)
                    Box(
                        modifier = Modifier
                            .size(24.dp)
                            .clip(boxShape)
                            .background(if (acked) palette.dangerAccent else Color.Transparent)
                            .border(1.5.dp, if (acked) palette.dangerAccent else PicoTheme.colorScheme.labelSecondary, boxShape),
                        contentAlignment = Alignment.Center,
                    ) {
                        if (acked) {
                            Icon(
                                painter = painterResource(R.drawable.ic_spacepro_check),
                                contentDescription = null,
                                modifier = Modifier.size(16.dp),
                                tint = Color.White,
                            )
                        }
                    }
                    Text(
                        text = stringResource(R.string.spacepro_voice_lint_ack_checkbox),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                        modifier = Modifier.weight(1f),
                    )
                }
                if (edited) {
                    Text(
                        text = stringResource(R.string.spacepro_voice_lint_edit_unlocks_note),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                        modifier = Modifier.testTag("spacepro-voice-lint-edit-note"),
                    )
                }
            }
        }

        if (softHints.isNotEmpty() || autoFixes.isNotEmpty()) {
            var expanded by remember(occurrenceKey) { mutableStateOf(false) }
            val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
            val header = if (softHints.isNotEmpty()) {
                stringResource(R.string.spacepro_voice_lint_soft_hints_title, softHints.size)
            } else {
                stringResource(R.string.spacepro_voice_lint_auto_fixes_title)
            }
            val stateText = stringResource(
                if (expanded) R.string.spacepro_voice_lint_state_expanded else R.string.spacepro_voice_lint_state_collapsed,
            )
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(shape)
                    .background(palette.terminalSurface)
                    .border(1.dp, palette.subtleBorder, shape)
                    .testTag("spacepro-voice-lint-soft-hints"),
            ) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .defaultMinSize(minHeight = SpatialTokens.HitMin)
                        .toggleable(value = expanded, role = Role.Button, onValueChange = { expanded = it })
                        .semantics { stateDescription = stateText }
                        .padding(horizontal = 16.dp, vertical = 12.dp)
                        .testTag("spacepro-voice-lint-soft-hints-toggle"),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    Text(
                        text = header,
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                        modifier = Modifier.weight(1f),
                    )
                    Box(modifier = Modifier.rotate(if (expanded) 90f else 0f)) {
                        SpatialLeadingIcon(
                            drawableRes = R.drawable.ic_spacepro_arrow_right,
                            tint = PicoTheme.colorScheme.labelSecondary,
                        )
                    }
                }
                if (expanded) {
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(start = 16.dp, end = 16.dp, bottom = 12.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        softHints.forEach { hint ->
                            Text(
                                text = "\u2022 ${hint.msg.ifBlank { hint.code.raw }}",
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                            )
                        }
                        if (autoFixes.isNotEmpty()) {
                            if (softHints.isNotEmpty()) {
                                Text(
                                    text = stringResource(R.string.spacepro_voice_lint_auto_fixes_title),
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelPrimary,
                                )
                            }
                            autoFixes.forEach { fix ->
                                Text(
                                    text = "\u2022 ${spatialAutoFixLabel(fix)}",
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelSecondary,
                                )
                            }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun SpatialVoiceLintClauseBox(
    label: String,
    text: String,
    labelColor: Color,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    Column(
        modifier = modifier
            .clip(shape)
            .background(palette.terminalSurface)
            .border(1.dp, palette.subtleBorder, shape)
            .padding(horizontal = 12.dp, vertical = 8.dp),
        verticalArrangement = Arrangement.spacedBy(4.dp),
    ) {
        Text(text = label, style = spatialMetaStyle(), color = labelColor)
        Text(text = text, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelPrimary)
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialEditReasonChips(
    selected: VoiceLintEditReason?,
    onSelect: (VoiceLintEditReason) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .testTag("spacepro-edit-reason-chips"),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Text(
            text = stringResource(R.string.spacepro_voice_lint_edit_reason_label),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            VoiceLintEditReason.ALL.forEach { reason ->
                val picked = selected == reason
                val shape = RoundedCornerShape(SpatialTokens.PillRadius)
                Row(
                    modifier = Modifier
                        .spatialCompactHitTarget()
                        .clip(shape)
                        .background(if (picked) palette.cautionContainer else palette.terminalSurface)
                        .border(1.dp, if (picked) palette.cautionText else palette.subtleBorder, shape)
                        .toggleable(value = picked, role = Role.Checkbox, onValueChange = { onSelect(reason) })
                        .padding(horizontal = 16.dp, vertical = 10.dp)
                        .testTag("spacepro-edit-reason-${reason.raw}"),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text(
                        text = spatialEditReasonLabel(reason),
                        style = spatialMetaStyle(),
                        color = if (picked) palette.cautionText else PicoTheme.colorScheme.labelPrimary,
                    )
                }
            }
        }
    }
}

@Composable
private fun spatialAutoFixLabel(code: VoiceAutoFixCode): String = when (code) {
    VoiceAutoFixCode.CjkLatinSpace -> stringResource(R.string.spacepro_voice_lint_auto_fix_cjk_latin_space)
    VoiceAutoFixCode.TrailingPeriod -> stringResource(R.string.spacepro_voice_lint_auto_fix_trailing_period)
    is VoiceAutoFixCode.Unknown -> code.raw
}

@Composable
private fun spatialEditReasonLabel(reason: VoiceLintEditReason): String = when (reason) {
    VoiceLintEditReason.TooLong -> stringResource(R.string.spacepro_voice_lint_edit_reason_too_long)
    VoiceLintEditReason.Tone -> stringResource(R.string.spacepro_voice_lint_edit_reason_tone)
    VoiceLintEditReason.FactError -> stringResource(R.string.spacepro_voice_lint_edit_reason_fact_error)
    VoiceLintEditReason.Overstepped -> stringResource(R.string.spacepro_voice_lint_edit_reason_overstepped)
    VoiceLintEditReason.Other -> stringResource(R.string.spacepro_voice_lint_edit_reason_other)
    is VoiceLintEditReason.Unknown -> reason.raw
}

@Composable
private fun SpatialSenderPicker(
    state: OutboundSenderState,
    onSelect: (String) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .selectableGroup()
            .testTag("spacepro-sender-picker"),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Text(
            text = stringResource(R.string.spacepro_sender_label),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        state.options.forEach { option ->
            val picked = option.key == state.selectedKey && option.key.isNotEmpty()
            SpatialSenderOptionRow(
                option = option,
                selected = picked,
                onSelect = { onSelect(option.key) },
            )
        }
        when {
            state.allUnavailable -> Text(
                text = state.unavailableReason ?: stringResource(R.string.spacepro_sender_none_available),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
            state.isSelectedDisabled -> {
                val reason = state.unavailableReason
                Text(
                    text = if (reason != null) stringResource(R.string.spacepro_sender_unavailable_reason, reason)
                    else stringResource(R.string.spacepro_sender_unavailable_choose),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
            }
            state.needsExplicitPick -> Text(
                text = stringResource(R.string.spacepro_sender_pick_prompt),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            else -> {
                if (state.isPersonalIdentity) {
                    Text(
                        text = stringResource(R.string.spacepro_sender_personal_hint),
                        style = spatialMetaStyle(),
                        color = palette.cautionText,
                    )
                }
                state.hintText?.let { hint ->
                    Text(
                        text = hint,
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                }
            }
        }
    }
}

@Composable
private fun SpatialSenderOptionRow(
    option: SenderOption,
    selected: Boolean,
    onSelect: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val scopeLabel = when (option.chatScope) {
        "owner_dm" -> stringResource(R.string.spacepro_sender_scope_owner_dm)
        "bot_dm" -> stringResource(R.string.spacepro_sender_scope_bot_dm)
        "group" -> stringResource(R.string.spacepro_sender_scope_group)
        else -> null
    }
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    val bg = if (selected && !option.disabled) palette.cautionContainer else palette.terminalSurface
    val borderColor = if (selected && !option.disabled) palette.cautionText else PicoTheme.colorScheme.labelQuaternary
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.HitMin)
            .clip(shape)
            .background(bg)
            .border(1.dp, borderColor, shape)
            .alpha(if (option.disabled) 0.6f else 1f)
            .semantics { this.selected = selected }
            .selectable(selected = selected, enabled = !option.disabled, role = Role.RadioButton, onClick = onSelect)
            .padding(horizontal = 16.dp, vertical = 12.dp)
            .testTag("spacepro-sender-option-${option.key}"),
        verticalArrangement = Arrangement.spacedBy(4.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(
                text = option.label,
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                modifier = Modifier.weight(1f),
            )
            if (scopeLabel != null) {
                Text(text = scopeLabel, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)
            }
            if (option.disabled) {
                Text(
                    text = stringResource(R.string.spacepro_sender_unavailable),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
            }
        }
        option.detail?.takeIf(String::isNotBlank)?.let { detail ->
            Text(text = detail, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)
        }
        if (option.disabled) {
            option.unavailableReason?.takeIf(String::isNotBlank)?.let { reason ->
                Text(text = reason, style = spatialMetaStyle(), color = palette.dangerAccent)
            }
        }
    }
}

/** Pinned top banner in SpacePro ConversationPane when `/items` times out or fails while empty/unanchored (#22336). */
@Composable
internal fun SpatialItemsLoadErrorBanner(
    loadState: SessionItemsLoadState,
    onRetry: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val headline = when (loadState.errorKind) {
        ItemsErrorKind.Timeout -> stringResource(R.string.spacepro_items_error_timeout)
        ItemsErrorKind.Unavailable -> stringResource(R.string.spacepro_items_error_unavailable)
        ItemsErrorKind.Failed, null -> stringResource(R.string.spacepro_items_error_failed)
    }
    Row(
        modifier = modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.cautionContainer)
            .padding(horizontal = 18.dp, vertical = 14.dp)
            .testTag("spacepro-items-error-banner"),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            Text(text = headline, style = spatialBodyStyle(), color = PicoTheme.colorScheme.labelPrimary)
            if (loadState.autoRetryPending && !loadState.retrying) {
                Text(
                    text = stringResource(R.string.spacepro_items_error_retrying_auto),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
            }
        }
        Button(
            onClick = onRetry,
            enabled = !loadState.retrying,
            size = ButtonDefaults.Regular,
            modifier = Modifier.spatialHitTarget().testTag("spacepro-items-error-retry"),
        ) {
            Text(text = stringResource(R.string.spacepro_retry), style = spatialBodyStyle(), maxLines = 1)
        }
    }
}

/** Localized SpacePro confirmation receipt echoing edited text, selected sender label, or deny reason. */
@Composable
internal fun formatApprovalReceipt(receipt: SpatialApprovalReceipt): String {
    val base = when (receipt.kind) {
        SpatialApprovalReceipt.Kind.Allowed -> if (receipt.edited) {
            stringResource(R.string.spacepro_receipt_allowed_edited)
        } else {
            stringResource(R.string.spacepro_receipt_allowed)
        }
        SpatialApprovalReceipt.Kind.AlwaysAllowed -> stringResource(R.string.spacepro_receipt_always_allowed)
        SpatialApprovalReceipt.Kind.Denied -> {
            val reason = receipt.denyReason
            if (reason != null) stringResource(R.string.spacepro_receipt_denied_reason, reason)
            else stringResource(R.string.spacepro_receipt_denied)
        }
    }
    val sender = receipt.senderLabel
    return if (sender != null && receipt.kind != SpatialApprovalReceipt.Kind.Denied) {
        stringResource(R.string.spacepro_receipt_with_sender, base, sender)
    } else {
        base
    }
}
