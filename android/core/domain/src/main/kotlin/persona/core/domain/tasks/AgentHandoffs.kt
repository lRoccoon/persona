package persona.core.domain.tasks

import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.TaskPrerequisite
import persona.core.contracts.generated.TodoWaitKind
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent

// One card per Agent a dispatch started or a task took over (#5110, the web's taskHandoffs in views/assistant/Handoff.tsx).
// The first Agents of a task, linked within two minutes of each other, share that hand-off; one linked later has its
// own card where that happened. While a task has no Agent yet, one card stands for the task.

/** How the Agent came to the task: started for it, already running, or closed and resumed by the hand-off. */
enum class HandoffWake { Created, Active, Resumed }

/** What one card stands for, including the launch binding while the session is starting. */
data class AgentHandoff(
    /** Unique among the cards of one feed line. */
    val key: String,
    /** The task's title: the card's until its Agent's session has one. */
    val title: String,
    val wake: HandoffWake,
    /** The Agent's computer and session; null while the task has no Agent yet. */
    val machineId: String? = null,
    val sessionId: String? = null,
    /** What the to-do calls its Agent, before the session list has it. */
    val agentTitle: String? = null,
    /** The to-do the task is, once there is one. Absent when the task was removed. */
    val todoId: String? = null,
    /** Why the task did not start (no Agent). */
    val failure: String? = null,
    /** The conversation's failed receipt says why: the card only says it did not start. */
    val failureBelow: Boolean = false,
    /** The task has no Agent and never will: closed before one started, or removed since. */
    val ended: Boolean = false,
    val placementWait: String? = null,
    val binding: HandoffBinding? = null,
    /** The linked Agent's reported kind, when known before its session is listed. */
    val reportedAgent: String? = null,
    /** A plan/feed named this missing to-do; the chat asks for an immediate list read while it is absent. */
    val missingTodoId: String? = null,
    val todoWriteSeq: Long? = null,
    val prerequisiteWait: PrerequisiteWait? = null,
    /** A later plan carried the to-do on: the card is only about its own Agent, not the to-do's state. */
    val superseded: Boolean = false,
    /** When this Agent was released from the task; null while it is on it. */
    val releasedAt: String? = null,
) {
    /**
     * [ended] by closing before an Agent started, which only the to-do itself can say. One the list no longer has may keep
     * [todoId] for an exact read, and nothing here says how it ended.
     */
    val closedUnstarted: Boolean get() = ended && todoId != null && missingTodoId == null
}

/** The list facts used before a missing to-do may be called deleted. */
data class HandoffTodoSync(
    val loaded: Boolean,
    val syncedWriteSeq: Long = 0,
    val refreshPending: Boolean = false,
    val legacyRefetchDone: Boolean = false,
    val legacyElapsedMs: Long = 0,
)

enum class MissingTodoState { Gone, Starting, PlacementWait }

const val HANDOFF_TODO_LEGACY_GRACE_MS = 2_000L

/**
 * A missing row is not deletion proof: placement waits win, a read in flight keeps the card starting, and a current
 * hub must have read a list at least as new as the card's write. Older hubs use an explicit refetch plus a grace window.
 */
fun missingTodoState(
    todoId: String?,
    entryWriteSeq: Long?,
    placementWait: String?,
    sync: HandoffTodoSync,
): MissingTodoState {
    if (!placementWait.isNullOrBlank()) return MissingTodoState.PlacementWait
    if (todoId.isNullOrBlank() || !sync.loaded || sync.refreshPending) return MissingTodoState.Starting
    if (entryWriteSeq != null && entryWriteSeq > 0 && sync.syncedWriteSeq > 0) {
        return if (sync.syncedWriteSeq >= entryWriteSeq) MissingTodoState.Gone else MissingTodoState.Starting
    }
    return if (sync.legacyRefetchDone && sync.legacyElapsedMs >= HANDOFF_TODO_LEGACY_GRACE_MS) {
        MissingTodoState.Gone
    } else {
        MissingTodoState.Starting
    }
}

/** The launch binding reported by the hub when it dispatched the task. */
data class HandoffBinding(
    val role: String?,
    val agent: String?,
    val launcher: String?,
    /** The role handle the launch recorded, when it gave one: the live role catalog may know its display name. */
    val handle: String? = null,
) {
    companion object {
        internal fun of(preset: String?, displayName: String?, agent: String?, runtime: String?, launcher: String?): HandoffBinding? {
            val handle = preset.present()
            val role = handle?.let { displayName.present() ?: it }
            val kind = dispatchAgentKind(agent) ?: dispatchAgentKind(runtime)
            val source = launcher.present()
            return if (role == null && kind == null && source == null) null else HandoffBinding(role, kind, source, handle)
        }

        private fun String?.present() = this?.trim()?.takeIf(String::isNotEmpty)
    }
}

private fun dispatchAgentKind(raw: String?): String? =
    raw?.trim()?.takeUnless { it.isEmpty() || it.equals("unknown", ignoreCase = true) }

/** A plan task, for its title and error before the to-do arrives (or after it was removed). */
data class PlannedHandoff(
    val key: String,
    val title: String,
    val error: String? = null,
    val todoId: String? = null,
    val todoWriteSeq: Long? = null,
    val placementWait: String? = null,
    val binding: HandoffBinding? = null,
    val prerequisiteWait: PrerequisiteWait? = null,
    val tenure: PlanTenure? = null,
    val successor: PlanSuccessor? = null,
)

data class PrerequisiteWait(val titles: List<String>)

internal fun List<TaskPrerequisite>.prerequisiteWait(): PrerequisiteWait? {
    val open = filterNot { it.done }
    if (open.isEmpty()) return null
    return PrerequisiteWait(open.mapNotNull { it.title.trim().takeIf(String::isNotEmpty) }.distinct())
}

fun Todo.prerequisiteWait(todosById: Map<String, Todo>): PrerequisiteWait? {
    if (effectiveDoneAt() != null || isCancelled) return null
    prerequisites?.let { return it.prerequisiteWait() }
    if (wait?.kind?.let { it != TodoWaitKind.TodoHandoff } == true) return null
    if (unmetPrerequisiteIds(this, todosById).isEmpty()) return null
    return PrerequisiteWait(unmetPrerequisiteTitles(this, todosById))
}

/** How long after a task's first Agent another counts as handed off with it. */
const val SAME_HANDOFF_MS = 120_000L

/** A `task` feed item's wake; anything else (none, an older hub) is New. */
fun feedWake(wake: String?): HandoffWake = when (wake) {
    "active" -> HandoffWake.Active
    "resumed" -> HandoffWake.Resumed
    else -> HandoffWake.Created
}

/**
 * Why a task's agent did not start: the to-do's own word, else — from a hub before it, which left the to-do open —
 * its plan's, while it has no agent. Null while it may still start.
 */
fun startFailure(
    todo: Todo,
    plans: Map<String, TaskPlan>,
    sessionLookup: ((SessionKey) -> Session?)? = null,
): String? {
    if (todo.isCancelled || todo.isSupersededFailedStart()) return null
    todo.startError?.takeIf { it.isNotBlank() && todo.failedToStart(sessionLookup) }?.let { return it }
    if (todo.agents.isNotEmpty() || todo.planId.isNullOrBlank()) return null
    return plans[todo.planId]?.tasks?.firstOrNull { it.todoId == todo.id }?.error?.takeIf { it.isNotBlank() }
}

/** The hub's word on the to-do, its plan's, or the Agent's own row. */
fun whyNotStarted(
    todo: Todo,
    plans: Map<String, TaskPlan>,
    sessionLookup: ((SessionKey) -> Session?)? = null,
): String? {
    if (todo.isCancelled || todo.isSupersededFailedStart() || todo.hasPriorAgentRound(sessionLookup)) return null
    return startFailure(todo, plans, sessionLookup) ?: todo.agents.firstOrNull { !it.startError.isNullOrBlank() }?.startError
}

/**
 * A task's cards: one per Agent the hand-off went to, or one for the task while it has none.
 * [loaded]: the to-do list is in. [hasOlderTodos] leaves a missing task's link available for an exact read.
 */
fun taskHandoffs(
    todo: Todo?,
    planned: PlannedHandoff?,
    wake: HandoffWake,
    plans: Map<String, TaskPlan>,
    loaded: Boolean = true,
    hasOlderTodos: Boolean = false,
    sync: HandoffTodoSync = HandoffTodoSync(loaded),
    todosById: Map<String, Todo> = emptyMap(),
    sessionLookup: ((SessionKey) -> Session?)? = null,
): List<AgentHandoff> {
    val started = todo?.agents.orEmpty().filter { it.isPriorAgentRound(sessionLookup) }
    val own = ownAgents(started, planned?.tenure, planned?.successor)
    // An earlier plan with no Agent of its own: the later plan's card in this conversation stands for the task, and
    // without one here the card is the task's newest Agent.
    if (own.isEmpty() && planned?.successor == PlanSuccessor.Here) return emptyList()
    val superseded = own.isNotEmpty() && planned?.successor != null
    val shown = if (own.isEmpty() && planned?.successor != null) latestAgents(started) else own
    if (todo != null && shown.isNotEmpty()) {
        return shown.map { agent ->
            AgentHandoff(
                key = "${agent.machineId}/${agent.sessionId}",
                title = todo.title,
                wake = wake,
                machineId = agent.machineId,
                sessionId = agent.sessionId,
                agentTitle = agent.title,
                todoId = todo.id,
                binding = planned?.binding,
                reportedAgent = dispatchAgentKind(agent.agent),
                superseded = superseded,
                releasedAt = agent.releasedAt,
            )
        }
    }
    // An Agent an earlier plan failed to start says nothing about this plan's.
    val mine = planned?.tenure?.let { tenure ->
        todo?.copy(agents = todo.agents.filter { agent ->
            agent.startError.isNullOrBlank() || AssistantLines.time(agent.linkedAt)?.let { it in tenure } != false
        })
    } ?: todo
    val failure = (mine?.let { whyNotStarted(it, plans, sessionLookup) } ?: planned?.error)?.trim()?.takeIf { it.isNotEmpty() }
    val missingState = if (todo == null && planned?.todoId != null) {
        missingTodoState(planned.todoId, planned.todoWriteSeq, planned.placementWait, sync)
    } else {
        null
    }
    val gone = missingState == MissingTodoState.Gone
    val ended = failure == null && if (todo != null) todo.effectiveDoneAt(sessionLookup) != null else gone
    return listOf(
        AgentHandoff(
            key = todo?.let { "todo:${it.id}" } ?: planned?.key ?: "task",
            title = todo?.title?.takeIf { it.isNotEmpty() } ?: planned?.title.orEmpty(),
            wake = wake,
            todoId = todo?.id ?: planned?.todoId?.takeIf { hasOlderTodos },
            failure = failure,
            ended = ended,
            placementWait = planned?.placementWait?.takeIf { !ended && failure == null },
            binding = planned?.binding,
            missingTodoId = if (todo == null) planned?.todoId else null,
            todoWriteSeq = planned?.todoWriteSeq,
            prerequisiteWait = if (failure != null || ended) null else {
                if (todo == null) planned?.prerequisiteWait else todo.prerequisiteWait(todosById)
            },
        ),
    )
}

/** The hand-off's own Agents: those linked within [SAME_HANDOFF_MS] of the first. */
internal fun agentsOfThisHandoff(started: List<TodoAgent>): List<TodoAgent> {
    if (started.isEmpty()) return emptyList()
    val at = { agent: TodoAgent -> AssistantLines.time(agent.linkedAt)?.toEpochMilli() ?: 0L }
    val first = started.minOf(at)
    return started.filter { at(it) - first <= SAME_HANDOFF_MS }
}

/** cindy's short id, only for a tooltip: the Assistant's chat keeps ids out of sight. */
fun shortSessionId(id: String): String = if (id.length <= 13) id else "${id.take(8)}…${id.takeLast(4)}"
