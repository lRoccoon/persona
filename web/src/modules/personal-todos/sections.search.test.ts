// D2 (#24893): what a Personal To-dos search matches.
import { describe, expect, it } from "vitest";
import type { PersonalTodo } from "./api";
import { matchesPersonalSearch } from "./sections";

const item = (over: Partial<PersonalTodo>): PersonalTodo => ({ id: "todo_x", title: "", created_at: "", updated_at: "", ...over });

describe("matchesPersonalSearch", () => {
  it("matches the title, notes, section and checklist steps, case ignored and the query trimmed", () => {
    expect(matchesPersonalSearch(item({ title: "Buy Oat Milk" }), "oat")).toBe(true);
    expect(matchesPersonalSearch(item({ title: "x", notes: "Two cartons" }), "CARTON")).toBe(true);
    expect(matchesPersonalSearch(item({ title: "x", section: "Health" }), " health ")).toBe(true);
    expect(matchesPersonalSearch(item({ title: "x", checklist: [{ id: "s", title: "Passport", done: true }] }), "pass")).toBe(true);
    expect(matchesPersonalSearch(item({ title: "Buy oat milk", notes: "Two cartons" }), "ryokan")).toBe(false);
  });

  it("matches everything for an empty query", () => {
    expect(matchesPersonalSearch(item({ title: "anything" }), "")).toBe(true);
    expect(matchesPersonalSearch(item({ title: "anything" }), "   ")).toBe(true);
  });
});
