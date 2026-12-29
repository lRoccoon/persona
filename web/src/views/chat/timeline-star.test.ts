import { beforeEach, describe, expect, it, vi } from "vitest";
import type { NavRailTick } from "../../lib/nav-rail";
import { starKey, type StarInput, type StarMark } from "../../lib/starred-rows";
import { chatLines } from "../../lib/turns";
import type { Item } from "../../lib/types";
import type { ChatActions } from "./chat-actions";

const mocks = vi.hoisted(() => ({
  addStar: vi.fn<(input: StarInput, loadText?: () => Promise<string>) => Promise<void>>(async () => {}),
  removeStar: vi.fn(async () => true),
  fullItem: vi.fn(),
}));

vi.mock("../../lib/starred", () => ({
  addStar: mocks.addStar,
  removeStar: mocks.removeStar,
}));
vi.mock("../../lib/api", () => ({
  fullItem: mocks.fullItem,
}));

const { buildTurnStarControl } = await import("./timeline-star");

const chat: ChatActions = {
  draftKey: "demo",
  title: "Quarterly planning",
  sourceManager: "assistant",
  canCompose: true,
  speaker: "Persona",
  assistant: true,
  images: () => [],
};

beforeEach(() => {
  mocks.addStar.mockClear();
  mocks.removeStar.mockClear();
  mocks.fullItem.mockReset();
});

describe("buildTurnStarControl", () => {
  it("removes only the loaded numeric generation and lets a replacement be starred", async () => {
    const item: Item = { id: "8#0", seq: 8, role: "user", kind: "text", text: "Train", input_generation: "a".repeat(32) };
    const lines = chatLines([item]);
    const tick: NavRailTick = { id: lines[0].id, lineId: lines[0].id, seq: 8, ordinal: 1, preview: "Train" };
    const control = (generations: string[]) => buildTurnStarControl({
      tick, mid: "m", sid: "s", lines, items: [item], chat: { ...chat, assistant: false },
      starredRows: new Map(generations.map((generation) => [
        starKey({ machine_id: "m", session_id: "s", item_id: item.id, conversation: "agent", input_generation: generation }),
        { id: generation, seq: 8 },
      ])),
    })!;
    const other = "b".repeat(32);
    const add = control([other]);
    expect(add.starred).toBe(false);
    add.toggle();
    await vi.waitFor(() => expect(mocks.addStar).toHaveBeenCalledWith(expect.objectContaining({ input_generation: item.input_generation }), undefined));
    const remove = control([item.input_generation!, other]);
    expect(remove.starred).toBe(true);
    remove.toggle();
    await vi.waitFor(() => expect(mocks.removeStar).toHaveBeenCalledWith(expect.objectContaining({ id: item.input_generation, input_generation: item.input_generation })));
    expect(mocks.removeStar).toHaveBeenCalledOnce();
  });

  it("uses a legacy time only when it agrees and gives a verified generation priority", async () => {
    const ts = "2026-12-01T09:00:00Z";
    const item: Item = { id: "8#0", seq: 8, role: "user", kind: "text", text: "Train", ts, input_generation: "a".repeat(32) };
    const lines = chatLines([item]);
    const tick: NavRailTick = { id: lines[0].id, lineId: lines[0].id, seq: 8, ordinal: 1, preview: "Train" };
    const source = { machine_id: "m", session_id: "s", item_id: item.id, conversation: "agent", role: "user" } as const;
    const rows = new Map<string, StarMark>();
    const control = () => buildTurnStarControl({
      tick, mid: "m", sid: "s", lines, items: [item], chat: { ...chat, assistant: false }, starredRows: rows,
    })!;
    rows.set(starKey({ ...source, role: undefined }), { id: "bare" });
    rows.set(starKey({ ...source, written_at: "2026-12-01T09:01:00Z" }), { id: "replaced" });
    expect(control().starred).toBe(false);
    rows.set(starKey({ ...source, written_at: ts }), { id: "legacy" });
    expect(control().starred).toBe(true);
    rows.set(starKey({ ...source, input_generation: item.input_generation }), { id: "current" });
    control().toggle();
    await vi.waitFor(() => expect(mocks.removeStar).toHaveBeenCalledOnce());
    expect(mocks.removeStar).toHaveBeenCalledWith(expect.objectContaining({ id: "current" }));
  });

  it("stars a loaded turn with its sequence number and unstarring removes the resolved star record", async () => {
    const items: Item[] = [
      { id: "u1#0", seq: 1, ts: "2026-12-01T09:00:00Z", role: "user", kind: "text", text: "Keep option B." },
      { id: "a1#0", seq: 2, ts: "2026-12-01T09:00:05Z", role: "assistant", kind: "text", text: "Locked in option B." },
    ];
    const lines = chatLines(items);
    const tick: NavRailTick = { id: "seg:u1#0", lineId: lines[0].id, seq: 1, ordinal: 1, preview: "Keep option B." };

    const addCtl = buildTurnStarControl({
      tick, nextTickSeq: 5, mid: "m1", sid: "s1", lines, items, starredRows: new Map(), chat,
    })!;
    expect(addCtl.starred).toBe(false);
    expect(addCtl.disabled).toBe(false);
    addCtl.toggle();
    await vi.waitFor(() => expect(mocks.addStar).toHaveBeenCalledOnce());
    expect(mocks.addStar.mock.calls[0][0]).toMatchObject({
      machine_id: "m1",
      session_id: "s1",
      item_id: "u1#0",
      conversation: "assistant",
      role: "user",
      seq: 1,
      text: "Keep option B.",
    });

    // When a reply inside the turn is starred with seq=2, unstar removes that exact star ref.
    const rows = new Map<string, StarMark>([
      [starKey({ machine_id: "m1", session_id: "s1", item_id: "a1#0", conversation: "assistant" }), { id: "st-reply", seq: 2 }],
    ]);
    const rmCtl = buildTurnStarControl({
      tick: { ...tick, marks: ["starred"] }, nextTickSeq: 5, mid: "m1", sid: "s1", lines, items, starredRows: rows, chat,
    })!;
    expect(rmCtl.starred).toBe(true);
    expect(rmCtl.disabled).toBe(false);
    rmCtl.toggle();
    await vi.waitFor(() => expect(mocks.removeStar).toHaveBeenCalledOnce());
    expect(mocks.removeStar).toHaveBeenCalledWith({
      id: "st-reply",
      machine_id: "m1",
      session_id: "s1",
      item_id: "a1#0",
      conversation: "assistant",
      seq: 2,
    });
  });

  it("stars an unloaded cold non-positional turn with seq and falls back to preview when fullItem is unavailable", async () => {
    mocks.fullItem.mockRejectedValueOnce(new Error("404"));
    const tick: NavRailTick = { id: "seg:u9#0", seq: 21, ordinal: 9, preview: "Cold turn prompt", answerExcerpt: "Cold reply." };
    const ctl = buildTurnStarControl({
      tick, nextTickSeq: 25, mid: "node-1", sid: "cold-agent", lines: [], items: [], starredRows: new Map(),
      chat: { ...chat, assistant: false },
    })!;
    expect(ctl.starred).toBe(false);
    ctl.toggle();
    await vi.waitFor(() => expect(mocks.addStar).toHaveBeenCalledOnce());
    const [input, loadText] = mocks.addStar.mock.calls[0];
    expect(input).toMatchObject({
      machine_id: "node-1",
      session_id: "cold-agent",
      item_id: "u9#0",
      conversation: "agent",
      seq: 21,
      text: "Cold turn prompt",
    });
    expect(await loadText?.()).toBe("Cold turn prompt");
  });

  it.each(["", "segment:s2:"])("checks the full item before starring an unloaded %s position", async (prefix) => {
    const id = prefix + "line40#0";
    const proof = prefix + "a".repeat(32);
    mocks.fullItem.mockResolvedValueOnce({
      id, seq: 40, role: "user", kind: "text", text: "Complete positional prompt", source_fingerprint: proof,
    });
    const tick: NavRailTick = { id: "seg:" + id, seq: 40, ordinal: 20, preview: "Complete positional..." };
    const ctl = buildTurnStarControl({
      tick, mid: "node-1", sid: "cold-agent", lines: [], items: [], starredRows: new Map(),
      chat: { ...chat, assistant: false },
    })!;
    ctl.toggle();
    await vi.waitFor(() => expect(mocks.addStar).toHaveBeenCalledOnce());
    expect(mocks.addStar.mock.calls[0][0]).toMatchObject({
      item_id: id,
      source_fingerprint: proof,
      seq: 40,
      text: "Complete positional prompt",
    });
  });

  it("ignores unverified segmented snapshots even if their sequence matches", () => {
    const item_id = "segment:s2:line40#0";
    const tick: NavRailTick = { id: "seg:" + item_id, seq: 40, ordinal: 20, preview: "Prompt" };
    for (const source_fingerprint of [undefined, "a".repeat(32), "segment:s3:" + "a".repeat(32)]) {
      const key = starKey({ machine_id: "m", session_id: "s", item_id, conversation: "assistant", source_fingerprint, id: "saved" });
      const ctl = buildTurnStarControl({
        tick, mid: "m", sid: "s", lines: [], items: [], chat,
        starredRows: new Map([[key, { id: "saved", seq: 40 }]]),
      });
      expect(ctl?.starred).toBe(false);
    }
  });

  it("matches unloaded cold-session stars by seq interval for one-click unstar", async () => {
    const tick: NavRailTick = { id: "seg:u5#0", seq: 11, ordinal: 5, preview: "Turn 5", marks: ["starred"] };
    const rows = new Map<string, StarMark>([
      [starKey({ machine_id: "node-1", session_id: "cold-agent", item_id: "reply-13#0", conversation: "agent" }), { id: "st-cold", seq: 13 }],
    ]);
    const ctl = buildTurnStarControl({
      tick, nextTickSeq: 15, mid: "node-1", sid: "cold-agent", lines: [], items: [], starredRows: rows,
      chat: { ...chat, assistant: false },
    })!;
    expect(ctl.starred).toBe(true);
    expect(ctl.disabled).toBe(false);
    ctl.toggle();
    await vi.waitFor(() => expect(mocks.removeStar).toHaveBeenCalledOnce());
    expect(mocks.removeStar).toHaveBeenCalledWith(expect.objectContaining({ id: "st-cold", item_id: "reply-13#0", seq: 13 }));
  });
});
