// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import "../../test/agent-menu";
import type { AssistantInfo, Session } from "../../lib/types";
import {
  uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope,
} from "../../lib/ui-placements-wire";
import { CONVERSATION_HEADER_REGION, CONVERSATION_PIN } from "./conversation-header-placements";

const mocks = vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.IS_REACT_ACT_ENVIRONMENT = true;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  return {
    layout: undefined as ReturnType<typeof import("../../lib/ui-placements-client").usePublicUIPlacements>,
    flipPin: vi.fn(), toast: vi.fn(),
  };
});
vi.mock("../../lib/ui-placements-client", async (original) => ({
  ...await original<typeof import("../../lib/ui-placements-client")>(), usePublicUIPlacements: () => mocks.layout,
}));
vi.mock("../../lib/agent-actions", () => ({ flipPin: mocks.flipPin }));
vi.mock("../../ui/atoms", async (original) => ({ ...await original<typeof import("../../ui/atoms")>(), toast: mocks.toast }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const { Header } = await import("../shell/chat/ChatView");
const { initI18n, t } = await import("../../i18n");
const { resetManagerChoice } = await import("../../lib/manager-choice");
const store = await import("../../lib/store");

const chat: Session = {
  machine_id: "hub", session_id: "trip", title: "Trip", manager: "assistant",
  assistant: true, cwd: "", status: "idle", state: "idle", agent: "claude",
};
let host: HTMLDivElement;
let root: Root;
const writes: string[] = [];
const pins = () => store.getState().assistant?.pinned_conversations ?? [];
const button = (label: string) => host.querySelector<HTMLButtonElement>(`header button[aria-label="${label}"]`);
const mark = () => host.querySelector(`header [role="img"][aria-label="${t("chat-chatview.pinned")}"]`);
const rows = () => [...document.querySelectorAll<HTMLElement>('[role="menu"] [role^="menuitem"]')];
const row = (label: string) => rows().find((el) => el.textContent === label);
const open = async () => {
  await act(async () => button(t("chat-chatview.more_actions"))!.click());
  expect(rows().length).toBeGreaterThan(0);
};
const click = async (el: HTMLElement) => {
  await act(async () => {
    el.click();
    await vi.dynamicImportSettled();
  });
};
function render(session = chat, info: Partial<AssistantInfo> = {}, readOnlySession = false, direction = false) {
  const assistant = {
    machine_id: "hub", manager: "assistant", main: "main", conversations: [session],
    conversation_pins_supported: true, ...info,
  };
  act(() => {
    store.applyCompleteSessions([session.deleted ? chat : session], [], { assistant, readOnlySession, pins: { sessions: ["hub/trip"], spaces: [] } });
    root.render(<Header session={session} title="Trip" machineName="Hub" siblings={[]} onInterrupt={() => {}}
      assistant={session.assistant} main={session.session_id === assistant.main} direction={direction} />);
  });
}

beforeEach(async () => {
  await initI18n("en");
  vi.spyOn(HTMLElement.prototype, "offsetWidth", "get").mockReturnValue(900);
  vi.spyOn(store, "refreshAssistant").mockResolvedValue(true);
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const path = new URL(url, "http://example.test").pathname;
    if (path.endsWith("/pin")) {
      writes.push(`${init?.method} ${path}`);
      return Response.json({ conversation_id: "trip", pinned: init?.method === "POST" });
    }
    return Response.json({});
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  store.reset();
  resetManagerChoice();
  mocks.layout = undefined;
  writes.length = 0;
  vi.clearAllMocks();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("conversation header pin", () => {
  it("toggles ordinary pins independently of Agent pins, with menu feedback and reconciliation", async () => {
    render();
    await open();
    for (const label of [t("chat-chatview.mute"), "Git", t("chat-chatview.review_changes")]) expect(row(label)).toBeUndefined();
    await click(row(t("chat-chatview.pin"))!);
    expect(pins()).toEqual([{ conversation_id: "trip", machine_id: "hub" }]);
    expect(mark()).toBeNull();
    expect(mocks.toast).toHaveBeenCalledWith(t("conversation-menu.pinned", { title: "Trip" }), "ok");
    await open();
    await click(row(t("chat-chatview.unpin"))!);
    expect(pins()).toEqual([]);
    expect(mocks.toast).toHaveBeenCalledWith(t("conversation-menu.unpinned", { title: "Trip" }), "ok");
    expect(writes).toEqual(["POST /api/v1/assistant/conversations/trip/pin", "DELETE /api/v1/assistant/conversations/trip/pin"]);
    expect(store.refreshAssistant).toHaveBeenCalledTimes(2);
    expect(mocks.flipPin).not.toHaveBeenCalled();
  });

  it("rolls back the optimistic pin and reports the failure", async () => {
    render();
    await open();
    let optimistic = false;
    vi.mocked(fetch).mockImplementationOnce(async () => {
      optimistic = pins()[0]?.conversation_id === "trip";
      return Response.json({ error: "Pin limit reached" }, { status: 409 });
    });
    await click(row(t("chat-chatview.pin"))!);
    expect(optimistic).toBe(true);
    expect(pins()).toEqual([]);
    expect(mocks.toast).toHaveBeenCalledWith(t("conversation-menu.pin_failed", { error: "Pin limit reached" }), "error");
    expect(store.refreshAssistant).toHaveBeenCalled();
  });

  it.each<[string, Partial<Session>, Partial<AssistantInfo>?, boolean?]>([
    ["main", {}, { main: "trip" }], ["built-in", {}, { background_supervisor: "trip" }],
    ["archived", { archived: true }], ["deleted", { deleted: true }], ["read-only", {}, {}, true],
    ["other manager", { manager: "other" }], ["old hub", {}, { conversation_pins_supported: false }],
    ["space", { space: "work" }], ["subagent", { is_subagent: true }], ["introduced", { agent_introduced: true }],
    ["aside", { origin: "aside" }], ["subagent origin", { origin: "subagent" }],
    ["meeting", { origin: "meeting" }], ["weekly review", { origin: "weekly_review" }],
    ["legacy leader without a direction title", {}, { leaders: ["trip"], conversation_pins_orthogonal: false }],
  ])("hides both actions for %s", async (_, changes, info, readOnly) => {
    render({ ...chat, ...changes }, info, readOnly);
    await open();
    for (const label of [t("chat-chatview.pin"), t("chat-chatview.unpin"), t("conversation-menu.convert_to_pin")]) {
      expect(row(label)).toBeUndefined();
      expect(button(label)).toBeNull();
    }
  });

  it("pins an orthogonal leader without ending the direction", async () => {
    render(chat, { leaders: ["trip"], conversation_pins_orthogonal: true }, false, true);
    await open();
    await click(row(t("chat-chatview.pin"))!);
    expect(writes).toEqual(["POST /api/v1/assistant/conversations/trip/pin"]);
    expect(store.getState().assistant?.leaders).toEqual(["trip"]);
  });

  it("rejects a stale menu click before loading the write action", async () => {
    render();
    await open();
    act(() => store.applyCompleteSessions([{ ...chat, is_subagent: true }]));
    await click(row(t("chat-chatview.pin"))!);
    expect(writes).toEqual([]);
    expect(store.refreshAssistant).not.toHaveBeenCalled();
  });

  it.each(["session", "manager", "origin", "role", "read-only", "removal", "unmount"])("cancels when %s changes during import", async (change) => {
    render();
    await open();
    act(() => row(t("chat-chatview.pin"))!.click());
    if (change === "session") render({ ...chat, session_id: "other" });
    if (change === "manager") render({ ...chat, manager: "other" }, { manager: "other" });
    if (change === "origin") act(() => store.applyCompleteSessions([{ ...chat, origin: "meeting" }]));
    if (change === "role") act(() => store.patchAssistant({ leaders: ["trip"] }));
    if (change === "read-only") render(chat, {}, true);
    if (change === "removal") act(() => store.applyCompleteSessions([], [JSON.stringify(["hub", "trip"])]));
    if (change === "unmount") act(() => root.render(null));
    await act(() => vi.dynamicImportSettled());
    expect(writes).toEqual([]);
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("keeps the Agent title mark and flipPin action", async () => {
    const agent = { ...chat, assistant: false };
    render(agent);
    expect(mark()).toBeTruthy();
    await open();
    await click(row(t("chat-chatview.unpin"))!);
    expect(mocks.flipPin).toHaveBeenCalledWith(agent);
    expect(writes).toEqual([]);
  });

  it.each(["hidden", "pinned"] as const)("respects the %s header placement", async (visibility) => {
    mocks.layout = {
      layout: { owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("assistant") },
        revision: uIPlacementRevision("1"), baseline: [], overrides: [] },
      recommendation: { digest: "test", baseline: [] },
      effective: [{ scope: uIPlacementScope("web:regular"), region_id: uIPlacementRegionID(CONVERSATION_HEADER_REGION),
        entries: [{ id: uIPlacementID(CONVERSATION_PIN), visibility, binding: { hosts: ["web"] } }] }],
    };
    render();
    const pin = button(t("chat-chatview.pin"));
    expect(Boolean(pin)).toBe(visibility === "pinned");
    if (pin) {
      await click(pin);
      expect(button(t("chat-chatview.unpin"))?.getAttribute("aria-pressed")).toBe("true");
    }
    await open();
    expect(row(t("chat-chatview.pin"))).toBeUndefined();
    expect(row(t("chat-chatview.unpin"))).toBeUndefined();
  });
});
