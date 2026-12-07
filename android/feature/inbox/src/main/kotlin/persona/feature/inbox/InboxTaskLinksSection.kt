package persona.feature.inbox

import androidx.annotation.StringRes
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import persona.core.contracts.InboxLinkedTask
import persona.core.designsystem.*
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.inbox.InboxFollowTarget
import persona.core.domain.inbox.inboxTaskLinkGovernance
import persona.core.domain.inbox.isConfirmedTaskLink
import persona.core.domain.inbox.isSuggestedTaskLink
import persona.core.domain.inbox.resolveLeaderSessionTarget
import persona.core.inbox.InboxRecord
import persona.core.inbox.InboxTaskLinkKey
import persona.core.navigation.Navigator
import persona.core.navigation.TodoDetailRoute

/** Maps a linked task's rolling progress state / phase to the design system's semantic status token. */
internal fun taskProgressStatus(progressState: String?, phase: String): Status = when {
    progressState == "waiting_on_you" -> Status.NeedsYou
    progressState == "stuck" -> Status.Error
    progressState == "done_for_review" -> Status.Unread
    progressState == "working" -> Status.Working
    phase == "done" || phase == "cancelled" -> Status.Idle
    else -> Status.Idle
}

@StringRes
internal fun taskProgressLabelRes(progressState: String?, phase: String): Int? = when {
    progressState == "waiting_on_you" -> R.string.inbox_task_progress_waiting_on_you
    progressState == "stuck" -> R.string.inbox_task_progress_stuck
    progressState == "done_for_review" -> R.string.inbox_task_progress_done_for_review
    progressState == "working" -> R.string.inbox_task_progress_working
    phase == "done" -> R.string.inbox_task_phase_done
    phase == "cancelled" -> R.string.inbox_task_phase_cancelled
    else -> null
}

private enum class PendingTaskLinkAction { Confirm, Remove }

/**
 * Resolves the confirmed linked task matching an active waiting-on-task follow target.
 * Unconfirmed / `suggested` links (and unknown non-confirmed `link_state`s) are excluded so candidate
 * metadata (`status_line`, `progress_summary`, `leader_name`) never leaks into the waiting follow card.
 */
internal fun activeFollowConfirmedTask(
    record: InboxRecord,
    target: InboxFollowTarget.Task,
): InboxLinkedTask? = record.event.linkedTasks.firstOrNull {
    it.id == target.taskId && isConfirmedTaskLink(it)
}

/**
 * Displays the active structured follow waiting target (`task` or `external_entity`) on [InboxEventScreen].
 * Callers must gate this with [inboxActiveFollowTarget] so non-waiting or done items never render stale follow metadata.
 * When [stateLineShowsWaiting] is true, the `EventStateLine` above already displays the waiting/check_at/next copy,
 * so a task card focuses on the linked task entry (`status_line`, leader badge, Open task) without repeating the wait line.
 */
@Composable
internal fun InboxActiveFollowCard(
    record: InboxRecord,
    target: InboxFollowTarget,
    onOpenTask: (String) -> Unit,
    modifier: Modifier = Modifier,
    stateLineShowsWaiting: Boolean = false,
) {
    val res = LocalResources.current
    val clock = LocalInboxClock.current
    val zone = LocalInboxZone.current
    val follow = record.event.follow
    val linked = (target as? InboxFollowTarget.Task)?.let { taskTarget ->
        activeFollowConfirmedTask(record, taskTarget)
    }
    val headline = when (target) {
        is InboxFollowTarget.Task -> if (stateLineShowsWaiting) target.label
            else stringResource(R.string.inbox_now_waiting_task, target.label)
        is InboxFollowTarget.ExternalEntity -> stringResource(R.string.inbox_now_waiting_external, target.label)
    }
    val detail = if (target is InboxFollowTarget.Task && stateLineShowsWaiting) {
        linked?.statusLine?.trim()?.takeIf { it.isNotEmpty() }
            ?: linked?.progressSummary?.trim()?.takeIf { it.isNotEmpty() }
            ?: ""
    } else {
        val checkTime = follow?.checkAt?.let { inboxFollowTime(it, res, currentLocale, clock(), zone).takeIf(String::isNotBlank) }
        val next = follow?.next?.takeIf { it.isNotBlank() }
        buildString {
            checkTime?.let { append(res.getString(R.string.inbox_now_waiting_fallback_check, it).trimStart(' ', '·')) }
            next?.let {
                if (isNotEmpty()) append(res.getString(R.string.inbox_now_next, it))
                else append(it)
            }
        }
    }
    val leaderName = if (stateLineShowsWaiting) linked?.leaderName?.trim()?.takeIf { it.isNotEmpty() } else null
    JCard(
        modifier = modifier.fillMaxWidth(),
        onClick = if (target is InboxFollowTarget.Task) ({ onOpenTask(target.taskId) }) else null,
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            JIcon(PersonaIcons.time, null, size = Tokens.Space.l, tint = PersonaTheme.palette.working.text, decorative = true)
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                Text(
                    text = headline,
                    style = PersonaTheme.type.callout,
                    color = PersonaTheme.palette.ink,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
                if (detail.isNotBlank()) {
                    Text(
                        text = detail,
                        style = PersonaTheme.type.caption,
                        color = PersonaTheme.palette.ink3,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                if (leaderName != null) {
                    JTag(leaderName)
                }
            }
            if (target is InboxFollowTarget.Task) {
                JTextButton(
                    text = stringResource(R.string.inbox_task_open_task),
                    onClick = { onOpenTask(target.taskId) },
                )
            }
        }
    }
}

/**
 * Layered Confirmed & Suggested linked tasks for an inbox item detail page.
 * Governance buttons are strictly fail-closed behind [canGovern] (`tasks_inbox_v1` + `viewerRole == "full"` + not read-only)
 * and per-`(inboxId, taskId)` in-flight tracking.
 */
@Composable
internal fun InboxTaskLinksSection(
    record: InboxRecord,
    repository: InboxRepository,
    navigator: Navigator,
    canGovern: Boolean,
    actionScope: CoroutineScope,
    onError: (String?) -> Unit,
    onMutated: () -> Unit,
    isRouteActive: () -> Boolean,
    modifier: Modifier = Modifier,
) {
    val confirmed = record.event.linkedTasks.filter(::isConfirmedTaskLink)
    val suggested = record.event.linkedTasks.filter(::isSuggestedTaskLink)
    if (confirmed.isEmpty() && suggested.isEmpty()) return

    val inFlight by repository.taskLinkInFlight.collectAsStateWithLifecycle()
    var pendingActions by remember(record.item.id) { mutableStateOf<Map<String, PendingTaskLinkAction>>(emptyMap()) }
    val feedback = LocalAppFeedback.current
    val res = LocalResources.current

    fun runGovernance(task: InboxLinkedTask, confirm: Boolean) {
        val action = if (confirm) PendingTaskLinkAction.Confirm else PendingTaskLinkAction.Remove
        pendingActions = pendingActions + (task.id to action)
        onError(null)
        actionScope.launch {
            try {
                if (confirm) {
                    repository.confirmTaskLink(record.item.id, task)
                    if (isRouteActive()) {
                        feedback?.notice(
                            res.getString(R.string.inbox_task_confirmed_notice, task.title.ifBlank { task.id }),
                        )
                    }
                } else {
                    repository.unlinkTaskLink(record.item.id, task)
                }
                if (isRouteActive()) onError(null)
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: Exception) {
                if (isRouteActive()) {
                    val handled = feedback?.failure(error, operation = true) == true
                    val message = operationFeedback(error).text.resolve(res)
                    if (!handled || message.isNotBlank()) onError(message)
                }
            } finally {
                pendingActions = pendingActions - task.id
                if (isRouteActive()) onMutated()
            }
        }
    }

    Column(modifier = modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        if (confirmed.isNotEmpty()) {
            JSectionHeader(stringResource(R.string.inbox_linked_tasks_section), count = confirmed.size)
            confirmed.forEach { task ->
                val busy = InboxTaskLinkKey(record.item.id, task.id) in inFlight
                InboxLinkedTaskCard(
                    task = task,
                    suggested = false,
                    canGovern = canGovern,
                    busy = busy,
                    pendingAction = pendingActions[task.id],
                    onOpenTask = { navigator.navigate(TodoDetailRoute(task.id)) },
                    onOpenLeader = { machineId, sessionId ->
                        navigator.navigate(inboxConversationRoute(machineId, sessionId, record.item.id))
                    },
                    onConfirm = { runGovernance(task, confirm = true) },
                    onRemove = { runGovernance(task, confirm = false) },
                )
            }
        }
        if (suggested.isNotEmpty()) {
            JSectionHeader(stringResource(R.string.inbox_suggested_tasks_section), count = suggested.size)
            suggested.forEach { task ->
                val busy = InboxTaskLinkKey(record.item.id, task.id) in inFlight
                InboxLinkedTaskCard(
                    task = task,
                    suggested = true,
                    canGovern = canGovern,
                    busy = busy,
                    pendingAction = pendingActions[task.id],
                    onOpenTask = { navigator.navigate(TodoDetailRoute(task.id)) },
                    onOpenLeader = { machineId, sessionId ->
                        navigator.navigate(inboxConversationRoute(machineId, sessionId, record.item.id))
                    },
                    onConfirm = { runGovernance(task, confirm = true) },
                    onRemove = { runGovernance(task, confirm = false) },
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun InboxLinkedTaskCard(
    task: InboxLinkedTask,
    suggested: Boolean,
    canGovern: Boolean,
    busy: Boolean,
    pendingAction: PendingTaskLinkAction?,
    onOpenTask: () -> Unit,
    onOpenLeader: (machineId: String, sessionId: String) -> Unit,
    onConfirm: () -> Unit,
    onRemove: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val status = taskProgressStatus(task.progressState, task.phase)
    val progressLabelRes = taskProgressLabelRes(task.progressState, task.phase)
    val statusLine = task.statusLine?.trim()?.takeIf { it.isNotEmpty() }
        ?: task.progressSummary?.trim()?.takeIf { it.isNotEmpty() }
    val leaderTarget = resolveLeaderSessionTarget(task)
    val leaderName = task.leaderName?.trim()?.takeIf { it.isNotEmpty() }
    val gov = inboxTaskLinkGovernance(task, canGovern)

    val lineColor = when (status) {
        Status.Error -> palette.danger.text
        Status.NeedsYou -> palette.needsYou.text
        Status.Unread -> palette.done.text
        Status.Working -> palette.working.text
        else -> palette.ink2
    }

    JCard(
        modifier = Modifier.fillMaxWidth(),
        status = if (!suggested && status in setOf(Status.NeedsYou, Status.Error)) status else null,
        onClick = onOpenTask,
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Text(
                text = task.title.ifBlank { task.id },
                modifier = Modifier.weight(1f),
                style = PersonaTheme.type.headline,
                color = palette.ink,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            if (suggested) {
                JTag(stringResource(R.string.inbox_suggested_tasks_section))
            } else if (task.following) {
                JTag(stringResource(R.string.inbox_task_following))
            }
        }
        if (progressLabelRes != null) {
            Spacer(Modifier.padding(top = Tokens.Space.xs))
            JStateLabel(
                text = stringResource(progressLabelRes),
                status = status,
                problem = status == Status.Error,
            )
        }
        if (statusLine != null) {
            Spacer(Modifier.padding(top = Tokens.Space.xs))
            Text(
                text = statusLine,
                style = PersonaTheme.type.caption,
                color = lineColor,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
        if (leaderTarget != null || leaderName != null) {
            Spacer(Modifier.padding(top = Tokens.Space.xs))
            if (leaderTarget != null) {
                val label = leaderName ?: stringResource(R.string.inbox_task_leader_session)
                val spoken = leaderName?.let { stringResource(R.string.inbox_task_open_leader_session, it) }
                    ?: stringResource(R.string.inbox_task_leader_session)
                JChip(
                    text = label,
                    modifier = Modifier.semantics { contentDescription = spoken },
                    icon = PersonaIcons.conversation,
                    role = Role.Button,
                    onClick = { onOpenLeader(leaderTarget.machineId, leaderTarget.sessionId) },
                )
            } else if (leaderName != null) {
                JTag(leaderName)
            }
        }
        if (gov.canConfirm || gov.canDismiss || gov.canUnlink || gov.canStopFollowing) {
            Spacer(Modifier.padding(top = Tokens.Space.s))
            FlowRow(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                if (gov.canConfirm) {
                    JButton(
                        text = stringResource(R.string.inbox_task_confirm),
                        onClick = onConfirm,
                        kind = JButtonKind.Primary,
                        size = JButtonSize.Small,
                        enabled = !busy,
                        loading = busy && pendingAction == PendingTaskLinkAction.Confirm,
                    )
                }
                if (gov.canDismiss) {
                    JButton(
                        text = stringResource(R.string.inbox_task_dismiss),
                        onClick = onRemove,
                        kind = JButtonKind.Quiet,
                        size = JButtonSize.Small,
                        enabled = !busy,
                        loading = busy && pendingAction == PendingTaskLinkAction.Remove,
                    )
                }
                if (gov.canStopFollowing) {
                    JButton(
                        text = stringResource(R.string.inbox_task_stop_following),
                        onClick = onRemove,
                        kind = JButtonKind.Quiet,
                        size = JButtonSize.Small,
                        enabled = !busy,
                        loading = busy && (pendingAction == null || pendingAction == PendingTaskLinkAction.Remove),
                    )
                } else if (gov.canUnlink) {
                    JButton(
                        text = stringResource(R.string.inbox_task_unlink),
                        onClick = onRemove,
                        kind = JButtonKind.Quiet,
                        size = JButtonSize.Small,
                        enabled = !busy,
                        loading = busy && (pendingAction == null || pendingAction == PendingTaskLinkAction.Remove),
                    )
                }
            }
        }
    }
}
