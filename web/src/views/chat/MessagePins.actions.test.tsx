// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { getMessagePins, pinMessage, resetMessagePinsForTests } from "../../lib/message-pins";
import { setStarredRows, starKey } from "../../lib/starred-rows";
import { setStarredEnabled, setStarredSummary } from "../../lib/starred-summary";
import { ChatActionsContext, type ChatActions } from "./chat-actions";
import { MessageActions } from "./MessageActions";
import { LatestReplyId } from "./latest-message-time";

const toastSpy = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast: toastSpy }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const chat: ChatActions = {
  draftKey: "m/s",
  canCompose: true,
  speaker: "Persona",
  title: "Study Guide",
  images: () => [],
};

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  resetMessagePinsForTests();
  toastSpy.mockClear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetMessagePinsForTests();
  setStarredRows(new Map());
  setStarredSummary(undefined, false);
  setStarredEnabled(false);
  vi.restoreAllMocks();
});

const settle = async () => {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await vi.dynamicImportSettled();
      await new Promise((r) => setTimeout(r, 10));
    });
  }
};

describe("MessageActions & ReplyBar pin controls", () => {
  it("pins and unpins an assistant reply from ReplyBar and coexists cleanly with StarBadge", async () => {
    const origin = { mid: "m", sid: "s", item: "a1#0" };
    const key = starKey({ machine_id: "m", session_id: "s", item_id: "a1#0", conversation: "agent" });
    setStarredRows(new Map([[key, { id: "star-1" }]]));
    setStarredSummary(1, true);
    setStarredEnabled(true);

    act(() => {
      root.render(
        <ChatActionsContext.Provider value={chat}>
          <LatestReplyId.Provider value="a1#0">
            <MessageActions
              text="Architecture overview with key takeaways."
              itemId="a1#0"
              bar
              starSource={origin}
              pinSource={{ mid: "m", sid: "s", id: "a1#0", lineId: "seg:u1#0", role: "assistant" }}
            >
              <div data-answer="true">Architecture overview with key takeaways.</div>
            </MessageActions>
          </LatestReplyId.Provider>
        </ChatActionsContext.Provider>,
      );
    });
    await settle();

    const pinBtn = host.querySelector<HTMLButtonElement>("[data-reply-bar] [data-pin-toggle]")!;
    expect(pinBtn).not.toBeNull();
    expect(pinBtn.getAttribute("aria-pressed")).toBe("false");
    expect(host.querySelector("[data-pin-mark]")).toBeNull();
    expect(host.querySelector('[data-star-mark="saved"]')).not.toBeNull();

    act(() => pinBtn.click());
    expect(pinBtn.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-pin-mark="pinned"]')).not.toBeNull();
    // Global star mark stays untouched beside pin mark.
    expect(host.querySelector('[data-star-mark="saved"]')).not.toBeNull();
    expect(getMessagePins("m", "s")).toHaveLength(1);

    act(() => pinBtn.click());
    expect(pinBtn.getAttribute("aria-pressed")).toBe("false");
    expect(host.querySelector("[data-pin-mark]")).toBeNull();
    expect(host.querySelector('[data-star-mark="saved"]')).not.toBeNull();
  });

  it("pins and unpins a user message from the context menu and notifies on the 4th pin", async () => {
    act(() => {
      root.render(
        <ChatActionsContext.Provider value={chat}>
          <MessageActions
            text="Please compare option A and option B."
            isUser
            side
            messageId="u1#0"
            pinSource={{ mid: "m", sid: "s", id: "u1#0", lineId: "seg:u1#0", role: "user" }}
          >
            <div data-user-bubble>Please compare option A and option B.</div>
          </MessageActions>
        </ChatActionsContext.Provider>,
      );
    });
    await settle();

    // Open context menu via right-click on the user message.
    const bubble = host.querySelector<HTMLElement>("[data-user-bubble]")!;
    act(() => {
      bubble.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, clientX: 120, clientY: 80 }));
    });
    await settle();

    const pinMenuItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
      .find((item) => item.textContent?.includes(t("chat-messagepins.pin")));
    expect(pinMenuItem).toBeTruthy();

    act(() => pinMenuItem!.click());
    expect(getMessagePins("m", "s").map((p) => p.id)).toEqual(["u1#0"]);
    expect(host.querySelector('[data-pin-mark="pinned"]')).not.toBeNull();

    // Fill remaining 2 slots so chat is at the 3-pin cap.
    pinMessage({ mid: "m", sid: "s", id: "a2#0", role: "assistant" }, "Pin two");
    pinMessage({ mid: "m", sid: "s", id: "a3#0", role: "assistant" }, "Pin three");

    // Attempt to pin a 4th message from ReplyBar -> toast informs user cleanly.
    act(() => {
      root.render(
        <ChatActionsContext.Provider value={chat}>
          <LatestReplyId.Provider value="a4#0">
            <MessageActions
              text="Fourth message candidate."
              itemId="a4#0"
              bar
              pinSource={{ mid: "m", sid: "s", id: "a4#0", lineId: "seg:u4#0", role: "assistant" }}
            >
              <div data-answer="true">Fourth message candidate.</div>
            </MessageActions>
          </LatestReplyId.Provider>
        </ChatActionsContext.Provider>,
      );
    });
    await settle();

    const fourthPinBtn = host.querySelector<HTMLButtonElement>("[data-reply-bar] [data-pin-toggle]")!;
    act(() => fourthPinBtn.click());
    expect(toastSpy).toHaveBeenCalledWith(t("chat-messagepins.limit_reached", { max: 3 }), "info");
    expect(getMessagePins("m", "s")).toHaveLength(3);
  });
});
