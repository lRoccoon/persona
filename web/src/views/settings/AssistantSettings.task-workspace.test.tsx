// @vitest-environment jsdom
// Legacy Assistant Settings owns Repositories with Task Workspace on or off.
// Workspace naming and direction notes move to Task Workspace when it is active.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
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

vi.mock("../../ui/Markdown", () => ({ Markdown: () => null }));
vi.mock("./ModelProfiles", () => ({ ModelProfiles: () => null }));
vi.mock("../../lib/managers", () => ({
  useRoster: () => ({ default: "assistant", managers: [{ id: "assistant", name: "Personal" }, { id: "work", name: "Work" }] }),
  managerOrder: (r: { managers: unknown[] }) => r.managers,
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("./Skills", () => ({ SkillsGroup: () => null }));

import { connectModuleHub, MODULES_FEATURE, registerModule, resetModulesForTest } from "../../core/module-host";
import { forgetModuleSwitches, setModuleSwitchedOff } from "../../core/module-switch";
import { initI18n, t } from "../../i18n";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { getState, reset as resetStore, subscribe } from "../../lib/store";
import { AssistantSettings } from "./AssistantSettings";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const json = (value: unknown) => Promise.resolve(new Response(JSON.stringify(value), {
  status: 200,
  headers: { "Content-Type": "application/json" },
}));

const flush = async () => {
  for (let i = 0; i < 10; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

beforeAll(async () => {
  await Promise.all([
    import("../../ui/WorkspaceNaming"),
    import("./Repositories"),
    import("./OutboundMessages"),
    import("./StandingAuthorizations"),
  ]);
});

beforeEach(async () => {
  await initI18n("en");
  connectModuleHub(getState, subscribe);
  localStorage.clear();
  forgetModuleSwitches();
  resetModulesForTest();
  resetStore();
  resetManagerChoice();
  setRosterDefault("assistant");
  // Core-only lane (#13932): register the module's identity through the host
  // with a synthetic descriptor instead of importing src/modules/task-workspace.
  registerModule({
    id: "task-workspace",
    feature: "module.task-workspace",
    title: () => "Task Workspace",
    description: () => "Task Workspace",
    load: async () => ({}),
  });
  history.replaceState(null, "", "/settings?tab=persona");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetStore();
  resetModulesForTest();
  forgetModuleSwitches();
  resetManagerChoice();
  localStorage.clear();
  vi.unstubAllGlobals();
});

function stubAssistantFetch(opts: { tasks_kernel?: boolean; manager?: string } = {}) {
  const writes: { path: string; body: unknown }[] = [];
  const mgr = opts.manager ?? "assistant";
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://hub.example.com");
    if (url.pathname === "/api/v1/assistant") {
      if (init?.method === "PUT") {
        const body = JSON.parse(String(init.body));
        writes.push({ path: url.pathname, body });
        return json({
          manager: mgr,
          tasks_kernel: opts.tasks_kernel,
          workspace_naming_version: "workspace-naming/v1",
          task_workspace_preference: body.task_workspace_preference ?? "prefer-existing",
          default_permission_mode: "plan",
          main_tasks_quiet: true,
          main_background_folded: true,
          task_lessons: true,
          notes: "About me",
        });
      }
      return json({
        manager: mgr,
        tasks_kernel: opts.tasks_kernel,
        workspace_naming_version: "workspace-naming/v1",
        task_workspace_preference: "prefer-existing",
        default_permission_mode: "plan",
        main_tasks_quiet: true,
        main_background_folded: true,
        task_lessons: true,
        notes: "About me",
      });
    }
    if (url.pathname === "/api/v1/assistant/leaders") {
      return json({ leaders: [{ id: "dir_1", name: "Main Direction" }] });
    }
    if (url.pathname === "/api/v1/assistant/repositories") {
      return json({
        manager: mgr,
        catalog_revision: 1,
        supports_repository_references: true,
        repositories: [{
          id: "repo_1",
          provider: "github",
          instance_url: "https://github.com",
          path: "nwverse/persona",
          canonical_url: "https://github.com/nwverse/persona",
          name: "Persona",
          verification_status: "verified",
          verified_at: "2026-12-01T09:00:00Z",
        }],
      });
    }
    if (url.pathname === "/api/v1/assistant/repositories/providers") {
      return json({ manager: mgr, providers: [] });
    }
    if (url.pathname === "/api/v1/tasks") return json({ tasks: [] });
    if (url.pathname === "/api/v1/memory") return json({ files: [] });
    if (url.pathname === "/api/v1/outbound-messages") return json({ messages: [] });
    if (url.pathname === "/api/v1/standing-authorizations") return json({ authorizations: [] });
    return json({});
  }));
  return { writes };
}

describe("AssistantSettings transitional convergence for task-workspace", () => {
  it("opens repositories in Assistant Settings when Task Workspace is active", async () => {
    const { writes } = stubAssistantFetch({ tasks_kernel: true });
    Object.assign(getState(), {
      loaded: true,
      features: [MODULES_FEATURE, "module.task-workspace"],
    });
    history.replaceState(null, "", "/settings?tab=persona#repositories");

    act(() => root.render(<AssistantSettings />));
    await flush();

    expect(host.querySelector('[data-settings-group="workspace-naming"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="direction-notes"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="repositories"] [data-repository="repo_1"]')).not.toBeNull();
    expect(host.querySelector('[data-task-workspace-enable-cta]')).toBeNull();

    // Single lightweight link pointing to Settings › Task Workspace
    const movedLink = host.querySelector<HTMLAnchorElement>('[data-task-workspace-moved]');
    expect(movedLink).not.toBeNull();
    expect(movedLink?.getAttribute("href")).toBe("/settings?tab=task-workspace");

    // All other Assistant settings stay intact
    expect(host.querySelector('[data-settings-group="dispatch-tasks"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="start-requested"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="workspace-preference"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="default-permissions"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="knows"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="task-lessons"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="runs-on"]')).not.toBeNull();

    // Independent task_workspace_preference write to /assistant stays compatible
    const prefSelect = host.querySelector<HTMLSelectElement>(
      `select[aria-label="${t("settings-assistantsettings.workspace_preference")}"]`,
    )!;
    act(() => {
      prefSelect.value = "prefer-new";
      prefSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(writes).toContainEqual({
      path: "/api/v1/assistant",
      body: { task_workspace_preference: "prefer-new" },
    });
  });

  it("keeps all 3 sections and shows a Labs enablement CTA when task-workspace is OFF, auto-expanding #repositories", async () => {
    stubAssistantFetch({ tasks_kernel: false });
    Object.assign(getState(), {
      loaded: true,
      features: [MODULES_FEATURE],
    });
    history.replaceState(null, "", "/settings?tab=persona#repositories");

    act(() => root.render(<AssistantSettings />));
    await flush();

    expect(host.querySelector('[data-task-workspace-moved]')).toBeNull();
    expect(host.querySelector('[data-settings-group="workspace-naming"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="direction-notes"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="repositories"]')).not.toBeNull();
    // Auto-expanded on #repositories so saved repos are visible right away
    expect(host.querySelector('[data-repository="repo_1"]')).not.toBeNull();

    const enableCta = host.querySelector<HTMLAnchorElement>('[data-task-workspace-enable-cta]');
    expect(enableCta).not.toBeNull();
    expect(enableCta?.getAttribute("href")).toBe("/settings?tab=labs#configuration-assistant-tasks-kernel-tasks_kernel");
  });

  it("keeps all 3 sections when tasks_kernel is ON but task-workspace is switched off in this browser", async () => {
    stubAssistantFetch({ tasks_kernel: true });
    setModuleSwitchedOff("task-workspace", true);
    Object.assign(getState(), {
      loaded: true,
      features: [MODULES_FEATURE, "module.task-workspace"],
    });

    act(() => root.render(<AssistantSettings />));
    await flush();

    expect(host.querySelector('[data-task-workspace-moved]')).toBeNull();
    expect(host.querySelector('[data-settings-group="workspace-naming"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="direction-notes"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="repositories"]')).not.toBeNull();
    expect(host.querySelector('[data-task-workspace-enable-cta]')).not.toBeNull();
  });

  it("focuses the default-permissions select when revealed via #default-permissions", async () => {
    stubAssistantFetch({ tasks_kernel: true });
    Object.assign(getState(), {
      loaded: true,
      features: [MODULES_FEATURE, "module.task-workspace"],
    });

    act(() => root.render(<AssistantSettings revealAnchor="default-permissions" />));
    await flush();

    const select = host.querySelector<HTMLSelectElement>('[data-settings-row="default-permissions"] select');
    expect(select).not.toBeNull();
    expect(document.activeElement).toBe(select);
  });
});
