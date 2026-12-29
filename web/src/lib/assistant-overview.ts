import { t } from "../i18n";
import { isInternalPrerequisiteHandoff, taskAwaitsDecision, unmetPrerequisiteIds, type RunningItem, type RunningTask } from "./assistant-entries";
import { isNotStartedTask } from "./assistant-entries-tray";
import { backgroundWorkLine } from "./background-work-line";
import { startInFlight, type TaskPlan } from "./feed";
import { activityOf } from "./format";
import { trayTaskRoots } from "./parked-task-roots";
import { triage } from "./todo-triage";
import { waitReason } from "./todo-wait-reason";
import { failedToStart, isCancelled, makeSessionLookup, mostUrgentAgent, todoStatus, type SessionLookup, type Todo } from "./todos";
import { queuedStart } from "./todo-lines";
import type { TodoWaitKind, TodoWaitPRBlocker } from "./todo-wait-wire";
import type { PlanInfo, PlanStep, PlanStepStatus, Session } from "./types";

const EXTERNAL_WAIT_KINDS = new Set<TodoWaitKind>([
  "person_reply",
  "merge_review",
  "pr_merge",
  "external_event",
  "date",
  "todo_handoff",
  "usage_limit",
  "parked",
]);

const EXTERNAL_REPO_GATE_STATES = new Set<string>([
  "awaiting_review",
  "checks_pending",
  "ready",
  "blocked_conflict",
  "blocked_changes",
  "blocked_ci",
]);

const NON_QUEUED_STATUSES = new Set<string>([
  "needs_you",
  "interrupted",
  "failed",
  "usage_limit",
  "done",
]);

const MAX_SUMMARY_LEN = 96;
const MAX_OVERVIEW_PLAN_ITEMS = 12;
const PLAN_STEP_STATUSES = new Set<PlanStepStatus>(["pending", "in_progress", "done", "skipped", "failed"]);

/** Patterns that look like raw internal IDs we should never surface in concise user-facing summaries. */
const RAW_ID_PATTERN = /\b(?:ses_[a-zA-Z0-9_-]{4,}|agy-[a-zA-Z0-9_-]{4,}|todo_[a-zA-Z0-9_-]{6,}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\b/gi;

export interface OverviewStep {
  todoId: string;
  manager?: string;
  title: string;
  /** `interrupted` / `failed`: its Agent stopped before the step was done and nothing moves it on; never drawn turning. */
  state: "done" | "working" | "interrupted" | "failed" | "queued" | "waiting" | "needs_you" | "not_started" | "shelved" | "open";
  statusText?: string;
  waitingOnTitles: string[];
}

/** What the In progress tray hands the helpers below: its rows (running and shelved) and the store's lists. */
export interface RunningTrayInput {
  running: readonly RunningItem[];
  shelved?: readonly RunningItem[];
  roots?: ReadonlyMap<string, string>;
  todos: readonly Todo[];
  sessions: readonly Session[];
  lookup?: SessionLookup;
  plans?: Record<string, TaskPlan>;
  now?: number;
}

export interface QueuedRunningTask {
  item: Extract<RunningItem, { kind: "task" }>;
  waitingOnTitles: string[];
  waitingAfter?: string;
}

export interface RunningDetailsPartition {
  working: RunningItem[];
  queued: QueuedRunningTask[];
  notStarted: RunningTask[];
  shelved: RunningTask[];
}

/** Collapses multi-line or raw markdown text into a clean single-line summary without exposing raw session IDs. */
export function sanitizeOneLine(raw: string | undefined): string | undefined {
  if (!raw) return undefined;
  const lines = raw.split(/\r?\n/);
  for (const line of lines) {
    const cleaned = line
      .replace(/^\s*(?:#{1,6}\s+|[-*•]\s+|\d+[.)]\s+)/, "")
      .replace(RAW_ID_PATTERN, "")
      .replace(/\s+/g, " ")
      .trim();
    if (!cleaned) continue;
    if (cleaned.length <= MAX_SUMMARY_LEN) return cleaned;
    return `${cleaned.slice(0, MAX_SUMMARY_LEN - 1).trimEnd()}…`;
  }
  return undefined;
}

function isTodoDone(todo: Todo): boolean {
  return Boolean(todo.done_at) || todo.view?.section === "done";
}

function extractPlanItems(plan: PlanInfo | undefined): PlanStep[] {
  if (!plan?.items?.length) return [];
  const out: PlanStep[] = [];
  for (const item of plan.items) {
    if (out.length >= MAX_OVERVIEW_PLAN_ITEMS) break;
    if (!item || typeof item.text !== "string") continue;
    const text = item.text.trim();
    if (!text || !PLAN_STEP_STATUSES.has(item.status)) continue;
    out.push({ text, status: item.status });
  }
  return out;
}

function liveLeadSession(todo: Todo, lookup: SessionLookup): Session | undefined {
  const valid = (todo.agents ?? []).filter((a) => !a.dismissed_at && !a.start_error && !a.released_at);
  const urgent = mostUrgentAgent({ ...todo, agents: valid }, lookup);
  if (urgent?.session) return urgent.session;
  for (const agent of valid) {
    const s = lookup(agent.machine_id, agent.session_id);
    if (s) return s;
  }
  return undefined;
}

function todoHasActiveAgent(todo: Todo, runningItem: Extract<RunningItem, { kind: "task" }> | undefined, lookup: SessionLookup): boolean {
  if (isTodoDone(todo) || isCancelled(todo)) return false;
  if (queuedStart(todo)) return false;
  // a stopped task's leftover activity (a background command still listed) does not make it work again
  if (failedToStart(todo) || stoppedState(runningItem?.status)) return false;
  if (runningItem?.activity) return true;
  if (runningItem?.status === "working") return true;
  // a Core summary row whose Agents are not at hand: the manager says one works on it (its own background work too)
  if (todo.agents === undefined && todo.phase === "working" && todo.working?.reason !== "reviewing") return true;
  for (const agent of todo.agents ?? []) {
    if (agent.dismissed_at || agent.released_at || agent.start_error) continue;
    const session = lookup(agent.machine_id, agent.session_id);
    if (session && (activityOf(session) === "working" || session.starting)) return true;
  }
  return false;
}

/** Returns clean, deduplicated titles of unmet prerequisite to-dos blocking `todo`. */
export function unmetPrerequisiteTitles(todo: Todo, byId: ReadonlyMap<string, Todo>): string[] {
  if (isTodoDone(todo) || isCancelled(todo)) return [];
  const titles: string[] = [];
  const seen = new Set<string>();
  const add = (title: string | undefined) => {
    const clean = sanitizeOneLine(title);
    if (!clean || seen.has(clean)) return;
    seen.add(clean);
    titles.push(clean);
  };

  const depIds = todo.prerequisite_blockers ?? todo.after ?? [];
  for (const depId of depIds) {
    const dep = byId.get(depId);
    if (!dep || isTodoDone(dep) || isCancelled(dep)) continue;
    add(dep.title);
  }
  for (const blocker of todo.active_blockers ?? []) {
    if (blocker.target_title) add(blocker.target_title);
  }
  if (!titles.length && isInternalPrerequisiteHandoff(todo, byId) && todo.wait?.waiting_on) {
    add(todo.wait.waiting_on);
  }
  return titles;
}

function hasUnmetPrerequisites(todo: Todo, byId: ReadonlyMap<string, Todo>): boolean {
  return unmetPrerequisiteIds(todo, byId).length > 0 || unmetPrerequisiteTitles(todo, byId).length > 0;
}

/** Formats unmet prerequisite titles into a concise single-line waiting hint. */
export function formatWaitingAfter(titles: readonly string[]): string | undefined {
  if (!titles.length) return undefined;
  if (titles.length === 1) return t("assistant-tasks.overview_waiting_after", { title: titles[0] });
  return t("assistant-tasks.overview_waiting_after_more", { title: titles[0], count: titles.length - 1 });
}

function prBlockerText(blocker: TodoWaitPRBlocker): string {
  switch (blocker) {
    case "conflicts":
      return t("assistant-tasks.pr_blocker_conflicts");
    case "changes_requested":
      return t("assistant-tasks.pr_blocker_changes_requested");
    case "checks_failing":
      return t("assistant-tasks.pr_blocker_checks_failed");
    case "checks_pending":
      return t("assistant-tasks.pr_blocker_checks_pending");
    case "review_required":
      return t("assistant-tasks.pr_blocker_review_required");
  }
}

function externalPrOrWaitSummary(todo: Todo): string | undefined {
  if (todo.wait?.pr_blockers?.length) {
    return prBlockerText(todo.wait.pr_blockers[0]);
  }
  const gate = todo.repo_gate?.state;
  if (gate === "blocked_conflict") return t("assistant-tasks.pr_blocker_conflicts");
  if (gate === "blocked_changes") return t("assistant-tasks.pr_blocker_changes_requested");
  if (gate === "blocked_ci") return t("assistant-tasks.pr_blocker_checks_failed");
  if (gate === "awaiting_review") return t("assistant-tasks.pr_blocker_review_required");
  if (gate === "checks_pending") return t("assistant-tasks.pr_blocker_checks_pending");
  if (gate === "ready") return t("assistant-tasks.todo_waiting_merge");

  const prs = [todo.pr_status, ...(todo.other_prs ?? [])].filter((p): p is NonNullable<Todo["pr_status"]> => Boolean(p && p.state === "open"));
  for (const pr of prs) {
    if (pr.conflicts) return t("assistant-tasks.pr_blocker_conflicts");
    if (pr.review === "changes_requested") return t("assistant-tasks.pr_blocker_changes_requested");
    if (pr.checks === "failure") return t("assistant-tasks.pr_blocker_checks_failed");
    if (pr.review === "required") return t("assistant-tasks.pr_blocker_review_required");
    if (pr.checks === "pending") return t("assistant-tasks.pr_blocker_checks_pending");
    return t("assistant-tasks.todo_waiting_merge");
  }

  if (todo.wait?.reason) return sanitizeOneLine(todo.wait.reason);
  if (todo.supervision?.parked?.reason) return sanitizeOneLine(todo.supervision.parked.reason);
  if (todo.wait?.kind === "merge_review") return t("assistant-tasks.pr_blocker_review_required");
  if (todo.wait?.kind === "pr_merge") return t("assistant-tasks.todo_waiting_merge");
  if (todo.supervision?.state === "parked") return t("assistant-tasks.review_parked");
  if (todo.supervision?.state === "pending_review") return t("assistant-tasks.review_pending");
  return undefined;
}

function isNeedsStartTodo(todo: Todo, plans?: Record<string, TaskPlan>): boolean {
  if (todo.view?.reason === "steps_proposed") return true;
  if (todo.plan_id && plans?.[todo.plan_id]?.state === "open") return true;
  return false;
}

function planTaskQueue(todo: Todo, plans?: Record<string, TaskPlan>): { key?: string; reason: string } | undefined {
  if (!plans) return undefined;
  const matchInPlan = (plan: TaskPlan | undefined) => {
    if (!plan || plan.state !== "started") return undefined;
    for (const task of plan.tasks) {
      if (task.todo_id !== todo.id || task.error || !task.queue || task.queue.claimed) continue;
      if (task.queue.reason?.trim() || task.queue.key?.trim()) return task.queue;
    }
    return undefined;
  };
  if (todo.plan_id) return matchInPlan(plans[todo.plan_id]);
  for (const plan of Object.values(plans)) {
    const found = matchInPlan(plan);
    if (found) return found;
  }
  return undefined;
}

function hasLegacyExternalAgentBlock(todo: Todo, lookup?: SessionLookup): boolean {
  if (!lookup) return false;
  for (const agent of todo.agents ?? []) {
    if (agent.dismissed_at || agent.released_at || agent.start_error) continue;
    const session = lookup(agent.machine_id, agent.session_id);
    if (session?.work?.phase === "blocked" && session.work.on === "external") return true;
  }
  return false;
}

function isShelvedTodo(
  todo: Todo,
  runningItem: Extract<RunningItem, { kind: "task" }> | undefined,
  lookup: SessionLookup,
  shelvedIds?: ReadonlySet<string>,
  now = Date.now(),
): boolean {
  if (shelvedIds?.has(todo.id)) return true;
  if (runningItem) return false;
  return triage(todo, lookup, now).section === "shelved";
}

function isExternallyWaitingTodo(
  todo: Todo,
  byId: ReadonlyMap<string, Todo>,
  lookup?: SessionLookup,
  now = Date.now(),
): boolean {
  if (isTodoDone(todo) || isCancelled(todo) || queuedStart(todo)) return false;
  if (hasLegacyExternalAgentBlock(todo, lookup)) return true;
  if (todo.supervision?.state === "parked" || Boolean(todo.supervision?.parked)) return true;
  if (todo.supervision?.state === "pending_review") return true;
  if (todo.pr_status?.state === "open") return true;
  if (todo.other_prs?.some((p) => p.state === "open")) return true;
  if (todo.repo_gate?.state && EXTERNAL_REPO_GATE_STATES.has(todo.repo_gate.state)) return true;
  if (todo.view?.section === "can_wait") return true;
  if (isInternalPrerequisiteHandoff(todo, byId)) return false;
  if (todo.wait && EXTERNAL_WAIT_KINDS.has(todo.wait.kind)) return true;
  if (todo.view?.section === "waiting") return true;
  if (todo.wait == null && lookup && todoStatus(todo, lookup) === "waiting" && waitReason(todo, lookup, undefined, now) === "external") {
    return true;
  }
  return false;
}

export interface QueuedCheckOptions {
  runningItem?: Extract<RunningItem, { kind: "task" }>;
  byId: ReadonlyMap<string, Todo>;
  lookup: SessionLookup;
  plans?: Record<string, TaskPlan>;
  shelvedIds?: ReadonlySet<string>;
  now?: number;
}

/**
 * Classifies whether an open to-do is natively Queued in the In progress drawer:
 * open, no active running agent, not waiting for the user to click Start (`needs_start`),
 * not parked / externally waiting / shelved, and either waiting on unmet prerequisites,
 * queued on an execution slot (`PlanTask.queue` or `view.reason === "queued"`), or a non-external `waiting` status.
 * A bare `not_started` to-do nobody dispatched is Not started, not Queued (#7552).
 */
export function isQueuedTodo(todo: Todo, { runningItem, byId, lookup, plans, shelvedIds, now }: QueuedCheckOptions): boolean {
  if (isTodoDone(todo) || isCancelled(todo)) return false;
  if (todoHasActiveAgent(todo, runningItem, lookup)) return false;
  if (isNeedsStartTodo(todo, plans)) return false;
  if (isExternallyWaitingTodo(todo, byId, lookup, now)) return false;
  if (isShelvedTodo(todo, runningItem, lookup, shelvedIds, now)) return false;

  const status = runningItem?.status ?? todoStatus(todo, lookup);
  if (NON_QUEUED_STATUSES.has(status)) return false;

  if (hasUnmetPrerequisites(todo, byId)) return true;
  if (queuedStart(todo)) return true;
  if (planTaskQueue(todo, plans)) return true;
  if (plans && startInFlight(todo, plans)) return false;
  // its own Agent is up and waits for another one: its row says so, as with the hub's view (#11090)
  if (status === "waiting" && todo.agents?.some((a) => !a.released_at && !a.dismissed_at && lookup(a.machine_id, a.session_id)?.work?.phase === "blocked")) return false;
  // A concern without a queue signal tracks a matter; it is not waiting for a slot.
  if (todo.kind === "concern") return false;
  // A bare not_started is a to-do nobody dispatched (todo_create, a leader's piece, one made by hand): it says Not
  // started, not Queued, since nothing will start it (#7552, docs/assistant/unified-entry.md).
  return status === "waiting";
}

function activeActivitySummary(
  todo: Todo,
  runningItem: Extract<RunningItem, { kind: "task" }> | undefined,
  lookup: SessionLookup,
): string | undefined {
  const progressText = sanitizeOneLine(todo.supervision?.progress?.text);
  if (progressText) return progressText;

  const lead = liveLeadSession(todo, lookup);
  return sanitizeOneLine(lead?.activity_summary) ?? sanitizeOneLine(lead?.plan?.current) ??
    backgroundWorkLine(runningItem?.activity) ?? sanitizeOneLine(lead?.activity);
}

function deriveStepStatusText(
  todo: Todo,
  state: OverviewStep["state"],
  waitingOnTitles: readonly string[],
  runningItem: Extract<RunningItem, { kind: "task" }> | undefined,
  lookup: SessionLookup,
): string | undefined {
  if (state === "done") return sanitizeOneLine(todo.done_reason);
  if (state === "working") {
    return activeActivitySummary(todo, runningItem, lookup);
  }
  const afterText = formatWaitingAfter(waitingOnTitles);
  if (afterText) return afterText;
  return externalPrOrWaitSummary(todo) ?? sanitizeOneLine(todo.supervision?.progress?.text);
}

function stepOrder(state: OverviewStep["state"]): number {
  switch (state) {
    case "done":
      return 0;
    case "working":
      return 1;
    case "queued":
      return 2;
    case "interrupted":
    case "failed":
    case "waiting":
    case "needs_you":
      return 3;
    case "open":
      return 4;
    case "not_started":
      return 5;
    case "shelved":
      return 6;
  }
}

/**
 * Partitions the top-level In progress rows, preserving order within each group and attaching prerequisite hints.
 */
export function partitionRunningDetails({ running, shelved = [], todos, sessions, lookup: inputLookup, plans, now,
  roots = trayTaskRoots([...running, ...shelved], todos),
}: RunningTrayInput): RunningDetailsPartition {
  const byId = new Map<string, Todo>();
  for (const td of todos) byId.set(td.id, td);
  for (const item of running) {
    if (item.kind === "task" && !byId.has(item.todo.id)) byId.set(item.todo.id, item.todo);
  }
  const shelvedIds = new Set<string>();
  for (const item of shelved) {
    if (item.kind === "task") shelvedIds.add(item.todo.id);
  }
  const lookup = inputLookup ?? makeSessionLookup([...sessions]);
  const working: RunningItem[] = [];
  const queued: QueuedRunningTask[] = [];
  const notStarted: RunningTask[] = [];

  for (const item of running) {
    if (item.kind === "agent") {
      working.push(item);
      continue;
    }
    if (roots.get(item.todo.id) !== item.todo.id) continue;
    const todo = byId.get(item.todo.id) ?? item.todo;
    if (isQueuedTodo(todo, { runningItem: item, byId, lookup, plans, shelvedIds, now })) {
      const waitingOnTitles = unmetPrerequisiteTitles(todo, byId);
      queued.push({
        item,
        waitingOnTitles,
        waitingAfter: formatWaitingAfter(waitingOnTitles),
      });
    } else if (isNotStartedTask(item, byId, plans)) {
      notStarted.push(item);
    } else {
      working.push(item);
    }
  }

  return { working, queued, notStarted, shelved: shelved.filter((item): item is RunningTask =>
    item.kind === "task" && roots.get(item.todo.id) === item.todo.id) };
}

/** What an In progress row opens onto (#24551): its subtasks as steps, else its live Agent's checklist.
 *  A row with none of these and nothing of the Agent's own words to show does not open. */
export interface RowSteps {
  steps: OverviewStep[];
  /** The live checklist of the row's own Agent, when the task has no `part_of` subtasks. */
  planItems?: PlanStep[];
  /** The row's own Agent was interrupted or failed: its checklist's step under way no longer moves. */
  stopped?: StoppedState;
}

/** A task whose Agent stopped before it was done: interrupted, or failed (to start or while running). */
export type StoppedState = "interrupted" | "failed";

function stoppedState(status: string | undefined): StoppedState | undefined {
  return status === "interrupted" || status === "failed" ? status : undefined;
}

interface StepContext {
  byId: ReadonlyMap<string, Todo>;
  runningByTodoId: ReadonlyMap<string, Extract<RunningItem, { kind: "task" }>>;
  lookup: SessionLookup;
  plans?: Record<string, TaskPlan>;
  shelvedIds: ReadonlySet<string>;
  now?: number;
}

/** A subtask's current state and what it is doing or waiting for. */
function subtaskStep(child: Todo, { byId, runningByTodoId, lookup, plans, shelvedIds, now }: StepContext): OverviewStep {
  const childRunning = runningByTodoId.get(child.id);
  const done = isTodoDone(child);
  const status = childRunning?.status ?? todoStatus(child, lookup);
  const stopped = done || isCancelled(child) ? undefined : stoppedState(status);
  const working = !done && !stopped && todoHasActiveAgent(child, childRunning, lookup);
  const waitingOnTitles = done ? [] : unmetPrerequisiteTitles(child, byId);
  const stepExternal = !done && !working && !stopped && isExternallyWaitingTodo(child, byId, lookup, now);
  const stepQueued = !done && !working && !stopped && !stepExternal && isQueuedTodo(child, { runningItem: childRunning, byId, lookup, plans, shelvedIds, now });
  let state: OverviewStep["state"] = "open";
  if (done) state = "done";
  else if (stopped) state = stopped;
  else if (working) state = "working";
  else if (shelvedIds.has(child.id)) state = "shelved";
  else if (status === "needs_you" || child.view?.section === "needs_you" || taskAwaitsDecision(child)) state = "needs_you";
  else if (stepQueued) state = "queued";
  else if (stepExternal) state = "waiting";
  else if (childRunning ? isNotStartedTask(childRunning, byId, plans) : status === "not_started") state = "not_started";
  return {
    todoId: child.id,
    manager: child.manager,
    title: child.title,
    state,
    statusText: deriveStepStatusText(child, state, waitingOnTitles, childRunning, lookup),
    waitingOnTitles,
  };
}

/**
 * The steps each root opens onto, including descendants through off-tray tasks. Other trays keep their own rows.
 * A task without subtasks shows its live Agent's checklist.
 */
export function buildRowSteps({ running, shelved = [], todos, sessions, lookup: inputLookup, plans, now,
  roots = trayTaskRoots([...running, ...shelved], todos),
}: RunningTrayInput): ReadonlyMap<string, RowSteps> {
  const byId = new Map<string, Todo>();
  for (const td of todos) byId.set(td.id, td);
  const runningByTodoId = new Map<string, Extract<RunningItem, { kind: "task" }>>();
  for (const item of running) {
    if (item.kind !== "task") continue;
    runningByTodoId.set(item.todo.id, item);
    if (!byId.has(item.todo.id)) byId.set(item.todo.id, item.todo);
  }
  const shelvedIds = new Set<string>();
  for (const item of shelved) {
    if (item.kind !== "task") continue;
    shelvedIds.add(item.todo.id);
    if (!byId.has(item.todo.id)) byId.set(item.todo.id, item.todo);
  }
  const lookup = inputLookup ?? makeSessionLookup([...sessions]);
  const context: StepContext = { byId, runningByTodoId, lookup, plans, shelvedIds, now };

  const childrenOf = new Map<string, Todo[]>();
  for (const td of byId.values()) {
    const parent = td.part_of?.trim();
    if (!parent || parent === td.id) continue;
    const list = childrenOf.get(parent);
    if (list) list.push(td);
    else childrenOf.set(parent, [td]);
  }

  const out = new Map<string, RowSteps>();
  for (const [id, root] of roots) {
    if (id !== root) continue;
    const todo = byId.get(id);
    if (!todo) continue;
    const visited = new Set([id]);
    const pending = [...(childrenOf.get(id) ?? [])];
    const steps: OverviewStep[] = [];
    for (const child of pending) {
      const childRoot = roots.get(child.id);
      if (visited.has(child.id) || (childRoot !== undefined && childRoot !== id)) continue;
      visited.add(child.id);
      for (const descendant of childrenOf.get(child.id) ?? []) pending.push(descendant);
      if (childRoot === id || (!isCancelled(child) && (isTodoDone(child) || !isShelvedTodo(child, undefined, lookup, shelvedIds, now)))) {
        steps.push(subtaskStep(child, context));
      }
    }
    steps.sort((a, b) => {
      const orderDiff = stepOrder(a.state) - stepOrder(b.state);
      if (orderDiff !== 0) return orderDiff;
      const timeDiff = (Date.parse(byId.get(a.todoId)?.created_at ?? "") || 0) - (Date.parse(byId.get(b.todoId)?.created_at ?? "") || 0);
      return timeDiff || a.todoId.localeCompare(b.todoId);
    });
    const planItems = steps.length ? [] : extractPlanItems(liveLeadSession(todo, lookup)?.plan);
    const stopped = planItems.length && !isTodoDone(todo) && !isCancelled(todo)
      ? stoppedState(runningByTodoId.get(id)?.status ?? todoStatus(todo, lookup)) : undefined;
    out.set(id, { steps, ...(planItems.length ? { planItems } : {}), ...(stopped ? { stopped } : {}) });
  }
  return out;
}
