// Pending quotes and comments need their own bar only while composing with them.
import { t } from "../../i18n";
import type { CommentImagePicker, DraftQuote } from "../../lib/drafts";
import { clock } from "../../lib/format";
import { plainMarkdown } from "../../lib/plain-markdown";
import { EASE } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { CommentsChip } from "./CommentCard";

/** "Quoting Persona · 16:45" / "Quoting task "…" · 16:45": who said it, or which task, and when, as far as is known. */
export function quoteSource(q: DraftQuote): string {
  if (q.task) return [t("chat-quote.quoting_task", { title: q.task.title }), clock(q.ts)].filter(Boolean).join(" · ");
  return [q.from ? t("chat-quote.quoting_from", { name: q.from }) : t("chat-quote.quoting"), clock(q.ts)].filter(Boolean).join(" · ");
}

/** The quote waiting above the composer's input. */
export function QuoteBar({ quote, onRemove }: { quote: DraftQuote; onRemove: () => void }) {
  const summary = plainMarkdown(quote.text) || quote.text.trim();
  return (
    <div
      className="flex min-w-0 items-start gap-2 rounded-control bg-inset py-1.5 pr-1 pl-2 shadow-hairline"
      title={quote.task ? `${quote.task.title}\n${quote.text}` : quote.text}
      aria-label={t("chat-quote.quoted_message")}
      style={{ animation: `pop-in 180ms ${EASE} both` }}
    >
      <span aria-hidden className="w-[3px] shrink-0 self-stretch rounded-full bg-accent" />
      <div className="flex min-w-0 flex-1 flex-col gap-0.5 py-px">
        <span className="flex min-w-0 items-center gap-1 text-submeta font-medium whitespace-nowrap text-ink-3">
          <Icon name={quote.task ? "check" : "quote"} size={12} className="shrink-0" />
          <span className="min-w-0 truncate">{quoteSource(quote)}</span>
        </span>
        {summary && <span className="line-clamp-2 text-tree-row leading-[1.5] text-ink-2 [overflow-wrap:anywhere]">{summary}</span>}
      </div>
      <button
        type="button"
        aria-label={t("chat-quote.remove")}
        title={t("chat-quote.remove")}
        onClick={onRemove}
        className="flex size-6 shrink-0 items-center justify-center rounded-full text-ink-3 transition-colors hover:bg-hover-2 hover:text-ink-2"
      >
        <Icon name="x" size={12} stroke={2.4} />
      </button>
    </div>
  );
}

/** The message quote, if any, and the comment previews above the input. */
export function QuoteBars({ draftKey, quotes, onRemove, onAddCommentImages }: {
  draftKey?: string; quotes: readonly DraftQuote[]; onRemove: (id: string) => void; onAddCommentImages?: CommentImagePicker;
}) {
  const messageQuotes = quotes.filter((q) => !q.comment);
  const comments = quotes.filter((q) => q.comment);
  return (
    <div className="relative flex flex-col gap-1.5" data-quotes>
      {messageQuotes.map((q) => (
        <QuoteBar key={q.id} quote={q} onRemove={() => onRemove(q.id!)} />
      ))}
      {comments.length > 0 && <CommentsChip draftKey={draftKey} comments={comments} onRemove={onRemove} onAddImages={onAddCommentImages} />}
    </div>
  );
}
