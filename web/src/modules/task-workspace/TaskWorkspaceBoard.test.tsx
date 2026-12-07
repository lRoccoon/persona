// @vitest-environment jsdom
// Multi-bucket Task Workspace board & detail context tests (#19908 P4-6).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { clearTaskCache, taskID, taskManagerID, type TaskDetailsResponse, type TaskSummary } from "../../features/tasks";
import { t } from "../../i18n";
import { credentialOwner } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { reset } from "../../lib/store";
import { RESIZE_STEP } from "../../ui/ResizeHandle";
import {
  resetTasksRailCollapsedForTest,
  TASKS_SPLIT_DEFAULT,
  TASKS_SPLIT_MAX,
  TASKS_SPLIT_MIN,
  TASKS_SPLIT_WIDTH_KEY,
} from "../../views/tasks/tasks-split-layout";
import { TasksBasicPage } from "../../views/tasks/TasksBasicPage";
import {
  clearWorkspaceCache,
  fetchWorkspaceBoard,
  fetchWorkspaceHistory,
  getCachedWorkspaceSnapshot,
  mergeWorkspaceHistoryItems,
} from "./api";
import { TaskWorkspaceBoard } from "./TaskWorkspaceBoard";
import { TaskDetailHeaderContext, type TaskDetailBoundRepository } from "../../views/tasks/TaskDetailHeaderContext";
import { TaskWorkspaceDetailContext } from "./TaskWorkspaceDetailContext";
import { KANBAN_NESTING_MODE_STORAGE_KEY } from "./TaskWorkspaceDirectionKanban";
import { WorkspaceScopeContext } from "./WorkspaceScopeContext";
import { buildSectionTaskTree } from "./workspace-tree";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function json(body: unknown, status = 200) {
  return Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

const flush = async () => {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function setInputValue(el: HTMLInputElement, value: string) {
  const desc = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!;
  desc.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

const SAMPLE_TASKS: TaskSummary[] = [
  {
    id: taskID("todo_release"),
    manager: taskManagerID("team-mgr"),
    title: "Prepare release" as never,
    phase: "needs_you",
    wait: { kind: "user", reason: "Approve release notes" as never },
    updated_at: "2026-12-01T10:00:00Z",
  },
  {
    id: taskID("todo_verify"),
    manager: taskManagerID("team-mgr"),
    title: "Verify release" as never,
    phase: "working",
    updated_at: "2026-12-01T11:00:00Z",
  },
  {
    id: taskID("todo_closed"),
    manager: taskManagerID("team-mgr"),
    title: "Shipped change" as never,
    phase: "done",
    updated_at: "2026-11-30T10:00:00Z",
  },
];

const FULL_BOARD = {
  status_groups: [
    {
      key: "needs_you",
      total_count: 1,
      visible_count: 1,
      entries: [
        {
          todo_id: "todo_release",
          child_summary: { total: 2, open: 1, needs_you: 0, working: 1, done: 1 },
        },
      ],
    },
    {
      key: "in_progress",
      total_count: 1,
      visible_count: 1,
      entries: [{ todo_id: "todo_verify", parent_title: "Prepare release", part_of: "todo_release" }],
    },
    {
      key: "done",
      total_count: 1,
      visible_count: 1,
      entries: [{ todo_id: "todo_closed" }],
    },
  ],
  direction_groups: [
    {
      direction_id: "dir_release",
      label: "Release",
      counts: { needs_you: 1, in_progress: 1, pending_review: 0, waiting: 0, done: 1, total: 3 },
      todo_ids: ["todo_release", "todo_verify", "todo_closed"],
    },
  ],
  project_groups: [
    {
      key: "dir_release::repo_web",
      direction_id: "dir_release",
      label: "Web App",
      repositories: [{ repo_id: "repo_web", label: "example/web" }],
      todo_ids: ["todo_release", "todo_closed"],
      counts: { total: 2, open: 1, needs_you: 1 },
    },
    {
      key: "dir_release::repo_api",
      direction_id: "dir_release",
      label: "API",
      repositories: [{ repo_id: "repo_api", label: "example/api" }],
      todo_ids: ["todo_verify"],
      counts: { total: 1, open: 1, needs_you: 0 },
    },
  ],
  pending_decisions: [
    {
      todo_id: "todo_release",
      ask_id: "ask_1",
      asked_at: "2026-12-01T10:00:00Z",
      ask: { verdict: "Ship now?", asked_at: "2026-12-01T10:00:00Z" },
    },
  ],
  sidebar_tree: [],
  counts: {
    needs_you: 1,
    can_wait: 0,
    in_progress: 1,
    pending_review: 0,
    waiting: 0,
    todo: 0,
    someday: 0,
    done: 1,
    cancelled: 0,
    open_total: 2,
  },
};

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  clearTaskCache();
  clearWorkspaceCache();
  resetTasksRailCollapsedForTest();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  clearTaskCache();
  clearWorkspaceCache();
  resetTasksRailCollapsedForTest();
  vi.unstubAllGlobals();
});

describe("TaskWorkspaceBoard", () => {
  it("requests include_open_children=true by default, renders v2 direction tree with indented parent/child expansion, bottom folded history, and filter popover", async () => {
    const boardRequests: { search: string; manager: string | null }[] = [];
    const catalogRequests: { method: string; search: string; manager: string | null }[] = [];
    const historyRepositories: (string | null)[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        const headers = new Headers(init?.headers);
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          boardRequests.push({ search: url.search, manager: headers.get(MANAGER_HEADER) });
          if (url.searchParams.get("stale") === "true") {
            return json({
              ...FULL_BOARD,
              status_groups: [FULL_BOARD.status_groups[0]],
              counts: { ...FULL_BOARD.counts, in_progress: 0, done: 0, open_total: 1 },
            });
          }
          if (url.searchParams.get("repository") === "repo_api") {
            return json({
              ...FULL_BOARD,
              status_groups: [FULL_BOARD.status_groups[1]],
              counts: { ...FULL_BOARD.counts, needs_you: 0, done: 0, open_total: 1 },
            });
          }
          return json(FULL_BOARD);
        }
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({ manager: "team-mgr", directions: [{ id: "dir_release", name: "Release" }] });
        }
        if (url.pathname === "/api/v1/assistant/repositories") {
          catalogRequests.push({ method: init?.method ?? "GET", search: url.search, manager: headers.get(MANAGER_HEADER) });
          return json({
            manager: "team-mgr",
            repositories: [
              { id: "repo_web", name: "example/web", provider_name: "GitHub" },
              { id: "repo_api", name: "example/api", provider_name: "GitHub" },
            ],
            catalog_revision: 1,
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") {
          return json({ conflicts: [] });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/history") {
          const repository = url.searchParams.get("repository");
          historyRepositories.push(repository);
          if (repository === "repo_api") return json({ items: [], total_count: 0 });
          return json({
            items: [
              {
                id: "todo_closed",
                title: "Shipped change",
                phase: "done",
                updated_at: "2026-11-30T10:00:00Z",
                direction_id: "dir_release",
                direction_label: "Release",
                part_of: "",
                parent_title: "",
              },
            ],
            total_count: 1,
          });
        }
        return json({});
      }),
    );

    const onSelectTask = vi.fn();
    const onSwitchToBasic = vi.fn();
    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={SAMPLE_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={onSelectTask}
          onSwitchToBasic={onSwitchToBasic}
          onRefresh={vi.fn()}
          detailPane={<div data-testid="detail-slot" />}
        />,
      ),
    );
    await flush();

    // 1. Default unfiltered board request carries include_open_children=true & X-Persona-Manager
    expect(boardRequests[0]).toEqual({ search: "?include_open_children=true", manager: "team-mgr" });

    // 2. Default grouping is "direction": renders Release direction with indented active child under parent
    const dirSection = host.querySelector('[data-testid="tw-direction-section"][data-direction-id="dir_release"]')!;
    expect(dirSection).not.toBeNull();
    expect(dirSection.querySelector('[data-testid="tw-direction-open-count"]')?.textContent).toBe("2");
    expect(dirSection.querySelector('[data-testid="tw-direction-done-count"]')?.textContent).toContain("1");
    expect(dirSection.querySelector('[data-testid="tw-tree-children"][data-parent-id="todo_release"]')).not.toBeNull();
    expect(
      dirSection.querySelector('[data-testid="tw-tree-children"][data-parent-id="todo_release"] [data-tw-task="todo_verify"]'),
    ).not.toBeNull();
    // Parent progress badge shows compact done/total (no dead "+N folded" pill)
    expect(dirSection.querySelector('[data-tw-task="todo_release"] [data-testid="tw-child-progress"]')?.textContent).toBe("1/2");

    // Collapsing & re-expanding parent subtasks in place without selecting the parent
    const parentToggle = dirSection.querySelector<HTMLButtonElement>('[data-testid="tw-parent-toggle"][data-parent-id="todo_release"]')!;
    expect(parentToggle.getAttribute("aria-expanded")).toBe("true");
    act(() => parentToggle.click());
    await flush();
    expect(parentToggle.getAttribute("aria-expanded")).toBe("false");
    expect(dirSection.querySelector('[data-tw-task="todo_verify"]')).toBeNull();
    expect(onSelectTask).not.toHaveBeenCalled();

    act(() => parentToggle.click());
    await flush();
    expect(dirSection.querySelector('[data-tw-task="todo_verify"]')).not.toBeNull();

    // Clicking an indented active subtask opens it in TaskDetailView
    act(() => host.querySelector<HTMLButtonElement>('[data-tw-task="todo_verify"] .tw-task-row-hit')!.click());
    expect(onSelectTask).toHaveBeenCalledWith("todo_verify", "team-mgr");

    // 3. Closed tasks are folded at the bottom by default; clicking ✓ Done N expands Completed fold
    expect(host.querySelector('[data-tw-task="todo_closed"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-done-fold"]')?.getAttribute("aria-expanded")).toBe("false");
    act(() => dirSection.querySelector<HTMLButtonElement>('[data-testid="tw-direction-done-count"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-done-fold"]')?.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector('[data-tw-task="todo_closed"]')).not.toBeNull();

    // 4. Compact filter popover handles multi-select repository checklist, stale, stale_hours, and reset
    expect(host.querySelector('[data-testid="tw-filter-popover"]')).toBeNull();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-filter-trigger"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-filter-popover"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-filter-repository-list"]')).not.toBeNull();

    const apiRepoCheckbox = host.querySelector<HTMLInputElement>(
      '[data-testid="tw-filter-repo-option"][data-repo-id="repo_api"] input[type="checkbox"]',
    )!;
    expect(catalogRequests).toEqual([{ method: "GET", search: "?include_references=true", manager: "team-mgr" }]);
    expect(getCachedWorkspaceSnapshot(credentialOwner(), "team-mgr")?.repositories?.map((repo) => repo.id)).toEqual([
      "repo_web", "repo_api",
    ]);
    act(() => apiRepoCheckbox.click());
    await flush();
    expect(boardRequests.at(-1)?.search).toBe("?repository=repo_api&include_open_children=true");
    expect(historyRepositories.at(-1)).toBe("repo_api");
    expect(host.querySelector('[data-tw-task="todo_closed"]')).toBeNull();
    expect(host.querySelector('[data-tw-task="todo_verify"]')).not.toBeNull();
    expect(host.querySelector('[data-tw-task="todo_release"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-active-repo-chip"][data-repo-id="repo_api"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-filter-active-count"]')?.textContent).toBe("1");

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-filter-stale"]')!.click());
    await flush();
    expect(boardRequests.at(-1)?.search).toBe("?repository=repo_api&include_open_children=true&stale=true&stale_hours=72");
    expect(host.querySelector('[data-testid="tw-filter-active-count"]')?.textContent).toBe("2");

    act(() => setInputValue(host.querySelector<HTMLInputElement>('[data-testid="tw-stale-hours"]')!, "24"));
    await flush();
    expect(boardRequests.at(-1)?.search).toBe("?repository=repo_api&include_open_children=true&stale=true&stale_hours=24");

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-filter-reset"]')!.click());
    await flush();
    expect(boardRequests.at(-1)?.search).toBe("?include_open_children=true");
    expect(host.querySelector('[data-testid="tw-active-filters"]')).toBeNull();
  });

  it("supports grouping switch (Direction / Status / Project), Uncategorized at bottom, search with ancestor context, zero-noise All workspace entry, and cancelled fold (P4-14c)", async () => {
    const RICH_TASKS: TaskSummary[] = [
      { id: taskID("t_parent"), manager: taskManagerID("team-mgr"), title: "Design System Audit" as never, phase: "working", updated_at: "2026-12-01T10:00:00Z" },
      { id: taskID("t_child"), manager: taskManagerID("team-mgr"), title: "Fix dark contrast tokens" as never, phase: "working", updated_at: "2026-12-01T11:00:00Z" },
      { id: taskID("t_uncat"), manager: taskManagerID("team-mgr"), title: "Triage miscellaneous note" as never, phase: "idle", updated_at: "2026-12-01T09:00:00Z" },
      { id: taskID("t_done"), manager: taskManagerID("team-mgr"), title: "Ship icon audit" as never, phase: "done", updated_at: "2026-11-29T10:00:00Z" },
      { id: taskID("t_cancel"), manager: taskManagerID("team-mgr"), title: "Legacy prototype" as never, phase: "cancelled", updated_at: "2026-11-28T10:00:00Z" },
    ];

    const ZERO_NOISE_BOARD = {
      status_groups: [
        {
          key: "in_progress",
          total_count: 2,
          visible_count: 2,
          entries: [
            { todo_id: "t_parent", child_summary: { total: 3, open: 1, needs_you: 0, working: 1, done: 2 } },
            { todo_id: "t_child", part_of: "t_parent", parent_title: "Design System Audit" },
          ],
        },
        { key: "todo", total_count: 1, visible_count: 1, entries: [{ todo_id: "t_uncat" }] },
        { key: "done", total_count: 2, visible_count: 1, entries: [{ todo_id: "t_done" }] },
        { key: "cancelled", total_count: 1, visible_count: 1, entries: [{ todo_id: "t_cancel" }] },
      ],
      direction_groups: [
        {
          direction_id: "",
          label: "",
          counts: { needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 1 },
          todo_ids: ["t_uncat"],
        },
        {
          direction_id: "dir_ui",
          label: "Design System",
          counts: { needs_you: 0, in_progress: 2, pending_review: 0, waiting: 0, done: 2, total: 5 },
          todo_ids: ["t_parent", "t_child", "t_done", "t_cancel"],
        },
      ],
      project_groups: [
        {
          key: "dir_ui::repo_web",
          direction_id: "dir_ui",
          label: "Web Client",
          repositories: [{ repo_id: "repo_web", label: "example/web" }],
          todo_ids: ["t_parent", "t_child"],
          counts: { total: 2, open: 2, needs_you: 0 },
        },
      ],
      pending_decisions: [],
      sidebar_tree: [],
      counts: {
        needs_you: 0,
        can_wait: 0,
        in_progress: 2,
        pending_review: 0,
        waiting: 0,
        todo: 1,
        someday: 0,
        done: 2,
        cancelled: 1,
        open_total: 3,
      },
    };

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(ZERO_NOISE_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({ directions: [{ id: "dir_ui", name: "Design System" }] });
        }
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") return json({ conflicts: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/history") {
          const status = url.searchParams.get("status") ?? "done";
          if (status === "cancelled") {
            return json({
              items: [
                {
                  id: "t_cancel",
                  title: "Legacy prototype",
                  phase: "cancelled",
                  updated_at: "2026-11-28T10:00:00Z",
                  direction_id: "dir_ui",
                  direction_label: "Design System",
                  part_of: "",
                  parent_title: "",
                },
              ],
              total_count: 1,
            });
          }
          return json({
            items: [
              {
                id: "t_done",
                title: "Ship icon audit",
                phase: "done",
                updated_at: "2026-11-29T10:00:00Z",
                direction_id: "dir_ui",
                direction_label: "Design System",
                part_of: "",
                parent_title: "",
              },
            ],
            total_count: 1,
          });
        }
        return json({});
      }),
    );

    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={RICH_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div data-testid="detail-slot" />}
        />,
      ),
    );
    await flush();

    // 1. Zero visual noise when decisions === 0 and conflicts === 0
    expect(host.querySelector('[data-testid="tw-all-decisions-badge"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-all-conflicts-badge"]')).toBeNull();

    // 2. Uncategorized direction is ALWAYS placed first (before named directions) to match Direction Kanban
    const dirSections = [...host.querySelectorAll('[data-testid="tw-direction-section"]')];
    expect(dirSections.map((el) => el.getAttribute("data-uncategorized"))).toEqual(["true", "false"]);

    // 3. Cancelled fold sits at the bottom and starts collapsed; expanding reveals cancelled task
    expect(host.querySelector('[data-tw-task="t_cancel"]')).toBeNull();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-cancelled-fold"]')!.click());
    await flush();
    expect(host.querySelector('[data-tw-task="t_cancel"]')).not.toBeNull();

    // 4. Search preserves parent ancestor when child matches
    const searchInput = host.querySelector<HTMLInputElement>('[data-testid="tw-toolbar"] input')!;
    act(() => setInputValue(searchInput, "contrast"));
    await flush();
    expect(host.querySelector('[data-tw-task="t_parent"]')).not.toBeNull();
    expect(host.querySelector('[data-tw-task="t_child"]')).not.toBeNull();
    expect(host.querySelector('[data-tw-task="t_uncat"]')).toBeNull();
    act(() => setInputValue(searchInput, ""));
    await flush();

    // 5. Switch grouping to Status -> open status buckets appear; closed stay in bottom history fold
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-grouping-trigger"]')!.click());
    await flush();
    const statusMenuItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')].find((el) =>
      el.textContent?.includes("Status") || el.textContent?.includes("状态"),
    )!;
    expect(statusMenuItem).not.toBeNull();
    act(() => statusMenuItem.click());
    await flush();
    expect(host.querySelector('[data-tw-bucket="in_progress"]')).not.toBeNull();
    expect(host.querySelector('[data-tw-bucket="todo"]')).not.toBeNull();
    expect(host.querySelector('[data-tw-bucket="done"]')).toBeNull();

    // 6. Switch grouping to Project -> project sections render with in-place parent/child tree
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-grouping-trigger"]')!.click());
    await flush();
    const projectMenuItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')].find((el) =>
      el.textContent?.includes("Project") || el.textContent?.includes("项目"),
    )!;
    act(() => projectMenuItem.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-project-section"][data-project-key="dir_ui::repo_web"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-tree-children"][data-parent-id="t_parent"]')).not.toBeNull();
  });

  it("allows fetchWorkspaceBoard to opt out of include_open_children and guards buildSectionTaskTree against cycles", async () => {
    const urls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        urls.push(new URL(input, "http://hub.example.com").search);
        return json(FULL_BOARD);
      }),
    );

    await fetchWorkspaceBoard({ manager: "team-mgr" });
    await fetchWorkspaceBoard({ manager: "team-mgr", includeOpenChildren: false });
    expect(urls).toEqual(["?include_open_children=true", ""]);

    // Cycle safety in buildSectionTaskTree: neither task disappears
    const tree = buildSectionTaskTree([
      {
        id: "a",
        bucket: "in_progress",
        isClosed: false,
        entry: { todo_id: "a" as never, part_of: "b" as never },
        title: "A",
        waitReason: "",
        hasPendingDecision: false,
        repos: [],
      },
      {
        id: "b",
        bucket: "in_progress",
        isClosed: false,
        entry: { todo_id: "b" as never, part_of: "a" as never },
        title: "B",
        waitReason: "",
        hasPendingDecision: false,
        repos: [],
      },
    ]);
    const collectedIds: string[] = [];
    const walk = (nodes: typeof tree) => {
      for (const n of nodes) {
        collectedIds.push(n.task.id);
        walk(n.children);
      }
    };
    walk(tree);
    expect(collectedIds.sort()).toEqual(["a", "b"]);
  });

  it("degrades gracefully on 404 (module unavailable) and 503 (manager offline) with flat-list fallback", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          return json({ error: "not found" }, 404);
        }
        return json({ error: "not found" }, 404);
      }),
    );

    const onSwitchToBasic = vi.fn();
    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={SAMPLE_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={onSwitchToBasic}
          onRefresh={vi.fn()}
          detailPane={<div />}
        />,
      ),
    );
    await flush();
    expect(host.querySelector('[data-testid="tw-unavailable"]')).not.toBeNull();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-unavailable"] button')!.click());
    expect(onSwitchToBasic).toHaveBeenCalledTimes(1);

    // 503 offline
    vi.stubGlobal(
      "fetch",
      vi.fn(() => json({ error: "offline", code: "assistant_offline" }, 503)),
    );
    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={SAMPLE_TASKS}
          canWrite
          narrow={false}
          refreshTick={1}
          onSelectTask={vi.fn()}
          onSwitchToBasic={onSwitchToBasic}
          onRefresh={vi.fn()}
          detailPane={<div />}
        />,
      ),
    );
    await flush();
    expect(host.querySelector('[data-testid="tw-error"]')).not.toBeNull();
  });
});

describe("TaskWorkspaceDetailContext", () => {
  it("reads bound repository metadata from Core and renders direction and hierarchy", async () => {
    const catalogReads = vi.fn();
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          return json({
            ...FULL_BOARD,
            project_groups: [{ ...FULL_BOARD.project_groups[1], repositories: [{ repo_id: "repo_api", label: "" }] }],
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({ manager: "team-mgr", directions: [{ id: "dir_release", name: "Release" }] });
        }
        if (url.pathname === "/api/v1/assistant/repositories") {
          catalogReads(url.searchParams.get("include_references"), new Headers(init?.headers).get(MANAGER_HEADER));
          return json({
            manager: "team-mgr",
            repositories: [
              {
                id: "repo_api",
                provider: "github",
                provider_name: "GitHub",
                instance_url: "https://github.com",
                path: "example/api",
                canonical_url: "https://github.com/example/api",
              },
            ],
            catalog_revision: 1,
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_verify") {
          return json({ task_id: "todo_verify", part_of: "todo_release", children: ["todo_sub_1"] });
        }
        return json({});
      }),
    );

    const detail: TaskDetailsResponse = {
      task: {
        id: taskID("todo_verify"),
        manager: taskManagerID("team-mgr"),
        title: "Verify release" as never,
        notes: "",
        phase: "working",
        created_at: "2026-12-01T08:00:00Z",
        updated_at: "2026-12-01T11:00:00Z",
        done_at: null,
        quiet: false,
        agents: [],
      },
      criteria: [],
      rounds: [],
      decisions: [],
      links: [
        {
          id: "lk_1",
          kind: "github_pr",
          external_ref: "example/api#42",
          role: "delivery",
          delivery_state: "open",
          label: "PR #42",
          url: "https://github.com/example/api/pull/42",
          created_at: "2026-12-01T09:00:00Z",
          updated_at: "2026-12-01T09:00:00Z",
        },
      ],
    };

    const onOpenTask = vi.fn();
    const publishedRepos: TaskDetailBoundRepository[][] = [];
    act(() =>
      root.render(
        <TaskDetailHeaderContext.Provider
          value={{
            setBreadcrumb: vi.fn(),
            setRepositories: (repos) => publishedRepos.push([...repos]),
          }}
        >
          <TaskWorkspaceDetailContext
            taskId="todo_verify"
            manager="team-mgr"
            detail={detail}
            canWrite
            onOpenTask={onOpenTask}
            onMutated={vi.fn()}
          />
        </TaskDetailHeaderContext.Provider>,
      ),
    );
    await flush();

    const card = host.querySelector('[data-testid="task-workspace-detail-context"]')!;
    expect(card).not.toBeNull();
    expect(card.getAttribute("data-workspace-detail-anchor")).toBe("p4-7");
    // Unified bottom Relations & Orchestration module defaults to active Hierarchy tab with no isolated repos row.
    expect(host.querySelector('[data-testid="tw-orch-btn-hierarchy"]')?.getAttribute("aria-selected")).toBe("true");
    expect(host.querySelector('[data-testid="tw-hierarchy-panel"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-detail-direction"]')?.textContent).toContain("Release");
    expect(host.querySelector('[data-testid="tw-detail-repos"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-detail-workspace-meta"]')).toBeNull();
    // Bound repositories are bridged to Tier 2 External Sources via TaskDetailHeaderContext.
    expect(catalogReads).toHaveBeenCalledExactlyOnceWith("true", "team-mgr");
    expect(publishedRepos.at(-1)).toEqual([
      { id: "repo_api", label: "example/api", providerName: "GitHub", url: "https://github.com/example/api" },
    ]);
    // Delivery links are owned exclusively by Core TaskDetailView's Links section (no duplicate row here).
    expect(host.querySelector('[data-testid="tw-detail-delivery"]')).toBeNull();

    // Clicking parent and child navigates via Core onOpenTask
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-detail-parent"] button')!.click());
    expect(onOpenTask).toHaveBeenCalledWith("todo_release", "team-mgr");

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-detail-children"] button')!.click());
    expect(onOpenTask).toHaveBeenCalledWith("todo_sub_1", "team-mgr");

    // Switching to Split / Merge / Trace tabs works seamlessly on the same tab strip
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-orch-btn-split"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-split-panel"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-hierarchy-panel"]')).toBeNull();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-orch-btn-merge"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-merge-panel"]')).not.toBeNull();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-orch-btn-hierarchy"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-hierarchy-panel"]')).not.toBeNull();
  });

  it("bridges repositories to Tier 2 without rendering isolated repo anchors in slot (P4-19c)", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          return json({
            ...FULL_BOARD,
            project_groups: [
              {
                key: "dir_release::mixed",
                direction_id: "dir_release",
                label: "Mixed Repos",
                repositories: [
                  { repo_id: "repo_bad_js", label: "bad/js" },
                  { repo_id: "repo_bad_userinfo", label: "bad/userinfo" },
                  { repo_id: "repo_ok", label: "example/safe" },
                ],
                todo_ids: ["todo_verify"],
                counts: { total: 1, open: 1, needs_you: 0 },
              },
            ],
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({ manager: "team-mgr", directions: [{ id: "dir_release", name: "Release" }] });
        }
        if (url.pathname === "/api/v1/assistant/repositories") {
          return json({
            manager: "team-mgr",
            repositories: [
              { id: "repo_bad_js", name: "bad/js", canonical_url: "javascript:alert(1)" },
              { id: "repo_bad_userinfo", name: "bad/userinfo", canonical_url: "https://user:pass@evil.example/repo" },
              { id: "repo_ok", name: "example/safe", canonical_url: " https://github.com/example/safe " },
            ],
            catalog_revision: 1,
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_verify") {
          return json({ task_id: "todo_verify", part_of: "", children: [] });
        }
        return json({});
      }),
    );

    const detail: TaskDetailsResponse = {
      task: {
        id: taskID("todo_verify"),
        manager: taskManagerID("team-mgr"),
        title: "Verify release" as never,
        notes: "",
        phase: "working",
        created_at: "2026-12-01T08:00:00Z",
        updated_at: "2026-12-01T11:00:00Z",
        done_at: null,
        quiet: false,
        agents: [],
      },
      criteria: [],
      rounds: [],
      decisions: [],
      links: [
        {
          id: "lk_bad_js",
          kind: "github_pr",
          external_ref: "bad#1",
          role: "delivery",
          label: "Bad JS PR",
          url: "javascript:alert(1)",
          created_at: "2026-12-01T09:00:00Z",
          updated_at: "2026-12-01T09:00:00Z",
        },
        {
          id: "lk_bad_rel",
          kind: "github_pr",
          external_ref: "bad#2",
          role: "delivery",
          label: "Single Slash PR",
          url: "https:/admin",
          created_at: "2026-12-01T09:00:00Z",
          updated_at: "2026-12-01T09:00:00Z",
        },
        {
          id: "lk_safe",
          kind: "github_pr",
          external_ref: "example/safe#42",
          role: "delivery",
          label: "Safe PR #42",
          url: " https://github.com/example/safe/pull/42 ",
          created_at: "2026-12-01T09:00:00Z",
          updated_at: "2026-12-01T09:00:00Z",
        },
      ],
    };

    const bridgedRepos: TaskDetailBoundRepository[][] = [];
    act(() =>
      root.render(
        <TaskDetailHeaderContext.Provider
          value={{
            setBreadcrumb: vi.fn(),
            setRepositories: (repos) => bridgedRepos.push([...repos]),
          }}
        >
          <TaskWorkspaceDetailContext
            taskId="todo_verify"
            manager="team-mgr"
            detail={detail}
            canWrite
            onOpenTask={vi.fn()}
            onMutated={vi.fn()}
          />
        </TaskDetailHeaderContext.Provider>,
      ),
    );
    await flush();

    expect(host.querySelector('[data-testid="tw-detail-repos"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-detail-delivery"]')).toBeNull();
    expect(host.querySelectorAll("a")).toHaveLength(0);
    expect(bridgedRepos.at(-1)?.map((r) => r.label)).toEqual(["bad/js", "bad/userinfo", "example/safe"]);
  });

  it("renders dual-mode right workspace canvas, moves 5 governance tabs out of left rail, and filters all tabs by direction scope (P4-14b)", async () => {
    const TWO_DIR_BOARD = {
      status_groups: [
        { key: "needs_you", total_count: 2, visible_count: 2, entries: [{ todo_id: "todo_rel_1" }, { todo_id: "todo_ui_1" }] },
        { key: "in_progress", total_count: 2, visible_count: 2, entries: [{ todo_id: "todo_rel_2" }, { todo_id: "todo_ui_2" }] },
      ],
      direction_groups: [
        {
          direction_id: "dir_release",
          label: "Release",
          counts: { needs_you: 1, in_progress: 1, pending_review: 0, waiting: 0, done: 0, total: 2 },
          todo_ids: ["todo_rel_1", "todo_rel_2"],
        },
        {
          direction_id: "dir_ui",
          label: "Design System",
          counts: { needs_you: 1, in_progress: 1, pending_review: 0, waiting: 0, done: 0, total: 2 },
          todo_ids: ["todo_ui_1", "todo_ui_2"],
        },
      ],
      project_groups: [],
      pending_decisions: [
        { todo_id: "todo_rel_1", ask_id: "a1", asked_at: "2026-12-01T10:00:00Z", ask: { verdict: "Ship release?", asked_at: "2026-12-01T10:00:00Z" } },
        { todo_id: "todo_ui_1", ask_id: "a2", asked_at: "2026-12-01T10:05:00Z", ask: { verdict: "Approve token?", asked_at: "2026-12-01T10:05:00Z" } },
      ],
      sidebar_tree: [],
      counts: { needs_you: 2, can_wait: 0, in_progress: 2, pending_review: 0, waiting: 0, todo: 0, someday: 0, done: 0, cancelled: 0, open_total: 4 },
    };

    const TWO_DIR_TASKS: TaskSummary[] = [
      { id: taskID("todo_rel_1"), manager: taskManagerID("team-mgr"), title: "Ship v1.4" as never, phase: "needs_you", updated_at: "2026-12-01T10:00:00Z" },
      { id: taskID("todo_rel_2"), manager: taskManagerID("team-mgr"), title: "Verify changelog" as never, phase: "working", updated_at: "2026-12-01T10:01:00Z" },
      { id: taskID("todo_ui_1"), manager: taskManagerID("team-mgr"), title: "Polish detail header" as never, phase: "needs_you", updated_at: "2026-12-01T10:02:00Z" },
      { id: taskID("todo_ui_2"), manager: taskManagerID("team-mgr"), title: "Audit dark contrast" as never, phase: "working", updated_at: "2026-12-01T10:03:00Z" },
    ];

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          const dir = url.searchParams.get("direction");
          if (dir === "dir_release") {
            return json({
              ...TWO_DIR_BOARD,
              status_groups: [
                { key: "needs_you", total_count: 1, visible_count: 1, entries: [{ todo_id: "todo_rel_1" }] },
                { key: "in_progress", total_count: 1, visible_count: 1, entries: [{ todo_id: "todo_rel_2" }] },
              ],
              pending_decisions: [TWO_DIR_BOARD.pending_decisions[0]],
              counts: { ...TWO_DIR_BOARD.counts, needs_you: 1, in_progress: 1, open_total: 2 },
            });
          }
          return json(TWO_DIR_BOARD);
        }
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({
            directions: [
              { id: "dir_release", name: "Release" },
              { id: "dir_ui", name: "Design System" },
            ],
          });
        }
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") {
          return json({
            conflicts: [
              { task_a: "todo_rel_1", task_b: "todo_rel_2", repo_key: "example/release", layer: "static", action: "serialize" },
              { task_a: "todo_ui_1", task_b: "todo_ui_2", repo_key: "example/ui", layer: "runtime", action: "serialize" },
            ],
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/decisions/groups") {
          return json({
            total_pending: 2,
            groups: [
              {
                key: "g1",
                cause_kind: "singleton",
                label: "Release",
                count: 1,
                items: [{ task_id: "todo_rel_1", ask_id: "a1", asked_at: "2026-12-01T10:00:00Z", ask: { verdict: "Ship release?", asked_at: "2026-12-01T10:00:00Z" } }],
              },
              {
                key: "g2",
                cause_kind: "singleton",
                label: "UI",
                count: 1,
                items: [{ task_id: "todo_ui_1", ask_id: "a2", asked_at: "2026-12-01T10:05:00Z", ask: { verdict: "Approve token?", asked_at: "2026-12-01T10:05:00Z" } }],
              },
            ],
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/mergetrain") {
          return json({
            repos: [
              {
                repo_key: "example/release",
                head: { todo_id: "todo_rel_1", pr_number: 101, state: "active", policy: "auto_merge", approved: true, position: 1, conflicts: false },
                queue: [],
              },
              {
                repo_key: "example/ui",
                head: { todo_id: "todo_ui_1", pr_number: 202, state: "queued", policy: "human_review_required", approved: false, position: 1, conflicts: false },
                queue: [],
              },
            ],
            by_todo: {},
          });
        }
        return json({});
      }),
    );

    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={TWO_DIR_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div data-testid="detail-slot">Detail view</div>}
        />,
      ),
    );
    await flush();

    // 1. Default (!selectedId): right pane renders Workspace Canvas (NOT detail placeholder); left pane has NO 5-tab cockpit bar
    const leftPane = host.querySelector(".tw-board-pane")!;
    const rightCanvas = host.querySelector('[data-testid="tw-workspace-canvas"]')!;
    expect(rightCanvas).not.toBeNull();
    expect(leftPane.querySelector('[data-testid="tw-cockpit-bar"]')).toBeNull();
    expect(rightCanvas.querySelector('[data-testid="tw-cockpit-bar"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="detail-slot"]')).toBeNull();
    // Global counts show 2 pending decisions and 2 write conflicts — AND light up restrained badges beside "All workspace"
    expect(host.querySelector('[data-testid="tw-tab-decisions"] [data-count-badge]')?.textContent).toBe("2");
    expect(host.querySelector('[data-testid="tw-tab-conflicts"] [data-count-badge]')?.textContent).toBe("2");
    expect(host.querySelector('[data-testid="tw-all-decisions-badge"]')?.textContent).toContain("2");
    expect(host.querySelector('[data-testid="tw-all-conflicts-badge"]')?.textContent).toContain("2");

    // 2. Click Direction row title "Release" -> canvas switches to direction scope and filters ALL tabs automatically,
    //    while keeping BOTH directions visible in the left direction tree!
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-scope-dir-dir_release"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-canvas-title"]')?.textContent).toBe("Release");
    expect(host.querySelector('[data-testid="tw-tab-decisions"] [data-count-badge]')?.textContent).toBe("1");
    expect(host.querySelector('[data-testid="tw-tab-conflicts"] [data-count-badge]')?.textContent).toBe("1");
    expect(host.querySelectorAll('[data-testid="tw-direction-section"]').length).toBe(2);

    // Direction chevron toggles folding independently without losing right canvas scope
    const dirToggle = host.querySelector<HTMLButtonElement>('[data-testid="tw-direction-toggle"][data-direction-id="dir_release"]')!;
    act(() => dirToggle.click());
    await flush();
    expect(dirToggle.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector('[data-testid="tw-canvas-title"]')?.textContent).toBe("Release");
    act(() => dirToggle.click());
    await flush();

    // Decisions tab shows only todo_rel_1
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-tab-decisions"]')!.click());
    await flush();
    expect([...host.querySelectorAll('[data-testid="tw-decision-item"]')].map((el) => el.getAttribute("data-task-id"))).toEqual([
      "todo_rel_1",
    ]);

    // Conflicts tab shows only example/release conflict
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-tab-conflicts"]')!.click());
    await flush();
    const conflictCards = host.querySelectorAll('[data-testid="tw-conflict-card"]');
    expect(conflictCards.length).toBe(1);
    expect(conflictCards[0]?.textContent).toContain("example/release");

    // Merge train tab shows only example/release PR #101
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-tab-mergetrain"]')!.click());
    await flush();
    expect(host.querySelectorAll('[data-testid="tw-mergetrain-repo"]').length).toBe(1);
    expect(host.textContent).toContain("PR #101");
    expect(host.textContent).not.toContain("PR #202");

    // 3. Selecting a specific task switches right pane to Specific Task Mode (detailPane)
    act(() =>
      root.render(
        <TaskWorkspaceBoard
          selectedId="todo_rel_1"
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={TWO_DIR_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div data-testid="detail-slot">Detail view</div>}
        />,
      ),
    );
    await flush();
    expect(host.querySelector('[data-testid="detail-slot"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-workspace-canvas"]')).toBeNull();
    // Clicking "All workspace" while viewing a task navigates cleanly back to /tasks
    history.replaceState(null, "", "/tasks/todo_rel_1");
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-scope-all"]')!.click());
    expect(location.pathname).toBe("/tasks");
  });

  it("consumes P4-14a hierarchy child_items & parent with zero N+1 hydration and obeys todos_v2 done-children collapse thresholds", async () => {
    const hydratedTaskFetches: string[] = [];
    const buildChildren = (openCount: number, doneCount: number): TaskSummary[] => {
      const items: TaskSummary[] = [];
      for (let i = 1; i <= openCount; i++) {
        items.push({
          id: taskID(`todo_open_${i}`),
          manager: taskManagerID("team-mgr"),
          title: `Active subtask ${i}` as never,
          phase: i === 1 ? "needs_you" : "working",
          updated_at: "2026-12-01T11:00:00Z",
        });
      }
      for (let i = 1; i <= doneCount; i++) {
        items.push({
          id: taskID(`todo_done_${i}`),
          manager: taskManagerID("team-mgr"),
          title: `Finished subtask ${i}` as never,
          phase: i % 5 === 0 ? "cancelled" : "done",
          updated_at: "2026-11-28T09:00:00Z",
        });
      }
      return items;
    };

    const cases: Record<string, { open: number; done: number }> = {
      todo_many: { open: 2, done: 75 },
      todo_done_3: { open: 0, done: 3 },
      todo_done_4: { open: 0, done: 4 },
      todo_mixed_small: { open: 1, done: 2 },
    };

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname.startsWith("/api/v1/tasks/")) {
          hydratedTaskFetches.push(url.pathname);
          return json({});
        }
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(FULL_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") return json({ directions: [] });
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        const match = /^\/api\/v1\/modules\/task-workspace\/hierarchy\/(.+)$/.exec(url.pathname);
        if (match) {
          const spec = cases[match[1]!];
          if (spec) {
            const items = buildChildren(spec.open, spec.done);
            return json({
              task_id: match[1],
              part_of: "todo_parent_1",
              parent: {
                id: "todo_parent_1",
                manager: "team-mgr",
                title: "Parent Epic",
                phase: "working",
                updated_at: "2026-12-01T08:00:00Z",
              },
              children: items.map((c) => c.id),
              child_items: items,
            });
          }
        }
        return json({});
      }),
    );

    const makeDetail = (id: string): TaskDetailsResponse => ({
      task: {
        id: taskID(id),
        manager: taskManagerID("team-mgr"),
        title: `Task ${id}` as never,
        notes: "",
        phase: "working",
        created_at: "2026-12-01T08:00:00Z",
        updated_at: "2026-12-01T11:00:00Z",
        done_at: null,
        quiet: false,
        agents: [],
      },
      criteria: [],
      rounds: [],
      decisions: [],
      links: [],
    });

    // Case 1: 2 open + 75 done -> renders 2 open rows, folds 75 done behind toggle, ZERO N+1 task fetches!
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_many"
          manager="team-mgr"
          detail={makeDetail("todo_many")}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();

    expect(hydratedTaskFetches).toEqual([]);
    expect(host.querySelector('[data-testid="tw-detail-parent"]')?.textContent).toContain("Parent Epic");
    expect(host.querySelectorAll('[data-testid="tw-detail-subtask-row"][data-terminal="false"]').length).toBe(2);
    expect(host.querySelector('[data-testid="tw-detail-children-done-list"]')).toBeNull();
    const doneToggle = host.querySelector<HTMLButtonElement>('[data-testid="tw-detail-children-done-toggle"]')!;
    expect(doneToggle).not.toBeNull();
    expect(doneToggle.getAttribute("aria-expanded")).toBe("false");
    expect(doneToggle.textContent).toContain("75");

    // Clicking toggle expands all 75 completed rows without any N+1 fetch
    act(() => doneToggle.click());
    await flush();
    expect(host.querySelectorAll('[data-testid="tw-detail-subtask-row"][data-terminal="true"]').length).toBe(75);
    expect(hydratedTaskFetches).toEqual([]);

    // Case 2: 0 open + 3 done -> expanded by default (todos_v2 rule: open === 0 && done <= 3)
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_done_3"
          manager="team-mgr"
          detail={makeDetail("todo_done_3")}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();
    expect(host.querySelector('[data-testid="tw-detail-children-done-toggle"]')?.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelectorAll('[data-testid="tw-detail-subtask-row"][data-terminal="true"]').length).toBe(3);

    // Case 3: 0 open + 4 done -> collapsed by default (done > 3)
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_done_4"
          manager="team-mgr"
          detail={makeDetail("todo_done_4")}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();
    expect(host.querySelector('[data-testid="tw-detail-children-done-toggle"]')?.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector('[data-testid="tw-detail-children-done-list"]')).toBeNull();

    // Case 4: 1 open + 2 done -> done collapsed by default (open > 0)
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_mixed_small"
          manager="team-mgr"
          detail={makeDetail("todo_mixed_small")}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();
    expect(host.querySelectorAll('[data-testid="tw-detail-subtask-row"][data-terminal="false"]').length).toBe(1);
    expect(host.querySelector('[data-testid="tw-detail-children-done-toggle"]')?.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector('[data-testid="tw-detail-children-done-list"]')).toBeNull();
    expect(hydratedTaskFetches).toEqual([]);
  });

  it("renders Global Workspace Direction Kanban with cross-column direction drag/rollback, inline column quick-create, slide-over quick-peek drawer, and hides board in single-direction scope (P4-14d)", async () => {
    let failNextReorganize = false;
    const reorganizeCalls: { ids: string[]; direction_id?: string }[] = [];
    const createCalls: { title: string }[] = [];
    let nextNewId = 1;

    const KANBAN_TASKS: TaskSummary[] = [
      { id: taskID("todo_a1"), manager: taskManagerID("team-mgr"), title: "Ship release checklist" as never, phase: "needs_you", updated_at: "2026-12-01T10:00:00Z" },
      { id: taskID("todo_b1"), manager: taskManagerID("team-mgr"), title: "Audit focus rings" as never, phase: "working", updated_at: "2026-12-01T10:05:00Z" },
      { id: taskID("todo_u1"), manager: taskManagerID("team-mgr"), title: "Triage loose task" as never, phase: "idle", updated_at: "2026-12-01T09:00:00Z" },
    ];

    const KANBAN_BOARD = {
      status_groups: [
        { key: "needs_you", total_count: 1, visible_count: 1, entries: [{ todo_id: "todo_a1", child_summary: { total: 2, open: 1, needs_you: 0, working: 1, done: 1 } }] },
        { key: "in_progress", total_count: 1, visible_count: 1, entries: [{ todo_id: "todo_b1" }] },
        { key: "todo", total_count: 1, visible_count: 1, entries: [{ todo_id: "todo_u1" }] },
      ],
      direction_groups: [
        {
          direction_id: "dir_release",
          label: "Release",
          counts: { needs_you: 1, in_progress: 0, pending_review: 0, waiting: 0, done: 3, total: 4 },
          todo_ids: ["todo_a1"],
        },
        {
          direction_id: "dir_ui",
          label: "Design System",
          counts: { needs_you: 0, in_progress: 1, pending_review: 0, waiting: 0, done: 1, total: 2 },
          todo_ids: ["todo_b1"],
        },
        {
          direction_id: "",
          label: "",
          counts: { needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 1 },
          todo_ids: ["todo_u1"],
        },
      ],
      project_groups: [],
      pending_decisions: [],
      sidebar_tree: [],
      counts: { needs_you: 1, can_wait: 0, in_progress: 1, pending_review: 0, waiting: 0, todo: 1, someday: 0, done: 4, cancelled: 0, open_total: 3 },
    };

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        const method = init?.method ?? "GET";
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(KANBAN_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({
            directions: [
              { id: "dir_release", name: "Release" },
              { id: "dir_ui", name: "Design System" },
            ],
          });
        }
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") return json({ conflicts: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/reorganize" && method === "POST") {
          const body = JSON.parse(String(init?.body ?? "{}")) as { ids: string[]; direction_id?: string };
          reorganizeCalls.push(body);
          if (failNextReorganize) {
            failNextReorganize = false;
            return json({ error: "reorganize failed" }, 500);
          }
          return json({ updated: body.ids.map((id) => ({ id, title: id, part_of: "", direction_id: body.direction_id ?? "" })) });
        }
        if (url.pathname === "/api/v1/tasks" && method === "POST") {
          const body = JSON.parse(String(init?.body ?? "{}")) as { title: string };
          createCalls.push(body);
          const id = `todo_new_${nextNewId++}`;
          return json({
            task: {
              id,
              manager: "team-mgr",
              title: body.title,
              notes: "",
              created_at: "2026-12-01T12:00:00Z",
              updated_at: "2026-12-01T12:00:00Z",
              quiet: false,
            },
          });
        }
        if (url.pathname === "/api/v1/tasks/todo_a1") {
          return json({
            task: {
              id: "todo_a1",
              manager: "team-mgr",
              title: "Ship release checklist",
              notes: "Check release notes",
              phase: "needs_you",
              created_at: "2026-12-01T08:00:00Z",
              updated_at: "2026-12-01T10:00:00Z",
              done_at: null,
              quiet: false,
              agents: [],
            },
            criteria: [],
            rounds: [],
            decisions: [],
            links: [],
          });
        }
        if (url.pathname === "/api/v1/tasks/todo_a1/timeline") {
          return json({ id: "todo_a1", manager: "team-mgr", events: [] });
        }
        if (url.pathname.startsWith("/api/v1/modules/task-workspace/hierarchy/")) {
          return json({ task_id: "todo_a1", part_of: "", children: [], child_items: [] });
        }
        return json({});
      }),
    );

    const onSelectTask = vi.fn();
    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={KANBAN_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={onSelectTask}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div data-testid="detail-slot" />}
        />,
      ),
    );
    await flush();

    // 1. Default global overview is Summary; switch to Direction board with one click
    expect(host.querySelector('[data-testid="tw-overview-mode-switch"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-direction-kanban"]')).toBeNull();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-overview-mode-board"]')!.click());
    await flush();

    // 2. Renders Uncategorized pinned first, followed by named Direction columns
    const cols = [...host.querySelectorAll<HTMLElement>('[data-testid="tw-kanban-column"]')];
    expect(cols.map((c) => c.getAttribute("data-direction-id"))).toEqual(["", "dir_release", "dir_ui"]);
    expect(cols[0]?.querySelector('[data-testid="tw-kanban-card"][data-task-id="todo_u1"]')).not.toBeNull();
    expect(cols[1]?.querySelector('[data-testid="tw-kanban-col-done-count"]')?.textContent).toContain("3");
    expect(cols[1]?.querySelector('[data-testid="tw-kanban-card"][data-task-id="todo_a1"]')).not.toBeNull();

    // 3. Cross-column drag into Uncategorized calls reorganizeWorkspaceTasks with direction_id: ""
    const cardA1 = cols[1]!.querySelector<HTMLElement>('[data-testid="tw-kanban-card"][data-task-id="todo_a1"]')!;
    const uncatCol = cols[0]!;
    const dtData: Record<string, string> = {};
    const dt = {
      setData: (type: string, val: string) => { dtData[type] = val; },
      getData: (type: string) => dtData[type] ?? "",
      effectAllowed: "move",
      dropEffect: "move",
    };
    act(() => {
      const startEvt = new Event("dragstart", { bubbles: true, cancelable: true });
      Object.defineProperty(startEvt, "dataTransfer", { value: dt });
      cardA1.dispatchEvent(startEvt);
    });
    act(() => {
      const overEvt = new Event("dragover", { bubbles: true, cancelable: true });
      Object.defineProperty(overEvt, "dataTransfer", { value: dt });
      uncatCol.dispatchEvent(overEvt);
    });
    act(() => {
      const dropEvt = new Event("drop", { bubbles: true, cancelable: true });
      Object.defineProperty(dropEvt, "dataTransfer", { value: dt });
      uncatCol.dispatchEvent(dropEvt);
    });
    await flush();
    expect(reorganizeCalls[0]).toEqual({ ids: ["todo_a1"], direction_id: "" });

    // 4. Failed drag move automatically rolls back card to original column
    failNextReorganize = true;
    const cardB1 = host.querySelector<HTMLElement>('[data-testid="tw-kanban-card"][data-task-id="todo_b1"]')!;
    const releaseCol = host.querySelector<HTMLElement>('[data-testid="tw-kanban-column"][data-direction-id="dir_release"]')!;
    act(() => {
      const startEvt = new Event("dragstart", { bubbles: true, cancelable: true });
      Object.defineProperty(startEvt, "dataTransfer", { value: dt });
      cardB1.dispatchEvent(startEvt);
    });
    act(() => {
      const dropEvt = new Event("drop", { bubbles: true, cancelable: true });
      Object.defineProperty(dropEvt, "dataTransfer", { value: dt });
      releaseCol.dispatchEvent(dropEvt);
    });
    await flush();
    expect(reorganizeCalls[1]).toEqual({ ids: ["todo_b1"], direction_id: "dir_release" });
    expect(
      host.querySelector('[data-testid="tw-kanban-column"][data-direction-id="dir_ui"] [data-task-id="todo_b1"]'),
    ).not.toBeNull();

    // 5. Column-footer inline quick-create in named direction calls createTask + reorganizeWorkspaceTasks
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-add-btn-dir_ui"]')!.click());
    await flush();
    const colInput = host.querySelector<HTMLInputElement>('[data-testid="tw-kanban-quick-input-dir_ui"]')!;
    act(() => setInputValue(colInput, "Polish card spacing"));
    act(() => colInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })));
    await flush();
    expect(createCalls).toEqual([{ title: "Polish card spacing" }]);
    expect(reorganizeCalls[2]).toEqual({ ids: ["todo_new_1"], direction_id: "dir_ui" });
    expect(colInput.value).toBe("");

    // 6. Clicking a card opens right-side Quick-Peek Drawer; Esc closes it cleanly
    act(() =>
      host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-card"][data-task-id="todo_a1"] .tw-kanban-card-hit')!.click(),
    );
    await flush();
    const drawer = host.querySelector('[data-testid="tw-kanban-drawer"]');
    expect(drawer).not.toBeNull();
    expect(drawer?.getAttribute("data-task-id")).toBe("todo_a1");
    expect(drawer?.textContent).toContain("Ship release checklist");

    act(() => document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })));
    await flush();
    expect(host.querySelector('[data-testid="tw-kanban-drawer"]')).toBeNull();

    // 7. Opening drawer and clicking "Open full view" calls onSelectTask
    act(() =>
      host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-card"][data-task-id="todo_a1"] .tw-kanban-card-hit')!.click(),
    );
    await flush();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-drawer-expand"]')!.click());
    await flush();
    expect(onSelectTask).toHaveBeenCalledWith("todo_a1", "team-mgr");
    expect(host.querySelector('[data-testid="tw-kanban-drawer"]')).toBeNull();

    // 8. Entering single-direction workspace hides mode switch and multi-column board (keeps calm summary)
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-scope-dir-dir_release"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-overview-mode-switch"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-direction-kanban"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-overview-panel"]')).not.toBeNull();
  });

  it("supports inline + Add subtask rapid Enter creation calling createTask + setWorkspaceTaskParent (P4-14d)", async () => {
    const createdTitles: string[] = [];
    const parentLinks: { childId: string; partOf: string }[] = [];
    let seq = 1;
    const childItems: TaskSummary[] = [
      {
        id: taskID("todo_existing_sub"),
        manager: taskManagerID("team-mgr"),
        title: "Existing subtask" as never,
        phase: "working",
        updated_at: "2026-12-01T10:00:00Z",
      },
    ];

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        const method = init?.method ?? "GET";
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(FULL_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") return json({ directions: [] });
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/tasks" && method === "POST") {
          const body = JSON.parse(String(init?.body ?? "{}")) as { title: string };
          createdTitles.push(body.title);
          const id = `todo_sub_new_${seq++}`;
          return json({
            task: {
              id,
              manager: "team-mgr",
              title: body.title,
              notes: "",
              created_at: "2026-12-01T12:00:00Z",
              updated_at: "2026-12-01T12:00:00Z",
              quiet: false,
            },
          });
        }
        const hierPut = /^\/api\/v1\/modules\/task-workspace\/hierarchy\/(.+)$/.exec(url.pathname);
        if (hierPut && method === "PUT") {
          const body = JSON.parse(String(init?.body ?? "{}")) as { part_of: string };
          const cid = hierPut[1]!;
          parentLinks.push({ childId: cid, partOf: body.part_of });
          childItems.push({
            id: taskID(cid),
            manager: taskManagerID("team-mgr"),
            title: (createdTitles.at(-1) ?? cid) as never,
            phase: "idle",
            updated_at: "2026-12-01T12:00:00Z",
          });
          return json({ task_id: cid, part_of: body.part_of });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_parent_epic") {
          return json({
            task_id: "todo_parent_epic",
            part_of: "",
            children: childItems.map((c) => c.id),
            child_items: childItems,
          });
        }
        return json({});
      }),
    );

    const detail: TaskDetailsResponse = {
      task: {
        id: taskID("todo_parent_epic"),
        manager: taskManagerID("team-mgr"),
        title: "Parent Epic" as never,
        notes: "",
        phase: "working",
        created_at: "2026-12-01T08:00:00Z",
        updated_at: "2026-12-01T11:00:00Z",
        done_at: null,
        quiet: false,
        agents: [],
      },
      criteria: [],
      rounds: [],
      decisions: [],
      links: [],
    };

    const onMutated = vi.fn();
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_parent_epic"
          manager="team-mgr"
          detail={detail}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={onMutated}
        />,
      ),
    );
    await flush();

    // Open inline quick-add input
    const trigger = host.querySelector<HTMLButtonElement>('[data-testid="tw-subtask-quick-add-trigger"]')!;
    expect(trigger).not.toBeNull();
    act(() => trigger.click());
    await flush();

    const input = host.querySelector<HTMLInputElement>('[data-testid="tw-subtask-quick-add-input"]')!;
    expect(input).not.toBeNull();

    // Rapidly create 2 subtasks with consecutive Enter presses
    act(() => setInputValue(input, "Write unit tests"));
    act(() => input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })));
    await flush();

    act(() => setInputValue(input, "Capture dark screenshots"));
    act(() => input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })));
    await flush();

    expect(createdTitles).toEqual(["Write unit tests", "Capture dark screenshots"]);
    expect(parentLinks).toEqual([
      { childId: "todo_sub_new_1", partOf: "todo_parent_epic" },
      { childId: "todo_sub_new_2", partOf: "todo_parent_epic" },
    ]);
    expect(host.textContent).toContain("Write unit tests");
    expect(host.textContent).toContain("Capture dark screenshots");
    expect(onMutated).toHaveBeenCalledTimes(2);

    // Escape collapses the inline input back to trigger button
    act(() => input.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })));
    await flush();
    expect(host.querySelector('[data-testid="tw-subtask-quick-add-input"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-subtask-quick-add-trigger"]')).not.toBeNull();
  });

  it("converges parent/child cards in Kanban, hides empty directions behind a toggle while keeping move menus complete, collapses left rail, deduplicates desktop header actions, and reconciles can_wait attention counts (P4-16b)", async () => {
    const reorganizeCalls: { ids: string[]; direction_id?: string; include_children?: boolean }[] = [];

    const P4_16B_TASKS: TaskSummary[] = [
      { id: taskID("p_1"), manager: taskManagerID("team-mgr"), title: "Epic layout polish" as never, phase: "working", updated_at: "2026-12-01T10:00:00Z" },
      { id: taskID("c_1"), manager: taskManagerID("team-mgr"), title: "Align 56px headers" as never, phase: "needs_you", updated_at: "2026-12-01T10:01:00Z" },
      { id: taskID("c_2"), manager: taskManagerID("team-mgr"), title: "Compact kanban width" as never, phase: "working", updated_at: "2026-12-01T10:02:00Z" },
      { id: taskID("c_3"), manager: taskManagerID("team-mgr"), title: "Edge scroll fades" as never, phase: "idle", updated_at: "2026-12-01T10:03:00Z" },
      { id: taskID("c_4"), manager: taskManagerID("team-mgr"), title: "Remove duplicate links" as never, phase: "idle", updated_at: "2026-12-01T10:04:00Z" },
      { id: taskID("u_1"), manager: taskManagerID("team-mgr"), title: "Inbound triage item" as never, phase: "idle", updated_at: "2026-12-01T09:00:00Z" },
    ];

    const P4_16B_BOARD = {
      status_groups: [
        {
          key: "in_progress",
          total_count: 2,
          visible_count: 2,
          entries: [
            { todo_id: "p_1", child_summary: { total: 5, open: 4, needs_you: 1, working: 1, done: 1 } },
            { todo_id: "c_2", part_of: "p_1", parent_title: "Epic layout polish" },
          ],
        },
        {
          key: "can_wait",
          total_count: 1,
          visible_count: 1,
          entries: [{ todo_id: "c_1", part_of: "p_1", parent_title: "Epic layout polish" }],
        },
        {
          key: "todo",
          total_count: 3,
          visible_count: 3,
          entries: [
            { todo_id: "c_3", part_of: "p_1", parent_title: "Epic layout polish" },
            { todo_id: "c_4", part_of: "p_1", parent_title: "Epic layout polish" },
            { todo_id: "u_1" },
          ],
        },
      ],
      direction_groups: [
        {
          direction_id: "dir_polish",
          label: "Polish",
          counts: { needs_you: 0, in_progress: 2, pending_review: 0, waiting: 0, done: 1, total: 6 },
          todo_ids: ["p_1", "c_1", "c_2", "c_3", "c_4"],
        },
        {
          direction_id: "dir_empty_a",
          label: "Backlog A",
          counts: { needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, done: 2, total: 2 },
          todo_ids: [],
        },
        {
          direction_id: "dir_empty_b",
          label: "Backlog B",
          counts: { needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 0 },
          todo_ids: [],
        },
        {
          direction_id: "",
          label: "",
          counts: { needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 1 },
          todo_ids: ["u_1"],
        },
      ],
      project_groups: [],
      pending_decisions: [
        { todo_id: "c_1", ask_id: "ask_cw", asked_at: "2026-12-01T10:01:00Z", ask: { verdict: "Confirm padding?", asked_at: "2026-12-01T10:01:00Z" } },
      ],
      sidebar_tree: [],
      counts: {
        needs_you: 0,
        can_wait: 1,
        in_progress: 2,
        pending_review: 0,
        waiting: 0,
        todo: 3,
        someday: 0,
        done: 3,
        cancelled: 0,
        open_total: 6,
      },
    };

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        const method = init?.method ?? "GET";
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(P4_16B_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({
            directions: [
              { id: "dir_polish", name: "Polish" },
              { id: "dir_empty_a", name: "Backlog A" },
              { id: "dir_empty_b", name: "Backlog B" },
            ],
          });
        }
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") return json({ conflicts: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/reorganize" && method === "POST") {
          const body = JSON.parse(String(init?.body ?? "{}")) as { ids: string[]; direction_id?: string; include_children?: boolean };
          reorganizeCalls.push(body);
          return json({ updated: body.ids.map((id) => ({ id, title: id, part_of: "", direction_id: body.direction_id ?? "" })) });
        }
        if (url.pathname === "/api/v1/tasks/c_1") {
          return json({
            task: {
              id: "c_1",
              manager: "team-mgr",
              title: "Align 56px headers",
              notes: "",
              phase: "needs_you",
              created_at: "2026-12-01T08:00:00Z",
              updated_at: "2026-12-01T10:01:00Z",
              done_at: null,
              quiet: false,
              agents: [],
            },
            criteria: [],
            rounds: [],
            decisions: [],
            links: [],
          });
        }
        if (url.pathname === "/api/v1/tasks/c_1/timeline") return json({ id: "c_1", manager: "team-mgr", events: [] });
        if (url.pathname.startsWith("/api/v1/modules/task-workspace/hierarchy/")) {
          return json({ task_id: "c_1", part_of: "p_1", children: [], child_items: [] });
        }
        return json({});
      }),
    );

    const onNewTask = vi.fn();
    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={P4_16B_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          onNewTask={onNewTask}
          detailPane={<div data-testid="detail-slot" />}
        />,
      ),
    );
    await flush();

    // 1. Left header has NO truncated two-line subtitle, and desktop right canvas has NO duplicate Refresh / + New task buttons
    expect(host.querySelector('[data-testid="tw-counts-summary"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-workspace-canvas"] [data-testid="tw-canvas-narrow-actions"]')).toBeNull();
    expect(host.querySelectorAll('header.tw-header [data-testid="tasks-view-switcher"]').length).toBe(1);

    // 2. Overview metric reconciles can_wait + pending_decisions (shows 1 instead of contradicting with 0)
    expect(host.querySelector('[data-testid="tw-metric-needs-you"]')?.textContent).toContain("1");

    // 3. Switch to Direction Kanban, then toggle to grouped-by-parent mode to inspect parent-card convergence
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-overview-mode-board"]')!.click());
    await flush();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-nesting-toggle"]')!.click());
    await flush();

    // Empty directions (Backlog A & Backlog B) are hidden by default; only Uncategorized + Polish are shown
    let cols = [...host.querySelectorAll<HTMLElement>('[data-testid="tw-kanban-column"]')];
    expect(cols.map((c) => c.getAttribute("data-direction-id"))).toEqual(["", "dir_polish"]);

    // Column footer copy distinguishes Uncategorized vs named direction
    expect(cols[0]!.querySelector('[data-testid="tw-kanban-add-btn-__uncategorized__"]')?.textContent).toContain(
      t("task-workspace.kanban_quick_add"),
    );
    expect(cols[1]!.querySelector('[data-testid="tw-kanban-add-btn-dir_polish"]')?.textContent).toContain(
      t("task-workspace.kanban_add_to_direction"),
    );

    // 4. Parent/child convergence: Polish renders 1 top-level parent card (not 5 flat cards), active count = 5,
    //    3 inline active subtasks shown + "+1 more" button, clicking a subtask opens the Quick-Peek Drawer directly.
    const polishCol = cols[1]!;
    expect(polishCol.querySelector('[data-testid="tw-kanban-col-active-count"]')?.textContent).toBe("5");
    expect(polishCol.querySelectorAll('[data-testid="tw-kanban-card"]').length).toBe(1);
    expect(polishCol.querySelector('[data-testid="tw-kanban-card"]')?.getAttribute("data-task-id")).toBe("p_1");
    expect(polishCol.querySelector('[data-testid="tw-kanban-child-progress"]')?.textContent).toBe("1/5");
    expect(polishCol.querySelectorAll('[data-testid="tw-kanban-subtask-row"]').length).toBe(3);

    const moreBtn = polishCol.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-subtask-more"]')!;
    expect(moreBtn).not.toBeNull();
    act(() => moreBtn.click());
    await flush();
    expect(polishCol.querySelectorAll('[data-testid="tw-kanban-subtask-row"]').length).toBe(4);

    // Clicking an inline subtask row opens the right-hand Quick-Peek Drawer directly to that subtask
    const subRow = polishCol.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-subtask-row"][data-task-id="c_1"]')!;
    expect(subRow.getAttribute("draggable")).toBe("false");
    act(() => subRow.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-kanban-drawer"]')?.getAttribute("data-task-id")).toBe("c_1");
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-drawer-close"]')!.click());
    await flush();

    // 5. Card move menu STILL lists all directions (including hidden empty Backlog A & Backlog B)
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-move-btn-p_1"]')!.click());
    await flush();
    const menuItems = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')];
    expect(menuItems.map((el) => el.textContent?.trim())).toEqual([
      t("task-workspace.uncategorized_direction"),
      "Polish",
      "Backlog A",
      "Backlog B",
    ]);
    // Moving a parent card with converged children sends include_children: true
    const backlogItem = menuItems.find((el) => el.textContent?.includes("Backlog A"))!;
    act(() => backlogItem.click());
    await flush();
    expect(reorganizeCalls[0]).toEqual({ ids: ["p_1"], direction_id: "dir_empty_a", include_children: true });

    // 6. Toggle empty directions visible -> reveals all columns
    const emptyToggle = host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-toggle-empty"]')!;
    expect(emptyToggle).not.toBeNull();
    expect(emptyToggle.getAttribute("aria-pressed")).toBe("false");
    act(() => emptyToggle.click());
    await flush();
    expect(emptyToggle.getAttribute("aria-pressed")).toBe("true");
    cols = [...host.querySelectorAll<HTMLElement>('[data-testid="tw-kanban-column"]')];
    expect(cols.map((c) => c.getAttribute("data-direction-id"))).toEqual(["", "dir_polish", "dir_empty_a", "dir_empty_b"]);

    // 7. Collapse and expand left rail for full-width Kanban view
    const railToggle = host.querySelector<HTMLButtonElement>('[data-testid="tw-toggle-rail"]')!;
    expect(railToggle).not.toBeNull();
    const boardPane = host.querySelector<HTMLElement>(".tw-board-pane")!;
    expect(boardPane.getAttribute("data-collapsed")).toBe("false");
    expect(boardPane.hasAttribute("inert")).toBe(false);
    expect(boardPane.getAttribute("aria-hidden")).toBeNull();
    act(() => railToggle.click());
    await flush();
    expect(boardPane.getAttribute("data-collapsed")).toBe("true");
    expect(boardPane.hasAttribute("inert")).toBe(true);
    expect(boardPane.getAttribute("aria-hidden")).toBe("true");
    expect(host.querySelector('[data-testid="tw-workspace-canvas"]')?.getAttribute("data-rail-collapsed")).toBe("true");
    act(() => railToggle.click());
    await flush();
    expect(boardPane.getAttribute("data-collapsed")).toBe("false");
    expect(boardPane.hasAttribute("inert")).toBe(false);
    expect(boardPane.getAttribute("aria-hidden")).toBeNull();
  });

  it("moves cross-column descendants optimistically on include_children reorganize and rolls back on failure", async () => {
    const reorganizeCalls: Array<{ ids: string[]; direction_id?: string; include_children?: boolean }> = [];
    let failNextReorganize = false;
    let boardCalls = 0;

    const CROSS_COL_TASKS: TaskSummary[] = [
      { id: taskID("p_1"), manager: taskManagerID("team-mgr"), title: "Parent epic" as never, phase: "working", updated_at: "2026-12-01T10:00:00Z" },
      { id: taskID("c_same"), manager: taskManagerID("team-mgr"), title: "Same-column child" as never, phase: "working", updated_at: "2026-12-01T10:01:00Z" },
      { id: taskID("c_cross"), manager: taskManagerID("team-mgr"), title: "Cross-column child" as never, phase: "working", updated_at: "2026-12-01T10:02:00Z" },
      { id: taskID("g_cross"), manager: taskManagerID("team-mgr"), title: "Grandchild in other column" as never, phase: "working", updated_at: "2026-12-01T10:03:00Z" },
    ];

    const CROSS_COL_BOARD = {
      status_groups: [
        {
          key: "in_progress",
          total_count: 4,
          visible_count: 4,
          entries: [
            { todo_id: "p_1", child_summary: { total: 3, open: 3, needs_you: 0, working: 3, done: 0 } },
            { todo_id: "c_same", part_of: "p_1", parent_title: "Parent epic" },
            { todo_id: "c_cross", part_of: "p_1", parent_title: "Parent epic" },
            { todo_id: "g_cross", part_of: "c_cross", parent_title: "Cross-column child" },
          ],
        },
      ],
      direction_groups: [
        {
          direction_id: "dir_source",
          label: "Source",
          counts: { needs_you: 0, in_progress: 2, pending_review: 0, waiting: 0, done: 0, total: 2 },
          todo_ids: ["p_1", "c_same"],
        },
        {
          direction_id: "dir_other",
          label: "Other",
          counts: { needs_you: 0, in_progress: 2, pending_review: 0, waiting: 0, done: 0, total: 2 },
          todo_ids: ["c_cross", "g_cross"],
        },
        {
          direction_id: "dir_target",
          label: "Target",
          counts: { needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 0 },
          todo_ids: [],
        },
      ],
      project_groups: [],
      pending_decisions: [],
      sidebar_tree: [],
      counts: {
        needs_you: 0,
        can_wait: 0,
        in_progress: 4,
        pending_review: 0,
        waiting: 0,
        todo: 0,
        someday: 0,
        done: 0,
        cancelled: 0,
        open_total: 4,
      },
    };

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        const method = init?.method ?? "GET";
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          boardCalls += 1;
          // Simulate a refresh failure after the initial board load so optimistic state must remain consistent.
          if (boardCalls > 1) {
            return Promise.resolve(new Response(JSON.stringify({ error: "refresh unavailable" }), { status: 503 }));
          }
          return json(CROSS_COL_BOARD);
        }
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({
            directions: [
              { id: "dir_source", name: "Source" },
              { id: "dir_other", name: "Other" },
              { id: "dir_target", name: "Target" },
            ],
          });
        }
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") return json({ conflicts: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/reorganize" && method === "POST") {
          const body = JSON.parse(String(init?.body ?? "{}")) as { ids: string[]; direction_id?: string; include_children?: boolean };
          reorganizeCalls.push(body);
          if (failNextReorganize) {
            return Promise.resolve(new Response(JSON.stringify({ error: "move failed" }), { status: 500 }));
          }
          return json({
            updated: ["p_1", "c_same", "c_cross", "g_cross"].map((id) => ({
              id,
              title: id,
              part_of: "",
              direction_id: body.direction_id ?? "",
            })),
          });
        }
        return json({});
      }),
    );

    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={CROSS_COL_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div data-testid="detail-slot" />}
        />,
      ),
    );
    await flush();

    // Open Direction Kanban tab and switch to grouped-by-parent mode to move parent card p_1 directly
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-overview-mode-board"]')!.click());
    await flush();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-nesting-toggle"]')!.click());
    await flush();

    // Initially Source (p_1 + c_same) and Other (c_cross + g_cross) are both visible.
    let cols = [...host.querySelectorAll<HTMLElement>('[data-testid="tw-kanban-column"]')];
    expect(cols.map((c) => c.getAttribute("data-direction-id"))).toEqual(["dir_source", "dir_other"]);

    // Move p_1 to Target: sends include_children: true and optimistically moves cross-column c_cross & g_cross too.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-move-btn-p_1"]')!.click());
    await flush();
    const targetItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')].find((el) =>
      el.textContent?.includes("Target"),
    )!;
    act(() => targetItem.click());
    await flush();

    expect(reorganizeCalls[0]).toEqual({ ids: ["p_1"], direction_id: "dir_target", include_children: true });
    // Even though the post-move board refresh failed (503), Source and Other are empty/hidden and Target holds all 4 tasks.
    cols = [...host.querySelectorAll<HTMLElement>('[data-testid="tw-kanban-column"]')];
    expect(cols.map((c) => c.getAttribute("data-direction-id"))).toEqual(["dir_target"]);
    const targetCol = cols[0]!;
    expect(targetCol.querySelector('[data-testid="tw-kanban-col-active-count"]')?.textContent).toBe("4");
    expect(
      [...targetCol.querySelectorAll<HTMLElement>('[data-testid="tw-kanban-subtask-row"]')].map((el) =>
        el.getAttribute("data-task-id"),
      ),
    ).toEqual(["c_same", "c_cross", "g_cross"]);

    // Failing move back to Source rolls back all 4 tasks cleanly to Target.
    failNextReorganize = true;
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-move-btn-p_1"]')!.click());
    await flush();
    const sourceItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')].find((el) =>
      el.textContent?.includes("Source"),
    )!;
    act(() => sourceItem.click());
    await flush();

    cols = [...host.querySelectorAll<HTMLElement>('[data-testid="tw-kanban-column"]')];
    expect(cols.map((c) => c.getAttribute("data-direction-id"))).toEqual(["dir_target"]);
    expect(cols[0]!.querySelector('[data-testid="tw-kanban-col-active-count"]')?.textContent).toBe("4");
  });

  it("serializes repeated repository query parameters in fetchWorkspaceBoard and preserves the unfiltered snapshot cache (P4-16c)", async () => {
    const requests: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        requests.push(url.search);
        const repos = url.searchParams.getAll("repository");
        if (repos.length > 0) {
          return json({
            ...FULL_BOARD,
            status_groups: [FULL_BOARD.status_groups[1]],
            counts: { ...FULL_BOARD.counts, needs_you: 0, done: 0, open_total: 1 },
          });
        }
        return json(FULL_BOARD);
      }),
    );

    const owner = credentialOwner();
    await fetchWorkspaceBoard({ manager: "team-mgr", owner });
    expect(requests[0]).toBe("?include_open_children=true");
    expect(getCachedWorkspaceSnapshot(owner, "team-mgr")?.board?.counts.open_total).toBe(2);

    // Multi-repo query trims blanks, deduplicates across repositories + legacy repository, and preserves order.
    await fetchWorkspaceBoard({
      manager: "team-mgr",
      owner,
      direction: "dir_release",
      repositories: [" repo_web ", "", "repo_api", "repo_web"],
      repository: "repo_api",
      stale: true,
      staleHours: 48,
    });
    expect(requests[1]).toBe(
      "?direction=dir_release&repository=repo_web&repository=repo_api&include_open_children=true&stale=true&stale_hours=48",
    );

    // Single legacy repository option stays backward-compatible.
    await fetchWorkspaceBoard({
      manager: "team-mgr",
      owner,
      repository: "repo_api",
      includeOpenChildren: false,
    });
    expect(requests[2]).toBe("?repository=repo_api");

    // Filtered queries never overwrite the cached default unfiltered snapshot.
    expect(getCachedWorkspaceSnapshot(owner, "team-mgr")?.board?.counts.open_total).toBe(2);
  });

  it("supports multi-select repository checklist, inline search (>5 repos), single-chip removal, clear-all, and direction/stale coordination (P4-16c)", async () => {
    const REPOS = [
      { id: "repo_alpha", name: "example-org/persona", count: 2 },
      { id: "repo_beta", name: "example-org/hub-service", count: 1 },
      { id: "repo_gamma", name: "example-org/mobile-app", count: 1 },
      { id: "repo_delta", name: "example-org/docs-site", count: 0 },
      { id: "repo_eps", name: "example-org/cli-tools", count: 0 },
      { id: "repo_zeta", name: "example-org/design-tokens", count: 0 },
    ];

    const MULTI_TASKS: TaskSummary[] = [
      { id: taskID("t_alpha"), manager: taskManagerID("team-mgr"), title: "Persona multi-repo filter" as never, phase: "needs_you", updated_at: "2026-12-01T10:00:00Z" },
      { id: taskID("t_beta"), manager: taskManagerID("team-mgr"), title: "Hub query union" as never, phase: "working", updated_at: "2026-12-01T11:00:00Z" },
      { id: taskID("t_gamma"), manager: taskManagerID("team-mgr"), title: "Mobile board parity" as never, phase: "working", updated_at: "2026-12-01T12:00:00Z" },
    ];

    const makeBoard = (repos: string[], stale: boolean) => {
      const want = new Set(repos);
      const keep = (repoId: string, taskId: string) => {
        if (stale && taskId === "t_gamma") return false;
        return want.size === 0 || want.has(repoId);
      };
      const entriesNeeds = keep("repo_alpha", "t_alpha") ? [{ todo_id: "t_alpha" }] : [];
      const entriesWork = [
        ...(keep("repo_beta", "t_beta") ? [{ todo_id: "t_beta" }] : []),
        ...(keep("repo_gamma", "t_gamma") ? [{ todo_id: "t_gamma" }] : []),
      ];
      const d1Ids = [
        ...(entriesNeeds.length ? ["t_alpha"] : []),
        ...(entriesWork.some((e) => e.todo_id === "t_beta") ? ["t_beta"] : []),
      ];
      const d2Ids = entriesWork.some((e) => e.todo_id === "t_gamma") ? ["t_gamma"] : [];

      return {
        status_groups: [
          { key: "needs_you", total_count: entriesNeeds.length, visible_count: entriesNeeds.length, entries: entriesNeeds },
          { key: "in_progress", total_count: entriesWork.length, visible_count: entriesWork.length, entries: entriesWork },
        ],
        direction_groups: [
          {
            direction_id: "dir_core",
            label: "Core Platform",
            counts: { needs_you: entriesNeeds.length, in_progress: d1Ids.length - entriesNeeds.length, pending_review: 0, waiting: 0, done: 0, total: d1Ids.length },
            todo_ids: d1Ids,
          },
          {
            direction_id: "dir_mobile",
            label: "Mobile",
            counts: { needs_you: 0, in_progress: d2Ids.length, pending_review: 0, waiting: 0, done: 0, total: d2Ids.length },
            todo_ids: d2Ids,
          },
        ],
        project_groups: [
          {
            key: "dir_core::repo_alpha",
            direction_id: "dir_core",
            label: "Persona",
            repositories: [{ repo_id: "repo_alpha", label: "example-org/persona" }],
            todo_ids: entriesNeeds.length ? ["t_alpha"] : [],
            counts: { total: entriesNeeds.length ? 2 : 0, open: entriesNeeds.length, needs_you: entriesNeeds.length },
          },
          {
            key: "dir_core::repo_beta",
            direction_id: "dir_core",
            label: "Hub",
            repositories: [{ repo_id: "repo_beta", label: "example-org/hub-service" }],
            todo_ids: entriesWork.some((e) => e.todo_id === "t_beta") ? ["t_beta"] : [],
            counts: { total: entriesWork.some((e) => e.todo_id === "t_beta") ? 1 : 0, open: 1, needs_you: 0 },
          },
          {
            key: "dir_mobile::repo_gamma",
            direction_id: "dir_mobile",
            label: "Mobile",
            repositories: [{ repo_id: "repo_gamma", label: "example-org/mobile-app" }],
            todo_ids: entriesWork.some((e) => e.todo_id === "t_gamma") ? ["t_gamma"] : [],
            counts: { total: entriesWork.some((e) => e.todo_id === "t_gamma") ? 1 : 0, open: 1, needs_you: 0 },
          },
        ],
        pending_decisions: [],
        sidebar_tree: [],
        counts: {
          needs_you: entriesNeeds.length,
          can_wait: 0,
          in_progress: entriesWork.length,
          pending_review: 0,
          waiting: 0,
          todo: 0,
          someday: 0,
          done: 0,
          cancelled: 0,
          open_total: entriesNeeds.length + entriesWork.length,
        },
      };
    };

    const boardUrls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          boardUrls.push(url.search);
          return json(makeBoard(url.searchParams.getAll("repository"), url.searchParams.get("stale") === "true"));
        }
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({
            directions: [
              { id: "dir_core", name: "Core Platform" },
              { id: "dir_mobile", name: "Mobile" },
            ],
          });
        }
        if (url.pathname === "/api/v1/assistant/repositories") {
          return json({
            repositories: REPOS.map((r) => ({ id: r.id, name: r.name, provider_name: "GitHub" })),
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") return json({ conflicts: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/history") {
          const status = url.searchParams.get("status") ?? "done";
          if (status === "cancelled") {
            return json({
              items: [
                {
                  id: "t_cancel",
                  title: "Legacy prototype",
                  phase: "cancelled",
                  updated_at: "2026-11-28T10:00:00Z",
                  direction_id: "dir_ui",
                  direction_label: "Design System",
                  part_of: "",
                  parent_title: "",
                },
              ],
              total_count: 1,
            });
          }
          return json({
            items: [
              {
                id: "t_done",
                title: "Ship icon audit",
                phase: "done",
                updated_at: "2026-11-29T10:00:00Z",
                direction_id: "dir_ui",
                direction_label: "Design System",
                part_of: "",
                parent_title: "",
              },
            ],
            total_count: 1,
          });
        }
        return json({});
      }),
    );

    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={MULTI_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div data-testid="detail-slot" />}
        />,
      ),
    );
    await flush();

    // Switch right pane to Direction Kanban so we can verify multi-repo filtering syncs both panes.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-overview-mode-board"]')!.click());
    await flush();
    expect(host.querySelectorAll('[data-testid="tw-kanban-column"]')).toHaveLength(2);

    // Open filter popover: >5 repos automatically shows compact repository search input.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-filter-trigger"]')!.click());
    await flush();
    // the shared SearchField, named by its placeholder
    const popover = host.querySelector<HTMLElement>('[data-testid="tw-filter-popover"]')!;
    const repoSearch = popover.querySelector<HTMLInputElement>(`input[aria-label="${t("task-workspace.filter_repository_search")}"]`)!;
    expect(repoSearch).not.toBeNull();
    expect(host.querySelectorAll('[data-testid="tw-filter-repo-option"]')).toHaveLength(6);

    // Search narrows the checklist and handles no-match cleanly.
    act(() => setInputValue(repoSearch, "hub-service"));
    await flush();
    expect(host.querySelectorAll('[data-testid="tw-filter-repo-option"]')).toHaveLength(1);
    expect(host.querySelector('[data-testid="tw-filter-repo-option"]')?.getAttribute("data-repo-id")).toBe("repo_beta");

    act(() => setInputValue(repoSearch, "nonexistent-repo"));
    await flush();
    expect(host.querySelector('[data-testid="tw-filter-repo-no-match"]')).not.toBeNull();

    // Clear search and select two repositories via checkboxes.
    act(() => popover.querySelector<HTMLButtonElement>(`button[aria-label="${t("ui-searchfield.clear")}"]`)!.click());
    await flush();
    expect(host.querySelectorAll('[data-testid="tw-filter-repo-option"]')).toHaveLength(6);

    // The popover sits under the toolbar row, outside the funnel's own box (#24360): a press inside it is still inside.
    expect(host.querySelector('[data-testid="tw-filter-trigger"]')!.parentElement!.contains(popover)).toBe(false);
    act(() => popover.querySelector('[data-testid="tw-filter-repo-option"]')!.dispatchEvent(new MouseEvent("mousedown", { bubbles: true })));
    await flush();
    expect(host.querySelector('[data-testid="tw-filter-popover"]')).not.toBeNull();
    // a press anywhere else puts it away; the funnel opens it again
    act(() => document.body.dispatchEvent(new MouseEvent("mousedown", { bubbles: true })));
    await flush();
    expect(host.querySelector('[data-testid="tw-filter-popover"]')).toBeNull();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-filter-trigger"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-filter-popover"]')).not.toBeNull();

    const checkRepo = (id: string) =>
      host.querySelector<HTMLInputElement>(`[data-testid="tw-filter-repo-option"][data-repo-id="${id}"] input[type="checkbox"]`)!;

    act(() => checkRepo("repo_alpha").click());
    await flush();
    expect(boardUrls.at(-1)).toBe("?repository=repo_alpha&include_open_children=true");

    act(() => checkRepo("repo_beta").click());
    await flush();
    expect(boardUrls.at(-1)).toBe("?repository=repo_alpha&repository=repo_beta&include_open_children=true");

    // Funnel badge shows 2 active filters; popover header shows selected count + inline Clear.
    expect(host.querySelector('[data-testid="tw-filter-active-count"]')?.textContent).toBe("2");
    expect(host.querySelector('[data-testid="tw-filter-repo-count"]')?.textContent).toContain("2");
    expect(host.querySelector('[data-testid="tw-filter-repo-clear"]')).not.toBeNull();

    // Right-hand Direction Kanban synced to multi-repo union (only Core Platform has active tasks; Mobile hidden).
    const kanbanCols = [...host.querySelectorAll<HTMLElement>('[data-testid="tw-kanban-column"]')];
    expect(kanbanCols.map((c) => c.getAttribute("data-direction-id"))).toEqual(["dir_core"]);
    expect(host.querySelector('[data-tw-task="t_alpha"]')).not.toBeNull();
    expect(host.querySelector('[data-tw-task="t_beta"]')).not.toBeNull();
    expect(host.querySelector('[data-tw-task="t_gamma"]')).toBeNull();

    // Active chips display each repo cleanly with "Clear all" button when >= 2 active filters.
    const repoChips = [...host.querySelectorAll<HTMLButtonElement>('[data-testid="tw-active-repo-chip"]')];
    expect(repoChips.map((el) => el.getAttribute("data-repo-id"))).toEqual(["repo_alpha", "repo_beta"]);
    expect(repoChips[0]!.textContent).toContain("example-org/persona");
    expect(repoChips[1]!.textContent).toContain("example-org/hub-service");
    expect(host.querySelector('[data-testid="tw-active-filters-clear-all"]')).not.toBeNull();

    // Combine with stale filter, then inline-clear only repositories -> stale stays active.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-filter-stale"]')!.click());
    await flush();
    expect(boardUrls.at(-1)).toBe(
      "?repository=repo_alpha&repository=repo_beta&include_open_children=true&stale=true&stale_hours=72",
    );
    expect(host.querySelector('[data-testid="tw-filter-active-count"]')?.textContent).toBe("3");

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-filter-repo-clear"]')!.click());
    await flush();
    expect(boardUrls.at(-1)).toBe("?include_open_children=true&stale=true&stale_hours=72");
    expect(host.querySelectorAll('[data-testid="tw-active-repo-chip"]')).toHaveLength(0);
    expect(host.querySelector('[data-testid="tw-active-stale-chip"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-filter-active-count"]')?.textContent).toBe("1");

    // Re-select two repos, close popover with Escape, remove one chip directly via its X button.
    act(() => checkRepo("repo_alpha").click());
    await flush();
    act(() => checkRepo("repo_gamma").click());
    await flush();
    expect(boardUrls.at(-1)).toBe(
      "?repository=repo_alpha&repository=repo_gamma&include_open_children=true&stale=true&stale_hours=72",
    );

    act(() => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-filter-popover"]')).toBeNull();

    act(() =>
      host.querySelector<HTMLButtonElement>('[data-testid="tw-active-repo-chip"][data-repo-id="repo_alpha"]')!.click(),
    );
    await flush();
    expect(boardUrls.at(-1)).toBe("?repository=repo_gamma&include_open_children=true&stale=true&stale_hours=72");
    expect(
      [...host.querySelectorAll<HTMLElement>('[data-testid="tw-active-repo-chip"]')].map((el) =>
        el.getAttribute("data-repo-id"),
      ),
    ).toEqual(["repo_gamma"]);

    // Click "Clear all" in the active chips bar -> resets both repo and stale filters.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-active-filters-clear-all"]')!.click());
    await flush();
    expect(boardUrls.at(-1)).toBe("?include_open_children=true");
    expect(host.querySelector('[data-testid="tw-active-filters"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-filter-active-count"]')).toBeNull();

    // Selecting a direction scope while multi-repo filtering preserves the direction workspace view cleanly.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-scope-dir-dir_core"]')!.click());
    await flush();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-filter-trigger"]')!.click());
    await flush();
    act(() => checkRepo("repo_alpha").click());
    await flush();
    act(() => checkRepo("repo_beta").click());
    await flush();
    expect(boardUrls.at(-1)).toBe("?repository=repo_alpha&repository=repo_beta&include_open_children=true");
    expect(host.querySelector('[data-testid="tw-scope-dir-dir_core"]')?.getAttribute("data-active")).toBe("true");
  });

  it("prioritizes clickable Direction at top of detail context, deduplicates matching or synthetic project labels, and shows distinct KB project only when explicitly bound (P4-18b)", async () => {
    const openWorkspaceScope = vi.fn();

    const makeDetail = (id: string): TaskDetailsResponse => ({
      task: {
        id: taskID(id),
        manager: taskManagerID("team-mgr"),
        title: "Structured detail context task" as never,
        notes: "",
        phase: "working",
        created_at: "2026-12-01T08:00:00Z",
        updated_at: "2026-12-01T11:00:00Z",
        done_at: null,
        quiet: false,
        agents: [],
      },
      criteria: [],
      rounds: [],
      decisions: [],
      links: [],
    });

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          return json({
            ...FULL_BOARD,
            status_groups: [
              {
                key: "in_progress",
                total_count: 3,
                visible_count: 3,
                entries: [
                  { todo_id: "todo_same_name" },
                  { todo_id: "todo_no_explicit_project" },
                  { todo_id: "todo_distinct_kb" },
                ],
              },
            ],
            direction_groups: [
              {
                direction_id: "dir_tasks_arch",
                label: "Tasks Architecture Evolution",
                counts: { needs_you: 0, in_progress: 3, pending_review: 0, waiting: 0, done: 0, total: 3 },
                todo_ids: ["todo_same_name", "todo_no_explicit_project", "todo_distinct_kb"],
              },
            ],
            project_groups: [
              {
                key: "dir_tasks_arch::same",
                direction_id: "dir_tasks_arch",
                project: "tasks-arch",
                label: "  tasks architecture evolution  ",
                repositories: [{ repo_id: "repo_main", label: "nwverse/persona" }],
                todo_ids: ["todo_same_name"],
                counts: { total: 1, open: 1, needs_you: 0 },
              },
              {
                key: "dir_tasks_arch::synthetic_repo_group",
                direction_id: "dir_tasks_arch",
                label: "Synthetic Repo Group",
                repositories: [{ repo_id: "repo_main", label: "nwverse/persona" }],
                todo_ids: ["todo_no_explicit_project"],
                counts: { total: 1, open: 1, needs_you: 0 },
              },
              {
                key: "dir_tasks_arch::kb_design",
                direction_id: "dir_tasks_arch",
                project: "design-system",
                label: "Design System Knowledge",
                repositories: [{ repo_id: "repo_main", label: "nwverse/persona" }],
                todo_ids: ["todo_distinct_kb"],
                counts: { total: 1, open: 1, needs_you: 0 },
              },
            ],
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({
            manager: "team-mgr",
            directions: [{ id: "dir_tasks_arch", name: "Tasks Architecture Evolution" }],
          });
        }
        if (url.pathname === "/api/v1/assistant/repositories") {
          return json({
            manager: "team-mgr",
            repositories: [{ id: "repo_main", name: "nwverse/persona", provider_name: "GitHub", canonical_url: "https://github.com/nwverse/persona" }],
            catalog_revision: 1,
          });
        }
        if (url.pathname.startsWith("/api/v1/modules/task-workspace/hierarchy/")) {
          const id = url.pathname.split("/").pop()!;
          return json({
            task_id: id,
            part_of: "",
            children: ["todo_child_1"],
            child_items: [
              {
                id: "todo_child_1",
                manager: "team-mgr",
                title: "Subtask item",
                phase: "working",
                updated_at: "2026-12-01T10:00:00Z",
              },
            ],
          });
        }
        return json({});
      }),
    );

    // Case 1: Same project label as direction (case/whitespace insensitive) -> deduplicates project row;
    // Direction row is clickable and positioned BEFORE subtasks.
    act(() =>
      root.render(
        <WorkspaceScopeContext.Provider value={{ activeDirectionId: "", openWorkspaceScope }}>
          <TaskWorkspaceDetailContext
            taskId="todo_same_name"
            manager="team-mgr"
            detail={makeDetail("todo_same_name")}
            canWrite
            onOpenTask={vi.fn()}
            onMutated={vi.fn()}
          />
        </WorkspaceScopeContext.Provider>,
      ),
    );
    await flush();

    // Unified bottom Hierarchy tab shows clickable Direction above subtasks without redundant workspace-meta box.
    expect(host.querySelector('[data-testid="tw-detail-workspace-meta"]')).toBeNull();
    const hierarchyPanel = host.querySelector<HTMLElement>('[data-testid="tw-hierarchy-panel"]')!;
    const childrenSection = host.querySelector<HTMLElement>('[data-testid="tw-detail-children"]')!;
    expect(hierarchyPanel).not.toBeNull();
    expect(childrenSection).not.toBeNull();

    const dirRow = host.querySelector<HTMLElement>('[data-testid="tw-detail-direction"]')!;
    expect(dirRow).not.toBeNull();
    expect(Boolean(dirRow.compareDocumentPosition(childrenSection) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
    expect(dirRow.textContent).toContain("Tasks Architecture Evolution");
    expect(host.querySelector('[data-testid="tw-detail-project"]')).toBeNull();

    const dirBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-detail-direction-btn"]')!;
    expect(dirBtn).not.toBeNull();
    act(() => dirBtn.click());
    expect(openWorkspaceScope).toHaveBeenCalledWith("dir_tasks_arch");

    // Case 2: Synthetic project_group without explicit `pg.project` -> does NOT render project row.
    act(() =>
      root.render(
        <WorkspaceScopeContext.Provider value={{ activeDirectionId: "", openWorkspaceScope }}>
          <TaskWorkspaceDetailContext
            taskId="todo_no_explicit_project"
            manager="team-mgr"
            detail={makeDetail("todo_no_explicit_project")}
            canWrite
            onOpenTask={vi.fn()}
            onMutated={vi.fn()}
          />
        </WorkspaceScopeContext.Provider>,
      ),
    );
    await flush();
    expect(host.querySelector('[data-testid="tw-detail-direction"]')?.textContent).toContain("Tasks Architecture Evolution");
    expect(host.querySelector('[data-testid="tw-detail-project"]')).toBeNull();

    // Case 3: Distinct explicit KB project (`pg.project` set and label differs from direction) -> renders KB project row.
    act(() =>
      root.render(
        <WorkspaceScopeContext.Provider value={{ activeDirectionId: "", openWorkspaceScope }}>
          <TaskWorkspaceDetailContext
            taskId="todo_distinct_kb"
            manager="team-mgr"
            detail={makeDetail("todo_distinct_kb")}
            canWrite
            onOpenTask={vi.fn()}
            onMutated={vi.fn()}
          />
        </WorkspaceScopeContext.Provider>,
      ),
    );
    await flush();
    const projectRow = host.querySelector('[data-testid="tw-detail-project"]')!;
    expect(projectRow).not.toBeNull();
    expect(projectRow.textContent).toContain(t("task-workspace.detail_kb_project"));
    expect(projectRow.textContent).toContain("Design System Knowledge");
  });

  it("supports shared 284px resizable split width, collapse hiding splitter, hostRendersDetail, and direction tree hierarchy (P4-18a)", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(String(input), "http://localhost");
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(FULL_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({ directions: [{ id: "dir_release", name: "Release" }] });
        }
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/conflicts") return json({ conflicts: [] });
        if (url.pathname === "/api/v1/tasks") {
          return json({
            tasks: SAMPLE_TASKS.slice(0, 2),
            counts: { open: 2, closed: 1, needs_you: 1 },
          });
        }
        return json({});
      }),
    );

    const renderBoard = (overrides: Partial<Parameters<typeof TaskWorkspaceBoard>[0]> = {}) => {
      act(() =>
        root.render(
          <TaskWorkspaceBoard
            manager="team-mgr"
            detailManager="team-mgr"
            tasks={SAMPLE_TASKS}
            canWrite
            narrow={false}
            refreshTick={0}
            onSelectTask={vi.fn()}
            onSwitchToBasic={vi.fn()}
            onRefresh={vi.fn()}
            onNewTask={vi.fn()}
            detailPane={<div data-testid="detail-slot" />}
            {...overrides}
          />,
        ),
      );
    };

    renderBoard();
    await flush();

    // 1. Default 284px width, concise header title & compact new button, and accessible splitter.
    const boardPane = host.querySelector<HTMLElement>(".tw-board-pane")!;
    const splitter = host.querySelector<HTMLElement>('[role="separator"]')!;
    expect(boardPane.getAttribute("data-split-pane")).toBe("true");
    expect(boardPane.style.getPropertyValue("--tasks-split-w")).toBe(`${TASKS_SPLIT_DEFAULT}px`);
    expect(host.querySelector("header.tw-header h1")?.textContent?.trim()).toBe(t("task-workspace.title"));
    const newBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-new-btn"]')!;
    expect(newBtn.textContent?.trim()).toBe(t("task-workspace.new_task_short"));
    expect(newBtn.getAttribute("aria-label")).toBe(t("task-workspace.new_task"));
    expect(splitter.getAttribute("aria-controls")).toBe(boardPane.id);
    expect(splitter.getAttribute("aria-valuemin")).toBe(String(TASKS_SPLIT_MIN));
    expect(splitter.getAttribute("aria-valuemax")).toBe(String(TASKS_SPLIT_MAX));
    expect(splitter.getAttribute("aria-valuenow")).toBe(String(TASKS_SPLIT_DEFAULT));

    // 2. Direction tree hierarchy: Direction title = 13px (text-meta) semibold primary ink;
    //    Task title = 12.5px (text-tree-row) normal weight (medium only when selected);
    //    Subtasks nested under .tw-tree-children inside .tw-tree-group.
    const dirTitle = host.querySelector<HTMLElement>('[data-testid="tw-direction-title"]')!;
    expect(dirTitle.className).toContain("text-meta");
    expect(dirTitle.className).toContain("font-semibold");
    expect(dirTitle.className).toContain("text-ink");

    const parentRow = host.querySelector<HTMLElement>('[data-tw-task="todo_release"]')!;
    const parentTitle = parentRow.querySelector<HTMLElement>('[data-testid="tw-task-title"]')!;
    expect(parentRow.closest(".tw-tree-group")).not.toBeNull();
    expect(parentTitle.className).toContain("text-tree-row");
    expect(parentTitle.className).toContain("font-normal");
    expect(parentTitle.className).not.toContain("font-medium");

    const childRow = host.querySelector<HTMLElement>('[data-tw-task="todo_verify"]')!;
    expect(childRow.closest(".tw-tree-children")).not.toBeNull();

    // Selecting a task elevates its title weight to font-medium while preserving text-tree-row,
    // and hostRendersDetail (display: contents) keeps the splitter mounted and active.
    renderBoard({ selectedId: "todo_release", detailPane: null });
    await flush();
    expect(host.querySelector('[data-testid="task-workspace-board"]')?.getAttribute("data-host-detail")).toBe("true");
    const selectedParentTitle = host.querySelector<HTMLElement>('[data-tw-task="todo_release"] [data-testid="tw-task-title"]')!;
    expect(selectedParentTitle.className).toContain("text-tree-row");
    expect(selectedParentTitle.className).toContain("font-medium");
    expect(host.querySelector('[role="separator"]')).not.toBeNull();

    // Return to workspace overview and drag splitter to 356px -> persists to shared localStorage key.
    renderBoard({ selectedId: undefined, detailPane: <div data-testid="detail-slot" /> });
    await flush();
    const activeSplitter = host.querySelector<HTMLElement>('[role="separator"]')!;
    act(() => {
      activeSplitter.dispatchEvent(new PointerEvent("pointerdown", { clientX: 284, pointerId: 2, button: 0, bubbles: true, cancelable: true }));
      window.dispatchEvent(new PointerEvent("pointermove", { clientX: 356, pointerId: 2, button: 0, bubbles: true, cancelable: true }));
      window.dispatchEvent(new PointerEvent("pointerup", { clientX: 356, pointerId: 2, button: 0, bubbles: true, cancelable: true }));
    });
    expect(localStorage.getItem(TASKS_SPLIT_WIDTH_KEY)).toBe("356");
    expect(host.querySelector<HTMLElement>(".tw-board-pane")!.style.getPropertyValue("--tasks-split-w")).toBe("356px");

    // 3. Switch to Direction Kanban and collapse the left rail -> hides the splitter, animates smoothly,
    //    and preserves inert + aria-hidden; expanding restores the splitter at 356px.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-overview-mode-board"]')!.click());
    await flush();
    const railToggle = host.querySelector<HTMLButtonElement>('[data-testid="tw-toggle-rail"]')!;
    expect(railToggle).not.toBeNull();
    act(() => railToggle.click());
    await flush();
    const collapsedPane = host.querySelector<HTMLElement>(".tw-board-pane")!;
    expect(collapsedPane.getAttribute("data-collapsed")).toBe("true");
    expect(collapsedPane.getAttribute("data-rail-animating")).toBe("true");
    expect(collapsedPane.getAttribute("aria-hidden")).toBe("true");
    expect(collapsedPane.hasAttribute("inert")).toBe(true);
    expect(host.querySelector('[role="separator"]')).toBeNull();

    act(() => railToggle.click());
    await flush();
    expect(host.querySelector<HTMLElement>(".tw-board-pane")!.getAttribute("data-collapsed")).toBe("false");
    const restoredSplitter = host.querySelector<HTMLElement>('[role="separator"]')!;
    expect(restoredSplitter).not.toBeNull();
    expect(restoredSplitter.getAttribute("aria-valuenow")).toBe("356");

    // Keyboard resize + double-click reset works on workspace splitter too.
    act(() => {
      restoredSplitter.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true, cancelable: true }));
    });
    expect(localStorage.getItem(TASKS_SPLIT_WIDTH_KEY)).toBe(String(356 + RESIZE_STEP));

    // Narrow mode hides the splitter cleanly.
    renderBoard({ narrow: true });
    await flush();
    expect(host.querySelector('[role="separator"]')).toBeNull();
    expect(host.querySelector<HTMLElement>(".tw-board-pane")!.getAttribute("data-split-pane")).toBe("false");

    // 4. Shared width sync: mounting TasksBasicPage immediately picks up the exact same width with zero jump.
    act(() => root.render(<TasksBasicPage />));
    await flush();
    const basicPane = host.querySelector<HTMLElement>(".tasks-core-list-pane")!;
    expect(basicPane.style.getPropertyValue("--tasks-split-w")).toBe(`${356 + RESIZE_STEP}px`);

    // Double-click reset in List view resets localStorage and restores 284px.
    const basicSplitter = host.querySelector<HTMLElement>('[role="separator"]')!;
    act(() => basicSplitter.dispatchEvent(new MouseEvent("dblclick", { bubbles: true })));
    expect(basicPane.style.getPropertyValue("--tasks-split-w")).toBe(`${TASKS_SPLIT_DEFAULT}px`);
    expect(localStorage.getItem(TASKS_SPLIT_WIDTH_KEY)).toBeNull();
  });

  it("auto-flattens single-umbrella direction columns into a compact header bar + standalone child cards, preserves multi-parent columns and uncategorized, persists toolbar toggle, and supports dragging flattened children (P4-19b)", async () => {
    const reorganizeCalls: Array<{ ids: string[]; direction_id?: string; include_children?: boolean }> = [];

    const P4_19B_TASKS: TaskSummary[] = [
      // Single umbrella direction ("dir_arch"): 1 umbrella + 3 direct children + 1 grandchild under child 2
      {
        id: taskID("umb_arch"),
        manager: taskManagerID("team-mgr"),
        title: "Tasks Architecture Long-Term Evolution" as never,
        phase: "working",
        updated_at: "2026-12-04T09:00:00Z",
      },
      {
        id: taskID("arch_c1"),
        manager: taskManagerID("team-mgr"),
        title: "P4-19b Kanban single-umbrella flattening" as never,
        phase: "needs_you",
        wait: { kind: "user", reason: "Waiting on visual sign-off" as never },
        updated_at: "2026-12-04T09:30:00Z",
      },
      {
        id: taskID("arch_c2"),
        manager: taskManagerID("team-mgr"),
        title: "P4-18c Decisions polish & alignment" as never,
        phase: "working",
        updated_at: "2026-12-04T09:20:00Z",
      },
      {
        id: taskID("arch_g1"),
        manager: taskManagerID("team-mgr"),
        title: "Verify dark-mode contrast on decisions" as never,
        phase: "working",
        updated_at: "2026-12-04T09:25:00Z",
      },
      {
        id: taskID("arch_c3"),
        manager: taskManagerID("team-mgr"),
        title: "P4-19a Repo filter multi-select" as never,
        phase: "waiting",
        wait: { kind: "external", reason: "Waiting for CI green on PR #22510" as never },
        updated_at: "2026-12-04T09:10:00Z",
      },
      // Multi-parent direction ("dir_multi"): 2 parallel top-level parents, each with a child
      {
        id: taskID("mp_1"),
        manager: taskManagerID("team-mgr"),
        title: "Initiative Alpha" as never,
        phase: "working",
        updated_at: "2026-12-04T08:00:00Z",
      },
      {
        id: taskID("mp_1_c1"),
        manager: taskManagerID("team-mgr"),
        title: "Alpha child task" as never,
        phase: "working",
        updated_at: "2026-12-04T08:10:00Z",
      },
      {
        id: taskID("mp_2"),
        manager: taskManagerID("team-mgr"),
        title: "Initiative Beta" as never,
        phase: "working",
        updated_at: "2026-12-04T08:20:00Z",
      },
      {
        id: taskID("mp_2_c1"),
        manager: taskManagerID("team-mgr"),
        title: "Beta child task" as never,
        phase: "working",
        updated_at: "2026-12-04T08:30:00Z",
      },
      // Uncategorized: 1 parent + 1 child (must NEVER auto-flatten)
      {
        id: taskID("u_parent"),
        manager: taskManagerID("team-mgr"),
        title: "Uncategorized parent" as never,
        phase: "working",
        updated_at: "2026-12-04T07:00:00Z",
      },
      {
        id: taskID("u_child"),
        manager: taskManagerID("team-mgr"),
        title: "Uncategorized child" as never,
        phase: "idle",
        updated_at: "2026-12-04T07:05:00Z",
      },
    ];

    const P4_19B_BOARD = {
      status_groups: [
        {
          key: "needs_you",
          total_count: 1,
          visible_count: 1,
          entries: [
            {
              todo_id: "arch_c1",
              part_of: "umb_arch",
              parent_title: "Tasks Architecture Long-Term Evolution",
            },
          ],
        },
        {
          key: "in_progress",
          total_count: 8,
          visible_count: 8,
          entries: [
            {
              todo_id: "umb_arch",
              child_summary: { total: 86, open: 4, needs_you: 1, working: 2, done: 78 },
            },
            {
              todo_id: "arch_c2",
              part_of: "umb_arch",
              parent_title: "Tasks Architecture Long-Term Evolution",
              child_summary: { total: 2, open: 1, needs_you: 0, working: 1, done: 1 },
            },
            {
              todo_id: "arch_g1",
              part_of: "arch_c2",
              parent_title: "P4-18c Decisions polish & alignment",
            },
            {
              todo_id: "mp_1",
              child_summary: { total: 2, open: 1, needs_you: 0, working: 1, done: 1 },
            },
            { todo_id: "mp_1_c1", part_of: "mp_1", parent_title: "Initiative Alpha" },
            {
              todo_id: "mp_2",
              child_summary: { total: 3, open: 1, needs_you: 0, working: 1, done: 2 },
            },
            { todo_id: "mp_2_c1", part_of: "mp_2", parent_title: "Initiative Beta" },
            {
              todo_id: "u_parent",
              child_summary: { total: 1, open: 1, needs_you: 0, working: 0, done: 0 },
            },
          ],
        },
        {
          key: "waiting",
          total_count: 1,
          visible_count: 1,
          entries: [
            {
              todo_id: "arch_c3",
              part_of: "umb_arch",
              parent_title: "Tasks Architecture Long-Term Evolution",
            },
          ],
        },
        {
          key: "todo",
          total_count: 1,
          visible_count: 1,
          entries: [{ todo_id: "u_child", part_of: "u_parent", parent_title: "Uncategorized parent" }],
        },
      ],
      direction_groups: [
        {
          direction_id: "dir_arch",
          label: "Tasks Architecture",
          counts: { needs_you: 1, in_progress: 3, pending_review: 0, waiting: 1, done: 78, total: 83 },
          todo_ids: ["umb_arch", "arch_c1", "arch_c2", "arch_g1", "arch_c3"],
        },
        {
          direction_id: "dir_multi",
          label: "Parallel Initiatives",
          counts: { needs_you: 0, in_progress: 4, pending_review: 0, waiting: 0, done: 3, total: 7 },
          todo_ids: ["mp_1", "mp_1_c1", "mp_2", "mp_2_c1"],
        },
        {
          direction_id: "",
          label: "",
          counts: { needs_you: 0, in_progress: 1, pending_review: 0, waiting: 0, done: 0, total: 2 },
          todo_ids: ["u_parent", "u_child"],
        },
      ],
      project_groups: [
        {
          key: "dir_arch::repo_persona",
          direction_id: "dir_arch",
          label: "Persona",
          repositories: [{ repo_id: "repo_persona", label: "nwverse/persona" }],
          todo_ids: ["arch_c1", "arch_c2", "arch_c3"],
          counts: { total: 3, open: 3, needs_you: 1 },
        },
      ],
      pending_decisions: [
        {
          todo_id: "arch_c1",
          ask_id: "ask_arch_1",
          asked_at: "2026-12-04T09:30:00Z",
          ask: { question: "Approve flattening default?", asked_at: "2026-12-04T09:30:00Z" },
        },
      ],
      sidebar_tree: [],
      counts: {
        needs_you: 1,
        can_wait: 0,
        in_progress: 8,
        pending_review: 0,
        waiting: 1,
        todo: 1,
        someday: 0,
        done: 81,
        cancelled: 0,
        open_total: 11,
      },
    };

    const liveDirectionGroups = P4_19B_BOARD.direction_groups.map((dg) => ({
      ...dg,
      todo_ids: [...dg.todo_ids],
    }));

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        const method = init?.method ?? "GET";
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          return json({
            ...P4_19B_BOARD,
            direction_groups: liveDirectionGroups.map((dg) => ({ ...dg, todo_ids: [...dg.todo_ids] })),
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({
            directions: [
              { id: "dir_arch", name: "Tasks Architecture" },
              { id: "dir_multi", name: "Parallel Initiatives" },
            ],
          });
        }
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") return json({ conflicts: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/reorganize" && method === "POST") {
          const body = JSON.parse(String(init?.body ?? "{}")) as {
            ids: string[];
            direction_id?: string;
            include_children?: boolean;
          };
          reorganizeCalls.push(body);
          const movedIds = body.include_children && body.ids[0] === "arch_c2" ? ["arch_c2", "arch_g1"] : body.ids;
          const targetDir = body.direction_id ?? "";
          for (const dg of liveDirectionGroups) {
            dg.todo_ids = dg.todo_ids.filter((id) => !movedIds.includes(id));
            if (dg.direction_id === targetDir) {
              dg.todo_ids.push(...movedIds);
            }
          }
          return json({
            updated: movedIds.map((id) => ({
              id,
              title: id,
              part_of: "",
              direction_id: targetDir,
            })),
          });
        }
        if (url.pathname === "/api/v1/tasks/umb_arch") {
          return json({
            task: {
              id: "umb_arch",
              manager: "team-mgr",
              title: "Tasks Architecture Long-Term Evolution",
              notes: "",
              phase: "working",
              created_at: "2026-11-01T08:00:00Z",
              updated_at: "2026-12-04T09:00:00Z",
              done_at: null,
              quiet: false,
              agents: [],
            },
            criteria: [],
            rounds: [],
            decisions: [],
            links: [],
          });
        }
        if (url.pathname === "/api/v1/tasks/umb_arch/timeline") {
          return json({ id: "umb_arch", manager: "team-mgr", events: [] });
        }
        if (url.pathname.startsWith("/api/v1/modules/task-workspace/hierarchy/")) {
          return json({ task_id: "umb_arch", part_of: "", children: [], child_items: [] });
        }
        return json({});
      }),
    );

    const mountBoard = () => {
      act(() =>
        root.render(
          <TaskWorkspaceBoard
            manager="team-mgr"
            detailManager="team-mgr"
            tasks={P4_19B_TASKS}
            canWrite
            narrow={false}
            refreshTick={0}
            onSelectTask={vi.fn()}
            onSwitchToBasic={vi.fn()}
            onRefresh={vi.fn()}
            detailPane={<div data-testid="detail-slot" />}
          />,
        ),
      );
    };

    mountBoard();
    await flush();

    // Switch to Direction Kanban (default nesting mode = "auto")
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-overview-mode-board"]')!.click());
    await flush();

    const kanbanShell = host.querySelector<HTMLElement>('[data-testid="tw-direction-kanban"]')!;
    expect(kanbanShell.getAttribute("data-nesting-mode")).toBe("auto");

    const nestingToggle = host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-nesting-toggle"]')!;
    expect(nestingToggle).not.toBeNull();
    expect(nestingToggle.getAttribute("aria-pressed")).toBe("false");
    expect(nestingToggle.getAttribute("data-nesting-mode")).toBe("auto");

    // 1. Single-umbrella column ("dir_arch") automatically flattens into umbrella header bar + 3 standalone child cards
    const archCol = host.querySelector<HTMLElement>('[data-testid="tw-kanban-column"][data-direction-id="dir_arch"]')!;
    expect(archCol.getAttribute("data-flattened")).toBe("true");
    expect(archCol.querySelector('[data-testid="tw-kanban-col-active-count"]')?.textContent).toBe("5");

    const umbrellaBar = archCol.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-umbrella-bar"]')!;
    expect(umbrellaBar).not.toBeNull();
    expect(umbrellaBar.getAttribute("data-task-id")).toBe("umb_arch");
    expect(umbrellaBar.textContent).toContain("Tasks Architecture Long-Term Evolution");
    expect(umbrellaBar.querySelector('[data-testid="tw-kanban-umbrella-progress"]')?.textContent).toBe("78/86");

    // Direct active children are standalone cards; arch_g1 stays converged inside arch_c2
    const archCards = [...archCol.querySelectorAll<HTMLElement>('[data-testid="tw-kanban-card"]')];
    expect(archCards.map((c) => c.getAttribute("data-task-id"))).toEqual(["arch_c1", "arch_c2", "arch_c3"]);

    // Flattened child cards render waitReason, decision badge, and repo label without duplicating the umbrella title
    const cardC1 = archCards[0]!;
    expect(cardC1.querySelector('[data-testid="tw-kanban-wait-reason"]')?.textContent).toBe("Waiting on visual sign-off");
    expect(cardC1.textContent).toContain(t("task-workspace.pending_decision"));
    expect(cardC1.textContent).toContain("nwverse/persona");

    const cardC3 = archCards[2]!;
    expect(cardC3.querySelector('[data-testid="tw-kanban-wait-reason"]')?.textContent).toBe("Waiting for CI green on PR #22510");
    expect(cardC3.textContent).not.toContain("Tasks Architecture Long-Term Evolution");

    // Grandchild arch_g1 remains lightly converged inside card arch_c2
    const cardC2 = archCards[1]!;
    expect(cardC2.querySelector('[data-testid="tw-kanban-child-progress"]')?.textContent).toBe("1/2");
    expect(
      [...cardC2.querySelectorAll<HTMLElement>('[data-testid="tw-kanban-subtask-row"]')].map((el) =>
        el.getAttribute("data-task-id"),
      ),
    ).toEqual(["arch_g1"]);

    // 2. Clicking the umbrella header bar opens Quick-Peek Drawer for umb_arch and highlights the bar
    act(() => umbrellaBar.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-kanban-drawer"]')?.getAttribute("data-task-id")).toBe("umb_arch");
    expect(umbrellaBar.getAttribute("data-selected")).toBe("true");
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-drawer-close"]')!.click());
    await flush();

    // 3. Multi-parent column ("dir_multi") stays grouped by parent card (never flattened)
    const multiCol = host.querySelector<HTMLElement>('[data-testid="tw-kanban-column"][data-direction-id="dir_multi"]')!;
    expect(multiCol.getAttribute("data-flattened")).toBe("false");
    expect(multiCol.querySelector('[data-testid="tw-kanban-umbrella-bar"]')).toBeNull();
    expect(
      [...multiCol.querySelectorAll<HTMLElement>('[data-testid="tw-kanban-card"]')].map((c) =>
        c.getAttribute("data-task-id"),
      ),
    ).toEqual(["mp_1", "mp_2"]);

    // 4. Uncategorized column NEVER flattens even when it has 1 top-level parent + child
    const uncatCol = host.querySelector<HTMLElement>('[data-testid="tw-kanban-column"][data-uncategorized="true"]')!;
    expect(uncatCol.getAttribute("data-flattened")).toBe("false");
    expect(uncatCol.querySelector('[data-testid="tw-kanban-umbrella-bar"]')).toBeNull();
    expect(
      [...uncatCol.querySelectorAll<HTMLElement>('[data-testid="tw-kanban-card"]')].map((c) =>
        c.getAttribute("data-task-id"),
      ),
    ).toEqual(["u_parent"]);

    // 5. Toolbar toggle switches immediately to "grouped", persists to localStorage, and survives remount
    act(() => nestingToggle.click());
    await flush();
    expect(localStorage.getItem(KANBAN_NESTING_MODE_STORAGE_KEY)).toBe("grouped");
    expect(nestingToggle.getAttribute("aria-pressed")).toBe("true");
    expect(archCol.getAttribute("data-flattened")).toBe("false");
    expect(archCol.querySelector('[data-testid="tw-kanban-umbrella-bar"]')).toBeNull();
    expect(
      [...archCol.querySelectorAll<HTMLElement>('[data-testid="tw-kanban-card"]')].map((c) =>
        c.getAttribute("data-task-id"),
      ),
    ).toEqual(["umb_arch"]);

    // Remount picks up persisted "grouped" preference automatically
    act(() => root.unmount());
    root = createRoot(host);
    mountBoard();
    await flush();
    expect(host.querySelector('[data-testid="tw-direction-kanban"]')?.getAttribute("data-nesting-mode")).toBe("grouped");
    expect(
      host.querySelector('[data-testid="tw-kanban-column"][data-direction-id="dir_arch"] [data-testid="tw-kanban-umbrella-bar"]'),
    ).toBeNull();

    // Toggle back to "auto" restores smart flattening and updates localStorage
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-nesting-toggle"]')!.click());
    await flush();
    expect(localStorage.getItem(KANBAN_NESTING_MODE_STORAGE_KEY)).toBe("auto");
    expect(
      host.querySelector('[data-testid="tw-kanban-column"][data-direction-id="dir_arch"] [data-testid="tw-kanban-umbrella-bar"]'),
    ).not.toBeNull();

    // 6. Dragging a flattened leaf child card ("arch_c3") across directions calls reorganize without include_children
    const dragData: Record<string, string> = {};
    const dt = {
      setData: (type: string, val: string) => {
        dragData[type] = val;
      },
      getData: (type: string) => dragData[type] ?? "",
      effectAllowed: "move",
      dropEffect: "move",
    };
    const leafCard = host.querySelector<HTMLElement>('[data-testid="tw-kanban-card"][data-task-id="arch_c3"]')!;
    const targetMultiCol = host.querySelector<HTMLElement>('[data-testid="tw-kanban-column"][data-direction-id="dir_multi"]')!;

    act(() => {
      const startEvt = new Event("dragstart", { bubbles: true, cancelable: true });
      Object.defineProperty(startEvt, "dataTransfer", { value: dt });
      leafCard.dispatchEvent(startEvt);
      const overEvt = new Event("dragover", { bubbles: true, cancelable: true });
      Object.defineProperty(overEvt, "dataTransfer", { value: dt });
      targetMultiCol.dispatchEvent(overEvt);
      const dropEvt = new Event("drop", { bubbles: true, cancelable: true });
      Object.defineProperty(dropEvt, "dataTransfer", { value: dt });
      targetMultiCol.dispatchEvent(dropEvt);
    });
    await flush();

    expect(reorganizeCalls[0]).toEqual({ ids: ["arch_c3"], direction_id: "dir_multi" });
    expect(
      host.querySelector('[data-testid="tw-kanban-column"][data-direction-id="dir_multi"] [data-testid="tw-kanban-card"][data-task-id="arch_c3"]'),
    ).not.toBeNull();
    expect(
      host.querySelector('[data-testid="tw-kanban-column"][data-direction-id="dir_arch"] [data-testid="tw-kanban-card"][data-task-id="arch_c3"]'),
    ).toBeNull();

    // 7. Dragging a flattened child with a converged grandchild ("arch_c2" -> "arch_g1") sends include_children: true
    //    and moves both optimistically to the destination column.
    const midCard = host.querySelector<HTMLElement>('[data-testid="tw-kanban-card"][data-task-id="arch_c2"]')!;
    act(() => {
      const startEvt = new Event("dragstart", { bubbles: true, cancelable: true });
      Object.defineProperty(startEvt, "dataTransfer", { value: dt });
      midCard.dispatchEvent(startEvt);
      const dropEvt = new Event("drop", { bubbles: true, cancelable: true });
      Object.defineProperty(dropEvt, "dataTransfer", { value: dt });
      targetMultiCol.dispatchEvent(dropEvt);
    });
    await flush();

    expect(reorganizeCalls[1]).toEqual({ ids: ["arch_c2"], direction_id: "dir_multi", include_children: true });
    const movedMidCard = host.querySelector<HTMLElement>(
      '[data-testid="tw-kanban-column"][data-direction-id="dir_multi"] [data-testid="tw-kanban-card"][data-task-id="arch_c2"]',
    )!;
    expect(movedMidCard).not.toBeNull();
    expect(
      movedMidCard.querySelector('[data-testid="tw-kanban-subtask-row"][data-task-id="arch_g1"]'),
    ).not.toBeNull();
  });

  it("provides umbrella header bar quick menu for View details and full-subtree cross-direction move with rollback (P4-19b)", async () => {
    localStorage.clear();
    const reorganizeCalls: Array<{ ids: string[]; direction_id?: string; include_children?: boolean }> = [];
    let failNextReorganize = false;
    let failBoardRefresh = false;

    const UMBRELLA_TASKS: TaskSummary[] = [
      {
        id: taskID("umb_arch"),
        manager: taskManagerID("team-mgr"),
        title: "Tasks Architecture Long-Term Evolution" as never,
        phase: "working",
        updated_at: "2026-12-04T09:00:00Z",
      },
      {
        id: taskID("arch_c1"),
        manager: taskManagerID("team-mgr"),
        title: "P4-19b Flatten umbrella shell" as never,
        phase: "needs_you",
        updated_at: "2026-12-04T09:40:00Z",
      },
      {
        id: taskID("arch_c2"),
        manager: taskManagerID("team-mgr"),
        title: "P4-18c Decisions polish" as never,
        phase: "working",
        updated_at: "2026-12-04T09:20:00Z",
      },
      {
        id: taskID("arch_g1"),
        manager: taskManagerID("team-mgr"),
        title: "Verify receipt scroll" as never,
        phase: "working",
        updated_at: "2026-12-04T09:15:00Z",
      },
    ];

    const UMBRELLA_BOARD = {
      status_groups: [
        {
          key: "needs_you",
          total_count: 1,
          visible_count: 1,
          entries: [
            {
              todo_id: "arch_c1",
              part_of: "umb_arch",
              parent_title: "Tasks Architecture Long-Term Evolution",
            },
          ],
        },
        {
          key: "in_progress",
          total_count: 3,
          visible_count: 3,
          entries: [
            {
              todo_id: "umb_arch",
              child_summary: { total: 86, open: 3, needs_you: 1, working: 2, done: 78 },
            },
            {
              todo_id: "arch_c2",
              part_of: "umb_arch",
              parent_title: "Tasks Architecture Long-Term Evolution",
              child_summary: { total: 2, open: 1, needs_you: 0, working: 1, done: 1 },
            },
            {
              todo_id: "arch_g1",
              part_of: "arch_c2",
              parent_title: "P4-18c Decisions polish",
            },
          ],
        },
      ],
      direction_groups: [
        {
          direction_id: "dir_arch",
          label: "Tasks Architecture",
          counts: { needs_you: 1, in_progress: 3, pending_review: 0, waiting: 0, done: 78, total: 82 },
          todo_ids: ["umb_arch", "arch_c1", "arch_c2", "arch_g1"],
        },
        {
          direction_id: "dir_staging",
          label: "Staging",
          counts: { needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 0 },
          todo_ids: [],
        },
      ],
      project_groups: [],
      pending_decisions: [],
      sidebar_tree: [],
      counts: {
        needs_you: 1,
        can_wait: 0,
        in_progress: 3,
        pending_review: 0,
        waiting: 0,
        todo: 0,
        someday: 0,
        done: 78,
        cancelled: 0,
        open_total: 4,
      },
    };

    let boardRequests = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        const method = init?.method ?? "GET";
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          boardRequests += 1;
          if (failBoardRefresh && boardRequests > 1) {
            return Promise.resolve(
              new Response(JSON.stringify({ error: "temporary unavailable" }), {
                status: 503,
                headers: { "Content-Type": "application/json" },
              }),
            );
          }
          return json(UMBRELLA_BOARD);
        }
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({
            directions: [
              { id: "dir_arch", name: "Tasks Architecture" },
              { id: "dir_staging", name: "Staging" },
            ],
          });
        }
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") return json({ conflicts: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/reorganize" && method === "POST") {
          const body = JSON.parse(String(init?.body ?? "{}")) as {
            ids: string[];
            direction_id?: string;
            include_children?: boolean;
          };
          reorganizeCalls.push(body);
          if (failNextReorganize) {
            failNextReorganize = false;
            return Promise.resolve(
              new Response(JSON.stringify({ error: "reorganize failed" }), {
                status: 500,
                headers: { "Content-Type": "application/json" },
              }),
            );
          }
          const targetDir = body.direction_id ?? "";
          return json({
            updated: ["umb_arch", "arch_c1", "arch_c2", "arch_g1"].map((id) => ({
              id,
              title: id,
              part_of: "",
              direction_id: targetDir,
            })),
          });
        }
        if (url.pathname === "/api/v1/tasks/umb_arch") {
          return json({
            task: {
              id: "umb_arch",
              manager: "team-mgr",
              title: "Tasks Architecture Long-Term Evolution",
              notes: "",
              phase: "working",
              created_at: "2026-11-01T08:00:00Z",
              updated_at: "2026-12-04T09:00:00Z",
              done_at: null,
              quiet: false,
              agents: [],
            },
            criteria: [],
            rounds: [],
            decisions: [],
            links: [],
          });
        }
        if (url.pathname === "/api/v1/tasks/umb_arch/timeline") {
          return json({ id: "umb_arch", manager: "team-mgr", events: [] });
        }
        if (url.pathname.startsWith("/api/v1/modules/task-workspace/hierarchy/")) {
          return json({ task_id: "umb_arch", part_of: "", children: [], child_items: [] });
        }
        return json({});
      }),
    );

    const renderBoard = (canWrite: boolean) => {
      act(() =>
        root.render(
          <TaskWorkspaceBoard
            manager="team-mgr"
            detailManager="team-mgr"
            tasks={UMBRELLA_TASKS}
            canWrite={canWrite}
            narrow={false}
            refreshTick={0}
            onSelectTask={vi.fn()}
            onSwitchToBasic={vi.fn()}
            onRefresh={vi.fn()}
            detailPane={<div data-testid="detail-slot" />}
          />,
        ),
      );
    };

    renderBoard(true);
    await flush();

    // Open Direction Kanban (default "auto" mode lifts umb_arch into header bar)
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-overview-mode-board"]')!.click());
    await flush();

    const menuBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-umbrella-menu-btn-umb_arch"]')!;
    expect(menuBtn).not.toBeNull();
    expect(menuBtn.getAttribute("draggable")).toBe("false");

    // 1. Clicking the umbrella ⋯ button opens the quick menu without opening the drawer
    act(() => menuBtn.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-kanban-drawer"]')).toBeNull();

    const viewDetailsItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((el) =>
      el.textContent?.includes(t("task-workspace.kanban_view_details")),
    )!;
    expect(viewDetailsItem).toBeDefined();

    const radioItems = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')];
    expect(radioItems.map((el) => el.textContent?.trim())).toEqual([
      t("task-workspace.uncategorized_direction"),
      "Tasks Architecture",
      "Staging",
    ]);
    const currentDirRadio = radioItems.find((el) => el.textContent?.includes("Tasks Architecture"))!;
    expect(currentDirRadio.getAttribute("aria-checked")).toBe("true");
    expect(currentDirRadio.disabled).toBe(true);

    // 2. Selecting "View details" from the umbrella menu opens the Quick-Peek Drawer to umb_arch
    act(() => viewDetailsItem.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-kanban-drawer"]')?.getAttribute("data-task-id")).toBe("umb_arch");
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-drawer-close"]')!.click());
    await flush();

    // 3. Selecting "Staging" moves the lifted umbrella AND its entire subtree (include_children: true)
    //    optimistically even if the post-move board refresh fails (503).
    failBoardRefresh = true;
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-umbrella-menu-btn-umb_arch"]')!.click());
    await flush();
    const stagingRadio = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')].find((el) =>
      el.textContent?.includes("Staging"),
    )!;
    act(() => stagingRadio.click());
    await flush();

    expect(reorganizeCalls[0]).toEqual({ ids: ["umb_arch"], direction_id: "dir_staging", include_children: true });
    let visibleCols = [...host.querySelectorAll<HTMLElement>('[data-testid="tw-kanban-column"]')];
    expect(visibleCols.map((c) => c.getAttribute("data-direction-id"))).toEqual(["dir_staging"]);
    const stagingCol = visibleCols[0]!;
    expect(stagingCol.getAttribute("data-flattened")).toBe("true");
    expect(stagingCol.querySelector('[data-testid="tw-kanban-col-active-count"]')?.textContent).toBe("4");
    expect(stagingCol.querySelector('[data-testid="tw-kanban-umbrella-bar"]')?.getAttribute("data-task-id")).toBe(
      "umb_arch",
    );
    expect(
      [...stagingCol.querySelectorAll<HTMLElement>('[data-testid="tw-kanban-card"]')].map((c) =>
        c.getAttribute("data-task-id"),
      ),
    ).toEqual(["arch_c1", "arch_c2"]);
    expect(
      stagingCol.querySelector('[data-testid="tw-kanban-subtask-row"][data-task-id="arch_g1"]'),
    ).not.toBeNull();

    // 4. A failing umbrella move back to "Tasks Architecture" rolls back all 4 subtree tasks cleanly to "Staging"
    failNextReorganize = true;
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-umbrella-menu-btn-umb_arch"]')!.click());
    await flush();
    const archRadio = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')].find((el) =>
      el.textContent?.includes("Tasks Architecture"),
    )!;
    expect(archRadio.disabled).toBe(false);
    act(() => archRadio.click());
    await flush();

    expect(reorganizeCalls[1]).toEqual({ ids: ["umb_arch"], direction_id: "dir_arch", include_children: true });
    visibleCols = [...host.querySelectorAll<HTMLElement>('[data-testid="tw-kanban-column"]')];
    expect(visibleCols.map((c) => c.getAttribute("data-direction-id"))).toEqual(["dir_staging"]);
    expect(visibleCols[0]!.querySelector('[data-testid="tw-kanban-col-active-count"]')?.textContent).toBe("4");

    // 5. In read-only mode (canWrite=false), the umbrella quick menu still offers View details and omits Move options
    renderBoard(false);
    await flush();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-umbrella-menu-btn-umb_arch"]')!.click());
    await flush();
    expect(
      [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].some((el) =>
        el.textContent?.includes(t("task-workspace.kanban_view_details")),
      ),
    ).toBe(true);
    expect(document.querySelectorAll('[role="menuitemradio"]').length).toBe(0);
  });

  it("keeps parentTitle chip for cross-direction/closed parents without part_of while hiding duplicate lifted umbrella chip (P4-19b)", async () => {
    localStorage.clear();

    const CROSS_PARENT_TASKS: TaskSummary[] = [
      // Flattened single-umbrella column: umb_arch + arch_c1 (part_of: "umb_arch")
      {
        id: taskID("umb_arch"),
        manager: taskManagerID("team-mgr"),
        title: "Tasks Architecture Long-Term Evolution" as never,
        phase: "working",
        updated_at: "2026-12-04T09:00:00Z",
      },
      {
        id: taskID("arch_c1"),
        manager: taskManagerID("team-mgr"),
        title: "Direct child of lifted umbrella" as never,
        phase: "working",
        updated_at: "2026-12-04T09:10:00Z",
      },
      // Non-flattened column: single card whose parent lives in another direction (part_of omitted, parent_title set)
      {
        id: taskID("cross_only"),
        manager: taskManagerID("team-mgr"),
        title: "Cross-direction orphan child" as never,
        phase: "working",
        updated_at: "2026-12-04T09:20:00Z",
      },
      // Non-flattened multi-card column: card whose parent is closed/filtered (part_of omitted, parent_title set)
      {
        id: taskID("closed_parent_child"),
        manager: taskManagerID("team-mgr"),
        title: "Child of closed initiative" as never,
        phase: "working",
        updated_at: "2026-12-04T09:25:00Z",
      },
      {
        id: taskID("peer_top"),
        manager: taskManagerID("team-mgr"),
        title: "Independent peer task" as never,
        phase: "working",
        updated_at: "2026-12-04T09:30:00Z",
      },
    ];

    const CROSS_PARENT_BOARD = {
      status_groups: [
        {
          key: "in_progress",
          total_count: 5,
          visible_count: 5,
          entries: [
            {
              todo_id: "umb_arch",
              child_summary: { total: 10, open: 1, needs_you: 0, working: 1, done: 9 },
            },
            {
              todo_id: "arch_c1",
              part_of: "umb_arch",
              parent_title: "Tasks Architecture Long-Term Evolution",
            },
            {
              todo_id: "cross_only",
              // part_of intentionally absent (parent is in another direction)
              parent_title: "Remote Umbrella Parent",
            },
            {
              todo_id: "closed_parent_child",
              // part_of intentionally absent (parent is closed/filtered)
              parent_title: "Closed Q3 Initiative",
            },
            {
              todo_id: "peer_top",
            },
          ],
        },
      ],
      direction_groups: [
        {
          direction_id: "dir_arch",
          label: "Tasks Architecture",
          counts: { needs_you: 0, in_progress: 2, pending_review: 0, waiting: 0, done: 9, total: 11 },
          todo_ids: ["umb_arch", "arch_c1"],
        },
        {
          direction_id: "dir_cross",
          label: "Integrations",
          counts: { needs_you: 0, in_progress: 1, pending_review: 0, waiting: 0, done: 0, total: 1 },
          todo_ids: ["cross_only"],
        },
        {
          direction_id: "dir_multi",
          label: "Client Polish",
          counts: { needs_you: 0, in_progress: 2, pending_review: 0, waiting: 0, done: 0, total: 2 },
          todo_ids: ["closed_parent_child", "peer_top"],
        },
      ],
      project_groups: [],
      pending_decisions: [],
      sidebar_tree: [],
      counts: {
        needs_you: 0,
        can_wait: 0,
        in_progress: 5,
        pending_review: 0,
        waiting: 0,
        todo: 0,
        someday: 0,
        done: 9,
        cancelled: 0,
        open_total: 5,
      },
    };

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(CROSS_PARENT_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({
            directions: [
              { id: "dir_arch", name: "Tasks Architecture" },
              { id: "dir_cross", name: "Integrations" },
              { id: "dir_multi", name: "Client Polish" },
            ],
          });
        }
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") return json({ conflicts: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/history") {
          const status = url.searchParams.get("status") ?? "done";
          if (status === "cancelled") {
            return json({
              items: [
                {
                  id: "t_cancel",
                  title: "Legacy prototype",
                  phase: "cancelled",
                  updated_at: "2026-11-28T10:00:00Z",
                  direction_id: "dir_ui",
                  direction_label: "Design System",
                  part_of: "",
                  parent_title: "",
                },
              ],
              total_count: 1,
            });
          }
          return json({
            items: [
              {
                id: "t_done",
                title: "Ship icon audit",
                phase: "done",
                updated_at: "2026-11-29T10:00:00Z",
                direction_id: "dir_ui",
                direction_label: "Design System",
                part_of: "",
                parent_title: "",
              },
            ],
            total_count: 1,
          });
        }
        return json({});
      }),
    );

    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={CROSS_PARENT_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div data-testid="detail-slot" />}
        />,
      ),
    );
    await flush();

    // Open Direction Kanban (default "auto" mode)
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-overview-mode-board"]')!.click());
    await flush();

    // 1. Flattened column: direct child of lifted umbrella hides duplicate umbrella parent chip
    const archCol = host.querySelector<HTMLElement>('[data-testid="tw-kanban-column"][data-direction-id="dir_arch"]')!;
    expect(archCol.getAttribute("data-flattened")).toBe("true");
    const archChildCard = archCol.querySelector<HTMLElement>('[data-testid="tw-kanban-card"][data-task-id="arch_c1"]')!;
    expect(archChildCard.querySelector('[data-testid="tw-kanban-parent-chip"]')).toBeNull();

    // 2. Non-flattened single-card column: card with parentTitle & undefined partOf STILL shows parent chip
    const crossCol = host.querySelector<HTMLElement>('[data-testid="tw-kanban-column"][data-direction-id="dir_cross"]')!;
    expect(crossCol.getAttribute("data-flattened")).toBe("false");
    const crossCard = crossCol.querySelector<HTMLElement>('[data-testid="tw-kanban-card"][data-task-id="cross_only"]')!;
    expect(crossCard.querySelector('[data-testid="tw-kanban-parent-chip"]')?.textContent).toBe("Remote Umbrella Parent");

    // 3. Non-flattened multi-card column: card with parentTitle & undefined partOf STILL shows parent chip
    const multiCol = host.querySelector<HTMLElement>('[data-testid="tw-kanban-column"][data-direction-id="dir_multi"]')!;
    expect(multiCol.getAttribute("data-flattened")).toBe("false");
    const closedParentCard = multiCol.querySelector<HTMLElement>(
      '[data-testid="tw-kanban-card"][data-task-id="closed_parent_child"]',
    )!;
    expect(closedParentCard.querySelector('[data-testid="tw-kanban-parent-chip"]')?.textContent).toBe(
      "Closed Q3 Initiative",
    );

    // 4. Toggling to "grouped" mode keeps both cross-direction / closed-parent chips visible
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-kanban-nesting-toggle"]')!.click());
    await flush();
    expect(
      host.querySelector<HTMLElement>(
        '[data-testid="tw-kanban-card"][data-task-id="cross_only"] [data-testid="tw-kanban-parent-chip"]',
      )?.textContent,
    ).toBe("Remote Umbrella Parent");
    expect(
      host.querySelector<HTMLElement>(
        '[data-testid="tw-kanban-card"][data-task-id="closed_parent_child"] [data-testid="tw-kanban-parent-chip"]',
      )?.textContent,
    ).toBe("Closed Q3 Initiative");
  });

  it("serializes fetchWorkspaceHistory queries and deduplicates merged cursor pages (P4-21b)", async () => {
    const requests: { url: string; manager: string | null }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const headers = new Headers(init?.headers);
        requests.push({ url: input, manager: headers.get(MANAGER_HEADER) });
        return json({
          items: [
            {
              id: "t_sub_1",
              title: "Wire history API",
              phase: "done",
              updated_at: "2026-12-05T04:00:00Z",
              direction_id: "dir_arch",
              direction_label: "Persona Integration",
              part_of: "t_epic",
              parent_title: "Unified Channel Roadmap",
            },
          ],
          total_count: 85,
          next_cursor: "cur_page_2",
        });
      }),
    );

    const page = await fetchWorkspaceHistory({
      manager: "team-mgr",
      status: "done",
      direction: "__uncategorized__",
      repositories: ["repo_web", "repo_api", "repo_web"],
      q: "history",
      limit: 20,
      cursor: "cur_page_1",
    });

    expect(requests).toHaveLength(1);
    const parsed = new URL(requests[0].url, "http://hub.example.com");
    expect(parsed.pathname).toBe("/api/v1/modules/task-workspace/history");
    expect(parsed.searchParams.get("status")).toBe("done");
    expect(parsed.searchParams.get("direction")).toBe("__uncategorized__");
    expect(parsed.searchParams.getAll("repository")).toEqual(["repo_web", "repo_api"]);
    expect(parsed.searchParams.get("q")).toBe("history");
    expect(parsed.searchParams.get("limit")).toBe("20");
    expect(parsed.searchParams.get("cursor")).toBe("cur_page_1");
    expect(requests[0].manager).toBe("team-mgr");
    expect(page.total_count).toBe(85);
    expect(page.next_cursor).toBe("cur_page_2");

    const merged = mergeWorkspaceHistoryItems(
      page.items,
      [
        { ...page.items[0], title: "Wire history API (updated)" },
        { ...page.items[0], id: "t_sub_2", title: "Ship dropdown feed" },
      ],
    );
    expect(merged.map((item) => item.id)).toEqual(["t_sub_1", "t_sub_2"]);
    expect(merged[0].title).toBe("Wire history API (updated)");
  });

  it("renders Plan A direction dropdown + paginated completed/cancelled feeds, links direction shortcut, searches subtasks, and avoids N+1 hydration (P4-21b)", async () => {
    const HISTORY_TASKS: TaskSummary[] = [
      {
        id: taskID("t_epic"),
        manager: taskManagerID("team-mgr"),
        title: "Unified Channel Roadmap" as never,
        phase: "working",
        updated_at: "2026-12-05T04:00:00Z",
      },
      {
        id: taskID("t_open_child"),
        manager: taskManagerID("team-mgr"),
        title: "Implement Plan A sidebar feed" as never,
        phase: "working",
        updated_at: "2026-12-05T04:30:00Z",
      },
    ];

    // Direction dir_channel has 85 completed subtasks, ALL folded under t_epic (so board.status_groups["done"] is empty!)
    const SUBTASK_ONLY_DONE_BOARD = {
      status_groups: [
        {
          key: "in_progress",
          total_count: 2,
          visible_count: 2,
          entries: [
            {
              todo_id: "t_epic",
              child_summary: { total: 86, open: 1, needs_you: 0, working: 1, done: 85 },
            },
            {
              todo_id: "t_open_child",
              part_of: "t_epic",
              parent_title: "Unified Channel Roadmap",
            },
          ],
        },
        {
          key: "done",
          total_count: 87,
          visible_count: 0,
          entries: [],
        },
        {
          key: "cancelled",
          total_count: 3,
          visible_count: 0,
          entries: [],
        },
      ],
      direction_groups: [
        {
          direction_id: "",
          label: "",
          counts: { needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, done: 2, total: 2 },
          todo_ids: [],
        },
        {
          direction_id: "dir_channel",
          label: "Persona Integration & Channel Evolution",
          counts: { needs_you: 0, in_progress: 2, pending_review: 0, waiting: 0, done: 85, total: 87 },
          todo_ids: ["t_epic", "t_open_child"],
        },
      ],
      project_groups: [],
      pending_decisions: [],
      sidebar_tree: [],
      counts: {
        needs_you: 0,
        can_wait: 0,
        in_progress: 2,
        pending_review: 0,
        waiting: 0,
        todo: 0,
        someday: 0,
        done: 87,
        cancelled: 3,
        open_total: 2,
      },
    };

    const historyCalls: URLSearchParams[] = [];
    const detailCalls: string[] = [];

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(SUBTASK_ONLY_DONE_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({
            directions: [{ id: "dir_channel", name: "Persona Integration & Channel Evolution" }],
          });
        }
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") return json({ conflicts: [] });
        if (url.pathname.startsWith("/api/v1/tasks/")) {
          detailCalls.push(url.pathname);
          return json({});
        }
        if (url.pathname === "/api/v1/modules/task-workspace/history") {
          historyCalls.push(new URLSearchParams(url.searchParams));
          const status = url.searchParams.get("status") ?? "done";
          const dir = url.searchParams.get("direction") ?? "";
          const q = (url.searchParams.get("q") ?? "").toLowerCase();
          const cursor = url.searchParams.get("cursor") ?? "";

          if (status === "cancelled") {
            if (cursor === "cancel_p2") {
              return json({
                items: [
                  {
                    id: "c_sub_3",
                    title: "Retire old webhook shim",
                    phase: "cancelled",
                    updated_at: "2026-12-01T10:00:00Z",
                    direction_id: "dir_channel",
                    direction_label: "Persona Integration & Channel Evolution",
                    part_of: "t_epic",
                    parent_title: "Unified Channel Roadmap",
                  },
                ],
                total_count: 3,
              });
            }
            return json({
              items: [
                {
                  id: "c_sub_1",
                  title: "Drop deprecated bridge prototype",
                  phase: "cancelled",
                  updated_at: "2026-12-03T10:00:00Z",
                  direction_id: "dir_channel",
                  direction_label: "Persona Integration & Channel Evolution",
                  part_of: "t_epic",
                  parent_title: "Unified Channel Roadmap",
                },
                {
                  id: "c_sub_2",
                  title: "Skip redundant polling job",
                  phase: "cancelled",
                  updated_at: "2026-12-02T10:00:00Z",
                  direction_id: "",
                  direction_label: "",
                  part_of: "",
                  parent_title: "",
                },
              ],
              total_count: 3,
              next_cursor: "cancel_p2",
            });
          }

          if (q) {
            if (q.includes("webhook")) {
              return json({
                items: [
                  {
                    id: "d_sub_webhook",
                    title: "Verify Feishu webhook signature",
                    phase: "done",
                    updated_at: "2026-12-04T18:00:00Z",
                    direction_id: "dir_channel",
                    direction_label: "Persona Integration & Channel Evolution",
                    part_of: "t_epic",
                    parent_title: "Unified Channel Roadmap",
                  },
                ],
                total_count: 1,
              });
            }
            return json({ items: [], total_count: 0 });
          }

          if (dir === "__uncategorized__") {
            return json({
              items: [
                {
                  id: "d_uncat_1",
                  title: "Clean up ad-hoc reminder note",
                  phase: "done",
                  updated_at: "2026-12-04T12:00:00Z",
                  direction_id: "",
                  direction_label: "",
                  part_of: "",
                  parent_title: "",
                },
              ],
              total_count: 2,
            });
          }

          if (dir === "dir_channel") {
            if (cursor === "chan_p2") {
              return json({
                items: [
                  {
                    id: "d_sub_3",
                    title: "Add cursor pagination tests",
                    phase: "done",
                    updated_at: "2026-12-04T15:00:00Z",
                    direction_id: "dir_channel",
                    direction_label: "Persona Integration & Channel Evolution",
                    part_of: "t_epic",
                    parent_title: "Unified Channel Roadmap",
                  },
                ],
                total_count: 85,
              });
            }
            return json({
              items: [
                {
                  id: "d_sub_1",
                  title: "Ship paginated history handler",
                  phase: "done",
                  updated_at: "2026-12-05T03:00:00Z",
                  direction_id: "dir_channel",
                  direction_label: "Persona Integration & Channel Evolution",
                  part_of: "t_epic",
                  parent_title: "Unified Channel Roadmap",
                },
                {
                  id: "d_sub_2",
                  title: "Register history route scope",
                  phase: "done",
                  updated_at: "2026-12-05T01:00:00Z",
                  direction_id: "dir_channel",
                  direction_label: "Persona Integration & Channel Evolution",
                  part_of: "t_epic",
                  parent_title: "Unified Channel Roadmap",
                },
              ],
              total_count: 85,
              next_cursor: "chan_p2",
            });
          }

          return json({
            items: [
              {
                id: "d_sub_1",
                title: "Ship paginated history handler",
                phase: "done",
                updated_at: "2026-12-05T03:00:00Z",
                direction_id: "dir_channel",
                direction_label: "Persona Integration & Channel Evolution",
                part_of: "t_epic",
                parent_title: "Unified Channel Roadmap",
              },
              {
                id: "d_uncat_1",
                title: "Clean up ad-hoc reminder note",
                phase: "done",
                updated_at: "2026-12-04T12:00:00Z",
                direction_id: "",
                direction_label: "",
                part_of: "",
                parent_title: "",
              },
            ],
            total_count: 87,
            next_cursor: "all_p2",
          });
        }
        return json({});
      }),
    );

    const onSelectTask = vi.fn();
    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={HISTORY_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={onSelectTask}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div data-testid="detail-slot" />}
        />,
      ),
    );
    await flush();

    // 1. Zero /history calls on initial render while Completed & Cancelled folds are collapsed
    expect(historyCalls).toHaveLength(0);
    expect(detailCalls).toHaveLength(0);
    expect(host.querySelector(".tw-history-chip")).toBeNull();
    expect(host.querySelector('[data-testid="tw-done-folded-note"]')).toBeNull();

    // 2. Clicking ✓ Done 85 on active direction row expands Completed scoped to dir_channel and loads all subtasks
    const dirDoneBtn = host.querySelector<HTMLButtonElement>(
      '[data-testid="tw-direction-done-count"][data-direction-id="dir_channel"]',
    )!;
    act(() => dirDoneBtn.click());
    await flush();

    expect(host.querySelector('[data-testid="tw-done-fold"]')?.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector(".tw-history-chip")).toBeNull();
    expect(host.querySelector('[data-testid="tw-done-folded-note"]')).toBeNull();
    expect(historyCalls).toHaveLength(1);
    expect(historyCalls[0].get("status")).toBe("done");
    expect(historyCalls[0].get("direction")).toBe("dir_channel");

    // Trigger displays full direction label and exact count 85
    const trigger = host.querySelector<HTMLButtonElement>('[data-testid="tw-done-direction-trigger"]')!;
    expect(trigger.getAttribute("data-direction-id")).toBe("dir_channel");
    expect(trigger.querySelector('[data-testid="tw-done-direction-label"]')?.textContent).toBe(
      "Persona Integration & Channel Evolution",
    );
    expect(trigger.querySelector('[data-testid="tw-done-direction-count"]')?.textContent).toContain("85");

    // Subtasks render with ↳ parent attribution and do NOT repeat direction label when scoped to a direction
    const firstRow = host.querySelector<HTMLElement>('[data-tw-task="d_sub_1"]')!;
    expect(firstRow).not.toBeNull();
    expect(firstRow.querySelector('[data-testid="tw-history-parent"]')?.textContent).toBe("↳ Unified Channel Roadmap");
    expect(firstRow.querySelector('[data-testid="tw-history-direction"]')).toBeNull();
    expect(detailCalls).toHaveLength(0);

    // Clicking a completed subtask opens it in the right detail pane
    act(() => firstRow.querySelector<HTMLButtonElement>(".tw-task-row-hit")!.click());
    expect(onSelectTask).toHaveBeenCalledWith("d_sub_1", "team-mgr");

    // 3. Load more appends cursor page 2 and hides button when next_cursor is absent
    const loadMoreBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-done-load-more"]')!;
    expect(loadMoreBtn.textContent).toContain("83");
    act(() => loadMoreBtn.click());
    await flush();
    expect(historyCalls.at(-1)?.get("cursor")).toBe("chan_p2");
    expect(host.querySelector('[data-tw-task="d_sub_3"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-done-load-more"]')).toBeNull();

    // 4. Open direction dropdown menu: lists All directions + named direction + Uncategorized with exact counts
    act(() => trigger.click());
    await flush();
    const menuRadios = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')];
    expect(menuRadios.length).toBe(3);
    expect(menuRadios[0].textContent).toContain("87");
    expect(menuRadios[1].textContent).toContain("Persona Integration & Channel Evolution");
    expect(menuRadios[1].textContent).toContain("85");
    expect(menuRadios[2].textContent).toContain("2");

    // Switch back to All directions -> direction label + parent attribution both appear on subtasks
    act(() => menuRadios[0].click());
    await flush();
    expect(historyCalls.at(-1)?.get("direction")).toBeNull();
    const allViewSub = host.querySelector<HTMLElement>('[data-tw-task="d_sub_1"]')!;
    expect(allViewSub.querySelector('[data-testid="tw-history-direction"]')?.textContent).toBe(
      "Persona Integration & Channel Evolution",
    );
    expect(allViewSub.querySelector('[data-testid="tw-history-parent"]')?.textContent).toBe(
      "↳ Unified Channel Roadmap",
    );

    // Switch to Uncategorized -> passes direction=__uncategorized__
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-done-direction-trigger"]')!.click());
    await flush();
    const uncatRadio = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')].at(-1)!;
    act(() => uncatRadio.click());
    await flush();
    expect(historyCalls.at(-1)?.get("direction")).toBe("__uncategorized__");
    expect(host.querySelector('[data-tw-task="d_uncat_1"]')).not.toBeNull();

    // Switch back to All directions for search test
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-done-direction-trigger"]')!.click());
    await flush();
    act(() => document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')[0].click());
    await flush();

    // 5. Top search input debounces (200ms) and queries /history?q=webhook to find completed subtasks
    vi.useFakeTimers();
    try {
      const searchInput = host.querySelector<HTMLInputElement>('[data-testid="tw-toolbar"] input')!;
      act(() => setInputValue(searchInput, "webhook"));
      await act(async () => {
        vi.advanceTimersByTime(220);
        await Promise.resolve();
      });
    } finally {
      vi.useRealTimers();
    }
    await flush();
    expect(historyCalls.at(-1)?.get("q")).toBe("webhook");
    expect(host.querySelector('[data-tw-task="d_sub_webhook"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-done-fold"]')?.textContent).toContain("1");

    // Clear search resets immediately
    const searchInputAfter = host.querySelector<HTMLInputElement>('[data-testid="tw-toolbar"] input')!;
    act(() => setInputValue(searchInputAfter, ""));
    await flush();

    // 6. Expanding Cancelled fold loads status=cancelled on demand and supports Load more
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-cancelled-fold"]')!.click());
    await flush();
    expect(historyCalls.at(-1)?.get("status")).toBe("cancelled");
    expect(host.querySelector('[data-tw-task="c_sub_1"] [data-testid="tw-history-parent"]')?.textContent).toBe(
      "↳ Unified Channel Roadmap",
    );
    const cancelMoreBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-cancelled-load-more"]')!;
    expect(cancelMoreBtn.textContent).toContain("1");
    act(() => cancelMoreBtn.click());
    await flush();
    expect(historyCalls.at(-1)?.get("cursor")).toBe("cancel_p2");
    expect(host.querySelector('[data-tw-task="c_sub_3"]')).not.toBeNull();
    expect(detailCalls).toHaveLength(0);
  });

  it("smoothly falls back to local board doneTasks/cancelledTasks when an older hub returns 404 for /history (P4-21b)", async () => {
    const FALLBACK_TASKS: TaskSummary[] = [
      {
        id: taskID("f_open"),
        manager: taskManagerID("team-mgr"),
        title: "Open task" as never,
        phase: "working",
        updated_at: "2026-12-05T03:00:00Z",
      },
      {
        id: taskID("f_done_a"),
        manager: taskManagerID("team-mgr"),
        title: "Completed in Release" as never,
        phase: "done",
        updated_at: "2026-12-04T10:00:00Z",
      },
      {
        id: taskID("f_done_b"),
        manager: taskManagerID("team-mgr"),
        title: "Completed in Infra" as never,
        phase: "done",
        updated_at: "2026-12-03T10:00:00Z",
      },
      {
        id: taskID("f_cancel"),
        manager: taskManagerID("team-mgr"),
        title: "Cancelled legacy item" as never,
        phase: "cancelled",
        updated_at: "2026-12-02T10:00:00Z",
      },
    ];

    const FALLBACK_BOARD = {
      status_groups: [
        { key: "in_progress", total_count: 1, visible_count: 1, entries: [{ todo_id: "f_open" }] },
        {
          key: "done",
          total_count: 2,
          visible_count: 2,
          entries: [{ todo_id: "f_done_a", parent_title: "Release Train" }, { todo_id: "f_done_b" }],
        },
        { key: "cancelled", total_count: 1, visible_count: 1, entries: [{ todo_id: "f_cancel" }] },
      ],
      direction_groups: [
        {
          direction_id: "dir_rel",
          label: "Release",
          counts: { needs_you: 0, in_progress: 1, pending_review: 0, waiting: 0, done: 1, total: 2 },
          todo_ids: ["f_open", "f_done_a"],
        },
        {
          direction_id: "dir_infra",
          label: "Infra",
          counts: { needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, done: 1, total: 1 },
          todo_ids: ["f_done_b"],
        },
      ],
      project_groups: [],
      pending_decisions: [],
      sidebar_tree: [],
      counts: {
        needs_you: 0,
        can_wait: 0,
        in_progress: 1,
        pending_review: 0,
        waiting: 0,
        todo: 0,
        someday: 0,
        done: 2,
        cancelled: 1,
        open_total: 1,
      },
    };

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(FALLBACK_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({
            directions: [
              { id: "dir_rel", name: "Release" },
              { id: "dir_infra", name: "Infra" },
            ],
          });
        }
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") return json({ conflicts: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/history") {
          return json({ error: "not found" }, 404);
        }
        return json({});
      }),
    );

    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={FALLBACK_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div data-testid="detail-slot" />}
        />,
      ),
    );
    await flush();

    // Expand Completed: 404 smoothly falls back to local doneTasks without error banner or folded note
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-done-fold"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-done-error"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-done-folded-note"]')).toBeNull();
    expect(host.querySelector('[data-tw-task="f_done_a"]')).not.toBeNull();
    expect(host.querySelector('[data-tw-task="f_done_b"]')).not.toBeNull();
    expect(host.querySelector('[data-tw-task="f_done_a"] [data-testid="tw-history-parent"]')?.textContent).toBe(
      "↳ Release Train",
    );

    // Filter to Release direction in dropdown -> only Release local done task remains
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-done-direction-trigger"]')!.click());
    await flush();
    const releaseOption = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')].find((el) =>
      el.textContent?.includes("Release"),
    )!;
    act(() => releaseOption.click());
    await flush();
    expect(host.querySelector('[data-tw-task="f_done_a"]')).not.toBeNull();
    expect(host.querySelector('[data-tw-task="f_done_b"]')).toBeNull();

    // Expand Cancelled: 404 smoothly falls back to local cancelledTasks
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-cancelled-fold"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-cancelled-error"]')).toBeNull();
    expect(host.querySelector('[data-tw-task="f_cancel"]')).not.toBeNull();
  });

  it("hydrates uncached closed entry titles only on 404 fallback and skips N+1 hydration when /history succeeds (P4-21b)", async () => {
    const ACTIVE_ONLY_TASKS: TaskSummary[] = [
      {
        id: taskID("h_open"),
        manager: taskManagerID("team-mgr"),
        title: "Active work item" as never,
        phase: "working",
        updated_at: "2026-12-05T03:00:00Z",
      },
    ];

    const CLOSED_UNCACHED_BOARD = {
      status_groups: [
        { key: "in_progress", total_count: 1, visible_count: 1, entries: [{ todo_id: "h_open" }] },
        {
          key: "done",
          total_count: 2,
          visible_count: 2,
          entries: [{ todo_id: "h_done_rel" }, { todo_id: "h_done_infra" }],
        },
        {
          key: "cancelled",
          total_count: 1,
          visible_count: 1,
          entries: [{ todo_id: "h_cancel_uncached" }],
        },
      ],
      direction_groups: [
        {
          direction_id: "dir_rel",
          label: "Release",
          counts: { needs_you: 0, in_progress: 1, pending_review: 0, waiting: 0, done: 1, total: 2 },
          todo_ids: ["h_open", "h_done_rel"],
        },
        {
          direction_id: "dir_infra",
          label: "Infra",
          counts: { needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, done: 1, total: 1 },
          todo_ids: ["h_done_infra"],
        },
      ],
      project_groups: [],
      pending_decisions: [],
      sidebar_tree: [],
      counts: {
        needs_you: 0,
        can_wait: 0,
        in_progress: 1,
        pending_review: 0,
        waiting: 0,
        todo: 0,
        someday: 0,
        done: 2,
        cancelled: 1,
        open_total: 1,
      },
    };

    const hydratedDetailCalls: string[] = [];
    const detailPayloads: Record<string, { title: string; updated_at: string; phase: "done" | "cancelled" }> = {
      h_done_rel: {
        title: "Shipped release notes",
        updated_at: "2026-12-04T15:00:00Z",
        phase: "done",
      },
      h_done_infra: {
        title: "Upgraded Postgres image",
        updated_at: "2026-12-04T12:00:00Z",
        phase: "done",
      },
      h_cancel_uncached: {
        title: "Dropped legacy cron job",
        updated_at: "2026-12-03T18:00:00Z",
        phase: "cancelled",
      },
    };

    // Part 1: New hub returns /history 200 -> ZERO single-task detail hydration requests even when board has uncached closed entries.
    let historyMode: "ok" | "404" = "ok";
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(CLOSED_UNCACHED_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({
            directions: [
              { id: "dir_rel", name: "Release" },
              { id: "dir_infra", name: "Infra" },
            ],
          });
        }
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") return json({ conflicts: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/history") {
          if (historyMode === "404") return json({ error: "not found" }, 404);
          const status = url.searchParams.get("status") ?? "done";
          if (status === "cancelled") {
            return json({
              items: [
                {
                  id: "h_cancel_uncached",
                  title: "Dropped legacy cron job",
                  phase: "cancelled",
                  updated_at: "2026-12-03T18:00:00Z",
                  direction_id: "",
                  direction_label: "",
                  part_of: "",
                  parent_title: "",
                },
              ],
              total_count: 1,
            });
          }
          return json({
            items: [
              {
                id: "h_done_rel",
                title: "Shipped release notes",
                phase: "done",
                updated_at: "2026-12-04T15:00:00Z",
                direction_id: "dir_rel",
                direction_label: "Release",
                part_of: "",
                parent_title: "",
              },
              {
                id: "h_done_infra",
                title: "Upgraded Postgres image",
                phase: "done",
                updated_at: "2026-12-04T12:00:00Z",
                direction_id: "dir_infra",
                direction_label: "Infra",
                part_of: "",
                parent_title: "",
              },
            ],
            total_count: 2,
          });
        }
        const detailMatch = /^\/api\/v1\/tasks\/([^/]+)$/.exec(url.pathname);
        if (detailMatch) {
          const id = detailMatch[1]!;
          hydratedDetailCalls.push(id);
          const spec = detailPayloads[id];
          if (spec) {
            return json({
              task: {
                id,
                manager: "team-mgr",
                title: spec.title,
                notes: "",
                phase: spec.phase,
                created_at: "2026-12-01T08:00:00Z",
                updated_at: spec.updated_at,
                done_at: spec.phase === "done" ? spec.updated_at : null,
                quiet: false,
                agents: [],
              },
              criteria: [],
              rounds: [],
              decisions: [],
              links: [],
            });
          }
        }
        return json({});
      }),
    );

    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={ACTIVE_ONLY_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div data-testid="detail-slot" />}
        />,
      ),
    );
    await flush();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-done-fold"]')!.click());
    await flush();
    expect(host.querySelector('[data-tw-task="h_done_rel"]')?.textContent).toContain("Shipped release notes");
    expect(hydratedDetailCalls).toEqual([]);

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-cancelled-fold"]')!.click());
    await flush();
    expect(host.querySelector('[data-tw-task="h_cancel_uncached"]')?.textContent).toContain("Dropped legacy cron job");
    expect(hydratedDetailCalls).toEqual([]);

    // Part 2: Old hub returns /history 404 on a fresh board mount -> expanding folds hydrates uncached titles instead of showing generic "Task".
    act(() => root.unmount());
    root = createRoot(host);
    historyMode = "404";

    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={ACTIVE_ONLY_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div data-testid="detail-slot" />}
        />,
      ),
    );
    await flush();
    expect(hydratedDetailCalls).toEqual([]);

    // Clicking dir_rel's ✓ Done 1 shortcut expands Completed scoped to Release: only h_done_rel is hydrated first.
    const relDoneBtn = host.querySelector<HTMLButtonElement>(
      '[data-testid="tw-direction-done-count"][data-direction-id="dir_rel"]',
    )!;
    act(() => relDoneBtn.click());
    await flush();
    expect(hydratedDetailCalls).toEqual(["h_done_rel"]);
    const doneRelRow = host.querySelector<HTMLElement>('[data-tw-task="h_done_rel"]')!;
    expect(doneRelRow.querySelector('[data-testid="tw-task-title"]')?.textContent).toBe("Shipped release notes");
    expect(doneRelRow.querySelector('[data-testid="tw-history-time"]')?.textContent).toBeTruthy();

    // Switching dropdown to All directions hydrates the remaining visible done entry (h_done_infra) without abort/retry.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-done-direction-trigger"]')!.click());
    await flush();
    act(() => document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')[0]!.click());
    await flush();
    expect(hydratedDetailCalls).toEqual(["h_done_rel", "h_done_infra"]);
    const doneInfraRow = host.querySelector<HTMLElement>('[data-tw-task="h_done_infra"]')!;
    expect(doneInfraRow.querySelector('[data-testid="tw-task-title"]')?.textContent).toBe("Upgraded Postgres image");
    expect(doneInfraRow.querySelector('[data-testid="tw-history-time"]')?.textContent).toBeTruthy();

    // Expanding Cancelled on old hub hydrates h_cancel_uncached and renders its real title and timestamp.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-cancelled-fold"]')!.click());
    await flush();
    expect(hydratedDetailCalls).toEqual(["h_done_rel", "h_done_infra", "h_cancel_uncached"]);
    const cancelledRow = host.querySelector<HTMLElement>('[data-tw-task="h_cancel_uncached"]')!;
    expect(cancelledRow.querySelector('[data-testid="tw-task-title"]')?.textContent).toBe("Dropped legacy cron job");
    expect(cancelledRow.querySelector('[data-testid="tw-history-time"]')?.textContent).toBeTruthy();
  });

  it("keeps desktop left-rail collapse toggle pinned across all Workspace tabs and direction scopes, preserves collapse when opening a task or switching to List view, and omits it on narrow viewports (#24130 P4-23)", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(FULL_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({ manager: "team-mgr", directions: [{ id: "dir_release", name: "Release" }] });
        }
        if (url.pathname === "/api/v1/assistant/repositories") {
          return json({ manager: "team-mgr", repositories: [], catalog_revision: 1 });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") {
          return json({ conflicts: [] });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/decisions") {
          return json({ items: [] });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/merge-train") {
          return json({ entries: [] });
        }
        if (url.pathname === "/api/v1/tasks") {
          return json({ tasks: SAMPLE_TASKS, counts: { open: 2, closed: 0, needs_you: 1 } });
        }
        return json({});
      }),
    );

    const renderBoard = (overrides: Partial<Parameters<typeof TaskWorkspaceBoard>[0]> = {}) => {
      act(() =>
        root.render(
          <TaskWorkspaceBoard
            manager="team-mgr"
            detailManager="team-mgr"
            tasks={SAMPLE_TASKS}
            canWrite
            narrow={false}
            refreshTick={0}
            onSelectTask={vi.fn()}
            onSwitchToBasic={vi.fn()}
            onRefresh={vi.fn()}
            detailPane={<div data-testid="detail-slot" />}
            {...overrides}
          />,
        ),
      );
    };

    renderBoard();
    await flush();

    // 1. Default Overview (Summary) renders the desktop rail toggle immediately (no jump vs Kanban).
    expect(host.querySelector('[data-testid="tw-overview-panel"]')).not.toBeNull();
    const initialToggle = host.querySelector<HTMLButtonElement>('[data-testid="tw-toggle-rail"]');
    expect(initialToggle).not.toBeNull();
    expect(initialToggle?.getAttribute("aria-pressed")).toBe("false");
    expect(initialToggle?.getAttribute("aria-label")).toBe(t("tasks-core.collapse_sidebar"));

    // 2. Switching to Overview (Board/Kanban) and every governance tab keeps tw-toggle-rail present.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-overview-mode-board"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-toggle-rail"]')).not.toBeNull();

    for (const tabId of ["tw-tab-decisions", "tw-tab-conflicts", "tw-tab-mergetrain", "tw-tab-maintenance", "tw-tab-overview"]) {
      act(() => host.querySelector<HTMLButtonElement>(`[data-testid="${tabId}"]`)!.click());
      await flush();
      expect(host.querySelector('[data-testid="tw-toggle-rail"]'), tabId).not.toBeNull();
    }

    // 3. Opening a single Direction canvas keeps tw-toggle-rail across all tabs.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-scope-dir-dir_release"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-workspace-canvas"]')?.getAttribute("data-workspace-scope")).toBe("dir_release");
    for (const tabId of ["tw-tab-overview", "tw-tab-decisions", "tw-tab-conflicts", "tw-tab-mergetrain", "tw-tab-maintenance"]) {
      act(() => host.querySelector<HTMLButtonElement>(`[data-testid="${tabId}"]`)!.click());
      await flush();
      expect(host.querySelector('[data-testid="tw-toggle-rail"]'), `dir:${tabId}`).not.toBeNull();
    }

    // 4. Collapsing left rail collapses .tw-board-pane, hides splitter, and stays collapsed when selecting a task.
    const toggle = host.querySelector<HTMLButtonElement>('[data-testid="tw-toggle-rail"]')!;
    act(() => toggle.click());
    await flush();
    const boardPane = host.querySelector<HTMLElement>(".tw-board-pane")!;
    expect(boardPane.getAttribute("data-collapsed")).toBe("true");
    expect(boardPane.getAttribute("data-rail-animating")).toBe("true");
    expect(boardPane.getAttribute("aria-hidden")).toBe("true");
    expect(boardPane.hasAttribute("inert")).toBe(true);
    expect(host.querySelector('[role="separator"]')).toBeNull();
    expect(toggle.getAttribute("aria-pressed")).toBe("true");
    expect(toggle.getAttribute("aria-label")).toBe(t("tasks-core.expand_sidebar"));

    // Selecting a task must NOT forcibly reopen the collapsed left rail.
    renderBoard({ selectedId: "todo_release", detailPane: null });
    await flush();
    const detailModePane = host.querySelector<HTMLElement>(".tw-board-pane")!;
    expect(detailModePane.getAttribute("data-collapsed")).toBe("true");
    expect(detailModePane.getAttribute("aria-hidden")).toBe("true");
    expect(detailModePane.hasAttribute("inert")).toBe(true);
    expect(host.querySelector('[role="separator"]')).toBeNull();

    // 5. Narrow single-pane viewport never shows desktop rail toggle and keeps rail uncollapsed.
    renderBoard({ selectedId: undefined, narrow: true });
    await flush();
    expect(host.querySelector('[data-testid="tw-toggle-rail"]')).toBeNull();
    expect(host.querySelector<HTMLElement>(".tw-board-pane")?.getAttribute("data-collapsed")).toBe("false");

    // Returning to desktop restores the preserved collapsed preference without losing it on resize.
    renderBoard({ selectedId: undefined, narrow: false });
    await flush();
    expect(host.querySelector<HTMLElement>(".tw-board-pane")?.getAttribute("data-collapsed")).toBe("true");

    // 6. Switching to Core List view picks up the same collapsed state immediately and syncs expansion back.
    act(() => root.render(<TasksBasicPage />));
    await flush();
    const basicPane = host.querySelector<HTMLElement>(".tasks-core-list-pane")!;
    expect(basicPane.getAttribute("data-collapsed")).toBe("true");
    expect(basicPane.getAttribute("aria-hidden")).toBe("true");
    expect(basicPane.hasAttribute("inert")).toBe(true);
    expect(host.querySelector('[role="separator"]')).toBeNull();
    const basicToggle = host.querySelector<HTMLButtonElement>('[data-testid="tasks-toggle-rail"]')!;
    expect(basicToggle).not.toBeNull();
    expect(basicToggle.getAttribute("aria-pressed")).toBe("true");
    act(() => basicToggle.click());
    await flush();
    expect(basicPane.getAttribute("data-collapsed")).toBe("false");
    expect(host.querySelector('[role="separator"]')).not.toBeNull();

    // Returning to Workspace reflects the expanded state.
    renderBoard({ selectedId: undefined, narrow: false });
    await flush();
    expect(host.querySelector<HTMLElement>(".tw-board-pane")?.getAttribute("data-collapsed")).toBe("false");
  });
});
