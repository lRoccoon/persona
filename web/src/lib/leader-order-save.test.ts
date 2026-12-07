import { beforeEach, describe, expect, it, vi } from "vitest";

const { request, refreshAssistant, toast, state } = vi.hoisted(() => ({
  request: vi.fn(),
  refreshAssistant: vi.fn(() => Promise.resolve()),
  toast: vi.fn(),
  state: { assistant: { manager: "m-1", leaders: ["a", "b", "c"] } as { manager?: string; leaders?: string[] } | null },
}));

vi.mock("./api", () => ({
  api: request,
  errorText: (e: unknown) => (e instanceof Error ? e.message : String(e)),
}));
vi.mock("../ui/atoms", () => ({ toast }));
vi.mock("./store", () => ({
  getState: () => state,
  patchAssistant: (patch: { leaders?: string[] }) => {
    if (state.assistant) state.assistant = { ...state.assistant, ...patch };
  },
  refreshAssistant,
}));

import { leaderOrderAfterDrop, leaderOrderAfterStep, mergeHiddenLeaders, saveLeaderOrder } from "./leader-order-save";

describe("leader order pure helpers", () => {
  it("moves a pinned chat before or after a target and preserves hidden leaders", () => {
    expect(leaderOrderAfterDrop(["a", "b", "c"], ["a", "b", "c", "hidden"], "c", "a", false)).toEqual(["c", "a", "b", "hidden"]);
    expect(leaderOrderAfterDrop(["a", "b", "c"], ["a", "b", "c", "hidden"], "a", "c", true)).toEqual(["b", "c", "a", "hidden"]);
    expect(leaderOrderAfterDrop(["a", "b", "c"], ["a", "b", "c"], "a", "b", true)).toEqual(["b", "a", "c"]);
    expect(leaderOrderAfterDrop(["a", "b", "c"], ["a", "b", "c"], "a", "b", false)).toEqual(["a", "b", "c"]);
  });

  it("steps up/down and clamps at boundaries", () => {
    expect(leaderOrderAfterStep(["a", "b", "c"], ["a", "b", "c", "hidden"], "b", -1)).toEqual(["b", "a", "c", "hidden"]);
    expect(leaderOrderAfterStep(["a", "b", "c"], ["a", "b", "c", "hidden"], "b", 1)).toEqual(["a", "c", "b", "hidden"]);
    expect(leaderOrderAfterStep(["a", "b", "c"], ["a", "b", "c"], "a", -1)).toEqual(["a", "b", "c"]);
    expect(leaderOrderAfterStep(["a", "b", "c"], ["a", "b", "c"], "c", 1)).toEqual(["a", "b", "c"]);
  });

  it("deduplicates and appends hidden leaders cleanly", () => {
    expect(mergeHiddenLeaders(["b", "a", "b"], ["a", "c", "d"])).toEqual(["b", "a", "c", "d"]);
  });
});

describe("saveLeaderOrder", () => {
  beforeEach(() => {
    state.assistant = { manager: "m-1", leaders: ["a", "b", "c"] };
    request.mockReset();
    refreshAssistant.mockClear();
    toast.mockClear();
  });

  it("applies optimistically, sends leader_order, and calibrates with server answer.leaders", async () => {
    request.mockResolvedValue({ leaders: ["b", "a", "c", "d"] });
    const saving = saveLeaderOrder(["b", "a", "c"]);
    expect(state.assistant?.leaders).toEqual(["b", "a", "c"]);
    await saving;
    expect(request).toHaveBeenCalledWith("/assistant", { method: "PUT", json: { leader_order: ["b", "a", "c"] } });
    // Concurrently pinned "d" returned by the server is kept.
    expect(state.assistant?.leaders).toEqual(["b", "a", "c", "d"]);
    expect(toast).not.toHaveBeenCalled();
  });

  it("calibrates cleanly with an older hub that ignores leader_order", async () => {
    request.mockResolvedValue({ leaders: ["a", "b", "c"] });
    await saveLeaderOrder(["c", "b", "a"]);
    expect(state.assistant?.leaders).toEqual(["a", "b", "c"]);
    expect(toast).not.toHaveBeenCalled();
  });

  it("rolls back, refreshes assistant, and shows an error toast on failure", async () => {
    request.mockRejectedValue(new Error("offline"));
    await expect(saveLeaderOrder(["b", "a", "c"])).rejects.toThrow("offline");
    expect(state.assistant?.leaders).toEqual(["a", "b", "c"]);
    expect(refreshAssistant).toHaveBeenCalledTimes(1);
    expect(toast).toHaveBeenCalledTimes(1);
    expect(toast.mock.calls[0][1]).toBe("error");
  });

  it("serializes rapid drags so an older response cannot overwrite a newer move", async () => {
    const answers: Array<(value: unknown) => void> = [];
    request.mockImplementation(() => new Promise((resolve) => { answers.push(resolve); }));
    const first = saveLeaderOrder(["b", "a", "c"]);
    const second = saveLeaderOrder(["c", "b", "a"]);
    await Promise.resolve();
    expect(request).toHaveBeenCalledTimes(1);
    answers[0]({ leaders: ["b", "a", "c"] });
    await first;
    expect(state.assistant?.leaders).toEqual(["c", "b", "a"]);
    await Promise.resolve();
    expect(request).toHaveBeenCalledTimes(2);
    answers[1]({ leaders: ["c", "b", "a"] });
    await second;
    expect(state.assistant?.leaders).toEqual(["c", "b", "a"]);
  });

  it("does not roll back or toast when an earlier write fails before a newer move succeeds", async () => {
    let refuse!: (error: unknown) => void;
    request
      .mockImplementationOnce(() => new Promise((_, reject) => { refuse = reject; }))
      .mockResolvedValueOnce({ leaders: ["c", "b", "a"] });
    const first = saveLeaderOrder(["b", "a", "c"]);
    const second = saveLeaderOrder(["c", "b", "a"]);
    await Promise.resolve();
    refuse(new Error("blip"));
    await expect(first).rejects.toThrow("blip");
    await second;
    expect(state.assistant?.leaders).toEqual(["c", "b", "a"]);
    expect(refreshAssistant).not.toHaveBeenCalled();
    expect(toast).not.toHaveBeenCalled();
  });

  it("does not leak an old manager's answer or rollback onto another manager", async () => {
    let resolveFirst!: (value: unknown) => void;
    request
      .mockImplementationOnce(() => new Promise((resolve) => { resolveFirst = resolve; }))
      .mockRejectedValueOnce(new Error("m2 down"));
    const first = saveLeaderOrder(["b", "a", "c"]);
    await Promise.resolve();
    state.assistant = { manager: "m-2", leaders: ["x", "y"] };
    const second = saveLeaderOrder(["y", "x"]);
    resolveFirst({ leaders: ["b", "a", "c"] });
    await first;
    await expect(second).rejects.toThrow("m2 down");
    expect(state.assistant).toEqual({ manager: "m-2", leaders: ["x", "y"] });
  });
});
