// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { splitQuotes } from "../../lib/drafts";
import type { Item } from "../../lib/types";
import { QuoteStack } from "./Quote";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const comment = (n: number, words: string, note: string, images?: string) =>
  ["Comment " + n, ...(images ? [`Attached images for this comment (positions in this message): ${images}`] : []),
    "Selected text:", ...words.split("\n").map((line) => `> ${line}`), "", note].map((line) => `> ${line}`).join("\n");
const comments = [
  comment(1, "The first passage.", "First note."),
  comment(2, "The second passage.", "Second note."),
  comment(3, "The third passage.", "Third note."),
  comment(4, "The last passage.\nIts second line.\nIts third line.\nIts fourth line.", "Fourth note.", "2, 2, 9"),
];
const image = (id: string, data: string): Item => ({ id, seq: 1, role: "user", kind: "image", image: { mime: "image/png", data } });

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const chip = () => host.querySelector<HTMLButtonElement>("[data-sent-comments-chip]")!;
const details = () => host.querySelector<HTMLButtonElement>('[data-sent-comment-details="1"]')!;
const excerpt = () => host.querySelector<HTMLButtonElement>("button[data-comment-preview-excerpt]")!;
const card = () => document.querySelector<HTMLElement>("[data-sent-comments-popover]");
const pointer = (el: Element, type: string, pointerType = "mouse") =>
  act(() => void el.dispatchEvent(new PointerEvent(type, { bubbles: true, pointerType, relatedTarget: document.body })));
const render = async (count = 4) => {
  const blocks = splitQuotes(comments.slice(0, count).join("\n\n"))!.quotes;
  await act(async () => root.render(<QuoteStack blocks={blocks} mid="demo" sid="chat" images={[image("first", "YQ=="), image("second", "Yg==")]} />));
  await vi.waitFor(() => expect(details()).not.toBeNull());
};

describe("SentCommentsChip", () => {
  it.each([1, 2, 4])("draws up to three previews for %i sent comments", async (count) => {
    await render(count);
    const rows = [...host.querySelectorAll("[data-comment-preview]")];
    expect(rows).toHaveLength(Math.min(3, count));
    expect(rows[0].querySelector("[data-comment-preview-excerpt]")?.textContent).toBe("The first passage.");
    expect(rows[0].querySelector("[data-comment-preview-note]")?.textContent).toBe("First note.");
    expect(rows[0].querySelector("[data-comment-preview-excerpt]")?.classList).toContain("text-accent-ink");
    expect(card()).toBeNull();
    if (count < 4) expect(chip()).toBeNull();
    else expect(chip().textContent).toContain(t("chat-comments.more", { count: 1 }));
    expect(details().getAttribute("aria-expanded")).toBe("false");
    expect(details().getAttribute("aria-haspopup")).toBe("dialog");
  });

  it("shows every comment, the entire excerpt, and only its attached image in the overflow popover", async () => {
    await render();
    act(() => chip().click());
    await vi.waitFor(() => expect(card()?.querySelectorAll("[data-comment-block]")).toHaveLength(4));
    const fourth = card()!.querySelector('[data-comment-block="4"]')!;
    expect(fourth.querySelector("[data-comment-excerpt]")?.textContent).toContain("Its fourth line.");
    expect([...card()!.querySelectorAll("img")]).toEqual([...fourth.querySelectorAll("img")]);
    expect(fourth.querySelectorAll("img")).toHaveLength(1);
    expect(fourth.querySelector("img")!.getAttribute("src")).toBe("data:image/png;base64,Yg==");
    expect(chip().getAttribute("aria-expanded")).toBe("true");
  });

  it("opens an individual comment's details when its original passage is unavailable", async () => {
    const blocks = splitQuotes(comments.slice(0, 2).join("\n\n"))!.quotes;
    await act(async () => root.render(
      <>
        <section data-chat-scroll><article data-answer>The first passage.</article></section>
        <section data-chat-scroll><QuoteStack blocks={blocks} /></section>
      </>,
    ));
    await vi.waitFor(() => expect(excerpt()).not.toBeNull());
    act(() => excerpt().click());
    await vi.waitFor(() => expect(card()?.querySelectorAll("[data-comment-block]")).toHaveLength(1));
    expect(card()?.textContent).toContain("The first passage.");
    expect(card()?.textContent).not.toContain("The second passage.");
  });

  it.each([false, true])("jumps to the nearest earlier reply, respecting reduced motion (%s)", async (reduce) => {
    vi.stubGlobal("matchMedia", () => ({ matches: reduce }));
    const blocks = splitQuotes(comments[0])!.quotes;
    await act(async () => root.render(
      <>
        <section data-chat-scroll>
          <article data-answer><p>The first passage.</p></article>
          <article data-answer><p>Open with The <b>first</b> passage.</p><p>Keep this line plain.</p></article>
          <div data-bubble-text>The first passage.</div>
          <QuoteStack blocks={blocks} />
          <article data-answer><p>The first passage.</p></article>
        </section>
        <section data-chat-scroll><article data-answer><p>The first passage.</p></article></section>
      </>,
    ));
    await vi.waitFor(() => expect(excerpt()).not.toBeNull());
    const scroller = host.querySelector<HTMLElement>("section")!;
    const scroll = vi.fn();
    scroller.scrollTo = scroll;
    const paragraphs = [...host.querySelectorAll("p")];
    const animation = Object.assign(new EventTarget(), { cancel: vi.fn() });
    const animate = vi.fn<HTMLElement["animate"]>(() => animation as unknown as Animation);
    for (const p of paragraphs) p.animate = vi.fn();
    paragraphs[1].animate = animate;
    const rects = Object.getOwnPropertyDescriptor(Range.prototype, "getClientRects");
    const picked = vi.fn();
    Object.defineProperty(Range.prototype, "getClientRects", {
      configurable: true,
      value(this: Range) {
        picked(this.toString());
        return [{ top: 40, bottom: 60 }];
      },
    });
    try {
      act(() => excerpt().click());
      expect(scroll).toHaveBeenCalledWith({ top: 50, behavior: reduce ? "auto" : "smooth" });
      expect(picked).toHaveBeenCalledWith("The first passage.");
      expect(animate).toHaveBeenCalledWith(expect.any(Array), expect.objectContaining({ duration: 1500 }));
      const frames = animate.mock.calls[0][0] as Keyframe[];
      expect(frames[2].backgroundColor === frames[0].backgroundColor).toBe(reduce);
      expect(paragraphs.filter((p) => p !== paragraphs[1]).every((p) => vi.mocked(p.animate).mock.calls.length === 0)).toBe(true);
      expect(card()).toBeNull();
      act(() => excerpt().click());
      expect(animation.cancel).toHaveBeenCalledOnce();
    } finally {
      if (rects) Object.defineProperty(Range.prototype, "getClientRects", rects);
      else Reflect.deleteProperty(Range.prototype, "getClientRects");
    }
  });

  it("opens on a resting mouse pointer and closes once it leaves both the control and the card", async () => {
    await render();
    vi.useFakeTimers();
    pointer(chip(), "pointerover");
    expect(card()).toBeNull();
    await act(async () => { await vi.advanceTimersByTimeAsync(200); });
    vi.useRealTimers();
    await vi.waitFor(() => expect(card()).not.toBeNull());
    expect(chip().getAttribute("aria-expanded")).toBe("true");
    expect([...card()!.querySelectorAll("[data-comment-block]")].map((b) => b.getAttribute("data-comment-block"))).toEqual(["1", "2", "3", "4"]);
    expect(card()!.textContent).toContain("Second note.");
    vi.useFakeTimers();
    pointer(chip(), "pointerout");
    pointer(card()!, "pointerover"); // crossing the gap into the card keeps it
    await act(async () => { await vi.advanceTimersByTimeAsync(400); });
    expect(card()).not.toBeNull();
    pointer(card()!, "pointerout");
    await act(async () => { await vi.advanceTimersByTimeAsync(400); });
    expect(card()).toBeNull();
  });

  it("ignores a touch pointer's hover: a tap pins the card instead", async () => {
    await render(1);
    vi.useFakeTimers();
    pointer(details(), "pointerover", "touch");
    await act(async () => { await vi.advanceTimersByTimeAsync(400); });
    expect(card()).toBeNull();
    vi.useRealTimers();
    act(() => details().click());
    await vi.waitFor(() => expect(card()).not.toBeNull());
  });

  it("a click pins it until Escape, which gives the focus back to the chip; a press outside closes it too", async () => {
    await render();
    act(() => chip().click());
    await vi.waitFor(() => expect(card()).not.toBeNull());
    pointer(chip(), "pointerout");
    await new Promise((r) => setTimeout(r, 250));
    expect(card()).not.toBeNull(); // pinned: leaving does not close it
    act(() => void window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })));
    expect(card()).toBeNull();
    expect(document.activeElement).toBe(chip());
    act(() => chip().click());
    await vi.waitFor(() => expect(card()).not.toBeNull());
    act(() => void card()!.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true })));
    expect(card()).not.toBeNull(); // a press inside the card keeps it
    act(() => void document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true })));
    expect(card()).toBeNull();
    act(() => chip().click());
    await vi.waitFor(() => expect(card()).not.toBeNull());
    act(() => chip().click()); // the chip again closes it
    expect(card()).toBeNull();
  });
  it("from the keyboard the card takes the focus, and the focus leaving both closes it", async () => {
    await render();
    act(() => chip().click()); // detail 0: Enter or Space
    await vi.waitFor(() => expect(card()).not.toBeNull());
    await vi.waitFor(() => expect(card()!.contains(document.activeElement)).toBe(true));
    const elsewhere = document.body.appendChild(document.createElement("button"));
    act(() => elsewhere.focus());
    expect(card()).toBeNull();
    elsewhere.remove();
  });
});
