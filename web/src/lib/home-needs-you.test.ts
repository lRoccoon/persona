import { describe, expect, it } from "vitest";
import { homeNeedsYouDecisions } from "./home-needs-you";
import type { Todo } from "./todos";

const t1 = "2026-12-01T08:00:00Z";
const t2 = "2026-12-01T09:00:00Z";
const t3 = "2026-12-01T10:00:00Z";

function makeTodo(id: string, extra: Partial<Todo> = {}): Todo {
  return {
    id,
    title: `Task ${id}`,
    created_at: t1,
    updated_at: t1,
    agents: [],
    ...extra,
  };
}

describe("homeNeedsYouDecisions", () => {
  it("selects open cross-direction needs_user decisions (including card-less review-only and quiet) oldest first", () => {
    const newerAsk = makeTodo("newer", {
      origin: "dir-b",
      effective_direction_id: "dir-b",
      effective_direction_name: "Direction B",
      supervision: { supervisor: "dir-b", state: "needs_user", reviews: [{ at: t3, verdict: "needs_user", reason: "Confirm rollout" }] },
      ask: { outcome: "decide", verdict: "Confirm rollout", asked_at: t3 },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 1 },
    });
    const olderReviewOnly = makeTodo("older-review", {
      origin: "dir-a",
      quiet: true,
      effective_direction_id: "dir-a",
      effective_direction_name: "Direction A",
      supervision: { supervisor: "dir-a", state: "needs_user", reviews: [{ at: t2, verdict: "needs_user", reason: "Card-less review escalation" }] },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    });
    const noViewNeedsUser = makeTodo("legacy", {
      origin: "dir-c",
      supervision: { supervisor: "dir-c", state: "needs_user", reviews: [{ at: t1, verdict: "needs_user", note: "Needs call without view" }] },
    });

    expect(homeNeedsYouDecisions([newerAsk, olderReviewOnly, noViewNeedsUser]).map((td) => td.id)).toEqual([
      "legacy",
      "older-review",
      "newer",
    ]);
  });

  it("excludes closed, cancelled, dismissed, user_check, working, and plain agent_asks to-dos", () => {
    const todos: Todo[] = [
      makeTodo("closed", {
        done_at: t2,
        supervision: { supervisor: "dir-a", state: "needs_user" },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      }),
      makeTodo("cancelled", {
        cancelled_at: t2,
        supervision: { supervisor: "dir-a", state: "needs_user" },
      }),
      makeTodo("dismissed", {
        supervision: { supervisor: "dir-a", state: "needs_user", reviews: [{ at: t2, verdict: "needs_user" }] },
        decision_review: { review_at: t2, dismissal_id: "d1" },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      }),
      makeTodo("can-wait", {
        supervision: { supervisor: "dir-a", state: "needs_user", reviews: [{ at: t2, verdict: "needs_user" }] },
        ask: { outcome: "decide", verdict: "Deferred", asked_at: t2, for_briefing: true },
        view: { phase: "needs_you", section: "can_wait", reason: "can_wait", rank: 0 },
      }),
      makeTodo("user-check", {
        supervision: { supervisor: "dir-a", state: "user_check", reviews: [{ at: t2, verdict: "accepted" }] },
        ask: { outcome: "done", verdict: "Please verify", asked_at: t2 },
        view: { phase: "ready", section: "just_finished", reason: "finished_unseen", rank: 0 },
      }),
      makeTodo("agent-asks-only", {
        view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 },
      }),
      makeTodo("can-wait-with-agent-asks", {
        supervision: { supervisor: "dir-a", state: "needs_user", reviews: [{ at: t2, verdict: "needs_user" }] },
        ask: { outcome: "decide", verdict: "Deferred", asked_at: t2, for_briefing: true },
        view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 },
      }),
      makeTodo("needs-user-with-agent-asks", {
        supervision: { supervisor: "dir-a", state: "needs_user", reviews: [{ at: t2, verdict: "needs_user" }] },
        ask: { outcome: "decide", verdict: "Choose option", asked_at: t2 },
        view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 },
      }),
      makeTodo("legacy-for-briefing", {
        supervision: { supervisor: "dir-a", state: "needs_user", reviews: [{ at: t2, verdict: "needs_user" }] },
        ask: { outcome: "decide", verdict: "Deferred without view", asked_at: t2, for_briefing: true },
      }),
      makeTodo("working", {
        view: { phase: "working", section: "working", reason: "agent_running", rank: 0 },
      }),
    ];

    expect(homeNeedsYouDecisions(todos).map(t => t.id)).toEqual(["legacy-for-briefing"]);
  });
});

 it("shows and counts a deferred decision from the server without creating another question", () => {
  const todo=makeTodo("deferred",{supervision:{supervisor:"direction",state:"needs_user"},ask:{outcome:"decide",verdict:"Choose a date",asked_at:t2,for_briefing:true},view:{phase:"needs_you",section:"needs_you",reason:"can_wait",can_wait:true,rank:0}});
  expect(homeNeedsYouDecisions([todo])).toEqual([todo]);
  expect(homeNeedsYouDecisions([{...todo,done_at:t3}])).toEqual([]);
 });
