import { useMemo } from "react";
import { t } from "../../i18n";
import { backgroundSupervisorTitle } from "../../lib/background-supervisor";
import { conversationPage, conversationRoute } from "../../lib/conversation-page";
import { conversationTitle } from "../../lib/conversations";
import { useCachedDirectionNames } from "../../lib/direction-names";
import { navigate } from "../../lib/router";
import { useStore } from "../../lib/store";
import { findTaskSource, shortSourceName, taskSourceId, type TaskSource } from "../../lib/task-source";
import type { Todo } from "../../lib/todos";
import { cx, pillClass } from "../../ui/atoms";

/** How the source conversation is called: the main chat's and the background supervisor's own names, a direction's name,
 *  else the conversation's title; "Another conversation" when the page knows nothing of it (the Needs you groups' word). */
function sourceName(source: TaskSource): string {
  switch (source.kind) {
    case "main": return t("sidebar.main_chat");
    case "background": return backgroundSupervisorTitle(source.row);
    case "direction": return source.direction!;
    case "conversation": return conversationTitle(source.row!);
    default: return t("assistant-tasks.needs_group_another");
  }
}

/** Every conversation the page can name opens (one with no row on its computer, as a to-do's origin does: the page
 *  asks the hub for it); an unknown one does not. */
function canOpen(source: TaskSource): boolean {
  return source.kind !== undefined;
}

/** The source of `todo` as this conversation's rows see it, or undefined when no label is drawn (see lib/task-source.ts). */
function useTaskSource(todo: Todo | undefined, conversation: string): TaskSource | undefined {
  const id = taskSourceId(todo, conversation);
  const assistant = useStore((s) => s.assistant);
  const useSummaries = useStore((s) => s.features.includes("sessions_list"));
  const summaries = useStore((s) => s.sessionSummaries);
  const byMachine = useStore((s) => s.sessions);
  const directions = useCachedDirectionNames();
  return useMemo(() => {
    if (!id) return undefined;
    // the paged list's window first, then any full row an earlier page left in the store (an archived one, say)
    const loaded = Object.values(byMachine).flat();
    return findTaskSource(id, { main: assistant?.main, backgroundSupervisor: assistant?.background_supervisor, rows: [assistant?.conversations, useSummaries ? summaries : undefined, loaded], directions });
  }, [id, assistant, useSummaries, summaries, byMachine, directions]);
}

/** "from <conversation>" on a task row another conversation opened (#18618): an outline pill lighter than the row's
 *  To-do chip, the name cut at 12 characters with the whole of it as the tooltip. `className` gives it its display
 *  (SOURCE_INLINE or SOURCE_NARROW). It opens that conversation; the row's own click is not run. Like the sidebar's Lark mark it
 *  is a link inside the row's button, so it takes its click and Enter by hand. An unknown conversation's label is words
 *  only; an archived one's is dimmer and opens its archived page. Off the first screen: rows load it with the trays. */
export function TaskSourceLabel({ todo, conversation, className }: { todo: Todo; conversation: string; className?: string }) {
  const source = useTaskSource(todo, conversation);
  const assistant = useStore((s) => s.assistant);
  const byMachine = useStore((s) => s.sessions);
  if (!source) return null;
  const name = sourceName(source);
  // only a conversation's own name is cut; "Another conversation" is the page's word and stays whole
  const label = t("assistant-tasks.source_from", { name: source.kind ? shortSourceName(name) : name });
  const full = t("assistant-tasks.source_from", { name });
  // the shared pill, drawn on the label itself: it is a link, so it cannot be a span inside one (#24888). Its display
  // comes from SOURCE_INLINE / SOURCE_NARROW, which decide whether the row has the width for it beside the title.
  const cls = cx(pillClass({ tone: "outline" }), "max-w-full", source.archived ? "text-ink-3" : "text-ink-2", className);
  if (!canOpen(source)) return <span data-task-source={source.id} title={full} className={cls}>{label}</span>;
  const open = (e: React.SyntheticEvent) => {
    e.preventDefault();
    e.stopPropagation();
    // a known row opens where the rest of the app opens it (a space's track, an Inbox chat on its computer); without
    // one the page asks the hub for the conversation, as for a to-do's origin. The task names no message of the
    // conversation's transcript, so the page opens where it opens.
    const row = source.row;
    if (row?.machine_id) return navigate(conversationRoute(row.machine_id, source.id, byMachine, assistant, row));
    const mid = source.kind === "main" ? assistant?.main_machine_id ?? assistant?.machine_id : undefined;
    navigate(conversationPage(source.id, mid, todo.manager));
  };
  return (
    <span data-task-source={source.id} role="link" tabIndex={0} title={full} aria-label={full} onClick={open}
      onKeyDown={(e) => e.key === "Enter" && open(e)} className={cx(cls, "cursor-pointer hover:bg-hover-2")}>
      {label}
    </span>
  );
}
