// @vitest-environment jsdom
// Unit tests for P4-9c: Assistant built-in module switches (GET/PUT /api/v1/assistant/modules)
// and controlled Manager restart (POST /api/v1/managers/{id}/restart) in Settings › Labs › Task Kernel (#19908).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { connectModuleHub, MODULES_FEATURE, registerModule, resetModulesForTest } from "../../core/module-host";
import { forgetModuleSwitches, moduleSwitchedOff } from "../../core/module-switch";
import { setModuleSwitchedOff } from "../../core/module-switch-write";
import { t } from "../../i18n";
import { resetTasksKernelStateForTest, tasksKernelLabsSource } from "../../lib/labs-tasks-kernel";
import { MANAGER_HEADER, resetManagerChoice } from "../../lib/manager-choice";
import { resetRoster, setRoster, type ManagerList } from "../../lib/managers";
import { getState, reset as resetStore, subscribe } from "../../lib/store";
import { isPersonalTodosExplicitlyDisabled, resetPersonalTodosExplicitlyDisabledForTest } from "../../lib/todos-split";
import type { AssistantModulesView } from "./assistant-modules";
import { TasksKernelModules } from "./TasksKernelModules";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const settle = async (ticks = 5) => {
  for (let i = 0; i < ticks; i++) await act(async () => {});
};

const click = async (el: HTMLElement) => {
  act(() => el.click());
  await settle();
};

function setKernelStore(manager: string, enabled = true) {
  Object.assign(getState(), {
    loaded: true,
    features: [MODULES_FEATURE],
    assistant: { manager, tasks_kernel: enabled },
  });
}

function makeRoster(managers: ManagerList["managers"], defaultId = "assistant"): ManagerList {
  return { default: defaultId, managers };
}

beforeEach(() => {
  localStorage.clear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  connectModuleHub(getState, subscribe);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.restoreAllMocks();
  resetTasksKernelStateForTest();
  resetStore();
  resetRoster();
  resetManagerChoice();
  resetModulesForTest();
  forgetModuleSwitches();
  resetPersonalTodosExplicitlyDisabledForTest();
  localStorage.clear();
});

describe("TasksKernelModules (P4-9c)", () => {
  it("loads and persists built-in module switches via GET/PUT /api/v1/assistant/modules with explicit X-Persona-Manager even for default assistant", async () => {
    let view: AssistantModulesView = {
      enabled: [],
      disabled: [],
      opt_in: ["personal-todos", "task-workspace"],
      loaded: [],
      restart_required: false,
    };
    const requests: { method: string; url: string; managerHeader: string | null; body: unknown }[] = [];

    const roster = makeRoster([{ id: "assistant", name: "Personal", online: true, since: "2026-12-02T10:00:00Z" }]);
    setRoster(roster);
    setKernelStore("assistant", true);
    // Simulate a module previously hidden locally in this browser.
    setModuleSwitchedOff("personal-todos", true);
    expect(moduleSwitchedOff("personal-todos")).toBe(true);

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const method = init?.method ?? "GET";
      const managerHeader = new Headers(init?.headers).get(MANAGER_HEADER);
      if (url.endsWith("/api/v1/managers")) return Response.json(roster);
      if (url.endsWith("/api/v1/assistant/modules")) {
        const body = init?.body ? JSON.parse(String(init.body)) : null;
        requests.push({ method, url, managerHeader, body });
        if (method === "PUT") {
          const { module: mod, state } = body as { module: string; state: string };
          if (state === "enabled") {
            view = {
              ...view,
              enabled: [...new Set([...view.enabled, mod])],
              disabled: view.disabled.filter((id) => id !== mod),
              restart_required: true,
            };
          } else {
            view = {
              ...view,
              enabled: view.enabled.filter((id) => id !== mod),
              disabled: [...new Set([...view.disabled, mod])],
              restart_required: true,
            };
          }
        }
        return Response.json(view);
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<TasksKernelModules manager="assistant" />));
    await settle();

    // Initial GET explicitly sends X-Persona-Manager even for default manager "assistant".
    expect(requests[0]).toEqual({
      method: "GET",
      url: "/api/v1/assistant/modules",
      managerHeader: "assistant",
      body: null,
    });

    // Both subordinate switches are directly clickable even though hubServes is false.
    const ptRow = host.querySelector<HTMLElement>('[data-tasks-kernel-module="personal-todos"]')!;
    const twRow = host.querySelector<HTMLElement>('[data-tasks-kernel-module="task-workspace"]')!;
    const ptSwitch = ptRow.querySelector<HTMLButtonElement>('[role="switch"]')!;
    const twSwitch = twRow.querySelector<HTMLButtonElement>('[role="switch"]')!;
    expect(ptSwitch.disabled).toBe(false);
    expect(twSwitch.disabled).toBe(false);
    expect(ptSwitch.getAttribute("aria-checked")).toBe("false");
    expect(twSwitch.getAttribute("aria-checked")).toBe("false");
    expect(ptRow.textContent).toContain(t("settings-labs.module_status_off"));

    // Turning on personal-todos sends strict {"module", "state": "enabled"} + X-Persona-Manager,
    // restores browser local hide, and displays pending-restart guidance.
    await click(ptSwitch);
    expect(requests.at(-1)).toEqual({
      method: "PUT",
      url: "/api/v1/assistant/modules",
      managerHeader: "assistant",
      body: { module: "personal-todos", state: "enabled" },
    });
    expect(ptSwitch.getAttribute("aria-checked")).toBe("true");
    expect(moduleSwitchedOff("personal-todos")).toBe(false);
    expect(ptRow.getAttribute("data-module-pending-restart")).toBe("true");
    expect(ptRow.textContent).toContain(t("settings-labs.module_pending_restart_badge"));
    expect(ptRow.textContent).toContain(t("settings-labs.module_saved_on_pending_restart"));

    const restartBar = host.querySelector<HTMLElement>("[data-manager-restart-bar]")!;
    expect(restartBar.getAttribute("data-restart-required")).toBe("true");
    expect(restartBar.textContent).toContain(t("settings-meta.restart"));
    expect(restartBar.textContent).toContain(t("settings-labs.manager_restart_needed_hint"));

    // Turning personal-todos back off sends strict {"module", "state": "disabled"} and marks only this manager explicitly disabled
    // without touching the browser-global moduleSwitchedOff switch.
    await click(ptSwitch);
    expect(requests.at(-1)).toEqual({
      method: "PUT",
      url: "/api/v1/assistant/modules",
      managerHeader: "assistant",
      body: { module: "personal-todos", state: "disabled" },
    });
    expect(ptSwitch.getAttribute("aria-checked")).toBe("false");
    expect(moduleSwitchedOff("personal-todos")).toBe(false);
    expect(isPersonalTodosExplicitlyDisabled("assistant")).toBe(true);
    expect(isPersonalTodosExplicitlyDisabled("work")).toBe(false);
  });

  it("syncs per-manager explicit disabled state for personal-todos on GET and clears it on re-enable without cross-manager leakage", async () => {
    let view: AssistantModulesView = {
      enabled: [],
      disabled: ["personal-todos"],
      opt_in: ["personal-todos", "task-workspace"],
      loaded: [],
      restart_required: false,
    };
    const roster = makeRoster([
      { id: "assistant", name: "Personal", online: true },
      { id: "work", name: "Work", online: true },
    ]);
    setRoster(roster);
    setKernelStore("assistant", true);

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(roster);
      if (url.endsWith("/api/v1/assistant/modules")) {
        if (init?.method === "PUT") {
          const { module: mod, state } = JSON.parse(String(init.body)) as { module: string; state: string };
          view = state === "enabled"
            ? { ...view, enabled: [mod], disabled: [], restart_required: true }
            : { ...view, enabled: [], disabled: [mod], restart_required: false };
        }
        return Response.json(view);
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<TasksKernelModules manager="assistant" />));
    await settle();

    expect(isPersonalTodosExplicitlyDisabled("assistant")).toBe(true);
    expect(isPersonalTodosExplicitlyDisabled("work")).toBe(false);

    const ptSwitch = host.querySelector<HTMLButtonElement>('[data-tasks-kernel-module="personal-todos"] [role="switch"]')!;
    await click(ptSwitch);
    expect(isPersonalTodosExplicitlyDisabled("assistant")).toBe(false);
    expect(isPersonalTodosExplicitlyDisabled("work")).toBe(false);
  });

  it("disables row during in-flight PUT and rolls back with error alert when PUT fails", async () => {
    const roster = makeRoster([{ id: "assistant", name: "Personal", online: true }]);
    setRoster(roster);
    setKernelStore("assistant", true);

    let rejectPut!: () => void;
    const putPending = new Promise<Response>((resolve) => {
      rejectPut = () => resolve(new Response(JSON.stringify({ error: "settings locked" }), {
        status: 500,
        headers: { "Content-Type": "application/json" },
      }));
    });

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(roster);
      if (url.endsWith("/api/v1/assistant/modules")) {
        if (init?.method === "PUT") return putPending;
        return Response.json({
          enabled: [],
          disabled: [],
          opt_in: ["personal-todos", "task-workspace"],
          loaded: [],
          restart_required: false,
        });
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<TasksKernelModules manager="assistant" />));
    await settle();

    const twRow = host.querySelector<HTMLElement>('[data-tasks-kernel-module="task-workspace"]')!;
    const twSwitch = twRow.querySelector<HTMLButtonElement>('[role="switch"]')!;
    act(() => twSwitch.click());
    await settle(2);

    // While in flight: disabled to prevent double-click and shows busy state.
    expect(twSwitch.disabled).toBe(true);
    expect(twRow.querySelector('[aria-busy="true"]')).not.toBeNull();

    // Fail the write -> switch rolls back to false and surfaces error alert.
    rejectPut();
    await settle();
    expect(twSwitch.disabled).toBe(false);
    expect(twSwitch.getAttribute("aria-checked")).toBe("false");
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("settings locked");
  });

  // One switch splits To-dos (#24893, K1): turning the Task Kernel on here turns Personal To-dos on and restarts the
  // assistant in place, without the confirmation a restart by hand asks for; one the owner turned off stays off.
  it.each([
    { name: "turns Personal To-dos on and restarts the assistant when the Task Kernel is switched on", disabled: [] as string[], puts: 1, restarts: 1 },
    { name: "leaves a Personal To-dos the owner turned off alone", disabled: ["personal-todos"], puts: 0, restarts: 0 },
  ])("$name", async ({ disabled, puts, restarts }) => {
    let modulesView: AssistantModulesView = { enabled: [], disabled, opt_in: ["personal-todos", "task-workspace"], loaded: [], restart_required: false };
    setRoster(makeRoster([{ id: "work", name: "Work Assistant", online: true, since: "2026-12-02T10:00:00Z" }]));
    setKernelStore("work", false);
    registerModule({ id: "personal-todos", feature: "module.personal-todos", title: () => "Personal To-dos", description: () => "Personal To-dos", load: async () => ({}) });
    let modulePuts = 0;
    let restartPosts = 0;
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/assistant") && init?.method === "PUT") return Response.json({ manager: "work", tasks_kernel: true });
      if (url.endsWith("/api/v1/assistant")) return Response.json({ manager: "work", tasks_kernel: false });
      if (url.endsWith("/api/v1/managers")) return Response.json(makeRoster([{ id: "work", name: "Work Assistant", online: true, since: "2026-12-02T10:00:00Z" }]));
      if (url.endsWith("/api/v1/assistant/modules") && init?.method === "PUT") {
        modulePuts++;
        expect(JSON.parse(String(init.body))).toEqual({ module: "personal-todos", state: "enabled" });
        modulesView = { ...modulesView, enabled: ["personal-todos"], restart_required: true };
        return Response.json(modulesView);
      }
      if (url.endsWith("/api/v1/assistant/modules")) return Response.json(modulesView);
      if (url.endsWith("/api/v1/managers/work/restart") && init?.method === "POST") {
        restartPosts++;
        return Response.json({ ok: true, manager: "work", mode: "service" });
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<TasksKernelModules manager="work" />));
    await settle();
    await act(async () => {
      await tasksKernelLabsSource("work").update({ schema_version: 1, id: "assistant-tasks-kernel", revision: "false", changes: { tasks_kernel: true } });
    });
    await settle(10);

    expect(modulePuts).toBe(puts);
    expect(restartPosts).toBe(restarts);
    const bar = host.querySelector<HTMLElement>("[data-manager-restart-bar]")!;
    expect(bar.getAttribute("data-restart-phase")).toBe(restarts ? "restarting" : "idle");
    // no confirmation: the switch was the owner's say
    expect(host.querySelector('[data-testid="manager-restart-confirm"]')).toBeNull();
  });

  it("requires confirmation before POST /api/v1/managers/{id}/restart, waits for reconnect, and reloads modules", async () => {
    let modulesView: AssistantModulesView = {
      enabled: ["personal-todos"],
      disabled: [],
      opt_in: ["personal-todos", "task-workspace"],
      loaded: [],
      restart_required: true,
    };
    let currentRosterState = makeRoster([
      { id: "work", name: "Work Assistant", online: true, since: "2026-12-02T10:00:00Z" },
    ]);
    let restartPosts = 0;
    let moduleGets = 0;

    setRoster(currentRosterState);
    setKernelStore("work", true);
    registerModule({
      id: "personal-todos",
      feature: "module.personal-todos",
      title: () => "Personal To-dos",
      description: () => "Personal To-dos",
      load: async () => ({}),
    });

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(currentRosterState);
      if (url.endsWith("/api/v1/assistant/modules")) {
        moduleGets++;
        expect(new Headers(init?.headers).get(MANAGER_HEADER)).toBe("work");
        return Response.json(modulesView);
      }
      if (url.endsWith("/api/v1/managers/work/restart") && init?.method === "POST") {
        restartPosts++;
        return Response.json({ ok: true, manager: "work", mode: "service" });
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<TasksKernelModules manager="work" />));
    await settle();

    // Displays human-readable manager name from roster.
    expect(host.querySelector('[data-testid="manager-restart-target"]')?.textContent).toContain("Work Assistant");

    // Clicking restart opens inline confirmation without firing POST yet.
    const restartBtn = host.querySelector<HTMLButtonElement>('[data-testid="manager-restart-button"]')!;
    await click(restartBtn);
    expect(restartPosts).toBe(0);
    expect(host.querySelector('[data-testid="manager-restart-confirm"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="manager-restart-status"]')?.textContent).toContain("Work Assistant");

    // Cancel closes confirmation without firing POST.
    await click(host.querySelector<HTMLButtonElement>('[data-testid="manager-restart-cancel"]')!);
    expect(restartPosts).toBe(0);
    expect(host.querySelector('[data-testid="manager-restart-button"]')).not.toBeNull();

    // Open again and confirm -> triggers POST and enters waiting-for-reconnect state.
    await click(host.querySelector<HTMLButtonElement>('[data-testid="manager-restart-button"]')!);
    const getsBeforeRestart = moduleGets;
    await click(host.querySelector<HTMLButtonElement>('[data-testid="manager-restart-confirm"]')!);
    expect(restartPosts).toBe(1);

    const bar = host.querySelector<HTMLElement>("[data-manager-restart-bar]")!;
    expect(bar.getAttribute("data-restart-phase")).toBe("restarting");
    expect(bar.textContent).toContain(t("settings-labs.manager_restart_restarting_badge"));

    // Manager goes offline -> still waiting.
    currentRosterState = makeRoster([
      { id: "work", name: "Work Assistant", online: false, since: "2026-12-02T10:00:00Z" },
    ]);
    act(() => setRoster(currentRosterState));
    await settle();
    expect(bar.getAttribute("data-restart-phase")).toBe("restarting");

    // Manager reconnects with new `since` and loaded personal-todos -> refreshes GET /assistant/modules.
    modulesView = {
      enabled: ["personal-todos"],
      disabled: [],
      opt_in: ["personal-todos", "task-workspace"],
      loaded: ["personal-todos"],
      restart_required: false,
    };
    Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "module.personal-todos"] });
    currentRosterState = makeRoster([
      { id: "work", name: "Work Assistant", online: true, since: "2026-12-02T10:00:08Z" },
    ]);
    act(() => setRoster(currentRosterState));
    await settle();

    expect(moduleGets).toBeGreaterThan(getsBeforeRestart);
    expect(bar.getAttribute("data-restart-phase")).toBe("restarted");
    expect(bar.getAttribute("data-restart-required")).toBe("false");
    expect(bar.textContent).toContain(t("settings-labs.manager_restart_done_badge"));

    const ptRow = host.querySelector<HTMLElement>('[data-tasks-kernel-module="personal-todos"]')!;
    expect(ptRow.getAttribute("data-module-pending-restart")).toBeNull();
    expect(ptRow.textContent).toContain(t("settings-labs.personal_todos_status_active"));
    expect(ptRow.querySelector('[data-testid="personal-todos-open-module"]')).not.toBeNull();
  });

  it.each([
    [409, "not_supervised", "settings-labs.manager_restart_err_not_supervised"],
    [409, "restart_unsupported", "settings-labs.manager_restart_err_restart_unsupported"],
    [409, "manager_quiesced", "settings-labs.manager_restart_err_quiesced"],
    [503, "assistant_offline", "settings-labs.manager_restart_err_offline"],
  ] as const)("maps restart HTTP %i %s to localized readable guidance", async (status, code, expectedKey) => {
    const roster = makeRoster([{ id: "ext-1", name: "Studio Mac", online: true }]);
    setRoster(roster);
    setKernelStore("ext-1", true);

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(roster);
      if (url.endsWith("/api/v1/assistant/modules")) {
        return Response.json({ enabled: [], disabled: [], opt_in: ["personal-todos", "task-workspace"], loaded: [], restart_required: false });
      }
      if (url.endsWith("/api/v1/managers/ext-1/restart") && init?.method === "POST") {
        return new Response(JSON.stringify({ code, error: code }), {
          status,
          headers: { "Content-Type": "application/json" },
        });
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<TasksKernelModules manager="ext-1" />));
    await settle();

    await click(host.querySelector<HTMLButtonElement>('[data-testid="manager-restart-button"]')!);
    await click(host.querySelector<HTMLButtonElement>('[data-testid="manager-restart-confirm"]')!);

    expect(host.querySelector('[data-testid="manager-restart-error"]')?.textContent).toBe(t(expectedKey));
    expect(host.querySelector("[data-manager-restart-bar]")?.getAttribute("data-restart-phase")).toBe("idle");
  });

  it("isolates module states, restart errors, and ignores stale responses when switching managers", async () => {
    const roster = makeRoster([
      { id: "alpha", name: "Alpha", online: true },
      { id: "beta", name: "Beta", online: true },
    ]);
    setRoster(roster);
    setKernelStore("alpha", true);

    let resolveAlpha!: (res: Response) => void;
    const alphaPending = new Promise<Response>((resolve) => {
      resolveAlpha = resolve;
    });

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const target = new Headers(init?.headers).get(MANAGER_HEADER);
      if (url.endsWith("/api/v1/managers")) return Response.json(roster);
      if (url.endsWith("/api/v1/assistant/modules")) {
        if (target === "alpha") return alphaPending;
        if (target === "beta") {
          return Response.json({
            enabled: ["task-workspace"],
            disabled: [],
            opt_in: ["personal-todos", "task-workspace"],
            loaded: ["task-workspace"],
            restart_required: false,
          });
        }
      }
      return new Response("{}", { status: 404 });
    });

    // Mount for alpha (its GET stays pending), then switch to beta before alpha resolves.
    act(() => root.render(<TasksKernelModules manager="alpha" />));
    await settle(2);

    setKernelStore("beta", true);
    act(() => root.render(<TasksKernelModules manager="beta" />));
    await settle();

    // Now resolve the stale alpha response with completely different state.
    resolveAlpha(Response.json({
      enabled: ["personal-todos"],
      disabled: ["task-workspace"],
      opt_in: ["personal-todos", "task-workspace"],
      loaded: [],
      restart_required: true,
    }));
    await settle();

    // Beta's UI must remain intact and unaffected by alpha's late response.
    expect(host.querySelector('[data-testid="manager-restart-target"]')?.textContent).toContain("Beta");
    const ptSwitch = host.querySelector<HTMLButtonElement>('[data-tasks-kernel-module="personal-todos"] [role="switch"]')!;
    const twSwitch = host.querySelector<HTMLButtonElement>('[data-tasks-kernel-module="task-workspace"] [role="switch"]')!;
    expect(ptSwitch.getAttribute("aria-checked")).toBe("false");
    expect(twSwitch.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector("[data-manager-restart-bar]")?.getAttribute("data-restart-required")).toBe("false");
  });

  it("falls back to manager ID when roster does not list the manager and degrades cleanly on 404 /assistant/modules", async () => {
    setRoster(makeRoster([]));
    setKernelStore("custom-mgr", true);

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(makeRoster([]));
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<TasksKernelModules manager="custom-mgr" />));
    await settle();

    expect(host.querySelector('[data-testid="manager-restart-target"]')?.textContent).toContain("custom-mgr");
    expect(host.querySelector('[role="alert"]')).toBeNull();
    // Legacy 404 fallback keeps switches locked when hub does not advertise module.*.
    const ptSwitch = host.querySelector<HTMLButtonElement>('[data-tasks-kernel-module="personal-todos"] [role="switch"]')!;
    expect(ptSwitch.disabled).toBe(true);
  });
});
