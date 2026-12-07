// @vitest-environment jsdom
// The Feishu integration detail keeps App ID / App Secret edits that are not saved yet: flipping a switch, pairing and the
// pairing poll only take the hub's other fields, and only "verify and save" puts the hub's credentials back in the form.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HubConnector } from "../../lib/connectors";
import type { FeishuBotStatus } from "../../lib/feishu-bot";
import { bindScopedAssistant, ownedAssistant } from "../../lib/scoped-assistant-api";
import { legacyDetailModel } from "./integrations/compat/legacy-catalog-adapter";

type Call = { resolve: (s: FeishuBotStatus) => void; reject?: (error: Error) => void };
const calls = vi.hoisted(() => ({ status: [] as Call[], update: [] as (Call & { body: unknown })[] }));
const configureBotMeeting = vi.hoisted(() => vi.fn());
const connectorList = vi.hoisted(() => ({ value: [] as HubConnector[], calls: 0, pending: null as Promise<HubConnector[]> | null }));
const connectorLogin = vi.hoisted(() => vi.fn());
const setConnector = vi.hoisted(() => vi.fn());
const bindChannel = vi.hoisted(() => vi.fn());
vi.mock("../../lib/channels", async (original) => ({
  ...(await original<typeof import("../../lib/channels")>()),
  bindChannel: (...args: unknown[]) => bindChannel(...args),
  forgetChannels: () => {},
  channelDetail: async () => ({
    id: "feishu", name: "Feishu", kind: "im", source: "builtin", installed: true, enabled: true,
    state: "connected", capabilities: {}, bind: "fields", waiting: { answers: 0, asks: 0 },
  }),
}));
vi.mock("../../lib/feishu-bot", async (original) => ({
  ...(await original<typeof import("../../lib/feishu-bot")>()),
  botStatus: () => new Promise<FeishuBotStatus>((resolve, reject) => calls.status.push({ resolve, reject })),
  updateBot: (body: unknown) => new Promise<FeishuBotStatus>((resolve, reject) => calls.update.push({ resolve, reject, body })),
  pairBot: () => new Promise<FeishuBotStatus>(() => {}),
  configureBotMeeting: (...args: unknown[]) => configureBotMeeting(...args),
}));
vi.mock("../../lib/connectors", async (original) => ({
  ...(await original<typeof import("../../lib/connectors")>()),
  connectorLogin: (...args: unknown[]) => connectorLogin(...args),
  setConnector: (...args: unknown[]) => setConnector(...args),
}));
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: () => {} }));
import { t } from "../../i18n";
import enFeishuBotLocale from "../../i18n/locales/en/settings-feishubot.json";
import jaFeishuBotLocale from "../../i18n/locales/ja/settings-feishubot.json";
import zhHansFeishuBotLocale from "../../i18n/locales/zh-Hans/settings-feishubot.json";
import { FeishuBotDetail, useFeishuBotController, type FeishuBotController } from "./integrations/FeishuBotSection";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const saved = (over: Partial<FeishuBotStatus> = {}): FeishuBotStatus => ({
  enabled: true,
  app_id: "cli_saved",
  domain: "https://open.feishu.cn",
  has_secret: true,
  from_config: false,
  features: { main: true, cards: true, all_cards: false, pushes: false, sync: false, agents: false, reports: true, board: false },
  connected: true,
  owner: null,
  pairing: null,
  ...over,
});

let host: HTMLDivElement;
let root: Root;
let visibility: DocumentVisibilityState = "visible";
const show = (v: DocumentVisibilityState) =>
  act(async () => {
    visibility = v;
    document.dispatchEvent(new Event("visibilitychange"));
  });
const input = (label: string) => document.body.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`)!;
const type = (label: string, value: string) =>
  act(() => {
    const el = input(label);
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
const switches = () => [...document.body.querySelectorAll<HTMLButtonElement>('[role="switch"]')];
const namedSwitch = (label: string) => switches().find((b) => b.getAttribute("aria-label") === t(label))!;
const disclosure = (anchor: string) =>
  host.querySelector<HTMLButtonElement>(`[data-disclosure-row="${anchor}"] button[aria-expanded]`)!;
const advanced = () => act(async () => disclosure("feishu-credentials").click());
const tuning = () => act(async () => disclosure("feishu-advanced-tuning").click());
const refresh = () => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-integrations.refresh")}"]`)!;
const clickText = (label: string, scope: ParentNode = host) => act(async () => {
  const button = [...scope.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === label);
  expect(button).toBeDefined();
  button!.click();
});

const manager = "assistant";
const target = { kind: "builtin", id: "feishu-bot", channelId: "feishu", connectorId: "larkcli", manager } as const;
const ref = { kind: "service", id: target.id, manager } as const;
const model = {
  ...legacyDetailModel(ref, true, () => {}, false),
  readConnectors: () => {
    connectorList.calls++;
    return connectorList.pending ?? Promise.resolve(connectorList.value);
  },
};

const mount = () => act(async () => root.render(
  <FeishuBotDetail manager={manager} resourceKey={target.id} target={target} model={model} />,
));

async function open(status: FeishuBotStatus, connector?: HubConnector) {
  if (connector) connectorList.value = [connector];
  await mount();
  await act(async () => calls.status[0].resolve(status));
}

beforeEach(() => {
  calls.status.length = 0;
  calls.update.length = 0;
  connectorList.value = [];
  connectorList.calls = 0;
  connectorList.pending = null;
  connectorLogin.mockReset();
  setConnector.mockReset();
  bindChannel.mockReset();
  visibility = "visible";
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ bindings: [] }))));
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => visibility });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  Reflect.deleteProperty(document, "visibilityState");
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("Feishu Bot integration", () => {
  it("switches reading as you off from the Lark page, the same switch as the connector page", async () => {
    const larkcli: HubConnector = { id: "larkcli", name: "Lark · my messages", status: "ok", account: "me", enabled: true };
    setConnector.mockResolvedValue({ ...larkcli, enabled: false });
    await open(saved({ owner: { name: "owner", paired_at: 1 } }), larkcli);

    const sw = document.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-feishubot.read_section")}"]`)!;
    expect(sw.getAttribute("aria-checked")).toBe("true");
    connectorList.value = [{ ...larkcli, enabled: false }];
    await act(async () => sw.click());
    expect(setConnector).toHaveBeenCalledWith("larkcli", { enabled: false }, undefined, expect.objectContaining({ managerId: "assistant" }));
  });

  it("turns on every comment for documents I own from the Lark page, keeping the other options", async () => {
    const options = { inbox_all_chats: ["oc_example"], documents: [], wiki_spaces: [], owned_all_comments: false, triage_rules: "rule" };
    const larkcli: HubConnector = { id: "larkcli", name: "Lark · my messages", status: "ok", account: "me", enabled: true, options };
    setConnector.mockResolvedValue({ ...larkcli, options: { ...options, owned_all_comments: true } });
    await open(saved({ owner: { name: "owner", paired_at: 1 } }), larkcli);

    const sw = document.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-hubconnector.lark_docs_owned")}"]`)!;
    expect(sw.getAttribute("aria-checked")).toBe("false");
    await act(async () => sw.click());
    expect(setConnector).toHaveBeenCalledWith("larkcli", { options: { ...options, owned_all_comments: true } }, undefined, expect.objectContaining({ managerId: "assistant" }));
  });

  it("starts lark-cli authorization inline and renders a device-code step", async () => {
    const larkcli: HubConnector = { id: "larkcli", name: "Lark via lark-cli", status: "not_signed_in", capabilities: ["login"] };
    connectorLogin.mockResolvedValue({ step: "device", kind: "device_code", user_code: "ABC123", url: "https://example.test/authorize" });
    await open(saved({ owner: { name: "owner", paired_at: 1 } }), larkcli);

    const authorize = [...document.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.includes(t("settings-feishubot.read_authorize")))!;
    await act(async () => authorize.click());
    expect(connectorLogin).toHaveBeenCalledWith("larkcli", "", {}, expect.objectContaining({ managerId: "assistant" }));
    expect(document.body.textContent).toContain("ABC123");
  });

  it("draws the device-code step's QR code when the hub sends one, the link kept as the secondary way (#5818)", async () => {
    const larkcli: HubConnector = { id: "larkcli", name: "Lark via lark-cli", status: "not_signed_in", capabilities: ["login"] };
    connectorLogin.mockResolvedValue({
      step: "device", kind: "device_code", user_code: "ABC123", url: "https://example.test/authorize?user_code=ABC123", qr: { size: 2, rows: ["10", "01"] },
    });
    await open(saved({ owner: { name: "owner", paired_at: 1 } }), larkcli);
    const authorize = [...document.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.includes(t("settings-feishubot.read_authorize")))!;
    await act(async () => authorize.click());

    expect(host.querySelector(`svg[role=img][aria-label="${t("settings-hubconnector.qr_label")}"]`)).not.toBeNull();
    expect(host.textContent).toContain(t("settings-hubconnector.scan_to_authorize"));
    expect(host.textContent).toContain("ABC123");
  });

  it("with no app anywhere, reading Lark waits for the app; once it is created, authorizing starts by itself (#5818)", async () => {
    const larkcli: HubConnector = { id: "larkcli", name: "Lark via lark-cli", status: "not_signed_in", capabilities: ["login"] };
    connectorList.value = [larkcli];
    const larkcliStatus = (over: object) => ({ profile: "", same_app: false, mode: "default" as const, choice: "", profiles: [], ...over });
    await open(saved({ app_id: "", has_secret: false, connected: false, larkcli: larkcliStatus({}) }), larkcli);
    expect(host.textContent).toContain(t("settings-feishubot.read_needs_app"));
    expect([...host.querySelectorAll("button")].some((b) => b.textContent?.includes(t("settings-feishubot.read_authorize")))).toBe(false);

    // The scan is confirmed: the bot has its app, lark-cli follows it, and the authorization starts without a press.
    bindChannel.mockResolvedValueOnce({ done: true, account: "owner" });
    connectorLogin.mockResolvedValue({ step: "device", kind: "device_code", user_code: "ABC123", url: "https://example.test/authorize?user_code=ABC123" });
    const start = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("settings-feishubot.create_start"))!;
    await act(async () => start.click());
    await act(async () => calls.status[1].resolve(saved({ owner: { name: "owner", paired_at: 1 }, larkcli: larkcliStatus({ mode: "bot", app_id: "cli_saved", same_app: true }) })));
    expect(host.textContent).not.toContain(t("settings-feishubot.read_needs_app"));
    expect(connectorLogin).toHaveBeenCalledWith("larkcli", "", {}, expect.objectContaining({ managerId: "assistant" }));
    expect(host.textContent).toContain("ABC123");
  });

  it.each(["before", "after"])("keeps the paired bot when the connector read fails %s the bot status", async (order) => {
    let failConnectors!: (error: Error) => void;
    connectorList.pending = new Promise((_, reject) => { failConnectors = reject; });
    const paired = saved({ owner: { name: "Example owner", paired_at: 1 } });
    await mount();
    if (order === "before") await act(async () => failConnectors(new Error("Connector unavailable")));
    await act(async () => calls.status[0].resolve(paired));
    if (order === "after") await act(async () => failConnectors(new Error("Connector unavailable")));
    expect(host.textContent).toContain("Example owner");
    expect(host.textContent).toContain("Connector unavailable");
    const larkcli: HubConnector = { id: "larkcli", name: "Lark via lark-cli", status: "not_signed_in", capabilities: ["login"] };
    connectorList.pending = null;
    connectorList.value = [larkcli];
    await act(async () => refresh().click());
    await act(async () => calls.status[1].resolve(paired));
    expect(host.textContent).not.toContain("Connector unavailable");
    expect(host.textContent).toContain("Example owner");
    expect(connectorLogin).not.toHaveBeenCalled();
    connectorLogin.mockResolvedValueOnce({ step: "device", kind: "device_code", user_code: "ABC123", url: "https://example.test/authorize" });
    await clickText(t("settings-feishubot.read_authorize"), host.querySelector("[data-feishu-read-card]")!);
    expect(host.textContent).toContain("ABC123");
    expect(connectorLogin).toHaveBeenCalledTimes(1);
  });

  it("offers a new scan and does not authorize when the status read after binding fails", async () => {
    const larkcli: HubConnector = { id: "larkcli", name: "Lark via lark-cli", status: "not_signed_in", capabilities: ["login"] };
    await open(saved({ app_id: "", has_secret: false, connected: false, larkcli: {
      profile: "", same_app: false, mode: "default", choice: "", profiles: [],
    } }), larkcli);
    bindChannel.mockResolvedValueOnce({ done: true, account: "Example owner" });
    await clickText(t("settings-feishubot.create_start"));
    await act(async () => calls.status[1].reject!(new Error("Status did not load")));
    expect(host.textContent).toContain(t("settings-feishubot.create_start"));
    expect(connectorLogin).not.toHaveBeenCalled();
  });

  it("opens the permission URL when lark-cli scopes are missing", async () => {
    const openWindow = vi.spyOn(window, "open").mockImplementation(() => null);
    const larkcli: HubConnector = {
      id: "larkcli",
      name: "Lark via lark-cli",
      status: "no_permission",
      missing_scopes: ["im:chat:read"],
      guide_url: "https://open.feishu.cn/permissions",
    };
    await open(saved({ owner: { name: "owner", paired_at: 1 } }), larkcli);

    const permission = [...document.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.includes(t("settings-feishubot.read_open_platform")))!;
    await act(async () => permission.click());
    expect(openWindow).toHaveBeenCalledWith("https://open.feishu.cn/permissions", "_blank", "noopener,noreferrer");
    openWindow.mockRestore();
  });

  it("ignores unsafe guide_url and falls back to safe https permission_url, or hides button when both are unsafe", async () => {
    const openWindow = vi.spyOn(window, "open").mockImplementation(() => null);
    try {
      const larkcli: HubConnector = {
        id: "larkcli",
        name: "Lark via lark-cli",
        status: "no_permission",
        missing_scopes: ["im:chat:read"],
        guide_url: "https:/admin",
        permission_url: "https://open.feishu.cn/app/permissions",
      };
      await open(saved({ owner: { name: "owner", paired_at: 1 } }), larkcli);

      const permission = [...document.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.includes(t("settings-feishubot.read_open_platform")))!;
      await act(async () => permission.click());
      expect(openWindow).toHaveBeenCalledWith("https://open.feishu.cn/app/permissions", "_blank", "noopener,noreferrer");

      connectorList.value = [{ ...larkcli, guide_url: "javascript:alert(1)", permission_url: "https://user:pw@evil.example/p" }];
      await act(async () => refresh().click());
      await act(async () => calls.status[1].resolve(saved()));
      expect([...document.querySelectorAll<HTMLButtonElement>("button")].some((button) => button.textContent?.includes(t("settings-feishubot.read_open_platform")))).toBe(false);
    } finally {
      openWindow.mockRestore();
    }
  });

  it("lists lark-cli profiles and saves the selected choice", async () => {
    const larkcli: HubConnector = { id: "larkcli", name: "Lark via lark-cli", status: "ok", account: "me" };
    connectorList.value = [larkcli];
    await open(saved({
      larkcli: {
        profile: "example",
        app_id: "cli_example",
        same_app: true,
        mode: "chosen",
        choice: "example",
        profiles: [
          { name: "example", app_id: "cli_example", user: "Example User", token_status: "valid" },
          { name: "other", app_id: "cli_other", user: "", token_status: "signed_out" },
        ],
      },
    }));

    // The profile in use is shown in the collapsed credentials card.
    expect(document.body.textContent).toContain(t("settings-feishubot.larkcli_profile_using", { name: "example" }));
    expect(document.querySelector(`select[aria-label="${t("settings-feishubot.larkcli_profile_title")}"]`)).toBeNull();
    await advanced();
    const select = document.querySelector<HTMLSelectElement>(`select[aria-label="${t("settings-feishubot.larkcli_profile_title")}"]`)!;
    expect([...select.options].map((option) => option.textContent)).toEqual([
      t("settings-feishubot.larkcli_profile_auto"),
      "example · Example User · cli_example",
      "other · " + t("settings-feishubot.larkcli_profile_not_logged_in") + " · cli_other",
    ]);
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(select, "other");
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(calls.update[0].body).toEqual({ larkcli_profile: "other" });
    await act(async () => calls.update[0].resolve(saved({ larkcli: { ...saved().larkcli!, mode: "chosen", choice: "other", profiles: [] } })));
    await act(async () => calls.status[1].resolve(saved({ larkcli: { ...saved().larkcli!, mode: "chosen", choice: "other", profiles: [] } })));
  });

  it("shows the profile manager.json fixes, with no way to change it", async () => {
    const larkcli: HubConnector = { id: "larkcli", name: "Lark via lark-cli", status: "ok", account: "me" };
    connectorList.value = [larkcli];
    await open(saved({
      larkcli: {
        profile: "fixed",
        app_id: "cli_fixed",
        same_app: true,
        mode: "config",
        choice: "",
        profiles: [{ name: "fixed", app_id: "cli_fixed", user: "Example User", token_status: "valid" }],
      },
    }));
    expect(document.body.textContent).toContain(t("settings-feishubot.larkcli_profile_using", { name: t("settings-feishubot.larkcli_profile_fixed", { name: "fixed" }) }));
    await advanced();
    expect(document.querySelector(`select[aria-label="${t("settings-feishubot.larkcli_profile_title")}"]`)).toBeNull();
  });

  it("hides the permission button without a link and re-reads the connector on recheck", async () => {
    const larkcli: HubConnector = { id: "larkcli", name: "Lark via lark-cli", status: "no_permission", missing_scopes: ["im:chat:read"] };
    await open(saved({ owner: { name: "owner", paired_at: 1 } }), larkcli);

    const buttons = () => [...document.querySelectorAll<HTMLButtonElement>("button")];
    expect(buttons().some((button) => button.textContent?.includes(t("settings-feishubot.read_open_platform")))).toBe(false);
    const recheck = buttons().find((button) => button.textContent?.includes(t("settings-feishubot.recheck")) && !button.getAttribute("aria-label"))!;
    connectorList.value = [{ ...larkcli, status: "ok", missing_scopes: [] }];
    await act(async () => recheck.click());
    expect(connectorList.calls).toBe(2);
    expect(host.querySelector("[data-feishu-perm-alert]")).toBeNull();
  });

  it("fills the saved App ID on a detail opened by URL before the status arrived", async () => {
    await mount();
    await advanced();
    expect(input("App ID").value).toBe("");
    await act(async () => calls.status[0].resolve(saved()));
    expect(input("App ID").value).toBe("cli_saved");
  });

  it("keeps a typed App ID when a feature switch is flipped", async () => {
    await open(saved());
    await advanced();
    type("App ID", "cli_typed");
    await act(async () => namedSwitch("settings-feishubot.feature_cards_title").click());
    expect(calls.update).toHaveLength(1);
    expect(calls.update[0].body).toHaveProperty("features");
    await act(async () => calls.update[0].resolve(saved({ features: { ...saved().features, cards: false } })));
    expect(input("App ID").value).toBe("cli_typed");
  });

  it("sends only the switch flipped, not the whole set this page last saw (#74)", async () => {
    await open(saved());
    await act(async () => namedSwitch("settings-feishubot.feature_pushes_title").click());
    expect(calls.update).toHaveLength(1);
    expect(calls.update[0].body).toEqual({ features: { pushes: true } });
    // The board was turned on elsewhere meanwhile; the hub's answer carries it, and the next switch leaves it alone.
    await act(async () => calls.update[0].resolve(saved({ features: { ...saved().features, pushes: true, board: true } })));
    await act(async () => namedSwitch("settings-feishubot.feature_sync_title").click());
    expect(calls.update[1].body).toEqual({ features: { sync: true } });
  });

  it("names both of the card switches when turning questions and approvals off", async () => {
    await open(saved());
    await act(async () => namedSwitch("settings-feishubot.feature_cards_title").click());
    expect(calls.update[0].body).toEqual({ features: { cards: false, all_cards: false } });
  });

  it("greys out only conclusions while task progress is off: the hub then sends neither progress nor conclusions", async () => {
    const named = (key: string) => document.body.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t(key)}"]`)!;
    const onlyConclusions = () => named("settings-feishubot.feature_only_conclusions_title");
    await open(saved({ features: { ...saved().features, reports: false, only_conclusions: false } }));
    await tuning();
    expect(onlyConclusions().disabled).toBe(true);
    await act(async () => named("settings-feishubot.feature_reports_title").click());
    expect(calls.update[0].body).toEqual({ features: { reports: true } });
    await act(async () => calls.update[0].resolve(saved({ features: { ...saved().features, reports: true, only_conclusions: false } })));
    expect(onlyConclusions().disabled).toBe(false);
    await act(async () => onlyConclusions().click());
    expect(calls.update[1].body).toEqual({ features: { only_conclusions: true } });
  });

  it("hides execution steps for a hub from before it", async () => {
    await open(saved());
    await tuning();
    expect(document.body.querySelector(`[role="switch"][aria-label="${t("settings-feishubot.feature_report_steps_title")}"]`)).toBeNull();
  });

  it("execution steps: off by default, while only conclusions stays toggleable with report_steps off", async () => {
    const named = (key: string) => document.body.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t(key)}"]`);
    const steps = () => named("settings-feishubot.feature_report_steps_title");
    const onlyConclusions = () => named("settings-feishubot.feature_only_conclusions_title")!;
    await open(saved({ features: { ...saved().features, report_steps: false, only_conclusions: false } }));
    await tuning();
    expect(steps()!.getAttribute("aria-checked")).toBe("false");
    expect(onlyConclusions().disabled).toBe(false);
    await act(async () => onlyConclusions().click());
    expect(calls.update[0].body).toEqual({ features: { only_conclusions: true } });
    await act(async () => calls.update[0].resolve(saved({ features: { ...saved().features, report_steps: false, only_conclusions: true } })));
    await act(async () => steps()!.click());
    expect(calls.update[1].body).toEqual({ features: { report_steps: true } });
  });

  it("hides routine agent completions for a hub from before it", async () => {
    await open(saved());
    await tuning();
    expect(document.body.querySelector(`[role="switch"][aria-label="${t("settings-feishubot.feature_agent_done_title")}"]`)).toBeNull();
  });

  it("routine agent completions: off by default, waits for pushes, and toggles on its own", async () => {
    const named = (key: string) => document.body.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t(key)}"]`)!;
    const pushes = () => named("settings-feishubot.feature_pushes_title");
    const agentDone = () => named("settings-feishubot.feature_agent_done_title");
    await open(saved({ features: { ...saved().features, pushes: false, agent_done: false } }));
    await tuning();
    expect(agentDone().getAttribute("aria-checked")).toBe("false");
    expect(agentDone().disabled).toBe(true);
    await act(async () => pushes().click());
    expect(calls.update[0].body).toEqual({ features: { pushes: true } });
    await act(async () => calls.update[0].resolve(saved({ features: { ...saved().features, pushes: true, agent_done: false } })));
    expect(agentDone().disabled).toBe(false);
    await act(async () => agentDone().click());
    expect(calls.update[1].body).toEqual({ features: { agent_done: true } });
  });

  it("hides answer as a new card for a hub from before it", async () => {
    await open(saved());
    await tuning();
    expect(document.body.querySelector(`[role="switch"][aria-label="${t("settings-feishubot.feature_answer_new_card_title")}"]`)).toBeNull();
  });

  it("switches answer as a new card on its own, off by default", async () => {
    const newCard = () => document.body.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-feishubot.feature_answer_new_card_title")}"]`)!;
    await open(saved({ features: { ...saved().features, answer_new_card: false } }));
    await tuning();
    expect(newCard().getAttribute("aria-checked")).toBe("false");
    await act(async () => newCard().click());
    expect(calls.update[0].body).toEqual({ features: { answer_new_card: true } });
  });

  it("hides reading a group with /read for a hub from before it", async () => {
    await open(saved());
    await tuning();
    expect(document.body.querySelector(`[role="switch"][aria-label="${t("settings-feishubot.feature_read_group_title")}"]`)).toBeNull();
  });

  it("switches reading a group with /read on its own, off by default", async () => {
    const read = () => document.body.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-feishubot.feature_read_group_title")}"]`)!;
    await open(saved({ features: { ...saved().features, read_group: false } }));
    await tuning();
    expect(read().getAttribute("aria-checked")).toBe("false");
    await act(async () => read().click());
    expect(calls.update[0].body).toEqual({ features: { read_group: true } });
  });

  it("hides answering /read in the group directly for a hub from before it", async () => {
    await open(saved({ features: { ...saved().features, read_group: true } }));
    await tuning();
    expect(document.body.querySelector(`[role="switch"][aria-label="${t("settings-feishubot.feature_read_group_direct_title")}"]`)).toBeNull();
  });

  it("dims answering /read in the group directly while /read is off", async () => {
    const direct = () => document.body.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-feishubot.feature_read_group_direct_title")}"]`)!;
    await open(saved({ features: { ...saved().features, read_group: false, read_group_direct: false } }));
    await tuning();
    expect(direct().getAttribute("aria-checked")).toBe("false");
    expect(direct().disabled).toBe(true);
  });

  it("switches answering /read in the group directly on its own, off by default", async () => {
    const direct = () => document.body.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-feishubot.feature_read_group_direct_title")}"]`)!;
    await open(saved({ features: { ...saved().features, read_group: true, read_group_direct: false } }));
    await tuning();
    expect(direct().getAttribute("aria-checked")).toBe("false");
    expect(direct().disabled).toBe(false);
    await act(async () => direct().click());
    expect(calls.update[0].body).toEqual({ features: { read_group_direct: true } });
  });

  it("switches the workbench on its own, off by default", async () => {
    const workbench = () => document.body.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-feishubot.feature_workbench_title")}"]`)!;
    await open(saved({ features: { ...saved().features, workbench: false } }));
    await tuning();
    expect(workbench().getAttribute("aria-checked")).toBe("false");
    await act(async () => workbench().click());
    expect(calls.update[0].body).toEqual({ features: { workbench: true } });
  });

  it("sends every switch to a hub from before 0.1.12, which replaces the whole set", async () => {
    const { reports: _reports, board: _board, ...old } = saved().features;
    await open(saved({ features: old }));
    await act(async () => namedSwitch("settings-feishubot.feature_pushes_title").click());
    expect(calls.update[0].body).toEqual({ features: { ...old, pushes: true } });
  });

  it("keeps a typed App ID when the bot is switched off", async () => {
    await open(saved());
    await advanced();
    type("App ID", "cli_typed");
    await act(async () => namedSwitch("settings-feishubot.enable").click());
    expect(calls.update[0].body).toEqual({ enabled: false });
    await act(async () => calls.update[0].resolve(saved({ enabled: false })));
    expect(input("App ID").value).toBe("cli_typed");
  });

  it("keeps a typed App Secret while the pairing poll answers", async () => {
    vi.useFakeTimers();
    await open(saved({ pairing: { code: "123456", expires_at: Math.floor(Date.now() / 1000) + 600 } }));
    await advanced();
    type("App Secret", "typed-secret");
    await act(async () => void vi.advanceTimersByTime(3000));
    expect(calls.status).toHaveLength(2);
    await act(async () => calls.status[1].resolve(saved({ pairing: { code: "123456", expires_at: Math.floor(Date.now() / 1000) + 597 } })));
    expect(input("App Secret").value).toBe("typed-secret");
  });

  it("stops looking for the pairing while the tab is hidden and looks once right away on coming back", async () => {
    vi.useFakeTimers();
    await open(saved({ pairing: { code: "123456", expires_at: Math.floor(Date.now() / 1000) + 600 } }));
    await show("hidden");
    await act(async () => void vi.advanceTimersByTime(9000));
    expect(calls.status).toHaveLength(1); // only the mount read
    await show("visible");
    expect(calls.status).toHaveLength(2);
    await act(async () => calls.status[1].resolve(saved({ owner: { name: "owner-1", paired_at: Math.floor(Date.now() / 1000) } })));
    expect(document.body.textContent).toContain("owner-1");
    await act(async () => void vi.advanceTimersByTime(9000)); // paired: nothing left to look for
    expect(calls.status).toHaveLength(2);
  });

  it("takes the hub's answer after verify and save", async () => {
    await open(saved());
    await advanced();
    type("App ID", " cli_new ");
    type("App Secret", "new-secret");
    const save = [...document.body.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("settings-feishubot.verify_save"));
    await act(async () => save!.click());
    expect(calls.update[0].body).toEqual({ app_id: "cli_new", domain: "feishu", app_secret: "new-secret" });
    await act(async () => calls.update[0].resolve(saved({ app_id: "cli_new" })));
    expect(input("App ID").value).toBe("cli_new");
    expect(input("App Secret").value).toBe("");
  });

  it("sets how long an unanswered card waits before the nudge, an hour when the hub says none", async () => {
    await open(saved());
    await tuning();
    const select = () => document.body.querySelector<HTMLSelectElement>(`select[aria-label="${t("settings-feishubot.nudge_title")}"]`)!;
    expect(select().value).toBe("60");
    expect(document.body.querySelector(`select[aria-label="${t("settings-feishubot.source_report_delay_title")}"]`)).toBeNull();
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(select(), "0");
      select().dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(calls.update[0].body).toEqual({ nudge_after: 0 });
    await act(async () => calls.update[0].resolve(saved({ nudge_after: 0 })));
    expect(select().value).toBe("0");
  });

  it("turns on the complete final answer and can turn it off again", async () => {
    await open(saved({ source_report_full_reply: false }));
    await tuning();
    const toggle = () => switches().find((b) => b.getAttribute("aria-label") === t("settings-feishubot.source_report_full_title"))!;
    expect(toggle().getAttribute("aria-checked")).toBe("false");
    for (const on of [true, false]) {
      await act(async () => toggle().click());
      const pending = calls.update.at(-1)!;
      expect(pending.body).toEqual({ source_report_full_reply: on });
      await act(async () => pending.resolve(saved({ source_report_full_reply: on })));
      expect(toggle().getAttribute("aria-checked")).toBe(String(on));
    }
  });

  it("sets the original-group reply to immediate and restores the ten-minute preview", async () => {
    await open(saved({ source_report_delay_minutes: 10 }));
    await tuning();
    const select = document.body.querySelector<HTMLSelectElement>(`select[aria-label="${t("settings-feishubot.source_report_delay_title")}"]`)!;
    expect(select.value).toBe("10");
    for (const minutes of [0, 10]) {
      await act(async () => {
        select.value = String(minutes);
        select.dispatchEvent(new Event("change", { bubbles: true }));
      });
      const pending = calls.update.at(-1)!;
      expect(pending.body).toEqual({ source_report_delay_minutes: minutes });
      expect(select.disabled).toBe(true);
      await act(async () => pending.resolve(saved({ source_report_delay_minutes: minutes })));
      expect(select.value).toBe(String(minutes));
    }
  });

  it("with no app, starts with scanning to create one, the credentials folded under Advanced (#5818)", async () => {
    const noApp = saved({ app_id: "", has_secret: false, connected: false });
    await open(noApp);
    const start = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("settings-feishubot.create_start"));
    expect(start).toBeDefined();
    expect(input("App ID")).toBeNull();
    expect(disclosure("feishu-credentials").getAttribute("aria-expanded")).toBe("false");
    await advanced();
    expect(host.textContent).toContain(t("settings-feishubot.step_sync_permissions"));

    // The press is the channel's bind step: the hub begins the app registration and answers with a QR code.
    bindChannel.mockResolvedValueOnce({ step: "register", kind: "qr", url: "https://accounts.example.com/verify", interval: 5, qr: { size: 2, rows: ["10", "01"] } });
    await act(async () => start!.click());
    expect(host.textContent).toContain(t("settings-feishubot.create_title"));
    expect(bindChannel).toHaveBeenCalledWith("feishu", "", {}, expect.objectContaining({ managerId: "assistant" }));
    expect(host.querySelector(`svg[role=img][aria-label="${t("settings-channels.qr_label")}"]`)).not.toBeNull();
  });

  it("keeps manager.json's credentials: no create step when the app comes from the config", async () => {
    await open(saved({ app_id: "", has_secret: false, from_config: true }));
    expect(document.body.textContent).not.toContain(t("settings-feishubot.create_start"));
  });

  it("fills the form from a switch's answer when nothing was typed", async () => {
    await open(saved());
    await advanced();
    await act(async () => namedSwitch("settings-feishubot.enable").click());
    await act(async () => calls.update[0].resolve(saved({ enabled: false, app_id: "cli_elsewhere" })));
    expect(input("App ID").value).toBe("cli_elsewhere");
  });

  // AC5: the native topic process control is visible, on by default, and reversible through the bot-settings API.
  it("shows native topic process on by default and turns it off and on", async () => {
    const features = { ...saved().features, topic_cot: true };
    const nativeProcess = () => document.body.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-feishubot.feature_topic_cot_title")}"]`);
    await open(saved({ features }));
    await tuning();
    expect(nativeProcess()).not.toBeNull();
    expect(nativeProcess()!.getAttribute("aria-checked")).toBe("true");

    await act(async () => nativeProcess()!.click());
    expect(calls.update[0].body).toEqual({ features: { topic_cot: false } });
    await act(async () => calls.update[0].resolve(saved({ features: { ...features, topic_cot: false } })));
    expect(nativeProcess()!.getAttribute("aria-checked")).toBe("false");

    await act(async () => nativeProcess()!.click());
    expect(calls.update[1].body).toEqual({ features: { topic_cot: true } });
    await act(async () => calls.update[1].resolve(saved({ features })));
    expect(nativeProcess()!.getAttribute("aria-checked")).toBe("true");
  });

  // The private-chat native process and the unified answer switches show only when the hub sends their keys;
  // "cot_answer" waits disabled while neither a DM nor a topic native agent message is on.
  it("hides the DM native process and the unified answer switches when the hub leaves the keys out", async () => {
    const dmCot = () => document.body.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-feishubot.feature_dm_cot_title")}"]`);
    const cotAnswer = () => document.body.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-feishubot.feature_cot_answer_title")}"]`);
    await open(saved());
    await tuning();
    expect(dmCot()).toBeNull();
    expect(cotAnswer()).toBeNull();
  });

  it("toggles the DM native process and enables the unified answer switch once a DM or topic native process is on", async () => {
    const dmCot = () => document.body.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-feishubot.feature_dm_cot_title")}"]`);
    const cotAnswer = () => document.body.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-feishubot.feature_cot_answer_title")}"]`);
    const features = { ...saved().features, topic_cot: true, dm_cot: false, cot_answer: false };
    await open(saved({ features }));
    await tuning();
    expect(dmCot()!.getAttribute("aria-checked")).toBe("false");
    expect(cotAnswer()!.disabled).toBe(false);

    await act(async () => dmCot()!.click());
    expect(calls.update[0].body).toEqual({ features: { dm_cot: true } });
    await act(async () => calls.update[0].resolve(saved({ features: { ...features, dm_cot: true } })));
    expect(dmCot()!.getAttribute("aria-checked")).toBe("true");
  });

  it("dims cot_answer while neither a DM nor a topic native agent message is on", async () => {
    const cotAnswer = () => document.body.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-feishubot.feature_cot_answer_title")}"]`);
    await open(saved({ features: { ...saved().features, topic_cot: false, dm_cot: false, cot_answer: true } }));
    await tuning();
    expect(cotAnswer()!.disabled).toBe(true);
  });
});

describe("confirmed Feishu Bot status ordering", () => {
  const earlier = saved({ owner: { name: "Earlier owner", paired_at: 1 } });
  const current = saved({ owner: { name: "Current owner", paired_at: 2 } });
  const client = bindScopedAssistant(ownedAssistant(manager), ref);
  const reload = async () => {};
  let ctl: FeishuBotController;
  function Probe({ reloadConnector = reload }: { reloadConnector?: () => Promise<void> }) {
    ctl = useFeishuBotController(client, true, reloadConnector, reload);
    return null;
  }
  const recheck = () => act(() => { void ctl.load(); });
  const afterCreate = () => act(() => { void ctl.reloadAll(true).catch(() => {}); });

  it.each(["success", "failure"])("ignores a late mount %s once the explicit recheck succeeds", async (outcome) => {
    await act(async () => root.render(<Probe />));
    recheck();
    await act(async () => calls.status[1].resolve(current));
    if (outcome === "success") await act(async () => calls.status[0].resolve(earlier));
    else await act(async () => calls.status[0].reject!(new Error("Mount failed")));
    expect(ctl.status).toEqual(current);
    expect(ctl.error).toBe("");
    expect(ctl.loading).toBe(false);
  });

  it("keeps the recheck and does not auto-authorize from superseded setup", async () => {
    let finishConnector!: () => void;
    const reloadConnector = () => new Promise<void>((resolve) => { finishConnector = resolve; });
    await act(async () => root.render(<Probe reloadConnector={reloadConnector} />));
    await act(async () => calls.status[0].resolve(saved({ has_secret: false })));
    afterCreate();
    recheck();
    await act(async () => calls.status[1].resolve(earlier));
    expect(ctl.loading).toBe(true);
    expect(ctl.status).toEqual(earlier);
    await act(async () => calls.status[2].resolve(current));
    await act(async () => finishConnector());
    expect(ctl.loading).toBe(false);
    expect(ctl.status).toEqual(current);
    expect(ctl.created).toBe(false);
  });

  it("does not let a late post-bind read overwrite a successful recheck", async () => {
    await act(async () => root.render(<Probe />));
    await act(async () => calls.status[0].resolve(saved({ has_secret: false })));
    afterCreate();
    recheck();
    await act(async () => calls.status[2].resolve(current));
    await act(async () => calls.status[1].resolve(earlier));
    expect(ctl.status).toEqual(current);
    expect(ctl.created).toBe(false);
  });

  it.each(["accept", "retry"])("can %s after the newer recheck fails", async (resolution) => {
    await act(async () => root.render(<Probe />));
    await act(async () => calls.status[0].resolve(saved({ has_secret: false })));
    afterCreate();
    recheck();
    await act(async () => calls.status[2].reject!(new Error("Recheck failed")));
    expect(ctl.error).toContain("Recheck failed");
    if (resolution === "retry") {
      recheck();
      await act(async () => calls.status[3].resolve(current));
    }
    await act(async () => calls.status[1].resolve(earlier));
    expect(ctl.status).toEqual(resolution === "retry" ? current : earlier);
    expect(ctl.error).toBe("");
  });

  it.each(["disable", "unpair"])("keeps a confirmed %s over an earlier post-bind read", async (action) => {
    await act(async () => root.render(<Probe />));
    await act(async () => calls.status[0].resolve(saved({ has_secret: false })));
    afterCreate();
    recheck();
    await act(async () => calls.status[2].resolve(current));
    let confirm!: (status: FeishuBotStatus) => void;
    await act(async () => { void ctl.run(action, () => new Promise((resolve) => { confirm = resolve; })); });
    const receipt = action === "disable" ? { ...current, enabled: false } : { ...current, owner: null };
    await act(async () => confirm(receipt));
    await act(async () => calls.status[1].resolve(earlier));
    expect(ctl.status).toEqual(receipt);
    expect(ctl.created).toBe(false);
  });

  it("fences pairing status reads issued both before and during a write", async () => {
    vi.useFakeTimers();
    const pairing = { code: "123456", expires_at: Math.floor(Date.now() / 1000) + 600 };
    await act(async () => root.render(<Probe />));
    await act(async () => calls.status[0].resolve(saved({ pairing })));
    await act(async () => { await vi.advanceTimersByTimeAsync(3000); });
    let confirm!: (status: FeishuBotStatus) => void;
    await act(async () => { void ctl.run("disable", () => new Promise((resolve) => { confirm = resolve; })); });
    await act(async () => { await vi.advanceTimersByTimeAsync(3000); });
    expect(calls.status).toHaveLength(3);
    const receipt = saved({ enabled: false });
    await act(async () => confirm(receipt));
    await act(async () => calls.status[2].resolve(saved({ pairing })));
    await act(async () => calls.status[1].resolve(saved({ pairing })));
    expect(ctl.status).toEqual(receipt);
  });
});

describe("topic group policies", () => {
  const owner = { name: "Example owner", paired_at: 1 };
  const clickText = (text: string) => act(async () => {
    const button = [...document.body.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === text);
    expect(button).toBeDefined(); button!.click();
  });
  const strictSwitch = (name: string) => document.body.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-feishubot.topic_mention_for", { name })}"]`)!;
  const homeSelect = () => document.body.querySelector<HTMLSelectElement>(`select[aria-label="${t("settings-feishubot.topic_home")}"]`)!;
  const setLabelled = (label: string, value: string) => act(() => {
    const field = [...document.body.querySelectorAll("label")].find((l) => l.textContent === label)!.querySelector("input")!;
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, value);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
  it("shows a saved strict group and no home again after refresh", async () => {
    const status = saved({ owner, topic_chats: [{ chat_id: "oc_example", name: "Example group", require_owner_mention: true }] });
    await open(status);
    expect(strictSwitch("Example group").getAttribute("aria-checked")).toBe("true");
    expect(homeSelect().value).toBe("");
    await act(async () => refresh().click());
    await act(async () => calls.status.at(-1)!.resolve(status));
    expect(strictSwitch("Example group").getAttribute("aria-checked")).toBe("true");
  });
  it("waits for the receipt, restores failure, then reverses the saved policy", async () => {
    const group = { chat_id: "oc_example", name: "Example group", require_owner_mention: true, home: true };
    await open(saved({ owner, topic_chats: [group] }));
    await act(async () => strictSwitch("Example group").click());
    expect(calls.update[0].body).toEqual({ topic_chats: [{ ...group, require_owner_mention: false }] });
    expect(strictSwitch("Example group").disabled).toBe(true);
    expect(strictSwitch("Example group").getAttribute("aria-checked")).toBe("true");
    await act(async () => calls.update[0].reject!(new Error("Synthetic save failure")));
    expect(document.body.querySelector('[role="alert"]')?.textContent).toContain("Synthetic save failure");
    expect(strictSwitch("Example group").getAttribute("aria-checked")).toBe("true");
    await act(async () => strictSwitch("Example group").click());
    await act(async () => calls.update[1].resolve(saved({ owner, topic_chats: [{ ...group, require_owner_mention: false }] })));
    expect(strictSwitch("Example group").getAttribute("aria-checked")).toBe("false");
  });
  it("adds an isolated strict group and chooses a home only in a separate save", async () => {
    await open(saved({ owner }));
    await clickText(t("settings-feishubot.topic_add"));
    setLabelled(t("settings-feishubot.topic_group_id"), "oc_example");
    setLabelled(t("settings-feishubot.topic_group_name"), "Example group");
    const control = document.body.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-feishubot.topic_owner_mention")}"]`)!;
    expect(control.getAttribute("aria-checked")).toBe("false");
    await act(async () => control.click());
    await clickText(t("settings-feishubot.topic_add"));
    const group = { chat_id: "oc_example", name: "Example group", require_owner_mention: true };
    expect(calls.update[0].body).toEqual({ topic_chats: [group] });
    await act(async () => calls.update[0].reject!(new Error("Synthetic save failure")));
    expect(document.body.querySelector<HTMLInputElement>("label input")?.value).toBe("oc_example");
    await clickText(t("settings-feishubot.topic_add"));
    await act(async () => calls.update[1].resolve(saved({ owner, topic_chats: [group] })));
    expect(homeSelect().value).toBe("");
    await act(async () => { const home=homeSelect(); home.value = "oc_example"; home.dispatchEvent(new Event("change", { bubbles: true })); });
    expect(calls.update[2].body).toEqual({ topic_chats: [{ ...group, home: true }] });
    await act(async () => calls.update[2].resolve(saved({ owner, topic_chats: [{ ...group, home: true }] })));
    expect(homeSelect().value).toBe("oc_example");
    await act(async () => { const home=homeSelect(); home.value = ""; home.dispatchEvent(new Event("change", { bubbles: true })); });
    expect(calls.update[3].body).toEqual({ topic_chats: [{ ...group, home: false }] });
    await act(async () => calls.update[3].resolve(saved({ owner, topic_chats: [{ ...group, home: false }] })));
    expect(homeSelect().value).toBe("");
  });
  it("saves the to-do mode for one group without changing the home", async () => {
    const group = { chat_id: "oc_example", name: "Example group", home: true, todo_mode: "answer_only" } as const;
    const other = { chat_id: "oc_other", name: "Other group", todo_mode: "always_todo" } as const;
    await open(saved({ owner, topic_chats: [group, other] }));
    const modeSelect = (name: string) =>
      document.body.querySelector<HTMLSelectElement>(`select[aria-label="${t("settings-feishubot.topic_todo_for", { name })}"]`)!;
    const choose = async (value: string) => act(async () => {
      const select = modeSelect(group.name);
      select.value = value;
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(modeSelect(group.name).value).toBe("answer_only");
    await choose("main_decides");
    expect(JSON.parse(JSON.stringify(calls.update[0].body))).toEqual({ topic_chats: [
      { chat_id: group.chat_id, name: group.name, todo_mode: "main_decides" },
      { chat_id: other.chat_id, name: other.name },
    ] });
    expect(modeSelect(group.name).disabled).toBe(true);
    await act(async () => calls.update[0].reject!(new Error("Synthetic save failure")));
    expect(modeSelect(group.name).value).toBe("answer_only");
    await choose("main_decides");
    await act(async () => calls.update[1].resolve(saved({ owner, topic_chats: [{ ...group, todo_mode: "main_decides" }, other] })));
    expect(modeSelect(group.name).value).toBe("main_decides");
    expect(modeSelect(other.name).value).toBe("always_todo");
    expect(homeSelect().value).toBe(group.chat_id);
  });

  it("keeps advanced tuning select rows content-width on desktop without a conflicting w-full class and stackable on narrow screens", async () => {
    await open(saved({ owner, source_report_delay_minutes: 5 }));
    await tuning();
    for (const key of ["settings-feishubot.nudge_title", "settings-feishubot.source_report_delay_title"] as const) {
      const select = host.querySelector<HTMLSelectElement>(`select[aria-label="${t(key)}"]`);
      expect(select).not.toBeNull();
      const classes = select!.className.split(/\s+/);
      expect(classes).not.toContain("w-full");
      expect(classes).toContain("w-auto");
      expect(classes).toContain("max-sm:w-full");
      const row = select!.parentElement!.parentElement!;
      const rowClasses = row.className.split(/\s+/);
      expect(rowClasses).toContain("flex-col");
      expect(rowClasses).toContain("sm:flex-row");
      expect(row.querySelector(".min-w-0.flex-1")?.textContent).toContain(t(key));
    }
  });

  it("shows meeting permissions action for paired bots and renders patch-scope manual-setup guidance plus apply link", async () => {
    configureBotMeeting.mockReset();
    configureBotMeeting.mockResolvedValueOnce({
      ok: false,
      configured: false,
      published: false,
      issue: "patch_scope",
      reason: "Older hub message without manual setup guidance.",
      apply_url: "https://open.feishu.cn/app/cli_saved/auth?q=vc:meeting.bot.join:write",
    });
    await open(saved({ owner, features: { ...saved().features, meetings: false } }));
    await tuning();
    const toggle = namedSwitch("settings-feishubot.feature_meetings_title");
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    await clickText(t("settings-feishubot.meetings_configure_button"));
    expect(configureBotMeeting).toHaveBeenCalledTimes(1);
    expect(host.textContent).toContain(t("settings-feishubot.meetings_configure_patch_scope"));
    expect(host.textContent).not.toContain("Older hub message without manual setup guidance.");
    const link = host.querySelector<HTMLAnchorElement>('a[href="https://open.feishu.cn/app/cli_saved/auth?q=vc:meeting.bot.join:write"]');
    expect(link).not.toBeNull();
    expect(link!.textContent).toContain(t("settings-feishubot.meetings_configure_apply"));

    // All three locales clarify that manually adding permissions + two events and publishing needs no further action.
    expect(enFeishuBotLocale.meetings_configure_patch_scope).toMatch(/already added.*two meeting events.*published.*ignore/i);
    expect(zhHansFeishuBotLocale.meetings_configure_patch_scope).toMatch(/手动添加.*会议权限.*两个会议事件.*发布了版本.*忽略/);
    expect(jaFeishuBotLocale.meetings_configure_patch_scope).toMatch(/会議権限.*2つの会議イベント.*公開済み.*無視/);

    // Other meeting-configure failures keep displaying the hub's localized reason directly.
    configureBotMeeting.mockResolvedValueOnce({
      ok: false,
      configured: true,
      published: true,
      issue: "under_review",
      reason: "Waiting for tenant admin review.",
      apply_url: "https://open.feishu.cn/app/cli_saved/auth?q=vc:meeting.bot.join:write",
    });
    await clickText(t("settings-feishubot.meetings_configure_button"));
    expect(host.textContent).toContain("Waiting for tenant admin review.");
  });
});
