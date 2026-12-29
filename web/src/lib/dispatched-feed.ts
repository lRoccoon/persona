import { hasDeferredPlanTasks, itemPlan, type FeedItem, type TaskPlan } from "./feed";
import { todoStatus, type Todo } from "./todos";

type PlanTask = TaskPlan["tasks"][number];

/** Started with no to-do named: it is being made, or a later plan carried it on and the hub cleared the link. */
function lostTodo(task: PlanTask): boolean {
  return !task.todo_id && !task.error && !task.skipped && !task.covered_by && !task.permission_deferred;
}

/** Whether this task ran, or runs, the to-do. One that did not start, or waits for permission, took nothing over. */
function runsTodo(task: PlanTask, id: string): boolean {
  if (task.skipped || task.covered_by) return false;
  return task.todo_id === id || (lostTodo(task) && (task.continues === id || task.reuse_todo === id));
}

/** The to-do plan task i ran on: its todo_id, or, once a later plan continued that to-do and cleared it (#11854), the
 *  one it continued or reused, else the id the hub kept for the one it made, else the one only this task can have made
 *  (the to-do keeps the plan it came from). The hub writes `todo_write_seq` with the link and a takeover clears the link
 *  alone, so the mark says the to-do was made. Without it (still launching, or a plan from before it) the kept id counts
 *  once the list or one of the `others` plans names it. A task that failed to start keeps none: its card says why. */
export function planTaskTodo(plan: TaskPlan, i: number, todos: readonly Todo[], others: readonly TaskPlan[] = []): string | undefined {
  const task = plan.tasks[i];
  if (!task) return undefined;
  if (task.todo_id) return task.todo_id;
  if (task.error || plan.state !== "started") return undefined;
  if (task.continues || task.reuse_todo) return task.continues || task.reuse_todo;
  const kept = task.reserved_todo_id;
  if (kept && (task.todo_write_seq || todos.some((x) => x.id === kept) || others.some((p) => p.tasks.some((x) => runsTodo(x, kept))))) return kept;
  const bare = plan.tasks.filter((x) => lostTodo(x) && !x.continues && !x.reuse_todo);
  const held = new Set(plan.tasks.map((x) => x.todo_id || x.continues || x.reuse_todo).filter(Boolean));
  const made = todos.filter((x) => x.plan_id === plan.id && !held.has(x.id));
  return bare.length === 1 && made.length === 1 ? made[0]!.id : undefined;
}

export interface PlanTaskRun {
  id: string;
  /** When the next plan took the to-do over: an Agent linked from then on is not this plan's. */
  until?: number;
  /** Where the plan that carried the to-do on has its own card for it: this conversation, another one, or `unseen`: the
   *  hub cleared the link, so a plan took the to-do over, but a feed names only its own page's plans. */
  successor?: "here" | "elsewhere" | "unseen";
}

/** What plan task i ran and, when a later plan carried that to-do on, how long and who did. The rules are iOS's
 *  (`DispatchedTasks`) and Android's (`planRun`) too: spec/fixtures/plan-continuation. */
export function planTaskRun(plan: TaskPlan, i: number, plans: Readonly<Record<string, TaskPlan>>, todos: readonly Todo[]): PlanTaskRun | undefined {
  const linked = plan.tasks[i]?.todo_id;
  if (linked) return { id: linked };
  const others = Object.values(plans).filter((p) => p.id !== plan.id && p.state === "started");
  const id = planTaskTodo(plan, i, todos, others);
  if (!id) return undefined;
  const at = (p: TaskPlan) => Date.parse(p.created_at ?? "");
  const later = others.filter((p) => at(p) > at(plan) && p.tasks.some((x) => runsTodo(x, id)));
  const holders = [...later, ...others.filter((p) => p.tasks.some((x) => x.todo_id === id && !x.skipped && !x.covered_by))];
  return {
    id,
    until: later.length > 0 ? Math.min(...later.map(at)) : undefined,
    successor: holders.length === 0 ? (plan.tasks[i]?.todo_write_seq ? "unseen" : undefined)
      : holders.some((p) => p.conversation === plan.conversation) ? "here" : "elsewhere",
  };
}

/** Whether a dispatched to-do is definitively terminal and safe to fold. Reuses the same `todoStatus` derivation the
 *  hand-off card draws from; it reports `"done"` only for a closed row without a start error, so running, queued,
 *  interrupted, needs-you, failed-start and unknown rows all fail closed (#36137). */
export function isSettledDispatchedTodo(todo: Todo | undefined): boolean {
  return todo ? todoStatus(todo) === "done" : false;
}

/** One plan task is settled only when its work is terminal. A server auto-cover persists both `skipped: true` and
 *  `covered_by` (#plan_overlap), so the covering to-do is authoritative and must be checked first; a bare `skipped`
 *  with no covering id is a pure manual skip and is terminal on its own. An unresolved id or an open covering to-do
 *  fails closed (#36137). */
function isSettledPlanTask(plan: TaskPlan, index: number, todos: readonly Todo[]): boolean {
  const task = plan.tasks[index];
  if (!task) return false;
  if (task.covered_by?.todo_id) return isSettledDispatchedTodo(todos.find((todo) => todo.id === task.covered_by!.todo_id));
  if (task.skipped === true) return true;
  const todoId = planTaskTodo(plan, index, todos);
  return isSettledDispatchedTodo(todoId ? todos.find((todo) => todo.id === todoId) : undefined);
}

/** Whether a feed item is a settled dispatched-task strip safe to coalesce into a background fold group or move into
 *  a background round's feed. Strictly fail-closed (#36137, #37329): a non-handover task folds only when its live to-do
 *  is terminally settled; a started plan folds only when every associated task's work is terminally settled (skipped
 *  or closed), with no permission-deferred wait. A dismissed plan is itself a terminal plan-level disposition.
 *  Anything still running, failed, interrupted, queued, waiting on the owner, or unresolvable stays visible. */
export function isSettledDispatchedFeed(
  item: FeedItem,
  plans?: Readonly<Record<string, TaskPlan>>,
  todos?: readonly Todo[],
): boolean {
  if (item.kind === "task") {
    if (item.body?.reason === "handover" || !item.ref) return false;
    return isSettledDispatchedTodo(todos?.find((todo) => todo.id === item.ref));
  }
  if (item.kind === "plan") {
    const plan = (item.ref ? plans?.[item.ref] : undefined) ?? itemPlan(item);
    if (!plan) return false;
    if (plan.state === "dismissed") return true;
    if (plan.state !== "started" || hasDeferredPlanTasks(plan)) return false;
    // No live to-do snapshot means settlement cannot be proven: keep the plan visible rather than hiding active work.
    if (!todos) return false;
    return plan.tasks.every((_, index) => isSettledPlanTask(plan, index, todos));
  }
  return false;
}
