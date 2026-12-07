package persona.core.domain.inbox

import persona.core.contracts.InboxFollow
import persona.core.contracts.InboxLinkedTask
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.parseTime

/** Canonical capability key advertised by hubs/managers that support Task-to-Inbox governance routes. */
const val CAPABILITY_TASKS_INBOX = "tasks_inbox_v1"

/** Known `InboxItem.now` keys mapped across server, Web, HarmonyOS, and Android. */
val KnownInboxNowKeys: Set<String> = setOf(
    "confirm_reply",
    "confirm_agent",
    "confirm_handoff",
    "confirm_todo",
    "decide",
    "queued",
    "looking",
    "agent_working",
    "waiting",
    "follow_up_ask",
    "check_due",
    "failed",
    "needs_you",
    "fyi",
    "folded",
    "done_replied",
    "done_manager",
    "done_user",
    "done_read",
    "done_dismissed",
    "done_muted",
    "done_superseded",
    "done_aged_out",
)

fun isKnownInboxNowKey(now: String?): Boolean =
    now?.trim()?.takeIf { it.isNotEmpty() }?.let { it in KnownInboxNowKeys } == true

/** True when an inbox item is done via `done_at` or a `done_*` `now` state key. */
fun isInboxItemDone(doneAt: String?, now: String?): Boolean =
    !doneAt.isNullOrBlank() || now?.trim()?.startsWith("done_") == true

/**
 * True strictly when the item is actively waiting (aligned with Web `InboxEvent.tsx`):
 * non-waiting or done items must never render stale `follow` wait metadata.
 */
fun isInboxItemWaiting(
    isDone: Boolean,
    now: String?,
    hasSuggestion: Boolean,
    handlingState: String?,
): Boolean {
    if (isDone) return false
    val key = now?.trim()?.takeIf { it.isNotEmpty() }
    return if (key != null && key in KnownInboxNowKeys) {
        key == "waiting"
    } else {
        !hasSuggestion && handlingState == "waiting"
    }
}

/** Terminal external thread state from a connector (`merged` or `closed` only; `open` and unknown map to null). */
enum class InboxTerminalThreadState(val wire: String) {
    Merged("merged"),
    Closed("closed"),
}

fun terminalThreadState(raw: String?): InboxTerminalThreadState? = when (raw?.trim()?.lowercase()) {
    "merged" -> InboxTerminalThreadState.Merged
    "closed" -> InboxTerminalThreadState.Closed
    else -> null
}

/** Structured waiting target decoded from `InboxFollow`. */
sealed interface InboxFollowTarget {
    data class Task(val taskId: String, val label: String) : InboxFollowTarget
    data class ExternalEntity(val ref: String, val label: String) : InboxFollowTarget
}

/**
 * Resolves a structured waiting target (`task` or `external_entity`) from [follow].
 * Returns null for `counterparty`, omitted/unknown `target_kind`, or missing required identifiers.
 */
fun resolveInboxFollowTarget(
    follow: InboxFollow?,
    linkedTasks: List<InboxLinkedTask> = emptyList(),
): InboxFollowTarget? {
    if (follow == null) return null
    val kind = follow.targetKind?.trim()?.lowercase().orEmpty()
    val who = follow.who?.trim()?.takeIf { it.isNotEmpty() }
    return when (kind) {
        "task" -> {
            val taskId = follow.taskId?.trim()?.takeIf { it.isNotEmpty() } ?: return null
            val linkedTitle = linkedTasks.firstOrNull { it.id == taskId }?.title?.trim()?.takeIf { it.isNotEmpty() }
            InboxFollowTarget.Task(taskId = taskId, label = linkedTitle ?: who ?: taskId)
        }
        "external_entity" -> {
            val ref = follow.externalRef?.trim()?.takeIf { it.isNotEmpty() } ?: return null
            InboxFollowTarget.ExternalEntity(ref = ref, label = who ?: ref)
        }
        else -> null
    }
}

/**
 * True when an open item is actively rendering a waiting-on-task line (so list rows avoid repeating
 * the primary confirmed linked task's `status_line`).
 */
fun showsWaitingOnTask(
    isDone: Boolean,
    now: String?,
    hasSuggestion: Boolean,
    handlingState: String?,
    follow: InboxFollow?,
    linkedTasks: List<InboxLinkedTask>,
): Boolean = isInboxItemWaiting(isDone, now, hasSuggestion, handlingState) &&
    resolveInboxFollowTarget(follow, linkedTasks) is InboxFollowTarget.Task

/** Suggested (classifier/unconfirmed) task links; entity links are always confirmed. */
fun isSuggestedTaskLink(task: InboxLinkedTask): Boolean =
    task.via != "entity" && task.linkState == "suggested"

/**
 * Confirmed task links: entity links, explicit `"confirmed"`, or omitted/blank `link_state` from N-1 hubs.
 * Unknown future `link_state` values are excluded so they are never treated as confirmed progress.
 */
fun isConfirmedTaskLink(task: InboxLinkedTask): Boolean =
    task.via == "entity" || task.linkState.isBlank() || task.linkState == "confirmed"

private fun taskPhaseTerminalRank(phase: String): Int =
    if (phase == "done" || phase == "cancelled") 0 else 1

private fun taskProgressUrgencyRank(progressState: String?): Int = when (progressState) {
    "waiting_on_you" -> 4
    "stuck" -> 3
    "done_for_review" -> 2
    "working" -> 1
    else -> 0
}

private fun taskProgressAtMillis(progressAt: String?): Long =
    parseTime(progressAt)?.toEpochMilli() ?: Long.MIN_VALUE

/**
 * Selects the single primary confirmed linked task with a non-blank `status_line` using the 5-tier
 * deterministic tie-break shared with Web PR 3-B and HarmonyOS PR 3-D3:
 * 1. Non-terminal phase (`phase != "done" && phase != "cancelled"`) > terminal phase
 * 2. `progress_state` urgency (`waiting_on_you > stuck > done_for_review > working > other`)
 * 3. `following == true` > `false`
 * 4. Newer `progress_at` timestamp > older / absent
 * 5. Original input order (stable tie-break)
 */
fun primaryConfirmedTaskProgress(linkedTasks: List<InboxLinkedTask>): InboxLinkedTask? {
    var best: InboxLinkedTask? = null
    for (candidate in linkedTasks) {
        if (!isConfirmedTaskLink(candidate)) continue
        if (candidate.statusLine?.trim().isNullOrEmpty()) continue
        if (best == null || isHigherProgressPriority(candidate, best)) {
            best = candidate
        }
    }
    return best
}

private fun isHigherProgressPriority(candidate: InboxLinkedTask, current: InboxLinkedTask): Boolean {
    val phaseDiff = taskPhaseTerminalRank(candidate.phase) - taskPhaseTerminalRank(current.phase)
    if (phaseDiff != 0) return phaseDiff > 0

    val urgencyDiff = taskProgressUrgencyRank(candidate.progressState) - taskProgressUrgencyRank(current.progressState)
    if (urgencyDiff != 0) return urgencyDiff > 0

    val followingDiff = (if (candidate.following) 1 else 0) - (if (current.following) 1 else 0)
    if (followingDiff != 0) return followingDiff > 0

    val timeDiff = taskProgressAtMillis(candidate.progressAt).compareTo(taskProgressAtMillis(current.progressAt))
    if (timeDiff != 0) return timeDiff > 0

    // Preserve original input order on exact ties.
    return false
}

/** Validated deep-link target for a linked task's Leader session. */
data class LeaderSessionTarget(val machineId: String, val sessionId: String)

private fun isValidRouteSegment(value: String): Boolean =
    value.isNotEmpty() &&
        value != "." &&
        value != ".." &&
        value.none { ch -> ch.code <= 0x1F || ch.code == 0x7F }

/**
 * Validates and extracts a Leader session deep-link target from [task].
 * Both `leader_machine_id` and `leader_session_id` must be non-blank, not `.`/`..`, and free of ASCII control chars.
 */
fun resolveLeaderSessionTarget(task: InboxLinkedTask): LeaderSessionTarget? {
    val machineId = task.leaderMachineId?.trim().orEmpty()
    val sessionId = task.leaderSessionId?.trim().orEmpty()
    if (!isValidRouteSegment(machineId) || !isValidRouteSegment(sessionId)) return null
    return LeaderSessionTarget(machineId = machineId, sessionId = sessionId)
}

/**
 * Resolves whether the target manager (or hub when no roster entry matches) explicitly advertises `tasks_inbox_v1`.
 * Aligned with Web `supportsTasksInbox`: when the roster lists the target manager, it must be online and advertise
 * `tasks_inbox_v1 == true`.
 */
fun supportsTasksInbox(
    features: Set<String>,
    roster: ManagerRoster?,
    manager: String?,
): Boolean {
    val targetId = manager?.trim()?.takeIf { it.isNotEmpty() } ?: roster?.defaultManagerId
    val entry = targetId?.let { id -> roster?.manager(id) }
    return if (entry != null) {
        entry.online && entry.tasksInboxV1 == true
    } else {
        CAPABILITY_TASKS_INBOX in features
    }
}

/**
 * Fail-closed governance gate: requires explicit `tasks_inbox_v1` capability, verified `viewerRole == "full"`,
 * and a non-read-only session.
 */
fun canGovernInboxTaskLinks(
    tasksInboxAvailable: Boolean,
    viewerRole: String?,
    readOnly: Boolean = false,
): Boolean = tasksInboxAvailable && !readOnly && viewerRole == "full"

/** Per-link governance action availability. */
data class InboxTaskLinkGovernance(
    val canConfirm: Boolean = false,
    val canDismiss: Boolean = false,
    val canUnlink: Boolean = false,
    val canStopFollowing: Boolean = false,
    val canRebind: Boolean = false,
) {
    val hasAnyAction: Boolean
        get() = canConfirm || canDismiss || canUnlink || canStopFollowing || canRebind
}

/**
 * Computes allowed governance mutations for one linked task.
 * An entity link (`via == "entity"`) without a non-blank `binding_id` permits neither unlink nor stop-following.
 */
fun inboxTaskLinkGovernance(task: InboxLinkedTask, canGovern: Boolean): InboxTaskLinkGovernance {
    if (!canGovern || task.id.isBlank()) return InboxTaskLinkGovernance()
    val isEntity = task.via == "entity"
    val hasBindingId = !task.bindingId.isNullOrBlank()
    val suggested = isSuggestedTaskLink(task)
    val confirmed = isConfirmedTaskLink(task)
    return InboxTaskLinkGovernance(
        canConfirm = suggested,
        canDismiss = suggested,
        canUnlink = !isEntity && confirmed,
        canStopFollowing = isEntity && hasBindingId,
        canRebind = !isEntity && (confirmed || suggested),
    )
}
