// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Star, StarInput } from "./starred-rows";

const io = vi.hoisted(() => ({
  request: vi.fn(),
  fullItem: vi.fn(),
  signal: new Map<string, () => void>(),
  toast: vi.fn(),
  rows: new Map<string, { id?: string; pending?: "add" | "remove"; seq?: number }>(),
  canWrite: false,
}));

vi.mock("./api", async (original) => ({
  ...await original<typeof import("./api")>(),
  api: io.request,
  fullItem: io.fullItem,
}));
vi.mock("./store", async (original) => ({
  ...await original<typeof import("./store")>(),
  onHubEvent: (type: string, listener: () => void) => {
    io.signal.set(type, listener);
    return () => io.signal.delete(type);
  },
}));
vi.mock("../ui/atoms", async (original) => ({
  ...await original<typeof import("../ui/atoms")>(),
  toast: io.toast,
}));
vi.mock("./starred-rows", async (original) => ({
  ...await original<typeof import("./starred-rows")>(),
  setStarredRows: (rows: typeof io.rows, canWrite?: boolean) => {
    io.rows = rows;
    if (canWrite !== undefined) io.canWrite = canWrite;
  },
}));

import { setPairedToken, setToken } from "./api";
import { chooseManager, MANAGER_HEADER, resetManagerChoice, settleRosterDefault } from "./manager-choice";
import { addStar, checkStarSource, loadLegacyStarRefs, removeStar, resetStarredForTest, startStarred } from "./starred";
import { positionalStar, starrable, starKey } from "./starred-rows";
import type { Transcript } from "../views/chat/useTranscript";
import { landMessage, readStarTarget } from "../views/chat/land-message";

const input: StarInput = {
  machine_id: "test-machine", session_id: "test-session", item_id: "test-item",
  conversation: "agent", role: "assistant", title: "Review", speaker: "Agent", text: "A useful reply.",
};
const star: Star = { ...input, id: "saved-star", starred_at: "2026-11-20T00:00:00Z" };
const key = starKey(input);
let refs: Star[] = [];

beforeEach(() => {
  resetManagerChoice();
  setToken("mock");
  settleRosterDefault();
  refs = [];
  io.toast.mockReset();
  io.request.mockReset();
  io.fullItem.mockReset();
  io.request.mockImplementation(async (_path: string, options: { method?: string }) => {
    if (!options.method) return { refs: refs.slice(), can_write: true };
    throw new Error("Unexpected write");
  });
});
afterEach(() => resetStarredForTest());

it("shows pending immediately, bounds Unicode text, and preserves the prior marker on a failed remove", async () => {
  startStarred();
  let complete: (value: { star: Star }) => void = () => {};
  io.request.mockImplementationOnce((_path, request) => {
    const body = request.json as StarInput;
    expect([...body.text]).toHaveLength(4000);
    expect(body.omitted_chars).toBe(2);
    return new Promise((resolve) => { complete = resolve; });
  });
  const saving = addStar({ ...input, text: "🌱".repeat(4002) });
  expect(io.rows.get(key)).toEqual({ id: undefined, pending: "add" });
  refs = [star];
  complete({ star });
  await saving;
  expect(io.rows.get(key)).toEqual({ id: star.id });
  io.request.mockRejectedValueOnce(new Error("Service unavailable"));
  const removing = removeStar(star);
  expect(io.rows.get(key)).toEqual({ id: star.id, pending: "remove" });
  expect(await removing).toBe(false);
  expect(io.rows.get(key)).toEqual({ id: star.id });
  expect(io.toast.mock.lastCall?.[1]).toBe("error");
});

it("keeps delayed writes and undo in their original assistant and credential generation", async () => {
  refs = [star];
  startStarred();
  await Promise.resolve();
  io.request.mockResolvedValueOnce({ removed: star });
  refs = [];
  expect(await removeStar(star)).toBe(true);
  const undo = io.toast.mock.lastCall?.[2].run as () => void;
  chooseManager("another");
  const requests = io.request.mock.calls.length;
  undo();
  expect(io.request.mock.calls).toHaveLength(requests);

  let complete: (value: { star: Star }) => void = () => {};
  io.request.mockImplementationOnce((_path, opts) => {
    expect(opts.headers[MANAGER_HEADER]).toBe("another");
    return new Promise((resolve) => { complete = resolve; });
  });
  const writing = addStar(input);
  setPairedToken("mock");
  complete({ star });
  await writing;
  expect(io.rows.get(key)).toBeUndefined();
  expect(io.toast).toHaveBeenCalledTimes(1);
});

it("rereads compact references on changes, not full snapshots", async () => {
  startStarred();
  await Promise.resolve();
  refs = [star];
  io.signal.get("assistant_starred")?.();
  await Promise.resolve();
  expect(io.rows.get(key)?.id).toBe(star.id);
  expect(io.request.mock.calls.map(([path]) => path)).toEqual([
    "/assistant/starred?index=1", "/assistant/starred?index=1",
  ]);
});

it("reads only the visible legacy session and checks the saved handle before recovering a time", async () => {
  const legacy = { id: star.id, machine_id: "demo", session_id: "trip", item_id: "8#0", conversation: "agent" } as const;
  const current = { ...star, ...legacy, role: "user", written_at: "2026-12-01T10:20:00Z" } as const;
  io.request.mockResolvedValueOnce({ refs: [legacy], can_write: true });
  startStarred();
  await Promise.resolve();
  await loadLegacyStarRefs("demo", "other");
  expect(io.request).toHaveBeenCalledTimes(1);
  io.request.mockResolvedValueOnce({ stars: [{ ...current, id: "other" }, { ...current, session_id: "other" }] });
  await loadLegacyStarRefs("demo", "trip");
  expect(io.rows.has(starKey(current))).toBe(false);
  io.request.mockResolvedValueOnce({ refs: [legacy], can_write: true });
  io.signal.get("assistant_starred")?.();
  await Promise.resolve();
  io.request.mockResolvedValueOnce({ stars: [current] });
  await Promise.all([loadLegacyStarRefs("demo", "trip"), loadLegacyStarRefs("demo", "trip")]);
  expect(io.request.mock.calls.map(([path]) => path)).toEqual([
    "/assistant/starred?index=1", "/assistant/starred?session=demo%2Ftrip",
    "/assistant/starred?index=1", "/assistant/starred?session=demo%2Ftrip",
  ]);
  expect(io.rows.get(starKey(current))).toEqual({ id: star.id });
  expect(io.rows.has(starKey(legacy))).toBe(false);
});

it("keeps two proven revisions of a reused position independent in the compact index", async () => {
  const first = { ...star, id: "original", item_id: "line12#0", source_fingerprint: "a".repeat(32) };
  const second = { ...first, id: "replacement", source_fingerprint: "b".repeat(32) };
  const legacy = { ...first, id: "legacy", source_fingerprint: undefined };
  refs = [first, second, legacy];
  startStarred();
  await Promise.resolve();
  expect(io.rows.get(starKey(first))?.id).toBe("original");
  expect(io.rows.get(starKey(second))?.id).toBe("replacement");
  expect(io.rows.get(starKey(legacy))?.id).toBe("legacy");
  expect(io.rows.get(starKey({ ...second, source_fingerprint: "c".repeat(32) }))).toBeUndefined();
  expect(readStarTarget(`star:${first.source_fingerprint}:${first.item_id}`)).toEqual({ fingerprint: first.source_fingerprint, item: first.item_id });
  expect(readStarTarget("star:bad:line12#0")).toBeUndefined();
});

it("retires an in-flight positional original lookup after switching assistants", async () => {
  const positional = { ...star, item_id: "line12#0", source_fingerprint: "a".repeat(32) };
  const item = { id: positional.item_id, source_fingerprint: positional.source_fingerprint };
  startStarred();
  let complete: (data: typeof item) => void = () => {};
  io.fullItem.mockImplementationOnce(() => new Promise((resolve) => { complete = resolve; }));
  const checking = checkStarSource(positional);
  chooseManager("another");
  chooseManager(null);
  complete(item);
  await expect(checking).resolves.toBe("retired");
  io.fullItem.mockResolvedValueOnce({ ...item, source_fingerprint: "b".repeat(32) });
  await expect(checkStarSource(positional)).resolves.toBe("unavailable");
});

it("indexes identical item IDs separately in Agent and Assistant chats", async () => {
  const agent = { ...star, id: "agent-star" };
  const assistant = { ...star, conversation: "assistant" as const, id: "assistant-star" };
  refs = [agent, assistant];
  startStarred();
  await Promise.resolve();
  expect(io.rows.get(starKey(agent))?.id).toBe(agent.id);
  expect(io.rows.get(starKey(assistant))?.id).toBe(assistant.id);
});

it("propagates optional seq on addStar, compact index refs, and optimistic pending rows", async () => {
  const sequenced = { ...star, id: "seq-star", item_id: "reply-9#0", seq: 42 };
  refs = [sequenced];
  startStarred();
  await Promise.resolve();
  expect(io.rows.get(starKey(sequenced))).toEqual({ id: "seq-star", seq: 42 });
  expect(io.canWrite).toBe(true);

  const nextInput: StarInput = { ...star, item_id: "reply-10#0", seq: 58, text: "Important conclusion" };
  let finishPost: (data: { star: Star }) => void = () => {};
  io.request.mockImplementationOnce(async (path: string, init?: { method?: string; json?: StarInput }) => {
    expect(path).toBe("/assistant/starred");
    expect(init?.method).toBe("POST");
    expect(init?.json?.seq).toBe(58);
    return new Promise((resolve) => { finishPost = resolve; });
  });
  const pendingAdd = addStar(nextInput);
  expect(io.rows.get(starKey(nextInput))).toEqual({ id: undefined, pending: "add", seq: 58 });
  const created: Star = { ...nextInput, id: "star-58", starred_at: "2026-12-02T00:00:00Z" };
  refs = [sequenced, created];
  finishPost({ star: created });
  await pendingAdd;
  expect(io.rows.get(starKey(nextInput))).toEqual({ id: "star-58", seq: 58 });
});

it("keeps segmented position keys and links bound to the exact transcript proof", async () => {
  const item = "segment:Part2:line12#0";
  const digest = "a".repeat(32);
  const fingerprint = "segment:Part2:" + digest;
  const origin = { mid: star.machine_id, sid: star.session_id, item };
  const saved = { ...star, item_id: item, source_fingerprint: fingerprint };
  expect(positionalStar(item)).toBe(true);
  expect(starrable({ ...origin, fingerprint })).toBe(true);
  const upper = "segment:Part2:" + digest.toUpperCase();
  expect(starrable({ ...origin, fingerprint: upper })).toBe(true);
  expect(starKey({ ...saved, source_fingerprint: upper })).toBe(starKey(saved));
  expect(readStarTarget(`star:${upper}:${item}`)).toEqual({ item, fingerprint });
  expect(JSON.parse(starKey(saved))[4]).toBe(fingerprint);
  expect(JSON.parse(starKey({ ...saved, source_fingerprint: undefined }))[4]).toBe("saved:" + saved.id);
  expect(readStarTarget(`star:${fingerprint}:${item}`)).toEqual({ item, fingerprint });
  expect(readStarTarget(`star:${fingerprint}:line12#0`)).toBeUndefined();
  expect(starrable({ ...origin, item: "line12#0", fingerprint })).toBe(false);
  for (const bad of ["", digest, "segment::" + digest, "segment:part2:" + digest, fingerprint + "a", fingerprint.slice(0, -1) + "g"]) {
    expect(starrable({ ...origin, fingerprint: bad })).toBe(false);
    expect(readStarTarget(`star:${bad}:${item}`)).toBeUndefined();
    await expect(checkStarSource({ ...saved, source_fingerprint: bad })).resolves.toBe("unavailable");
  }
  expect(io.fullItem).not.toHaveBeenCalled();
  io.fullItem.mockResolvedValueOnce({ id: item, source_fingerprint: upper });
  await expect(checkStarSource(saved)).resolves.toBe("verified");
  io.fullItem.mockResolvedValueOnce({ id: item, source_fingerprint: fingerprint });
  await expect(checkStarSource({ ...saved, source_fingerprint: upper })).resolves.toBe("verified");
  io.fullItem.mockResolvedValueOnce({ id: item, source_fingerprint: fingerprint });
  await expect(checkStarSource(saved)).resolves.toBe("verified");
  io.fullItem.mockResolvedValueOnce({ id: item, source_fingerprint: "segment:Part2:" + "b".repeat(32) });
  await expect(checkStarSource(saved)).resolves.toBe("unavailable");
  for (const stable of ["msg-1", "segment:Part2:msg-1"]) {
    expect(positionalStar(stable)).toBe(false);
    expect(starKey({ ...star, item_id: stable, source_fingerprint: "" })).toBe(starKey({ ...star, item_id: stable }));
    expect(starrable({ ...origin, item: stable })).toBe(true);
    expect(starrable({ ...origin, item: stable, fingerprint })).toBe(false);
    await expect(checkStarSource({ ...star, item_id: stable })).resolves.toBe("verified");
  }
});

it("lands on a segmented star only when the full item, transcript and row agree", async () => {
  const id = "segment:Part2:line12#0";
  const fingerprint = "segment:Part2:" + "a".repeat(32);
  const upper = "segment:Part2:" + "A".repeat(32);
  const scroller = document.createElement("div");
  const row = document.createElement("div");
  row.dataset.items = id;
  row.dataset.sourceFingerprint = upper;
  const stale = row.cloneNode() as HTMLElement;
  stale.dataset.sourceFingerprint = "segment:part2:" + "a".repeat(32);
  scroller.append(stale, row);
  const land = vi.fn();
  const item = { id, seq: 12, kind: "text", role: "assistant", source_fingerprint: upper };
  io.fullItem.mockResolvedValueOnce(item);
  const view = {
    scope: "m/s", transcript: () => ({ items: [item] } as Transcript),
    lineFor: () => undefined, beginSeek: () => scroller, land,
  };
  vi.stubGlobal("CSS", { escape: (value: string) => value });
  try {
    await landMessage({ target: `star:${fingerprint}:${id}`, mid: "m", sid: "s", view, fromLink: true,
      current: () => true, loadEarlier: async () => {} });
    await vi.waitFor(() => expect(land).toHaveBeenCalledWith(row, scroller));
    expect(io.toast).not.toHaveBeenCalled();
  } finally {
    vi.unstubAllGlobals();
  }
});
