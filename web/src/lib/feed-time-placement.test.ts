import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { clearFeedSettledFallback, displayLines, feedSettledFallbackIds, loadedFrom, type DisplayLine, type FeedItem } from "./feed";
import { chatLines, type ChatLine } from "./turns";
import type { Item } from "./types";

interface PlacementCase {
  name: string;
  has_more: boolean;
  error: boolean;
  /** `drawn: false`: not every client gives the item a row of its own, so `expected_order` leaves it out. */
  items: (Partial<Item> & Pick<Item, "id" | "seq"> & { at_ms: number; drawn?: false })[];
  cards: { id: string; causal_seq: number; causal_epoch: number; after_item_id?: string; at_ms: number }[];
  expected_order: string[];
}

const CASES = (JSON.parse(readFileSync(new URL("../../../spec/fixtures/chat-timeline/time_placement.json", import.meta.url), "utf8")) as { cases: PlacementCase[] }).cases;
const BASE = Date.parse("2026-12-20T10:00:00Z");
const at = (ms: number) => new Date(BASE + ms).toISOString();

const item = (id: string, seq: number, ms: number, overrides: Partial<Item> = {}): Item => ({
  id, seq, role: "assistant", kind: "text", text: id, ts: at(ms), ...overrides,
});
const user = (id: string, seq: number, ms: number) => item(id, seq, ms, { role: "user" });
const task = (id: string, ms: number, overrides: Partial<FeedItem> = {}): FeedItem => ({
  id, conversation: "placement", at: at(ms), kind: "task", ref: `todo-${id}`, body: { title: id }, causal_seq: 9, causal_epoch: 1, ...overrides,
});

function itemIds(line: ChatLine): string[] {
  switch (line.kind) {
    case "segment":
      return [line.seg.user?.id, ...line.seg.steps.map((step) => step.id), line.seg.answer?.id].filter((id) => id !== undefined);
    case "supervision":
      return line.lines.flatMap(itemIds);
    case "recaps":
      return line.items.map((recap) => recap.id);
    default:
      return [line.item.id];
  }
}

const order = (rows: DisplayLine[]) =>
  rows.flatMap((row) => (row.kind === "feed" ? [row.item.id] : row.kind === "chat" ? itemIds(row.line) : []));

describe("U7 time placement of cards without an anchor", () => {
  it.each(CASES)("replays $name", (scenario) => {
    clearFeedSettledFallback("placement");
    const items = scenario.items.map(({ at_ms, drawn: _, ...raw }) => item(raw.id, raw.seq, at_ms, raw));
    const undrawn = new Set(scenario.items.filter((raw) => raw.drawn === false).map((raw) => raw.id));
    const shown = (feed: FeedItem[]) =>
      order(displayLines(chatLines(items), feed, from, options)).filter((id) => !undrawn.has(id));
    const cards = scenario.cards.map((raw) => task(raw.id, raw.at_ms, {
      causal_seq: raw.causal_seq, causal_epoch: raw.causal_epoch, after_item_id: raw.after_item_id,
    }));
    const from = scenario.has_more ? loadedFrom(items) : undefined;
    const options = { items, conversation: "placement", settled: true, error: scenario.error, hasMore: scenario.has_more };
    expect(shown(cards)).toEqual(scenario.expected_order);
    if (cards.some((card) => card.after_item_id)) return;
    // Rows from before the hub stamped cards keep the same places.
    const legacy = cards.map((card) => ({ ...card, causal_seq: undefined, causal_epoch: undefined }));
    expect(shown(legacy)).toEqual(scenario.expected_order);
  });

  it("does not move a card when a background round folds or its wake reports a subagent", () => {
    const items = [
      user("u1", 1, 1000), item("a1", 2, 2000),
      item("w1", 3, 100_000, { role: "user", kind: "tool_result", tool_use_id: "call", wake: true, task: { task_id: "sub", kind: "agent", status: "completed" } }),
      item("a2", 4, 101_000),
    ];
    const rows = order(displayLines(chatLines(items), [task("c1", 3000)], undefined, { items, conversation: "placement", settled: true }));
    expect(rows).toEqual(["u1", "a1", "c1", "a2"]);
  });

  it("keeps older cards above an exchange whose only row is an error", () => {
    const error = item("e2", 4, 101_000, { text: "API Error: 500 Internal server error" });
    const wake = item("w1", 3, 100_000, { role: "user", kind: "tool_result", tool_use_id: "call", wake: true, task: { task_id: "sub", kind: "agent", status: "completed" } });
    for (const opener of [wake, item("r1", 3, 100_000, { role: "system", kind: "recap" })]) {
      const items = [user("u1", 1, 1000), item("a1", 2, 2000), opener, error];
      const cards = [task("c1", 3000), task("c2", 3500, { after_item_id: "u1" })];
      const rows = order(displayLines(chatLines(items), cards, undefined, { items, conversation: "placement", settled: true }));
      expect(rows.filter((id) => id !== "r1")).toEqual(["u1", "a1", "c1", "c2", "e2"]);
    }
    // The error that ends an exchange a message opened is its last row, and the exchange's cards follow it.
    const items = [user("u1", 1, 1000), error, user("u2", 5, 110_000)];
    const cards = [task("c1", 3000), task("c2", 3500, { after_item_id: "u1" })];
    expect(order(displayLines(chatLines(items), cards, undefined, { items, conversation: "placement", settled: true })))
      .toEqual(["u1", "e2", "c1", "c2", "u2"]);
  });

  it("puts anchored cards below the rows that end their exchange, and above an error that opens the next", () => {
    const picture = item("p1", 4, 60_000, { role: "user", kind: "image", tool_use_id: "earlier" });
    const compact = item("k1", 5, 70_000, { role: "system", kind: "notice", compact: { trigger: "manual" } });
    const failed = item("e1", 6, 100_000, { role: "system", kind: "notice", text: "API Error: 500 Internal server error" });
    const items = [user("u1", 1, 1000), item("a1", 2, 2000), item("r1", 3, 50_000, { role: "system", kind: "recap" }), picture, compact, failed, item("a2", 7, 110_000)];
    const cards = [task("c1", 3000), task("c2", 3500, { after_item_id: "u1" }), task("c3", 105_000)];
    const rows = order(displayLines(chatLines(items), cards, undefined, { items, conversation: "placement", settled: true }));
    // The reply belongs to the exchange the error opened, so the card written between them follows both.
    expect(rows).toEqual(["u1", "a1", "r1", "p1", "k1", "c1", "c2", "e1", "a2", "c3"]);
  });

  it("keeps a window that opens inside an exchange from pushing that exchange's card above it", () => {
    // The call that opened the page is on an earlier one, so its late result sets the window's edge and draws nothing.
    const items = [
      item("r0", 5, 90_000, { role: "user", kind: "tool_result", tool_use_id: "earlier" }),
      item("a1", 6, 100_000), user("u2", 7, 110_000),
    ];
    const rows = order(displayLines(chatLines(items), [task("c1", 95_000)], loadedFrom(items), {
      items, conversation: "placement", settled: true, hasMore: true,
    }));
    expect(rows).toEqual(["a1", "c1", "u2"]);
  });

  it("remembers a settled card but keeps it off the edge of a window that does not cover it", () => {
    clearFeedSettledFallback("placement");
    const items = [user("u8", 8, 100_000), item("a8", 9, 101_000)];
    const card = task("c1", 3000, { after_item_id: "u1" });
    const show = (hasMore: boolean) => order(displayLines(chatLines(items), [card], hasMore ? loadedFrom(items) : undefined, {
      items, conversation: "placement", settled: true, hasMore,
    }));
    expect(show(false)).toEqual(["u8", "a8", "c1"]);
    expect(show(true)).toEqual(["u8", "a8"]);
    expect(feedSettledFallbackIds("placement")).toEqual(new Set(["c1"]));
  });
});
