// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { NavRailTick } from "../../lib/nav-rail";
import { buildNavRailSlots } from "../../lib/nav-rail-highlights";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({
    matches: true,
    addEventListener() {},
    removeEventListener() {},
  });
  g.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  };
});

const { NavRail } = await import("./NavRail");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const scrollerWith = (width: number, height: number, contentWidth = Math.min(width, 500)) => {
  const el = document.createElement("div");
  Object.defineProperty(el, "clientWidth", { value: width, configurable: true });
  Object.defineProperty(el, "clientHeight", { value: height, configurable: true });
  const content = el.appendChild(document.createElement("div"));
  content.dataset.chatContent = "";
  Object.defineProperty(content, "clientWidth", { value: contentWidth, configurable: true });
  return el;
};

const settle = async () => {
  for (let i = 0; i < 3; i++) await act(async () => { await new Promise((r) => setTimeout(r, 20)); });
};

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

const ticksWithPins: NavRailTick[] = [
  { id: "seg:1", seq: 1, ordinal: 1, preview: "First question", answerExcerpt: "First reply" },
  {
    id: "seg:2",
    seq: 3,
    ordinal: 2,
    preview: "Explain architecture",
    answerExcerpt: "Full architecture breakdown",
    pin: { id: "a2#0", role: "assistant", excerpt: "Step-by-step architecture guide", count: 1 },
  },
  {
    id: "seg:3",
    seq: 5,
    ordinal: 3,
    preview: "Approval check",
    answerExcerpt: "Waiting for confirmation",
    marks: ["needs_you", "starred"],
    pin: { id: "a3#0", role: "assistant", excerpt: "Deployment checklist", count: 2 },
  },
  { id: "seg:4", seq: 7, ordinal: 4, preview: "Follow-up question", answerExcerpt: "Follow-up reply" },
];

describe("NavRail always-on pin highlights", () => {
  it("renders pin-highlighted ticks and pinned excerpt preview even when highlights Labs is off", async () => {
    const jumped: string[] = [];
    act(() => {
      root.render(
        <NavRail
          ticks={ticksWithPins}
          total={4}
          scroller={scrollerWith(1000, 600)}
          onJump={(id) => { jumped.push(id); }}
          reset="pins-off"
          highlights={false}
        />,
      );
    });
    await settle();

    expect(host.querySelector("[data-nav-highlights]")).toBeNull();
    const pinnedButtons = [...host.querySelectorAll<HTMLButtonElement>('[data-nav-pinned="true"]')];
    expect(pinnedButtons).toHaveLength(2);
    expect(host.querySelectorAll("[data-nav-pin-mark]")).toHaveLength(2);

    // Hovering pinned tick shows the pinned anchor badge and excerpt in preview card.
    act(() => {
      pinnedButtons[0]!.dispatchEvent(new MouseEvent("mouseover", { bubbles: true }));
    });
    expect(host.querySelector("[data-nav-preview-pin-badge]")?.textContent).toBe(t("chat-navrail.pinned_anchor"));
    expect(host.querySelector("[data-nav-preview-pin-excerpt]")?.textContent).toBe("Step-by-step architecture guide");

    // Hovering a turn with 2 pinned messages shows the plural count badge.
    act(() => {
      pinnedButtons[1]!.dispatchEvent(new MouseEvent("mouseover", { bubbles: true }));
    });
    expect(host.querySelector("[data-nav-preview-pin-badge]")?.textContent).toBe(t("chat-navrail.pinned_anchor_count", { count: 2 }));
    expect(host.querySelector("[data-nav-preview-pin-excerpt]")?.textContent).toBe("Deployment checklist");

    // Clicking jumps accurately to the tick.
    act(() => {
      pinnedButtons[0]!.click();
    });
    expect(jumped).toEqual(["seg:2"]);
  });

  it("coexists cleanly with needs_you / starred highlights when timeline_highlights is enabled", async () => {
    act(() => {
      root.render(
        <NavRail
          ticks={ticksWithPins}
          total={4}
          scroller={scrollerWith(1000, 600)}
          onJump={() => {}}
          reset="pins-on"
          highlights
        />,
      );
    });
    await settle();

    // Pin-only turn gets pin mark; needs_you + starred + pin turn keeps its primary diamond shape AND shows pin overlay dot.
    expect(host.querySelectorAll('[data-nav-pinned="true"]')).toHaveLength(2);
    expect(host.querySelectorAll("[data-nav-pin-mark]")).toHaveLength(1);
    expect(host.querySelectorAll("[data-nav-pin-overlay]")).toHaveLength(1);
    expect(host.querySelector('[data-nav-shape="diamond"]')).not.toBeNull();
    expect(host.querySelector("[data-nav-star-overlay]")).not.toBeNull();
  });

  it("never collapses a pinned turn into an ordinary bucket under >120 turn compression", () => {
    const many: NavRailTick[] = Array.from({ length: 150 }, (_, i) => ({
      id: `seg:${i + 1}`,
      seq: i + 1,
      ordinal: i + 1,
      preview: `Turn ${i + 1}`,
      ...(i === 40 ? { pin: { id: "a41#0", role: "assistant" as const, excerpt: "Pinned anchor in long chat", count: 1 } } : {}),
    }));
    const result = buildNavRailSlots(many, 400, "seg:150");
    expect(result.compressed).toBe(true);
    expect(result.slots.some((slot) => slot.kind === "tick" && slot.tick.id === "seg:41")).toBe(true);
  });
});
