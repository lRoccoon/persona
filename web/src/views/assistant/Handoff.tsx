// The card an Agent the conversation handed work to is drawn as (#5096): cindy's SessionHandoffCard in Persona's tokens.
// One card per Agent a dispatch started or a task took over, in the chat where it happened; a click opens that Agent's
// own page (lib/handoff.ts), never a panel. Before its Agent is up the card stands for the task: starting, or why it
// did not start, in plain words (lib/start-failure.ts; the task's Needs you row has Retry and Remove). It is the task's
// only card in the chat (#8237): a turn the model service cut off shows on it too, in place, with why.
import { createContext, lazy, Suspense } from "react";
import { openAgent, openTask } from "../../lib/handoff";
import { field, sentByPersona, startFailure, type DisplayLine, type FeedItem, type TaskPlan } from "../../lib/feed";
import { startFailureCardLine } from "../../lib/start-failure";
import { interruption, isSupersededFailedStart, todoStatusLabel, TODO_STATUS_INFO, type Todo, type TodoAgent, type TodoStatus } from "../../lib/todos";
import { stateOf, when } from "../../lib/format";
import { stateName, waitName } from "../../lib/state-labels";
import { taskSessionLookup, useStore, type State } from "../../lib/store";
import { PHONE, useMedia } from "../../lib/viewport";
import type { Session } from "../../lib/types";
import { cx, useNow } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { StatusMark } from "../../ui/StatusMark";
import { t } from "../../i18n";

// The hand-off list and its summary copy load with the first task in the transcript.
const LazyHandoffFeedRunImpl = lazy(() => import("./HandoffGroup").then((m) => ({ default: m.HandoffFeedRun })));
const LazyInboxForwardGroup = lazy(() => import("./InboxForwardGroup").then((m) => ({ default: m.InboxForwardGroup })));
const LazyInboxForwardLine = lazy(() => import("./InboxForwardGroup").then((m) => ({ default: m.InboxForwardLine })));
// The action and its strings load only for a task that has a report.
const LazyTaskResultStatus = lazy(() => import("./TaskResultStatus").then((m) => ({ default: m.TaskResultStatus })));

/** How the Agent came to the task (a `task` feed item's `wake`): started for it (New), running already when the task
 *  took it over (Already active), or closed and resumed by the hand-off's message (Resumed). A plan can start a new Agent (Started)
 *  or carry on an existing task (Continuation). */
export type HandoffWake = "created" | "started" | "active" | "resumed" | "continuation";

/** A `task` feed item's wake; anything else (none, an older hub) is New. */
export function feedWake(wake: string | undefined): HandoffWake {
  return wake === "active" || wake === "resumed" ? wake : "created";
}

/** Why a task's Agent did not start, from the hub's words on the to-do, its plan or the Agent's row. */
export function whyNotStarted(todo: Todo, plans: Record<string, TaskPlan>): string | undefined {
  return startFailure(todo, plans) ?? todo.agents?.find((a) => a.start_error)?.start_error;
}

/** How long after a hand-off's first Agent another counts as handed off with it (the plan's several Agents, a retry): one
 *  linked later (a new Agent after every one stopped, #4754; a plan that continues the to-do, #11854) has its own card
 *  where that happened. */
const SAME_HANDOFF_MS = 120_000;
/** How long before a standalone task line an Agent may be linked and still be that line's: the line is written just
 *  after the link (agent_start, a takeover). A plan line takes none: it is written before its Agents start, so an Agent
 *  linked before it is an earlier hand-off's (a previous continuation's, however recent). */
export const TASK_LINE_SLACK_MS = 30_000;

/** The Agents a card stands for (#11854). `since`: the time of the card's feed line, which anchors it to the first
 *  Agents linked from then on, so a card under an older message keeps the Agents that started then and one under the
 *  newest plan has the plan's own, never an older one while its Agent is starting (none, and the card says so).
 *  Without an anchor (or with nothing linked since, for a task that took over a running Agent or a plan a later one
 *  continued): the newest batch still linked, else the Agent released last. `slack`: how long before `since` an Agent
 *  may be linked and still count (TASK_LINE_SLACK_MS for a task line; none for a plan line, so a previous
 *  continuation's Agent linked just before the plan never stands in for the plan's own). */
export function handoffAgents(agents: TodoAgent[], since?: string, fallback = true, slack = 0): TodoAgent[] {
  const started = agents.filter((a) => !a.start_error);
  const at = (a: TodoAgent) => Date.parse(a.linked_at);
  const anchor = since ? Date.parse(since) : NaN;
  if (Number.isFinite(anchor) && started.every((a) => Number.isFinite(at(a)))) {
    const after = started.filter((a) => at(a) >= anchor - slack);
    if (after.length > 0) {
      const first = Math.min(...after.map(at));
      return after.filter((a) => at(a) - first <= SAME_HANDOFF_MS);
    }
    if (!fallback) return [];
  }
  const time = (a: TodoAgent) => Date.parse(a.linked_at) || 0;
  const current = started.filter((a) => !a.released_at);
  if (current.length > 0) {
    const last = Math.max(...current.map(time));
    return current.filter((a) => last - time(a) <= SAME_HANDOFF_MS);
  }
  const released = (a: TodoAgent) => Date.parse(a.released_at ?? "") || time(a);
  const latest = started.reduce<TodoAgent | undefined>((best, a) => (!best || released(a) > released(best) ? a : best), undefined);
  return latest ? [latest] : [];
}

/** What one card stands for; flat, so a list of them built by a store selector compares field by field. */
export interface Handoff {
  /** Unique among the cards of one feed line. */
  key: string;
  /** The task's title: the card's until its Agent's session has one. */
  title: string;
  wake: HandoffWake;
  /** The Agent's computer and session; none while the task has no Agent yet. */
  mid?: string;
  sid?: string;
  /** What the to-do calls its Agent, before the session list has it. */
  agentTitle?: string;
  /** The to-do the task is, once there is one. */
  todo?: string;
  /** Why the task did not start (no Agent), as the hub said it; the card says it in plain words. */
  failure?: string;
  placementWait?: string;
  quotaNote?: string;
  /** Waiting on unmet `after` prerequisite tasks before an Agent can start. */
  waitingPrerequisites?: boolean;
  /** Formatted second-line hint naming the unmet prerequisite tasks. */
  waitingPrerequisiteLine?: string;
  /** Full joined prerequisite titles for the row tooltip. */
  waitingPrerequisiteTitles?: string;
  /** Launch claimed or prerequisites just cleared; show starting even while the to-do view still reads "queued". */
  startingFromQueue?: boolean;
  /** The task has no Agent and never will: closed before one started, or removed since (no `todo`). */
  ended?: boolean;
  /** Covered by an existing or replacement to-do (superseded failed start or plan overlap), or skipped in a plan. */
  covered?: boolean;
  /** Plan task was skipped without a covering to-do target. */
  skipped?: boolean;
  /** Plan task was skipped/covered before dispatch rather than started. */
  planSkipped?: boolean;
  /** Covering to-do id to open when clicked. */
  coveredTodoId?: string;
  /** Covering to-do title, when known. */
  coveredTodoTitle?: string;
  taskStatus?: TodoStatus;
}

/** A task's cards: one per Agent the hand-off went to (handoffAgents), or one for the task while it has none: starting,
 *  why it did not start, covered by another task, or gone (removed since). `planned`: the plan's task, for its title and error before the to-do
 *  arrives (or after it was removed); `superseded`: a later plan continues its to-do, so with no Agent of its own the
 *  card shows the to-do's latest rather than starting for ever. `loaded`: the to-do list is in, so a to-do it lacks is
 *  gone rather than on its way. `since`: the card's feed line's time; `slack`: how long before it its Agents may be linked
 *  (TASK_LINE_SLACK_MS for a standalone task line, none for a plan's). */
export function taskHandoffs(todo: Todo | undefined, planned: { key: string; title: string; error?: string; todoId?: string; superseded?: boolean; coveredBy?: { id?: string; title?: string }; placementWait?: string; quotaNote?: string; waitingPrerequisites?: boolean; waitingPrerequisiteLine?: string; waitingPrerequisiteTitles?: string; startingFromQueue?: boolean } | undefined, wake: HandoffWake, plans: Record<string, TaskPlan>, loaded = true, since?: string, slack = 0): Handoff[] {
  // a task made of a running Agent, or resumed: its Agent may be linked before the line; one a plan started never is
  const shown = handoffAgents(todo?.agents ?? [], since, wake === "active" || wake === "resumed" || Boolean(planned?.superseded), slack);
  if (todo && shown.length > 0) {
    return shown.map((a) => ({ key: `${a.machine_id}/${a.session_id}`, title: todo.title, wake, mid: a.machine_id, sid: a.session_id, agentTitle: a.title, todo: todo.id, quotaNote: planned?.quotaNote }));
  }
  const viewSuperseded = Boolean(todo && isSupersededFailedStart(todo));
  if (viewSuperseded || planned?.coveredBy) {
    const targetId = todo?.view?.line?.args?.todo_id?.trim() || planned?.coveredBy?.id?.trim() || undefined;
    const targetTitle = todo?.view?.line?.args?.todo_title?.trim() || planned?.coveredBy?.title?.trim() || undefined;
    return [{
      key: todo ? `todo:${todo.id}` : (planned?.key ?? "task"),
      title: todo?.title ?? planned?.title ?? "",
      wake: wake === "started" ? "created" : wake,
      todo: todo?.id,
      covered: true,
      coveredTodoId: targetId,
      coveredTodoTitle: targetTitle,
    }];
  }
  const failure = ((todo ? whyNotStarted(todo, plans) : undefined) ?? planned?.error)?.trim();
  const ended = !failure && (todo ? Boolean(todo.done_at) : Boolean(planned?.todoId) && loaded);
  const waitingPrerequisites = !ended && !failure && Boolean(planned?.waitingPrerequisites);
  return [{
    key: todo ? `todo:${todo.id}` : (planned?.key ?? "task"),
    title: todo?.title ?? planned?.title ?? "",
    wake: wake === "started" ? "created" : wake,
    todo: todo?.id,
    failure: failure || undefined,
    ended: ended || undefined,
    placementWait: !ended && !failure ? planned?.placementWait : undefined,
    quotaNote: failure ? undefined : planned?.quotaNote,
    waitingPrerequisites: waitingPrerequisites || undefined,
    waitingPrerequisiteLine: waitingPrerequisites ? planned?.waitingPrerequisiteLine : undefined,
    waitingPrerequisiteTitles: waitingPrerequisites ? planned?.waitingPrerequisiteTitles : undefined,
    startingFromQueue: !ended && !failure && !waitingPrerequisites && planned?.startingFromQueue ? true : undefined,
  }];
}

/** cindy's short id: the first 8 and last 4 characters ("83639512…7ed0"). Only in the card's tooltip: the Assistant's
 *  chat keeps ids out of sight (super rule 4). */
export function shortSessionId(id: string): string {
  return id.length <= 13 ? id : `${id.slice(0, 8)}…${id.slice(-4)}`;
}

/** The Agent's session as the store has it now, including open-task rows paged outside sessionSummaries. */
export function sessionIn(s: State, mid: string, sid: string): Session | undefined {
  return taskSessionLookup(s)(mid, sid);
}

/** "last active 3 minutes ago", from the Agent's latest step or update; undefined without either. `compact`: a phone's
 *  narrow card, where the time alone follows the history mark ("3 min. ago"). */
export function lastActive(session: Pick<Session, "activity_at" | "updated_at"> | undefined, now = Date.now(), compact = false): string | undefined {
  const at = session?.activity_at || session?.updated_at;
  const ts = at ? Date.parse(at) : NaN;
  if (!Number.isFinite(ts)) return undefined;
  if (compact) return when(at, now) || undefined;
  if (now - ts < 45_000) return t("assistant-tasks.handoff_active_now");
  const words = when(at, now);
  return words ? t("assistant-tasks.handoff_last_active", { when: words }) : undefined;
}

/** `row`: one row of a hand-off group's card (HandoffGroup.tsx), no card of its own, its open arrow on hover. */
export function HandoffCard({ handoff, row, carriedOver }: { handoff: Handoff; row?: boolean; carriedOver?: boolean }) {
  const { mid, sid, todo, failure, wake } = handoff;
  const agent = mid && sid ? { mid, sid } : undefined;
  const session = useStore((s) => (agent ? sessionIn(s, agent.mid, agent.sid) : undefined));
  const todoItem = useStore((s) => (todo ? s.todos.find((x) => x.id === todo) : undefined));
  const covered = !agent && Boolean(handoff.covered || (todoItem && isSupersededFailedStart(todoItem)));
  const coveredTargetId = covered ? (handoff.coveredTodoId || todoItem?.view?.line?.args?.todo_id?.trim() || undefined) : undefined;
  const coveredFallbackTitle = useStore((s) =>
    covered && coveredTargetId && !handoff.coveredTodoTitle && !todoItem?.view?.line?.args?.todo_title
      ? s.todos.find((x) => x.id === coveredTargetId)?.title
      : undefined,
  );
  const coveredTargetTitle = covered
    ? (handoff.coveredTodoTitle || todoItem?.view?.line?.args?.todo_title?.trim() || coveredFallbackTitle?.trim() || undefined)
    : undefined;
  const result = todoItem?.result_report;
  const closed = Boolean(todoItem?.done_at);
  const linkedAgent = agent ? todoItem?.agents?.find((a) => a.machine_id === agent.mid && a.session_id === agent.sid) : undefined;
  useNow(60_000, Boolean(agent)); // "last active" moves on by the minute
  // the task's own words lead (P6 N1, the owner 2026-12-06): the Agent's session title, often a branch-like code
  // name, is in the row's tooltip and on the Agent's page
  const agentTitle = session?.title?.trim() || handoff.agentTitle?.trim() || "";
  const title = handoff.title?.trim() || agentTitle || t("assistant-tasks.task_fallback");
  const interactive = Boolean(agent || (covered ? (coveredTargetId || todo) : todo));
  // the chip says only where the Agent came from (P6 N2, the owner 2026-12-06): it was running already, or it carries
  // on a task. New, Started and Resumed said what the state column says, so they are gone.
  const fromBefore = wake === "active" || wake === "continuation";
  const badge = !carriedOver && !covered && fromBefore ? t(`assistant-tasks.handoff_wake_${wake}`) : undefined;
  const open = () => {
    if (agent) openAgent(agent.mid, agent.sid);
    else if (covered && coveredTargetId) openTask(coveredTargetId);
    else if (todo) openTask(todo);
  };
  const state = session ? stateOf(session) : undefined;
  const reason = todoItem?.view?.reason;
  const queued = reason === "queued";
  const placement = handoff.placementWait;
  const closedFallback = !session && closed;
  // a turn the model service cut off, while the task is open: the card says so with why (the row in Needs you continues it)
  const cut = !closed ? interruption(session) : undefined;
  const phone = useMedia(PHONE);
  const fallbackAt = (session || closed || linkedAgent?.released_at)
    ? [todoItem?.done_at, linkedAgent?.released_at, todoItem?.updated_at, linkedAgent?.linked_at]
      .find((ts): ts is string => Boolean(ts && Number.isFinite(Date.parse(ts))))
    : undefined;
  const active = lastActive(session, Date.now(), phone) ?? (fallbackAt ? lastActive({ updated_at: fallbackAt }, Date.now(), phone) : undefined);
  // A progress row (P6 Q3, the owner 2026-12-06): the state's mark, the title, a second line saying when it last moved
  // or what holds it, the state word in a right-hand column and a fixed end slot (task-cards.md §3.2, D1)
  const doneMark = <StatusMark state="done" size="sm" label={false} />;
  const quietMark = <StatusMark state="idle" size="sm" label={false} />;
  const errorMark = <StatusMark state="error" size="sm" label={false} />;
  let mark = quietMark;
  let word: string | undefined;
  let wordState: string | undefined;
  let wordTone = "text-ink-2";
  let sub: React.ReactNode = null;
  let finished = false;
  if (carriedOver) {
    word = todoItem && handoff.taskStatus ? todoStatusLabel(todoItem, handoff.taskStatus) : handoff.ended ? t("assistant-tasks.handoff_gone") : undefined;
    wordState = handoff.taskStatus;
  } else if (agent) {
    const time = active ?? t("assistant-tasks.handoff_not_active");
    if (cut) {
      mark = errorMark;
      word = TODO_STATUS_INFO.interrupted.label;
      wordTone = "font-medium text-red";
      sub = <span data-handoff-interrupted className="min-w-0 truncate text-red">{cut.reason}</span>;
    } else if (state) {
      mark = <StatusMark state={state} size="sm" label={false} />;
      word = stateName(state);
      wordState = state;
      if (state === "needs_you") wordTone = "font-medium text-status-needs-ink";
      sub = <span className="min-w-0 truncate">{time}</span>;
    } else if (closedFallback) {
      mark = doneMark;
      word = TODO_STATUS_INFO.done.label;
      wordState = "done";
      finished = true;
      sub = <span className="min-w-0 truncate">{time}</span>;
    } else {
      // linked, its session not in yet: the state column says what the "Started" chip used to (D1, "Starting")
      word = t("assistant-tasks.starting_agent");
      wordState = "starting";
      sub = active ? <span className="min-w-0 truncate">{active}</span> : null;
    }
  } else if (covered) {
    sub = (
      <span data-handoff-state="covered" className="min-w-0 truncate">
        {handoff.skipped && !coveredTargetId && !coveredTargetTitle
          ? t("assistant-tasks.handoff_skipped")
          : coveredTargetTitle
            ? t("assistant-tasks.handoff_covered_by", { title: coveredTargetTitle })
            : t("assistant-tasks.handoff_covered")}
      </span>
    );
    mark = doneMark;
  } else if (failure) {
    mark = errorMark;
    word = stateName("failed");
    wordTone = "font-medium text-red";
    sub = <span data-handoff-failure className="min-w-0 break-words text-red">{startFailureCardLine(failure, interactive)}</span>;
  } else if (handoff.ended) {
    sub = <span className="min-w-0 truncate text-ink-3">{todo ? t("assistant-tasks.handoff_closed") : t("assistant-tasks.handoff_gone")}</span>;
  } else if (handoff.waitingPrerequisites) {
    word = waitName("prerequisite");
    wordState = "waiting_prerequisites";
    sub = handoff.waitingPrerequisiteLine ? (
      <span data-handoff-prerequisites title={handoff.waitingPrerequisiteTitles} className="min-w-0 truncate">
        {handoff.waitingPrerequisiteLine}
      </span>
    ) : null;
  } else if (handoff.startingFromQueue && !placement) {
    word = t("assistant-tasks.starting_agent");
    wordState = "starting";
  } else if (queued || placement) {
    word = queued ? stateName("queued") : undefined;
    wordState = queued ? "queued" : undefined;
    sub = placement ? <span className="min-w-0 break-words">{placement}</span> : null;
  } else {
    word = reason === "rest" ? stateName("not_started") : t("assistant-tasks.starting_agent");
    wordState = reason === "rest" ? "not_started" : "starting";
  }
  const body = (
    <>
      <span data-handoff-mark className="flex size-5 shrink-0 items-center justify-center">{mark}</span>
      <span className="flex min-w-0 flex-1 flex-col gap-0.5">
        <span className="flex min-w-0 items-center gap-2">
          <span className="min-w-0 truncate text-meta leading-5 font-medium text-ink">{title}</span>
          {badge && (
            // the design system's quiet chip (an outlined, upper-case black pill read as an alarm, the owner 2026-12-04)
            <span data-handoff-wake={wake} className="shrink-0 rounded-chip bg-field px-1.5 py-px text-submeta font-medium whitespace-nowrap text-ink-2">
              {badge}
            </span>
          )}
        </span>
        {sub && (carriedOver || !result) && <span className="flex min-w-0 items-center gap-1.5 text-label leading-4 text-ink-2">{sub}</span>}
        {handoff.quotaNote && <span className="break-words text-label text-ink-2">{handoff.quotaNote}</span>}
      </span>
      {word && <span data-handoff-state={wordState} className={cx("max-w-[40%] shrink-0 truncate text-label", wordTone)}>{word}</span>}
      {interactive && (
        <span data-handoff-slot className="flex size-5 shrink-0 items-center justify-center">
          <Icon name={finished ? "check" : "chevronRight"} size={14} stroke={2.2} className={finished ? "text-green" : "text-ink-3 transition-colors group-hover:text-ink"} />
        </span>
      )}
    </>
  );
  // one row: in a group's card a hairline between rows (HandoffGroup.tsx); alone, the same row in a card of its own
  const look = cx(
    "flex min-h-11 w-full min-w-0 items-center gap-2.5 px-3.5 py-2 text-left transition-colors hover:bg-hover",
    !row && "rounded-card bg-surface shadow-card",
  );
  const data = { "data-handoff-card": agent ? `${agent.mid}/${agent.sid}` : todo ? `todo:${todo}` : handoff.key };
  if (!interactive) return <div {...data} className={look}>{body}</div>;
  const card = (
    <button
      type="button"
      {...data}
      title={agent ? `${agentTitle || title} · ${shortSessionId(agent.sid)}` : title}
      onClick={open}
      className={cx(look, result && "shadow-none", row ? "group focus-visible:outline-none focus-visible:bg-hover" : "group focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ink focus-visible:ring-offset-2 focus-visible:ring-offset-canvas")}
    >
      {body}
    </button>
  );
  if (!result || !todoItem) return card;
  return (
    <div data-task-result-surface="card" className={row ? "min-w-0" : "min-w-0 rounded-card bg-surface shadow-card"}>
      {card}
      <div className="px-3.5 pb-2.5 pl-11">
        <Suspense fallback={result.reason && <span className="text-label text-ink-2">{result.reason}</span>}>
          <LazyTaskResultStatus todo={todoItem} />
        </Suspense>
      </div>
    </div>
  );
}

/** How many hand-offs share one card under a head that counts them (#17766; two since P6 N3, the owner 2026-12-06):
 *  one is a row in a card of its own. */
export const HANDOFF_COLLAPSE_MIN = 2;

/** Scoped expand/collapse memory for hand-off groups inside a conversation so a live batch growing from a single feed
 *  item into a consecutive run keeps the user's toggle without leaking across conversations or tests. */
export const HandoffGroupStateContext = createContext<Map<string, boolean> | null>(null);

/** The to-do plan task i ran on: its todo_id, or, once a later plan continued that to-do and cleared it (#11854), the
 *  one it continued or reused, else the one only this task can have made (the to-do keeps the plan it came from). A
 *  task that failed to start keeps none: its card says why. */
export function planTaskTodo(plan: TaskPlan, i: number, todos: Todo[]): string | undefined {
  const task = plan.tasks[i];
  if (!task) return undefined;
  if (task.todo_id) return task.todo_id;
  if (task.error || plan.state !== "started") return undefined;
  if (task.continues || task.reuse_todo) return task.continues || task.reuse_todo;
  const bare = plan.tasks.filter((x) => !x.todo_id && !x.error && !x.continues && !x.reuse_todo);
  const held = new Set(plan.tasks.map((x) => x.todo_id || x.continues || x.reuse_todo).filter(Boolean));
  const made = todos.filter((x) => x.plan_id === plan.id && !held.has(x.id));
  return bare.length === 1 && made.length === 1 ? made[0]!.id : undefined;
}

export type GroupedDisplayLine =
  | DisplayLine
  | { kind: "handoff_run"; id: string; items: FeedItem[] }
  | { kind: "inbox_forward_run"; id: string; items: FeedItem[] };

const isHandoffFeedKind = (item: FeedItem) => item.kind === "plan" || item.kind === "task";

export const isMainHandover = (item: FeedItem) => item.kind === "task" && item.body?.reason === "handover";

/** Whether a feed item is an inbox auto-forward audit notice (`recordTodoForwardAudit`, `todo_forward_status`). */
export function isInboxAutoForward(item: FeedItem): boolean {
  if (!sentByPersona(item)) return false;
  if (field(item, "todo_forward_status")) return true;
  const text = field(item, "text") ?? "";
  return text.startsWith("Inbox auto-forward (");
}

/** Coalesces consecutive plan/task cards and inbox auto-forward notices, including single carried-over tasks. */
export function groupAssistantLines(lines: readonly DisplayLine[]): GroupedDisplayLine[] {
  const out: GroupedDisplayLine[] = [];
  let i = 0;
  while (i < lines.length) {
    const cur = lines[i]!;
    if (cur.kind === "feed" && isHandoffFeedKind(cur.item)) {
      let j = i + 1;
      while (j < lines.length) {
        const next = lines[j]!;
        if (next.kind === "feed" && isHandoffFeedKind(next.item)) j++;
        else break;
      }
      if (j - i >= 2 || isMainHandover(cur.item)) {
        out.push({
          kind: "handoff_run",
          id: cur.id,
          items: lines.slice(i, j).map((d) => (d as Extract<DisplayLine, { kind: "feed" }>).item),
        });
        i = j;
        continue;
      }
    }
    if (cur.kind === "feed" && isInboxAutoForward(cur.item)) {
      let j = i + 1;
      while (j < lines.length) {
        const next = lines[j]!;
        if (next.kind === "feed" && isInboxAutoForward(next.item)) j++;
        else break;
      }
      if (j - i >= 2) {
        out.push({
          kind: "inbox_forward_run",
          id: cur.id,
          items: lines.slice(i, j).map((d) => (d as Extract<DisplayLine, { kind: "feed" }>).item),
        });
        i = j;
        continue;
      }
    }
    out.push(cur);
    i++;
  }
  return out;
}

export function HandoffFeedRun({ items, renderOther }: { items: readonly FeedItem[]; renderOther?: (item: FeedItem) => React.ReactNode }) {
  return (
    <Suspense fallback={null}>
      <LazyHandoffFeedRunImpl items={items} renderOther={renderOther} />
    </Suspense>
  );
}

export function InboxForwardFeedRun({ items }: { items: readonly FeedItem[] }) {
  return (
    <Suspense fallback={null}>
      <LazyInboxForwardGroup items={items} groupKey={items[0]?.id} />
    </Suspense>
  );
}

export function InboxForwardFeedLine({ item, title, onOpenTask }: { item: FeedItem; title: string; onOpenTask?: () => void }) {
  return (
    <Suspense fallback={null}>
      <LazyInboxForwardLine item={item} title={title} onOpenTask={onOpenTask} />
    </Suspense>
  );
}
