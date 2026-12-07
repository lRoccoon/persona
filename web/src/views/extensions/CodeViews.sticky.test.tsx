// @vitest-environment jsdom
// #25169: the extension CodeView's own title bar (path, Find, Go to line, Wrap, Copy) is the sticky head: the card
// clips with overflow-clip (not a scroll container) and the title + the transient Find/Goto row share the
// .code-sticky-head contract, so the controls stay in reach while a long file scrolls.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { UIItem } from "../../lib/extension-ui";
import { t } from "../../i18n";
import { CodeView } from "./CodeViews";

const longText = Array.from({ length: 200 }, (_, i) => `func line${i}() int { return ${i} }`).join("\n");
const item = { type: "code", path: "src/upload/client.go", language: "go", text: longText } as unknown as UIItem;

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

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
});

describe("CodeView sticky title head (#25169)", () => {
  it("clips the card with overflow-clip and pins the title bar through the sticky head with Copy", () => {
    act(() => root.render(<CodeView item={item} act={() => {}} busy="" />));
    const card = host.firstElementChild as HTMLElement;
    expect(card.className).toBe("overflow-clip rounded-card bg-surface shadow-card");
    const head = card.querySelector<HTMLElement>(".code-sticky-head")!;
    expect(head).toBeTruthy();
    expect(head.className).toContain("bg-surface");
    expect(head.querySelector(`button[aria-label="${t("extensions-codeviews.copy")}"]`)).toBeTruthy();
    expect(head.querySelector(".h-10.border-b")).toBeTruthy();
    // the highlighted code body follows the head and keeps its own horizontal scroll
    expect(card.querySelector(".code-hl")).toBeTruthy();
  });

  it("keeps the Find/Goto tool row inside the same sticky head when it opens", () => {
    act(() => root.render(<CodeView item={item} act={() => {}} busy="" />));
    const card = host.firstElementChild as HTMLElement;
    const findButton = card.querySelector<HTMLButtonElement>(`button[aria-label="${t("extensions-review.find")}"]`)!;
    act(() => findButton.click());
    const head = card.querySelector<HTMLElement>(".code-sticky-head")!;
    expect(head.querySelector("input")).toBeTruthy();
    expect(head.querySelectorAll(".h-10")).toHaveLength(2);
  });
});
