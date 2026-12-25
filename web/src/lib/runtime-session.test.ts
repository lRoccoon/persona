// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { api, ApiError } from "./api";
import { AGENT_ARCHIVES_FEATURE, archivedNow, noteArchived, noteArchivedList } from "./agent-archives";
import { conversationDeleted } from "./conversation-deleted";
import { sessionCan, sessionCanRename } from "./format";
import { canSwitchModel, stoppedClaudeModes } from "./model-switch";
import { SESSIONS_LOOKUP_FEATURE } from "./runtime-list";
import { deliverySession, exactSession, MISSING_RETRIES, SessionDetailLoader, UnsupportedSessionLookup, useRuntimeSession, type DetailState } from "./runtime-session";
import { hasModes } from "./session-actions";
import { applyCompleteSessions, getSession, getState, reset, setOutbox, upsertSession } from "./store";
import type { AssistantInfo, Session } from "./types";
import { t } from "../i18n";
import sessionInfoFixture from "../../../spec/fixtures/session-info/cases.json";

vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: vi.fn() }));
const row = (title = "Full session"): Session => ({ machine_id: "demo", session_id: "row/with/slashes", title, cwd: "/demo", status: "idle", state: "idle", background: [{ id: "bg", kind: "shell" }], subagents: [], workflows: [], queued: ["Queued demo instruction"], permission_mode: "default", effort: "high" });
const page = (sessions: Session[] = [row()]) => ({ sessions, remove: [], has_more: false, revision: "checkpoint", total: sessions.length });
const deferred = <T,>() => { let resolve!: (value: T) => void; const promise = new Promise<T>((done) => { resolve = done; }); return { promise, resolve }; };
const tick = async () => { for (let i = 0; i < 8; i++) await Promise.resolve(); };
let states: DetailState[];
let commit: ReturnType<typeof vi.fn<(row: Session) => void>>;
// every loader a test makes stops after it, so no quiet retry it scheduled reads during a later test
const made: SessionDetailLoader[] = [];
const loader = (lookup = true, cached: Session | null = row(), sid = "row/with/slashes") => {
  const model = new SessionDetailLoader("demo", sid, () => lookup, () => cached ?? undefined, commit, (state) => states.push(state));
  made.push(model);
  return model;
};
const RETIRED_IDS = ["ext.ses_retired_001", "legacy.ses_offline_001"];
const retiredRow = (sid: string): Session => ({
  ...row("Retired runtime history"), session_id: sid, status: "offline", state: "offline",
  agent: undefined, agent_label: undefined, source_kind: undefined, launcher: undefined,
  archived: true, read_only_reason: "Runtime disconnected", capabilities: { read: true },
});
const expectOnlySessionReads = () => {
  for (const [path, init] of vi.mocked(api).mock.calls) {
    expect(path.startsWith("/sessions")).toBe(true);
    expect(init?.method ?? "GET").toBe("GET");
  }
};
beforeEach(() => { vi.clearAllMocks(); states = []; commit = vi.fn(); vi.mocked(api).mockResolvedValue(page()); });
afterEach(() => { made.splice(0).forEach((model) => model.stop()); });

describe("exact full-session query", () => {
  it("uses exact machine/session identity and full projection without cursor/since", async () => {
    const full = await exactSession("demo", "row/with/slashes");
    expect(full).toEqual(row());
    const params = new URL(vi.mocked(api).mock.calls[0][0], "http://demo").searchParams;
    expect(Object.fromEntries(params)).toEqual({ summary: "0", limit: "50", machine_id: "demo", session_id: "row/with/slashes" });
  });
  it("reads the exact archived row directly via include_archived=1 and falls back to /info on older hubs", async () => {
    Object.assign(getState(), { features: [AGENT_ARCHIVES_FEATURE] });
    const archived = { ...row("Archived Codex"), archived: true, agent: "codex", read_only_reason: "Archived", capabilities: { read: true } };
    vi.mocked(api).mockResolvedValueOnce(page([archived]));
    try {
      expect(await exactSession("demo", "row/with/slashes")).toEqual(archived);
      expect(vi.mocked(api).mock.calls.map(([path]) => path)).toEqual([
        "/sessions?summary=0&limit=50&machine_id=demo&session_id=row%2Fwith%2Fslashes&include_archived=1",
      ]);
      vi.mocked(api).mockClear();
      vi.mocked(api).mockResolvedValueOnce(page([])).mockResolvedValueOnce(archived);
      expect(await exactSession("demo", "row/with/slashes")).toEqual(archived);
      expect(vi.mocked(api).mock.calls.map(([path]) => path)).toEqual([
        "/sessions?summary=0&limit=50&machine_id=demo&session_id=row%2Fwith%2Fslashes&include_archived=1",
        "/sessions/demo/row%2Fwith%2Fslashes/info",
      ]);
    } finally { vi.mocked(api).mockReset(); noteArchivedList([]); reset(); }
  });
  it("opens unlisted history through useRuntimeSession with SESSIONS_LOOKUP_FEATURE alone and uses the legacy path with AGENT_ARCHIVES_FEATURE alone", async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    const sid = "row/with/slashes";
    const info = { ...row("Earlier chat"), archived: false, state: "offline", status: "offline", capabilities: { read: true, send: false } };
    const mount = async (features: string[]) => {
      reset();
      Object.assign(getState(), { conn: "online", features });
      const seen: DetailState[] = [];
      const Probe = () => {
        seen.push(useRuntimeSession("demo", sid).detail);
        return null;
      };
      const host = document.createElement("div");
      const root = createRoot(host);
      try {
        await act(async () => root.render(createElement(Probe)));
        await act(tick);
        return { detail: seen.at(-1), stored: getSession("demo", sid) };
      } finally {
        act(() => root.unmount());
      }
    };
    try {
      vi.mocked(api).mockResolvedValueOnce(page([])).mockResolvedValueOnce(info);
      const withLookup = await mount([SESSIONS_LOOKUP_FEATURE]);
      expect(withLookup.detail).toMatchObject({ loading: false, missing: false, legacy: false, ready: true });
      expect(withLookup.stored?.unlisted).toBe(true);
      expect(withLookup.stored?.capabilities).toMatchObject({ read: true, send: false, terminal: false, modes: false, model: false });
      expect(hasModes(withLookup.stored)).toBe(false);
      expect(canSwitchModel(withLookup.stored)).toBe(false);
      expect(archivedNow("demo", sid)).toBeFalsy();
      // Upgrading the same session via a listed hub row clears the client-only unlisted marker.
      upsertSession({ ...row("Listed again"), session_id: sid });
      expect(getSession("demo", sid)?.unlisted).toBeUndefined();

      vi.mocked(api).mockClear();
      vi.mocked(api).mockResolvedValueOnce(info);
      const archivesOnly = await mount([AGENT_ARCHIVES_FEATURE]);
      expect(archivesOnly.detail).toMatchObject({ loading: false, legacy: true, error: t("runtime-session.metadata_unavailable") });
      expect(archivesOnly.stored).toBeUndefined();
      expect(vi.mocked(api).mock.calls.map(([path]) => path)).toEqual(["/sessions/demo/row%2Fwith%2Fslashes/info"]);
    } finally {
      vi.mocked(api).mockReset();
      noteArchivedList([]);
      reset();
    }
  });
  it.each([
    { session_id: "other" },
    { machine_id: "other" },
    { deleted: true },
    { status: "deleted" },
    { archived: true, status: "deleted" },
    { capabilities: undefined },
    { capabilities: { read: true } },
    { capabilities: { read: true, send: true } },
    { capabilities: { read: true, send: false, terminal: true } },
    { assistant: true, capabilities: { read: true, send: false, terminal: true } },
  ])("rejects unrelated, deleted, conflicting or incomplete info %o", async (change) => {
    Object.assign(getState(), { features: [SESSIONS_LOOKUP_FEATURE, AGENT_ARCHIVES_FEATURE] });
    vi.mocked(api).mockResolvedValueOnce(page([])).mockResolvedValueOnce({ ...row(), archived: false, status: "offline", capabilities: { read: true, send: false }, ...change });
    try {
      expect(await exactSession("demo", "row/with/slashes")).toBeUndefined();
    } finally { reset(); }
  });
  it("treats recoverable Agent list hiding (session_hidden) separately from permanent deletion, preserving outbox and allowing recovery", async () => {
    const sid = "abcd1234";
    const colliding = retiredRow(sid + "-archived-collision");
    const draft = [{ id: "op-1", text: "Keep this unsent draft", images: [], state: "sending" as const, at: 1 }];
    reset();
    Object.assign(getState(), { features: [SESSIONS_LOOKUP_FEATURE, AGENT_ARCHIVES_FEATURE] });
    setOutbox(`demo/${sid}`, draft);
    try {
      // 1. Cross-device recoverable Agent delete: /info answers 404 session_hidden -> no archive prefix match, no permanent delete, outbox kept.
      vi.mocked(api)
        .mockResolvedValueOnce(page([]))
        .mockRejectedValueOnce(new ApiError(404, "Not found", { code: "session_hidden" }))
        .mockResolvedValueOnce({ sessions: [colliding] });
      const model = loader(true, null, sid);
      await model.load();
      expect(states.at(-1)).toMatchObject({ loading: false, missing: true });
      expect(conversationDeleted("demo", sid)).toBe(false);
      expect(getState().outbox[`demo/${sid}`]).toEqual(draft);
      expect(api).toHaveBeenCalledTimes(2);
      expect(archivedNow("demo", colliding.session_id)).toBeFalsy();

      // 2. Reopen / newer activity arrives -> session recovers cleanly and outbox remains intact.
      const revived = { ...row("Revived agent"), session_id: sid, status: "idle" as const, state: "idle" as const };
      vi.mocked(api).mockReset();
      vi.mocked(api).mockResolvedValueOnce(page([revived]));
      await model.retry();
      expect(commit).toHaveBeenCalledWith(revived);
      expect(states.at(-1)).toMatchObject({ loading: false, missing: false, ready: true, snapshot: { row: revived } });
      upsertSession(revived);
      expect(getSession("demo", sid)?.title).toBe("Revived agent");
      expect(getState().outbox[`demo/${sid}`]).toEqual(draft);

      // 3. Mismatched tombstones (HTTP 200 or 410 for another session/machine), non-404/410 conversation_deleted,
      // non-JSON / unreadable 410 bodies, or 502 invalid_session_info never mark deleted or clear outbox.
      for (const reply of [
        { ok: true, value: { machine_id: "demo", session_id: "other-session", deleted: true, status: "deleted" } },
        { ok: true, value: { machine_id: "other-box", session_id: sid, deleted: true } },
        { ok: false, error: new ApiError(410, "Deleted", { code: "conversation_deleted", session_id: "other-session" }) },
        { ok: false, error: new ApiError(410, "Deleted", { code: "conversation_deleted", machine_id: "other-box" }) },
        { ok: false, error: new ApiError(500, "Internal Server Error", { code: "conversation_deleted" }) },
        { ok: false, error: new ApiError(410, "Deleted", { code: "conversation_deleted" }, false) },
        { ok: false, error: new ApiError(410, "Deleted", { code: "conversation_deleted" }, true, undefined, undefined, undefined, true) },
        { ok: false, error: new ApiError(502, "Bad Gateway", { code: "invalid_session_info" }) },
      ]) {
        vi.mocked(api).mockReset();
        vi.mocked(api).mockResolvedValueOnce(page([]));
        if (reply.ok) vi.mocked(api).mockResolvedValueOnce(reply.value);
        else vi.mocked(api).mockRejectedValueOnce(reply.error);
        vi.mocked(api).mockResolvedValueOnce({ sessions: [colliding] });
        await model.retry();
        expect(conversationDeleted("demo", sid)).toBe(false);
        expect(getState().outbox[`demo/${sid}`]).toEqual(draft);
        expect(archivedNow("demo", colliding.session_id)).toBeFalsy();
      }

      // Legacy /info path also ignores mismatched conversation_deleted tombstones and keeps outbox.
      const legacyModel = loader(false, null, sid);
      vi.mocked(api).mockReset();
      vi.mocked(api).mockRejectedValueOnce(new ApiError(410, "Deleted", { code: "conversation_deleted", session_id: "other-session" }));
      await legacyModel.load();
      expect(conversationDeleted("demo", sid)).toBe(false);
      expect(getState().outbox[`demo/${sid}`]).toEqual(draft);

      // 4. Matching permanent deletion (410 conversation_deleted) DOES mark permanently deleted and clears outbox.
      vi.mocked(api).mockReset();
      vi.mocked(api)
        .mockResolvedValueOnce(page([]))
        .mockRejectedValueOnce(new ApiError(410, "Deleted", { code: "conversation_deleted" }));
      await model.retry();
      expect(conversationDeleted("demo", sid)).toBe(true);
      expect(getState().outbox[`demo/${sid}`]).toBeUndefined();
    } finally {
      vi.mocked(api).mockReset();
      noteArchivedList([]);
      reset();
    }
  });
  it("replays shared spec/fixtures/session-info cases for detail capabilities and prefix-gating errors", async () => {
    const colliding = { ...retiredRow("abcd1234-colliding-archive"), machine_id: "box-1" };
    for (const tc of sessionInfoFixture.detail) {
      reset();
      noteArchivedList([]);
      Object.assign(getState(), { features: tc.lookup ? [SESSIONS_LOOKUP_FEATURE, AGENT_ARCHIVES_FEATURE] : [AGENT_ARCHIVES_FEATURE] });
      vi.mocked(api).mockReset();
      vi.mocked(api).mockResolvedValueOnce(page([])).mockResolvedValueOnce(tc.body).mockResolvedValueOnce({ sessions: [colliding] });
      const got = await exactSession(tc.machine_id, tc.session_id);
      expect(api, tc.name).toHaveBeenCalledTimes(2);
      if (tc.expected === "found_archived") {
        expect(got?.archived, tc.name).toBe(true);
        expect(got?.machine_id, tc.name).toBe(tc.machine_id);
        expect(got?.unlisted, tc.name).toBeUndefined();
      } else if (tc.expected === "found_unlisted") {
        expect(got?.archived, tc.name).toBe(false);
        expect(got?.unlisted, tc.name).toBe(true);
        expect(got?.can_fork, tc.name).toBe(false);
        expect(sessionCan(got, "read"), tc.name).toBe(true);
        expect(sessionCan(got, "send"), tc.name).toBe(false);
        expect(sessionCan(got, "terminal"), tc.name).toBe(false);
        expect(sessionCanRename(got), tc.name).toBe(false);
        expect(hasModes(got), tc.name).toBe(false);
        expect(stoppedClaudeModes(got), tc.name).toBe(false);
        expect(canSwitchModel(got), tc.name).toBe(false);
      } else {
        expect(got, tc.name).toBeUndefined();
      }
    }
    for (const tc of sessionInfoFixture.errors) {
      reset();
      noteArchivedList([]);
      Object.assign(getState(), { features: [SESSIONS_LOOKUP_FEATURE, AGENT_ARCHIVES_FEATURE] });
      vi.mocked(api).mockReset();
      let parsed: Record<string, unknown> = {};
      let isJson = false;
      try {
        const raw = JSON.parse(tc.body);
        if (raw && typeof raw === "object" && !Array.isArray(raw)) {
          parsed = raw as Record<string, unknown>;
          isJson = true;
        }
      } catch {
        parsed = { error: tc.body };
      }
      const err = new ApiError(tc.status, typeof parsed.error === "string" ? parsed.error : `HTTP ${tc.status}`, parsed, isJson);
      vi.mocked(api).mockResolvedValueOnce(page([])).mockRejectedValueOnce(err).mockResolvedValueOnce({ sessions: [colliding] });
      if (tc.expected === "not_found") {
        const hit = await exactSession("box-1", "abcd1234");
        expect(hit?.session_id, tc.name).toBe(colliding.session_id);
        expect(api, tc.name).toHaveBeenCalledTimes(3);
      } else if (tc.expected === "non_detail") {
        expect(await exactSession("box-1", "abcd1234"), tc.name).toBeUndefined();
        expect(api, tc.name).toHaveBeenCalledTimes(2);
      } else {
        await expect(exactSession("box-1", "abcd1234"), tc.name).rejects.toBe(err);
        if ("expected_code" in tc && tc.expected_code) expect(err.code, tc.name).toBe(tc.expected_code);
        expect(api, tc.name).toHaveBeenCalledTimes(2);
        // Verify SessionDetailLoader only tombstones & clears outbox on expected === "deleted" (HTTP 404/410 readable JSON).
        const draft = [{ id: "op-fixture", text: "Keep", images: [], state: "sending" as const, at: 1 }];
        setOutbox("box-1/abcd1234", draft);
        vi.mocked(api).mockReset();
        vi.mocked(api).mockResolvedValueOnce(page([])).mockRejectedValueOnce(err);
        const m = new SessionDetailLoader("box-1", "abcd1234", () => true, () => getSession("box-1", "abcd1234"), (r) => applyCompleteSessions([r]), () => {});
        made.push(m);
        await m.load();
        if (tc.expected === "deleted") {
          expect(conversationDeleted("box-1", "abcd1234"), tc.name).toBe(true);
          expect(getState().outbox["box-1/abcd1234"], tc.name).toBeUndefined();
        } else {
          expect(conversationDeleted("box-1", "abcd1234"), tc.name).toBe(false);
          expect(getState().outbox["box-1/abcd1234"], tc.name).toEqual(draft);
        }
      }
    }
    // Also verify unreadable 404 body (bodyReadFailed=true) and network failure block archive prefix redirect.
    for (const err of [new ApiError(404, "HTTP 404", {}, false, undefined, undefined, undefined, true), new Error("network down")]) {
      reset();
      noteArchivedList([]);
      Object.assign(getState(), { features: [SESSIONS_LOOKUP_FEATURE, AGENT_ARCHIVES_FEATURE] });
      vi.mocked(api).mockReset();
      vi.mocked(api).mockResolvedValueOnce(page([])).mockRejectedValueOnce(err).mockResolvedValueOnce({ sessions: [colliding] });
      await expect(exactSession("box-1", "abcd1234")).rejects.toBe(err);
      expect(api).toHaveBeenCalledTimes(2);
    }
    vi.mocked(api).mockReset();
    noteArchivedList([]);
    reset();
  });
  it("does not search archived prefixes without archive support", async () => {
    Object.assign(getState(), { features: [SESSIONS_LOOKUP_FEATURE] });
    vi.mocked(api).mockResolvedValueOnce(page([])).mockRejectedValueOnce(new ApiError(404, "Missing", {}));
    try {
      expect(await exactSession("demo", "abcd1234")).toBeUndefined();
      expect(api).toHaveBeenCalledTimes(2);
    } finally { reset(); }
  });
  it("never probes info or an archived prefix for delivery", async () => {
    Object.assign(getState(), { features: [AGENT_ARCHIVES_FEATURE] });
    vi.mocked(api).mockResolvedValueOnce(page([]));
    try {
      expect(await deliverySession("demo", "abcd1234", "owner")).toBeUndefined();
      expect(api).toHaveBeenCalledTimes(1);
      expect(vi.mocked(api).mock.calls[0][1]?.dedupe).toBe(false);
    } finally { reset(); }
  });
  it.each([404, 410])("never opens a colliding archive after an exact deletion (%i)", async (status) => {
    Object.assign(getState(), { features: [SESSIONS_LOOKUP_FEATURE, AGENT_ARCHIVES_FEATURE] });
    const sid = "abcd1234";
    const info = { ...row(), session_id: sid, archived: false, status: "offline", state: "offline", capabilities: { read: true, send: false } };
    const other = retiredRow(sid + "-unrelated");
    const deleted = new ApiError(status, "Gone", { code: "conversation_deleted" });
    vi.mocked(api).mockResolvedValueOnce(page([])).mockResolvedValueOnce(info)
      .mockResolvedValueOnce(page([]))
      .mockResolvedValueOnce(page([])).mockRejectedValueOnce(deleted)
      .mockResolvedValueOnce({ sessions: [other] });
    try {
      expect(await exactSession("demo", sid)).toEqual({ ...info, unlisted: true, can_fork: false, capabilities: expect.objectContaining({ read: true, send: false, terminal: false, modes: false, model: false }) });
      expect(await deliverySession("demo", sid, "owner")).toBeUndefined();
      await expect(exactSession("demo", sid)).rejects.toBe(deleted);
      expect(api).toHaveBeenCalledTimes(5);
      expect(archivedNow("demo", other.session_id)).toBeFalsy();
    } finally { vi.mocked(api).mockReset(); noteArchivedList([]); reset(); }
  });
  it("resolves a short-prefix link to a unique archived session", async () => {
    Object.assign(getState(), { features: [AGENT_ARCHIVES_FEATURE] });
    const fullId = "abcd1234-5678-90ab-cdef-1234567890ab";
    const archived = { ...row("Archived prefix"), session_id: fullId, archived: true, agent: "codex" };
    vi.mocked(api)
      .mockResolvedValueOnce(page([]))
      .mockRejectedValueOnce(new ApiError(404, "Not found", {}))
      .mockResolvedValueOnce({ sessions: [archived] });
    try {
      expect(await exactSession("demo", "abcd1234")).toEqual(archived);
      expect(vi.mocked(api).mock.calls.map(([path]) => path)).toEqual([
        "/sessions?summary=0&limit=50&machine_id=demo&session_id=abcd1234&include_archived=1",
        "/sessions/demo/abcd1234/info",
        "/sessions/archived?machine_id=demo",
      ]);
      expect(archivedNow("demo", fullId)).toBe(true);
    } finally { vi.mocked(api).mockReset(); noteArchivedList([]); reset(); }
  });
  it("uses the neutral Agent identity for an archived row without identity metadata", async () => {
    Object.assign(getState(), { features: [AGENT_ARCHIVES_FEATURE] });
    vi.mocked(api).mockResolvedValueOnce(page([])).mockResolvedValueOnce({ ...row("Archived unknown"), archived: true, agent: undefined, agent_label: undefined, source_kind: undefined, launcher: undefined });
    try { expect((await exactSession("demo", "row/with/slashes"))?.agent).toBe("Agent"); }
    finally { vi.mocked(api).mockReset(); reset(); }
  });
  it("loads archived metadata as a present read-only session instead of a missing chat", async () => {
    Object.assign(getState(), { features: [AGENT_ARCHIVES_FEATURE] });
    const archived = { ...row("Archived Codex"), archived: true, agent: "codex", read_only_reason: "Archived", capabilities: { read: true } };
    vi.mocked(api).mockResolvedValueOnce(page([])).mockResolvedValueOnce(archived);
    const model = loader(true, null);
    try {
      await model.load();
      expect(commit).toHaveBeenCalledWith(archived);
      expect(states.at(-1)).toMatchObject({ loading: false, error: "", missing: false, ready: true, snapshot: { row: archived } });
      noteArchived(archived, true);
      upsertSession(archived);
      expect(archivedNow("demo", "row/with/slashes")).toBe(true);
    } finally { vi.mocked(api).mockReset(); noteArchivedList([]); reset(); }
  });
  it("keeps the ordinary missing result when this hub cannot read archives", async () => {
    Object.assign(getState(), { features: [AGENT_ARCHIVES_FEATURE] });
    vi.mocked(api).mockResolvedValueOnce(page([])).mockRejectedValueOnce(new ApiError(501, "Unsupported", { code: "agent_archives_unsupported" }));
    try { expect(await exactSession("demo", "row/with/slashes")).toBeUndefined(); }
    finally { vi.mocked(api).mockReset(); reset(); }
  });
  it("returns missing without substituting an unrelated row", async () => {
    vi.mocked(api).mockResolvedValueOnce(page([]));
    expect(await exactSession("demo", "row/with/slashes")).toBeUndefined();
    vi.mocked(api).mockResolvedValueOnce(page([{ ...row(), session_id: "other" }]));
    await expect(exactSession("demo", "row/with/slashes")).rejects.toBeInstanceOf(UnsupportedSessionLookup);
  });
  it("rejects a hub ignoring the parameter and never traverses its cursor", async () => {
    vi.mocked(api).mockResolvedValueOnce({ ...page([row(), row("other")]), has_more: true, next_cursor: "unrelated", total: 8000 });
    await expect(exactSession("demo", "row/with/slashes")).rejects.toBeInstanceOf(UnsupportedSessionLookup);
    expect(api).toHaveBeenCalledTimes(1);
  });
  it("does not treat authorization failures as a compatibility fallback", async () => {
    const error = new ApiError(403, "Forbidden", { code: "forbidden" });
    vi.mocked(api).mockRejectedValueOnce(error);
    await expect(exactSession("demo", "row/with/slashes")).rejects.toBe(error);
  });

  it("fences stale in-flight unlisted /info commits against newer listed agent and assistant rows", async () => {
    const sid = "race-session";
    const listedAgent: Session = {
      ...row("Live listed agent"),
      session_id: sid,
      status: "working",
      state: "working",
      capabilities: { read: true, send: true, terminal: true },
    };
    const unlistedInfo: Session = {
      ...row("Stale unlisted info"),
      session_id: sid,
      archived: false,
      status: "offline",
      state: "offline",
      capabilities: { read: true, send: false },
    };
    reset();
    Object.assign(getState(), { features: [SESSIONS_LOOKUP_FEATURE] });
    try {
      // 1. In-flight /info returns unlisted AFTER a WS push already placed the listed row in the store.
      const pendingInfo = deferred<Session>();
      vi.mocked(api)
        .mockResolvedValueOnce(page([]))
        .mockReturnValueOnce(pendingInfo.promise);
      const emitted: DetailState[] = [];
      const model = new SessionDetailLoader(
        "demo",
        sid,
        () => true,
        () => getSession("demo", sid),
        (r) => applyCompleteSessions([r]),
        (st) => emitted.push(st),
      );
      made.push(model);
      const loadTask = model.load();
      await tick();
      // WS delivers the real listed row while /info is still in flight.
      applyCompleteSessions([listedAgent]);
      pendingInfo.resolve(unlistedInfo);
      await loadTask;
      expect(getSession("demo", sid)).toEqual(listedAgent);
      expect(getSession("demo", sid)?.unlisted).toBeUndefined();
      expect(emitted.at(-1)).toMatchObject({ loading: false, missing: false, ready: true, snapshot: { row: listedAgent } });

      // 2. Direct applyCompleteSessions refuses to let an unlisted row overwrite a listed agent row.
      applyCompleteSessions([{ ...unlistedInfo, unlisted: true }]);
      expect(getSession("demo", sid)).toEqual(listedAgent);

      // 3. Direct applyCompleteSessions refuses to overwrite state.assistant.conversations or shadow it in state.sessions.
      const asstSid = "asst-live-1";
      const listedAssistant: Session = {
        ...row("Live assistant chat"),
        session_id: asstSid,
        assistant: true,
        status: "idle",
        state: "idle",
        capabilities: { read: true, send: true },
      };
      const unlistedAssistant: Session = {
        ...row("Stale unlisted assistant"),
        session_id: asstSid,
        assistant: true,
        archived: false,
        unlisted: true,
        status: "offline",
        state: "offline",
        capabilities: { read: true, send: false },
      };
      Object.assign(getState(), {
        assistant: {
          machine_id: "demo",
          main: "main-1",
          conversations: [listedAssistant],
        } as unknown as AssistantInfo,
      });
      applyCompleteSessions([unlistedAssistant]);
      expect(getState().assistant?.conversations.find((c) => c.session_id === asstSid)).toEqual(listedAssistant);
      expect((getState().sessions.demo ?? []).find((s) => s.session_id === asstSid)).toBeUndefined();
      expect(getSession("demo", asstSid)).toEqual(listedAssistant);

      // 4. In-flight /info unlisted reply while a trailing invalidation is queued is discarded and re-read.
      const queuedSid = "race-queued";
      const queuedListed = { ...listedAgent, session_id: queuedSid, title: "Fresh after hint" };
      const pendingQueuedInfo = deferred<Session>();
      vi.mocked(api).mockReset();
      vi.mocked(api)
        .mockResolvedValueOnce(page([]))
        .mockReturnValueOnce(pendingQueuedInfo.promise)
        .mockResolvedValueOnce(page([queuedListed]));
      const queuedCommit = vi.fn<(r: Session) => void>();
      const queuedModel = new SessionDetailLoader(
        "demo",
        queuedSid,
        () => true,
        () => getSession("demo", queuedSid),
        (r) => { queuedCommit(r); applyCompleteSessions([r]); },
        () => {},
      );
      made.push(queuedModel);
      const firstRun = queuedModel.load();
      await tick();
      queuedModel.hint();
      pendingQueuedInfo.resolve({ ...unlistedInfo, session_id: queuedSid });
      await firstRun;
      expect(queuedCommit).toHaveBeenCalledTimes(1);
      expect(queuedCommit).toHaveBeenCalledWith(queuedListed);
      expect(getSession("demo", queuedSid)).toEqual(queuedListed);
    } finally {
      vi.mocked(api).mockReset();
      reset();
    }
  });
});

describe("retired external runtime ids", () => {
  it.each(RETIRED_IDS)("keeps %s exact and shows its archived snapshot read-only", async (sid) => {
    Object.assign(getState(), { features: [AGENT_ARCHIVES_FEATURE, SESSIONS_LOOKUP_FEATURE] });
    vi.mocked(api).mockResolvedValueOnce(page([retiredRow(sid)]));
    const model = loader(true, null, sid);
    try {
      await model.load();
      expect(commit).toHaveBeenCalledWith(expect.objectContaining({ session_id: sid, archived: true, agent: "Agent" }));
      expect(states.at(-1)).toMatchObject({ loading: false, error: "", missing: false, ready: true });
      const [path] = vi.mocked(api).mock.calls[0];
      const params = new URL(path, "http://demo").searchParams;
      expect(params.get("machine_id")).toBe("demo");
      expect(params.get("session_id")).toBe(sid);
      expectOnlySessionReads();
    } finally {
      vi.mocked(api).mockReset();
      noteArchivedList([]);
      reset();
    }
  });

  it.each(RETIRED_IDS)("falls back to missing when archive metadata for %s is unavailable", async (sid) => {
    Object.assign(getState(), { features: [AGENT_ARCHIVES_FEATURE, SESSIONS_LOOKUP_FEATURE] });
    vi.mocked(api)
      .mockResolvedValueOnce(page([]))
      .mockRejectedValueOnce(new ApiError(404, "Not found", {}))
      .mockRejectedValueOnce(new ApiError(503, "Unavailable", { code: "archive_unavailable" }));
    try {
      await expect(exactSession("demo", sid)).resolves.toBeUndefined();
      expect(api).toHaveBeenCalledTimes(3);
      expect(vi.mocked(api).mock.calls[2][0]).toContain("/sessions/archived?machine_id=demo");
      expectOnlySessionReads();
    } finally {
      vi.mocked(api).mockReset();
      noteArchivedList([]);
      reset();
    }
  });

  it("renders the opaque id as an unavailable session without an exception or a write", async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    reset();
    Object.assign(getState(), { conn: "online", features: [AGENT_ARCHIVES_FEATURE, SESSIONS_LOOKUP_FEATURE] });
    const sid = RETIRED_IDS[0];
    vi.mocked(api)
      .mockResolvedValueOnce(page([]))
      .mockRejectedValueOnce(new ApiError(404, "Not found", {}))
      .mockRejectedValueOnce(new ApiError(503, "Unavailable", { code: "archive_unavailable" }));
    let shown: Session | undefined;
    let detail: DetailState | undefined;
    const Probe = () => {
      const current = useRuntimeSession("demo", sid);
      shown = current.session;
      detail = current.detail;
      return null;
    };
    const host = document.createElement("div");
    const root = createRoot(host);
    try {
      await act(async () => root.render(createElement(Probe)));
      await act(tick);
      expect(shown).toMatchObject({ machine_id: "demo", session_id: sid, title: sid, status: "idle", state: "unknown", agent: "Agent" });
      expect(detail).toMatchObject({ loading: false, missing: true, ready: false, error: t("runtime-session.missing") });
      expectOnlySessionReads();
    } finally {
      act(() => root.unmount());
      vi.mocked(api).mockReset();
      noteArchivedList([]);
      reset();
    }
  });
});

describe("a failed background read", () => {
  it("keeps its error while reading again, retries with backoff and clears on an answer", async () => {
    vi.useFakeTimers();
    try {
      vi.mocked(api).mockRejectedValueOnce(new Error("first failure")).mockRejectedValueOnce(new Error("second failure"));
      const model = loader();
      await model.load();
      expect(states.at(-1)).toMatchObject({ loading: false, error: "first failure" });
      expect(api).toHaveBeenCalledTimes(1);
      await vi.advanceTimersByTimeAsync(1999);
      expect(api).toHaveBeenCalledTimes(1);
      await vi.advanceTimersByTimeAsync(1);
      expect(api).toHaveBeenCalledTimes(2);
      expect(states.filter((s) => s.loading).at(-1)?.error).toBe("first failure");
      expect(states.at(-1)?.error).toBe("second failure");
      await vi.advanceTimersByTimeAsync(4000);
      expect(api).toHaveBeenCalledTimes(3);
      expect(states.at(-1)).toMatchObject({ loading: false, error: "" });
      await vi.advanceTimersByTimeAsync(120_000);
      expect(api).toHaveBeenCalledTimes(3);
    } finally { vi.useRealTimers(); }
  });
  it("stops retrying when the chat goes away", async () => {
    vi.useFakeTimers();
    try {
      vi.mocked(api).mockRejectedValueOnce(new Error("failure"));
      const model = loader();
      await model.load();
      model.stop();
      await vi.advanceTimersByTimeAsync(120_000);
      expect(api).toHaveBeenCalledTimes(1);
    } finally { vi.useRealTimers(); }
  });
});

// A runtime reconnecting or restarting (#11237) lists none of its sessions for a moment: the lookup finds no row.
describe("a lookup that finds no row", () => {
  it("asks again with backoff a few times, then waits for a hint or Retry", async () => {
    vi.useFakeTimers();
    try {
      vi.mocked(api).mockResolvedValue(page([]));
      const model = loader(true, null);
      await model.load();
      expect(states.at(-1)).toMatchObject({ loading: false, missing: true, ready: false, snapshot: { revision: "checkpoint", row: undefined } });
      expect(api).toHaveBeenCalledTimes(1);
      let wait = 2_000;
      for (let i = 1; i <= MISSING_RETRIES; i++) {
        await vi.advanceTimersByTimeAsync(wait);
        expect(api).toHaveBeenCalledTimes(1 + i);
        wait *= 2;
      }
      await vi.advanceTimersByTimeAsync(10 * 60_000);
      expect(api).toHaveBeenCalledTimes(1 + MISSING_RETRIES);
      // the person's Retry reads now and re-arms the quiet retries
      await model.retry();
      expect(api).toHaveBeenCalledTimes(2 + MISSING_RETRIES);
      await vi.advanceTimersByTimeAsync(2_000);
      expect(api).toHaveBeenCalledTimes(3 + MISSING_RETRIES);
    } finally { vi.useRealTimers(); }
  });
  it("recovers by itself when the row is back", async () => {
    vi.useFakeTimers();
    try {
      vi.mocked(api).mockResolvedValueOnce(page([])).mockResolvedValueOnce(page([]));
      const model = loader(true, null);
      await model.load();
      expect(states.at(-1)).toMatchObject({ missing: true });
      await vi.advanceTimersByTimeAsync(2_000 + 4_000);
      expect(commit).toHaveBeenLastCalledWith(row());
      expect(states.at(-1)).toMatchObject({ loading: false, missing: false, error: "", ready: true, snapshot: { revision: "checkpoint", row: row() } });
      await vi.advanceTimersByTimeAsync(10 * 60_000);
      expect(api).toHaveBeenCalledTimes(3);
    } finally { vi.useRealTimers(); }
  });
  it("stops asking when the chat goes away", async () => {
    vi.useFakeTimers();
    try {
      vi.mocked(api).mockResolvedValue(page([]));
      const model = loader(true, null);
      await model.load();
      model.stop();
      await vi.advanceTimersByTimeAsync(10 * 60_000);
      expect(api).toHaveBeenCalledTimes(1);
    } finally { vi.useRealTimers(); }
  });
});

describe("a live session confirmed by /info while sessions.list lags", () => {
  it("does not mark missing, retries gently past MISSING_RETRIES, and converges when the full row arrives", async () => {
    vi.useFakeTimers();
    Object.assign(getState(), { features: [AGENT_ARCHIVES_FEATURE, SESSIONS_LOOKUP_FEATURE] });
    const liveInfo = { session_id: "row/with/slashes", cwd: "/demo/.persona/assistant", model: "claude-opus", launcher: "claude", turns: 1 };
    let listed = false;
    vi.mocked(api).mockImplementation(async (path) => {
      if (path.startsWith("/sessions?")) return listed ? page([row("Synced row")]) : page([]);
      if (path.endsWith("/info")) return liveInfo;
      return {};
    });
    const model = loader(true, row("Seeded start row"));
    try {
      await model.load();
      expect(commit).not.toHaveBeenCalled();
      expect(states.at(-1)).toMatchObject({ loading: false, missing: false, error: "", legacy: false, ready: false });

      // Retries continue past MISSING_RETRIES (2s + 4s + 8s + 16s + 32s + 60s = 122s) while /info confirms liveness.
      for (const wait of [2_000, 4_000, 8_000, 16_000, 32_000, 60_000]) {
        await vi.advanceTimersByTimeAsync(wait);
        expect(states.at(-1)).toMatchObject({ loading: false, missing: false, error: "" });
      }
      const callsBeforeSync = vi.mocked(api).mock.calls.length;
      expect(callsBeforeSync).toBe(2 * 7);

      // Once sessions.list catches up, the full row commits and polling stops.
      listed = true;
      await vi.advanceTimersByTimeAsync(60_000);
      expect(commit).toHaveBeenCalledWith(row("Synced row"));
      expect(states.at(-1)).toMatchObject({ loading: false, missing: false, error: "", ready: true });
      const callsAfterSync = vi.mocked(api).mock.calls.length;
      await vi.advanceTimersByTimeAsync(5 * 60_000);
      expect(vi.mocked(api).mock.calls.length).toBe(callsAfterSync);
    } finally {
      vi.useRealTimers();
      vi.mocked(api).mockReset();
      reset();
    }
  });

  it("still marks missing when /info returns 404 and stops on conversation_deleted", async () => {
    Object.assign(getState(), { features: [AGENT_ARCHIVES_FEATURE, SESSIONS_LOOKUP_FEATURE] });
    vi.mocked(api)
      .mockResolvedValueOnce(page([]))
      .mockRejectedValueOnce(new ApiError(404, "Not found", {}));
    const model = loader(true, null);
    try {
      await model.load();
      expect(states.at(-1)).toMatchObject({ loading: false, missing: true, error: t("runtime-session.missing") });

      vi.mocked(api)
        .mockResolvedValueOnce(page([]))
        .mockRejectedValueOnce(new ApiError(410, "Deleted", { code: "conversation_deleted" }));
      await model.retry();
      expect(getSession("demo", "row/with/slashes")?.deleted).toBe(true);
    } finally {
      vi.mocked(api).mockReset();
      reset();
    }
  });

  it("keeps deliverySession strict without falling back to /info", async () => {
    Object.assign(getState(), { features: [AGENT_ARCHIVES_FEATURE, SESSIONS_LOOKUP_FEATURE] });
    vi.mocked(api).mockResolvedValueOnce(page([]));
    try {
      expect(await deliverySession("demo", "row/with/slashes", "assistant")).toBeUndefined();
      expect(vi.mocked(api).mock.calls.map(([path]) => path)).toEqual([
        "/sessions?summary=0&limit=50&machine_id=demo&session_id=row%2Fwith%2Fslashes&include_archived=1",
      ]);
    } finally {
      vi.mocked(api).mockReset();
      reset();
    }
  });
});

describe("active-chat snapshot lifecycle", () => {
  it("loads all full task/configuration fields on initial entry and invalidation", async () => {
    const model = loader();
    await model.load();
    expect(commit).toHaveBeenLastCalledWith(row());
    vi.mocked(api).mockResolvedValueOnce(page([{ ...row("Updated title"), background: undefined, subagents: undefined, workflows: undefined, queued: undefined }]));
    await model.load();
    expect(commit.mock.calls[1][0].background).toBeUndefined();
    expect(commit.mock.calls[1][0].queued).toBeUndefined();
    expect(states.at(-1)?.loading).toBe(false);
  });
  it("coalesces a burst into one in-flight and one trailing query", async () => {
    const pending = deferred<ReturnType<typeof page>>();
    vi.mocked(api).mockReturnValueOnce(pending.promise);
    const model = loader();
    const first = model.load();
    await tick();
    expect(model.load()).toBe(first);
    expect(model.load()).toBe(first);
    pending.resolve(page());
    await first;
    expect(api).toHaveBeenCalledTimes(2);
    expect(commit).toHaveBeenCalledTimes(2);
  });
  it("keeps saying the session is gone while it asks again", async () => {
    const model = loader(true, null);
    vi.mocked(api).mockResolvedValueOnce(page([]));
    await model.load();
    const pending = deferred<ReturnType<typeof page>>();
    vi.mocked(api).mockReturnValueOnce(pending.promise);
    const again = model.load();
    await tick();
    expect(states.at(-1)).toMatchObject({ loading: true, missing: true });
    pending.resolve(page());
    await again;
    expect(states.at(-1)).toMatchObject({ loading: false, missing: false, error: "" });
  });
  it("keeps existing data on missing or failed lookup", async () => {
    const model = loader();
    vi.mocked(api).mockResolvedValueOnce(page([]));
    await model.load();
    expect(commit).not.toHaveBeenCalled();
    expect(states.at(-1)?.missing).toBe(true);
    vi.mocked(api).mockRejectedValueOnce(new Error("Temporary failure"));
    await model.load();
    expect(commit).not.toHaveBeenCalled();
    expect(states.at(-1)?.error).toBe("Temporary failure");
  });
  it("drops a previous chat's response after unmount", async () => {
    const pending = deferred<ReturnType<typeof page>>();
    vi.mocked(api).mockReturnValueOnce(pending.promise);
    const model = loader();
    const task = model.load();
    await tick();
    model.stop();
    pending.resolve(page());
    await task;
    expect(commit).not.toHaveBeenCalled();
  });
  it("reconnect restarts the generation and ignores an old epoch response", async () => {
    const pending = deferred<ReturnType<typeof page>>();
    vi.mocked(api).mockReturnValueOnce(pending.promise).mockResolvedValueOnce(page([row("New epoch")]));
    const model = loader();
    const old = model.load();
    await tick();
    await model.restart();
    pending.resolve(page([row("Stale epoch")]));
    await old;
    expect(commit).toHaveBeenCalledTimes(1);
    expect(commit.mock.calls[0][0].title).toBe("New epoch");
  });
  it("a stop from a state subscriber prevents launching the request", async () => {
    let model: SessionDetailLoader;
    model = new SessionDetailLoader("demo", "row/with/slashes", () => true, () => row(), commit, () => model.stop());
    await model.load();
    expect(api).not.toHaveBeenCalled();
  });
});

describe("older-hub fallback never reloads the whole collection", () => {
  it("uses the existing complete cache without any lookup request", async () => {
    await loader(false).load();
    expect(api).not.toHaveBeenCalled();
    expect(states.at(-1)?.legacy).toBe(true);
  });
  it("uses only the existing per-session info route for an unlisted old chat", async () => {
    await loader(false, null).load();
    expect(vi.mocked(api).mock.calls.map(([path]) => path)).toEqual(["/sessions/demo/row%2Fwith%2Fslashes/info"]);
    expect(commit).not.toHaveBeenCalled();
  });
  it("retains cached details when an old hub ignores session_id", async () => {
    vi.mocked(api).mockResolvedValueOnce({ ...page([row(), row("Unrelated")]), total: 8000, has_more: true, next_cursor: "bad" });
    await loader().load();
    expect(api).toHaveBeenCalledTimes(1);
    expect(commit).not.toHaveBeenCalled();
    expect(states.at(-1)?.legacy).toBe(true);
  });
  it("retains cache on unsupported lookup without requesting the complete list", async () => {
    vi.mocked(api).mockRejectedValueOnce(new ApiError(404, "Unsupported", { code: "unsupported_feature" }));
    await loader().load();
    expect(api).toHaveBeenCalledTimes(1);
    expect(commit).not.toHaveBeenCalled();
    expect(states.at(-1)?.legacy).toBe(true);
  });
  it("never reads info or legacy lists after a permission failure", async () => {
    vi.mocked(api).mockRejectedValueOnce(new ApiError(403, "Forbidden", { code: "forbidden" }));
    await loader().load();
    expect(api).toHaveBeenCalledTimes(1);
    expect(states.at(-1)?.legacy).toBe(false);
    expect(states.at(-1)?.error).toBeTruthy();
  });
  it("reads the latest capability after a downgrade/reconnect", async () => {
    let supported = true;
    const pending = deferred<ReturnType<typeof page>>();
    vi.mocked(api).mockReturnValueOnce(pending.promise);
    const model = new SessionDetailLoader("demo", "row/with/slashes", () => supported, () => row(), commit, (state) => states.push(state));
    const old = model.load();
    await tick();
    supported = false;
    await model.restart();
    pending.resolve(page());
    await old;
    expect(api).toHaveBeenCalledTimes(1);
    expect(commit).not.toHaveBeenCalled();
    expect(states.at(-1)?.legacy).toBe(true);
  });
});

describe("older-hub chat opened before the list brings its row (#2450)", () => {
  it("clears the no-details notice once the row lands, without asking for the list", async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    reset();
    Object.assign(getState(), { conn: "online", features: [] });
    vi.mocked(api).mockResolvedValue({});
    const seen: DetailState[] = [];
    const Probe = () => {
      seen.push(useRuntimeSession("demo", "row/with/slashes").detail);
      return null;
    };
    const host = document.createElement("div");
    const root = createRoot(host);
    try {
      await act(async () => root.render(createElement(Probe)));
      await act(tick);
      expect(seen.at(-1)).toMatchObject({ loading: false, legacy: true, error: t("runtime-session.metadata_unavailable") });
      await act(async () => upsertSession(row()));
      await act(tick);
      expect(seen.at(-1)).toMatchObject({ loading: false, legacy: true, error: "" });
      // only the per-session info route, once: the list (/sessions) is never asked for
      expect(vi.mocked(api).mock.calls.map(([path]) => path)).toEqual(["/sessions/demo/row%2Fwith%2Fslashes/info"]);
    } finally {
      act(() => root.unmount());
      reset();
    }
  });
});
