// @vitest-environment jsdom
// Press and hold a conversation row to move it (2026-12-02): it lifts after HOLD_MS held still, a move before that is an
// ordinary press, the row under the pointer shows where it lands, the release saves the whole order and never opens
// the row, and Escape puts it back.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Session } from "../../lib/types";

const saveOrder = vi.hoisted(() => vi.fn(async (_order: string[]) => {}));
vi.mock("../../lib/conversation-order-save", () => ({ saveConversationOrder: saveOrder }));
const { armHold, HOLD_MS } = await import("./hold-arrange");

const session = (id: string): Session => ({ machine_id: "m", session_id: id, title: id, cwd: "/", status: "idle", state: "idle" });
const ROWS = ["a", "b", "c"].map(session);
let list: HTMLElement;
const row = (id: string) => list.querySelector<HTMLElement>(`[data-arrange-row="${id}"]`)!;
const pointer = (type: string, x: number, y: number) =>
  window.dispatchEvent(new PointerEvent(type, { pointerId: 1, clientX: x, clientY: y, bubbles: true, cancelable: true }));
const press = (id: string) => armHold(list, row(id), new PointerEvent("pointerdown", { pointerId: 1, clientX: 10, clientY: 10 }), () => ROWS);
const under = (id: string | null) => {
  document.elementFromPoint = () => (id ? row(id) : document.body);
};

beforeEach(() => {
  vi.useFakeTimers();
  saveOrder.mockClear();
  list = document.createElement("div");
  for (const s of ROWS) {
    const a = document.createElement("a");
    a.href = `#${s.session_id}`;
    a.dataset.arrangeRow = s.session_id;
    a.textContent = s.title ?? "";
    list.append(a);
  }
  document.body.append(list);
});
afterEach(() => {
  list.remove();
  vi.useRealTimers();
});

describe("press and hold to move a conversation", () => {
  it("lifts after the hold, marks where it lands, saves the new order and keeps the release from opening the row", async () => {
    press("a");
    vi.advanceTimersByTime(HOLD_MS - 1);
    expect(row("a").dataset.arrangeLifted).toBeUndefined();
    vi.advanceTimersByTime(1);
    expect(row("a").dataset.arrangeLifted).toBe("");
    expect(document.documentElement.dataset.arranging).toBe("");
    under("c");
    pointer("pointermove", 10, 60);
    expect(row("c").dataset.arrangeOver).toBe("after"); // moving down lands below it
    under("b");
    pointer("pointermove", 10, 35);
    expect(row("c").dataset.arrangeOver).toBeUndefined();
    expect(row("b").dataset.arrangeOver).toBe("after");
    under("c");
    pointer("pointermove", 10, 60);
    pointer("pointerup", 10, 60);
    await vi.runAllTimersAsync();
    expect(saveOrder).toHaveBeenCalledWith(["b", "c", "a"]);
    expect(row("a").dataset.arrangeLifted).toBeUndefined();
    expect(row("c").dataset.arrangeOver).toBeUndefined();
    expect(document.documentElement.dataset.arranging).toBeUndefined();
  });

  it("swallows the click that ends a move", () => {
    press("c");
    vi.advanceTimersByTime(HOLD_MS);
    under("a");
    pointer("pointermove", 10, 5);
    expect(row("a").dataset.arrangeOver).toBe("before"); // moving up lands above it
    pointer("pointerup", 10, 5);
    const click = new MouseEvent("click", { bubbles: true, cancelable: true });
    row("c").dispatchEvent(click);
    expect(click.defaultPrevented).toBe(true);
    vi.advanceTimersByTime(1);
    const next = new MouseEvent("click", { bubbles: true, cancelable: true });
    row("c").dispatchEvent(next);
    expect(next.defaultPrevented).toBe(false); // only that one
  });

  it("a press that moves before the hold is an ordinary press: nothing lifts", () => {
    press("a");
    pointer("pointermove", 10, 30);
    vi.advanceTimersByTime(HOLD_MS * 2);
    expect(row("a").dataset.arrangeLifted).toBeUndefined();
    pointer("pointerup", 10, 30);
    expect(saveOrder).not.toHaveBeenCalled();
  });

  it("Escape puts it back and saves nothing, and the release still opens nothing", () => {
    press("a");
    vi.advanceTimersByTime(HOLD_MS);
    under("c");
    pointer("pointermove", 10, 60);
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    expect(row("a").dataset.arrangeLifted).toBeUndefined();
    expect(row("c").dataset.arrangeOver).toBeUndefined();
    pointer("pointerup", 10, 60);
    const click = new MouseEvent("click", { bubbles: true, cancelable: true });
    row("a").dispatchEvent(click);
    expect(click.defaultPrevented).toBe(true);
    expect(saveOrder).not.toHaveBeenCalled();
  });

  it("a release outside the list's rows puts it back", () => {
    press("b");
    vi.advanceTimersByTime(HOLD_MS);
    under(null);
    pointer("pointermove", 400, 400);
    pointer("pointerup", 400, 400);
    expect(saveOrder).not.toHaveBeenCalled();
  });

  it("drops the move if the source becomes a temporary sidebar row during the hold", () => {
    const source = row("a");
    press("a");
    vi.advanceTimersByTime(HOLD_MS);
    under("b");
    pointer("pointermove", 10, 35);
    delete source.dataset.arrangeRow;
    pointer("pointerup", 10, 35);
    expect(saveOrder).not.toHaveBeenCalled();
    expect(source.dataset.arrangeLifted).toBeUndefined();
    expect(row("b").dataset.arrangeOver).toBeUndefined();
    vi.advanceTimersByTime(1);
  });
});
