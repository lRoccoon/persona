// Just me on the live meeting (docs/web/web.md "Meetings", Just me):
// - Default ("direct") mode: fast independent direct model answers grounded in live captions, auto-explanations,
//   optional follow-up card context, and prior private Q&A history — running in parallel with auto-explainer
//   without queuing behind the main chat.
// - Explicit ("main_chat") mode: keeps reading answers back from the main chat as they are written.
// - Shows ALL private Q&As of the session (no 3-item truncation), hidden entirely when disabled in Settings.
import { useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../../i18n";
import { api, credentialOwner, sessionPath, subscribeCredentialOwner } from "../../../lib/api";
import { navigate, routePath } from "../../../lib/router";
import { listenSession, useStore } from "../../../lib/store";
import type { ItemsPage } from "../../../lib/types";
import { cx, Spinner } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { MEETING_CONVERSATION_FEATURE } from "../meeting-thread";
import { liveClock } from "./meeting-parts";
import { JumpToLatestButton, useAutoScroll } from "./use-auto-scroll";
import {
  askJustMe,
  justMeAnswer,
  justMeAsks,
  justMeRecording,
  retryJustMe,
  subscribeJustMe,
  type JustMeAsk,
  type JustMeRef,
} from "./just-me";
import type { Recording } from "./recorder";

/** The main chat's newest turns read for an answer (used only in main_chat mode). */
const TURNS = "turns=20&fold_work=1&lazy_images=1";
const askOwners = new Map<string, string>();
let askOwnerRecording = "";

function noteAskOwners(owner: string): void {
  const recording = justMeRecording();
  if (recording !== askOwnerRecording) {
    askOwners.clear();
    askOwnerRecording = recording;
  }
  for (const ask of justMeAsks()) {
    if (!askOwners.has(ask.id)) askOwners.set(ask.id, owner);
  }
}

subscribeJustMe(() => noteAskOwners(credentialOwner()));
noteAskOwners(credentialOwner());

/** Just me goes with the meeting conversation (`meeting_conversation`, phase 1): a hub without it has no `…/just-me`. */
export function useJustMeOn(): boolean {
  return useStore((s) => s.features.includes(MEETING_CONVERSATION_FEATURE));
}

const EMPTY_MAIN_CHAT_SIGNATURES: Record<string, string> = {};

/** Compact deterministic signature so content changes of identical length still register. */
function answerTextSignature(text: string | null | undefined): string {
  if (!text) return "";
  let hash = 2166136261;
  for (let i = 0; i < text.length; i++) {
    hash ^= text.charCodeAt(i);
    hash = Math.imul(hash, 16777619);
  }
  return `${text.length}:${hash >>> 0}`;
}

/** Attempt-scoped key matching `useAnswer` for asks whose answers come from main chat. */
function mainChatAnswerKey(ask: JustMeAsk): string {
  if (ask.mode === "direct" || ask.state === "failed") return "";
  const mid = ask.conversation?.machine_id ?? "";
  const sid = ask.conversation?.session_id ?? "";
  const cmid = ask.clientMsgId ?? "";
  return mid && sid && cmid ? `${ask.id}\0${mid}\0${sid}\0${cmid}` : "";
}

export function LiveAsk({
  rec,
  enabled = true,
  mode = "direct",
  followUp,
  onClearFollowUp,
  onAfterSend,
  className,
}: {
  rec: Recording;
  enabled?: boolean;
  mode?: "direct" | "main_chat";
  followUp?: JustMeRef | null;
  onClearFollowUp?: () => void;
  onAfterSend?: () => void;
  className?: string;
}) {
  const asks = useSyncExternalStore(subscribeJustMe, justMeAsks, justMeAsks);
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const recScope = `${owner}\0${rec.id}`;
  const [textState, setTextState] = useState<{ scope: string; value: string }>({ scope: recScope, value: "" });
  const [mainChatAnswers, setMainChatAnswers] = useState<{ scope: string; byKey: Record<string, string> }>(() => ({
    scope: recScope,
    byKey: {},
  }));
  const text = textState.scope === recScope ? textState.value : "";
  const inputRef = useRef<HTMLInputElement>(null);
  const mountedRef = useRef(true);
  const recScopeRef = useRef(recScope);
  recScopeRef.current = recScope;
  const onAfterSendRef = useRef(onAfterSend);
  onAfterSendRef.current = onAfterSend;

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    setTextState((prev) => (prev.scope === recScope ? prev : { scope: recScope, value: "" }));
    setMainChatAnswers((prev) => (prev.scope === recScope ? prev : { scope: recScope, byKey: {} }));
  }, [recScope]);

  const reportMainChatAnswer = useCallback((scope: string, key: string, sig: string) => {
    if (!key || scope !== recScopeRef.current) return;
    setMainChatAnswers((prev) => {
      const base = prev.scope === scope ? prev.byKey : {};
      const current = base[key] ?? "";
      if (current === sig) return prev;
      if (!sig) {
        if (!(key in base)) return prev;
        const next = { ...base };
        delete next[key];
        return { scope, byKey: next };
      }
      return { scope, byKey: { ...base, [key]: sig } };
    });
  }, []);

  noteAskOwners(owner);
  const mine = justMeRecording() === rec.id ? asks.filter((ask) => askOwners.get(ask.id) === owner) : [];
  const activeMainChatAnswers = mainChatAnswers.scope === recScope ? mainChatAnswers.byKey : EMPTY_MAIN_CHAT_SIGNATURES;
  const scrollKey = `${mine.length}:${mine
    .map((a) => {
      const mcKey = mainChatAnswerKey(a);
      const answerSig =
        a.mode === "direct"
          ? answerTextSignature(a.answer)
          : mcKey
            ? (activeMainChatAnswers[mcKey] ?? "")
            : "";
      return `${a.id}:${a.state}:${a.clientMsgId ?? ""}:${answerSig}:${a.error ?? ""}`;
    })
    .join("|")}`;
  const scroll = useAutoScroll({ contentKey: scrollKey, resetKey: recScope, active: enabled });

  useEffect(() => {
    if (followUp && enabled) {
      inputRef.current?.focus();
    }
  }, [followUp, enabled]);

  if (!enabled) return null;

  return (
    <aside
      aria-label={t("recording.meet_ask_title")}
      data-testid="meeting-ask-panel"
      data-mode={mode}
      data-layout="side-chat"
      className={cx("flex min-h-0 min-w-0 flex-col overflow-clip rounded-card border border-line bg-surface shadow-hairline", className)}
    >
      <div className="flex shrink-0 min-w-0 items-center gap-2 border-b border-line bg-inset/40 px-3.5 py-2.5">
        <Icon name="lock" size={13} className="shrink-0 text-ink-3" />
        <h3 className="min-w-0 flex-1 truncate text-card-title font-semibold text-ink">{t("recording.meet_ask_title")}</h3>
        <span className="shrink-0 rounded-full bg-field px-2 py-0.5 text-submeta text-ink-2">
          {mode === "main_chat" ? t("recording.meet_ask_mode_main_chat") : t("recording.meet_ask_mode_direct")}
        </span>
        {mine.length > 0 && (
          <span className="shrink-0 text-label text-ink-3 tabular-nums" data-testid="meeting-ask-count">
            {t("recording.meet_ask_count", { count: mine.length })}
          </span>
        )}
      </div>

      <div className="relative flex min-h-0 flex-1 flex-col bg-inset/25">
        <div
          ref={scroll.scrollRef}
          onScroll={scroll.onScroll}
          data-testid="meeting-ask-list"
          className="min-h-60 max-h-96 flex-1 overflow-y-auto px-3.5 py-3 lg:min-h-0 lg:max-h-none"
        >
          <div ref={scroll.contentRef} className="flex flex-col gap-3">
            {mine.length === 0 ? (
              <p className="py-1 text-meta leading-relaxed text-ink-3">{t("recording.meet_ask_empty")}</p>
            ) : (
              mine.map((a) => (
                <AskRow key={a.id} ask={a} recScope={recScope} onMainChatAnswer={reportMainChatAnswer} />
              ))
            )}
          </div>
        </div>
        <JumpToLatestButton
          visible={scroll.paused}
          hasNew={scroll.hasNew}
          onClick={scroll.jumpToLatest}
          testId="meeting-ask-jump-latest"
        />
      </div>

      <div className="flex shrink-0 flex-col gap-2 border-t border-line bg-surface p-3">
        {followUp?.term && (
          <div
            data-testid="meeting-ask-followup-chip"
            className="flex items-center gap-1.5 rounded-control bg-accent-tint px-2.5 py-1.5 text-label text-accent-ink"
          >
            <Icon name="sparkles" size={12} className="shrink-0" />
            <span className="min-w-0 flex-1 truncate">
              {t("recording.meet_explainer_follow_up_chip", { term: followUp.term })}
              {(followUp.clock || typeof followUp.at === "number") && (
                <span className="ml-1.5 opacity-75 tabular-nums">
                  {followUp.clock || liveClock((followUp.at ?? 0) * 1000)}
                </span>
              )}
            </span>
            {onClearFollowUp && (
              <button
                type="button"
                onClick={onClearFollowUp}
                aria-label={t("recording.meet_explainer_follow_up_clear")}
                className="flex size-5 shrink-0 items-center justify-center rounded-full hover:bg-hover"
              >
                <Icon name="x" size={11} stroke={2.2} />
              </button>
            )}
          </div>
        )}

        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (rec.phase === "starting") return;
            const q = text.trim();
            if (!q) return;
            const ref = followUp ?? undefined;
            const sendScope = recScope;
            const sendOwner = credentialOwner();
            setTextState({ scope: recScope, value: "" });
            onClearFollowUp?.();
            scroll.jumpToLatest();
            void askJustMe(rec.id, q, ref).then(() => {
              if (mountedRef.current && recScopeRef.current === sendScope && credentialOwner() === sendOwner) {
                onAfterSendRef.current?.();
              }
            });
          }}
          className="flex items-center gap-2 rounded-control border border-line bg-inset/40 pl-3 pr-1.5 focus-within:border-accent focus-within:bg-surface"
        >
          <Icon name="lock" size={13} className="shrink-0 text-ink-3" />
          <input
            ref={inputRef}
            value={text}
            onChange={(e) => setTextState({ scope: recScope, value: e.target.value })}
            placeholder={t("recording.meet_ask_placeholder")}
            aria-label={t("recording.meet_ask_placeholder")}
            data-testid="meeting-ask-input"
            maxLength={1000}
            disabled={rec.phase === "starting"}
            className="h-9 min-w-0 flex-1 bg-transparent text-meta text-ink outline-none placeholder:text-ink-3"
          />
          <button
            type="submit"
            disabled={!text.trim() || rec.phase === "starting"}
            aria-label={t("recording.meet_ask_send")}
            title={t("recording.meet_ask_send")}
            data-testid="meeting-ask-send"
            className="flex size-7 shrink-0 items-center justify-center rounded-full text-ink-2 enabled:hover:bg-hover disabled:opacity-40"
          >
            <Icon name="send" size={14} stroke={2.1} />
          </button>
        </form>
      </div>
    </aside>
  );
}

/** The answer to a question that went out to main chat, read from the main chat whenever its transcript grows. */
function useAnswer(ask: JustMeAsk): { text: string | null } | null {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const isDirect = ask.mode === "direct";
  const mid = isDirect ? "" : (ask.conversation?.machine_id ?? "");
  const sid = isDirect ? "" : (ask.conversation?.session_id ?? "");
  const cmid = isDirect ? "" : (ask.clientMsgId ?? "");
  const scope = !isDirect && ask.state !== "failed" && mid && sid && cmid ? `${owner}\0${mid}\0${sid}\0${cmid}` : "";
  const [answerState, setAnswerState] = useState<{ scope: string; value: { text: string | null } | null }>({
    scope,
    value: null,
  });
  const [tick, setTick] = useState(0);
  const answer = scope && answerState.scope === scope ? answerState.value : null;

  useEffect(() => {
    setAnswerState({ scope, value: null });
  }, [scope]);

  useEffect(() => {
    if (!scope || !mid || !sid) return;
    return listenSession(mid, sid, { rev: () => setTick((n) => n + 1) });
  }, [scope, mid, sid]);

  const waiting = Boolean(scope) && !answer?.text;
  useEffect(() => {
    if (!waiting) return;
    let n = 0;
    const id = setInterval(() => (++n > 40 ? clearInterval(id) : setTick((x) => x + 1)), 3000);
    return () => clearInterval(id);
  }, [scope, waiting]);

  useEffect(() => {
    if (!scope || !mid || !sid || !cmid) return;
    let alive = true;
    const requestOwner = credentialOwner();
    const controller = new AbortController();
    api<ItemsPage>(`${sessionPath(mid, sid)}/items?${TURNS}`, { dedupe: false, signal: controller.signal }).then(
      (p) => {
        if (!alive || controller.signal.aborted || credentialOwner() !== requestOwner) return;
        const read = justMeAnswer(p.items ?? [], cmid);
        setAnswerState((prev) => ({
          scope,
          value: keptAnswer(prev.scope === scope ? prev.value : null, read),
        }));
      },
      () => {},
    );
    return () => {
      alive = false;
      controller.abort();
    };
  }, [scope, mid, sid, cmid, tick]);

  return answer;
}

/** A read's answer over the one shown: a read whose newest turns no longer hold the question (a busy main chat
 *  moved past it) keeps what was shown, as does one with fewer words than that. */
export function keptAnswer(was: { text: string | null } | null, read: { text: string | null } | null): { text: string | null } | null {
  if (!read) return was;
  if (was?.text && (!read.text || read.text.length < was.text.length)) return was;
  return read;
}

function AskRow({
  ask,
  recScope,
  onMainChatAnswer,
}: {
  ask: JustMeAsk;
  recScope: string;
  onMainChatAnswer: (scope: string, key: string, sig: string) => void;
}) {
  const mainChatAnswer = useAnswer(ask);
  const mcKey = mainChatAnswerKey(ask);
  const mcSig = mcKey ? answerTextSignature(mainChatAnswer?.text) : "";

  useLayoutEffect(() => {
    if (mcKey) onMainChatAnswer(recScope, mcKey, mcSig);
  }, [onMainChatAnswer, recScope, mcKey, mcSig]);

  const answerText = ask.mode === "direct" ? (ask.answer ?? null) : (mainChatAnswer?.text ?? null);
  const conv = ask.mode === "direct" ? undefined : ask.conversation;
  const resolvedState =
    ask.state === "failed"
      ? "failed"
      : answerText
        ? "answered"
        : ask.state;

  return (
    <div
      data-testid="meeting-ask"
      data-state={resolvedState}
      className="flex flex-col gap-2 text-meta"
    >
      <div className="flex flex-col gap-1 rounded-control bg-field/80 px-3 py-2">
        {ask.ref?.term && (
          <div className="flex items-center gap-1 text-submeta text-accent-ink">
            <Icon name="sparkles" size={10} />
            <span className="truncate">{ask.ref.term}</span>
            {(ask.ref.clock || typeof ask.ref.at === "number") && (
              <span className="opacity-75 tabular-nums">
                {ask.ref.clock || liveClock((ask.ref.at ?? 0) * 1000)}
              </span>
            )}
          </div>
        )}
        <p className="flex items-start gap-1.5 text-ink-2">
          <Icon name="lock" size={12} className="mt-1 shrink-0 text-ink-3" />
          <span className="min-w-0 text-[length:var(--chat-secondary)] font-medium leading-relaxed text-ink">{ask.text}</span>
        </p>
      </div>
      <div className="flex flex-col gap-1.5 rounded-control border border-line/80 bg-surface px-3 py-2.5 shadow-hairline">
        {ask.state === "failed" ? (
          ask.error === "private_ask_disabled" ? (
            <p className="text-label text-ink-3">{t("recording.meet_ask_disabled_notice")}</p>
          ) : (
            <button type="button" onClick={() => void retryJustMe(ask.id)} className="self-start text-label text-orange hover:underline">
              {t("recording.meet_ask_failed")}
            </button>
          )
        ) : answerText ? (
          <>
            <p className="whitespace-pre-wrap text-[length:var(--chat-secondary)] leading-relaxed text-ink">{answerText}</p>
            {ask.model && (
              <span className="self-end text-submeta text-ink-3">{ask.model}</span>
            )}
          </>
        ) : (
          <p className="flex items-center gap-2 text-label text-ink-3">
            <Spinner size={12} />
            {t("recording.meet_ask_thinking")}
          </p>
        )}
        {answerText && conv && (
          <button
            type="button"
            onClick={() => navigate(routePath({ name: "persona", sid: conv.session_id, mid: conv.machine_id }))}
            className="self-start text-label text-accent-ink hover:underline"
          >
            {t("recording.meet_ask_open_chat")}
          </button>
        )}
      </div>
    </div>
  );
}
