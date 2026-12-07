package persona.feature.agents

import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.toggleableState
import androidx.compose.ui.state.ToggleableState
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import java.time.Instant
import java.time.ZoneId
import kotlinx.coroutines.delay
import persona.core.contracts.AgentState
import persona.core.contracts.DirectionTree
import persona.core.contracts.Interaction
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.TodoState
import persona.core.contracts.generated.TodoLineKey
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.hasActiveStepView
import persona.core.designsystem.ContentTokens
import persona.core.designsystem.Haptic
import persona.core.designsystem.JCard
import persona.core.designsystem.rememberHaptics
import persona.core.designsystem.JDirectionCounts
import persona.core.designsystem.localizedTitle
import persona.core.designsystem.JIcon
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JStatusDot
import persona.core.designsystem.JSwipeActions
import persona.core.designsystem.JTag
import persona.core.designsystem.JTextButton
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.SwipeAction
import persona.core.designsystem.Tokens
import persona.core.designsystem.Tone
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.swipeActionSemantics
import persona.core.domain.modelShortName
import persona.core.domain.tasks.TasksStore
import persona.core.domain.tasks.TriageSection
import persona.core.domain.tasks.TodoListFilter
import persona.core.domain.tasks.TodoListSort
import persona.core.domain.tasks.TodoProjectedRow
import persona.core.domain.tasks.TodoViewProjection
import persona.core.domain.tasks.activeSubtaskStatus
import persona.core.domain.tasks.directionFoldKey
import persona.core.domain.tasks.hiddenNeedsYou
import persona.core.domain.tasks.hold
import persona.core.domain.tasks.restStatus
import persona.core.domain.tasks.seenCanFile
import persona.core.domain.tasks.sortedProjectedRows
import persona.core.domain.tasks.startsFolded
import persona.core.domain.tasks.supersededFailedStarts
import persona.core.domain.tasks.todoRows
import persona.core.domain.tasks.projectTodos
import persona.feature.chat.SessionModes

private const val NEXT_CHANGE_WAKE_CAP_MS = 3_600_000L

/** Bundled projection state held outside [TodosScreen] to keep its compose budget and DEX registers slim. */
internal data class TodoScreenProjectionState(
    val projection: TodoViewProjection,
    val activeParentIds: Set<String>,
    val hiddenWaiting: Int,
    val seenOn: Boolean,
    val effectiveNow: Instant,
)

@Composable
internal fun rememberTodoScreenProjection(
    todos: List<Todo>,
    searched: List<Todo>,
    filtered: List<Todo>,
    sessionMap: Map<SessionKey, Session>,
    sessionLookup: (SessionKey) -> Session?,
    pendingCards: Map<SessionKey, List<Interaction>>,
    restored: Map<String, Long>,
    listFilter: TodoListFilter,
    tasks: TasksStore?,
    now: Instant,
    zone: ZoneId,
): TodoScreenProjectionState {
    val hubFeatures = tasks?.features?.collectAsState()?.value
    val plans = tasks?.plans?.collectAsState()?.value?.values.orEmpty()
    val seenOn = hubFeatures?.contains("todo_seen") == true
    var boundaryNowMs by remember(now) { mutableLongStateOf(now.toEpochMilli()) }
    val effectiveNow = remember(now, boundaryNowMs) {
        if (boundaryNowMs > now.toEpochMilli()) Instant.ofEpochMilli(boundaryNowMs) else now
    }
    val nowMs = effectiveNow.toEpochMilli()
    val superseded = remember(todos) { supersededFailedStarts(todos) }
    val (projection, activeParentIds) = remember(
        todos,
        filtered,
        sessionMap,
        restored,
        nowMs,
        superseded,
        pendingCards,
        hubFeatures,
        plans,
    ) {
        val projected = projectTodos(
            todos = filtered,
            lookup = sessionLookup,
            now = nowMs,
            restored = restored,
            zone = zone,
            known = superseded,
            pendingCards = pendingCards,
            features = hubFeatures,
            plans = plans,
        )
        val activeParents = todos.filter {
            !it.isDone && (it.hasActiveStepView() || activeSubtaskStatus(it.id, todos, sessionLookup, nowMs, pendingCards) != null)
        }.mapTo(HashSet()) { it.id }
        projected to activeParents
    }
    val hidden = remember(searched, filtered, sessionMap, restored, nowMs, listFilter, superseded, pendingCards, hubFeatures) {
        if (listFilter == TodoListFilter.All) 0
        else hiddenNeedsYou(
            todos = searched,
            shown = filtered,
            lookup = sessionLookup,
            now = nowMs,
            restored = restored,
            zone = zone,
            superseded = superseded,
            pendingCards = pendingCards,
            features = hubFeatures,
        )
    }
    TodoViewNextChangeEffect(
        nextChangeAtMs = projection.nextChangeAtMs,
        hasExpiredView = projection.hasExpiredView,
        nowMs = nowMs,
        tasks = tasks,
        onBoundaryReached = { reachedMs ->
            if (reachedMs > boundaryNowMs) boundaryNowMs = reachedMs
        },
    )
    return TodoScreenProjectionState(
        projection = projection,
        activeParentIds = activeParentIds,
        hiddenWaiting = hidden,
        seenOn = seenOn,
        effectiveNow = effectiveNow,
    )
}

/**
 * Schedules time-boundary re-evaluation and a single hub reload at the earliest `next_change_at`
 * across visible `todo_view` rows. Inactive when [tasks] is null (static previews and Compose tests).
 */
@Composable
private fun TodoViewNextChangeEffect(
    nextChangeAtMs: Long?,
    hasExpiredView: Boolean,
    nowMs: Long,
    tasks: TasksStore?,
    onBoundaryReached: (Long) -> Unit,
) {
    LaunchedEffect(tasks, hasExpiredView, nextChangeAtMs) {
        val store = tasks ?: return@LaunchedEffect
        if (hasExpiredView) {
            store.reloadTodos()
        }
        val target = nextChangeAtMs ?: return@LaunchedEffect
        var remaining = (target - nowMs).coerceAtLeast(1L)
        while (remaining > 0L) {
            val slice = remaining.coerceAtMost(NEXT_CHANGE_WAKE_CAP_MS)
            delay(slice)
            remaining -= slice
        }
        onBoundaryReached(target)
        store.reloadTodos()
    }
}

internal fun TodoListSection.foldKey(): String = "view:${raw}"

internal fun TodoListSection.sectionTestTag(): String = when (this) {
    TodoListSection.NeedsYou -> "todos-section-needs-you"
    TodoListSection.CanWait -> "todos-section-can-wait"
    TodoListSection.Working -> "todos-section-working"
    TodoListSection.Waiting -> "todos-section-waiting"
    TodoListSection.Todo -> "todos-section-todo"
    TodoListSection.JustFinished -> "todos-section-just-finished"
    TodoListSection.Someday -> "todos-section-someday"
    TodoListSection.Done -> "todos-section-done"
    is TodoListSection.Unknown -> "todos-section-unknown"
}

@Composable
internal fun TodoListSection.sectionLabel(awaitingReview: Boolean = false): String = when (this) {
    TodoListSection.NeedsYou -> stringResource(R.string.agents_todos_section_waiting)
    TodoListSection.CanWait -> stringResource(R.string.agents_todos_section_can_wait)
    TodoListSection.Working -> stringResource(R.string.agents_todos_section_working)
    TodoListSection.Waiting -> stringResource(R.string.agents_todos_section_waiting_external)
    TodoListSection.Todo -> stringResource(R.string.agents_todos_section_todo)
    TodoListSection.JustFinished -> stringResource(
        if (awaitingReview) R.string.agents_todos_section_awaiting_review
        else R.string.agents_todos_section_just_done
    )
    TodoListSection.Someday -> stringResource(R.string.agents_todos_section_someday)
    TodoListSection.Done -> stringResource(R.string.agents_todos_done)
    is TodoListSection.Unknown -> stringResource(R.string.agents_todos_section_other)
}

internal val TodoListSection.headerStatus: Status?
    get() = when (this) {
        TodoListSection.NeedsYou -> Status.NeedsYou
        TodoListSection.Working -> Status.Working
        TodoListSection.JustFinished -> Status.Unread
        else -> null
    }

// The hub puts finished_seen in To do. Give active rows their own heading after Just finished, as on the web (#19378).
private val todoViewSectionOrder = TodoListSection.ALL.flatMap { section ->
    if (section == TodoListSection.JustFinished) listOf(section to false, TodoListSection.Todo to true)
    else listOf(section to false)
}

private val TodoProjectedRow.awaitsClose: Boolean
    get() = !closed && !inactive && (
        if (byView) view?.let { it.reason == TodoReason.FinishedSeen && it.inactive.isNullOrEmpty() } == true
        else legacyTriage[todo.id]?.section == TriageSection.Check
    )

/** Emits server-authoritative `todo_view` sections (and optional Direction grouping) into [LazyColumn]. */
internal fun LazyListScope.todoViewListSections(
    projection: TodoViewProjection,
    tree: DirectionTree?,
    listSort: TodoListSort,
    zone: ZoneId,
    forceOpenSections: Boolean,
    toggled: List<String>,
    onToggleSection: (String) -> Unit,
    expanded: List<String>,
    onToggleRelated: (String) -> Unit,
    sessionLookup: (SessionKey) -> Session?,
    machines: Map<String, Machine>,
    cards: Map<SessionKey, Interaction>,
    pendingCards: Map<SessionKey, List<Interaction>>,
    activeParentIds: Set<String>,
    now: Instant,
    seenOn: Boolean,
    onOpenTodo: (String) -> Unit,
    onDone: (Todo, Boolean) -> Unit,
    onSwipeDone: (Todo, Boolean) -> Unit,
    onRestore: (String) -> Unit,
    onSeen: (Todo, Long, Boolean) -> Unit,
    bulk: TodoBulkState? = null,
    history: TodoHistoryControls? = null,
    unfilteredDoneCount: Int? = null,
) {
    val directionRows = if (tree == null) emptyList() else {
        val placed = projection.sections.values.flatten()
            .flatMap { row -> row.members.map { member -> member.id to row } }.toMap()
        tree.todoRows(placed) { row -> row.section == TodoListSection.Done }
    }
    if (tree != null) {
        for ((direction, rows) in directionRows) {
            val foldKey = directionFoldKey(direction.id)
            val folded = !forceOpenSections && (foldKey in toggled)
            val sectionIds = rows.map { it.todo.id }
            item(key = "direction:${direction.id}") {
                val title = direction.localizedTitle
                JSectionHeader(
                    title,
                    onClick = { onToggleSection(foldKey) },
                    open = !folded,
                    action = {
                        if (bulk != null && bulk.selecting) {
                            TodoBulkSectionToggle("direction-${direction.id}", title, sectionIds, bulk)
                        } else {
                            JDirectionCounts(direction)
                        }
                        Spacer(Modifier.width(Tokens.Space.s))
                        JIcon(
                            if (folded) PersonaIcons.expand else PersonaIcons.collapse,
                            null,
                            size = Tokens.Space.l,
                            tint = PersonaTheme.palette.ink3,
                        )
                    },
                )
            }
            if (folded) continue
            items(rows, key = { "direction-row:${direction.id}/${it.todo.id}" }) { row ->
                TodoViewRow(
                    row = row,
                    related = 0,
                    relatedOpen = false,
                    onToggleRelated = {},
                    sessionLookup = sessionLookup,
                    machines = machines,
                    cards = cards,
                    pendingCards = pendingCards,
                    hasActiveSubtasks = row.todo.id in activeParentIds,
                    now = now,
                    onOpen = { onOpenTodo(row.todo.id) },
                    onDone = onDone,
                    onSwipeDone = onSwipeDone,
                    onRestore = { onRestore(row.todo.id) },
                    onSeen = if (seenOn && row.section == TodoListSection.JustFinished && !row.seen && row.todo.seenCanFile) {
                        { onSeen(row.todo, row.last, row.byView) }
                    } else null,
                    bulk = bulk,
                )
            }
        }
    }

    val rest = projection.without(directionRows.flatMap { (_, rows) -> rows.flatMap { r -> r.members.map { it.id } } }.toSet())
    for ((section, check) in todoViewSectionOrder) {
        val sectionRows = rest.rows(section)
        val rows = sortedProjectedRows(
            if (section == TodoListSection.Todo) sectionRows.filter { it.awaitsClose == check } else sectionRows,
            listSort,
            zone,
        )
        val closedHistory = history.takeIf { section == TodoListSection.Done }
        if (rows.isEmpty() && closedHistory == null) continue
        val foldKey = if (check) "view:check" else section.foldKey()
        val folded = !forceOpenSections && (section.startsFolded() != (foldKey in toggled))
        val awaitingOnly = section == TodoListSection.JustFinished && rows.all { row ->
            row.view?.reason == TodoReason.FinishedUnseen && !row.closed && row.todo.delivery?.state == "live"
        }
        val sectionIds = rows.map { it.todo.id }
        item(key = if (check) "view-section:check" else "view-section:${section.raw}") {
            val sectionTitle = if (check) stringResource(R.string.agents_todos_section_check) else section.sectionLabel(awaitingOnly)
            JSectionHeader(
                sectionTitle,
                Modifier.testTag(if (check) "todos-section-check" else section.sectionTestTag()),
                count = if (section == TodoListSection.Done && unfilteredDoneCount != null) unfilteredDoneCount
                    else rows.sumOf { it.members.size },
                status = section.headerStatus,
                countTone = section.headerStatus ?: Status.Idle,
                onClick = {
                    onToggleSection(foldKey)
                    if (folded) closedHistory?.loadOnOpen()
                },
                sub = section == TodoListSection.CanWait,
                open = !folded,
                action = {
                    if (bulk != null && bulk.selecting) {
                        TodoBulkSectionToggle(if (check) "check" else section.raw, sectionTitle, sectionIds, bulk)
                    }
                    JIcon(
                        if (folded) PersonaIcons.expand else PersonaIcons.collapse,
                        null,
                        size = Tokens.Space.l,
                        tint = PersonaTheme.palette.ink3,
                    )
                },
            )
        }
        if (folded) continue
        items(rows, key = { "view-row:${it.key}" }) { row ->
            val open = row.key in expanded
            Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                TodoViewRow(
                    row = row,
                    related = row.members.size - 1,
                    relatedOpen = open,
                    onToggleRelated = { onToggleRelated(row.key) },
                    sessionLookup = sessionLookup,
                    machines = machines,
                    cards = cards,
                    pendingCards = pendingCards,
                    hasActiveSubtasks = row.todo.id in activeParentIds,
                    now = now,
                    onOpen = { onOpenTodo(row.todo.id) },
                    onDone = onDone,
                    onSwipeDone = onSwipeDone,
                    onRestore = { onRestore(row.todo.id) },
                    onSeen = if (seenOn && section == TodoListSection.JustFinished && !row.seen && row.todo.seenCanFile) {
                        { onSeen(row.todo, row.last, row.byView) }
                    } else null,
                    bulk = bulk,
                )
                if (open && row.members.size > 1) {
                    for (member in row.members.drop(1)) {
                        row.legacyTriage[member.id]?.let { memberTriage ->
                            TodoRelatedLine(member, memberTriage, Modifier.padding(start = Tokens.Space.xxl)) {
                                onOpenTodo(member.id)
                            }
                        }
                    }
                }
            }
        }
        todoHistoryFooter(section.raw, closedHistory)
    }
}

@Composable
internal fun TodoViewRow(
    row: TodoProjectedRow,
    related: Int,
    relatedOpen: Boolean,
    onToggleRelated: () -> Unit,
    sessionLookup: (SessionKey) -> Session?,
    machines: Map<String, Machine>,
    cards: Map<SessionKey, Interaction>,
    pendingCards: Map<SessionKey, List<Interaction>>,
    hasActiveSubtasks: Boolean,
    now: Instant,
    onOpen: () -> Unit,
    onDone: (Todo, Boolean) -> Unit,
    onSwipeDone: (Todo, Boolean) -> Unit,
    onRestore: () -> Unit,
    onSeen: (() -> Unit)?,
    bulk: TodoBulkState? = null,
) {
    val todo = row.todo
    val res = agentResources()
    val haptics = rememberHaptics()
    val selecting = bulk?.selecting == true
    val bulkSelected = selecting && bulk?.isSelected(todo.id) == true
    val bulkError = if (selecting) bulk?.rowError(todo.id) else null
    val zone = ZoneId.systemDefault()
    val locale = LocalConfiguration.current.locales[0]
    val nowMs = now.toEpochMilli()
    val finished = row.closed
    val restStatus = remember(todo, sessionLookup, nowMs, pendingCards) { todo.restStatus(sessionLookup, nowMs, pendingCards) }
    val urgent = remember(todo, pendingCards, sessionLookup) { mostUrgentAgent(todo, pendingCards, sessionLookup) }
    val formattedLine = remember(row.view, row.canWait, row.supervisorHandling, todo.autoDoneReason, now, zone, locale) {
        formatTodoViewLine(
            res = res,
            line = row.view?.line,
            since = row.view?.since,
            closedReason = todo.autoDoneReason,
            asks = row.asks,
            canWait = row.canWait,
            supervisorHandling = row.supervisorHandling,
            now = now,
            zone = zone,
            locale = locale,
        )
    }
    val lastMoved = if (row.last > 0L) Instant.ofEpochMilli(row.last) else todo.updated ?: todo.created

    JSwipeActions(
        start = if (selecting) null else if (finished) {
            SwipeAction(stringResource(R.string.agents_todo_reopen), PersonaIcons.undo, Status.Working, { onSwipeDone(todo, false) })
        } else {
            SwipeAction(stringResource(R.string.agents_todo_done_action), PersonaIcons.done, Status.Working, { onSwipeDone(todo, true) })
        },
    ) {
        JCard(
            modifier = Modifier.fillMaxWidth().swipeActionSemantics().testTag("todo-view-row-${todo.id}"),
            onClick = if (selecting) ({ bulk?.toggle(todo.id); Unit }) else onOpen,
            onLongClick = when {
                selecting -> ({ bulk?.toggle(todo.id); Unit })
                bulk?.enabled == true -> ({
                    haptics(Haptic.Selection)
                    bulk.enter(listOf(todo.id))
                })
                else -> null
            },
        ) {
            Column(Modifier.padding(Tokens.Space.m), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                TodoViewRowHeader(
                    row = row,
                    restStatus = restStatus,
                    onDone = onDone,
                    selecting = selecting,
                    bulkSelected = bulkSelected,
                    bulkFailed = bulkError != null,
                    onBulkToggle = { bulk?.toggle(todo.id) },
                )
                if (bulkError != null) {
                    TodoBulkErrorLine(todo.id, bulkError)
                }
                if (todo.kind == "concern") {
                    val label = stringResource(R.string.agents_todo_concern)
                    JTag(label, Modifier.padding(start = Tokens.Space.xxl).clearAndSetSemantics { contentDescription = label })
                }
                TodoViewRowBody(
                    row = row,
                    formattedLine = formattedLine,
                    urgent = urgent,
                    cards = cards,
                    restStatus = restStatus,
                    hasActiveSubtasks = hasActiveSubtasks,
                    lastMoved = lastMoved,
                    now = now,
                )
                TodoViewRowFooter(
                    row = row,
                    formattedLine = formattedLine,
                    related = related,
                    onToggleRelated = onToggleRelated,
                    sessionLookup = sessionLookup,
                    machines = machines,
                    lastMoved = lastMoved,
                    now = now,
                    onRestore = onRestore,
                    onSeen = onSeen,
                )
            }
        }
    }
}

@Composable
private fun TodoViewRowHeader(
    row: TodoProjectedRow,
    restStatus: persona.core.domain.tasks.TodoRestStatus?,
    onDone: (Todo, Boolean) -> Unit,
    selecting: Boolean = false,
    bulkSelected: Boolean = false,
    bulkFailed: Boolean = false,
    onBulkToggle: () -> Unit = {},
) {
    val todo = row.todo
    val finished = row.closed
    val tickName = stringResource(R.string.agents_todo_done_action)
    val tickLabel = stringResource(if (finished) R.string.agents_todo_reopen else R.string.agents_todo_done_action)
    Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        if (selecting) {
            TodoBulkCheckBox(
                selected = bulkSelected,
                failed = bulkFailed,
                onToggle = onBulkToggle,
            )
        } else {
            Box(
                Modifier.size(Tokens.Space.Standard.xl).clip(CircleShape)
                    .clickable(onClickLabel = tickLabel, role = Role.Checkbox) { onDone(todo, !finished) }
                    .semantics {
                        contentDescription = tickName
                        toggleableState = ToggleableState(finished)
                    },
                contentAlignment = Alignment.Center,
            ) {
                when {
                    todo.isCancelled || row.view?.reason == TodoReason.Canceled ->
                        JIcon(PersonaIcons.end, null, size = ContentTokens.statusIcon, selected = true, tint = PersonaTheme.palette.ink3)
                    finished ->
                        JIcon(PersonaIcons.successFilled, null, size = ContentTokens.statusIcon, selected = true, tint = PersonaTheme.palette.done.dot)
                    else ->
                        Box(Modifier.size(ContentTokens.statusIcon).border(ContentTokens.optionOutline, PersonaTheme.palette.ink3, CircleShape))
                }
            }
        }
        Text(
            todo.title,
            style = if (finished) PersonaTheme.type.body.copy(textDecoration = TextDecoration.LineThrough) else PersonaTheme.type.headline,
            color = if (finished) PersonaTheme.palette.ink3 else PersonaTheme.palette.ink,
            maxLines = if (todo.kind == "concern") 2 else 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f),
        )
        TodoViewStatusTag(row = row, restStatus = restStatus)
    }
}

@Composable
private fun TodoViewStatusTag(
    row: TodoProjectedRow,
    restStatus: persona.core.domain.tasks.TodoRestStatus?,
) {
    val todo = row.todo
    val view = row.view
    when {
        row.supervisorHandling ->
            JTag(stringResource(R.string.agents_todo_state_supervisor_handling), Modifier.testTag("todo-supervisor-handling-${todo.id}"))
        todo.isCancelled || view?.reason == TodoReason.Canceled ->
            JTag(stringResource(R.string.agents_todo_cancelled))
        row.section == TodoListSection.NeedsYou && view?.reason == TodoReason.FailedStart ->
            JTag(stringResource(R.string.agents_todo_state_didnt_start), Tone.Danger)
        row.section == TodoListSection.NeedsYou ->
            JTag(stringResource(R.string.agents_todo_state_needs_you), status = Status.NeedsYou)
        row.section == TodoListSection.CanWait ->
            JTag(stringResource(R.string.agents_todos_section_can_wait))
        row.section == TodoListSection.JustFinished && view?.line?.key == TodoLineKey.Accepted.raw ->
            JTag(stringResource(R.string.agents_todo_state_accepted), Tone.Positive)
        row.section == TodoListSection.JustFinished ->
            JTag(
                stringResource(R.string.agents_todos_section_just_done),
                status = if (row.seen) null else Status.Unread,
            )
        row.section == TodoListSection.Waiting ->
            if (restStatus != null) TodoRestStatusTag(restStatus)
            else JTag(stringResource(R.string.agents_todos_section_waiting_external))
        row.inactive ->
            JTag(stringResource(R.string.agents_todo_view_inactive), Modifier.testTag("todo-inactive-${todo.id}"))
        row.section == TodoListSection.Someday ->
            JTag(stringResource(R.string.agents_todos_section_someday))
        row.closed && todo.doneBy == "auto" ->
            JTag(stringResource(R.string.agents_todo_auto_done))
        row.closed -> Unit
        row.section == TodoListSection.Working ->
            JTag(stringResource(R.string.agents_todo_state_working))
        row.needsStartPlan ->
            JTag(stringResource(R.string.agents_todo_view_needs_start))
        restStatus != null ->
            TodoRestStatusTag(restStatus)
        else -> Unit
    }
}

@Composable
private fun TodoViewRowBody(
    row: TodoProjectedRow,
    formattedLine: TodoViewLinePresentation?,
    urgent: TodoMostUrgent?,
    cards: Map<SessionKey, Interaction>,
    restStatus: persona.core.domain.tasks.TodoRestStatus?,
    hasActiveSubtasks: Boolean,
    lastMoved: Instant?,
    now: Instant,
) {
    val todo = row.todo
    val res = agentResources()
    val showWaitLine = todo.wait != null && !row.closed
    if (formattedLine != null && !showWaitLine) {
        TodoViewSubtitleLine(row = row, line = formattedLine)
    } else if (!row.byView) {
        if (row.closed) {
            todo.cancellationReason?.takeIf { it.isNotBlank() }?.let { reason ->
                Text(
                    stringResource(R.string.agents_todo_cancelled_reason, reason),
                    style = PersonaTheme.type.caption,
                    color = PersonaTheme.palette.ink2,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.padding(start = Tokens.Space.xxl),
                )
            } ?: todo.autoDoneReason?.let { reason ->
                Text(
                    reason,
                    style = PersonaTheme.type.caption,
                    color = PersonaTheme.palette.ink2,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.padding(start = Tokens.Space.xxl),
                )
            }
        } else {
            TodoActivityLine(
                todo = todo,
                urgent = urgent,
                card = urgent?.let { cards[it.agent.key] },
                startFailed = todo.startError?.takeIf { it.isNotEmpty() },
                suppressNotHanded = restStatus != null || hasActiveSubtasks || showWaitLine,
            )
        }
    } else if (!showWaitLine) {
        val notes = todo.notes.trim().takeIf { it.isNotEmpty() }
        if (notes != null && !row.closed) {
            Text(
                notes,
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.padding(start = Tokens.Space.xxl),
            )
        }
    }

    if (!row.closed) {
        todo.hold?.takeIf { row.section != TodoListSection.Working && row.section != TodoListSection.NeedsYou }?.let {
            TodoHoldLine(it, Modifier.padding(start = Tokens.Space.xxl))
        }
        todo.wait?.let { TodoWaitLine(it, now) }
        TodoPlanLine(todo, Modifier.padding(start = Tokens.Space.xxl))
        if (todo.ask?.forBriefing == true && row.view?.line?.key != TodoLineKey.DecisionDefault.raw) {
            Text(
                stringResource(R.string.agents_todo_for_briefing),
                Modifier.padding(start = Tokens.Space.xxl).testTag("todo-for-briefing-${todo.id}"),
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink3,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        if (row.view?.reason == TodoReason.PrOpen && !todo.prUrl.isNullOrBlank()) {
            val links = LocalUriHandler.current
            val url = todo.prUrl!!.trim()
            Text(
                stringResource(R.string.agents_todo_pr_moved, prLabel(url), relativeTime(res, lastMoved, now)),
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.accent,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.padding(start = Tokens.Space.xxl).clickable { val _ = runCatching { links.openUri(url) } },
            )
        }
    }
}

@Composable
private fun TodoViewSubtitleLine(row: TodoProjectedRow, line: TodoViewLinePresentation) {
    val palette = PersonaTheme.palette
    val asksSuffix = if (row.asks.size >= 2) {
        TodoViewSeparator + pluralStringResource(R.plurals.agents_todo_view_asks, row.asks.size, row.asks.size)
    } else ""
    val text = line.joined() + asksSuffix
    if (text.isBlank()) return
    val dotStatus = when (row.section) {
        TodoListSection.NeedsYou -> if (row.view?.reason == TodoReason.FailedStart) null else Status.NeedsYou
        TodoListSection.Working -> Status.Working
        TodoListSection.JustFinished -> if (row.closed || row.seen) null else Status.Unread
        else -> null
    }
    Row(
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        modifier = Modifier.padding(start = Tokens.Space.xxl).testTag("todo-view-line-${row.todo.id}"),
    ) {
        if (dotStatus != null) JStatusDot(dotStatus)
        Text(
            text,
            style = PersonaTheme.type.caption,
            color = when (line.tone) {
                TodoViewLineTone.Danger -> palette.danger.text
                TodoViewLineTone.Needs -> palette.needsYou.text
                TodoViewLineTone.Ready -> palette.done.text
                TodoViewLineTone.Plain -> palette.ink2
            },
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f),
        )
    }
}

@Composable
private fun TodoViewRowFooter(
    row: TodoProjectedRow,
    formattedLine: TodoViewLinePresentation?,
    related: Int,
    onToggleRelated: () -> Unit,
    sessionLookup: (SessionKey) -> Session?,
    machines: Map<String, Machine>,
    lastMoved: Instant?,
    now: Instant,
    onRestore: () -> Unit,
    onSeen: (() -> Unit)?,
) {
    val todo = row.todo
    val res = agentResources()
    val lead = remember(todo, sessionLookup) { taskLeadAgent(todo, sessionLookup) }
    val leadEffort = SessionModes.effortLabel(lead?.effort, res)?.takeIf(String::isNotEmpty)
    val agentMetadata = remember(lead, machines, leadEffort) {
        lead?.let { session ->
            listOfNotNull(
                machines[session.machineId]?.displayName ?: session.machineId,
                modelShortName(session.model).ifBlank { null },
                leadEffort,
            ).joinToString(" · ")
        }
    }
    val timeStr = if (formattedLine?.timed == true || row.view?.reason == TodoReason.PrOpen) "" else relativeTime(res, lastMoved, now)
    val steps = row.steps
    val hasFooter = timeStr.isNotBlank() || steps != null || related > 0 || onSeen != null || row.inactive || (!row.closed && todo.currentAgents.isNotEmpty())
    if (!hasFooter) return

    Row(
        Modifier.fillMaxWidth().padding(start = Tokens.Space.xxl, top = Tokens.Space.xxs),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        if (timeStr.isNotBlank()) {
            Text(timeStr, style = PersonaTheme.type.micro, color = PersonaTheme.palette.ink3, maxLines = 1)
        }
        if (steps != null) {
            Text(
                stringResource(R.string.agents_todo_view_steps, steps.done, steps.total),
                style = PersonaTheme.type.micro,
                color = PersonaTheme.palette.ink3,
                maxLines = 1,
                modifier = Modifier.testTag("todo-steps-${todo.id}"),
            )
        }
        if (related > 0) {
            Text(
                pluralStringResource(R.plurals.agents_todos_related, related, related),
                style = PersonaTheme.type.micro,
                color = PersonaTheme.palette.accent,
                maxLines = 1,
                modifier = Modifier.clip(PersonaTheme.shapes.controlShape).clickable(onClick = onToggleRelated)
                    .padding(horizontal = Tokens.Space.xs),
            )
        }
        if (onSeen != null || row.inactive || todo.currentAgents.isEmpty() || row.closed) {
            Spacer(Modifier.weight(1f))
        }
        when {
            onSeen != null -> JTextButton(stringResource(R.string.agents_todo_seen), onSeen)
            row.inactive -> JTextButton(stringResource(R.string.agents_todo_restore), onRestore, icon = PersonaIcons.undo)
            !row.closed && todo.currentAgents.isNotEmpty() -> {
                Row(Modifier.weight(1f), horizontalArrangement = Arrangement.End, verticalAlignment = Alignment.CenterVertically) {
                    Text(
                        agentMetadata ?: pluralStringResource(R.plurals.agents_todo_agents, todo.currentAgents.size, todo.currentAgents.size),
                        style = PersonaTheme.type.micro,
                        color = PersonaTheme.palette.ink3,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.weight(1f, fill = false),
                    )
                    if (agentMetadata != null && todo.currentAgents.size > 1) {
                        Spacer(Modifier.width(Tokens.Space.xs))
                        Text(
                            stringResource(R.string.agents_todo_calendar_more, todo.currentAgents.size - 1),
                            style = PersonaTheme.type.micro,
                            color = PersonaTheme.palette.ink3,
                            maxLines = 1,
                        )
                    }
                }
            }
        }
    }
}
