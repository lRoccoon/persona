import { describe, expect, it, vi } from "vitest";
import { taskID, taskManagerID } from "../features/tasks/types";
import { answeredLookup } from "./answered-lookup";
import { assistantEntries, decisionLaterKey } from "./assistant-entries";
import {
  computeConversationSubtaskStatuses,
  createDirectionAgentWaitObserver,
  isSuppressedOwnerRequest,
  mergeLeaderCountsWithSubtasks,
  stabilizeSubtaskStatuses,
} from "./conversation-subtask-status";
import { directUserWaiting, directWaitingCount } from "./direct-waiting";
import {
  directionTreeReadState,
  normalizeTree,
  readDirectionTreeOnce,
  refreshDirectionTree,
  resetDirectionTree,
  type DirectionTree,
} from "./direction-tree";
import type { TaskPlan } from "./feed";
import { conversationID } from "./ids-wire";
import { writeSidebarConversationTreeEnabled } from "./sidebar-conversation-tree";
import * as storeMod from "./store";
import { taskSessionLookup, type AnsweredCard } from "./store";
import { startConversationWaitObserver } from "../views/use-conversation-subtask-status";
import { taskDetailToTodoRow, taskSummaryToTodo } from "./todo-domain-wire";
import { makeSessionLookup, withInteractionLookup, type Todo, type TodoDecisionLaterReceipt } from "./todos";
import type { Interaction, Session } from "./types";

const AT = "2026-12-22T10:00:00Z";

const makeTodo = (overrides: Partial<Todo> & { id: string; title: string }): Todo => ({
  created_at: AT,
  updated_at: AT,
  ...overrides,
});

const makeSession = (overrides: Partial<Session> & { machine_id: string; session_id: string }): Session => ({
  title: overrides.session_id,
  cwd: "/work",
  status: "idle",
  state: "idle",
  ...overrides,
});

describe("computeConversationSubtaskStatuses", () => {
  it("reports a dispatched subtask entering startup immediately before any agent is working", () => {
    const todos: Todo[] = [
      makeTodo({
        id: "t-start",
        title: "Open task detail only from chat",
        origin: "dir-a",
        plan_id: "plan-1",
        view: { phase: "working", section: "working", reason: "starting", rank: 0 },
      }),
    ];
    const tree: DirectionTree = {
      directions: [
        {
          id: "dir-a",
          name: "Hide task list",
          counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
          running: false,
          tasks: [{ id: "t-start", title: "Open task detail only from chat", state: "working", agents: [] }],
        },
        { id: "main", name: "", secretary: true, counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
      ],
    };
    const res = computeConversationSubtaskStatuses({
      directionTree: tree,
      todos,
      knownConversationIds: new Set(["dir-a", "dir-b"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:01:00Z"),
    });
    expect(res.get("dir-a")).toMatchObject({
      phase: "starting",
      starting: 1,
      running: 0,
      needsYou: 0,
      activeCount: 1,
    });
    expect(res.get("dir-a")?.items).toHaveLength(1);
    expect(res.get("dir-a")?.items[0]).toMatchObject({
      key: "task:t-start",
      title: "Open task detail only from chat",
      phase: "starting",
    });
    expect(res.get("dir-b")).toBeUndefined();
  });

  it("transitions starting -> running -> needs_you -> idle as subtask and agent states evolve", () => {
    const baseTree = (running: boolean, taskState: "working" | "needs_you", agentState: string): DirectionTree => ({
      directions: [
        {
          id: "dir-a",
          name: "Direction A",
          counts: {
            working: taskState === "working" ? 1 : 0,
            needs_you: taskState === "needs_you" ? 1 : 0,
            stuck: 0,
            review: 0,
          },
          running,
          tasks: [{
            id: "t-1",
            title: "Task 1",
            state: taskState,
            agents: agentState ? [{ machine_id: "mac", session_id: "s-1", title: "Worker", state: agentState }] : [],
          }],
        },
      ],
    });

    // 1. Starting (plan in flight, no working agent yet)
    const startingRes = computeConversationSubtaskStatuses({
      directionTree: baseTree(false, "working", ""),
      todos: [makeTodo({ id: "t-1", title: "Task 1", origin: "dir-a", plan_id: "p1" })],
      knownConversationIds: new Set(["dir-a"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:01:00Z"),
    });
    expect(startingRes.get("dir-a")?.phase).toBe("starting");
    expect(startingRes.get("dir-a")?.activeCount).toBe(1);

    // 2. Running (agent session enters working)
    const runningRes = computeConversationSubtaskStatuses({
      directionTree: baseTree(true, "working", "working"),
      todos: [makeTodo({
        id: "t-1", title: "Task 1", origin: "dir-a", plan_id: "p1",
        agents: [{ machine_id: "mac", session_id: "s-1", linked_at: AT }],
      })],
      sessions: [makeSession({ machine_id: "mac", session_id: "s-1", state: "working", status: "working" })],
      knownConversationIds: new Set(["dir-a"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:02:00Z"),
    });
    expect(runningRes.get("dir-a")?.phase).toBe("running");
    expect(runningRes.get("dir-a")?.running).toBe(1);
    expect(runningRes.get("dir-a")?.activeCount).toBe(1);

    // 3. Needs you (priority over concurrent running/starting tasks)
    const ix: Interaction = { id: "ix-1", machine_id: "mac", session_id: "s-1", kind: "question", summary: "Keep back button?" };
    const waitingRes = computeConversationSubtaskStatuses({
      directionTree: {
        directions: [{
          id: "dir-a",
          name: "Direction A",
          counts: { working: 1, needs_you: 1, stuck: 0, review: 0 },
          running: true,
          tasks: [
            { id: "t-1", title: "Task 1", state: "needs_you", agents: [{ machine_id: "mac", session_id: "s-1", title: "W1", state: "needs_you" }] },
            { id: "t-2", title: "Task 2", state: "working", agents: [{ machine_id: "mac", session_id: "s-2", title: "W2", state: "working" }] },
          ],
        }],
      },
      todos: [
        makeTodo({ id: "t-1", title: "Task 1", origin: "dir-a", agents: [{ machine_id: "mac", session_id: "s-1", linked_at: AT }] }),
        makeTodo({ id: "t-2", title: "Task 2", origin: "dir-a", agents: [{ machine_id: "mac", session_id: "s-2", linked_at: AT }] }),
      ],
      sessions: [
        makeSession({ machine_id: "mac", session_id: "s-1", state: "needs_you", status: "blocked" }),
        makeSession({ machine_id: "mac", session_id: "s-2", state: "working", status: "working" }),
      ],
      interactions: [ix],
      knownConversationIds: new Set(["dir-a"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:03:00Z"),
    });
    expect(waitingRes.get("dir-a")).toMatchObject({
      phase: "needs_you",
      needsYou: 1,
      running: 1,
      activeCount: 1,
    });

    // 4. Done -> cleared immediately even before stale direction tree settles
    const doneRes = computeConversationSubtaskStatuses({
      directionTree: baseTree(true, "working", "working"),
      todos: [makeTodo({
        id: "t-1", title: "Task 1", origin: "dir-a", done_at: "2026-12-22T10:05:00Z",
        agents: [{ machine_id: "mac", session_id: "s-1", linked_at: AT }],
      })],
      sessions: [makeSession({ machine_id: "mac", session_id: "s-1", state: "idle", status: "idle" })],
      knownConversationIds: new Set(["dir-a"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:06:00Z"),
    });
    expect(doneRes.get("dir-a")).toBeUndefined();
  });

  it("never misclassifies parked, waiting, queued, review, or untouched manual to-dos as active", () => {
    const todos: Todo[] = [
      makeTodo({
        id: "t-parked", title: "Waiting on PR", origin: "dir-a",
        supervision: { supervisor: "dir-a", state: "parked" },
        view: { phase: "waiting", section: "waiting", reason: "pr_open", rank: 0 },
      }),
      makeTodo({
        id: "t-queued", title: "Queued step", origin: "dir-a", plan_id: "p1",
        view: { phase: "working", section: "waiting", reason: "queued", rank: 0 },
      }),
      makeTodo({
        id: "t-manual", title: "Manual reminder", origin: "dir-a",
        view: { phase: "todo", section: "todo", reason: "rest", rank: 0 },
      }),
      makeTodo({
        id: "t-review", title: "Pending review", origin: "dir-a",
        supervision: { supervisor: "dir-a", state: "pending_review" },
      }),
    ];
    const tree: DirectionTree = {
      directions: [{
        id: "dir-a",
        name: "Direction A",
        counts: { working: 0, needs_you: 0, stuck: 0, review: 1, waiting: 1, planned: 2 },
        running: false,
        tasks: [
          { id: "t-parked", title: "Waiting on PR", state: "waiting", wait_kind: "pr_merge", agents: [] },
          { id: "t-queued", title: "Queued step", state: "queued", agents: [] },
          { id: "t-manual", title: "Manual reminder", state: "planned", agents: [] },
          { id: "t-review", title: "Pending review", state: "review", agents: [] },
        ],
      }],
    };
    const res = computeConversationSubtaskStatuses({
      directionTree: tree,
      todos,
      knownConversationIds: new Set(["dir-a"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:05:00Z"),
    });
    expect(res.get("dir-a")).toBeUndefined();
  });

  it("isolates tasks per conversation and deduplicates part_of subtasks under one root count", () => {
    const todos: Todo[] = [
      makeTodo({ id: "parent", title: "Parent task", origin: "dir-a", plan_id: "p-a", view: { phase: "working", section: "working", reason: "starting", rank: 0 } }),
      makeTodo({ id: "child", title: "Child step", part_of: "parent", origin: "dir-a", plan_id: "p-a", agents: [{ machine_id: "mac", session_id: "s-child", linked_at: AT }] }),
      makeTodo({ id: "other-task", title: "Other dir task", origin: "dir-b", plan_id: "p-b", view: { phase: "working", section: "working", reason: "starting", rank: 0 } }),
      makeTodo({ id: "handed-to-main", title: "Main supervised", origin: "dir-a", supervision: { supervisor: "main" }, plan_id: "p-m" }),
    ];
    const sessions: Session[] = [
      makeSession({ machine_id: "mac", session_id: "s-child", state: "working", status: "working" }),
    ];
    const res = computeConversationSubtaskStatuses({
      todos,
      sessions,
      knownConversationIds: new Set(["dir-a", "dir-b"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:05:00Z"),
    });
    // Parent + child under dir-a collapse to 1 active group (upgraded to running because child is working),
    // handed-to-main does not leak into dir-a, and other-task stays strictly on dir-b.
    expect(res.get("dir-a")).toMatchObject({ phase: "running", running: 1, starting: 0, activeCount: 1 });
    expect(res.get("dir-b")).toMatchObject({ phase: "starting", running: 0, starting: 1, activeCount: 1 });
  });

  const parent = makeTodo({
    id: "parent", title: "Prepare release", origin: "original",
    view: { phase: "needs_you", section: "needs_you", reason: "verify", rank: 0, steps: { done: 0, total: 1 } },
  });
  const worker = { machine_id: "box", session_id: "worker" };
  const held = makeTodo({
    id: "step", title: "Choose date", origin: "original", part_of: parent.id, phase: "needs_you",
    quiet: true, agents: [{ ...worker, linked_at: AT }], supervision: { supervisor: "original", state: "needs_user" },
    ask: { outcome: "decide", verdict: "Friday?", asked_at: AT, for_briefing: true },
  });
  const homes = new Set(["original", "current"]);
  const parentTree = {
    id: "original", name: "Original", counts: { working: 0, needs_you: 1, stuck: 0, review: 0 }, running: false,
    tasks: [{ id: parent.id, title: parent.title, state: "needs_you" as const, agents: [] }],
  };

  it("drops a sparse parent carrying only a held decision but keeps direct questions and progress (#39124)", () => {
    const input = { todos: [parent, held], conversationNodes: [parentTree], knownConversationIds: homes };
    const counts = (kind?: Interaction["kind"]) => computeConversationSubtaskStatuses({
      ...input, interactions: kind ? [{ ...worker, kind, id: "ask" }] : [],
    }).get("original");
    expect([counts(), counts("permission"), counts("question")].map((st) => st?.needsYou)).toEqual([0, 0, 1]);
    const sessions = [makeSession({ ...worker, state: "working", status: "working" })];
    expect(computeConversationSubtaskStatuses({ ...input, sessions }).get("original")).toMatchObject({
      needsYou: 0, running: 1, items: [{ key: "task:parent", phase: "running" }],
    });
    const middle = { ...parent, id: "middle", part_of: parent.id };
    expect(computeConversationSubtaskStatuses({
      ...input, todos: [parent, middle, { ...held, part_of: middle.id }],
    }).get("original")).toMatchObject({ needsYou: 0 });
  });

  it("removes only a handed-off step's rollup from a partial tree and leaves independent requests (#34324)", () => {
    const rolled = { ...parent, view: { ...parent.view!, line: { key: "decision", args: { step: held.title } },
      asks: [{ id: "step:step/ask", kind: "decision", home: "todo" }] } };
    const moved: Todo = {
      ...held, phase: "pending_review", ask: undefined, supervision: { supervisor: "current", state: "user_check" },
      delivery: { state: "pr", unblock: "user" },
    };
    const input = { todos: [rolled, moved], knownConversationIds: homes };
    const status = computeConversationSubtaskStatuses(input);
    expect(status.get("original")).toBeUndefined();
    expect(status.get("current")).toMatchObject({ needsYou: 1, items: [{ key: "task:step" }] });
    const core = { ...parent, view: undefined, phase: "needs_you" as const };
    const statuses = computeConversationSubtaskStatuses({ ...input, todos: [core, moved], conversationNodes: [parentTree] });
    expect(statuses.get("original")).toMatchObject({ needsYou: 0 });
    expect(statuses.get("current")).toMatchObject({ needsYou: 1, items: [{ key: "task:step" }] });
    const partial = { ...parentTree, counts: { ...parentTree.counts, needs_you: 2 },
      tasks: [...parentTree.tasks, { ...parentTree.tasks[0], id: "unloaded" }] };
    expect(computeConversationSubtaskStatuses({ ...input, conversationNodes: [partial] }).get("original")).toMatchObject({
      needsYou: 1, items: [{ key: "task:unloaded" }],
    });
    expect(computeConversationSubtaskStatuses({ ...input, conversationNodes: [{ ...parentTree, tasks: [] }] })
      .get("original")).toMatchObject({ needsYou: 1, items: [] });
    const independent = { ...held, id: "todo_od_choice", quiet: false, ask: { ...held.ask!, for_briefing: false } };
    expect(computeConversationSubtaskStatuses({ ...input, todos: [...input.todos, independent] }).get("original"))
      .toMatchObject({ needsYou: 1, items: [{ key: "task:todo_od_choice" }] });
  });

  it("suppresses a decided top-level todo from a stale tree's anonymous needs_you remainder", () => {
    const decided = makeTodo({ id: "decided", title: "Decided", origin: "notes", done_at: AT, phase: "done" });
    const tree = normalizeTree({
      directions: [{ id: "notes", name: "Notes", counts: { working: 1, needs_you: 1, stuck: 0, review: 0 }, running: true, tasks: [] }],
    });
    const status = computeConversationSubtaskStatuses({
      todos: [decided], directionTree: tree, knownConversationIds: new Set(["notes"]), mainId: "main",
    }).get("notes");
    expect(status).toMatchObject({ phase: "running", needsYou: 0, running: 1 });
  });

  it("keeps the anonymous part of a compact direction count when all returned rows are suppressed", () => {
    const compact = { ...parentTree, counts: { ...parentTree.counts, needs_you: 2 } };
    const statuses = computeConversationSubtaskStatuses({ todos: [parent, held], conversationNodes: [compact] });
    expect(statuses.get("original")).toMatchObject({ needsYou: 1, items: [] });
  });

  it("keeps the anonymous needs-you count when a listed suppressed row stays active through a routed live ask", () => {
    const worker = { machine_id: "box", session_id: "named-worker" };
    const named = makeTodo({
      id: "named", title: "Named", origin: "original",
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      ask: { outcome: "decide", verdict: "Choose", asked_at: AT },
      decision_review: { review_at: AT, dismissal_id: "dismissed" },
      supervision: { supervisor: "original", state: "needs_user", reviews: [{ at: AT, verdict: "needs_user" }] },
      agents: [{ ...worker, linked_at: AT }],
    });
    const liveAsk: Interaction = {
      ...worker, id: "live-ask", kind: "question", created_at: AT,
      folded_under: "original", folded_under_machine_id: "hub",
    };
    const node = {
      id: "original", name: "Original", counts: { working: 0, needs_you: 2, stuck: 0, review: 0 }, running: false,
      tasks: [{ id: named.id, title: named.title, state: "needs_you" as const }],
    };
    const statuses = computeConversationSubtaskStatuses({
      todos: [named], conversationNodes: [node], interactions: [liveAsk], knownConversationIds: homes,
    });
    expect(isSuppressedOwnerRequest(named)).toBe(true);
    expect(statuses.get("original")).toMatchObject({ needsYou: 2 });
  });

  const cancelledFailedStart = (overrides: Partial<Todo> = {}): Todo => makeTodo({
    id: "failed-cancelled", title: "Failed start", origin: "original",
    done_at: AT, start_error: "The computer is offline",
    view: { phase: "needs_you", section: "needs_you", reason: "failed_start", rank: 0 },
    ...overrides,
  });

  it.each([
    ["cancelled_at", { cancelled_at: AT }],
    ["done_by cancelled", { done_by: "cancelled" }],
    ["view canceled", { view: { phase: "done" as const, section: "done" as const, reason: "canceled" as const, rank: 0 } }],
  ])("keeps a cancelled unsupervised failed start suppressed (%s)", (_name, extra) => {
    expect(isSuppressedOwnerRequest(cancelledFailedStart(extra))).toBe(true);
  });

  it("keeps an open uncancelled unsupervised failed start actionable", () => {
    expect(isSuppressedOwnerRequest(cancelledFailedStart())).toBe(false);
  });

  it.each([
    ["cancelled_at", { cancelled_at: AT }],
    ["done_by cancelled", { done_by: "cancelled" }],
  ])("drops a cancelled unsupervised failed start from named and anonymous stale tree counts (%s)", (_name, extra) => {
    const failed = cancelledFailedStart(extra);
    const namedNode = {
      id: "original", name: "Original", counts: { working: 0, needs_you: 1, stuck: 0, review: 0 }, running: false,
      tasks: [{ id: failed.id, title: failed.title, state: "needs_you" as const }],
    };
    const anonymousNode = {
      ...namedNode, counts: { working: 1, needs_you: 1, stuck: 0, review: 0 }, running: true, tasks: [],
    };
    const named = computeConversationSubtaskStatuses({
      todos: [failed], directionTree: { directions: [namedNode] }, knownConversationIds: new Set(["original"]),
      mainId: "main", now: Date.parse(AT) + 60_000,
    }).get("original");
    expect(named?.needsYou ?? 0).toBe(0);
    const anonymous = computeConversationSubtaskStatuses({
      todos: [failed], directionTree: { directions: [anonymousNode] }, knownConversationIds: new Set(["original"]),
      mainId: "main", now: Date.parse(AT) + 60_000,
    }).get("original");
    expect(anonymous).toMatchObject({ phase: "running", needsYou: 0, running: 1 });
  });

  it.each(["cancelled", "done"] as const)("suppresses a Core v2 %s unsupervised failed start without a view or cancelled_at", (phase) => {
    const failed = makeTodo({
      id: `failed-${phase}`, title: "Failed start", origin: "original",
      phase, start_error: "The computer is offline", failed_start_superseded: false,
    });
    expect(isSuppressedOwnerRequest(failed)).toBe(true);
    const node = {
      id: "original", name: "Original", counts: { working: 1, needs_you: 1, stuck: 0, review: 0 }, running: true, tasks: [],
    };
    const status = computeConversationSubtaskStatuses({
      todos: [failed], directionTree: { directions: [node] }, knownConversationIds: new Set(["original"]),
      mainId: "main", now: Date.parse(AT) + 60_000,
    }).get("original");
    expect(status).toMatchObject({ phase: "running", needsYou: 0, running: 1 });
  });

  it("keeps an open Core v2 unsupervised failed start actionable", () => {
    const open = makeTodo({
      id: "failed-open", title: "Failed start", origin: "original",
      phase: "needs_you", start_error: "The computer is offline", failed_start_superseded: false,
    });
    expect(isSuppressedOwnerRequest(open)).toBe(false);
  });

  it.each([1, 2])("discounts a named tree request on an idle Core parent after handoff (tree count %i)", (count) => {
    const idle: Todo = { ...parent, view: undefined, phase: "idle", idle: { reason: "not_started" } };
    const moved: Todo = {
      ...held, ask: undefined, phase: "pending_review", delivery: { state: "pr", unblock: "user" },
      supervision: { supervisor: "current", state: "user_check" },
    };
    const node = { ...parentTree, counts: { ...parentTree.counts, needs_you: count } };
    const input = { todos: [idle, moved], knownConversationIds: homes };
    const statuses = computeConversationSubtaskStatuses({ ...input, directionTree: { directions: [node] } });
    expect(statuses.get("original")).toMatchObject({ needsYou: count - 1, items: [] });
    const base = new Map([["original", { needs_you: count, running: false }]]);
    expect(mergeLeaderCountsWithSubtasks(base, statuses).get("original")?.needs_you).toBe(count - 1);
    expect(statuses.get("current")).toMatchObject({ needsYou: 1, items: [{ key: "task:step" }] });
    const sessions = [makeSession({ ...worker, state: "working", status: "working" })];
    const live = computeConversationSubtaskStatuses({ ...input, sessions, directionTree: { directions: [node] } });
    expect(live.get("original")).toMatchObject({ needsYou: count - 1, running: 1, items: [{ key: "task:parent", phase: "running" }] });
    expect(computeConversationSubtaskStatuses({ ...input, directionTree: { directions: [{ ...node, tasks: [] }] } })
      .get("original")?.needsYou).toBe(count);
    const incomplete = { ...idle, child_summary: { total: 2, open: 2, done: 0, working: 0, needs_you: 2 } };
    for (const parentTodo of [incomplete, { ...incomplete, supervision: { supervisor: "original" } }]) {
      const partial = computeConversationSubtaskStatuses({ ...input, todos: [parentTodo, moved], directionTree: { directions: [node] } });
      expect(mergeLeaderCountsWithSubtasks(base, partial).get("original")?.needs_you).toBe(count);
    }
    const unknown = computeConversationSubtaskStatuses({ ...input, todos: [{ ...idle, idle: undefined }, moved], directionTree: { directions: [node] } });
    expect(mergeLeaderCountsWithSubtasks(base, unknown).get("original")?.needs_you).toBe(count);
    const refreshed = { ...node, counts: { ...node.counts, needs_you: 0 }, tasks: [] };
    expect(computeConversationSubtaskStatuses({ ...input, directionTree: { directions: [refreshed] } }).has("original")).toBe(false);
  });

  function recordedAgent(count: number) {
    const root = { id: taskID(parent.id), title: parent.title, manager: taskManagerID("assistant"),
      effective_direction_id: conversationID("original"), updated_at: AT };
    const idle = taskSummaryToTodo({ ...root, phase: "idle", idle: { reason: "not_started" } });
    const step = { ...root, id: taskID("child"), part_of: root.id, title: "Pick a date", quiet: true,
      notes: "", created_at: AT, done_at: null, agents: [], origin: "original" };
    const briefing = taskDetailToTodoRow({ ...step, phase: "needs_you", supervision: { supervisor: "original", state: "needs_user" },
      ask: { outcome: "decide", verdict: "Friday?", asked_at: AT, for_briefing: true } })!;
    const moved = taskDetailToTodoRow({ ...step, phase: "pending_review", supervision: { supervisor: "current", state: "user_check" },
      delivery: { state: "pr", unblock: "user" } })!;
    const owner = { machine_id: "box", session_id: "parent-worker" };
    const tree = (state: string, named = idle) => normalizeTree({ directions: [{ ...parentTree, counts: { ...parentTree.counts, needs_you: count },
      tasks: [{ ...parentTree.tasks[0], id: named.id, title: named.title, agents: [{ ...owner, title: "Check date", agent: "codex", state }] }] }] });
    return { idle, briefing, moved, owner, tree };
  }

  it.each([0, 1])("keeps a direction parent's recorded question with only hidden steps (%i anonymous)", (anonymous) => {
    const count = 1 + anonymous;
    const { idle, briefing, moved, owner, tree } = recordedAgent(count);
    const question: Interaction = { ...owner, id: "ask", kind: "question", folded_under: "original", folded_under_machine_id: "hub" };
    const badge = (child: Todo, state: string, interactions: Interaction[], named = idle) => {
      const directionTree = tree(state, named);
      const statuses = computeConversationSubtaskStatuses({ todos: [idle, child], knownConversationIds: homes, directionTree, interactions });
      const base = new Map([["original", { needs_you: count, running: false }]]);
      return mergeLeaderCountsWithSubtasks(base, statuses).get("original")?.needs_you;
    };
    for (const child of [briefing, moved]) {
      expect([badge(child, "needs_you", []), badge(child, "needs_you", [question])]).toEqual([count, count]);
      expect([badge(child, "working", []), badge(child, "working", [question])]).toEqual([anonymous, count]);
      expect(badge(child, "needs_you", [{ ...question, kind: "permission" }], child)).toBe(anonymous);
    }
  });

  it.each([0, 1])("uses the live Agent after answering while the direction tree is unchanged (%i anonymous)", (anonymous) => {
    const count = 1 + anonymous;
    const { idle, briefing, moved, owner, tree } = recordedAgent(count);
    const directionTree = tree("needs_you");
    const base = new Map([["original", { needs_you: count, running: false }]]);
    const session = makeSession({ ...owner, manager: "assistant", state: "needs_you", status: "blocked" });
    const question: Interaction = { ...owner, manager: session.manager, id: "ask", kind: "question" };
    const answer = { [question.id]: { ix: question, resolution: { answers: { "Friday?": "Yes" } }, at: Date.parse(AT) } };
    const working: Session = { ...session, state: "working", status: "active" };
    for (const todos of [[idle], [idle, briefing], [idle, moved]]) {
      const observe = createDirectionAgentWaitObserver();
      const status = (live?: Session, interactions: Interaction[] = [], answered: Record<string, AnsweredCard> = {}) => {
        const raw = withInteractionLookup(taskSessionLookup({ sessions: {}, sessionSummaries: live ? [live] : [], taskRows: {} }), interactions);
        const lookup = answeredLookup(raw, interactions, answered);
        const settledTreeAgents = observe(directionTree, raw, answered);
        const statuses = computeConversationSubtaskStatuses({ todos, knownConversationIds: homes, directionTree, interactions, lookup, settledTreeAgents, manager: "assistant" });
        return mergeLeaderCountsWithSubtasks(base, statuses).get("original");
      };
      expect(status({ ...working, machine_id: "other" })?.needs_you).toBe(count);
      const results = [status(), status(session, [question]), status(session, [], answer), status(working),
        status({ ...session, state: "idle", status: "idle" }), status(working, [{ ...question, id: "next" }], answer)];
      expect(results.map((row) => row?.needs_you)).toEqual([count, count, anonymous, anonymous, anonymous, count]);
      expect([results[2]?.running, results[3]?.running]).toEqual([true, true]);
    }
  });

  it.each([0, 1])("settles a remotely answered card when the worker resumes before interaction_resolved (%i anonymous)", (anonymous) => {
    const count = 1 + anonymous;
    const { idle, briefing, moved, owner, tree } = recordedAgent(count);
    const directionTree = tree("needs_you");
    const base = new Map([["original", { needs_you: count, running: false }]]);
    const waiting = makeSession({ ...owner, manager: "assistant", state: "needs_you", status: "blocked" });
    const working: Session = { ...waiting, state: "working", status: "active" };
    const question: Interaction = { ...owner, manager: waiting.manager, id: "ask", kind: "question", created_at: AT };
    const next: Interaction = { ...question, id: "next", created_at: "2026-12-22T10:01:00Z" };
    const nextTurn: Interaction = { ...next, created_at: "2026-12-22T10:02:00Z" };
    for (const todos of [[idle], [idle, briefing], [idle, moved]]) {
      const sequence = (steps: Array<[Session, Interaction[]]>) => {
        const observe = createDirectionAgentWaitObserver();
        return steps.map(([live, interactions]) => {
          const raw = withInteractionLookup(taskSessionLookup({ sessions: {}, sessionSummaries: [live], taskRows: {} }), interactions);
          const lookup = answeredLookup(raw, interactions, {});
          const settledTreeAgents = observe(directionTree, raw, {});
          const statuses = computeConversationSubtaskStatuses({ todos, knownConversationIds: homes, directionTree, interactions, lookup, settledTreeAgents, manager: "assistant" });
          return mergeLeaderCountsWithSubtasks(base, statuses).get("original");
        });
      };
      // The worker resumes while the old card is still pending, then the same card is withdrawn.
      const settled = sequence([[waiting, [question]], [working, [question]], [working, []]]);
      expect(settled.map((row) => row?.needs_you)).toEqual([count, count, anonymous]);
      expect(settled[2]?.running).toBe(true);
      // A new card arriving before or after the old one is withdrawn stays visible.
      const renewed = sequence([[waiting, [question]], [working, [question]], [working, [question, next]], [working, [next]]]);
      expect(renewed.map((row) => row?.needs_you)).toEqual([count, count, count, count]);
      const replaced = sequence([[waiting, [question]], [working, [question]], [working, [next]], [working, [nextTurn]]]);
      expect(replaced.map((row) => row?.needs_you)).toEqual([count, count, count, count]);
      const afterWithdrawal = sequence([[waiting, [question]], [working, [question]], [working, []], [working, [next]], [working, [nextTurn]]]);
      expect(afterWithdrawal.map((row) => row?.needs_you)).toEqual([count, count, anonymous, count, count]);
    }
  });

  it("keeps a new occurrence of the same card id visible after the old stop evidence", () => {
    const { idle, owner, tree } = recordedAgent(1);
    const directionTree = tree("needs_you");
    const waiting = makeSession({ ...owner, manager: "assistant", state: "needs_you", status: "blocked" });
    const working: Session = { ...waiting, state: "working", status: "active" };
    const old: Interaction = { ...owner, manager: waiting.manager, id: "ask", kind: "question", created_at: AT };
    const replacement: Interaction = { ...old, created_at: "2026-12-22T10:01:00Z" };
    const observe = createDirectionAgentWaitObserver();
    const status = (live: Session, interactions: Interaction[]) => {
      const raw = withInteractionLookup(taskSessionLookup({ sessions: {}, sessionSummaries: [live], taskRows: {} }), interactions);
      const lookup = answeredLookup(raw, interactions, {});
      const settledTreeAgents = observe(directionTree, raw, {});
      const statuses = computeConversationSubtaskStatuses({ todos: [idle], knownConversationIds: homes, directionTree, interactions, lookup, settledTreeAgents, manager: "assistant" });
      return statuses.get("original")?.needsYou ?? 0;
    };
    expect([status(waiting, [old]), status(working, [old]), status(working, [replacement])]).toEqual([1, 1, 1]);
  });

  it("invalidates held stop evidence when working continuity is uncertain", () => {
    const { owner, tree } = recordedAgent(1);
    const directionTree = tree("needs_you");
    const waiting = makeSession({ ...owner, manager: "assistant", state: "needs_you", status: "blocked" });
    const working: Session = { ...waiting, state: "working", status: "active" };
    const question: Interaction = { ...owner, manager: waiting.manager, id: "ask", kind: "question", created_at: AT };
    const raw = (live: Session | undefined, interactions: Interaction[]) =>
      withInteractionLookup(taskSessionLookup({ sessions: {}, sessionSummaries: live ? [live] : [], taskRows: {} }), interactions);
    const prepared = () => {
      const observe = createDirectionAgentWaitObserver();
      expect(observe(directionTree, raw(waiting, [question])).size).toBe(0);
      expect(observe(directionTree, raw(working, [question])).size).toBe(0);
      return observe;
    };
    const interruptions: Array<[string, (observe: ReturnType<typeof createDirectionAgentWaitObserver>) => void]> = [
      ["unknown", (observe) => expect.soft(observe(directionTree, raw({ ...working, state: "unknown" }, [question])).size).toBe(0)],
      ["idle", (observe) => expect.soft(observe(directionTree, raw({ ...working, state: "idle", status: "idle" }, [question])).size).toBe(0)],
      ["missing session", (observe) => expect.soft(observe(directionTree, raw(undefined, [question])).size).toBe(0)],
      ["missing card list", (observe) => expect.soft(observe(directionTree, makeSessionLookup([working], undefined)).size).toBe(0)],
      ["disconnect", (observe) => expect.soft(observe(directionTree, raw(working, [question]), {}, false).size).toBe(0)],
      ["failed tree read", (observe) => expect.soft(observe(null, raw(working, [question])).size).toBe(0)],
      ["empty tree snapshot", (observe) => expect.soft(observe({ directions: [], conversations: [] }, raw(working, [question])).size).toBe(0)],
    ];
    for (const [name, interrupt] of interruptions) {
      const observe = prepared();
      interrupt(observe);
      expect.soft(observe(directionTree, raw(working, [])).size, name).toBe(0);
    }
    const settled = createDirectionAgentWaitObserver();
    expect(settled(directionTree, raw(waiting, [question])).size).toBe(0);
    expect(settled(directionTree, raw(working, [question])).size).toBe(0);
    expect(settled(directionTree, raw(working, [])).size).toBe(1);
    expect.soft(settled(directionTree, raw({ ...working, state: "unknown" }, [])).size, "resumed settlement cleared on unknown").toBe(0);
    expect.soft(settled(directionTree, raw(working, [])).size, "unknown settlement does not return").toBe(0);
  });

  it("keeps an ordinary same-conversation sub-decision when its idle parent does not carry it", () => {
    const { idle, briefing, owner, tree } = recordedAgent(1);
    const ordinary: Todo = { ...briefing, quiet: false, ask: briefing.ask ? { ...briefing.ask, for_briefing: false } : undefined };
    const directionTree = tree("needs_you");
    const waiting = makeSession({ ...owner, manager: "assistant", state: "needs_you", status: "blocked" });
    const working: Session = { ...waiting, state: "working", status: "active" };
    const question: Interaction = { ...owner, manager: waiting.manager, id: "ask", kind: "question", created_at: AT };
    const observe = createDirectionAgentWaitObserver();
    const status = (live: Session, interactions: Interaction[]) => {
      const raw = withInteractionLookup(taskSessionLookup({ sessions: {}, sessionSummaries: [live], taskRows: {} }), interactions);
      const lookup = answeredLookup(raw, interactions, {});
      const settledTreeAgents = observe(directionTree, raw, {});
      return computeConversationSubtaskStatuses({ todos: [idle, ordinary], knownConversationIds: homes, directionTree, interactions, lookup, settledTreeAgents, manager: "assistant" }).get("original");
    };
    expect(status(waiting, [question])?.needsYou).toBe(1);
    expect(status(working, [question])?.needsYou).toBe(1);
    const row = status(working, []);
    expect(row?.needsYou).toBe(1);
    expect(row?.activeCount).toBe(1);
  });

  it.each([0, 1])("keeps a new question folded under the current supervisor out of the former home (%i anonymous)", (anonymous) => {
    const count = 1 + anonymous;
    const { idle, moved, owner, tree } = recordedAgent(count);
    const directionTree = tree("needs_you");
    const session = makeSession({ ...owner, manager: "assistant", state: "working", status: "active" });
    const transfer = { ...moved, agents: [{ ...owner, linked_at: AT }] };
    const status = (folded_under: string, observedWaiting: boolean) => {
      const observe = createDirectionAgentWaitObserver();
      if (observedWaiting) observe(directionTree, makeSessionLookup([{ ...session, state: "needs_you" }], []));
      const interactions: Interaction[] = [{ ...owner, manager: session.manager, id: "next", kind: "question", folded_under, folded_under_machine_id: "hub" }];
      const lookup = makeSessionLookup([session], interactions);
      const settledTreeAgents = observe(directionTree, lookup);
      return computeConversationSubtaskStatuses({
        todos: [idle, transfer], knownConversationIds: homes, directionTree, interactions, lookup, settledTreeAgents, manager: "assistant",
      });
    };
    for (const observedWaiting of [true, false]) {
      const current = status("current", observedWaiting);
      expect(current.get("current")).toMatchObject({ needsYou: 1, items: [{ key: "task:child" }] });
      expect(current.get("original")).toMatchObject({ needsYou: anonymous, running: 1, items: [{ key: "task:parent", phase: "running" }] });
      expect(status("original", observedWaiting).get("original")?.needsYou).toBe(count);
    }
  });

  it("matches an answer after the pending card is removed and before its session loads", () => {
    const { owner, tree } = recordedAgent(1);
    const directionTree = tree("needs_you");
    const question: Interaction = { ...owner, id: "ask", kind: "question", created_at: AT };
    const answered = { ask: { ix: question, resolution: { answers: { "Friday?": "Yes" } } } };
    const observe = createDirectionAgentWaitObserver();
    const lookup = makeSessionLookup([], []);
    expect(observe(directionTree, makeSessionLookup([], [question])).size).toBe(0);
    expect(observe(directionTree, lookup).size).toBe(0);
    expect(observe(directionTree, lookup, answered).size).toBe(1);
    expect(observe(null, lookup).size).toBe(0);
    expect(observe(tree("needs_you"), lookup).size).toBe(1);
    expect(observe(tree("working"), lookup).size).toBe(0);
    expect(observe(tree("needs_you"), lookup, answered).size).toBe(0);
  });

  it.each(["working", "removed"])("keeps a new tree request on the same Agent after its prior row was %s", (clear) => {
    const { idle, owner, tree } = recordedAgent(1);
    const session = makeSession({ ...owner, manager: "assistant", state: "working", status: "active" });
    const observe = createDirectionAgentWaitObserver();
    const cleared = tree("working");
    const home = cleared.directions[0];
    home.counts.needs_you = 0;
    if (clear === "removed") home.tasks = [];
    else home.tasks![0].state = "working";
    const status = (directionTree: DirectionTree, live = session) => {
      const lookup = makeSessionLookup([live], []);
      const settledTreeAgents = observe(directionTree, lookup);
      const statuses = computeConversationSubtaskStatuses({
        todos: [idle], knownConversationIds: homes, directionTree, lookup, settledTreeAgents, manager: "assistant",
      });
      return statuses.get("original")?.needsYou ?? 0;
    };
    expect(status(tree("needs_you"))).toBe(1);
    expect(status(tree("needs_you"), { ...session, state: "needs_you", status: "blocked" })).toBe(1);
    expect(status(tree("needs_you"), { ...session, state: "unknown" })).toBe(1);
    expect([status(tree("needs_you")), status(tree("needs_you"))]).toEqual([0, 0]);
    expect([status(cleared), status(tree("needs_you")), status(tree("needs_you"))]).toEqual([0, 1, 1]);
  });

  const ownKinds = ["question", "tool", "decision", "future" as NonNullable<Todo["needs"]>["kind"]] as const;
  it.each(ownKinds)("keeps a Core parent's own %s before its bound run and cards arrive", (kind) => {
    const own: Todo = { ...parent, view: undefined, phase: "needs_you", needs: { kind },
      agents: [{ machine_id: "box", session_id: "parent-worker", linked_at: AT }] };
    const statuses = computeConversationSubtaskStatuses({
      todos: [own, held], directionTree: { directions: [parentTree] }, sessions: [], interactions: [],
    });
    expect(statuses.get("original")).toMatchObject({ needsYou: 1, items: [{ key: "task:parent" }] });
  });

  it("preserves parent requests, other actionable steps and incomplete projections alongside a held step", () => {
    const other = { ...held, id: "other", quiet: false, ask: { ...held.ask!, for_briefing: false } };
    const two = { ...parent, view: { ...parent.view!, steps: { done: 0, total: 2 } } };
    const check = (root: Todo, ...others: Todo[]) => expect(computeConversationSubtaskStatuses({
      todos: [root, held, ...others], knownConversationIds: homes,
    }).get("original")).toMatchObject({ needsYou: 1, items: [{ key: "task:parent" }] });
    check({ ...parent, ask: other.ask });
    check({ ...parent, delivery: { state: "pr", unblock: "user" } });
    check({ ...parent, view: { ...parent.view!, asks: [{ id: "run:worker", kind: "question", home: "run" }] } });
    check({ ...parent, view: { ...parent.view!, asks: [{ id: "step:missing/ask", kind: "decision", home: "todo" }] } });
    check({ ...parent, view: { ...parent.view!, line: { key: "decision" } } });
    check({ ...parent, view: undefined, phase: "needs_you", ask_pending: true });
    check({ ...parent, view: undefined, phase: "needs_you", needs: { kind: "question" } });
    const unreadable = makeTodo({ id: "other", title: "Other request", origin: "original", part_of: parent.id, phase: "future" as Todo["phase"] });
    check({ ...two, view: { ...two.view, asks: [{ id: "step:other/ask", kind: "decision", home: "todo" }] } }, unreadable);
    check({ ...parent, view: undefined, phase: "needs_you" }, unreadable);
    check(two, other);
    check(two);
  });

  it("counts running + starting together when both exist and preserves pending open plans as needs_you", () => {
    const plans: Record<string, TaskPlan> = {
      "plan-open": {
        id: "plan-open",
        conversation: "dir-b",
        state: "open",
        tasks: [{ title: "Confirm rollout", prompt: "Roll out change", machine: "mac", cwd: "/repo" }],
      },
    };
    const todos: Todo[] = [
      makeTodo({ id: "t-run-1", title: "Run 1", origin: "dir-a", agents: [{ machine_id: "mac", session_id: "s1", linked_at: AT }] }),
      makeTodo({ id: "t-run-2", title: "Run 2", origin: "dir-a", agents: [{ machine_id: "mac", session_id: "s2", linked_at: AT }] }),
      makeTodo({ id: "t-start-3", title: "Start 3", origin: "dir-a", plan_id: "p-a", view: { phase: "working", section: "working", reason: "starting", rank: 0 } }),
    ];
    const sessions: Session[] = [
      makeSession({ machine_id: "mac", session_id: "s1", state: "working", status: "working" }),
      makeSession({ machine_id: "mac", session_id: "s2", state: "working", status: "working" }),
    ];
    const res = computeConversationSubtaskStatuses({
      todos,
      sessions,
      plans,
      knownConversationIds: new Set(["dir-a", "dir-b"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:05:00Z"),
    });
    expect(res.get("dir-a")).toMatchObject({ phase: "running", running: 2, starting: 1, activeCount: 3 });
    expect(res.get("dir-b")).toMatchObject({ phase: "needs_you", needsYou: 1, activeCount: 1 });

    const merged = mergeLeaderCountsWithSubtasks(new Map(), res);
    expect(merged.get("dir-a")).toEqual({ running: true, needs_you: 0 });
    expect(merged.get("dir-b")).toEqual({ running: false, needs_you: 1 });
  });

  it("folds a multi-level carried delivery approval into its highest visible carrier root", () => {
    const middle: Todo = makeTodo({
      id: "middle", title: "Prepare notes", origin: "original", part_of: parent.id,
      phase: "idle", idle: { reason: "not_started" },
    });
    const approval: Todo = makeTodo({
      id: "approval", title: "Approve release", origin: "original", part_of: middle.id, phase: "pending_review",
      quiet: true, supervision: { supervisor: "original", state: "user_check" },
      delivery: { state: "pr", unblock: "user" },
    });
    const status = computeConversationSubtaskStatuses({
      todos: [parent, middle, approval], conversationNodes: [parentTree], knownConversationIds: homes,
    }).get("original");
    expect(status).toMatchObject({ needsYou: 1, running: 0, starting: 0, items: [{ key: "task:parent", phase: "needs_you" }] });
  });

  it("prunes historical workers, stale evidence, and withdrawn card DTOs after cards resolve", () => {
    const count = 2000;
    const workers: Session[] = Array.from({ length: count }, (_, i) =>
      makeSession({ machine_id: "studio", session_id: `team/w${i}`, state: "needs_you", status: "blocked" }));
    const cards: Interaction[] = workers.map((s, i) => ({
      machine_id: s.machine_id, session_id: s.session_id, id: `card-${i}`, kind: "question", created_at: AT,
    }));
    let sessionQueries = 0;
    let cardQueries = 0;
    const lookupFor = (sessions: readonly Session[], interactions: readonly Interaction[]) => {
      const base = makeSessionLookup([...sessions], interactions);
      const lookup = ((mid: string, sid: string) => {
        sessionQueries++;
        return base(mid, sid);
      }) as ReturnType<typeof makeSessionLookup>;
      lookup.pendingCards = (mid: string, sid: string) => {
        cardQueries++;
        return base.pendingCards?.(mid, sid);
      };
      return lookup;
    };
    const observe = createDirectionAgentWaitObserver();
    observe(undefined, lookupFor(workers, cards), {}, true, cards);
    const working = workers.map((s) => ({ ...s, state: "working" as const, status: "working", pending_interactions: 0 }));
    observe(undefined, lookupFor(working, cards), {});
    observe(undefined, lookupFor(working, []), {});
    // Clear the sessions and the tree while workers were withdrawn; the update prunes them, so the next one queries none.
    const emptyNode = normalizeTree({ directions: [{ id: "studio", name: "Studio", counts: { needs_you: 0 }, tasks: [] }] });
    observe(emptyNode, lookupFor([], []), {});
    sessionQueries = 0;
    cardQueries = 0;
    observe(emptyNode, lookupFor([], []), {});
    expect({ sessionQueries, cardQueries }).toEqual({ sessionQueries: 0, cardQueries: 0 });
  });

  it.each([0, 1])("does not re-add a stale named tree row after Core settled the task (%i anonymous)", (anonymous) => {
    const root = { id: taskID("draft"), title: "Draft", manager: taskManagerID("assistant"),
      effective_direction_id: conversationID("notes"), updated_at: AT, created_at: AT };
    const owner = { machine_id: "studio", session_id: "writer" };
    const detail = (patch: Record<string, unknown>) => taskDetailToTodoRow({ ...root, ...patch } as never)!;
    const deferredTodo = detail({ phase: "needs_you", ask_pending: true,
      supervision: { supervisor: "notes", state: "needs_user" }, ask: { outcome: "decide", verdict: "Friday?", asked_at: AT, for_briefing: false } });
    const cases: Array<{ name: string; todo: Todo; deferred?: Record<string, unknown>; active?: boolean }> = [
      { name: "done", todo: taskSummaryToTodo({ ...root, phase: "done" } as never) },
      { name: "waiting dependency", todo: taskSummaryToTodo({ ...root, phase: "waiting", wait: { kind: "dependency" } } as never) },
      { name: "working", todo: taskSummaryToTodo({ ...root, phase: "working" } as never), active: true },
      { name: "ordinary acceptance", todo: detail({ phase: "pending_review", supervision: { supervisor: "notes", state: "user_check" } }) },
      { name: "local defer", todo: deferredTodo, deferred: { [decisionLaterKey(deferredTodo)]: true } },
    ];
    for (const c of cases) {
      const tree = normalizeTree({
        directions: [{ id: "notes", name: "Notes", counts: { needs_you: 1 + anonymous, ...(c.active ? { working: 1 } : {}) },
          tasks: [{ id: root.id, title: root.title, state: "needs_you",
            agents: [{ ...owner, title: "Write notes", state: "needs_you" }] }] }],
      });
      const status = computeConversationSubtaskStatuses({
        todos: [c.todo], directionTree: tree, knownConversationIds: new Set(["notes"]), mainId: "main", deferred: c.deferred ?? {},
      }).get("notes");
      expect.soft(status?.needsYou ?? 0, c.name).toBe(anonymous);
      if (c.active) expect(status?.running ?? 0, `${c.name} running`).toBe(1);
      else expect.soft(status?.activeCount ?? 0, `${c.name} active`).toBe(anonymous);
    }
  });

  it("keeps slash-colliding worker tuples distinct when only one session answers", () => {
    const aOwner = { machine_id: "studio/eu", session_id: "writer" };
    const bOwner = { machine_id: "studio", session_id: "eu/writer" };
    const a = makeSession({ ...aOwner, manager: "assistant", state: "needs_you", status: "blocked" });
    const b = makeSession({ ...bOwner, manager: "assistant", state: "needs_you", status: "blocked" });
    const cardA: Interaction = { ...aOwner, manager: "assistant", id: "a", kind: "question", created_at: AT };
    const cardB: Interaction = { ...bOwner, manager: "assistant", id: "b", kind: "question", created_at: "2026-12-22T10:00:30Z" };
    const tree = normalizeTree({
      directions: [{ id: "notes", name: "Notes", counts: { needs_you: 2 }, tasks: [{ id: "draft", title: "Draft", state: "needs_you",
        agents: [{ ...aOwner, title: "A", state: "needs_you" }, { ...bOwner, title: "B", state: "needs_you" }] }] }],
    });
    const [agentA, agentB] = tree.directions[0].tasks![0].agents!;
    const base = makeSessionLookup([a, b], [cardA, cardB]);
    expect(base.pendingCards!(aOwner.machine_id, aOwner.session_id)).toEqual([cardA]);
    expect(base.pendingCards!(bOwner.machine_id, bOwner.session_id)).toEqual([cardB]);

    const remote = createDirectionAgentWaitObserver();
    expect(remote(tree, base).size).toBe(0);
    const afterRemote = remote(tree, makeSessionLookup([{ ...a, state: "working", status: "working" }, b], [cardB]));
    expect([...afterRemote]).toEqual([agentA]);
    expect(afterRemote.has(agentB)).toBe(false);

    const local = createDirectionAgentWaitObserver();
    expect(local(tree, base, {}, true, [cardA, cardB]).size).toBe(0);
    const answered = { a: { ix: cardA, resolution: { answers: { question: "Preview" } }, at: Date.parse(AT) } };
    const afterLocal = local(tree, makeSessionLookup([a, b], [cardB]), answered);
    expect([...afterLocal]).toEqual([agentA]);
    expect(afterLocal.has(agentB)).toBe(false);
    const localLookup = answeredLookup(makeSessionLookup([a, b], [cardB]), [cardB], answered);
    expect(localLookup(aOwner.machine_id, aOwner.session_id)?.state).toBe("working");
    expect(localLookup(bOwner.machine_id, bOwner.session_id)?.state).toBe("needs_you");
  });

  it.each(["unknown", "missing"] as const)("truncates a reverse card withdrawal interrupted by %s", (interruption) => {
    const { owner, tree } = recordedAgent(1);
    const directionTree = tree("needs_you");
    const waiting = makeSession({ ...owner, manager: "assistant", state: "needs_you", status: "blocked" });
    const working: Session = { ...waiting, state: "working", status: "active" };
    const question: Interaction = { ...owner, manager: waiting.manager, id: "ask", kind: "question", created_at: AT };
    const observe = createDirectionAgentWaitObserver();
    const raw = (live: Session | undefined, interactions: Interaction[]) =>
      withInteractionLookup(taskSessionLookup({ sessions: {}, sessionSummaries: live ? [live] : [], taskRows: {} }), interactions);
    expect(observe(directionTree, raw(waiting, [question])).size).toBe(0);
    expect(observe(directionTree, raw(waiting, [])).size).toBe(0);
    if (interruption === "unknown") {
      expect(observe(directionTree, raw({ ...waiting, state: "unknown" }, [])).size).toBe(0);
    } else {
      expect(observe(directionTree, raw(undefined, [])).size).toBe(0);
    }
    expect(observe(directionTree, raw(working, [])).size).toBe(0);
    expect(observe(directionTree, raw(working, [])).size).toBe(0);
  });

  it("re-observes workers and cards after a valid empty direction snapshot", () => {
    const { owner } = recordedAgent(1);
    const empty: DirectionTree = { directions: [], conversations: [] };
    const waiting = makeSession({ ...owner, manager: "assistant", state: "needs_you", status: "blocked" });
    const working: Session = { ...waiting, state: "working", status: "active" };
    const question: Interaction = { ...owner, manager: waiting.manager, id: "ask", kind: "question", created_at: AT };
    const waitingTree = normalizeTree({ directions: [{ id: "notes", name: "Notes", counts: { needs_you: 1 }, tasks: [{ id: "draft", title: "Draft", state: "needs_you",
      agents: [{ ...owner, title: "Write notes", state: "needs_you" }] }] }] });
    const observe = createDirectionAgentWaitObserver();
    const raw = (live: Session, interactions: Interaction[]) =>
      withInteractionLookup(taskSessionLookup({ sessions: {}, sessionSummaries: [live], taskRows: {} }), interactions);
    expect(observe(empty, raw(waiting, [question]), {}, true, [question]).size).toBe(0);
    expect(observe(empty, raw(working, [question]), {}, true, [question]).size).toBe(0);
    expect(observe(empty, raw(working, []), {}, true, []).size).toBe(0);
    expect(observe(waitingTree, raw(working, [])).size).toBe(1);
  });

  const countingLookups = () => {
    let sessionQueries = 0;
    let cardQueries = 0;
    const lookupFor = (sessions: readonly Session[], interactions: readonly Interaction[]) => {
      const base = makeSessionLookup([...sessions], interactions);
      const lookup = ((mid: string, sid: string) => {
        sessionQueries++;
        return base(mid, sid);
      }) as ReturnType<typeof makeSessionLookup>;
      lookup.pendingCards = (mid: string, sid: string) => {
        cardQueries++;
        return base.pendingCards?.(mid, sid);
      };
      return lookup;
    };
    return { lookupFor, reset: () => { sessionQueries = 0; cardQueries = 0; }, counts: () => ({ sessionQueries, cardQueries }) };
  };

  it("prunes withdrawn workers while their online idle sessions remain", () => {
    const count = 2000;
    const workers: Session[] = Array.from({ length: count }, (_, i) =>
      makeSession({ machine_id: "studio", session_id: `team/w${i}`, state: "idle", status: "idle" }));
    const cards: Interaction[] = workers.map((s, i) => ({
      machine_id: s.machine_id, session_id: s.session_id, id: `card-${i}`, kind: "question", created_at: AT,
    }));
    const queries = countingLookups();
    const observe = createDirectionAgentWaitObserver();
    observe(undefined, queries.lookupFor(workers, cards), {}, true, cards);
    observe(undefined, queries.lookupFor(workers, []), {}, true, []);
    const cleared = normalizeTree({ directions: [{ id: "studio", name: "Studio", counts: { needs_you: 0 }, tasks: [] }] });
    observe(cleared, queries.lookupFor(workers, []), {}, true, []);
    queries.reset();
    observe(cleared, queries.lookupFor(workers, []), {}, true, []);
    expect(queries.counts()).toEqual({ sessionQueries: 0, cardQueries: 0 });
  });

  it("keeps in-flight old-tree evidence until that tree lands, then clears records", async () => {
    const count = 2000;
    const workers: Session[] = Array.from({ length: count }, (_, i) =>
      makeSession({ machine_id: "studio", session_id: `team/w${i}`, state: "needs_you", status: "blocked" }));
    const working = workers.map((s) => ({ ...s, state: "working" as const, status: "working" }));
    const cards: Interaction[] = workers.map((s, i) => ({
      machine_id: s.machine_id, session_id: s.session_id, id: `card-${i}`, kind: "question", created_at: AT,
    }));
    let release!: () => void;
    let calls = 0;
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (!String(url).includes("/assistant/directions/tree")) return Response.json({});
      calls++;
      if (calls === 1) return Response.json({ directions: [{ id: "studio", name: "Studio", counts: { needs_you: 0 }, tasks: [] }] });
      return new Promise<Response>((resolve) => {
        release = () => resolve(Response.json({ directions: [{ id: "studio", name: "Studio", counts: { needs_you: 0 }, tasks: [] }] }));
      });
    }));
    try {
      resetDirectionTree();
      await refreshDirectionTree({ force: true });
      const held = refreshDirectionTree({ force: true });
      const queries = countingLookups();
      const observe = createDirectionAgentWaitObserver();
      observe(undefined, queries.lookupFor(workers, cards), {}, true, cards);
      observe(undefined, queries.lookupFor(working, cards), {}, true, cards);
      observe(undefined, queries.lookupFor(working, []), {}, true, []);
      queries.reset();
      observe(undefined, queries.lookupFor(working, []), {}, true, []);
      // Evidence still awaits the old tree read, so its worker record is not dropped prematurely.
      expect(queries.counts().sessionQueries).toBeGreaterThan(0);
      release();
      await held;
      observe(undefined, queries.lookupFor(working, []), {}, true, []);
      queries.reset();
      observe(undefined, queries.lookupFor([], []), {}, true, []);
      expect(queries.counts()).toEqual({ sessionQueries: 0, cardQueries: 0 });
    } finally {
      vi.unstubAllGlobals();
      resetDirectionTree();
    }
  });

  it("prunes locally answered workers after sessions and answer records are removed", () => {
    const count = 2000;
    const workers: Session[] = Array.from({ length: count }, (_, i) =>
      makeSession({ machine_id: "studio", session_id: `team/w${i}`, state: "needs_you", status: "blocked" }));
    const cards: Interaction[] = workers.map((s, i) => ({
      machine_id: s.machine_id, session_id: s.session_id, id: `card-${i}`, kind: "question", created_at: AT,
    }));
    const answered = Object.fromEntries(cards.map((ix) => [ix.id, { ix, resolution: { answers: {} }, at: Date.parse(AT) }]));
    const queries = countingLookups();
    const observe = createDirectionAgentWaitObserver();
    observe(undefined, queries.lookupFor(workers, cards), {}, true, cards);
    observe(undefined, queries.lookupFor(workers, []), answered, true, []);
    observe(undefined, queries.lookupFor([], []), {}, true, []);
    queries.reset();
    observe(undefined, queries.lookupFor([], []), {}, true, []);
    expect(queries.counts()).toEqual({ sessionQueries: 0, cardQueries: 0 });
  });

  it.each(["unknown", "missing"] as const)("keeps a reverse withdrawal interrupted after a refresh on %s waiting", (interruption) => {
    const { owner, tree } = recordedAgent(1);
    const directionTree = tree("needs_you");
    const waiting = makeSession({ ...owner, manager: "assistant", state: "needs_you", status: "blocked" });
    const working: Session = { ...waiting, state: "working", status: "active" };
    const question: Interaction = { ...owner, manager: waiting.manager, id: "ask", kind: "question", created_at: AT };
    const observe = createDirectionAgentWaitObserver();
    const raw = (live: Session | undefined, interactions: Interaction[]) =>
      withInteractionLookup(taskSessionLookup({ sessions: {}, sessionSummaries: live ? [live] : [], taskRows: {} }), interactions);
    expect(observe(directionTree, raw(waiting, [question])).size).toBe(0);
    expect(observe(directionTree, raw(waiting, [])).size).toBe(0);
    expect(observe(directionTree, raw(waiting, [])).size).toBe(0);
    if (interruption === "unknown") {
      expect(observe(directionTree, raw({ ...waiting, state: "unknown" }, [])).size).toBe(0);
    } else {
      expect(observe(directionTree, raw(undefined, [])).size).toBe(0);
    }
    expect(observe(directionTree, raw(working, [])).size).toBe(0);
    expect(observe(directionTree, raw(working, [])).size).toBe(0);
  });

  it("protects fresh withdrawal evidence across a refresh started after the card withdraws", async () => {
    const { owner } = recordedAgent(1);
    const waiting = makeSession({ ...owner, manager: "assistant", state: "needs_you", status: "blocked" });
    const working: Session = { ...waiting, state: "working", status: "active" };
    const question: Interaction = { ...owner, manager: waiting.manager, id: "ask", kind: "question", created_at: AT };
    const waitingTree = normalizeTree({ directions: [{ id: "notes", name: "Notes", counts: { needs_you: 1 }, tasks: [{ id: "draft", title: "Draft", state: "needs_you",
      agents: [{ ...owner, title: "Write notes", state: "needs_you" }] }] }] });
    const emptyTree = { directions: [{ id: "studio", name: "Studio", counts: { needs_you: 0 }, tasks: [] }] };
    let held!: () => void;
    let calls = 0;
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (!String(url).includes("/assistant/directions/tree")) return Response.json({});
      calls++;
      if (calls === 1) return Response.json(emptyTree);
      return new Promise<Response>((resolve) => { held = () => resolve(Response.json({ directions: waitingTree.directions })); });
    }));
    try {
      resetDirectionTree();
      await refreshDirectionTree({ force: true });
      const observe = createDirectionAgentWaitObserver();
      const raw = (live: Session, interactions: Interaction[]) =>
        withInteractionLookup(taskSessionLookup({ sessions: {}, sessionSummaries: [live], taskRows: {} }), interactions);
      expect(observe(emptyTree as never, raw(waiting, [question]), {}, true, [question]).size).toBe(0);
      expect(observe(emptyTree as never, raw(working, [question]), {}, true, [question]).size).toBe(0);
      expect(observe(emptyTree as never, raw(working, []), {}, true, []).size).toBe(0);
      const refresh = refreshDirectionTree({ force: true });
      await vi.waitFor(() => expect(held).toBeDefined());
      expect(observe(emptyTree as never, raw(working, []), {}, true, []).size).toBe(0);
      held();
      await refresh;
      expect(observe(waitingTree, raw(working, [])).size).toBe(1);
    } finally {
      vi.unstubAllGlobals();
      resetDirectionTree();
    }
  });

  it("rebuilds an armed working card after a concurrent empty snapshot lands before withdrawal", () => {
    const { owner, tree } = recordedAgent(1);
    const directionTree = tree("needs_you");
    const waiting = makeSession({ ...owner, manager: "assistant", state: "needs_you", status: "blocked" });
    const working: Session = { ...waiting, state: "working", status: "active" };
    const question: Interaction = { ...owner, manager: waiting.manager, id: "ask", kind: "question", created_at: AT };
    const empty: DirectionTree = { directions: [], conversations: [] };
    const observe = createDirectionAgentWaitObserver();
    const raw = (live: Session, interactions: Interaction[]) =>
      withInteractionLookup(taskSessionLookup({ sessions: {}, sessionSummaries: [live], taskRows: {} }), interactions);
    expect(observe(directionTree, raw(waiting, [question]), {}, true, [question]).size).toBe(0);
    expect(observe(directionTree, raw(working, [question]), {}, true, [question]).size).toBe(0);
    expect(observe(empty, raw(working, [question]), {}, true, [question]).size).toBe(0);
    expect(observe(empty, raw(working, []), {}, true, []).size).toBe(0);
    expect(observe(directionTree, raw(working, [])).size).toBe(1);
  });

  it("settles a failed tree read in flight state so withdrawn workers prune to zero queries", async () => {
    const count = 2000;
    const makeWorkers = (offset: number): Session[] => Array.from({ length: count }, (_, i) =>
      makeSession({ machine_id: "studio", session_id: `team/w${offset + i}`, state: "needs_you", status: "blocked" }));
    const cardsFor = (workers: Session[]): Interaction[] => workers.map((s, i) => ({
      machine_id: s.machine_id, session_id: s.session_id, id: `card-${s.session_id}-${i}`, kind: "question", created_at: AT,
    }));
    const oldWorkers = makeWorkers(0);
    const newWorkers = makeWorkers(count);
    const oldCards = cardsFor(oldWorkers);
    const newCards = cardsFor(newWorkers);
    let reads = 0;
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (!String(url).includes("/assistant/directions/tree")) return Response.json({});
      reads++;
      if (reads === 1) return Response.json({ directions: [{ id: "studio", name: "Studio", counts: { needs_you: 0 }, tasks: [] }] });
      return new Response(JSON.stringify({ error: "boom" }), { status: 500, headers: { "Content-Type": "application/json" } });
    }));
    try {
      resetDirectionTree();
      await refreshDirectionTree({ force: true });
      const queries = countingLookups();
      const observe = createDirectionAgentWaitObserver();
      observe(undefined, queries.lookupFor(oldWorkers, oldCards), {}, true, oldCards);
      await refreshDirectionTree({ force: true });
      expect(directionTreeReadState()[4].size).toBe(0);
      observe(undefined, queries.lookupFor(newWorkers, newCards), {}, true, newCards);
      observe(undefined, queries.lookupFor([], []), {}, true, []);
      observe(undefined, queries.lookupFor([], []), {}, true, []);
      queries.reset();
      observe(undefined, queries.lookupFor([], []), {}, true, []);
      expect(queries.counts()).toEqual({ sessionQueries: 0, cardQueries: 0 });
    } finally {
      vi.unstubAllGlobals();
      resetDirectionTree();
    }
  });

  it("does not double-count a worker reassigned to another task in the same or another direction while preserving an old task's own decision", () => {
    const worker = { machine_id: "studio", session_id: "writer" };
    const card: Interaction = { ...worker, id: "ask-next", kind: "question", created_at: AT };
    const staleTree = normalizeTree({
      directions: [
        {
          id: "dir-a",
          name: "Dir A",
          counts: { needs_you: 1, working: 0, stuck: 0, review: 0 },
          tasks: [{ id: "old", title: "Old task", state: "needs_you", agents: [{ ...worker, title: "Writer", state: "needs_you" }] }],
        },
        {
          id: "dir-b",
          name: "Dir B",
          counts: { needs_you: 0, working: 0, stuck: 0, review: 0 },
          tasks: [],
        },
      ],
    });
    const oldIdle = taskSummaryToTodo({
      id: taskID("old"),
      title: "Old task",
      manager: taskManagerID("assistant"),
      effective_direction_id: conversationID("dir-a"),
      updated_at: AT,
      phase: "idle",
      idle: { reason: "not_started" },
    });
    const oldOwnDecision = taskDetailToTodoRow({
      id: taskID("old"),
      title: "Old task",
      manager: taskManagerID("assistant"),
      effective_direction_id: conversationID("dir-a"),
      origin: "dir-a",
      created_at: AT,
      updated_at: AT,
      done_at: null,
      notes: "",
      quiet: false,
      agents: [],
      phase: "needs_you",
      supervision: { supervisor: "dir-a", state: "needs_user" },
      ask: { outcome: "decide", verdict: "Keep old plan?", asked_at: AT },
    })!;
    const nextIn = (dir: string): Todo => makeTodo({
      id: "next",
      title: "Next task",
      origin: dir,
      effective_direction_id: dir,
      agents: [{ ...worker, linked_at: AT }],
    });
    const tiedSession = makeSession({ ...worker, state: "needs_you", status: "blocked", todo: { id: "next", title: "Next task" } });
    const untiedSession = makeSession({ ...worker, state: "needs_you", status: "blocked" });
    const known = new Set(["dir-a", "dir-b"]);

    // Same-direction reassignment: dir-a badge is 1 (not 2), and 2 only when old task has its own independent decision.
    for (const session of [tiedSession, untiedSession]) {
      const sameDir = computeConversationSubtaskStatuses({
        directionTree: staleTree,
        todos: [oldIdle, nextIn("dir-a")],
        sessions: [session],
        interactions: [card],
        knownConversationIds: known,
      });
      expect(sameDir.get("dir-a")?.needsYou).toBe(1);
      expect(sameDir.get("dir-a")?.items.map((i) => i.key)).toEqual(["task:next"]);

      const sameDirWithOwn = computeConversationSubtaskStatuses({
        directionTree: staleTree,
        todos: [oldOwnDecision, nextIn("dir-a")],
        sessions: [session],
        interactions: [card],
        knownConversationIds: known,
      });
      expect(sameDirWithOwn.get("dir-a")?.needsYou).toBe(2);
    }

    // Cross-direction reassignment: [dir-a, dir-b] is [0, 1], and [1, 1] when old task keeps its own decision.
    for (const session of [tiedSession, untiedSession]) {
      const crossDir = computeConversationSubtaskStatuses({
        directionTree: staleTree,
        todos: [oldIdle, nextIn("dir-b")],
        sessions: [session],
        interactions: [card],
        knownConversationIds: known,
      });
      expect([crossDir.get("dir-a")?.needsYou ?? 0, crossDir.get("dir-b")?.needsYou ?? 0]).toEqual([0, 1]);

      const crossDirWithOwn = computeConversationSubtaskStatuses({
        directionTree: staleTree,
        todos: [oldOwnDecision, nextIn("dir-b")],
        sessions: [session],
        interactions: [card],
        knownConversationIds: known,
      });
      expect([crossDirWithOwn.get("dir-a")?.needsYou ?? 0, crossDirWithOwn.get("dir-b")?.needsYou ?? 0]).toEqual([1, 1]);
    }
  });

  it("keeps bounded reverse-withdrawal marker across a refresh started between resolve and working, then prunes to zero", async () => {
    const { owner } = recordedAgent(1);
    const waiting = makeSession({ ...owner, manager: "assistant", state: "needs_you", status: "blocked" });
    const working: Session = { ...waiting, state: "working", status: "active" };
    const question: Interaction = { ...owner, manager: waiting.manager, id: "ask", kind: "question", created_at: AT };
    const workingTree = normalizeTree({ directions: [{ id: "notes", name: "Notes", counts: { needs_you: 0, working: 1 }, tasks: [{ id: "draft", title: "Draft", state: "working",
      agents: [{ ...owner, title: "Write notes", state: "working" }] }] }] });
    const waitingTree = normalizeTree({ directions: [{ id: "notes", name: "Notes", counts: { needs_you: 1 }, tasks: [{ id: "draft", title: "Draft", state: "needs_you",
      agents: [{ ...owner, title: "Write notes", state: "needs_you" }] }] }] });
    let release!: () => void;
    let calls = 0;
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (!String(url).includes("/assistant/directions/tree")) return Response.json({});
      calls++;
      if (calls === 1) return Response.json({ directions: workingTree.directions });
      return new Promise<Response>((resolve) => {
        release = () => resolve(Response.json({ directions: waitingTree.directions }));
      });
    }));
    try {
      resetDirectionTree();
      await refreshDirectionTree({ force: true });
      const observe = createDirectionAgentWaitObserver();
      const queries = countingLookups();
      observe(workingTree, queries.lookupFor([waiting], [question]), {}, true, [question]);
      // Card withdraws while working tree has no waiting row and no refresh is in flight yet.
      observe(workingTree, queries.lookupFor([waiting], []), {}, true, []);
      // Refresh starts and holds a stale waiting tree.
      const held = refreshDirectionTree({ force: true });
      await vi.waitFor(() => expect(release).toBeDefined());
      // Worker resumes working while the stale refresh is in flight.
      observe(workingTree, queries.lookupFor([working], []), {}, true, []);
      // Release the stale waiting tree: settles as running (1).
      release();
      await held;
      expect(observe(waitingTree, queries.lookupFor([working], []), {}, true, []).size).toBe(1);
      // Steady-state after tree clears drops queries to zero.
      observe(workingTree, queries.lookupFor([working], []), {}, true, []);
      queries.reset();
      observe(workingTree, queries.lookupFor([working], []), {}, true, []);
      expect(queries.counts()).toEqual({ sessionQueries: 0, cardQueries: 0 });
    } finally {
      vi.unstubAllGlobals();
      resetDirectionTree();
    }
  });

  it.each(["idle", "unknown", "missing", "control"] as const)("does not re-arm an interrupted observation across a legitimate empty tree (%s)", async (mode) => {
    const { owner } = recordedAgent(1);
    const waiting = makeSession({ ...owner, manager: "assistant", state: "needs_you", status: "blocked" });
    const working: Session = { ...waiting, state: "working", status: "active" };
    const question: Interaction = { ...owner, manager: waiting.manager, id: "ask", kind: "question", created_at: AT };
    const emptyTree: DirectionTree = { directions: [], conversations: [] };
    const waitingTree = normalizeTree({ directions: [{ id: "notes", name: "Notes", counts: { needs_you: 1 }, tasks: [{ id: "draft", title: "Draft", state: "needs_you",
      agents: [{ ...owner, title: "Write notes", state: "needs_you" }] }] }] });
    const waiters: Array<() => void> = [];
    let reads = 0;
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (!String(url).includes("/assistant/directions/tree")) return Response.json({});
      reads++;
      const payload = reads === 1 ? { directions: [] } : { directions: waitingTree.directions };
      return new Promise<Response>((resolve) => {
        waiters.push(() => resolve(Response.json(payload)));
      });
    }));
    try {
      resetDirectionTree();
      const firstRead = readDirectionTreeOnce(Date.now() + 10_000);
      const secondRead = readDirectionTreeOnce(Date.now() + 20_000);
      await vi.waitFor(() => expect(waiters).toHaveLength(2));
      const observe = createDirectionAgentWaitObserver();
      const raw = (live: Session | undefined, interactions: Interaction[]) =>
        withInteractionLookup(taskSessionLookup({ sessions: {}, sessionSummaries: live ? [live] : [], taskRows: {} }), interactions);
      observe(undefined, raw(waiting, [question]), {}, true, [question]);
      observe(undefined, raw(working, [question]), {}, true, [question]);
      if (mode === "idle") {
        observe(undefined, raw({ ...working, state: "idle", status: "idle" }, [question]), {}, true, [question]);
        observe(undefined, raw(working, [question]), {}, true, [question]);
      } else if (mode === "unknown") {
        observe(undefined, raw({ ...working, state: "unknown", status: "unknown" }, [question]), {}, true, [question]);
        observe(undefined, raw(working, [question]), {}, true, [question]);
      } else if (mode === "missing") {
        observe(undefined, raw(undefined, [question]), {}, true, [question]);
        observe(undefined, raw(working, [question]), {}, true, [question]);
      }
      // First in-flight read returns a legitimate empty tree.
      waiters[0]();
      await firstRead;
      expect(observe(emptyTree, raw(working, [question]), {}, true, [question]).size).toBe(0);
      // Card withdraws, then the second (late) stale waiting tree lands.
      expect(observe(emptyTree, raw(working, []), {}, true, []).size).toBe(0);
      waiters[1]();
      await secondRead;
      expect(observe(waitingTree, raw(working, []), {}, true, []).size).toBe(mode === "control" ? 1 : 0);
    } finally {
      vi.unstubAllGlobals();
      resetDirectionTree();
    }
  });

  it.each(["mode-switch-abort", "concurrent-newer-wins"] as const)("invalidates in-flight read evidence when superseded (%s)", async (scenario) => {
    const { owner } = recordedAgent(1);
    const waiting = makeSession({ ...owner, manager: "assistant", state: "needs_you", status: "blocked" });
    const working: Session = { ...waiting, state: "working", status: "active" };
    const question: Interaction = { ...owner, manager: waiting.manager, id: "ask", kind: "question", created_at: AT };
    const workingTree = normalizeTree({ directions: [{ id: "notes", name: "Notes", counts: { needs_you: 0, working: 1 }, tasks: [{ id: "draft", title: "Draft", state: "working",
      agents: [{ ...owner, title: "Write notes", state: "working" }] }] }] });
    const waitingTree = normalizeTree({ directions: [{ id: "notes", name: "Notes", counts: { needs_you: 1 }, tasks: [{ id: "draft", title: "Draft", state: "needs_you",
      agents: [{ ...owner, title: "Write notes", state: "needs_you" }] }] }] });
    const waiters: Array<{ resolve: () => void; aborted: boolean }> = [];
    let reads = 0;
    vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
      if (!String(url).includes("/assistant/directions/tree")) return Promise.resolve(Response.json({}));
      reads++;
      if (reads === 1) return Promise.resolve(Response.json({ directions: workingTree.directions }));
      const payload = { directions: waitingTree.directions };
      return new Promise<Response>((resolve, reject) => {
        const entry = { resolve: () => resolve(Response.json(payload)), aborted: false };
        init?.signal?.addEventListener("abort", () => {
          entry.aborted = true;
          reject(new DOMException("Aborted", "AbortError"));
        }, { once: true });
        waiters.push(entry);
      });
    }));
    const storage = new Map<string, string>();
    vi.stubGlobal("localStorage", {
      getItem: (k: string) => storage.get(k) ?? null,
      setItem: (k: string, v: string) => void storage.set(k, v),
      removeItem: (k: string) => void storage.delete(k),
    });
    try {
      writeSidebarConversationTreeEnabled(false);
      resetDirectionTree();
      await refreshDirectionTree({ force: true });
      const observe = createDirectionAgentWaitObserver();
      const raw = (live: Session, interactions: Interaction[]) =>
        withInteractionLookup(taskSessionLookup({ sessions: {}, sessionSummaries: [live], taskRows: {} }), interactions);
      // Read 2 starts and stays in flight while worker resumes and withdraws.
      const readOld = refreshDirectionTree({ force: true });
      await vi.waitFor(() => expect(waiters).toHaveLength(1));
      observe(workingTree, raw(waiting, [question]), {}, true, [question]);
      observe(workingTree, raw(working, [question]), {}, true, [question]);
      observe(workingTree, raw(working, []), {}, true, []);

      if (scenario === "mode-switch-abort") {
        writeSidebarConversationTreeEnabled(true);
        await vi.waitFor(() => expect(waiters).toHaveLength(2));
        expect(waiters[0].aborted).toBe(true);
        waiters[1].resolve();
        await Promise.allSettled([readOld]);
        await vi.waitFor(() => expect(directionTreeReadState()[4].size).toBe(0));
      } else {
        const readNew = readDirectionTreeOnce(Date.now() + 10_000);
        await vi.waitFor(() => expect(waiters).toHaveLength(2));
        // Concurrent newer read finishes BEFORE the older read.
        waiters[1].resolve();
        await readNew;
        waiters[0].resolve();
        await readOld;
      }
      expect(observe(waitingTree, raw(working, []), {}, true, []).size).toBe(0);
    } finally {
      vi.unstubAllGlobals();
      writeSidebarConversationTreeEnabled(false);
      resetDirectionTree();
    }
  });

  it("prunes 2,000 retained worker and ended records immediately on HTTP 500 in the real hook without any session change", async () => {
    const count = 2000;
    const workers: Session[] = Array.from({ length: count }, (_, i) =>
      makeSession({ machine_id: "studio", session_id: `team/w${i}`, state: "needs_you", status: "blocked" }));
    const working: Session[] = workers.map((s) => ({ ...s, state: "working", status: "working" }));
    const cards: Interaction[] = workers.map((s, i) => ({
      machine_id: s.machine_id, session_id: s.session_id, id: `card-${i}`, kind: "question", created_at: AT,
    }));
    const workingTree = { directions: [{ id: "studio", name: "Studio", counts: { needs_you: 0, working: 1 }, tasks: [] }] };
    let release500!: () => void;
    let reads = 0;
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (!String(url).includes("/assistant/directions/tree")) return Response.json({});
      reads++;
      if (reads === 1) return Response.json(workingTree);
      if (reads === 2) {
        return new Promise<Response>((resolve) => {
          release500 = () => resolve(new Response(JSON.stringify({ error: "boom" }), { status: 500, headers: { "Content-Type": "application/json" } }));
        });
      }
      return new Response(JSON.stringify({ error: "boom-2" }), { status: 500, headers: { "Content-Type": "application/json" } });
    }));
    const realTaskSessionLookup = storeMod.taskSessionLookup;
    let lastSessionQueries = -1;
    let lastCardQueries = -1;
    let observeCalls = 0;
    const spy = vi.spyOn(storeMod, "taskSessionLookup").mockImplementation((state) => {
      observeCalls++;
      let sessionQueries = 0;
      let cardQueries = 0;
      const base = realTaskSessionLookup(state);
      const wrapped = ((mid: string, sid: string) => {
        sessionQueries++;
        lastSessionQueries = sessionQueries;
        return base(mid, sid);
      }) as ReturnType<typeof realTaskSessionLookup>;
      wrapped.pendingCards = (mid: string, sid: string) => {
        cardQueries++;
        lastCardQueries = cardQueries;
        return base.pendingCards?.(mid, sid);
      };
      lastSessionQueries = 0;
      lastCardQueries = 0;
      return wrapped;
    });
    try {
      storeMod.reset();
      resetDirectionTree();
      startConversationWaitObserver();
      await refreshDirectionTree({ force: true });
      // Seed 2,000 waiting workers and pending cards into real store.
      storeMod.applyCompleteSessions(workers, [], { interactions: cards });
      // Start refresh (read 2, will return HTTP 500).
      const failedRead = refreshDirectionTree({ force: true });
      await vi.waitFor(() => expect(release500).toBeDefined());
      // Transition all 2,000 workers to working and withdraw all cards while read 2 is in flight.
      storeMod.applyCompleteSessions(working, [], { interactions: [] });
      expect(lastSessionQueries).toBe(count);
      const callsBefore500 = observeCalls;
      // HTTP 500 lands with NO external session change: observer must automatically run and prune all 2,000 records.
      release500();
      await failedRead;
      expect(directionTreeReadState()[4].size).toBe(0);
      expect(observeCalls, "HTTP 500 immediately triggers observer pruning without external session changes").toBeGreaterThan(callsBefore500);
      // Confirm 0 retained workers/ended records remain by triggering a read settle with ZERO session changes.
      await refreshDirectionTree({ force: true });
      expect(lastSessionQueries).toBe(0);
      expect(lastCardQueries).toBe(0);
    } finally {
      spy.mockRestore();
      vi.unstubAllGlobals();
      storeMod.reset();
      resetDirectionTree();
    }
  });

  it("stabilizes unchanged status objects so memoized rows do not re-render unnecessarily", () => {
    const first = computeConversationSubtaskStatuses({
      todos: [makeTodo({ id: "t-1", title: "Boot", origin: "dir-a", plan_id: "p1" })],
      knownConversationIds: new Set(["dir-a"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:01:00Z"),
    });
    const second = computeConversationSubtaskStatuses({
      todos: [makeTodo({ id: "t-1", title: "Boot", origin: "dir-a", plan_id: "p1" })],
      knownConversationIds: new Set(["dir-a"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:02:00Z"),
    });
    const stabilized = stabilizeSubtaskStatuses(first, second);
    expect(stabilized).toBe(first);
    expect(stabilized.get("dir-a")).toBe(first.get("dir-a"));
  });

  describe("recheck decisions in non-main direction sidebar", () => {
    const AT = "2026-12-20T08:00:00Z";
    const NOW = Date.parse("2026-12-29T08:00:00Z");
    const homes = new Set(["dir-a"]);

    const recheckLegacy = (overrides: Partial<Todo> = {}): Todo => makeTodo({
      id: "recheck-1",
      title: "Aged direction decision",
      origin: "dir-a",
      direction_id: "dir-a",
      created_at: AT,
      updated_at: AT,
      freshness: "recheck",
      freshness_reason: "aged",
      ask_pending: true,
      ask: { outcome: "decide", verdict: "Pick rollout", asked_at: AT },
      supervision: { supervisor: "dir-a", state: "needs_user", reviews: [{ at: AT, verdict: "needs_user" }] },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      ...overrides,
    });

    const recheckCore = (overrides: Partial<Todo> = {}): Todo => makeTodo({
      id: "recheck-core",
      title: "Aged Core direction decision",
      origin: "dir-a",
      direction_id: "dir-a",
      created_at: AT,
      updated_at: AT,
      phase: "needs_you",
      needs: { kind: "decision" },
      freshness: "recheck",
      freshness_reason: "needs_recheck_age",
      ask_pending: true,
      ...overrides,
    });

    it("classifies recheck-only owner decisions as suppressed while preserving delivery approvals and live asks", () => {
      expect(isSuppressedOwnerRequest(recheckLegacy())).toBe(true);
      expect(isSuppressedOwnerRequest(recheckCore())).toBe(true);
      expect(isSuppressedOwnerRequest(recheckLegacy({ freshness: "current" }))).toBe(false);
      expect(isSuppressedOwnerRequest(recheckLegacy({ delivery: { state: "pr", unblock: "user" } }))).toBe(false);
      expect(isSuppressedOwnerRequest(recheckCore({ delivery: { state: "pr", unblock: "user" } }))).toBe(false);
      expect(isSuppressedOwnerRequest(recheckLegacy({
        view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 },
      }))).toBe(false);
      expect(isSuppressedOwnerRequest(recheckCore({ needs: { kind: "tool" } }))).toBe(false);
    });

    it("hides aged recheck decisions from non-main sidebar counts across named, waiting, and anonymous tree shapes", () => {
      for (const td of [recheckLegacy(), recheckCore()]) {
        // Stale direction tree still reports needs_you=1 for the named row.
        const staleNamedTree: DirectionTree = {
          directions: [{
            id: "dir-a", name: "Direction A", running: false,
            counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
            tasks: [{ id: td.id, title: td.title, state: "needs_you" }],
          }],
        };
        const staleNamed = computeConversationSubtaskStatuses({
          todos: [td], directionTree: staleNamedTree, knownConversationIds: homes, mainId: "main", now: NOW,
        }).get("dir-a");
        expect(staleNamed?.needsYou ?? 0).toBe(0);
        expect(staleNamed?.phase ?? "idle").toBe("idle");

        // Fresh direction tree projects the recheck task as waiting with needs_you=0.
        const freshWaitingTree: DirectionTree = {
          directions: [{
            id: "dir-a", name: "Direction A", running: false,
            counts: { working: 0, needs_you: 0, stuck: 0, review: 0, waiting: 1 },
            tasks: [{ id: td.id, title: td.title, state: "waiting" }],
          }],
        };
        const freshWaiting = computeConversationSubtaskStatuses({
          todos: [td], directionTree: freshWaitingTree, knownConversationIds: homes, mainId: "main", now: NOW,
        }).get("dir-a");
        expect(freshWaiting?.needsYou ?? 0).toBe(0);
        expect(freshWaiting?.phase ?? "idle").toBe("idle");

        // Stale direction tree carries an anonymous needs_you remainder with no tasks listed.
        const staleAnonymousTree: DirectionTree = {
          directions: [{
            id: "dir-a", name: "Direction A", running: false,
            counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
            tasks: [],
          }],
        };
        const staleAnon = computeConversationSubtaskStatuses({
          todos: [td], directionTree: staleAnonymousTree, knownConversationIds: homes, mainId: "main", now: NOW,
        }).get("dir-a");
        expect(staleAnon?.needsYou ?? 0).toBe(0);
      }
    });

    it("preserves independent delivery approvals, live agent asks, and running work on recheck tasks", () => {
      const worker = { machine_id: "box", session_id: "w-live" };
      const withDelivery = recheckLegacy({ id: "recheck-del", delivery: { state: "pr", unblock: "user" } });
      const withLiveAsk = recheckLegacy({ id: "recheck-ask", agents: [{ ...worker, linked_at: AT }] });
      const withWorking = recheckLegacy({
        id: "recheck-run",
        agents: [{ machine_id: "box", session_id: "w-run", linked_at: AT }],
      });
      const liveCard: Interaction = {
        ...worker, id: "ix-live", kind: "question", created_at: AT,
        folded_under: "dir-a", folded_under_machine_id: "hub",
      };
      const workingSession = makeSession({ machine_id: "box", session_id: "w-run", state: "working", status: "working" });
      const tree: DirectionTree = {
        directions: [{
          id: "dir-a", name: "Direction A", running: true,
          counts: { working: 1, needs_you: 2, stuck: 0, review: 0 },
          tasks: [
            { id: withDelivery.id, title: withDelivery.title, state: "needs_you" },
            { id: withLiveAsk.id, title: withLiveAsk.title, state: "needs_you", agents: [{ ...worker, title: "Worker", state: "needs_you" }] },
            { id: withWorking.id, title: withWorking.title, state: "working", agents: [{ machine_id: "box", session_id: "w-run", title: "Runner", state: "working" }] },
          ],
        }],
      };
      const status = computeConversationSubtaskStatuses({
        todos: [withDelivery, withLiveAsk, withWorking],
        directionTree: tree,
        sessions: [workingSession],
        interactions: [liveCard],
        knownConversationIds: homes,
        mainId: "main",
        now: NOW,
      }).get("dir-a");
      expect(status).toMatchObject({ phase: "needs_you", needsYou: 2, running: 1 });
      expect(status?.items.map((item) => item.key)).toEqual(["task:recheck-ask", "task:recheck-del", "task:recheck-run"]);
    });

    it("ignores routine non-delegating permission cards on recheck tasks to match directUserWaiting", () => {
      const worker = { machine_id: "box", session_id: "w-perm" };
      const recheckWithPerm = recheckLegacy({ id: "recheck-perm", agents: [{ ...worker, linked_at: AT }] });
      const routinePerm: Interaction = {
        ...worker, id: "ix-routine", kind: "permission", tool_name: "Bash", created_at: AT,
        folded_under: "dir-a", folded_under_machine_id: "hub",
      };
      const tree: DirectionTree = {
        directions: [{
          id: "dir-a", name: "Direction A", running: false,
          counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
          tasks: [{ id: recheckWithPerm.id, title: recheckWithPerm.title, state: "needs_you" }],
        }],
      };
      const status = computeConversationSubtaskStatuses({
        todos: [recheckWithPerm], directionTree: tree, interactions: [routinePerm],
        knownConversationIds: homes, mainId: "main", now: NOW,
      }).get("dir-a");
      expect(status?.needsYou ?? 0).toBe(0);
      expect(status?.phase ?? "idle").toBe("idle");
    });

    it("does not drop an unrelated anonymous count when an unlisted recheck task has a live agent ask", () => {
      const worker = { machine_id: "box", session_id: "w-unlisted" };
      const unlistedLive = recheckLegacy({ id: "recheck-unlisted", agents: [{ ...worker, linked_at: AT }] });
      const liveCard: Interaction = {
        ...worker, id: "ix-unlisted", kind: "question", created_at: AT,
        folded_under: "dir-a", folded_under_machine_id: "hub",
      };
      const tree: DirectionTree = {
        directions: [{
          id: "dir-a", name: "Direction A", running: false,
          counts: { working: 0, needs_you: 2, stuck: 0, review: 0 },
          tasks: [],
        }],
      };
      const status = computeConversationSubtaskStatuses({
        todos: [unlistedLive], directionTree: tree, interactions: [liveCard],
        knownConversationIds: homes, mainId: "main", now: NOW,
      }).get("dir-a");
      expect(status?.needsYou).toBe(2);
    });

    it("suppresses inherited recheck step rollups while keeping a current step under a recheck parent", () => {
      // Case 1: plain parent inherits only a recheck step -> suppressed (needsYou=0).
      const plainParent = makeTodo({
        id: "parent-plain", title: "Parent", origin: "dir-a", direction_id: "dir-a",
        view: {
          phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0,
          steps: { total: 1, done: 0 },
          asks: [{ id: "step:step-recheck/todo:decision", kind: "decision", home: "todo" }],
        },
      });
      const recheckStep = recheckLegacy({ id: "step-recheck", part_of: "parent-plain" });
      const rollupTree: DirectionTree = {
        directions: [{
          id: "dir-a", name: "Direction A", running: false,
          counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
          tasks: [{ id: plainParent.id, title: plainParent.title, state: "needs_you" }],
        }],
      };
      const rollupStatus = computeConversationSubtaskStatuses({
        todos: [plainParent, recheckStep], directionTree: rollupTree,
        knownConversationIds: homes, mainId: "main", now: NOW,
      }).get("dir-a");
      expect(rollupStatus?.needsYou ?? 0).toBe(0);

      // Case 2: recheck parent has a current child step -> current step stays counted (needsYou=1).
      const recheckParent = recheckLegacy({
        id: "parent-recheck",
        view: {
          phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0,
          steps: { total: 1, done: 0 },
        },
      });
      const currentStep = makeTodo({
        id: "step-current", title: "Current step", origin: "dir-a", direction_id: "dir-a",
        part_of: "parent-recheck", freshness: "current", ask_pending: true,
        ask: { outcome: "decide", verdict: "Approve now?", asked_at: "2026-12-29T07:50:00Z" },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      });
      const childTree: DirectionTree = {
        directions: [{
          id: "dir-a", name: "Direction A", running: false,
          counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
          tasks: [{ id: recheckParent.id, title: recheckParent.title, state: "needs_you" }],
        }],
      };
      const childStatus = computeConversationSubtaskStatuses({
        todos: [recheckParent, currentStep], directionTree: childTree,
        knownConversationIds: homes, mainId: "main", now: NOW,
      }).get("dir-a");
      expect(childStatus).toMatchObject({ phase: "needs_you", needsYou: 1 });
    });

    it("counts multiple current sibling steps under a recheck parent as one parent rollup", () => {
      const recheckParent = recheckLegacy({
        id: "parent-recheck-multi",
        view: {
          phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0,
          steps: { total: 2, done: 0 },
        },
      });
      const stepA = makeTodo({
        id: "step-current-a", title: "Current step A", origin: "dir-a", direction_id: "dir-a",
        part_of: recheckParent.id, freshness: "current", ask_pending: true,
        ask: { outcome: "decide", verdict: "Approve A?", asked_at: "2026-12-29T07:50:00Z" },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      });
      const stepB = makeTodo({
        id: "step-current-b", title: "Current step B", origin: "dir-a", direction_id: "dir-a",
        part_of: recheckParent.id, freshness: "current", ask_pending: true,
        ask: { outcome: "decide", verdict: "Approve B?", asked_at: "2026-12-29T07:51:00Z" },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      });
      const namedTree: DirectionTree = {
        directions: [{
          id: "dir-a", name: "Direction A", running: false,
          counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
          tasks: [{ id: recheckParent.id, title: recheckParent.title, state: "needs_you" }],
        }],
      };
      const namedStatus = computeConversationSubtaskStatuses({
        todos: [recheckParent, stepA, stepB], directionTree: namedTree,
        knownConversationIds: homes, mainId: "main", now: NOW,
      }).get("dir-a");
      expect(namedStatus).toMatchObject({ phase: "needs_you", needsYou: 1 });
      expect(namedStatus?.items.map((item) => item.key)).toEqual([`task:${recheckParent.id}`]);

      const unlistedTree: DirectionTree = {
        directions: [{
          id: "dir-a", name: "Direction A", running: false,
          counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
          tasks: [],
        }],
      };
      const unlistedStatus = computeConversationSubtaskStatuses({
        todos: [recheckParent, stepA, stepB], directionTree: unlistedTree,
        knownConversationIds: homes, mainId: "main", now: NOW,
      }).get("dir-a");
      expect(unlistedStatus).toMatchObject({ phase: "needs_you", needsYou: 1 });

      // Mixed direction tree: an unlisted recheck parent carrying two current children plus an unrelated
      // listed working task must not double-count the anonymous needs_you slot (needsYou=1, not 2).
      const workingOther = makeTodo({
        id: "working-other", title: "Unrelated working task", origin: "dir-a", direction_id: "dir-a",
        view: { phase: "working", section: "working", reason: "agent_running", rank: 0 },
      });
      const mixedTree: DirectionTree = {
        directions: [{
          id: "dir-a", name: "Direction A", running: true,
          counts: { working: 1, needs_you: 1, stuck: 0, review: 0 },
          tasks: [{ id: workingOther.id, title: workingOther.title, state: "working" }],
        }],
      };
      const mixedStatus = computeConversationSubtaskStatuses({
        todos: [workingOther, recheckParent, stepA, stepB], directionTree: mixedTree,
        knownConversationIds: homes, mainId: "main", now: NOW,
      }).get("dir-a");
      expect(mixedStatus).toMatchObject({ phase: "needs_you", needsYou: 1, running: 1 });
      expect(mixedStatus?.items.map((item) => item.key)).toEqual([`task:${recheckParent.id}`, `task:${workingOther.id}`]);

      // Counter-case: a listed working task that acquires its own live ask must not consume an unrelated
      // anonymous needs_you slot (needsYou=2).
      const workingWorker = { machine_id: "box", session_id: "w-listed-live" };
      const workingWithAsk = makeTodo({
        id: "working-other", title: "Unrelated working task", origin: "dir-a", direction_id: "dir-a",
        agents: [{ ...workingWorker, linked_at: AT }],
        view: { phase: "working", section: "working", reason: "agent_running", rank: 0 },
      });
      const workingCard: Interaction = {
        ...workingWorker, id: "ix-working-live", kind: "question", created_at: AT,
        folded_under: "dir-a", folded_under_machine_id: "hub",
      };
      const listedLiveStatus = computeConversationSubtaskStatuses({
        todos: [workingWithAsk], directionTree: mixedTree, interactions: [workingCard],
        knownConversationIds: homes, mainId: "main", now: NOW,
      }).get("dir-a");
      expect(listedLiveStatus).toMatchObject({ phase: "needs_you", needsYou: 2 });

      // Tray parity: assistantEntries -> directUserWaiting folds both current siblings under the recheck
      // parent as one tray row (directWaitingCount=1), matching sidebar needsYou=1.
      const trayEntries = assistantEntries({
        conversation: "dir-a", main: "main", todos: [recheckParent, stepA, stepB],
        sessions: [], interactions: [], plans: {}, feed: [], now: NOW,
      });
      const trayWaiting = directUserWaiting(trayEntries.needsYou);
      expect(directWaitingCount(trayWaiting, [])).toBe(1);
      expect(trayWaiting).toHaveLength(1);
      expect(trayWaiting[0]).toMatchObject({
        key: `task:${recheckParent.id}`,
        steps: [{ key: `task:${stepA.id}` }, { key: `task:${stepB.id}` }],
      });

      // All-recheck sibling children under a recheck parent stay suppressed (0) in both sidebar and tray.
      const recheckA = recheckLegacy({ id: "step-recheck-a", part_of: recheckParent.id });
      const recheckB = recheckLegacy({ id: "step-recheck-b", part_of: recheckParent.id });
      const suppressed = computeConversationSubtaskStatuses({
        todos: [recheckParent, recheckA, recheckB], directionTree: namedTree,
        knownConversationIds: homes, mainId: "main", now: NOW,
      }).get("dir-a");
      expect(suppressed?.needsYou ?? 0).toBe(0);
      const suppressedTray = directUserWaiting(assistantEntries({
        conversation: "dir-a", main: "main", todos: [recheckParent, recheckA, recheckB],
        sessions: [], interactions: [], plans: {}, feed: [], now: NOW,
      }).needsYou);
      expect(directWaitingCount(suppressedTray, [])).toBe(0);
    });

    it("suppresses plain parents whose only child decision is dismissed or deferred in listed and unlisted trees", () => {
      const plainParent = makeTodo({
        id: "parent-plain-suppressed-child", title: "Plain parent", origin: "dir-a", direction_id: "dir-a",
        view: {
          phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0,
          steps: { total: 1, done: 0 },
          asks: [{ id: "step:step-suppressed/todo:decision", kind: "decision", home: "todo" }],
        },
      });
      const baseStep = makeTodo({
        id: "step-suppressed", title: "Child decision", origin: "dir-a", direction_id: "dir-a",
        part_of: plainParent.id, freshness: "current", ask_pending: true,
        ask: { outcome: "decide", verdict: "Pick option?", asked_at: "2026-12-29T07:50:00Z" },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      });
      const dismissedStep: Todo = {
        ...baseStep,
        decision_review: { review_at: "2026-12-29T07:55:00Z", dismissal_id: "dismiss-child" },
      };
      const serverDeferredStep: Todo = {
        ...baseStep,
        decision_later: {
          round_at: "2026-12-29T07:50:00Z",
          later_until: "2026-12-29T12:00:00Z",
          receipt: "later-receipt-1" as TodoDecisionLaterReceipt,
        },
      };
      const listedTree: DirectionTree = {
        directions: [{
          id: "dir-a", name: "Direction A", running: false,
          counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
          tasks: [{ id: plainParent.id, title: plainParent.title, state: "needs_you" }],
        }],
      };
      const unlistedTree: DirectionTree = {
        directions: [{
          id: "dir-a", name: "Direction A", running: false,
          counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
          tasks: [],
        }],
      };

      for (const tree of [listedTree, unlistedTree]) {
        const dismissedStatus = computeConversationSubtaskStatuses({
          todos: [plainParent, dismissedStep], directionTree: tree,
          knownConversationIds: homes, mainId: "main", now: NOW,
        }).get("dir-a");
        expect(dismissedStatus?.needsYou ?? 0).toBe(0);

        const serverLaterStatus = computeConversationSubtaskStatuses({
          todos: [plainParent, serverDeferredStep], directionTree: tree,
          knownConversationIds: homes, mainId: "main", now: NOW,
        }).get("dir-a");
        expect(serverLaterStatus?.needsYou ?? 0).toBe(0);

        const localLaterStatus = computeConversationSubtaskStatuses({
          todos: [plainParent, baseStep], directionTree: tree,
          deferred: { [decisionLaterKey(baseStep)]: true },
          knownConversationIds: homes, mainId: "main", now: NOW,
        }).get("dir-a");
        expect(localLaterStatus?.needsYou ?? 0).toBe(0);
      }

      // Counter-case: a dismissed child carrying a live direct agent question still alerts (needsYou=1).
      const worker = { machine_id: "box", session_id: "w-dismissed-live" };
      const dismissedWithLiveAsk: Todo = {
        ...dismissedStep,
        agents: [{ ...worker, linked_at: AT }],
      };
      const liveCard: Interaction = {
        ...worker, id: "ix-dismissed-live", kind: "question", created_at: AT,
        folded_under: "dir-a", folded_under_machine_id: "hub",
      };
      for (const tree of [listedTree, unlistedTree]) {
        const liveStatus = computeConversationSubtaskStatuses({
          todos: [plainParent, dismissedWithLiveAsk], directionTree: tree, interactions: [liveCard],
          knownConversationIds: homes, mainId: "main", now: NOW,
        }).get("dir-a");
        expect(liveStatus).toMatchObject({ phase: "needs_you", needsYou: 1 });
      }
    });

    it("suppresses anonymous inherited recheck rollups for unlisted parents without hiding live child asks", () => {
      const plainParent = makeTodo({
        id: "parent-unlisted-rollup", title: "Unlisted parent", origin: "dir-a", direction_id: "dir-a",
        view: {
          phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0,
          steps: { total: 1, done: 0 },
          asks: [{ id: "step:step-unlisted-recheck/todo:decision", kind: "decision", home: "todo" }],
        },
      });
      const recheckStep = recheckLegacy({ id: "step-unlisted-recheck", part_of: plainParent.id });
      const anonTree: DirectionTree = {
        directions: [{
          id: "dir-a", name: "Direction A", running: false,
          counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
          tasks: [],
        }],
      };
      const suppressed = computeConversationSubtaskStatuses({
        todos: [plainParent, recheckStep], directionTree: anonTree,
        knownConversationIds: homes, mainId: "main", now: NOW,
      }).get("dir-a");
      expect(suppressed?.needsYou ?? 0).toBe(0);
      expect(suppressed?.phase ?? "idle").toBe("idle");

      // When the recheck step carries a live direct agent question alongside an unrelated anonymous slot,
      // both remain counted (no double-deduction).
      const worker = { machine_id: "box", session_id: "w-step-live" };
      const liveStep = recheckLegacy({
        id: "step-unlisted-recheck", part_of: plainParent.id,
        agents: [{ ...worker, linked_at: AT }],
      });
      const liveCard: Interaction = {
        ...worker, id: "ix-step-live", kind: "question", created_at: AT,
        folded_under: "dir-a", folded_under_machine_id: "hub",
      };
      const anonTwoTree: DirectionTree = {
        directions: [{
          id: "dir-a", name: "Direction A", running: false,
          counts: { working: 0, needs_you: 2, stuck: 0, review: 0 },
          tasks: [],
        }],
      };
      const preserved = computeConversationSubtaskStatuses({
        todos: [plainParent, liveStep], directionTree: anonTwoTree, interactions: [liveCard],
        knownConversationIds: homes, mainId: "main", now: NOW,
      }).get("dir-a");
      expect(preserved?.needsYou).toBe(2);
    });
  });
});
