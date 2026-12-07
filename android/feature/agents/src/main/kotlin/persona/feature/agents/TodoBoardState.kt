package persona.feature.agents

import android.content.Context
import java.time.Instant
import java.util.Locale
import persona.core.contracts.AgentState
import persona.core.contracts.DirectionTree
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.parseTime
import persona.core.contracts.generated.TodoBoardEntry
import persona.core.contracts.generated.TodoBoardProjectGroup
import persona.core.contracts.generated.TodoBoardProjection
import persona.core.contracts.generated.TodoBoardRead
import persona.core.contracts.generated.TodoBoardSectionKey
import persona.core.contracts.generated.TodoChildSummary
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoReason
import persona.core.domain.plainMarkdown
import persona.core.domain.tasks.TodoViewProjection
import persona.core.domain.tasks.TriageSection

internal const val DEFAULT_BOARD_STALE_HOURS = 72.0
private const val HOUR_MS = 3_600_000.0

/** How the To-dos Board organizes open work: Kanban status columns, Project groups, or Direction groups. */
internal enum class TodoBoardGrouping(val key: String) {
    Status("status"),
    Project("project"),
    Direction("direction");

    companion object {
        fun of(raw: String?): TodoBoardGrouping =
            entries.firstOrNull { it.key == raw } ?: Status
    }
}

/** Device-local preferences for the To-dos Board view (`todos_board`). */
internal class TodoBoardPrefs(context: Context) {
    private val prefs = context.applicationContext.getSharedPreferences("todos_board", Context.MODE_PRIVATE)

    var grouping: TodoBoardGrouping
        get() = TodoBoardGrouping.of(prefs.getString("grouping", null))
        set(value) = prefs.edit().putString("grouping", value.key).apply()

    var staleHours: Double
        get() = parseBoardStaleHours(prefs.getString("stale_hours", null).orEmpty()) ?: DEFAULT_BOARD_STALE_HOURS
        set(value) {
            if (value.isFinite() && value > 0.0) {
                prefs.edit().putString("stale_hours", formatBoardHours(value)).apply()
            }
        }

    var showClosed: Boolean
        get() = prefs.getBoolean("show_closed", false)
        set(value) = prefs.edit().putBoolean("show_closed", value).apply()
}

internal fun parseBoardStaleHours(raw: String): Double? {
    val trimmed = raw.trim()
    if (trimmed.isEmpty()) return null
    val parsed = trimmed.toDoubleOrNull() ?: return null
    return parsed.takeIf { it.isFinite() && it > 0.0 }
}

internal fun formatBoardHours(hours: Double): String {
    val asLong = hours.toLong()
    return if (hours == asLong.toDouble()) asLong.toString() else String.format(Locale.US, "%.1f", hours)
}

/**
 * Resolves the shown assistant's [TodoBoardProjection] from a [TodoBoardRead] envelope.
 * Mirrors Web `useTodoRead` (`web/src/lib/todo-owner-needs.ts`): when `boards_by_manager` is present,
 * selects `boardsByManager[shownManagerId]` without falling back to the multi-manager merged `board`.
 */
internal fun resolveTodoBoardProjection(read: TodoBoardRead?, shownManagerId: String?): TodoBoardProjection? {
    if (read == null) return null
    val byManager = read.boardsByManager
    if (!byManager.isNullOrEmpty()) {
        val key = shownManagerId?.trim().orEmpty()
        return if (key.isNotEmpty()) byManager[key] else null
    }
    return read.board
}

internal data class TodoBoardProgress(
    val at: Instant,
    val text: String,
)

internal data class TodoBoardParentGoal(
    val id: String,
    val title: String,
    val loaded: Boolean,
)

internal enum class TodoBoardRowTone {
    Attention,
    Accent,
    Success,
    Warning,
    Danger,
    Muted,
}

internal data class TodoBoardCardModel(
    val todo: Todo,
    val sectionKey: TodoBoardSectionKey,
    val waiting: Boolean,
    val stale: Boolean,
    val responsible: String?,
    val progress: TodoBoardProgress?,
    val parentGoal: TodoBoardParentGoal?,
    val childSummary: TodoChildSummary?,
    val directionId: String?,
    val directionLabel: String?,
    val tone: TodoBoardRowTone,
    val canAcknowledge: Boolean,
)

internal data class TodoBoardStatusColumn(
    val key: TodoBoardSectionKey,
    val totalCount: Int,
    val visibleCount: Int,
    val cards: List<TodoBoardCardModel>,
    val isClosed: Boolean,
)

internal data class TodoBoardGroup(
    val key: String,
    val name: String,
    val isFallback: Boolean,
    val openCount: Int,
    val waitingCount: Int,
    val staleCount: Int,
    val cards: List<TodoBoardCardModel>,
)

internal data class TodoBoardSnapshot(
    val usingServerBoard: Boolean,
    val openTotal: Int,
    val needsYouCount: Int,
    val statusColumns: List<TodoBoardStatusColumn>,
    val projectGroups: List<TodoBoardGroup>,
    val directionGroups: List<TodoBoardGroup>,
)

internal val BOARD_OPEN_SECTION_ORDER: List<TodoBoardSectionKey> = listOf(
    TodoBoardSectionKey.NeedsYou,
    TodoBoardSectionKey.InProgress,
    TodoBoardSectionKey.PendingReview,
    TodoBoardSectionKey.Waiting,
    TodoBoardSectionKey.Todo,
    TodoBoardSectionKey.CanWait,
    TodoBoardSectionKey.Someday,
)

internal val BOARD_CLOSED_SECTION_ORDER: List<TodoBoardSectionKey> = listOf(
    TodoBoardSectionKey.Done,
    TodoBoardSectionKey.Cancelled,
)

internal fun isBoardClosedSection(key: TodoBoardSectionKey): Boolean =
    key == TodoBoardSectionKey.Done || key == TodoBoardSectionKey.Cancelled

internal fun isBoardOpenSection(key: TodoBoardSectionKey): Boolean =
    !isBoardClosedSection(key) && key != TodoBoardSectionKey.Someday

private val RAW_TODO_ID_REGEX = Regex("^(?:todo|task)_[0-9a-f]{8,}$", RegexOption.IGNORE_CASE)

internal fun isRawTodoId(value: String): Boolean = RAW_TODO_ID_REGEX.matches(value.trim())

private fun oneLine(value: String?): String =
    value.orEmpty().replace(Regex("\\s+"), " ").trim()

private fun firstNoteLine(notes: String): String {
    val line = notes.lineSequence().firstOrNull { it.isNotBlank() }.orEmpty()
    return oneLine(plainMarkdown(line))
}

internal fun boardLatestProgress(todo: Todo, sessionLookup: (SessionKey) -> Session?): TodoBoardProgress? {
    val candidates = mutableListOf<TodoBoardProgress>()
    val reportAt = parseTime(todo.supervision?.progress?.at)
    val reportText = oneLine(todo.supervision?.progress?.rowText)
    if (reportAt != null && reportText.isNotEmpty()) {
        candidates += TodoBoardProgress(reportAt, reportText)
    }
    var linkedProgress = false
    for (agent in todo.currentAgents) {
        val session = sessionLookup(agent.key) ?: continue
        val text = oneLine(session.lastText?.takeIf(String::isNotBlank)?.let(::plainMarkdown) ?: session.title.takeIf(String::isNotBlank))
        val at = parseTime(session.updatedAt) ?: parseTime(session.stateSince)
        if (at != null && text.isNotEmpty()) {
            candidates += TodoBoardProgress(at, text)
            linkedProgress = true
        }
    }
    val external = todo.responsible?.name?.trim()?.takeIf(String::isNotEmpty)
    val externalAt = todo.updated
    val externalNote = firstNoteLine(todo.notes)
    if (external != null && !linkedProgress && !(reportAt != null && reportText.isNotEmpty()) && externalAt != null && externalNote.isNotEmpty()) {
        candidates += TodoBoardProgress(externalAt, externalNote)
    }
    return candidates.maxByOrNull { it.at }
}

internal fun boardResponsibleName(todo: Todo, sessionLookup: (SessionKey) -> Session?): String? {
    todo.responsible?.name?.trim()?.takeIf(String::isNotEmpty)?.let { return it }
    val urgent = mostUrgentAgent(todo, sessionLookup)
    val agentTitle = oneLine(urgent?.agent?.title)
    if (agentTitle.isNotEmpty()) return agentTitle
    val sessionTitle = oneLine(urgent?.session?.title)
    return sessionTitle.takeIf(String::isNotEmpty)
}

internal fun boardRowTone(todo: Todo, section: TodoBoardSectionKey): TodoBoardRowTone = when (section) {
    TodoBoardSectionKey.NeedsYou -> when (todo.view?.reason) {
        TodoReason.FailedStart -> TodoBoardRowTone.Danger
        TodoReason.Interrupted -> TodoBoardRowTone.Warning
        else -> TodoBoardRowTone.Attention
    }
    TodoBoardSectionKey.InProgress -> TodoBoardRowTone.Accent
    TodoBoardSectionKey.PendingReview -> TodoBoardRowTone.Success
    TodoBoardSectionKey.Waiting, TodoBoardSectionKey.CanWait -> TodoBoardRowTone.Warning
    TodoBoardSectionKey.Done -> TodoBoardRowTone.Success
    TodoBoardSectionKey.Cancelled, TodoBoardSectionKey.Someday, TodoBoardSectionKey.Todo -> TodoBoardRowTone.Muted
    is TodoBoardSectionKey.Unknown -> TodoBoardRowTone.Muted
}

private fun todoListSectionToBoardKey(section: TodoListSection, todo: Todo): TodoBoardSectionKey = when (section) {
    TodoListSection.NeedsYou -> TodoBoardSectionKey.NeedsYou
    TodoListSection.CanWait -> TodoBoardSectionKey.CanWait
    TodoListSection.Working -> TodoBoardSectionKey.InProgress
    TodoListSection.JustFinished -> TodoBoardSectionKey.PendingReview
    TodoListSection.Waiting -> TodoBoardSectionKey.Waiting
    TodoListSection.Todo -> TodoBoardSectionKey.Todo
    TodoListSection.Someday -> TodoBoardSectionKey.Someday
    TodoListSection.Done -> if (todo.isCancelled) TodoBoardSectionKey.Cancelled else TodoBoardSectionKey.Done
    is TodoListSection.Unknown -> TodoBoardSectionKey.Todo
}

private fun triageSectionToBoardKey(section: TriageSection, todo: Todo): TodoBoardSectionKey = when (section) {
    TriageSection.Waiting -> TodoBoardSectionKey.NeedsYou
    TriageSection.Working -> TodoBoardSectionKey.InProgress
    TriageSection.Pr -> TodoBoardSectionKey.Waiting
    TriageSection.JustDone -> TodoBoardSectionKey.PendingReview
    TriageSection.Check -> TodoBoardSectionKey.PendingReview
    TriageSection.Shelved -> TodoBoardSectionKey.Someday
    TriageSection.Done -> if (todo.isCancelled) TodoBoardSectionKey.Cancelled else TodoBoardSectionKey.Done
    TriageSection.Cancelled -> TodoBoardSectionKey.Cancelled
    TriageSection.Other -> TodoBoardSectionKey.Todo
}

internal fun boardProjectLabel(group: TodoBoardProjectGroup, noProjectLabel: String): String {
    group.label?.trim()?.takeIf(String::isNotEmpty)?.let { return it }
    val repoLabels = group.repositories.orEmpty()
        .map { it.label.trim() }
        .filter(String::isNotEmpty)
    if (repoLabels.isNotEmpty()) return repoLabels.joinToString(" · ")
    group.project?.trim()?.takeIf(String::isNotEmpty)?.let { return it }
    return noProjectLabel
}

private fun resolveFallbackChildSummary(
    todo: Todo,
    directChildren: List<Todo>?,
    sectionById: Map<String, TodoBoardSectionKey>,
    sessionLookup: (SessionKey) -> Session?,
): TodoChildSummary? {
    todo.childSummary?.takeIf { it.total > 0 }?.let { return it }
    if (directChildren.isNullOrEmpty()) return null
    var done = 0
    var open = 0
    var needsYou = 0
    var working = 0
    for (child in directChildren) {
        val sec = sectionById[child.id]
        if (child.isDone || child.isCancelled || sec == TodoBoardSectionKey.Done || sec == TodoBoardSectionKey.Cancelled) {
            done += 1
            continue
        }
        open += 1
        if (sec == TodoBoardSectionKey.NeedsYou || child.ask != null) {
            needsYou += 1
        } else if (sec == TodoBoardSectionKey.InProgress || child.currentAgents.any { sessionLookup(it.key)?.agentState == AgentState.Working }) {
            working += 1
        }
    }
    return TodoChildSummary(total = directChildren.size, open = open, needsYou = needsYou, working = working, done = done)
}

/**
 * Pure, deterministic projection builder for the Android To-dos Board view.
 * Consumes [serverBoard] directly when present and falls back cleanly to [projection] + [allTodos] on older hubs.
 */
internal fun buildTodoBoardSnapshot(
    allTodos: List<Todo>,
    visibleTodos: List<Todo>,
    serverBoard: TodoBoardProjection?,
    projection: TodoViewProjection,
    directions: DirectionTree?,
    sessionLookup: (SessionKey) -> Session?,
    now: Instant,
    staleHours: Double,
    showClosed: Boolean,
    seenOn: Boolean,
    noProjectLabel: String,
    uncategorizedLabel: String,
    parentFallbackLabel: String,
): TodoBoardSnapshot {
    val byId = LinkedHashMap<String, Todo>(allTodos.size + visibleTodos.size)
    allTodos.forEach { byId[it.id] = it }
    visibleTodos.forEach { byId.putIfAbsent(it.id, it) }

    val directionByTodoId = HashMap<String, Pair<String, String>>()
    directions?.directions.orEmpty()
        .filter { !it.secretary && it.name.isNotBlank() }
        .forEach { dir ->
            dir.tasks.forEach { task -> directionByTodoId[task.id] = dir.id to dir.name }
        }
    serverBoard?.directionGroups.orEmpty().forEach { group ->
        val dirId = group.directionId.raw
        val label = group.label?.trim().orEmpty()
        if (dirId.isNotEmpty() && label.isNotEmpty()) {
            group.todoIds.forEach { tid -> directionByTodoId.putIfAbsent(tid.raw, dirId to label) }
        }
    }

    val sectionById = HashMap<String, TodoBoardSectionKey>()
    val entryById = HashMap<String, TodoBoardEntry>()
    val foldedOnlyIds = HashSet<String>()

    if (serverBoard != null) {
        val topLevelIds = HashSet<String>()
        for (group in serverBoard.statusGroups) {
            for (entry in group.entries) {
                val id = entry.todoId.raw
                topLevelIds += id
                entryById.putIfAbsent(id, entry)
                sectionById.putIfAbsent(id, group.key)
            }
        }
        for (group in serverBoard.statusGroups) {
            for (entry in group.entries) {
                for (cid in entry.foldedChildIds.orEmpty()) {
                    val childId = cid.raw
                    if (childId !in topLevelIds) {
                        foldedOnlyIds += childId
                    }
                    if (childId !in sectionById) {
                        val child = byId[childId]
                        sectionById[childId] = when {
                            child == null -> group.key
                            child.isCancelled -> TodoBoardSectionKey.Cancelled
                            child.isDone -> TodoBoardSectionKey.Done
                            else -> group.key
                        }
                    }
                }
            }
        }
    } else if (projection.useView) {
        for ((section, rows) in projection.sections) {
            for (row in rows) {
                for (member in row.members) {
                    sectionById.putIfAbsent(member.id, todoListSectionToBoardKey(section, member))
                }
            }
        }
    } else {
        for ((section, groups) in projection.legacy.sections) {
            for (group in groups) {
                for (member in group.members) {
                    sectionById.putIfAbsent(member.id, triageSectionToBoardKey(section, member))
                }
            }
        }
    }

    // Ensure every visible todo has a deterministic section even if omitted by a partial projection.
    for (todo in visibleTodos) {
        if (todo.id !in sectionById) {
            sectionById[todo.id] = when {
                todo.isCancelled -> TodoBoardSectionKey.Cancelled
                todo.isDone -> TodoBoardSectionKey.Done
                todo.ask != null -> TodoBoardSectionKey.NeedsYou
                todo.currentAgents.any { sessionLookup(it.key)?.agentState == AgentState.Working } -> TodoBoardSectionKey.InProgress
                else -> TodoBoardSectionKey.Todo
            }
        }
    }

    val directChildren = HashMap<String, MutableList<Todo>>()
    if (serverBoard == null) {
        for (todo in byId.values) {
            val parentId = todo.partOf?.trim().orEmpty()
            if (parentId.isNotEmpty() && parentId != todo.id) {
                directChildren.getOrPut(parentId) { mutableListOf() }.add(todo)
            }
        }
    }

    val nowMs = now.toEpochMilli()
    val staleThresholdMs = (staleHours * HOUR_MS).toLong()
    val visibleSet = visibleTodos.mapTo(HashSet()) { it.id }

    fun buildCard(todo: Todo): TodoBoardCardModel {
        val section = sectionById[todo.id] ?: TodoBoardSectionKey.Todo
        val entry = entryById[todo.id]
        val progress = boardLatestProgress(todo, sessionLookup)
        val baseline = progress?.at ?: todo.created
        val stale = isBoardOpenSection(section) && baseline != null && (nowMs - baseline.toEpochMilli()) > staleThresholdMs
        val waiting = section == TodoBoardSectionKey.NeedsYou && !todo.quiet
        val parentId = (entry?.partOf?.raw ?: todo.partOf)?.trim().orEmpty()
        val parentGoal = if (parentId.isNotEmpty() && parentId != todo.id) {
            val parent = byId[parentId]
            val rawTitle = parent?.title?.trim()?.takeIf(String::isNotEmpty)
                ?: entry?.parentTitle?.trim()?.takeIf(String::isNotEmpty)
                ?: todo.parentTitle?.trim()?.takeIf(String::isNotEmpty)
                ?: parentId
            val safeTitle = if (isRawTodoId(rawTitle)) parentFallbackLabel else rawTitle
            TodoBoardParentGoal(id = parentId, title = safeTitle, loaded = parent != null)
        } else null
        val childSummary = entry?.childSummary?.takeIf { it.total > 0 }
            ?: resolveFallbackChildSummary(todo, directChildren[todo.id], sectionById, sessionLookup)
        val dir = directionByTodoId[todo.id]
        val canAck = seenOn && section == TodoBoardSectionKey.PendingReview && !todo.isDone
        return TodoBoardCardModel(
            todo = todo,
            sectionKey = section,
            waiting = waiting,
            stale = stale,
            responsible = boardResponsibleName(todo, sessionLookup),
            progress = progress,
            parentGoal = parentGoal,
            childSummary = childSummary,
            directionId = dir?.first,
            directionLabel = dir?.second,
            tone = boardRowTone(todo, section),
            canAcknowledge = canAck,
        )
    }

    val topLevelVisible = visibleTodos.filter { it.id !in foldedOnlyIds }
    val cardsById = topLevelVisible.associate { it.id to buildCard(it) }

    // 1. Status columns (Kanban view)
    val columnOrder = if (showClosed) BOARD_OPEN_SECTION_ORDER + BOARD_CLOSED_SECTION_ORDER else BOARD_OPEN_SECTION_ORDER
    val serverGroupByKey = serverBoard?.statusGroups.orEmpty().associateBy { it.key }
    val statusColumns = columnOrder.map { key ->
        val serverGroup = serverGroupByKey[key]
        val cards = if (serverGroup != null) {
            val projectedCards = serverGroup.entries.mapNotNull { entry -> cardsById[entry.todoId.raw] }
            if (!isBoardClosedSection(key)) projectedCards
            else {
                // History can contain rows newer than the held board projection. Keep its order and totals for known rows.
                val projectedIds = projectedCards.mapTo(HashSet()) { it.todo.id }
                projectedCards + cardsById.values.filter { it.sectionKey == key && it.todo.id !in projectedIds }
            }
        } else {
            topLevelVisible.mapNotNull { todo ->
                cardsById[todo.id]?.takeIf { it.sectionKey == key }
            }
        }
        val useServerCounts = serverGroup != null && visibleSet.size == allTodos.size
        TodoBoardStatusColumn(
            key = key,
            totalCount = if (useServerCounts) serverGroup.totalCount else cards.size,
            visibleCount = if (useServerCounts) serverGroup.visibleCount else cards.size,
            cards = cards,
            isClosed = isBoardClosedSection(key),
        )
    }

    // 2. Open cards for Project and Direction grouping (matches Web TodoBoard.tsx)
    val openCards = topLevelVisible.mapNotNull { todo ->
        cardsById[todo.id]?.takeIf { !isBoardClosedSection(it.sectionKey) }
    }
    val openCardById = openCards.associateBy { it.todo.id }
    val isFullUnfiltered = visibleSet.size == allTodos.size

    // 2a. Project groups
    val projectGroups = if (serverBoard?.projectGroups != null) {
        serverBoard.projectGroups.orEmpty().mapNotNull { pg ->
            val members = pg.todoIds.mapNotNull { openCardById[it.raw] }
            if (members.isEmpty()) null
            else TodoBoardGroup(
                key = pg.key,
                name = boardProjectLabel(pg, noProjectLabel),
                isFallback = pg.project.isNullOrBlank() && pg.repositories.isNullOrEmpty() && pg.label.isNullOrBlank(),
                openCount = if (isFullUnfiltered && pg.counts.open > 0) pg.counts.open else members.size,
                waitingCount = if (isFullUnfiltered) pg.counts.needsYou else members.count { it.waiting },
                staleCount = members.count { it.stale },
                cards = members,
            )
        }
    } else {
        val buckets = LinkedHashMap<String, MutableList<TodoBoardCardModel>>()
        for (card in openCards) {
            val slug = card.todo.project?.trim().orEmpty()
            buckets.getOrPut(slug) { mutableListOf() }.add(card)
        }
        buckets.entries
            .sortedWith(compareBy<Map.Entry<String, MutableList<TodoBoardCardModel>>> { it.key.isEmpty() }.thenBy { it.key.lowercase(Locale.ROOT) })
            .map { (key, members) ->
                TodoBoardGroup(
                    key = key,
                    name = key.ifEmpty { noProjectLabel },
                    isFallback = key.isEmpty(),
                    openCount = members.size,
                    waitingCount = members.count { it.waiting },
                    staleCount = members.count { it.stale },
                    cards = members,
                )
            }
    }

    // 2b. Direction groups
    val directionGroups = if (serverBoard != null && serverBoard.directionGroups.isNotEmpty()) {
        serverBoard.directionGroups.mapNotNull { dg ->
            val dirId = dg.directionId.raw
            val members = dg.todoIds.mapNotNull { openCardById[it.raw] }
            if (members.isEmpty()) null
            else TodoBoardGroup(
                key = dirId,
                name = if (dirId.isEmpty()) uncategorizedLabel else dg.label?.trim()?.takeIf(String::isNotEmpty) ?: members.first().directionLabel ?: dirId,
                isFallback = dirId.isEmpty(),
                openCount = members.size,
                waitingCount = if (isFullUnfiltered) dg.counts.needsYou else members.count { it.waiting },
                staleCount = members.count { it.stale },
                cards = members,
            )
        }
    } else {
        val buckets = LinkedHashMap<String, MutableList<TodoBoardCardModel>>()
        for (card in openCards) {
            val dirId = card.directionId.orEmpty()
            buckets.getOrPut(dirId) { mutableListOf() }.add(card)
        }
        buckets.entries
            .sortedWith(compareBy<Map.Entry<String, MutableList<TodoBoardCardModel>>> { it.key.isEmpty() }
                .thenBy { (it.value.firstOrNull()?.directionLabel ?: it.key).lowercase(Locale.ROOT) })
            .map { (key, members) ->
                TodoBoardGroup(
                    key = key,
                    name = if (key.isEmpty()) uncategorizedLabel else members.firstOrNull()?.directionLabel ?: key,
                    isFallback = key.isEmpty(),
                    openCount = members.size,
                    waitingCount = members.count { it.waiting },
                    staleCount = members.count { it.stale },
                    cards = members,
                )
            }
    }

    val openTotal = if (serverBoard != null && isFullUnfiltered) serverBoard.counts.openTotal else openCards.size
    val needsYouCount = if (serverBoard != null && isFullUnfiltered) serverBoard.counts.needsYou else openCards.count { it.waiting }

    return TodoBoardSnapshot(
        usingServerBoard = serverBoard != null,
        openTotal = openTotal,
        needsYouCount = needsYouCount,
        statusColumns = statusColumns,
        projectGroups = projectGroups,
        directionGroups = directionGroups,
    )
}

