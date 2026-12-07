@file:OptIn(
    kotlinx.serialization.ExperimentalSerializationApi::class,
    kotlinx.serialization.SealedSerializationApi::class,
)

package persona.core.contracts.api

import kotlinx.serialization.KSerializer
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.descriptors.PrimitiveKind
import kotlinx.serialization.descriptors.PrimitiveSerialDescriptor
import kotlinx.serialization.descriptors.SerialDescriptor
import kotlinx.serialization.descriptors.nullable
import kotlinx.serialization.encoding.Decoder
import kotlinx.serialization.encoding.Encoder
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonDecoder
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonEncoder
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.serializer

/**
 * GET /api/v1/assistant without the conversations: which machine the assistant runs on, with which launcher, in
 * which directory, and what it is told about the user (docs/protocol/protocol.md, docs/assistant/assistant.md).
 */
@Serializable
data class AssistantConfig(
    @SerialName("machine_id") val machineId: String = "",
    val launcher: String = "",
    /** The assistant directory on that machine; empty while the machine has not reported its home. */
    val cwd: String = "",
    /** The IANA zone routines and the assistant's sense of "today" use; null until a phone has set one. */
    val timezone: String? = null,
    /**
     * The user picked [timezone] by hand (#1855): devices leave it until Match phone is turned on again (false). null from
     * a hub never told, or one from before the hub kept it.
     */
    @SerialName("timezone_picked") val timezonePicked: Boolean? = null,
    /** What the user wrote in the app; null while nothing was saved there and hub.json's notes apply. */
    val notes: String? = null,
    /** What the assistant is actually told: [notes], else hub.json's. */
    @SerialName("notes_effective") val notesEffective: String = "",
    /** The main conversation's session id; it lives on [machineId]. */
    val main: String? = null,
    /** Leader (direction) conversation ids; empty when none or omitted by an older hub. */
    val leaders: List<String> = emptyList(),
    /**
     * "Notify only in the main chat": tasks the main conversation sends out stay out of pushes and the badge (the main conversation
     * tells you instead); null from a hub without the setting.
     */
    @SerialName("main_tasks_quiet") val mainTasksQuiet: Boolean? = null,
    /**
     * "Fold background rounds" (#4314): the main conversation's rounds another conversation, a scheduled task or a
     * follow-up started show as one line; null from a hub without the setting (see [backgroundFolded]).
     */
    @SerialName("main_background_folded") val mainBackgroundFolded: Boolean? = null,
    /** Show scheduled task and background-supervisor chats in Recent; null from a hub without the setting. */
    @SerialName("recent_task_chats") val recentTaskChats: Boolean? = null,
    /** Exact ordered tag filters. [ConversationTagFilters.Unsupported] means the field was absent. */
    @SerialName("conversation_tag_filters") val conversationTagFilters: ConversationTagFilters = ConversationTagFilters.Unsupported,
    /** Suggest the next message after a reply; null from a hub without the setting, never a local opt-in. */
    @SerialName("next_suggestions") val nextSuggestions: Boolean? = null,
    /**
     * "The main chat supervises its own tasks" (#4927, docs/assistant/unified-entry.md "Background supervisor"): off by
     * default, when the background supervisor follows up the tasks no leader supervises; null from a hub without it.
     */
    @SerialName("main_supervises_own_tasks") val mainSupervisesOwnTasks: Boolean? = null,
    /**
     * "Close an Agent's terminal when it ends" (#10355, docs/integrations/engines.md "Agents run in a terminal"): off by
     * default; null from a hub without it.
     */
    @SerialName("close_ended_terminals") val closeEndedTerminals: Boolean? = null,
    /**
     * The background supervisor's conversation (its session id, on the assistant's machine) once the hub has made it;
     * read-only. Null until then and from a hub without it.
     */
    @SerialName("background_supervisor") val backgroundSupervisor: String? = null,
    /** Stable owner returned by hubs supporting per-assistant settings. */
    val manager: String? = null,
    @SerialName("default_permission_mode") val defaultPermissionMode: String? = null,
    @SerialName("permission_defaults") val permissionDefaults: AssistantPermissionDefaults? = null,
    /** Exact one-shot owner replies and persistent proposals; null hides these controls on an older hub. */
    @SerialName("owner_reply_approval") val ownerReplyApproval: Boolean? = null,
    @SerialName("persistent_owner_action_cards") val persistentOwnerActionCards: Boolean? = null,
    @SerialName("owner_reply_approval_phrases") val ownerReplyApprovalPhrases: List<String>? = null,
    /** Saved ordinary-conversation order; null or empty means activity time. Unknown ids stay for clients that know them. */
    @SerialName("conversation_order") val conversationOrder: List<String>? = null,
    /**
     * "Let Persona make dashboards" (#15017): the assistant may draft pages the owner keeps in the sidebar. Off by default;
     * absent is off too. The switch shows only on a hub that says [AssistantPagesFeature].
     */
    val dashboards: Boolean? = null,
    /**
     * Older on/off switch for automatic supervision messages (#16475): read when [autoSupervisionMode] is absent
     * (`true` -> [AutoSupervisionMode.All], `false` -> [AutoSupervisionMode.Off]); null from a hub before both.
     */
    @SerialName("auto_supervision_messages") val autoSupervisionMessages: Boolean? = null,
    /**
     * Which automatic supervision messages the assistant sends (#16475): `all` (default), `outcomes` (results and
     * decisions only) or `off`; null from a hub before it.
     */
    @SerialName("auto_supervision_mode") val autoSupervisionMode: AutoSupervisionMode? = null,
    /** Opt-in routine supervision digest (#24025); null from a hub before it. */
    @SerialName("supervision_digest_enabled") val supervisionDigestEnabled: Boolean? = null,
    @SerialName("supervision_todo_interval_minutes") val supervisionTodoIntervalMinutes: Int? = null,
    @SerialName("supervision_dedup_window_minutes") val supervisionDedupWindowMinutes: Int? = null,
    /**
     * How many bytes of a memory extension's standing memory every chat carries (#17862): 4096 (4 KB, default),
     * 8192 (8 KB) or 16384 (16 KB); null from a hub before it.
     */
    @SerialName("memory_extension_standing_bytes") val memoryExtensionStandingBytes: StandingMemoryBytes? = null,
    /**
     * Consolidate durable preferences and explicit corrections from the idle main chat into dreaming.md (#18472):
     * off by default (or follows manager.json); null from a hub before it.
     */
    @SerialName("memory_dreaming") val memoryDreaming: Boolean? = null,
    /** Task orchestration policy (`orchestration_policy` on `GET` / `PUT /api/v1/assistant`, #18766):
     * `guided` (default) or `model_led`; null from a hub before it.
     */
    @SerialName("orchestration_policy") val orchestrationPolicy: OrchestrationPolicy? = null,
    /** Supervisor scope for ordinary Agents' cards (`agent_card_supervision` on `GET` / `PUT /api/v1/assistant`). */
    @SerialName("agent_card_supervision") val agentCardSupervision: String? = null,
    /** Automatic learning of task lessons from accepted tasks (`task_lessons` on `GET` / `PUT /api/v1/assistant`). */
    @SerialName("task_lessons") val taskLessons: Boolean? = null,
    /** Opt-in idle direction autopull under model_led (`autopull_idle_directions` on `GET` / `PUT /api/v1/assistant`). */
    @SerialName("autopull_idle_directions") val autopullIdleDirections: Boolean? = null,
    /** Routine supervision batching interval in minutes (`supervision_batch_minutes` on `GET` / `PUT /api/v1/assistant`). */
    @SerialName("supervision_batch_minutes") val supervisionBatchMinutes: Int? = null,
    /**
     * Unified Integrations & Extensions (`integrations_v2` on `GET` / `PUT /api/v1/assistant`, #14802 / #17954):
     * modern hubs report `true` by default (or `false` when opted out); null from an older hub that omits it.
     */
    @Serializable(with = StrictOptionalBooleanSerializer::class)
    @SerialName("integrations_v2") val integrationsV2: Boolean? = null,
    /**
     * Unified To-dos & Tasks workflow (`todos_v2` on `GET` / `PUT /api/v1/assistant`, #14538):
     * modern hubs report `true` by default (or `false` when opted out); null from an older hub that omits it.
     */
    @Serializable(with = StrictOptionalBooleanSerializer::class)
    @SerialName("todos_v2") val todosV2: Boolean? = null,
    /**
     * Experimental chat timeline highlights (`timeline_highlights` on `GET` / `PUT /api/v1/assistant`, #18813):
     * modern hubs report `false` by default (or `true` when opted in); null from an older hub that omits it.
     */
    @Serializable(with = StrictOptionalBooleanSerializer::class)
    @SerialName("timeline_highlights") val timelineHighlights: Boolean? = null,
    /**
     * Experimental Agents Highlights tab (`agents_highlights` on `GET` / `PUT /api/v1/assistant`, #18803):
     * modern hubs report `false` by default (or `true` when opted in); null from an older hub that omits it.
     */
    @Serializable(with = StrictOptionalBooleanSerializer::class)
    @SerialName("agents_highlights") val agentsHighlights: Boolean? = null,
    /**
     * Visual answers density preference (`visual_answers_density` on `GET` / `PUT /api/v1/assistant`):
     * `auto` (default), `compact` (collapse complex visuals behind an expand control), or `text_only` (plain-text fallback).
     */
    @SerialName("visual_answers_density") val visualAnswersDensity: String? = null,
    /**
     * Experimental borderless visual card container and semantic theme token injection (`intelligent_ui_v1`):
     * off by default; null from an older hub that omits it.
     */
    @Serializable(with = StrictOptionalBooleanSerializer::class)
    @SerialName("intelligent_ui_v1") val intelligentUiV1: Boolean? = null,
    /**
     * Background curation of durable knowledge points by topic (`kb_topics` on `GET` / `PUT /api/v1/assistant`,
     * docs/assistant/knowledge.md "Topics"): on by default; null from an older hub that omits it.
     */
    @SerialName("kb_topics") val kbTopics: Boolean? = null,
    /** Auto-clear unseen badge policy under `todos_v2` (`off` / `subtasks` / `all_autonomous`); null on older hubs. */
    @SerialName("todos_v2_auto_seen") val todosV2AutoSeen: String? = null,
    /** Pending review quiet window in hours (`0`, `12`, `24`, `48`); null on older hubs. */
    @SerialName("todos_v2_pending_review_sla_hours") val todosV2PendingReviewSlaHours: Int? = null,
    /** Non-urgent decision deferral window in hours (`0`, `24`, `48`, `72`); null on older hubs. */
    @SerialName("todos_v2_can_wait_sla_hours") val todosV2CanWaitSlaHours: Int? = null,
    /** Fold non-urgent subtasks under parent goals; null on older hubs. */
    @Serializable(with = StrictOptionalBooleanSerializer::class)
    @SerialName("todos_v2_fold_children") val todosV2FoldChildren: Boolean? = null,
    /** Quiet hours range (`""` or `"HH:MM-HH:MM"`); null on older hubs. */
    @SerialName("todos_v2_quiet_hours") val todosV2QuietHours: String? = null,
    /** Digest batch window in minutes (`0`, `30`, `60`, `120`); null on older hubs. */
    @SerialName("todos_v2_digest_window_minutes") val todosV2DigestWindowMinutes: Int? = null,
    /** Follow-up behavior while replying (`interject_background`, #3278, #23266): false = queue (default), true = send immediately; null on older hubs. */
    @SerialName("interject_background") val interjectBackground: Boolean? = null,
    // High-frequency governance settings (all nullable: omitted by older hubs, hidden when null).
    @SerialName("readonly_mode") val readonlyMode: String? = null,
    @SerialName("start_requested_tasks") val startRequestedTasks: Boolean? = null,
    @SerialName("delivery_gate") val deliveryGate: String? = null,
    @SerialName("done_needs_delivery") val doneNeedsDelivery: Boolean? = null,
    @SerialName("agent_auto_naming") val agentAutoNaming: Boolean? = null,
    @SerialName("agent_auto_naming_max") val agentAutoNamingMax: Int? = null,
    @SerialName("agent_auto_naming_interval_hours") val agentAutoNamingIntervalHours: Int? = null,
    @SerialName("cache_keepalive") val cacheKeepalive: Boolean? = null,
    @SerialName("cache_keepalive_minutes") val cacheKeepaliveMinutes: Int? = null,
    @SerialName("cache_keepalive_max") val cacheKeepaliveMax: Int? = null,
    @SerialName("task_workspace_preference") val taskWorkspacePreference: String? = null,
    @SerialName("fold_routine_relay_replies") val foldRoutineRelayReplies: Boolean? = null,
    @SerialName("agent_tasks") val agentTasks: Boolean? = null,
    @SerialName("inbox_signals") val inboxSignals: Boolean? = null,
    @SerialName("inbox_todo_forward") val inboxTodoForward: Boolean? = null,
    @SerialName("idle_close_hours") val idleCloseHours: Int? = null,
    @SerialName("archive_closed_days") val archiveClosedDays: Int? = null,
    @SerialName("claude_interactive") val claudeInteractive: Boolean? = null,
) {
    /** Whether the main conversation folds its background rounds: on unless turned off, also on a hub that omits it. */
    val backgroundFolded: Boolean get() = mainBackgroundFolded ?: true

    /** Delivery gate ("off", "merged", "live"), falling back to legacy `done_needs_delivery` when present. */
    val effectiveDeliveryGate: String?
        get() = deliveryGate?.takeIf(String::isNotBlank) ?: doneNeedsDelivery?.let { if (it) "live" else "off" }

    /** Whether background knowledge-point topic curation is enabled: on unless turned off, also when omitted. */
    val topicsCurationEnabled: Boolean get() = kbTopics ?: true

    /** The automatic supervision mode in effect: the explicit mode, else the legacy switch as all / off, else null. */
    val effectiveSupervisionMode: AutoSupervisionMode?
        get() = autoSupervisionMode?.takeUnless { it.wire.isBlank() }
            ?: autoSupervisionMessages?.let { if (it) AutoSupervisionMode.All else AutoSupervisionMode.Off }

    /** True when the hub reports `auto_supervision_mode` (all / outcomes / off) rather than only the older boolean. */
    val supportsSupervisionOutcomes: Boolean get() = autoSupervisionMode?.wire?.isNotBlank() == true

    /** Choices accepted by this hub: three modes when it knows `auto_supervision_mode`, else All and Off. */
    val supervisionModeChoices: List<AutoSupervisionMode>
        get() = if (supportsSupervisionOutcomes) AutoSupervisionMode.ALL_MODES else AutoSupervisionMode.LEGACY_MODES

    /** The task orchestration policy in effect, or null when absent/blank on an older hub (#18766). */
    val effectiveOrchestrationPolicy: OrchestrationPolicy?
        get() = orchestrationPolicy?.takeUnless { it.wire.isBlank() }

    /** Number of model_led companion settings reported on GET /api/v1/assistant that are not yet at their recommended value. */
    val unmetModelLedCompanionCount: Int
        get() {
            if (effectiveOrchestrationPolicy != OrchestrationPolicy.ModelLed) return 0
            var count = 0
            if (agentCardSupervision != null && agentCardSupervision != "supervised") count++
            if (taskLessons == false) count++
            if (effectiveSupervisionMode != null && effectiveSupervisionMode != AutoSupervisionMode.All) count++
            if (autopullIdleDirections == false) count++
            if (supervisionBatchMinutes != null && supervisionBatchMinutes != 15) count++
            return count
        }

    /** Whether unified Integrations & Extensions is active; safely degrades to false when omitted by an older hub. */
    val unifiedIntegrationsEnabled: Boolean get() = integrationsV2 == true

    /** Whether unified To-dos & Tasks is active; safely degrades to false when omitted by an older hub. */
    val todosV2Enabled: Boolean get() = todosV2 == true

    /** Whether chat timeline highlights are active; safely degrades to false when omitted by an older hub. */
    val timelineHighlightsEnabled: Boolean get() = timelineHighlights == true

    /** Whether the Agents Highlights tab is active; safely degrades to false when omitted by an older hub. */
    val agentsHighlightsEnabled: Boolean get() = agentsHighlights == true

    /** Whether Phase 1 borderless intelligent UI container is active; safely degrades to false when omitted. */
    val intelligentUiV1Enabled: Boolean get() = intelligentUiV1 == true

    /** Effective visual answers density (`auto`, `compact`, `text_only`). */
    val effectiveVisualAnswersDensity: VisualAnswersDensity
        get() = VisualAnswersDensity.fromWire(visualAnswersDensity)
}

/** Visual card presentation density in assistant replies (`visual_answers_density`). */
enum class VisualAnswersDensity(val wire: String) {
    Auto("auto"),
    Compact("compact"),
    TextOnly("text_only");

    companion object {
        fun fromWire(value: String?): VisualAnswersDensity = when (value) {
            Compact.wire -> Compact
            TextOnly.wire -> TextOnly
            else -> Auto
        }
    }
}

/**
 * The built-in background supervisor (#4927, docs/assistant/unified-entry.md "Background supervisor"): the conversation
 * that follows up the tasks no leader supervises, so the main conversation stays free for the user.
 */
object BackgroundSupervisor {
    /**
     * The model purpose it runs under (docs/assistant/model-config.md): it follows Main chat until given its own. The
     * hub's catalog lists it since #5806; a hub from before answers it by its own id only.
     */
    const val PURPOSE = "assistant.supervise"
}

/**
 * PUT /api/v1/assistant. Only the fields that are set go on the wire and change; the hub keeps the rest.
 * [notes] set to "" is sent (it clears what the user wrote, unlike leaving it null).
 */
@Serializable
data class AssistantConfigUpdate(
    @SerialName("machine_id") val machineId: String? = null,
    val launcher: String? = null,
    val timezone: String? = null,
    /** true: [timezone] (or the hub's, without one) was picked by hand; false: it follows the devices again (#1855). */
    @SerialName("timezone_picked") val timezonePicked: Boolean? = null,
    val notes: String? = null,
    /** "-" clears the main conversation: it stays on the machine it ran on and cannot continue elsewhere. */
    val main: String? = null,
    @SerialName("main_tasks_quiet") val mainTasksQuiet: Boolean? = null,
    @SerialName("main_background_folded") val mainBackgroundFolded: Boolean? = null,
    @SerialName("recent_task_chats") val recentTaskChats: Boolean? = null,
    /** Null on this update object omits the field; a nonnull wrapper with null entries writes JSON null. */
    @SerialName("conversation_tag_filters") val conversationTagFilters: ConversationTagFilters? = null,
    @SerialName("next_suggestions") val nextSuggestions: Boolean? = null,
    @SerialName("main_supervises_own_tasks") val mainSupervisesOwnTasks: Boolean? = null,
    @SerialName("close_ended_terminals") val closeEndedTerminals: Boolean? = null,
    @SerialName("default_permission_mode") val defaultPermissionMode: String? = null,
    @SerialName("owner_reply_approval") val ownerReplyApproval: Boolean? = null,
    @SerialName("persistent_owner_action_cards") val persistentOwnerActionCards: Boolean? = null,
    @SerialName("owner_reply_approval_phrases") val ownerReplyApprovalPhrases: List<String>? = null,
    /** Non-null writes the saved order; [] resets to activity time. Null leaves the setting unchanged. */
    @SerialName("conversation_order") val conversationOrder: List<String>? = null,
    /** Dashboards on or off (#15017); the hub takes it from a full-role device only. */
    val dashboards: Boolean? = null,
    /** Older on/off supervision switch; sent only to hubs that omit `auto_supervision_mode` (#16475). */
    @SerialName("auto_supervision_messages") val autoSupervisionMessages: Boolean? = null,
    /** Three-state supervision mode (`all` / `outcomes` / `off`, #16475). */
    @SerialName("auto_supervision_mode") val autoSupervisionMode: AutoSupervisionMode? = null,
    /** Routine supervision digest switch and minute windows (#24025); null leaves each unchanged. */
    @SerialName("supervision_digest_enabled") val supervisionDigestEnabled: Boolean? = null,
    @SerialName("supervision_batch_minutes") val supervisionBatchMinutes: Int? = null,
    @SerialName("supervision_todo_interval_minutes") val supervisionTodoIntervalMinutes: Int? = null,
    @SerialName("supervision_dedup_window_minutes") val supervisionDedupWindowMinutes: Int? = null,
    /** Standing memory budget in bytes (4096 / 8192 / 16384, #17862). */
    @SerialName("memory_extension_standing_bytes") val memoryExtensionStandingBytes: StandingMemoryBytes? = null,
    /** Consolidate durable preferences into memory (#18472). */
    @SerialName("memory_dreaming") val memoryDreaming: Boolean? = null,
    /** Task orchestration policy (`guided` / `model_led`, #18766). */
    @SerialName("orchestration_policy") val orchestrationPolicy: OrchestrationPolicy? = null,
    /** Unified Integrations & Extensions toggle (`integrations_v2`, #14802); null leaves the setting unchanged. */
    @SerialName("integrations_v2") val integrationsV2: Boolean? = null,
    /** Optimistic-lock expected current value for `integrations_v2`; serialized only when non-null. */
    @SerialName("expected_integrations_v2") val expectedIntegrationsV2: Boolean? = null,
    /** Unified To-dos & Tasks toggle (`todos_v2`, #14538); null leaves the setting unchanged. */
    @SerialName("todos_v2") val todosV2: Boolean? = null,
    /** Optimistic-lock expected current value for `todos_v2`; serialized only when non-null. */
    @SerialName("expected_todos_v2") val expectedTodosV2: Boolean? = null,
    /** Chat timeline highlights toggle (`timeline_highlights`, #18813); null leaves the setting unchanged. */
    @SerialName("timeline_highlights") val timelineHighlights: Boolean? = null,
    /** Optimistic-lock expected current value for `timeline_highlights`; serialized only when non-null. */
    @SerialName("expected_timeline_highlights") val expectedTimelineHighlights: Boolean? = null,
    /** Agents Highlights tab toggle (`agents_highlights`, #18803); null leaves the setting unchanged. */
    @SerialName("agents_highlights") val agentsHighlights: Boolean? = null,
    /** Optimistic-lock expected current value for `agents_highlights`; serialized only when non-null. */
    @SerialName("expected_agents_highlights") val expectedAgentsHighlights: Boolean? = null,
    /** Visual answers density (`auto` / `compact` / `text_only`); null leaves the setting unchanged. */
    @SerialName("visual_answers_density") val visualAnswersDensity: String? = null,
    /** Optimistic-lock expected current value for `visual_answers_density`. */
    @SerialName("expected_visual_answers_density") val expectedVisualAnswersDensity: String? = null,
    /** Borderless intelligent UI v1 container Lab toggle (`intelligent_ui_v1`); null leaves the setting unchanged. */
    @SerialName("intelligent_ui_v1") val intelligentUiV1: Boolean? = null,
    /** Optimistic-lock expected current value for `intelligent_ui_v1`. */
    @SerialName("expected_intelligent_ui_v1") val expectedIntelligentUiV1: Boolean? = null,
    /** Background knowledge-point topic curation (`kb_topics`); null leaves the setting unchanged. */
    @SerialName("kb_topics") val kbTopics: Boolean? = null,
    /** Auto-clear unseen badge policy (`off` / `subtasks` / `all_autonomous`); null leaves unchanged. */
    @SerialName("todos_v2_auto_seen") val todosV2AutoSeen: String? = null,
    /** Pending review quiet window in hours (`0`, `12`, `24`, `48`); null leaves unchanged. */
    @SerialName("todos_v2_pending_review_sla_hours") val todosV2PendingReviewSlaHours: Int? = null,
    /** Non-urgent decision deferral window in hours (`0`, `24`, `48`, `72`); null leaves unchanged. */
    @SerialName("todos_v2_can_wait_sla_hours") val todosV2CanWaitSlaHours: Int? = null,
    /** Fold non-urgent subtasks under parent goals; null leaves unchanged. */
    @SerialName("todos_v2_fold_children") val todosV2FoldChildren: Boolean? = null,
    /** Quiet hours range (`""` or `"HH:MM-HH:MM"`); null leaves unchanged. */
    @SerialName("todos_v2_quiet_hours") val todosV2QuietHours: String? = null,
    /** Digest batch window in minutes (`0`, `30`, `60`, `120`); null leaves unchanged. */
    @SerialName("todos_v2_digest_window_minutes") val todosV2DigestWindowMinutes: Int? = null,
    /** Follow-up behavior while replying (`interject_background`, #3278, #23266); null leaves unchanged. */
    @SerialName("interject_background") val interjectBackground: Boolean? = null,
    @SerialName("readonly_mode") val readonlyMode: String? = null,
    @SerialName("start_requested_tasks") val startRequestedTasks: Boolean? = null,
    @SerialName("delivery_gate") val deliveryGate: String? = null,
    @SerialName("task_lessons") val taskLessons: Boolean? = null,
    @SerialName("agent_auto_naming") val agentAutoNaming: Boolean? = null,
    @SerialName("agent_auto_naming_max") val agentAutoNamingMax: Int? = null,
    @SerialName("agent_auto_naming_interval_hours") val agentAutoNamingIntervalHours: Int? = null,
    @SerialName("cache_keepalive") val cacheKeepalive: Boolean? = null,
    @SerialName("cache_keepalive_minutes") val cacheKeepaliveMinutes: Int? = null,
    @SerialName("cache_keepalive_max") val cacheKeepaliveMax: Int? = null,
    @SerialName("task_workspace_preference") val taskWorkspacePreference: String? = null,
    @SerialName("fold_routine_relay_replies") val foldRoutineRelayReplies: Boolean? = null,
    @SerialName("agent_tasks") val agentTasks: Boolean? = null,
    @SerialName("inbox_signals") val inboxSignals: Boolean? = null,
    @SerialName("inbox_todo_forward") val inboxTodoForward: Boolean? = null,
    @SerialName("idle_close_hours") val idleCloseHours: Int? = null,
    @SerialName("archive_closed_days") val archiveClosedDays: Int? = null,
    @SerialName("claude_interactive") val claudeInteractive: Boolean? = null,
) {
    companion object {
        const val CLEAR_MAIN = "-"
    }
}

/** Hub 409 error code returned when an optimistic-locked Labs setting changed concurrently. */
const val ASSISTANT_CONFIGURATION_CONFLICT_CODE = "configuration_conflict"

/** Whether [error] represents a 409 `configuration_conflict` refusal from `PUT /api/v1/assistant`. */
fun isAssistantConfigurationConflict(error: Throwable): Boolean {
    val coded = hubCodedFailure(error)
    if (coded != null && (coded.code == ASSISTANT_CONFIGURATION_CONFLICT_CODE || (coded.status == 409 && coded.code.isNullOrBlank()))) {
        return true
    }
    return (error as? AssistantRefused)?.code == ASSISTANT_CONFIGURATION_CONFLICT_CODE
}

/**
 * Decodes strictly boolean JSON primitives and degrades explicit null or malformed non-boolean values
 * (strings, numbers, objects) to null so older or unexpected hub payloads never break config reads.
 */
private object StrictOptionalBooleanSerializer : KSerializer<Boolean?> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.StrictOptionalBoolean", PrimitiveKind.BOOLEAN).nullable

    override fun deserialize(decoder: Decoder): Boolean? {
        val jsonDecoder = decoder as? JsonDecoder
            ?: return if (decoder.decodeNotNullMark()) decoder.decodeBoolean() else decoder.decodeNull()
        val element = jsonDecoder.decodeJsonElement()
        return (element as? JsonPrimitive)?.takeIf { !it.isString }?.booleanOrNull
    }

    override fun serialize(encoder: Encoder, value: Boolean?) {
        if (value == null) encoder.encodeNull() else encoder.encodeBoolean(value)
    }
}

/**
 * The hub's hello feature for Dashboards (#15017, docs/protocol/protocol.md): the default manager keeps pages the owner
 * opens from the sidebar, `GET` / `PUT /api/v1/assistant` carry its switch ([AssistantConfig.dashboards]) and the hub
 * sends `assistant_pages` when the places change. Only while the default manager says it.
 */
const val AssistantPagesFeature = "assistant_pages"

/**
 * The hub's exact tag-filter preference (#12018). Absent is [Unsupported], explicit JSON null is supported automatic
 * behavior, and an array is customized in exactly that order (including an empty array). On an update, a nonnull value
 * whose [entries] is null is how reset writes explicit JSON null through a codec configured with explicitNulls = false.
 */
@Serializable(with = ConversationTagFiltersSerializer::class)
data class ConversationTagFilters(val entries: List<String>?, val supported: Boolean = true) {
    val customized: Boolean get() = supported && entries != null

    companion object {
        val Unsupported = ConversationTagFilters(entries = null, supported = false)
    }
}

private object NullableJsonElementDescriptor : kotlinx.serialization.descriptors.SerialDescriptor by JsonElement.serializer().descriptor {
    override val isNullable: Boolean get() = true
}

object ConversationTagFiltersSerializer : KSerializer<ConversationTagFilters> {
    override val descriptor: kotlinx.serialization.descriptors.SerialDescriptor = NullableJsonElementDescriptor

    override fun deserialize(decoder: kotlinx.serialization.encoding.Decoder): ConversationTagFilters {
        val input = decoder as JsonDecoder
        val element = input.decodeJsonElement()
        return ConversationTagFilters(if (element is JsonNull) null else input.json.decodeFromJsonElement(element))
    }

    override fun serialize(encoder: kotlinx.serialization.encoding.Encoder, value: ConversationTagFilters) {
        val output = encoder as JsonEncoder
        output.encodeJsonElement(value.entries?.let { entries -> JsonArray(entries.map { JsonPrimitive(it) }) } ?: JsonNull)
    }
}

/** Manager-owned contract for scoped persistence and future-session inheritance; absent on older managers. */
@Serializable
data class AssistantPermissionDefaults(
    val version: Int = 0,
    val manager: String = "",
    val modes: List<String> = emptyList(),
) {
    fun supports(owner: String?): Boolean = !owner.isNullOrBlank() && manager == owner && version == 1 &&
        modes.containsAll(MODES)

    companion object {
        val MODES = listOf("default", "acceptEdits", "plan", "auto", "bypassPermissions")
    }
}

/**
 * Automatic supervision messages mode (`auto_supervision_mode` on `GET` / `PUT /api/v1/assistant`, #16475).
 * Preserves unknown future hub values without coercing them to a known option.
 */
@Serializable(with = AutoSupervisionModeSerializer::class)
sealed interface AutoSupervisionMode {
    val wire: String

    data object All : AutoSupervisionMode { override val wire: String = "all" }
    data object Outcomes : AutoSupervisionMode { override val wire: String = "outcomes" }
    data object Off : AutoSupervisionMode { override val wire: String = "off" }
    data class Unknown(override val wire: String) : AutoSupervisionMode

    companion object {
        val ALL_MODES: List<AutoSupervisionMode> = listOf(All, Outcomes, Off)
        val LEGACY_MODES: List<AutoSupervisionMode> = listOf(All, Off)

        fun fromWire(value: String): AutoSupervisionMode = when (value) {
            All.wire -> All
            Outcomes.wire -> Outcomes
            Off.wire -> Off
            else -> Unknown(value)
        }
    }
}

object AutoSupervisionModeSerializer : KSerializer<AutoSupervisionMode> {
    override val descriptor = PrimitiveSerialDescriptor("persona.core.contracts.api.AutoSupervisionMode", PrimitiveKind.STRING)
    override fun deserialize(decoder: Decoder): AutoSupervisionMode = AutoSupervisionMode.fromWire(decoder.decodeString())
    override fun serialize(encoder: Encoder, value: AutoSupervisionMode) = encoder.encodeString(value.wire)
}

/**
 * Task orchestration policy (`orchestration_policy` on `GET` / `PUT /api/v1/assistant`, #18766).
 * Preserves unknown future hub values without coercing them to a known option.
 */
@Serializable(with = OrchestrationPolicySerializer::class)
sealed interface OrchestrationPolicy {
    val wire: String

    data object Guided : OrchestrationPolicy { override val wire: String = "guided" }
    data object ModelLed : OrchestrationPolicy { override val wire: String = "model_led" }
    data class Unknown(override val wire: String) : OrchestrationPolicy

    companion object {
        val OPTIONS: List<OrchestrationPolicy> = listOf(Guided, ModelLed)

        fun fromWire(value: String): OrchestrationPolicy = when (value) {
            Guided.wire -> Guided
            ModelLed.wire -> ModelLed
            else -> Unknown(value)
        }
    }
}

object OrchestrationPolicySerializer : KSerializer<OrchestrationPolicy> {
    override val descriptor = PrimitiveSerialDescriptor("persona.core.contracts.api.OrchestrationPolicy", PrimitiveKind.STRING)
    override fun deserialize(decoder: Decoder): OrchestrationPolicy = OrchestrationPolicy.fromWire(decoder.decodeString())
    override fun serialize(encoder: Encoder, value: OrchestrationPolicy) = encoder.encodeString(value.wire)
}

/**
 * Memory extension standing (always-in-context) budget in bytes (`memory_extension_standing_bytes` on
 * `GET` / `PUT /api/v1/assistant`, #17862): 4096 (4 KB), 8192 (8 KB), or 16384 (16 KB).
 * Preserves unknown future hub values without coercing them to 4 KB.
 */
@Serializable(with = StandingMemoryBytesSerializer::class)
sealed interface StandingMemoryBytes {
    val bytes: Int

    data object Kb4 : StandingMemoryBytes { override val bytes: Int = 4096 }
    data object Kb8 : StandingMemoryBytes { override val bytes: Int = 8192 }
    data object Kb16 : StandingMemoryBytes { override val bytes: Int = 16384 }
    data class Unknown(override val bytes: Int) : StandingMemoryBytes

    companion object {
        val OPTIONS: List<StandingMemoryBytes> = listOf(Kb4, Kb8, Kb16)

        fun fromBytes(bytes: Int): StandingMemoryBytes = when (bytes) {
            Kb4.bytes -> Kb4
            Kb8.bytes -> Kb8
            Kb16.bytes -> Kb16
            else -> Unknown(bytes)
        }
    }
}

object StandingMemoryBytesSerializer : KSerializer<StandingMemoryBytes> {
    override val descriptor = PrimitiveSerialDescriptor("persona.core.contracts.api.StandingMemoryBytes", PrimitiveKind.INT)
    override fun deserialize(decoder: Decoder): StandingMemoryBytes = StandingMemoryBytes.fromBytes(decoder.decodeInt())
    override fun serialize(encoder: Encoder, value: StandingMemoryBytes) = encoder.encodeInt(value.bytes)
}

/** Companion setting key in the model_led enablement bundle (`GET`/`POST /api/v1/assistant/settings/model-led-bundle`). */
@Serializable(with = ModelLedBundleSettingKeySerializer::class)
sealed interface ModelLedBundleSettingKey {
    val wire: String

    data object AgentCardSupervision : ModelLedBundleSettingKey { override val wire: String = "agent_card_supervision" }
    data object TaskLessons : ModelLedBundleSettingKey { override val wire: String = "task_lessons" }
    data object AutoSupervisionMode : ModelLedBundleSettingKey { override val wire: String = "auto_supervision_mode" }
    data object AutopullIdleDirections : ModelLedBundleSettingKey { override val wire: String = "autopull_idle_directions" }
    data object SupervisionBatchMinutes : ModelLedBundleSettingKey { override val wire: String = "supervision_batch_minutes" }
    data class Unknown(override val wire: String) : ModelLedBundleSettingKey

    companion object {
        fun fromWire(value: String): ModelLedBundleSettingKey = when (value) {
            AgentCardSupervision.wire -> AgentCardSupervision
            TaskLessons.wire -> TaskLessons
            AutoSupervisionMode.wire -> AutoSupervisionMode
            AutopullIdleDirections.wire -> AutopullIdleDirections
            SupervisionBatchMinutes.wire -> SupervisionBatchMinutes
            else -> Unknown(value)
        }
    }
}

object ModelLedBundleSettingKeySerializer : KSerializer<ModelLedBundleSettingKey> {
    override val descriptor = PrimitiveSerialDescriptor("persona.core.contracts.api.ModelLedBundleSettingKey", PrimitiveKind.STRING)
    override fun deserialize(decoder: Decoder): ModelLedBundleSettingKey = ModelLedBundleSettingKey.fromWire(decoder.decodeString())
    override fun serialize(encoder: Encoder, value: ModelLedBundleSettingKey) = encoder.encodeString(value.wire)
}

@Serializable
data class ModelLedBundleSettingItem(
    val key: ModelLedBundleSettingKey,
    @SerialName("tool_key") val toolKey: String = "",
    val current: String = "",
    val recommended: String = "",
    @SerialName("value_kind") val valueKind: String = "",
    @SerialName("already_met") val alreadyMet: Boolean = false,
    val pinned: Boolean = false,
    @SerialName("default_checked") val defaultChecked: Boolean = false,
)

@Serializable
data class ModelLedBundleDirectoryItem(
    val key: String,
    val machine: String,
    @SerialName("machine_name") val machineName: String = "",
    val directory: String,
    val project: String = "",
    val online: Boolean = false,
    @SerialName("default_checked") val defaultChecked: Boolean = false,
)

@Serializable
data class ModelLedBundlePreview(
    val manager: String = "",
    @SerialName("current_policy") val currentPolicy: String = "",
    @SerialName("target_policy") val targetPolicy: String = "model_led",
    @SerialName("policy_already_met") val policyAlreadyMet: Boolean = false,
    val settings: List<ModelLedBundleSettingItem> = emptyList(),
    val directories: List<ModelLedBundleDirectoryItem> = emptyList(),
    @SerialName("already_trusted_count") val alreadyTrustedCount: Int = 0,
    @SerialName("skipped_offline_count") val skippedOfflineCount: Int = 0,
) {
    val pendingSettings: List<ModelLedBundleSettingItem>
        get() = settings.filter { !it.alreadyMet && !it.pinned }

    val alreadyMetSettingsCount: Int
        get() = settings.count { it.alreadyMet }

    val pinnedSettingsCount: Int
        get() = settings.count { it.pinned && !it.alreadyMet }

    val hasPendingItems: Boolean
        get() = pendingSettings.isNotEmpty() || directories.isNotEmpty()
}

@Serializable
data class ModelLedBundleApplyRequest(
    @SerialName("setting_keys") val settingKeys: List<ModelLedBundleSettingKey> = emptyList(),
    @SerialName("directory_keys") val directoryKeys: List<String> = emptyList(),
)

@Serializable
data class ModelLedBundleApplyResult(
    val manager: String = "",
    @SerialName("orchestration_policy") val orchestrationPolicy: String = "",
    @SerialName("agent_card_supervision") val agentCardSupervision: String = "",
    @SerialName("task_lessons") val taskLessons: Boolean = false,
    @SerialName("auto_supervision_mode") val autoSupervisionMode: String = "",
    @SerialName("autopull_idle_directions") val autopullIdleDirections: Boolean = false,
    @SerialName("supervision_batch_minutes") val supervisionBatchMinutes: Int = 0,
    @SerialName("applied_settings") val appliedSettings: List<ModelLedBundleSettingKey> = emptyList(),
    @SerialName("skipped_settings") val skippedSettings: List<ModelLedBundleSettingKey> = emptyList(),
    @SerialName("added_trust_keys") val addedTrustKeys: List<String> = emptyList(),
    @SerialName("skipped_trust_keys") val skippedTrustKeys: List<String> = emptyList(),
)
