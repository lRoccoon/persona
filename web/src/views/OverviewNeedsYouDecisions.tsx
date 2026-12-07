// Overview's cross-direction to-do decisions in the top-level Needs you section: lazy-loaded only when open
// `needs_user` to-do decisions exist so the cold first screen stays under FIRST_SCREEN_BUDGET.
import { useState } from "react";
import { t } from "../i18n";
import { errorText } from "../lib/api";
import { conversationTitle } from "../lib/conversations";
import { useCachedDirectionNames } from "../lib/direction-names";
import { acceptBrief } from "../lib/accept-brief";
import { linkedDecisionEvidence } from "../lib/home-needs-you";
import { defaultManager } from "../lib/manager-choice";
import { href, navigate, onLinkClick, type Route } from "../lib/router";
import { refreshTodos, useStore } from "../lib/store";
import { latestReview } from "../lib/supervision";
import { askOptions, openAsk, type Todo } from "../lib/todos";
import type { Interaction } from "../lib/types";
import { ContextView } from "../ui/ContextView";
import { Button, toast } from "../ui/atoms";
import { RecommendedTag } from "../ui/RecommendedTag";
import { StatusMark } from "../ui/StatusMark";

function requiresDetailReview(todo: Todo): boolean {
  const ask = openAsk(todo);
  if (!ask) return true;
  const openRisk = Boolean(todo.view?.asks?.some((a) => a.risk === "open"));
  return (
    openRisk ||
    ask.why_owner === "irreversible" ||
    ask.why_owner === "visible_to_others" ||
    Boolean(ask.questions?.length) ||
    Boolean(ask.resume_terminal || ask.terminal_option?.trim())
  );
}

function decisionDirectionName(
  todo: Todo,
  directionNames: ReadonlyMap<string, string>,
  conversations: readonly { session_id: string; title?: string }[] | undefined,
): string | undefined {
  const explicit = todo.effective_direction_name?.trim();
  if (explicit) return explicit;
  const id = todo.effective_direction_id?.trim() || todo.direction_id?.trim() || todo.supervision?.supervisor?.trim() || todo.origin?.trim() || "";
  if (!id) return undefined;
  const cached = directionNames.get(id)?.trim();
  if (cached) return cached;
  const row = conversations?.find((c) => c.session_id === id);
  return row ? conversationTitle(row as Parameters<typeof conversationTitle>[0]) : undefined;
}

function OverviewDecisionRow({ todo, interactions }: { todo: Todo; interactions: readonly Interaction[] }) {
  const directionNames = useCachedDirectionNames();
  const conversations = useStore((s) => s.assistant?.conversations);
  const [sending, setSending] = useState<string | null>(null);
  const [answered, setAnswered] = useState<string | null>(null);

  const ask = openAsk(todo);
  const review = latestReview(todo.supervision);
  const direction = decisionDirectionName(todo, directionNames, conversations);
  const evidence = linkedDecisionEvidence(todo, interactions);
  const runQuestion = todo.view?.reason === "agent_asks";
  const detail = runQuestion
    ? evidence[0]?.label
    : ask?.question?.trim() || ask?.verdict?.trim() || review?.reason?.trim() || review?.note?.trim();
  const options = ask ? askOptions(ask) : [];
  const canQuickPick = !runQuestion && Boolean(ask?.asked_at && options.length > 0 && !requiresDetailReview(todo));
  const to: Route = { name: "todos", id: todo.id, ...(todo.manager ? { manager: todo.manager } : {}) };
  const evidenceCards = evidence.map(({ id, label, raw }) => (
    <div key={id} className="mx-3 mb-2">
      {label && label !== detail && <p className="mb-1 text-label text-ink-2">{label}</p>}
      <ContextView raw={raw} />
    </div>
  ));

  const pick = async (option: string) => {
    if (!ask?.asked_at || sending || answered) return;
    setSending(option);
    try {
      const res = await acceptBrief(todo.id, ask.asked_at, { option }, todo.manager || defaultManager());
      setAnswered(res === "handled" ? t("assistant-brief.handled") : res === "recorded" ? t("assistant-brief.recorded_not_delivered") : res === "pending" ? t("assistant-brief.recorded_pending_delivery") : t("assistant-decisionrow.chosen", { option }));
      if (res === "handled") void refreshTodos();
    } catch (e) {
      toast(t("assistant-brief.accept_failed", { error: errorText(e) }), "error");
    } finally {
      setSending(null);
    }
  };

  return (
    <div data-overview-decision={todo.id} className="group/row flex min-w-0 flex-col rounded-card bg-surface shadow-card transition-colors duration-150 hover:bg-hover/60">
      <a href={href(to)} onClick={(e) => onLinkClick(e, to)} className="flex min-w-0 items-start gap-2.5 px-3 py-2.5">
        <span className="mt-1 flex w-4 shrink-0 justify-center">
          <StatusMark state={answered ? "idle" : "needs_you"} finished={Boolean(answered)} />
        </span>
        <span className="min-w-0 flex-1">
          <span className="flex min-w-0 items-center gap-1.5">
            <span className="min-w-0 truncate text-meta font-medium text-ink">{todo.title}</span>
            {direction && (
              <span data-overview-decision-direction className="shrink-0 truncate rounded-full border border-line px-1.5 text-submeta font-medium text-ink-2" title={direction}>
                {direction}
              </span>
            )}
          </span>
          {detail && <span className="mt-0.5 block truncate text-label text-ink-2">{detail}</span>}
        </span>
        {!answered && (
          <span className="inline-flex h-5 shrink-0 items-center rounded-full bg-field px-1.5 text-submeta font-medium whitespace-nowrap text-status-needs-ink">
            {t("assistant-tasks.review_needs_user")}
          </span>
        )}
      </a>
      {runQuestion && evidenceCards}
      <div className="flex flex-wrap items-center gap-1.5 px-3 pb-2 pl-10.5">
        {answered ? (
          <span className="inline-flex items-center gap-1 text-label text-green">
            {answered}
          </span>
        ) : canQuickPick ? (
          <>
            {options.map((opt) => {
              const recommended = Boolean(ask?.recommend && opt.label === ask.recommend);
              return (
                <Button
                  key={opt.label}
                  tone={recommended ? "primary" : "secondary"}
                  busy={sending === opt.label}
                  disabled={sending !== null}
                  onClick={() => void pick(opt.label)}
                  className="max-w-full"
                >
                  <span className="min-w-0 truncate">{opt.label}</span>
                  {recommended && <RecommendedTag />}
                </Button>
              );
            })}
            <Button tone="quiet" disabled={sending !== null} onClick={() => navigate(to)}>
              {t("assistant-brief.open")}
            </Button>
          </>
        ) : (
          <Button tone="secondary" onClick={() => navigate(to)}>
            {t("approval-impact.review")}
          </Button>
        )}
      </div>
      {!runQuestion && evidenceCards}
    </div>
  );
}

export function OverviewNeedsYouDecisions({ todos, interactions = [] }: { todos: readonly Todo[]; interactions?: readonly Interaction[] }) {
  return (
    <>
      {todos.map((todo) => (
        <OverviewDecisionRow key={todo.id} todo={todo} interactions={interactions} />
      ))}
    </>
  );
}

export default OverviewNeedsYouDecisions;
