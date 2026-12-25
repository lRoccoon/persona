// Loaded on demand only when an exact session lookup misses the active list, keeping `/info` validation and
// short-prefix archive fallback off FIRST_SCREEN_BUDGET.
import { api, ApiError, enc, sessionPath } from "./api";
import { noteArchived } from "./agent-archive-state";
import { isUUID } from "./format";
import { MANAGER_HEADER } from "./manager-choice";
import { navigate } from "./router";
import { MIN_PREFIX } from "./session-link";
import type { Session } from "./types";

const READ_ONLY_CAPS = {
  read: true, send: false, interrupt: false, approve: false, terminal: false, attach: false,
  modes: false, model: false, close: false, rename: false, queue_edit: false, queue_send_now: false,
  rewind: false, rewind_code: false, edit_in_place: false, answer_questions: false,
} as const;

function isReadOnlyCaps(c: Session["capabilities"]): boolean {
  if (c?.read !== true || c.send !== false) return false;
  for (const k in c) {
    const v = c[k as keyof typeof c];
    if (k !== "read" && (v === true || (v && typeof v === "object" && Object.keys(v).length > 0))) return false;
  }
  return true;
}

export function normalizeArchivedRow(row: Session): Session {
  if (!row.agent && !row.agent_label && !row.source_kind && !row.launcher) row.agent = "Agent";
  noteArchived(row, true);
  return row;
}

export async function resolveMissingSession(
  mid: string,
  sid: string,
  opts: { signal?: AbortSignal; manager?: string; archives: boolean; lookup: boolean },
): Promise<{ row: Session | undefined; liveUnlisted?: boolean }> {
  let infoMissing = false;
  try {
    const info = await api<Session>(`${sessionPath(mid, sid)}/info`, {
      signal: opts.signal,
      ...(opts.manager && { headers: { [MANAGER_HEADER]: opts.manager } }),
    });
    // Reject mismatched session/machine identity before inspecting deletion markers or archive/unlisted fields.
    if (info && typeof info === "object" && info.session_id === sid) {
      const rawMid = (info as unknown as Record<string, unknown>).machine_id;
      const missingMid = rawMid === undefined || rawMid === null || rawMid === "";
      const validMid = missingMid || rawMid === mid;
      if (validMid && info.deleted !== true && info.status !== "deleted") {
        if (info.archived === true) {
          if (!info.assistant) {
            return { row: normalizeArchivedRow(missingMid ? { ...info, machine_id: mid } : info) };
          }
        } else if (opts.lookup && !missingMid && info.archived === false && info.status === "offline" && isReadOnlyCaps(info.capabilities)) {
          return { row: { ...info, capabilities: READ_ONLY_CAPS, can_fork: false, unlisted: true } };
        } else if (opts.archives && info.archived === undefined && info.status !== "offline") {
          // A live node may answer before the hub index catches up. Retry without granting any capabilities.
          return { row: undefined, liveUnlisted: true };
        }
      }
    }
  } catch (error) {
    if (error instanceof ApiError) {
      const j404 = error.status === 404 && error.isJson && !error.bodyReadFailed;
      const missingCode = !("code" in error.body) || error.body.code === "not_found";
      if (j404 && missingCode) {
        if (error.body.reason !== "no_transcript" && error.body.confirmed_missing !== false) infoMissing = true;
      } else if (![405, 501].includes(error.status) && !(j404 && error.body.code === "session_hidden")) {
        throw error;
      }
    } else {
      throw error;
    }
  }
  // Short-prefix `/s/<mid>/<8-char-prefix>` links to archived sessions resolve via the machine's archived list.
  if (opts.archives && infoMissing && sid.length >= MIN_PREFIX && !isUUID(sid) && !sid.includes("/")) {
    try {
      const res = await api<{ sessions?: Session[] }>(`/sessions/archived?machine_id=${enc(mid)}`, { signal: opts.signal });
      const matches = (res.sessions ?? []).filter((s) => s.machine_id === mid && s.session_id.startsWith(sid));
      if (matches.length === 1) {
        const hit = normalizeArchivedRow({ ...matches[0], archived: true });
        navigate({ name: "session", mid, sid: hit.session_id }, true);
        return { row: hit };
      }
    } catch {
      // Leave the ordinary missing state if the archived list is unavailable.
    }
  }
  return { row: undefined };
}
