// The lazy message controls need the compact index. The sidebar's count and access have their own smaller summary in
// starred-summary.ts; requests and snapshot text remain in the on-demand starred.ts.
import { useSyncExternalStore } from "react";
import type { Item } from "./types";

/** Transcript location as the chat already holds it. */
export type StarOrigin = {
  mid: string;
  sid: string;
  item: string;
  seq?: number;
  fingerprint?: string;
  userInputs?: readonly Item[];
  merged?: boolean;
};

export interface StarSource {
  machine_id: string;
  session_id: string;
  item_id: string;
  conversation: "assistant" | "agent";
  source_fingerprint?: string;
}

export interface StarInput extends StarSource {
  role: "user" | "assistant";
  title: string;
  speaker: string;
  source_manager?: string;
  written_at?: string;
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

/** Cold turns only have the saved index. Loaded positions must still carry the same proof. */
export function matchesStarSource(item: string, proof: string, loaded: ReadonlyMap<string, string>): boolean {
  const saved = starProof(item, proof);
  return saved !== undefined && (!saved || !loaded.has(item) || starProof(item, loaded.get(item)) === saved);
}

export const starrable = (source?: StarOrigin): source is StarOrigin =>
  !!source && verifiedStarSource(source.item, source.fingerprint);

export function starKey(s: StarSource & { id?: string }) {
  const proof = starProof(s.item_id, s.source_fingerprint) ?? (s.id ? `saved:${s.id}` : s.source_fingerprint ?? "");
  return JSON.stringify([s.machine_id, s.session_id, s.item_id, s.conversation, proof]);
}

export type StarMark = { id?: string; pending?: "add" | "remove"; seq?: number };
const empty: StarMark = {};
let rows: ReadonlyMap<string, StarMark> = new Map();
let hubWritable = false;
const listeners = new Set<() => void>();
const subscribe = (listener: () => void) => (listeners.add(listener), () => void listeners.delete(listener));

export function setStarredRows(next: ReadonlyMap<string, StarMark>, canWrite?: boolean) {
  rows = new Map([...next].map(([key, mark]) => {
    const previous = rows.get(key);
    return [key, previous && previous.id === mark.id && previous.pending === mark.pending && previous.seq === mark.seq ? previous : mark];
  }));
  if (canWrite !== undefined) hubWritable = canWrite;
  listeners.forEach((listener) => listener());
}

export function useStarMark(source: StarSource | undefined): StarMark {
  const key = source && starKey(source);
  return useSyncExternalStore(subscribe, () => (key && rows.get(key)) || empty, () => empty);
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
