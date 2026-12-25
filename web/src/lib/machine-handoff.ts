import { closeBusy } from "./agent-archive-state";
import { api, errorText, sessionPath } from "./api";
import type { FeedItem } from "./feed";
import { activityOf, sessionMenuActions } from "./format";
import { ownerHeaders } from "./manager-choice";
import { machineHandoffRequestID, type MachineHandoffRequest, type MachineHandoffRequestID } from "./machine-handoff-wire";
import type { Todo } from "./todos";
import type { Machine, Session } from "./types";

export const MACHINE_HANDOFF_LIMIT = 50;

/** The open to-dos still identify their Agents when a disconnected computer's live session list is unavailable. */
export function offlineHandoffAgents(source: Machine, sessions: readonly Session[], todos: readonly Todo[]): Session[] {
  const byID = new Map(sessions.filter((s) => !!s.todo).map((s) => [s.session_id, s]));
  for (const todo of todos) {
    if (todo.done_at) continue;
    for (const agent of todo.agents ?? []) {
      if (agent.machine_id !== source.id || !agent.session_id || agent.released_at || agent.dismissed_at || byID.has(agent.session_id)) continue;
      byID.set(agent.session_id, {
        machine_id: source.id, session_id: agent.session_id, title: agent.title || todo.title, cwd: agent.cwd || "",
        status: "offline", state: "offline", updated_at: agent.linked_at, todo: { id: todo.id, title: todo.title },
      });
    }
  }
  return [...byID.values()];
}

/** Pick active work by default; leave Agents that need an answer available for inspection. */
export function defaultHandoff(agents: readonly Session[]): Session[] {
  return agents.filter((s) => !!s.todo && ["working", "idle", "unread", "offline"].includes(activityOf(s))).slice(0, MACHINE_HANDOFF_LIMIT);
}

export function newMachineHandoffID(): MachineHandoffRequestID {
  const id = Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, "0")).join("");
  return machineHandoffRequestID(id);
}

export function queueMachineHandoff(request: MachineHandoffRequest, manager?: string): Promise<FeedItem> {
  return api<FeedItem>("/assistant/machine-handoffs", { method: "POST", json: request, headers: ownerHeaders(manager) });
}

// ── stopping idle Agents ──

/** The Agents "Stop idle Agents" stops: finished or idle, with nothing running (no work, question, loop, server or
 *  queued message: lib/agent-archives.ts closeBusy), and closable on their computer. Never one working or needing you. */
export function stoppableAgents(agents: readonly Session[]): Session[] {
  return agents.filter((s) => !s.assistant && (activityOf(s) === "idle" || activityOf(s) === "unread") && !closeBusy(s) && sessionMenuActions(s).includes("close"));
}

export interface StopOutcome {
  session: Session;
  ok: boolean;
  error?: string;
}

/** Stops each Agent in turn through the plain close the web's "Close…" uses for one it cannot archive (`POST
 *  /sessions/{mid}/{sid}/close`: the Agent quits, its conversation stays and the next message resumes it), and says
 *  how each went. One at a time, so a computer under pressure is not asked for all of them at once. */
export async function stopAgents(list: readonly Session[], close: (s: Session) => Promise<unknown> = (s) => api(`${sessionPath(s.machine_id, s.session_id)}/close`, { method: "POST" })): Promise<StopOutcome[]> {
  const out: StopOutcome[] = [];
  for (const s of list) {
    try {
      await close(s);
      out.push({ session: s, ok: true });
    } catch (e) {
      out.push({ session: s, ok: false, error: errorText(e) });
    }
  }
  return out;
}
