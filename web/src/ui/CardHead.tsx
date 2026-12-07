// One shell for the cards that wait on the owner (the card audit's P1, the owner's 2026-12-06 decision; DESIGN_SYSTEM
// 4.8): a head that says what the card waits on you for and what it is about, the one question it asks, and its content
// in neutral blocks. Colour stays for state (sent green, failed red), never to make a block look more urgent. The
// assistant's plan card, its reply drafts and an Inbox item's write-back draw it; an Agent's card is `Card`
// (views/chat/Interactions.tsx), whose head reads the same.
import type { ReactNode } from "react";
import { cx } from "./atoms";
import { RecommendedTag } from "./RecommendedTag";
import { StatusMark } from "./StatusMark";

/**
 * What the card waits on you for (`word`: "Plan awaiting approval", "Waiting for your reply") after the needs-you mark,
 * then what it is about (`name`). A name that is the card's content (a plan, a task) shares the word's line and is cut
 * when long; a name that is who or what it comes from (a reply's sender and chat, an Inbox item's title) is how you tell
 * one card from another, so it has a line of its own, whole (`nameLine`). `right`: the source or a link, at the line's end.
 * `settled`: the card no longer waits on you (sent, handled elsewhere): its word in plain ink, without the needs-you mark.
 * `onName`: the name opens what it names (a decision's task); `nameTitle` says so on hover.
 */
export function CardHead({ word, name, nameLine = false, right, id, settled = false, onName, nameTitle }: { word: string; name?: string; nameLine?: boolean; right?: ReactNode; id?: string; settled?: boolean; onName?: () => void; nameTitle?: string }) {
  return (
    <div className="flex min-w-0 flex-col gap-0.5" data-card-head>
      <div className={cx("flex min-w-0 items-center gap-1.5 text-submeta font-medium", settled ? "text-ink-2" : "text-status-needs-ink")}>
        {!settled && <StatusMark state="needs_you" size="sm" label={false} />}
        <span id={id} className="shrink-0">{word}</span>
        {name && !nameLine && (
          <>
            <span aria-hidden className="shrink-0 text-ink-3">·</span>
            {onName
              ? <button type="button" data-card-source onClick={onName} title={nameTitle ?? name} className="block min-w-0 flex-1 truncate text-left font-normal text-ink-2 hover:underline">{name}</button>
              : <span data-card-source title={name} className="min-w-0 truncate font-normal text-ink-2">{name}</span>}
          </>
        )}
        {right && <span className="ml-auto flex shrink-0 items-center font-normal text-ink-2">{right}</span>}
      </div>
      {name && nameLine && <div data-card-source className="text-label font-medium text-ink-2 [overflow-wrap:anywhere]">{name}</div>}
    </div>
  );
}

/** The one question the card asks ("Start these 2 tasks?", "Reply like this?"). */
export function CardQuestion({ children, id }: { children: ReactNode; id?: string }) {
  return <div id={id} className="text-card-title font-semibold text-ink [overflow-wrap:anywhere]">{children}</div>;
}

/**
 * A block of the card's content under a small label: what they said, what goes out. Neutral, as every card's blocks are;
 * `tone` only for what already happened (`sent`) or what no longer waits (`settled`).
 */
export function CardBlock({ label, labelId, tone = "neutral", children, className }: { label?: ReactNode; labelId?: string; tone?: "neutral" | "sent" | "settled"; children: ReactNode; className?: string }) {
  return (
    <div className={cx("flex min-w-0 flex-col gap-1 rounded-control px-3 py-2.5", tone === "sent" ? "bg-green-tint" : tone === "settled" ? "bg-field" : "bg-inset", className)} data-card-block>
      {label && <div id={labelId} className={cx("flex min-w-0 items-center gap-1 text-label font-semibold", tone === "sent" ? "text-green" : "text-ink-2")}>{label}</div>}
      {children}
    </div>
  );
}

/**
 * One answer as a row, in the decision card's shape: what it is, then what follows from it; 44 px, the recommended one
 * ringed. For a card whose answers are a few named choices (an acceptance's Pass and Return). `onFill`: the card itself
 * is drawn on the row's fill inside another surface, so its rows are the surface (DESIGN_SYSTEM, the task decision card).
 */
export function CardOption({ label, detail, recommended = false, busy = false, disabled = false, onClick, testId, onFill = false }: { label: string; detail?: string; recommended?: boolean; busy?: boolean; disabled?: boolean; onClick: () => void; testId?: string; onFill?: boolean }) {
  return (
    <button
      type="button"
      data-card-option
      data-testid={testId}
      disabled={disabled || busy}
      aria-busy={busy || undefined}
      onClick={onClick}
      className={cx(
        "flex min-h-11 w-full min-w-0 items-center gap-2.5 rounded-control px-3 py-1.5 text-left transition-colors enabled:hover:bg-hover disabled:opacity-45",
        onFill ? "bg-surface" : "bg-field",
        recommended && "ring-2 ring-inset ring-status-needs",
      )}
    >
      <span className="flex min-w-0 flex-1 flex-wrap items-baseline gap-x-2.5">
        <span className="shrink-0 text-meta font-semibold whitespace-nowrap">
          {label}
          {recommended && <RecommendedTag />}
        </span>
        {detail && <span className="min-w-0 grow text-label text-ink-2 [overflow-wrap:anywhere]">{detail}</span>}
      </span>
    </button>
  );
}
