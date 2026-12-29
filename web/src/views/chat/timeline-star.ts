// One-click Star / Unstar resolution and actions for the lazy timeline preview card and Important turns drawer (#19893).
import { lineItemIds } from "../../lib/chat-search";
import type { NavRailTick } from "../../lib/nav-rail";
import { tickItemId } from "../../lib/nav-rail-highlights";
import { indexStarItem, matchesStarSource, numericInputID, positionalStar, starrable, verifiedStarSource, type StarInput, type StarMark, type StarOrigin, type StarSource } from "../../lib/starred-rows";
import { parseUserText, type ChatLine, type Segment } from "../../lib/turns";
import type { Item } from "../../lib/types";
import type { ChatActions } from "./chat-actions";

export interface TurnStarControl {
  starred: boolean;
  pending: boolean;
  disabled: boolean;
  toggle: () => void;
}

export interface StarRowRef extends StarSource {
  id: string;
  seq?: number;
}

interface ParsedRow {
  ref: StarRowRef;
  proof: string;
  pending?: "add" | "remove";
}

function validSeq(seq: number | undefined): number | undefined {
  return typeof seq === "number" && Number.isSafeInteger(seq) && seq > 0 ? seq : undefined;
}

function isoTime(ts: string | undefined): string | undefined {
  return ts && Number.isFinite(Date.parse(ts)) ? new Date(ts).toISOString() : undefined;
}

function parseSessionStarRows(
  starredRows: ReadonlyMap<string, StarMark>,
  mid: string,
  sid: string,
): ParsedRow[] {
  const out: ParsedRow[] = [];
  for (const [rawKey, mark] of starredRows) {
    let parsed: unknown;
    try { parsed = JSON.parse(rawKey); } catch { continue; }
    if (!Array.isArray(parsed) || parsed.length < 5) continue;
    const [m, s, itemId, conv, proof] = parsed as [string, string, string, string, string];
    if (m !== mid || s !== sid || !itemId) continue;
    if (conv !== "assistant" && conv !== "agent") continue;
    const proofStr = typeof proof === "string" ? proof : "";
    const fp = positionalStar(itemId) ? proofStr : undefined;
    out.push({
      ref: {
        id: mark.id ?? "",
        machine_id: m,
        session_id: s,
        item_id: itemId,
        conversation: conv,
        ...(fp ? { source_fingerprint: fp } : {}),
        ...(proofStr.startsWith("generation:") ? { input_generation: proofStr.slice(11) } : {}),
        ...(proofStr.startsWith("time:") ? { role: "user", written_at: new Date(Number(proofStr.slice(5))).toISOString() } : {}),
        ...(validSeq(mark.seq) ? { seq: mark.seq } : {}),
      },
      proof: proofStr,
      pending: mark.pending,
    });
  }
  return out;
}

function findLoadedSegment(tick: NavRailTick, lines: readonly ChatLine[]): Segment | undefined {
  const localIds = new Set<string>([tick.id]);
  if (tick.lineId) localIds.add(tick.lineId);
  if (tick.retainedLineId) localIds.add(tick.retainedLineId);
  for (const line of lines) {
    if (line.kind === "segment" && localIds.has(line.id)) return line.seg;
  }
  return undefined;
}

function buildLoadedAddTarget(
  seg: Segment,
  tick: NavRailTick,
  mid: string,
  sid: string,
  chat: ChatActions,
): { input: StarInput; origin?: StarOrigin } | null {
  const conversation: "assistant" | "agent" = chat.assistant ? "assistant" : "agent";
  const user = seg.user;
  if (user) {
    const userText = (user.parts ? user.parts.join("\n\n") : user.text).trim();
    const userFp = user.rawInput?.[0]?.source_fingerprint;
    const origin: StarOrigin = {
      mid,
      sid,
      item: user.id,
      seq: validSeq(user.rawInput?.[0]?.seq ?? tick.seq),
      fingerprint: userFp,
      userInputs: user.rawInput,
      merged: Boolean(user.parts && user.parts.length > 1),
    };
    if (userText && starrable(origin)) {
      return {
        input: {
          machine_id: mid,
          session_id: sid,
          item_id: user.id,
          conversation,
          source_fingerprint: userFp,
          input_generation: !chat.assistant && numericInputID(user.id) ? user.rawInput?.[0]?.input_generation : undefined,
          role: "user",
          source_manager: chat.sourceManager,
          title: chat.title,
          speaker: "",
          seq: origin.seq,
          written_at: isoTime(user.ts),
          text: userText,
        },
        origin,
      };
    }
  }
  const ans = seg.answer;
  if (ans && ans.text?.trim()) {
    const origin: StarOrigin = {
      mid,
      sid,
      item: ans.id,
      seq: validSeq(ans.seq ?? tick.seq),
      fingerprint: ans.source_fingerprint,
    };
    if (starrable(origin)) {
      return {
        input: {
          machine_id: mid,
          session_id: sid,
          item_id: ans.id,
          conversation,
          source_fingerprint: ans.source_fingerprint,
          role: "assistant",
          source_manager: chat.sourceManager,
          title: chat.title,
          speaker: chat.speaker,
          seq: origin.seq,
          written_at: isoTime(ans.ts),
          text: ans.text,
        },
      };
    }
  }
  return null;
}

export function buildTurnStarControl({
  tick,
  nextTickSeq,
  mid,
  sid,
  lines,
  items,
  starredRows,
  chat,
}: {
  tick: NavRailTick;
  nextTickSeq?: number;
  mid: string;
  sid: string;
  lines: readonly ChatLine[];
  items: readonly Item[];
  starredRows: ReadonlyMap<string, StarMark>;
  chat: ChatActions;
}): TurnStarControl | undefined {
  const itemFingerprints = new Map<string, string>();
  for (const it of items) {
    indexStarItem(itemFingerprints, it);
  }

  const seg = findLoadedSegment(tick, lines);
  const segItemIds = new Set<string>();
  if (seg) {
    const line = lines.find((l) => l.kind === "segment" && l.seg === seg);
    if (line) {
      for (const id of lineItemIds(line)) segItemIds.add(id);
    }
  }
  const rawId = tickItemId(tick);
  const startSeq = validSeq(tick.seq);
  const endSeq = validSeq(nextTickSeq);

  const sessionRows = parseSessionStarRows(starredRows, mid, sid);
  const matched: ParsedRow[] = [];
  const verified = new Set(sessionRows.filter((row) => row.ref.input_generation &&
    matchesStarSource(row.ref.item_id, row.proof, itemFingerprints)).map((row) => row.ref.item_id));
  for (const row of sessionRows) {
    if (row.proof.startsWith("time:") && verified.has(row.ref.item_id)) continue;
    if (!matchesStarSource(row.ref.item_id, row.proof, itemFingerprints)) continue;
    const byLine = segItemIds.has(row.ref.item_id);
    const byTickId = row.ref.item_id === rawId;
    const bySeq = row.ref.seq !== undefined && startSeq !== undefined
      && row.ref.seq >= startSeq && (endSeq === undefined || row.ref.seq < endSeq);
    if (byLine || byTickId || bySeq) matched.push(row);
  }

  const pending = matched.some((r) => Boolean(r.pending));
  const activeRefs = matched
    .filter((r) => r.pending !== "remove" && Boolean(r.ref.id))
    .map((r) => r.ref);
  const optimisticAdd = matched.some((r) => r.pending === "add");
  const allRemoving = matched.length > 0 && matched.every((r) => r.pending === "remove");

  const starred = optimisticAdd
    ? true
    : allRemoving
      ? false
      : activeRefs.length > 0 || Boolean(tick.marks?.includes("starred"));

  if (starred) {
    // Only allow one-click unstar when at least one concrete star record ID is resolved.
    const canRemove = activeRefs.length > 0;
    return {
      starred: true,
      pending,
      disabled: !canRemove,
      toggle: () => {
        if (pending || !canRemove) return;
        void import("../../lib/starred").then(({ removeStar }) => {
          for (const ref of activeRefs) void removeStar(ref);
        });
      },
    };
  }

  // Unstarred: resolve either loaded segment target or unloaded indexed turn target.
  const loadedTarget = seg ? buildLoadedAddTarget(seg, tick, mid, sid, chat) : null;
  if (loadedTarget) {
    return {
      starred: false,
      pending,
      disabled: false,
      toggle: () => {
        if (pending) return;
        void Promise.all([import("../../lib/starred"), import("./star-user-text")]).then(
          ([{ addStar }, { starUserText }]) => {
            void addStar(loadedTarget.input, starUserText(loadedTarget.origin));
          },
        );
      },
    };
  }

  const fallbackText = (tick.preview || tick.comments?.join(" · ") || tick.answerExcerpt || "").trim();
  if (!rawId || (!fallbackText && !tick.loadPreview)) return undefined;

  const conversation: "assistant" | "agent" = chat.assistant ? "assistant" : "agent";
  const isUser = !tick.origin;
  const positional = positionalStar(rawId);

  return {
    starred: false,
    pending,
    disabled: false,
    toggle: () => {
      if (pending) return;
      void Promise.all([import("../../lib/starred"), import("../../lib/api")]).then(
        async ([{ addStar }, { fullItem }]) => {
          const resolveText = async (): Promise<{ text: string; fp?: string; generation?: string; seq?: number; ts?: string; role: "user" | "assistant" }> => {
            try {
              const whole = await fullItem(mid, sid, rawId);
              if (whole.id === rawId) {
                const raw = whole.role === "user" ? parseUserText(whole.text ?? "").text : (whole.text ?? "");
                return {
                  text: raw.trim() || fallbackText,
                  generation: whole.input_generation,
                  fp: verifiedStarSource(rawId, whole.source_fingerprint) ? whole.source_fingerprint : undefined,
                  seq: validSeq(whole.seq ?? startSeq),
                  ts: isoTime(whole.ts),
                  role: whole.role === "assistant" ? "assistant" : "user",
                };
              }
            } catch {
              // Older hubs or nodes without /items/{id} fall back to the preview excerpt for non-positional items.
            }
            return { text: fallbackText, seq: startSeq, role: isUser ? "user" : "assistant" };
          };

          if (positional) {
            const resolved = await resolveText();
            if (!resolved.fp || !resolved.text) return;
            void addStar({
              machine_id: mid,
              session_id: sid,
              item_id: rawId,
              conversation,
              source_fingerprint: resolved.fp,
              role: resolved.role,
              source_manager: chat.sourceManager,
              title: chat.title,
              speaker: resolved.role === "user" ? "" : chat.speaker,
              seq: resolved.seq,
              written_at: resolved.ts,
              text: resolved.text,
            });
            return;
          }

          // Fetch a numeric block's generation and time together with its text.
          // A stable ID can keep its existing optimistic preview while text loads.
          const numeric = !chat.assistant && isUser && numericInputID(rawId) ? await resolveText() : undefined;
          void addStar(
            {
              machine_id: mid,
              session_id: sid,
              item_id: rawId,
              conversation,
              role: isUser ? "user" : "assistant",
              source_manager: chat.sourceManager,
              title: chat.title,
              speaker: isUser ? "" : chat.speaker,
              seq: numeric?.seq ?? startSeq,
              text: numeric?.text ?? fallbackText,
              written_at: numeric?.ts,
              input_generation: numeric?.generation,
            },
            numeric ? undefined : async () => (await resolveText()).text,
          );
        },
      );
    },
  };
}
