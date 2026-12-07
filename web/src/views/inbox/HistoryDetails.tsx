// What one record of the Inbox History tab says, without leaving the list (#23839, the design the owner approved on
// 2026-12-06): a panel at the right of the list on a wide screen, the phone's sheet on a narrow one. It says when the
// record happened, where its card was answered and where it came from, then the questions and their answers, and for
// a permission card what was asked as it came, with a way to copy it. The ways out of the list (the conversation, the
// to-do) are its footer, the same two the row's ⋯ menu has.
import { t } from "../../i18n";
import { whenExact } from "../../lib/format";
import { historyTone } from "../../lib/inbox-history";
import type { UnifiedNotificationItem, UnifiedNotificationLink } from "../../lib/notifications-timeline";
import { navigate } from "../../lib/router";
import { useMedia } from "../../lib/viewport";
import { Button, copyText, cx, Dialog, IconButton } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { SHEET_QUERY } from "../../ui/overlay";
import { answeredViaText, itemTitle, linkLabel, stateWord, Tile } from "./HistoryRow";

function Facts({ item }: { item: UnifiedNotificationItem }) {
  const via = answeredViaText(item);
  const result = item.kind === "interaction" && !item.answers?.length ? stateWord(item) : "";
  const rows: [string, string][] = [
    [t("notifications.details_when"), whenExact(item.at)],
    ...(via ? ([[t("notifications.details_answered_where"), via]] as [string, string][]) : []),
    ...(item.sourceLabel?.trim() ? ([[t("notifications.details_from"), item.sourceLabel.trim()]] as [string, string][]) : []),
    ...(result ? ([[t("notifications.details_result"), result]] as [string, string][]) : []),
  ];
  return (
    <dl data-history-facts className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1.5 text-label">
      {rows.map(([name, value]) => (
        <div key={name} className="col-span-2 grid grid-cols-subgrid">
          <dt className="text-ink-3">{name}</dt>
          <dd className="min-w-0 break-words text-ink">{value}</dd>
        </div>
      ))}
    </dl>
  );
}

function Answers({ item }: { item: UnifiedNotificationItem }) {
  if (!item.answers?.length) return null;
  return (
    <div data-history-answers className="flex flex-col gap-3">
      {item.answers.map((pair) => (
        <div key={pair.label} className="min-w-0">
          <p className="break-words text-label text-ink-2">{pair.label}</p>
          {pair.answer && (
            <p className="mt-1 flex min-w-0 items-start gap-1.5 break-words text-meta text-ink">
              <Icon name="check" size={13} stroke={2.4} className="mt-0.5 shrink-0 text-green" />
              <span className="min-w-0">{pair.answer}</span>
            </p>
          )}
        </div>
      ))}
    </div>
  );
}

/** What a permission card asked for, as it came: open, because reading it is what this panel is for. */
function Raw({ raw }: { raw: string }) {
  return (
    <div className="min-w-0">
      {/* #25169: the label and Copy stay pinned to the details scroll area while a long raw payload passes under. */}
      <div className="code-sticky-head bg-surface flex items-center justify-between gap-2">
        <p className="text-label text-ink-3">{t("notifications.details_raw")}</p>
        <IconButton
          icon="copy"
          label={t("notifications.details_copy")}
          size={24}
          iconSize={13}
          onClick={() => void copyText(raw, { done: t("notifications.details_copied"), failed: t("notifications.details_copy_failed") })}
        />
      </div>
      <pre data-history-raw className="mt-1 overflow-x-auto rounded-control bg-inset px-2.5 py-2 font-mono text-label whitespace-pre-wrap text-ink-2">{raw}</pre>
    </div>
  );
}

function Ways({ item, onClose }: { item: UnifiedNotificationItem; onClose: () => void }) {
  const links = [item.primaryLink, item.secondaryLink].filter((l): l is UnifiedNotificationLink => Boolean(l));
  if (links.length === 0) return null;
  return (
    <>
      {links.map((link, i) => (
        <Button
          key={link.kind}
          size="sm"
          tone={i === 0 ? "secondary" : "quiet"}
          onClick={() => {
            onClose();
            navigate(link.route);
          }}
        >
          {linkLabel(link)}
        </Button>
      ))}
    </>
  );
}

function Body({ item }: { item: UnifiedNotificationItem }) {
  const said = item.summary || item.outcomeText;
  // Not the same words twice. A card's summary is read out of what it asked (the command, the path, the prompt), so
  // the card as it came says it again right below; the answers say the outcome again the same way.
  const words = (item.outcomeText && item.answers?.length) || (item.summary && item.raw) ? undefined : said;
  return (
    <div className="flex min-w-0 flex-col gap-3.5">
      <Facts item={item} />
      {words && <p data-history-said className="min-w-0 break-words text-meta text-ink">{words}</p>}
      <Answers item={item} />
      {item.raw && <Raw raw={item.raw} />}
    </div>
  );
}

/** The record on show beside the list, or in the phone's sheet. */
export function HistoryDetails({ item, onClose }: { item: UnifiedNotificationItem; onClose: () => void }) {
  const sheet = useMedia(SHEET_QUERY);
  const tone = historyTone(item);
  const word = stateWord(item);
  const title = itemTitle(item);
  const head = (
    <span className="flex min-w-0 items-center gap-2.5">
      <Tile tone={tone} icon="history" />
      <span className="line-clamp-2 min-w-0 flex-1 break-words text-card-title font-semibold text-ink">{title}</span>
      {word && <span data-history-state className={cx("shrink-0 rounded-chip bg-field px-1.5 py-0.5 text-label", tone === "failed" ? "text-red" : tone === "ok" ? "text-green" : "text-ink-3")}>{word}</span>}
    </span>
  );
  if (sheet) {
    return (
      <Dialog open onClose={onClose} title={head} footer={<Ways item={item} onClose={onClose} />}>
        <div data-history-details={item.id}>
          <Body item={item} />
        </div>
      </Dialog>
    );
  }
  return (
    <aside
      data-history-details={item.id}
      aria-label={t("notifications.details_label")}
      className="absolute inset-y-0 right-0 z-20 flex w-95 flex-col border-l border-line bg-surface shadow-overlay"
    >
      {/* a page's top bar, by the one rule every header keeps: 56 px, px-3 (views/page-top-bar.lint.test.ts) */}
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line px-3">
        {head}
        <IconButton icon="x" label={t("common.close")} size={28} iconSize={15} onClick={onClose} />
      </header>
      <div className="min-h-0 flex-1 overflow-y-auto px-4 py-3.5">
        <Body item={item} />
      </div>
      <footer className="flex shrink-0 gap-2 border-t border-line px-4 py-3">
        <Ways item={item} onClose={onClose} />
      </footer>
    </aside>
  );
}
