// @vitest-environment jsdom
// One shape for the trays' rows and folds (#24596): a Needs you row that only waits or did not start folds like the
// others and keeps its actions in its opened row (S07); every fold in a tray is the shared one (S06); the To verify
// header keeps one way out, Accept all sits at the end of the list and the drawer picks its task from rows (S08);
// a Finished row's × shares the rows' end column (the owner's option A).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { type AssistantEntries, type NeedsYouItem, type RunningTask } from "../../lib/assistant-entries";
import { trayTaskRoots } from "../../lib/parked-task-roots";
import type { TodoStatus } from "../../lib/todos";
import { loadPages } from "../../lib/lazy-page";
import { applyLeadersEvent, resetDirectionNames } from "../../lib/direction-names";
import { writeVerifyDrawer } from "../../lib/labs";
import { getState, refreshTodos, reset } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import type { Session } from "../../lib/types";
import { AssistantTrayContents } from "../shell/overlays/AssistantTrayContents";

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
  return { needsYou: [], verify: [], running, runningRoots, shelved, parked: [], review: [], finished: [], ...rest };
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
    resetDirectionNames();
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
          count={waiting.length || entries.verify.length}
          openTodos={() => {}}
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

  it("shows a loading step in its parent's row until the owner decision arrives", async () => {
    const parent = needsTask(makeTodo({ id: "trip", title: "Plan trip" }), "working");
    const step = makeTodo({
      id: "date", title: "Choose a date", part_of: "trip",
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    });
    parent.steps = [needsTask(step, "needs_you")];
    await serveTodos([parent.todo, step]);
    await renderTray("needs", entriesWith({ needsYou: [parent] }), [parent]);
    const row = host.querySelector('[data-needs-row="task:trip"]');
    expect(row?.textContent).toContain(step.title);
    expect(row?.textContent).toContain(t("common.loading"));
  });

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

  it("tells a stopped unfinished task's wait and conclusion when opened (#26204)", async () => {
    const stopped = makeTodo({
      id: "stopped", title: "Review the archived path alias", origin: "conv-review",
      view: { phase: "needs_you", section: "needs_you", reason: "stopped_unfinished", rank: 0, line: { key: "stopped_unfinished", args: { text: "Waiting for the review report" } } },
      supervision: { supervisor: "conv-review", state: "accepted", reviews: [{ at, verdict: "accepted", reason: "Two blockers remain; the comment is published." }] },
    });
    await serveTodos([stopped]);
    const rows = [needsTask(stopped, "follow_up")];
    const open = new Set<string>();
    const toggle = (key: string) => { if (!open.delete(key)) open.add(key); void renderTray("needs", entriesWith({ needsYou: rows }), rows, open, toggle); };
    await renderTray("needs", entriesWith({ needsYou: rows }), rows, open, toggle);

    const folded = host.querySelector<HTMLButtonElement>('[data-needs-row="task:stopped"]')!;
    expect(folded.tagName).toBe("BUTTON");

    await act(async () => folded.click());
    await act(async () => { await import("./TaskDecision"); });
    const card = host.querySelector("[data-waiting-task=stopped]")!;
    expect(card.textContent).toContain("Waiting for the review report");
    expect(card.textContent).toContain("Two blockers remain; the comment is published.");
    expect(card.querySelector("[data-task-source]")?.getAttribute("data-task-source")).toBe("conv-review");
    expect(card.querySelector("[data-needs-open-entry]")).not.toBeNull();
  });

  it("uses the shared fold for Shelved and Not started, with a 44 px header (S06)", async () => {
    const shelved = makeTodo({ id: "old", title: "Stale work" });
    await serveTodos([shelved]);
    await renderTray("running", entriesWith({
      running: [],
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
    expect(picks.map((p) => p.querySelector(".truncate")?.textContent)).toEqual(["Check result 1", "Check result 2", "Check result 3"]);
    expect(picks.map((p) => p.textContent)).toEqual([1, 2, 3].map((n) => `Check result ${n}${t("assistant-tasks.review_user_check")}`));
    expect(picks[0].getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector("[data-verify-picker]")?.getAttribute("role")).toBe("radiogroup");
    const headerButtons = [...host.querySelectorAll("[data-tray-header] button")].map((b) => b.textContent?.trim());
    expect(headerButtons).toContain(t("assistant-tasks.verify_expand_panel"));
    expect(headerButtons).not.toContain(t("assistant-tasks.all_tasks"));

    // picking another task switches the drawer to it
    await act(async () => picks[1].click());
    expect(host.querySelector<HTMLButtonElement>("[data-verify-pick='task:v2']")?.getAttribute("aria-checked")).toBe("true");
  });

  it("keeps the server recheck notice free of claimed-result provenance styling", async () => {
    const recheck = makeTodo({
      id: "recheck",
      title: "Recheck delivery",
      supervision: {
        supervisor: "main",
        state: "user_check",
        acceptance_recheck: { reason: "delivery", requested_at: at, queued: true },
        progress: { kind: "done", text: "Agent says it is live", at },
        reviews: [{ verdict: "accepted", at, note: "Earlier result" }],
      },
    });
    await serveTodos([recheck]);
    await renderTray("verify", entriesWith({ verify: [needsTask(recheck, "done")] }));
    const row = host.querySelector<HTMLElement>('[data-needs-row="task:recheck"]')!;
    expect(row.textContent).toContain(t("assistant-brief.recheck_returned", { reason: t("assistant-brief.recheck_reason_delivery") }));
    expect(row.querySelector("[data-story-confidence]")).toBeNull();
  });

  it("keeps direction provenance and the pending-verification kicker in the verify drawer picker and header (#32441)", async () => {
    await act(async () => {
      applyLeadersEvent([{ id: "dir-release", name: "Release Pipeline" }]);
    });
    const verifyTodos = [
      makeTodo({
        id: "own", title: "Own check", origin: "main",
        supervision: { supervisor: "main", state: "user_check" as const, reviews: [{ verdict: "accepted" as const, at, note: "Round own" }] },
      }),
      makeTodo({
        id: "direction", title: "Direction check", origin: "dir-release",
        effective_direction_id: "dir-release", effective_direction_name: "Release Pipeline",
        supervision: { supervisor: "dir-release", state: "user_check" as const, reviews: [{ verdict: "accepted" as const, at, note: "Round direction" }] },
      }),
      makeTodo({
        id: "inherited", title: "Inherited check", origin: "main",
        effective_direction_id: "dir-release", effective_direction_name: "Release Pipeline",
        supervision: { supervisor: "main", state: "user_check" as const, reviews: [{ verdict: "accepted" as const, at, note: "Round inherited" }] },
      }),
    ];
    await serveTodos(verifyTodos);
    const verify: AssistantEntries["verify"] = verifyTodos.map((todo) => needsTask(todo, "done"));
    await renderTray("verify", entriesWith({ verify }));

    // the plain list labels the other direction's row and shows its pending-verification kicker
    expect(host.querySelector('[data-task-source="dir-release"]')).not.toBeNull();
    expect(host.textContent).toContain(t("assistant-tasks.review_user_check"));

    act(() => { writeVerifyDrawer(true); });
    await renderTray("verify", entriesWith({ verify }));
    const picks = [...host.querySelectorAll<HTMLButtonElement>("[data-verify-pick]")];
    expect(picks).toHaveLength(3);
    // this conversation's own task: no provenance badge
    expect(picks[0].querySelector("[data-task-source]")).toBeNull();
    expect(picks[0].querySelector("[data-needs-direction]")).toBeNull();
    expect(picks[0].textContent).toContain(t("assistant-tasks.review_user_check"));
    // the direction's task: the same source badge and trailing kicker as the list
    expect(picks[1].querySelector("[data-task-source]")?.getAttribute("data-task-source")).toBe("dir-release");
    expect(picks[1].querySelector("[data-task-source]")?.textContent).toBe(t("assistant-tasks.source_from", { name: "Release Pip…" }));
    expect(picks[1].textContent).toContain(t("assistant-tasks.review_user_check"));
    // an inherited direction with no other source conversation: the direction pill, as the list draws it
    expect(picks[2].querySelector("[data-needs-direction]")?.getAttribute("data-needs-direction")).toBe("dir-release");
    expect(picks[2].querySelector("[data-needs-direction]")?.textContent).toBe("Release Pip…");
    expect(picks[2].textContent).toContain(t("assistant-tasks.review_user_check"));

    // the drawer's own header keeps the direction badge when the selected task is drawn
    await act(async () => { picks[1].click(); await import("./VerifyDrawer"); });
    await expect.poll(() => host.querySelector("[data-verify-drawer-head]")).not.toBeNull();
    const head = host.querySelector("[data-verify-drawer-head]")!;
    expect(head.querySelector("h3")?.textContent).toBe("Direction check");
    expect(head.querySelector("[data-task-source]")?.getAttribute("data-task-source")).toBe("dir-release");
  });

  it("keeps an off-page task Agent's blocked state and live checklist in the In progress tray", async () => {
    const blockedAgent: Session = {
      machine_id: "mac",
      session_id: "s-offpage",
      title: "Off-page worker",
      cwd: "/work",
      state: "idle",
      status: "idle",
      waiting: true,
      work: { phase: "blocked", on: "agent", line: "Waiting on sibling worker" },
      plan: {
        done: 1,
        total: 2,
        current: "Run verification suite",
        items: [
          { text: "Prepare fixtures", status: "done" },
          { text: "Run verification suite", status: "in_progress" },
        ],
      },
    };
    const todo = makeTodo({
      id: "offpage",
      title: "Verify tray projection",
      origin: "main",
      agents: [{ machine_id: "mac", session_id: "s-offpage", linked_at: at }],
    });
    await serveTodos([todo]);
    Object.assign(getState(), {
      features: ["sessions_list"],
      sessionSummaries: [],
      agentSummaries: [],
      taskRows: { [JSON.stringify(["mac", "s-offpage"])]: blockedAgent },
    });
    const runningItem: RunningTask = {
      kind: "task",
      key: "task:offpage",
      card: { id: "task:offpage", todo_id: "offpage", at, updated_at: at, state: "working" },
      todo,
      status: "waiting",
      countsOpen: true,
    };
    await renderTray("running", entriesWith({ running: [runningItem] }));

    const row = host.querySelector<HTMLButtonElement>('[data-task-slot="task:offpage"]')!;
    expect(row).not.toBeNull();
    // Must stay in the active working list rather than falling into Queued, and expose its Agent checklist disclosure.
    expect(host.querySelector("[data-details-queued]")).toBeNull();
    expect(row.getAttribute("aria-expanded")).toBe("false");
    await act(async () => row.click());
    expect(row.getAttribute("aria-expanded")).toBe("true");
    expect(host.textContent).toContain("Prepare fixtures");
    expect(host.textContent).toContain("Run verification suite");
  });
});
