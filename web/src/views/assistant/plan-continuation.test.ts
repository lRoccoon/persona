import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";
import { feedItemDrawn, type FeedItem, type TaskPlan } from "../../lib/feed";
import { getState } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import type { Handoff } from "./Handoff";
import { planHandoffs } from "./HandoffGroup";

type Card = { todo: string | null; agent: string; superseded: boolean } | { todo: string | null; agent: null; state: string };
interface Fixture {
  conversation: string;
  cases: { name: string; plans: TaskPlan[]; todos: Todo[]; expected: Record<string, Card[]> }[];
}

const fixture = JSON.parse(readFileSync(resolve(__dirname, "../../../../spec/fixtures/plan-continuation/cases.json"), "utf8")) as Fixture;

function cardOf(h: Handoff): Card {
  if (h.sid) return { todo: h.todo ?? null, agent: h.sid, superseded: Boolean(h.superseded) };
  const state = h.failure ? "failed" : h.missingTodoId ? "missing" : h.ended ? "closed" : "starting";
  return { todo: h.todo ?? h.missingTodoId ?? null, agent: null, state };
}

describe("a to-do several plans ran (spec/fixtures/plan-continuation)", () => {
  it.each(fixture.cases.map((c) => [c.name, c] as const))("%s", (_, c) => {
    const plans = Object.fromEntries(c.plans.map((p) => [p.id, p]));
    const state = { ...getState(), todos: c.todos, todosLoaded: true };
    const drawn = Object.fromEntries(c.plans.filter((p) => p.conversation === fixture.conversation)
      .map((p) => [p.id, planHandoffs(p, plans, state, p.created_at).map(cardOf)]));
    expect(drawn).toEqual(c.expected);
  });

  it("a task line stays the plan's once a later plan in another conversation took its to-do", () => {
    const c = fixture.cases.find((x) => x.name === "carried-on-in-another-conversation")!;
    const plans = Object.fromEntries(c.plans.map((p) => [p.id, p]));
    const line = (ref: string): FeedItem => ({ id: `line-${ref}`, conversation: fixture.conversation, at: "2026-11-10T08:00:01Z", kind: "task", ref });
    expect(feedItemDrawn(line("todo_t"), plans)).toBe(false);
    expect(feedItemDrawn(line("todo_other"), plans)).toBe(true);
  });
});
