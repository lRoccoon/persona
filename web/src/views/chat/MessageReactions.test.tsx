// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { MessageReactionForm } from "./MessageReactions";
import { resolveMessageFooterPlacements } from "./message-footer-placements";

const state = vi.hoisted(() => ({
  view: { owner: "", assistant: "", canWrite: true, pending: false }, choose: vi.fn(),
}));
vi.mock("../../lib/message-reactions", () => ({ useReactions: () => state }));
let root: Root;
let host: HTMLDivElement;
const source = { mid: "host", sid: "chat", item: "m1" };
const footer = { visibility: { ...resolveMessageFooterPlacements(undefined, "regular").visibility, "core/message.react": "more" as const } };
const render = (menuClose?: () => void) => act(async () => {
  root.render(<MessageReactionForm placementId="core/message.react" source={source} footer={footer} menuClose={menuClose} />);
});

beforeEach(async () => {
  await initI18n("en");
  state.view = { owner: "", assistant: "", canWrite: true, pending: false };
  state.choose.mockReset();
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});

it("ships hidden in both form factors without a layout", () => {
  for (const form of ["compact", "regular"] as const) {
    expect(resolveMessageFooterPlacements(undefined, form).visibility["core/message.react"]).toBe("hidden");
  }
});

it("displays one floating badge, then a two-author capsule with owner-only removal", async () => {
  state.view.assistant = "heart";
  await render();
  expect(host.querySelector('[data-reaction-badge="single"] img')?.getAttribute("src")).toBeTruthy();
  state.view.owner = "thumbs_up";
  await render();
  const pair = host.querySelector('[data-reaction-badge="pair"]')!;
  expect(pair.textContent).toBe("YouPersona");
  expect(pair.querySelectorAll("button")).toHaveLength(1);
  await act(async () => pair.querySelector("button")!.click());
  expect(state.choose).toHaveBeenCalledWith("thumbs_up", expect.any(Function));
  state.view.canWrite = false;
  await render();
  expect(host.querySelectorAll("button")).toHaveLength(0);
  expect(host.querySelectorAll("img")).toHaveLength(2);
  await render(vi.fn());
  expect(host.childElementCount).toBe(0);
});

it("offers seven quick choices in the long-press menu and expands to all fifteen original assets", async () => {
  const close = vi.fn();
  await render(close);
  expect([...host.querySelectorAll("img")].map(image => image.alt)).toEqual(["Like", "OK", "Got it", "Done", "Agree", "No", "Kiss"]);
  await act(async () => host.querySelector<HTMLButtonElement>('[aria-label="All reactions"]')!.click());
  const images = [...host.querySelectorAll("img")];
  expect(images).toHaveLength(15);
  expect(new Set(images.map(image => image.getAttribute("src"))).size).toBe(15);
  await act(async () => images.at(-1)!.click());
  expect(state.choose).toHaveBeenCalledWith("thanks", expect.any(Function));
  expect(close).toHaveBeenCalledOnce();
});

it("opens by keyboard, returns focus on Escape and closes the portal", async () => {
  await render();
  const trigger = host.querySelector("button")!;
  await act(async () => trigger.click());
  expect(document.querySelector('[role="dialog"] img')).toBeTruthy();
  expect(document.activeElement?.getAttribute("title")).toBe("Like");
  await act(async () => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })); });
  expect(document.querySelector('[role="dialog"]')).toBeNull();
  expect(document.activeElement).toBe(trigger);
});

it("pins the expanded panel even if the new position moves away from the pointer", async () => {
  await render();
  const trigger = host.querySelector("button")!;
  const pointer = (kind: string) => Object.assign(new MouseEvent(kind, { bubbles: true }), { pointerType: "mouse" });
  await act(async () => { trigger.dispatchEvent(pointer("pointerover")); });
  await act(async () => { await new Promise(resolve => window.setTimeout(resolve, 180)); });
  const dialog = document.querySelector('[role="dialog"]')!;
  expect(dialog.querySelectorAll("img")).toHaveLength(7);
  await act(async () => { dialog.querySelector<HTMLButtonElement>('[aria-label="All reactions"]')!.click(); });
  await act(async () => { dialog.dispatchEvent(pointer("pointerout")); });
  await act(async () => { await new Promise(resolve => window.setTimeout(resolve, 220)); });
  expect(document.querySelectorAll('[role="dialog"] img')).toHaveLength(15);
});
