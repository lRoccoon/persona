// One look for the chat's digests (the card audit's S16, the owner's 2026-12-07 decision): the main conversation's Today
// card (the hub's `today`) and a routine's brief (`brief`) keep their own data and draw the same parts. A head with the
// card's time by the one time rule, sections headed by one line ("Needs you · 2"; an empty one is that line alone), and
// the Assistant's one task row (TaskRowFrame, #24888) for each thing: mark, what it is, one line under it, its time in the
// state column, › when the whole row opens it. Each row ends in one thing: › , or an action that is not opening
// (Prepare, Go through), or over the › the shared end control (a brief's Handled, ROW_END_GROUP).
import type { ReactNode } from "react";
import { cx } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { When } from "../../ui/When";
import { ROW_END_GROUP, ROW_END_HIDDEN, RowEndRemove, TASK_ROW, TASK_ROW_STATE, TaskRowFrame, TaskRowLine } from "./TaskRowFrame";

/** The card's head: the sun, its title and, where it has one, when it was written. */
export function DigestHead({ title, at }: { title: string; at?: string }) {
  return (
    <div className="mb-1 flex items-center gap-1.5 text-label font-medium text-ink-2" data-digest-head>
      <Icon name="sun" size={13} />
      <span className="min-w-0 truncate">{title}</span>
      {at && <When at={at} className="ml-auto shrink-0 font-normal text-ink-3" />}
    </div>
  );
}

/**
 * A section: one line naming it and how many it holds, then its rows. With nothing in it the line alone stays (quiet),
 * so a brief keeps the Lark card's fixed sections without a block saying "Nothing". The rows run to the card's edges,
 * as a tray's do, their text in line with the section's.
 */
export function DigestSection({ title, count, empty: none = false, children, testId }: { title: string; count?: number | string; /** Nothing in it, whatever its title says. */ empty?: boolean; children?: ReactNode; testId?: string }) {
  const empty = none || count === 0;
  return (
    <section className="flex flex-col pt-2" data-brief-section data-digest-section={testId}>
      <div role="heading" aria-level={3} className={cx("flex min-h-7 items-center gap-1.5 text-label", empty ? "text-ink-3" : "font-semibold text-ink-2")}>
        {title}
        {count !== undefined && <span className="font-normal text-ink-3">· {count}</span>}
      </div>
      {!empty && <div className="-mx-3 flex flex-col">{children}</div>}
    </section>
  );
}

/** What a row's mark is: an icon in a tone, or the state dot every task list uses. */
export type DigestMark = { icon: IconName; tone: string } | { dot: string };

function markNode(mark: DigestMark) {
  return "dot" in mark ? <span className={cx("size-2 rounded-full", mark.dot)} /> : <Icon name={mark.icon} size={13} stroke={2.2} className={mark.tone} />;
}

/** The line under a row's title: one truncated line, or a block of its own (several lines, a stage bar). */
function under(detail: ReactNode): { line?: ReactNode; below?: ReactNode } {
  if (detail === undefined || detail === null || detail === "" || detail === false) return {};
  if (typeof detail === "string" && !detail.includes("\n")) return { line: <TaskRowLine title={detail}>{detail}</TaskRowLine> };
  return { below: <div className="text-xs whitespace-pre-line text-ink-2 [overflow-wrap:anywhere]">{detail}</div> };
}

/**
 * One row, at least 44 px. `open`: the whole row opens it (TaskRowFrame, its › at the end); `remove`: over that › the
 * shared end control takes the row off its list (a brief's Handled); `action`: an action that is not opening (Prepare,
 * Go through) ends a row that opens nothing. `at`: its time in the state column, by the one time rule; `state`: a quiet
 * word there instead (Marked handled).
 */
export function DigestRow({ mark, title, detail, at, state, open, remove, action, testId }: {
  mark: DigestMark; title: string; detail?: ReactNode; at?: string; state?: ReactNode;
  open?: () => void; remove?: { label: string; onClick: () => void; busy?: boolean };
  action?: ReactNode; testId?: string;
}) {
  const time = state ?? (at ? <When at={at} /> : undefined);
  const { line, below } = under(detail);
  if (open) {
    const frame = (
      <TaskRowFrame data-digest-row={testId} data-brief-row={testId} mark={markNode(mark)} title={title} titleTooltip={title}
        line={line} below={below} state={time} stateClass="text-ink-3" padClass="min-h-11 py-1.5" onClick={open}
        end={remove ? <Icon name="chevronRight" className={cx("text-ink-3", ROW_END_HIDDEN)} /> : undefined} />
    );
    if (!remove) return frame;
    return (
      <div className={ROW_END_GROUP}>
        <div className="min-w-0 flex-1">{frame}</div>
        <RowEndRemove data-digest-remove={testId} label={remove.label} onClick={() => { if (!remove.busy) remove.onClick(); }} />
      </div>
    );
  }
  return (
    <div data-digest-row={testId} data-brief-row={testId} className={cx(TASK_ROW, "min-h-11 py-1.5 hover:bg-transparent")}>
      <span className="flex w-4 shrink-0 justify-center">{markNode(mark)}</span>
      <div className="min-w-0 flex-1">
        <div className="truncate text-sm font-semibold" title={title}>{title}</div>
        {line}
        {below}
      </div>
      {time !== undefined && <span className={cx(TASK_ROW_STATE, "text-ink-3")}>{time}</span>}
      {action ?? <span className="w-4 shrink-0" />}
    </div>
  );
}
