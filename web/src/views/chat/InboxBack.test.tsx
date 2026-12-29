// @vitest-environment jsdom
// The way back from a full-page conversation to its Inbox item.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { openFromInbox } from "../../lib/inbox-nav";

const origin = vi.hoisted(() => ({ current: undefined as { id: string; manager?: string; title?: string } | undefined }));
vi.mock("../../lib/inbox-origin", () => ({ useInboxOrigin: () => origin.current }));

import { InboxBack, inboxBackLabel } from "./InboxBack";
import { SUBBAR_ROW } from "./conversation-subbar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  localStorage.clear();
  origin.current = { id: "i1", title: "Release review" };
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  history.replaceState(null, "", "/s/m1/s1");
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  history.replaceState(null, "", "/");
  vi.restoreAllMocks();
});

function render() {
  act(() => root.render(<InboxBack mid="m1" sid="s1" session={undefined} />));
}

describe("the Inbox way-back strip", () => {
  it("names the item when its title is known, and uses generic words otherwise", () => {
    render();
    expect(host.querySelector("[data-inbox-back]")?.className).toBe(`${SUBBAR_ROW} gap-1`);
    expect(host.querySelector("button")?.textContent).toBe(t("chat-backstrip.inbox_back_title", { title: "Release review" }));
    expect(inboxBackLabel({ title: "  " })).toBe(t("chat-backstrip.inbox_back_generic"));

    origin.current = { id: "i1" };
    act(() => root.render(<InboxBack key="untitled" mid="m1" sid="s1" session={undefined} />));
    expect(host.querySelector("button")?.textContent).toBe(t("chat-backstrip.inbox_back_generic"));
  });

  it("goes Back when this history entry came from the same item", () => {
    history.replaceState(null, "", "/inbox/i1?manager=m2");
    openFromInbox({ name: "session", mid: "m1", sid: "s1" });
    origin.current = { id: "i1", manager: "m2", title: "Release review" };
    const back = vi.spyOn(history, "back").mockImplementation(() => {});
    render();
    act(() => host.querySelector("button")!.click());
    expect(back).toHaveBeenCalledOnce();
    expect(location.pathname).toBe("/s/m1/s1");
  });

  it("pushes the item when there is no matching way back in history", () => {
    render();
    act(() => host.querySelector("button")!.click());
    expect(location.pathname).toBe("/inbox/i1");
    expect(location.search).toBe("");
  });

  it("pushes the resolved item rather than going Back to a different item or manager", () => {
    history.replaceState(null, "", "/inbox/another");
    openFromInbox({ name: "session", mid: "m1", sid: "s1" });
    const back = vi.spyOn(history, "back").mockImplementation(() => {});
    origin.current = { id: "i1", manager: "m2" };
    render();
    act(() => host.querySelector("button")!.click());
    expect(back).not.toHaveBeenCalled();
    expect(location.pathname).toBe("/inbox/i1");
    expect(location.search).toBe("?manager=m2");
  });

  it("draws nothing without an item, and ✕ puts it away for this page", () => {
    origin.current = undefined;
    render();
    expect(host.querySelector("[data-inbox-back]")).toBeNull();

    origin.current = { id: "i1" };
    act(() => root.render(<InboxBack key="found" mid="m1" sid="s1" session={undefined} />));
    const close = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-backstrip.handoff_dismiss")}"]`)!;
    act(() => close.click());
    expect(host.querySelector("[data-inbox-back]")).toBeNull();
  });

  it("remembers a dismissal for the conversation, while an explicit opening from the item or a new item shows it again", () => {
    render();
    act(() => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-backstrip.handoff_dismiss")}"]`)!.click());
    expect(host.querySelector("[data-inbox-back]")).toBeNull();

    // Opening the conversation directly again keeps the strip hidden in this browser.
    act(() => root.render(<InboxBack key="reopened" mid="m1" sid="s1" session={undefined} />));
    expect(host.querySelector("[data-inbox-back]")).toBeNull();

    // A changed item is a new way back.
    origin.current = { id: "i2", title: "Another review" };
    act(() => root.render(<InboxBack key="changed" mid="m1" sid="s1" session={undefined} />));
    expect(host.querySelector("[data-inbox-back]")).not.toBeNull();

    // Opening the conversation from the item itself always offers the way back.
    origin.current = { id: "i1", title: "Release review" };
    history.replaceState(null, "", "/inbox/i1");
    openFromInbox({ name: "session", mid: "m1", sid: "s1" });
    act(() => root.render(<InboxBack key="from-item" mid="m1" sid="s1" session={undefined} />));
    expect(host.querySelector("[data-inbox-back]")).not.toBeNull();
  });

  it("hides the strip at once when ✕ is clicked on a visit opened from the item, and remembers it for direct opens", () => {
    history.replaceState(null, "", "/inbox/i1");
    openFromInbox({ name: "session", mid: "m1", sid: "s1" });
    origin.current = { id: "i1", title: "Release review" };
    render();
    expect(host.querySelector("[data-inbox-back]")).not.toBeNull();
    act(() => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-backstrip.handoff_dismiss")}"]`)!.click());
    expect(host.querySelector("[data-inbox-back]")).toBeNull();
    expect(JSON.parse(localStorage.getItem("persona.inboxBack.dismissed")!)).toEqual({ "m1/s1": "i1" });

    // A direct reopen keeps the strip hidden.
    history.replaceState(null, "", "/s/m1/s1");
    act(() => root.render(<InboxBack key="direct" mid="m1" sid="s1" session={undefined} />));
    expect(host.querySelector("[data-inbox-back]")).toBeNull();

    // Opening the conversation from the item again offers it anew.
    history.replaceState(null, "", "/inbox/i1");
    openFromInbox({ name: "session", mid: "m1", sid: "s1" });
    act(() => root.render(<InboxBack key="again" mid="m1" sid="s1" session={undefined} />));
    expect(host.querySelector("[data-inbox-back]")).not.toBeNull();

    // Dismissing that visit and then changing the item shows a new way back in the same instance.
    act(() => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-backstrip.handoff_dismiss")}"]`)!.click());
    expect(host.querySelector("[data-inbox-back]")).toBeNull();
    origin.current = { id: "i2", title: "Another review" };
    act(() => root.render(<InboxBack key="again" mid="m1" sid="s1" session={undefined} />));
    expect(host.querySelector("[data-inbox-back]")).not.toBeNull();
  });

  it("scopes a local dismissal to its conversation when one instance switches mid/sid", () => {
    history.replaceState(null, "", "/inbox/i1");
    openFromInbox({ name: "session", mid: "m1", sid: "s1" });
    origin.current = { id: "i1", title: "Release review" };
    render();
    act(() => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-backstrip.handoff_dismiss")}"]`)!.click());
    expect(host.querySelector("[data-inbox-back]")).toBeNull();

    // Another conversation with the same item and opening keeps its own strip.
    act(() => root.render(<InboxBack mid="m2" sid="s2" session={undefined} />));
    expect(host.querySelector("[data-inbox-back]")).not.toBeNull();
    act(() => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-backstrip.handoff_dismiss")}"]`)!.click());
    expect(host.querySelector("[data-inbox-back]")).toBeNull();
    expect(JSON.parse(localStorage.getItem("persona.inboxBack.dismissed")!)).toEqual({ "m1/s1": "i1", "m2/s2": "i1" });

    // Switching back keeps each conversation's own dismissal.
    act(() => root.render(<InboxBack mid="m1" sid="s1" session={undefined} />));
    expect(host.querySelector("[data-inbox-back]")).toBeNull();

    // A third conversation is not hidden by the other two.
    act(() => root.render(<InboxBack mid="m3" sid="s3" session={undefined} />));
    expect(host.querySelector("[data-inbox-back]")).not.toBeNull();
  });

  it("reads the stored dismissal for the conversation now shown after a mid/sid switch", () => {
    localStorage.setItem("persona.inboxBack.dismissed", JSON.stringify({ "m1/s1": "i1" }));
    origin.current = { id: "i1", title: "Release review" };
    render();
    expect(host.querySelector("[data-inbox-back]")).toBeNull();

    // The other conversation's stored dismissal does not hide this one.
    act(() => root.render(<InboxBack mid="m2" sid="s2" session={undefined} />));
    expect(host.querySelector("[data-inbox-back]")).not.toBeNull();

    // Returning to the first conversation hides it again.
    act(() => root.render(<InboxBack mid="m1" sid="s1" session={undefined} />));
    expect(host.querySelector("[data-inbox-back]")).toBeNull();

    // A stored dismissal for the new conversation is read when switching to it.
    localStorage.setItem("persona.inboxBack.dismissed", JSON.stringify({ "m1/s1": "i1", "m2/s2": "i1" }));
    act(() => root.render(<InboxBack mid="m2" sid="s2" session={undefined} />));
    expect(host.querySelector("[data-inbox-back]")).toBeNull();
  });

  it("still closes the current visit when browser storage is unavailable", () => {
    history.replaceState(null, "", "/inbox/i1");
    openFromInbox({ name: "session", mid: "m1", sid: "s1" });
    origin.current = { id: "i1", title: "Release review" };
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("blocked"); });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("blocked"); });
    render();
    expect(host.querySelector("[data-inbox-back]")).not.toBeNull();
    act(() => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-backstrip.handoff_dismiss")}"]`)!.click());
    expect(host.querySelector("[data-inbox-back]")).toBeNull();
  });
});
