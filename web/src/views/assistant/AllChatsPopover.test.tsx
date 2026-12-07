// @vitest-environment jsdom
// The panel of every Persona chat beside the sidebar (Persona chats › All Persona chats): it grows out from beside the
// row that opens it, takes the keys on its first open, and closes on Escape through the shared stack with the focus
// back on that row. Where exits do not play (no Web Animations, reduced motion), it goes at once.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Session } from "../../lib/types";
import { AllChatsPopover } from "./AllChatsPopover";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let side: HTMLDivElement;
let row: HTMLButtonElement;

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  // jsdom lays nothing out: a sidebar 260 px wide, its "All Persona chats" row at 300–332
  side = document.createElement("div");
  side.setAttribute("data-sidebar-root", "");
  row = document.createElement("button");
  side.appendChild(row);
  document.body.appendChild(side);
  side.getBoundingClientRect = () => DOMRect.fromRect({ x: 0, y: 0, width: 260, height: 800 });
  row.getBoundingClientRect = () => DOMRect.fromRect({ x: 8, y: 300, width: 244, height: 32 });
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  side.remove();
});

const panel = () => document.querySelector<HTMLElement>("[data-all-chats]");

function draw(open: boolean, onClose = vi.fn(), chats: Session[] = []) {
  act(() => root.render(<AllChatsPopover open={open} onClose={onClose} anchor={open ? row : null} chats={chats} activeKey="" routeOf={() => ({ name: "history" })} />));
  return onClose;
}

/** A conversation as the hub lists it, with only what a row reads. The times are set apart on purpose: the panel lists
 *  them newest first, and equal times would leave the rows in whatever order the clock happened to give them. */
function chat(id: string, title: string, extra: Partial<Session> = {}): Session {
  return { machine_id: "m1", session_id: id, title, assistant: true, updated_at: "2026-12-01T10:00:00Z", ...extra } as Session;
}

describe("All Persona chats beside the sidebar", () => {
  it("grows out from beside its row, on a curve that does not overshoot", () => {
    draw(true);
    // 560 px tall in jsdom's 768: its top is 200, so the row's middle (316) is 116 px down its left edge
    expect(panel()?.style.transformOrigin).toMatch(/^0(px)? 116px$/);
    expect(panel()?.style.animation).toContain("pop-in");
    expect(panel()?.style.animation).toContain("--ease-out-strong");
  });

  it("takes the keys on its first open", () => {
    draw(true);
    expect(document.activeElement).toBe(panel()?.querySelector("input"));
  });

  it("closes on Escape through the shared stack and hands the focus back to its row", () => {
    const onClose = draw(true);
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(document.activeElement).toBe(row);
  });

  it("carries each row's state and what opened it, as the sidebar row beside it does (#25035)", () => {
    draw(true, vi.fn(), [
      chat("a", "群里的需求", { origin: "lark_agent", updated_at: "2026-12-01T10:03:00Z" }),
      chat("b", "晨间简报", { origin: "task", state: "unread", updated_at: "2026-12-01T10:02:00Z" }),
      chat("c", "给物业的报修邮件", { origin: "user", updated_at: "2026-12-01T10:01:00Z" }),
    ]);
    const rows = panel()!.querySelectorAll<HTMLElement>('[role="option"]');
    expect(rows).toHaveLength(3);
    // a state mark on every row, the grey dot where nothing is happening
    expect([...rows].map((r) => r.querySelector(".status-mark")?.getAttribute("data-state"))).toEqual(["idle", "unread", "idle"]);
    // the origin mark on the ones Persona opened by itself, none on the user's own
    expect([...rows].map((r) => r.querySelector("[data-origin-mark]")?.getAttribute("data-origin-mark"))).toEqual(["lark_agent", "task", undefined]);
  });

  it("goes at once where exits do not play", () => {
    draw(true);
    draw(false);
    expect(panel()).toBeNull();
  });

  it("goes back toward its row where exits play, out of reach while it goes, then leaves the page", async () => {
    // jsdom has no Element.animate: one that finishes when the test says so (as overlay-exit.test.tsx does)
    let finish!: () => void;
    const animate = vi.fn((keyframes: Keyframe[], options: KeyframeAnimationOptions) => {
      void keyframes;
      void options;
      return { finished: new Promise<void>((res) => (finish = res)), cancel() {} } as unknown as Animation;
    });
    (Element.prototype as { animate?: unknown }).animate = animate;
    vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
    try {
      draw(true);
      draw(false);
      expect(panel()).not.toBeNull();
      expect(panel()?.hasAttribute("inert")).toBe(true);
      expect(panel()?.style.animation).toBe("");
      expect(animate).toHaveBeenCalledTimes(1);
      expect(animate.mock.calls[0][1]).toMatchObject({ duration: 140 });
      expect(animate.mock.calls[0][0].at(-1)).toMatchObject({ opacity: 0 });
      await act(async () => {
        finish();
        await Promise.resolve();
      });
      expect(panel()).toBeNull();
    } finally {
      delete (Element.prototype as { animate?: unknown }).animate;
      vi.unstubAllGlobals();
    }
  });
});
