// Auto Rename (#32843; the iPhone's, #7430): the Persona server names an Agent session from its conversation when the
// user asks (POST …/autoname, docs/protocol/protocol.md "Naming an Agent on request"). This part is on the first
// screen: whether a session may be named that way, and which sessions are being named right now, so a sidebar row and
// the chat header say "Renaming…" the moment the action is chosen (docs/design/PRINCIPLES.md, principle 7). The request,
// its toasts and Undo load with the action (agent-autoname.ts).
import { useSyncExternalStore } from "react";
import { toast } from "../ui/atoms";
import { errorText } from "./api";
import type { Session } from "./types";

/** The server names Agents on request (hello / health feature): without it no client offers Auto Rename. */
export const AGENT_AUTONAME_FEATURE = "agent_autoname";

const naming = new Set<string>();
const listeners = new Set<() => void>();
const keyOf = (mid: string, sid: string) => `${mid}\n${sid}`;

/** An Agent session the server can name: never one of Persona's own conversations (the server refuses those). */
export function canAutoRename(s: Session, features: readonly string[]): boolean {
  return !s.assistant && !s.unlisted && features.includes(AGENT_AUTONAME_FEATURE);
}

export function agentNaming(mid: string, sid: string): boolean {
  return naming.has(keyOf(mid, sid));
}

/** Marks a session as being named (or done). Only agent-autoname.ts and startAutoRename call it. */
export function setAgentNaming(mid: string, sid: string, on: boolean): void {
  const k = keyOf(mid, sid);
  if (on === naming.has(k)) return;
  if (on) naming.add(k);
  else naming.delete(k);
  listeners.forEach((l) => l());
}

function subscribe(l: () => void) {
  listeners.add(l);
  return () => {
    listeners.delete(l);
  };
}

/** Whether this session is being named now; a row or a header shows "Renaming…" in its title meanwhile. */
export function useAgentNaming(mid: string | undefined, sid: string | undefined): boolean {
  const get = () => Boolean(mid && sid && naming.has(keyOf(mid, sid)));
  return useSyncExternalStore(subscribe, get, get);
}

/** Auto Rename chosen in a menu: "Renaming…" at once, then the request from a chunk of its own. A second choice while
 *  one is out does nothing (the server would share the call anyway). */
export function startAutoRename(s: Session): void {
  const { machine_id: mid, session_id: sid } = s;
  if (agentNaming(mid, sid)) return;
  setAgentNaming(mid, sid, true);
  import("./agent-autoname").then(
    (m) => m.autoRenameAgent(s),
    (e: unknown) => {
      // the code that asks did not load (offline, a new build): nothing was asked
      setAgentNaming(mid, sid, false);
      toast(errorText(e), "error");
    },
  );
}
