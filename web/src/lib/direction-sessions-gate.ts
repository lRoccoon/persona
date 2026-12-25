// Lightweight startup-safe feature gate & eligibility check for direction session filings
// (#11391, #11515, #11516, #22441). Kept separate from `direction-sessions.ts` so the REST
// client, ordering, and standing helpers stay out of the first-screen bundle.
import { useSyncExternalStore } from "react";
import { ApiError, onCredentialChange } from "./api";
import { isBackgroundSupervisor } from "./background-supervisor";
import {
  directionTreeNow,
  leaderDirections,
  taskAgents,
  type DirectionTree,
} from "./direction-tree";
import { getState, hubHas, onHubEvent, useStore } from "./store";
import type { AssistantInfo, Session } from "./types";
import type { Todo } from "./todos";

export const DIRECTION_SESSIONS_FEATURE = "direction_sessions";

/** Codes that `PUT .../direction` and `GET .../directions/{id}` answer 404 with as refusals, not missing routes. */
const NOT_FOUND_CODES = new Set(["session_not_found", "machine_not_found", "direction_not_found"]);

/** True when a 404 or 405 means an older manager does not serve the direction-session routes (not a domain refusal). */
export function isDirectionSessionsRouteMissing(error: unknown): boolean {
  if (!(error instanceof ApiError)) return false;
  if (error.status !== 404 && error.status !== 405) return false;
  return !NOT_FOUND_CODES.has(error.code ?? "");
}

// ── Route-missing fallback until next hello / credential change ─────────────

let routesMissing = false;
const availabilityListeners = new Set<() => void>();
let unwatchHello: (() => void) | null = null;
let unwatchCredential: (() => void) | null = null;

function notifyAvailability() {
  availabilityListeners.forEach((l) => l());
}

export function subscribeDirectionSessionsAvailability(listener: () => void): () => void {
  availabilityListeners.add(listener);
  return () => {
    availabilityListeners.delete(listener);
  };
}

export function isDirectionSessionsMissing(): boolean {
  return routesMissing;
}

/** Hides direction-session entries until the next hub `hello` or sign-in change after a missing-route 404/405. */
export function markDirectionSessionsMissing(): void {
  if (!unwatchHello) unwatchHello = onHubEvent("hello", () => clearDirectionSessionsMissing());
  if (!unwatchCredential) unwatchCredential = onCredentialChange(() => clearDirectionSessionsMissing());
  if (routesMissing) return;
  routesMissing = true;
  notifyAvailability();
}

export function clearDirectionSessionsMissing(): void {
  if (!routesMissing) return;
  routesMissing = false;
  notifyAvailability();
}

/** Clears missing-route state and detaches hub/credential watchers (tests / logout). */
export function resetDirectionSessionsGate(): void {
  unwatchHello?.();
  unwatchHello = null;
  unwatchCredential?.();
  unwatchCredential = null;
  const changed = routesMissing;
  routesMissing = false;
  if (changed) notifyAvailability();
}

/** Whether the hub supports `direction_sessions` and the routes have not answered missing since the last hello. */
export function directionSessionsOn(features: readonly string[] = getState().features): boolean {
  return !routesMissing && hubHas(features as string[], DIRECTION_SESSIONS_FEATURE);
}

/** Reactive feature gate; pass `controlledFeatures` in controlled components/tests to skip the global store. */
export function useDirectionSessionsOn(controlledFeatures?: readonly string[]): boolean {
  const missing = useSyncExternalStore(
    subscribeDirectionSessionsAvailability,
    isDirectionSessionsMissing,
    isDirectionSessionsMissing,
  );
  const storeFeatures = useStore((s) => (controlledFeatures === undefined ? s.features : EMPTY_FEATURES));
  const features = controlledFeatures ?? storeFeatures;
  return !missing && hubHas(features as string[], DIRECTION_SESSIONS_FEATURE);
}

const EMPTY_FEATURES: readonly string[] = [];

// ── Eligibility for "Move to direction…" (aligned with iOS `DirectionFilings.offers`) ──

export interface FileEligibilityFacts {
  features?: readonly string[];
  tree?: DirectionTree | null;
  assistant?: AssistantInfo | null;
  todos?: readonly Todo[];
  sessionsByKey?: ReadonlyMap<string, Session>;
}

function isOpenSupervisedTodo(td: Todo): boolean {
  if (td.done_at || td.cancelled_at || td.done_by === "cancelled") return false;
  return Boolean(td.supervision?.supervisor);
}

function collectTaskFollowers(tree: DirectionTree | null | undefined, todos: readonly Todo[] | undefined): Set<string> {
  const out = new Set<string>();
  if (tree) {
    // Only leader directions' tasks are guaranteed to have a supervisor; an owner's own to-do under the secretary
    // group without a supervisor may still be filed (#11516), while supervised secretary tasks are caught via `todos`.
    for (const d of leaderDirections(tree)) {
      for (const td of d.tasks ?? []) {
        for (const a of taskAgents(td)) {
          out.add(`${a.machine_id}/${a.session_id}`);
        }
      }
    }
  }
  if (todos) {
    for (const td of todos) {
      if (!isOpenSupervisedTodo(td)) continue;
      for (const a of td.agents ?? []) {
        if (!a.released_at && !a.dismissed_at) {
          out.add(`${a.machine_id}/${a.session_id}`);
        }
      }
    }
  }
  return out;
}

function followsSupervisedTask(
  machineId: string,
  sessionId: string,
  session: Session,
  followers: Set<string>,
  sessionsByKey?: ReadonlyMap<string, Session>,
): boolean {
  if (followers.size === 0) return false;
  let sid = sessionId;
  for (let depth = 0; depth < 8; depth++) {
    const key = `${machineId}/${sid}`;
    if (followers.has(key)) return true;
    const current = depth === 0 ? session : sessionsByKey?.get(key);
    let parent = current?.parent_session_id;
    if (!parent) {
      const at = sid.indexOf("@");
      if (at > 0) parent = sid.slice(0, at);
    }
    if (!parent || parent === sid) return false;
    sid = parent;
  }
  return false;
}

/** True when "Move to direction…" should be offered for `session` (matching iOS `DirectionFilings.offers`). */
export function canFileSessionToDirection(session: Session, facts: FileEligibilityFacts = {}): boolean {
  const st = getState();
  const features = facts.features ?? st.features;
  if (!directionSessionsOn(features)) return false;
  if (!session.machine_id || !session.session_id || session.unlisted) return false;
  const tree = facts.tree !== undefined ? facts.tree : directionTreeNow();
  const leaders = leaderDirections(tree);
  if (leaders.length === 0) return false;

  const assistant = facts.assistant !== undefined ? facts.assistant : st.assistant;
  if (assistant?.main && session.session_id === assistant.main) return false;
  if (isBackgroundSupervisor(assistant, session.session_id)) return false;

  const leaderIds = new Set<string>(leaders.map((d) => d.id));
  for (const id of assistant?.leaders ?? []) leaderIds.add(id);
  if (leaderIds.has(session.session_id)) return false;

  const todos = facts.todos ?? st.todos;
  if (session.todo) {
    const linked = todos.find((td) => td.id === session.todo?.id);
    if (linked && isOpenSupervisedTodo(linked)) return false;
  }

  const followers = collectTaskFollowers(tree, todos);
  if (followsSupervisedTask(session.machine_id, session.session_id, session, followers, facts.sessionsByKey)) {
    return false;
  }
  return true;
}
