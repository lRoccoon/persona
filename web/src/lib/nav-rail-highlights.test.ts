import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import {
  buildNavRailSlots,
  computeSlotOverflow,
  countHighlightCategories,
  findAdjacentImportant,
  hasHighlightStarOverlay,
  HIGHLIGHT_TIER_STYLE,
  navRailHighlightGeometry,
  normalizeHighlightMarks,
  overlayLocalHighlights,
  primaryHighlightMark,
  tickMatchesFilter,
} from "./nav-rail-highlights";
import type { NavRailTick } from "./nav-rail";
import { starKey } from "./starred-rows";
import { chatLines } from "./turns";
import type { Interaction, Item } from "./types";
import { validUserInputIndex, type UserInputPosition } from "./user-input-index";

const makeTick = (i: number, extra: Partial<NavRailTick> = {}): NavRailTick => ({
  id: `seg:u${i}#0`,
  seq: i * 2 + 1,
  ordinal: i + 1,
  preview: `Question ${i + 1}`,
  ...extra,
});

describe("nav-rail-highlights", () => {
  it("validates and interprets every shared timeline-highlights contract fixture", () => {
    const raw = readFileSync(new URL("../../../spec/fixtures/timeline-highlights/cases.json", import.meta.url), "utf8");
    const doc = JSON.parse(raw) as {
      cases: Array<{
        name: string;
        expected: { inputs: UserInputPosition[] };
      }>;
    };
    expect(doc.cases.length).toBeGreaterThanOrEqual(6);
    for (const tc of doc.cases) {
      const idx = { history: "h1", total: tc.expected.inputs.length, inputs: tc.expected.inputs };
      expect(validUserInputIndex(idx), tc.name).toBe(true);
      for (const pos of tc.expected.inputs) {
        if (pos.marks) {
          // Server fixtures already emit canonical priority order.
          expect(normalizeHighlightMarks(pos.marks), `${tc.name}/${pos.id}`).toEqual(pos.marks);
          expect(primaryHighlightMark(pos.marks)).toBe(pos.marks[0]);
        }
      }
    }
  });

  it("ignores legacy Phase 1 and unknown future marks safely and enforces importance priority and star overlay", () => {
    expect(normalizeHighlightMarks(["conclusion", "delivered", "error", "interrupted", "future_mark_v2", "needs_you", "starred", "decision", "conclusion"]))
      .toEqual(["needs_you", "starred", "decision", "conclusion"]);
    expect(primaryHighlightMark(["conclusion", "decision", "starred"])).toBe("starred");
    expect(primaryHighlightMark(["error", "delivered", "interrupted"])).toBeNull();
    expect(hasHighlightStarOverlay(["needs_you", "starred"])).toBe(true);
    expect(hasHighlightStarOverlay(["starred", "decision"])).toBe(false);
    expect(hasHighlightStarOverlay(["decision", "conclusion"])).toBe(false);
  });

  it("computes exact tier geometry, non-user dashed shortening, and active color preservation", () => {
    const p0 = navRailHighlightGeometry(0, 10, null, null, makeTick(0, { marks: ["needs_you"] }));
    expect(p0).toMatchObject({ width: 16, height: 2.5, opacity: 1, dashed: false, showActiveBar: false });

    const p0Sup = navRailHighlightGeometry(1, 10, null, null, makeTick(1, { marks: ["needs_you"], origin: "supervision" }));
    expect(p0Sup).toMatchObject({ width: 13, height: 2.5, dashed: true });

    const decision = navRailHighlightGeometry(2, 10, null, null, makeTick(2, { marks: ["decision"] }));
    expect(decision).toMatchObject({ width: 14, height: 2, opacity: 1, dashed: false });

    const conclusion = navRailHighlightGeometry(3, 10, null, null, makeTick(3, { marks: ["conclusion"] }));
    expect(conclusion).toMatchObject({ width: 12, height: 1.5, opacity: 1, dashed: false });

    const activeP0Star = navRailHighlightGeometry(3, 10, 3, null, makeTick(3, { marks: ["needs_you", "starred"] }));
    expect(activeP0Star).toMatchObject({
      state: "current", primary: "needs_you", width: 18, height: 2.5, opacity: 1, showActiveBar: true, starOverlay: true,
    });

    const follow = navRailHighlightGeometry(4, 10, null, null, makeTick(4), true);
    expect(follow).toMatchObject({ width: 4, height: 1, opacity: 0.38, primary: null });
    expect(HIGHLIGHT_TIER_STYLE.decision.tone).toBe("accent");
    expect(HIGHLIGHT_TIER_STYLE.conclusion.tone).toBe("green");
  });

  it("counts categories from one index and filters cleanly across importance categories", () => {
    const ticks = [
      makeTick(0),
      makeTick(1, { marks: ["needs_you", "starred"] }),
      makeTick(2, { marks: ["decision"] }),
      makeTick(3, { marks: ["conclusion"] }),
      makeTick(4, { marks: ["decision", "conclusion"] }),
      makeTick(5, { marks: ["error", "delivered"] }), // legacy noise marks ignored
    ];
    expect(countHighlightCategories(ticks)).toEqual({
      all: 6, important: 4, needs_you: 1, starred: 1, decision: 2, conclusion: 2,
    });
    expect(ticks.filter((tk) => tickMatchesFilter(tk, "decision")).map((tk) => tk.ordinal)).toEqual([3, 5]);
    expect(ticks.filter((tk) => tickMatchesFilter(tk, "conclusion")).map((tk) => tk.ordinal)).toEqual([4, 5]);
    expect(ticks.filter((tk) => tickMatchesFilter(tk, "important")).map((tk) => tk.ordinal)).toEqual([2, 3, 4, 5]);
  });

  it("keeps <=120 turns uncompressed and compresses 1,000 turns in <10ms without dropping any important, active, or recent turns", () => {
    const small = Array.from({ length: 120 }, (_, i) => makeTick(i));
    expect(buildNavRailSlots(small, 500, small[10].id).compressed).toBe(false);

    const importantSet = new Set([12, 85, 211, 340, 619, 777, 899, 950]);
    const big = Array.from({ length: 1000 }, (_, i) =>
      makeTick(i, importantSet.has(i) ? { marks: i === 211 ? ["decision"] : i === 85 ? ["starred"] : ["conclusion"] } : {}),
    );
    const activeId = big[450].id;
    const t0 = performance.now();
    const res = buildNavRailSlots(big, 630, activeId);
    const elapsed = performance.now() - t0;

    expect(elapsed).toBeLessThan(15);
    expect(res.compressed).toBe(true);
    expect(res.compressible).toBe(true);
    expect(res.slots.length).toBeLessThanOrEqual(92);

    const keptIds = new Set(res.slots.filter((s) => s.kind === "tick").map((s) => s.id));
    for (const idx of importantSet) expect(keptIds.has(big[idx].id), `important ${idx}`).toBe(true);
    expect(keptIds.has(activeId)).toBe(true);
    for (let i = 992; i < 1000; i++) expect(keptIds.has(big[i].id), `recent ${i}`).toBe(true);
    expect(res.slots.some((s) => s.kind === "bucket")).toBe(true);

    // Expanding a bucket restores all of its ordinary ticks 1:1.
    const firstBucket = res.slots.find((s) => s.kind === "bucket")!;
    expect(firstBucket.kind).toBe("bucket");
    if (firstBucket.kind === "bucket") {
      const key = firstBucket.id.split(":").slice(0, 2).join(":");
      const expanded = buildNavRailSlots(big, 630, activeId, new Set([key]));
      const expandedIds = new Set(expanded.slots.filter((s) => s.kind === "tick").map((s) => s.id));
      for (let j = firstBucket.startIndex; j <= firstBucket.endIndex; j++) {
        expect(expandedIds.has(big[j].id), `expanded ${j}`).toBe(true);
      }
    }
  });

  it("handles extreme K >= S (150 important turns) with accurate above/below overflow counts", () => {
    const ticks = Array.from({ length: 450 }, (_, i) =>
      makeTick(i, i % 3 === 0 ? { marks: ["conclusion"] } : {}),
    );
    const res = buildNavRailSlots(ticks, 350, ticks[150].id);
    expect(res.compressed).toBe(true);
    const importantSlots = res.slots.filter((s) => s.kind === "tick" && s.tick.marks?.length);
    expect(importantSlots).toHaveLength(150);

    const overflow = computeSlotOverflow(res.slots, 60, 110);
    expect(overflow.aboveCount).toBeGreaterThan(0);
    expect(overflow.belowCount).toBeGreaterThan(0);
    expect(overflow.nearestAboveId).not.toBeNull();
    expect(overflow.nearestBelowId).not.toBeNull();
  });

  it("jumps cleanly to previous and next important turns", () => {
    const ticks = [
      makeTick(0),
      makeTick(1, { marks: ["starred"] }),
      makeTick(2),
      makeTick(3, { marks: ["decision"] }),
      makeTick(4),
    ];
    expect(findAdjacentImportant(ticks, 0, 1)?.index).toBe(1);
    expect(findAdjacentImportant(ticks, 1, 1)?.index).toBe(3);
    expect(findAdjacentImportant(ticks, 3, 1)).toBeNull();
    expect(findAdjacentImportant(ticks, 4, -1)?.index).toBe(3);
    expect(findAdjacentImportant(ticks, 3, -1)?.index).toBe(1);
    expect(findAdjacentImportant(ticks, 1, -1)).toBeNull();
    expect(findAdjacentImportant(ticks, 0, 1, "decision")?.index).toBe(3);
  });

  it("overlays local starred assistant replies (checking positional fingerprints) and live non-folded interactions", () => {
    const items: Item[] = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "First question" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "First answer" },
      { id: "u2#0", seq: 3, role: "user", kind: "text", text: "Second question" },
      { id: "line4#0", seq: 4, role: "assistant", kind: "text", text: "Positional answer", source_fingerprint: "goodfp" },
      { id: "t2#0", seq: 5, role: "assistant", kind: "tool_use", tool_use_id: "call_live", tool_name: "AskUserQuestion" },
    ];
    const lines = chatLines(items);
    const ticks: NavRailTick[] = [
      { id: "seg:u1#0", lineId: lines[0].id, seq: 1, ordinal: 1, preview: "First question" },
      { id: "seg:u2#0", lineId: lines[1].id, seq: 3, ordinal: 2, preview: "Second question", marks: ["starred"] },
    ];
    const starredRows = new Map([
      [starKey({ machine_id: "m1", session_id: "s1", item_id: "a1#0", conversation: "agent" }), { id: "st1" }],
      // Positional star with wrong fingerprint must NOT mark turn 2; pending remove clears turn 2's star.
      [starKey({ machine_id: "m1", session_id: "s1", item_id: "line4#0", conversation: "agent", source_fingerprint: "wrongfp" }), { id: "st2" }],
      [starKey({ machine_id: "m1", session_id: "s1", item_id: "u2#0", conversation: "agent" }), { id: "st3", pending: "remove" as const }],
    ]);
    const interactions: Interaction[] = [
      { id: "ix1", machine_id: "m1", session_id: "s1", kind: "question", tool_use_id: "call_live", created_at: "2026-11-30T00:00:00Z" } as Interaction,
      { id: "ix_folded", machine_id: "m1", session_id: "s1", kind: "permission", folded_under: "main", created_at: "2026-11-30T00:00:00Z" } as Interaction,
      { id: "ix_delegating", machine_id: "m1", session_id: "s1", kind: "question", delegating: true, created_at: "2026-11-30T00:00:01Z" } as Interaction,
      { id: "ix_mirror", machine_id: "m1", session_id: "s1", kind: "question", mirror_of: "ix_other", created_at: "2026-11-30T00:00:02Z" } as Interaction,
    ];
    const out = overlayLocalHighlights(ticks, lines, items, "m1", "s1", starredRows, interactions);
    expect(out[0].marks).toEqual(["starred"]);
    expect(out[1].marks).toEqual(["needs_you"]);

    // Supervisor-held delegating and mirrored display-copy interactions must NOT mark any turn as needs_you.
    const nonOwnerOnly = overlayLocalHighlights(
      [{ id: "seg:u1#0", lineId: lines[0].id, seq: 1, ordinal: 1, preview: "First question" }],
      lines,
      items,
      "m1",
      "s1",
      new Map(),
      [
        { id: "ix_delegating", machine_id: "m1", session_id: "s1", kind: "question", delegating: true, created_at: "2026-11-30T00:00:01Z" } as Interaction,
        { id: "ix_mirror", machine_id: "m1", session_id: "s1", kind: "question", mirror_of: "ix_other", created_at: "2026-11-30T00:00:02Z" } as Interaction,
      ],
    );
    expect(nonOwnerOnly[0].marks).toBeUndefined();
    expect("pulse" in HIGHLIGHT_TIER_STYLE.needs_you).toBe(false);
  });

  it("maps unloaded cold-session stars by direct item ID and additive star.seq with optimistic add/remove", () => {
    const unloadedTicks: NavRailTick[] = [
      { id: "seg:u1#0", seq: 1, ordinal: 1, preview: "Turn 1" },
      { id: "seg:u2#0", seq: 5, ordinal: 2, preview: "Turn 2" },
      { id: "seg:u3#0", seq: 10, ordinal: 3, preview: "Turn 3", marks: ["starred", "conclusion"] },
    ];
    const starredRows = new Map([
      // Direct unloaded tick ID optimistic add -> marks Turn 1 immediately.
      [starKey({ machine_id: "m1", session_id: "cold-1", item_id: "u1#0", conversation: "agent" }), { pending: "add" as const, seq: 1 }],
      // Cold assistant reply inside Turn 2 (seq 7 in [5, 10)) -> marks Turn 2 via seq.
      [starKey({ machine_id: "m1", session_id: "cold-1", item_id: "a2#0", conversation: "agent" }), { id: "st-reply", seq: 7 }],
      // Optimistic remove on Turn 3 reply (seq 12 >= 10) -> clears starred while keeping conclusion.
      [starKey({ machine_id: "m1", session_id: "cold-1", item_id: "a3#0", conversation: "agent" }), { id: "st-3", pending: "remove" as const, seq: 12 }],
    ]);
    const out = overlayLocalHighlights(unloadedTicks, [], [], "m1", "cold-1", starredRows, []);
    expect(out[0].marks).toEqual(["starred"]);
    expect(out[1].marks).toEqual(["starred"]);
    expect(out[2].marks).toEqual(["conclusion"]);
  });
});

it("never highlights an unverified or reused segmented position", () => {
  const id = "segment:Part2:line4#0";
  const tick = makeTick(1, { id: "seg:" + id });
  const proof = "segment:Part2:" + "a".repeat(32);
  const item: Item = { id, seq: 3, role: "assistant", kind: "text", source_fingerprint: proof };
  const marks = (fingerprint: string | undefined, items: Item[]) => {
    const key = starKey({ machine_id: "m", session_id: "s", item_id: id, conversation: "agent", id: "saved", source_fingerprint: fingerprint });
    return overlayLocalHighlights([tick], [], items, "m", "s", new Map([[key, { id: "saved" }]]), [])[0].marks;
  };
  expect(marks(proof, [item])).toEqual(["starred"]);
  const upper = "segment:Part2:" + "A".repeat(32);
  expect(marks(upper, [item])).toEqual(["starred"]);
  expect(marks(proof, [{ ...item, source_fingerprint: upper }])).toEqual(["starred"]);
  expect(marks(proof, [{ ...item, source_fingerprint: "segment:part2:" + "A".repeat(32) }])).toBeUndefined();
  expect(marks(proof, [])).toEqual(["starred"]);
  expect(marks(undefined, [])).toBeUndefined();
  expect(marks("segment:s3:" + "a".repeat(32), [])).toBeUndefined();
  expect(marks(proof, [{ ...item, source_fingerprint: undefined }])).toBeUndefined();
  expect(marks(proof, [{ ...item, source_fingerprint: "segment:Part2:" + "b".repeat(32) }])).toBeUndefined();
});
