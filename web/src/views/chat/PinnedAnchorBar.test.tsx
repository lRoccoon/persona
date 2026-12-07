// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { getMessagePins, pinMessage, resetMessagePinsForTests } from "../../lib/message-pins";
import PinnedAnchorBar, { type ReturnPosition } from "./PinnedAnchorBar";
import { PinnedAnchorSlot } from "./PinnedAnchorSlot";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

function makeScroller(scrollTop: number, clientHeight = 400, scrollHeight = 2000) {
  const scroller = document.createElement("div");
  Object.defineProperty(scroller, "clientHeight", { value: clientHeight, configurable: true });
  Object.defineProperty(scroller, "scrollHeight", { value: scrollHeight, configurable: true });
  scroller.scrollTop = scrollTop;
  scroller.getBoundingClientRect = () =>
    ({ top: 0, bottom: clientHeight, left: 0, right: 600, width: 600, height: clientHeight, x: 0, y: 0, toJSON: () => ({}) }) as DOMRect;
  const content = document.createElement("div");
  content.dataset.chatContent = "";
  scroller.append(content);
  return { scroller, content };
}

function appendMessage(content: HTMLElement, lineId: string, itemId: string, top: number, bottom: number) {
  const line = document.createElement("div");
  line.dataset.line = lineId;
  const msg = document.createElement("div");
  msg.dataset.answer = "true";
  msg.dataset.items = itemId;
  msg.getBoundingClientRect = () =>
    ({ top, bottom, left: 0, right: 500, width: 500, height: bottom - top, x: 0, y: top, toJSON: () => ({}) }) as DOMRect;
  line.append(msg);
  content.append(line);
  return msg;
}

beforeEach(async () => {
  await initI18n("en");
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

describe("PinnedAnchorBar", () => {
  it("stays hidden while the active pinned message is in view and appears once scrolled away", () => {
    const { scroller, content } = makeScroller(0);
    const msg = appendMessage(content, "seg:u1#0", "a1#0", 40, 200);
    pinMessage({ mid: "m", sid: "s", id: "a1#0", lineId: "seg:u1#0", role: "assistant" }, "Structured learning roadmap");

    act(() => {
      root.render(
        <PinnedAnchorBar
          mid="m"
          sid="s"
          pins={getMessagePins("m", "s")}
          scroller={scroller}
          onJumpToPin={() => {}}
          onReturnToEnd={() => {}}
          onReturnToPosition={() => {}}
        />,
      );
    });
    expect(host.querySelector("[data-pinned-anchor-bar]")).toBeNull();

    // Scroll message above viewport.
    msg.getBoundingClientRect = () =>
      ({ top: -400, bottom: -200, left: 0, right: 500, width: 500, height: 200, x: 0, y: -400, toJSON: () => ({}) }) as DOMRect;
    scroller.scrollTop = 1200;
    act(() => {
      scroller.dispatchEvent(new Event("scroll"));
    });

    const bar = host.querySelector("[data-pinned-anchor-bar]");
    expect(bar).not.toBeNull();
    expect(host.querySelector("[data-pinned-anchor-excerpt]")?.textContent).toBe("Structured learning roadmap");
    expect(host.querySelector("[data-pinned-anchor-jump]")).not.toBeNull();
    expect(host.querySelector("[data-pinned-anchor-return]")).toBeNull();
  });

  it("records prior reading position on jump and offers one-click round-trip return", () => {
    const { scroller, content } = makeScroller(1600, 400, 2000); // at bottom (gap = 0)
    const msg = appendMessage(content, "seg:u1#0", "a1#0", -600, -400);
    appendMessage(content, "seg:u5#0", "a5#0", 80, 260);
    pinMessage({ mid: "m", sid: "s", id: "a1#0", lineId: "seg:u1#0", role: "assistant" }, "Key architecture spec");

    const onJumpToPin = vi.fn(() => {
      // Simulate landing on pinned message (now in view at top of scroller).
      scroller.scrollTop = 100;
      msg.getBoundingClientRect = () =>
        ({ top: 16, bottom: 216, left: 0, right: 500, width: 500, height: 200, x: 0, y: 16, toJSON: () => ({}) }) as DOMRect;
      scroller.dispatchEvent(new Event("scroll"));
    });
    const onReturnToEnd = vi.fn();
    const onReturnToPosition = vi.fn();

    act(() => {
      root.render(
        <PinnedAnchorBar
          mid="m"
          sid="s"
          pins={getMessagePins("m", "s")}
          scroller={scroller}
          onJumpToPin={onJumpToPin}
          onReturnToEnd={onReturnToEnd}
          onReturnToPosition={onReturnToPosition}
        />,
      );
    });

    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-jump]")!.click();
    });
    expect(onJumpToPin).toHaveBeenCalledTimes(1);
    // Bar stays visible with Return button even though the pinned message is now in view.
    expect(host.querySelector("[data-pinned-anchor-bar]")).not.toBeNull();
    expect(host.querySelector("[data-pinned-anchor-return]")).not.toBeNull();

    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-return]")!.click();
    });
    expect(onReturnToEnd).toHaveBeenCalledTimes(1);
    expect(onReturnToPosition).not.toHaveBeenCalled();
    expect(host.querySelector("[data-pinned-anchor-return]")).toBeNull();
  });

  it("restores mid-chat scroll offset on return and clears return point after sending a follow-up", () => {
    const { scroller, content } = makeScroller(900, 400, 2000); // mid-chat (gap = 700 > 120)
    appendMessage(content, "seg:u1#0", "a1#0", -600, -400);
    appendMessage(content, "seg:u3#0", "a3#0", 24, 240);
    pinMessage({ mid: "m", sid: "s", id: "a1#0", lineId: "seg:u1#0", role: "assistant" }, "Middle return test");

    const returned: ReturnPosition[] = [];
    const renderBar = (sendEpoch = 0) =>
      act(() => {
        root.render(
          <PinnedAnchorBar
            mid="m"
            sid="s"
            pins={getMessagePins("m", "s")}
            scroller={scroller}
            onJumpToPin={() => {}}
            onReturnToEnd={() => {}}
            onReturnToPosition={(pt) => returned.push(pt)}
            sendEpoch={sendEpoch}
          />,
        );
      });

    renderBar(0);
    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-jump]")!.click();
    });
    expect(host.querySelector("[data-pinned-anchor-return]")).not.toBeNull();

    // Sending a follow-up clears the temporary return point automatically.
    renderBar(1);
    expect(host.querySelector("[data-pinned-anchor-return]")).toBeNull();

    // Jump again and click Return: restores saved mid-chat position.
    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-jump]")!.click();
    });
    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-return]")!.click();
    });
    expect(returned).toHaveLength(1);
    expect(returned[0]).toMatchObject({ atEnd: false, scrollTop: 900, line: "seg:u3#0" });
  });

  it("switches among multiple pins, supports extraActions slot, and unpins cleanly", () => {
    const { scroller, content } = makeScroller(1500);
    appendMessage(content, "seg:u1#0", "a1#0", -900, -700);
    appendMessage(content, "seg:u2#0", "a2#0", -500, -300);
    pinMessage({ mid: "m", sid: "s", id: "a1#0", lineId: "seg:u1#0", role: "assistant" }, "First pinned item", 10);
    pinMessage({ mid: "m", sid: "s", id: "a2#0", lineId: "seg:u2#0", role: "assistant" }, "Second pinned item", 20);

    const jumped: string[] = [];
    const renderSlot = () =>
      act(() => {
        root.render(
          <PinnedAnchorBar
            mid="m"
            sid="s"
            pins={getMessagePins("m", "s")}
            scroller={scroller}
            onJumpToPin={(pin) => { jumped.push(pin.id); }}
            onReturnToEnd={() => {}}
            onReturnToPosition={() => {}}
            extraActions={(pin) => <button type="button" data-side-reader={pin.id}>Side</button>}
          />,
        );
      });
    renderSlot();

    // Newest pin (2/2) is active by default.
    expect(host.querySelector("[data-pinned-anchor-excerpt]")?.textContent).toBe("Second pinned item");
    expect(host.querySelector("[data-pinned-anchor-switcher]")?.textContent).toContain("2/2");
    expect(host.querySelector('[data-side-reader="a2#0"]')).not.toBeNull();

    // Open switcher menu and pick the first pin.
    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-switcher]")!.click();
    });
    const menuItems = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')];
    expect(menuItems).toHaveLength(2);
    act(() => {
      menuItems[0]!.click();
    });
    expect(host.querySelector("[data-pinned-anchor-excerpt]")?.textContent).toBe("First pinned item");
    expect(jumped).toEqual(["a1#0"]);

    // Unpin active item removes it from store.
    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-unpin]")!.click();
    });
    expect(getMessagePins("m", "s").map((p) => p.id)).toEqual(["a2#0"]);
  });

  it("keeps PinnedAnchorBar unmounted inside PinnedAnchorSlot when there are zero pins", () => {
    const { scroller } = makeScroller(500);
    act(() => {
      root.render(
        <PinnedAnchorSlot
          mid="m"
          sid="s"
          scroller={scroller}
          onJumpToPin={() => {}}
          onReturnToEnd={() => {}}
          onReturnToPosition={() => {}}
        />,
      );
    });
    expect(host.innerHTML).toBe("");
  });
});
