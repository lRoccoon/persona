// @vitest-environment jsdom
// Unit & integration tests for the lazy-loaded unified IntegrationDetail view (integrations_v2, #14847).
import { installedMailbox, preloadMailbox } from "../../test/installed-mailbox";
import { act, useLayoutEffect } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { connectModuleHub } from "../../core/module-host";
import { initI18n, t } from "../../i18n";
import { setPairedToken } from "../../lib/api";
import { ago } from "../../lib/format";
import { type ChannelDetail } from "../../lib/channels";
import type { HubConnector } from "../../lib/connectors";
import { askSignIn, signInAsked } from "../../lib/extension-auth";
import { track, type ExtensionOperation } from "../../lib/extension-operations";
import type { HubExtensionDetail } from "../../lib/extensions";
import type { FeishuBotStatus } from "../../lib/feishu-bot";
import { chooseManager, chosenManager, managerHeaderFor, pinManagerAt, resetManagerChoice } from "../../lib/manager-choice";
import { setRoster, type ManagerList } from "../../lib/managers";
import { applyCompleteSessions, getState, subscribe } from "../../lib/store";
import type { ExtensionTrust } from "../../lib/tracks";
import { FEATURES } from "./integrations/FeishuBotControls";
import { IntegrationDetail as DetailView, partitionExtensionFields } from "./IntegrationDetail";
import { IntegrationDetail } from "../../test/legacy-integration-detail";
import { projectedDetailModel } from "./integrations/projectedDetail";
import { Integrations } from "./Integrations";
import { integrationHref, integrationManager, type IntegrationsRoute } from "../../lib/settings-href";
import { decodeIntegrationsRoute, readIntegrationsAddress } from "./integrations/compat/legacy-routes";

const hubEvents = vi.hoisted(() => ({
  listeners: new Map<string, Set<(msg: Record<string, unknown>) => void>>(),
}));

vi.mock("../../lib/store", async (original) => {
  const real = await original<typeof import("../../lib/store")>();
  return {
    ...real,
    onHubEvent: (type: string, listener: (msg: Record<string, unknown>) => void) => {
      if (!hubEvents.listeners.has(type)) hubEvents.listeners.set(type, new Set());
      hubEvents.listeners.get(type)!.add(listener);
      const off = real.onHubEvent(type, listener);
      return () => {
        hubEvents.listeners.get(type)?.delete(listener);
        off();
      };
    },
  };
});

vi.mock("../../ui/atoms", async (original) => ({
  ...(await original<typeof import("../../ui/atoms")>()),
  toast: vi.fn(),
}));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface RecordedRequest {
  manager: string | null;
  url: string;
  method: string;
  body: unknown;
}

const ok = (body: unknown) => ({
  ok: true,
  status: 200,
  text: async () => JSON.stringify(body),
  headers: new Headers(),
});
const notFound = () => ({
  ok: false,
  status: 404,
  text: async () => JSON.stringify({ error: "not found" }),
  headers: new Headers(),
});

const ROSTER = {
  default: "assistant",
  managers: [
    { id: "assistant", name: "Default", builtin: true, online: true },
    { id: "work", name: "Work", builtin: false, online: true },
  ],
};

const COMPOSITE_EXTENSION: HubExtensionDetail = {
  id: "larkx",
  name: "Lark Extended",
  kind: "process",
  source: "installed",
  status: "running",
  version: "2.1.0",
  enabled: true,
  origin: "market:official/larkx",
  auto_upgrade: true,
  description: "Composite connector, channel, and inbox extension.",
  contributes: {
    connectors: ["larkx_conn"],
    channel: ["larkx_chat"],
  },
  auth: {
    title: "Workspace OAuth",
    state: "signed_in",
    account: "owner@example.com",
  },
  form: {
    fields: [
      { name: "endpoint", type: "string", format: "uri", title: "API Endpoint", section: "connection" },
      { name: "mention_prefix", type: "string", title: "Mention Prefix", section: "channel" },
      { name: "triage_rules", type: "string", title: "Triage Rules", section: "inbox" },
      { name: "display_alias", type: "string", title: "Display Alias" },
      { name: "debug_trace", type: "boolean", title: "Debug Trace", section: "advanced" },
    ],
  },
  config: {
    endpoint: "https://api.example.com",
    mention_prefix: "@bot",
    triage_rules: "Only urgent items",
    display_alias: "Team Lark",
    debug_trace: false,
  },
  secrets: [
    { name: "app_secret", title: "App Secret", required: true, set: true, hint: "1234" },
  ],
  permissions: [
    { key: "network", title: "Network access", detail: "Connects to workspace APIs" },
  ],
};

const COMPOSITE_CHANNEL: ChannelDetail = {
  id: "larkx_chat",
  name: "Lark Chat",
  kind: "im",
  source: "plugin",
  plugin: "larkx",
  settings_url: "settings/plugins/larkx",
  installed: true,
  enabled: true,
  state: "connected",
  account: { name: "Owner" },
  capabilities: { push: true, threads: true, format: "markdown" },
  bind: "qr",
  target: { kind: "main" },
  thread_mode: "channel_default",
  thread_idle_hours: 0,
  features: [{ id: "asks", title: "Questions & approvals", on: true }],
  waiting: { answers: 0, asks: 0 },
};

const COMPOSITE_CONNECTOR: HubConnector = {
  id: "larkx_conn",
  name: "Lark Workspace",
  status: "ok",
  account: "owner@example.com",
  enabled: true,
  archive: true,
  inbox: true,
  capabilities: ["login", "archive", "inbox"],
};

const FEISHU_BOT_STATUS: FeishuBotStatus = {
  enabled: true,
  connected: true,
  has_secret: true,
  from_config: false,
  app_id: "cli_example_123456",
  domain: "feishu",
  bot_name: "Persona Feishu",
  owner: { name: "Alice", paired_at: 1700000000 },
  features: { main: true, cards: false, agent_done: false, report_steps: true, answer_new_card: true, topic_cot: false, dm_cot: false, cot_answer: false, read_group: false, read_group_direct: false, all_cards: false, pushes: true, sync: true, reports: true, board: false, workbench: false, only_conclusions: false, meetings: false, agents: true },
  nudge_after: 15,
};

const FEISHU_CHANNEL: ChannelDetail = {
  id: "feishu",
  name: "Feishu",
  kind: "im",
  source: "builtin",
  installed: true,
  enabled: true,
  state: "connected",
  account: { name: "Alice" },
  capabilities: { push: true, threads: true, asks: "buttons" },
  bind: "fields",
  target: { kind: "main" },
  settings_url: "settings/connectors/feishu-bot",
  target_override: { mode: "topics" },
  features: FEATURES.map(({ key, title }) => ({ id: key, title, on: !!FEISHU_BOT_STATUS.features?.[key] })),
  waiting: { answers: 0, asks: 0 },
};

let host: HTMLDivElement;
let root: Root;
let requests: RecordedRequest[];
let projectionRead: ((request: RecordedRequest) => unknown | Promise<unknown>) | undefined;
let currentExt: HubExtensionDetail;
let currentChannels: Record<string, ChannelDetail>;
let currentConnectors: HubConnector[];
let currentMailAccounts: { id: string; email: string; provider: string; status: string }[];
let currentFeishuBot: FeishuBotStatus;
let currentRepositories: { id: string; provider?: string }[] | "error" | null;
let servedRoster: ManagerList;
let grants: Record<string, ExtensionTrust>;

const flush = async () => {
  for (let i = 0; i < 14; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const SEED_SESSION = { machine_id: "hub", session_id: "seed-1", status: "idle", updated_at: "2026-01-01T00:00:00Z" } as never;

function setStoreAssistant(integrations_v2: boolean | undefined, manager = "assistant") {
  // Ensure the seed session is present so applyCompleteSessions always hits its `also`-only branch.
  applyCompleteSessions([SEED_SESSION]);
  applyCompleteSessions([SEED_SESSION], [], {
    features: ["channels", "connectors", "extensions"],
    assistantError: null,
    assistant: {
      machine_id: "hub",
      session_id: "main-1",
      manager,
      integrations_v2,
      conversations: [],
    } as never,
  });
}

function section(id: string): HTMLElement | null {
  return host.querySelector<HTMLElement>(`[data-integration-section="${id}"]`);
}

function sectionIds(): string[] {
  return [...host.querySelectorAll<HTMLElement>("[data-integration-section]")].map((el) => el.getAttribute("data-integration-section") || "");
}

function setInputValue(input: HTMLInputElement | HTMLTextAreaElement, value: string) {
  const proto = input instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(proto, "value")!.set!;
  setter.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
  input.dispatchEvent(new Event("change", { bubbles: true }));
}

beforeEach(() => {
  requests = [];
  projectionRead = undefined;
  currentExt = structuredClone(COMPOSITE_EXTENSION);
  grants = {};
  currentChannels = {
    larkx_chat: structuredClone(COMPOSITE_CHANNEL),
    feishu: structuredClone(FEISHU_CHANNEL),
  };
  currentConnectors = [
    structuredClone(COMPOSITE_CONNECTOR),
    { id: "mail", name: "Mail", status: "ok", enabled: true, inbox: true, capabilities: ["inbox"] },
    {
      id: "github",
      name: "GitHub",
      status: "ok",
      account: "octocat",
      enabled: true,
      archive: true,
      inbox: true,
      capabilities: ["login", "archive", "inbox"],
      options: { ci: "mine", muted_repos: ["org/noisy"], ignore_branches: ["train/*"] },
    },
  ];
  currentMailAccounts = [{ id: "m1", email: "me@example.com", provider: "imap", status: "ok" }];
  currentFeishuBot = structuredClone(FEISHU_BOT_STATUS);
  currentRepositories = [{ id: "repo-1", provider: "github" }, { id: "repo-2", provider: "github" }];

  resetManagerChoice();
  setPairedToken("");
  servedRoster = ROSTER;
  setRoster(servedRoster);
  setStoreAssistant(true);
  connectModuleHub(getState, subscribe);

  vi.stubGlobal("fetch", vi.fn(async (input: string | URL, init?: RequestInit) => {
    const url = String(input);
    const method = (init?.method || "GET").toUpperCase();
    let body: unknown = undefined;
    if (typeof init?.body === "string" && init.body) {
      try { body = JSON.parse(init.body); } catch { body = init.body; }
    }
    const manager = new Headers(init?.headers).get("X-Persona-Manager");
    const request = { url, method, body, manager };
    requests.push(request);

    if (url.includes("/assistant/integrations") && projectionRead) {
      const result = await projectionRead(request);
      return result instanceof Response ? result : ok(result);
    }
    if (url.endsWith("/managers")) return ok(servedRoster);
    if (url.endsWith("/assistant")) return ok({ manager: manager ?? "assistant", integrations_v2: true });
    if (url.endsWith("/auth/tokens")) return ok({ current: "", tokens: [] });
    if (url.endsWith("/assistant/extension-trust")) {
      const grant = grants[manager ?? "assistant"];
      return grant ? ok({ items: [grant] }) : notFound();
    }
    if (url.endsWith(`/assistant/extension-trust/${currentExt.id}`) && method === "PUT") {
      const grant = { ...(body as ExtensionTrust), extension: currentExt.id };
      grants[manager ?? "assistant"] = grant;
      return ok(grant);
    }
    if (url.includes("/mail/accounts")) {
      return ok({ accounts: currentMailAccounts });
    }
    if (url.includes("/bots/feishu")) {
      if (method === "PUT" && body && typeof body === "object") {
        currentFeishuBot = { ...currentFeishuBot, ...(body as Partial<FeishuBotStatus>) };
      }
      return ok(currentFeishuBot);
    }
    if (url.includes("/connectors/github/auth")) {
      return ok({ source: "device", machines: [], missing: [] });
    }
    if (url.includes("/connectors/") && url.endsWith("/settings") && method === "PUT") {
      const m = /\/connectors\/([^/]+)\/settings/.exec(url);
      const cid = m ? decodeURIComponent(m[1]) : "";
      const found = currentConnectors.find((c) => c.id === cid && (c.manager ?? null) === manager);
      if (found && body && typeof body === "object") {
        Object.assign(found, body);
        return ok(found);
      }
      return notFound();
    }
    if (/\/connectors(\?|$)/.test(url)) {
      return ok({ connectors: currentConnectors });
    }
    if (url.endsWith("/channels")) return ok({ channels: Object.values(currentChannels) });
    if (url.includes("/channels/")) {
      const testMatch = /\/channels\/([^/?]+)\/test/.exec(url);
      if (testMatch && method === "POST") {
        return ok({ ok: true, note: "Test delivered" });
      }
      const chMatch = /\/channels\/([^/?]+)/.exec(url);
      const cid = chMatch ? decodeURIComponent(chMatch[1]) : "";
      const ch = currentChannels[cid];
      if (!ch) return notFound();
      if (method === "PUT" && body && typeof body === "object") {
        const patch = body as Partial<ChannelDetail>;
        const mode = patch.thread_mode ?? ch.thread_mode;
        const next: ChannelDetail = {
          ...ch,
          ...patch,
          target_override: mode === "per_group_and_topic"
            ? { mode: "groups_and_topics" }
            : mode === "per_topic" ? { mode: "topics" } : undefined,
        };
        currentChannels[cid] = next;
        return ok(next);
      }
      return ok(ch);
    }
    if (url.includes("/-/upgrades")) {
      return ok({ auto: true });
    }
    if (url.includes("/-/config") && method === "PUT") {
      const cfg = (body as { config?: Record<string, unknown> })?.config ?? {};
      currentExt = { ...currentExt, config: cfg as HubExtensionDetail["config"] };
      return ok(currentExt);
    }
    if (url.includes("/-/enabled") && method === "PUT") {
      const enabled = (body as { enabled?: boolean })?.enabled ?? true;
      currentExt = { ...currentExt, enabled, status: enabled ? "running" : "disabled" };
      return ok(currentExt);
    }
    if (url.includes("/extensions/") || url.includes("/plugins/")) {
      return ok(currentExt);
    }
    if (url.includes("/subscriptions/summary")) {
      return ok({ lines: [] });
    }
    if (url.includes("/assistant/repositories")) {
      if (currentRepositories === "error") return notFound();
      if (currentRepositories === null) return ok({});
      return ok({ manager: "assistant", repositories: currentRepositories });
    }
    if (url.includes("/lark/status")) {
      return ok({ configured: true, connected: true, name: "Team Lark" });
    }
    if (url.includes("/lark/accounts")) {
      return ok({ accounts: [] });
    }
    return ok({});
  }));

  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.documentElement.classList.remove("dark");
  vi.unstubAllGlobals();
  setRoster(null);
  resetManagerChoice();
});

describe("IntegrationDetail pure helpers & lazy import", () => {
  it("can be loaded via dynamic import() with both named and default exports", async () => {
    const mod = await import("./IntegrationDetail");
    expect(mod.IntegrationDetail).toBe(DetailView);
    expect(mod.default).toBe(DetailView);
  });

  it("partitions fields by section and preserves legacy/unknown fields in general", () => {
    const parts = partitionExtensionFields([
      { name: "a", type: "string", section: "connection" },
      { name: "b", type: "string" },
      { name: "c", type: "string", section: "channel" },
      { name: "d", type: "string", section: "inbox" },
      { name: "e", type: "boolean", section: "advanced" },
      { name: "f", type: "string", section: "future_section" as never },
    ]);
    expect(parts.connection.map((x) => x.name)).toEqual(["a"]);
    expect(parts.channel.map((x) => x.name)).toEqual(["c"]);
    expect(parts.inbox.map((x) => x.name)).toEqual(["d"]);
    expect(parts.general.map((x) => x.name)).toEqual(["b", "f"]);
    expect(parts.advanced.map((x) => x.name)).toEqual(["e"]);
  });

});

it.each([false, undefined])("opens the integration detail when the profile routing flag is %s", async (value) => {
  setStoreAssistant(value);
  await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "larkx", manager: "assistant" }} />));
  await flush();
  expect(host.querySelector('[data-integration-detail="larkx"]')).not.toBeNull();
});

describe("Integrations server detail", () => {
  const endpoint = "/api/v1/assistant/integrations";
  const available = { state: "available" };
  const readFailed = { state: "unavailable", reason: "read_failed" };
  const extensionRef = (manager: string) => ({ manager, kind: "extension", id: "larkx" });
  const row = (manager: string, name = "Server integration") => ({
    ref: extensionRef(manager), name, capabilities: ["channels", "tools", "future_capability"],
    origin: "installed_extension", availability: available,
  });

  async function open(sub: string, manager = "assistant") {
    const route = decodeIntegrationsRoute("integrations", sub, new URLSearchParams({ manager }));
    await act(async () => root.render(<Integrations route={route} onOpen={() => {}} onBack={() => {}} twoCol />));
    await act(async () => vi.dynamicImportSettled());
    await flush();
  }

  function announceProjection(work = true) {
    servedRoster = { ...ROSTER, managers: ROSTER.managers.map((manager) => ({
      ...manager, ...(manager.id === "assistant" || work ? { integrations_projection_v1: true } : {}),
    })) };
    setRoster(servedRoster);
  }

  function catalog(item: ReturnType<typeof row>) {
    return { items: [item], counts: { all: 1, channels: 1, data: 0, tools: 1 }, availability: [] };
  }

  it("drops the edit form after the same projected detail is authoritatively refused", async () => {
    announceProjection();
    let status = 200;
    projectionRead = ({ url }) => {
      const item = row("work");
      if (url === endpoint) return catalog(item);
      if (status !== 200) return Response.json({ error: "Projection read failed" }, { status });
      return { item, availability: [], sections: [
        { kind: "extension_configuration", ref: item.ref, availability: available, edit: "settings", configuration_groups: ["general"] },
      ] };
    };
    await open("ext:larkx", "work");
    const field = () => host.querySelector('[data-field="display_alias"] input');
    expect(field()).not.toBeNull();
    const refresh = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-integrations.refresh")}"]`)!;
    status = 503;
    await act(async () => refresh.click());
    expect(host.querySelector('[role="alert"]')).not.toBeNull();
    expect(field()).not.toBeNull();
    status = 403;
    await act(async () => refresh.click());
    expect(field()).toBeNull();
    expect(host.querySelector('[data-integration-detail="larkx"]')).toBeNull();
    expect(requests.some(({ url }) => url === "/api/v1/extensions" || url === "/api/v1/plugins")).toBe(false);
  });

  it("keeps legacy controls unavailable when the owning device cannot confirm full access", async () => {
    const original = fetch;
    const owners: (string | null)[] = [];
    vi.stubGlobal("fetch", (url: string, init?: RequestInit) => {
      if (url.endsWith("/auth/tokens")) {
        owners.push(new Headers(init?.headers).get("X-Persona-Manager"));
        return Promise.resolve(Response.json({ error: "Forbidden" }, { status: 403 }));
      }
      return original(url, init);
    });
    await open("ext:larkx", "work");
    expect(host.querySelector('[data-integration-detail="larkx"]')).not.toBeNull();
    expect(host.querySelector('[data-field="display_alias"] input')).toBeNull();
    expect(owners).toEqual(["work"]);
  });

  it("opens the second projected channel from the extension and uses its exact route for changes", async () => {
    announceProjection();
    currentChannels.larkx_alerts = { ...COMPOSITE_CHANNEL, id: "larkx_alerts", name: "Channel for alerts" };
    projectionRead = ({ url }) => {
      const item = row("work");
      if (url === endpoint) return catalog(item);
      return {
        item, availability: [],
        sections: ["larkx_chat", "larkx_alerts"].map((id) => ({
          kind: "conversation_and_push", ref: { manager: "work", kind: "channel", id }, availability: available, edit: "settings",
        })),
      };
    };
    const render = (route: IntegrationsRoute) => root.render(
      <Integrations route={route} twoCol onBack={() => {}} onOpen={(next) => {
        history.replaceState(null, "", integrationHref(next.view, integrationManager(next.scope), next.filter));
        render(next);
      }} />,
    );
    await act(async () => render(decodeIntegrationsRoute("integrations", "ext:larkx@work")));
    await act(async () => vi.dynamicImportSettled());
    await flush();
    const link = [...section("channel")!.querySelectorAll("button")].find((b) => b.textContent?.includes("Channel for alerts"))!;
    await act(async () => link.click());
    const address = readIntegrationsAddress(location.search)!;
    expect(address.route).toMatchObject({ scope: { kind: "owned", manager: "work" }, view: { kind: "channel", id: "larkx_alerts" } });
    // Cross-assistant detail stays single-pane (no foreign list rendered beside the detail).
    expect(host.querySelector("[data-integrations-split]")).toBeNull();
    expect(host.querySelector("[data-integrations-list]")).toBeNull();
    expect(host.querySelector('[data-integration-cross-assistant="work"]')).not.toBeNull();
    expect(requests.some(({ url, manager }) => url.endsWith("/channels/larkx_alerts") && manager === "work")).toBe(true);
    const enable = section("channel")!.querySelector<HTMLButtonElement>(
      `[role="switch"][aria-label="${t("settings-channels.enable", { name: "Channel for alerts" })}"]`,
    )!;
    await act(async () => enable.click());
    expect(requests.filter(({ method, url }) => method === "PUT" && url.includes("/channels/"))).toEqual([
      expect.objectContaining({ url: "/api/v1/channels/larkx_alerts", manager: "work" }),
    ]);

    // Switching to work restores normal same-assistant split-pane with the extension row selected.
    await act(async () => chooseManager("work"));
    await flush();
    expect(host.querySelector("[data-integrations-split]")).not.toBeNull();
    expect(host.querySelector('[data-integration-id="larkx"]')?.getAttribute("aria-current")).toBe("true");
  });

  it("opens the server-owned channel while a failed configuration section can be retried", async () => {
    announceProjection();
    chooseManager("work");
    currentChannels.projected_chat = { ...COMPOSITE_CHANNEL, id: "projected_chat" };
    let failed = true;
    projectionRead = ({ url }) => {
      const item = row("assistant");
      if (url === endpoint) return catalog(item);
      return {
        item, availability: [], sections: [
          { kind: "conversation_and_push", ref: { manager: "assistant", kind: "channel", id: "projected_chat" }, availability: available, edit: "settings" },
          { kind: "extension_configuration", ref: item.ref, configuration_groups: ["general"],
            availability: failed ? readFailed : available, edit: failed ? "read_only" : "settings" },
          { kind: "future_action", ref: { manager: "assistant", kind: "channel", id: "unknown_chat" }, availability: available, edit: "settings" },
        ],
      };
    };

    await open("ext:larkx");
    expect(host.querySelector('[data-integration-detail] h1')?.textContent).toBe("Server integration");
    expect(section("channel")?.querySelector("[data-channel-routing]")).not.toBeNull();
    expect(section("extension-settings")).toBeNull();
    expect(host.querySelector("[data-integrations-split]")).toBeNull();
    expect(host.querySelector("[data-integrations-list]")).toBeNull();
    expect(requests.some((r) => r.url.endsWith("/channels/projected_chat") && r.manager === "assistant")).toBe(true);
    expect(requests.some((r) => /channels\/(larkx_chat|unknown_chat)|\/api\/v1\/connectors(\?|$)/.test(r.url))).toBe(false);
    // Cross-assistant extension detail reads only the detail projection without fetching the other assistant's catalog list.
    expect(requests.some((r) => r.url === endpoint)).toBe(false);
    expect(requests.filter((r) => r.url.startsWith(endpoint)).map((r) => r.manager)).toEqual(["assistant"]);
    const alert = host.querySelector('[data-integration-detail] [role="alert"]')!;
    expect(alert.textContent).toBe(t("settings-integrations.projection_section_error"));

    failed = false;
    await act(async () => alert.parentElement?.querySelector("button")?.click());
    await flush();
    expect(host.querySelector('[data-integration-detail] [role="alert"]')).toBeNull();
    expect(section("extension-settings")?.textContent).toContain("Display Alias");
    expect(section("channel")?.querySelector("[data-channel-routing]")).not.toBeNull();
  });

  it("renders CrossAssistantBanner and Back-to-current-assistant button on real cross-assistant IntegrationDetail", async () => {
    announceProjection();
    chooseManager("work");
    projectionRead = ({ url }) => {
      const item = row("assistant", "Steam");
      if (url === endpoint) return catalog(item);
      return {
        item,
        availability: [],
        sections: [{ kind: "lifecycle", ref: item.ref, availability: available, edit: "settings" }],
      };
    };
    const opened: { route: IntegrationsRoute; action?: string }[] = [];
    const route = decodeIntegrationsRoute("integrations", "ext:larkx@assistant");
    await act(async () => root.render(
      <Integrations
        route={route}
        twoCol
        onBack={() => {}}
        onOpen={(next, action) => opened.push({ route: next, action })}
      />,
    ));
    await act(async () => vi.dynamicImportSettled());
    await flush();

    // No split pane, no other assistant's list, no catalog or market fetch.
    expect(host.querySelector("[data-integrations-split]")).toBeNull();
    expect(host.querySelector("[data-integrations-list]")).toBeNull();
    expect(requests.some((r) => r.url === endpoint)).toBe(false);
    expect(requests.some((r) => r.url.includes("/-/markets"))).toBe(false);

    // Top bar has Back-to-Work button; banner shows owner mark and Switch to Assistant button.
    const backBtn = host.querySelector<HTMLButtonElement>("[data-integration-detail-bar] button")!;
    expect(backBtn).not.toBeNull();
    expect(backBtn.textContent).toContain(t("settings-integrations.back_to_assistant", { name: "Work" }));
    const banner = host.querySelector<HTMLElement>('[data-integration-cross-assistant="assistant"]')!;
    expect(banner).not.toBeNull();
    expect(banner.querySelector('[data-owner-mark="assistant"]')).not.toBeNull();
    expect(banner.querySelector('[data-testid="integration-detail-switch-assistant"]')).not.toBeNull();

    // Clicking Back returns to current assistant's list (scope: current).
    await act(async () => backBtn.click());
    expect(opened.at(-1)).toEqual({
      route: { scope: { kind: "current" }, view: { kind: "list" }, filter: "all" },
      action: "root",
    });
  });

  it("keeps a late response from an assistant with the same id out of the newly opened detail", async () => {
    announceProjection();
    let finish!: (answer: unknown) => void;
    projectionRead = ({ url, manager }) => {
      const item = row(manager!, manager === "work" ? "Work settings" : "Home settings");
      if (url === endpoint) return catalog(item);
      const answer = { item, sections: [], availability: [] };
      return manager === "work" ? answer : new Promise<unknown>((resolve) => { finish = resolve; });
    };
    await open("ext:larkx");
    expect(finish).toBeTypeOf("function");
    await open("ext:larkx", "work");
    expect(host.querySelector('[data-integration-detail] h1')?.textContent).toBe("Work settings");
    await act(async () => finish({ item: row("assistant", "Late home settings"), sections: [], availability: [] }));
    expect(host.querySelector('[data-integration-detail] h1')?.textContent).toBe("Work settings");
    expect(host.textContent).not.toContain("Late home settings");
    expect(requests.filter((r) => r.url.endsWith("/extension/larkx")).map((r) => r.manager)).toEqual(["assistant", "work"]);
  });

  it("uses legacy detail for the assistant that does not advertise projection", async () => {
    announceProjection(false);
    await open("ext:larkx", "work");
    expect(host.querySelector('[data-integration-detail] h1')?.textContent).toBe(COMPOSITE_EXTENSION.name);
    expect(requests.some((r) => r.url.startsWith(endpoint))).toBe(false);
    expect(requests.some((r) => /\/(extensions|plugins)\/larkx\//.test(r.url) && r.manager === "work")).toBe(true);
  });

  it("shows the named assistant's confirmed information access as read only when the section says so", async () => {
    announceProjection();
    servedRoster = { ...servedRoster, managers: servedRoster.managers.map((m) => ({ ...m, extension_info_access_scoped: true })) };
    setRoster(servedRoster);
    grants.work = { extension: currentExt.id, trust: "owner", categories: [] };
    projectionRead = ({ url }) => {
      const item = row("work");
      return url === endpoint ? catalog(item) : {
        item, availability: [], sections: [
          { kind: "information_access", ref: item.ref, availability: { state: "read_only" }, edit: "read_only" },
        ],
      };
    };
    await open("ext:larkx", "work");
    const grant = host.querySelector<HTMLButtonElement>("[data-extension-info-access] [role=switch]")!;
    expect(grant?.getAttribute("aria-checked")).toBe("true");
    expect(grant.disabled).toBe(true);
    expect(requests.filter((r) => r.url.endsWith("/assistant/extension-trust")).map((r) => r.manager)).toEqual(["work"]);
  });

  it("renders the server's module-off detail without calling the bot settings", async () => {
    announceProjection();
    const item = {
      ref: { manager: "assistant", kind: "service", id: "feishu-bot" }, name: "Lark Bot",
      capabilities: ["channels"], origin: "builtin_service", availability: { state: "module_off" },
    };
    const availability = [{ source: "service", ref: item.ref, module_feature: "module.lark", availability: item.availability }];
    projectionRead = ({ url }) => url === endpoint
      ? { items: [], counts: { all: 0, channels: 0, data: 0, tools: 0 }, availability }
      : { item, sections: [], availability };
    await open("builtin:feishu-bot");
    expect(host.textContent).toContain(t("settings-integrations.feishu_module_off"));
    expect(sectionIds()).toEqual([]);
    expect(requests.some((r) => r.url.includes("/bots/feishu") || r.url.includes("/channels/feishu"))).toBe(false);
  });

  it("recovers from an advertised detail failure without opening the legacy editor", async () => {
    announceProjection();
    let failed = true;
    projectionRead = ({ url }) => {
      const item = row("assistant");
      if (url === endpoint) return catalog(item);
      return failed ? Response.json({ error: "Temporarily unavailable", code: "unavailable" }, { status: 503 })
        : { item, sections: [], availability: [] };
    };
    await open("ext:larkx");
    const alert = host.querySelector('[role="alert"]')!;
    expect(alert?.textContent).toContain("Temporarily unavailable");
    expect(requests.some((r) => /\/(extensions|plugins)\/larkx\//.test(r.url))).toBe(false);
    failed = false;
    await act(async () => alert.parentElement?.querySelector("button")?.click());
    await flush();
    expect(host.querySelector('[data-integration-detail] h1')?.textContent).toBe("Server integration");
    expect(host.querySelector('[role="alert"]')).toBeNull();
  });
});

describe("Built-in services", () => {
  it.each([
    ["mail", "mail_module_off"],
    ["feishu-bot", "feishu_module_off"],
    ["feishu", "feishu_module_off"],
    ["larkcli", "feishu_module_off"],
  ])("shows a quiet closed state and a way back on a direct link to %s", async (id, message) => {
    applyCompleteSessions([SEED_SESSION], [], { features: ["modules", "lark"] });
    const onBack = vi.fn();
    await act(async () => root.render(<IntegrationDetail target={{ kind: "builtin", id, manager: "assistant" }} onBack={onBack} />));

    expect(host.textContent).toContain(t(`settings-integrations.${message}`));
    expect(host.querySelector('[role="alert"], [role="switch"]')).toBeNull();
    expect(requests).toHaveLength(0);
    act(() => host.querySelector("button")!.click());
    expect(onBack).toHaveBeenCalledOnce();
  });

  it("keeps the Lark extension gateway usable while the Feishu bot module is off", async () => {
    applyCompleteSessions([SEED_SESSION], [], { features: ["modules", "lark"] });
    await act(async () => root.render(<IntegrationDetail target={{ kind: "builtin", id: "lark", manager: "assistant" }} />));
    expect(section("connection")?.textContent).toContain("Team Lark");
    expect(requests.some((r) => r.url.endsWith("/lark/status"))).toBe(true);
    expect(requests.some((r) => r.url.includes("/bots/") || r.url.includes("/channels/feishu"))).toBe(false);
  });

  it.skipIf(!installedMailbox)("renders Mail with Account & Connection accounts and Inbox & Sync switch", async () => {
    await preloadMailbox("Settings");
    await preloadMailbox("InboxSwitch");
    act(() => {
      root.render(<IntegrationDetail target={{ kind: "builtin", id: "mail", manager: "assistant" }} />);
    });
    await flush();

    expect(sectionIds()).toEqual(["connection", "inbox"]);
    expect(section("connection")!.textContent).toContain("me@example.com");
    expect(section("inbox")!.textContent).toContain(t("settings-hubconnector.to_inbox"));
    expect(requests.some((r) => r.url.includes("/bots/feishu"))).toBe(false);
  });

  it("gives Feishu Bot a single set of controls and refreshes its channel after a bot save", async () => {
    currentFeishuBot.agents = [{ title: "Daily review", machine_id: "computer-id", session_id: "review" }];
    applyCompleteSessions([SEED_SESSION], [], { machines: [{ id: "computer-id", name: "Office laptop" } as never] });
    const onSettings = vi.fn();
    await act(async () => {
      root.render(<IntegrationDetail target={{ kind: "builtin", id: "feishu-bot", manager: "assistant" }} onSettings={onSettings} />);
    });
    await flush();

    // Paired & connected Feishu Bot goes straight to L2-A (channel) -> L2-B (inbox) -> L3 (externalSources) -> L4 (management).
    expect(sectionIds()).toEqual(["channel", "inbox", "management"]);
    const hero = host.querySelector("[data-integration-hero]")!;
    expect(hero.textContent).toContain("Alice");
    const delivery = section("channel")!;
    expect(delivery.querySelector("[data-channel-routing]")).toBeNull();
    expect(delivery.textContent).toContain(t("settings-channels.target_row"));
    expect(delivery.textContent).toContain(t("settings-channels.target_override_topics"));
    expect(delivery.textContent).not.toContain(t("settings-channels.target_override_settings"));
    expect(delivery.textContent).not.toContain(t("settings-channels.enable", { name: FEISHU_CHANNEL.name }));
    expect(delivery.textContent).not.toContain(t("settings-channels.send_test"));
    // Send test message lives once in Hero quick action strip.
    const heroButtons = [...hero.querySelectorAll<HTMLButtonElement>("button")];
    expect(heroButtons.filter((b) => b.textContent === t("settings-feishubot.send_test"))).toHaveLength(1);
    // Core 6 switches visible immediately; remaining advanced tuning switches folded until expanded.
    const advToggle = delivery.querySelector<HTMLButtonElement>('[data-disclosure-row="feishu-advanced-tuning"] > button')!;
    expect(advToggle.getAttribute("aria-expanded")).toBe("false");
    act(() => advToggle.click());
    await flush();
    for (const { key, title } of FEATURES) {
      const switches = delivery.querySelectorAll<HTMLButtonElement>(`[role="switch"][aria-label="${title}"]`);
      expect(switches, key).toHaveLength(1);
      if (key === "all_cards") expect(switches[0].disabled).toBe(true);
    }
    // Agents driven in Feishu are folded in L3 with resolved machine name.
    const agentsToggle = host.querySelector<HTMLButtonElement>('[data-disclosure-row="feishu-agents"] > button')!;
    expect(agentsToggle.getAttribute("aria-expanded")).toBe("false");
    act(() => agentsToggle.click());
    await flush();
    const agentsContent = host.querySelector('[data-disclosure-content="feishu-agents"]')!;
    expect(agentsContent.textContent).toContain("Office laptop");
    expect(agentsContent.textContent).not.toContain("computer-id");

    // Master enable switch lives once in L1 Hero top-right.
    const enable = hero.querySelectorAll<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-feishubot.enable")}"]`);
    expect(enable).toHaveLength(1);
    requests.length = 0;
    currentChannels.feishu.state = "disabled";
    await act(async () => enable[0].click());
    await flush();
    const writes = requests.filter((r) => r.method === "PUT");
    expect(writes).toHaveLength(1);
    expect(writes[0]).toMatchObject({ url: expect.stringContaining("/bots/feishu"), body: { enabled: false } });
    expect(requests.some((r) => r.method === "GET" && r.url.endsWith("/channels/feishu"))).toBe(true);
    expect(hero.textContent).toContain(t("lib-feishu-bot.state_off"));
    expect(section("channel")!.textContent).toContain(t("settings-integrations.feishu_card_routing_topics"));
    const kbBtn = section("inbox")!.querySelector<HTMLButtonElement>('[data-settings-row="knowledge-scope-shortcut"]');
    expect(kbBtn).not.toBeNull();
    act(() => kbBtn!.click());
    expect(onSettings).toHaveBeenCalledWith("settings/knowledge#knowledge-items", "assistant");
  });

  it("renders built-in GitHub connector with Saved repositories shortcut adjacent to muted repos and tolerates repository API failure", async () => {
    const onSettings = vi.fn();
    act(() => {
      root.render(<IntegrationDetail target={{ kind: "builtin", id: "github", manager: "assistant" }} onSettings={onSettings} />);
    });
    await flush();

    // Connected GitHub elevates Inbox & event rules (L2) ahead of Account auth & connected work (L3) and DangerZone (L4).
    expect(sectionIds()).toEqual(["inbox", "connection", "management"]);
    expect(host.querySelector("[data-integration-hero]")!.textContent).toContain("octocat");
    expect(section("inbox")!.textContent).toContain("org/noisy");
    expect(section("inbox")!.querySelector('[data-settings-row="knowledge-scope-shortcut"]')).toBeNull();
    const repoBtn = section("inbox")!.querySelector<HTMLButtonElement>('[data-settings-row="saved-repositories-shortcut"]');
    expect(repoBtn).not.toBeNull();
    expect(repoBtn!.textContent).toContain(t("settings-integrations.saved_repositories_title"));
    expect(repoBtn!.textContent).toContain(t("settings-integrations.saved_repositories_count", { count: 2 }));
    act(() => repoBtn!.click());
    expect(onSettings).toHaveBeenCalledWith("settings/persona#repositories", "assistant");
    expect(requests.some((r) => r.url.includes("/bots/feishu"))).toBe(false);

    // Repository query failure does not block rendering or clicking the shortcut.
    onSettings.mockClear();
    currentRepositories = "error";
    act(() => root.render(null));
    act(() => {
      root.render(<IntegrationDetail target={{ kind: "builtin", id: "github", manager: "assistant" }} onSettings={onSettings} />);
    });
    await flush();
    const fallbackBtn = section("inbox")!.querySelector<HTMLButtonElement>('[data-settings-row="saved-repositories-shortcut"]');
    expect(fallbackBtn).not.toBeNull();
    act(() => fallbackBtn!.click());
    expect(onSettings).toHaveBeenCalledWith("settings/persona#repositories", "assistant");
  });

  it("renders Knowledge sync scope shortcut in Inbox & Sync for Mail, Lark gateway, and history-capable connectors", async () => {
    const onSettings = vi.fn();
    currentConnectors.push({
      id: "chat-history",
      name: "History Connector",
      status: "ok",
      enabled: true,
      archive: true,
      inbox: false,
      capabilities: ["history"],
    });

    for (const target of [
      ...(installedMailbox ? [{ kind: "builtin", id: "mail" } as const] : []),
      { kind: "builtin", id: "lark" } as const,
      { kind: "builtin", id: "chat-history", connectorId: "chat-history" } as const,
    ]) {
      onSettings.mockClear();
      act(() => root.render(null));
      act(() => {
        root.render(<IntegrationDetail target={{ ...target, manager: "assistant" }} onSettings={onSettings} />);
      });
      await flush();

      const kbBtn = section("inbox")?.querySelector<HTMLButtonElement>('[data-settings-row="knowledge-scope-shortcut"]');
      expect(kbBtn, `${target.id} knowledge shortcut`).not.toBeNull();
      expect(kbBtn!.textContent).toContain(t("settings-integrations.knowledge_scope_title"));
      act(() => kbBtn!.click());
      expect(onSettings).toHaveBeenCalledWith("settings/knowledge#knowledge-items", "assistant");
    }
  });

  it("omits the Back button when onBack is undefined (desktop split-pane / phone) and renders it when provided", async () => {
    const onBack = vi.fn();
    for (const target of [
      ...(installedMailbox ? [{ kind: "builtin", id: "mail" } as const] : []),
      { kind: "builtin", id: "feishu-bot" } as const,
      { kind: "extension", id: "larkx" } as const,
    ]) {
      act(() => {
        root.render(<IntegrationDetail target={{ ...target, manager: "assistant" }} />);
      });
      await flush();
      const hiddenBack = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(t("settings-integrations.back")));
      expect(hiddenBack, `${target.id} without onBack`).toBeUndefined();

      act(() => {
        root.render(<IntegrationDetail target={{ ...target, manager: "assistant" }} onBack={onBack} />);
      });
      await flush();
      const visibleBack = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(t("settings-integrations.back")));
      expect(visibleBack, `${target.id} with onBack`).toBeDefined();
      act(() => visibleBack!.click());
    }
    expect(onBack).toHaveBeenCalledTimes(installedMailbox ? 3 : 2);
  });
});

describe("Composite extension (connector + channel + sectioned config + lifecycle)", () => {
  it("renders all 5 sections inline, folds advanced fields, and saves unified config atomically", async () => {
    act(() => {
      root.render(<IntegrationDetail target={{ kind: "extension", id: "larkx", manager: "assistant" }} />);
    });
    await flush();

    expect(sectionIds()).toEqual(["connection", "channel", "inbox", "extension-settings", "management"]);

    // 1. Account & Connection: auth + floated required secret + section="connection" field
    expect(section("connection")!.textContent).toContain("Workspace OAuth");
    expect(section("connection")!.textContent).toContain("owner@example.com");
    expect(section("connection")!.textContent).toContain("App Secret");
    expect(section("connection")!.querySelector('[data-field="endpoint"]')).not.toBeNull();

    // 2. Chat & Delivery: merged Send-to + routing (thread_idle_hours hidden under channel_default) + section="channel" field
    expect(section("channel")!.textContent).toContain(t("settings-channels.target_row"));
    expect(section("channel")!.textContent).toContain(t("settings-integrations.thread_mode_title"));
    expect(section("channel")!.textContent).not.toContain(t("settings-integrations.thread_idle_hours_title"));
    expect(section("channel")!.querySelector('[data-field="mention_prefix"]')).not.toBeNull();

    // 3. Inbox & Sync: connector feeds + PolicySummaryRow + section="inbox" field + knowledge sync scope shortcut for larkx
    expect(section("inbox")!.textContent).toContain(t("settings-hubconnector.to_inbox"));
    expect(section("inbox")!.querySelector('[data-field="triage_rules"]')).not.toBeNull();
    expect(section("inbox")!.querySelector('[data-settings-row="knowledge-scope-shortcut"]')).not.toBeNull();

    // 4. Extension Settings: unsectioned field visible, advanced field folded by default (required secret floated to L2 Connection)
    expect(section("extension-settings")!.querySelector('[data-field="display_alias"]')).not.toBeNull();
    expect(section("extension-settings")!.querySelector('[data-field="debug_trace"]')).toBeNull();

    // Expand Advanced disclosure -> reveals section="advanced" field
    const advButton = section("extension-settings")!.querySelector<HTMLButtonElement>("[data-integration-advanced] button")!;
    expect(advButton.getAttribute("aria-expanded")).toBe("false");
    act(() => advButton.click());
    await flush();
    expect(advButton.getAttribute("aria-expanded")).toBe("true");
    expect(section("extension-settings")!.querySelector('[data-field="debug_trace"]')).not.toBeNull();

    // 5. Plugin Management: version, enable, updates, uninstall
    expect(section("management")!.textContent).toContain("2.1.0");
    expect(section("management")!.textContent).toContain(t("settings-extensions.uninstall"));

    // Edit fields in two different sections (connection + general) -> single unified Save persists all fields
    const endpointInput = section("connection")!.querySelector<HTMLInputElement>("#extension-field-endpoint")!;
    const aliasInput = section("extension-settings")!.querySelector<HTMLInputElement>("#extension-field-display_alias")!;
    act(() => {
      setInputValue(endpointInput, "https://next.example.com");
      setInputValue(aliasInput, "Updated Lark");
    });
    await flush();

    const saveBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("common.save"))!;
    expect(saveBtn).toBeDefined();
    await act(async () => saveBtn.click());
    await flush();

    const putCfg = requests.find((r) => r.method === "PUT" && r.url.includes("/-/config"));
    expect(putCfg).toBeDefined();
    expect(window.dispatchEvent(new Event("beforeunload", { cancelable: true }))).toBe(true);
    expect(putCfg!.body).toEqual({
      config: {
        endpoint: "https://next.example.com",
        mention_prefix: "@bot",
        triage_rules: "Only urgent items",
        display_alias: "Updated Lark",
        debug_trace: false,
      },
    });
  });

  it("waits for a channel's display name on a direct detail link", async () => {
    const originalFetch = fetch;
    let finish!: (response: Response) => void;
    const pending = new Promise<Response>((resolve) => { finish = resolve; });
    vi.stubGlobal("fetch", (url: RequestInfo | URL, init?: RequestInit) =>
      String(url).endsWith("/channels/internal-channel-id") ? pending : originalFetch(url, init));
    await act(async () => root.render(
      <IntegrationDetail target={{ kind: "builtin", id: "internal-channel-id", channelId: "internal-channel-id", connectorId: null, manager: "assistant" }} />,
    ));
    expect(host.textContent).not.toContain("internal-channel-id");
    await act(async () => finish(new Response(JSON.stringify({ ...COMPOSITE_CHANNEL, id: "internal-channel-id" }))));
    expect(host.querySelector("h1")?.textContent).toBe(COMPOSITE_CHANNEL.name);
  });

  it.each(["settings/plugins/other", "settings/plugins/larkx"])("shows read-only channel activity and routes More settings only to another page (%s)", async (url) => {
    const onSettings = vi.fn();
    const when = new Date().toISOString();
    Object.assign(currentChannels.larkx_chat, { read_only: true, settings_url: url, last_event_at: when });
    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "larkx", manager: "assistant" }} onSettings={onSettings} />));
    await flush();
    expect(host.querySelector("h1")?.closest("section")?.textContent).toContain(t("settings-channels.last_event", { when: ago(when) }));
    const more = [...section("channel")!.querySelectorAll("button")].find((b) => b.textContent === t("settings-channels.more_settings"));
    if (url.endsWith("other")) {
      expect(more).toBeDefined();
      act(() => more!.click());
      expect(onSettings).toHaveBeenCalledWith(url, "assistant");
    } else {
      expect(more).toBeUndefined();
    }
  });

  it("keeps the override link when it opens another integration", async () => {
    const onSettings = vi.fn();
    currentChannels.larkx_chat.settings_url = "settings/plugins/other";
    currentChannels.larkx_chat.target_override = { mode: "threads" };
    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "larkx", manager: "assistant" }} onSettings={onSettings} />));
    await flush();
    const link = [...section("channel")!.querySelectorAll("button")].find(
      (b) => b.textContent === t("settings-channels.target_override_extension_settings"),
    );
    expect(link).toBeDefined();
    act(() => link!.click());
    expect(onSettings).toHaveBeenCalledWith("settings/plugins/other", "assistant");
  });

  it("acknowledges a routing save and reconciles with a fresh read while an older refresh is pending", async () => {
    const fetchNow = fetch;
    let finishPut!: () => void;
    let finishOldRead!: () => void;
    let finishReconcile!: () => void;
    let delayNextRead = false;
    let delayReconcile = false;
    vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) => {
      if (!String(input).endsWith("/channels/larkx_chat")) return fetchNow(input, init);
      if (init?.method === "PUT") {
        return new Promise((resolve) => {
          finishPut = () => resolve(ok({ ...COMPOSITE_CHANNEL, thread_mode: "per_topic" }));
        });
      }
      if (delayNextRead) {
        delayNextRead = false;
        const stale = { ...currentChannels.larkx_chat };
        return new Promise((resolve) => { finishOldRead = () => resolve(ok(stale)); });
      }
      if (delayReconcile) {
        delayReconcile = false;
        return new Promise((resolve) => { finishReconcile = () => resolve(ok(currentChannels.larkx_chat)); });
      }
      return fetchNow(input, init);
    });
    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "larkx", manager: "assistant" }} />));
    await flush();
    const delivery = section("channel")!;
    const option = (label: string) => [...delivery.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find(
      (b) => b.textContent?.includes(label),
    )!;
    const enable = delivery.querySelector<HTMLButtonElement>('[role="switch"]')!;
    const topic = t("settings-integrations.thread_mode_topic_title");
    delayNextRead = true;
    const refresh = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-integrations.refresh")}"]`)!;
    await act(async () => refresh.click());
    await act(async () => option(topic).click());
    expect(enable.disabled).toBe(true);
    expect(option(topic).getAttribute("aria-checked")).toBe("true");

    currentChannels.larkx_chat.thread_mode = "per_group_and_topic";
    const groupTopic = t("settings-integrations.thread_mode_group_topic_title");
    delayReconcile = true;
    await act(async () => finishPut());

    expect(delivery.textContent).toContain(t("settings-configuration.saved"));
    expect(delivery.textContent).not.toContain(t("settings-integrations.routing_saved"));
    expect(option(topic).getAttribute("aria-checked")).toBe("true");
    await act(async () => finishOldRead());
    expect(option(topic).getAttribute("aria-checked")).toBe("true");
    await act(async () => finishReconcile());
    expect(option(groupTopic).getAttribute("aria-checked")).toBe("true");
    expect(delivery.textContent).not.toContain(t("settings-configuration.error_configuration_conflict"));
    expect(delivery.querySelector<HTMLButtonElement>('[role="switch"]')!.disabled).toBe(false);
  });

  it("keeps an unsaved channel routing field through refresh and switching between one and two columns", async () => {
    currentChannels.larkx_chat.thread_mode = "per_group_and_topic";
    const onOpen = vi.fn();
    const draw = (wide: boolean) => act(async () => root.render(<Integrations route={decodeIntegrationsRoute("integrations", "ext:larkx")} twoCol={wide} onOpen={onOpen} onBack={() => {}} />));
    await draw(true);
    await act(async () => vi.dynamicImportSettled());

    const field = () => host.querySelector<HTMLElement>('[data-configuration-field="thread_idle_hours"]')!;
    const input = () => field().querySelector<HTMLInputElement>("input")!;
    await act(async () => setInputValue(input(), "48"));
    currentChannels.larkx_chat = { ...currentChannels.larkx_chat, thread_mode: "per_topic", thread_idle_hours: 24 };
    const refresh = host.querySelector<HTMLButtonElement>(`[data-integration-detail] button[aria-label="${t("settings-integrations.refresh")}"]`)!;
    await act(async () => refresh.click());

    expect(input().value).toBe("48");
    expect(section("channel")?.querySelector('[role="radio"][aria-checked="true"]')?.textContent)
      .toContain(t("settings-integrations.thread_mode_topic_title"));
    // The narrow Settings host can also replace the detail subtree.
    await act(async () => root.render(null));
    for (const wide of [false, true]) {
      await draw(wide);
      await act(async () => vi.dynamicImportSettled());
      expect(input().value).toBe("48");
      expect(!!host.querySelector("[data-integrations-split]")).toBe(wide);
    }
    const save = [...field().querySelectorAll("button")].find((b) => b.textContent === t("settings-configuration.save"))!;
    await act(async () => save.click());
    expect(requests.filter((r) => r.url.endsWith("/channels/larkx_chat") && r.method === "PUT").map((r) => r.body))
      .toEqual([{ thread_idle_hours: 48 }]);
    expect(currentChannels.larkx_chat).toMatchObject({ thread_idle_hours: 48, thread_mode: "per_topic" });
  });

  it("saves thread_mode and thread_idle_hours via PUT /api/v1/channels/{id} and sends test messages", async () => {
    act(() => {
      root.render(<IntegrationDetail target={{ kind: "extension", id: "larkx", manager: "assistant" }} onSettings={vi.fn()} />);
    });
    await flush();

    // thread_idle_hours is hidden while thread_mode is channel_default.
    expect(section("channel")!.querySelector('[data-configuration-field="thread_idle_hours"]')).toBeNull();

    // Switch thread_mode to per_group_and_topic -> reveals thread_idle_hours and presets
    const groupTopicOption = [...section("channel")!.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) =>
      b.textContent?.includes(t("settings-integrations.thread_mode_group_topic_title")),
    )!;
    expect(groupTopicOption).toBeDefined();
    await act(async () => groupTopicOption.click());
    await flush();

    const modePut = requests.find((r) => r.method === "PUT" && r.url.includes("/channels/larkx_chat"));
    expect(modePut?.body).toEqual({ thread_mode: "per_group_and_topic" });
    // Response updated target_override -> override hint appears immediately
    expect(section("channel")!.textContent).toContain(t("settings-channels.target_override_groups_and_topics"));

    expect(section("channel")!.textContent).not.toContain(t("settings-channels.target_override_extension_settings"));

    // Update thread_idle_hours to 48 and click Save inside the ConfigurationForm field
    const idleField = section("channel")!.querySelector<HTMLElement>('[data-configuration-field="thread_idle_hours"]')!;
    expect(idleField.querySelector("[data-thread-idle-presets]")).not.toBeNull();
    const idleInput = idleField.querySelector<HTMLInputElement>("input")!;
    act(() => setInputValue(idleInput, "48"));
    await flush();

    const idleSave = [...idleField.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("settings-configuration.save"))!;
    await act(async () => idleSave.click());
    await flush();

    const idlePut = requests.filter((r) => r.method === "PUT" && r.url.includes("/channels/larkx_chat")).pop();
    expect(idlePut?.body).toEqual({ thread_idle_hours: 48 });

    // Send test message lives in L1 Hero action strip (uninterrupted by static capabilities)
    const hero = host.querySelector("[data-integration-hero]")!;
    const testBtn = [...hero.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(t("settings-channels.send_test")))!;
    await act(async () => testBtn.click());
    await flush();
    expect(requests.some((r) => r.method === "POST" && r.url.includes("/channels/larkx_chat/test"))).toBe(true);
    expect(hero.querySelector('[role="status"]')?.textContent).toBe("Test delivered");
  });

  it.each([
    ["assistant", true, "routing_unconfirmed"],
    ["work", false, "routing_hub_unsupported"],
    ["work", true, null],
  ] as const)("uses the profile confirmed for the channel owner (%s, enabled=%s)", async (manager, enabled, reason) => {
    currentChannels.larkx_chat.thread_mode = "per_group_and_topic";
    const fetchNow = fetch;
    let respond!: (value: Response) => void;
    vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) => {
      if (!String(input).endsWith("/assistant")) return fetchNow(input, init);
      expect(new Headers(init?.headers).get("X-Persona-Manager")).toBe("work");
      return new Promise<Response>(resolve => { respond = resolve; });
    });
    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "larkx", manager: "work" }} />));
    await flush();
    const routing = host.querySelector("[data-channel-routing]")!;
    const mode = routing.querySelector<HTMLButtonElement>('[role="radio"]')!;
    const idle = routing.querySelector<HTMLInputElement>("input")!;
    expect([mode.matches(":disabled"), idle.disabled]).toEqual([true, true]);
    expect(routing.textContent).toContain(t("settings-integrations.routing_unconfirmed"));
    await act(async () => respond(Response.json({ manager, integrations_v2: enabled })));
    expect([mode.matches(":disabled"), idle.disabled]).toEqual([!!reason, !!reason]);
    if (reason) {
      expect(routing.textContent).toContain(t(`settings-integrations.${reason}`));
      await act(async () => mode.click());
      expect(requests.some(r => r.url.endsWith("/channels/larkx_chat") && r.method === "PUT")).toBe(false);
    }
  });
});

describe("Older Hub and legacy extension graceful degradation", () => {
  it.each([
    ["built-in voice", { id: "voice", kind: "voice", source: "builtin" }, false],
    ["app", { kind: "app" }, false],
    ["market", { source: "market" }, false],
    ["uninstalled plugin", { installed: false }, false],
    ["read-only plugin", { read_only: true }, false],
    ["mention plugin", { kind: "mention" }, true],
  ] as const)("shows the expected routing controls for %s", async (_name, patch, visible) => {
    const channel = "source" in patch && patch.source === "builtin"
      ? { ...FEISHU_CHANNEL, ...patch, id: "voice", name: "Voice" }
      : { ...COMPOSITE_CHANNEL, ...patch };
    currentChannels[channel.id] = channel;
    const target = channel.source === "builtin"
      ? { kind: "builtin" as const, id: channel.id, channelId: channel.id, connectorId: null }
      : { kind: "extension" as const, id: "larkx" };
    act(() => root.render(<IntegrationDetail target={{ ...target, manager: "assistant" }} />));
    await flush();
    expect(section("channel")).not.toBeNull();
    expect(!!section("channel")!.querySelector("[data-channel-routing]")).toBe(visible);
  });

  it("degrades routing controls to read-only on an older Hub omitting thread_mode/thread_idle_hours", async () => {
    currentChannels.larkx_chat = {
      ...COMPOSITE_CHANNEL,
      thread_mode: undefined,
      thread_idle_hours: undefined,
    };

    act(() => {
      root.render(<IntegrationDetail target={{ kind: "extension", id: "larkx", manager: "assistant" }} />);
    });
    await flush();

    const ch = section("channel")!;
    expect(ch.textContent).toContain(t("settings-integrations.routing_hub_unsupported"));
    const radios = [...ch.querySelectorAll<HTMLButtonElement>('[data-configuration-field="thread_mode"] [role="radio"]')];
    expect(radios.length).toBe(3);
    // Fieldset is disabled so clicking does not issue an unsupported PUT
    const fieldset = ch.querySelector<HTMLFieldSetElement>('[data-configuration-field="thread_mode"] fieldset');
    expect(fieldset?.disabled).toBe(true);
    expect(requests.some((r) => r.method === "PUT" && r.url.includes("/channels/"))).toBe(false);
  });

  it("renders legacy extensions without section metadata seamlessly and omits unused sections", async () => {
    currentExt = {
      id: "legacy-tool",
      name: "Legacy Tool",
      kind: "process",
      source: "installed",
      status: "running",
      version: "1.0.0",
      enabled: true,
      origin: "market:official/legacy-tool",
      auto_upgrade: false,
      form: {
        fields: [
          { name: "api_url", type: "string", title: "API URL" },
          { name: "max_items", type: "integer", title: "Max Items", default: 20 },
        ],
      },
      config: { api_url: "https://legacy.example.com" },
    };

    // Verify both light and dark themes render without error or hard-coded theme issues
    document.documentElement.classList.add("dark");
    act(() => {
      root.render(<IntegrationDetail target={{ kind: "extension", id: "legacy-tool", manager: "assistant" }} />);
    });
    await flush();

    expect(sectionIds()).toEqual(["extension-settings", "management"]);
    expect(section("extension-settings")!.querySelector('[data-field="api_url"]')).not.toBeNull();
    expect(section("extension-settings")!.querySelector('[data-field="max_items"]')).not.toBeNull();
    expect(section("extension-settings")!.querySelector("[data-integration-advanced]")).toBeNull();
    expect(host.querySelector('[data-settings-row="saved-repositories-shortcut"]')).toBeNull();
    expect(host.querySelector('[data-settings-row="knowledge-scope-shortcut"]')).toBeNull();
  });

  it("shows Knowledge sync scope shortcut for an external extension whose connector advertises history capability", async () => {
    const onSettings = vi.fn();
    currentExt = {
      id: "acme-chat",
      name: "Acme Chat",
      kind: "process",
      source: "installed",
      status: "running",
      version: "1.0.0",
      enabled: true,
      origin: "market:official/acme-chat",
      contributes: { connectors: ["acme_conn"] },
    };
    currentConnectors = [
      { id: "acme_conn", name: "Acme", status: "ok", enabled: true, archive: true, capabilities: ["history"] },
    ];

    act(() => {
      root.render(<IntegrationDetail target={{ kind: "extension", id: "acme-chat", manager: "assistant" }} onSettings={onSettings} />);
    });
    await flush();

    const kbBtn = section("inbox")?.querySelector<HTMLButtonElement>('[data-settings-row="knowledge-scope-shortcut"]');
    expect(kbBtn).not.toBeNull();
    act(() => kbBtn!.click());
    expect(onSettings).toHaveBeenCalledWith("settings/knowledge#knowledge-items", "assistant");
  });

  it("shows Saved repositories shortcut for a GitHub-compatible extension", async () => {
    const onSettings = vi.fn();
    currentExt = {
      id: "github-extra",
      name: "GitHub Extra",
      kind: "process",
      source: "installed",
      status: "running",
      version: "1.0.0",
      enabled: true,
      origin: "market:official/github-extra",
      contributes: { repository_providers: ["github"] },
    };

    act(() => {
      root.render(<IntegrationDetail target={{ kind: "extension", id: "github-extra", manager: "assistant" }} onSettings={onSettings} />);
    });
    await flush();

    const repoBtn = section("connection")?.querySelector<HTMLButtonElement>('[data-settings-row="saved-repositories-shortcut"]');
    expect(repoBtn).not.toBeNull();
    expect(repoBtn!.textContent).toContain(t("settings-integrations.saved_repositories_count", { count: 2 }));
    act(() => repoBtn!.click());
    expect(onSettings).toHaveBeenCalledWith("settings/persona#repositories", "assistant");
  });
});

describe("manager-owned integration links", () => {
  it("binds every Feishu app-creation step to the detail's assistant", async () => {
    currentFeishuBot = { ...currentFeishuBot, has_secret: false, owner: null };
    const originalFetch = fetch;
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (!url.endsWith("/channels/feishu/bind")) return originalFetch(url, init);
      const body = JSON.parse(String(init?.body));
      requests.push({ url, method: "POST", manager: new Headers(init?.headers).get("X-Persona-Manager"), body });
      return Response.json(body.step ? { done: true } : {
        step: "register", fields: [{ name: "code", label: "Registration code", required: true }],
      });
    }));
    await act(async () => root.render(<IntegrationDetail target={{ kind: "builtin", id: "feishu-bot", manager: "work" }} />));
    const create = [...host.querySelectorAll("button")].find((b) => b.textContent === t("settings-feishubot.create_start"))!;
    await act(async () => create.click());
    await flush();
    chooseManager("work");
    const form = section("connection")!.querySelector("form")!;
    await act(async () => setInputValue(form.querySelector("input")!, "example-code"));
    await act(async () => form.requestSubmit());
    expect(requests.filter((r) => r.url.endsWith("/channels/feishu/bind")).map(({ manager, body }) => [manager, body])).toEqual([
      ["work", { step: "", values: {} }],
      ["work", { step: "register", values: { code: "example-code" } }],
    ]);
  });

  it("locks projected Feishu credentials and keeps enable, pair and unpair scoped and usable", async () => {
    currentFeishuBot = { ...currentFeishuBot, owner: null, enabled: false, from_config: false };
    const ref = { manager: "work", kind: "service", id: "feishu-bot" } as const;
    const availability = { state: "available" } as const;
    const projection = {
      detail: {
        item: { ref, name: "Feishu Bot", origin: "builtin_service", capabilities: ["channels"], availability },
        availability: [],
        sections: [{ kind: "connection", ref, availability, edit: "settings", credentials_read_only: true }],
      },
      refresh: vi.fn(), loading: false,
    } as const;
    await act(async () => root.render(<DetailView
      target={{ kind: "builtin", id: "feishu-bot", manager: "work" }} model={projectedDetailModel(projection.detail as never, projection.refresh, projection.loading)} />));
    const button = (label: string) => [...document.body.querySelectorAll<HTMLButtonElement>("button")]
      .find((b) => b.textContent?.trim() === t(label))!;
    // Custom credentials live in L4 DisclosureRow.
    const credToggle = host.querySelector<HTMLButtonElement>('[data-disclosure-row="feishu-credentials"] > button')!;
    await act(async () => credToggle.click());
    const credContent = host.querySelector('[data-disclosure-content="feishu-credentials"]')!;
    expect([...credContent.querySelectorAll<HTMLInputElement | HTMLSelectElement>("input, select")].map((field) => field.disabled))
      .toEqual([true, true, true]);
    expect(button("settings-feishubot.verify_save").disabled).toBe(true);
    // Master enable switch lives in L1 Hero.
    const enable = host.querySelector<HTMLButtonElement>(`[data-integration-hero] [role="switch"][aria-label="${t("settings-feishubot.enable")}"]`)!;
    expect(enable.disabled).toBe(false);
    await act(async () => enable.click());
    const expires_at = Math.floor(Date.now() / 1000) + 600;
    currentFeishuBot.pairing = { code: "4321", expires_at };
    await act(async () => button("settings-feishubot.pair").click());
    expect(section("connection")!.textContent).toContain("4321");
    currentFeishuBot.owner = { name: "Paired account", paired_at: expires_at };
    await act(async () => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-integrations.refresh")}"]`)!.click());
    await flush();
    // Unpair lives in L4 DangerZone with Dialog confirmation.
    const dangerUnpair = [...host.querySelectorAll<HTMLButtonElement>("[data-integration-danger] button")]
      .find((b) => b.textContent?.trim() === t("settings-feishubot.unpair"))!;
    await act(async () => dangerUnpair.click());
    const dialogConfirm = [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')]
      .find((b) => b.textContent?.trim() === t("settings-feishubot.unpair"))!;
    await act(async () => dialogConfirm.click());
    expect(requests.filter(({ method, url }) => method !== "GET" && url.includes("/bots/feishu"))
      .map(({ manager, method, url }) => [manager, method, url])).toEqual([
      ["work", "PUT", "/api/v1/bots/feishu"],
      ["work", "POST", "/api/v1/bots/feishu/pair"],
      ["work", "DELETE", "/api/v1/bots/feishu/owner"],
    ]);
  });

  it("honors an older projection that marks the whole Feishu connection read only", async () => {
    const ref = { manager: "work", kind: "service", id: "feishu-bot" } as const;
    const available = { state: "available" } as const;
    const projection = {
      detail: {
        item: { ref, name: "Feishu Bot", origin: "builtin_service", capabilities: ["channels"], availability: available },
        availability: [],
        sections: [{ kind: "connection", ref, availability: { state: "read_only" }, edit: "read_only" }],
      },
      refresh: vi.fn(), loading: false,
    };
    await act(async () => root.render(<DetailView
      target={{ kind: "builtin", id: "feishu-bot", manager: "work" }} model={projectedDetailModel(projection.detail as never, projection.refresh, projection.loading)} />));
    expect(host.querySelector("[data-integration-readonly-banner]")?.textContent).toContain(t("settings-integrations.projection_read_only"));
    expect(section("connection")).toBeNull();
    expect(host.querySelector('[role="switch"]')).toBeNull();
    expect(requests.some(({ url }) => url.endsWith("/bots/feishu"))).toBe(false);
  });

  it("keeps file-managed credentials read-only on a hub without a projection", async () => {
    currentFeishuBot = { ...currentFeishuBot, from_config: true };
    await act(async () => root.render(<IntegrationDetail
      target={{ kind: "builtin", id: "feishu-bot", manager: "work" }} />));
    const credToggle = host.querySelector<HTMLButtonElement>('[data-disclosure-row="feishu-credentials"] > button')!;
    await act(async () => credToggle.click());
    const credContent = host.querySelector('[data-disclosure-content="feishu-credentials"]')!;
    expect(credContent.querySelector<HTMLInputElement>('[aria-label="App ID"]')!.disabled).toBe(true);
    expect(credContent.textContent).toContain(t("settings-feishubot.credentials_managed"));
  });

  it.each([
    ["work", null],
    ["assistant", "work"],
  ] as const)("reads and writes the named %s extension's grants in Labs Integrations", async (manager, sidebar) => {
    servedRoster = { ...ROSTER, managers: ROSTER.managers.map((m) => ({ ...m, extension_info_access_scoped: true })) };
    setRoster(servedRoster);
    chooseManager(sidebar);
    grants = {
      assistant: { extension: currentExt.id, trust: "owner", categories: [] },
      work: { extension: currentExt.id, trust: "third_party", categories: ["finance"] },
    };

    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: currentExt.id, manager }} />));
    const owner = host.querySelector<HTMLButtonElement>("[data-extension-info-access] [role=switch]")!;
    expect(owner?.getAttribute("aria-checked")).toBe(String(manager === "assistant"));
    await act(async () => owner.click());
    const trustRequests = requests.filter(({ url }) => url.includes("/assistant/extension-trust"));
    expect(trustRequests.map((r) => [r.method, r.manager])).toEqual([["GET", manager], ["PUT", manager], ["GET", manager]]);
    expect(grants.assistant.trust).toBe(manager === "assistant" ? "third_party" : "owner");
    expect(grants.work.trust).toBe(manager === "work" ? "owner" : "third_party");
    expect(chosenManager()).toBe(sidebar);
  });

  it("shows the supported assistant's confirmed grants on a read-only integration", async () => {
    servedRoster = { ...ROSTER, managers: ROSTER.managers.map((m) => ({ ...m, extension_info_access_scoped: true })) };
    setRoster(servedRoster);
    currentExt = { ...currentExt, read_only: true };
    grants.work = { extension: currentExt.id, trust: "owner", categories: [] };

    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: currentExt.id, manager: "work" }} />));
    const owner = host.querySelector<HTMLButtonElement>("[data-extension-info-access] [role=switch]")!;
    expect(owner?.getAttribute("aria-checked")).toBe("true");
    expect(owner.disabled).toBe(true);
    await act(async () => owner.click());
    expect(requests.filter(({ url }) => url.includes("/assistant/extension-trust")).map(({ method, manager }) => [method, manager]))
      .toEqual([["GET", "work"]]);
  });

  it.each([
    ["feishu-bot", "/bots/feishu"],
    ["lark", "/lark/status"],
    ...(installedMailbox ? [["mail", "/mail/accounts"]] : []),
  ])("keeps an explicit default-assistant %s link scoped inside a secondary assistant's Settings", async (id, path) => {
    if (id === "mail") await preloadMailbox("Settings");
    chooseManager("work");
    function SecondarySettings() {
      useLayoutEffect(() => pinManagerAt(["/bots", "/lark", "/mail", "/channels"], "work"), []);
      return <IntegrationDetail target={{ kind: "builtin", id, manager: "assistant" }} />;
    }
    await act(async () => root.render(<SecondarySettings />));
    expect(requests).toContainEqual(expect.objectContaining({ url: `/api/v1${path}`, method: "GET", manager: "assistant" }));
    if (id === "feishu-bot") {
      const toggle = host.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-feishubot.enable")}"]`)!;
      expect(requests).toContainEqual(expect.objectContaining({ url: "/api/v1/channels/feishu", method: "GET", manager: "assistant" }));
      await act(async () => toggle.click());
      expect(requests).toContainEqual(expect.objectContaining({ url: "/api/v1/bots/feishu", method: "PUT", manager: "assistant" }));
    }
    expect(chosenManager()).toBe("work");
  });

  it("scopes contributed and target connectors to the extension owner for the lifetime of the detail", async () => {
    currentConnectors.push({ ...COMPOSITE_CONNECTOR, manager: "work" }, { id: "imessage", name: "Messages", status: "ok", manager: "work" });
    await act(async () => root.render(
      <IntegrationDetail target={{ kind: "extension", id: "larkx", connectorId: "imessage", manager: "work" }} />,
    ));
    await flush();
    const toggle = section("inbox")!.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-hubconnector.to_inbox")}"]`)!;
    await act(async () => toggle.click());

    expect(requests.filter((r) => r.url.endsWith("/connectors/larkx_conn/settings"))).toEqual([
      expect.objectContaining({ method: "PUT", body: { inbox: false }, manager: "work" }),
    ]);
    expect(requests).toContainEqual(expect.objectContaining({ url: "/api/v1/imessage", method: "GET", manager: "work" }));
    expect(currentConnectors.find((c) => c.id === "larkx_conn" && c.manager === "work")?.inbox).toBe(false);
    expect(currentConnectors.find((c) => c.id === "larkx_conn" && !c.manager)?.inbox).toBe(true);
    expect(managerHeaderFor("/connectors/imessage/settings")).toBeUndefined();
    expect(managerHeaderFor("/connectors/unrelated/settings")).toBeUndefined();
    expect(chosenManager()).toBeNull();
    act(() => root.render(null));
    for (const path of ["/connectors/larkx_conn/settings", "/connectors/imessage/settings", "/imessage"]) {
      expect(managerHeaderFor(path)).toBeUndefined();
    }
  });

  it.each([
    ["github", "saved-repositories-shortcut", "settings/persona#repositories"],
    ...(installedMailbox ? [["mail", "knowledge-scope-shortcut", "settings/knowledge#knowledge-items"]] : []),
  ])("carries the owner to %s settings while keeping the sidebar selection", async (id, row, destination) => {
    const onSettings = vi.fn(() => chosenManager());
    await act(async () => root.render(<IntegrationDetail target={{ kind: "builtin", id, manager: "work" }} onSettings={onSettings} />));
    await flush();
    expect(chosenManager()).toBeNull();
    if (id === "github") {
      expect(requests).toContainEqual(expect.objectContaining({ url: "/api/v1/assistant/repositories", manager: "work" }));
    }
    act(() => host.querySelector<HTMLButtonElement>(`[data-settings-row="${row}"]`)!.click());
    expect(onSettings).toHaveBeenCalledWith(destination, "work");
    expect(chosenManager()).toBeNull();
  });

  it("keeps /assistant/repositories count accurate regardless of whether task-workspace is active", async () => {
    currentRepositories = [
      { id: "repo_1", provider: "github" },
      { id: "repo_2", provider: "gitlab" },
    ];
    await act(async () => root.render(<IntegrationDetail target={{ kind: "builtin", id: "github", manager: "assistant" }} />));
    await flush();
    const row = host.querySelector<HTMLElement>('[data-settings-row="saved-repositories-shortcut"]')!;
    expect(row).not.toBeNull();
    expect(requests).toContainEqual(expect.objectContaining({ url: "/api/v1/assistant/repositories", manager: "assistant" }));
    expect(row.textContent).toContain(t("settings-integrations.saved_repositories_count", { count: 2 }));
  });
});

describe("integration detail parity", () => {
  const extension = { kind: "extension", id: "larkx", manager: "assistant" } as const;
  const refresh = () => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-integrations.refresh")}"]`)!.click();
  const unloadWarns = () => !window.dispatchEvent(new Event("beforeunload", { cancelable: true }));
  const input = (name: string) => host.querySelector<HTMLInputElement>(`#extension-field-${name}`)!;

  it("shows supported clients and keeps extension management available across devices", async () => {
    currentExt = { ...currentExt, clients: ["android"] };
    await act(async () => root.render(<IntegrationDetail target={extension} />));
    await flush();

    expect(host.textContent).toContain(t("settings-extensions.client_only", {
      platform: t("settings-extensions.client_android"),
    }));
    expect(host.textContent).toContain(t("settings-extensions.client_unavailable"));
    const toggle = section("management")?.querySelector<HTMLButtonElement>('[role="switch"]');
    expect(toggle?.disabled).toBe(false);
    expect(section("management")?.textContent).toContain(t("settings-extensions.uninstall"));
  });

  it("counts fields that need Save in the integration editor", async () => {
    currentExt.form!.fields!.push(
      { name: "computers", type: "array", items: { name: "", type: "string", format: "machine" } },
      { name: "minutes", type: "integer" },
    );
    currentExt.config = { ...currentExt.config, computers: ["demo"], minutes: 5 };
    await act(async () => root.render(<IntegrationDetail target={extension} />));
    const save = () => [...host.querySelectorAll("button")].find((b) => b.textContent === t("common.save")
      && b.parentElement?.textContent?.includes(t("settings-extensions.revert")));
    const editField = (name: string, value: string) => act(() => setInputValue(input(name), value));

    await act(async () => host.querySelector<HTMLButtonElement>('#extension-field-computers [role="switch"][aria-label="demo"]')!.click());
    expect(requests.some((r) => r.method === "PUT" && r.url.includes("/-/config"))).toBe(true);
    expect(save()).toBeUndefined();

    editField("display_alias", "First edit");
    editField("display_alias", "Second edit");
    editField("minutes", "10");
    expect(host.textContent).toContain(t("settings-integrations.extension_config_unsaved", { count: 2 }));
    editField("minutes", "5");
    expect(host.textContent).toContain(t("settings-integrations.extension_config_unsaved", { count: 1 }));

    editField("minutes", "invalid");
    expect(host.textContent).toContain(t("settings-extensions.not_a_number"));
    expect(save()?.disabled).toBe(true);
    editField("minutes", "5");
    editField("display_alias", "Team Lark");
    expect(save()).toBeUndefined();

    editField("display_alias", "Final edit");
    await act(async () => save()!.click());
    expect(currentExt.config?.display_alias).toBe("Final edit");
    expect(save()).toBeUndefined();
  });

  it("excludes an in-flight machine switch while other fields are edited", async () => {
    currentExt.form!.fields!.push({ name: "computers", type: "array", items: { name: "", type: "string", format: "machine" } });
    currentExt.config = { ...currentExt.config, computers: ["demo"] };
    const fetchNow = fetch;
    let release!: () => void;
    const pending = new Promise<void>((resolve) => { release = resolve; });
    vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
      if (init?.method === "PUT" && url.includes("/-/config")) await pending;
      return fetchNow(url, init);
    });
    await act(async () => root.render(<IntegrationDetail target={extension} />));
    const bar = () => host.querySelector('[data-settings-group="integration-save-bar"]');
    await act(async () => host.querySelector<HTMLButtonElement>('#extension-field-computers [role="switch"][aria-label="demo"]')!.click());
    expect(bar()).toBeNull();
    act(() => setInputValue(input("display_alias"), "Edited while saving"));
    expect(bar()?.textContent).toContain(t("settings-integrations.extension_config_unsaved", { count: 1 }));
    await act(async () => release());
    expect(bar()?.textContent).toContain(t("settings-integrations.extension_config_unsaved", { count: 1 }));
    expect(currentExt.config?.computers).toBeUndefined();
  });

  it.each([
    ["en", "1 field to save", "2 fields to save"],
    ["zh-Hans", "还有 1 项待保存", "还有 2 项待保存"],
    ["ja", "未保存の項目：1 件", "未保存の項目：2 件"],
  ])("names one and two pending fields in %s", async (language, one, two) => {
    await initI18n(language);
    try {
      expect(t("settings-extensions.fields_to_save", { count: 1 })).toBe(one);
      expect(t("settings-extensions.fields_to_save", { count: 2 })).toBe(two);
    } finally {
      await initI18n("zh-Hans");
    }
  });

  it("keeps a draft after settings_moved and retries on the refreshed configuration", async () => {
    const fetchNow = fetch;
    let fail!: (answer: ReturnType<typeof ok>) => void;
    let first = true;
    const writes: unknown[] = [];
    vi.stubGlobal("fetch", (url: string, init?: RequestInit) => {
      if (init?.method === "PUT" && url.includes("/-/config")) {
        writes.push(JSON.parse(String(init.body)));
        if (first) {
          first = false;
          return new Promise((resolve) => { fail = resolve; });
        }
      }
      return fetchNow(url, init);
    });
    await act(async () => root.render(<IntegrationDetail target={extension} />));
    act(() => setInputValue(input("endpoint"), "https://edited.example.com"));
    const save = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-group="integration-save-bar"] button')]
      .find((b) => b.textContent === t("common.save"))!;
    await act(async () => { save.click(); save.click(); });
    expect(writes).toHaveLength(1);
    act(() => setInputValue(input("endpoint"), "https://newer.example.com"));
    currentExt = { ...currentExt, config: { ...currentExt.config, display_alias: "Changed elsewhere" } };
    await act(async () => fail({
      ...ok({ code: "settings_moved", error: "Settings moved. Try again." }), ok: false, status: 409,
    }));
    expect(host.textContent).toContain("Settings moved. Try again.");
    expect(host.textContent).toContain(t("settings-integrations.extension_config_unsaved", { count: 1 }));
    expect(input("endpoint").value).toBe("https://newer.example.com");
    expect(input("display_alias").value).toBe("Changed elsewhere");
    await act(async () => save.click());
    expect(writes).toHaveLength(2);
    expect(currentExt.config).toMatchObject({ endpoint: "https://newer.example.com", display_alias: "Changed elsewhere" });
    expect(unloadWarns()).toBe(false);
  });

  it("keeps both resource drafts across the measured 740 px Settings breakpoint", async () => {
    currentChannels.larkx_chat.thread_mode = "per_group_and_topic";
    vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
    const { Settings } = await import("../Settings");
    let width = 740;
    let resize!: () => void;
    const measure = vi.spyOn(Element.prototype, "clientWidth", "get").mockImplementation(() => width);
    vi.stubGlobal("ResizeObserver", class {
      constructor(private notify: () => void) {}
      observe(element: Element) { if (element.matches('[role="region"]')) resize = this.notify; }
      disconnect() {}
    });
    const original = location.href;
    history.replaceState(null, "", "/settings?tab=integrations&integration=ext%3Alarkx");
    try {
      await act(async () => root.render(<Settings onToggleSidebar={() => {}} />));
      await act(async () => vi.dynamicImportSettled());
      const hours = () => host.querySelector<HTMLInputElement>('[data-configuration-field="thread_idle_hours"] input')!;
      await act(async () => {
        setInputValue(input("endpoint"), "https://edited.example.com");
        setInputValue(hours(), "48");
      });
      for (width of [739, 740, 739, 740]) {
        await act(async () => resize());
        expect(!!host.querySelector("[data-integrations-split]")).toBe(width >= 740);
        expect(hours().value).toBe("48");
        expect(input("endpoint").value).toBe("https://edited.example.com");
      }
      expect(requests.filter(({ method }) => method === "PUT")).toEqual([]);
    } finally {
      measure.mockRestore();
      history.replaceState(null, "", original);
    }
  }, 30000);

  it("restores an extension draft on reopening and clears it on re-pairing", async () => {
    await act(async () => root.render(<IntegrationDetail target={extension} />));
    await act(async () => setInputValue(input("endpoint"), "https://edited.example.com"));
    await act(async () => root.render(null));
    await act(async () => root.render(<IntegrationDetail target={extension} />));
    expect(input("endpoint").value).toBe("https://edited.example.com");
    expect(unloadWarns()).toBe(true);
    await act(async () => {
      setPairedToken("");
      setRoster(structuredClone(ROSTER));
    });
    expect(input("endpoint").value).toBe(currentExt.config?.endpoint);
    expect(unloadWarns()).toBe(false);
  });

  it("acknowledges a lost configuration reply only after reading the edited resource", async () => {
    const fetchNow = fetch;
    const calls: { method: string; manager: string | null }[] = [];
    vi.stubGlobal("fetch", (url: string, init?: RequestInit) => {
      if (!url.includes("/larkx/-/")) return fetchNow(url, init);
      const method = init?.method ?? "GET";
      if (!url.includes("entry_lists=1")) return fetchNow(url, init);
      calls.push({ method, manager: new Headers(init?.headers).get("X-Persona-Manager") });
      if (method !== "PUT") return fetchNow(url, init);
      currentExt = { ...currentExt, config: JSON.parse(String(init?.body)).config };
      return Promise.reject(new TypeError("Failed to fetch"));
    });
    await act(async () => root.render(<IntegrationDetail target={{ ...extension, manager: "assistant" }} />));
    await act(async () => setInputValue(input("endpoint"), "https://saved.example.com"));
    const save = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-group="integration-save-bar"] button')]
      .find((b) => b.textContent === t("common.save"))!;
    await act(async () => save.click());
    expect(calls).toEqual(["GET", "GET", "PUT", "GET"].map((method) => ({ method, manager: "assistant" })));
    expect(input("endpoint").value).toBe("https://saved.example.com");
    expect(unloadWarns()).toBe(false);
  });

  it.each([false, true])("loads a fresh full-config baseline before saving (overlap=%s)", async (overlap) => {
    await act(async () => root.render(<IntegrationDetail target={extension} />));
    await act(async () => setInputValue(input("endpoint"), "https://edited.example.com"));
    currentExt = {
      ...currentExt,
      config: {
        ...currentExt.config, display_alias: "Updated elsewhere",
        ...(overlap && { endpoint: "https://remote.example.com" }),
      },
    };
    const save = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-group="integration-save-bar"] button')]
      .find((b) => b.textContent === t("common.save"))!;
    await act(async () => save.click());
    expect(input("display_alias").value).toBe("Updated elsewhere");
    expect(input("endpoint").value).toBe("https://edited.example.com");
    expect(requests.filter(({ url, method }) => url.includes("/-/config") && method === "PUT")).toHaveLength(overlap ? 0 : 1);
    expect(unloadWarns()).toBe(overlap);
    if (overlap) expect(host.textContent).toContain(t("settings-configuration.error_configuration_conflict"));
    else expect(currentExt.config).toMatchObject({ endpoint: "https://edited.example.com", display_alias: "Updated elsewhere" });
  });

  it("keeps a late PUT on its original assistant while editing another copy", async () => {
    const fetchNow = fetch;
    const copies = { assistant: structuredClone(currentExt), work: structuredClone(currentExt) };
    copies.work.config = { ...copies.work.config, endpoint: "https://work.example.com" };
    const writes: (string | null)[] = [];
    let finish!: () => void;
    vi.stubGlobal("fetch", (url: string, init?: RequestInit) => {
      if (!url.includes("/larkx/-/") || !url.includes("entry_lists=1")) return fetchNow(url, init);
      const owner = new Headers(init?.headers).get("X-Persona-Manager");
      const copy = owner === "work" ? copies.work : copies.assistant;
      if (init?.method !== "PUT") return Promise.resolve(ok(copy));
      writes.push(owner);
      return new Promise((resolve) => {
        finish = () => {
          copy.config = JSON.parse(String(init.body)).config;
          resolve(ok(copy));
        };
      });
    });
    const draw = (manager: string) =>
      act(async () => root.render(<IntegrationDetail target={{ ...extension, manager }} />));
    await act(async () => chooseManager("work"));
    await draw("assistant");
    await act(async () => setInputValue(input("endpoint"), "https://home-edit.example.com"));
    const save = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-group="integration-save-bar"] button')]
      .find((b) => b.textContent === t("common.save"))!;
    await act(async () => save.click());
    expect(writes).toEqual(["assistant"]);
    await draw("work");
    expect(input("endpoint").value).toBe("https://work.example.com");
    await act(async () => setInputValue(input("endpoint"), "https://work-edit.example.com"));
    await act(async () => finish());
    expect(input("endpoint").value).toBe("https://work-edit.example.com");
    await draw("assistant");
    expect(input("endpoint").value).toBe("https://home-edit.example.com");
    expect(writes).toEqual(["assistant"]);
  });

  it("puts link-prefilled values in an editable draft once and saves only recognized fields on request", async () => {
    const page = <IntegrationDetail target={extension} prefill={{ display_alias: "From a link", unknown_key: "ignored", app_secret: "ignored" }} />;
    await act(async () => root.render(page));
    expect(input("display_alias").value).toBe("From a link");
    expect(requests.some((r) => r.method === "PUT")).toBe(false);

    await act(async () => setInputValue(input("display_alias"), "My edit"));
    await act(async () => refresh());
    expect(input("display_alias").value).toBe("My edit");
    const save = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-group="integration-save-bar"] button')]
      .find((b) => b.textContent === t("common.save"))!;
    await act(async () => save.click());
    expect(currentExt.config).toEqual({ ...COMPOSITE_EXTENSION.config, display_alias: "My edit" });
  });

  it.each(["feishu-bot", "github", "larkx"])("marks retained connector and channel details when a refresh fails for %s", async (id) => {
    currentConnectors.push({ id: "larkcli", name: "Lark CLI", status: "ok", capabilities: ["inbox", "login"] });
    const target = id === "larkx" ? extension : { kind: "builtin", id } as const;
    await act(async () => root.render(<IntegrationDetail target={{ ...target, manager: "assistant" }} />));
    await flush();
    const mockFetch = vi.mocked(window.fetch);
    const fallback = mockFetch.getMockImplementation()!;
    mockFetch.mockImplementation((url, init) => {
      const path = String(url);
      if (/\/connectors(\?|$)/.test(path)) {
        return Promise.resolve(new Response(JSON.stringify({ error: "Connector read failed" }), { status: 500 }));
      }
      if (path === "/api/v1/channels/larkx_chat" || path === "/api/v1/channels/feishu") {
        return Promise.resolve(new Response(JSON.stringify({ error: "Channel read failed" }), { status: 500 }));
      }
      return fallback(url, init);
    });
    await act(async () => refresh());
    expect(section("connection")?.querySelector('[role="alert"]')?.textContent).toContain("Connector read failed");
    if (id !== "github") {
      expect(section("channel")?.querySelector('[role="alert"]')?.textContent).toContain("Channel read failed");
    }
    if (id === "larkx") expect(section("channel")?.querySelector("[data-channel-routing]")).not.toBeNull();
    mockFetch.mockImplementation(fallback);
    await act(async () => refresh());
    expect(section("connection")?.querySelector('[role="alert"]') ?? null).toBeNull();
    expect(section("channel")?.querySelector('[role="alert"]') ?? null).toBeNull();
  });

  function finish(kind: ExtensionOperation["kind"], manager?: string) {
    const now = new Date().toISOString();
    track({ id: `operation-${kind}`, kind, extension: extension.id, state: "succeeded", started_at: now,
      updated_at: now, steps: [], retryable: false }, manager);
  }

  it("starts the requested market sign-in once and consumes the marker", async () => {
    askSignIn(extension.id);
    await act(async () => root.render(<IntegrationDetail target={extension} />));
    expect(signInAsked(extension.id)).toBe(false);
    expect(document.querySelector('[role="dialog"]')).not.toBeNull();
    expect(requests.filter((r) => r.url.endsWith("/auth/step"))).toHaveLength(1);
    act(() => root.render(null));
    await act(async () => root.render(<IntegrationDetail target={extension} />));
    expect(document.querySelector('[role="dialog"]')).toBeNull();
  });

  it("keeps upper-section edits through navigation, refresh and external upgrades until reverted", async () => {
    const onUninstalled = vi.fn();
    const page = <IntegrationDetail target={extension} onUninstalled={onUninstalled} />;
    await act(async () => root.render(page));
    act(() => setInputValue(input("endpoint"), "https://edited.example.com"));
    const bar = host.querySelector('[data-settings-group="integration-save-bar"]')!;
    expect(bar.closest("[data-integration-section]")).toBeNull();
    expect(unloadWarns()).toBe(true);
    await act(async () => root.render(<IntegrationDetail target={{ kind: "builtin", id: "mail", manager: "assistant" }} />));
    expect(unloadWarns()).toBe(true);
    currentExt.config = { ...currentExt.config, display_alias: "Updated elsewhere" };
    await act(async () => root.render(page));
    expect(input("endpoint").value).toBe("https://edited.example.com");
    expect(input("display_alias").value).toBe("Updated elsewhere");
    currentExt.config.display_alias = "Refreshed";
    await act(async () => refresh());
    expect(input("endpoint").value).toBe("https://edited.example.com");
    expect(input("display_alias").value).toBe("Refreshed");
    currentExt.name = "Upgraded";
    currentExt.config.display_alias = "After upgrade";
    await act(async () => finish("upgrade", "work"));
    expect(host.querySelector("h1")!.textContent).not.toBe("Upgraded");
    await act(async () => finish("upgrade"));
    expect(host.querySelector("h1")!.textContent).toBe("Upgraded");
    expect(input("display_alias").value).toBe("After upgrade");
    expect(input("endpoint").value).toBe("https://edited.example.com");
    const revert = [...host.querySelectorAll("button")].find((b) => b.textContent === t("settings-extensions.revert"))!;
    act(() => revert.click());
    expect(input("endpoint").value).toBe(currentExt.config.endpoint);
    expect(unloadWarns()).toBe(false);
    act(() => setInputValue(input("endpoint"), "https://other.example.com"));
    await act(async () => finish("uninstall"));
    expect(onUninstalled).toHaveBeenCalledTimes(1);
    expect(unloadWarns()).toBe(false);
  });

  it.each(["builtin", "extension"] as const)("polls a starting %s connector until sign-in is available, for at most 15s", async (kind) => {
    vi.useFakeTimers();
    try {
      const target = kind === "builtin" ? { kind, id: "larkx_conn" } : extension;
      const c = { ...COMPOSITE_CONNECTOR, account: "", status: "not_signed_in", capabilities: [] as string[] };
      currentConnectors = [c];
      const draw = () => act(async () => root.render(<IntegrationDetail target={{ ...target, manager: "assistant" }} />));
      const reads = () => requests.filter((r) => r.url.endsWith("/connectors")).length;
      const tick = () => act(async () => { await vi.advanceTimersByTimeAsync(1000); });
      await draw();
      expect(host.textContent).toContain(t("settings-hubconnector.starting", { name: c.name }));
      const initial = reads();
      for (let second = 0; second < 17; second++) await tick();
      expect(reads() - initial).toBe(15);
      act(() => root.render(null));
      await draw();
      c.capabilities = ["login"];
      await tick();
      expect(host.textContent).not.toContain(t("settings-hubconnector.starting", { name: c.name }));
      expect(section("connection")!.textContent).toContain(t("settings-hubconnector.sign_in_to", { name: c.name }));
      const ready = reads();
      await tick();
      expect(reads()).toBe(ready);
    } finally {
      vi.useRealTimers();
    }
  });

  it.each(["apps", "voice", "feishu-mention"])("omits the empty connection section on read-only %s", async (id) => {
    currentChannels[id] = { ...COMPOSITE_CHANNEL, id, source: "builtin", kind: id === "apps" ? "app" : "mention", read_only: true };
    await act(async () => root.render(<IntegrationDetail target={{ kind: "builtin", id, channelId: id, connectorId: null, manager: "assistant" }} />));
    await act(async () => vi.dynamicImportSettled());
    if (id === "apps") {
      expect(section("channel")).toBeNull();
      expect(host.querySelector("[data-persona-related-settings]")).not.toBeNull();
      expect(requests.some((r) => r.url.includes("provider=apps"))).toBe(false);
    } else {
      expect(section("channel")).not.toBeNull();
    }
    expect(section("connection")).toBeNull();
  });

  it.each(["builtin", "extension"] as const)("omits the inbox heading for a %s connector with no feeds or subscriptions", async (kind) => {
    currentConnectors = [{ id: "plain", name: "Plain", status: "ok", capabilities: ["read"] }];
    currentExt = { ...currentExt, id: "plain", contributes: { connectors: ["plain"] }, form: undefined };
    await act(async () => root.render(<IntegrationDetail target={{ kind, id: "plain", manager: "assistant" }} />));
    if (kind === "extension") expect(section("connection")).not.toBeNull();
    expect(host.querySelector("[data-integration-hero]")).not.toBeNull();
    expect(section("inbox")).toBeNull();
  });

  it.each(["builtin", "extension"] as const)("keeps a subscription-only %s section actionable with a single summary read", async (kind) => {
    applyCompleteSessions([SEED_SESSION], [], { features: ["connectors", "source_subscriptions"] });
    currentConnectors = [{ id: "plain", name: "Plain", status: "ok", capabilities: ["read"] }];
    currentExt = { ...currentExt, id: "plain", contributes: { connectors: ["plain"] }, form: undefined };
    const fetch = vi.mocked(window.fetch);
    const fallback = fetch.getMockImplementation()!;
    fetch.mockImplementation((url, init) => String(url).endsWith("/subscriptions/summary")
      ? Promise.resolve(ok({ connectors: [{ connector: "plain", extension: "plain", on: 1, failing: 0 }] }) as Response)
      : fallback(url, init));
    const onOpen = vi.fn();
    await act(async () => root.render(<IntegrationDetail target={{ kind, id: "plain", manager: "assistant" }} onOpenSources={onOpen} />));
    expect(fetch.mock.calls.filter(([url]) => String(url).endsWith("/subscriptions/summary"))).toHaveLength(1);
    const button = section("inbox")!.querySelector("button")!;
    expect(button.textContent).toContain(t("subscriptions.row"));
    act(() => button.click());
    expect(onOpen).toHaveBeenCalledWith(JSON.stringify(kind === "builtin" ? { c: "plain" } : { ext: "plain" }), "assistant");
  });

  it.each(["builtin", "extension"] as const)("shows the named assistant's subscriptions in %s detail", async (kind) => {
    applyCompleteSessions([SEED_SESSION], [], { features: ["connectors", "source_subscriptions"] });
    currentConnectors = [{ id: "plain", name: "Plain", status: "ok", capabilities: ["read"], manager: "work" }];
    currentExt = { ...currentExt, id: "plain", contributes: { connectors: ["plain"] }, form: undefined };
    const mockFetch = vi.mocked(window.fetch);
    const fallback = mockFetch.getMockImplementation()!;
    mockFetch.mockImplementation((url, init) => {
      if (!String(url).endsWith("/subscriptions/summary")) return fallback(url, init);
      const owner = new Headers(init?.headers).get("X-Persona-Manager");
      return Promise.resolve(ok({ connectors: owner === "work" ? [{ connector: "plain", extension: "plain", on: 3, failing: 1 }] : [] }) as Response);
    });
    const onOpen = vi.fn();
    await act(async () => root.render(<IntegrationDetail target={{ kind, id: "plain", manager: "work" }} onOpenSources={onOpen} />));
    const button = section("inbox")?.querySelector("button");
    expect(button?.textContent ?? "").toContain(t("subscriptions.counts_failing", { on: 3, failing: 1 }));
    act(() => button!.click());
    expect(onOpen).toHaveBeenCalledWith(JSON.stringify(kind === "builtin" ? { c: "plain" } : { ext: "plain" }), "work");
  });

  it.skipIf(!installedMailbox)("refreshes mail accounts and only groups an available inbox switch", async () => {
    await preloadMailbox("Settings");
    await preloadMailbox("InboxSwitch");
    currentMailAccounts = [];
    await act(async () => root.render(<IntegrationDetail target={{ kind: "builtin", id: "mail", manager: "assistant" }} />));
    expect(requests.some((r) => r.url.includes("/connectors?all=1"))).toBe(false);
    expect(section("inbox")!.querySelectorAll("section")).toHaveLength(1); // Knowledge scope shortcut
    currentMailAccounts.push({ id: "added", email: "added@example.com", provider: "imap", status: "ok" });
    currentConnectors = [];
    await act(async () => refresh());
    expect(section("connection")!.textContent).toContain("added@example.com");
    expect(section("inbox")!.querySelectorAll("section")).toHaveLength(1); // Older hub lacks the switch
    currentConnectors.push({ id: "mail", name: "Mail", status: "ok", inbox: true });
    await act(async () => refresh());
    expect(section("inbox")!.querySelector('[role="switch"]')).not.toBeNull();
  });

  it("refreshes both Lark gateway reads from the detail header", async () => {
    await act(async () => root.render(<IntegrationDetail target={{ kind: "builtin", id: "lark", manager: "assistant" }} />));
    requests.length = 0;
    await act(async () => refresh());
    expect(requests.some((r) => r.url.endsWith("/lark/status"))).toBe(true);
    expect(requests.some((r) => r.url.endsWith("/lark/accounts"))).toBe(true);
  });

  it("loads external settings for every contributed channel", async () => {
    currentExt.contributes!.channel = ["larkx_chat", "second_chat"];
    await act(async () => root.render(<IntegrationDetail target={extension} />));
    await act(async () => vi.dynamicImportSettled());
    for (const id of ["larkx_chat", "second_chat", "larkx_conn"]) {
      expect(requests.some((r) => r.url.includes(`provider=${id}`)), id).toBe(true);
    }
  });
});

describe("extension auth-to-connector sync and host-auth contract (#17803)", () => {
  const emitHubEvent = (type: string, msg: Record<string, unknown>) => {
    hubEvents.listeners.get(type)?.forEach((listener) => listener({ type, ...msg }));
  };

  function setupHostAuthExtension(manager?: string) {
    currentExt = {
      id: "storefront",
      name: "Storefront",
      kind: "process",
      source: "installed",
      status: "running",
      version: "0.3.1",
      enabled: true,
      origin: "market:official/storefront",
      contributes: { connectors: ["storefront_conn"] },
      auth: {
        title: "Storefront Sign-in",
        state: "signed_out",
      },
      form: {
        fields: [{ name: "region", type: "string", title: "Region" }],
      },
      config: { region: "us" },
    };
    currentConnectors = [
      {
        id: "storefront_conn",
        name: "Storefront Library",
        status: "not_signed_in",
        enabled: true,
        capabilities: ["read"],
        ...(manager ? { manager } : {}),
      },
    ];
  }

  it("refreshes associated connector status after Hero sign-in, preserves unsaved drafts, and suppresses duplicate status card & hub_side_note", async () => {
    setupHostAuthExtension();
    const mockFetch = vi.mocked(window.fetch);
    const fallback = mockFetch.getMockImplementation()!;
    let extAuth = structuredClone(currentExt.auth!);
    mockFetch.mockImplementation(async (input, init) => {
      const url = String(input);
      const method = (init?.method || "GET").toUpperCase();
      if (url.endsWith("/-/auth/step") && method === "POST") {
        extAuth = { title: "Storefront Sign-in", state: "signed_in", account: "player1" };
        currentConnectors = [
          {
            id: "storefront_conn",
            name: "Storefront Library",
            status: "ok",
            account: "player1",
            last_sync: new Date(Date.now() - 60_000).toISOString(),
            enabled: true,
            capabilities: ["read"],
          },
        ];
        return ok({ done: true, account: "player1" }) as Response;
      }
      if (url.endsWith("/-/auth") && method === "GET") {
        return ok(extAuth) as Response;
      }
      return fallback(input, init);
    });

    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "storefront", manager: "assistant" }} />));
    await flush();

    // When signed out, Sign in CTA lives once in L1 Hero without duplicate status card or hub_side_note.
    const hero = () => host.querySelector("[data-integration-hero]")!;
    expect(hero().textContent).toContain(t("lib-extension-auth.signed_out"));
    expect(host.textContent).not.toContain(t("settings-integrations.connector_status_title"));
    expect(host.textContent).not.toContain(t("settings-hubconnector.hub_side_note"));
    expect(section("connection")).toBeNull();

    // Create an unsaved config draft before signing in.
    const regionInput = host.querySelector<HTMLInputElement>("#extension-field-region")!;
    act(() => setInputValue(regionInput, "jp"));
    await flush();
    expect(regionInput.value).toBe("jp");

    const signInBtn = [...hero().querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === t("lib-extension-auth.sign_in"),
    )!;
    expect(signInBtn).toBeDefined();
    await act(async () => signInBtn.click());
    await flush();

    // Signed-in state updates Hero (with last sync) and compact AuthGroup (no duplicate status card or inline Sign out).
    expect(hero().textContent).toContain(t("lib-extension-auth.signed_in_as", { account: "player1" }));
    expect(section("connection")!.textContent).toContain(t("lib-extension-auth.signed_in_as", { account: "player1" }));
    expect(host.textContent).not.toContain(t("settings-integrations.connector_status_title"));
    expect(host.textContent).not.toContain(t("settings-hubconnector.hub_side_note"));
    expect(requests.filter((r) => /\/connectors(\?|$)/.test(r.url)).length).toBeGreaterThanOrEqual(2);
    // Unsaved draft stays intact.
    expect(host.querySelector<HTMLInputElement>("#extension-field-region")!.value).toBe("jp");
  });

  it("syncs connector status on sign-out from L4 DangerZone under secondary assistant scope and ignores other assistant auth pushes", async () => {
    setupHostAuthExtension("work");
    currentExt.auth = { title: "Storefront Sign-in", state: "signed_in", account: "work-player" };
    currentConnectors = [
      { id: "storefront_conn", name: "Storefront Library", status: "ok", account: "default-player", enabled: true, capabilities: ["read"] },
      { id: "storefront_conn", name: "Storefront Library", status: "ok", account: "work-player", enabled: true, capabilities: ["read"], manager: "work" },
    ];
    const mockFetch = vi.mocked(window.fetch);
    const fallback = mockFetch.getMockImplementation()!;
    mockFetch.mockImplementation(async (input, init) => {
      const url = String(input);
      const method = (init?.method || "GET").toUpperCase();
      if (url.endsWith("/-/auth/logout") && method === "POST") {
        const manager = new Headers(init?.headers).get("X-Persona-Manager");
        requests.push({ url, method, body: undefined, manager });
        currentConnectors = [
          currentConnectors[0],
          { id: "storefront_conn", name: "Storefront Library", status: "not_signed_in", enabled: true, capabilities: ["read"], manager: "work" },
        ];
        return ok({ title: "Storefront Sign-in", state: "signed_out" }) as Response;
      }
      return fallback(input, init);
    });

    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "storefront", manager: "work" }} />));
    await flush();

    const connSection = () => section("connection");
    expect(connSection()!.textContent).toContain("work-player");
    expect(connSection()!.textContent).not.toContain(t("settings-extensionauth.sign_out"));

    // An extension_auth event from another assistant must not touch work's auth or reload connectors.
    const connectorReadsBefore = requests.filter((r) => /\/connectors(\?|$)/.test(r.url)).length;
    await act(async () => {
      emitHubEvent("extension_auth", {
        extension: "storefront",
        manager: "assistant",
        auth: { title: "Storefront Sign-in", state: "signed_out" },
      });
    });
    await flush();
    expect(connSection()!.textContent).toContain("work-player");
    expect(requests.filter((r) => /\/connectors(\?|$)/.test(r.url)).length).toBe(connectorReadsBefore);

    // Signing out lives in L4 DangerZone with Dialog confirmation and refreshes work's connector snapshot.
    const signOutBtn = [...host.querySelectorAll<HTMLButtonElement>("[data-integration-danger] button")].find(
      (b) => b.textContent === t("settings-extensionauth.sign_out"),
    )!;
    expect(signOutBtn).toBeDefined();
    await act(async () => signOutBtn.click());
    const confirmSignOut = [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find(
      (b) => b.textContent === t("settings-extensionauth.sign_out"),
    )!;
    await act(async () => confirmSignOut.click());
    await flush();

    expect(requests).toContainEqual(expect.objectContaining({ url: expect.stringContaining("/-/auth/logout"), method: "POST", manager: "work" }));
    expect(host.querySelector("[data-integration-hero]")!.textContent).toContain(t("lib-extension-auth.signed_out"));
    expect(host.textContent).not.toContain("default-player");
  });

  it("guards against stale out-of-order connector responses across rapid auth transitions", async () => {
    setupHostAuthExtension();
    const mockFetch = vi.mocked(window.fetch);
    const fallback = mockFetch.getMockImplementation()!;
    let intercept = false;
    let resolveFirst!: (r: Response) => void;
    let resolveSecond!: (r: Response) => void;
    let call = 0;

    mockFetch.mockImplementation((input, init) => {
      const url = String(input);
      if (intercept && /\/connectors(\?|$)/.test(url)) {
        call++;
        if (call === 1) return new Promise<Response>((resolve) => { resolveFirst = resolve; });
        if (call === 2) return new Promise<Response>((resolve) => { resolveSecond = resolve; });
      }
      return fallback(input, init);
    });

    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "storefront", manager: "assistant" }} />));
    await flush();
    intercept = true;

    // Transition 1: signed_in (slow response #1).
    await act(async () => {
      emitHubEvent("extension_auth", {
        extension: "storefront",
        auth: { title: "Storefront Sign-in", state: "signed_in", account: "player1" },
      });
    });
    // Transition 2: expired (faster response #2).
    await act(async () => {
      emitHubEvent("extension_auth", {
        extension: "storefront",
        auth: { title: "Storefront Sign-in", state: "expired" },
      });
    });

    expect(call).toBe(2);
    // Newer response #2 lands first -> not_signed_in (no last_sync).
    await act(async () => {
      resolveSecond(ok({
        connectors: [{ id: "storefront_conn", name: "Storefront Library", status: "not_signed_in", enabled: true, capabilities: ["read"] }],
      }) as Response);
    });
    await flush();
    expect(host.querySelector("[data-integration-hero]")!.textContent).toContain(t("lib-extension-auth.expired"));

    // Stale response #1 resolves later with a last_sync -> must be ignored.
    const staleSync = new Date(Date.now() - 120_000).toISOString();
    await act(async () => {
      resolveFirst(ok({
        connectors: [{ id: "storefront_conn", name: "Storefront Library", status: "ok", account: "player1", last_sync: staleSync, enabled: true, capabilities: ["read"] }],
      }) as Response);
    });
    await flush();

    expect(host.querySelector("[data-integration-hero]")!.textContent).toContain(t("lib-extension-auth.expired"));
    expect(host.textContent).not.toContain("player1");
    expect(host.querySelector("[data-integration-hero]")!.textContent).not.toContain(ago(staleSync));
  });

  it("drops a stale getAuth response when a newer auth state arrives first", async () => {
    setupHostAuthExtension();
    const mockFetch = vi.mocked(window.fetch);
    const fallback = mockFetch.getMockImplementation()!;
    let resolveStaleAuth!: (r: Response) => void;

    mockFetch.mockImplementation((input, init) => {
      const url = String(input);
      const method = (init?.method || "GET").toUpperCase();
      if (url.endsWith("/-/auth/step") && method === "POST") {
        return Promise.resolve(ok({ done: true, account: "player1" }) as Response);
      }
      if (url.endsWith("/-/auth") && method === "GET") {
        return new Promise<Response>((resolve) => { resolveStaleAuth = resolve; });
      }
      return fallback(input, init);
    });

    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "storefront", manager: "assistant" }} />));
    await flush();

    // Start sign-in from Hero CTA (triggers deferred GET /-/auth).
    const signInBtn = [...host.querySelectorAll<HTMLButtonElement>("[data-integration-hero] button")].find(
      (b) => b.textContent === t("lib-extension-auth.sign_in"),
    )!;
    await act(async () => signInBtn.click());
    await flush();

    // A newer pushed status arrives before the deferred GET /-/auth resolves.
    await act(async () => {
      emitHubEvent("extension_auth", {
        extension: "storefront",
        auth: { title: "Storefront Sign-in", state: "expired" },
      });
    });
    await flush();
    expect(host.querySelector("[data-integration-hero]")!.textContent).toContain(t("lib-extension-auth.expired"));

    // Resolve the older GET /-/auth -> must be ignored.
    await act(async () => {
      resolveStaleAuth(ok({ title: "Storefront Sign-in", state: "signed_in", account: "player1" }) as Response);
    });
    await flush();
    expect(host.querySelector("[data-integration-hero]")!.textContent).toContain(t("lib-extension-auth.expired"));
    expect(host.textContent).not.toContain("player1");
  });

  it("preserves updated detail.auth on transient connector reload failure and recovers via retry", async () => {
    setupHostAuthExtension();
    const mockFetch = vi.mocked(window.fetch);
    const fallback = mockFetch.getMockImplementation()!;
    let failConnectors = false;
    let extAuth = structuredClone(currentExt.auth!);

    mockFetch.mockImplementation(async (input, init) => {
      const url = String(input);
      const method = (init?.method || "GET").toUpperCase();
      if (url.endsWith("/-/auth/step") && method === "POST") {
        extAuth = { title: "Storefront Sign-in", state: "signed_in", account: "player1" };
        currentConnectors = [
          { id: "storefront_conn", name: "Storefront Library", status: "ok", account: "player1", enabled: true, capabilities: ["read"] },
        ];
        return ok({ done: true, account: "player1" }) as Response;
      }
      if (url.endsWith("/-/auth") && method === "GET") {
        return ok(extAuth) as Response;
      }
      if (failConnectors && /\/connectors(\?|$)/.test(url)) {
        return new Response(JSON.stringify({ error: "Connector reload timed out" }), { status: 503 });
      }
      return fallback(input, init);
    });

    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "storefront", manager: "assistant" }} />));
    await flush();

    failConnectors = true;
    const signInBtn = [...host.querySelectorAll<HTMLButtonElement>("[data-integration-hero] button")].find(
      (b) => b.textContent === t("lib-extension-auth.sign_in"),
    )!;
    await act(async () => signInBtn.click());
    await flush();

    // Auth card stays updated even though connector reload failed.
    const connSection = () => section("connection")!;
    expect(connSection().textContent).toContain(t("lib-extension-auth.signed_in_as", { account: "player1" }));
    expect(connSection().querySelector('[role="alert"]')?.textContent).toContain("Connector reload timed out");

    // Retry button inside the error card recovers cleanly.
    failConnectors = false;
    const retryBtn = [...connSection().querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === t("settings-hubconnector.recheck"),
    )!;
    expect(retryBtn).toBeDefined();
    await act(async () => retryBtn.click());
    await flush();

    expect(connSection().querySelector('[role="alert"]')).toBeNull();
    expect(connSection().textContent).toContain("player1");
  });

  it("keeps hub_side_note for manager.json connectors and suppresses it with neutral connection_via for accountless installed extensions", async () => {
    // Installed extension without manifest auth (both new-hub metadata and older-hub omitted fields):
    // must NOT show manager.json note, must NOT label via as "Signed in via", and must NOT show connector Sign out in DangerZone.
    currentExt = {
      id: "public-catalog-ext",
      name: "Public Catalog",
      kind: "process",
      source: "installed",
      status: "running",
      version: "1.0.0",
      enabled: true,
      origin: "market:official/public-catalog-ext",
      contributes: { connectors: ["public_catalog"] },
    };
    currentConnectors = [{
      id: "public_catalog",
      name: "Public Catalog",
      status: "ok",
      via: "public-catalog",
      enabled: true,
      capabilities: ["status", "tools"],
      config_source: "extension",
      auth_mode: "none",
    }];

    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "public-catalog-ext", manager: "assistant" }} />));
    await flush();
    expect(section("connection")!.textContent).toContain(t("settings-hubconnector.connection_via"));
    expect(section("connection")!.textContent).toContain("public-catalog");
    expect(section("connection")!.textContent).not.toContain(t("settings-hubconnector.signed_in_via"));
    expect(section("connection")!.textContent).not.toContain(t("settings-hubconnector.hub_side_note"));
    expect(host.textContent).not.toContain(t("settings-hubconnector.sign_out"));

    // Older hub omitting config_source/auth_mode still suppresses manager.json note and signed_in_via for installed accountless extension.
    act(() => root.render(null));
    currentConnectors = [{
      id: "public_catalog",
      name: "Public Catalog",
      status: "ok",
      via: "public-catalog",
      enabled: true,
      capabilities: ["status", "tools"],
    }];
    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "public-catalog-ext", manager: "assistant" }} />));
    await flush();
    expect(section("connection")!.textContent).toContain(t("settings-hubconnector.connection_via"));
    expect(section("connection")!.textContent).not.toContain(t("settings-hubconnector.signed_in_via"));
    expect(section("connection")!.textContent).not.toContain(t("settings-hubconnector.hub_side_note"));

    // Read-only hub.json extension with account auth keeps hub_side_note and signed_in_via.
    act(() => root.render(null));
    currentExt = {
      id: "hub-managed-ext",
      name: "Hub Managed Extension",
      kind: "process",
      source: "hub.json",
      read_only: true,
      status: "running",
      version: "1.0.0",
      enabled: true,
      contributes: { connectors: ["hub_managed_conn"] },
    };
    currentConnectors = [{
      id: "hub_managed_conn",
      name: "Hub Managed",
      status: "not_signed_in",
      via: "manager.json",
      enabled: true,
      capabilities: ["read"],
      config_source: "hub_config",
      auth_mode: "account",
    }];
    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "hub-managed-ext", manager: "assistant" }} />));
    await flush();
    expect(section("connection")!.textContent).toContain(t("settings-hubconnector.hub_side_note"));
    expect(section("connection")!.textContent).toContain(t("settings-hubconnector.signed_in_via"));

    // Standalone built-in hub-configured connector also keeps hub_side_note.
    act(() => root.render(null));
    await act(async () => root.render(
      <IntegrationDetail target={{ kind: "builtin", id: "hub_managed_conn", connectorId: "hub_managed_conn", manager: "assistant" }} />,
    ));
    await flush();
    expect(section("connection")!.textContent).toContain(t("settings-hubconnector.hub_side_note"));
    expect(host.querySelector("[data-integration-hero]")?.textContent).toContain("manager.json");
  });
});

describe("unified capability detail shell (#17762)", () => {
  const slotIds = () =>
    [...host.querySelectorAll<HTMLElement>("[data-integration-slot]")].map((el) => el.getAttribute("data-integration-slot") || "");

  it("mounts Feishu Bot external sources strictly after Inbox & Sync in both legacy and projected views", async () => {
    currentFeishuBot.agents = [{ title: "Release bot", machine_id: "mac-1", session_id: "s-1" }];
    currentConnectors.push({
      id: "larkcli",
      name: "Lark CLI",
      status: "ok",
      enabled: true,
      archive: true,
      inbox: true,
      capabilities: ["login", "inbox", "archive"],
    });

    await act(async () => root.render(<IntegrationDetail target={{ kind: "builtin", id: "feishu-bot", manager: "assistant" }} />));
    await flush();

    expect(slotIds()).toEqual(["conversation_and_push", "inbox_and_sync", "external_sources", "lifecycle"]);
    const inboxEl = section("inbox")!;
    const externalSlot = host.querySelector<HTMLElement>('[data-integration-slot="external_sources"]')!;
    expect(inboxEl.compareDocumentPosition(externalSlot) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    // Projected Feishu Bot also mounts external_sources immediately after inbox_and_sync.
    const ref = { manager: "assistant", kind: "service" as const, id: "feishu-bot" };
    const projection = {
      detail: {
        item: {
          ref,
          name: "Feishu Bot",
          origin: "builtin_service" as const,
          capabilities: ["channels" as const, "data" as const],
          availability: { state: "available" as const },
        },
        availability: [],
        sections: [
          { kind: "connection" as const, ref, availability: { state: "available" as const }, edit: "settings" as const },
          { kind: "conversation_and_push" as const, ref: { manager: "assistant", kind: "channel" as const, id: "feishu" }, availability: { state: "available" as const }, edit: "settings" as const },
          { kind: "inbox_and_sync" as const, ref: { manager: "assistant", kind: "connector" as const, id: "larkcli" }, availability: { state: "available" as const }, edit: "settings" as const },
          { kind: "external_sources" as const, ref: { manager: "assistant", kind: "channel" as const, id: "feishu" }, availability: { state: "available" as const }, edit: "settings" as const },
        ],
      },
      refresh: vi.fn(),
      loading: false,
    };

    act(() => root.render(null));
    await act(async () => root.render(
      <DetailView
        target={{ kind: "builtin", id: "feishu-bot", channelId: "feishu", connectorId: "larkcli", manager: "assistant" }}
        model={projectedDetailModel(projection.detail as never, projection.refresh, projection.loading)}
      />,
    ));
    await flush();

    expect(slotIds()).toEqual(["conversation_and_push", "inbox_and_sync", "external_sources", "lifecycle"]);
    const projInbox = section("inbox")!;
    const projExternal = host.querySelector<HTMLElement>('[data-integration-slot="external_sources"]')!;
    expect(projInbox.compareDocumentPosition(projExternal) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("mounts all seven canonical capability slots in order and places unknown configuration.section fields in general settings", async () => {
    currentExt = {
      ...structuredClone(COMPOSITE_EXTENSION),
      form: {
        fields: [
          ...(COMPOSITE_EXTENSION.form?.fields ?? []),
          { name: "future_option", type: "string", title: "Future Option", section: "future_slot" as never },
        ],
      },
      config: {
        ...COMPOSITE_EXTENSION.config,
        future_option: "fallback-val",
      },
    };

    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "larkx", manager: "assistant" }} />));
    await flush();

    expect(slotIds()).toEqual([
      "connection",
      "conversation_and_push",
      "inbox_and_sync",
      "external_sources",
      "extension_configuration",
      "information_access",
      "lifecycle",
    ]);
    expect(section("extension-settings")!.querySelector('[data-field="future_option"]')).not.toBeNull();
    expect(host.querySelector('[data-integration-detail="larkx"]')?.getAttribute("data-integration-resource")).toBe(
      JSON.stringify(["assistant", "extension", "larkx"]),
    );
  });

  it("renders consistent origin badges for built-in extensions, standalone channels, and standalone connectors", async () => {
    currentExt = { ...structuredClone(COMPOSITE_EXTENSION), source: "builtin" };
    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "larkx", manager: "assistant" }} />));
    await flush();
    expect(host.querySelector("h1")?.closest("section")?.textContent).toContain(t("settings-integrations.builtin_badge"));

    const standaloneChannelProjection = {
      detail: {
        item: {
          ref: { manager: "assistant", kind: "channel", id: "voice" },
          name: "Voice",
          origin: "standalone_channel",
          capabilities: ["channels"],
          availability: { state: "available" },
        },
        availability: [],
        sections: [
          { kind: "conversation_and_push", ref: { manager: "assistant", kind: "channel", id: "voice" }, availability: { state: "available" }, edit: "settings" },
        ],
      },
      refresh: vi.fn(),
      loading: false,
    };
    currentChannels.voice = { ...FEISHU_CHANNEL, id: "voice", name: "Voice", kind: "voice", read_only: true };
    act(() => root.render(null));
    await act(async () => root.render(
      <DetailView
        target={{ kind: "builtin", id: "voice", channelId: "voice", connectorId: null, manager: "assistant" }}
        model={projectedDetailModel(standaloneChannelProjection.detail as never, standaloneChannelProjection.refresh, standaloneChannelProjection.loading)}
      />,
    ));
    await flush();
    expect(host.querySelector("h1")?.closest("section")?.textContent).toContain(t("settings-integrations.cap_channels"));
    expect(host.querySelector('[data-integration-detail="voice"]')?.getAttribute("data-integration-resource")).toBe(
      JSON.stringify(["assistant", "channel", "voice"]),
    );
  });

  it("preserves the mounted detail instance, open Advanced disclosure, and unsaved drafts across the 740px breakpoint", async () => {
    vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
    const { Settings } = await import("../Settings");
    let width = 820;
    let resize!: () => void;
    const measure = vi.spyOn(Element.prototype, "clientWidth", "get").mockImplementation(() => width);
    vi.stubGlobal("ResizeObserver", class {
      constructor(private notify: () => void) {}
      observe(element: Element) { if (element.matches('[role="region"]')) resize = this.notify; }
      disconnect() {}
    });
    const original = location.href;
    history.replaceState(null, "", "/settings?tab=integrations&integration=ext%3Alarkx");
    try {
      await act(async () => root.render(<Settings onToggleSidebar={() => {}} />));
      await act(async () => vi.dynamicImportSettled());
      await flush();

      const detailEl = host.querySelector<HTMLElement>('[data-integration-detail="larkx"]')!;
      expect(detailEl).not.toBeNull();
      const resourceBefore = detailEl.getAttribute("data-integration-resource");

      // Open Advanced disclosure and edit fields before crossing the 740px breakpoint.
      const advButton = section("extension-settings")!.querySelector<HTMLButtonElement>("[data-integration-advanced] button")!;
      await act(async () => advButton.click());
      expect(advButton.getAttribute("aria-expanded")).toBe("true");
      const endpointInput = host.querySelector<HTMLInputElement>("#extension-field-endpoint")!;
      await act(async () => setInputValue(endpointInput, "https://stable-across-breakpoint.example.com"));

      const readsBefore = requests.filter((r) => r.method === "GET" && r.url.includes("/larkx/")).length;
      for (width of [739, 740, 680, 900]) {
        await act(async () => resize());
        expect(!!host.querySelector("[data-integrations-split]")).toBe(width >= 740);
        expect(host.querySelector('[data-integration-detail="larkx"]')).toBe(detailEl);
        expect(detailEl.getAttribute("data-integration-resource")).toBe(resourceBefore);
        expect(section("extension-settings")!.querySelector<HTMLButtonElement>("[data-integration-advanced] button")?.getAttribute("aria-expanded")).toBe("true");
        expect(host.querySelector<HTMLInputElement>("#extension-field-endpoint")?.value).toBe("https://stable-across-breakpoint.example.com");
      }
      expect(requests.filter((r) => r.method === "GET" && r.url.includes("/larkx/")).length).toBe(readsBefore);
    } finally {
      measure.mockRestore();
      history.replaceState(null, "", original);
    }
  }, 30000);

  it("exposes an explicit Switch assistant button on cross-assistant details without silently switching", async () => {
    const onSwitchAssistant = vi.fn();
    await act(async () => root.render(
      <IntegrationDetail
        target={{ kind: "extension", id: "larkx", manager: "work" }}
        onSwitchAssistant={onSwitchAssistant}
      />,
    ));
    await flush();

    expect(host.querySelector('[data-owner-mark="work"]')).not.toBeNull();
    const switchBtn = host.querySelector<HTMLButtonElement>('[data-testid="integration-detail-switch-assistant"]')!;
    expect(switchBtn).not.toBeNull();
    expect(switchBtn.textContent).toContain(t("settings-integrations.switch_assistant_integrations", { name: "Work" }));
    expect(chosenManager()).toBeNull();
    act(() => switchBtn.click());
    expect(onSwitchAssistant).toHaveBeenCalledOnce();
  });
});

describe("L1-L4 declarative detail shell (Phase 3 PR 1, #18077)", () => {
  it("promotes the extension master switch to the L1 Hero top-right and shows a gentle disabled notice", async () => {
    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "larkx", manager: "assistant" }} />));
    await flush();

    const hero = host.querySelector("[data-integration-hero]")!;
    const heroSwitch = hero.querySelector<HTMLButtonElement>(`[data-integration-hero-control] [role="switch"][aria-label="${t("settings-extensions.enable")}"]`)!;
    expect(heroSwitch).not.toBeNull();
    expect(heroSwitch.getAttribute("aria-checked")).toBe("true");
    // No duplicate enable switch buried inside L4 lifecycle.
    expect(section("management")!.querySelector(`[role="switch"][aria-label="${t("settings-extensions.enable")}"]`)).toBeNull();

    // Toggling off updates the extension and displays a calm notice in Hero.
    await act(async () => heroSwitch.click());
    await flush();
    expect(requests).toContainEqual(expect.objectContaining({ method: "PUT", url: expect.stringContaining("/-/enabled"), body: { enabled: false } }));
    expect(host.querySelector("[data-extension-disabled-notice]")?.textContent).toContain(t("settings-integrations.extension_disabled_notice"));
  });

  it("folds 'No setup needed' into the L1 Hero and removes empty configuration cards for zero-config extensions", async () => {
    currentExt = {
      id: "arxiv",
      name: "arXiv",
      kind: "process",
      source: "installed",
      status: "running",
      version: "1.2.0",
      enabled: true,
      origin: "market:official/arxiv",
      auto_upgrade: true,
      description: "Search and read arXiv papers.",
    };

    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "arxiv", manager: "assistant" }} />));
    await flush();

    expect(sectionIds()).toEqual(["management"]);
    expect(section("extension-settings")).toBeNull();
    expect(host.textContent).not.toContain(t("settings-extensions.no_configuration"));
    expect(host.querySelector("[data-integration-hero]")?.textContent).toContain(t("settings-integrations.no_config_inline"));
    // Market-installed zero-config extension still keeps L4 maintenance and DangerZone uninstall.
    expect(host.querySelector('[data-disclosure-row="updates"]')).not.toBeNull();
    expect(host.querySelector("[data-integration-danger]")?.textContent).toContain(t("settings-extensions.uninstall"));
  });

  it("completely hides disabled Update and Uninstall blocks for built-in extensions and notes Persona updates inside About", async () => {
    currentExt = {
      id: "cua",
      name: "Computer Control",
      kind: "process",
      source: "builtin",
      status: "running",
      version: "1.0.0",
      enabled: true,
      description: "Operate paired computers.",
    };

    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "cua", manager: "assistant" }} />));
    await flush();

    expect(host.querySelector('[data-disclosure-row="updates"]')).toBeNull();
    expect(host.querySelector("[data-integration-danger]")).toBeNull();
    expect(host.textContent).not.toContain(t("settings-extensions.uninstall"));
    expect(host.textContent).not.toContain(t("settings-extensions.check_updates"));

    const aboutBtn = host.querySelector<HTMLButtonElement>('[data-disclosure-row="about"] > button')!;
    expect(aboutBtn.getAttribute("aria-expanded")).toBe("false");
    act(() => aboutBtn.click());
    expect(aboutBtn.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector('[data-disclosure-content="about"]')?.textContent).toContain(t("settings-extensions.builtin_updates"));
  });

  it("folds L4 maintenance rows with live summaries and auto-opens on sandbox blocks or available updates", async () => {
    servedRoster = { ...ROSTER, managers: ROSTER.managers.map((m) => ({ ...m, extension_info_access_scoped: true })) };
    setRoster(servedRoster);
    grants.assistant = { extension: currentExt.id, trust: "third_party", categories: ["finance"] };
    currentExt = {
      ...structuredClone(COMPOSITE_EXTENSION),
      sandbox: {
        enabled: true,
        active: true,
        egress: { allowed: 4, denied: 0 },
      },
    };

    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "larkx", manager: "assistant" }} />));
    await flush();

    // Healthy state: Info access, Sandbox, Updates, and About all start collapsed inside one L4 card.
    const maintenance = host.querySelector("[data-integration-maintenance]")!;
    expect(maintenance).not.toBeNull();
    const infoAccessBtn = maintenance.querySelector<HTMLButtonElement>('[data-disclosure-row="info-access"] > button')!;
    const sandboxBtn = maintenance.querySelector<HTMLButtonElement>('[data-disclosure-row="sandbox"] > button')!;
    const updatesBtn = maintenance.querySelector<HTMLButtonElement>('[data-disclosure-row="updates"] > button')!;
    const aboutBtn = maintenance.querySelector<HTMLButtonElement>('[data-disclosure-row="about"] > button')!;

    expect(infoAccessBtn.getAttribute("aria-expanded")).toBe("false");
    expect(infoAccessBtn.textContent).toContain(t("settings-integrations.info_access_summary_count", { count: 1 }));
    expect(sandboxBtn.getAttribute("aria-expanded")).toBe("false");
    expect(sandboxBtn.textContent).toContain(t("settings-integrations.sandbox_no_blocks"));
    expect(updatesBtn.getAttribute("aria-expanded")).toBe("false");
    expect(updatesBtn.textContent).toContain("v2.1.0");
    expect(updatesBtn.textContent).toContain(t("settings-integrations.updates_auto_on"));
    expect(aboutBtn.getAttribute("aria-expanded")).toBe("false");
    expect(aboutBtn.textContent).toContain(t("settings-integrations.permissions_count", { count: 1 }));

    // Abnormal state: sandbox block + available update auto-open with highlight badges.
    currentExt = {
      ...structuredClone(COMPOSITE_EXTENSION),
      sandbox: {
        enabled: true,
        active: true,
        egress: { allowed: 4, denied: 2, last_denied: "blocked.example.com" },
      },
      upgrade: {
        id: "larkx",
        market: "official",
        from: "2.1.0",
        to: "2.2.0",
        state: "available",
      },
    };
    act(() => root.render(null));
    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "larkx", manager: "assistant" }} />));
    await flush();

    const blockedSandboxBtn = host.querySelector<HTMLButtonElement>('[data-disclosure-row="sandbox"] > button')!;
    const availableUpdatesBtn = host.querySelector<HTMLButtonElement>('[data-disclosure-row="updates"] > button')!;
    expect(blockedSandboxBtn.getAttribute("aria-expanded")).toBe("true");
    expect(blockedSandboxBtn.textContent).toContain(t("settings-extensions.sandbox_blocked_count", { count: 2 }));
    expect(availableUpdatesBtn.getAttribute("aria-expanded")).toBe("true");
    expect(availableUpdatesBtn.textContent).toContain(t("settings-integrations.updates_available_badge", { version: "2.2.0" }));
  });

  it("consolidates cross-assistant context above Hero and read-only reason once beneath Hero without empty cards", async () => {
    currentExt = {
      id: "managed-ext",
      name: "Managed Extension",
      kind: "process",
      source: "hub.json",
      read_only: true,
      status: "running",
      version: "1.0.0",
      enabled: true,
    };
    const onSwitchAssistant = vi.fn();

    await act(async () => root.render(
      <IntegrationDetail
        target={{ kind: "extension", id: "managed-ext", manager: "work" }}
        onSwitchAssistant={onSwitchAssistant}
      />,
    ));
    await flush();

    const crossBanner = host.querySelector('[data-integration-cross-assistant="work"]')!;
    const hero = host.querySelector("[data-integration-hero]")!;
    const roBanner = host.querySelector("[data-integration-readonly-banner]")!;

    expect(crossBanner).not.toBeNull();
    expect(roBanner).not.toBeNull();
    // Cross-assistant banner precedes Hero; Read-only banner immediately follows Hero.
    expect(crossBanner.compareDocumentPosition(hero) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(hero.compareDocumentPosition(roBanner) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(roBanner.textContent).toContain(t("settings-extensions.read_only"));
    expect(roBanner.textContent).toContain(t("settings-integrations.open_admin"));
    // No empty extension-settings section and no greyed-out DangerZone for hub.json extensions.
    expect(section("extension-settings")).toBeNull();
    expect(host.querySelector("[data-integration-danger]")).toBeNull();
  });

  it("avoids duplicate sub-headings under SectionHeading and exposes actionable Hero CTAs for missing secrets or sign-in", async () => {
    currentExt = {
      id: "tool-with-secret",
      name: "Tool With Secret",
      kind: "process",
      source: "installed",
      status: "needs_setup",
      version: "1.0.0",
      enabled: true,
      origin: "market:official/tool-with-secret",
      needs_setup: ["API Key"],
      secrets: [{ name: "api_key", title: "API Key", required: true, set: false }],
      form: { fields: [{ name: "base_url", type: "string", title: "Base URL" }] },
      config: {},
    };

    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "tool-with-secret", manager: "assistant" }} />));
    await flush();

    // No redundant "Settings" Group h2 right below the "Extension settings" SectionHeading h2;
    // the required/unset API Key secret floats up into L2 Account & connection.
    const extSection = section("extension-settings")!;
    const headings = [...extSection.querySelectorAll("h2")].map((h) => h.textContent);
    expect(headings).toEqual([t("settings-integrations.section_extension_settings")]);
    expect(section("connection")!.textContent).toContain("API Key");

    // Clicking the Hero action CTA opens SecretDialog directly.
    const setupBtn = host.querySelector<HTMLButtonElement>("[data-extension-needs-setup] button")!;
    expect(setupBtn.textContent).toContain("API Key");
    act(() => setupBtn.click());
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("API Key");
  });

  it("renders an explicit accessible Close button in DetailShell when onClose is provided for both extensions and built-ins", async () => {
    const onClose = vi.fn();
    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "larkx", manager: "assistant" }} onClose={onClose} />));
    await flush();

    const extCloseBtn = host.querySelector<HTMLButtonElement>("[data-integration-detail-close] button")!;
    expect(extCloseBtn).not.toBeNull();
    expect(extCloseBtn.getAttribute("aria-label")).toBe(t("settings-integrations.close_detail"));
    expect(extCloseBtn.getAttribute("title")).toBe(t("settings-integrations.close_detail"));
    await act(async () => extCloseBtn.click());
    expect(onClose).toHaveBeenCalledTimes(1);

    if (installedMailbox) {
      await preloadMailbox("Settings");
      // Built-in detail (Mail) inherits onClose automatically through IntegrationDetailCloseProvider.
      onClose.mockClear();
      await act(async () => root.render(<IntegrationDetail target={{ kind: "builtin", id: "mail", manager: "assistant" }} onClose={onClose} />));
      await flush();

      const mailCloseBtn = host.querySelector<HTMLButtonElement>("[data-integration-detail-close] button")!;
      expect(mailCloseBtn).not.toBeNull();
      await act(async () => mailCloseBtn.click());
      expect(onClose).toHaveBeenCalledTimes(1);

      // Omitting onClose hides the Close button.
      await act(async () => root.render(<IntegrationDetail target={{ kind: "builtin", id: "mail", manager: "assistant" }} />));
      await flush();
      expect(host.querySelector("[data-integration-detail-close]")).toBeNull();
    }
  });

  it("cleans up generic built-in connector detail (no duplicate status row, isolated DangerZone, hidden empty work & 404 policy) and merges DetailShell refresh/close into Hero", async () => {
    currentConnectors = [
      {
        id: "larkcli",
        name: "Lark sync",
        status: "ok",
        account: "Alice",
        via: "Studio Mac",
        enabled: true,
        inbox: true,
        archive: true,
        capabilities: ["login", "inbox", "archive"],
      },
    ];
    const fetchBase = fetch;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.includes("/assistant/external-source-policies")) return Promise.resolve(notFound());
      if (url.includes("/assistant/external-source-bindings/summary")) {
        return Promise.resolve(ok({ bindings: [], total_count: 0, omitted_done_count: 0, done_only_supported: true }));
      }
      return fetchBase(input, init);
    }));

    const onClose = vi.fn();
    await act(async () => root.render(
      <IntegrationDetail target={{ kind: "builtin", id: "larkcli", connectorId: "larkcli", manager: "assistant" }} onClose={onClose} />,
    ));
    await flush();

    // DetailShell merges Refresh and Close into Hero with no orphan top bar when onBack is absent.
    const hero = host.querySelector("[data-integration-hero]")!;
    expect(host.querySelector("[data-integration-detail-bar]")).toBeNull();
    expect(hero.querySelector(`button[aria-label="${t("settings-integrations.refresh")}"]`)).not.toBeNull();
    expect(hero.querySelector("[data-integration-detail-close] button")).not.toBeNull();
    expect(hero.textContent).toContain("Studio Mac");

    // Connection section does not duplicate the status row and omits logout/delete danger buttons.
    const connSec = section("connection")!;
    expect(connSec.textContent).not.toContain(t("settings-hubconnector.status"));
    expect(connSec.textContent).not.toContain(t("settings-hubconnector.sign_out"));
    expect(connSec.textContent).not.toContain(t("settings-hubconnector.delete_data"));

    // Inbox section keeps sync toggles cleanly separated from delete archive, hides empty connected work, and self-hides 404 policy card.
    const inboxSec = section("inbox")!;
    expect(inboxSec.textContent).not.toContain(t("settings-hubconnector.delete_archive"));
    expect(inboxSec.querySelector("[data-policy-summary-row]")).toBeNull();
    expect(inboxSec.querySelector('[data-settings-group="connector-policy"]')).toBeNull();
    expect(inboxSec.querySelector("[data-connected-work-group]")).toBeNull();

    // DangerZone holds logout + delete actions behind confirmation Dialogs.
    const danger = section("management")!.querySelector("[data-integration-danger]")!;
    expect(danger.textContent).toContain(t("settings-hubconnector.sign_out"));
    expect(danger.textContent).toContain(t("settings-hubconnector.delete_data"));
    expect(danger.textContent).toContain(t("settings-hubconnector.delete_archive"));
    const deleteDataBtn = [...danger.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("settings-hubconnector.delete"))!;
    act(() => deleteDataBtn.click());
    await flush();
    expect(document.body.querySelector('[role="dialog"]')?.textContent).toContain(t("settings-hubconnector.delete_data_message", { name: "Lark sync" }));
  });

  it("mirrors form-level save errors in the sticky saveBar, hides always-empty runtime row in L4, and trims redundant channel heading/defaults", async () => {
    const fetchBase = fetch;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.includes("/-/config") && init?.method === "PUT") {
        return Promise.resolve({
          ok: false,
          status: 400,
          text: async () => JSON.stringify({ code: "invalid_config", message: "Server rejected combined configuration" }),
          headers: new Headers(),
        });
      }
      return fetchBase(input, init);
    }));

    currentExt = {
      ...structuredClone(COMPOSITE_EXTENSION),
      form: { fields: COMPOSITE_EXTENSION.form!.fields!.filter((f) => f.section !== "channel") },
    };
    currentChannels.larkx_chat = { ...COMPOSITE_CHANNEL, thread_mode: "per_group_and_topic", thread_idle_hours: 0 };
    await act(async () => root.render(<IntegrationDetail target={{ kind: "extension", id: "larkx", manager: "assistant" }} />));
    await flush();

    // Single-card channel section drops duplicate ChannelBindingBlock sub-heading, redundant examples, and "Default ..." footer at default.
    const chSec = section("channel")!;
    const chHeadings = [...chSec.querySelectorAll("h2")].map((h) => h.textContent);
    expect(chHeadings).toEqual([t("settings-integrations.section_channel")]);
    expect(chSec.textContent).not.toContain(t("settings-integrations.thread_idle_examples_value"));
    expect(chSec.textContent).not.toContain(t("settings-configuration.default_value", { value: t("settings-integrations.thread_idle_never") }));

    // L4 About & permissions omits the always-empty runtime_unavailable row in embedded v2 mode.
    const aboutToggle = section("management")!.querySelector<HTMLButtonElement>('[data-disclosure-row="about"] > button')!;
    await act(async () => aboutToggle.click());
    await flush();
    expect(section("management")!.textContent).not.toContain(t("settings-extensions.runtime_unavailable"));

    // Editing a field and submitting a failing save mirrors form-level error inside the sticky saveBar.
    const aliasInput = section("extension-settings")!.querySelector<HTMLInputElement>("#extension-field-display_alias")!;
    act(() => setInputValue(aliasInput, "Broken Alias"));
    await flush();
    const saveBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("common.save"))!;
    await act(async () => saveBtn.click());
    await flush();

    const saveBarAlert = host.querySelector('[data-integration-detail] [role="alert"]');
    expect(saveBarAlert?.textContent).toContain("Server rejected combined configuration");
  });
});
