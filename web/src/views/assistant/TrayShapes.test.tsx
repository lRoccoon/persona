// @vitest-environment jsdom
// One shape for the trays' rows and folds (#24596): a Needs you row that only waits or did not start folds like the
// others and keeps its actions in its opened row (S07); every fold in a tray is the shared one (S06); the To verify
// header keeps one way out, Accept all sits at the end of the list and the drawer picks its task from rows (S08);
// a Finished row's × shares the rows' end column (the owner's option A).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { type AssistantEntries, type NeedsYouItem } from "../../lib/assistant-entries";
import { trayTaskRoots } from "../../lib/parked-task-roots";
import type { TodoStatus } from "../../lib/todos";
import { loadPages } from "../../lib/lazy-page";
import { writeVerifyDrawer } from "../../lib/labs";
import { refreshTodos, reset } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import { AssistantTrayContents } from "./AssistantTrayContents";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
beforeAll(() => loadPages(), 60_000);

const at = "2026-11-29T01:00:00Z";

function makeTodo(overrides: Partial<Todo> & { id: string; title: string }): Todo {
  return { created_at: at, updated_at: at, ...overrides };
}

function needsTask(todo: Todo, status: TodoStatus): Extract<NeedsYouItem, { kind: "task" }> {
  return { kind: "task", key: `task:${todo.id}`, todo, status, asks: [], countsOpen: true };
}

function entriesWith(partial: Partial<AssistantEntries>): AssistantEntries {
  const { running = [], shelved = [], runningRoots = trayTaskRoots([...running, ...shelved]), ...rest } = partial;
  return { needsYou: [], verify: [], running, runningRoots, runningCount: 0, shelved, parked: [], review: [], finished: [], ...rest };
}

describe("tray row and fold shapes (#24596)", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    await initI18n("en");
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

  async function serveTodos(todos: Todo[]) {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ todos }), { status: 200, headers: { "Content-Type": "application/json" } })));
    await refreshTodos();
  }

  async function renderTray(tray: "needs" | "verify" | "running", entries: AssistantEntries, waiting: readonly NeedsYouItem[] = [], openRows: ReadonlySet<string> = new Set<string>(), toggleRow: (key: string) => void = () => {}) {
    await act(async () => {
      root.render(
        <AssistantTrayContents
          tray={tray}
          id={`tray-${tray}`}
          label={tray === "needs" ? "Needs you" : tray === "verify" ? "To verify" : "In progress"}
          count={waiting.length || entries.verify.length || entries.runningCount}
          openBoard={() => {}}
          close={() => {}}
          conversation="main"
          entries={entries}
          waiting={waiting}
          directWaiting
          needsCount={waiting.length}
          ownAsks={[]}
          openRows={openRows}
          toggleRow={toggleRow}
          openOwn={() => {}}
          showShelved={false}
          toggleShelved={() => {}}
        />,
      );
    });
  }

  it("folds a task that only waits and one that did not start, and keeps their actions in the opened row (S07)", async () => {
    const waitingTodo = makeTodo({ id: "waits", title: "Waiting on a person", wait: { kind: "person_reply", waiting_on: "a teammate" } });
    const failedTodo = makeTodo({ id: "failed", title: "Did not start" });
    await serveTodos([waitingTodo, failedTodo]);
    const rows = [needsTask(waitingTodo, "waiting"), needsTask(failedTodo, "failed")];
    const open = new Set<string>();
    const toggle = (key: string) => { if (!open.delete(key)) open.add(key); void renderTray("needs", entriesWith({ needsYou: rows }), rows, open, toggle); };
    await renderTray("needs", entriesWith({ needsYou: rows }), rows, open, toggle);

    // both are folded rows of the one shape: a mark, the title, the kind and the chevron; no actions outside
    for (const id of ["waits", "failed"]) {
      const row = host.querySelector<HTMLButtonElement>(`[data-needs-row="task:${id}"]`)!;
      expect(row.tagName).toBe("BUTTON");
      expect(row.getAttribute("aria-expanded")).toBe("false");
      expect(row.querySelector(".status-mark")).not.toBeNull();
      expect(row.querySelector("svg:last-of-type")).not.toBeNull();
    }
    expect(host.querySelector("[data-failed-task]")).toBeNull();
    expect(host.querySelector("[data-waiting-task]")).toBeNull();

    // a failed start keeps the danger wash folded; a plain wait does not
    expect(host.querySelector('[data-needs-row="task:failed"]')?.getAttribute("data-needs-danger")).toBe("true");
    expect(host.querySelector('[data-needs-row="task:waits"]')?.hasAttribute("data-needs-danger")).toBe(false);

    // opened, the row shows its own body with its actions
    await act(async () => host.querySelector<HTMLButtonElement>('[data-needs-row="task:failed"]')!.click());
    await act(async () => { await import("./TaskDecision"); });
    expect(host.querySelector("[data-failed-task=failed]")).not.toBeNull();
  });

  it("uses the shared fold for Shelved and Not started, with a 44 px header (S06)", async () => {
    const shelved = makeTodo({ id: "old", title: "Stale work" });
    await serveTodos([shelved]);
    await renderTray("running", entriesWith({
      running: [],
      runningCount: 0,
      shelved: [{ kind: "task", key: "task:old", card: { id: "task:old", todo_id: "old", state: "not_started", at, updated_at: at }, todo: shelved, status: "not_started", countsOpen: false }],
    }));

    const fold = host.querySelector("[data-progress-shelved] button")!;
    expect(fold.getAttribute("aria-expanded")).toBe("false");
    expect(fold.className).toContain("touch-hit");
    expect(fold.textContent).toBe(t("assistant-tasks.tray_shelved", { count: 1 }));
    // the shared chevron, not a swapped icon: one <svg> that turns
    expect(fold.querySelectorAll("svg")).toHaveLength(1);
  });

  it("gives To verify one way out, Accept all at the end of the list, and rows to pick from in the drawer (S08)", async () => {
    const verifyTodos = [1, 2, 3].map((n) => makeTodo({
      id: `v${n}`,
      title: `Check result ${n}`,
      supervision: { supervisor: "main", state: "user_check" as const, reviews: [{ verdict: "accepted" as const, at, note: `Round ${n}` }] },
    }));
    await serveTodos(verifyTodos);
    const verify: AssistantEntries["verify"] = verifyTodos.map((todo) => needsTask(todo, "done"));
    await renderTray("verify", entriesWith({ verify }));

    // without the drawer the header keeps All tasks; Accept all is the list's last control, and not primary
    const header = host.querySelector("[data-tray-header]")!;
    expect(header.querySelector("[data-testid=tray-all-tasks]")).not.toBeNull();
    expect(header.querySelector("[data-testid=tray-accept-all]")).toBeNull();
    const acceptAll = host.querySelector<HTMLButtonElement>("[data-testid=tray-accept-all]")!;
    expect(acceptAll).not.toBeNull();
    expect(acceptAll.className).not.toContain("bg-ink");
    const list = host.querySelector("[data-tray-verify]")!;
    expect(list.lastElementChild?.contains(acceptAll)).toBe(true);

    // with the drawer: rows instead of a native select, and the header's one way out is the side panel
    act(() => { writeVerifyDrawer(true); });
    await renderTray("verify", entriesWith({ verify }));
    expect(host.querySelector("select")).toBeNull();
    const picks = [...host.querySelectorAll<HTMLButtonElement>("[data-verify-pick]")];
    expect(picks.map((p) => p.textContent)).toEqual(["Check result 1", "Check result 2", "Check result 3"]);
    expect(picks[0].getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector("[data-verify-picker]")?.getAttribute("role")).toBe("radiogroup");
    const headerButtons = [...host.querySelectorAll("[data-tray-header] button")].map((b) => b.textContent?.trim());
    expect(headerButtons).toContain(t("assistant-tasks.verify_expand_panel"));
    expect(headerButtons).not.toContain(t("assistant-tasks.all_tasks"));

    // picking another task switches the drawer to it
    await act(async () => picks[1].click());
    expect(host.querySelector<HTMLButtonElement>("[data-verify-pick='task:v2']")?.getAttribute("aria-checked")).toBe("true");
  });
});
