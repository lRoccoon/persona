import { describe, expect, it } from "vitest";
import { chatLines } from "./turns";
import type { Item } from "./types";

const wake: Item = { id: "wake", seq: 1, kind: "text", role: "user", text: "Wake",
  source: { kind: "reaction", reaction_id: "one" } };
const use: Item = { id: "tool", seq: 2, kind: "tool_use", role: "assistant", tool_use_id: "call",
  tool_name: "mcp__persona__persona_tool_call", tool_input: { name: "message_react", arguments: { silent: true } } };
const result: Item = { id: "receipt", seq: 3, kind: "tool_result", role: "user", tool_use_id: "call",
  text: JSON.stringify({ disposition: "silent", reaction_id: "one" }) };
const closing: Item = { id: "text", seq: 4, role: "assistant", kind: "text", text: "Acknowledged." };

describe("reaction wakes on the live transcript", () => {
  it("groups a verified receipt and its closing line across assistant chats", () => {
    const items = [wake, use, result, closing];
    for (const opts of [{}, { main: true }, { background: true }, { main: true, detachBackground: true }]) {
      expect(chatLines(items, opts)).toMatchObject([{ kind: "supervision", activity: true, source: wake.source }]);
    }
    expect(chatLines(items, { fullLog: true })[0].kind).toBe("segment");
    expect(chatLines(items, { activePending: { activeToolUseIds: new Set(["call"]) } })[0].kind).toBe("segment");
  });

  it("requires the persisted relay id to match the reaction id", () => {
    const opening = { ...wake, source: undefined, client_msg_id: "segment-once:relay-1",
      text: '<persona-context kind="message-source">\n{"kind":"reaction","reaction_id":"one","relay_id":"relay-1"}\n</persona-context>\nWake' };
    expect(chatLines([opening, use, result, closing])[0].kind).toBe("segment");
    expect(chatLines([{ ...opening, client_msg_id: undefined }, use, result, closing])[0].kind).toBe("segment");
  });

  it("never silences a human, incomplete, stale, ambiguous, failed or promoted turn", () => {
    for (const items of [
      [{ ...wake, source: undefined }, use, result, closing],
      [wake, use, closing],
      [wake, use, { ...result, text: '{"disposition":"silent","reaction_id":"old"}' }, closing],
      [wake, use, result, { ...result, id: "copy" }, closing],
      [wake, use, { ...result, is_error: true }, closing],
      [wake, use, result, { ...closing, supervision_user: true }],
      [wake, { ...use, tool_name: "ask_user" }, result, closing],
      [wake, use, result, { ...use, id: "card", seq: 4, tool_use_id: "notify", tool_name: "notify_user" }],
    ]) expect(chatLines(items)[0].kind).toBe("segment");
  });
});
