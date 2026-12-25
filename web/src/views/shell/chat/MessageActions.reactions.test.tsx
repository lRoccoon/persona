// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { ChatActionsContext, type ChatActions } from "../../chat/chat-actions";
import { MessageActions } from "./MessageActions";

const reactionState = vi.hoisted(() => ({
  view: { owner: undefined as string | undefined, assistant: undefined as string | undefined, canWrite: true, pending: false },
  choose: vi.fn(),
}));

vi.mock("../../../lib/ui-placements-client", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../../lib/ui-placements-client")>();
  const wire = await import("../../../lib/ui-placements-wire");
  return {
    ...real,
    usePublicUIPlacements: (): import("../../../lib/ui-placements-client").PublicPlacements => ({
      layout: {
        owner: { kind: "hub_public", hub_scope: "test", manager_id: wire.uIPlacementManagerID("owner") },
        revision: wire.uIPlacementRevision("one"),
        baseline: [],
        overrides: [],
      },
      recommendation: { digest: "test", baseline: [] },
      effective: (["web:regular", "web:compact"] as const).map((scope) => ({
        scope: wire.uIPlacementScope(scope),
        region_id: wire.uIPlacementRegionID("core/message.footer"),
        entries: [
          { id: wire.uIPlacementID("core/message.copy"), visibility: "more", binding: { hosts: ["web"] } },
          { id: wire.uIPlacementID("core/message.react"), visibility: "more", binding: { hosts: ["web"] } },
        ],
      })),
    }),
  };
});

vi.mock("../../../lib/message-reactions", () => ({
  useReactions: () => reactionState,
  useReactionCanWrite: (
    source: { mid: string; sid: string; item: string; fingerprint?: string } | undefined,
    _history: string | undefined,
    _manager: string | undefined,
    enabled: boolean,
  ) => Boolean(enabled && source && reactionState.view.canWrite),
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const settle = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await vi.dynamicImportSettled();
      await new Promise((r) => setTimeout(r, 10));
    });
  }
};

function makeChat(overrides: Partial<ChatActions> = {}): ChatActions {
  return {
    draftKey: "m/s",
    title: "Assistant",
    canCompose: true,
    assistant: true,
    speaker: "Persona",
    source: { mid: "m", sid: "s" },
    images: () => [],
    ...overrides,
  };
}

beforeEach(async () => {
  await initI18n("en");
  reactionState.view = { owner: undefined, assistant: undefined, canWrite: true, pending: false };
  reactionState.choose.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.querySelectorAll("[data-menu]").forEach((el) => el.remove());
  vi.restoreAllMocks();
});

async function openContextMenu(chat: ChatActions) {
  act(() => {
    root.render(
      <ChatActionsContext.Provider value={chat}>
        <MessageActions
          text="Hello from Persona"
          itemId="a1#0"
          starSource={{ mid: "m", sid: "s", item: "a1#0" }}
        >
          <div data-body="true">Hello from Persona</div>
        </MessageActions>
      </ChatActionsContext.Provider>,
    );
  });
  await settle();
  const body = host.querySelector<HTMLElement>("[data-body]")!;
  await act(async () => {
    body.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 80, clientY: 80 }));
  });
  await settle();
  return document.body.querySelector<HTMLElement>('[role="menu"]')!;
}

describe("MessageActions reaction menu slot", () => {
  it("omits the reaction slot and keeps narrow menu width in guest/read-only chats", async () => {
    const panel = await openContextMenu(makeChat({ canCompose: false }));
    expect(panel).not.toBeNull();
    expect(panel.querySelector("[data-menu-search]")).toBeNull();
    expect(panel.querySelector("[data-menu-top-slot]")).toBeNull();
    expect(panel.style.width).toBe("168px");
    expect(document.activeElement).toBe(panel);
  });

  it("omits the reaction slot and keeps narrow width when the server denies reaction write", async () => {
    reactionState.view.canWrite = false;
    const panel = await openContextMenu(makeChat({ canCompose: true }));
    expect(panel).not.toBeNull();
    expect(panel.querySelector("[data-menu-search]")).toBeNull();
    expect(panel.querySelector("[data-menu-top-slot]")).toBeNull();
    expect(panel.style.width).toBe("168px");
    expect(document.activeElement).toBe(panel);
  });

  it("renders the reaction picker in topSlot without suppressing Menu keyboard autofocus", async () => {
    const panel = await openContextMenu(makeChat({ canCompose: true }));
    expect(panel).not.toBeNull();
    expect(panel.querySelector("[data-menu-search]")).toBeNull();
    expect(panel.querySelector("[data-menu-top-slot] form")).not.toBeNull();
    expect(panel.style.width).toBe("328px");
    expect(document.activeElement).toBe(panel);

    await act(async () => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
    });
    expect(panel.getAttribute("aria-activedescendant")).toBeTruthy();
  });

  it("reclaims DOM focus from topSlot on ArrowDown so Enter/Space never mis-submit a reaction", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
    const panel = await openContextMenu(makeChat({ canCompose: true }));
    await act(async () => {
      panel.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
    });
    expect(panel.getAttribute("aria-activedescendant")).toBeTruthy();

    const firstReaction = panel.querySelector<HTMLButtonElement>('[data-menu-top-slot] button[type="submit"]')!;
    await act(async () => {
      firstReaction.focus();
    });
    expect(document.activeElement).toBe(firstReaction);
    expect(panel.getAttribute("aria-activedescendant")).toBeNull();

    await act(async () => {
      firstReaction.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
    });
    expect(document.activeElement).toBe(panel);
    expect(panel.getAttribute("aria-activedescendant")).toBeTruthy();

    // Space after moving back to the menu panel must not activate the reaction button.
    await act(async () => {
      panel.dispatchEvent(new KeyboardEvent("keydown", { key: " ", bubbles: true }));
    });
    expect(reactionState.choose).not.toHaveBeenCalled();

    // Enter executes the highlighted menu item (Copy) and closes the menu instead of reacting.
    await act(async () => {
      panel.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await settle();
    expect(reactionState.choose).not.toHaveBeenCalled();
    expect(writeText).toHaveBeenCalledWith("Hello from Persona");
    expect(document.body.querySelector('[role="menu"]')).toBeNull();
  });

  it("allows topSlot click/submit and Escape dismissal cleanly", async () => {
    const panel = await openContextMenu(makeChat({ canCompose: true }));
    const firstReaction = panel.querySelector<HTMLButtonElement>('[data-menu-top-slot] button[type="submit"]')!;
    await act(async () => {
      firstReaction.focus();
      firstReaction.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await settle();
    expect(document.body.querySelector('[role="menu"]')).toBeNull();
    expect(reactionState.choose).not.toHaveBeenCalled();

    const reopened = await openContextMenu(makeChat({ canCompose: true }));
    const thumb = reopened.querySelector<HTMLButtonElement>('[data-menu-top-slot] button[type="submit"]')!;
    await act(async () => {
      thumb.click();
    });
    await settle();
    expect(reactionState.choose).toHaveBeenCalledWith(thumb.value, expect.any(Function));
    expect(document.body.querySelector('[role="menu"]')).toBeNull();
  });

  it("transfers focus into expanded reaction buttons and repositions the menu when topSlot grows", async () => {
    const observed: Array<{ cb: ResizeObserverCallback; el: Element }> = [];
    const origRO = globalThis.ResizeObserver;
    class FakeResizeObserver {
      private cb: ResizeObserverCallback;
      constructor(cb: ResizeObserverCallback) { this.cb = cb; }
      observe(el: Element) { observed.push({ cb: this.cb, el }); }
      unobserve() {}
      disconnect() {}
    }
    vi.stubGlobal("ResizeObserver", FakeResizeObserver);

    let panelHeight = 140;
    const origOffsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
    Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
      configurable: true,
      get() {
        return (this as HTMLElement).getAttribute?.("role") === "menu" ? panelHeight : 32;
      },
    });

    try {
      act(() => {
        root.render(
          <ChatActionsContext.Provider value={makeChat({ canCompose: true })}>
            <MessageActions
              side
              text="Hello from Persona"
              itemId="a1#0"
              starSource={{ mid: "m", sid: "s", item: "a1#0" }}
            >
              <div data-body="true">Hello from Persona</div>
            </MessageActions>
          </ChatActionsContext.Provider>,
        );
      });
      await settle();

      const moreBtn = host.querySelector<HTMLButtonElement>('button[aria-haspopup="menu"]')!;
      vi.spyOn(moreBtn, "getBoundingClientRect").mockReturnValue(new DOMRect(120, 420, 28, 28));
      await act(async () => {
        moreBtn.click();
      });
      await settle();

      const panel = document.body.querySelector<HTMLElement>('[role="menu"]')!;
      expect(panel).not.toBeNull();
      const topBefore = parseFloat(panel.style.top);
      const topSlot = panel.querySelector("[data-menu-top-slot]")!;
      const observerEntry = observed.find((o) => o.el === topSlot);
      expect(observerEntry).toBeDefined();

      const expandBtn = panel.querySelector<HTMLButtonElement>('[data-menu-top-slot] button[type="button"]')!;
      await act(async () => {
        expandBtn.focus();
        expandBtn.click();
      });
      // Focus moves to the first newly revealed reaction button instead of falling to document.body.
      expect(document.activeElement).not.toBe(document.body);
      expect(panel.contains(document.activeElement)).toBe(true);
      expect((document.activeElement as HTMLButtonElement).type).toBe("submit");

      // Simulate topSlot height growth (~100px) reported by ResizeObserver -> menu repositions upward.
      panelHeight = 240;
      await act(async () => {
        observerEntry!.cb([], {} as ResizeObserver);
      });
      const topAfter = parseFloat(panel.style.top);
      expect(topAfter).toBeLessThan(topBefore);
    } finally {
      if (origOffsetHeight) Object.defineProperty(HTMLElement.prototype, "offsetHeight", origOffsetHeight);
      else delete (HTMLElement.prototype as { offsetHeight?: number }).offsetHeight;
      vi.stubGlobal("ResizeObserver", origRO);
    }
  });
});
