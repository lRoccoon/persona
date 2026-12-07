// Collapsible summary and localized detail rows for inbox auto-forward audit notices (#19486).
// Loaded lazily when inbox auto-forward feed items appear so the cold first screen stays within FIRST_SCREEN_BUDGET.
import { memo, useContext, useId, useMemo, useState } from "react";
import { field, type FeedItem } from "../../lib/feed";
import { openTask } from "../../lib/handoff";
import { conversationManager } from "../../lib/manager-choice";
import { href, onLinkClick, type Route } from "../../lib/router";
import { useStore } from "../../lib/store";
import { Collapse, cx, Pill } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { formatDate, t } from "../../i18n";
import { HandoffGroupStateContext } from "./Handoff";

export type InboxForwardStatus = "forwarded" | "queued" | "resumed" | "fallback" | "failed" | "unknown";

export interface InboxForwardEntry {
  item: FeedItem;
  status: InboxForwardStatus;
  sender?: string;
  inboxItemId?: string;
  canonicalUrl?: string;
  reason?: string;
  todoId?: string;
}

const KNOWN_STATUSES: ReadonlySet<InboxForwardStatus> = new Set(["forwarded", "queued", "resumed", "fallback", "failed"]);
const AUTO_FORWARD_PREFIX = /^Inbox auto-forward \(([^)]+)\):\s*/;
const RAW_SOURCE_ID = /^[a-z0-9_.-]+:[^\s()]+$/i;
const TRAILING_SOURCE_ID = /^(.*?)\s+\(([a-z0-9_.-]+:[^()\s]+)\)(?:\s+—\s+(.*))?$/i;

function normalizeStatus(raw: string | undefined): InboxForwardStatus {
  const s = raw?.trim().toLowerCase() ?? "";
  return KNOWN_STATUSES.has(s as InboxForwardStatus) ? (s as InboxForwardStatus) : "unknown";
}

function safeHttpUrl(raw: string | undefined): string | undefined {
  const value = raw?.trim();
  if (!value) return undefined;
  return /^https?:\/\//i.test(value) ? value : undefined;
}

/** Extracts structured, human-displayable fields from an inbox auto-forward `routed` feed item, supporting both
 *  structured body fields and historical `Inbox auto-forward (<status>): <url> from <sender> (<id>)` text. */
export function parseInboxAutoForward(item: FeedItem): InboxForwardEntry {
  const text = field(item, "text")?.trim() ?? "";
  const inboxItemId = field(item, "inbox_item")?.trim() || undefined;
  const canonicalUrl = field(item, "canonical_url")?.trim() || undefined;
  let reason = field(item, "reason")?.trim() || undefined;
  const prefixMatch = AUTO_FORWARD_PREFIX.exec(text);
  const status = normalizeStatus(field(item, "todo_forward_status") ?? prefixMatch?.[1]);

  let sender = field(item, "sender")?.trim() || undefined;
  if (!sender && prefixMatch) {
    let rest = text.slice(prefixMatch[0].length).trim();
    if (reason) {
      const suffix = ` — ${reason}`;
      if (rest.endsWith(suffix)) rest = rest.slice(0, -suffix.length).trim();
    }
    if (canonicalUrl && rest.startsWith(canonicalUrl)) {
      rest = rest.slice(canonicalUrl.length).trim();
    }
    const fromMatch = /(?:^|\s)from\s+(.+)$/i.exec(rest);
    let afterFrom = fromMatch ? fromMatch[1]!.trim() : "";
    if (afterFrom) {
      if (inboxItemId) {
        const token = ` (${inboxItemId})`;
        const idx = afterFrom.indexOf(token);
        if (idx >= 0) {
          const tail = afterFrom.slice(idx + token.length).trim();
          if (!reason && tail.startsWith("—")) {
            reason = tail.slice(1).trim() || undefined;
          }
          afterFrom = afterFrom.slice(0, idx).trim();
        }
      } else {
        const m = TRAILING_SOURCE_ID.exec(afterFrom);
        if (m) {
          afterFrom = m[1]!.trim();
          if (!reason && m[3]?.trim()) reason = m[3].trim();
        }
      }
      if (afterFrom && !RAW_SOURCE_ID.test(afterFrom)) sender = afterFrom;
    }
  }

  return {
    item,
    status,
    sender,
    inboxItemId,
    canonicalUrl,
    reason,
    todoId: item.ref || undefined,
  };
}

export function inboxForwardStatusLabel(status: InboxForwardStatus): string {
  switch (status) {
    case "forwarded":
      return t("assistant-tasks.inbox_forward_status_forwarded");
    case "queued":
      return t("assistant-tasks.inbox_forward_status_queued");
    case "resumed":
      return t("assistant-tasks.inbox_forward_status_resumed");
    case "fallback":
      return t("assistant-tasks.inbox_forward_status_fallback");
    case "failed":
      return t("assistant-tasks.inbox_forward_status_failed");
    default:
      return t("assistant-tasks.inbox_forward_status_unknown");
  }
}

function statusTextClass(status: InboxForwardStatus): string {
  if (status === "failed") return "font-medium text-red";
  if (status === "fallback") return "font-medium text-orange";
  return "text-ink-2";
}

export interface InboxForwardSummary {
  headline: string;
  taskCount: number;
  fallbackCount: number;
  failedCount: number;
}

/** Builds the collapsed summary headline and attention counts for a contiguous run of inbox auto-forward notices. */
export function inboxForwardSummary(
  entries: readonly InboxForwardEntry[],
  titleOf: (todoId?: string) => string | undefined,
): InboxForwardSummary {
  const uniqueTaskIds: string[] = [];
  const seen = new Set<string>();
  let fallbackCount = 0;
  let failedCount = 0;
  for (const entry of entries) {
    const key = entry.todoId ?? entry.item.id;
    if (!seen.has(key)) {
      seen.add(key);
      uniqueTaskIds.push(key);
    }
    if (entry.status === "fallback") fallbackCount++;
    else if (entry.status === "failed") failedCount++;
  }
  const taskCount = uniqueTaskIds.length;
  const singleTitle = taskCount === 1 ? titleOf(entries[0]?.todoId) : undefined;
  const headline = singleTitle
    ? t("assistant-tasks.inbox_forward_summary_one_task", { count: entries.length, title: singleTitle })
    : t("assistant-tasks.inbox_forward_summary_tasks", { count: entries.length, tasks: taskCount });
  return { headline, taskCount, fallbackCount, failedCount };
}

function inboxRouteFor(entry: InboxForwardEntry): Route | undefined {
  if (!entry.inboxItemId) return undefined;
  const manager = conversationManager(entry.item.conversation);
  return manager ? { name: "inbox", id: entry.inboxItemId, manager } : { name: "inbox", id: entry.inboxItemId };
}

function rowTime(at: string): string | undefined {
  const ts = Date.parse(at);
  if (!Number.isFinite(ts)) return undefined;
  return formatDate(at, { hour: "2-digit", minute: "2-digit" });
}

function InboxForwardSourceLink({ entry }: { entry: InboxForwardEntry }) {
  const inboxRoute = inboxRouteFor(entry);
  if (inboxRoute) {
    return (
      <a
        data-testid="inbox-forward-source-link"
        href={href(inboxRoute)}
        onClick={(e) => onLinkClick(e, inboxRoute)}
        className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap font-medium text-accent hover:underline"
      >
        <Icon name="inbox" size={12} className="shrink-0" />
        {t("assistant-tasks.inbox_forward_open_message")}
      </a>
    );
  }
  const externalUrl = safeHttpUrl(entry.canonicalUrl);
  if (!externalUrl) return null;
  return (
    <a
      data-testid="inbox-forward-source-link"
      href={externalUrl}
      target="_blank"
      rel="noopener noreferrer"
      className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap font-medium text-accent hover:underline"
    >
      <Icon name="external" size={12} className="shrink-0" />
      {t("assistant-tasks.inbox_forward_open_link")}
    </a>
  );
}

function InboxForwardRow({
  entry,
  title,
  knownTodo,
}: {
  entry: InboxForwardEntry;
  title: string;
  knownTodo: boolean;
}) {
  const time = rowTime(entry.item.at);
  return (
    <div data-testid="inbox-forward-row" data-inbox-forward-status={entry.status} className="flex flex-col gap-1 py-2">
      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
        {knownTodo && entry.todoId ? (
          <button
            type="button"
            data-testid="inbox-forward-task-link"
            onClick={() => openTask(entry.todoId!)}
            className="min-w-0 max-w-full cursor-pointer truncate text-left font-medium text-ink hover:text-accent hover:underline"
          >
            {title}
          </button>
        ) : (
          <span className="min-w-0 max-w-full truncate font-medium text-ink">{title}</span>
        )}
        <Pill tone={entry.status === "failed" ? "red" : entry.status === "fallback" ? "orange" : undefined}>
          {inboxForwardStatusLabel(entry.status)}
        </Pill>
        {entry.sender && (
          <span data-testid="inbox-forward-sender" className="min-w-0 truncate text-ink-2">
            {t("assistant-tasks.inbox_forward_from", { sender: entry.sender })}
          </span>
        )}
        <span className="ml-auto inline-flex shrink-0 items-center gap-2">
          <InboxForwardSourceLink entry={entry} />
          {time && <span className="shrink-0 tabular-nums text-ink-3">{time}</span>}
        </span>
      </div>
      {entry.reason && (
        <p data-testid="inbox-forward-reason" className="min-w-0 break-words text-ink-3">
          {entry.reason}
        </p>
      )}
    </div>
  );
}

/** Collapsible summary capsule for 2+ consecutive inbox auto-forward audit items in Assistant chat. */
export const InboxForwardGroup = memo(function InboxForwardGroup({
  items,
  groupKey,
}: {
  items: readonly FeedItem[];
  groupKey?: string;
}) {
  const groupState = useContext(HandoffGroupStateContext);
  const stateKey = groupKey ? `inbox-forward:${groupKey}` : undefined;
  const [open, setOpen] = useState<boolean>(() => Boolean(stateKey && groupState?.get(stateKey)));
  const listId = useId();
  const entries = useMemo(() => items.map(parseInboxAutoForward), [items]);
  const todoIds = useMemo(
    () => [...new Set(entries.map((e) => e.todoId).filter((id): id is string => Boolean(id)))],
    [entries],
  );
  // Primitive string selector so unrelated store updates never re-render the group.
  const todoMetaKey = useStore((s) =>
    todoIds
      .map((id) => {
        const todo = s.todos.find((x) => x.id === id);
        return todo ? `1:${todo.title}` : "0:";
      })
      .join("\u0000"),
  );
  const todoMeta = useMemo(() => {
    const map = new Map<string, { known: boolean; title?: string }>();
    const parts = todoMetaKey ? todoMetaKey.split("\u0000") : [];
    for (let i = 0; i < todoIds.length; i++) {
      const raw = parts[i] ?? "0:";
      const known = raw.startsWith("1:");
      const title = known ? raw.slice(2) : undefined;
      map.set(todoIds[i]!, { known, title: title || undefined });
    }
    return map;
  }, [todoIds, todoMetaKey]);

  const summary = useMemo(
    () => inboxForwardSummary(entries, (id) => (id ? todoMeta.get(id)?.title : undefined)),
    [entries, todoMeta],
  );

  const toggle = () => {
    setOpen((prev) => {
      const next = !prev;
      if (stateKey && groupState) groupState.set(stateKey, next);
      return next;
    });
  };

  const fallbackTitle = t("assistant-tasks.task_fallback");
  return (
    <div
      data-testid="inbox-forward-group"
      data-inbox-forward-count={entries.length}
      data-inbox-forward-state={open ? "expanded" : "collapsed"}
      className={cx("flex max-w-full flex-col self-start bg-field text-label text-ink-2", open ? "w-full rounded-card" : "rounded-full")}
    >
      <button
        type="button"
        data-testid="inbox-forward-toggle"
        aria-expanded={open}
        aria-controls={open ? listId : undefined}
        onClick={toggle}
        className="flex min-w-0 cursor-pointer items-center gap-1.5 rounded-full px-3 py-1.5 text-left hover:text-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent focus-visible:ring-offset-1"
      >
        <Icon name="send" size={12} className="shrink-0" />
        <span className="flex min-w-0 flex-1 flex-wrap items-center gap-x-1.5 gap-y-0.5">
          <span className="min-w-0 truncate">{summary.headline}</span>
          {summary.failedCount > 0 && (
            <>
              <span aria-hidden className="shrink-0 text-ink-3">·</span>
              <span data-inbox-forward-failed={summary.failedCount} className="shrink-0 whitespace-nowrap font-medium text-red">
                {t("assistant-tasks.inbox_forward_summary_failed", { count: summary.failedCount })}
              </span>
            </>
          )}
          {summary.fallbackCount > 0 && (
            <>
              <span aria-hidden className="shrink-0 text-ink-3">·</span>
              <span data-inbox-forward-fallback={summary.fallbackCount} className="shrink-0 whitespace-nowrap font-medium text-orange">
                {t("assistant-tasks.inbox_forward_summary_fallback", { count: summary.fallbackCount })}
              </span>
            </>
          )}
        </span>
        <Icon
          name="chevronRight"
          size={12}
          stroke={2.2}
          className="shrink-0 text-ink-3 transition-transform duration-200"
          style={{ transform: open ? "rotate(90deg)" : "none" }}
        />
      </button>
      <Collapse open={open} lazy>
        <div id={listId} data-testid="inbox-forward-list" className="flex flex-col divide-y divide-line border-t border-line px-3 pb-1">
          {entries.map((entry) => {
            const meta = entry.todoId ? todoMeta.get(entry.todoId) : undefined;
            return (
              <InboxForwardRow
                key={entry.item.id}
                entry={entry}
                title={meta?.title ?? fallbackTitle}
                knownTodo={Boolean(meta?.known)}
              />
            );
          })}
        </div>
      </Collapse>
    </div>
  );
});

/** Localized single-row capsule for one standalone inbox auto-forward notice in Assistant chat. */
export const InboxForwardLine = memo(function InboxForwardLine({
  item,
  title,
  onOpenTask,
}: {
  item: FeedItem;
  title: string;
  onOpenTask?: () => void;
}) {
  const [open, setOpen] = useState(false);
  const detailId = useId();
  const entry = useMemo(() => parseInboxAutoForward(item), [item]);
  const label = t("assistant-tasks.inbox_forward_single_to", { title });
  const statusLabel = inboxForwardStatusLabel(entry.status);
  const time = rowTime(entry.item.at);
  return (
    <div
      data-testid="inbox-forward-line"
      data-inbox-forward-status={entry.status}
      className={cx("flex max-w-full flex-col self-start bg-field text-label text-ink-2", open ? "w-full rounded-card" : "rounded-full")}
    >
      <div className="flex min-w-0 items-center gap-1.5 px-3 py-1.5">
        <Icon name="send" size={12} className="shrink-0" />
        {onOpenTask ? (
          <button
            type="button"
            data-testid="inbox-forward-task-link"
            onClick={onOpenTask}
            className="min-w-0 shrink cursor-pointer truncate text-left hover:text-ink hover:underline"
          >
            {label}
          </button>
        ) : (
          <span className="min-w-0 shrink truncate">{label}</span>
        )}
        <button
          type="button"
          data-testid="inbox-forward-toggle"
          aria-expanded={open}
          aria-controls={open ? detailId : undefined}
          onClick={() => setOpen((prev) => !prev)}
          className="flex min-w-0 flex-1 cursor-pointer items-center gap-1.5 text-left hover:text-ink"
        >
          <span className="min-w-0 truncate">
            {entry.sender ? `· ${t("assistant-tasks.inbox_forward_from", { sender: entry.sender })} · ` : "· "}
            <span className={statusTextClass(entry.status)}>{statusLabel}</span>
          </span>
          <Icon
            name="chevronRight"
            size={12}
            stroke={2.2}
            className="ml-auto shrink-0 text-ink-3 transition-transform duration-200"
            style={{ transform: open ? "rotate(90deg)" : "none" }}
          />
        </button>
      </div>
      <Collapse open={open} lazy>
        <div id={detailId} data-testid="inbox-forward-detail" className="flex flex-col gap-1.5 border-t border-line px-3 py-2">
          <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
            <Pill tone={entry.status === "failed" ? "red" : entry.status === "fallback" ? "orange" : undefined}>
              {statusLabel}
            </Pill>
            {entry.sender && (
              <span data-testid="inbox-forward-sender" className="min-w-0 truncate text-ink">
                {t("assistant-tasks.inbox_forward_from", { sender: entry.sender })}
              </span>
            )}
            <span className="ml-auto inline-flex shrink-0 items-center gap-2">
              <InboxForwardSourceLink entry={entry} />
              {time && <span className="shrink-0 tabular-nums text-ink-3">{time}</span>}
            </span>
          </div>
          {entry.reason && (
            <p data-testid="inbox-forward-reason" className="min-w-0 break-words text-ink-3">
              {entry.reason}
            </p>
          )}
        </div>
      </Collapse>
    </div>
  );
});
