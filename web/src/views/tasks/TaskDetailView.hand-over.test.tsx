// @vitest-environment jsdom
// Hand to an Agent on the task page (#24893 D4): the To-dos page's rule and dialog. Nobody works on an open task: Hand
// to Agent leads and Complete steps back; an Agent on it keeps Open Agent; a closed one and a read-only assistant offer
// none; the button opens the To-dos page's own hand-over dialog.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.mock("../../features/todos/dialogs/lazy-dialogs", () => ({
  HandoverDialog: Object.assign(
    ({ open, todo }: { open: boolean; todo: { id: string; title: string } }) => (open ? <div data-testid="handover-dialog">{todo.id}:{todo.title}</div> : null),
    { preload: () => Promise.resolve() },
  ),
}));
import { t } from "../../i18n";
import { clearTaskCache, taskID, taskManagerID, type TaskDetailsResponse } from "../../features/tasks";
import { settleRosterDefault } from "../../lib/manager-choice";
import { setRoster } from "../../lib/managers";
import { TaskDetailView } from "./TaskDetailView";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const flush = async (times = 8) => {
  for (let i = 0; i < times; i++) await act(async () => { await Promise.resolve(); });
};

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  clearTaskCache();
  settleRosterDefault();
  setRoster({ default: "assistant", managers: [{ id: "assistant", name: "Home", online: true, tasks_contracts_v1: true }] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setRoster(null);
  clearTaskCache();
  vi.unstubAllGlobals();
});

async function render(over: Partial<TaskDetailsResponse["task"]>, canWrite = true) {
  vi.stubGlobal("fetch", vi.fn(async (input: string) => {
    const url = new URL(input, location.origin);
    if (url.pathname === "/api/v1/tasks/todo_d4") {
      const detail: TaskDetailsResponse = {
        task: {
          id: taskID("todo_d4"), manager: taskManagerID("assistant"), title: "Ship the report", notes: "", phase: "idle",
          created_at: "2026-12-05T00:00:00Z", updated_at: "2026-12-05T00:00:00Z", done_at: null, quiet: false, agents: [], ...over,
        },
        criteria: [], rounds: [], decisions: [], links: [], gates: [], handoffs: [],
      };
      return Response.json(detail);
    }
    if (url.pathname === "/api/v1/tasks/todo_d4/timeline") return Response.json({ id: "todo_d4", manager: "assistant", events: [] });
    return Response.json({});
  }));
  act(() => root.render(<TaskDetailView taskId="todo_d4" manager="assistant" canWrite={canWrite} />));
  await flush();
}

const actions = () => host.querySelector<HTMLElement>('[data-testid="task-detail-sticky-actions"]')!;
const handOver = () => actions().querySelector<HTMLButtonElement>('[data-testid="task-hand-over"]');

describe("Hand to Agent on the task page", () => {
  it("leads with Hand to Agent when nobody works on an open task, and opens the To-dos page's dialog on it", async () => {
    await render({});
    expect(handOver()?.textContent).toBe(t("tasks-core.action_hand_over"));
    const buttons = [...actions().querySelectorAll("button")].map((b) => b.getAttribute("data-testid"));
    expect(buttons.indexOf("task-hand-over")).toBeLessThan(buttons.indexOf("task-toggle-done"));
    act(() => handOver()!.click());
    await flush();
    expect(host.querySelector('[data-testid="handover-dialog"]')?.textContent).toBe("todo_d4:Ship the report");
  });

  it("keeps Open Agent while an Agent works on it", async () => {
    await render({ phase: "working", agents: [{ machine_id: "m1", session_id: "s1", linked_at: "2026-12-05T00:00:00Z" }] });
    expect(handOver()).toBeNull();
    expect(actions().querySelector('[data-testid="task-open-active-agent"]')).not.toBeNull();
  });

  it("offers none on a closed task or a read-only assistant", async () => {
    await render({ phase: "done", done_at: "2026-12-06T00:00:00Z" });
    expect(handOver()).toBeNull();
    act(() => root.unmount());
    root = createRoot(host);
    clearTaskCache();
    await render({}, false);
    expect(handOver()).toBeNull();
  });
});
