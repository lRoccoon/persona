import { failedLine, type TodayBody } from "../../lib/feed";
import { openTask } from "../../lib/handoff";
import { navigate } from "../../lib/router";
import { useStore } from "../../lib/store";
import { Button } from "../../ui/atoms";
import { formatDate, t } from "../../i18n";
import { requestRunningTray } from "../../lib/direct-waiting";
import { DigestHead, DigestRow, DigestSection } from "./Digest";
import { stateName } from "../../lib/state-labels";

type TodayCardViewProps = {
  body: TodayBody;
  conversation: string;
  /** When the hub wrote the card (its feed item's time), for the head. */
  at?: string;
  /** Each waiting task's question, in `body.waiting`'s order ("" where it has none): read from the store by the wrapper. */
  waitingAsks: string[];
};

/** How many rows a section shows; the rest is a "N more" line (as the brief's sections, which the hub cuts). */
const SECTION_ROWS = 3;

/**
 * The loaded Today card (the card audit's S16, the owner's 2026-12-07 decision): the digest look it shares with a
 * routine's brief (Digest.tsx). Sections for what needs you, what happened since last night, today and messages; one row
 * per thing, the whole row opening it; Prepare and Go through keep their buttons, as they say something to Persona.
 * "N tasks in progress" opens the In progress tray, the one way to the list of running work.
 */
export function TodayCardView({ body, conversation, at, waitingAsks }: TodayCardViewProps) {
  const say = useSayToPersona(conversation);
  const more = (n: number) => (n > 0 ? <div className="py-1 text-label text-ink-2">{t("assistant-tasks.more_asks", { count: n })}</div> : null);
  const open = (id: string) => () => openTask(id);
  const waiting = body.waiting ?? [];
  const review = body.pending_review ?? [];
  const needs = waiting.length + review.length;
  const done = body.done ?? [];
  const failed = body.failed ?? [];
  const failedAll = Math.max(body.failed_total ?? 0, failed.length);
  const meetings = (body.meetings ?? []).slice(0, 3);
  const atMe = body.at_me ?? [];
  const nothing = !needs && !done.length && !failedAll && !body.working && !meetings.length && !atMe.length;
  const needRows = [
    ...waiting.map((w, i) => <DigestRow key={`w:${w.id}`} testId="waiting" mark={{ dot: "bg-status-needs" }} title={w.title} detail={waitingAsks[i] || undefined} at={w.at} open={open(w.id)} />),
    ...review.map((r) => <DigestRow key={`r:${r.id}`} testId="review" mark={{ dot: "bg-attention" }} title={r.title} detail={t("assistant-tasks.today_review_detail")} at={r.at} open={open(r.id)} />),
  ];
  const pastRows = [
    ...failed.map((x) => (
      <DigestRow key={`f:${x.kind}:${x.id}:${x.at}`} testId="failed" mark={{ icon: "stop", tone: "text-attention" }} title={x.title}
        detail={failedLine(x)} at={x.at}
        open={x.kind === "task" ? open(x.id) : () => navigate({ name: "routines" })} />
    )),
    ...done.map((d) => <DigestRow key={`d:${d.id}`} testId="done" mark={{ icon: "check", tone: "text-green" }} title={d.title} at={d.at} open={open(d.id)} />),
  ];
  return (
    <div className="flex flex-col rounded-card bg-surface p-4 shadow-card" data-testid="today-card">
      <DigestHead title={t("assistant-tasks.today_title")} at={at} />
      {nothing && <div className="text-meta text-ink-2">{t("assistant-tasks.today_empty")}</div>}
      {needs > 0 && (
        <DigestSection title={stateName("needs_you")} count={needs} testId="needs">
          {needRows.slice(0, SECTION_ROWS)}
          {more(needRows.length - SECTION_ROWS)}
        </DigestSection>
      )}
      {(done.length > 0 || failedAll > 0) && (
        <DigestSection title={t("assistant-tasks.today_sec_past")} count={done.length + failedAll} testId="past">
          {pastRows.slice(0, SECTION_ROWS)}
          {more(done.length + failedAll - Math.min(pastRows.length, SECTION_ROWS))}
        </DigestSection>
      )}
      {(body.working || meetings.length > 0) ? (
        <DigestSection title={t("assistant-tasks.today_sec_today")} testId="today">
          {!!body.working && (
            <DigestRow testId="working" mark={{ dot: "bg-orange" }} title={t("assistant-tasks.today_working", { count: body.working })}
              open={() => requestRunningTray(conversation)} />
          )}
          {meetings.map((m, i) => {
            const at = formatDate(m.start, { hour: "2-digit", minute: "2-digit" });
            return (
              <DigestRow key={`m:${i}`} testId="meeting" mark={{ icon: "clock", tone: "text-accent" }} title={m.title} detail={at}
                action={<Button onClick={() => say(t("assistant-tasks.prepare_prompt", { time: at, title: m.title }))}>{t("assistant-tasks.prepare")}</Button>} />
            );
          })}
        </DigestSection>
      ) : null}
      {atMe.length > 0 && (
        <DigestSection title={t("assistant-tasks.today_sec_messages")} testId="messages">
          <DigestRow testId="at-me" mark={{ icon: "at", tone: "text-accent" }}
            title={body.unread ? t("assistant-tasks.today_at_me_unread", { count: atMe.length, unread: body.unread }) : t("assistant-tasks.today_at_me", { count: atMe.length })}
            detail={atMe.slice(0, 2).map((c) => (c.preview ? t("assistant-tasks.chat_preview", { name: c.name, preview: c.preview }) : c.name)).join("\n")}
            action={<Button onClick={() => say(t("assistant-tasks.review_prompt"))}>{t("assistant-tasks.review")}</Button>} />
        </DigestSection>
      )}
    </div>
  );
}

/** Says something to Persona in this conversation (the "Today" card's actions). */
function useSayToPersona(conversation: string) {
  const assistant = useStore((s) => s.assistant);
  return (text: string) => {
    const conv = assistant?.conversations.find((c) => c.session_id === conversation);
    if (!conv) return;
    window.dispatchEvent(new CustomEvent("persona:say", { detail: { mid: conv.machine_id, sid: conv.session_id, text } }));
  };
}
