// Complete metadata for one active chat. List projection/cursors never become chat detail state.
import { useEffect, useState } from "react";
import { api, ApiError, errorText, sessionPath } from "./api";
import { noteArchived } from "./agent-archive-state";
import { applyCompleteSessions, getSession, getState, markConversationDeleted, onHubEvent, subscribe, useStore } from "./store";
import { MANAGER_HEADER } from "./manager-choice";
import { SESSIONS_LOOKUP_FEATURE } from "./runtime-list";
import { AWAY_HINT_MS, pageAway, type ListPage } from "./session-list";
import type { Session } from "./types";
import { t } from "../i18n";

function normalizeArchivedRow(row: Session): Session {
  if (!row.agent && !row.agent_label && !row.source_kind && !row.launcher) row.agent = "Agent";
  noteArchived(row, true);
  return row;
}

export class UnsupportedSessionLookup extends Error {}

export async function exactSession(mid: string, sid: string, signal?: AbortSignal, manager?: string): Promise<Session | undefined> {
  return (await exactLookup(mid, sid, signal, manager)).row;
}

/** Only a fresh, exact answer can authorize a send. A missing row must never open an archived prefix match. */
export async function deliverySession(mid: string, sid: string, manager: string): Promise<Session | undefined> {
  return (await exactLookup(mid, sid, undefined, manager, true)).row;
}

/** exactSession's row, the revision of the index it was read at, and whether `/info` proved a live unlisted session. */
async function exactLookup(mid: string, sid: string, signal?: AbortSignal, manager?: string, delivery = false): Promise<{ row: Session | undefined; revision: string; liveUnlisted?: boolean }> {
  const { features } = getState();
  const archives = features.includes("agent_session_archives");
  const lookup = features.includes(SESSIONS_LOOKUP_FEATURE);
  const params = new URLSearchParams({ summary: "0", limit: "50", machine_id: mid, session_id: sid, ...(archives ? { include_archived: "1" } : {}) });
  let page: ListPage<Session>;
  try { page = await api<ListPage<Session>>(`/sessions?${params}`, { signal, dedupe: !delivery, ...(manager && { headers: { [MANAGER_HEADER]: manager } }) }); }
  catch (error) {
    if (error instanceof ApiError && ([404, 405, 501].includes(error.status) || ["unsupported", "unsupported_feature", "not_supported"].includes(error.code ?? ""))) {
      throw new UnsupportedSessionLookup(t("runtime-session.unsupported"));
    }
    throw error;
  }
  // An old hub can ignore session_id. Never take its first unrelated row or follow that collection cursor.
  if (!page || !Array.isArray(page.sessions) || !Array.isArray(page.remove) || page.remove.length !== 0 || page.has_more !== false || page.next_cursor !== undefined || typeof page.revision !== "string" || !page.revision || page.sessions.length > 1 || page.total !== page.sessions.length) {
    throw new UnsupportedSessionLookup(t("runtime-session.invalid_lookup"));
  }
  const row = page.sessions[0];
  if (row && (row.machine_id !== mid || row.session_id !== sid || typeof row.waiting === "boolean")) throw new UnsupportedSessionLookup(t("runtime-session.invalid_lookup"));
  if (delivery) return { row, revision: page.revision };
  if (row?.archived) return { row: normalizeArchivedRow(row), revision: page.revision };
  if (!row && (archives || lookup)) {
    const { resolveMissingSession } = await import("./session-info-fallback");
    return { ...await resolveMissingSession(mid, sid, { signal, manager, archives, lookup }), revision: page.revision };
  }
  return { row, revision: page.revision };
}

/** A `sessions_list` hint; `since` and `changed` only from a hub that was asked for them (SESSIONS_LIST_CHANGES_FEATURE). */
export interface ListHint { revision?: unknown; since?: unknown; changed?: unknown }

/** `ready`: an answer (the full row, or the legacy route's) arrived for this chat at least once. */
export interface DetailState {
  loading: boolean; error: string; missing: boolean; legacy: boolean; ready?: boolean;
  /** The full row and revision from this exact read, including a confirmed absence. */
  snapshot?: { row: Session | undefined; revision: string };
}

/** The wait before a failed read's quiet retry: 2 s, doubling, then every minute. */
const detailRetryMs = (failures: number) => Math.min(60_000, 2_000 * 2 ** Math.max(0, failures - 1));

/** Reads again after the exact lookup found no row: a runtime that is reconnecting or restarting lists its sessions
 *  again within moments. 2 s doubling, five times (about a minute), then only a list hint, a reconnect or Retry reads. */
export const MISSING_RETRIES = 5;

/** How long after a read a hint started the next one waits: a busy chat's hints share one read a window (#36064). */
export const DETAIL_HINT_MS = 2_000;

/** One request in flight, one trailing invalidation, and no writes from a prior chat/login generation. */
export class SessionDetailLoader {
  private generation = 0;
  private stopped = false;
  private inFlight: Promise<void> | undefined;
  private queued = false;
  private controller?: AbortController;
  private legacy = false;
  private last = "";
  private gone = false;
  private failures = 0;
  /** Lookups in a row that found no row (MISSING_RETRIES). */
  private misses = 0;
  /** Lookups in a row where /info proved the session is live while the index lags. */
  private liveSyncAttempts = 0;
  private ready = false;
  private retryTimer?: ReturnType<typeof setTimeout>;
  /** A hint's read waiting for DETAIL_HINT_MS after the last one, and when that one went out. */
  private paced?: ReturnType<typeof setTimeout>;
  private hintedAt = 0;
  /** The index revision the exact lookup's last answer stands at: "" when there is none to build on. */
  private at = "";
  constructor(
    private mid: string,
    private sid: string,
    private lookup: () => boolean,
    private cache: () => Session | undefined,
    private commit: (row: Session) => void,
    private emit: (state: DetailState) => void,
  ) {}
  load(): Promise<void> {
    if (this.stopped) return Promise.resolve();
    if (this.inFlight) { this.queued = true; return this.inFlight; }
    const generation = this.generation;
    const task = Promise.resolve().then(async () => {
      do {
        if (this.stopped || generation !== this.generation) return;
        this.queued = false;
        this.at = "";
        this.controller = new AbortController();
        // an earlier failure's words, or "no such session", stay until an answer replaces them
        this.emit({ loading: true, error: this.last, missing: this.gone, legacy: this.legacy || !this.lookup(), ready: this.ready });
        if (this.stopped || generation !== this.generation) return;
        try {
          if (this.lookup() && !this.legacy) {
            const { row, revision, liveUnlisted } = await exactLookup(this.mid, this.sid, this.controller.signal);
            if (this.stopped || generation !== this.generation) return;
            const cached = this.cache();
            const stale = Boolean(row?.unlisted && (this.queued || (cached && !cached.unlisted)));
            if (stale && this.queued) continue;
            if (row && !stale) this.commit(row);
            if (this.stopped || generation !== this.generation) return;
            const out = stale ? (cached?.deleted ? undefined : cached) : row;
            this.answered();
            this.at = revision;
            this.gone = !stale && !out && !liveUnlisted;
            this.last = stale || out || liveUnlisted ? "" : t("runtime-session.missing");
            if (out) this.ready = true;
            this.emit({ loading: false, error: this.last, missing: this.gone, legacy: false, ready: this.ready, snapshot: { row: out, revision } });
            if (stale || out) {
              this.misses = 0;
              this.liveSyncAttempts = 0;
            } else if (liveUnlisted) {
              this.misses = 0;
              this.retryLiveUnlisted();
            } else {
              this.liveSyncAttempts = 0;
              this.missed();
            }
          } else {
            await this.readLegacy(generation);
          }
        } catch (error) {
          if (this.stopped || generation !== this.generation) return;
          if (error instanceof UnsupportedSessionLookup) {
            this.legacy = true;
            await this.readLegacy(generation).catch((failure) => {
              if (!this.stopped && generation === this.generation) this.failed(failure, true);
            });
          } else this.failed(error, this.legacy || !this.lookup());
        }
      } while (this.queued && !this.stopped && generation === this.generation);
    }).finally(() => { if (this.inFlight === task) this.inFlight = undefined; });
    this.inFlight = task;
    return task;
  }
  private async readLegacy(generation: number) {
    const cached = this.cache();
    if (cached && typeof cached.waiting !== "boolean") {
      this.answered();
      this.ready = true;
      this.emit({ loading: false, error: "", missing: false, legacy: true, ready: true });
      return;
    }
    // Older/unlisted chats already use this configuration route and the transcript. Never refetch /sessions here.
    await api(`${sessionPath(this.mid, this.sid)}/info`, { signal: this.controller?.signal });
    if (this.stopped || generation !== this.generation) return;
    this.answered();
    this.ready = true;
    this.emit({ loading: false, error: cached ? "" : t("runtime-session.metadata_unavailable"), missing: false, legacy: true, ready: true });
  }
  private answered() {
    this.last = "";
    this.gone = false;
    this.failures = 0;
    clearTimeout(this.retryTimer);
  }
  /** No row this time: the chat may be back in a moment (a runtime reconnecting), so ask again a few times. */
  private missed() {
    if (this.misses >= MISSING_RETRIES) return;
    this.retryTimer = setTimeout(() => void this.load(), detailRetryMs(++this.misses));
  }
  /** `/info` proved the session is live on the node while the hub's session index is still catching up: keep retrying
   *  gently (2 s, 4 s, 8 s, 16 s, 32 s, then every 60 s) until the full row arrives or the session disappears. */
  private retryLiveUnlisted() {
    this.retryTimer = setTimeout(() => void this.load(), detailRetryMs(++this.liveSyncAttempts));
  }
  private failed(error: unknown, legacy: boolean) {
    if (
      error instanceof ApiError
      && (error.status === 404 || error.status === 410)
      && error.isJson
      && !error.bodyReadFailed
      && error.code === "conversation_deleted"
    ) {
      const b = error.body;
      if ((b.session_id == null || b.session_id === this.sid) && (b.machine_id == null || b.machine_id === "" || b.machine_id === this.mid)) {
        markConversationDeleted(this.mid, this.sid);
        this.stop();
        return;
      }
    }
    this.last = errorText(error);
    this.emit({ loading: false, error: this.last, missing: this.gone, legacy, ready: this.ready });
    clearTimeout(this.retryTimer);
    this.retryTimer = setTimeout(() => void this.load(), detailRetryMs(++this.failures));
  }
  /** A `sessions_list` hint: read again, unless it starts where the last answer stands (`since`) and its `changed` does
   *  not name this chat. Then another session changed, the answer still holds, and it stands at the hint's revision
   *  (#6685). A hint without them (an older hub, a change too big to list), a gap, or a read still out reads: at once
   *  after a quiet DETAIL_HINT_MS, else once when it ends, not once per hint while the chat's agent works (#36064). */
  hint(msg?: ListHint) {
    if (!this.inFlight && this.at !== "" && msg?.since === this.at && typeof msg.revision === "string" && Array.isArray(msg.changed)
      && !msg.changed.some((id) => Array.isArray(id) && id[0] === this.mid && id[1] === this.sid)) {
      this.at = msg.revision;
      return;
    }
    if (this.paced) return;
    const read = () => {
      this.paced = undefined;
      this.hintedAt = Date.now();
      void this.load();
    };
    // nobody looking at the page (pageAway): AWAY_HINT_MS, until it is looked at again (back)
    const wait = this.hintedAt + (pageAway() ? AWAY_HINT_MS : DETAIL_HINT_MS) - Date.now();
    if (wait > 0) this.paced = setTimeout(read, wait);
    else read();
  }
  /** The person's Retry: read now, and give a chat that is still missing its few quiet retries again. */
  /** The page is looked at again: a hint's read waiting out the away wait goes at the shown pace. */
  back() {
    if (!this.paced) return;
    clearTimeout(this.paced);
    this.paced = undefined;
    this.hint();
  }
  retry() {
    if (this.stopped) return Promise.resolve();
    clearTimeout(this.retryTimer);
    this.misses = 0;
    this.liveSyncAttempts = 0;
    return this.load();
  }
  /** Read without the exact lookup: an older hub, or one that turned the lookup down. */
  get onLegacy() {
    return this.legacy || !this.lookup();
  }
  restart() {
    if (this.stopped) return;
    this.generation++;
    clearTimeout(this.retryTimer);
    clearTimeout(this.paced);
    this.paced = undefined;
    this.failures = 0;
    this.misses = 0;
    this.liveSyncAttempts = 0;
    this.controller?.abort();
    this.inFlight = undefined;
    this.queued = false;
    this.legacy = false;
    return this.load();
  }
  stop() {
    this.stopped = true;
    this.generation++;
    clearTimeout(this.retryTimer);
    this.queued = false;
    this.controller?.abort();
  }
}

export function useRuntimeSession(mid: string, sid: string, enabled = true) {
  const session = useStore(() => getSession(mid, sid));
  const lookup = useStore((state) => state.features.includes(SESSIONS_LOOKUP_FEATURE));
  const online = useStore((state) => state.conn === "online");
  const [detail, setDetail] = useState<DetailState>({ loading: false, error: "", missing: false, legacy: !lookup });
  const [retry, setRetry] = useState<() => void>(() => () => {});
  useEffect(() => {
    if (!online || !enabled) return;
    const loader = new SessionDetailLoader(mid, sid, () => getState().features.includes(SESSIONS_LOOKUP_FEATURE), () => getSession(mid, sid), (row) => applyCompleteSessions([row]), setDetail);
    let live = true;
    const read = () => { if (live && document.visibilityState !== "hidden") void loader.load(); };
    setRetry(() => () => { if (live) void loader.retry(); });
    read();
    const offHello = onHubEvent("hello", () => { if (live && document.visibilityState !== "hidden") void loader.restart(); });
    const offList = onHubEvent("sessions_list", (msg) => { if (live && document.visibilityState !== "hidden") loader.hint(msg as ListHint); });
    // Without the exact lookup only the list carries this chat's row, and on a cold open it can land after the first read
    // (an older hub pushes `sessions`, not `sessions_list`). Read once more when it does, so the "no details" notice goes
    // as the sidebar shows the chat (#2450). Watched only until the row is there; the list itself is never asked for.
    let offRow: () => void = () => {};
    if (!getSession(mid, sid)) {
      offRow = subscribe(() => {
        if (!getSession(mid, sid)) return;
        offRow();
        if (loader.onLegacy) read();
      });
    }
    const visible = () => { if (document.visibilityState === "visible") read(); };
    document.addEventListener("visibilitychange", visible);
    const back = () => loader.back();
    window.addEventListener("focus", back);
    return () => { live = false; loader.stop(); offHello(); offList(); offRow(); document.removeEventListener("visibilitychange", visible); window.removeEventListener("focus", back); };
  }, [mid, sid, lookup, online, enabled]);
  const unavailable = detail.missing ? { ...session, machine_id: mid, session_id: sid, title: session?.title ?? sid, cwd: session?.cwd ?? "", status: "idle", state: "unknown", agent: session?.agent ?? "Agent", read_only_reason: detail.error } as Session : session;
  // `known`: this browser had a row for it, so a chat the hub no longer has still has something of it to show
  return { session: unavailable, detail, retry, known: Boolean(session) };
}
