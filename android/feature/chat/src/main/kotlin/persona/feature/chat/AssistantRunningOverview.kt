package persona.feature.chat

import android.content.Context
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.material3.Text
import androidx.compose.foundation.lazy.items
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.ProgressBarRangeInfo
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.progressBarRangeInfo
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoWait
import persona.core.designsystem.AssistantTrayMark
import persona.core.designsystem.AssistantTrayTone
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCollapsibleSectionHeader
import persona.core.designsystem.JDisclosureButton
import persona.core.designsystem.JDivider
import persona.core.designsystem.JIcon
import persona.core.designsystem.JLinearProgress
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JSegment
import persona.core.designsystem.JSegmented
import persona.core.designsystem.JSpinner
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import java.time.Instant
import persona.core.designsystem.assistantTrayColor
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.naturalWaitSummary
import persona.core.domain.tasks.RunningEntry
import persona.core.domain.tasks.OverviewItem
import persona.core.domain.tasks.OverviewStep
import persona.core.domain.tasks.OverviewSummary
import persona.core.domain.tasks.TodoRestStatus
import persona.core.domain.tasks.TriageStatus
import persona.core.domain.tasks.isExternalPr
import persona.core.domain.tasks.resolvedExternalWaitReason
import persona.core.domain.tasks.sanitizeSummaryText
import persona.core.domain.tasks.sanitizeWaitForSummary

internal fun Todo.isUndispatchedRunningTodo(status: TriageStatus): Boolean =
    status == TriageStatus.NotStarted && agents.isEmpty() && planId.isNullOrBlank() &&
        startError.isNullOrBlank() && orphaned == null && view?.reason != TodoReason.StepsProposed

internal enum class RunningTrayMode(val wire: String) {
    Overview("overview"),
    Details("details");

    companion object {
        fun fromWire(value: String?): RunningTrayMode =
            entries.firstOrNull { it.wire == value } ?: Details
    }
}

internal class RunningTrayModeStore(context: Context) {
    private val prefs = context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)

    fun read(): RunningTrayMode = RunningTrayMode.fromWire(prefs.getString(KEY_MODE, RunningTrayMode.Details.wire))

    fun write(mode: RunningTrayMode) {
        prefs.edit().putString(KEY_MODE, mode.wire).apply()
    }

    companion object {
        internal const val PREFS_NAME = "assistant_running_tray_mode"
        internal const val KEY_MODE = "mode"
    }
}

@Composable
internal fun rememberRunningTrayModeStore(): RunningTrayModeStore {
    val context = LocalContext.current.applicationContext
    return remember(context) { RunningTrayModeStore(context) }
}

@Composable
internal fun RunningModeToggleBar(
    mode: RunningTrayMode,
    onSelect: (RunningTrayMode) -> Unit,
    modifier: Modifier = Modifier,
) {
    val options = listOf(
        JSegment(stringResource(R.string.chat_tray_mode_overview)),
        JSegment(stringResource(R.string.chat_tray_mode_details)),
    )
    Row(
        modifier = modifier
            .fillMaxWidth()
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        JSegmented(
            options = options,
            selected = if (mode == RunningTrayMode.Overview) 0 else 1,
            onSelect = { index ->
                onSelect(if (index == 0) RunningTrayMode.Overview else RunningTrayMode.Details)
            },
            modifier = Modifier.testTag("assistant-running-mode-toggle"),
            compact = true,
        )
    }
}

@Composable
internal fun OverviewSummaryStrip(
    activeCount: Int,
    queuedCount: Int = 0,
    externalCount: Int = 0,
    modifier: Modifier = Modifier,
) {
    val parts = buildList {
        if (activeCount > 0) add(stringResource(R.string.chat_tray_overview_summary_active, activeCount))
        if (queuedCount > 0) add(stringResource(R.string.chat_tray_overview_summary_queued, queuedCount))
        if (externalCount > 0) add(stringResource(R.string.chat_tray_overview_summary_external, externalCount))
    }
    if (parts.isEmpty()) return
    val text = parts.joinToString(" · ")
    Text(
        text = text,
        modifier = modifier
            .fillMaxWidth()
            .testTag("assistant-overview-summary")
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xxs),
        style = PersonaTheme.type.caption.copy(fontWeight = FontWeight.Medium),
        color = PersonaTheme.palette.ink2,
        maxLines = 1,
        overflow = TextOverflow.Ellipsis,
    )
}

@Composable
internal fun OverviewItemCard(
    item: OverviewItem,
    expanded: Boolean,
    onToggle: () -> Unit,
    onOpenTask: (Todo) -> Unit,
    onOpenAgent: (SessionKey) -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val summaryText = formatOverviewSummary(item.summary)
    val singleNotStarted = !item.active && !item.queued && !item.passiveExternal && item.steps.singleOrNull()?.let { step ->
        step.todo.id == item.id && !step.waiting && step.restStatus == null &&
            step.todo.isUndispatchedRunningTodo(step.status)
    } == true
    Column(
        modifier = modifier
            .fillMaxWidth()
            .testTag("assistant-overview-item-${item.id}"),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .heightIn(min = Tokens.MinTouch.android)
                .clip(PersonaTheme.shapes.controlShape)
                .clickable(role = Role.Button, onClick = onToggle)
                .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            Box(Modifier.size(Tokens.Size.iconXS), contentAlignment = Alignment.Center) {
                when {
                    item.active -> JSpinner(Modifier.testTag("assistant-overview-spinner-${item.id}"))
                    item.queued || item.passiveExternal -> JIcon(
                        PersonaIcons.backgroundWaiting,
                        decorative = true,
                        size = Tokens.Size.markS,
                        tint = palette.ink3,
                    )
                    else -> AssistantTrayMark(AssistantTrayTone.Progress)
                }
            }
            Column(
                modifier = Modifier.weight(1f),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                ) {
                    Text(
                        text = item.title,
                        modifier = Modifier.weight(1f),
                        style = PersonaTheme.type.bodyStrong,
                        color = palette.ink,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    Text(
                        text = when {
                            item.queued && item.totalCount <= 1 -> stringResource(R.string.chat_tray_queued)
                            singleNotStarted -> stringResource(persona.core.designsystem.R.string.designsystem_core_todo_not_started)
                            else -> stringResource(R.string.chat_tray_overview_progress, item.doneCount, item.totalCount)
                        },
                        style = PersonaTheme.type.micro,
                        color = palette.ink3,
                        maxLines = 1,
                    )
                }
                val displaySummary = summaryText ?: if (item.queued && item.totalCount > 1) stringResource(R.string.chat_tray_queued) else null
                if (!displaySummary.isNullOrBlank()) {
                    Text(
                        text = displaySummary,
                        style = PersonaTheme.type.caption,
                        color = palette.ink2,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                JLinearProgress(
                    progress = item.ratio,
                    modifier = Modifier.semantics {
                        progressBarRangeInfo = ProgressBarRangeInfo(
                            current = item.doneCount.toFloat(),
                            range = 0f..item.totalCount.coerceAtLeast(1).toFloat(),
                        )
                    },
                    color = assistantTrayColor(AssistantTrayTone.Progress),
                )
            }
            JDisclosureButton(
                open = expanded,
                onToggle = onToggle,
                label = stringResource(R.string.chat_tray_overview_item_toggle),
                modifier = Modifier.testTag("assistant-overview-toggle-${item.id}"),
            )
        }
        if (expanded) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(start = Tokens.Space.l, end = Tokens.Space.m, bottom = Tokens.Space.xs),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
            ) {
                for (step in item.steps) {
                    OverviewStepRow(
                        step = step,
                        onOpenTask = { onOpenTask(step.todo) },
                        onOpenAgent = onOpenAgent,
                    )
                }
            }
        }
        JDivider(Modifier.padding(horizontal = Tokens.Space.m))
    }
}

@Composable
private fun OverviewStepRow(
    step: OverviewStep,
    onOpenTask: () -> Unit,
    onOpenAgent: (SessionKey) -> Unit,
) {
    val palette = PersonaTheme.palette
    val statusText = formatOverviewStepStatus(step)
    val agentDesc = stringResource(R.string.chat_tray_overview_open_agent_desc)
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .heightIn(min = Tokens.MinTouch.android)
            .clip(PersonaTheme.shapes.controlShape)
            .clickable(role = Role.Button, onClick = onOpenTask)
            .testTag("assistant-overview-step-${step.todo.id}")
            .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xs),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Box(Modifier.size(Tokens.Size.iconXS), contentAlignment = Alignment.Center) {
            when {
                step.done -> JIcon(PersonaIcons.done, decorative = true, size = Tokens.Size.markS, tint = palette.positive)
                step.activity != null || (step.status == TriageStatus.Working && !step.waiting) ->
                    JSpinner(Modifier.testTag("assistant-overview-step-spinner-${step.todo.id}"))
                step.queued || step.waiting || step.passiveExternal || step.todo.wait != null ||
                    step.todo.supervision?.state == "parked" || step.restStatus != null ->
                    JIcon(PersonaIcons.backgroundWaiting, decorative = true, size = Tokens.Size.markS, tint = palette.ink3)
                else -> AssistantTrayMark(AssistantTrayTone.Progress)
            }
        }
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        ) {
            Text(
                text = step.todo.title,
                style = PersonaTheme.type.callout,
                color = if (step.done) palette.ink3 else palette.ink,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            if (statusText.isNotBlank()) {
                Text(
                    text = statusText,
                    style = PersonaTheme.type.micro,
                    color = palette.ink3,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        val agentKey = step.agentKey
        if (agentKey != null) {
            Spacer(Modifier.width(Tokens.Space.xxs))
            JButton(
                text = stringResource(R.string.chat_tray_overview_open_agent),
                onClick = { onOpenAgent(agentKey) },
                modifier = Modifier
                    .testTag("assistant-overview-agent-${step.todo.id}")
                    .semantics { contentDescription = agentDesc },
                kind = JButtonKind.Secondary,
                size = JButtonSize.Small,
            )
        }
    }
}

@Composable
internal fun OverviewExternalGroupHeader(
    count: Int,
    expanded: Boolean,
    onToggle: () -> Unit,
    modifier: Modifier = Modifier,
) {
    JCollapsibleSectionHeader(
        title = stringResource(R.string.chat_tray_overview_external_group, count),
        open = expanded,
        onToggle = onToggle,
        modifier = modifier.testTag("assistant-overview-external-header"),
        toggleTestTag = "assistant-overview-external-toggle",
        iconTestTag = "assistant-overview-external-icon",
    )
}

@Composable
internal fun formatOverviewSummary(summary: OverviewSummary?): String? = when (summary) {
    null -> null
    is OverviewSummary.ActiveChild ->
        summary.text?.takeIf(String::isNotBlank) ?: summary.childTitle.takeIf(String::isNotBlank)
    is OverviewSummary.WaitingAfter ->
        stringResource(
            R.string.chat_tray_overview_after,
            summary.titles.joinToString(stringResource(R.string.chat_tasks_list_separator)),
        )
    is OverviewSummary.ExternalPr -> formatPrRestStatus(summary.status)
    is OverviewSummary.ExternalWait -> formatExternalWait(summary.wait, summary.reason)
    is OverviewSummary.NoteLine -> summary.text
}

@Composable
private fun formatExternalWait(wait: TodoWait?, reason: String?): String {
    val cleanReason = sanitizeSummaryText(reason)
    val cleanWait = wait?.let { w ->
        val sanitized = sanitizeWaitForSummary(w)
        if (sanitized.reason == null && cleanReason != null) sanitized.copy(reason = cleanReason) else sanitized
    }
    return when {
        cleanWait != null -> naturalWaitSummary(cleanWait, Instant.now())
        !cleanReason.isNullOrBlank() -> cleanReason
        else -> stringResource(R.string.chat_tray_overview_external_wait)
    }
}

@Composable
private fun formatPrRestStatus(status: TodoRestStatus): String = when (status) {
    TodoRestStatus.PrConflicts -> stringResource(R.string.chat_tray_overview_pr_conflicts)
    TodoRestStatus.PrChangesRequested -> stringResource(R.string.chat_tray_overview_pr_changes_requested)
    TodoRestStatus.PrChecksFailed -> stringResource(R.string.chat_tray_overview_pr_checks_failed)
    TodoRestStatus.PrInReview -> stringResource(R.string.chat_tray_overview_pr_in_review)
    TodoRestStatus.PrChecksPending -> stringResource(R.string.chat_tray_overview_pr_checks_pending)
    TodoRestStatus.PrWaitingMerge -> stringResource(R.string.chat_tray_overview_pr_waiting_merge)
    else -> stringResource(R.string.chat_tray_overview_external_wait)
}

@Composable
internal fun formatOverviewStepStatus(step: OverviewStep): String {
    val restStatus = step.restStatus
    return when {
        step.done -> stringResource(R.string.chat_tray_done)
        step.cancelled -> stringResource(R.string.chat_tray_cancelled)
        step.activity != null -> trayBackgroundLine(step.activity) ?: stringResource(R.string.chat_tray_working)
        step.supervisorHandling -> stringResource(R.string.chat_tray_supervisor_handling)
        step.supervisorReview -> stringResource(R.string.chat_tray_supervisor_review)
        step.status == TriageStatus.Working && !step.waiting -> stringResource(R.string.chat_tray_working)
        step.queued -> if (step.waitingOnTitles.isNotEmpty()) {
            stringResource(
                R.string.chat_tray_queued_after,
                step.waitingOnTitles.take(2).joinToString(stringResource(R.string.chat_tasks_list_separator)),
            )
        } else {
            stringResource(R.string.chat_tray_queued)
        }
        restStatus != null && restStatus.isExternalPr -> formatPrRestStatus(restStatus)
        step.passiveExternal || step.todo.wait != null || !step.externalWaitReason.isNullOrBlank() ||
            step.todo.supervision?.state == "parked" ->
            formatExternalWait(step.todo.wait, step.resolvedExternalWaitReason())
        step.waiting -> stringResource(R.string.chat_tray_waiting)
        restStatus == TodoRestStatus.ParkedMergeReview -> stringResource(R.string.chat_tray_overview_pr_in_review)
        restStatus == TodoRestStatus.Parked -> stringResource(R.string.chat_tray_overview_external_wait)
        step.todo.isUndispatchedRunningTodo(step.status) -> stringResource(persona.core.designsystem.R.string.designsystem_core_todo_not_started)
        else -> stringResource(R.string.chat_tray_in_progress)
    }
}

@androidx.compose.runtime.Stable
internal class RunningOverviewUiState(private val store: RunningTrayModeStore) {
    var mode by androidx.compose.runtime.mutableStateOf(store.read())
        private set
    var expandedIds by androidx.compose.runtime.mutableStateOf(emptySet<String>())
        private set
    var externalOpen by androidx.compose.runtime.mutableStateOf(false)
        private set
    var notStartedOpen by androidx.compose.runtime.mutableStateOf(false)
        private set

    fun selectMode(next: RunningTrayMode) {
        mode = next
        store.write(next)
    }

    fun toggleItem(id: String) {
        expandedIds = if (id in expandedIds) expandedIds - id else expandedIds + id
    }

    fun toggleExternal() {
        externalOpen = !externalOpen
    }

    fun toggleNotStarted() {
        notStartedOpen = !notStartedOpen
    }
}

@Composable
internal fun rememberRunningOverviewUiState(): RunningOverviewUiState {
    val store = rememberRunningTrayModeStore()
    return remember(store) { RunningOverviewUiState(store) }
}

internal fun androidx.compose.foundation.lazy.LazyListScope.runningOverviewItems(
    overview: persona.core.domain.tasks.RunningOverview,
    uiState: RunningOverviewUiState,
    host: AssistantTaskHost,
) {
    if (!overview.isEmpty) {
        item(key = "overview:summary") {
            OverviewSummaryStrip(
                activeCount = overview.activeCount,
                queuedCount = overview.queuedCount,
                externalCount = overview.externalCount,
            )
        }
    }
    items(
        items = overview.activeItems,
        key = { "overview:active:${it.id}" },
    ) { item ->
        OverviewItemCard(
            item = item,
            expanded = item.id in uiState.expandedIds,
            onToggle = { uiState.toggleItem(item.id) },
            onOpenTask = { openTask(host, it) },
            onOpenAgent = { host.onOpen(it) },
        )
    }
    if (overview.standaloneAgents.isNotEmpty()) {
        if (overview.activeItems.isNotEmpty()) {
            item(key = "overview:standalone-header") {
                JSectionHeader(stringResource(R.string.chat_tray_overview_standalone_agents))
            }
        }
        items(
            items = overview.standaloneAgents,
            key = { "overview:${it.key}" },
        ) { entry ->
            val agent = entry.session
            val detail = trayBackgroundLine(entry.activity)
                ?: agent.activity?.takeIf(String::isNotBlank)
                ?: agent.lastText.orEmpty()
            persona.core.designsystem.JRow(
                onClick = { host.onOpen(agent.key) },
                modifier = Modifier.testTag("assistant-agent-${agent.sessionId}"),
                trailing = {
                    Text(
                        text = stringResource(if (entry.waiting) R.string.chat_tray_waiting else R.string.chat_tray_working),
                        style = PersonaTheme.type.micro,
                        color = PersonaTheme.palette.ink3,
                        maxLines = 1,
                    )
                },
            ) {
                if (entry.waiting) {
                    JIcon(PersonaIcons.backgroundWaiting, decorative = true, size = Tokens.Size.markS, tint = PersonaTheme.palette.ink3)
                } else {
                    JSpinner(Modifier.testTag("assistant-work-spinner"))
                }
                Spacer(Modifier.width(Tokens.Space.s))
                Column(Modifier.weight(1f)) {
                    Text(
                        text = agent.displayTitle,
                        style = PersonaTheme.type.body,
                        color = PersonaTheme.palette.ink,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    if (detail.isNotBlank()) {
                        Text(
                            text = detail,
                            style = PersonaTheme.type.caption,
                            color = PersonaTheme.palette.ink2,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                }
            }
        }
    }
    if (overview.queuedItems.isNotEmpty()) {
        item(key = "overview:queued-header") {
            JSectionHeader(
                title = stringResource(R.string.chat_tray_overview_queued_group, overview.queuedItems.size),
                modifier = Modifier.testTag("assistant-overview-queued-header"),
            )
        }
        items(
            items = overview.queuedItems,
            key = { "overview:queued:${it.id}" },
        ) { item ->
            OverviewItemCard(
                item = item,
                expanded = item.id in uiState.expandedIds,
                onToggle = { uiState.toggleItem(item.id) },
                onOpenTask = { openTask(host, it) },
                onOpenAgent = { host.onOpen(it) },
            )
        }
    }
    if (overview.externalItems.isNotEmpty()) {
        item(key = "overview:external-header") {
            OverviewExternalGroupHeader(
                count = overview.externalItems.size,
                expanded = uiState.externalOpen,
                onToggle = { uiState.toggleExternal() },
            )
        }
        if (uiState.externalOpen) {
            items(
                items = overview.externalItems,
                key = { "overview:external:${it.id}" },
            ) { item ->
                OverviewItemCard(
                    item = item,
                    expanded = item.id in uiState.expandedIds,
                    onToggle = { uiState.toggleItem(item.id) },
                    onOpenTask = { openTask(host, it) },
                    onOpenAgent = { host.onOpen(it) },
                )
            }
        }
    }
    runningNotStartedItems(
        notStarted = overview.notStarted,
        expanded = uiState.notStartedOpen,
        onToggle = uiState::toggleNotStarted,
        host = host,
    )
}

internal fun androidx.compose.foundation.lazy.LazyListScope.runningNotStartedItems(
    notStarted: List<RunningEntry.Task>,
    expanded: Boolean,
    onToggle: () -> Unit,
    host: AssistantTaskHost,
) {
    if (notStarted.isEmpty()) return
    item(key = "running:not-started-header") {
        JCollapsibleSectionHeader(
            title = stringResource(R.string.chat_tray_not_started, notStarted.size),
            open = expanded,
            onToggle = onToggle,
            modifier = Modifier.testTag("assistant-running-not-started-header"),
            toggleTestTag = "assistant-running-not-started-toggle",
            iconTestTag = "assistant-running-not-started-icon",
        )
    }
    if (expanded) {
        items(
            items = notStarted,
            key = { "running:not-started:${it.key}" },
        ) { entry ->
            val palette = PersonaTheme.palette
            persona.core.designsystem.JRow(
                title = entry.todo.title,
                onClick = { openTask(host, entry.todo) },
                modifier = Modifier.testTag("assistant-not-started-${entry.todo.id}"),
                trailing = {
                    Text(
                        text = stringResource(persona.core.designsystem.R.string.designsystem_core_todo_not_started),
                        style = PersonaTheme.type.micro,
                        color = palette.ink3,
                        maxLines = 1,
                    )
                },
            )
        }
    }
}
