// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { applyDraft, linkTextKeepsDraft, onDraftEvent, sendLinkText, storeDraft, withLinkText } from "./drafts";
import { LINK_TEXT_MAX, linkTextParam, readLinkText, withoutLinkText } from "./link-text";
import { storedValue } from "./compatibility";

describe("a link's prefilled text (docs/protocol/deep-links.md, \"Prefilled text\")", () => {
  it("reads the decoded words, keeping line breaks and tabs", () => {
    expect(readLinkText(linkTextParam("?text=Hello%20there%0Aline%202%09tab"))).toEqual({ text: "Hello there\nline 2\ttab" });
    expect(readLinkText(linkTextParam("?text=a+b%2Bc"))).toEqual({ text: "a b+c" });
    expect(readLinkText(linkTextParam("?text=%E4%BD%A0%E5%A5%BD"))).toEqual({ text: "你好" }); // i18n-ignore
  });

  it("drops control and bidirectional characters, and an empty text names nothing", () => {
    expect(readLinkText("a\u0000b\u0007c\u202ed\u2066e\r\nf\u2028g")).toEqual({ text: "abcde\nf\ng" });
    expect(readLinkText("\u0000persona-inline-v1\n[]")).toEqual({ text: "persona-inline-v1\n[]" });
    expect(readLinkText("   \n ")).toBeNull();
    expect(readLinkText(null)).toBeNull();
  });

  it("refuses a text over the limit, counted in characters, not code units", () => {
    expect(readLinkText("x".repeat(LINK_TEXT_MAX))).toEqual({ text: "x".repeat(LINK_TEXT_MAX) });
    expect(readLinkText("x".repeat(LINK_TEXT_MAX + 1))).toEqual({ tooLong: true });
    expect(readLinkText("😀".repeat(LINK_TEXT_MAX))).toEqual({ text: "😀".repeat(LINK_TEXT_MAX) });
  });

  it("takes only `text` off the address", () => {
    expect(withoutLinkText("/persona/c-1", "?text=hi&machine=m1&at=x")).toBe("/persona/c-1?machine=m1&at=x");
    expect(withoutLinkText("/persona", "?text=hi")).toBe("/persona");
  });

  it("fills an empty draft, goes under another one and keeps the same words", () => {
    expect(withLinkText("", "hi")).toBe("hi");
    expect(withLinkText("  ", "hi")).toBe("hi");
    expect(withLinkText("typed", "hi")).toBe("typed\nhi");
    expect(withLinkText(" hi ", "hi")).toBe(" hi ");
    expect(applyDraft("typed", { type: "link", text: "hi" })).toBe("typed\nhi");
    expect(linkTextKeepsDraft("typed", "hi")).toBe(true);
    expect(linkTextKeepsDraft("", "hi")).toBe(false);
  });

  it("goes into the stored draft when no box is on screen, and says when one was there", () => {
    expect(sendLinkText("hub/away-empty", "hi")).toBe(false);
    expect(storedValue("draft:hub/away-empty")).toBe("hi");
    storeDraft("hub/away-typed", "typed");
    expect(sendLinkText("hub/away-typed", "hi")).toBe(true);
    expect(storedValue("draft:hub/away-typed")).toBe("typed\nhi");
  });

  it("hands the text to the box on screen, which says so itself", () => {
    const seen: unknown[] = [];
    const off = onDraftEvent("hub/shown", (e) => seen.push(e));
    storeDraft("hub/shown", "typed");
    expect(sendLinkText("hub/shown", "hi")).toBe(false);
    expect(seen).toEqual([{ type: "link", text: "hi" }]);
    off();
  });
});
