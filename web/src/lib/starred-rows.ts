// The lazy message controls need the compact index. The sidebar's count and access have their own smaller summary in
// starred-summary.ts; requests and snapshot text remain in the on-demand starred.ts.
import { useEffect, useSyncExternalStore } from "react";
import type { Item } from "./types";

/** Transcript location as the chat already holds it. */
export type StarOrigin = {
  mid: string;
  sid: string;
  item: string;
  seq?: number;
  fingerprint?: string;
  generation?: string;
  ts?: string;
  userInputs?: readonly Item[];
  merged?: boolean;
};

export interface StarSource {
  machine_id: string;
  session_id: string;
  item_id: string;
  conversation: "assistant" | "agent";
  source_fingerprint?: string;
  input_generation?: string;
  written_at?: string;
  role?: "user" | "assistant";
}

export interface StarInput extends StarSource {
  role: "user" | "assistant";
  title: string;
  speaker: string;
  source_manager?: string;
  /** Optional transcript sequence number for mapping stars onto turns in cold, non-persisted sessions (#19893). */
  seq?: number;
  text: string;
  omitted_chars?: number;
}

export interface Star extends StarInput {
  id: string;
  starred_at: string;
}

const position = /^(segment:[^:]+:)?line[0-9]+#[0-9]+$/;
export const positionalStar = (item: string) => position.test(item);

/** A stable ID has an empty proof. Undefined means the source cannot be verified. */
export function starProof(item: string, fingerprint?: string): string | undefined {
  const match = position.exec(item);
  if (!match) return fingerprint ? undefined : "";
  const prefix = match[1] ?? "";
  if (!fingerprint?.startsWith(prefix)) return undefined;
  const digest = fingerprint.slice(prefix.length);
  return /^[a-fA-F0-9]{32}$/.test(digest) ? prefix + digest.toLowerCase() : undefined;
}

export const verifiedStarSource = (item: string, fingerprint?: string) => starProof(item, fingerprint) !== undefined;

export const numericInputID = (id: string) => /^\d+#\d+$/.test(id);

function inputKey(generation?: string, ts?: string) {
  const stamp = Date.parse(ts ?? "");
  return generation ? "generation:" + generation : Number.isFinite(stamp) ? "time:" + stamp : undefined;
}

export function indexStarItem(index: Map<string, string>, item: Item) {
  if (positionalStar(item.id)) index.set(item.id, item.source_fingerprint ?? "");
  if (item.role === "user" && numericInputID(item.id)) {
    index.set(item.id, inputKey(item.input_generation, item.ts) ?? "");
    if (item.ts) index.set("time:" + item.id, inputKey(undefined, item.ts) ?? "");
  }
}

/** Cold turns only have the saved index. Loaded positions must still carry the same proof. */
export function matchesStarSource(item: string, proof: string, loaded: ReadonlyMap<string, string>): boolean {
  if (numericInputID(item)) {
    if (proof.startsWith("time:")) return loaded.get("time:" + item) === proof;
    if (proof) return loaded.get(item) === proof;
    if (loaded.has(item)) return false;
  }
  const saved = starProof(item, proof);
  return saved !== undefined && (!saved || !loaded.has(item) || starProof(item, loaded.get(item)) === saved);
}

export const starrable = (source?: StarOrigin): source is StarOrigin =>
  !!source && verifiedStarSource(source.item, source.fingerprint);

export function starKey(s: StarSource & { id?: string }) {
  const numeric = s.conversation === "agent" && numericInputID(s.item_id) && (s.role === "user" || !!s.input_generation);
  const identity = numeric ? inputKey(s.input_generation, s.written_at) : starProof(s.item_id, s.source_fingerprint);
  const proof = identity ?? (s.id ? "saved:" + s.id : s.source_fingerprint ?? "");
  return JSON.stringify([s.machine_id, s.session_id, s.item_id, s.conversation, proof]);
}

export type StarMark = { id?: string; pending?: "add" | "remove"; seq?: number };
const empty: StarMark = {};
let rows: ReadonlyMap<string, StarMark> = new Map();
let hubWritable = false;
const listeners = new Set<() => void>();
const subscribe = (listener: () => void) => (listeners.add(listener), () => void listeners.delete(listener));

export function setStarredRows(next: ReadonlyMap<string, StarMark>, canWrite?: boolean) {
  unresolved = {};
  rows = new Map([...next].map(([key, mark]) => {
    const previous = rows.get(key);
    return [key, previous && previous.id === mark.id && previous.pending === mark.pending && previous.seq === mark.seq ? previous : mark];
  }));
  if (canWrite !== undefined) hubWritable = canWrite;
  listeners.forEach((listener) => listener());
}

// Older compact indexes omit even the role. A bare address can request
// metadata, but must never light up a user message on its own.
let unresolved: StarMark = {};
export function useStarMark(source: StarSource | undefined): StarMark {
  const key = source && starKey(source);
  const numeric = source?.conversation === "agent" && source.role === "user" && numericInputID(source.item_id);
  const timed = numeric && Number.isFinite(Date.parse(source.written_at ?? "")) &&
    starKey({ ...source, input_generation: undefined });
  const bare = numeric && starKey({ ...source, role: undefined, input_generation: undefined });
  const mark = useSyncExternalStore(subscribe, () => {
    if (!key || key === bare) return empty;
    return rows.get(key) || (timed && rows.get(timed)) || (timed && bare && rows.has(bare) ? unresolved : empty);
  }, () => empty);
  const mid = source?.machine_id, sid = source?.session_id;
  useEffect(() => {
    if (mark === unresolved && mid && sid) void import("./starred").then(({ loadLegacyStarRefs }) => loadLegacyStarRefs(mid, sid));
  }, [mark, mid, sid]);
  return mark;
}

/** Snapshot of all starred-row keys for lazy navigation highlights. */
export function useStarredRowsSnapshot(): ReadonlyMap<string, StarMark> {
  return useSyncExternalStore(subscribe, () => rows, () => emptyRows);
}

/** Whether the selected assistant's hub confirmed writable stars, independent of the Appearance sidebar switch. */
export function useStarredHubWritable(): boolean {
  return useSyncExternalStore(subscribe, () => hubWritable, () => false);
}

const emptyRows: ReadonlyMap<string, StarMark> = new Map();

export { useCanStar, useStarAccess } from "./starred-summary";
