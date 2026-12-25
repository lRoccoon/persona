// Lightweight startup-safe eligibility check for direction conversation handoff (#32597).
// Kept separate from `direction-handoff.ts` so the REST client and target-filtering helpers
// stay out of the first-screen bundle.
import { isBackgroundSupervisor } from "./background-supervisor";
import { sameManager } from "./manager-choice";
import type { AssistantInfo, Session } from "./types";

export interface DirectionHandoffEligibilityOptions {
  assistant?: Pick<AssistantInfo, "main" | "background_supervisor" | "leaders" | "manager"> | null;
  main?: boolean;
  leader?: boolean;
  builtIn?: boolean;
  external?: boolean;
  readOnly?: boolean;
}

/** Whether `session` is an active conversation-backed direction that can be handed off. */
export function canHandoffDirection(
  session: Session | null | undefined,
  opts: DirectionHandoffEligibilityOptions = {},
): boolean {
  if (!session || !session.session_id || opts.readOnly || opts.main || opts.builtIn || opts.external) {
    return false;
  }
  const assistant = opts.assistant;
  if (assistant && (session.session_id === assistant.main || isBackgroundSupervisor(assistant, session.session_id))) {
    return false;
  }
  const isLeader = opts.leader ?? Boolean(assistant?.leaders?.includes(session.session_id));
  if (!isLeader) return false;
  if (session.assistant === false || session.archived || session.deleted || session.unlisted || session.space || session.is_subagent) {
    return false;
  }
  if (session.manager && assistant?.manager && !sameManager(session.manager, assistant.manager)) {
    return false;
  }
  return true;
}
