// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  getMessagePins,
  isMessagePinned,
  makePinExcerpt,
  MAX_PINS_PER_CHAT,
  MESSAGE_PINS_STORAGE_KEY,
  PIN_EXCERPT_MAX,
  PIN_TEXT_MAX,
  pinMessage,
  resetMessagePinsForTests,
  toggleMessagePin,
  unpinMessage,
  updatePinnedMessageText,
  useIsMessagePinned,
  useMessagePins,
} from "./message-pins";
import { overlayPinnedTicks, type NavRailTick } from "./nav-rail";
import { chatLines } from "./turns";
import type { Item } from "./types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  resetMessagePinsForTests();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetMessagePinsForTests();
  vi.restoreAllMocks();
});

describe("message-pins store", () => {
  it("persists pins per mid/sid, deduplicates updates, and enforces max 3 pins per chat", () => {
    const r1 = pinMessage({ mid: "m1", sid: "s1", id: "a1#0", lineId: "seg:u1#0", role: "assistant", ts: "2026-12-07T10:00:00Z" }, "# Architecture\n\nDetailed breakdown.", 100);
    expect(r1.ok).toBe(true);
    expect(getMessagePins("m1", "s1")).toHaveLength(1);
    expect(getMessagePins("m1", "s1")[0]?.excerpt).toBe("Architecture Detailed breakdown.");
    expect(getMessagePins("m1", "s2")).toHaveLength(0);

    // Updating an existing pin replaces in place without consuming another slot.
    const dup = pinMessage({ mid: "m1", sid: "s1", id: "a1#0", role: "assistant" }, "Updated summary text", 200);
    expect(dup).toMatchObject({ ok: true, replaced: true });
    expect(getMessagePins("m1", "s1")).toHaveLength(1);
    expect(getMessagePins("m1", "s1")[0]).toMatchObject({
      id: "a1#0",
      lineId: "seg:u1#0",
      excerpt: "Updated summary text",
      pinnedAt: 100,
    });

    expect(pinMessage({ mid: "m1", sid: "s1", id: "u2#0", role: "user" }, "User prompt 2", 300).ok).toBe(true);
    expect(pinMessage({ mid: "m1", sid: "s1", id: "a3#0", role: "assistant" }, "Third pin", 400).ok).toBe(true);
    expect(getMessagePins("m1", "s1")).toHaveLength(MAX_PINS_PER_CHAT);

    // 4th pin is rejected with explicit limit result and leaves the 3 existing pins untouched.
    const fourth = pinMessage({ mid: "m1", sid: "s1", id: "a4#0", role: "assistant" }, "Fourth pin", 500);
    expect(fourth).toEqual({ ok: false, reason: "limit", max: MAX_PINS_PER_CHAT });
    expect(getMessagePins("m1", "s1").map((p) => p.id)).toEqual(["a1#0", "u2#0", "a3#0"]);

    // Another conversation still has its own independent 3-pin budget.
    expect(pinMessage({ mid: "m1", sid: "s2", id: "b1#0", role: "assistant" }, "Other chat pin", 600).ok).toBe(true);
    expect(getMessagePins("m1", "s2")).toHaveLength(1);

    // Toggle unpins and frees a slot.
    const unpinned = toggleMessagePin({ mid: "m1", sid: "s1", id: "u2#0", role: "user" }, "User prompt 2");
    expect(unpinned.action).toBe("unpinned");
    expect(isMessagePinned("m1", "s1", "u2#0")).toBe(false);
    expect(pinMessage({ mid: "m1", sid: "s1", id: "a4#0", role: "assistant" }, "Fourth pin now fits", 700).ok).toBe(true);
    expect(getMessagePins("m1", "s1").map((p) => p.id)).toEqual(["a1#0", "a3#0", "a4#0"]);
  });

  it("refreshes stored text via updatePinnedMessageText and ignores unpinned ids", () => {
    pinMessage({ mid: "m1", sid: "s1", id: "a1#0", role: "assistant" }, "Short prefix");
    updatePinnedMessageText("m1", "s1", "a1#0", "Full loaded markdown **details** with [link](https://example.com).");
    expect(getMessagePins("m1", "s1")[0]?.excerpt).toBe("Full loaded markdown details with link.");
    expect(getMessagePins("m1", "s1")[0]?.text).toContain("**details**");

    // Ignored for non-pinned id
    updatePinnedMessageText("m1", "s1", "missing#0", "Ignored");
    expect(getMessagePins("m1", "s1")).toHaveLength(1);
  });

  it("truncates excerpts cleanly and caps stored text length", () => {
    const emoji = "🧭";
    const longLine = `${emoji.repeat(100)}`;
    const excerpt = makePinExcerpt(longLine);
    expect(excerpt.length).toBeLessThanOrEqual(PIN_EXCERPT_MAX);
    expect(excerpt.endsWith("…")).toBe(true);
    // Must not end with an unpaired surrogate before ellipsis.
    const beforeEllipsis = excerpt.charCodeAt(excerpt.length - 2);
    expect(beforeEllipsis < 0xd800 || beforeEllipsis > 0xdbff).toBe(true);

    const huge = "x".repeat(PIN_TEXT_MAX + 5000);
    const res = pinMessage({ mid: "m1", sid: "s1", id: "huge#0", role: "assistant" }, huge);
    expect(res.ok).toBe(true);
    expect(getMessagePins("m1", "s1")[0]?.text.length).toBe(PIN_TEXT_MAX);
  });

  it("survives corrupt localStorage data and QuotaExceededError gracefully", () => {
    localStorage.setItem(MESSAGE_PINS_STORAGE_KEY, "{not-valid-json");
    window.dispatchEvent(new StorageEvent("storage", { key: MESSAGE_PINS_STORAGE_KEY }));
    expect(getMessagePins("m1", "s1")).toEqual([]);

    localStorage.setItem(
      MESSAGE_PINS_STORAGE_KEY,
      JSON.stringify({
        "m1/s1": [
          null,
          { id: "", role: "assistant", text: "bad" },
          { id: "bad-role", role: "system", text: "bad" },
          { id: "good#0", role: "assistant", excerpt: "Valid", text: "Valid", pinnedAt: 10 },
        ],
      }),
    );
    window.dispatchEvent(new StorageEvent("storage", { key: MESSAGE_PINS_STORAGE_KEY }));
    expect(getMessagePins("m1", "s1").map((p) => p.id)).toEqual(["good#0"]);

    // Simulate storage quota failure on setItem: store still updates in memory without throwing.
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("QuotaExceededError", "QuotaExceededError");
    });
    expect(() => pinMessage({ mid: "m1", sid: "s1", id: "mem#0", role: "user" }, "Kept in memory")).not.toThrow();
    expect(isMessagePinned("m1", "s1", "mem#0")).toBe(true);
  });

  it("updates React subscribers reactively via useMessagePins and useIsMessagePinned", () => {
    function Probe() {
      const pins = useMessagePins("m1", "s1");
      const hasFirst = useIsMessagePinned("m1", "s1", "a1#0");
      return <div data-count={pins.length} data-has-first={String(hasFirst)} />;
    }

    act(() => root.render(<Probe />));
    const el = () => host.firstElementChild as HTMLElement;
    expect(el().dataset.count).toBe("0");
    expect(el().dataset.hasFirst).toBe("false");

    act(() => {
      pinMessage({ mid: "m1", sid: "s1", id: "a1#0", role: "assistant" }, "Hello pin");
    });
    expect(el().dataset.count).toBe("1");
    expect(el().dataset.hasFirst).toBe("true");

    act(() => {
      unpinMessage("m1", "s1", "a1#0");
    });
    expect(el().dataset.count).toBe("0");
    expect(el().dataset.hasFirst).toBe("false");
  });
});

describe("overlayPinnedTicks", () => {
  it("maps assistant and user pins onto their owning ticks and prefers newest pin in a turn", () => {
    const items: Item[] = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "First question" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "First answer with plan" },
      { id: "u2#0", seq: 3, role: "user", kind: "text", text: "Second question" },
      { id: "a2#0", seq: 4, role: "assistant", kind: "text", text: "Second answer" },
    ];
    const lines = chatLines(items);
    const ticks: NavRailTick[] = [
      { id: "seg:u1#0", lineId: lines[0]!.id, seq: 1, ordinal: 1, preview: "First question", answerExcerpt: "First answer with plan" },
      { id: "seg:u2#0", lineId: lines[1]!.id, seq: 3, ordinal: 2, preview: "Second question", answerExcerpt: "Second answer" },
    ];

    // No pins: returns the exact same array reference.
    expect(overlayPinnedTicks(ticks, [], lines)).toBe(ticks);

    pinMessage({ mid: "m1", sid: "s1", id: "u1#0", role: "user" }, "First question", 10);
    pinMessage({ mid: "m1", sid: "s1", id: "a1#0", role: "assistant" }, "First answer with plan", 20);
    const pins = getMessagePins("m1", "s1");

    const overlaid = overlayPinnedTicks(ticks, pins, lines);
    expect(overlaid[0]?.pin).toEqual({
      id: "a1#0",
      role: "assistant",
      excerpt: "First answer with plan",
      count: 2,
    });
    expect(overlaid[1]?.pin).toBeUndefined();
  });
});
