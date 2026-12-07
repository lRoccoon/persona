// The Finished tray's rows (#10922): drawn when the tray opens, in the chunk the Parked tray's rows load in
// (ParkedTaskRow.tsx re-exports them, so they add no lazy entry of their own), so neither the rows' list, seeing a task
// on opening it, nor the tray's empty line is part of the first screen (startup-preload's FIRST_SCREEN_BUDGET).
import type { FinishedItem } from "../../lib/assistant-entries";
import { clearFinished, unclearFinished } from "../../lib/finished-cleared";
import { getState } from "../../lib/store";
import { setTodoSeen, todoSeenOn } from "../../lib/todo-seen";
import { t } from "../../i18n";
import { toast } from "../../ui/atoms";
import { ProgressTaskRow } from "./TaskRows";
import { ROW_END_GROUP, RowEndRemove } from "./TaskRowFrame";

/** Opening a Finished row the owner has not seen counts as seeing it (#5707), where the hub keeps seen marks: it stays in
 *  Finished without its Just finished mark (#10922); a failure leaves the mark. */
function seeFinished(item: FinishedItem) {
  const s = getState();
  if (!item.fresh || !todoSeenOn(s.features)) return;
  void setTodoSeen(item.todo.id, true, item.at).catch(() => undefined);
}

/** The row's ×: takes it off Finished only (lib/finished-cleared), with Undo; the to-do itself stays as it is (#20873). */
function removeFinished(item: FinishedItem) {
  clearFinished(item.todo.id, item.at);
  toast(t("assistant-finishedtaskrows.removed", { title: item.todo.title }), "info", {
    label: t("assistant-finishedtaskrows.undo"),
    run: () => unclearFinished(item.todo.id),
  });
}

/** How a task ended, instead of a card in the chat (#8237): what finished in the last 24 hours, newest first, seen or not;
 *  one nobody opened yet says Just finished (#10922). Its line when nothing is left, the tray kept open past the last.
 *  Each row ends with an × that takes it off the list (#20873). It shares the rows' end column with their › (#24596,
 *  the owner's option A): with a pointer the › is there until the row is hovered or its × focused, and on a touch
 *  screen, where nothing hovers, the × is there instead; the row itself still opens the task. */
export function FinishedTaskRows({ items, conversation }: { items: readonly FinishedItem[]; conversation: string }) {
  if (!items.length) return <p className="px-3 py-3 text-sm text-ink-2">{t("assistant-finishedtaskrows.empty")}</p>;
  const remove = (button: HTMLElement, item: FinishedItem, index: number) => {
    const list = button.closest("[data-finished-row]")?.parentElement;
    const focused = document.activeElement === button;
    removeFinished(item);
    // the button that had focus goes with its row: focus moves to the × now in its place (or the one above it)
    if (focused && list) requestAnimationFrame(() => {
      const left = list.querySelectorAll<HTMLButtonElement>("[data-finished-remove]");
      if (left.length) left[Math.min(index, left.length - 1)].focus();
    });
  };
  return (
    <>
      {items.map((item, index) => (
        <div key={item.key} data-finished-row={item.todo.id} className={ROW_END_GROUP}>
          <div className="min-w-0 flex-1">
            <ProgressTaskRow card={item.card} conversation={conversation} countsOpen={false} inFinished fresh={item.fresh} onOpen={() => seeFinished(item)} endSlotTaken />
          </div>
          {/* over the row's own end slot, so › and × are one column */}
          <RowEndRemove
            data-finished-remove={item.todo.id}
            label={t("assistant-finishedtaskrows.remove", { title: item.todo.title })}
            onClick={(e) => remove(e.currentTarget, item, index)}
          />
        </div>
      ))}
    </>
  );
}
