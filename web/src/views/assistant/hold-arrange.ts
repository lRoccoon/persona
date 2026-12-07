// Press and hold a conversation row, then drag it to another place in its list (hold-arrange-trigger.ts arms it).
// Held still for HOLD_MS the row lifts (faded, the pointer a closed hand); a line on the row under the pointer shows
// where it lands, above that row when it moves up and below when it moves down, as the saved order will put it. The
// release saves the whole order through the hub's one writer (lib/conversation-order-save.ts), so it follows on every
// device; Escape or a release outside the list puts it back. A press that moves before the hold is an ordinary click
// or drag, and the click that ends a move never opens the row.
import "./hold-arrange.css";
import { errorText } from "../../lib/api";
import { conversationOrderAfterMove } from "../../lib/conversation-order-edit";
import { saveConversationOrder } from "../../lib/conversation-order-save";
import { getState } from "../../lib/store";
import type { Session } from "../../lib/types";
import { toast } from "../../ui/atoms";
import { t } from "../../i18n";

/** How long the pointer stays down and still before the row lifts; how far it may wander meanwhile. */
export const HOLD_MS = 300;
const SLOP = 5;

export function armHold(list: HTMLElement, row: HTMLElement, down: PointerEvent, rows: () => readonly Session[]) {
  const id = row.dataset.arrangeRow;
  if (!id) return;
  let lifted = false;
  let cancelled = false;
  let over: HTMLElement | null = null;
  const capture = { capture: true } as const;
  const mark = (next: HTMLElement | null) => {
    if (over === next) return;
    if (over) delete over.dataset.arrangeOver;
    over = next;
    if (!over) return;
    const order = [...list.querySelectorAll<HTMLElement>("[data-arrange-row]")];
    over.dataset.arrangeOver = order.indexOf(row) < order.indexOf(over) ? "after" : "before";
  };
  const settle = () => {
    delete row.dataset.arrangeLifted;
    mark(null);
    delete document.documentElement.dataset.arranging;
  };
  const lift = () => {
    lifted = true;
    document.getSelection()?.removeAllRanges();
    row.dataset.arrangeLifted = "";
    document.documentElement.dataset.arranging = "";
  };
  const timer = window.setTimeout(lift, HOLD_MS);
  const end = () => {
    window.clearTimeout(timer);
    window.removeEventListener("pointermove", move, capture);
    window.removeEventListener("pointerup", up, capture);
    window.removeEventListener("pointercancel", cancel, capture);
    window.removeEventListener("keydown", key, capture);
    window.removeEventListener("dragstart", noDrag, capture);
    settle();
  };
  function move(e: PointerEvent) {
    if (e.pointerId !== down.pointerId) return;
    if (!lifted) {
      if (Math.hypot(e.clientX - down.clientX, e.clientY - down.clientY) > SLOP) end();
      return;
    }
    e.preventDefault();
    if (cancelled) return;
    const target = document.elementFromPoint(e.clientX, e.clientY)?.closest<HTMLElement>("[data-arrange-row]");
    mark(target && target !== row && list.contains(target) ? target : null);
  }
  function up(e: PointerEvent) {
    if (e.pointerId !== down.pointerId) return;
    const to = lifted && !cancelled && over && list.contains(over) ? over.dataset.arrangeRow : undefined;
    if (lifted) swallowClick();
    end();
    // A sidebar update can move the source out of its group or make it temporary while the pointer is held.
    if (to && to !== id && row.isConnected && list.contains(row) && row.dataset.arrangeRow === id) void moveConversation(rows(), id!, to);
  }
  function cancel(e: PointerEvent) {
    if (e.pointerId === down.pointerId) end();
  }
  // Escape puts the row back; the release still to come is then no click either
  function key(e: KeyboardEvent) {
    if (e.key !== "Escape" || !lifted) return;
    e.preventDefault();
    e.stopPropagation();
    cancelled = true;
    settle();
  }
  // a row is a link: while held, the browser's own drag of it never starts
  function noDrag(e: DragEvent) {
    e.preventDefault();
  }
  window.addEventListener("pointermove", move, capture);
  window.addEventListener("pointerup", up, capture);
  window.addEventListener("pointercancel", cancel, capture);
  window.addEventListener("keydown", key, capture);
  window.addEventListener("dragstart", noDrag, capture);
}

/** The click that follows the release of a moved row: it would open the row. */
function swallowClick() {
  const stop = (e: MouseEvent) => {
    e.preventDefault();
    e.stopPropagation();
  };
  window.addEventListener("click", stop, { capture: true, once: true });
  window.setTimeout(() => window.removeEventListener("click", stop, { capture: true }), 0);
}

async function moveConversation(rows: readonly Session[], from: string, to: string) {
  try {
    await saveConversationOrder(conversationOrderAfterMove(rows, getState().assistant?.conversation_order, from, to));
  } catch (error) {
    toast(t("conversation-order.order_save_failed", { error: errorText(error) }), "error");
  }
}
