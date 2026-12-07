// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import enLocale from "../../i18n/locales/en/assistant-tasks.json";
import jaLocale from "../../i18n/locales/ja/assistant-tasks.json";
import zhHansLocale from "../../i18n/locales/zh-Hans/assistant-tasks.json";
import { assistantEntries, type AssistantEntries } from "../../lib/assistant-entries";
import * as handoff from "../../lib/handoff";
import { trayTaskRoots } from "../../lib/parked-task-roots";
import { putTodo, refreshTodos, reset, upsertSession } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import type { Session } from "../../lib/types";
import { AssistantTrayContents } from "./AssistantTrayContents";
import { taskMeterLabel } from "./TaskRows";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function makeTodo(overrides: Partial<Todo> & { id: string; title: string }): Todo {
  return {
    created_at: "2026-11-29T01:00:00Z",
    updated_at: "2026-11-29T01:00:00Z",
    ...overrides,
  };
}

function makeSession(overrides: Partial<Session> & { machine_id: string; session_id: string }): Session {
  return {
    title: "Worker",
    cwd: "/workspace",
    agent: "codex",
    state: "working",
    status: overrides.state ?? "working",
    updated_at: "2026-11-29T01:00:00Z",
    ...overrides,
  };
}

function taskRow(todo: Todo, status: "working" | "waiting" | "not_started" = "working") {
  return {
    kind: "task" as const,
    key: `task:${todo.id}`,
    card: { id: `task:${todo.id}`, todo_id: todo.id, state: status, at: todo.updated_at, updated_at: todo.updated_at },
    todo,
    status,
    countsOpen: true,
  };
}

function trayEntries(running: AssistantEntries["running"], shelved: AssistantEntries["shelved"] = []): AssistantEntries {
  return { needsYou: [], verify: [], running, runningRoots: trayTaskRoots([...running, ...shelved]), runningCount: running.length, shelved, parked: [], review: [], finished: [] };
}

async function serveTodos(todos: Todo[]) {
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ todos }), { status: 200, headers: { "Content-Type": "application/json" } })));
  await refreshTodos();
}

/** How many times `part` appears in `text`. */
function times(text: string | null | undefined, part: string): number {
  return (text ?? "").split(part).length - 1;
}

describe("In progress tray: one list whose rows open onto their steps (#24551)", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    localStorage.clear();
    reset();
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    localStorage.clear();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  async function renderRunningTray(entries: AssistantEntries, openBoard: () => void = () => {}, close: () => void = () => {}) {
    await act(async () => {
      root.render(
        <AssistantTrayContents
          tray="running"
          id="tray-running"
          label="In progress"
          count={entries.runningCount}
          openBoard={openBoard}
          close={close}
          conversation="main"
          entries={entries}
          waiting={[]}
          directWaiting={true}
          needsCount={0}
          ownAsks={[]}
          openRows={new Set()}
          toggleRow={() => {}}
          openOwn={() => {}}
          showShelved={false}
          toggleShelved={() => {}}
        />,
      );
    });
  }

  const row = (id: string) => host.querySelector<HTMLButtonElement>(`[data-task-slot='task:${id}']`);

  it("summarizes the group's subtask count once and shows live child progress when opened", async () => {
    const at = new Date().toISOString();
    const parent = makeTodo({ id: "parent", title: "Plan a trip", created_at: at, updated_at: at });
    const completed = makeTodo({ id: "completed", title: "Pick dates", part_of: parent.id, done_at: at, created_at: at, updated_at: at });
    const child = makeTodo({ id: "child", title: "Compare routes", part_of: parent.id, created_at: at, updated_at: at,
      agents: [{ machine_id: "m1", session_id: "worker", linked_at: at }] });
    const personal = makeTodo({ id: "personal", title: "Buy groceries", created_at: at, updated_at: at });
    const raised = makeSession({ machine_id: "m1", session_id: "worker", updated_at: at, plan: { done: 1, total: 6, current: "Check rail schedules" } });
    const todos = [parent, completed, child, personal];
    await serveTodos(todos);
    upsertSession(raised);
    await renderRunningTray(assistantEntries({ conversation: "main", main: "main", todos, sessions: [raised], interactions: [], plans: {}, feed: [] }));

    // no Overview / Details switch any more
    expect(host.querySelector("[role=radiogroup]")).toBeNull();

    const meter = (id: string) => row(id)?.querySelector("[role=progressbar]");
    const parentLabel = t("assistant-tasks.progress_subtasks", { value: 1, total: 2 });
    expect(meter("parent")?.getAttribute("aria-valuetext")).toBe(parentLabel);
    expect(meter("parent")?.getAttribute("aria-valuenow")).toBe("1");
    expect(meter("parent")?.getAttribute("aria-valuemax")).toBe("2");
    expect(times(row("parent")?.textContent, parentLabel)).toBe(1);
    expect(row("parent")?.textContent).toContain(t("assistant-tasks.overview_active_step", { title: child.title }));

    expect(row("child")).toBeNull();
    expect(host.querySelector("[data-overview-step=child]")).toBeNull();
    act(() => row("parent")!.click());
    expect(row("parent")?.getAttribute("aria-expanded")).toBe("true");
    const step = host.querySelector("[data-row-steps=parent] [data-overview-step=child]");
    expect(step?.textContent).toContain("Check rail schedules");
    expect(step?.textContent).toContain(t("lib-state-labels.working"));

    const footer = () => host.querySelector<HTMLButtonElement>("[data-running-not-started] button")!;
    expect(row("personal")).toBeNull();
    expect(footer().getAttribute("aria-expanded")).toBe("false");
    expect(footer().textContent).toBe(t("assistant-tasks.tray_not_started", { count: 1 }));
    act(() => footer().click());
    expect(row("personal")?.textContent).toContain(personal.title);

    // A parent's own report still appears alongside the count of subtasks.
    await act(async () => putTodo({ ...parent, supervision: { supervisor: "main", progress: { kind: "progress", step: 2, steps: 4, text: "Reviewing options" } } }));
    expect(meter("parent")?.getAttribute("aria-valuetext")).toBe(parentLabel);
    expect(times(row("parent")?.textContent, parentLabel)).toBe(1);
    expect(row("parent")?.textContent).toContain(t("assistant-tasks.report_step_of", { step: 2, steps: 4, text: "Reviewing options" }));
    expect(times(row("parent")?.textContent, t("assistant-tasks.progress_steps", { value: 2, total: 4 }))).toBe(1);
  });

  it.each([
    { lang: "en", steps: "Step 1/6", children: "Subtasks 6/8", all: "All tasks" },
    { lang: "zh-Hans", steps: "第 1/6 步", children: "子任务 6/8", all: "全部任务" },
    { lang: "ja", steps: "ステップ 1/6", children: "サブタスク 6/8", all: "すべてのタスク" },
  ] as const)("words the count as the report line does, and All tasks, in $lang", async ({ lang, steps, children, all }) => {
    await initI18n(lang);
    try {
      expect(taskMeterLabel("steps", 1, 6)).toBe(steps);
      expect(taskMeterLabel("children", 6, 8)).toBe(children);
      expect(t("assistant-tasks.report_step_of", { step: 1, steps: 6, text: "x" }).startsWith(steps)).toBe(true);
      expect(t("assistant-tasks.all_tasks")).toBe(all);
    } finally {
      await initI18n("zh-Hans");
    }
  });

  it("draws one header: the title and count, All tasks › and ×", async () => {
    const openBoard = vi.fn();
    const close = vi.fn();
    const todo = makeTodo({ id: "solo", title: "Write the notes" });
    await serveTodos([todo]);
    await renderRunningTray(trayEntries([taskRow(todo)]), openBoard, close);

    const header = host.querySelector("[data-tray-header]")!;
    expect(header.querySelector("h2")?.textContent).toBe("In progress · 1");
    expect(header.querySelector("[data-tray-count]")?.textContent).toBe(" · 1");
    const all = header.querySelector<HTMLButtonElement>("[data-testid=tray-all-tasks]")!;
    expect(all.textContent).toBe(t("assistant-tasks.all_tasks"));
    expect(all.getAttribute("aria-haspopup")).toBe("dialog");
    act(() => all.click());
    expect(openBoard).toHaveBeenCalledTimes(1);
    // × is the header's last control
    const buttons = [...header.querySelectorAll("button")];
    expect(buttons.at(-1)?.getAttribute("aria-label")).toBe(t("ui-atoms.close"));
    act(() => buttons.at(-1)!.click());
    expect(close).toHaveBeenCalledTimes(1);
  });

  it("opens a row in place onto its subtasks, with a single Open task entry and no duplicate Agent buttons", async () => {
    const openAgentSpy = vi.spyOn(handoff, "openAgent").mockImplementation(() => {});
    const openTaskSpy = vi.spyOn(handoff, "openTask").mockImplementation(() => {});

    const rootGoal = makeTodo({ id: "goal-1", title: "Ship the tray", kind: "concern", agents: [{ machine_id: "m1", session_id: "s-lead", linked_at: "2026-11-29T01:00:00Z" }] });
    const stepDone = makeTodo({
      id: "step-1",
      title: "Create pure model",
      part_of: "goal-1",
      done_at: "2026-11-29T01:05:00Z",
      agents: [{ machine_id: "m1", session_id: "s-done", linked_at: "2026-11-29T01:00:00Z", released_at: "2026-11-29T01:04:00Z" }],
    });
    const stepWorking = makeTodo({
      id: "step-2",
      title: "Render the rows",
      part_of: "goal-1",
      agents: [{ machine_id: "m1", session_id: "s-work", linked_at: "2026-11-29T01:06:00Z" }],
      supervision: { supervisor: "main", progress: { kind: "progress", text: "Adding the steps", at: "2026-11-29T01:10:00Z" } },
    });
    const externalTask = makeTodo({
      id: "ext-1",
      title: "Upstream PR #42",
      pr_status: { url: "https://example.com/pr/42", state: "open", draft: false, review: "required", checks: "success", conflicts: false, checked_at: "2026-11-29T01:00:00Z" },
    });
    const leadSession = makeSession({ machine_id: "m1", session_id: "s-lead", title: "Lead", state: "working" });
    const liveSession = makeSession({ machine_id: "m1", session_id: "s-work", title: "UI Worker", state: "working" });
    const freeSession = makeSession({ machine_id: "m2", session_id: "s-free", title: "Standalone Runner", state: "working", activity: "  Running integration checks  " });
    await serveTodos([rootGoal, stepDone, stepWorking, externalTask]);
    upsertSession(leadSession);
    upsertSession(liveSession);
    upsertSession(freeSession);

    await renderRunningTray(trayEntries([taskRow(rootGoal), taskRow(stepWorking), taskRow(externalTask, "waiting"), { kind: "agent", key: "agent:m2/s-free", session: freeSession }]));

    // a row with subtasks opens in place instead of opening the task
    const goal = row("goal-1")!;
    expect(goal.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector("[data-row-steps=goal-1]")).toBeNull();
    act(() => goal.click());
    expect(openTaskSpy).not.toHaveBeenCalled();
    expect(goal.getAttribute("aria-expanded")).toBe("true");
    const steps = host.querySelector("[data-row-steps=goal-1]")!;
    expect(goal.getAttribute("aria-controls")).toBe(steps.parentElement?.id);
    expect(steps.getAttribute("data-row-steps-source")).toBe("children");
    expect([...steps.querySelectorAll("[data-overview-step]")].map((el) => [el.getAttribute("data-overview-step"), el.getAttribute("data-overview-step-state")])).toEqual([
      ["step-1", "done"],
      ["step-2", "working"],
    ]);
    expect(steps.querySelector("[data-overview-step=step-2] [data-overview-step-status]")?.textContent).toBe("Adding the steps");

    expect(steps.querySelector("[data-overview-open-agent]")).toBeNull();
    expect(steps.querySelector("[data-row-open-agent]")).toBeNull();
    act(() => steps.querySelector<HTMLButtonElement>("[data-overview-step-task=step-2]")!.click());
    expect(openTaskSpy).toHaveBeenCalledWith("step-2", undefined);
    act(() => steps.querySelector<HTMLButtonElement>("[data-row-open-task=goal-1]")!.click());
    expect(openTaskSpy).toHaveBeenCalledWith("goal-1");

    act(() => goal.click());
    expect(goal.getAttribute("aria-expanded")).toBe("false");

    // a row with nothing to open onto opens the task, as before
    const external = row("ext-1")!;
    expect(external.hasAttribute("aria-expanded")).toBe(false);
    act(() => external.click());
    expect(openTaskSpy).toHaveBeenCalledWith("ext-1");

    // an Agent no task stands for still opens its page
    const agent = host.querySelector<HTMLButtonElement>("[data-running-agent='m2/s-free']")!;
    expect(agent.textContent).toContain("Running integration checks");
    act(() => agent.click());
    expect(openAgentSpy).toHaveBeenCalledWith("m2", "s-free");
  });

  it("opens a task without subtasks onto its Agent's checklist, and a checklist-less one onto the Agent's words", async () => {
    const openTaskSpy = vi.spyOn(handoff, "openTask").mockImplementation(() => {});

    const parentGoal = makeTodo({
      id: "parent-with-kids",
      title: "Multi-step release",
      kind: "concern",
      agents: [{ machine_id: "m1", session_id: "s-parent", linked_at: "2026-11-29T01:00:00Z" }],
    });
    const childTodo = makeTodo({
      id: "kid-1",
      title: "Build release binary",
      part_of: "parent-with-kids",
      agents: [{ machine_id: "m1", session_id: "s-kid", linked_at: "2026-11-29T01:01:00Z" }],
    });
    const soloWithItems = makeTodo({
      id: "solo-plan-items",
      title: "Extend PlanInfo contract",
      agents: [{ machine_id: "m1", session_id: "s-solo-items", linked_at: "2026-11-29T01:00:00Z" }],
    });
    const soloLegacyNode = makeTodo({
      id: "solo-legacy-node",
      title: "Old node task",
      agents: [{ machine_id: "m1", session_id: "s-solo-legacy", linked_at: "2026-11-29T01:00:00Z" }],
    });
    const parentSession = makeSession({
      machine_id: "m1",
      session_id: "s-parent",
      state: "working",
      plan: { done: 1, total: 2, current: "Parent internal step", items: [{ text: "Parent internal step", status: "in_progress" }] },
    });
    const kidSession = makeSession({ machine_id: "m1", session_id: "s-kid", state: "working" });
    const soloItemsSession = makeSession({
      machine_id: "m1",
      session_id: "s-solo-items",
      state: "working",
      plan: {
        done: 1,
        total: 5,
        current: "Update the row",
        at: "2026-11-29T01:05:00Z",
        items: [
          { text: "Update proto.PlanInfo", status: "done" },
          { text: "Update the row", status: "in_progress" },
          { text: "Optional migration", status: "skipped" },
          { text: "Legacy smoke probe", status: "failed" },
          { text: "Open upstream PR", status: "pending" },
        ],
      },
    });
    const soloLegacySession = makeSession({
      machine_id: "m1",
      session_id: "s-solo-legacy",
      state: "working",
      plan: { done: 2, total: 5, current: "Running legacy worker", at: "2026-11-29T01:05:00Z" },
    });
    await serveTodos([parentGoal, childTodo, soloWithItems, soloLegacyNode]);
    for (const session of [parentSession, kidSession, soloItemsSession, soloLegacySession]) upsertSession(session);

    await renderRunningTray(trayEntries([taskRow(parentGoal), taskRow(childTodo), taskRow(soloWithItems), taskRow(soloLegacyNode)]));

    // 1. a task with subtasks shows them, not its own Agent's checklist
    act(() => row("parent-with-kids")!.click());
    const parentSteps = host.querySelector("[data-row-steps='parent-with-kids']")!;
    expect(parentSteps.getAttribute("data-row-steps-source")).toBe("children");
    expect(parentSteps.querySelectorAll("[data-overview-step]")).toHaveLength(1);
    expect(parentSteps.querySelectorAll("[data-overview-plan-step]")).toHaveLength(0);

    // 2. one without them: its line says the step only, and it opens onto the checklist (whose step under way already
    // says the Agent's words, so no separate original)
    const solo = row("solo-plan-items")!;
    expect(solo.textContent).toContain(t("assistant-tasks.progress_steps", { value: 1, total: 5 }));
    expect(solo.textContent).not.toContain("Update the row");
    act(() => solo.click());
    expect(solo.getAttribute("aria-expanded")).toBe("true");
    const planSteps = host.querySelector("[data-row-steps='solo-plan-items']")!;
    expect(planSteps.getAttribute("data-row-steps-source")).toBe("plan");
    const rendered = [...planSteps.querySelectorAll<HTMLElement>("[data-overview-plan-step]")];
    expect(rendered.map((el) => el.getAttribute("data-overview-plan-step-status"))).toEqual(["done", "in_progress", "skipped", "failed", "pending"]);
    expect(rendered[1].textContent).toContain("Update the row");
    expect(rendered[2].querySelector("[data-overview-plan-step-badge='skipped']")?.textContent).toBe(t("assistant-tasks.overview_plan_status_skipped"));
    expect(rendered[3].querySelector("[data-overview-plan-step-badge='failed']")?.textContent).toBe(t("assistant-tasks.overview_plan_status_failed"));
    expect(planSteps.querySelector("[data-row-original]")).toBeNull();
    expect(planSteps.querySelector("[data-row-open-agent]")).toBeNull();
    act(() => planSteps.querySelector<HTMLButtonElement>("[data-row-open-task='solo-plan-items']")!.click());
    expect(openTaskSpy).toHaveBeenCalledWith("solo-plan-items");
    act(() => solo.click());
    expect(solo.getAttribute("aria-expanded")).toBe("false");

    // 3. an older node with no checklist: the line says the step, the opened row the Agent's words as the original
    const legacy = row("solo-legacy-node")!;
    expect(legacy.textContent).toContain(t("assistant-tasks.progress_steps", { value: 2, total: 5 }));
    expect(legacy.textContent).not.toContain("Running legacy worker");
    act(() => legacy.click());
    const legacySteps = host.querySelector("[data-row-steps='solo-legacy-node']")!;
    expect(legacySteps.getAttribute("data-row-steps-source")).toBe("none");
    expect(legacySteps.querySelector("[data-row-original]")?.textContent).toContain("Running legacy worker");
    act(() => legacySteps.querySelector<HTMLButtonElement>("[data-row-open-task='solo-legacy-node']")!.click());
    expect(openTaskSpy).toHaveBeenCalledWith("solo-legacy-node");
  });

  // #24549: the hub works the Agent's step into the owner's language (activity_summary) and sends the words it quotes
  // apart (activity_original). An older hub sends neither.
  it("says the step count with the hub's summary, and keeps the Agent's words for the opened row", async () => {
    const at = new Date().toISOString();
    const withSummary = makeTodo({ id: "summarised", title: "跑四个模型的对比评测", created_at: at, updated_at: at,
      agents: [{ machine_id: "m1", session_id: "s-sum", linked_at: at }] });
    const older = makeTodo({ id: "older-hub", title: "更新帮助文档", created_at: at, updated_at: at,
      agents: [{ machine_id: "m1", session_id: "s-old", linked_at: at }] });
    await serveTodos([withSummary, older]);
    upsertSession(makeSession({ machine_id: "m1", session_id: "s-sum", updated_at: at,
      activity: "在跑 Send the results to the group chat",
      activity_summary: "Running a command",
      activity_original: "Send the results to the group chat",
      plan: { done: 2, total: 5, current: "Send the results to the group chat" } }));
    // an older hub: no summary, no original, the Agent's own words still on the session
    upsertSession(makeSession({ machine_id: "m1", session_id: "s-old", updated_at: at,
      activity: "在整理 Update the help docs", plan: { done: 3, total: 4, current: "Update the help docs" } }));
    await renderRunningTray(trayEntries([taskRow(withSummary), taskRow(older)]));

    // the line: the count, then the hub's line; the Agent's own words are not on it
    const summarised = row("summarised")!;
    expect(summarised.textContent).toContain(`${t("assistant-tasks.progress_steps", { value: 2, total: 5 })} · Running a command`);
    expect(summarised.textContent).not.toContain("Send the results to the group chat");
    act(() => summarised.click());
    expect(host.querySelector("[data-row-steps=summarised] [data-row-original]")?.textContent)
      .toBe(`${t("ui-disclosure.raw")}Send the results to the group chat`);

    // an older hub: the count alone on the line, the Agent's words still the opened row's original
    const old = row("older-hub")!;
    expect(old.textContent).toContain(t("assistant-tasks.progress_steps", { value: 3, total: 4 }));
    expect(old.textContent).not.toContain("Update the help docs");
    act(() => old.click());
    expect(host.querySelector("[data-row-steps=older-hub] [data-row-original]")?.textContent).toContain("Update the help docs");
  });

  it("keeps every word it uses in en, ja and zh-Hans", () => {
    const requiredKeys = [
      "all_tasks",
      "open_task",
      "progress_steps",
      "progress_subtasks",
      "overview_active_step",
      "overview_waiting_after",
      "overview_waiting_after_more",
      "overview_open_task_label",
      "overview_queued_group",
      "overview_plan_status_done",
      "overview_plan_status_in_progress",
      "overview_plan_status_pending",
      "overview_plan_status_skipped",
      "overview_plan_status_failed",
    ] as const;

    for (const key of requiredKeys) {
      expect(enLocale[key], `en missing ${key}`).toBeTruthy();
      expect(jaLocale[key], `ja missing ${key}`).toBeTruthy();
      expect(zhHansLocale[key], `zh-Hans missing ${key}`).toBeTruthy();
    }
  });

  it("renders native Queued rows with their unmet after hint apart from Working, while 48h Shelved stays folded", async () => {
    const nowIso = new Date().toISOString();
    const staleIso = new Date(Date.now() - 72 * 3600_000).toISOString();
    const activeTask = makeTodo({ id: "run-1", title: "Build backend API", agents: [{ machine_id: "m1", session_id: "s-api", linked_at: nowIso }], created_at: nowIso, updated_at: nowIso });
    const queuedAfterTask = makeTodo({ id: "queued-1", title: "Wire frontend drawer", after: ["run-1"], created_at: nowIso, updated_at: nowIso });
    const externalTask = makeTodo({
      id: "ext-1",
      title: "Upstream PR review",
      pr_status: { url: "https://example.com/pr/99", state: "open", draft: false, review: "required", checks: "success", conflicts: false, checked_at: nowIso },
      created_at: nowIso,
      updated_at: nowIso,
    });
    const shelvedTask = makeTodo({ id: "shelved-1", title: "Old inactive task", created_at: staleIso, updated_at: staleIso });
    await serveTodos([activeTask, queuedAfterTask, externalTask, shelvedTask]);
    upsertSession(makeSession({ machine_id: "m1", session_id: "s-api", title: "API Worker", state: "working", updated_at: nowIso }));

    await renderRunningTray(trayEntries(
      [taskRow(activeTask), taskRow(queuedAfterTask, "not_started"), taskRow(externalTask, "waiting")],
      [{ ...taskRow(shelvedTask, "not_started"), countsOpen: false }],
    ));

    const queued = host.querySelector("[data-details-queued]")!;
    expect(queued.querySelector("[data-details-queued-header]")?.textContent).toContain("1");
    expect(queued.querySelector("[data-task-slot='task:queued-1'] [data-task-status='queued']")?.textContent).toBeTruthy();
    expect(queued.textContent).toContain("Build backend API");
    expect(row("run-1")).not.toBeNull();
    expect(row("ext-1")).not.toBeNull();
    expect(host.querySelector("[data-progress-shelved] button")?.getAttribute("aria-expanded")).toBe("false");
    expect(row("shelved-1")).toBeNull();
  });

  it("says Queued once on a single-step, note-less queued row", async () => {
    const nowIso = new Date().toISOString();
    const queuedTask = makeTodo({ id: "queued-plain", title: "Run queued check", origin: "main", view: { phase: "waiting", section: "waiting", reason: "queued", rank: 0 }, created_at: nowIso, updated_at: nowIso });
    await serveTodos([queuedTask]);
    await renderRunningTray(trayEntries([taskRow(queuedTask, "not_started")]));

    const queued = row("queued-plain")!;
    const queuedLabel = t("lib-state-labels.queued");
    expect(queued.querySelector("[data-task-status='queued']")?.textContent).toBe(queuedLabel);
    expect(times(queued.textContent, queuedLabel)).toBe(1);
  });

  it("opens a queued parent onto its folded not started and inactive children", async () => {
    const now = Date.now();
    const at = new Date(now).toISOString();
    const stale = new Date(now - 72 * 3_600_000).toISOString();
    const parent = makeTodo({ id: "queued-parent", title: "Publish the guide", created_at: at, updated_at: at,
      view: { phase: "waiting", section: "waiting", reason: "queued", rank: 0 } });
    const child = makeTodo({ id: "unstarted-child", title: "Send the announcement", part_of: parent.id, created_at: at, updated_at: at });
    const inactive = makeTodo({ id: "inactive-child", title: "Update the archive", part_of: parent.id, created_at: stale, updated_at: stale });
    await serveTodos([parent, child, inactive]);
    await renderRunningTray(trayEntries([taskRow(parent, "not_started"), taskRow(child, "not_started")],
      [{ ...taskRow(inactive, "not_started"), countsOpen: false }]));

    expect(host.querySelector("[data-running-not-started]")).toBeNull();
    expect(host.querySelector("[data-progress-shelved]")).toBeNull();
    const queued = row(parent.id)!;
    expect(queued.getAttribute("aria-expanded")).toBe("false");
    expect(queued.querySelector("[data-task-status=queued]")?.textContent).toBe(t("lib-state-labels.queued"));
    expect(queued.textContent).toContain(taskMeterLabel("children", 0, 2));
    act(() => queued.click());
    expect(queued.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("[data-overview-step=unstarted-child]")?.textContent).toContain(t("lib-state-labels.not_started"));
    expect(host.querySelector("[data-overview-step=inactive-child]")?.textContent).toContain(t("todos.section_shelved"));
  });
});
