// Per-conversation reading anchor pins persisted in localStorage (#25420).
// Completely orthogonal to global Star (`starred-rows`): zero backend requests, zero model calls,
// and zero dependency on Labs flags. Keeps at most MAX_PINS_PER_CHAT anchors per `${mid}/${sid}` chat.
import { useSyncExternalStore } from "react";

export const MESSAGE_PINS_STORAGE_KEY = "persona.chat-message-pins.v1";
export const MAX_PINS_PER_CHAT = 3;
export const PIN_EXCERPT_MAX = 140;
export const PIN_TEXT_MAX = 16_000;
const MAX_STORED_CHATS = 100;

export type MessagePinRole = "assistant" | "user";

export interface MessagePin {
  /** Stable message/item identifier (`item.id` or `UserMessage.id`). */
  id: string;
  /** Optional `ChatLine.id` (`seg:...`) for direct NavRail turn matching. */
  lineId?: string;
  role: MessagePinRole;
  /** Single-line trimmed summary shown in the sticky anchor bar and NavRail preview. */
  excerpt: string;
  /** Bounded full text preserved for side-panel reading without extra network calls. */
  text: string;
  /** Optional original message timestamp. */
  ts?: string;
  /** Epoch milliseconds when this anchor was pinned. */
  pinnedAt: number;
}

export interface MessagePinSource {
  mid: string;
  sid: string;
  id: string;
  lineId?: string;
  role: MessagePinRole;
  ts?: string;
}

export type PinMessageResult =
  | { ok: true; pin: MessagePin; replaced: boolean }
  | { ok: false; reason: "limit"; max: number }
  | { ok: false; reason: "empty" };

export type TogglePinResult =
  | { action: "pinned"; pin: MessagePin }
  | { action: "unpinned"; pin: MessagePin }
  | { action: "limit"; max: number }
  | { action: "empty" };

export const EMPTY_MESSAGE_PINS: readonly MessagePin[] = Object.freeze([]);

type PinMap = Map<string, readonly MessagePin[]>;

let cache: PinMap | null = null;
const listeners = new Set<() => void>();

function notify() {
  for (const listener of listeners) listener();
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function pinChatKey(mid: string, sid: string): string {
  return `${mid}/${sid}`;
}

/** Cut `text` to at most `max` UTF-16 units without splitting a surrogate pair. */
function cutUnits(text: string, max: number): string {
  if (text.length <= max) return text;
  const last = text.charCodeAt(max - 1);
  return text.slice(0, last >= 0xd800 && last <= 0xdbff ? max - 1 : max);
}

const HTML_COMMENT = /<!--[\s\S]*?-->/g;
const MARKDOWN_LINK = /\[([^\]]*)\]\([^)]*\)/g;

/** Build a clean, single-line plain excerpt from message text or Markdown. */
export function makePinExcerpt(raw: string, max = PIN_EXCERPT_MAX): string {
  const cleaned = raw
    .replace(HTML_COMMENT, "")
    .replace(MARKDOWN_LINK, "$1")
    .replace(/^#{1,6}\s+/gm, "")
    .replace(/^>\s?/gm, "")
    .replace(/^[-+*]\s+/gm, "")
    .replace(/[*`]/g, "")
    .replace(/\s+/g, " ")
    .trim();
  if (!cleaned) return "";
  if (cleaned.length <= max) return cleaned;
  return `${cutUnits(cleaned, Math.max(1, max - 1)).trimEnd()}…`;
}

function boundText(raw: string): string {
  const trimmed = raw.trim();
  if (trimmed.length <= PIN_TEXT_MAX) return trimmed;
  return cutUnits(trimmed, PIN_TEXT_MAX);
}

function parsePin(entry: unknown): MessagePin | null {
  if (!entry || typeof entry !== "object") return null;
  const obj = entry as Record<string, unknown>;
  if (typeof obj.id !== "string" || !obj.id.trim()) return null;
  if (obj.role !== "assistant" && obj.role !== "user") return null;
  const rawText = typeof obj.text === "string" ? boundText(obj.text) : "";
  const rawExcerpt = typeof obj.excerpt === "string" ? obj.excerpt.trim() : "";
  const excerpt = rawExcerpt ? cutUnits(rawExcerpt, PIN_EXCERPT_MAX) : makePinExcerpt(rawText);
  if (!excerpt && !rawText) return null;
  const pinnedAt = typeof obj.pinnedAt === "number" && Number.isFinite(obj.pinnedAt) ? obj.pinnedAt : 0;
  const pin: MessagePin = {
    id: obj.id,
    role: obj.role,
    excerpt: excerpt || cutUnits(rawText, PIN_EXCERPT_MAX),
    text: rawText || excerpt,
    pinnedAt,
  };
  if (typeof obj.lineId === "string" && obj.lineId.trim()) pin.lineId = obj.lineId;
  if (typeof obj.ts === "string" && obj.ts.trim()) pin.ts = obj.ts;
  return Object.freeze(pin);
}

function readFromStorage(): PinMap {
  const map: PinMap = new Map();
  if (typeof localStorage === "undefined") return map;
  let raw: string | null = null;
  try {
    raw = localStorage.getItem(MESSAGE_PINS_STORAGE_KEY);
  } catch {
    return map;
  }
  if (!raw) return map;
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return map;
  }
  if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return map;
  for (const [chatKey, value] of Object.entries(parsed as Record<string, unknown>)) {
    if (!chatKey || !Array.isArray(value)) continue;
    const seen = new Set<string>();
    const list: MessagePin[] = [];
    for (const item of value) {
      const pin = parsePin(item);
      if (!pin || seen.has(pin.id)) continue;
      seen.add(pin.id);
      list.push(pin);
      if (list.length >= MAX_PINS_PER_CHAT) break;
    }
    if (list.length > 0) map.set(chatKey, Object.freeze(list));
  }
  return map;
}

function ensureCache(): PinMap {
  if (!cache) cache = readFromStorage();
  return cache;
}

function trimChats(map: PinMap, keepKey?: string): void {
  if (map.size <= MAX_STORED_CHATS) return;
  const ranked = [...map.entries()].map(([key, pins]) => ({
    key,
    latest: pins.reduce((acc, p) => Math.max(acc, p.pinnedAt), 0),
  }));
  ranked.sort((a, b) => a.latest - b.latest);
  const excess = map.size - MAX_STORED_CHATS;
  let removed = 0;
  for (const entry of ranked) {
    if (removed >= excess) break;
    if (entry.key === keepKey) continue;
    map.delete(entry.key);
    removed++;
  }
}

function serializeMap(map: PinMap): string {
  const out: Record<string, readonly MessagePin[]> = {};
  for (const [key, pins] of map) {
    if (pins.length > 0) out[key] = pins;
  }
  return JSON.stringify(out);
}

function persist(map: PinMap, keepKey?: string): void {
  if (typeof localStorage === "undefined") return;
  trimChats(map, keepKey);
  if (map.size === 0) {
    try {
      localStorage.removeItem(MESSAGE_PINS_STORAGE_KEY);
    } catch {
      // Storage unavailable (private mode or blocked): keep in-memory state.
    }
    return;
  }
  try {
    localStorage.setItem(MESSAGE_PINS_STORAGE_KEY, serializeMap(map));
  } catch {
    // Quota protection: drop oldest chats and retry once, keeping the active chat intact.
    const ranked = [...map.entries()]
      .filter(([key]) => key !== keepKey)
      .map(([key, pins]) => ({ key, latest: pins.reduce((acc, p) => Math.max(acc, p.pinnedAt), 0) }))
      .sort((a, b) => a.latest - b.latest);
    const dropCount = Math.max(1, Math.ceil(ranked.length / 2));
    for (let i = 0; i < dropCount && i < ranked.length; i++) map.delete(ranked[i]!.key);
    try {
      localStorage.setItem(MESSAGE_PINS_STORAGE_KEY, serializeMap(map));
    } catch {
      // Still full or blocked: stay functional in memory without throwing.
    }
  }
}

export function getMessagePins(mid: string, sid: string): readonly MessagePin[] {
  if (!mid || !sid) return EMPTY_MESSAGE_PINS;
  return ensureCache().get(pinChatKey(mid, sid)) ?? EMPTY_MESSAGE_PINS;
}

export function isMessagePinned(mid: string | undefined, sid: string | undefined, id: string | undefined): boolean {
  if (!mid || !sid || !id) return false;
  return getMessagePins(mid, sid).some((pin) => pin.id === id);
}

export function pinMessage(source: MessagePinSource, text: string, now = Date.now()): PinMessageResult {
  const id = source.id.trim();
  const bounded = boundText(text);
  const excerpt = makePinExcerpt(bounded);
  if (!source.mid || !source.sid || !id || !excerpt) return { ok: false, reason: "empty" };

  const map = ensureCache();
  const key = pinChatKey(source.mid, source.sid);
  const current = map.get(key) ?? EMPTY_MESSAGE_PINS;
  const existingIndex = current.findIndex((pin) => pin.id === id);

  if (existingIndex === -1 && current.length >= MAX_PINS_PER_CHAT) {
    return { ok: false, reason: "limit", max: MAX_PINS_PER_CHAT };
  }

  const nextPin: MessagePin = Object.freeze({
    id,
    role: source.role,
    excerpt,
    text: bounded,
    pinnedAt: existingIndex >= 0 ? current[existingIndex]!.pinnedAt : now,
    ...(source.lineId ? { lineId: source.lineId } : existingIndex >= 0 && current[existingIndex]!.lineId ? { lineId: current[existingIndex]!.lineId } : {}),
    ...(source.ts ? { ts: source.ts } : existingIndex >= 0 && current[existingIndex]!.ts ? { ts: current[existingIndex]!.ts } : {}),
  });

  const nextList = existingIndex >= 0
    ? current.map((pin, index) => (index === existingIndex ? nextPin : pin))
    : [...current, nextPin];

  map.set(key, Object.freeze(nextList));
  persist(map, key);
  notify();
  return { ok: true, pin: nextPin, replaced: existingIndex >= 0 };
}

/** Refresh a pinned message's stored text once full paged text loads (no-op if no longer pinned). */
export function updatePinnedMessageText(mid: string, sid: string, id: string, fullText: string): void {
  if (!mid || !sid || !id) return;
  const map = ensureCache();
  const key = pinChatKey(mid, sid);
  const current = map.get(key);
  if (!current) return;
  const index = current.findIndex((pin) => pin.id === id);
  if (index === -1) return;
  const bounded = boundText(fullText);
  const excerpt = makePinExcerpt(bounded);
  if (!excerpt) return;
  const prev = current[index]!;
  if (prev.text === bounded && prev.excerpt === excerpt) return;
  const updated: MessagePin = Object.freeze({ ...prev, text: bounded, excerpt });
  map.set(key, Object.freeze(current.map((pin, i) => (i === index ? updated : pin))));
  persist(map, key);
  notify();
}

export function unpinMessage(mid: string, sid: string, id: string): MessagePin | null {
  if (!mid || !sid || !id) return null;
  const map = ensureCache();
  const key = pinChatKey(mid, sid);
  const current = map.get(key);
  if (!current) return null;
  const removed = current.find((pin) => pin.id === id) ?? null;
  if (!removed) return null;
  const nextList = current.filter((pin) => pin.id !== id);
  if (nextList.length === 0) map.delete(key);
  else map.set(key, Object.freeze(nextList));
  persist(map, key);
  notify();
  return removed;
}

export function toggleMessagePin(source: MessagePinSource, text: string, now = Date.now()): TogglePinResult {
  const existing = unpinMessage(source.mid, source.sid, source.id);
  if (existing) return { action: "unpinned", pin: existing };
  const result = pinMessage(source, text, now);
  if (!result.ok) {
    return result.reason === "limit"
      ? { action: "limit", max: result.max }
      : { action: "empty" };
  }
  return { action: "pinned", pin: result.pin };
}

export function useMessagePins(mid: string, sid: string): readonly MessagePin[] {
  return useSyncExternalStore(
    subscribe,
    () => getMessagePins(mid, sid),
    () => EMPTY_MESSAGE_PINS,
  );
}

export function useIsMessagePinned(mid: string | undefined, sid: string | undefined, id: string | undefined): boolean {
  return useSyncExternalStore(
    subscribe,
    () => isMessagePinned(mid, sid, id),
    () => false,
  );
}

/** Sync across tabs when another tab updates or clears message pins. */
if (typeof window !== "undefined") {
  window.addEventListener("storage", (e) => {
    if (e.key === null || e.key === MESSAGE_PINS_STORAGE_KEY) {
      cache = readFromStorage();
      notify();
    }
  });
}

/** Test-only helper to reset both in-memory cache and localStorage state. */
export function resetMessagePinsForTests(): void {
  cache = new Map();
  if (typeof localStorage !== "undefined") {
    try {
      localStorage.removeItem(MESSAGE_PINS_STORAGE_KEY);
    } catch {
      // ignore
    }
  }
  notify();
}
