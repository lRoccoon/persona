// Personal To-dos as the to-dos calendar (#24893 D3): the To-dos page's own TodoCalendar (day, week, month, year, the
// Chinese calendar's days, dragging to another time or day, ticks with Undo, a click on an empty slot to add), over the
// module's calendar (GET /api/v1/modules/personal-todos/calendar) for the range it draws, as the iPhone has it since
// #24944. Writes are the page's, through the module: a move sets the due date, a tick done, a slot opens the quick add.
// A schedule-only entry (a task with a personal schedule) moves here and opens rather than ticks: its completion is the
// task's. The mode and the day are in the address (/personal-todos/calendar?mode=…&date=…).
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { errorText } from "../../lib/api";
import { useShownManager } from "../../lib/manager-choice";
import { calendarRange, dayKey, type CalendarMode, type DuePatch, weekStartDay } from "../../lib/todo-calendar";
import type { SessionLookup, Todo } from "../../lib/todos";
import { Button } from "../../ui/atoms";
import { t } from "../../i18n";
import { TodoCalendar, type CalendarSlot } from "../../views/TodoCalendar";
import { fetchPersonalCalendar, type PersonalCalendarEntry } from "./api";

/** No Agents on a personal to-do: the calendar's state lookup finds none. */
const noSessions: SessionLookup = () => undefined;

/** An entry as the calendar's to-do: due on its day (all day) or at its moment, done or not, its reminder marked. */
export function entryTodo(entry: PersonalCalendarEntry, manager?: string): Todo {
  const at = entry.all_day ? null : entry.due_at ?? null;
  return {
    id: entry.id,
    title: entry.title,
    created_at: "",
    updated_at: "",
    due_at: at,
    due_date: at ? null : entry.day,
    done_at: entry.done ? entry.due_at || `${entry.day}T00:00:00Z` : null,
    remind_at: entry.reminding ? entry.due_at || `${entry.day}T00:00:00Z` : null,
    item_type: "personal",
    ...(manager ? { manager } : {}),
  };
}

/** An entry moved as `patch` says: due at a moment, or all day on a day. */
export function movedEntry(entry: PersonalCalendarEntry, patch: DuePatch): PersonalCalendarEntry {
  if (patch.due_at) return { ...entry, due_at: patch.due_at, all_day: false, day: dayKey(Date.parse(patch.due_at)) };
  return { ...entry, due_at: null, all_day: true, day: patch.due_date ?? entry.day };
}

export function PersonalCalendarView({
  manager,
  refreshSeq,
  mode,
  anchor,
  selectedId,
  onMode,
  onAnchor,
  onOpen,
  onToggleDone,
  onMove,
  onAdd,
  onShowList,
}: {
  manager?: string;
  refreshSeq: number;
  mode: CalendarMode;
  anchor: number;
  selectedId?: string;
  onMode: (mode: CalendarMode, day?: number) => void;
  onAnchor: (day: number) => void;
  onOpen: (entry: PersonalCalendarEntry) => void;
  onToggleDone: (entry: PersonalCalendarEntry, done: boolean) => void;
  /** Saves a move through the module: true once saved; a failure the page says, and the calendar puts the to-do back. */
  onMove: (entry: PersonalCalendarEntry, patch: DuePatch) => Promise<boolean>;
  onAdd: (slot: CalendarSlot) => void;
  onShowList: () => void;
}) {
  const shown = useShownManager();
  const activeManager = manager ?? shown;
  const first = useMemo(() => weekStartDay(), []);
  const [showDone, setShowDone] = useState(false);
  const [entries, setEntries] = useState<PersonalCalendarEntry[]>([]);
  const [error, setError] = useState("");
  const loadSeq = useRef(0);
  const loadAbort = useRef<AbortController | null>(null);

  // what the calendar draws, the pages either side as it reads them: from inclusive, to exclusive
  const [from, to] = calendarRange(mode, anchor, first);
  const fromDay = dayKey(from);
  const toDay = dayKey(to);

  const load = useCallback(async () => {
    loadAbort.current?.abort();
    const controller = new AbortController();
    loadAbort.current = controller;
    const seq = ++loadSeq.current;
    setError("");
    try {
      const res = await fetchPersonalCalendar(fromDay, toDay, true, controller.signal, activeManager);
      if (seq !== loadSeq.current || controller.signal.aborted) return;
      setEntries(res.entries);
    } catch (e) {
      if (seq !== loadSeq.current || controller.signal.aborted) return;
      setError(errorText(e));
    }
  }, [activeManager, fromDay, toDay]);

  useEffect(() => {
    setEntries([]);
    setError("");
  }, [activeManager]);

  useEffect(() => {
    void load();
    return () => {
      loadSeq.current++;
      loadAbort.current?.abort();
      loadAbort.current = null;
    };
  }, [load, refreshSeq]);

  const byId = useMemo(() => new Map(entries.map((e) => [e.id, e])), [entries]);
  const todos = useMemo(() => entries.map((e) => entryTodo(e, manager)), [entries, manager]);

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-2" data-testid="personal-calendar">
      {error && (
        <div role="alert" className="flex shrink-0 flex-wrap items-center justify-between gap-2 rounded-card bg-surface px-4 py-3 text-meta text-red shadow-card">
          <span>{t("personal-todos.load_failed", { error })}</span>
          <Button size="sm" tone="secondary" icon="retry" onClick={() => void load()}>
            {t("personal-todos.retry")}
          </Button>
        </div>
      )}
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden rounded-card bg-surface shadow-card">
        <TodoCalendar
          todos={todos}
          lookup={noSessions}
          mode={mode}
          anchor={anchor}
          showDone={showDone}
          selectedId={selectedId}
          onMode={onMode}
          onAnchor={onAnchor}
          onShowDone={setShowDone}
          onOpen={(id) => {
            const entry = byId.get(id);
            if (entry) onOpen(entry);
          }}
          onAdd={onAdd}
          onShowList={onShowList}
          onMove={async (id, patch) => {
            const entry = byId.get(id);
            if (!entry || !(await onMove(entry, patch))) return;
            // saved: drawn where it went until the next read says so too
            setEntries((list) => list.map((e) => (e.id === id ? movedEntry(e, patch) : e)));
          }}
          onToggleDone={(todo, done) => {
            const entry = byId.get(todo.id);
            if (!entry) return;
            // a task with a personal schedule completes on the task: its tick opens it
            if (entry.schedule_only) onOpen(entry);
            else onToggleDone(entry, done);
          }}
        />
      </div>
    </div>
  );
}
