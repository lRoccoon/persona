// @vitest-environment jsdom
// The task-workspace module (#19908 P4-6): registers `tasks.page` and `tasks.detail` slots on Core
// `/tasks` and `/tasks/:id`. When the hub omits `module.task-workspace` (default off) or this browser
// switches it off, zero module chunks, zero locale catalogs, and zero `/api/v1/modules/task-workspace/*`
// requests are made, and Core `/tasks` stays completely untouched.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import {
  connectModuleHub,
  enabledSettingsTabs,
  MODULES_FEATURE,
  registerModule,
  resetModulesForTest,
  type ModuleDescriptor,
} from "../../core/module-host";
import { ModuleSettingsPage, forgetModuleSettingsPages } from "../../core/ModuleSettingsPage";
import { forgetModuleSwitches, setModuleSwitchedOff } from "../../core/module-switch";
import { clearTaskCache } from "../../features/tasks";
import { t } from "../../i18n";
import { getState, reset, subscribe } from "../../lib/store";
import { TasksBasicPage } from "../../views/tasks/TasksBasicPage";
import { resetTasksRailCollapsedForTest } from "../../views/tasks/tasks-split-layout";
import { clearWorkspaceCache } from "./api";
import { taskWorkspace } from "./module";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const chunk = vi.fn();
const catalog = vi.fn();

function counted(over: Partial<ModuleDescriptor> = {}): ModuleDescriptor {
  const locales = Object.fromEntries(
    Object.entries(taskWorkspace.locales!).map(([lang, load]) => [lang, () => (catalog(lang), load())]),
  );
  return { ...taskWorkspace, locales, load: () => (chunk(), taskWorkspace.load()), ...over };
}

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

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  connectModuleHub(getState, subscribe);
  localStorage.clear();
  forgetModuleSwitches();
  resetModulesForTest();
  forgetModuleSettingsPages();
  clearTaskCache();
  clearWorkspaceCache();
  resetTasksRailCollapsedForTest();
  chunk.mockClear();
  catalog.mockClear();
  history.replaceState(null, "", "/tasks");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetModulesForTest();
  forgetModuleSettingsPages();
  clearTaskCache();
  clearWorkspaceCache();
  localStorage.clear();
  forgetModuleSwitches();
  vi.unstubAllGlobals();
});

describe("the task-workspace module", () => {
  it("declares its id, hub feature flag module.task-workspace, tasksSlots, settingsTabs, and i18n namespace", () => {
    expect(taskWorkspace.id).toBe("task-workspace");
    expect(taskWorkspace.feature).toBe("module.task-workspace");
    expect(taskWorkspace.tasksSlots).toEqual(["tasks.page", "tasks.detail"]);
    expect(taskWorkspace.settingsTabs?.map((tab) => ({ key: tab.key, group: tab.group, icon: tab.icon }))).toEqual([
      { key: "task-workspace", group: "assistant", icon: "workflow" },
    ]);
    expect(taskWorkspace.i18nNamespaces).toEqual(["task-workspace"]);
    expect(taskWorkspace.navItems ?? []).toEqual([]);
    expect(taskWorkspace.routes ?? []).toEqual([]);
  });

  it("hides the settings tab and loads zero chunks/catalogs/APIs when module.task-workspace is OFF", async () => {
    const requestedPaths: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        requestedPaths.push(new URL(input, "http://hub.example.com").pathname);
        return json({});
      }),
    );

    registerModule(counted());
    Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "tasks_contracts_v1"] });

    expect(enabledSettingsTabs().some((tab) => tab.key === "task-workspace")).toBe(false);

    act(() => root.render(<ModuleSettingsPage tab="task-workspace" />));
    await flush();

    expect(host.textContent).toBe("");
    expect(chunk).not.toHaveBeenCalled();
    expect(catalog).not.toHaveBeenCalled();
    expect(requestedPaths).toEqual([]);
  });

  it("loads zero chunks, zero locale catalogs, and zero workspace API calls when hub omits module.task-workspace", async () => {
    const requestedPaths: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        requestedPaths.push(url.pathname);
        if (url.pathname === "/api/v1/tasks") {
          return json({
            tasks: [
              {
                id: "todo_core_1",
                manager: "default",
                title: "Core flat task",
                phase: "working",
                updated_at: "2026-12-01T10:00:00Z",
              },
            ],
            counts: { open: 1, closed: 0, needs_you: 0 },
          });
        }
        return json({});
      }),
    );

    registerModule(counted());
    Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "tasks_contracts_v1"] });

    act(() => root.render(<TasksBasicPage />));
    await flush();

    expect(host.querySelector('[data-testid="tasks-basic-page"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tasks-flat-list"]')?.textContent).toContain("Core flat task");
    expect(host.querySelector('[data-testid="task-workspace-board"]')).toBeNull();
    expect(host.querySelector('[data-testid="tasks-switch-workspace"]')).toBeNull();
    expect(chunk).not.toHaveBeenCalled();
    expect(catalog).not.toHaveBeenCalled();
    expect(requestedPaths.some((p) => p.includes("task-workspace"))).toBe(false);
  });

  it("loads zero chunks and zero catalogs when switched off in this browser even if hub advertises it", async () => {
    const requestedPaths: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        requestedPaths.push(url.pathname);
        if (url.pathname === "/api/v1/tasks") {
          return json({ tasks: [], counts: { open: 0, closed: 0, needs_you: 0 } });
        }
        return json({});
      }),
    );

    setModuleSwitchedOff("task-workspace", true);
    registerModule(counted());
    Object.assign(getState(), {
      loaded: true,
      features: [MODULES_FEATURE, "tasks_contracts_v1", "module.task-workspace"],
    });

    act(() => root.render(<TasksBasicPage />));
    await flush();

    expect(host.querySelector('[data-testid="tasks-basic-page"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="task-workspace-board"]')).toBeNull();
    expect(chunk).not.toHaveBeenCalled();
    expect(catalog).not.toHaveBeenCalled();
    expect(requestedPaths.some((p) => p.includes("task-workspace"))).toBe(false);
  });

  it("lazily mounts the workspace board and detail context when enabled and allows switching back to flat list", async () => {
    let detailFetches = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/tasks") {
          return json({
            tasks: [
              {
                id: "todo_ws_1",
                manager: "default",
                title: "Ship task workspace board",
                phase: "needs_you",
                updated_at: "2026-12-01T10:00:00Z",
              },
            ],
            counts: { open: 1, closed: 0, needs_you: 1 },
          });
        }
        if (url.pathname === "/api/v1/tasks/todo_ws_1") {
          detailFetches++;
          return json({
            task: {
              id: "todo_ws_1",
              manager: "default",
              title: "Ship task workspace board",
              notes: "",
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
            gates: [],
          });
        }
        if (url.pathname === "/api/v1/tasks/todo_ws_1/timeline") {
          return json({ id: "todo_ws_1", manager: "default", events: [] });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          return json({
            status_groups: [
              {
                key: "needs_you",
                total_count: 1,
                visible_count: 1,
                entries: [{ todo_id: "todo_ws_1" }],
              },
            ],
            direction_groups: [
              {
                direction_id: "dir_arch",
                label: "Tasks Architecture",
                counts: { needs_you: 1, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 1 },
                todo_ids: ["todo_ws_1"],
              },
            ],
            project_groups: [
              {
                key: "dir_arch::repo_web",
                direction_id: "dir_arch",
                label: "persona-web",
                repositories: [{ repo_id: "repo_web", label: "" }],
                todo_ids: ["todo_ws_1"],
                counts: { total: 1, open: 1, needs_you: 1 },
              },
            ],
            sidebar_tree: [],
            counts: {
              needs_you: 1,
              can_wait: 0,
              in_progress: 0,
              pending_review: 0,
              waiting: 0,
              todo: 0,
              someday: 0,
              done: 0,
              cancelled: 0,
              open_total: 1,
            },
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({ manager: "default", directions: [{ id: "dir_arch", name: "Tasks Architecture" }] });
        }
        if (url.pathname === "/api/v1/assistant/repositories") {
          return json({
            manager: "default",
            repositories: [{
              id: "repo_web",
              provider: "github",
              instance_url: "https://github.com",
              path: "nwverse/persona",
              canonical_url: "https://github.com/nwverse/persona",
            }],
            catalog_revision: 1,
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_ws_1") {
          return json({ task_id: "todo_ws_1", part_of: "", children: [] });
        }
        return json({});
      }),
    );

    registerModule(counted());
    Object.assign(getState(), {
      loaded: true,
      features: [MODULES_FEATURE, "tasks_contracts_v1", "module.task-workspace"],
    });

    act(() => root.render(<TasksBasicPage selectedId="todo_ws_1" />));
    await act(async () => {
      await vi.dynamicImportSettled();
    });
    await flush();
    expect(host.querySelector('[data-testid="task-workspace-board"]')).not.toBeNull();

    expect(catalog).toHaveBeenCalledTimes(1);
    expect(chunk).toHaveBeenCalledTimes(1);
    expect(
      host.querySelector('[data-testid="tw-direction-section"][data-direction-id="dir_arch"]')?.textContent,
    ).toContain("Ship task workspace board");
    // Direction is elevated to TaskDetailView's sticky top bar breadcrumb; bound repositories merge into
    // Tier 2 External Sources, and the unified Relations & Orchestration module sits at the bottom after Tier 2.
    expect(host.querySelector('[data-testid="task-detail-breadcrumb"]')?.textContent).toContain("Tasks Architecture");
    const linksEl = host.querySelector('[data-testid="task-links-section"]')!;
    const repository = linksEl.querySelector("[data-repo-header-link]");
    expect(repository?.textContent).toContain("nwverse/persona");
    expect(repository?.getAttribute("href")).toBe("https://github.com/nwverse/persona");
    const slotEl = host.querySelector('[data-testid="task-workspace-detail-context"]')!;
    expect(slotEl).not.toBeNull();
    expect(slotEl.querySelector('[data-testid="tw-orch-btn-hierarchy"]')?.getAttribute("aria-selected")).toBe("true");
    expect(Boolean(linksEl.compareDocumentPosition(slotEl) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);

    // Switch back to minimalist Core flat list, then return to Workspace Board via SegmentedTrack switcher.
    // The mounted TaskDetailView node is preserved across both switches with zero detail re-fetches!
    const detailNodeBefore = host.querySelector('[data-testid="task-detail-view"]');
    expect(detailNodeBefore).not.toBeNull();
    const fetchesBeforeSwitch = detailFetches;
    expect(host.querySelector('[data-testid="tasks-view-switcher"]')?.textContent).toContain(
      t("tasks-core.view_workspace"),
    );
    expect(host.querySelector('[data-testid="tasks-view-switcher"]')?.textContent).toContain(
      t("tasks-core.view_list"),
    );

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-switch-basic"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tasks-basic-page"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tasks-switch-workspace"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="task-detail-view"]')).toBe(detailNodeBefore);
    expect(detailFetches).toBe(fetchesBeforeSwitch);

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tasks-switch-workspace"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="task-workspace-board"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="task-detail-view"]')).toBe(detailNodeBefore);
    expect(detailFetches).toBe(fetchesBeforeSwitch);

    // Collapsing the left rail from TaskDetailView collapses TaskWorkspaceBoard's rail smoothly
    // and stays synchronized across Workspace <-> List mode switches.
    const detailRailToggle = host.querySelector<HTMLButtonElement>('[data-testid="tasks-toggle-rail"]')!;
    expect(detailRailToggle).not.toBeNull();
    expect(detailRailToggle.getAttribute("aria-pressed")).toBe("false");
    act(() => detailRailToggle.click());
    await flush();
    expect(detailRailToggle.getAttribute("aria-pressed")).toBe("true");
    const wsPane = host.querySelector<HTMLElement>(".tw-board-pane")!;
    expect(wsPane.getAttribute("data-collapsed")).toBe("true");
    expect(wsPane.getAttribute("data-rail-animating")).toBe("true");

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-switch-basic"]')!.click());
    await flush();
    expect(host.querySelector<HTMLElement>(".tasks-core-list-pane")?.getAttribute("data-collapsed")).toBe("true");
    expect(host.querySelector('[data-testid="tasks-toggle-rail"]')?.getAttribute("aria-pressed")).toBe("true");

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tasks-switch-workspace"]')!.click());
    await flush();
    expect(host.querySelector<HTMLElement>(".tw-board-pane")?.getAttribute("data-collapsed")).toBe("true");
    resetTasksRailCollapsedForTest();
  });
});
