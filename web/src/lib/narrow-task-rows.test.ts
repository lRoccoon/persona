// Narrow Core rows (`GET /api/v1/tasks` summaries, #38519) against the wide `/todos` row of the same task (#38999).
// Each case is one task as the manager projects it twice: the To-dos row with its Agents, view, supervision and home,
// and the summary `task/projection.Summary` makes of the same facts (phase, and why it works, idles or needs the owner).
// A narrow row whose Agents are not at hand must read the way the wide row reads: status, words, section, trays, badge.
import { describe, expect, it } from "vitest";
import type { TaskSummary } from "../features/tasks/types";
import { assistantEntries, type AssistantEntries } from "./assistant-entries";
import { buildRowSteps, partitionRunningDetails } from "./assistant-overview";
import { computeConversationSubtaskStatuses } from "./conversation-subtask-status";
import { withTrayRunning } from "./conversation-tray";
import type { ConversationTray } from "./conversation-tray-wire";
import type { FeedItem, TaskPlan } from "./feed";
import { beingStarted } from "./start-retry";
import { stateName, waitName } from "./state-labels";
import { agentRowKey } from "./task-row-status";
import { enrichDomainTaskRows, taskSummaryToTodo, withLinkedAgents } from "./todo-domain-wire";
import { ownerNeeds, todoBucket, triage } from "./todo-triage";
import { todoLook } from "./todo-wait-reason";
import { dockAgents, isClosedForHistory, isSupersededFailedStart, makeSessionLookup, shownStatus, todoStatus, type SessionLookup, type Todo } from "./todos";
import type { Session } from "./types";
import { applyCompleteSessions, assistantSessionRows, getState, putTodo, reset, taskSessionLookup } from "./store";
import { taskHandoffs } from "../views/assistant/HandoffGroup";

const NOW = Date.parse("2026-12-23T10:00:00Z");
const at = (minutesAgo: number) => new Date(NOW - minutesAgo * 60_000).toISOString();
const MAIN = "conv_main";
const DIR = "conv_direction";

const session = (id: string, todo: string | undefined, over: Partial<Session> = {}): Session =>
  ({ machine_id: "mac", session_id: id, manager: "m1", title: id, cwd: "/work", status: "idle", state: "idle", updated_at: at(5),
    ...(todo ? { todo: { id: todo, title: todo } } : {}), ...over }) as Session;
const agent = (id: string) => ({ machine_id: "mac", session_id: id, linked_at: at(60) });
const wide = (id: string, over: Partial<Todo>): Todo =>
  ({ id, title: id, manager: "m1", created_at: at(120), updated_at: at(10), origin: DIR, item_type: "task", ...over }) as Todo;
const narrow = (id: string, over: Partial<TaskSummary>): TaskSummary =>
  ({ id, title: id, manager: "m1", created_at: at(120), updated_at: at(10), effective_direction_id: DIR, ...over }) as unknown as TaskSummary;

interface Case { name: string; full: Todo; summary: TaskSummary; sessions: Session[] }

const CASES: Case[] = [
  {
    name: "running",
    full: wide("t_run", { agents: [agent("s_run")], view: { phase: "working", section: "working", reason: "agent_running", rank: 0 } }),
    summary: narrow("t_run", { phase: "working", working: { reason: "running" } }),
    sessions: [session("s_run", "t_run", { state: "working", status: "working" })],
  },
  {
    name: "starting",
    full: wide("t_start", { agents: [agent("s_start")], view: { phase: "working", section: "working", reason: "starting", rank: 0, since: at(1) } }),
    summary: narrow("t_start", { phase: "working", working: { reason: "starting", since: at(1) } }),
    sessions: [session("s_start", "t_start", { state: "working", status: "starting", starting: true })],
  },
  {
    name: "queued",
    full: wide("t_queue", { agents: [], view: { phase: "todo", section: "todo", reason: "queued", rank: 0, since: at(3) } }),
    summary: narrow("t_queue", { phase: "idle", idle: { reason: "queued", since: at(3) } }),
    sessions: [],
  },
  {
    name: "background",
    full: wide("t_bg", { agents: [agent("s_bg")], view: { phase: "working", section: "working", reason: "background", rank: 0, since: at(4) } }),
    summary: narrow("t_bg", { phase: "working", working: { reason: "background", since: at(4) } }),
    sessions: [session("s_bg", "t_bg", { state: "working", status: "working", background_working: true })],
  },
  {
    name: "idle, stopped",
    full: wide("t_idle", { agents: [agent("s_idle")], seen_at: at(30), view: { phase: "todo", section: "todo", reason: "finished_seen", rank: 0, since: at(40) } }),
    summary: narrow("t_idle", { phase: "idle", idle: { reason: "stopped", since: at(40) } }),
    sessions: [session("s_idle", "t_idle")],
  },
  {
    name: "not started",
    full: wide("t_new", { agents: [], view: { phase: "todo", section: "todo", reason: "rest", rank: 0 } }),
    summary: narrow("t_new", { phase: "idle", idle: { reason: "not_started" } }),
    sessions: [],
  },
  {
    name: "done in the last day",
    full: wide("t_done", { agents: [agent("s_done")], done_at: at(30), view: { phase: "done", section: "done", reason: "completed", rank: 0 } }),
    summary: narrow("t_done", { phase: "done", done_at: at(30) }),
    sessions: [session("s_done", undefined)],
  },
  {
    name: "its supervisor reviewing the result",
    full: wide("t_rev", { agents: [agent("s_rev")], supervision: { supervisor: DIR, state: "pending_review" },
      view: { phase: "working", section: "working", reason: "persona_working", rank: 0 } }),
    summary: narrow("t_rev", { phase: "working", working: { reason: "reviewing", since: at(6) } }),
    sessions: [session("s_rev", "t_rev", { state: "unread" })],
  },
  {
    name: "its Agent asks, no detail read",
    full: wide("t_ask", { agents: [agent("s_ask")], view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 } }),
    summary: narrow("t_ask", { phase: "needs_you", needs: { kind: "question", since: at(2) } }),
    sessions: [session("s_ask", "t_ask", { state: "needs_you", status: "blocked" })],
  },
  {
    name: "its Agent waits in its terminal, no detail read",
    full: wide("t_term", { agents: [agent("s_term")], view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 } }),
    summary: narrow("t_term", { phase: "needs_you", needs: { kind: "terminal", since: at(2) } }),
    sessions: [session("s_term", "t_term", { state: "needs_you", status: "blocked" })],
  },
  {
    name: "settled supervised finish, unseen (judge unable to assess)",
    full: wide("t_fin", {
      agents: [agent("s_fin")],
      supervision: { supervisor: DIR, state: "" },
      check: { verdict: "waiting", reason: "the judge model is not configured", at: at(30) },
      view: { phase: "ready", section: "just_finished", reason: "finished_unseen", rank: 0, since: at(30) },
    }),
    summary: narrow("t_fin", { phase: "idle", idle: { reason: "finished", since: at(30) } }),
    sessions: [session("s_fin", "t_fin", { state: "unread" })],
  },
  {
    name: "first message not sent waits on the owner",
    full: wide("t_first", {
      agents: [agent("s_first")],
      view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 },
    }),
    summary: narrow("t_first", { phase: "needs_you", needs: { kind: "question", since: at(2) } }),
    sessions: [session("s_first", "t_first", { state: "idle", status: "idle", awaiting_first_message: true })],
  },
  {
    name: "the owner's check, no detail read",
    full: wide("t_check", { agents: [agent("s_check")], supervision: { supervisor: DIR, state: "user_check" },
      view: { phase: "ready", section: "just_finished", reason: "verify", rank: 0 } }),
    summary: narrow("t_check", { phase: "pending_review" }),
    sessions: [session("s_check", "t_check")],
  },
  {
    name: "a failed start the owner retries",
    full: wide("t_fail", { agents: [], done_at: at(15), start_error: "The computer is offline",
      view: { phase: "needs_you", section: "needs_you", reason: "failed_start", rank: 0 } }),
    summary: narrow("t_fail", { phase: "needs_you", needs: { kind: "retry", since: at(15) }, done_at: at(15), failed_start_superseded: false }),
    sessions: [],
  },
  {
    name: "a failed start its supervisor handles",
    full: wide("t_sfail", { agents: [], done_at: at(15), start_error: "The computer is offline", supervision: { supervisor: DIR, state: "" },
      view: { phase: "working", section: "working", reason: "persona_working", rank: 0 } }),
    summary: narrow("t_sfail", { phase: "idle", idle: { reason: "start_failed", since: at(15) }, done_at: at(15), failed_start_superseded: false }),
    sessions: [],
  },
  {
    name: "put off to Someday",
    full: wide("t_someday", { agents: [], someday_until: at(-60 * 24 * 30), view: { phase: "someday", section: "someday", reason: "deferred", rank: 0 } }),
    summary: narrow("t_someday", { phase: "idle" }),
    sessions: [],
  },
  {
    name: "held by its supervisor, no Agent",
    full: wide("t_held", { agents: [], supervision: { supervisor: DIR, state: "parked" }, wait: { kind: "parked", reason: "Waits for the vendor" },
      view: { phase: "waiting", section: "waiting", reason: "parked", rank: 0 } }),
    summary: narrow("t_held", { phase: "waiting", wait: { kind: "parked", reason: "Waits for the vendor" } }),
    sessions: [],
  },
  {
    name: "handed out by the main conversation",
    full: wide("t_main", { origin: MAIN, agents: [agent("s_main")], view: { phase: "working", section: "working", reason: "agent_running", rank: 0 } }),
    summary: narrow("t_main", { phase: "working", working: { reason: "running" }, effective_direction_id: undefined }),
    sessions: [session("s_main", "t_main", { state: "working", status: "working" })],
  },
  {
    name: "done, handed out by the main conversation",
    full: wide("t_main_done", { origin: MAIN, agents: [agent("s_main_done")], done_at: at(30), view: { phase: "done", section: "done", reason: "completed", rank: 0 } }),
    summary: narrow("t_main_done", { phase: "done", done_at: at(30), effective_direction_id: undefined }),
    sessions: [session("s_main_done", undefined)],
  },
];

const sessions = CASES.flatMap((c) => c.sessions);
const lookup = makeSessionLookup(sessions);
const fullRows = CASES.map((c) => c.full);
// the store's rows: the summaries as the backbone folds them, no detail read answered (the floor rows)
const thinRows = enrichDomainTaskRows(CASES.map((c) => c.summary), new Map());
const thin = (id: string) => thinRows.find((row) => row.id === id)!;
const full = (id: string) => fullRows.find((row) => row.id === id)!;
// the main conversation's feed names the tasks it handed out
const mainFeed: FeedItem[] = [
  { id: "f_main", conversation: MAIN, at: at(100), kind: "task", ref: "t_main" },
  { id: "f_main_done", conversation: MAIN, at: at(100), kind: "task", ref: "t_main_done" },
];

function reading(todo: Todo, rows: SessionLookup = lookup) {
  const status = todoStatus(todo, rows);
  return {
    shown: shownStatus(todo, status),
    label: todoLook(todo, status, undefined, undefined, NOW).label,
    section: triage(todo, rows, NOW).section,
    bucket: todoBucket(todo, rows, NOW),
  };
}

function placement(entries: AssistantEntries, id: string): string {
  const lists = ["needsYou", "verify", "running", "shelved", "parked", "review", "finished"] as const;
  return lists.filter((key) => (entries[key] as { kind: string; todo?: Todo }[]).some((item) => item.kind === "task" && item.todo?.id === id)).join("+") || "none";
}

function trays(rows: Todo[], conversation: string, feed: FeedItem[] = []) {
  return assistantEntries({ conversation, main: MAIN, todos: rows, sessions, interactions: [], plans: {}, feed, now: NOW });
}

describe("a narrow row whose Agents are not at hand reads as its To-dos row", () => {
  const same = CASES.filter((c) => c.name !== "done, handed out by the main conversation" && c.name !== "settled supervised finish, unseen (judge unable to assess)");
  it.each(same.map((c) => [c.name, c] as const))("%s", (_name, c) => {
    expect(reading(thin(c.full.id))).toEqual(reading(c.full));
  });

  it("names the six states the sidebar and the trays draw, none of them Not started", () => {
    expect(todoStatus(thin("t_run"), lookup)).toBe("working");
    expect(todoStatus(thin("t_start"), lookup)).toBe("working");
    expect(todoStatus(thin("t_queue"), lookup)).toBe("queued");
    expect(todoStatus(thin("t_bg"), lookup)).toBe("waiting");
    expect(todoStatus(thin("t_idle"), lookup)).toBe("follow_up");
    expect(todoStatus(thin("t_new"), lookup)).toBe("not_started");
  });

  it("does not read a settled Core finish as Not started or Starting; a linked session carries the unread mark", () => {
    // An absent seen_at is also an older manager that cannot say whether the row was seen, so the narrow status stays
    // conservative; the linked session list supplies the unread state and the tray still excludes Not started.
    expect(todoStatus(thin("t_fin"), lookup)).toBe("follow_up");
    expect(beingStarted(thin("t_fin"), {})).toBe(false);
    const linkedFinish = withLinkedAgents([thin("t_fin")], sessions)[0];
    expect(todoStatus(linkedFinish, lookup)).toBe("unread");
    expect(todoStatus(thin("t_first"), lookup)).toBe("needs_you");
    expect(beingStarted(thin("t_first"), {})).toBe(false);
    expect(todoStatus(full("t_first"), lookup)).toBe("needs_you");
  });

  it("files each row in the same tray of the main and the direction conversation", () => {
    for (const conversation of [MAIN, DIR]) {
      const feed = conversation === MAIN ? mainFeed : [];
      const wideTrays = trays(fullRows, conversation, feed);
      const narrowTrays = trays(thinRows, conversation, feed);
      for (const c of CASES) expect([conversation, c.name, placement(narrowTrays, c.full.id)]).toEqual([conversation, c.name, placement(wideTrays, c.full.id)]);
    }
  });

  it("keeps the main conversation's In progress drawer: running tasks at work, only the untouched one folded", () => {
    const partition = (rows: Todo[]) => {
      const entries = trays(rows, MAIN, mainFeed);
      const parts = partitionRunningDetails({ running: entries.running, shelved: entries.shelved, todos: rows, sessions, plans: {}, now: NOW });
      const ids = (items: readonly { kind: string; todo?: Todo }[]) => items.map((item) => item.todo?.id ?? "agent").sort();
      return { working: ids(parts.working), queued: ids(parts.queued.map((q) => q.item)), notStarted: ids(parts.notStarted) };
    };
    expect(partition(thinRows)).toEqual(partition(fullRows));
    expect(partition(thinRows).notStarted).toEqual(["t_new"]);
  });

  it("does not list a task's own Agent again beside its row", () => {
    expect(dockAgents(sessions, thinRows, MAIN, MAIN)).toEqual([]);
  });

  it("counts on the To-dos badge what the wide rows count", () => {
    expect([...ownerNeeds(thinRows, lookup, NOW)].sort()).toEqual([...ownerNeeds(fullRows, lookup, NOW)].sort());
  });
});

describe("narrow rows whose old plans are still on the page (#40216)", () => {
  const planOf = (ids: string[]): Record<string, TaskPlan> => ({ plan_old: { id: "plan_old", conversation: DIR, state: "started",
    tasks: ids.map((id) => ({ title: id, prompt: "", machine: "mac", cwd: "/work", todo_id: id })) } });
  const plans = planOf(CASES.map((c) => c.full.id));

  it.each(CASES.filter((c) => c.name !== "starting").map((c) => [c.name, c] as const))("starts nothing under its conversation in the sidebar: %s", (_name, c) => {
    const statuses = computeConversationSubtaskStatuses({ todos: [thin(c.full.id)], sessions: c.sessions, plans, knownConversationIds: new Set([DIR]), mainId: MAIN, now: NOW });
    expect(statuses.get(DIR)?.starting ?? 0).toBe(0);
  });

  it("folds in the In progress drawer the tasks the To-dos rows fold", () => {
    const partition = (rows: Todo[]) => {
      const entries = assistantEntries({ conversation: MAIN, main: MAIN, todos: rows, sessions, interactions: [], plans, feed: mainFeed, now: NOW });
      const parts = partitionRunningDetails({ running: entries.running, shelved: entries.shelved, todos: rows, sessions, plans, now: NOW });
      const ids = (items: readonly { kind: string; todo?: Todo }[]) => items.map((item) => item.todo?.id ?? "agent").sort();
      return { working: ids(parts.working), queued: ids(parts.queued.map((q) => q.item)), notStarted: ids(parts.notStarted) };
    };
    expect(partition(thinRows)).toEqual(partition(fullRows));
    expect(partition(thinRows).notStarted).toContain("t_new");
  });

  it("lists in In progress what it counts: seven finished checks are To verify, and a retried task has one row", () => {
    const checks = [1, 2, 3, 4, 5, 6, 7].map((n) => narrow(`t_check_${n}`, { phase: "pending_review", ask_pending: true, quiet: true, effective_direction_id: undefined }));
    const retried = narrow("t_retried", { phase: "working", working: { reason: "running" }, effective_direction_id: undefined });
    const old = planOf([retried, ...checks].map((row) => row.id));
    const running = [session("s_retried", "t_retried", { state: "working", status: "working" })];
    const tray = { epoch: "e", rev: 1, as_of: 0, entries: { running: { n: 1, rows: [{ key: "task:t_retried" }] } } } as unknown as ConversationTray;
    for (const rows of [enrichDomainTaskRows([retried, ...checks], new Map()), [retried, ...checks].map(taskSummaryToTodo)]) {
      const own = assistantEntries({ conversation: MAIN, main: MAIN, todos: withLinkedAgents(rows, running), sessions: running, interactions: [], plans: old, feed: [], now: NOW });
      const drawn = withTrayRunning(own, tray);
      expect(drawn.running).toBe(1);
      expect(drawn.entries.running.map((item) => item.key)).toEqual(["task:t_retried"]);
      expect(drawn.entries.verify.map((item) => item.todo.id).sort()).toEqual(checks.map((row) => row.id));
      for (const row of rows) expect(agentRowKey({ live: false, status: todoStatus(row), todo: true, starting: beingStarted(row, old) }), row.id).not.toBe("starting");
    }
  });
});

describe("what a summary cannot say", () => {
  it("names a pull request wait by its kind: the PR's checks are not on the summary", () => {
    const fullRow = wide("t_ci", { agents: [agent("s_ci")], pr_url: "https://example.com/o/r/pull/1",
      wait: { kind: "pr_merge", waiting_on: "o/r#1", reason: "Fix the layout", pr_blockers: ["checks_pending"] },
      view: { phase: "waiting", section: "waiting", reason: "pr_open", rank: 0 } });
    const row = taskSummaryToTodo(narrow("t_ci", { phase: "waiting", wait: { kind: "external", reason: "Fix the layout" } }));
    const ciLookup = makeSessionLookup([session("s_ci", "t_ci")]);
    expect(reading(row, ciLookup).section).toBe(reading(fullRow, ciLookup).section);
    expect(todoStatus(row, ciLookup)).toBe("waiting");
    expect(reading(row, ciLookup).label).toBe(waitName("external_event"));
  });

  it("reads finished work unseen only when seen_at says so", () => {
    const finished = (seen?: string) =>
      taskSummaryToTodo(narrow("t_unseen", { phase: "idle", idle: { reason: "finished", since: at(20) }, ...(seen ? { seen_at: seen } : {}) } as Partial<TaskSummary>));
    expect(todoStatus(finished(), lookup)).toBe("follow_up");
    expect(todoStatus(finished(at(60)), lookup)).toBe("unread");
    expect(todoStatus(finished(at(10)), lookup)).toBe("follow_up");
  });

  it("draws finished work new as the To-dos row does: until seen_at says the owner looked after it finished", () => {
    const fresh = (rows: Todo[]) => trays(rows, DIR).finished.find((item) => item.todo.id === "t_done")?.fresh;
    expect(fresh(thinRows)).toBe(fresh(fullRows));
    expect(fresh([{ ...thin("t_done"), seen_at: at(10) }])).toBe(false);
    expect(fresh([{ ...thin("t_done"), seen_at: at(60) }])).toBe(true);
    expect(fresh([{ ...full("t_done"), seen_at: at(10) }])).toBe(false);
  });
});

describe("failed starts on a narrow row", () => {
  it("reads failed_start_superseded false as a failed start, open for the owner to retry", () => {
    const row = thin("t_fail");
    expect(todoStatus(row, lookup)).toBe("failed");
    expect(isClosedForHistory(row)).toBe(false);
    expect(placement(trays(thinRows, DIR), "t_fail")).toBe("needsYou");
  });

  it("reads failed_start_superseded true as covered by a retry: closed, not failed and not Finished", () => {
    const row = taskSummaryToTodo(narrow("t_covered", { phase: "done", done_at: at(15), failed_start_superseded: true }));
    expect(isSupersededFailedStart(row)).toBe(true);
    expect(isClosedForHistory(row)).toBe(true);
    expect(todoStatus(row, lookup)).not.toBe("failed");
    expect(placement(trays([row], DIR), "t_covered")).toBe("none");
  });
});

describe("reasons this build does not know", () => {
  it("reads them by their phase, never as Not started", () => {
    const idle = taskSummaryToTodo(narrow("t_x", { phase: "idle", idle: { reason: "paused_by_owner" as never } }));
    const working = taskSummaryToTodo(narrow("t_y", { phase: "working", working: { reason: "thinking" as never } }));
    const phase = taskSummaryToTodo(narrow("t_z", { phase: "on_hold" as never }));
    expect(todoStatus(idle, lookup)).toBe("follow_up");
    expect(todoLook(idle, "follow_up").label).toBe(stateName("follow_up"));
    expect(todoStatus(working, lookup)).toBe("working");
    expect(todoStatus(phase, lookup)).toBe("follow_up");
  });
});

describe("Agents from the sessions' own task links", () => {
  const linked = withLinkedAgents(thinRows, sessions);
  const row = (id: string) => linked.find((todo) => todo.id === id)!;

  it("gives each narrow row the sessions that name it, and then it reads as its To-dos row", () => {
    expect(row("t_run").agents?.map((a) => a.session_id)).toEqual(["s_run"]);
    for (const c of CASES.filter((x) => x.name !== "done, handed out by the main conversation")) {
      expect([c.name, reading(row(c.full.id))]).toEqual([c.name, reading(c.full)]);
    }
  });

  it("reads finished work its Agent's owner has not opened as unseen, as the To-dos row does", () => {
    const fullRow = wide("t_unseen", { agents: [agent("s_unseen")], view: { phase: "ready", section: "just_finished", reason: "finished_unseen", rank: 0, since: at(20) } });
    const summary = narrow("t_unseen", { phase: "idle", idle: { reason: "finished", since: at(20) } });
    const rows = [session("s_unseen", "t_unseen", { state: "unread" })];
    const [narrowRow] = withLinkedAgents([taskSummaryToTodo(summary)], rows);
    const unseen = makeSessionLookup(rows);
    expect(todoStatus(narrowRow, unseen)).toBe("unread");
    expect(reading(narrowRow, unseen)).toEqual(reading(fullRow, unseen));
  });

  it("reads a Someday task with a stopped Agent as its To-dos row", () => {
    const fullRow = wide("t_later", { agents: [agent("s_later")], someday_until: at(-60 * 24 * 30), view: { phase: "someday", section: "someday", reason: "deferred", rank: 0 } });
    const rows = [session("s_later", "t_later")];
    const [narrowRow] = withLinkedAgents([taskSummaryToTodo(narrow("t_later", { phase: "idle" }))], rows);
    expect(reading(narrowRow, makeSessionLookup(rows))).toEqual(reading(fullRow, makeSessionLookup(rows)));
  });

  it("shows a running task's hand-off card at work, not starting", () => {
    const handoffs = taskHandoffs(row("t_run"), undefined, "started", {}, { loaded: true }, at(90));
    expect(handoffs.map((h) => `${h.mid}/${h.sid}`)).toEqual(["mac/s_run"]);
  });

  it("links no released Agent, no session of another manager and no deleted one", () => {
    const summary = taskSummaryToTodo(narrow("t_own", { phase: "working", working: { reason: "running" } }));
    const rows = [
      session("s_released", undefined, { completed_todo: { id: "t_own", title: "t_own" } }),
      session("s_other", "t_own", { manager: "m2" }),
      session("s_gone", "t_own", { deleted: true }),
      session("s_mine", "t_own", { manager: "m1" }),
    ];
    expect(withLinkedAgents([summary], rows)[0].agents?.map((a) => a.session_id)).toEqual(["s_mine"]);
  });

  it("links completed_todo sessions for closed narrow Core summaries without leaking onto open tasks", () => {
    const closed = taskSummaryToTodo(narrow("t_done", { phase: "done", done_at: at(5) }));
    const open = taskSummaryToTodo(narrow("t_open", { phase: "working", working: { reason: "running" } }));
    const rows = [
      session("s_done", undefined, { completed_todo: { id: "t_done", title: "t_done" }, manager: "m1" }),
      session("s_done_other", undefined, { completed_todo: { id: "t_done", title: "t_done" }, manager: "m2" }),
      session("s_done_deleted", undefined, { completed_todo: { id: "t_done", title: "t_done" }, manager: "m1", deleted: true }),
      session("s_open_released", undefined, { completed_todo: { id: "t_open", title: "t_open" }, manager: "m1" }),
    ];
    const [closedLinked, openLinked] = withLinkedAgents([closed, open], rows);
    expect(closedLinked.agents?.map((a) => a.session_id)).toEqual(["s_done"]);
    expect(openLinked.agents).toBeUndefined();
  });

  it("leaves Agents a manager sent, rows with a view and To-dos rows alone", () => {
    const detail = { ...thin("t_ask"), agents: [agent("s_elsewhere")] };
    const rows = [detail, full("t_run"), { ...thin("t_new"), phase: undefined }];
    expect(withLinkedAgents(rows, [session("s_x", "t_ask"), session("s_y", "t_run"), session("s_z", "t_new")])).toBe(rows);
  });

  it("drops the Agents once no session names the task, and redoes a row copied with a spread", () => {
    const [once] = withLinkedAgents([thin("t_run")], [session("s_run", "t_run")]);
    const copy = { ...once, seen_at: at(1) };
    const [moved] = withLinkedAgents([copy], [session("s_run2", "t_run")]);
    expect(moved.agents?.map((a) => a.session_id)).toEqual(["s_run2"]);
    const [gone] = withLinkedAgents([moved], []);
    expect("agents" in gone).toBe(false);
    expect(todoStatus(gone, lookup)).toBe("working");
  });

  it("keeps the list and every row when the sessions are pushed again with the same links, 100 times", () => {
    let rows = linked;
    for (let i = 0; i < 100; i++) {
      const pushed = sessions.map((s) => ({ ...s, updated_at: at(-i) }));
      const next = withLinkedAgents(rows, pushed);
      expect(next).toBe(rows);
      rows = next;
    }
  });

  it("keeps the store's rows through 100 session pushes that change nothing of the links", () => {
    reset();
    for (const todo of thinRows) putTodo(todo, true);
    applyCompleteSessions(sessions);
    const before = getState().todos;
    expect(before.find((todo) => todo.id === "t_run")?.agents?.map((a) => a.session_id)).toEqual(["s_run"]);
    for (let i = 0; i < 100; i++) applyCompleteSessions(sessions.map((s) => ({ ...s, updated_at: at(-i - 1) })));
    expect(getState().todos).toBe(before);
    reset();
  });
});

describe("subtasks once the summary says whose they are (part_of, #39029)", () => {
  const goal = (over: Partial<Todo>) => wide("t_goal", { agents: [], view: { phase: "todo", section: "todo", reason: "rest", rank: 0 }, ...over });
  const piece = wide("t_piece", { part_of: "t_goal", agents: [agent("s_piece")], view: { phase: "working", section: "working", reason: "agent_running", rank: 0 } });
  const held = wide("t_held", { agents: [], supervision: { supervisor: DIR, state: "parked" },
    wait: { kind: "parked", reason: "Waits for the vendor" }, view: { phase: "waiting", section: "waiting", reason: "parked", rank: 0 } });
  const heldPiece = wide("t_held_piece", { part_of: "t_held", agents: [], view: { phase: "todo", section: "todo", reason: "rest", rank: 0 } });
  const fullRows = [goal({}), piece, held, heldPiece];
  const summaries = [
    narrow("t_goal", { phase: "idle", idle: { reason: "not_started" } }),
    narrow("t_piece", { phase: "working", working: { reason: "running" }, part_of: "t_goal" } as Partial<TaskSummary>),
    narrow("t_held", { phase: "waiting", wait: { kind: "parked", reason: "Waits for the vendor" } }),
    narrow("t_held_piece", { phase: "idle", idle: { reason: "not_started" }, part_of: "t_held" } as Partial<TaskSummary>),
  ];
  const rows = [session("s_piece", "t_piece", { state: "working", status: "working" })];
  const thinRows = withLinkedAgents(enrichDomainTaskRows(summaries, new Map()), rows);
  const entries = (todos: Todo[]) => assistantEntries({ conversation: DIR, main: MAIN, todos, sessions: rows, interactions: [], plans: {}, feed: [], now: NOW });

  it("files the goal, its working piece, the held task and its idle piece as the To-dos rows do", () => {
    const wideTrays = entries(fullRows);
    const narrowTrays = entries(thinRows);
    for (const id of ["t_goal", "t_piece", "t_held", "t_held_piece"]) expect([id, placement(narrowTrays, id)]).toEqual([id, placement(wideTrays, id)]);
    expect(placement(narrowTrays, "t_held_piece")).toBe("parked");
    expect([...narrowTrays.runningRoots]).toEqual([...wideTrays.runningRoots]);
  });
});

describe("In progress tray count and row parity when sessions spill past the 50-row summary window", () => {
  it("keeps badge 6 aligned with 6 counted rows without duplicating off-page task Agents or folded child sessions", () => {
    const workingSummaries = [1, 2, 3, 4, 5].map((n) =>
      narrow(`t_work_${n}`, { phase: "working", working: { reason: "running" }, effective_direction_id: undefined }),
    );
    const openStopped = narrow("t_open_idle", {
      phase: "idle", idle: { reason: "stopped", since: at(25) }, seen_at: at(10), effective_direction_id: undefined,
    });
    const reviewing = narrow("t_reviewing", {
      phase: "working", working: { reason: "reviewing", since: at(8) }, effective_direction_id: undefined,
    });
    const verify = narrow("t_verify", {
      phase: "pending_review", ask_pending: true, quiet: true, effective_direction_id: undefined,
    });
    const shelved = narrow("t_shelved", {
      phase: "idle", idle: { reason: "stopped", since: at(60 * 72) }, seen_at: at(60 * 70),
      created_at: at(60 * 80), updated_at: at(60 * 72), effective_direction_id: undefined,
    });
    const unstarted = [1, 2].map((n) =>
      narrow(`t_unstarted_${n}`, { phase: "idle", idle: { reason: "not_started" }, effective_direction_id: undefined }),
    );
    const allSummaries = [...workingSummaries, openStopped, reviewing, verify, shelved, ...unstarted];
    const startedPlans: Record<string, TaskPlan> = {
      plan_batch: {
        id: "plan_batch",
        conversation: MAIN,
        state: "started",
        tasks: [...workingSummaries, openStopped, reviewing, verify].map((row) => ({
          title: row.id, prompt: "", machine: "mac", cwd: "/work", todo_id: row.id,
        })),
      },
    };

    // Unfiltered 50-row sessionSummaries is full of assistant chats plus folded child/sidecar sessions whose primary
    // task Agents fell out into agentSummaries and taskRows.
    const assistantChats = Array.from({ length: 45 }, (_, i) =>
      session(`c_chat_${i}`, undefined, { assistant: true, state: "idle", status: "idle" }),
    );
    const childSidecars = [1, 2, 3, 4, 5].map((n) =>
      session(`s_child_${n}`, undefined, {
        state: "working", status: "working", folded_under: `s_work_${n}`, is_subagent: false,
      }),
    );
    const sessionSummaries = [...assistantChats, ...childSidecars];
    const primaryAgents = [1, 2, 3, 4, 5].map((n) =>
      session(`s_work_${n}`, `t_work_${n}`, {
        state: "working", status: "working", running_subagents: 1, waiting: true,
      }),
    );
    const agentSummaries = primaryAgents.slice(0, 3);
    const taskRows = Object.fromEntries([
      ...primaryAgents.slice(3).map((s) => [JSON.stringify([s.machine_id, s.session_id]), s]),
      [JSON.stringify(["mac", "s_open_idle"]), session("s_open_idle", "t_open_idle")],
      [JSON.stringify(["mac", "s_reviewing"]), session("s_reviewing", "t_reviewing", { state: "unread" })],
      [JSON.stringify(["mac", "s_verify"]), session("s_verify", "t_verify")],
      [JSON.stringify(["mac", "s_shelved"]), session("s_shelved", "t_shelved", { updated_at: at(60 * 72) })],
    ]);

    const stateSlice = {
      features: ["sessions_list"],
      sessions: {},
      sessionSummaries,
      agentSummaries,
      taskRows,
    };
    const mergedSessions = assistantSessionRows(stateSlice);
    const storeLookup = taskSessionLookup(stateSlice);
    const todos = withLinkedAgents(enrichDomainTaskRows(allSummaries, new Map()), mergedSessions);

    // Even if a caller passes only the 50-row unfiltered slice, dockAgents folds child sessions under linked task Agents.
    expect(dockAgents(sessionSummaries, todos, MAIN, MAIN)).toEqual([]);
    expect(dockAgents(mergedSessions, todos, MAIN, MAIN)).toEqual([]);

    const feed: FeedItem[] = allSummaries.map((row, idx) => ({
      id: `f_${idx}`, conversation: MAIN, at: row.updated_at, kind: "task", ref: row.id,
    }));
    const own = assistantEntries({
      conversation: MAIN, main: MAIN, todos, sessions: mergedSessions,
      interactions: [], plans: startedPlans, feed, lookup: storeLookup, now: NOW,
    });
    const hubTray = {
      epoch: "e1", rev: 4, as_of: 0,
      entries: {
        running: {
          n: 6,
          rows: [
            ...workingSummaries.map((r) => ({ key: `task:${r.id}` })),
            { key: "task:t_open_idle" },
            ...unstarted.map((r) => ({ key: `task:${r.id}`, uncounted: true })),
          ],
          shelved: [{ key: "task:t_shelved", uncounted: true }],
        },
      },
    } as unknown as ConversationTray;

    const drawn = withTrayRunning(own, hubTray);
    expect(drawn.running).toBe(6);
    expect(drawn.entries.running.filter((item) => item.kind === "agent")).toEqual([]);
    expect(drawn.entries.review.map((item) => item.key)).toEqual(["task:t_reviewing"]);
    expect(drawn.entries.verify.map((item) => item.key)).toEqual(["task:t_verify"]);

    const parts = partitionRunningDetails({
      running: drawn.entries.running, shelved: drawn.entries.shelved, roots: drawn.entries.runningRoots,
      todos, sessions: mergedSessions, lookup: storeLookup, plans: startedPlans, now: NOW,
    });
    expect(parts.working.map((item) => item.key)).toEqual([
      "task:t_work_1", "task:t_work_2", "task:t_work_3", "task:t_work_4", "task:t_work_5", "task:t_open_idle",
    ]);
    expect(parts.queued).toEqual([]);
    expect(parts.notStarted.map((item) => item.todo.id)).toEqual(["t_unstarted_1", "t_unstarted_2"]);
    expect(parts.shelved.map((item) => item.todo.id)).toEqual(["t_shelved"]);

    for (const row of todos) {
      const status = todoStatus(row, storeLookup);
      expect(
        agentRowKey({ live: false, status, lead: storeLookup("mac", `s_${row.id.slice(2)}`), todo: true, starting: beingStarted(row, startedPlans) }),
        row.id,
      ).not.toBe("starting");
    }
  });

  it("retains manual Agents in agentSummaries and preserves off-page task checklists and blocked-on-agent waits", () => {
    const manualOld = session("s_manual", undefined, { state: "working", status: "working", rev: 1, updated_at: at(12) });
    const manualNew = session("s_manual", undefined, { state: "working", status: "working", rev: 3, updated_at: at(2) });
    const blockedAgent = session("s_blocked", "t_blocked", {
      state: "idle", status: "idle", waiting: true,
      work: { phase: "blocked", on: "agent", line: "Waiting on helper" },
      plan: { done: 1, total: 2, current: "Verify schema", items: [{ text: "Inspect rows", status: "done" }, { text: "Verify schema", status: "in_progress" }] },
    });
    const stateSlice = {
      features: ["sessions_list"],
      sessions: {},
      sessionSummaries: [manualOld],
      agentSummaries: [manualNew],
      taskRows: { [JSON.stringify(["mac", "s_blocked"])]: blockedAgent },
    };
    const mergedSessions = assistantSessionRows(stateSlice);
    expect(mergedSessions.filter((s) => s.session_id === "s_manual").map((s) => s.rev)).toEqual([3]);

    const storeLookup = taskSessionLookup(stateSlice);
    const blockedTask = withLinkedAgents(
      [taskSummaryToTodo(narrow("t_blocked", { phase: "waiting", effective_direction_id: undefined }))],
      mergedSessions,
    )[0];
    const feed: FeedItem[] = [{ id: "f_b", conversation: MAIN, at: at(20), kind: "task", ref: "t_blocked" }];
    const own = assistantEntries({
      conversation: MAIN, main: MAIN, todos: [blockedTask], sessions: mergedSessions,
      interactions: [], plans: {}, feed, lookup: storeLookup, now: NOW,
    });
    const hubTray = {
      epoch: "e1", rev: 2, as_of: 0,
      entries: { running: { n: 2, rows: [{ key: "task:t_blocked" }, { key: "agent:mac/s_manual" }] } },
    } as unknown as ConversationTray;
    const drawn = withTrayRunning(own, hubTray);
    expect(drawn.running).toBe(2);
    expect(drawn.entries.running.map((item) => item.key)).toEqual(["task:t_blocked", "agent:mac/s_manual"]);

    const parts = partitionRunningDetails({
      running: drawn.entries.running, todos: [blockedTask], sessions: mergedSessions, lookup: storeLookup, now: NOW,
    });
    expect(parts.queued).toEqual([]);
    expect(parts.working.map((item) => item.key)).toEqual(["task:t_blocked", "agent:mac/s_manual"]);

    const steps = buildRowSteps({
      running: drawn.entries.running, todos: [blockedTask], sessions: mergedSessions, lookup: storeLookup, now: NOW,
    });
    expect(steps.get("t_blocked")?.planItems).toEqual([
      { text: "Inspect rows", status: "done" },
      { text: "Verify schema", status: "in_progress" },
    ]);
  });
});
