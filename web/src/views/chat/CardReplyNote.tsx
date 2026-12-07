// A message sent from a card, drawn without a big bubble (plan B, docs/assistant/assistant-views.md "Card replies in
// the chat"): right under the card it answers, one quiet line ("Chosen · Show full text"); anywhere else (an older card
// answered later, the card on a page not loaded), a one-line receipt on the right that names what was chosen and goes
// back to the card when it is loaded. Either opens to the whole text the hub sent and the form's values. Only how it
// is drawn changes: the message, what the model reads and what chat search finds stay the hub's text.
import { useId, useState } from "react";
import type { CardReply } from "../../lib/assistant-card-actions";
import { cardReplySummary } from "../../lib/card-reply-place";
import { getSession } from "../../lib/store";
import { Collapse, cx } from "../../ui/atoms";
import { DisclosureChevron } from "../../ui/Disclosure";
import { Icon } from "../../ui/icons";
import { scrollBehavior } from "../../ui/stream/motion";
import { PathText } from "../../ui/PathLinks";
import { t } from "../../i18n";

/** Scroll the chat to the card a reply answered (its `data-card-key`); false when it is not on the page. */
export function revealCard(view: string, doc: Document = document): boolean {
  const key = typeof CSS !== "undefined" && CSS.escape ? CSS.escape(view) : view.replace(/["\\]/g, "\\$&");
  const el = doc.querySelector<HTMLElement>(`[data-card-key="${key}"]`);
  if (!el) return false;
  el.scrollIntoView?.({ block: "center", behavior: scrollBehavior() });
  el.setAttribute("data-card-revealed", "");
  setTimeout(() => el.removeAttribute("data-card-revealed"), 1600);
  return true;
}

export function CardReplyNote({ reply, attached, loaded, mid, sid }: {
  reply: CardReply; attached: boolean; loaded: boolean; mid: string; sid: string;
}) {
  const [open, setOpen] = useState(false);
  const panel = useId();
  const summary = cardReplySummary(reply.text, reply.values);
  const values = Object.entries(reply.values);
  const detail = (
    <Collapse open={open} lazy>
      <div id={panel} className={cx("mt-1 flex max-w-full flex-col gap-1.5 rounded-card border border-line bg-inset/60 px-3 py-2 text-meta leading-[1.5] text-ink", attached ? "self-start" : "self-end")} data-card-reply-detail>
        {reply.text && <div className="whitespace-pre-wrap [overflow-wrap:anywhere]"><PathText text={reply.text} mid={mid} cwd={getSession(mid, sid)?.cwd} /></div>}
        {values.length > 0 && (
          <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-0.5 border-t border-line pt-1.5 text-label" data-card-reply-values>
            {values.map(([name, value]) => (
              <div key={name} className="contents">
                <dt className="text-ink-3">{name}</dt>
                <dd className="whitespace-pre-wrap [overflow-wrap:anywhere] text-ink-2">{value || "—"}</dd>
              </div>
            ))}
          </dl>
        )}
      </div>
    </Collapse>
  );
  const toggle = { "aria-expanded": open, "aria-controls": panel, onClick: () => setOpen((o) => !o) };
  if (attached) {
    return (
      <div className="-mt-2 flex w-full min-w-0 flex-col items-start" data-card-reply="attached" data-card-view={reply.view}>
        <button type="button" {...toggle} title={summary}
          className="touch-hit flex h-5 max-w-full min-w-0 items-center gap-1 rounded-chip text-label leading-5 whitespace-nowrap text-ink-3 transition-colors hover:text-ink-2 focus-visible:outline-2 focus-visible:outline-accent">
          <Icon name="check" size={12} stroke={2.4} className="shrink-0 text-accent" />
          <span className="shrink-0">{t("ui-assistantcard.reply_chosen")}</span>
          <span aria-hidden="true">·</span>
          <span className="shrink-0">{t(open ? "ui-disclosure.show_less" : "ui-disclosure.full_text")}</span>
          <DisclosureChevron open={open} size={10} className="shrink-0" />
        </button>
        {detail}
      </div>
    );
  }
  return (
    <div className="ml-auto flex max-w-[min(100%,488px)] min-w-0 flex-col items-end pl-[12%]" data-card-reply="receipt" data-card-view={reply.view}>
      <div className="flex max-w-full min-w-0 items-center gap-1">
        <button type="button" {...toggle} title={summary}
          className="touch-hit flex h-7 max-w-full min-w-0 items-center gap-1.5 rounded-full border border-line bg-user-bubble/70 px-3 text-label leading-none whitespace-nowrap text-ink-2 transition-colors hover:text-ink focus-visible:outline-2 focus-visible:outline-accent">
          <Icon name="check" size={12} stroke={2.4} className="shrink-0 text-accent" />
          <span className="shrink-0">{t("ui-assistantcard.reply_receipt")}</span>
          {summary && <span aria-hidden="true" className="shrink-0">·</span>}
          {summary && <span className="min-w-0 truncate text-ink" data-card-reply-summary>{summary}</span>}
          <Icon name="chevron" size={11} stroke={2.2} className={cx("shrink-0 transition-transform", open && "rotate-180")} />
        </button>
        {loaded && (
          <button type="button" onClick={() => revealCard(reply.view)} aria-label={t("ui-assistantcard.reply_go_to_card")} title={t("ui-assistantcard.reply_go_to_card")}
            className="touch-hit flex size-7 shrink-0 items-center justify-center rounded-full text-ink-3 transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-accent" data-card-reply-jump>
            <Icon name="arrowUp" size={13} stroke={2.2} />
          </button>
        )}
      </div>
      {detail}
    </div>
  );
}
