package persona.feature.assistant.settings

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.input.KeyboardType
import persona.core.contracts.api.AutoSupervisionMode
import persona.core.contracts.api.OrchestrationPolicy
import persona.core.contracts.api.StandingMemoryBytes
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JRadio
import persona.core.designsystem.JRow
import persona.core.designsystem.JButton
import persona.core.designsystem.JSheet
import persona.core.designsystem.JTextField
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.feature.assistant.R

@Composable
internal fun orchestrationPolicyLabel(policy: OrchestrationPolicy): String = when (policy) {
    OrchestrationPolicy.Guided -> stringResource(R.string.assistant_settings_orchestration_policy_guided)
    OrchestrationPolicy.ModelLed -> stringResource(R.string.assistant_settings_orchestration_policy_model_led)
    is OrchestrationPolicy.Unknown -> policy.wire
}

@Composable
internal fun autoSupervisionModeLabel(mode: AutoSupervisionMode): String = when (mode) {
    AutoSupervisionMode.All -> stringResource(R.string.assistant_settings_auto_supervision_mode_all)
    AutoSupervisionMode.Outcomes -> stringResource(R.string.assistant_settings_auto_supervision_mode_outcomes)
    AutoSupervisionMode.Off -> stringResource(R.string.assistant_settings_auto_supervision_mode_off)
    is AutoSupervisionMode.Unknown -> mode.wire
}

@Composable
internal fun standingMemoryLabel(bytes: StandingMemoryBytes): String = when (bytes) {
    StandingMemoryBytes.Kb4 -> stringResource(R.string.assistant_settings_standing_memory_4kb)
    StandingMemoryBytes.Kb8 -> stringResource(R.string.assistant_settings_standing_memory_8kb)
    StandingMemoryBytes.Kb16 -> stringResource(R.string.assistant_settings_standing_memory_16kb)
    is StandingMemoryBytes.Unknown -> bytes.bytes.toString()
}

@Composable
internal fun followUpBehaviorLabel(immediate: Boolean): String = stringResource(
    if (immediate) R.string.assistant_settings_follow_up_behavior_immediate
    else R.string.assistant_settings_follow_up_behavior_queue,
)

/**
 * Follow-up message behavior picker (#3278, #23266): Queue (default, false) or Send immediately (true),
 * shown only when the hub reports `interject_background`.
 */
@Composable
internal fun AssistantFollowUpBehaviorRow(
    immediate: Boolean,
    enabled: Boolean,
    onPick: (Boolean) -> Unit,
) {
    var choosing by remember { mutableStateOf(false) }
    val title = stringResource(R.string.assistant_settings_follow_up_behavior)
    JRow(
        title = title,
        modifier = Modifier.testTag("assistant-follow-up-behavior"),
        leadingIcon = PersonaIcons.message,
        value = followUpBehaviorLabel(immediate),
        enabled = enabled,
        onClick = { choosing = true },
    )
    if (choosing && enabled) {
        val options = listOf(false, true)
        JSheet(onDismiss = { choosing = false }, title = title) {
            LazyColumn {
                itemsIndexed(options, key = { _, option -> option }) { index, option ->
                    JGroupItem(GroupPosition.of(index, options.size)) {
                        JRow(
                            title = followUpBehaviorLabel(option),
                            subtitle = stringResource(
                                if (option) R.string.assistant_settings_follow_up_behavior_immediate_subtitle
                                else R.string.assistant_settings_follow_up_behavior_queue_subtitle,
                            ),
                            subtitleLines = 3,
                            leading = { JRadio(immediate == option, null) },
                            chevron = false,
                            onClick = {
                                choosing = false
                                onPick(option)
                            },
                        )
                    }
                }
            }
        }
    }
}

/**
 * Task orchestration policy picker (#18766): Guided (default) / Model-led, shown only when the hub reports
 * `orchestration_policy`. Unknown future values stay visible without coercion.
 */
@Composable
internal fun AssistantOrchestrationPolicyRow(
    policy: OrchestrationPolicy,
    enabled: Boolean,
    onPick: (OrchestrationPolicy) -> Unit,
) {
    var choosing by remember { mutableStateOf(false) }
    val title = stringResource(R.string.assistant_settings_orchestration_policy)
    JRow(
        title = title,
        modifier = Modifier.testTag("assistant-orchestration-policy"),
        leadingIcon = PersonaIcons.todo,
        value = orchestrationPolicyLabel(policy),
        enabled = enabled,
        onClick = { choosing = true },
    )
    if (choosing && enabled) {
        val options = OrchestrationPolicy.OPTIONS
        val items = if (policy in options) options else listOf(policy) + options
        JSheet(onDismiss = { choosing = false }, title = title) {
            LazyColumn {
                itemsIndexed(items, key = { _, it -> it.wire }) { index, option ->
                    val pickable = option in options
                    JGroupItem(GroupPosition.of(index, items.size)) {
                        JRow(
                            title = orchestrationPolicyLabel(option),
                            leading = { JRadio(policy == option, null, enabled = pickable) },
                            chevron = false,
                            enabled = pickable,
                            onClick = if (pickable) ({ choosing = false; onPick(option) }) else null,
                        )
                    }
                }
            }
        }
    }
}

/**
 * Automatic supervision messages picker (#16475): All / Results and decisions only / Off on current hubs,
 * or All / Off on hubs that only report the older boolean switch.
 */
@Composable
internal fun AssistantSupervisionModeRow(
    mode: AutoSupervisionMode,
    choices: List<AutoSupervisionMode>,
    enabled: Boolean,
    onPick: (AutoSupervisionMode) -> Unit,
) {
    var choosing by remember { mutableStateOf(false) }
    val title = stringResource(R.string.assistant_settings_auto_supervision_mode)
    JRow(
        title = title,
        modifier = Modifier.testTag("assistant-supervision-mode"),
        leadingIcon = PersonaIcons.notifications,
        value = autoSupervisionModeLabel(mode),
        enabled = enabled,
        onClick = { choosing = true },
    )
    if (choosing && enabled) {
        val items = if (mode in choices) choices else listOf(mode) + choices
        JSheet(onDismiss = { choosing = false }, title = title) {
            LazyColumn {
                itemsIndexed(items, key = { _, it -> it.wire }) { index, option ->
                    val pickable = option in choices
                    JGroupItem(GroupPosition.of(index, items.size)) {
                        JRow(
                            title = autoSupervisionModeLabel(option),
                            leading = { JRadio(mode == option, null, enabled = pickable) },
                            chevron = false,
                            enabled = pickable,
                            onClick = if (pickable) ({ choosing = false; onPick(option) }) else null,
                        )
                    }
                }
            }
        }
    }
}

/** One 0–1440 minute window of the opt-in routine supervision digest (#24025). */
@Composable
internal fun AssistantDigestMinutesRow(
    field: SupervisionDigestMinutesField,
    value: Int,
    enabled: Boolean,
    onSave: (Int) -> Unit,
) {
    var editing by remember { mutableStateOf(false) }
    var draft by remember(value, editing) { mutableStateOf(value.toString()) }
    val title = stringResource(when (field) {
        SupervisionDigestMinutesField.Batch -> R.string.assistant_settings_supervision_digest_batch
        SupervisionDigestMinutesField.TodoInterval -> R.string.assistant_settings_supervision_digest_todo_interval
        SupervisionDigestMinutesField.DedupWindow -> R.string.assistant_settings_supervision_digest_dedup_window
    })
    val parsed = draft.toIntOrNull()
    val valid = parsed != null && parsed in 0..1440
    JRow(
        title = title,
        modifier = Modifier.testTag("assistant-digest-${field.name.lowercase()}"),
        value = stringResource(R.string.assistant_settings_supervision_digest_value, value),
        enabled = enabled,
        onClick = { editing = true },
    )
    if (editing && enabled) {
        JSheet(onDismiss = { editing = false }, title = title) {
            Column(Modifier.padding(Tokens.Space.l)) {
                JTextField(
                    value = draft,
                    onValueChange = { draft = it.filter(Char::isDigit).take(4) },
                    label = title,
                    supportingText = stringResource(R.string.assistant_settings_supervision_digest_range),
                    isError = !valid,
                    singleLine = true,
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number),
                    modifier = Modifier.fillMaxWidth().testTag("assistant-digest-minutes-input"),
                )
                JButton(
                    stringResource(R.string.assistant_settings_save),
                    { if (valid) { editing = false; onSave(parsed!!) } },
                    Modifier.fillMaxWidth().padding(top = Tokens.Space.m).testTag("assistant-digest-minutes-save"),
                    enabled = valid,
                )
            }
        }
    }
}

/**
 * Memory extension standing (always-in-context) budget picker (#17862): 4 KB (default) / 8 KB / 16 KB,
 * shown only when the hub reports `memory_extension_standing_bytes`.
 */
@Composable
internal fun AssistantStandingMemorySection(
    current: StandingMemoryBytes,
    enabled: Boolean,
    onPick: (StandingMemoryBytes) -> Unit,
) {
    var choosing by remember { mutableStateOf(false) }
    val title = stringResource(R.string.assistant_settings_standing_memory)
    Column(Modifier.padding(top = Tokens.Space.m)) {
        JGroupItem(GroupPosition.Single) {
            JRow(
                title = title,
                modifier = Modifier.testTag("assistant-standing-memory"),
                subtitle = stringResource(R.string.assistant_settings_standing_memory_hint),
                subtitleLines = 3,
                leadingIcon = PersonaIcons.memory,
                value = standingMemoryLabel(current),
                enabled = enabled,
                onClick = { choosing = true },
            )
        }
        Caption(stringResource(R.string.assistant_settings_standing_memory_footer))
    }
    if (choosing && enabled) {
        val options = StandingMemoryBytes.OPTIONS
        val items = if (current in options) options else listOf(current) + options
        JSheet(onDismiss = { choosing = false }, title = title) {
            LazyColumn {
                itemsIndexed(items, key = { _, it -> it.bytes }) { index, option ->
                    val pickable = option in options
                    JGroupItem(GroupPosition.of(index, items.size)) {
                        JRow(
                            title = standingMemoryLabel(option),
                            leading = { JRadio(current == option, null, enabled = pickable) },
                            chevron = false,
                            enabled = pickable,
                            onClick = if (pickable) ({ choosing = false; onPick(option) }) else null,
                        )
                    }
                }
            }
        }
    }
}
