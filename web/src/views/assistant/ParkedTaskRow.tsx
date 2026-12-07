import { useId, useMemo, useState } from "react";
import { t } from "../../i18n";
import { openTask } from "../../lib/handoff";
import type { RunningItem, RunningTask } from "../../lib/assistant-entries";
import { parkedTaskRoots } from "../../lib/parked-task-roots";
import { compareWaitAge } from "../../lib/task-wait";
import { openMergePRs } from "../../lib/todo-triage";
import type { Todo } from "../../lib/todos";
import { Icon } from "../../ui/icons";
import { cx, pillClass, useNow } from "../../ui/atoms";
import { DisclosureChevron } from "../../ui/Disclosure";
import { DisclosureBody } from "../../ui/DisclosureSection";
import { TaskWaitInfo } from "./TaskWaitInfo";

// The Finished tray's rows (#10922) load in this chunk too: one lazy entry for the trays drawn on intent, not one each.
export { FinishedTaskRows } from "./FinishedTaskRows";

export interface ParkedTaskGroup {
  item: RunningTask;
  subtasks: RunningTask[];
}

/**
 * Deduplicates parked `part_of` descendants under their highest visible parked ancestor while keeping orphan parked
 * subtasks top-level. Defends against self-references and cycles so no parked task is ever dropped or loops forever.
 */
export function groupParkedTasks(
  items: readonly RunningItem[],
  now: number,
  allTodos?: readonly Todo[],
): ParkedTaskGroup[] {
  const sorted = items
    .filter((item): item is RunningTask => item.kind === "task")
    .sort((a, b) => compareWaitAge(a.todo, b.todo, now));

  const roots = parkedTaskRoots(sorted, allTodos);
  const groups = new Map<string, ParkedTaskGroup>();
  for (const item of sorted) {
    const id = item.todo.id;
    if (roots.get(id) === id && !groups.has(id)) groups.set(id, { item, subtasks: [] });
  }
  const seen = new Set<string>();
  for (const item of sorted) {
    const id = item.todo.id;
    if (seen.has(id)) continue;
    seen.add(id);
    const root = roots.get(id)!;
    if (root !== id) groups.get(root)!.subtasks.push(item);
  }
  return [...groups.values()];
}

/** The tray loads row rendering and wait-age ordering only when opened. */
export function ParkedTaskRows({ items, todos }: { items: readonly RunningItem[]; todos?: readonly Todo[] }) {
  const now = useNow(60_000);
  const groups = useMemo(() => groupParkedTasks(items, now, todos), [items, now, todos]);
  return <>{groups.map((group) => <ParkedTaskGroupRow key={group.item.key} item={group.item} subtasks={group.subtasks} />)}</>;
}

function ParkedTaskGroupRow({ item, subtasks }: { item: RunningTask; subtasks: readonly RunningTask[] }) {
  const [open, setOpen] = useState(false);
  const subtasksId = useId();
  if (!subtasks.length) return <ParkedTaskRow todo={item.todo} countsOpen={item.countsOpen} />;
  return (
    <div data-parked-group={item.todo.id}>
      <ParkedTaskRow
        todo={item.todo}
        countsOpen={item.countsOpen}
        subtaskCount={subtasks.length}
        subtasksExpanded={open}
        subtasksId={subtasksId}
        onToggleSubtasks={() => setOpen((was) => !was)}
      />
      <DisclosureBody open={open} lazy id={subtasksId} className="border-t border-line/60 bg-field/35 pl-5">
        <div data-parked-subtasks={item.todo.id} className="divide-y divide-line/60 border-l-2 border-line/80">
          {subtasks.map((child) => <ParkedTaskRow key={child.key} todo={child.todo} countsOpen={child.countsOpen} />)}
        </div>
      </DisclosureBody>
    </div>
  );
}

/** Preserve the dedicated waiting tray's row contract and group membership. */
export function ParkedTaskRow({
  todo,
  countsOpen,
  subtaskCount = 0,
  subtasksExpanded = false,
  subtasksId,
  onToggleSubtasks,
}: {
  todo: Todo;
  countsOpen: boolean;
  subtaskCount?: number;
  subtasksExpanded?: boolean;
  subtasksId?: string;
  onToggleSubtasks?: () => void;
}) {
  const prs = todo.wait == null ? openMergePRs(todo, Date.now()) : [];
  const isPR = todo.wait?.kind === "pr_merge" || prs.length > 0;
  return (
    <div data-parked-task-row={todo.id} data-counts-open={countsOpen ? "true" : "false"}
      data-pr-waiting-row={isPR ? todo.id : undefined} className="flex items-start gap-3 px-3 py-2.5 transition-colors hover:bg-hover">
      <span data-task-mark="waiting" className="flex h-5 w-4 shrink-0 items-center justify-center text-ink-3"><Icon name={isPR ? "pullRequest" : "clock"} /></span>
      <div className="min-w-0 flex-1 space-y-0.5">
        <div className="flex min-w-0 items-center gap-2">
          <button type="button" data-pr-task-link={isPR ? todo.id : undefined} onClick={() => openTask(todo.id)}
            className="touch-hit block min-w-0 max-w-full text-left text-sm font-semibold text-ink hover:underline">
            <span className="block truncate">{todo.title}</span>
          </button>
          {subtaskCount > 0 && onToggleSubtasks && (
            <button
              type="button"
              data-parked-subtasks-toggle={todo.id}
              aria-expanded={subtasksExpanded}
              aria-controls={subtasksId}
              onClick={onToggleSubtasks}
              className={cx("touch-hit ml-auto inline-flex gap-1 text-ink-2 transition-colors hover:bg-hover hover:text-ink", pillClass({ tone: "outline" }))}
            >
              <span>{t("task-wait.parked_subtasks", { count: subtaskCount })}</span>
              {/* the shared fold's chevron, as every other fold in the trays turns one (#24596, S06) */}
              <DisclosureChevron open={subtasksExpanded} size={11} />
            </button>
          )}
        </div>
        <TaskWaitInfo todo={todo} merges={prs} />
      </div>
    </div>
  );
}
