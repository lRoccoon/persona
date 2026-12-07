// @vitest-environment jsdom
// A header's buttons fold into ⋯ from the end when it is too narrow (#25359): ⋯ then always shows and lists them with
// their words, the title keeps TITLE_MIN, and widening brings them back.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { HeaderActions, TITLE_MIN, type HeaderAction } from "./HeaderActions";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

// jsdom lays nothing out: an element is as wide as its data-w says (the header's room, a button's width)
const widthOf = (el: Element): number => Number(el.getAttribute("data-w") ?? (el.firstElementChild ? widthOf(el.firstElementChild) : 0));
let resize: (() => void) | undefined;

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockImplementation(function (this: HTMLElement) {
    return widthOf(this);
  });
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
    return { width: widthOf(this), height: 28, top: 0, left: 0, right: widthOf(this), bottom: 28, x: 0, y: 0, toJSON() {} } as DOMRect;
  });
  vi.stubGlobal("ResizeObserver", class {
    constructor(cb: () => void) {
      resize = cb;
    }
    observe() {}
    disconnect() {}
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const action = (key: string, w: number): HeaderAction => ({
  key,
  node: <button type="button" data-w={w} aria-label={key} />,
  menu: [{ key, label: `${key} words`, icon: "copy", onSelect: () => {} }],
});
const ITEMS = [action("view", 100), action("edit", 28), action("copy", 28), action("download", 28)];

function header(width: number, items = ITEMS, menu?: { key: string; label: string; onSelect: () => void }[]) {
  act(() =>
    root.render(
      <header data-w={width}>
        <button type="button" data-w={28} aria-label="tree" />
        <div data-header-title>a-long-file-name.md</div>
        <HeaderActions items={items} menu={menu} label="More actions" />
        <button type="button" data-w={28} aria-label="close" />
      </header>,
    ),
  );
}
const shown = () => [...host.querySelectorAll("[data-header-action]")].map((el) => el.getAttribute("data-header-action"));
const dots = () => host.querySelector<HTMLButtonElement>('button[aria-label="More actions"]');

describe("header actions", () => {
  it("show every button, and no ⋯, where they fit", () => {
    header(28 + TITLE_MIN + 184 + 28 + 200);
    expect(shown()).toEqual(["view", "edit", "copy", "download"]);
    expect(dots()).toBeNull();
  });

  it("fold from the end into ⋯, which lists them with their words", () => {
    // room for the switch, one button and ⋯ beside the title's least
    header(28 + TITLE_MIN + 100 + 28 + 28 + 28);
    expect(shown()).toEqual(["view", "edit"]);
    expect(dots()).not.toBeNull();
    act(() => dots()!.click());
    const rows = [...document.querySelectorAll('[role="menuitem"], [role="menuitemradio"]')].map((el) => el.textContent);
    expect(rows).toEqual(["copy words", "download words"]);
  });

  it("keep only ⋯ when nothing else fits, and bring the buttons back as the header widens", () => {
    header(28 + TITLE_MIN + 28 + 28 + 10);
    expect(shown()).toEqual([]);
    expect(dots()).not.toBeNull();
    host.querySelector("header")!.setAttribute("data-w", String(28 + TITLE_MIN + 184 + 28 + 200));
    act(() => resize?.());
    expect(shown()).toEqual(["view", "edit", "copy", "download"]);
    expect(dots()).toBeNull();
  });

  it("keep a ⋯ of rows of its own, the folded buttons first and a row they share listed once", () => {
    header(28 + TITLE_MIN + 100 + 28 + 28 + 28, ITEMS, [{ key: "download", label: "download words", onSelect: () => {} }, { key: "reload", label: "Reload", onSelect: () => {} }]);
    expect(shown()).toEqual(["view", "edit"]);
    act(() => dots()!.click());
    const rows = [...document.querySelectorAll('[role="menuitem"], [role="menuitemradio"]')].map((el) => el.textContent);
    expect(rows).toEqual(["copy words", "download words", "Reload"]);
  });

  it("show everything before the header is laid out", () => {
    header(0);
    expect(shown()).toEqual(["view", "edit", "copy", "download"]);
  });
});
