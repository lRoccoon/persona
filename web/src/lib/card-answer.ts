// Answering a card (POST /interactions/{id}/resolve): the card's own buttons (views/chat/Interactions.tsx), Overview's
// quick answers and a system notification's Allow / Deny (lib/notification-answer.ts) go through here, so all check the
// same, send the same and see the one answer on its way for each card.
import { useEffect, useState, useSyncExternalStore } from "react";
import { t } from "../i18n";
import { ApiError, enc, errorText } from "./api";
import { answerLines, endedText, type Resolution, type ResolveResult } from "./answered";
import { fields } from "./elicitation";
import { interactionCanAnswer } from "./format";
import { apiOp } from "./ops";
import { endInteraction, markCardAnswerQueued, getSession, keepDelegated, useStore } from "./store";
import { isSecretHandoff, isSecretRun, secretRunInput } from "./tool-detail";
import { isSessionReview } from "./types";
import { supervisorHeld } from "./supervisor-held";
import type { Interaction } from "./types";

/** Sent (`already`: it had been answered, here or elsewhere), or why not, as a sentence to show. */
export type CardAnswer = { ok: true; already: boolean } | { ok: false; error: string };

/** What a password card (#1137) may send: its own form's answers, a bare decline or an allow with the typed password
 *  alone. Anything else (a quick Allow, a reason, Always allow, hand back, other values) is refused before a request. */
function isSecretRunAnswer(body: Resolution): boolean {
  const keys = Object.keys(body);
  if (body.allow === false) return keys.length === 1;
  const values = (body.values ?? {}) as Record<string, unknown>;
  return body.allow === true && keys.length === 2 && Object.keys(values).length === 1 && typeof values.password === "string" && values.password.trim() !== "";
}

/** What a hand-off card's own approval says on its request, and only there: the hub lets an approval of a hand-off
 *  card through only from a request that declares it (docs/protocol/protocol.md "Secret hand-off cards"). */
const HANDOFF_HEADERS = { "X-Persona-Features": "secret_handoff" };
const ENV_HEADERS = { "X-Persona-Features": "secret_run_env" };

/** Where an answer comes from: the hand-off card's own buttons say so; every other path (Overview, a notification) is
 *  not that card. */
export interface AnswerFrom {
  handoffCard?: boolean;
}

/** A manager work-card answer that sends nothing to the Agent. The server marks built-in and legacy defer choices with
 *  `action: "defer"`; a bare dismiss is the card's hand-back action. Continue, retry and free text still need approve. */
export function workCardLocalResolution(ix: Interaction, body: Resolution): boolean {
  if (ix.kind !== "question" || ix.tool_name !== "persona_triage") return false;
  if (body.dismiss === true) return Object.keys(body).length === 1;
  const entries = Object.entries(body.answers ?? {}).filter(([, answer]) => answer.trim());
  return Object.keys(body).length === 1 && entries.length > 0 && entries.every(([question, answer]) => {
    const q = ix.questions?.find((candidate) => candidate.question === question);
    return q && !q.multi_select && q.options?.some((o) => o.label === answer.trim() && o.action === "defer");
  });
}

/** A review answer is manager-owned too. In particular, Send may explicitly resume a stopped source on the server;
 *  the browser still sends only one of the card's existing option labels, never the report or a reviewer message. */
function sessionReviewResolution(ix: Interaction, body: Resolution): boolean {
  if (!isSessionReview(ix) || Object.keys(body).length !== 1) return false;
  const entries = Object.entries(body.answers ?? {});
  return entries.length === 1 && entries.every(([question, answer]) => {
    const q = ix.questions?.find((candidate) => candidate.question === question);
    return Boolean(q && !q.multi_select && q.options?.some((option) => option.label === answer));
  });
}

/** A property name that holds a credential whatever the form says about it (the hub's secretName, answered.go). */
const secretName = /pass|secret|token|credential|api[_-]?key|private|otp|pin\b/i;

/** The answer as the answered receipt keeps it, as the hub's history keeps it (#1600): each value filled in only by its
 *  key, a secret card's typed text masked, and an MCP form's secret properties (by schema or by name) masked. */
function redacted(ix: Interaction, body: Resolution): Resolution {
  let r = body;
  if (ix.secret && r.text) r = { ...r, text: "<redacted>" };
  if (r.values && typeof r.values === "object") r = { ...r, values: Object.fromEntries(Object.keys(r.values).map((k) => [k, "<redacted>"])) };
  if (r.content && typeof r.content === "object") {
    const secret = new Set(fields(ix.elicitation?.requested_schema).filter((f) => f.secret).map((f) => f.key));
    r = { ...r, content: Object.fromEntries(Object.entries(r.content).map(([k, v]) => [k, secret.has(k) || secretName.test(k) ? "<redacted>" : v])) };
  }
  return r;
}

/** An answer on its way to the hub (apiOp keeps trying through a gap, up to OP_OFFLINE_MS while the hub is away): what
 *  it says, as its receipt will show it (redacted), and how it ends. */
interface Pending {
  body: Resolution;
  shown: Resolution;
  done: Promise<CardAnswer>;
}

/** At most one per occurrence, not just per runtime ID: a replacement may be answered while an older request finishes. */
const pending = new Map<string, Pending>();
const pendingKey = (ix: Interaction) => ix.created_at ? `${ix.id}\n${ix.created_at}` : ix.id;
const watchers = new Set<() => void>();
const changed = () => watchers.forEach((l) => l());

/** Plain JSON answers, equal key by key (in any order). */
function sameAnswer(a: unknown, b: unknown): boolean {
  if (Object.is(a, b)) return true;
  if (!a || !b || typeof a !== "object" || typeof b !== "object" || Array.isArray(a) !== Array.isArray(b)) return false;
  const x = a as Record<string, unknown>;
  const y = b as Record<string, unknown>;
  const keys = Object.keys(x);
  return keys.length === Object.keys(y).length && keys.every((k) => k in y && sameAnswer(x[k], y[k]));
}

/**
 * Answers a card occurrence, once at a time: while an answer to it is on its way, the same answer again shares that request and
 * its result, and a different one is refused without a request. It is not swapped in: a retry keeps its op id and
 * body (an op id with another body is 409 op_id_reused, docs/lessons/web.md #2459), and the first one may have reached
 * the hub already. Once it ends (delivered, refused, or out of time) the card can be answered again.
 */
export function answerCard(ix: Interaction, body: Resolution, from: AnswerFrom = {}): Promise<CardAnswer> {
  // a card a task's supervisor holds is the supervisor's until it passes it up (lib/supervisor-held.ts): no page answers it
  if (supervisorHeld(ix)) return Promise.resolve({ ok: false, error: t("chat-delegate.supervisor_held_refused") });
  if (!interactionCanAnswer(ix, getSession(ix.machine_id, ix.session_id)) && !workCardLocalResolution(ix, body) && !sessionReviewResolution(ix, body)) {
    return Promise.resolve({ ok: false, error: t("chat-interactions.approve_not_allowed") });
  }
  if (isSecretRun(ix) && !isSecretRunAnswer(body)) return Promise.resolve({ ok: false, error: t("chat-interactions.secret_run_card_only") });
  // a hand-off is approved on its card alone; a no goes from anywhere. Explicit env delivery has the same source rule:
  // older specialized clients show no warning and cannot borrow its feature from a quick path.
  const handoff = isSecretHandoff(ix) && body.allow === true;
  if (handoff && !from.handoffCard) return Promise.resolve({ ok: false, error: t("chat-interactions.secret_handoff_card_only") });
  const env = isSecretRun(ix) && secretRunInput(ix.tool_input).delivery === "env" && body.allow === true;
  if (env && !from.handoffCard) return Promise.resolve({ ok: false, error: t("chat-interactions.secret_run_card_only") });
  const key = pendingKey(ix);
  const cur = pending.get(key);
  if (cur) return sameAnswer(cur.body, body) ? cur.done : Promise.resolve({ ok: false, error: t("chat-interactions.answer_pending") });
  const entry: Pending = {
    body,
    shown: redacted(ix, body),
    done: send(ix, body, handoff ? HANDOFF_HEADERS : env ? ENV_HEADERS : undefined).finally(() => {
      if (pending.get(key) !== entry) return;
      pending.delete(key);
      changed();
    }),
  };
  pending.set(key, entry);
  changed();
  return entry.done;
}

const watch = (l: () => void) => {
  watchers.add(l);
  return () => {
    watchers.delete(l);
  };
};

/** The answer on its way for this card, as its receipt will show it (redacted); undefined when there is none. */
export function usePendingAnswer(ix: Interaction): Resolution | undefined {
  const read = () => pending.get(pendingKey(ix))?.shown;
  return useSyncExternalStore(watch, read, read);
}

/** How long an answer goes on its way with the hub connected before its card says so: one delivered at once shows no
 *  line that comes and goes (the button that sent it spins meanwhile). With the hub away it is said at once. */
export const PENDING_LINE_MS = 500;

/**
 * An answer on its way for this card, wherever it was given (the card's buttons, Overview's row, a notification), and
 * the line that says so, the same on the chat's card and Overview's row: "Sending: Allowed", or "Sends when connected:
 * Allowed" while the hub is away. `line` is empty when there is none, and for the first PENDING_LINE_MS online.
 */
export function usePendingLine(ix: Interaction): { pending: boolean; line: string } {
  const answer = usePendingAnswer(ix);
  const offline = useStore((s) => s.conn !== "online");
  const [late, setLate] = useState(false);
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    if (ix.answer_delivery !== "queued" || !ix.answer_queued_at) return;
    setNow(Date.now());
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, [ix.answer_delivery, ix.answer_queued_at]);
  useEffect(() => {
    setLate(false);
    if (!answer) return;
    const timer = setTimeout(() => setLate(true), PENDING_LINE_MS);
    return () => clearTimeout(timer);
  }, [answer]);
  switch (ix.answer_delivery) {
    case "queued": {
      if (!ix.answer_wait_reason && !ix.answer_queued_at) return { pending: true, line: t("chat-interactions.answer_queued") };
      const reasons: Record<string, string> = {
        checking: t("chat-interactions.answer_wait_checking"),
        working: t("chat-interactions.answer_wait_working"), busy: t("chat-interactions.answer_wait_working"),
        delivery_busy: t("chat-interactions.answer_wait_delivery"), transcript_unavailable: t("chat-interactions.answer_wait_record"),
        native_layout: t("chat-interactions.answer_wait_native"), native_unavailable: t("chat-interactions.answer_wait_native"),
        native_changed: t("chat-interactions.answer_wait_changed"), draft: t("chat-interactions.answer_wait_draft"),
        protocol_unsupported: t("chat-interactions.answer_wait_protocol"), older_peer: t("chat-interactions.answer_wait_older"),
        compacting: t("chat-interactions.answer_wait_compacting"), multiple_questions: t("chat-interactions.answer_wait_multiple"),
        protocol_unavailable: t("chat-interactions.answer_wait_connection"),
        claude_hook_unavailable: t("chat-interactions.answer_wait_claude_hook"),
      };
      const reason = reasons[ix.answer_wait_reason ?? ""] ?? t("chat-interactions.answer_wait_working");
      const at = Date.parse(ix.answer_queued_at ?? "");
      const elapsed = Number.isFinite(at) ? t("chat-interactions.answer_wait_elapsed", { seconds: Math.max(0, Math.floor((now - at) / 1000)) }) : "";
      return { pending: true, line: `${reason}${elapsed ? ` ${elapsed}` : ""}` };
    }
    case "unconfirmed": return { pending: true, line: t("chat-interactions.answer_unconfirmed") };
    case "input_draft": return { pending: !!answer, line: t("chat-interactions.answer_draft") };
    case "dialog_open": return { pending: !!answer, line: t("chat-interactions.answer_dialog") };
  }
  if (!answer || !(offline || late)) return { pending: !!answer, line: "" };
  const words = answerLines(ix, answer).map((l) => l.answer).join(t("lib-answered.separator"));
  return { pending: true, line: t(offline ? "chat-interactions.pending_offline" : "chat-interactions.pending_sending", { answer: words }) };
}

/** Ask the existing delivery worker to interrupt; never submit the answer a second time. */
export function interruptCardAnswer(ix: Interaction): Promise<CardAnswer> {
  if (ix.answer_delivery !== "queued" || !ix.can_interrupt_answer) return Promise.resolve({ ok: false, error: t("chat-interactions.answer_unconfirmed") });
  return send(ix, { action: "interrupt_and_deliver" });
}

async function send(ix: Interaction, body: Resolution, headers?: Record<string, string>): Promise<CardAnswer> {
  try {
    // one op id for this answer: sent again through a gap (a hub restart), it is taken once
    const occurrence = ix.created_at ? { "X-Persona-Interaction-Created-At": ix.created_at } : undefined;
    const delivery = ix.can_queue_answer ? { Prefer: "respond-async" } : undefined;
    const res = await apiOp<ResolveResult>(`/interactions/${enc(ix.id)}/resolve`, { method: "POST", json: body,
      headers: delivery || occurrence || headers ? { ...delivery, ...occurrence, ...headers } : undefined });
    if (res?.status === "queued") {
      markCardAnswerQueued(ix);
      return { ok: true, already: false };
    }
    // Answered already (here, its event missed; or elsewhere): the hub says with what, and the card shows that.
    const already = res?.already === true;
    const r: Resolution = already ? (res.resolution ?? {}) : redacted(ix, body);
    // The assistant answered this question first (#544): it shows as its answer, which the user may change.
    if (already && r.answered_by === "assistant" && ix.kind === "question") {
      keepDelegated(ix, r);
      return { ok: true, already };
    }
    // Handed back now, or the hub says it was handed back already: the agent waits on the computer (#4877). A hand back
    // leaves a receipt too, as an answer does: the hub takes no other answer for this card any more, so the card must
    // not just vanish (answered-lookup still counts the agent as waiting).
    const handedBack = already ? res.status === "dismissed" : r.dismiss === true;
    endInteraction(ix.id, { ix, resolution: r, already, handedBack });
    return { ok: true, already };
  } catch (e) {
    if (e instanceof ApiError && e.code === "codex_answer_gone") {
      endInteraction(ix.id, undefined, ix.created_at);
      return { ok: false, error: t("chat-interactions.answer_gone") };
    }
    if (e instanceof ApiError && e.status === 410) {
      endInteraction(ix.id, undefined, ix.created_at); // over (expired, withdrawn, handed back): nothing left to answer
      return { ok: false, error: endedText(e.body.status) };
    }
    if (e instanceof ApiError && e.code === "prompt_changed") return { ok: false, error: t("chat-interactions.prompt_changed") };
    // The hub took the answer and delivers it when the agent is idle; without our respond-async (a card copy without
    // can_queue_answer, or an answer queued already) it says so with 409 answer_queued. Not a failed send (#25302).
    if (e instanceof ApiError && e.code === "answer_queued") {
      markCardAnswerQueued(ix);
      return { ok: true, already: false };
    }
    return { ok: false, error: t("chat-interactions.send_failed", { error: errorText(e) }) };
  }
}
