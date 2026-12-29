// Pure Agent archive state and offer predicates kept separate from lib/agent-archives.ts so first-screen chunks do not
// pull archive action toasts, API helpers, or lib-agent-archives.* i18n strings into FIRST_SCREEN_BUDGET.
import { useSyncExternalStore } from "react";
import { activityOf, sessionDeletable, stateOf } from "./format";
import { getState, upsertSession, useStore } from "./store";
import { isBlockingBackground } from "./types";
import type { Session } from "./types";

/** The hub's features (hello): archives at all, and "Archive and close" with them. */
export const AGENT_ARCHIVES_FEATURE = "agent_session_archives";
export const AGENT_ARCHIVE_CLOSE_FEATURE = "agent_session_archive_close";

/** A blocked external Claude session with no pending interaction or way to answer, matching the manager's rule. */
export function isUnanswerableClaudeBg(s: Session): boolean {
  return (s.source_kind === "claude_bg" || s.source_kind === "claude_cli") && s.status === "blocked" && (s.pending_interactions ?? 0) === 0 &&
    !s.capabilities?.terminal && !s.capabilities?.approve;
}

/** Busy as the manager counts it for an archive (agent_archives.go agentArchiveBusy): working, starting, waiting for an
 *  answer, background work, running subagents or workflows. Awaiting the user's reply is not busy. */
export function archiveBusy(s: Session): boolean {
  const st = activityOf(s);
  const unanswerable = isUnanswerableClaudeBg(s);
  return Boolean(
    s.starting || s.status === "working" || st === "working" ||
      (!unanswerable && (s.status === "blocked" || st === "needs_you")) ||
      s.background_working || s.background_waiting || (s.pending_interactions ?? 0) > 0 ||
      s.background?.some(isBlockingBackground) || (s.background_count ?? 0) > 0 ||
      (s.running_subagents ?? 0) > 0 || s.subagents?.some((x) => x.running) ||
      (s.running_workflows ?? 0) > 0 || s.workflows?.some((x) => x.running),
  );
}

/** Busy for closing (agent_archive_close.go agentCloseBusy): also blocked/waiting, a /loop, queued messages, or a server it runs. */
export function closeBusy(s: Session): boolean {
  return archiveBusy(s) || s.status === "blocked" || stateOf(s) === "needs_you" || Boolean(s.loop) || (s.queued?.length ?? 0) > 0 || (s.ports?.length ?? 0) > 0;
}

/** "ok": offered; "busy": shown disabled with why; "no": not offered. */
export type ArchiveOffer = "ok" | "busy" | "no";

/** What a session's menus offer: Archive, and Archive and close. */
export function archiveOffers(s: Session, features: readonly string[]): { archive: ArchiveOffer; close: ArchiveOffer } {
  if (s.assistant || s.archived || s.unlisted || !features.includes(AGENT_ARCHIVES_FEATURE)) return { archive: "no", close: "no" };
  const archive: ArchiveOffer = archiveBusy(s) ? "busy" : "ok";
  const agent = s.agent ?? "";
  const resumable = agent === "" || agent === "claude" || ((agent === "codex" || agent === "traex") && Boolean(s.started_by_persona));
  const agy = agent === "agy" && (!s.source_kind || (s.source_kind === "runtime" && s.capabilities?.close === true));
  const open = activityOf(s) !== "offline" && s.status !== "offline" && !s.start_error;
  const closable = features.includes(AGENT_ARCHIVE_CLOSE_FEATURE) && (agy || (!s.source_kind && resumable)) && open;
  return { archive, close: !closable ? "no" : closeBusy(s) ? "busy" : "ok" };
}

// An old inventory can retain the original pane after a refused start. A pane ID alone does not establish a running Agent.
export function isUntouchedStart(s: Session): boolean {
  return s.started_by_persona === true && s.status === "unknown" && (!s.state || s.state === "unknown") &&
    (!s.updated_at || s.updated_at === "0001-01-01T00:00:00Z") && !s.capabilities && !s.source_kind &&
    !s.awaiting_first_message && !s.last_text && !s.rev &&
    !closeBusy(s) && !s.undelivered?.some((message) => message.computer);
}

/** Failed starts can be removed by the Hub even with the computer offline. Older Hubs offer Delete for all eligible rows. */
export function offerSessionDelete(s: Session, features: readonly string[]): boolean {
  if (s.archived || s.unlisted || !sessionDeletable(s)) return false;
  if (!features.includes(AGENT_ARCHIVES_FEATURE)) return true;
  if (!s.start_error) return isUntouchedStart(s);
  return !closeBusy(s) && !s.undelivered?.some((message) => message.computer);
}

/** What "Archive and close" did beyond the archive (the hub's `close`). */
export interface CloseResult {
  closed: boolean;
  outcome: "closed" | "not_running" | "refused" | "offline" | "failed" | string;
  reason?: string;
  detail?: string;
}

// ── what this page knows is archived (the Archived page's list, and what was archived here) ──

const known = new Map<string, Session>();
let knownRev = 0;
const knownListeners = new Set<() => void>();
const keyOf = (mid: string, sid: string) => `${mid}/${sid}`;
function knownChanged() {
  knownRev++;
  knownListeners.forEach((l) => l());
}

/** Takes the archived list as the hub gave it: what it has is archived now, and nothing else. */
export function noteArchivedList(rows: Session[]) {
  known.clear();
  for (const s of rows) known.set(keyOf(s.machine_id, s.session_id), s);
  knownChanged();
}

export function noteArchived(s: Session, archived: boolean) {
  if (archived) {
    known.set(keyOf(s.machine_id, s.session_id), { ...s, archived: true });
  } else {
    known.delete(keyOf(s.machine_id, s.session_id));
    const existing = getState().sessions[s.machine_id]?.find((x) => x.session_id === s.session_id);
    if (existing?.archived) upsertSession({ ...existing, archived: false });
  }
  knownChanged();
}

/** Whether mid/sid is archived as this page last saw it, outside React: the automatic reads of an open chat stop for
 *  an archived session, which gets no new lines (#13677). Back in the lists, it is not archived any more. */
export function archivedNow(mid: string, sid: string): boolean {
  const row = getState().sessions[mid]?.find((x) => x.session_id === sid);
  if (row) return Boolean(row.archived);
  return known.has(keyOf(mid, sid));
}

/** Subscribes to local archive/unarchive updates so lazy sidebar trees drop archived agents immediately. */
export function useArchivedRev(): number {
  return useSyncExternalStore(
    (l) => {
      knownListeners.add(l);
      return () => knownListeners.delete(l);
    },
    () => knownRev,
    () => knownRev,
  );
}

/** The archived session mid/sid as this page last saw it; undefined when it is not known to be archived. */
export function useArchived(mid: string, sid: string): Session | undefined {
  useArchivedRev();
  const row = useStore((st) => st.sessions[mid]?.find((x) => x.session_id === sid));
  return row && !row.archived ? undefined : known.get(keyOf(mid, sid)) ?? row;
}
