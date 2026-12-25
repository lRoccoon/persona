// Pure stopped-Agent resume predicates and POST /api/v1/sessions payload builder (#40706), kept free of React/router
// so outbox.ts and session-view.ts can share them without pulling session-view into the shared chunk.
import { isStoppedAgent } from "./format";
import type { OutboxImage } from "./outbox";
import type { Machine, Session } from "./types";

export type TerminalResume = "available" | "no_engine" | "hidden";

export function terminalResume(s: Session | undefined, machine?: Pick<Machine, "engine_hosts">): TerminalResume {
  if (!s || s.unlisted || s.assistant || s.starting || (s.status !== "offline" && s.status !== "interrupted")) return "hidden";
  const agent = (!s.source_kind || s.source_kind === "codex_history") && [undefined, "", "claude", "codex", "traex"].includes(s.agent);
  if (agent && s.agent_surface !== "desktop" && machine?.engine_hosts?.length === 0) return "no_engine";
  return isStoppedAgent(s) ? "available" : "hidden";
}

export function canResumeOnSend(
  s: Session | undefined,
  o: {
    assistant?: boolean;
    offline?: boolean;
    readOnlySession?: boolean;
    archived?: boolean;
    subagent?: boolean;
    machine?: Pick<Machine, "online" | "trust" | "engine_hosts">;
  } = {},
): boolean {
  if (!s || o.assistant || o.offline || o.readOnlySession || o.archived || o.subagent) return false;
  if (s.deleted || s.archived || s.guest || s.is_subagent) return false;
  if (o.machine && (o.machine.online === false || o.machine.trust === "pending")) return false;
  return terminalResume(s, o.machine) === "available";
}

export function resumeMessageBody(
  mid: string,
  sid: string,
  session: Pick<Session, "bypass_pending" | "pending_permission_mode" | "pending_model" | "pending_effort" | "pending_switch"> | undefined,
  msg: { text: string; images: readonly OutboxImage[]; id: string; model?: string },
) {
  return {
    machine_id: mid,
    resume_session_id: sid,
    prompt: msg.text,
    client_msg_id: msg.id,
    images: msg.images.length ? msg.images : undefined,
    permission_mode: session?.bypass_pending ? "bypassPermissions" : session?.pending_permission_mode || undefined,
    model: session?.pending_model?.model || session?.pending_switch?.model || msg.model || undefined,
    effort: session?.pending_effort || session?.pending_model?.effort || session?.pending_switch?.effort || undefined,
  };
}
