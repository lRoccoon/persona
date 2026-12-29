// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import enQuickStart from "../../i18n/locales/en/settings-quickstart.json";
import jaQuickStart from "../../i18n/locales/ja/settings-quickstart.json";
import zhQuickStart from "../../i18n/locales/zh-Hans/settings-quickstart.json";
import { setToken } from "../../lib/api";
import { chooseManager, MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { applyCompleteSessions, getState, reset as resetStore } from "../../lib/store";
import { CategoryContent } from "./CategoryContent";
import { QuickStartSetupSection } from "./QuickStartSetupSection";
import type { CapabilityMatrix, OnboardingReply, OnboardPresetCatalog, OnboardPresetDiff } from "./quick-start-api";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const flush = async (n = 8) => {
  for (let i = 0; i < n; i++) await act(async () => { await Promise.resolve(); });
};
const headerOf = (init: RequestInit | undefined, name: string) => new Headers(init?.headers).get(name);
const isPost = (init?: RequestInit) => (init?.method ?? "GET").toUpperCase() === "POST";
const DEFAULT_UNDO = {
  changes: [
    { key: "assistant.readonly_mode", before: { kind: "text", text: "sandbox" }, after: { kind: "text", text: "prompt" } },
    { key: "assistant.autopull_idle_directions", before: { kind: "boolean" }, after: { kind: "boolean", boolean: true } },
  ],
};
const CONDITIONAL_CONFLICTS = [
  { key: "assistant.readonly_mode", expected: { kind: "text", text: "prompt" }, actual: { kind: "unset" } },
  { key: "assistant.autopull_idle_directions", expected: { kind: "boolean", boolean: true }, actual: { kind: "boolean" } },
];

const CATALOG: OnboardPresetCatalog = {
  presets: [
    { id: "daily", settings: [{ key: "assistant.task_workspace_preference", value: { kind: "text", text: "prefer-existing" } }, { key: "assistant.auto_supervision_mode", value: { kind: "text", text: "outcomes" } }, { key: "assistant.autopull_idle_directions", value: { kind: "boolean" } }] },
    { id: "development", settings: [{ key: "assistant.task_workspace_preference", value: { kind: "text", text: "prefer-new" } }] },
    { id: "multi_machine", settings: [{ key: "assistant.auto_supervision_mode", value: { kind: "text", text: "all" } }] },
    { id: "read_only", settings: [{ key: "assistant.readonly_mode", value: { kind: "text", text: "sandbox" } }, { key: "assistant.auto_supervision_mode", value: { kind: "text", text: "off" } }, { key: "assistant.autopull_idle_directions", value: { kind: "boolean" } }] },
  ],
};

const MATRIX_MIXED: CapabilityMatrix = {
  version: 1, state: "blocked",
  capabilities: [
    { id: "model", state: "ok" },
    { id: "launcher", state: "blocked", code: "no_launcher", next: "install_launcher" },
    { id: "hub", state: "degraded", code: "hub_offline", next: "reconnect_hub", queued: true },
    { id: "push", state: "ok" },
    { id: "channel", state: "degraded", code: "no_channel", next: "connect_channel" },
  ],
};

const onboardingReply = (
  status: OnboardingReply["state"]["status"],
  nextStep?: OnboardingReply["state"]["next_step_id"],
  overrides: Partial<Record<"computer" | "claude" | "model" | "first_message", "pending" | "completed" | "skipped">> = {},
  enabled = true,
  ownerId = "assistant-a",
): OnboardingReply => ({
  duplicate: false,
  state: {
    version: 1, enabled, owner_id: ownerId, status, ...(nextStep ? { next_step_id: nextStep } : {}),
    steps: (["computer", "claude", "model", "first_message"] as const).map((id) => ({ id, status: overrides[id] ?? "pending" })),
    receipts: status === "not_started" ? [] : [{ id: "step-1", device_id: "user-a", action: "start", created_at: "2026-01-01T00:00:00Z" }],
  },
});

beforeEach(async () => {
  localStorage.clear(); resetManagerChoice(); setRosterDefault("assistant-a"); setToken("s1", "s1");
  await initI18n("en");
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount()); host.remove(); resetManagerChoice(); setToken(""); localStorage.clear(); resetStore();
  window.history.replaceState(null, "", "/");
  vi.restoreAllMocks(); vi.unstubAllGlobals(); await initI18n("zh-Hans");
});

describe("QuickStartSetupSection", () => {
  it("hides quietly on legacy 404 hubs and when all opt-in switches are off", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => json({ error: "not found" }, 404)));
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    expect(host.innerHTML).toBe("");

    act(() => root.unmount());
    root = createRoot(host);
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboard-presets")) return json({ error: "unavailable" }, 503);
      if (p.endsWith("/capability-matrix")) return json({ error: "not found" }, 404);
      return p.endsWith("/onboarding") ? json(onboardingReply("not_started", undefined, {}, false)) : json({}, 404);
    }));
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    expect(host.innerHTML).toBe("");
  });

  it("shows a first-load preset error with retry when it is the only available slice", async () => {
    let failPresets = true;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboard-presets")) return failPresets ? json({ error: "s1" }, 500) : json(CATALOG);
      return json({ error: "s2" }, 404);
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    expect(host.querySelector('[data-quickstart-section="active"]')).not.toBeNull();
    expect(host.querySelector("[data-presets-error]")).not.toBeNull();

    failPresets = false;
    await act(async () => host.querySelector<HTMLButtonElement>("[data-presets-error] button")!.click());
    await flush();
    expect(host.querySelector("[data-presets-error]")).toBeNull();
    expect(host.querySelectorAll("[data-preset-card]")).toHaveLength(4);
  });

  it("keeps the only ready matrix visible with retry after a refresh error", async () => {
    let failMatrix = false;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/capability-matrix")) return failMatrix ? json({ error: "s1" }, 500) : json(MATRIX_MIXED);
      return json({ error: "s2" }, 404);
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    expect(host.querySelector('[data-matrix-overall="blocked"]')).not.toBeNull();

    failMatrix = true;
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-refresh"]')!.click());
    await flush();
    expect(host.querySelector('[data-quickstart-section="active"]')).not.toBeNull();
    expect(host.querySelector("[data-matrix-error]")).not.toBeNull();

    failMatrix = false;
    await act(async () => host.querySelector<HTMLButtonElement>("[data-matrix-error] button")!.click());
    await flush();
    expect(host.querySelector("[data-matrix-error]")).toBeNull();
    expect(host.querySelector('[data-matrix-overall="blocked"]')).not.toBeNull();
  });

  it("renders honest read-only state on 403 answer-only access", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => json({ error: "answer only" }, 403)));
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    expect(host.querySelector('[data-quickstart-readonly="true"]')?.textContent).toBe("Read-only");
    expect(host.querySelector("[data-preset-card]")).toBeNull();
    expect(host.querySelector('[data-testid="onboarding-start"]')).toBeNull();
  });

  it("previews diff, sends conditional before/after changes, rolls back apply errors, confirms apply with reversible undo, and handles 403 apply", async () => {
    let applyMode: "fail" | "ok" | "forbid" | "undo_fail" = "fail";
    const calls: { path: string; method: string; body?: unknown }[] = [];
    const readOnlyChanges = [
      { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
      { key: "assistant.autopull_idle_directions", before: { kind: "boolean", boolean: true }, after: { kind: "boolean" } },
    ];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const p = new URL(String(input), "http://localhost").pathname;
      const method = (init?.method ?? "GET").toUpperCase();
      const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
      calls.push({ path: p, method, body });
      if (p.endsWith("/assistant")) return json({ manager: "assistant-a" });
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/onboard-presets/conditional-apply")) {
        if (!isPost(init)) return json({ version: 2 });
        if (applyMode === "forbid") return json({ error: "paired device required" }, 403);
        if (applyMode === "fail") return json({ error: "write failed" }, 500);
        if (applyMode === "undo_fail") return json({ error: "undo failed" }, 500);
        const isUndo = body?.changes?.[0]?.before?.text === "sandbox";
        return json({ applied: true, undo: isUndo ? { changes: readOnlyChanges } : DEFAULT_UNDO });
      }
      if (p.endsWith("/capability-matrix")) return json({}, 404);
      if (p.endsWith("/onboarding")) return json(onboardingReply("not_started", undefined, {}, false));
      if (p.endsWith("/onboard-presets/preview")) {
        return json(body?.preset === "daily" ? { preset: CATALOG.presets[0], changes: [] } : { preset: CATALOG.presets[3], changes: readOnlyChanges });
      }
      return json({}, 404);
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    expect(host.querySelectorAll("[data-preset-card]")).toHaveLength(4);

    // Zero-diff preview shows already-matches state without apply button.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="daily"]')!.click());
    await flush();
    expect(host.querySelector('[data-preview-count="0"]')?.textContent).toBe("Already matches");
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')).toBeNull();

    // Preview read_only decodes Go omitempty boolean false -> "Off".
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    const boolRow = host.querySelector('[data-preview-diff="assistant.autopull_idle_directions"]');
    expect(boolRow?.textContent).toContain("On");
    expect(boolRow?.textContent).toContain("Off");

    // Failed apply rolls back cleanly: stays on preview, no applied banner, shows alert, never falls back to legacy /apply.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush();
    expect(host.querySelector("[data-preset-apply-error]")?.textContent).toContain("Could not apply preset");
    expect(host.querySelector("[data-preset-applied]")).toBeNull();
    expect(calls.some((c) => c.path.endsWith("/onboard-presets/apply"))).toBe(false);

    // Successful apply sends exact per-field before/after changes and closes preview with reversible Undo.
    applyMode = "ok";
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush();
    const applyCall = calls.filter((c) => c.method === "POST" && c.path.endsWith("/onboard-presets/conditional-apply")).at(-1);
    expect(applyCall?.body).toEqual({
      changes: [
        { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
        { key: "assistant.autopull_idle_directions", before: { kind: "boolean", boolean: true }, after: { kind: "boolean" } },
      ],
    });
    expect(host.querySelector('[data-preset-applied="read_only"]')).not.toBeNull();
    expect(host.querySelector("[data-preset-preview]")).toBeNull();

    // A failed undo keeps the applied banner and exposes the error beside a working retry.
    applyMode = "undo_fail";
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-undo"]')!.click());
    await flush();
    expect(host.querySelector("[data-preset-apply-error]")?.textContent).toContain("undo failed");
    expect(host.querySelector('[data-preset-applied="read_only"]')).not.toBeNull();

    // Retrying undo posts the exact server undo payload verbatim and consumes the handle.
    applyMode = "ok";
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-undo"]')!.click());
    await flush();
    const undoCall = calls.filter((c) => c.method === "POST" && c.path.endsWith("/onboard-presets/conditional-apply")).at(-1);
    expect(undoCall?.body).toEqual(DEFAULT_UNDO);
    expect(host.querySelector("[data-preset-applied]")).toBeNull();
    expect(host.querySelector('[data-testid="preset-undo"]')).toBeNull();
    expect(calls.some((c) => c.path.endsWith("/onboard-presets/apply"))).toBe(false);

    // 403 on apply transitions cleanly to read-only notice.
    applyMode = "forbid";
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush();
    expect(host.querySelector('[data-preset-apply-readonly="true"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')).toBeNull();
  });

  it("renders capability matrix states and never displays 0% for unknown or error states", async () => {
    const onIntegrations = vi.fn();
    let matrixFails = false;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/capability-matrix")) return matrixFails ? json({ error: "temporary" }, 500) : json(MATRIX_MIXED);
      return p.endsWith("/onboarding") ? json(onboardingReply("not_started", undefined, {}, false)) : json({}, 404);
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={onIntegrations} />));
    await flush();
    expect(host.querySelector('[data-matrix-overall="blocked"]')?.textContent).toBe("Setup needed");
    expect(host.querySelector('[data-capability-row="model"]')?.getAttribute("data-capability-state")).toBe("ok");
    expect(host.querySelector('[data-capability-row="hub"] [data-capability-queued="true"]')?.textContent).toBe("Work queued");
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="capability-action-channel"]')!.click());
    expect(onIntegrations).toHaveBeenCalledTimes(1);
    expect(host.textContent).not.toContain("0%");

    matrixFails = true;
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-refresh"]')!.click());
    await flush();
    expect(host.querySelector('[data-matrix-overall="unknown"]')?.textContent).toBe("Not checked");
    expect(host.querySelector("[data-matrix-error]")).not.toBeNull();
    expect(host.textContent).not.toContain("0%");
  });

  it("runs onboarding start/complete/skip, resumes on remount, reconciles 409 conflicts, and retries with same receipt", async () => {
    let current = onboardingReply("not_started");
    let failCompleteOnce = true;
    let conflictOnSkip = false;
    let failOnboardingReadOnce = false;
    const receipts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const p = new URL(String(input), "http://localhost").pathname;
      const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
      if (p.endsWith("/onboard-presets")) return json({}, 503);
      if (p.endsWith("/capability-matrix")) return json({}, 404);
      if (p.endsWith("/onboarding")) {
        if (failOnboardingReadOnce) { failOnboardingReadOnce = false; return json({ error: "read failed" }, 500); }
        return json(current);
      }
      if (p.endsWith("/onboarding/start")) {
        expect(body.device_id && body.receipt_id).toBeTruthy();
        return json((current = onboardingReply("in_progress", "computer")));
      }
      if (p.endsWith("/onboarding/complete")) {
        receipts.push(body.receipt_id);
        if (failCompleteOnce) { failCompleteOnce = false; return json({ error: "transient" }, 500); }
        return json((current = onboardingReply("in_progress", "claude", { computer: "completed" })));
      }
      if (p.endsWith("/onboarding/skip")) {
        if (conflictOnSkip) {
          conflictOnSkip = false;
          current = current.state.next_step_id === "model"
            ? onboardingReply("in_progress", "first_message", { computer: "completed", claude: "completed", model: "completed" })
            : onboardingReply("in_progress", "model", { computer: "completed", claude: "completed" });
          return json({ error: "already settled" }, 409);
        }
        return json((current = onboardingReply("in_progress", "first_message", { computer: "completed", claude: "completed", model: "skipped" })));
      }
      return json({}, 404);
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="onboarding-start"]')!.click());
    await flush();
    expect(host.querySelector('[data-onboarding-step="computer"]')?.getAttribute("aria-current")).toBe("step");

    // Failed complete rolls back busy state and retries with the identical receipt_id.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="onboarding-complete-computer"]')!.click());
    await flush();
    expect(host.querySelector("[data-onboarding-error]")).not.toBeNull();
    expect(host.querySelector('[data-onboarding-step="computer"]')?.getAttribute("data-step-status")).toBe("pending");
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="onboarding-complete-computer"]')!.click());
    await flush();
    expect(receipts).toHaveLength(2);
    expect(receipts[0]).toBe(receipts[1]);
    expect(host.querySelector('[data-onboarding-step="claude"]')?.getAttribute("aria-current")).toBe("step");

    // Cross-device remount automatically resumes at saved step with resumed copy.
    act(() => root.unmount());
    root = createRoot(host);
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    expect(host.textContent).toContain("Resumed automatically");
    expect(host.querySelector('[data-onboarding-step="claude"]')?.getAttribute("aria-current")).toBe("step");

    // 409 conflict refreshes authoritative progress from another device.
    conflictOnSkip = true;
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="onboarding-skip-claude"]')!.click());
    await flush();
    expect(host.querySelector("[data-onboarding-notice]")?.textContent).toContain("another device");
    expect(host.querySelector('[data-onboarding-step="model"]')?.getAttribute("aria-current")).toBe("step");

    // A failed conflict refresh keeps the last confirmed step and never claims it refreshed.
    conflictOnSkip = true;
    failOnboardingReadOnce = true;
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="onboarding-skip-model"]')!.click());
    await flush();
    expect(host.querySelector("[data-onboarding-error]")).not.toBeNull();
    expect(host.querySelector("[data-onboarding-notice]")).toBeNull();
    expect(host.querySelector('[data-onboarding-step="model"]')?.getAttribute("aria-current")).toBe("step");
  });

  it("aborts in-flight requests, clears state on assistant switch, blocks ABA stale commits, and reloads on credential change", async () => {
    const signals: { manager: string; signal?: AbortSignal | null }[] = [];
    const resolvers: (() => void)[] = [];
    let aFetchCount = 0;

    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const p = new URL(String(input), "http://localhost").pathname;
      const mgr = headerOf(init, MANAGER_HEADER) ?? "assistant-a";
      signals.push({ manager: mgr, signal: init?.signal });
      if (p.endsWith("/onboard-presets")) return Promise.resolve(json(CATALOG));
      if (p.endsWith("/capability-matrix")) return Promise.resolve(json({}, 404));
      if (p.endsWith("/onboarding")) {
        if (mgr === "assistant-a") {
          if (++aFetchCount === 1) {
            return new Promise<Response>((resolve) => {
              resolvers.push(() => resolve(json(onboardingReply("in_progress", "computer", {}, true, "assistant-a"))));
            });
          }
          return Promise.resolve(json(onboardingReply("in_progress", "first_message", { computer: "completed", claude: "completed", model: "completed" }, true, "assistant-a")));
        }
        return Promise.resolve(json(onboardingReply("in_progress", "model", { computer: "completed", claude: "completed" }, true, "assistant-b")));
      }
      return Promise.resolve(json({}, 404));
    }));

    await act(async () => root.render(<QuickStartSetupSection onIntegrations={() => {}} />));
    await flush(3);
    await act(async () => { chooseManager("assistant-b"); });
    await flush();
    expect(signals.some((s) => s.manager === "assistant-a" && s.signal?.aborted)).toBe(true);
    expect(host.querySelector('[data-quickstart-manager="assistant-b"]')).not.toBeNull();
    expect(host.querySelector('[data-onboarding-step="model"]')?.getAttribute("aria-current")).toBe("step");

    // ABA: assistant-b -> assistant-a loads fresh gen-3 state; late gen-1 resolve is ignored.
    await act(async () => { chooseManager("assistant-a"); });
    await flush();
    expect(host.querySelector('[data-onboarding-step="first_message"]')?.getAttribute("aria-current")).toBe("step");
    await act(async () => { resolvers.forEach((fn) => fn()); });
    await flush();
    expect(host.querySelector('[data-onboarding-step="first_message"]')?.getAttribute("aria-current")).toBe("step");

    // Credential rotation triggers fresh reload under the new token.
    const beforeCount = signals.length;
    await act(async () => { setToken("s2", "s2"); });
    await flush();
    expect(signals.length).toBeGreaterThan(beforeCount);
  });

  it("keeps preset and onboarding writes independent while both are in flight", async () => {
    let finishApply: (() => void) | undefined;
    let finishStart: (() => void) | undefined;
    let applySignal: AbortSignal | null | undefined;
    const changes = [
      { key: "assistant.autopull_idle_directions", before: { kind: "boolean", boolean: true }, after: { kind: "boolean" } },
    ];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/assistant")) return Promise.resolve(json({ manager: "assistant-a" }));
      if (p.endsWith("/onboard-presets")) return Promise.resolve(json(CATALOG));
      if (p.endsWith("/onboard-presets/conditional-apply")) {
        if (!isPost(init)) return Promise.resolve(json({ version: 2 }));
        applySignal = init?.signal;
        return new Promise<Response>((resolve) => {
          finishApply = () => resolve(json({ applied: true, undo: DEFAULT_UNDO }));
        });
      }
      if (p.endsWith("/capability-matrix")) return Promise.resolve(json({}, 404));
      if (p.endsWith("/onboarding")) return Promise.resolve(json(onboardingReply("not_started")));
      if (p.endsWith("/onboard-presets/preview")) {
        return Promise.resolve(json({ preset: CATALOG.presets[3], changes }));
      }
      if (p.endsWith("/onboarding/start")) {
        return new Promise<Response>((resolve) => {
          finishStart = () => resolve(json(onboardingReply("in_progress", "computer")));
        });
      }
      return Promise.resolve(json({}, 404));
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-advanced-toggle"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush(2);
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')?.getAttribute("aria-busy")).toBe("true");

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="onboarding-start"]')!.click());
    await flush(2);
    const applyWasAborted = applySignal?.aborted;
    await act(async () => { finishStart?.(); finishApply?.(); });
    await flush();

    expect(applyWasAborted).toBe(false);
    expect(host.querySelector('[data-preset-applied="read_only"]')).not.toBeNull();
    expect(host.querySelector('[data-onboarding-step="computer"]')?.getAttribute("aria-current")).toBe("step");
  });

  it("replaces malformed setup replies with plain-language errors, never internal validation strings", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/capability-matrix")) return json({}, 404);
      if (p.endsWith("/onboarding")) return json(onboardingReply("not_started"));
      if (p.endsWith("/onboard-presets/preview")) return json({});
      if (p.endsWith("/onboarding/start")) return json({});
      return json({}, 404);
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-advanced-toggle"]')!.click());
    await flush();

    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    const previewError = host.querySelector("[data-preview-error]");
    expect(previewError).not.toBeNull();
    expect(previewError!.textContent).toContain("unexpected response");
    expect(previewError!.textContent).not.toContain("invalid preset preview response");

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="onboarding-start"]')!.click());
    await flush();
    const onboardingError = host.querySelector("[data-onboarding-error]");
    expect(onboardingError).not.toBeNull();
    expect(onboardingError!.textContent).toContain("unexpected response");
    expect(onboardingError!.textContent).not.toContain("invalid onboarding reply");
  });

  it("strips the trailing HTTP status tail from a failed preset preview", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/assistant")) return json({ manager: "assistant-a" });
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/onboard-presets/conditional-apply")) return json({ version: 2 });
      if (p.endsWith("/capability-matrix")) return json({}, 404);
      if (p.endsWith("/onboarding")) return json(onboardingReply("not_started", undefined, {}, false));
      if (p.endsWith("/onboard-presets/preview")) return json({ user_message: "Preview could not be prepared." }, 500);
      return json({}, 404);
    }));
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="daily"]')!.click());
    await flush();
    const previewError = host.querySelector("[data-preview-error]");
    expect(previewError).not.toBeNull();
    expect(previewError!.textContent).toContain("Preview could not be prepared.");
    expect(previewError!.textContent).not.toMatch(/HTTP\s*\d{3}/);
  });

  it("shows a failed preset apply error exactly once when another preset was applied before", async () => {
    let applyCalls = 0;
    const changes: OnboardPresetDiff[] = [
      { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
    ];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const p = new URL(String(input), "http://localhost").pathname;
      const body = typeof init?.body === "string" ? JSON.parse(init.body) as { preset?: string } : undefined;
      const matched = CATALOG.presets.find((item) => item.id === body?.preset) ?? CATALOG.presets[3];
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/onboard-presets/conditional-apply")) {
        if (!isPost(init)) return json({ version: 2 });
        applyCalls += 1;
        if (applyCalls === 1) return json({ applied: true, undo: DEFAULT_UNDO });
        return json({ error: "write failed" }, 500);
      }
      if (p.endsWith("/capability-matrix")) return json({}, 404);
      if (p.endsWith("/onboarding")) return json({}, 404);
      if (p.endsWith("/onboard-presets/preview")) {
        return json({ preset: matched, changes });
      }
      return json({}, 404);
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();

    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush();
    expect(host.querySelector('[data-preset-applied="read_only"]')).not.toBeNull();

    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="daily"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush();

    expect(host.querySelectorAll("[data-preset-apply-error]")).toHaveLength(1);
  });

  it("clears a stale onboarding error after a successful manual refresh", async () => {
    let failCompleteOnce = true;
    const state = onboardingReply("in_progress", "computer");
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboard-presets")) return json({}, 404);
      if (p.endsWith("/capability-matrix")) return json({}, 404);
      if (p.endsWith("/onboarding")) return json(state);
      if (p.endsWith("/onboarding/complete")) {
        if (failCompleteOnce) { failCompleteOnce = false; return json({ error: "transient" }, 500); }
        return json(state);
      }
      return json({}, 404);
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="onboarding-complete-computer"]')!.click());
    await flush();
    expect(host.querySelector("[data-onboarding-error]")).not.toBeNull();

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-refresh"]')!.click());
    await flush();
    expect(host.querySelector("[data-onboarding-error]")).toBeNull();
  });

  it("keeps a newer onboarding failure when an in-flight refresh resolves after the mutation fails", async () => {
    const onboardGets: { resolve: (response: Response) => void }[] = [];
    const initial = onboardingReply("in_progress", "claude", { computer: "completed" });
    const stale = onboardingReply("in_progress", "model", { computer: "completed", claude: "completed" });
    let failComplete = true;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboard-presets") || p.endsWith("/capability-matrix")) return Promise.resolve(json({}, 404));
      if (p.endsWith("/onboarding")) {
        return new Promise<Response>((resolve) => { onboardGets.push({ resolve }); });
      }
      if (p.endsWith("/onboarding/complete")) {
        return failComplete ? Promise.resolve(json({ error: "transient" }, 500)) : Promise.resolve(json(initial));
      }
      return Promise.resolve(json({}, 404));
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush(3);
    await act(async () => onboardGets.shift()!.resolve(json(initial)));
    await flush();

    const refresh = () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-refresh"]')!;
    const complete = () => host.querySelector<HTMLButtonElement>('[data-testid="onboarding-complete-claude"]')!;

    // Hold a manual refresh open, then let the complete mutation fail underneath it.
    await act(async () => refresh().click());
    await flush(2);
    const refreshRead = onboardGets.pop()!;
    await act(async () => complete().click());
    await flush();
    expect(host.querySelector("[data-onboarding-error]")).not.toBeNull();

    // The old read settles after the failure: it must not erase the alert or move the step.
    await act(async () => refreshRead.resolve(json(stale)));
    await flush();
    expect(host.querySelector("[data-onboarding-error]")).not.toBeNull();
    expect(host.querySelector('[data-onboarding-step="claude"]')?.getAttribute("aria-current")).toBe("step");

    // A fresh refresh started after the failure is authoritative and clears it.
    await act(async () => refresh().click());
    await flush(2);
    const recoveryRead = onboardGets.pop()!;
    await act(async () => recoveryRead.resolve(json(initial)));
    await flush();
    expect(host.querySelector("[data-onboarding-error]")).toBeNull();
    expect(host.querySelector('[data-onboarding-step="claude"]')?.getAttribute("aria-current")).toBe("step");
  });

  it("keeps a 409 onboarding notice and reconciled step when a stale refresh resolves afterwards", async () => {
    const onboardGets: { resolve: (response: Response) => void }[] = [];
    const initial = onboardingReply("in_progress", "claude", { computer: "completed" });
    const reconciled = onboardingReply("in_progress", "model", { computer: "completed", claude: "completed" });
    const stale = onboardingReply("in_progress", "first_message", {
      computer: "completed", claude: "completed", model: "completed",
    });
    let conflictOnce = true;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboard-presets") || p.endsWith("/capability-matrix")) return Promise.resolve(json({}, 404));
      if (p.endsWith("/onboarding")) {
        return new Promise<Response>((resolve) => { onboardGets.push({ resolve }); });
      }
      if (p.endsWith("/onboarding/skip")) {
        if (conflictOnce) {
          conflictOnce = false;
          return Promise.resolve(json({ error: "already settled" }, 409));
        }
        return Promise.resolve(json(reconciled));
      }
      return Promise.resolve(json({}, 404));
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush(3);
    await act(async () => onboardGets.shift()!.resolve(json(initial)));
    await flush();

    const refresh = () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-refresh"]')!;
    const skip = () => host.querySelector<HTMLButtonElement>('[data-testid="onboarding-skip-claude"]')!;

    await act(async () => refresh().click());
    await flush(2);
    const refreshRead = onboardGets.pop()!;

    // The skip races the open refresh and resolves with a 409; the conflict reconciliation read wins.
    await act(async () => skip().click());
    await flush(3);
    const reconcileRead = onboardGets.pop()!;
    await act(async () => reconcileRead.resolve(json(reconciled)));
    await flush();
    expect(host.querySelector("[data-onboarding-notice]")?.textContent).toContain("another device");
    expect(host.querySelector('[data-onboarding-step="model"]')?.getAttribute("aria-current")).toBe("step");

    // The superseded refresh lands last: it must not clear the conflict notice or roll back the reconciled step.
    await act(async () => refreshRead.resolve(json(stale)));
    await flush();
    expect(host.querySelector("[data-onboarding-notice]")).not.toBeNull();
    expect(host.querySelector('[data-onboarding-step="model"]')?.getAttribute("aria-current")).toBe("step");
  });

  // Bounded seeded interleaving of reads vs onboarding writes: across seeds the refresh starts either before or after
  // the mutation begins, and the mutation fails with a generic error or a 409. Whichever ordering, a read that began
  // before the mutation settled must never erase its error/conflict notice or overwrite the reconciled step.
  it("fences onboarding reads from mutation failures under bounded seeded interleavings", async () => {
    const STEP_IDS = ["computer", "claude", "model", "first_message"] as const;
    const mulberry32 = (seed: number) => () => {
      seed |= 0;
      seed = (seed + 0x6d2b79f5) | 0;
      let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
    const SEEDS = 8;
    let refreshFirstSeen = 0;
    let mutationFirstSeen = 0;
    let completeSeen = 0;
    let conflictSeen = 0;
    let raced = 0;

    for (let seed = 1; seed <= SEEDS; seed += 1) {
      const rnd = mulberry32(seed * 104729 + 7);
      // Cover every combination of failure kind and refresh/mutation start order.
      const kind = seed % 2 === 0 ? "complete" : "skip";
      const refreshFirst = seed % 4 < 2;
      const currentStep = kind === "skip" ? "model" : "claude";
      const staleStep = STEP_IDS.filter((id) => id !== currentStep)[Math.floor(rnd() * 3)];
      type Pending = { resolve: (response: Response) => void };
      const onboardGets: Pending[] = [];
      let resolveMutation: ((response: Response) => void) | null = null;

      vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
        const p = new URL(String(input), "http://localhost").pathname;
        if (p.endsWith("/onboard-presets") || p.endsWith("/capability-matrix")) return Promise.resolve(json({}, 404));
        if (p.endsWith("/onboarding")) {
          return new Promise<Response>((resolve) => { onboardGets.push({ resolve }); });
        }
        if (p.endsWith("/onboarding/complete") || p.endsWith("/onboarding/skip")) {
          return new Promise<Response>((resolve) => { resolveMutation = resolve; });
        }
        return Promise.resolve(json({}, 404));
      }));

      await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
      await flush(3);
      await act(async () => onboardGets.shift()!.resolve(json(onboardingReply("in_progress", "claude", { computer: "completed" }))));
      await flush();

      const refresh = () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-refresh"]')!;
      const action = () => host.querySelector<HTMLButtonElement>(`[data-testid="onboarding-${kind}-claude"]`)!;
      let refreshRead: Pending;
      if (refreshFirst) {
        await act(async () => refresh().click());
        await flush(2);
        refreshRead = onboardGets.pop()!;
        await act(async () => action().click());
        await flush(1);
      } else {
        await act(async () => action().click());
        await flush(1);
        await act(async () => refresh().click());
        await flush(2);
        refreshRead = onboardGets.pop()!;
      }

      expect(resolveMutation).not.toBeNull();
      const failure = kind === "complete"
        ? json({ error: "transient" }, 500)
        : json({ error: "already settled" }, 409);
      await act(async () => resolveMutation!(failure));
      await flush(2);

      if (kind === "skip") {
        const reconcileRead = onboardGets.pop()!;
        await act(async () => reconcileRead.resolve(json(onboardingReply("in_progress", "model", { computer: "completed", claude: "completed" }))));
        await flush();
        conflictSeen += 1;
        expect(host.querySelector("[data-onboarding-notice]")).not.toBeNull();
      } else {
        completeSeen += 1;
        expect(host.querySelector("[data-onboarding-error]")).not.toBeNull();
      }

      // Settle the stale refresh last, after the mutation failure/conflict already rendered.
      await act(async () => refreshRead.resolve(json(onboardingReply("in_progress", staleStep, {
        computer: "completed", claude: "completed", model: "completed",
      }))));
      await flush();
      raced += 1;
      if (kind === "skip") {
        expect(host.querySelector("[data-onboarding-notice]")).not.toBeNull();
        expect(host.querySelector('[data-onboarding-step="model"]')?.getAttribute("aria-current")).toBe("step");
      } else {
        expect(host.querySelector("[data-onboarding-error]")).not.toBeNull();
        expect(host.querySelector('[data-onboarding-step="claude"]')?.getAttribute("aria-current")).toBe("step");
      }

      if (refreshFirst) refreshFirstSeen += 1; else mutationFirstSeen += 1;
      act(() => root.unmount());
      root = createRoot(host);
      resetManagerChoice();
      setRosterDefault("assistant-a");
    }

    // Anti-vacuity: every seed ran the stale-read-after-failure race, and both kinds/orders were exercised.
    expect(raced).toBe(SEEDS);
    expect(completeSeen).toBeGreaterThan(0);
    expect(conflictSeen).toBeGreaterThan(0);
    expect(refreshFirstSeen).toBeGreaterThan(0);
    expect(mutationFirstSeen).toBeGreaterThan(0);
  });

  it("aborts the 409 reconciliation read when the assistant switches before it settles", async () => {
    let reconcileSignal: AbortSignal | undefined;
    let onboardGets = 0;
    const stateA = onboardingReply("in_progress", "model", { computer: "completed", claude: "completed" });
    const stateB = onboardingReply("in_progress", "computer", {}, true, "assistant-b");
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const p = new URL(String(input), "http://localhost").pathname;
      const mgr = headerOf(init, MANAGER_HEADER) ?? "assistant-a";
      if (p.endsWith("/onboard-presets")) return Promise.resolve(json({}, 404));
      if (p.endsWith("/capability-matrix")) return Promise.resolve(json({}, 404));
      if (p.endsWith("/onboarding") && !p.endsWith("/start") && !p.endsWith("/complete") && !p.endsWith("/skip")) {
        onboardGets += 1;
        if (mgr === "assistant-b") return Promise.resolve(json(stateB));
        if (onboardGets === 1) return Promise.resolve(json(stateA));
        reconcileSignal = init?.signal ?? undefined;
        return new Promise<Response>(() => {}); // stays pending until aborted
      }
      if (p.endsWith("/onboarding/skip")) return Promise.resolve(json({ error: "already settled" }, 409));
      return Promise.resolve(json({}, 404));
    }));

    await act(async () => root.render(<QuickStartSetupSection onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="onboarding-skip-model"]')!.click());
    await flush();
    expect(reconcileSignal).toBeDefined();
    expect(reconcileSignal?.aborted).toBe(false);

    await act(async () => { chooseManager("assistant-b"); });
    await flush();
    expect(reconcileSignal?.aborted).toBe(true);
  });

  // Bounded seeded interleaving of the read state machine (REVIEW.md "New-FSM anti-rot"): manager switches and manual
  // refreshes abort the previous read; deferred replies resolve in random order across seeds. The newest accepted read
  // must always win, an aborted/stale reply must never overwrite it, and no error/alert may survive a healthy drain.
  it("keeps the onboarding read fenced under bounded seeded switch/refresh interleavings", async () => {
    const STEP_IDS = ["computer", "claude", "model", "first_message"] as const;
    const mulberry32 = (seed: number) => () => {
      seed |= 0;
      seed = (seed + 0x6d2b79f5) | 0;
      let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
    const SEEDS = 12;
    let abortedReads = 0;
    let staleAfterLatest = 0;

    for (let seed = 1; seed <= SEEDS; seed += 1) {
      const rnd = mulberry32(seed * 7919 + 13);
      type PendingRead = { manager: string; resolve: (response: Response) => void; signal?: AbortSignal };
      const pending: PendingRead[] = [];
      let current = "assistant-a";
      const replyFor = (manager: string, step: (typeof STEP_IDS)[number]) =>
        onboardingReply("in_progress", step, {}, true, manager);

      vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const p = new URL(String(input), "http://localhost").pathname;
        const manager = headerOf(init, MANAGER_HEADER) ?? "assistant-a";
        if (p.endsWith("/onboard-presets") || p.endsWith("/capability-matrix")) return Promise.resolve(json({}, 404));
        if (p.endsWith("/onboarding")) {
          return new Promise<Response>((resolve) => {
            pending.push({ manager, resolve, signal: init?.signal ?? undefined });
          });
        }
        return Promise.resolve(json({}, 404));
      }));

      await act(async () => root.render(<QuickStartSetupSection onIntegrations={() => {}} />));
      await flush(3);
      // Settle the initial read so the section (and its refresh button) is mounted.
      const initial = pending.shift()!;
      await act(async () => initial.resolve(json(replyFor("assistant-a", "computer"))));
      await flush();

      let visible = true;
      const generations = 4 + Math.floor(rnd() * 4); // 4..7 bounded switches/refreshes
      for (let g = 0; g < generations; g += 1) {
        // A refresh is clickable only while the section is mounted; a switch always works and resets it to loading.
        if (visible && rnd() < 0.35) {
          await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-refresh"]')!.click());
        } else {
          current = current === "assistant-a" ? "assistant-b" : "assistant-a";
          await act(async () => { chooseManager(current); });
        }
        visible = false;
        await flush(2);

        // With some probability settle the newest read now (remounts the section); otherwise leave it pending and
        // let the next switch/refresh abort it. Either way older reads stay queued as stale interleavings.
        if (rnd() < 0.65) {
          const newest = pending.pop()!;
          expect(newest.manager).toBe(current);
          await act(async () => newest.resolve(json(replyFor(current, STEP_IDS[g % STEP_IDS.length]))));
          await flush(2);
          visible = true;
          if (pending.length > 0 && rnd() < 0.5) {
            const old = pending.splice(Math.floor(rnd() * pending.length), 1)[0];
            await act(async () => old.resolve(json(replyFor(old.manager, "computer"))));
            await flush(1);
          }
        }
      }

      // Settle the current manager's newest read so the final refresh button is mounted; anything left is stale.
      if (!visible && pending.length > 0) {
        const currentRead = pending.pop()!;
        expect(currentRead.manager).toBe(current);
        await act(async () => currentRead.resolve(json(replyFor(current, "claude"))));
        await flush(2);
      }

      // Guarantee one superseded read per seed: switch away and straight back without settling the first read.
      const other = current === "assistant-a" ? "assistant-b" : "assistant-a";
      await act(async () => { chooseManager(other); });
      await flush(1);
      await act(async () => { chooseManager(current); });
      await flush(1);
      const guaranteedCurrent = pending.pop()!;
      expect(guaranteedCurrent.manager).toBe(current);
      await act(async () => guaranteedCurrent.resolve(json(replyFor(current, "model"))));
      await flush(2);

      // Drain stale reads in a seeded random order, reserving one to settle AFTER the final authoritative read.
      const stale = pending.splice(0, pending.length);
      const lateStale = stale.pop();
      for (let i = stale.length - 1; i > 0; i -= 1) {
        const j = Math.floor(rnd() * (i + 1));
        [stale[i], stale[j]] = [stale[j], stale[i]];
      }
      for (const old of stale) {
        if (old.signal?.aborted) abortedReads += 1;
        await act(async () => old.resolve(json(replyFor(old.manager, "computer"))));
        await flush(1);
      }

      // A final authoritative read wins and stays visible.
      await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-refresh"]')!.click());
      await flush(1);
      const finalRead = pending.pop()!;
      expect(finalRead.manager).toBe(current);
      await act(async () => finalRead.resolve(json(replyFor(current, "first_message"))));
      await flush();
      expect(host.querySelector("[data-quickstart-manager]")?.getAttribute("data-quickstart-manager")).toBe(current);
      expect(host.querySelector('[data-onboarding-step="first_message"]')?.getAttribute("aria-current")).toBe("step");

      // Resolve the reserved older read AFTER the latest one: the stale reply must not move the current step.
      if (lateStale) {
        staleAfterLatest += 1;
        if (lateStale.signal?.aborted) abortedReads += 1;
        await act(async () => lateStale.resolve(json(replyFor(lateStale.manager, "computer"))));
        await flush();
        expect(host.querySelector('[data-onboarding-step="first_message"]')?.getAttribute("aria-current")).toBe("step");
      }
      expect(host.querySelector("[data-onboarding-error]")).toBeNull();
      expect(host.querySelector("[data-preview-error]")).toBeNull();

      act(() => root.unmount());
      root = createRoot(host);
      resetManagerChoice();
      setRosterDefault("assistant-a");
    }

    // Anti-vacuity: every seed produced an aborted read and a stale reply settled after the latest authoritative read.
    expect(staleAfterLatest).toBe(SEEDS);
    expect(abortedReads).toBeGreaterThanOrEqual(SEEDS);
  });

  it("folds matrix and presets into a single collapsed disclosure when onboarding is ready, with concise preset summary and zero nested disclosures", async () => {
    const readOnlyChanges = [
      { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
      { key: "assistant.autopull_idle_directions", before: { kind: "boolean", boolean: true }, after: { kind: "boolean" } },
    ];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const p = new URL(String(input), "http://localhost").pathname;
      const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
      if (p.endsWith("/assistant")) return json({ manager: "assistant-a" });
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/onboard-presets/conditional-apply")) {
        return isPost(init) ? json({ applied: true, undo: DEFAULT_UNDO }) : json({ version: 2 });
      }
      if (p.endsWith("/capability-matrix")) return json(MATRIX_MIXED);
      if (p.endsWith("/onboarding")) return json(onboardingReply("in_progress", "computer"));
      if (p.endsWith("/onboard-presets/preview")) {
        return json(body?.preset === "daily" ? { preset: CATALOG.presets[0], changes: [] } : { preset: CATALOG.presets[3], changes: readOnlyChanges });
      }
      return json({}, 404);
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();

    // Primary surface shows onboarding with only the current step hint expanded; matrix & presets stay folded.
    expect(host.querySelector('[data-quickstart-onboarding="in_progress"]')).not.toBeNull();
    expect(host.querySelector('[data-onboarding-step="computer"]')?.getAttribute("aria-current")).toBe("step");
    expect(host.querySelector('[data-onboarding-step="computer"] [data-onboarding-step-hint]')).not.toBeNull();
    expect(host.querySelector('[data-onboarding-step="model"] [data-onboarding-step-hint]')).toBeNull();

    const toggle = host.querySelector<HTMLButtonElement>('[data-testid="quickstart-advanced-toggle"]')!;
    expect(toggle).not.toBeNull();
    expect(toggle?.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector("[data-quickstart-matrix]")).toBeNull();
    expect(host.querySelector("[data-quickstart-presets]")).toBeNull();

    // Expanding reveals both matrix and presets in a single layer (no nested disclosures).
    await act(async () => toggle!.click());
    await flush();
    expect(toggle?.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector('[data-matrix-overall="blocked"]')).not.toBeNull();
    expect(host.querySelectorAll("[data-preset-card]")).toHaveLength(4);

    // Selecting a preset shows a plain-language summary + compact diffs with zero nested aria-expanded toggles.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    const summary = host.querySelector("[data-preset-preview-summary]");
    expect(summary?.textContent).toContain("Safety boundary");
    expect(summary?.textContent).toContain("Auto-pick idle tasks");
    expect(summary?.textContent).not.toContain("readonly_mode");
    expect(host.querySelectorAll("[data-preview-diff]")).toHaveLength(2);
    const advancedRoot = host.querySelector('[data-quickstart-advanced]')!;
    expect(advancedRoot.querySelectorAll("[aria-expanded]")).toHaveLength(1);

    // Zero-change preset hides summary and confirm action cleanly.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="daily"]')!.click());
    await flush();
    expect(host.querySelector('[data-preview-count="0"]')?.textContent).toBe("Already matches");
    expect(host.querySelector("[data-preset-preview-summary]")).toBeNull();
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')).toBeNull();

    // Applying and undoing remain reachable inside the single expanded advanced section.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush();
    expect(host.querySelector('[data-preset-applied="read_only"]')).not.toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-undo"]')!.click());
    await flush();
    expect(host.querySelector("[data-preset-applied]")).toBeNull();

    // The same header folds both optional blocks away again without losing the guide.
    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    // Lazy content stays mounted during the existing closing transition, then leaves the DOM.
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 500)); });
    await flush();
    expect(host.querySelector("[data-quickstart-matrix]")).toBeNull();
    expect(host.querySelector("[data-quickstart-presets]")).toBeNull();
    expect(host.querySelector('[data-onboarding-step="computer"]')?.getAttribute("aria-current")).toBe("step");
  });

  it("shows onboarding load errors with retry without rendering blank and keeps read-only hints outside the fold", async () => {
    let failOnboarding = true;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/capability-matrix")) return json({ error: "forbidden" }, 403);
      if (p.endsWith("/onboarding")) return failOnboarding ? json({ error: "boom" }, 500) : json(onboardingReply("not_started"));
      return json({}, 404);
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    expect(host.querySelector("[data-onboarding-load-error]")).not.toBeNull();
    expect(host.querySelector('[data-testid="quickstart-advanced-toggle"]')?.getAttribute("aria-expanded")).toBe("false");
    expect(host.textContent).toContain("Setup controls are read-only");

    failOnboarding = false;
    await act(async () => host.querySelector<HTMLButtonElement>("[data-onboarding-load-error] button")!.click());
    await flush();
    expect(host.querySelector("[data-onboarding-load-error]")).toBeNull();
    expect(host.querySelector('[data-quickstart-onboarding="not_started"]')).not.toBeNull();
  });

  it("resets the advanced disclosure to collapsed when switching assistants", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const p = new URL(String(input), "http://localhost").pathname;
      const mgr = headerOf(init, MANAGER_HEADER) ?? "assistant-a";
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/capability-matrix")) return json(MATRIX_MIXED);
      if (p.endsWith("/onboarding")) return json(onboardingReply("in_progress", "computer", {}, true, mgr));
      return json({}, 404);
    }));

    await act(async () => root.render(<QuickStartSetupSection onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-advanced-toggle"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="quickstart-advanced-toggle"]')?.getAttribute("aria-expanded")).toBe("true");

    await act(async () => { chooseManager("assistant-b"); });
    await flush();
    expect(host.querySelector('[data-testid="quickstart-advanced-toggle"]')?.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector("[data-quickstart-presets]")).toBeNull();
  });

  it.each([
    { lang: "en", copy: enQuickStart, openWhenNeeded: /Open when needed/, jargon: /\bhub\b|coding tool|capability readiness/i },
    { lang: "zh-Hans", copy: zhQuickStart, openWhenNeeded: /需要时再展开/, jargon: /中枢|能力就绪/ },
    { lang: "ja", copy: jaQuickStart, openWhenNeeded: /必要な時に開きます/, jargon: /ハブ|機能の準備状況|\bPC\b/ },
  ])("uses plain guided steps and explains the advanced fold in $lang", async ({ lang, copy, openWhenNeeded, jargon }) => {
    await initI18n(lang);
    const changes = [
      { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
    ];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/capability-matrix")) return json(MATRIX_MIXED);
      if (p.endsWith("/onboarding")) return json(onboardingReply("in_progress", "claude", { computer: "completed" }));
      if (p.endsWith("/onboard-presets/preview")) return json({ preset: CATALOG.presets[3], changes });
      return json({}, 404);
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    expect(host.textContent).toContain(copy.title);
    const currentStep = host.querySelector('[data-onboarding-step="claude"]');
    expect(currentStep?.getAttribute("aria-current")).toBe("step");
    expect(currentStep?.textContent).toContain(copy.onboarding_step_claude_title);
    expect(currentStep?.querySelector("[data-onboarding-step-hint]")?.textContent).toBe(copy.onboarding_step_claude_hint);

    const toggle = host.querySelector<HTMLButtonElement>('[data-testid="quickstart-advanced-toggle"]')!;
    expect(copy.advanced_hint).toMatch(openWhenNeeded);
    expect(toggle.textContent).toContain(copy.advanced_hint);
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    await act(async () => toggle.click());
    await flush();

    const matrix = host.querySelector("[data-quickstart-matrix]");
    expect(matrix?.textContent).toContain(copy.matrix_title);
    expect(matrix?.textContent).toContain(copy.matrix_hint);
    const serverRow = host.querySelector('[data-capability-row="hub"]');
    expect(serverRow?.textContent).toContain(copy.cap_hub);
    expect(serverRow?.textContent).toContain(copy.reason_hub_offline);
    expect(serverRow?.textContent).toContain(copy.action_reconnect_hub);

    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    const summary = host.querySelector("[data-preset-preview-summary]")?.textContent ?? "";
    expect(summary.length).toBeGreaterThan(0);
    expect(summary).not.toContain("{");
    expect(host.textContent).not.toMatch(jargon);
  });

  // Conditional apply version 2 returns the exact undo request, including restoring an unset field, so every real
  // change can promise immediate undo; it never promises an "anytime" undo.
  it.each([
    ["en", "You can undo right after applying", "anytime"],
    ["zh-Hans", "应用后可立即撤销", "随时撤销"],
    ["ja", "適用直後なら元に戻せます", "いつでも元に戻せます"],
  ])("promises immediate undo in %s for changed settings (including unset), never with an anytime wording", async (lang, honest, anytime) => {
    await initI18n(lang);
    const undoable: OnboardPresetDiff[] = [{ key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } }];
    // The second setting was never set: conditional apply restores it with an explicit unset undo value.
    const unsetBefore: OnboardPresetDiff[] = [
      { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
      { key: "assistant.autopull_idle_directions", after: { kind: "boolean" } },
    ];
    let changes: OnboardPresetDiff[] = undoable;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/onboard-presets/conditional-apply")) return isPost(init) ? json({ applied: true, undo: DEFAULT_UNDO }) : json({ version: 2 });
      if (p.endsWith("/capability-matrix")) return json(MATRIX_MIXED);
      if (p.endsWith("/onboarding")) return json(onboardingReply("in_progress", "computer"));
      if (p.endsWith("/onboard-presets/preview")) return json({ preset: CATALOG.presets[3], changes });
      return json({}, 404);
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-advanced-toggle"]')!.click());
    await flush();

    // Every changed setting had a value before: the summary promises the banner's undo.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    const undoableSummary = host.querySelector("[data-preset-preview-summary]")!;
    expect(undoableSummary.getAttribute("data-preview-undoable")).toBe("true");
    expect(undoableSummary.textContent).toContain(honest);
    expect(undoableSummary.textContent).not.toContain(anytime);
    expect(host.querySelector('[data-preview-diff="assistant.readonly_mode"]')).not.toBeNull();

    // A never-set setting is restored through an explicit unset undo value, so the summary still promises undo.
    changes = unsetBefore;
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="daily"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    const unsetSummary = host.querySelector("[data-preset-preview-summary]")!;
    expect(unsetSummary.getAttribute("data-preview-undoable")).toBe("true");
    expect(unsetSummary.textContent).toContain(honest);
    expect(unsetSummary.textContent).not.toContain(anytime);
    expect(host.querySelector('[data-preview-diff="assistant.autopull_idle_directions"]')).not.toBeNull();
    expect(host.querySelectorAll("[data-preview-diff]")).toHaveLength(2);
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')).not.toBeNull();
  });

  // The honest summary and the conflict copy ship in all three languages, so no language can keep the old anytime
  // promise, and the plain summary never gains an undo promise. (The catalog test holds each language's keys and
  // placeholders in step; zh-Hans and ja word these keys with one _other form, as they do for the rest of the namespace.)
  it("keeps the preview summary and conflict copy honest in en, zh-Hans and ja", () => {
    const undoWords = /undo|撤销|元に戻/;
    const anytime = /anytime|随时撤销|いつでも元に戻せます/;
    const reloadWords = /Reload latest settings|\u91cd\u65b0\u52a0\u8f7d\u6700\u65b0\u8bbe\u7f6e|\u6700\u65b0\u306e\u8a2d\u5b9a\u3092\u518d\u8aad\u307f\u8fbc\u307f/;
    const copies: [string, Record<string, string>][] = [
      ["en", enQuickStart], ["zh-Hans", zhQuickStart], ["ja", jaQuickStart],
    ];
    for (const [lang, copy] of copies) {
      const keys = ["preview_summary_one", "preview_summary_other", "preview_summary_undo_one", "preview_summary_undo_other"];
      for (const key of keys) {
        // A language words a key it needs and leaves the others out (the catalog test keeps the languages' shapes equal).
        if (copy[key] === undefined) continue;
        expect(copy[key], `${lang} ${key}`).toContain("{count}");
        expect(copy[key], `${lang} ${key}`).toContain("{items}");
        expect(copy[key], `${lang} ${key}`).not.toMatch(anytime);
      }
      expect(copy.preview_summary_other, lang).not.toMatch(undoWords);
      expect(copy.preview_summary_undo_other, lang).toMatch(undoWords);
      expect(copy.conflict_expected, lang).toContain("{value}");
      expect(copy.conflict_actual, lang).toContain("{value}");
      expect(copy.preview_refresh, lang).toMatch(reloadWords);
      expect(copy.apply_conflict, lang).not.toContain("{");
      expect(copy.conflict_undo_title, lang).not.toContain("{");
      expect(copy.conflict_note, lang).not.toContain("{");
    }
    expect(enQuickStart.preview_summary_undo_one).toContain("You can undo right after applying");
    expect(enQuickStart.preview_summary_undo_other).toContain("You can undo right after applying");
    expect(zhQuickStart.preview_summary_undo_other).toBe("将调整 {count} 项设置（{items}），应用后可立即撤销。");
    expect(jaQuickStart.preview_summary_undo_other).toBe("{count} 件の設定（{items}）を調整します。適用直後なら元に戻せます。");
  });

  it("shows Now -> After preview distinguishing changed, unchanged, and server-unsupported items", async () => {
    const previewReply = {
      preset: {
        id: "read_only",
        settings: [
          { key: "assistant.readonly_mode", value: { kind: "text", text: "sandbox" } },
          { key: "assistant.auto_supervision_mode", value: { kind: "text", text: "off" } },
        ],
      },
      changes: [
        { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
      ],
      unsupported: [{ key: "assistant.future_flag" }],
    };
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/onboard-presets/preview")) return json(previewReply);
      return json({}, 404);
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();

    // Clear "Now -> After applying" header + 3 distinct groups: will change, unchanged, unsupported
    expect(host.querySelector("[data-preview-comparison-header]")?.textContent).toContain("Now");
    expect(host.querySelector("[data-preview-comparison-header]")?.textContent).toContain("After");
    const changeRows = host.querySelectorAll('[data-preview-group="changes"] [data-preview-diff]');
    expect(changeRows).toHaveLength(1);
    expect(changeRows[0]?.getAttribute("data-preview-diff")).toBe("assistant.readonly_mode");
    expect(changeRows[0]?.textContent).toContain("Ask before editing");
    expect(changeRows[0]?.textContent).toContain("Safe read-only");

    const unchangedRows = host.querySelectorAll('[data-preview-group="unchanged"] [data-preview-unchanged]');
    expect(unchangedRows).toHaveLength(1);
    expect(unchangedRows[0]?.getAttribute("data-preview-unchanged")).toBe("assistant.auto_supervision_mode");
    expect(unchangedRows[0]?.textContent).toContain("Progress updates");
    expect(unchangedRows[0]?.textContent).toContain("Off");

    // Both explicit server unsupported entry AND catalog setting omitted by server preview appear as unsupported.
    const unsupportedRows = host.querySelectorAll('[data-preview-group="unsupported"] [data-preview-unsupported]');
    const unsupportedKeys = [...unsupportedRows].map((el) => el.getAttribute("data-preview-unsupported"));
    expect(unsupportedKeys).toContain("assistant.future_flag");
    expect(unsupportedKeys).toContain("assistant.autopull_idle_directions");
    expect(host.textContent).not.toContain("assistant.future_flag");
  });

  it("fences late preview responses on rapid preset switching and rejects wrong-scenario preview replies", async () => {
    let resolveReadOnly!: (res: Response) => void;
    let resolveDev!: (res: Response) => void;
    let returnWrongScenario = false;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const p = new URL(String(input), "http://localhost").pathname;
      const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
      if (p.endsWith("/onboard-presets")) return Promise.resolve(json(CATALOG));
      if (p.endsWith("/onboard-presets/preview")) {
        if (returnWrongScenario) {
          return Promise.resolve(json({
            preset: CATALOG.presets[0],
            changes: [{ key: "assistant.auto_supervision_mode", before: { kind: "text", text: "all" }, after: { kind: "text", text: "outcomes" } }],
          }));
        }
        if (body?.preset === "read_only") {
          return new Promise<Response>((resolve) => { resolveReadOnly = resolve; });
        }
        if (body?.preset === "development") {
          return new Promise<Response>((resolve) => { resolveDev = resolve; });
        }
      }
      return Promise.resolve(json({}, 404));
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();

    // Rapid switch: read_only -> development; development resolves first, then stale read_only resolves late.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="development"]')!.click());
    await flush(2);
    await act(async () => resolveDev(json({
      preset: CATALOG.presets[1],
      changes: [{ key: "assistant.task_workspace_preference", before: { kind: "text", text: "prefer-existing" }, after: { kind: "text", text: "prefer-new" } }],
    })));
    await flush();
    expect(host.querySelector('[data-preset-preview="development"]')).not.toBeNull();
    expect(host.querySelector('[data-preview-diff="assistant.task_workspace_preference"]')).not.toBeNull();

    // Late read_only reply must be fenced and never replace development preview.
    await act(async () => resolveReadOnly(json({
      preset: CATALOG.presets[3],
      changes: [{ key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } }],
    })));
    await flush();
    expect(host.querySelector('[data-preset-preview="development"]')).not.toBeNull();
    expect(host.querySelector('[data-preview-diff="assistant.readonly_mode"]')).toBeNull();
    expect(host.querySelector('[data-preview-diff="assistant.task_workspace_preference"]')).not.toBeNull();

    // Wrong-scenario response from server is rejected cleanly without rendering wrong diffs or apply button.
    returnWrongScenario = true;
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    expect(host.querySelector("[data-preview-error]")?.textContent).toContain("unexpected response");
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')).toBeNull();
    expect(host.querySelector('[data-preview-diff]')).toBeNull();
  });

  it("blocks same-tick double submits for preset apply, onboarding settle, and explicit readiness probe", async () => {
    let applyCount = 0;
    let completeCount = 0;
    let probeCount = 0;
    const applySignals: (AbortSignal | null | undefined)[] = [];
    const completeSignals: (AbortSignal | null | undefined)[] = [];
    const probeSignals: (AbortSignal | null | undefined)[] = [];
    let finishApply!: (res: Response) => void;
    let finishComplete!: (res: Response) => void;
    let finishProbe!: (res: Response) => void;
    const changes: OnboardPresetDiff[] = [
      { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
    ];
    const readinessBase = {
      version: 1, mode: "full", ready: true, next: null, machine: { id: "m1", name: "Mac" }, launcher: "claude",
      steps: [{ id: "computer", state: "ok" }, { id: "claude", state: "ok" }, { id: "model", state: "unknown", action: { id: "test_assistant" } }],
    };

    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://localhost");
      const p = url.pathname;
      if (p.endsWith("/onboard-presets")) return Promise.resolve(json(CATALOG));
      if (p.endsWith("/onboard-presets/conditional-apply")) {
        if (!isPost(init)) return Promise.resolve(json({ version: 2 }));
        applyCount += 1;
        applySignals.push(init?.signal);
        return new Promise<Response>((resolve) => { finishApply = resolve; });
      }
      if (p.endsWith("/onboard-presets/preview")) return Promise.resolve(json({ preset: CATALOG.presets[3], changes }));
      if (p.endsWith("/onboarding")) return Promise.resolve(json(onboardingReply("in_progress", "computer")));
      if (p.endsWith("/onboarding/complete")) {
        completeCount += 1;
        completeSignals.push(init?.signal);
        return new Promise<Response>((resolve) => { finishComplete = resolve; });
      }
      if (p.endsWith("/assistant/readiness")) {
        if (url.searchParams.get("probe") === "1") {
          probeCount += 1;
          probeSignals.push(init?.signal);
          return new Promise<Response>((resolve) => { finishProbe = resolve; });
        }
        return Promise.resolve(json(readinessBase));
      }
      return Promise.resolve(json({}, 404));
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-advanced-toggle"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();

    // Same-tick double click on Apply, Onboarding Complete, and Readiness Probe.
    const applyBtn = host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!;
    const completeBtn = host.querySelector<HTMLButtonElement>('[data-testid="onboarding-complete-computer"]')!;
    const probeBtn = host.querySelector<HTMLButtonElement>('[data-testid="quickstart-run-probe"]')!;
    await act(async () => {
      applyBtn.click();
      applyBtn.click();
      completeBtn.click();
      completeBtn.click();
      probeBtn.click();
      probeBtn.click();
    });
    await flush(2);

    expect(applyCount).toBe(1);
    expect(applySignals[0]?.aborted).toBe(false);
    expect(completeCount).toBe(1);
    expect(completeSignals[0]?.aborted).toBe(false);
    expect(probeCount).toBe(1);
    expect(probeSignals[0]?.aborted).toBe(false);
    expect(host.querySelector('[data-selfcheck-status="checking"]')).not.toBeNull();

    await act(async () => {
      finishApply(json({ applied: true, undo: DEFAULT_UNDO }));
      finishComplete(json(onboardingReply("in_progress", "claude", { computer: "completed" })));
      finishProbe(json({
        ...readinessBase,
        steps: [{ id: "computer", state: "ok" }, { id: "claude", state: "ok" }, { id: "model", state: "ok" }],
        probe: { ok: true, answer: "ok" },
      }));
    });
    await flush();
    expect(host.querySelector('[data-selfcheck-status="passed"]')).not.toBeNull();
  });

  it("enforces read-only preview permission and refuses blind writes when hub lacks safe apply or conflicts", async () => {
    const writes: { method: string; path: string }[] = [];
    let applyStatus = 404;
    let previewExtra: Record<string, unknown> = {};
    const changes: OnboardPresetDiff[] = [
      { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
    ];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const p = new URL(String(input), "http://localhost").pathname;
      const method = (init?.method ?? "GET").toUpperCase();
      if (method !== "GET") writes.push({ method, path: p });
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/onboard-presets/conditional-apply")) {
        if (!isPost(init)) return json({ version: 2 });
        if (applyStatus === 409) return json({ code: "settings_conflict", error: "Settings changed", conflicts: CONDITIONAL_CONFLICTS }, 409);
        return json({ error: "unsupported" }, applyStatus);
      }
      if (p.endsWith("/onboard-presets/preview")) return json({ preset: CATALOG.presets[3], changes, ...previewExtra });
      return json({}, 404);
    }));

    // 1. Read-only temporary session can preview, cannot apply.
    Object.assign(getState(), { readOnlySession: true });
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    expect(host.querySelector('[data-preview-diff="assistant.readonly_mode"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')).toBeNull();
    expect(host.querySelector('[data-preset-apply-readonly="true"]')).not.toBeNull();
    expect(writes.filter((w) => w.path.endsWith("/apply") || w.path.endsWith("/assistant") || w.path.endsWith("/conditional-apply"))).toHaveLength(0);

    // 2. Hub reporting conditional_apply: false keeps preview only without apply/undo buttons.
    act(() => root.unmount());
    root = createRoot(host);
    resetStore();
    previewExtra = { conditional_apply: false };
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    expect(host.querySelector('[data-preset-apply-unsupported="true"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')).toBeNull();

    // 3. Apply returning 404 transitions to unsupported notice and never falls back to PUT /assistant.
    act(() => root.unmount());
    root = createRoot(host);
    previewExtra = {};
    applyStatus = 404;
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush();
    expect(host.querySelector('[data-preset-apply-unsupported="true"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')).toBeNull();
    expect(writes.some((w) => w.method === "PUT" && w.path.endsWith("/assistant"))).toBe(false);

    // 4. Apply returning 409 conflict surfaces conflict honestly without blind retry.
    act(() => root.unmount());
    root = createRoot(host);
    applyStatus = 409;
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush();
    expect(host.querySelector('[data-preset-conflicts="apply"]')).not.toBeNull();
    expect(host.querySelector('[data-conflict-row="assistant.readonly_mode"]')?.textContent).toContain("Expected: Ask before editing");
    expect(host.querySelector('[data-conflict-row="assistant.readonly_mode"]')?.textContent).toContain("Current: Not set");
    expect(host.querySelector('[data-testid="preset-reload-latest"]')).not.toBeNull();
    expect(host.querySelector("[data-preset-applied]")).toBeNull();
  });

  it("handles explicit readiness probe honestly: no auto-probe, offline real-state override, unsupported, no-result, and skipped != passed", async () => {
    const requests: string[] = [];
    let readinessResponse: () => Response = () => json({
      version: 1, mode: "full", ready: true, next: null, machine: { id: "m1", name: "Mac" }, launcher: "claude",
      steps: [{ id: "computer", state: "ok" }, { id: "claude", state: "ok" }, { id: "model", state: "unknown", action: { id: "test_assistant" } }],
    });
    const matrixAllOk: CapabilityMatrix = {
      version: 1, state: "ok",
      capabilities: [
        { id: "model", state: "ok" },
        { id: "launcher", state: "ok" },
        { id: "hub", state: "ok" },
        { id: "push", state: "ok" },
        { id: "channel", state: "ok" },
      ],
    };

    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://localhost");
      requests.push(url.pathname + url.search);
      if (url.pathname.endsWith("/capability-matrix")) return json(matrixAllOk);
      if (url.pathname.endsWith("/onboarding")) {
        return json(onboardingReply("complete", undefined, {
          computer: "completed", claude: "skipped", model: "completed", first_message: "skipped",
        }));
      }
      if (url.pathname.endsWith("/assistant/readiness")) return readinessResponse();
      return json({}, 404);
    }));

    Object.assign(getState(), { conn: "online", link: { lastOnline: 0, nextTry: 0, restarting: false, networkUp: true } });
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();

    // Initial load & Refresh NEVER call ?probe=1.
    expect(requests.some((r) => r.includes("probe=1"))).toBe(false);
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-refresh"]')!.click());
    await flush();
    expect(requests.some((r) => r.includes("probe=1"))).toBe(false);

    // Skipped onboarding steps are never marked green-complete or self-check passed.
    expect(host.querySelector('[data-onboarding-has-skipped="true"]')).not.toBeNull();
    expect(host.querySelector('[data-onboarding-status="complete"]')?.className).not.toContain("green");
    expect(host.querySelector('[data-selfcheck-status="passed"]')).toBeNull();
    // Honest everyday disclosure: minimal test request/usage (never technical "token"), not real chat, not notifications/channels.
    const selfCheck = host.querySelector("[data-quickstart-selfcheck]")!;
    expect(selfCheck.textContent).toMatch(/test request|usage/i);
    expect(selfCheck.textContent).not.toMatch(/\btoken\b/i);
    expect(selfCheck.textContent).toMatch(/not.*chat|real chat/i);
    expect(selfCheck.textContent).toMatch(/notification|channel/i);

    // 200 OK without probe field -> no_result (NEVER passed).
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-run-probe"]')!.click());
    await flush();
    expect(requests.filter((r) => r.includes("probe=1"))).toHaveLength(1);
    expect(host.querySelector('[data-selfcheck-status="no_result"]')).not.toBeNull();
    expect(host.querySelector('[data-selfcheck-status="passed"]')).toBeNull();

    // 200 OK with probe.ok === false -> failed (NEVER passed).
    readinessResponse = () => json({
      version: 1, mode: "setup", ready: false, next: "model", machine: { id: "m1", name: "Mac" }, launcher: "claude",
      steps: [{ id: "computer", state: "ok" }, { id: "claude", state: "ok" }, { id: "model", state: "problem", code: "auth_failed", title: "Key failed", action: { id: "edit_provider" } }],
      probe: { ok: false, error: "Invalid API key" },
    });
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-run-probe"]')!.click());
    await flush();
    expect(host.querySelector('[data-selfcheck-status="failed"]')).not.toBeNull();
    expect(host.querySelector("[data-quickstart-selfcheck]")?.textContent).toContain("Invalid API key");

    // 200 OK with probe.ok === true -> passed (with honest scope note).
    readinessResponse = () => json({
      version: 1, mode: "full", ready: true, next: null, machine: { id: "m1", name: "Mac" }, launcher: "claude",
      steps: [{ id: "computer", state: "ok" }, { id: "claude", state: "ok" }, { id: "model", state: "ok" }],
      probe: { ok: true, answer: "ready", millis: 320 },
    });
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-run-probe"]')!.click());
    await flush();
    expect(host.querySelector('[data-selfcheck-status="passed"]')).not.toBeNull();

    // Going offline (real browser/store state) IMMEDIATELY revokes passed & overrides cached matrix hub row to offline!
    await act(async () => { window.dispatchEvent(new Event("offline")); });
    await flush();
    expect(host.querySelector('[data-selfcheck-status="offline"]')).not.toBeNull();
    expect(host.querySelector('[data-selfcheck-status="passed"]')).toBeNull();
    expect(host.querySelector<HTMLButtonElement>('[data-testid="quickstart-run-probe"]')?.disabled).toBe(true);
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-advanced-toggle"]')!.click());
    await flush();
    expect(host.querySelector('[data-matrix-overall="ok"]')).toBeNull();
    expect(host.querySelector('[data-capability-row="hub"]')?.getAttribute("data-capability-state")).toBe("degraded");

    // Restore online and verify 404 readiness -> unsupported (NEVER passed).
    await act(async () => { window.dispatchEvent(new Event("online")); });
    readinessResponse = () => json({ error: "not found" }, 404);
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-refresh"]')!.click());
    await flush();
    expect(host.querySelector('[data-selfcheck-status="unsupported"]')).not.toBeNull();
    expect(host.querySelector('[data-selfcheck-status="passed"]')).toBeNull();
  });

  it("routes all four blocker categories to exact existing repair targets and never guesses unknown action destinations", async () => {
    const onIntegrations = vi.fn();
    const onNavigate = vi.fn();
    const requestPermission = vi.fn();
    vi.stubGlobal("Notification", { permission: "default", requestPermission });
    const matrixWithUnknown = {
      version: 1,
      state: "blocked",
      capabilities: [
        { id: "model", state: "blocked", code: "no_model", next: "configure_model" },
        { id: "launcher", state: "blocked", code: "no_launcher", next: "install_launcher" },
        { id: "hub", state: "degraded", code: "hub_offline", next: "reconnect_hub" },
        { id: "push", state: "degraded", code: "push_disabled", next: "enable_push" },
        { id: "channel", state: "degraded", code: "no_channel", next: "future_unknown_action" },
      ],
    };
    const readinessBlocked = {
      version: 1,
      mode: "setup",
      ready: false,
      next: "claude",
      machine: { id: "m1", name: "Work Mac" },
      launcher: "claude",
      steps: [
        { id: "computer", state: "ok" },
        { id: "claude", state: "problem", code: "claude_missing", title: "Claude Code missing", action: { id: "install_claude" } },
        { id: "model", state: "problem", code: "model_route", title: "Model unavailable", action: { id: "main_chat_model" } },
        { id: "custom_step", state: "problem", title: "Future step", action: { id: "magic_future_repair" } },
      ],
    };

    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/capability-matrix")) return json(matrixWithUnknown);
      if (p.endsWith("/assistant/readiness")) return json(readinessBlocked);
      return json({}, 404);
    }));

    await act(async () => root.render(
      <QuickStartSetupSection manager="assistant-a" linkedManager="assistant-b" onIntegrations={onIntegrations} onNavigate={onNavigate} />,
    ));
    await flush();

    // 1. Model blocker from matrix -> Settings › Models › Connections.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="capability-action-model"]')!.click());
    expect(onNavigate).toHaveBeenLastCalledWith("models", { view: "connections", anchor: "settings-providers" });

    // 2. Main chat model blocker from readiness -> Settings › Models › By use.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="readiness-action-model"]')!.click());
    expect(onNavigate).toHaveBeenLastCalledWith("models", { view: "uses", anchor: "settings-model-config" });

    // 3. Hub blocker -> Settings › Hub (connection recovery / server settings).
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="capability-action-hub"]')!.click());
    expect(onNavigate).toHaveBeenLastCalledWith("hub");

    // 4. Push notifications blocker -> Settings › Notifications (never requests browser permission or sends test push).
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="capability-action-push"]')!.click());
    expect(onNavigate).toHaveBeenLastCalledWith("notifications", { anchor: "system" });
    expect(requestPermission).not.toHaveBeenCalled();

    // 5. Computer/helper blocker from readiness (install_claude) -> opens existing HelpDialog guidance in place.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="readiness-action-claude"]')!.click());
    await act(async () => vi.dynamicImportSettled());
    await flush();
    expect(document.body.textContent).toContain("curl -fsSL https://claude.ai/install.sh | bash");

    // 6. Unknown action in BOTH capability matrix and readiness NEVER guesses onIntegrations or navigates.
    expect(host.querySelector('[data-testid="capability-action-channel"]')).toBeNull();
    expect(host.querySelector('[data-capability-row="channel"] [data-unknown-action="future_unknown_action"]')).not.toBeNull();
    expect(host.querySelector('[data-readiness-blocker="custom_step"] [data-unknown-action="magic_future_repair"]')).not.toBeNull();
    expect(onIntegrations).not.toHaveBeenCalled();
  });

  it("aborts and fences in-flight preset preview and readiness probe when switching assistants", async () => {
    let previewASignal: AbortSignal | undefined;
    let probeASignal: AbortSignal | undefined;
    let resolvePreviewA!: (res: Response) => void;
    let resolveProbeA!: (res: Response) => void;
    const readinessOk = (machineName: string) => ({
      version: 1, mode: "full", ready: true, next: null, machine: { id: "m1", name: machineName }, launcher: "claude",
      steps: [{ id: "computer", state: "ok" }, { id: "claude", state: "ok" }, { id: "model", state: "unknown", action: { id: "test_assistant" } }],
    });

    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://localhost");
      const p = url.pathname;
      const mgr = headerOf(init, MANAGER_HEADER) ?? "assistant-a";
      if (p.endsWith("/onboard-presets")) return Promise.resolve(json(CATALOG));
      if (p.endsWith("/onboard-presets/preview")) {
        if (mgr === "assistant-a") {
          previewASignal = init?.signal ?? undefined;
          return new Promise<Response>((resolve) => { resolvePreviewA = resolve; });
        }
        return Promise.resolve(json({ preset: CATALOG.presets[0], changes: [] }));
      }
      if (p.endsWith("/assistant/readiness")) {
        if (url.searchParams.get("probe") === "1" && mgr === "assistant-a") {
          probeASignal = init?.signal ?? undefined;
          return new Promise<Response>((resolve) => { resolveProbeA = resolve; });
        }
        return Promise.resolve(json(readinessOk(mgr === "assistant-a" ? "Mac A" : "Mac B")));
      }
      return Promise.resolve(json({}, 404));
    }));

    await act(async () => root.render(<QuickStartSetupSection onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-run-probe"]')!.click());
    await flush(2);
    expect(previewASignal?.aborted).toBe(false);
    expect(probeASignal?.aborted).toBe(false);

    // Switch to assistant-b: both assistant-a requests abort and clear immediately.
    await act(async () => { chooseManager("assistant-b"); });
    await flush();
    expect(previewASignal?.aborted).toBe(true);
    expect(probeASignal?.aborted).toBe(true);
    expect(host.querySelector("[data-preset-preview]")).toBeNull();
    expect(host.querySelector('[data-selfcheck-status="passed"]')).toBeNull();

    // ABA switch back to assistant-a: late gen-1 preview and probe responses must never land.
    await act(async () => { chooseManager("assistant-a"); });
    await flush();
    await act(async () => {
      resolvePreviewA(json({
        preset: CATALOG.presets[3],
        changes: [{ key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } }],
      }));
      resolveProbeA(json({ ...readinessOk("Mac A"), probe: { ok: true, answer: "stale-ok" } }));
    });
    await flush();
    expect(host.querySelector("[data-preset-preview]")).toBeNull();
    expect(host.querySelector('[data-selfcheck-status="passed"]')).toBeNull();
  });

  it("wires CategoryContent -> AssistantPage -> QuickStartSetupSection so models/integrations keep linkedManager while hub/notifications omit it", async () => {
    const onNavigate = vi.fn();
    const matrixBlocked: CapabilityMatrix = {
      version: 1, state: "blocked",
      capabilities: [
        { id: "model", state: "blocked", code: "no_model", next: "configure_model" },
        { id: "launcher", state: "ok" },
        { id: "hub", state: "degraded", code: "hub_offline", next: "reconnect_hub" },
        { id: "push", state: "degraded", code: "push_disabled", next: "enable_push" },
        { id: "channel", state: "degraded", code: "no_channel", next: "connect_channel" },
      ],
    };
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/assistant")) return json({ manager: "assistant-b", machine_id: "m1", cwd: "/work" });
      if (p.endsWith("/capability-matrix")) return json(matrixBlocked);
      if (p.endsWith("/managers")) return json({ managers: [{ id: "assistant-a", name: "A" }, { id: "assistant-b", name: "B" }] });
      return json({}, 404);
    }));

    await act(async () => root.render(
      <CategoryContent
        category="assistant"
        sub={null}
        isRecoverySubpage={false}
        modelsPage="connections"
        agentSection={null}
        manager="assistant-b"
        linkedManager="assistant-b"
        search=""
        phone={false}
        integration={undefined}
        integrationsSplit={false}
        parentView={undefined}
        onNavigate={onNavigate}
        onOpenIntegration={() => {}}
        onGoBack={() => {}}
        onPageWide={() => {}}
        onOpenSettingsUrl={() => {}}
      />,
    ));
    await act(async () => vi.dynamicImportSettled());
    await flush(12);

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="capability-action-model"]')!.click());
    expect(onNavigate).toHaveBeenLastCalledWith("models", { view: "connections", anchor: "settings-providers", manager: "assistant-b" });

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="capability-action-channel"]')!.click());
    expect(onNavigate).toHaveBeenLastCalledWith("integrations", { manager: "assistant-b" });

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="capability-action-hub"]')!.click());
    expect(onNavigate).toHaveBeenLastCalledWith("hub", undefined);

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="capability-action-push"]')!.click());
    expect(onNavigate).toHaveBeenLastCalledWith("notifications", { anchor: "system" });
  });

  it("routes install_launcher (with and without readiness blocker), launcher-scoped connect_model, model_route remap, connect_channel, and standalone URL fallback", async () => {
    const onIntegrations = vi.fn();
    let readinessReply: Record<string, unknown> | null = null;
    const matrixBlocked: CapabilityMatrix = {
      version: 1, state: "blocked",
      capabilities: [
        { id: "model", state: "blocked", code: "no_model", next: "configure_model" },
        { id: "launcher", state: "blocked", code: "no_launcher", next: "install_launcher" },
        { id: "hub", state: "degraded", code: "hub_offline", next: "reconnect_hub" },
        { id: "push", state: "degraded", code: "push_disabled", next: "enable_push" },
        { id: "channel", state: "degraded", code: "no_channel", next: "connect_channel" },
      ],
    };

    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/capability-matrix")) return json(matrixBlocked);
      if (p.endsWith("/assistant/readiness")) return readinessReply ? json(readinessReply) : json({ error: "not found" }, 404);
      return json({}, 404);
    }));

    // 1. Standalone (no onNavigate): install_launcher without computer/claude readiness blocker opens /machines;
    //    hub & notifications URLs omit manager, while models preserves linkedManager; channel calls onIntegrations.
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" linkedManager="assistant-b" onIntegrations={onIntegrations} />));
    await flush();

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="capability-action-launcher"]')!.click());
    expect(window.location.pathname).toBe("/machines");

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="capability-action-hub"]')!.click());
    expect(window.location.pathname + window.location.search).toBe("/settings?tab=hub");

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="capability-action-push"]')!.click());
    expect(window.location.pathname + window.location.search + window.location.hash).toBe("/settings?tab=notifications#system");

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="capability-action-model"]')!.click());
    expect(window.location.pathname + window.location.search + window.location.hash).toBe("/settings?tab=models&view=connections&manager=assistant-b#settings-providers");

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="capability-action-channel"]')!.click());
    expect(onIntegrations).toHaveBeenCalledTimes(1);

    // 2. With readiness blockers: connect_model with launcher opens launcher-scoped providers,
    //    connect_model with code=model_route remaps to uses#settings-model-config,
    //    and install_launcher with login_claude readiness blocker opens HelpDialog guidance.
    const onNavigate = vi.fn();
    readinessReply = {
      version: 1, mode: "setup", ready: false, next: "claude",
      machine: { id: "m1", name: "Dev Mac" }, launcher: "codex",
      steps: [
        { id: "computer", state: "ok" },
        { id: "claude", state: "problem", code: "claude_login", title: "Sign in to Claude", action: { id: "login_claude" } },
        { id: "provider_key", state: "problem", code: "missing_key", title: "Missing key", launcher: "codex", action: { id: "connect_model" } },
        { id: "claude_login_model", state: "problem", code: "not_logged_in", title: "Claude not signed in", launcher: "claude", action: { id: "connect_model" } },
        { id: "gone_launcher", state: "problem", code: "launcher_missing", title: "Removed relay", launcher: "cc_gone", action: { id: "connect_model" } },
        { id: "model_pick", state: "problem", code: "model_route", title: "Model route broken", action: { id: "connect_model" } },
      ],
    };
    act(() => root.unmount());
    root = createRoot(host);
    await act(async () => root.render(
      <QuickStartSetupSection manager="assistant-a" linkedManager="assistant-b" onIntegrations={onIntegrations} onNavigate={onNavigate} />,
    ));
    await flush();

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="readiness-action-provider_key"]')!.click());
    expect(window.location.pathname + window.location.search + window.location.hash).toBe("/settings?tab=models&launcher=codex&manager=assistant-b#settings-providers");

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="readiness-action-claude_login_model"]')!.click());
    expect(window.location.pathname + window.location.search + window.location.hash).toBe("/settings?tab=models&add=1&manager=assistant-b#settings-providers");

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="readiness-action-gone_launcher"]')!.click());
    expect(window.location.pathname + window.location.search + window.location.hash).toBe("/settings?tab=models&add=1&manager=assistant-b#settings-providers");

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="readiness-action-model_pick"]')!.click());
    expect(onNavigate).toHaveBeenLastCalledWith("models", { view: "uses", anchor: "settings-model-config" });

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="capability-action-launcher"]')!.click());
    await act(async () => vi.dynamicImportSettled());
    await flush();
    expect(document.body.textContent).toContain("claude");
  });

  it("handles preview 404/503, conditional 409 reload, transient 503 apply, exact undo payload, undo while previewing, and undo drift 409", async () => {
    const applyPayloads: Record<string, unknown>[] = [];
    let previewStatus = 404;
    let previewBody: Record<string, unknown> = {};
    let applyMode: "ok" | "conflict" | "unavailable" | "undo_fail" | "undo_conflict" = "ok";
    let pendingPreviewResolve: ((r: Response) => void) | null = null;
    const changes: OnboardPresetDiff[] = [
      { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
    ];

    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const p = new URL(String(input), "http://localhost").pathname;
      const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
      if (p.endsWith("/onboard-presets")) return Promise.resolve(json(CATALOG));
      if (p.endsWith("/onboard-presets/conditional-apply")) {
        if (!isPost(init)) return Promise.resolve(json({ version: 2 }));
        applyPayloads.push(body);
        if (applyMode === "conflict") {
          return Promise.resolve(json({ code: "settings_conflict", error: "Settings changed", conflicts: CONDITIONAL_CONFLICTS }, 409));
        }
        if (applyMode === "undo_conflict") {
          return Promise.resolve(json({ code: "settings_conflict", error: "Settings changed", conflicts: CONDITIONAL_CONFLICTS }, 409));
        }
        if (applyMode === "unavailable") return Promise.resolve(json({ error: "busy" }, 503));
        if (applyMode === "undo_fail") return Promise.resolve(json({ error: "undo failed" }, 500));
        return Promise.resolve(json({ applied: true, undo: DEFAULT_UNDO }));
      }
      if (p.endsWith("/onboard-presets/preview")) {
        if (pendingPreviewResolve === null && body?.preset === "daily") {
          return new Promise<Response>((resolve) => { pendingPreviewResolve = resolve; });
        }
        if (previewStatus !== 200) return Promise.resolve(json({ error: "unsupported" }, previewStatus));
        return Promise.resolve(json({ preset: CATALOG.presets[3], changes, ...previewBody }));
      }
      return Promise.resolve(json({}, 404));
    }));

    // 1. Preview 404 renders honest unsupported notice without retry error or apply button.
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    expect(host.querySelector('[data-preview-unsupported-route="true"]')).not.toBeNull();
    expect(host.querySelector("[data-preview-error]")).toBeNull();
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')).toBeNull();

    // 2. A legacy preview hint never suppresses the real server undo payload from conditional apply v2.
    previewStatus = 200;
    previewBody = { undo_supported: false, revision: "rev-0" };
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    expect(host.querySelector("[data-preset-preview-summary]")?.getAttribute("data-preview-undoable")).toBe("true");
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush();
    expect(host.querySelector('[data-preset-applied="read_only"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="preset-undo"]')).not.toBeNull();
    // Undo it to return to a clean preview for the next checks.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-undo"]')!.click());
    await flush();
    expect(host.querySelector("[data-preset-applied]")).toBeNull();

    // 3. Apply 503 is transient (stays retryable); 409 shows expected vs current conflicts and reloads latest settings.
    previewBody = { revision: "rev-1" };
    applyMode = "unavailable";
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush();
    expect(host.querySelector('[data-preset-apply-unsupported="true"]')).toBeNull();
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')).not.toBeNull();

    applyMode = "conflict";
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush();
    expect(host.querySelector('[data-preset-conflicts="apply"]')).not.toBeNull();
    expect(host.querySelector('[data-conflict-row="assistant.readonly_mode"]')?.textContent).toContain("Expected: Ask before editing");
    expect(host.querySelector('[data-conflict-row="assistant.readonly_mode"]')?.textContent).toContain("Current: Not set");
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')).toBeNull();
    previewBody = { revision: "rev-1b" };
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-reload-latest"]')!.click());
    await flush();
    expect(host.querySelector("[data-preset-conflicts]")).toBeNull();
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')).not.toBeNull();

    applyMode = "ok";
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush();
    expect(applyPayloads.at(-1)).toEqual({
      changes: [{ key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } }],
    });
    expect(host.querySelector('[data-testid="preset-undo"]')).not.toBeNull();

    // 4. Start previewing another preset (stays pending), then click Undo while it fails: clears preview/spinner & shows Undo error.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="daily"]')!.click());
    await flush(2);
    expect(host.querySelector('[data-preset-preview="daily"]')).not.toBeNull();
    applyMode = "undo_fail";
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-undo"]')!.click());
    await flush();
    expect(applyPayloads.at(-1)).toEqual(DEFAULT_UNDO);
    expect(host.querySelector("[data-preset-preview]")).toBeNull();
    expect(host.querySelector("[data-preset-apply-error]")?.textContent).toContain("undo failed");

    // 5. Undo drift 409 keeps the applied banner, shows conflicts, writes nothing, and reload clears the stale handle.
    applyMode = "undo_conflict";
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-undo"]')!.click());
    await flush();
    expect(host.querySelector('[data-preset-conflicts="undo"]')).not.toBeNull();
    expect(host.querySelector('[data-conflict-row="assistant.readonly_mode"]')?.textContent).toContain("Expected: Ask before editing");
    expect(host.querySelector('[data-conflict-row="assistant.readonly_mode"]')?.textContent).toContain("Current: Not set");
    expect(host.querySelector('[data-preset-applied="read_only"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="preset-undo"]')).toBeNull();
    const postsBeforeReload = applyPayloads.length;
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-reload-latest"]')!.click());
    await flush();
    expect(applyPayloads.length).toBe(postsBeforeReload);
    expect(host.querySelector("[data-preset-conflicts]")).toBeNull();
    expect(host.querySelector("[data-preset-applied]")).toBeNull();
  });

  it("handles WS-down offline state, never resurrects pre-outage passed probe, fences Refresh vs probe and post-probe matrix, and enforces read-only/offline onboarding", async () => {
    const onNavigate = vi.fn();
    let probeResolve!: (r: Response) => void;
    let probeSignal: AbortSignal | undefined;
    let matrixResolves: ((r: Response) => void)[] = [];
    let holdMatrix = false;
    let readinessStatus = 200;
    let probeStatus = 200;
    let onboardingWriteCount = 0;
    const readinessOk = {
      version: 1, mode: "full", ready: true, next: null, machine: { id: "m1", name: "Mac" }, launcher: "claude",
      steps: [{ id: "computer", state: "ok" }, { id: "claude", state: "ok" }, { id: "model", state: "unknown", action: { id: "test_assistant" } }],
    };
    const matrixOk: CapabilityMatrix = {
      version: 1, state: "ok",
      capabilities: [
        { id: "model", state: "ok" }, { id: "launcher", state: "ok" },
        { id: "hub", state: "ok" }, { id: "push", state: "ok" }, { id: "channel", state: "ok" },
      ],
    };

    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://localhost");
      const p = url.pathname;
      if (p.endsWith("/capability-matrix")) {
        if (holdMatrix) return new Promise<Response>((resolve) => { matrixResolves.push(resolve); });
        return Promise.resolve(json(matrixOk));
      }
      if (p.endsWith("/onboarding")) {
        return Promise.resolve(json(onboardingReply("in_progress", "model", { computer: "completed", claude: "skipped" })));
      }
      if (p.endsWith("/onboarding/complete") || p.endsWith("/onboarding/skip")) {
        onboardingWriteCount += 1;
        return Promise.resolve(json(onboardingReply("in_progress", "first_message", { computer: "completed", claude: "skipped", model: "completed" })));
      }
      if (p.endsWith("/assistant/readiness")) {
        if (url.searchParams.get("probe") === "1") {
          if (probeStatus !== 200) return Promise.resolve(json({ error: "probe boom" }, probeStatus));
          probeSignal = init?.signal ?? undefined;
          return new Promise<Response>((resolve) => { probeResolve = resolve; });
        }
        if (readinessStatus !== 200) return Promise.resolve(json({ error: "read fail" }, readinessStatus));
        return Promise.resolve(json(readinessOk));
      }
      return Promise.resolve(json({}, 404));
    }));

    Object.assign(getState(), { conn: "online", link: { lastOnline: 0, nextTry: 0, restarting: false, networkUp: true } });
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} onNavigate={onNavigate} />));
    await flush();

    // Skipped in-progress step does NOT count toward "done" (1 of 4 done, not 2 of 4).
    expect(host.querySelector('[data-onboarding-status="in_progress"]')?.textContent).toBe("1 of 4 done");

    // Start explicit probe; trigger Refresh mid-probe -> Refresh must NOT overwrite the live probe result.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-run-probe"]')!.click());
    await flush(2);
    expect(host.querySelector('[data-selfcheck-status="checking"]')).not.toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-refresh"]')!.click());
    await flush();
    // Hold only the post-probe silent matrix refresh, then resolve the probe.
    holdMatrix = true;
    await act(async () => probeResolve(json({
      ...readinessOk,
      steps: [{ id: "computer", state: "ok" }, { id: "claude", state: "ok" }, { id: "model", state: "ok" }],
      probe: { ok: true, answer: "ok" },
    })));
    await flush();
    expect(host.querySelector('[data-selfcheck-status="passed"]')).not.toBeNull();
    expect(matrixResolves).toHaveLength(1);

    // Stale post-probe matrix response must be fenced if Refresh ran after it started.
    holdMatrix = false;
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-refresh"]')!.click());
    await flush();
    for (const resolveOld of matrixResolves) {
      await act(async () => resolveOld(json(MATRIX_MIXED)));
    }
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-advanced-toggle"]')!.click());
    await flush();
    expect(host.querySelector('[data-matrix-overall="ok"]')).not.toBeNull();

    // WS offline (conn === "offline" even while networkUp === true) invalidates passed, disables onboarding actions,
    // overrides cached matrix hub row to degraded, and selfcheck-open-hub routes to hub.
    const noopRemoval = JSON.stringify(["__noop", "__noop"]);
    await act(async () => { applyCompleteSessions([], [noopRemoval], { conn: "offline" }); });
    await flush();
    expect(host.querySelector('[data-selfcheck-status="offline"]')).not.toBeNull();
    expect(host.querySelector('[data-capability-row="hub"]')?.getAttribute("data-capability-state")).toBe("degraded");
    expect(host.querySelector<HTMLButtonElement>('[data-testid="onboarding-complete-model"]')?.disabled).toBe(true);
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="selfcheck-open-hub"]')!.click());
    expect(onNavigate).toHaveBeenLastCalledWith("hub");
    expect(onboardingWriteCount).toBe(0);

    // Coming back online NEVER resurrects the pre-outage green passed pill.
    await act(async () => { applyCompleteSessions([], [noopRemoval], { conn: "online" }); });
    await flush();
    expect(host.querySelector('[data-selfcheck-status="passed"]')).toBeNull();
    expect(host.querySelector('[data-selfcheck-status="idle"]')).not.toBeNull();

    // Mid-probe disconnect aborts the in-flight probe cleanly and unlocks subsequent probes after reconnect.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-run-probe"]')!.click());
    await flush(2);
    expect(probeSignal?.aborted).toBe(false);
    await act(async () => { window.dispatchEvent(new Event("offline")); });
    await flush();
    expect(probeSignal?.aborted).toBe(true);
    await act(async () => { window.dispatchEvent(new Event("online")); });
    await flush();

    // Explicit probe HTTP 500 -> failed; passive readiness HTTP 500 -> error RetryRow.
    probeStatus = 500;
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-run-probe"]')!.click());
    await flush();
    expect(host.querySelector('[data-selfcheck-status="failed"]')).not.toBeNull();
    readinessStatus = 500;
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-refresh"]')!.click());
    await flush();
    expect(host.querySelector("[data-selfcheck-read-error]")).not.toBeNull();

    // Read-only session hides onboarding mutation buttons and test_assistant blocker action.
    act(() => root.unmount());
    root = createRoot(host);
    readinessStatus = 200;
    Object.assign(getState(), { readOnlySession: true, conn: "online", link: { lastOnline: 0, nextTry: 0, restarting: false, networkUp: true } });
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboarding")) return json(onboardingReply("in_progress", "model", { computer: "completed" }));
      if (p.endsWith("/assistant/readiness")) {
        return json({
          version: 1, mode: "setup", ready: false, next: "model", machine: { id: "m1", name: "Mac" }, launcher: "claude",
          steps: [{ id: "model", state: "todo", title: "Test model", action: { id: "test_assistant" } }],
        });
      }
      return json({}, 404);
    }));
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    expect(host.querySelector('[data-testid="onboarding-complete-model"]')).toBeNull();
    expect(host.querySelector('[data-testid="onboarding-skip-model"]')).toBeNull();
    expect(host.querySelector('[data-testid="quickstart-run-probe"]')).toBeNull();
    expect(host.querySelector('[data-testid="readiness-action-model"]')).toBeNull();
  });

  it.each([
    { lang: "en", copy: enQuickStart, jargon: /\bhub\b|coding tool|capability readiness|\btoken\b/i },
    { lang: "zh-Hans", copy: zhQuickStart, jargon: new RegExp("\\u4e2d\\u67a2|\\u80fd\\u529b\\u5c31\\u7eea|\\u63a2\\u6d4b|\\u963b\\u585e\\u9879|\\btoken\\b", "i") },
    { lang: "ja", copy: jaQuickStart, jargon: new RegExp("\\u30cf\\u30d6|\\u6a5f\\u80fd\\u306e\\u6e96\\u5099\\u72b6\\u6cc1|\\bPC\\b|\\u5dee\\u5206|\\u30c8\\u30fc\\u30af\\u30f3|\\btoken\\b", "i") },
  ])("renders self-check and Now -> After preview cleanly with everyday wording and no uninterpolated placeholders in $lang", async ({ lang, copy, jargon }) => {
    await initI18n(lang);
    const previewReply = {
      preset: {
        id: "read_only",
        settings: [
          { key: "assistant.readonly_mode", value: { kind: "text", text: "sandbox" } },
          { key: "assistant.auto_supervision_mode", value: { kind: "text", text: "off" } },
        ],
      },
      changes: [{ key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } }],
      unsupported: [{ key: "assistant.future_flag" }],
    };
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/onboard-presets/preview")) return json(previewReply);
      if (p.endsWith("/assistant/readiness")) {
        return json({
          version: 1, mode: "full", ready: true, next: null, machine: { id: "m1", name: "Mac" }, launcher: "claude",
          steps: [{ id: "computer", state: "ok" }, { id: "claude", state: "ok" }, { id: "model", state: "ok" }],
          probe: { ok: true, answer: "ok" },
        });
      }
      return json({}, 404);
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-run-probe"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();

    expect(host.textContent).toContain(copy.selfcheck_title);
    expect(host.textContent).toContain(copy.selfcheck_status_passed);
    expect(host.textContent).toContain(copy.preview_now_after);
    expect(host.textContent).toContain(copy.preview_group_changes);
    expect(host.textContent).toContain(copy.preview_group_unchanged);
    expect(host.textContent).toContain(copy.preview_group_unsupported);
    expect(host.textContent).not.toContain("{");
    expect(host.textContent).not.toContain("}");
    expect(host.textContent).not.toMatch(jargon);
  });

  it("refuses blind legacy /apply when conditional-apply capability is absent or version 1, offers manual settings jumps, and never labels unsupported zero-diff as already matched", async () => {
    const onNavigate = vi.fn();
    let conditionalPosts = 0;
    let legacyApplyCalls = 0;
    let condResponse: () => Response = () => json({ error: "not found" }, 404);
    let previewPayload: Record<string, unknown> = {
      preset: {
        id: "read_only",
        settings: [
          { key: "assistant.readonly_mode", value: { kind: "text", text: "sandbox" } },
          { key: "assistant.auto_supervision_mode", value: { kind: "text", text: "off" } },
        ],
      },
      changes: [
        { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
        { key: "assistant.auto_supervision_mode", before: { kind: "text", text: "all" }, after: { kind: "text", text: "off" } },
      ],
      unsupported: [{ key: "assistant.future_flag" }],
    };

    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/onboard-presets/conditional-apply")) {
        if (isPost(init)) {
          conditionalPosts += 1;
          return json({ applied: true, undo: DEFAULT_UNDO });
        }
        return condResponse();
      }
      if (p.endsWith("/onboard-presets/preview")) return json(previewPayload);
      if (p.endsWith("/onboard-presets/apply")) {
        legacyApplyCalls += 1;
        return json({ applied: true, preview: previewPayload });
      }
      return json({}, 404);
    }));

    // 1. Legacy hub (404 on /conditional-apply): preview works, Apply/Undo hidden, manual jump links work, zero writes.
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} onNavigate={onNavigate} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    expect(host.querySelector('[data-preview-diff="assistant.readonly_mode"]')).not.toBeNull();
    expect(host.querySelector('[data-preset-preview-summary]')?.getAttribute("data-preview-undoable")).toBe("false");
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')).toBeNull();
    expect(host.querySelector('[data-preset-apply-unsupported="true"]')).not.toBeNull();
    expect(conditionalPosts).toBe(0);
    expect(legacyApplyCalls).toBe(0);

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-manual-safety"]')!.click());
    expect(onNavigate).toHaveBeenLastCalledWith("safety", { anchor: "assistant-write-boundary" });
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-manual-automation"]')!.click());
    expect(onNavigate).toHaveBeenLastCalledWith("automation", { anchor: "dispatch-tasks" });

    // 2. Old version 1 capability still fails closed (no Apply, no legacy write).
    act(() => root.unmount());
    root = createRoot(host);
    condResponse = () => json({ version: 1 });
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')).toBeNull();
    expect(host.querySelector('[data-preset-apply-unsupported="true"]')).not.toBeNull();
    expect(conditionalPosts).toBe(0);
    expect(legacyApplyCalls).toBe(0);

    // 3. Zero writable changes + unsupported items MUST NOT show green "Already matches" pill or claim every setting matches.
    previewPayload = {
      preset: {
        id: "read_only",
        settings: [{ key: "assistant.readonly_mode", value: { kind: "text", text: "sandbox" } }],
      },
      changes: [],
      unsupported: [{ key: "assistant.future_flag" }],
    };
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    const countPill = host.querySelector('[data-preview-count="0"]')!;
    expect(countPill.getAttribute("data-preview-has-unsupported")).toBe("true");
    expect(countPill.textContent).toBe("Supported settings unchanged");
    expect(countPill.className).not.toContain("green");
    expect(host.querySelector("[data-preview-no-changes-note]")?.textContent).toContain("Unsupported options below are not applied");
    expect(host.querySelector("[data-preview-no-changes-note]")?.textContent).not.toContain("every setting");
    expect(conditionalPosts).toBe(0);
    expect(legacyApplyCalls).toBe(0);
  });

  it("matches confirm_computer strictly by named machine id and never opens trust dialog for another pending computer", async () => {
    let readinessStepMachine = "mac-a";
    let fetchCount = 0;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/assistant/readiness")) {
        fetchCount += 1;
        return json({
          version: 1, mode: "setup", ready: false, next: "computer",
          machine: { id: readinessStepMachine, name: "Mac A" }, launcher: "claude",
          steps: [{ id: "computer", state: "todo", code: "machine_pending", machine: readinessStepMachine, title: "Confirm Mac A", action: { id: "confirm_computer" } }],
        });
      }
      return json({}, 404);
    }));

    // Mac A was already trusted elsewhere while Mac B is pending: clicking Confirm Mac A MUST NOT open Mac B's dialog.
    Object.assign(getState(), {
      features: ["machine_trust"],
      machines: [
        { id: "mac-a", name: "Mac A", online: true, trust: "trusted" },
        { id: "mac-b", name: "Mac B", online: true, trust: "pending" },
      ],
    });

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    const beforeRefreshCount = fetchCount;
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="readiness-action-computer"]')!.click());
    await act(async () => vi.dynamicImportSettled());
    await flush();

    expect(window.location.pathname).toBe("/machines");
    expect(document.body.textContent).not.toContain("Mac B");
    expect(fetchCount).toBeGreaterThan(beforeRefreshCount);

    // When Mac A itself IS pending alongside Mac B, exact match opens Mac A's confirm dialog.
    act(() => root.unmount());
    root = createRoot(host);
    window.history.replaceState(null, "", "/settings?tab=assistant");
    readinessStepMachine = "mac-a";
    Object.assign(getState(), {
      features: ["machine_trust"],
      machines: [
        { id: "mac-b", name: "Mac B", online: true, trust: "pending" },
        { id: "mac-a", name: "Mac A", online: true, trust: "pending" },
      ],
    });
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="readiness-action-computer"]')!.click());
    await act(async () => vi.dynamicImportSettled());
    await flush();
    expect(document.body.textContent).toContain("Mac A");
    expect(document.body.textContent).not.toContain("Mac B");
  });

  it("revokes a previous passed model pill on Refresh when computer is checking, model is unknown, or target changes despite ready:true", async () => {
    let passiveReply: Record<string, unknown> = {
      version: 1, mode: "full", ready: true, next: null, machine: { id: "m1", name: "Mac" }, launcher: "claude",
      steps: [{ id: "computer", state: "ok" }, { id: "claude", state: "ok" }, { id: "model", state: "ok" }],
    };
    const probeReply = {
      version: 1, mode: "full", ready: true, next: null, machine: { id: "m1", name: "Mac" }, launcher: "claude",
      steps: [{ id: "computer", state: "ok" }, { id: "claude", state: "ok" }, { id: "model", state: "ok" }],
      probe: { ok: true, answer: "ready", millis: 120 },
    };

    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://localhost");
      if (url.pathname.endsWith("/onboard-presets")) return json(CATALOG);
      if (url.pathname.endsWith("/assistant/readiness")) {
        return json(url.searchParams.get("probe") === "1" ? probeReply : passiveReply);
      }
      return json({}, 404);
    }));

    Object.assign(getState(), { conn: "online", link: { lastOnline: 0, nextTry: 0, restarting: false, networkUp: true } });
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();

    // 1. Explicit probe passes -> green pill.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-run-probe"]')!.click());
    await flush();
    expect(host.querySelector('[data-selfcheck-status="passed"]')).not.toBeNull();

    // 2. Refresh returns ready:true with computer:checking (node_reconnecting) -> MUST revoke green pill & show reconnecting note.
    passiveReply = {
      version: 1, mode: "full", ready: true, next: null, machine: { id: "m1", name: "Mac" }, launcher: "claude",
      steps: [
        { id: "computer", state: "checking", code: "node_reconnecting" },
        { id: "claude", state: "unknown" },
        { id: "model", state: "unknown" },
      ],
    };
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-refresh"]')!.click());
    await flush();
    expect(host.querySelector('[data-selfcheck-status="passed"]')).toBeNull();
    expect(host.querySelector("[data-selfcheck-reconnecting]")).not.toBeNull();

    // 3. Probe passes again, then Refresh returns ready:true with model:unknown (model switched / unverified) -> MUST revoke green pill.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-run-probe"]')!.click());
    await flush();
    expect(host.querySelector('[data-selfcheck-status="passed"]')).not.toBeNull();
    passiveReply = {
      version: 1, mode: "full", ready: true, next: null, machine: { id: "m1", name: "Mac" }, launcher: "claude",
      steps: [{ id: "computer", state: "ok" }, { id: "claude", state: "ok" }, { id: "model", state: "unknown", code: "model_unverified" }],
    };
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-refresh"]')!.click());
    await flush();
    expect(host.querySelector('[data-selfcheck-status="passed"]')).toBeNull();

    // 4. Probe passes again, then Refresh returns ready:true with model:ok on a DIFFERENT launcher (codex) -> MUST revoke green pill.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-run-probe"]')!.click());
    await flush();
    expect(host.querySelector('[data-selfcheck-status="passed"]')).not.toBeNull();
    passiveReply = {
      version: 1, mode: "full", ready: true, next: null, machine: { id: "m1", name: "Mac" }, launcher: "codex",
      steps: [{ id: "computer", state: "ok" }, { id: "claude", state: "skipped" }, { id: "model", state: "ok", launcher: "codex" }],
    };
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-refresh"]')!.click());
    await flush();
    expect(host.querySelector('[data-selfcheck-status="passed"]')).toBeNull();
  });

  it("treats 503 assistant_offline as transient unavailable (keeping Test AI model, retry, and reconnect) rather than old-version unsupported", async () => {
    const onNavigate = vi.fn();
    let readiness503 = true;
    let preview503 = true;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://localhost");
      if (url.pathname.endsWith("/onboard-presets")) return json(CATALOG);
      if (url.pathname.endsWith("/onboard-presets/preview")) {
        return preview503
          ? json({ code: "assistant_offline", error: "Assistant offline" }, 503)
          : json({ preset: CATALOG.presets[3], changes: [] });
      }
      if (url.pathname.endsWith("/assistant/readiness")) {
        if (readiness503) return json({ code: "assistant_offline", error: "Assistant offline" }, 503);
        return json({
          version: 1, mode: "full", ready: true, next: null, machine: { id: "m1", name: "Mac" }, launcher: "claude",
          steps: [{ id: "computer", state: "ok" }, { id: "claude", state: "ok" }, { id: "model", state: "ok" }],
          ...(url.searchParams.get("probe") === "1" ? { probe: { ok: true, answer: "ok" } } : {}),
        });
      }
      return json({}, 404);
    }));

    Object.assign(getState(), { conn: "online", link: { lastOnline: 0, nextTry: 0, restarting: false, networkUp: true } });
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} onNavigate={onNavigate} />));
    await flush();

    // 503 assistant_offline -> unavailable (NOT unsupported!), Test AI model button stays visible, Retry/Reconnect/Hub shown.
    expect(host.querySelector('[data-selfcheck-status="unavailable"]')).not.toBeNull();
    expect(host.querySelector('[data-selfcheck-status="unsupported"]')).toBeNull();
    expect(host.querySelector('[data-selfcheck-unavailable]')).not.toBeNull();
    expect(host.querySelector('[data-testid="quickstart-run-probe"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="selfcheck-retry-unavailable"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="selfcheck-reconnect-unavailable"]')).not.toBeNull();

    // Clicking probe while still 503 assistant_offline MUST NOT hide the probe button or switch to unsupported.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-run-probe"]')!.click());
    await flush();
    expect(host.querySelector('[data-selfcheck-status="unavailable"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="quickstart-run-probe"]')).not.toBeNull();

    // Preset preview 503 assistant_offline shows retryable error, NOT unsupported route notice.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    expect(host.querySelector("[data-preview-error]")).not.toBeNull();
    expect(host.querySelector('[data-preview-unsupported-route="true"]')).toBeNull();

    // Clicking Open server settings routes to hub; once assistant recovers, Retry clears unavailable and probe passes.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="selfcheck-open-hub-unavailable"]')!.click());
    expect(onNavigate).toHaveBeenLastCalledWith("hub");
    readiness503 = false;
    preview503 = false;
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="selfcheck-retry-unavailable"]')!.click());
    await flush();
    expect(host.querySelector('[data-selfcheck-unavailable]')).toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-run-probe"]')!.click());
    await flush();
    expect(host.querySelector('[data-selfcheck-status="passed"]')).not.toBeNull();
  });

  it("routes model_route to the active main chat with default-model backup, preserves alt_actions (API key wizard), promotes mobile primary repair over Mark done, and pushes history on phone", async () => {
    const onNavigate = vi.fn();
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboarding")) {
        return json(onboardingReply("in_progress", "model", { computer: "completed", claude: "completed" }));
      }
      if (p.endsWith("/assistant/readiness")) {
        return json({
          version: 1, mode: "setup", ready: false, next: "claude",
          machine: { id: "m1", name: "Mac" }, launcher: "claude",
          steps: [
            { id: "computer", state: "ok" },
            {
              id: "claude", state: "problem", code: "claude_missing", launcher: "claude",
              title: "Claude Code missing", detail: "Install Claude Code or use an API key.",
              action: { id: "install_claude" }, alt_actions: [{ id: "connect_model" }],
            },
            {
              id: "model", state: "problem", code: "model_route", launcher: "claude",
              title: "Picked model unavailable", detail: "This chat picked a model that cannot run.",
              action: { id: "connect_model" }, alt_actions: [{ id: "test_assistant" }],
            },
          ],
        });
      }
      return json({}, 404);
    }));

    window.history.replaceState({ personaSettingsList: true }, "", "/settings?tab=assistant");
    await act(async () => root.render(
      <QuickStartSetupSection
        manager="assistant-a"
        linkedManager="assistant-b"
        phone
        mainChat={{ sid: "conv-main", mid: "m1" }}
        onIntegrations={() => {}}
        onNavigate={onNavigate}
      />,
    ));
    await flush();

    // 1. Visual hierarchy: current onboarding step promotes primary repair CTA BEFORE demoted Mark done.
    const stepEl = host.querySelector('[data-onboarding-step="model"]')!;
    const repairBtn = stepEl.querySelector<HTMLButtonElement>('[data-testid="onboarding-repair-model"]')!;
    const markDoneBtn = stepEl.querySelector<HTMLButtonElement>('[data-testid="onboarding-complete-model"]')!;
    expect(repairBtn).not.toBeNull();
    expect(markDoneBtn).not.toBeNull();
    expect(repairBtn.compareDocumentPosition(markDoneBtn) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(repairBtn.className).toContain("bg-ink");
    expect(markDoneBtn.className).not.toContain("bg-ink");

    // 2. Alternative repair action on claude_missing ("Use an API key" -> connect_model) opens Add Provider wizard (?add=1) with pushState on phone!
    const historyLenBefore = window.history.length;
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="readiness-alt-claude-connect_model"]')!.click());
    expect(window.location.pathname + window.location.search + window.location.hash).toBe("/settings?tab=models&add=1&manager=assistant-b#settings-providers");
    expect((window.history.state as { personaSettingsList?: number } | null)?.personaSettingsList).toBe(1);
    expect(window.history.length).toBeGreaterThanOrEqual(historyLenBefore);
    expect(onNavigate).not.toHaveBeenCalled();

    // 3. Backup default model action on model_route pushes /settings?tab=models&view=uses&manager=assistant-b#settings-model-config on phone.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="readiness-alt-model-main_chat_model"]')!.click());
    expect(window.location.pathname + window.location.search + window.location.hash).toBe("/settings?tab=models&view=uses&manager=assistant-b#settings-model-config");
    expect((window.history.state as { personaSettingsList?: number } | null)?.personaSettingsList).toBe(1);

    // 4. Primary model_route repair (pick_model) opens the active Assistant's main chat directly!
    await act(async () => repairBtn.click());
    expect(window.location.pathname + window.location.search).toBe("/persona/conv-main?machine=m1&manager=assistant-b");
  });

  it("unlocks conditional apply only for a strict version 2 probe and never posts to legacy /apply", async () => {
    const changes: OnboardPresetDiff[] = [
      { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
      { key: "assistant.autopull_idle_directions", after: { kind: "boolean" } },
    ];
    const probeReplies: { label: string; reply: () => Promise<Response> }[] = [
      { label: "version 1", reply: async () => json({ version: 1 }) },
      { label: "404", reply: async () => json({ error: "missing" }, 404) },
      { label: "403", reply: async () => json({ error: "forbidden" }, 403) },
      { label: "503", reply: async () => json({ error: "busy" }, 503) },
      { label: "extra field", reply: async () => json({ version: 2, extra: true }) },
      { label: "201 version 2", reply: async () => json({ version: 2 }, 201) },
      { label: "202 version 2", reply: async () => json({ version: 2 }, 202) },
      { label: "string version", reply: async () => json({ version: "2" }) },
      { label: "html 200", reply: async () => new Response("<html>ok</html>", { status: 200, headers: { "Content-Type": "text/html" } }) },
      { label: "network error", reply: async () => Promise.reject(new TypeError("network down")) },
    ];
    for (const probe of probeReplies) {
      let conditionalPosts = 0;
      let legacyApplyPosts = 0;
      vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const p = new URL(String(input), "http://localhost").pathname;
        if (p.endsWith("/onboard-presets")) return json(CATALOG);
        if (p.endsWith("/onboard-presets/conditional-apply")) {
          if (isPost(init)) conditionalPosts += 1;
          return probe.reply();
        }
        if (p.endsWith("/onboard-presets/preview")) return json({ preset: CATALOG.presets[3], changes });
        if (p.endsWith("/onboard-presets/apply")) {
          legacyApplyPosts += 1;
          return json({ applied: true, preview: { preset: CATALOG.presets[3], changes } });
        }
        return json({}, 404);
      }));
      act(() => root.unmount());
      root = createRoot(host);
      await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
      await flush();
      await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
      await flush();
      expect(host.querySelector('[data-testid="preset-apply-confirm"]'), probe.label).toBeNull();
      expect(host.querySelector('[data-preset-apply-unsupported="true"]'), probe.label).not.toBeNull();
      expect(host.querySelector("[data-preset-preview-summary]")?.getAttribute("data-preview-undoable"), probe.label).toBe("false");
      expect(conditionalPosts, probe.label).toBe(0);
      expect(legacyApplyPosts, probe.label).toBe(0);
    }

    // Strict version 2 unlocks apply; the full apply -> undo loop posts exact payloads and consumes the undo handle.
    const posts: unknown[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/onboard-presets/conditional-apply")) {
        if (!isPost(init)) return json({ version: 2 });
        posts.push(typeof init?.body === "string" ? JSON.parse(init.body) : undefined);
        return json({ applied: true, undo: DEFAULT_UNDO });
      }
      if (p.endsWith("/onboard-presets/preview")) return json({ preset: CATALOG.presets[3], changes });
      return json({}, 404);
    }));
    act(() => root.unmount());
    root = createRoot(host);
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush();
    expect(posts).toEqual([{
      changes: [
        { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
        { key: "assistant.autopull_idle_directions", before: { kind: "unset" }, after: { kind: "boolean" } },
      ],
    }]);
    expect(host.querySelector('[data-preset-applied="read_only"]')).not.toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-undo"]')!.click());
    await flush();
    expect(posts).toHaveLength(2);
    expect(posts[1]).toEqual(DEFAULT_UNDO);
    expect(host.querySelector("[data-preset-applied]")).toBeNull();
    expect(host.querySelector('[data-testid="preset-undo"]')).toBeNull();
  });

  it("shows conflict details with expected vs current values, reloads the latest snapshot, and single-flights undo", async () => {
    let conflictMode = true;
    let previewRound = 1;
    let undoPending: ((res: Response) => void) | null = null;
    let undoPosts = 0;
    let nonConflictPosts = 0;
    const posts: unknown[] = [];
    const firstChanges: OnboardPresetDiff[] = [
      { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
    ];
    const reloadedChanges: OnboardPresetDiff[] = [
      { key: "assistant.readonly_mode", before: { kind: "text", text: "sandbox" }, after: { kind: "text", text: "prompt" } },
    ];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const p = new URL(String(input), "http://localhost").pathname;
      const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/onboard-presets/conditional-apply")) {
        if (!isPost(init)) return json({ version: 2 });
        posts.push(body);
        if (conflictMode) {
          return json({
            code: "settings_conflict",
            error: "Settings changed",
            conflicts: [
              { key: "assistant.readonly_mode", expected: { kind: "text", text: "prompt" }, actual: { kind: "text", text: "sandbox" } },
              { key: "assistant.autopull_idle_directions", expected: { kind: "unset" }, actual: { kind: "boolean", boolean: true } },
            ],
          }, 409);
        }
        nonConflictPosts += 1;
        if (nonConflictPosts === 1) return json({ applied: true, undo: DEFAULT_UNDO });
        undoPosts += 1;
        return new Promise<Response>((resolve) => { undoPending = resolve; });
      }
      if (p.endsWith("/onboard-presets/preview")) {
        return json({ preset: CATALOG.presets[3], changes: previewRound === 1 ? firstChanges : reloadedChanges });
      }
      return json({}, 404);
    }));

    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush();

    // 409 conflict: expected vs current for every item, zero applied banner, reload button offered.
    expect(host.querySelector('[data-preset-conflicts="apply"]')).not.toBeNull();
    const readOnlyConflict = host.querySelector('[data-conflict-row="assistant.readonly_mode"]')?.textContent ?? "";
    expect(readOnlyConflict).toContain("Expected: Ask before editing");
    expect(readOnlyConflict).toContain("Current: Safe read-only");
    const idleConflict = host.querySelector('[data-conflict-row="assistant.autopull_idle_directions"]')?.textContent ?? "";
    expect(idleConflict).toContain("Expected: Not set");
    expect(idleConflict).toContain("Current: On");
    expect(host.querySelector("[data-preset-applied]")).toBeNull();
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')).toBeNull();
    expect(posts).toHaveLength(1);

    // Reload latest settings re-previews from the latest snapshot and clears the conflict.
    previewRound = 2;
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-reload-latest"]')!.click());
    await flush();
    expect(host.querySelector("[data-preset-conflicts]")).toBeNull();
    expect(host.querySelector('[data-preview-diff="assistant.readonly_mode"]')?.textContent).toContain("Safe read-only");
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')).not.toBeNull();

    // Apply succeeds, then a double-clicked undo sends one request; the consumed handle leaves no second undo button.
    conflictMode = false;
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush();
    expect(host.querySelector('[data-preset-applied="read_only"]')).not.toBeNull();
    const undoBtn = host.querySelector<HTMLButtonElement>('[data-testid="preset-undo"]')!;
    await act(async () => { undoBtn.click(); undoBtn.click(); });
    await flush(2);
    expect(undoPosts).toBe(1);
    expect(posts).toHaveLength(3);
    await act(async () => undoPending?.(json({ applied: true, undo: DEFAULT_UNDO })));
    await flush();
    expect(host.querySelector("[data-preset-applied]")).toBeNull();
    expect(host.querySelector('[data-testid="preset-undo"]')).toBeNull();
  });

  it("aborts and fences an in-flight conditional apply when switching assistants", async () => {
    let applySignal: AbortSignal | null | undefined;
    let resolveApply!: (res: Response) => void;
    const changes: OnboardPresetDiff[] = [
      { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
    ];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const p = new URL(String(input), "http://localhost").pathname;
      const mgr = headerOf(init, MANAGER_HEADER) ?? "assistant-a";
      if (p.endsWith("/onboard-presets")) return Promise.resolve(json(CATALOG));
      if (p.endsWith("/onboard-presets/conditional-apply")) {
        if (!isPost(init)) return Promise.resolve(json({ version: 2 }));
        if (mgr === "assistant-a") {
          applySignal = init?.signal;
          return new Promise<Response>((resolve) => { resolveApply = resolve; });
        }
        return Promise.resolve(json({ applied: true, undo: DEFAULT_UNDO }));
      }
      if (p.endsWith("/onboard-presets/preview")) return Promise.resolve(json({ preset: CATALOG.presets[3], changes }));
      return Promise.resolve(json({}, 404));
    }));

    await act(async () => root.render(<QuickStartSetupSection onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush(2);
    expect(applySignal?.aborted).toBe(false);

    await act(async () => { chooseManager("assistant-b"); });
    await flush();
    expect(applySignal?.aborted).toBe(true);
    expect(host.querySelector("[data-preset-preview]")).toBeNull();
    await act(async () => resolveApply(json({ applied: true, undo: DEFAULT_UNDO })));
    await flush();
    expect(host.querySelector("[data-preset-applied]")).toBeNull();
    expect(host.querySelector("[data-preset-preview]")).toBeNull();
  });

  it("shows clear apply errors for 400, 403, 503 and network failures without legacy fallback", async () => {
    const changes: OnboardPresetDiff[] = [
      { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
    ];
    const modes: { label: string; status?: number; body?: unknown; reject?: boolean; expect: RegExp }[] = [
      { label: "201", status: 201, body: { applied: true, undo: DEFAULT_UNDO }, expect: /unexpected response/ },
      { label: "202", status: 202, body: { applied: true, undo: DEFAULT_UNDO }, expect: /unexpected response/ },
      { label: "400", status: 400, body: { error: "bad request" }, expect: /Could not apply preset/ },
      { label: "503", status: 503, body: { error: "busy" }, expect: /Could not apply preset/ },
      { label: "network", reject: true, expect: /Could not apply preset/ },
    ];
    for (const mode of modes) {
      let legacyCalls = 0;
      vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const p = new URL(String(input), "http://localhost").pathname;
        if (p.endsWith("/onboard-presets")) return json(CATALOG);
        if (p.endsWith("/onboard-presets/conditional-apply")) {
          if (!isPost(init)) return json({ version: 2 });
          if (mode.reject) throw new TypeError("network down");
          return json(mode.body, mode.status);
        }
        if (p.endsWith("/onboard-presets/preview")) return json({ preset: CATALOG.presets[3], changes });
        if (p.endsWith("/onboard-presets/apply")) { legacyCalls += 1; return json({}, 500); }
        return json({}, 404);
      }));
      act(() => root.unmount());
      root = createRoot(host);
      await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
      await flush();
      await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
      await flush();
      await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
      await flush();
      expect(host.querySelector("[data-preset-apply-error]")?.textContent, mode.label).toMatch(mode.expect);
      expect(host.querySelector("[data-preset-applied]"), mode.label).toBeNull();
      expect(host.querySelector('[data-testid="preset-apply-confirm"]'), mode.label).not.toBeNull();
      expect(legacyCalls, mode.label).toBe(0);
    }

    // 403 switches to the honest read-only notice and hides the confirm button.
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const p = new URL(String(input), "http://localhost").pathname;
      if (p.endsWith("/onboard-presets")) return json(CATALOG);
      if (p.endsWith("/onboard-presets/conditional-apply")) return isPost(init) ? json({ error: "forbidden" }, 403) : json({ version: 2 });
      if (p.endsWith("/onboard-presets/preview")) return json({ preset: CATALOG.presets[3], changes });
      return json({}, 404);
    }));
    act(() => root.unmount());
    root = createRoot(host);
    await act(async () => root.render(<QuickStartSetupSection manager="assistant-a" onIntegrations={() => {}} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="preset-apply-confirm"]')!.click());
    await flush();
    expect(host.querySelector('[data-preset-apply-readonly="true"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="preset-apply-confirm"]')).toBeNull();
  });

  it("completely invalidates stale preview, errors, applied banner, and busy flags on offline and fences bounded seeded probe/refresh/switch/offline interleavings", async () => {
    const noopRemoval = JSON.stringify(["__noop", "__noop"]);
    const changes: OnboardPresetDiff[] = [
      { key: "assistant.readonly_mode", before: { kind: "text", text: "prompt" }, after: { kind: "text", text: "sandbox" } },
    ];
    const readinessOk = (mgr: string, probeOk = false) => ({
      version: 1, mode: "full", ready: true, next: null,
      machine: { id: `m-${mgr}`, name: `Mac ${mgr}` }, launcher: "claude",
      steps: [{ id: "computer", state: "ok" }, { id: "claude", state: "ok" }, { id: "model", state: probeOk ? "ok" : "unknown" }],
      ...(probeOk ? { probe: { ok: true, answer: "ok" } } : {}),
    });

    // Deterministic bounded seeded property test (16 seeds) over {probe, refresh, switch, offline} interleavings.
    const SEEDS = 16;
    let rng = 0x51a7c3d1;
    const nextRand = () => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng;
    };

    let lateProbeDropped = 0;
    let latePreviewDropped = 0;
    let offlineAbortedProbe = 0;
    let switchAbortedProbe = 0;
    let refreshDuringProbeKept = 0;

    for (let seed = 0; seed < SEEDS; seed++) {
      const pendingProbes: { mgr: string; signal?: AbortSignal | null; resolve: (r: Response) => void }[] = [];
      const pendingPreviews: { mgr: string; signal?: AbortSignal | null; resolve: (r: Response) => void }[] = [];
      const pendingPassive: { mgr: string; resolve: (r: Response) => void }[] = [];
      let holdProbe = true;
      let holdPreview = true;
      let holdPassive = false;

      vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = new URL(String(input), "http://localhost");
        const p = url.pathname;
        const mgr = headerOf(init, MANAGER_HEADER) ?? "assistant-a";
        if (p.endsWith("/onboard-presets")) return Promise.resolve(json(CATALOG));
        if (p.endsWith("/onboard-presets/conditional-apply")) return Promise.resolve(json({ version: 2 }));
        if (p.endsWith("/onboard-presets/preview")) {
          if (holdPreview) {
            return new Promise<Response>((resolve) => { pendingPreviews.push({ mgr, signal: init?.signal, resolve }); });
          }
          return Promise.resolve(json({ preset: CATALOG.presets[3], changes }));
        }
        if (p.endsWith("/assistant/readiness")) {
          if (url.searchParams.get("probe") === "1") {
            if (holdProbe) {
              return new Promise<Response>((resolve) => { pendingProbes.push({ mgr, signal: init?.signal, resolve }); });
            }
            return Promise.resolve(json(readinessOk(mgr, true)));
          }
          if (holdPassive) {
            return new Promise<Response>((resolve) => { pendingPassive.push({ mgr, resolve }); });
          }
          return Promise.resolve(json(readinessOk(mgr, false)));
        }
        return Promise.resolve(json({}, 404));
      }));

      Object.assign(getState(), { conn: "online", link: { lastOnline: 0, nextTry: 0, restarting: false, networkUp: true } });
      await act(async () => root.render(<QuickStartSetupSection onIntegrations={() => {}} />));
      await flush();

      // Start both an in-flight preview AND an in-flight probe on assistant-a.
      await act(async () => host.querySelector<HTMLButtonElement>('[data-preset-card="read_only"]')!.click());
      await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-run-probe"]')!.click());
      await flush(2);
      expect(host.querySelector('[data-selfcheck-status="checking"]')).not.toBeNull();
      expect(host.querySelector('[data-preset-preview="read_only"]')).not.toBeNull();

      const branch = seed % 3;
      if (branch === 0) {
        // Offline interrupts both in-flight preview & in-flight probe -> clears ALL state, late responses NEVER land on reconnect.
        await act(async () => { applyCompleteSessions([], [noopRemoval], { conn: "offline" }); });
        await flush();
        expect(host.querySelector('[data-selfcheck-status="offline"]')).not.toBeNull();
        expect(host.querySelector("[data-preset-preview]")).toBeNull();
        expect(host.querySelector("[data-preset-apply-error]")).toBeNull();
        if (pendingProbes.at(-1)?.signal?.aborted) offlineAbortedProbe += 1;

        await act(async () => { applyCompleteSessions([], [noopRemoval], { conn: "online" }); });
        await flush();
        // Settle pre-outage probe & preview in seeded random order.
        const settlePreviewFirst = (nextRand() & 1) === 0;
        const settleAll = async () => {
          if (settlePreviewFirst) {
            for (const x of pendingPreviews.splice(0)) { await act(async () => x.resolve(json({ preset: CATALOG.presets[3], changes }))); latePreviewDropped += 1; }
            for (const x of pendingProbes.splice(0)) { await act(async () => x.resolve(json(readinessOk(x.mgr, true)))); lateProbeDropped += 1; }
          } else {
            for (const x of pendingProbes.splice(0)) { await act(async () => x.resolve(json(readinessOk(x.mgr, true)))); lateProbeDropped += 1; }
            for (const x of pendingPreviews.splice(0)) { await act(async () => x.resolve(json({ preset: CATALOG.presets[3], changes }))); latePreviewDropped += 1; }
          }
        };
        await settleAll();
        await flush();
        expect(host.querySelector('[data-selfcheck-status="passed"]')).toBeNull();
        expect(host.querySelector("[data-preset-preview]")).toBeNull();
      } else if (branch === 1) {
        // Switch A -> B (and optionally ABA back to A) interrupts both probe & preview.
        await act(async () => { chooseManager("assistant-b"); });
        await flush();
        if (pendingProbes.at(-1)?.signal?.aborted) switchAbortedProbe += 1;
        if ((nextRand() & 1) === 0) {
          await act(async () => { chooseManager("assistant-a"); });
          await flush();
        }
        for (const x of pendingProbes.splice(0)) { await act(async () => x.resolve(json(readinessOk(x.mgr, true)))); lateProbeDropped += 1; }
        for (const x of pendingPreviews.splice(0)) { await act(async () => x.resolve(json({ preset: CATALOG.presets[3], changes }))); latePreviewDropped += 1; }
        await flush();
        expect(host.querySelector('[data-selfcheck-status="passed"]')).toBeNull();
        expect(host.querySelector("[data-preset-preview]")).toBeNull();
      } else {
        // Refresh triggered mid-probe must NEVER clobber the live probe once it resolves, while offline right after wipes both.
        holdPassive = true;
        await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="quickstart-refresh"]')!.click());
        await flush(2);
        for (const x of pendingProbes.splice(0)) await act(async () => x.resolve(json(readinessOk(x.mgr, true))));
        for (const x of pendingPassive.splice(0)) await act(async () => x.resolve(json(readinessOk(x.mgr, false))));
        await flush();
        expect(host.querySelector('[data-selfcheck-status="passed"]')).not.toBeNull();
        refreshDuringProbeKept += 1;

        // Also settle preview so it is visible, then go offline -> preview & passed BOTH wiped completely.
        for (const x of pendingPreviews.splice(0)) await act(async () => x.resolve(json({ preset: CATALOG.presets[3], changes })));
        await flush();
        expect(host.querySelector('[data-preset-preview="read_only"]')).not.toBeNull();
        await act(async () => { applyCompleteSessions([], [noopRemoval], { conn: "offline" }); });
        await flush();
        expect(host.querySelector('[data-preset-preview]')).toBeNull();
        expect(host.querySelector('[data-selfcheck-status="passed"]')).toBeNull();
        await act(async () => { applyCompleteSessions([], [noopRemoval], { conn: "online" }); });
        await flush();
        expect(host.querySelector('[data-preset-preview]')).toBeNull();
        expect(host.querySelector('[data-selfcheck-status="passed"]')).toBeNull();
      }

      holdProbe = true;
      holdPreview = true;
      holdPassive = false;
      act(() => root.unmount());
      root = createRoot(host);
      resetManagerChoice();
      setRosterDefault("assistant-a");
      resetStore();
    }

    // Anti-vacuity gates: every concurrency path actually ran.
    expect(lateProbeDropped).toBeGreaterThanOrEqual(5);
    expect(latePreviewDropped).toBeGreaterThanOrEqual(5);
    expect(offlineAbortedProbe).toBeGreaterThanOrEqual(5);
    expect(switchAbortedProbe).toBeGreaterThanOrEqual(5);
    expect(refreshDuringProbeKept).toBeGreaterThanOrEqual(5);
  });
});
