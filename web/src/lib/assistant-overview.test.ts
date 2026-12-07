// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../i18n";
import { boardRowStatus } from "../features/todos/board-row-status";
import { assistantEntries, type RunningItem } from "./assistant-entries";
import type { TodoID } from "./ids-wire";
import {
  buildRowSteps,
  formatWaitingAfter,
  isQueuedTodo,
  partitionRunningDetails,
  sanitizeOneLine,
  unmetPrerequisiteTitles,
} from "./assistant-overview";
import type { TaskPlan } from "./feed";
import { directionStateName, normalizeTree } from "./direction-tree";
import { stateName } from "./state-labels";
import { statusWord, todoLook } from "./todo-wait-reason";
import { makeSessionLookup, todoStatus, type Todo } from "./todos";
import type { Session } from "./types";

function makeTodo(overrides: Partial<Todo> & { id: string; title: string }): Todo {
  return {
    created_at: "2026-11-29T01:00:00Z",
    updated_at: "2026-11-29T01:00:00Z",
    ...overrides,
  };
}

function makeSession(overrides: Partial<Session> & { machine_id: string; session_id: string }): Session {
  return {
    title: "Agent",
    cwd: "/workspace",
    agent: "codex",
    state: "idle",
    status: overrides.state ?? "idle",
    updated_at: "2026-11-29T01:00:00Z",
    ...overrides,
  };
}

function makeRunningTask(todo: Todo, overrides: Partial<Extract<RunningItem, { kind: "task" }>> = {}): Extract<RunningItem, { kind: "task" }> {
  return {
    kind: "task",
    key: `task:${todo.id}`,
    card: { id: `task:${todo.id}`, todo_id: todo.id, state: "working", at: todo.updated_at, updated_at: todo.updated_at },
    todo,
    status: "working",
    countsOpen: true,
    ...overrides,
  };
}

describe("assistant-overview", () => {
  afterEach(() => {
    localStorage.clear();
    vi.restoreAllMocks();
  });

  it("uses one task state in the To-dos row, direction row, task panel and In progress tray", async () => {
    await initI18n("zh-Hans");
    try {
      const unstarted = makeTodo({ id: "idle", title: "Idle", view: { phase: "todo", section: "todo", reason: "rest", rank: 0 } });
      const queued = makeTodo({ id: "queued", title: "Queued", view: { phase: "todo", section: "todo", reason: "queued", rank: 0 } });
      const working = makeTodo({ id: "working", title: "Working", view: { phase: "working", section: "working", reason: "agent_running", rank: 0 } });
      const todos = [unstarted, queued, working];
      const tree = normalizeTree({ directions: [{ id: "team", tasks: [
        { id: unstarted.id, state: "planned" }, { id: queued.id, state: "planned", reason: "queued" }, { id: working.id, state: "working" },
      ] }] });
      const labels = ["未开始", "排队中", "进行中"];
      expect(tree.directions[0].tasks?.map((task) => directionStateName(task.state))).toEqual(labels);
      expect(todos.map((todo) => todoLook(todo, boardRowStatus(todo, todo === working ? "working" : "todo")!).label)).toEqual(labels);
      expect(todos.map((todo) => statusWord(todoStatus(todo)))).toEqual(labels);
      const olderQueue = { ...queued, wait: { kind: "external_event" as const }, view: { ...queued.view!, phase: "waiting" as const, section: "waiting" as const } };
      expect(todoLook(olderQueue, boardRowStatus(olderQueue, "parked")!).label).toBe(labels[1]);
      const details = partitionRunningDetails({
        running: todos.map((todo) => makeRunningTask(todo, { status: todoStatus(todo) })),
        todos, sessions: [], now: Date.parse(working.created_at),
      });
      expect(details.notStarted.map((item) => item.todo.id)).toEqual([unstarted.id]);
      expect(details.queued.map(({ item }) => [item.todo.id, stateName("queued")])).toEqual([[queued.id, labels[1]]]);
      expect(details.working.map((item) => [item.kind === "task" ? item.todo.id : item.key, stateName("working")])).toEqual([[working.id, labels[2]]]);
    } finally {
      await initI18n("zh-Hans");
    }
  });

  describe("buildRowSteps", () => {
    it("folds running and not started subtasks into one visible parent row", () => {
      const now = Date.parse("2026-11-29T01:01:00Z");
      const at = new Date(now - 60_000).toISOString();
      const personal = makeTodo({ id: "personal", title: "Book a dentist", item_type: "personal", origin: "main", created_at: at, updated_at: at });
      const parent = makeTodo({ id: "parent", title: "Prepare a trip", item_type: "personal", created_at: at, updated_at: at });
      const child = makeTodo({ id: "child", title: "Compare flights", part_of: parent.id, created_at: at, updated_at: at,
        agents: [{ machine_id: "m1", session_id: "s1", linked_at: at }] });
      const laterChild = makeTodo({ id: "later", title: "Pack a bag", item_type: "personal", part_of: parent.id, created_at: at, updated_at: at });
      const queued = makeTodo({ id: "queued", title: "Book the flight", item_type: "personal", after: [child.id], created_at: at, updated_at: at });
      const external = makeTodo({ id: "external", title: "Wait for a reply", item_type: "personal", created_at: at, updated_at: at,
        view: { phase: "waiting", section: "waiting", reason: "someone_else", rank: 0 } });
      const ask = makeTodo({ id: "ask", title: "Choose a travel date", item_type: "personal", created_at: at, updated_at: at,
        ask: { outcome: "decide", verdict: "Which date works?", asked_at: at } });
      const sessions = [makeSession({ machine_id: "m1", session_id: "s1", state: "working", updated_at: at })];
      const todos = [personal, parent, child, laterChild, queued, external, ask];
      const entries = assistantEntries({ conversation: "main", main: "main", todos, sessions, interactions: [], plans: {}, feed: [], now });
      const input = { running: entries.running, shelved: entries.shelved, todos, sessions, now };
      const details = partitionRunningDetails(input);
      const rowSteps = buildRowSteps(input);

      expect(entries.runningCount).toBe(3);
      expect(entries.needsYou.map((item) => item.key)).toEqual(["task:ask"]);
      expect(details.working.map((item) => item.key).sort()).toEqual(["task:external", "task:parent"]);
      expect(details.queued.map(({ item }) => item.todo.id)).toEqual([queued.id]);
      expect(details.notStarted.map((item) => item.todo.id)).toEqual([personal.id]);
      expect(rowSteps.get(parent.id)?.steps.map((step) => [step.todoId, step.state])).toEqual([[child.id, "working"], [laterChild.id, "not_started"]]);
      expect(rowSteps.has(child.id)).toBe(false);
      expect(rowSteps.has(ask.id)).toBe(false);
    });

    it("folds all four partitions through an off-tray intermediate, while keeping orphans and standalone Agents", () => {
      const root = makeTodo({ id: "root", title: "Prepare the launch" });
      const closed = makeTodo({ id: "closed", title: "Build the site", part_of: root.id, done_at: root.updated_at });
      const working = makeTodo({ id: "work", title: "Set up hosting", part_of: closed.id });
      const queued = makeTodo({ id: "queue", title: "Publish the site", part_of: root.id, after: [working.id] });
      const later = makeTodo({ id: "later", title: "Write the announcement", part_of: root.id });
      const shelved = makeTodo({ id: "shelved", title: "Set up a mirror", part_of: closed.id });
      const standaloneShelf = makeTodo({ id: "shelf-root", title: "Write a guide" });
      const parked = makeTodo({ id: "parked", title: "Wait for delivery", view: { phase: "waiting", section: "can_wait", reason: "someone_else", rank: 0 } });
      const orphan = makeTodo({ id: "orphan", title: "Confirm delivery address", part_of: parked.id });
      const session = makeSession({ machine_id: "m1", session_id: "free", state: "working" });
      const input = {
        running: [makeRunningTask(root), makeRunningTask(working), makeRunningTask(queued, { status: "not_started" }),
          makeRunningTask(later, { status: "not_started" }), makeRunningTask(orphan), { kind: "agent", key: "agent:m1/free", session } as const],
        shelved: [makeRunningTask(shelved, { status: "not_started", countsOpen: false }),
          makeRunningTask(standaloneShelf, { status: "not_started", countsOpen: false })],
        todos: [root, closed, working, queued, later, shelved, standaloneShelf, parked, orphan],
        sessions: [session],
        now: Date.parse(root.updated_at),
      };

      const details = partitionRunningDetails(input);
      expect(details.working.map((item) => item.key)).toEqual(["task:root", "task:orphan", "agent:m1/free"]);
      expect(details.queued).toEqual([]);
      expect(details.notStarted).toEqual([]);
      expect(details.shelved.map((item) => item.key)).toEqual(["task:shelf-root"]);
      expect(buildRowSteps(input).get(root.id)?.steps.map(({ todoId, state }) => [todoId, state])).toEqual([
        [closed.id, "done"], [working.id, "working"], [queued.id, "queued"], [later.id, "not_started"], [shelved.id, "shelved"],
      ]);
    });

    it("keeps cycle members at the top and attaches a descendant to the first visible member it reaches", () => {
      const one = makeTodo({ id: "one", title: "First task", part_of: "two" });
      const two = makeTodo({ id: "two", title: "Second task", part_of: "one" });
      const self = makeTodo({ id: "self", title: "Self reference", part_of: "self" });
      const tail = makeTodo({ id: "tail", title: "Child of second task", part_of: "two" });
      const todos = [one, two, self, tail];
      const input = { running: todos.map((todo) => makeRunningTask(todo)), todos, sessions: [] };

      expect(partitionRunningDetails(input).working.map((item) => item.key)).toEqual(["task:one", "task:two", "task:self"]);
      const rowSteps = buildRowSteps(input);
      expect(rowSteps.get(one.id)?.steps).toEqual([]);
      expect(rowSteps.get(self.id)?.steps).toEqual([]);
      expect(rowSteps.get(two.id)?.steps.map((step) => step.todoId)).toEqual([tail.id]);
    });

    it("lists a task's direct subtasks as its steps, done first, with their state and line", () => {
      const root = makeTodo({ id: "goal-1", title: "Upgrade tray", kind: "concern" });
      const stepDone = makeTodo({
        id: "step-1",
        title: "Design model",
        part_of: "goal-1",
        done_at: "2026-11-29T01:10:00Z",
        agents: [{ machine_id: "m1", session_id: "s-hist", linked_at: "2026-11-29T01:00:00Z", released_at: "2026-11-29T01:09:00Z" }],
      });
      const stepActive = makeTodo({
        id: "step-2",
        title: "Build UI",
        part_of: "goal-1",
        agents: [{ machine_id: "m1", session_id: "s-live", linked_at: "2026-11-29T01:12:00Z" }],
        supervision: {
          supervisor: "main",
          progress: { kind: "progress", text: "Wiring the row's steps", at: "2026-11-29T01:15:00Z" },
        },
      });
      const stepBlocked = makeTodo({ id: "step-3", title: "Write tests", part_of: "goal-1", after: ["step-2"] });
      const stepCancelled = makeTodo({
        id: "step-4",
        title: "Obsolete draft",
        part_of: "goal-1",
        done_at: "2026-11-29T01:05:00Z",
        cancelled_at: "2026-11-29T01:05:00Z",
      });
      const liveSession = makeSession({ machine_id: "m1", session_id: "s-live", state: "working" });

      const rowSteps = buildRowSteps({
        running: [makeRunningTask(root, { status: "working" }), makeRunningTask(stepActive, { status: "working" }), makeRunningTask(stepBlocked, { status: "waiting" })],
        todos: [root, stepDone, stepActive, stepBlocked, stepCancelled],
        sessions: [liveSession],
      });

      const steps = rowSteps.get("goal-1")!.steps;
      expect(steps.map((s) => [s.todoId, s.state])).toEqual([
        ["step-1", "done"],
        ["step-2", "working"],
        ["step-3", "queued"],
      ]);
      expect(steps[1].statusText).toBe("Wiring the row's steps");
      expect(steps[2].waitingOnTitles).toEqual(["Build UI"]);
      expect(rowSteps.get("goal-1")!.planItems).toBeUndefined();
      expect(rowSteps.has("step-2")).toBe(false);
    });

    it("shows the live Agent's checklist only for a task without subtasks", () => {
      const solo = makeTodo({
        id: "solo-plan",
        title: "Audit service",
        agents: [{ machine_id: "m1", session_id: "s-plan", linked_at: "2026-11-29T01:00:00Z" }],
      });
      const legacySolo = makeTodo({
        id: "solo-legacy",
        title: "Legacy node task",
        agents: [{ machine_id: "m1", session_id: "s-legacy", linked_at: "2026-11-29T01:00:00Z" }],
      });
      const parentWithChildren = makeTodo({
        id: "goal-parent",
        title: "Parent project",
        kind: "concern",
        agents: [{ machine_id: "m1", session_id: "s-parent", linked_at: "2026-11-29T01:00:00Z" }],
      });
      const childStep = makeTodo({
        id: "goal-child-1",
        title: "Child task",
        part_of: "goal-parent",
        agents: [{ machine_id: "m1", session_id: "s-child", linked_at: "2026-11-29T01:02:00Z" }],
      });

      const planSession = makeSession({
        machine_id: "m1",
        session_id: "s-plan",
        state: "working",
        plan: {
          done: 1,
          total: 5,
          current: "Run checks",
          items: [
            { text: "  Inspect logs  ", status: "done" },
            { text: "Run checks", status: "in_progress" },
            { text: "   ", status: "pending" },
            { text: "Bad status", status: "unknown" as never },
            { text: "Skip lint", status: "skipped" },
            { text: "Probe failure", status: "failed" },
            { text: "Wrap up", status: "pending" },
          ],
        },
      });
      const legacySession = makeSession({ machine_id: "m1", session_id: "s-legacy", state: "working", plan: { done: 2, total: 4, current: "Compile server" } });
      const parentSession = makeSession({
        machine_id: "m1",
        session_id: "s-parent",
        state: "working",
        plan: { done: 1, total: 2, current: "Parent agent step", items: [{ text: "Parent step", status: "in_progress" }] },
      });
      const childSession = makeSession({ machine_id: "m1", session_id: "s-child", state: "working" });

      const rowSteps = buildRowSteps({
        running: [
          makeRunningTask(solo, { status: "working" }),
          makeRunningTask(legacySolo, { status: "working" }),
          makeRunningTask(parentWithChildren, { status: "working" }),
          makeRunningTask(childStep, { status: "working" }),
        ],
        todos: [solo, legacySolo, parentWithChildren, childStep],
        sessions: [planSession, legacySession, parentSession, childSession],
      });

      expect(rowSteps.get("solo-plan")!.planItems).toEqual([
        { text: "Inspect logs", status: "done" },
        { text: "Run checks", status: "in_progress" },
        { text: "Skip lint", status: "skipped" },
        { text: "Probe failure", status: "failed" },
        { text: "Wrap up", status: "pending" },
      ]);
      expect(rowSteps.get("solo-legacy")!.planItems).toBeUndefined();
      expect(rowSteps.get("solo-legacy")!.steps).toEqual([]);
      expect(rowSteps.get("goal-parent")!.steps.map((step) => step.todoId)).toEqual(["goal-child-1"]);
      expect(rowSteps.get("goal-parent")!.planItems).toBeUndefined();
    });
  });

  describe("sanitizeOneLine", () => {
    it("strips markdown markers, raw session IDs, and truncates long lines", () => {
      expect(sanitizeOneLine("- Working on agy-deadbeef-1234 fix\nNext line")).toBe("Working on fix");
      const longText = "a".repeat(120);
      const out = sanitizeOneLine(longText)!;
      expect(out.length).toBeLessThanOrEqual(96);
      expect(out.endsWith("…")).toBe(true);
    });
  });

  describe("native queued state classification and boundaries", () => {
    const relativeIso = (offsetMs: number) => new Date(Date.now() + offsetMs).toISOString();

    it("classifies unmet-after, server-queued, and non-external waiting tasks as queued with prerequisite hints", () => {
      const prereqA = makeTodo({ id: "dep-a", title: "Prepare schema", created_at: relativeIso(-60_000), updated_at: relativeIso(-30_000) });
      const prereqB = makeTodo({ id: "dep-b", title: "Publish SDK", created_at: relativeIso(-60_000), updated_at: relativeIso(-30_000) });
      const prereqDone = makeTodo({ id: "dep-done", title: "Finished step", done_at: relativeIso(-10_000), created_at: relativeIso(-60_000), updated_at: relativeIso(-10_000) });

      const afterSingle = makeTodo({ id: "q-after-1", title: "Run migrations", after: ["dep-a", "dep-done"], created_at: relativeIso(-15_000), updated_at: relativeIso(-15_000) });
      const afterMulti = makeTodo({ id: "q-after-2", title: "Deploy web", after: ["dep-a", "dep-b"], created_at: relativeIso(-10_000), updated_at: relativeIso(-10_000) });
      const serverQueued = makeTodo({
        id: "q-server",
        title: "Server queued job",
        view: { phase: "waiting", section: "waiting", reason: "queued", rank: 0 },
        created_at: relativeIso(-5_000),
        updated_at: relativeIso(-5_000),
      });
      const waitingNonExternal = makeTodo({ id: "q-waiting", title: "Queued placement wait", created_at: relativeIso(-4_000), updated_at: relativeIso(-4_000) });

      const allTodos = [prereqA, prereqB, prereqDone, afterSingle, afterMulti, serverQueued, waitingNonExternal];
      const byId = new Map(allTodos.map((td) => [td.id, td]));
      const lookup = makeSessionLookup([]);

      expect(unmetPrerequisiteTitles(afterSingle, byId)).toEqual(["Prepare schema"]);
      expect(formatWaitingAfter(unmetPrerequisiteTitles(afterSingle, byId))).toBe(
        t("assistant-tasks.overview_waiting_after", { title: "Prepare schema" }),
      );
      expect(unmetPrerequisiteTitles(afterMulti, byId)).toEqual(["Prepare schema", "Publish SDK"]);
      expect(formatWaitingAfter(unmetPrerequisiteTitles(afterMulti, byId))).toBe(
        t("assistant-tasks.overview_waiting_after_more", { title: "Prepare schema", count: 1 }),
      );

      for (const [td, status] of [
        [afterSingle, "not_started"],
        [afterMulti, "follow_up"],
        [serverQueued, "follow_up"],
        [waitingNonExternal, "waiting"],
      ] as const) {
        expect(isQueuedTodo(td, { runningItem: makeRunningTask(td, { status }), byId, lookup }), td.id).toBe(true);
      }

      const running = [
        makeRunningTask(afterSingle, { status: "not_started" }),
        makeRunningTask(afterMulti, { status: "follow_up" }),
        makeRunningTask(serverQueued, { status: "follow_up" }),
        makeRunningTask(waitingNonExternal, { status: "waiting" }),
      ];

      const details = partitionRunningDetails({ running, todos: allTodos, sessions: [] });
      expect(details.working).toHaveLength(0);
      expect(details.queued.map(({ item }) => item.todo.id)).toEqual(["q-after-1", "q-after-2", "q-server", "q-waiting"]);
      expect(details.queued[0].waitingOnTitles).toEqual(["Prepare schema"]);
      expect(details.queued[0].waitingAfter).toBe(t("assistant-tasks.overview_waiting_after", { title: "Prepare schema" }));
      expect(details.queued[1].waitingAfter).toBe(t("assistant-tasks.overview_waiting_after_more", { title: "Prepare schema", count: 1 }));
    });

    it("keeps a to-do nobody dispatched out of Queued: it is Not started (#7552)", () => {
      // todo_create, a leader's piece not handed out, one made by hand: no Agent, no plan, no queue signal
      const undispatched = makeTodo({ id: "q-undispatched", title: "Decide the release", created_at: relativeIso(-20_000), updated_at: relativeIso(-20_000) });
      const byId = new Map([[undispatched.id, undispatched]]);
      const lookup = makeSessionLookup([]);
      const running = [makeRunningTask(undispatched, { status: "not_started" })];
      expect(isQueuedTodo(undispatched, { runningItem: running[0], byId, lookup, plans: {} })).toBe(false);
      expect(isQueuedTodo(undispatched, { runningItem: running[0], byId, lookup })).toBe(false);

      const details = partitionRunningDetails({ running, todos: [undispatched], sessions: [], plans: {} });
      expect(details.queued).toHaveLength(0);
      expect(details.working).toHaveLength(0);
      expect(details.notStarted).toEqual(running);

      // a prerequisite the hub names but this client has not loaded still holds it: Queued, with no title to show
      const blocked = makeTodo({ id: "q-unloaded", title: "Ship the build", prerequisite_blockers: ["dep-unloaded"], created_at: relativeIso(-10_000), updated_at: relativeIso(-10_000) });
      expect(isQueuedTodo(blocked, { runningItem: makeRunningTask(blocked, { status: "not_started" }), byId: new Map([[blocked.id, blocked]]), lookup, plans: {} })).toBe(true);
      // and so does a loaded one whose title has nothing to show
      const untitled = makeTodo({ id: "dep-untitled", title: "   ", created_at: relativeIso(-30_000), updated_at: relativeIso(-30_000) });
      const blockedByUntitled = makeTodo({ id: "q-untitled", title: "Ship the docs", prerequisite_blockers: ["dep-untitled"], created_at: relativeIso(-10_000), updated_at: relativeIso(-10_000) });
      expect(isQueuedTodo(blockedByUntitled, { runningItem: makeRunningTask(blockedByUntitled, { status: "not_started" }), byId: new Map([[untitled.id, untitled], [blockedByUntitled.id, blockedByUntitled]]), lookup, plans: {} })).toBe(true);
    });

    it("keeps Working, Needs Start, starting-in-flight, and Parked strictly excluded from Queued", () => {
      const workingTodo = makeTodo({
        id: "t-working",
        title: "Active work",
        agents: [{ machine_id: "m1", session_id: "s-work", linked_at: relativeIso(-30_000) }],
        created_at: relativeIso(-60_000),
        updated_at: relativeIso(-10_000),
      });
      const needsStartPlanTodo = makeTodo({
        id: "t-needs-start",
        title: "Open plan step",
        plan_id: "plan-open",
        created_at: relativeIso(-50_000),
        updated_at: relativeIso(-10_000),
      });
      const stepsProposedTodo = makeTodo({
        id: "t-proposed",
        title: "Proposed steps",
        view: { phase: "needs_you", section: "needs_you", reason: "steps_proposed", rank: 0 },
        created_at: relativeIso(-45_000),
        updated_at: relativeIso(-10_000),
      });
      const startingInFlightTodo = makeTodo({
        id: "t-starting",
        title: "Starting agent now",
        plan_id: "plan-started",
        created_at: relativeIso(-40_000),
        updated_at: relativeIso(-5_000),
      });
      const parkedTodo = makeTodo({
        id: "t-parked",
        title: "Parked on review",
        supervision: {
          supervisor: "main",
          state: "parked",
          parked: { reason: "Waiting on maintainer", until: relativeIso(3_600_000), waiting_on: "someone_else", count: 1 },
        },
        created_at: relativeIso(-30_000),
        updated_at: relativeIso(-10_000),
      });

      const plans: Record<string, TaskPlan> = {
        "plan-open": {
          id: "plan-open",
          conversation: "main",
          state: "open",
          tasks: [{ title: "Open plan step", prompt: "Run step", machine: "m1", cwd: "/workspace", todo_id: "t-needs-start" }],
          created_at: relativeIso(-50_000),
        },
        "plan-started": {
          id: "plan-started",
          conversation: "main",
          state: "started",
          tasks: [{ title: "Starting agent now", prompt: "Start agent", machine: "m1", cwd: "/workspace", todo_id: "t-starting" }],
          created_at: relativeIso(-40_000),
        },
      };

      const session = makeSession({ machine_id: "m1", session_id: "s-work", state: "working", updated_at: relativeIso(-2_000) });
      const todos = [workingTodo, needsStartPlanTodo, stepsProposedTodo, startingInFlightTodo, parkedTodo];
      const byId = new Map(todos.map((td) => [td.id, td]));
      const lookup = makeSessionLookup([session]);

      expect(isQueuedTodo(workingTodo, { runningItem: makeRunningTask(workingTodo, { status: "working" }), byId, lookup, plans })).toBe(false);
      expect(isQueuedTodo(needsStartPlanTodo, { runningItem: makeRunningTask(needsStartPlanTodo, { status: "not_started" }), byId, lookup, plans })).toBe(false);
      expect(isQueuedTodo(stepsProposedTodo, { runningItem: makeRunningTask(stepsProposedTodo, { status: "not_started" }), byId, lookup, plans })).toBe(false);
      expect(isQueuedTodo(startingInFlightTodo, { runningItem: makeRunningTask(startingInFlightTodo, { status: "not_started" }), byId, lookup, plans })).toBe(false);
      expect(isQueuedTodo(parkedTodo, { runningItem: makeRunningTask(parkedTodo, { status: "waiting" }), byId, lookup, plans })).toBe(false);

      const running = [
        makeRunningTask(workingTodo, { status: "working" }),
        makeRunningTask(startingInFlightTodo, { status: "not_started" }),
        makeRunningTask(parkedTodo, { status: "waiting" }),
      ];
      const details = partitionRunningDetails({ running, todos, sessions: [session], plans });
      expect(details.working).toHaveLength(3);
      expect(details.queued).toHaveLength(0);
      expect(details.working.length + details.queued.length).toBe(running.length);
    });
  });

  describe("full assistantEntries -> In progress queued edge cases", () => {
    const relativeIso = (offsetMs: number, base = Date.now()) => new Date(base + offsetMs).toISOString();
    it("routes projected internal prerequisite todo_handoff into running/queued while keeping explicit generic park parked", () => {
      const now = Date.now();
      const depTodo = makeTodo({
        id: "dep-1",
        title: "Build shared schema",
        origin: "main",
        agents: [{ machine_id: "m1", session_id: "s-dep", linked_at: relativeIso(-60_000) }],
        created_at: relativeIso(-120_000),
        updated_at: relativeIso(-10_000),
      });
      const projectedPrereq = makeTodo({
        id: "prereq-projected",
        title: "Generate web bindings",
        origin: "main",
        after: ["dep-1"],
        prerequisite_blockers: ["dep-1"],
        wait: { kind: "todo_handoff", handoff_todo_id: "dep-1" as TodoID, waiting_on: "Build shared schema" },
        view: { phase: "waiting", section: "waiting", reason: "parked", rank: 0 },
        created_at: relativeIso(-90_000),
        updated_at: relativeIso(-10_000),
      });
      const legacyPrereq = makeTodo({
        id: "prereq-legacy",
        title: "Wire legacy consumer",
        origin: "main",
        after: ["dep-1"],
        wait: { kind: "todo_handoff" },
        view: { phase: "waiting", section: "waiting", reason: "parked", rank: 0 },
        created_at: relativeIso(-80_000),
        updated_at: relativeIso(-10_000),
      });
      const mismatchedHandoff = makeTodo({
        id: "handoff-other",
        title: "Wait on unrelated handoff",
        origin: "main",
        prerequisite_blockers: ["dep-1"],
        wait: { kind: "todo_handoff", handoff_todo_id: "other-todo" as TodoID, waiting_on: "Unrelated task" },
        view: { phase: "waiting", section: "waiting", reason: "parked", rank: 0 },
        created_at: relativeIso(-70_000),
        updated_at: relativeIso(-10_000),
      });
      const explicitGenericPark = makeTodo({
        id: "explicit-park",
        title: "Hold during release freeze",
        origin: "main",
        after: ["dep-1"],
        prerequisite_blockers: ["dep-1"],
        supervision: {
          supervisor: "main",
          state: "parked",
          parked: { reason: "Release freeze", until: relativeIso(3_600_000), waiting_on: "external_event", count: 1 },
        },
        wait: { kind: "parked", reason: "Release freeze" },
        view: { phase: "waiting", section: "waiting", reason: "parked", rank: 0 },
        created_at: relativeIso(-60_000),
        updated_at: relativeIso(-10_000),
      });

      const depSession = makeSession({ machine_id: "m1", session_id: "s-dep", state: "working", updated_at: relativeIso(-2_000) });
      const todos = [depTodo, projectedPrereq, legacyPrereq, mismatchedHandoff, explicitGenericPark];
      const entries = assistantEntries({
        conversation: "main",
        main: "main",
        todos,
        sessions: [depSession],
        interactions: [],
        plans: {},
        feed: [],
        now,
      });

      const runningIds = entries.running.filter((it) => it.kind === "task").map((it) => it.todo.id);
      const parkedIds = entries.parked.filter((it) => it.kind === "task").map((it) => it.todo.id);
      expect(runningIds).toContain("prereq-projected");
      expect(runningIds).toContain("prereq-legacy");
      expect(parkedIds).toContain("handoff-other");
      expect(parkedIds).toContain("explicit-park");
      expect(runningIds).not.toContain("explicit-park");

      const details = partitionRunningDetails({ running: entries.running, shelved: entries.shelved, todos, sessions: [depSession], now });

      expect(details.queued.map((q) => q.item.todo.id)).toEqual(expect.arrayContaining(["prereq-projected", "prereq-legacy"]));
      expect(details.queued.map((q) => q.item.todo.id)).not.toContain("explicit-park");
      expect(details.queued.map((q) => q.item.todo.id)).not.toContain("handoff-other");

      // Direct classification check: generic saved park with unmet after must stay non-queued.
      const byId = new Map(todos.map((td) => [td.id, td]));
      const lookup = makeSessionLookup([depSession]);
      expect(isQueuedTodo(explicitGenericPark, { byId, lookup, now })).toBe(false);
    });

    it("classifies started PlanTask.queue admission waits as Queued in the In progress tray", () => {
      const now = Date.now();
      const queuedSlotTodo = makeTodo({
        id: "slot-queued",
        title: "Wait for launcher slot",
        origin: "main",
        plan_id: "plan-slot",
        created_at: relativeIso(-40_000),
        updated_at: relativeIso(-10_000),
      });
      const startingTodo = makeTodo({
        id: "slot-starting",
        title: "Starting immediately",
        origin: "main",
        plan_id: "plan-slot",
        created_at: relativeIso(-35_000),
        updated_at: relativeIso(-5_000),
      });

      const plans: Record<string, TaskPlan> = {
        "plan-slot": {
          id: "plan-slot",
          conversation: "main",
          state: "started",
          created_at: relativeIso(-40_000),
          tasks: [
            {
              title: "Wait for launcher slot",
              prompt: "Run queued task",
              machine: "m1",
              cwd: "/workspace",
              todo_id: "slot-queued",
              queue: { key: "launcher:claude", reason: "assistant-tasks.admission_launcher_group_full" },
            },
            {
              title: "Starting immediately",
              prompt: "Run active task",
              machine: "m1",
              cwd: "/workspace",
              todo_id: "slot-starting",
            },
          ],
        },
      };

      const todos = [queuedSlotTodo, startingTodo];
      const entries = assistantEntries({
        conversation: "main",
        main: "main",
        todos,
        sessions: [],
        interactions: [],
        plans,
        feed: [{ id: "f-plan", conversation: "main", at: relativeIso(-40_000), kind: "plan", ref: "plan-slot" }],
        now,
      });

      const details = partitionRunningDetails({ running: entries.running, shelved: entries.shelved, todos, sessions: [], plans, now });

      expect(details.queued.map((q) => q.item.todo.id)).toEqual(["slot-queued"]);
      expect(details.working.filter((it) => it.kind === "task").map((it) => it.todo.id)).toEqual(["slot-starting"]);
    });

    it("folds 72h shelved children without misclassifying external waits and idle concerns as Queued", () => {
      const now = Date.now();
      const stale72h = relativeIso(-72 * 3_600_000);

      const legacyExternalTodo = makeTodo({
        id: "legacy-ext",
        title: "Waiting on vendor DNS",
        origin: "main",
        agents: [{ machine_id: "m1", session_id: "s-ext", linked_at: relativeIso(-120_000) }],
        created_at: relativeIso(-180_000),
        updated_at: relativeIso(-60_000),
      });
      const legacyExtSession = makeSession({
        machine_id: "m1",
        session_id: "s-ext",
        state: "idle",
        work: { phase: "blocked", on: "external", wait: "DNS propagation" },
        updated_at: relativeIso(-30_000),
      });

      const parentGoal = makeTodo({
        id: "goal-parent",
        title: "Ship release",
        kind: "concern",
        origin: "main",
        created_at: stale72h,
        updated_at: relativeIso(-10_000),
      });
      const activeChild = makeTodo({
        id: "child-active",
        title: "Run smoke suite",
        part_of: "goal-parent",
        origin: "main",
        agents: [{ machine_id: "m1", session_id: "s-child", linked_at: relativeIso(-30_000) }],
        created_at: relativeIso(-60_000),
        updated_at: relativeIso(-5_000),
      });
      const activeChildSession = makeSession({
        machine_id: "m1",
        session_id: "s-child",
        state: "working",
        updated_at: relativeIso(-2_000),
      });
      const shelvedChild = makeTodo({
        id: "child-shelved",
        title: "Stale 72h follow-up",
        part_of: "goal-parent",
        origin: "main",
        created_at: stale72h,
        updated_at: stale72h,
      });

      const idleConcern = makeTodo({
        id: "concern-idle",
        title: "Track quarterly reliability",
        kind: "concern",
        origin: "main",
        created_at: relativeIso(-60_000),
        updated_at: relativeIso(-30_000),
      });

      const todos = [legacyExternalTodo, parentGoal, activeChild, shelvedChild, idleConcern];
      const sessions = [legacyExtSession, activeChildSession];
      const entries = assistantEntries({
        conversation: "main",
        main: "main",
        todos,
        sessions,
        interactions: [],
        plans: {},
        feed: [],
        now,
      });

      // 72h inactive child is in shelved, not running.
      expect(entries.shelved.filter((it) => it.kind === "task").map((it) => it.todo.id)).toContain("child-shelved");
      expect(entries.running.filter((it) => it.kind === "task").map((it) => it.todo.id)).not.toContain("child-shelved");

      const rowSteps = buildRowSteps({ running: entries.running, shelved: entries.shelved, todos, sessions, now });
      const rowStepsWithoutShelvedProp = buildRowSteps({ running: entries.running, todos, sessions, now });
      const details = partitionRunningDetails({ running: entries.running, shelved: entries.shelved, todos, sessions, now });

      // Legacy external wait is not queued.
      expect(details.queued.map((q) => q.item.todo.id)).not.toContain("legacy-ext");

      expect(details.shelved).toEqual([]);
      expect(rowSteps.get("goal-parent")?.steps.map((s) => [s.todoId, s.state])).toEqual([
        ["child-active", "working"], ["child-shelved", "shelved"],
      ]);
      // An inactive subtask outside this tray stays out of the opened row.
      expect(rowStepsWithoutShelvedProp.get("goal-parent")?.steps.map((s) => s.todoId)).toEqual(["child-active"]);

      // Idle childless open concern is NOT misclassified as Queued.
      expect(details.queued.map((q) => q.item.todo.id)).not.toContain("concern-idle");
    });
  });
});
