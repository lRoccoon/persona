package persona.core.domain.tasks

import java.time.Instant
import persona.core.contracts.AgentState
import persona.core.contracts.FeedItem
import persona.core.contracts.PlanTask
import persona.core.contracts.Session
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent

// A to-do several plans ran one after another (#11854). The hub names a to-do only on the plan that runs it now and
// clears the earlier plans' `todo_id`, so an earlier plan finds its to-do through what it kept. The rules are the web's
// (`planTaskRun` in lib/dispatched-feed.ts) and iOS's (`DispatchedTasks`); spec/fixtures/plan-continuation holds them.

/** The stretch in which one plan ran a to-do: from its line in the chat until the next plan took the to-do over. */
data class PlanTenure(val from: Instant? = null, val until: Instant? = null) {
    operator fun contains(at: Instant): Boolean = (from == null || at >= from) && (until == null || at < until)
}

/**
 * Where the plan that carried a to-do on has its own card for it: in the same conversation, in another one, or [Unseen]:
 * the hub cleared the link, so a plan took the to-do over, but a feed names only its own page's plans.
 */
enum class PlanSuccessor { Here, Elsewhere, Unseen }

/** The to-do one plan task ran. No [tenure]: the plan made it and no later one carried it on. */
data class PlanRun(val todoId: String, val tenure: PlanTenure? = null, val successor: PlanSuccessor? = null)

/** What [task] of the started [plan] runs or ran; null while its to-do is not named, or when it did not start. */
internal fun planRun(task: PlanTask, plan: TaskPlan, since: Instant?, plans: Collection<TaskPlan>, todos: List<Todo>): PlanRun? {
    val carried = task.carriedTodo
    task.todoId.present()?.let { return PlanRun(it, carried?.let { PlanTenure(from = since) }) }
    if (!task.lostLink) return null
    val others = plans.filter { it.id != plan.id && it.state == "started" }
    // The hub writes the mark with the link, and a takeover clears the link alone. Without the mark (still launching, or a
    // plan from before it) the kept id counts once the to-do or a later plan names it.
    val taken = (task.todoWriteSeq ?: 0) > 0
    val reserved = task.reservedTodoId.present()?.takeIf { id ->
        taken || todos.any { it.id == id } || others.any { other -> other.tasks.any { it.runs(id) } }
    }
    val id = carried ?: reserved ?: onlyMade(plan, todos) ?: return null
    val start = AssistantLines.time(plan.createdAt) ?: since
    val later = others.filter { other ->
        val at = AssistantLines.time(other.createdAt)
        at != null && (start == null || at > start) && other.tasks.any { it.runs(id) }
    }
    val holders = others.filter { other -> other.tasks.any { it.skipped != true && it.todoId == id } } + later
    val successor = when {
        holders.isEmpty() -> PlanSuccessor.Unseen.takeIf { taken }
        holders.any { it.conversation == plan.conversation } -> PlanSuccessor.Here
        else -> PlanSuccessor.Elsewhere
    }
    val tenure = PlanTenure(from = since.takeIf { carried != null }, until = later.mapNotNull { AssistantLines.time(it.createdAt) }.minOrNull())
    return PlanRun(id, tenure.takeIf { successor != null || it != PlanTenure() }, successor)
}

/** A started plan of the conversation, its line's time and what each of its tasks ran. */
internal class PlanLine(val plan: TaskPlan, val at: String?, val runs: List<PlanRun?>)

/**
 * The conversation's started plans that share a to-do with another plan, by plan id. Each draws its own tasks in its
 * own place; [AssistantTaskCards.merge] keeps one slot per to-do and would leave the other plans' lines without it.
 */
internal fun sharedPlanLines(feed: List<FeedItem>, plans: Map<String, TaskPlan>, todos: List<Todo>): Map<String, PlanLine> {
    val rows = feed.filter { it.kind == "plan" }.mapNotNull { item ->
        (item.ref?.let(plans::get) ?: item.plan)?.takeIf { it.state == "started" }?.let { item to it }
    }.distinctBy { (_, plan) -> plan.id }
    if (rows.none { (_, plan) -> plan.tasks.any { it.lostLink || it.carriedTodo != null } }) return emptyMap()
    val all = (rows.map { it.second } + plans.values).distinctBy { it.id }
    val lines = rows.map { (item, plan) ->
        val since = AssistantLines.time(item.at) ?: AssistantLines.time(plan.createdAt)
        PlanLine(plan, plan.createdAt ?: item.at, plan.tasks.map { planRun(it, plan, since, all, todos) })
    }
    val shared = lines.flatMap { it.runs }.filter { it != null && (it.tenure != null || it.successor != null) }.mapTo(HashSet()) { it!!.todoId }
    return lines.filter { line -> line.runs.any { it != null && it.todoId in shared } }.associateBy { it.plan.id }
}

/**
 * The Agents of [started] a plan task's own hand-off went to. With a [tenure], only those linked while its plan ran the
 * to-do; when a link has no usable time nothing tells the plans' Agents apart, so the newest are the running plan's. An
 * unseen plan cannot say when it took over; taking over lets the earlier Agents go, so one still on the task is not this
 * plan's.
 */
internal fun ownAgents(started: List<TodoAgent>, tenure: PlanTenure?, successor: PlanSuccessor?): List<TodoAgent> = when {
    tenure == null -> agentsOfThisHandoff(started)
    started.any { AssistantLines.time(it.linkedAt) == null } -> if (successor == null) latestAgents(started) else emptyList()
    else -> agentsOfThisHandoff(started.filter { agent -> AssistantLines.time(agent.linkedAt)?.let { it in tenure } == true })
        .filter { successor != PlanSuccessor.Unseen || !it.releasedAt.isNullOrBlank() }
}

/**
 * What the Agent on an earlier plan's card is doing on the task (iOS `earlierState`); null is done. Once the task is
 * [closed] or let the Agent go, what that Agent does since is another task's.
 */
fun AgentHandoff.earlierAgentState(session: Session?, closed: Boolean): AgentState? = session?.agentState?.takeIf {
    !closed && releasedAt.isNullOrBlank() && (it == AgentState.NeedsYou || it == AgentState.Working)
}

/** The newest Agents still on the task, else the one released last (the web's `handoffAgents` fallback). */
internal fun latestAgents(started: List<TodoAgent>): List<TodoAgent> {
    val at = { agent: TodoAgent -> AssistantLines.time(agent.linkedAt)?.toEpochMilli() ?: 0L }
    val current = started.filter { it.releasedAt.isNullOrBlank() }
    if (current.isNotEmpty()) {
        val last = current.maxOf(at)
        return current.filter { last - at(it) <= SAME_HANDOFF_MS }
    }
    return listOfNotNull(started.maxByOrNull { AssistantLines.time(it.releasedAt)?.toEpochMilli() ?: at(it) })
}

private val PlanTask.carriedTodo: String? get() = continues.present() ?: reuseTodo.present()

/** Started with no to-do named: it is being made, or a later plan carried it on and the hub cleared the link. */
private val PlanTask.lostLink: Boolean get() =
    todoId.isNullOrBlank() && error.isNullOrBlank() && skipped != true && permissionDeferred != true

/** Whether this task ran, or runs, the to-do. One that did not start, or waits for permission, took nothing over. */
private fun PlanTask.runs(id: String): Boolean =
    skipped != true && (todoId == id || (lostLink && (continues == id || reuseTodo == id)))

/** The one to-do only this task can have made, for a plan from before the hub kept its id. */
private fun onlyMade(plan: TaskPlan, todos: List<Todo>): String? {
    if (plan.tasks.count { it.lostLink && it.carriedTodo == null } != 1) return null
    val held = plan.tasks.flatMapTo(HashSet()) { listOfNotNull(it.todoId, it.continues, it.reuseTodo) }
    return todos.filter { it.planId == plan.id && it.id !in held }.singleOrNull()?.id
}

private fun String?.present(): String? = this?.trim()?.takeIf(String::isNotEmpty)
