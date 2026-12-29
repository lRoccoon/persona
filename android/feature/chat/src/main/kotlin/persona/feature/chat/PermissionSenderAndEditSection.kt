package persona.feature.chat

import android.content.res.Resources
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import persona.core.contracts.Interaction
import persona.core.contracts.Resolution
import persona.core.contracts.SenderOption
import persona.core.designsystem.JIcon
import persona.core.designsystem.JTag
import persona.core.designsystem.JTextButton
import persona.core.designsystem.JTextField
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.stableAlpha
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.OutboundDraftHash
import persona.core.domain.answer.OutboundSenderRules
import persona.core.domain.answer.OutboundSenderState
import persona.core.domain.answer.hasEditableText
import persona.core.domain.answer.hasSenderOptions

/** Maps hub HTTP 400/409 sender, edited-text, and voice-gate validation errors to localized copy. */
internal fun localizedPermissionRefusal(res: Resources, status: Int?, code: String?, rawReason: String?): String? = when {
    OutboundSenderRules.isVoiceLintAckRequiredError(status, code, rawReason) ->
        res.getString(R.string.chat_interaction_error_voice_lint_ack_required)
    OutboundSenderRules.isApprovedTextMismatchError(status, code, rawReason) ->
        res.getString(R.string.chat_interaction_error_approved_text_mismatch)
    OutboundSenderRules.isInvalidEditReasonError(status, code, rawReason) ->
        res.getString(R.string.chat_interaction_error_invalid_edit_reason)
    OutboundSenderRules.isPermissionSenderError(status, code, rawReason) ->
        res.getString(R.string.chat_interaction_error_sender_invalid)
    OutboundSenderRules.isPermissionEditedTextError(status, code, rawReason) ->
        res.getString(R.string.chat_interaction_error_edited_text_invalid)
    else -> null
}

/** Label of the sender that was selected (or defaulted) on an allowed permission card, for receipts and answered history. */
internal fun resolvedSenderLabel(interaction: Interaction, resolution: Resolution): String? {
    if (resolution.allow != true) return null
    val options = interaction.senderOptions.orEmpty()
    if (options.isEmpty()) return null
    val key = resolution.selectedSender?.takeIf { it.isNotBlank() }
        ?: interaction.defaultSender?.takeIf { it.isNotBlank() }
        ?: return null
    return options.firstOrNull { it.key == key }?.label?.takeIf { it.isNotBlank() }
}

/** Outbound sending identity picker on a permission card, obeying strict Non-Auto-Promotion. */
@Composable
internal fun PermissionSenderPicker(
    interaction: Interaction,
    draft: AnswerDraft,
    update: (AnswerDraft) -> Unit,
    editable: Boolean,
    modifier: Modifier = Modifier,
) {
    if (!interaction.hasSenderOptions) return
    val state = OutboundSenderState.resolve(interaction.senderOptions, interaction.defaultSender, draft.selectedSender)
    val palette = PersonaTheme.palette
    Column(
        modifier = modifier
            .fillMaxWidth()
            .padding(vertical = Tokens.Space.s)
            .selectableGroup()
            .testTag("permission-sender-picker"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        Text(
            text = stringResource(R.string.chat_permission_sender_label),
            style = PersonaTheme.type.caption,
            color = palette.ink2,
        )
        state.options.forEach { option ->
            val picked = option.key == state.selectedKey && option.key.isNotEmpty()
            PermissionSenderOptionRow(
                option = option,
                selected = picked,
                enabled = editable && !option.disabled,
                onSelect = { update(draft.copy(selectedSender = option.key)) },
            )
        }
        when {
            state.allUnavailable -> Text(
                text = state.unavailableReason ?: stringResource(R.string.chat_permission_sender_none_available),
                style = PersonaTheme.type.caption,
                color = palette.cautionText,
                modifier = Modifier.testTag("permission-sender-unavailable"),
            )
            state.isSelectedDisabled -> {
                val reason = state.unavailableReason
                Text(
                    text = if (reason != null) stringResource(R.string.chat_permission_sender_unavailable_reason, reason)
                    else stringResource(R.string.chat_permission_sender_unavailable_choose),
                    style = PersonaTheme.type.caption,
                    color = palette.cautionText,
                    modifier = Modifier.testTag("permission-sender-unavailable"),
                )
            }
            state.needsExplicitPick -> Text(
                text = stringResource(R.string.chat_permission_sender_pick_prompt),
                style = PersonaTheme.type.caption,
                color = palette.ink2,
                modifier = Modifier.testTag("permission-sender-pick-prompt"),
            )
            else -> {
                if (state.isPersonalIdentity) {
                    Text(
                        text = stringResource(R.string.chat_permission_sender_personal_hint),
                        style = PersonaTheme.type.caption,
                        color = palette.cautionText,
                        modifier = Modifier.testTag("permission-sender-personal-hint"),
                    )
                }
                state.hintText?.let { hint ->
                    Text(
                        text = hint,
                        style = PersonaTheme.type.caption,
                        color = palette.ink2,
                        modifier = Modifier.testTag("permission-sender-hint"),
                    )
                }
            }
        }
    }
}

@Composable
private fun PermissionSenderOptionRow(
    option: SenderOption,
    selected: Boolean,
    enabled: Boolean,
    onSelect: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val scopeLabel = when (option.chatScope) {
        "owner_dm" -> stringResource(R.string.chat_permission_sender_scope_owner_dm)
        "bot_dm" -> stringResource(R.string.chat_permission_sender_scope_bot_dm)
        "group" -> stringResource(R.string.chat_permission_sender_scope_group)
        else -> null
    }
    val shape = RoundedCornerShape(Tokens.Radius.card)
    val borderColor = if (selected && !option.disabled) palette.accent else palette.line
    val bgColor = if (selected && !option.disabled) palette.accentSoft else palette.surface
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(bgColor)
            .border(Tokens.Size.hairline, borderColor, shape)
            .stableAlpha(if (option.disabled) 0.6f else 1f)
            .semantics { this.selected = selected }
            .selectable(selected = selected, enabled = enabled, role = Role.RadioButton, onClick = onSelect)
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s)
            .testTag("permission-sender-option-${option.key}"),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        JIcon(
            icon = if (selected && !option.disabled) PersonaIcons.success else PersonaIcons.notChecked,
            contentDescription = null,
            size = Tokens.Size.markS,
            tint = if (selected && !option.disabled) palette.accent else palette.ink3,
        )
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                Text(option.label, style = PersonaTheme.type.callout, color = palette.ink)
                if (scopeLabel != null) JTag(scopeLabel)
                if (option.disabled) JTag(stringResource(R.string.chat_permission_sender_unavailable))
            }
            option.detail?.takeIf(String::isNotBlank)?.let { detail ->
                Text(detail, style = PersonaTheme.type.caption, color = palette.ink2)
            }
            if (option.disabled) {
                option.unavailableReason?.takeIf(String::isNotBlank)?.let { reason ->
                    Text(reason, style = PersonaTheme.type.caption, color = palette.cautionText)
                }
            }
        }
    }
}

/** Progressive-disclosure editor for `editable_text` on a permission card; sends `edited_text` only when modified. */
@Composable
internal fun PermissionEditableTextSection(
    interaction: Interaction,
    draft: AnswerDraft,
    update: (AnswerDraft) -> Unit,
    editable: Boolean,
    modifier: Modifier = Modifier,
) {
    if (!interaction.hasEditableText || !interaction.fields.isNullOrEmpty()) return
    val original = interaction.editableText.orEmpty()
    var open by remember(
        interaction.machineId,
        interaction.sessionId,
        interaction.id,
        interaction.createdAt,
        interaction.senderOptions,
        interaction.defaultSender,
        interaction.editableText,
        interaction.lintReport,
        interaction.draftSha256,
    ) { mutableStateOf(draft.editedText != null) }
    val currentText = draft.editedText ?: original
    val changed = OutboundDraftHash.isTextChanged(original, draft.editedText)
    val palette = PersonaTheme.palette
    Column(
        modifier = modifier.fillMaxWidth().padding(vertical = Tokens.Space.xs).testTag("permission-editable-text"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        if (!open && draft.editedText == null) {
            // The full body is always readable before editing; "Edit text" only unlocks the field. When the card
            // also carries `message_preview`, OutboundPreviewBlock already renders this body once, so only the
            // control is repeated here.
            if (interaction.messagePreview == null) {
                Text(
                    text = original,
                    style = PersonaTheme.type.body,
                    color = palette.ink,
                    modifier = Modifier.fillMaxWidth().testTag("permission-editable-text-body"),
                )
            }
            JTextButton(
                text = stringResource(R.string.chat_permission_edit_text),
                onClick = { open = true },
                enabled = editable,
                modifier = Modifier.testTag("permission-edit-text-toggle"),
            )
        } else {
            JTextField(
                value = currentText,
                onValueChange = { next ->
                    val nextChanged = OutboundDraftHash.isTextChanged(original, next)
                    val keepReason = nextChanged || draft.message.isNotBlank()
                    update(draft.copy(
                        editedText = if (nextChanged) next else null,
                        ackHardBlocks = false,
                        editReason = if (keepReason) draft.editReason else null,
                    ))
                },
                label = stringResource(R.string.chat_permission_edit_text_label),
                modifier = Modifier.fillMaxWidth().testTag("permission-edit-text-input"),
                enabled = editable,
            )
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                val statusText = when {
                    currentText.isBlank() -> stringResource(R.string.chat_permission_edit_text_empty)
                    changed -> stringResource(R.string.chat_permission_edit_text_changed)
                    else -> null
                }
                if (statusText != null) {
                    Text(
                        text = statusText,
                        style = PersonaTheme.type.caption,
                        color = if (currentText.isBlank()) palette.cautionText else palette.ink2,
                        modifier = Modifier.weight(1f),
                    )
                }
                if (changed) {
                    JTextButton(
                        text = stringResource(R.string.chat_permission_edit_text_reset),
                        onClick = {
                            val keepReason = draft.message.isNotBlank()
                            update(draft.copy(
                                editedText = null,
                                ackHardBlocks = false,
                                editReason = if (keepReason) draft.editReason else null,
                            ))
                        },
                        enabled = editable,
                        modifier = Modifier.testTag("permission-edit-text-reset"),
                    )
                }
            }
        }
    }
}
