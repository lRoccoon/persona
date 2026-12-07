package persona.feature.agents

import android.text.format.DateFormat
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextOverflow
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.util.Locale
import android.content.Context
import persona.core.contracts.DirectionTree
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.api.CurrentAssistant
import persona.core.contracts.generated.TodoBoardProjection
import persona.core.contracts.generated.TodoBoardSectionKey
import persona.core.designsystem.JAssistantOffline
import persona.core.designsystem.offline
import persona.core.designsystem.JSearchField
import persona.core.domain.tasks.TasksStore
import persona.core.domain.tasks.TodoViewProjection
import persona.core.designsystem.ContentTokens
import persona.core.designsystem.JCard
import persona.core.designsystem.JChip
import persona.core.designsystem.JDialog
import persona.core.designsystem.JEmptyState
import persona.core.designsystem.JIcon
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JStatusDot
import persona.core.designsystem.JTag
import persona.core.designsystem.JTextButton
import persona.core.designsystem.JTextField
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.Tone
import persona.core.designsystem.icons.PersonaIcons

@Composable
internal fun TodoBoardSectionKey.boardLabel(): String = stringResource(
    when (this) {
        TodoBoardSectionKey.NeedsYou -> R.string.agents_todo_board_section_needs_you
        TodoBoardSectionKey.CanWait -> R.string.agents_todo_board_section_can_wait
        TodoBoardSectionKey.InProgress -> R.string.agents_todo_board_section_in_progress
        TodoBoardSectionKey.PendingReview -> R.string.agents_todo_board_section_pending_review
        TodoBoardSectionKey.Waiting -> R.string.agents_todo_board_section_waiting
        TodoBoardSectionKey.Todo -> R.string.agents_todo_board_section_todo
        TodoBoardSectionKey.Someday -> R.string.agents_todo_board_section_someday
        TodoBoardSectionKey.Done -> R.string.agents_todo_board_section_done
        TodoBoardSectionKey.Cancelled -> R.string.agents_todo_board_section_cancelled
        is TodoBoardSectionKey.Unknown -> R.string.agents_todo_board_section_todo
    },
)

private fun TodoBoardSectionKey.boardStatus(): Status = when (this) {
    TodoBoardSectionKey.NeedsYou -> Status.NeedsYou
    TodoBoardSectionKey.InProgress -> Status.Working
    TodoBoardSectionKey.PendingReview -> Status.Unread
    TodoBoardSectionKey.Waiting, TodoBoardSectionKey.CanWait -> Status.Waiting
    TodoBoardSectionKey.Done -> Status.Idle
    TodoBoardSectionKey.Cancelled, TodoBoardSectionKey.Someday, TodoBoardSectionKey.Todo -> Status.Idle
    is TodoBoardSectionKey.Unknown -> Status.Idle
}

private fun TodoBoardRowTone.toDesignTone(): Tone = when (this) {
    TodoBoardRowTone.Attention -> Tone.Caution
    TodoBoardRowTone.Accent -> Tone.Positive
    TodoBoardRowTone.Success -> Tone.Positive
    TodoBoardRowTone.Warning -> Tone.Caution
    TodoBoardRowTone.Danger -> Tone.Danger
    TodoBoardRowTone.Muted -> Tone.Neutral
}

@Composable
internal fun TodoBoardGrouping.boardTitle(): String = stringResource(
    when (this) {
        TodoBoardGrouping.Status -> R.string.agents_todo_board_group_status
        TodoBoardGrouping.Project -> R.string.agents_todo_board_group_project
        TodoBoardGrouping.Direction -> R.string.agents_todo_board_group_direction
    },
)

@Composable
internal fun TodoBoardControlsBar(
    grouping: TodoBoardGrouping,
    onGrouping: (TodoBoardGrouping) -> Unit,
    staleHours: Double,
    onEditStaleHours: () -> Unit,
    showClosed: Boolean,
    onShowClosed: (Boolean) -> Unit,
    modifier: Modifier = Modifier,
) {
    Row(
        modifier = modifier
            .fillMaxWidth()
            .horizontalScroll(rememberScrollState())
            .testTag("todo-board-grouping"),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        for (option in TodoBoardGrouping.entries) {
            JChip(
                text = option.boardTitle(),
                selected = grouping == option,
                onClick = { onGrouping(option) },
                role = Role.RadioButton,
                modifier = Modifier.testTag("todo-board-grouping-${option.key}"),
            )
        }
        JChip(
            text = stringResource(R.string.agents_todo_board_stale_chip, formatBoardHours(staleHours)),
            selected = staleHours != DEFAULT_BOARD_STALE_HOURS,
            icon = PersonaIcons.time,
            onClick = onEditStaleHours,
            role = Role.Button,
            modifier = Modifier.testTag("todo-board-stale-hours"),
        )
        if (grouping == TodoBoardGrouping.Status) {
            JChip(
                text = stringResource(R.string.agents_todo_board_show_closed),
                selected = showClosed,
                onClick = { onShowClosed(!showClosed) },
                modifier = Modifier.testTag("todo-board-show-closed"),
            )
        }
    }


}

@Composable
private fun TodoBoardStaleHoursDialog(
    initialHours: Double,
    onDismiss: () -> Unit,
    onApply: (Double) -> Unit,
) {
    var draft by remember(initialHours) { mutableStateOf(formatBoardHours(initialHours)) }
    val parsed = parseBoardStaleHours(draft)
    val invalid = parsed == null
    JDialog(
        onDismiss = onDismiss,
        title = stringResource(R.string.agents_todo_board_stale_hours_title),
        text = stringResource(R.string.agents_todo_board_stale_hours_hint),
        confirm = stringResource(R.string.agents_todo_board_apply) to {
            if (parsed != null) onApply(parsed)
        },
        dismiss = stringResource(R.string.agents_todo_board_cancel) to onDismiss,
        confirmEnabled = !invalid,
    ) {
        JTextField(
            value = draft,
            onValueChange = { draft = it },
            singleLine = true,
            isError = invalid,
            supportingText = if (invalid) stringResource(R.string.agents_todo_board_invalid_hours) else null,
            keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Decimal),
            modifier = Modifier.fillMaxWidth().testTag("todo-board-stale-hours-input"),
        )
    }
}

@Composable
internal fun TodoBoardContent(
    snapshot: TodoBoardSnapshot,
    grouping: TodoBoardGrouping,
    onGrouping: (TodoBoardGrouping) -> Unit,
    staleHours: Double,
    onEditStaleHours: () -> Unit,
    showClosed: Boolean,
    onShowClosed: (Boolean) -> Unit,
    canWrite: Boolean,
    now: Instant,
    zone: ZoneId,
    onOpenTodo: (String) -> Unit,
    onDone: (Todo, Boolean) -> Unit,
    onSeen: (Todo, Long, Boolean) -> Unit,
    modifier: Modifier = Modifier,
    history: TodoHistoryControls? = null,
) {
    val locale = LocalConfiguration.current.locales[0]
    Column(
        modifier = modifier.fillMaxWidth().testTag("todos-board"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.m),
    ) {
        TodoBoardControlsBar(
            grouping = grouping,
            onGrouping = onGrouping,
            staleHours = staleHours,
            onEditStaleHours = onEditStaleHours,
            showClosed = showClosed,
            onShowClosed = onShowClosed,
            modifier = Modifier.padding(horizontal = Tokens.Space.l),
        )
        when (grouping) {
            TodoBoardGrouping.Status -> {
                if (showClosed && history != null) {
                    TodoHistoryAction(history, Modifier.padding(horizontal = Tokens.Space.l).testTag("todo-history-board"))
                }
                TodoBoardStatusKanban(
                    columns = snapshot.statusColumns,
                    canWrite = canWrite,
                    now = now,
                    zone = zone,
                    locale = locale,
                    onOpenTodo = onOpenTodo,
                    onDone = onDone,
                    onSeen = onSeen,
                )
            }
            TodoBoardGrouping.Project, TodoBoardGrouping.Direction -> {
                val groups = if (grouping == TodoBoardGrouping.Direction) snapshot.directionGroups else snapshot.projectGroups
                TodoBoardGroupedList(
                    grouping = grouping,
                    groups = groups,
                    canWrite = canWrite,
                    now = now,
                    zone = zone,
                    locale = locale,
                    onOpenTodo = onOpenTodo,
                    onDone = onDone,
                    onSeen = onSeen,
                )
            }
        }
    }
}

@Composable
private fun TodoBoardStatusKanban(
    columns: List<TodoBoardStatusColumn>,
    canWrite: Boolean,
    now: Instant,
    zone: ZoneId,
    locale: Locale,
    onOpenTodo: (String) -> Unit,
    onDone: (Todo, Boolean) -> Unit,
    onSeen: (Todo, Long, Boolean) -> Unit,
) {
    LazyRow(
        modifier = Modifier.fillMaxWidth().testTag("todo-board-kanban"),
        contentPadding = PaddingValues(horizontal = Tokens.Space.l, vertical = Tokens.Space.xs),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.m),
    ) {
        items(columns, key = { it.key.raw }) { column ->
            TodoBoardStatusColumnCard(
                column = column,
                canWrite = canWrite,
                now = now,
                zone = zone,
                locale = locale,
                onOpenTodo = onOpenTodo,
                onDone = onDone,
                onSeen = onSeen,
            )
        }
    }
}

@Composable
private fun TodoBoardStatusColumnCard(
    column: TodoBoardStatusColumn,
    canWrite: Boolean,
    now: Instant,
    zone: ZoneId,
    locale: Locale,
    onOpenTodo: (String) -> Unit,
    onDone: (Todo, Boolean) -> Unit,
    onSeen: (Todo, Long, Boolean) -> Unit,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    JCard(
        modifier = Modifier
            .width(Tokens.Size.box280)
            .testTag("todo-board-column-${column.key.raw}"),
    ) {
        Column(
            modifier = Modifier.fillMaxWidth().padding(Tokens.Space.m),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                JStatusDot(status = column.key.boardStatus(), breathes = false)
                Text(
                    text = column.key.boardLabel(),
                    style = type.headline,
                    color = palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                JTag(
                    text = column.totalCount.toString(),
                    tone = Tone.Neutral,
                    modifier = Modifier.testTag("todo-board-column-count-${column.key.raw}"),
                )
            }
            HorizontalDivider(color = palette.line)
            if (column.cards.isEmpty()) {
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(vertical = Tokens.Space.l)
                        .testTag("todo-board-column-empty-${column.key.raw}"),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = stringResource(R.string.agents_todo_board_column_empty),
                        style = type.caption,
                        color = palette.ink3,
                    )
                }
            } else {
                Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                    for (card in column.cards) {
                        TodoBoardItemCard(
                            card = card,
                            showStatusCue = false,
                            showDirectionTag = true,
                            canWrite = canWrite,
                            now = now,
                            zone = zone,
                            locale = locale,
                            onOpenTodo = onOpenTodo,
                            onDone = onDone,
                            onSeen = onSeen,
                            compact = true,
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun TodoBoardGroupedList(
    grouping: TodoBoardGrouping,
    groups: List<TodoBoardGroup>,
    canWrite: Boolean,
    now: Instant,
    zone: ZoneId,
    locale: Locale,
    onOpenTodo: (String) -> Unit,
    onDone: (Todo, Boolean) -> Unit,
    onSeen: (Todo, Long, Boolean) -> Unit,
) {
    if (groups.isEmpty()) {
        JEmptyState(
            title = stringResource(R.string.agents_todo_board_empty),
            description = stringResource(R.string.agents_todo_board_empty_hint),
            icon = PersonaIcons.todo,
            modifier = Modifier.padding(horizontal = Tokens.Space.l).testTag("todo-board-empty"),
        )
        return
    }
    Column(
        modifier = Modifier.fillMaxWidth().padding(horizontal = Tokens.Space.l),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.m),
    ) {
        for (group in groups) {
            TodoBoardGroupSection(
                grouping = grouping,
                group = group,
                canWrite = canWrite,
                now = now,
                zone = zone,
                locale = locale,
                onOpenTodo = onOpenTodo,
                onDone = onDone,
                onSeen = onSeen,
            )
        }
    }
}

@Composable
private fun TodoBoardGroupSection(
    grouping: TodoBoardGrouping,
    group: TodoBoardGroup,
    canWrite: Boolean,
    now: Instant,
    zone: ZoneId,
    locale: Locale,
    onOpenTodo: (String) -> Unit,
    onDone: (Todo, Boolean) -> Unit,
    onSeen: (Todo, Long, Boolean) -> Unit,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val icon = when {
        grouping == TodoBoardGrouping.Direction && group.isFallback -> PersonaIcons.inbox
        grouping == TodoBoardGrouping.Direction -> PersonaIcons.goal
        else -> PersonaIcons.folder
    }
    JCard(
        modifier = Modifier
            .fillMaxWidth()
            .testTag("todo-board-group-${group.key.ifEmpty { "none" }}"),
    ) {
        Column(modifier = Modifier.fillMaxWidth()) {
            Column(
                modifier = Modifier.fillMaxWidth().padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
            ) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    JIcon(icon, contentDescription = null, size = Tokens.Space.l, tint = palette.ink3)
                    Text(
                        text = group.name,
                        style = type.headline,
                        color = palette.ink,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                Row(
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text(
                        text = stringResource(R.string.agents_todo_board_open_count, group.openCount),
                        style = type.label,
                        color = palette.ink3,
                    )
                    Text(
                        text = stringResource(R.string.agents_todo_board_waiting_count, group.waitingCount),
                        style = type.label,
                        color = if (group.waitingCount > 0) palette.cautionText else palette.ink3,
                    )
                    Text(
                        text = stringResource(R.string.agents_todo_board_stale_count, group.staleCount),
                        style = type.label,
                        color = if (group.staleCount > 0) palette.cautionText else palette.ink3,
                    )
                }
            }
            HorizontalDivider(color = palette.line)
            group.cards.forEachIndexed { index, card ->
                if (index > 0) HorizontalDivider(color = palette.line)
                TodoBoardItemCard(
                    card = card,
                    showStatusCue = true,
                    showDirectionTag = grouping != TodoBoardGrouping.Direction || card.directionId != group.key,
                    canWrite = canWrite,
                    now = now,
                    zone = zone,
                    locale = locale,
                    onOpenTodo = onOpenTodo,
                    onDone = onDone,
                    onSeen = onSeen,
                    compact = false,
                )
            }
        }
    }
}

@Composable
private fun TodoBoardItemCard(
    card: TodoBoardCardModel,
    showStatusCue: Boolean,
    showDirectionTag: Boolean,
    canWrite: Boolean,
    now: Instant,
    zone: ZoneId,
    locale: Locale,
    onOpenTodo: (String) -> Unit,
    onDone: (Todo, Boolean) -> Unit,
    onSeen: (Todo, Long, Boolean) -> Unit,
    compact: Boolean,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val containerModifier = if (compact) {
        Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(Tokens.Radius.control))
            .background(palette.sunken)
            .clickable { onOpenTodo(card.todo.id) }
            .padding(Tokens.Space.s)
            .testTag("todo-board-card-${card.todo.id}")
    } else {
        Modifier
            .fillMaxWidth()
            .clickable { onOpenTodo(card.todo.id) }
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s)
            .testTag("todo-board-card-${card.todo.id}")
    }

    Column(
        modifier = containerModifier,
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.Top,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Text(
                text = card.todo.title.ifBlank { card.todo.id },
                style = type.headline,
                color = palette.ink,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (canWrite) {
                val isDone = card.todo.isDone
                JIconButton(
                    icon = if (isDone) PersonaIcons.success else PersonaIcons.done,
                    contentDescription = stringResource(
                        if (isDone) R.string.agents_todo_board_quick_reopen else R.string.agents_todo_board_quick_done,
                    ),
                    onClick = { onDone(card.todo, !isDone) },
                    tint = if (isDone) palette.positive else palette.ink3,
                    modifier = Modifier.size(Tokens.Space.xl).testTag("todo-board-quick-done-${card.todo.id}"),
                )
            }
        }

        // Metadata badges row: status cue, waiting, stale, child summary, direction
        val hasBadges = card.waiting || card.stale || showStatusCue || card.childSummary != null || (showDirectionTag && !card.directionLabel.isNullOrBlank())
        if (hasBadges) {
            Row(
                modifier = Modifier.fillMaxWidth().horizontalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                if (card.waiting) {
                    JTag(
                        text = stringResource(R.string.agents_todo_board_section_needs_you),
                        tone = Tone.Caution,
                        modifier = Modifier.testTag("todo-board-waiting-${card.todo.id}"),
                    )
                } else if (showStatusCue) {
                    JTag(
                        text = card.sectionKey.boardLabel(),
                        tone = card.tone.toDesignTone(),
                        modifier = Modifier.testTag("todo-board-status-${card.todo.id}"),
                    )
                }
                if (card.stale) {
                    JTag(
                        text = stringResource(R.string.agents_todo_board_stale),
                        tone = Tone.Caution,
                        modifier = Modifier.testTag("todo-board-stale-${card.todo.id}"),
                    )
                }
                card.childSummary?.let { summary ->
                    val parts = buildList {
                        add(stringResource(R.string.agents_todo_board_goal_progress, summary.done, summary.total))
                        if (summary.working > 0) add(stringResource(R.string.agents_todo_board_goal_working, summary.working))
                        if (summary.needsYou > 0) add(stringResource(R.string.agents_todo_board_goal_blocked, summary.needsYou))
                    }
                    JTag(
                        text = parts.joinToString(" · "),
                        tone = if (summary.needsYou > 0) Tone.Caution else Tone.Neutral,
                        modifier = Modifier.testTag("todo-board-child-summary-${card.todo.id}"),
                    )
                }
                if (showDirectionTag && !card.directionLabel.isNullOrBlank()) {
                    JTag(
                        text = card.directionLabel,
                        tone = Tone.Neutral,
                        modifier = Modifier.testTag("todo-board-direction-${card.todo.id}"),
                    )
                }
            }
        }

        // Parent goal hint
        card.parentGoal?.let { parent ->
            val parentModifier = if (parent.loaded) {
                Modifier
                    .clickable { onOpenTodo(parent.id) }
                    .testTag("todo-board-parent-${card.todo.id}")
            } else {
                Modifier.testTag("todo-board-parent-${card.todo.id}")
            }
            Row(
                modifier = parentModifier,
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
            ) {
                JIcon(PersonaIcons.space, contentDescription = null, size = Tokens.Space.m, tint = if (parent.loaded) palette.accent else palette.ink3)
                Text(
                    text = stringResource(R.string.agents_todo_board_parent_hint, parent.title),
                    style = type.label,
                    color = if (parent.loaded) palette.accent else palette.ink3,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }

        // Responsible + progress timestamp
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            Text(
                text = card.responsible ?: stringResource(R.string.agents_todo_board_unassigned),
                style = type.label,
                color = palette.ink2,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f, fill = false).testTag("todo-board-responsible-${card.todo.id}"),
            )
            card.progress?.at?.let { at ->
                Text(
                    text = formatBoardTimestamp(at, zone, locale),
                    style = type.label,
                    color = palette.ink3,
                    maxLines = 1,
                )
            }
        }

        // Latest progress one-liner
        Text(
            text = card.progress?.text ?: stringResource(R.string.agents_todo_board_no_progress),
            style = type.caption,
            color = palette.ink3,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.testTag("todo-board-progress-${card.todo.id}"),
        )

        if (canWrite && card.canAcknowledge) {
            Row(modifier = Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.End) {
                JTextButton(
                    text = stringResource(R.string.agents_todo_board_quick_got_it),
                    onClick = { onSeen(card.todo, now.toEpochMilli(), card.todo.view != null) },
                    modifier = Modifier.testTag("todo-board-got-it-${card.todo.id}"),
                )
            }
        }
    }
}

private fun formatBoardTimestamp(instant: Instant, zone: ZoneId, locale: Locale): String {
    val pattern = DateFormat.getBestDateTimePattern(locale, "MMMdHHmm")
    return DateTimeFormatter.ofPattern(pattern, locale).format(instant.atZone(zone))
}


internal class TodoBoardController(
    private val prefs: TodoBoardPrefs,
) {
    var grouping by mutableStateOf(prefs.grouping)
        private set
    var staleHours by mutableStateOf(prefs.staleHours)
        private set
    var showClosed by mutableStateOf(prefs.showClosed)
        private set
    var serverBoard by mutableStateOf<TodoBoardProjection?>(null)
        internal set
    var editingStaleHours by mutableStateOf(false)
        private set

    fun openStaleHoursEditor() {
        editingStaleHours = true
    }

    fun closeStaleHoursEditor() {
        editingStaleHours = false
    }

    fun selectGrouping(next: TodoBoardGrouping) {
        grouping = next
        prefs.grouping = next
    }

    fun updateStaleHours(next: Double) {
        staleHours = next
        prefs.staleHours = next
    }

    fun toggleShowClosed(next: Boolean) {
        showClosed = next
        prefs.showClosed = next
    }
}

@Composable
internal fun rememberTodoBoardController(
    context: Context,
    view: TodosView,
    tasks: TasksStore?,
    todoWindow: List<Todo>,
    requestManager: String?,
    shownManagerId: String?,
): TodoBoardController {
    val controller = remember(context, tasks, shownManagerId) { TodoBoardController(TodoBoardPrefs(context)) }
    LaunchedEffect(view, tasks, todoWindow, requestManager, shownManagerId) {
        if (view != TodosView.Board || tasks == null) return@LaunchedEffect
        val read = tasks.readTodoBoard(requestManager)
        controller.serverBoard = resolveTodoBoardProjection(read, shownManagerId)
    }
    return controller
}

@Composable
internal fun TodoBoardScreenPane(
    controller: TodoBoardController,
    todos: List<Todo>,
    searched: List<Todo>,
    projection: TodoViewProjection,
    directions: DirectionTree?,
    sessionMap: Map<SessionKey, Session>,
    sessionLookup: (SessionKey) -> Session?,
    effectiveNow: Instant,
    zone: ZoneId,
    seenOn: Boolean,
    canWrite: Boolean,
    query: String,
    onQuery: (String) -> Unit,
    assistant: CurrentAssistant?,
    b1: TodoScreenB1Controllers,
    listState: LazyListState,
    padding: PaddingValues,
    viewBar: @Composable (Modifier) -> Unit,
    onOpenTodo: (String) -> Unit,
    onDone: (Todo, Boolean) -> Unit,
    onSeen: (Todo, Long, Boolean) -> Unit,
    history: TodoHistoryControls? = null,
) {
    val noProjectLabel = stringResource(R.string.agents_todo_board_no_project)
    val uncategorizedLabel = stringResource(R.string.agents_todo_board_uncategorized)
    val parentFallbackLabel = stringResource(R.string.agents_todo_board_parent_fallback)
    val boardSnapshot = remember(
        todos,
        searched,
        controller.serverBoard,
        projection,
        directions,
        sessionMap,
        effectiveNow,
        controller.staleHours,
        controller.showClosed,
        seenOn,
        noProjectLabel,
        uncategorizedLabel,
        parentFallbackLabel,
    ) {
        buildTodoBoardSnapshot(
            allTodos = todos,
            visibleTodos = searched,
            serverBoard = controller.serverBoard,
            projection = projection,
            directions = directions,
            sessionLookup = sessionLookup,
            now = effectiveNow,
            staleHours = controller.staleHours,
            showClosed = controller.showClosed,
            seenOn = seenOn,
            noProjectLabel = noProjectLabel,
            uncategorizedLabel = uncategorizedLabel,
            parentFallbackLabel = parentFallbackLabel,
        )
    }
    if (controller.editingStaleHours) {
        TodoBoardStaleHoursDialog(
            initialHours = controller.staleHours,
            onDismiss = controller::closeStaleHoursEditor,
            onApply = { next ->
                controller.updateStaleHours(next)
                controller.closeStaleHoursEditor()
            },
        )
    }
    LazyColumn(
        Modifier.fillMaxSize(),
        state = listState,
        contentPadding = PaddingValues(
            top = padding.calculateTopPadding() + Tokens.Space.s,
            bottom = padding.calculateBottomPadding() + Tokens.Space.l,
        ),
        verticalArrangement = Arrangement.spacedBy(ContentTokens.rowGap),
    ) {
        item(key = "view") { viewBar(Modifier.padding(horizontal = Tokens.Space.l)) }
        item(key = "search") {
            JSearchField(
                query,
                onQuery,
                placeholder = stringResource(R.string.agents_todos_search),
                modifier = Modifier.padding(horizontal = Tokens.Space.l),
            )
        }
        if (b1.decisionQueue.enabled && b1.pendingDecisions.isNotEmpty()) {
            item(key = "decision-queue-trigger") {
                Box(Modifier.padding(horizontal = Tokens.Space.l)) {
                    TodoDecisionQueueTrigger(
                        count = b1.pendingDecisions.size,
                        onOpen = { b1.decisionQueue.openQueue() },
                    )
                }
            }
        }
        if (assistant?.offline != null && todos.isEmpty()) {
            item(key = "offline") {
                Box(Modifier.padding(horizontal = Tokens.Space.l)) {
                    JAssistantOffline(assistant)
                }
            }
        } else {
            item(key = "board") {
                TodoBoardContent(
                    snapshot = boardSnapshot,
                    grouping = controller.grouping,
                    onGrouping = controller::selectGrouping,
                    staleHours = controller.staleHours,
                    onEditStaleHours = controller::openStaleHoursEditor,
                    showClosed = controller.showClosed,
                    onShowClosed = { showClosed ->
                        controller.toggleShowClosed(showClosed)
                        if (showClosed) history?.loadOnOpen()
                    },
                    canWrite = canWrite,
                    now = effectiveNow,
                    zone = zone,
                    onOpenTodo = onOpenTodo,
                    onDone = onDone,
                    onSeen = onSeen,
                    history = history,
                )
            }
        }
    }
}
