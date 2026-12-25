// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../i18n";
import { clearConversationDeletions } from "../lib/conversation-deleted";
import { clearSmartSessionFocusForTests, getSmartSessionFocusTime } from "../lib/smart-agent-sort";
import { assignSplitPane, collectPanes, getSplitStageState, resetSplitStageForTests } from "../lib/split-stage";
import { getState, markConversationDeleted } from "../lib/store";
import type { Session } from "../lib/types";
import { SplitStage } from "./shell/overlays/SplitStage";

vi.mock("./shell/chat/ChatView", () => ({
  ChatView: ({ sid, assistant }: { sid: string; assistant?: boolean }) => <div data-chat={sid} data-assistant={assistant} />,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const state = getState();
const before = { ...state };
const scrollIntoView = vi.fn();
const originalScroll = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollIntoView");
let host: HTMLDivElement;
let root: Root;

function session(id: string, title: string, extra: Partial<Session> = {}): Session {
  return { machine_id: "studio", session_id: id, title, cwd: "/demo", status: "idle", ...extra };
}

const agent = session("agent", "Draft the tests");
const chat = session("planning", "Draft the itinerary", { assistant: true });
const archived = session("old", "Archived draft", { assistant: true, archived: true });

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  clearConversationDeletions();
  clearSmartSessionFocusForTests();
  resetSplitStageForTests();
  assignSplitPane(collectPanes(getSplitStageState().layout)[0].id, { mid: agent.machine_id, sid: agent.session_id });
  Object.assign(state, {
    sessions: { studio: [agent, chat, archived] },
    features: [],
    machines: [{ id: "studio", name: "Studio", online: true }],
    assistant: { machine_id: "studio", conversations: [chat, archived] },
  });
  scrollIntoView.mockClear();
  Object.defineProperty(HTMLElement.prototype, "scrollIntoView", { configurable: true, value: scrollIntoView });
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  Object.assign(state, before);
  clearConversationDeletions();
  clearSmartSessionFocusForTests();
  resetSplitStageForTests();
  if (originalScroll) Object.defineProperty(HTMLElement.prototype, "scrollIntoView", originalScroll);
  else Reflect.deleteProperty(HTMLElement.prototype, "scrollIntoView");
  await initI18n("zh-Hans");
});

const picker = () => host.querySelector<HTMLElement>("[data-split-session-picker]");
const input = () => picker()!.querySelector("input")!;
const active = () => document.getElementById(input().getAttribute("aria-activedescendant") ?? "");

function openPicker() {
  act(() => root.render(<SplitStage onToggleSidebar={vi.fn()} />));
  act(() => host.querySelector<HTMLButtonElement>("[data-split-pane-picker-trigger]")!.click());
}

function search(value: string) {
  const field = input();
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, value);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

function press(key: string, target: Element = input(), extra: KeyboardEventInit = {}) {
  const event = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...extra });
  act(() => target.dispatchEvent(event));
  return event;
}

describe("Split stage session picker", () => {
  it("moves across the visible groups, scrolls the highlight, and opens the active Persona chat on Enter", () => {
    openPicker();
    expect(document.activeElement).toBe(input());
    expect(active()?.textContent).toContain(agent.title);
    expect(picker()?.textContent).not.toContain(archived.title);
    search("DRAFT");
    expect(active()?.textContent).toContain(chat.title);
    expect(press("ArrowDown").defaultPrevented).toBe(true);
    expect(active()?.textContent).toContain(agent.title);
    expect(active()?.getAttribute("aria-selected")).toBe("true");
    expect(scrollIntoView.mock.contexts.at(-1)).toBe(active());
    expect(scrollIntoView).toHaveBeenLastCalledWith({ block: "nearest" });
    press("ArrowUp");
    expect(active()?.textContent).toContain(chat.title);
    press("Enter");
    expect(picker()).toBeNull();
    expect(host.querySelector('[data-chat="planning"]')?.getAttribute("data-assistant")).toBe("true");
  });

  it("leaves arrows, Enter and Escape to the IME and keeps Escape and the Tab loop outside composition", () => {
    openPicker();
    search("draft");
    for (const key of ["ArrowUp", "ArrowDown", "Enter", "Escape"]) {
      expect(press(key, input(), { isComposing: true }).defaultPrevented).toBe(false);
    }
    expect(press("Enter", input(), { keyCode: 229 }).defaultPrevented).toBe(false);
    expect(active()?.textContent).toContain(chat.title);
    const last = [...picker()!.querySelectorAll<HTMLButtonElement>('[role="option"]')].at(-1)!;
    press("Tab", input(), { shiftKey: true });
    expect(document.activeElement).toBe(last);
    press("Tab", last);
    expect(document.activeElement).toBe(input());
    press("Escape");
    expect(picker()).toBeNull();
  });

  it.each([
    ["en", "Persona chats", "Coding Agents", "Clear search"],
    ["zh-Hans", "Persona 对话", "编程 Agent", "清除搜索"],
    ["ja", "Personaのチャット", "コーディングエージェント", "検索をクリア"],
  ])("shows %s group labels and an inline clear independent of the popover close", async (lang, persona, coding, clearLabel) => {
    await initI18n(lang);
    openPicker();
    const groups = () => [...picker()!.querySelectorAll('[role="group"]')];
    const clear = () => picker()!.querySelector<HTMLButtonElement>(`button[aria-label="${clearLabel}"]`);
    const close = picker()!.querySelector<HTMLButtonElement>(`button[aria-label="${t("split-stage.close_picker")}"]`)!;
    expect(groups().map((group) => group.textContent)).toEqual([expect.stringContaining(persona), expect.stringContaining(coding)]);
    expect(clear()).toBeNull();
    search("tests");
    expect(groups().map((group) => group.textContent)).toEqual([expect.stringContaining(coding)]);
    search("no matches");
    expect(groups()).toHaveLength(0);
    expect(active()).toBeNull();
    expect(picker()!.querySelector('[role="status"]')?.textContent).toBe(t("split-stage.no_matching_sessions"));
    press("Enter");
    expect(clear()).not.toBe(close);
    clear()!.focus();
    act(() => clear()!.click());
    expect(input().value).toBe("");
    expect(document.activeElement).toBe(input());
    expect(groups()).toHaveLength(2);
    act(() => close.click());
    expect(picker()).toBeNull();
  });

  it("gates smart session focus on listed, non-deleted panes for mouse down and focus capture", () => {
    const unlisted = session("unlisted-agent", "Old history", { unlisted: true, capabilities: { read: true, send: false } });
    const paneId = collectPanes(getSplitStageState().layout)[0].id;
    const interact = () => {
      const card = host.querySelector<HTMLElement>(`[data-split-pane="${paneId}"]`)!;
      const trigger = card.querySelector<HTMLButtonElement>("[data-split-pane-picker-trigger]")!;
      act(() => { card.dispatchEvent(new MouseEvent("mousedown", { bubbles: true })); });
      act(() => { trigger.dispatchEvent(new FocusEvent("focus", { bubbles: false })); trigger.focus(); });
    };

    // 1. Unlisted pane never records smart focus.
    state.sessions = { studio: [agent, unlisted, chat, archived] };
    assignSplitPane(paneId, { mid: "studio", sid: unlisted.session_id });
    act(() => root.render(<SplitStage onToggleSidebar={vi.fn()} />));
    interact();
    expect(getSmartSessionFocusTime("studio", unlisted.session_id)).toBe(0);

    // 2. Cold-start unloaded pane never records smart focus.
    assignSplitPane(paneId, { mid: "studio", sid: "cold-agent" });
    act(() => root.render(<SplitStage onToggleSidebar={vi.fn()} />));
    interact();
    expect(getSmartSessionFocusTime("studio", "cold-agent")).toBe(0);

    // 3. Deleted pane never records smart focus.
    markConversationDeleted("studio", "deleted-agent");
    assignSplitPane(paneId, { mid: "studio", sid: "deleted-agent" });
    act(() => root.render(<SplitStage onToggleSidebar={vi.fn()} />));
    interact();
    expect(getSmartSessionFocusTime("studio", "deleted-agent")).toBe(0);

    // 4. Listed agent pane records smart focus.
    assignSplitPane(paneId, { mid: "studio", sid: agent.session_id });
    act(() => root.render(<SplitStage onToggleSidebar={vi.fn()} />));
    interact();
    expect(getSmartSessionFocusTime("studio", agent.session_id)).toBeGreaterThan(0);
  });
});
