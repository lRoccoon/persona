// @vitest-environment jsdom
// The main chat's runtime line (docs/assistant/assistant.md "Main conversation execution on the web"): on the Assistant
// screen it says only the main chat's state in plain words, in the product's own name for it ("主对话 · 运行中"), never
// where or with what it runs (Settings keeps that), and nothing at all when nothing is known (an older hub without the
// view, a failed read), never "运行信息未上报" (audit item 80).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => ({ answer: (): Promise<unknown> => Promise.reject(new Error("404")) }));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string) => (path.startsWith("/assistant?view=main-runtime") ? hub.answer() : Promise.resolve({})),
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement;
let root: Root;
let gate: typeof import("../../lib/first-screen-gate");
let store: typeof import("../../lib/store");
let MainRuntimeBadge: typeof import("./MainRuntimeBadge").MainRuntimeBadge;
const line = () => host.querySelector("[data-main-runtime]");
async function draw() {
  await act(async () => root.render(<MainRuntimeBadge />));
  await act(async () => {
    await Promise.resolve();
  });
}

beforeEach(async () => {
  vi.resetModules();
  await import("../../i18n/test-setup");
  gate = await import("../../lib/first-screen-gate");
  store = await import("../../lib/store");
  ({ MainRuntimeBadge } = await import("./MainRuntimeBadge"));
  Object.assign(store.getState(), { assistant: { machine_id: "hub", main: "main-1", conversations: [] } });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  gate.openFirstScreenGate();
  host.remove();
  store.reset();
});

describe("the main chat's runtime line", () => {
  it.each(["persona", "settings"] as const)("reads the main runtime at the right time on the %s route", async (route) => {
    const answer = vi.fn(async () => ({ session_id: "main-1", state: "running" }));
    hub.answer = answer;
    gate.openFirstScreenGateForRoute({ name: route });

    act(() => root.render(<MainRuntimeBadge />));
    expect(answer).toHaveBeenCalledTimes(route === "persona" ? 0 : 1);

    await act(async () => gate.openFirstScreenGate());
    expect(answer).toHaveBeenCalledOnce();
    expect(line()?.getAttribute("aria-label")).toBe("主对话 · 运行中");
  });

  it("skips visibility refreshes until the first messages arrive", async () => {
    const answer = vi.fn(async () => ({ session_id: "main-1", state: "running" }));
    hub.answer = answer;
    gate.openFirstScreenGateForRoute({ name: "persona" });
    await draw();

    const visible = () => act(async () => { document.dispatchEvent(new Event("visibilitychange")); });
    expect(document.visibilityState).toBe("visible");
    await visible();
    expect(answer).not.toHaveBeenCalled();

    await act(async () => gate.openFirstScreenGate());
    expect(answer).toHaveBeenCalledOnce();
    await visible();
    expect(answer).toHaveBeenCalledTimes(2);
  });

  it("cancels the pending runtime read when the badge unmounts", async () => {
    const answer = vi.fn(async () => ({ session_id: "main-1", state: "running" }));
    hub.answer = answer;
    gate.openFirstScreenGateForRoute({ name: "persona" });
    await draw();

    act(() => root.render(null));
    await act(async () => gate.openFirstScreenGate());
    expect(answer).not.toHaveBeenCalled();
  });

  it("reads the runtime only once after the main conversation changes twice during startup", async () => {
    const answer = vi.fn(async () => ({ session_id: "main-3", state: "running" }));
    hub.answer = answer;
    gate.openFirstScreenGateForRoute({ name: "persona" });
    await draw();
    for (const main of ["main-2", "main-3"]) {
      const state = store.getState();
      state.assistant = { ...state.assistant!, main };
      await draw();
    }
    expect(answer).not.toHaveBeenCalled();

    await act(async () => gate.openFirstScreenGate());
    expect(answer).toHaveBeenCalledOnce();
    expect(line()?.getAttribute("aria-label")).toBe("主对话 · 运行中");
  });

  it("is not drawn when the main chat has not started yet, and shows Starting while starting", async () => {
    Object.assign(store.getState(), { assistant: { machine_id: "hub", conversations: [] } });
    await draw();
    expect(line()).toBeNull();
    expect(host.textContent).toBe("");

    await act(async () => root.render(<MainRuntimeBadge starting />));
    expect(line()?.getAttribute("aria-label")).toBe("主对话 · 启动中…");
  });

  it("is not drawn when the hub does not report where the main chat runs", async () => {
    hub.answer = () => Promise.reject(new Error("404"));
    await draw();
    expect(line()).toBeNull();
    expect(host.textContent).toBe("");
  });

  it("is not drawn for a report of another conversation or an unknown state", async () => {
    hub.answer = () => Promise.resolve({ session_id: "main-1", state: "unknown" });
    await draw();
    expect(line()).toBeNull();
  });

  it("names the main chat as the rest of the app does, with its state in plain words and no engineering details", async () => {
    hub.answer = () => Promise.resolve({ session_id: "main-1", state: "running", source: "native", harness: "claude", location: { host: "example-host", container: "example-box" } });
    await draw();
    expect(line()?.getAttribute("aria-label")).toBe("主对话 · 运行中");
    expect(host.textContent).not.toContain("主会话");
    expect(host.textContent).not.toContain("未上报");
    expect(host.textContent).not.toMatch(/Claude Code|example-host|example-box|容器/);
  });

  it("renders inline with polite status semantics, truly hides tooltip on Escape while focused, and clamps tooltip inside narrow viewports", async () => {
    hub.answer = () => Promise.resolve({ session_id: "main-1", state: "running" });
    await act(async () => root.render(<MainRuntimeBadge sid="main-1" inline />));
    await act(async () => { await Promise.resolve(); });
    const status = host.querySelector<HTMLElement>('[role="status"]');
    expect(status).not.toBeNull();
    expect(status?.getAttribute("aria-live")).toBe("polite");
    expect(status?.tagName).toBe("SPAN");
    const btn = line() as HTMLButtonElement | null;
    expect(btn).not.toBeNull();
    expect(btn?.classList.contains("touch-hit")).toBe(true);
    expect(status?.contains(btn)).toBe(true);
    expect(document.querySelector("[data-main-runtime-tooltip]")).toBeNull();

    // Keyboard focus opens the tooltip; Escape must visually remove it even while focus remains on the button.
    await act(async () => { btn!.focus(); });
    expect(document.activeElement).toBe(btn);
    const tipAfterFocus = document.querySelector<HTMLElement>("[data-main-runtime-tooltip]");
    expect(tipAfterFocus).not.toBeNull();
    expect(tipAfterFocus?.getAttribute("role")).toBe("tooltip");
    expect(btn?.getAttribute("aria-describedby")).toBe(tipAfterFocus?.id);

    await act(async () => { btn!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
    expect(document.activeElement).toBe(btn);
    expect(btn?.getAttribute("aria-expanded")).toBe("false");
    expect(btn?.getAttribute("aria-describedby")).toBeNull();
    expect(document.querySelector("[data-main-runtime-tooltip]")).toBeNull();

    // Clicking re-opens the tooltip and clamps it within a 390px viewport when the anchor sits near the right edge.
    const origWidth = window.innerWidth;
    const origOffsetWidth = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetWidth");
    const origOffsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
    Object.defineProperty(window, "innerWidth", { configurable: true, value: 390 });
    Object.defineProperty(HTMLElement.prototype, "offsetWidth", {
      configurable: true,
      get(this: HTMLElement) { return this.hasAttribute("data-main-runtime-tooltip") ? 220 : 0; },
    });
    Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
      configurable: true,
      get(this: HTMLElement) { return this.hasAttribute("data-main-runtime-tooltip") ? 28 : 0; },
    });
    btn!.getBoundingClientRect = () => ({ left: 310, right: 380, top: 12, bottom: 36, width: 70, height: 24, x: 310, y: 12, toJSON() {} });
    try {
      await act(async () => { btn!.click(); });
      expect(btn?.getAttribute("aria-expanded")).toBe("true");
      const tip = document.querySelector<HTMLElement>("[data-main-runtime-tooltip]");
      expect(tip).not.toBeNull();
      const left = parseFloat(tip!.style.left);
      expect(left).toBeGreaterThanOrEqual(8);
      expect(left + 220).toBeLessThanOrEqual(390 - 8);

      await act(async () => { btn!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
      expect(btn?.getAttribute("aria-expanded")).toBe("false");
      expect(document.querySelector("[data-main-runtime-tooltip]")).toBeNull();
    } finally {
      Object.defineProperty(window, "innerWidth", { configurable: true, value: origWidth });
      if (origOffsetWidth) Object.defineProperty(HTMLElement.prototype, "offsetWidth", origOffsetWidth);
      else delete (HTMLElement.prototype as { offsetWidth?: number }).offsetWidth;
      if (origOffsetHeight) Object.defineProperty(HTMLElement.prototype, "offsetHeight", origOffsetHeight);
      else delete (HTMLElement.prototype as { offsetHeight?: number }).offsetHeight;
    }
  });

  it("keeps the tooltip hidden when pointer leaves after Escape while focus stays on the button", async () => {
    hub.answer = () => Promise.resolve({ session_id: "main-1", state: "running" });
    await act(async () => root.render(<MainRuntimeBadge sid="main-1" inline />));
    await act(async () => { await Promise.resolve(); });
    const btn = line() as HTMLButtonElement | null;
    expect(btn).not.toBeNull();

    // Sanity-check that pointerover/pointerout drive hover open/close in jsdom.
    await act(async () => { btn!.dispatchEvent(new MouseEvent("pointerover", { bubbles: true })); });
    expect(document.querySelector("[data-main-runtime-tooltip]")).not.toBeNull();
    await act(async () => { btn!.dispatchEvent(new MouseEvent("pointerout", { bubbles: true, relatedTarget: document.body })); });
    expect(document.querySelector("[data-main-runtime-tooltip]")).toBeNull();

    // Focus the button, hover it, dismiss with Escape, then move the pointer away while focus remains.
    await act(async () => { btn!.focus(); });
    expect(document.activeElement).toBe(btn);
    expect(document.querySelector("[data-main-runtime-tooltip]")).not.toBeNull();

    await act(async () => { btn!.dispatchEvent(new MouseEvent("pointerover", { bubbles: true })); });
    await act(async () => { btn!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
    expect(document.activeElement).toBe(btn);
    expect(document.querySelector("[data-main-runtime-tooltip]")).toBeNull();

    await act(async () => { btn!.dispatchEvent(new MouseEvent("pointerout", { bubbles: true, relatedTarget: document.body })); });
    expect(document.activeElement).toBe(btn);
    expect(document.querySelector("[data-main-runtime-tooltip]")).toBeNull();

    // Hovering again or refocusing can re-open the tooltip normally.
    await act(async () => { btn!.dispatchEvent(new MouseEvent("pointerover", { bubbles: true })); });
    expect(document.querySelector("[data-main-runtime-tooltip]")).not.toBeNull();
  });

  it("recomputes tooltip coordinates when the anchor shifts inside the title row without resize or scroll", async () => {
    hub.answer = () => Promise.resolve({ session_id: "main-1", state: "running" });
    await act(async () => root.render(
      <div data-chat-title-row>
        <h1 data-title>Short</h1>
        <MainRuntimeBadge sid="main-1" inline />
      </div>,
    ));
    await act(async () => { await Promise.resolve(); });
    const row = host.querySelector<HTMLElement>("[data-chat-title-row]");
    const btn = line() as HTMLButtonElement | null;
    expect(row).not.toBeNull();
    expect(btn).not.toBeNull();

    const origWidth = window.innerWidth;
    const origOffsetWidth = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetWidth");
    const origOffsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
    const origResizeObserver = globalThis.ResizeObserver;
    const roCallbacks: ResizeObserverCallback[] = [];
    const observed = new Set<Element>();
    const disconnect = vi.fn();
    class MockResizeObserver {
      constructor(cb: ResizeObserverCallback) { roCallbacks.push(cb); }
      observe(target: Element) { observed.add(target); }
      unobserve(target: Element) { observed.delete(target); }
      disconnect() { disconnect(); }
    }
    let anchorLeft = 80;
    Object.defineProperty(window, "innerWidth", { configurable: true, value: 600 });
    Object.defineProperty(HTMLElement.prototype, "offsetWidth", {
      configurable: true,
      get(this: HTMLElement) { return this.hasAttribute("data-main-runtime-tooltip") ? 140 : 0; },
    });
    Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
      configurable: true,
      get(this: HTMLElement) { return this.hasAttribute("data-main-runtime-tooltip") ? 28 : 0; },
    });
    globalThis.ResizeObserver = MockResizeObserver as unknown as typeof ResizeObserver;
    btn!.getBoundingClientRect = () => ({
      left: anchorLeft,
      right: anchorLeft + 80,
      top: 12,
      bottom: 36,
      width: 80,
      height: 24,
      x: anchorLeft,
      y: 12,
      toJSON() {},
    });

    try {
      await act(async () => { btn!.click(); });
      const tip = document.querySelector<HTMLElement>("[data-main-runtime-tooltip]");
      expect(tip).not.toBeNull();
      expect(parseFloat(tip!.style.left)).toBe(80);
      expect(observed.has(btn!)).toBe(true);
      expect(observed.has(row!)).toBe(true);

      // 1) Title row DOM mutation (e.g., machine pill inserted) shifts the anchor horizontally.
      anchorLeft = 210;
      await act(async () => {
        const pill = document.createElement("span");
        pill.textContent = "example-host";
        row!.append(pill);
        await Promise.resolve();
      });
      expect(parseFloat(tip!.style.left)).toBe(210);

      // 2) Anchor / title-row ResizeObserver callback shifts the anchor again without window resize/scroll.
      anchorLeft = 320;
      await act(async () => {
        for (const cb of roCallbacks) cb([], {} as ResizeObserver);
      });
      expect(parseFloat(tip!.style.left)).toBe(320);

      await act(async () => { btn!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
      expect(disconnect).toHaveBeenCalledOnce();
    } finally {
      globalThis.ResizeObserver = origResizeObserver;
      Object.defineProperty(window, "innerWidth", { configurable: true, value: origWidth });
      if (origOffsetWidth) Object.defineProperty(HTMLElement.prototype, "offsetWidth", origOffsetWidth);
      else delete (HTMLElement.prototype as { offsetWidth?: number }).offsetWidth;
      if (origOffsetHeight) Object.defineProperty(HTMLElement.prototype, "offsetHeight", origOffsetHeight);
      else delete (HTMLElement.prototype as { offsetHeight?: number }).offsetHeight;
    }
  });
});
