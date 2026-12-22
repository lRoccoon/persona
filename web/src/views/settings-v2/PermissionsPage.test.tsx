/// <reference types="node" />
// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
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

import { connectModuleHub, resetModulesForTest } from "../../core/module-host";
import { forgetModuleSwitches } from "../../core/module-switch";
import { initI18n, t } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { getState, reset as resetStore, subscribe } from "../../lib/store";
import { PermissionsPage } from "./PermissionsPage";
import { SettingsV2Shell } from "./SettingsV2Shell";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let appShell: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const flush = async (times = 10) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function installMockObservers() {
  class FakeResizeObserver {
    private cb: ResizeObserverCallback;
    constructor(cb: ResizeObserverCallback) {
      this.cb = cb;
    }
    observe(target: Element) {
      Object.defineProperty(target, "clientWidth", { configurable: true, value: 1080 });
      this.cb([{ contentRect: { width: 1080 } } as ResizeObserverEntry], {} as ResizeObserver);
    }
    unobserve() {}
    disconnect() {}
  }

  class FakeIntersectionObserver {
    observe() {}
    unobserve() {}
    disconnect() {}
  }

  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
}

const defaultProfile = {
  manager: "assistant",
  default_permission_mode: "default",
  readonly_mode: "sandbox",
  approval_mirror_main: true,
  approval_inline_preview: false,
  owner_reply_approval: false,
  persistent_owner_action_cards: false,
  owner_reply_approval_phrases: ["发", "同意"],
};

const modelConfig = {
  default_permission_mode: "default",
  providers: [
    { id: "claude-main", name: "Claude", kind: "launcher", agent: "claude", permission_modes: ["default", "plan"] },
  ],
  purposes: [
    {
      id: "assistant",
      name: "New Persona chats",
      kind: "launcher",
      fields: ["permission_mode"],
      effective: { provider: "claude-main", permission_mode: "default" },
      effective_permission: { mode: "default", source_kind: "global_default", source_label: "Global default" },
      revision: 1,
    },
    {
      id: "agent.new",
      name: "Coding Agents",
      kind: "launcher",
      fields: ["permission_mode"],
      effective: { provider: "claude-main", permission_mode: "default" },
      effective_permission: { mode: "default", source_kind: "global_default", source_label: "Global default" },
      revision: 1,
    },
  ],
};

function installApi({
  profile = defaultProfile,
  onPut,
}: {
  profile?: Partial<typeof defaultProfile>;
  onPut?: (patch: Record<string, unknown>) => Response | Promise<Response> | undefined;
} = {}) {
  const current = { ...defaultProfile, ...profile };
  const writes: Record<string, unknown>[] = [];
  vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
    const path = String(input).split("?")[0];
    const method = (init?.method ?? "GET").toUpperCase();
    if (path.endsWith("/assistant") && method === "PUT") {
      const patch = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
      writes.push(patch);
      return await onPut?.(patch) ?? json({ ...current, ...patch });
    }
    if (path.endsWith("/assistant")) return json(current);
    if (path.endsWith("/model-config")) return json(modelConfig);
    if (path.endsWith("/assistant/outbound-messages")) return json({ identity: "bot", privacy: "rules_and_model" });
    if (path.endsWith("/assistant/standing-authorizations")) return json({ revision: 1, authorizations: [] });
    if (path.endsWith("/managers")) return json({ default: "assistant", managers: [{ id: "assistant", name: "Persona" }] });
    return json({});
  }));
  return writes;
}

function ownerGroup() {
  const group = host.querySelector<HTMLElement>('[data-settings-group="owner-reply-approval"]');
  expect(group).not.toBeNull();
  return group!;
}

function ownerToggle() {
  const toggle = ownerGroup().querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]');
  expect(toggle).not.toBeNull();
  return toggle!;
}

function ownerSummary() {
  const summary = ownerGroup().querySelector<HTMLElement>("[data-owner-approval-summary]");
  expect(summary).not.toBeNull();
  return summary!;
}

function ownerSwitch() {
  const control = ownerGroup().querySelector<HTMLButtonElement>(
    `[role="switch"][aria-label="${t("settings-assistantsettings.owner_approval_switch")}"]`,
  );
  expect(control).not.toBeNull();
  return control!;
}

function expectOwnerOpen(open: boolean) {
  expect(ownerToggle().getAttribute("aria-expanded")).toBe(String(open));
  const body = ownerGroup().querySelector<HTMLElement>(".rounded-card");
  expect(body).not.toBeNull();
  expect(body!.closest("[inert]") !== null).toBe(!open);
}

async function expandOwner() {
  if (ownerToggle().getAttribute("aria-expanded") !== "true") {
    await act(async () => ownerToggle().click());
    await flush();
  }
  expectOwnerOpen(true);
}

async function foldOwner() {
  if (ownerToggle().getAttribute("aria-expanded") === "true") {
    await act(async () => ownerToggle().click());
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 500));
    });
    await flush();
  }
  expectOwnerOpen(false);
}

async function renderPermissions(path = "/settings?tab=safety") {
  history.replaceState(null, "", path);
  await act(async () => root.render(<PermissionsPage manager="assistant" />));
  await act(async () => vi.dynamicImportSettled());
  await flush();
}

async function renderShell(path = "/settings") {
  history.replaceState(null, "", path);
  await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
  await act(async () => vi.dynamicImportSettled());
  await flush();
}

beforeAll(async () => {
  await loadPages();
});

beforeEach(async () => {
  localStorage.clear();
  connectModuleHub(getState, subscribe);
  forgetModuleSwitches();
  resetModulesForTest();
  resetStore();
  writeSettingsScrollMode(false);
  resetManagerChoice();
  setRosterDefault("assistant");
  await initI18n("en");
  installMockObservers();

  appShell = document.createElement("div");
  appShell.setAttribute("data-app-shell", "");
  host = document.createElement("div");
  appShell.append(host);
  document.body.append(appShell);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  appShell.remove();
  resetStore();
  resetModulesForTest();
  forgetModuleSwitches();
  localStorage.clear();
  writeSettingsScrollMode(false);
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("Settings v2 PermissionsPage expert disclosure", () => {
  it("folds only exact approval replies by default and preserves its full safety disclosure", async () => {
    installApi();
    await renderPermissions();

    expectOwnerOpen(false);
    expect(ownerSummary().textContent).toBe(t("settings-v2.copy_value_off"));
    expect(ownerGroup().querySelectorAll("button[aria-expanded]")).toHaveLength(1);

    for (const selector of [
      '[data-settings-group="coding-agent-permission"] input[name="coding-agent-permission-mode"]',
      '[data-settings-group="safety-approvals"] > .rounded-card',
      '[data-settings-group="protection-routing"] .rounded-card',
      '[data-settings-group="outward-confirmation"] .rounded-card',
      '[data-settings-group="outbound-messages"] .rounded-card',
      '[data-settings-group="standing-authorizations"] .rounded-card',
    ]) {
      const control = host.querySelector<HTMLElement>(selector);
      expect(control, selector).not.toBeNull();
      expect(control!.closest("[inert]"), selector).toBeNull();
    }
    for (const anchor of ["protection-routing", "outward-confirmation", "outbound-messages", "standing-authorizations"]) {
      expect(host.querySelector(`[data-settings-group="${anchor}"] [data-group-title] button[aria-expanded]`), anchor).toBeNull();
    }

    await expandOwner();
    expect(ownerGroup().textContent).toContain(t("settings-assistantsettings.owner_approval_footer"));
    expect(ownerGroup().querySelector<HTMLTextAreaElement>("#v2-owner-approval-phrases")?.closest("[inert]")).toBeNull();
    await foldOwner();
    await expandOwner();
  });

  it.each([
    { profile: { owner_reply_approval: true }, summary: "settings-v2.copy_value_on" },
    { profile: { persistent_owner_action_cards: true }, summary: "settings-v2.copy_value_off" },
  ])("reveals a non-default enabled setting and respects a later manual fold", async ({ profile, summary }) => {
    installApi({ profile });
    await renderPermissions();

    expectOwnerOpen(true);
    expect(ownerSummary().textContent).toBe(t(summary));
    await foldOwner();
    await act(async () => root.render(<PermissionsPage manager="assistant" />));
    await flush();
    expectOwnerOpen(false);
  });

  it("keeps a manual fold through an unrelated refresh and read-only protection save", async () => {
    const writes = installApi();
    await renderPermissions();
    await expandOwner();
    await foldOwner();

    await act(async () => window.dispatchEvent(new Event("focus")));
    await act(async () => root.render(<PermissionsPage manager="assistant" />));
    await flush();
    expectOwnerOpen(false);

    const readonly = host.querySelector<HTMLSelectElement>('[data-settings-row="readonly-mode"] select')!;
    await act(async () => {
      readonly.value = "prompt";
      readonly.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(writes).toContainEqual({ readonly_mode: "prompt" });
    expectOwnerOpen(false);
  });

  it.each(["owner-reply-approval", "v2-owner-approval-phrases"])(
    "reveals the group and removes inert for a direct #%s link",
    async (anchor) => {
      installApi();
      await renderPermissions(`/settings?tab=safety#${anchor}`);

      expectOwnerOpen(true);
      const target = anchor === "owner-reply-approval"
        ? ownerGroup().querySelector<HTMLElement>(".rounded-card")
        : ownerGroup().querySelector<HTMLTextAreaElement>("#v2-owner-approval-phrases");
      expect(target).not.toBeNull();
      expect(target!.closest("[inert]")).toBeNull();
    },
  );

  it("reopens from the same Settings search result after a manual fold", async () => {
    await initI18n("zh-Hans");
    installApi();
    const originalScroll = HTMLElement.prototype.scrollIntoView;
    HTMLElement.prototype.scrollIntoView = vi.fn();
    onTestFinished(() => { HTMLElement.prototype.scrollIntoView = originalScroll; });
    await renderShell();

    const searchForOwner = async () => {
      const input = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(
          input,
          t("settings-assistantsettings.owner_approval_title"),
        );
        input.dispatchEvent(new Event("input", { bubbles: true }));
      });
      await flush();
      const result = [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")]
        .find((button) => button.textContent === `${t("settings-v2.cat_safety")}›${t("settings-assistantsettings.owner_approval_title")}`);
      expect(result).not.toBeUndefined();
      await act(async () => result!.click());
      await act(async () => vi.dynamicImportSettled());
      await flush();
    };

    await searchForOwner();
    expect(location.search + location.hash).toBe("?tab=safety#owner-reply-approval");
    expectOwnerOpen(true);
    expect(ownerGroup().querySelector("#v2-owner-approval-phrases")?.closest("[inert]")).toBeNull();

    await foldOwner();
    await searchForOwner();
    expect(location.hash).toBe("#owner-reply-approval");
    expectOwnerOpen(true);
    expect(ownerGroup().querySelector("#v2-owner-approval-phrases")?.closest("[inert]")).toBeNull();
  });

  it("reopens after each of two consecutive switch save failures, even while already enabled", async () => {
    const releases: Array<(response: Response) => void> = [];
    const writes = installApi({
      profile: { owner_reply_approval: true },
      onPut: (patch) => "owner_reply_approval" in patch
        ? new Promise<Response>((resolve) => releases.push(resolve))
        : undefined,
    });
    await renderPermissions();

    for (let attempt = 0; attempt < 2; attempt++) {
      expectOwnerOpen(true);
      await act(async () => ownerSwitch().click());
      expect(ownerSwitch().disabled).toBe(true);
      await foldOwner();
      await act(async () => releases[attempt](json({ error: "Synthetic approval save failure" }, 503)));
      await flush();
      expectOwnerOpen(true);
      expect(ownerSwitch().getAttribute("aria-checked")).toBe("true");
    }
    expect(writes).toEqual([{ owner_reply_approval: false }, { owner_reply_approval: false }]);
  });

  it("reopens when saving approval phrases fails after a manual fold during the write", async () => {
    let release!: (response: Response) => void;
    const writes = installApi({
      onPut: (patch) => "owner_reply_approval_phrases" in patch
        ? new Promise<Response>((resolve) => { release = resolve; })
        : undefined,
    });
    await renderPermissions();
    await expandOwner();

    const phrases = ownerGroup().querySelector<HTMLTextAreaElement>("#v2-owner-approval-phrases")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(phrases, "approve\nconfirm");
      phrases.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const save = [...ownerGroup().querySelectorAll<HTMLButtonElement>("button")]
      .find((button) => button.textContent === t("settings-assistantsettings.owner_approval_save_phrases"))!;
    await act(async () => save.click());
    await foldOwner();
    await act(async () => release(json({ error: "Synthetic phrase save failure" }, 503)));
    await flush();

    expect(writes).toEqual([{ owner_reply_approval_phrases: ["approve", "confirm"] }]);
    expectOwnerOpen(true);
  });
});
