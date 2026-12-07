import { isObject } from "./extension-ui-read";
import { sameManager } from "./manager-choice";
import { decisionDismissed, reviewState } from "./supervision";
import { byTime } from "./times";
import { isCancelled, openAsk, type Todo } from "./todos";
import type { Interaction } from "./types";

/** Resolve evidence through the hub's projected ask ID, within the to-do's manager. */
export function linkedDecisionEvidence(todo: Todo, interactions: readonly Interaction[]) {
  return (todo.view?.asks ?? []).flatMap((ask) => {
    if (!ask.interaction) return [];
    const interaction = interactions.find((ix) => ix.kind === "question" && ix.id === ask.interaction && sameManager(ix.manager, todo.manager));
    const raw = interaction?.context_view;
    if (!isObject(raw) || typeof raw.fallback !== "string" || !raw.fallback.trim()) return [];
    return [{ id: ask.id, label: ask.text || interaction?.questions?.[0]?.question, raw }];
  });
}

/** Open cross-direction to-do decisions waiting on the owner (`needs_user` / decide / cannot), longest waiting first. */
export function homeNeedsYouDecisions(todos: readonly Todo[], interactions: readonly Interaction[] = []): Todo[] {
  const since = (t: Todo) => openAsk(t)?.asked_at || t.supervision?.reviews?.at(-1)?.at || t.updated_at || t.created_at;
  return todos
    .filter((t) => {
      if (t.done_at || isCancelled(t) || decisionDismissed(t)) return false;
      const a = openAsk(t);
      const ok = reviewState(t) === "needs_user" || a?.outcome === "decide" || a?.outcome === "cannot";
      const v = t.view;
      if (!v) return ok;
      if (v.section !== "needs_you") return false;
      if (v.reason === "agent_asks") return linkedDecisionEvidence(t, interactions).length > 0;
      return ok || v.reason === "owner_decides";
    })
    .sort((a, b) => byTime(since(a), since(b)) || a.id.localeCompare(b.id));
}
