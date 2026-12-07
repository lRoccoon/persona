// Whether an approval may affect other people or an external system (lib/approval-impact.ts) is read only where an approval card is: the
// Overview's "Needs you" rows, and the chat's own cards, which are lazy already. It loads with the first such row, so its
// rules are not on every first screen (#18057). Until it is in, a row offers nothing to answer in one tap: it never
// shows an Allow that the explanation would have taken away.
import { isCommandPrompt } from "./command-prompt";
import { onDemand } from "./on-demand";
import type { Interaction } from "./types";

export const approvalRules = onDemand(() => import("./approval-impact"));

/** Whether the rules can say anything about `ix`: a tool approval, or a command prompt read off the terminal. */
export function approvalReviewMayApply(ix: Interaction): boolean {
  return ix.kind === "permission" || (ix.kind === "screen" && isCommandPrompt(ix.dialog));
}
