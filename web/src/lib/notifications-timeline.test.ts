import { describe, expect, it } from "vitest";
import {
  buildUnifiedNotifications,
  filterUnifiedNotifications,
  notificationHeldReasonKey,
  runsToFallbackNotifications,
  type AssistantNotification,
  type InteractionHistoryRecord,
} from "./notifications-timeline";
import { routePath } from "./router";
import type { Run } from "./routines";
import type { Todo } from "./todos";
import type { Interaction, Machine, Session } from "./types";

const machines: Machine[] = [{ id: "mac-1", name: "Studio Mac", online: true }];
const conversations: Session[] = [
  { machine_id: "mac-1", session_id: "chat-main", title: "Main chat", cwd: "", status: "idle", assistant: true },
  { machine_id: "mac-1", session_id: "dir-release", title: "Release Pipeline", cwd: "", status: "idle", assistant: true },
];
const agentSessions: Session[] = [
  { machine_id: "mac-1", session_id: "agent-1", title: "Fix login race", cwd: "/repo", status: "idle", assistant: false },
];

describe("buildUnifiedNotifications", () => {
  it.each(["plan", "elicitation"] as const)("keeps the original kind of a resolved %s interaction", (kind) => {
    const [item] = buildUnifiedNotifications({
      notifications: [], pendingInteractions: [], todos: [],
      interactionHistory: [{
        interaction: { id: "ix_resolved", kind, machine_id: "m1", session_id: "agent-1", created_at: "2026-12-01T09:00:00Z" },
        status: "resolved",
        resolution: { allow: true },
      }],
    });
    expect(item).toMatchObject({ kind: "interaction", interactionKind: kind, status: "handled" });
  });

  it("keeps a permission card's allow or decline and where it was answered (#22663)", () => {
    const card = (id: string): Interaction => ({
      id,
      kind: "permission",
      machine_id: "mac-1",
      session_id: "agent-1",
      tool_name: "Bash",
      tool_input: { command: "ol POST /calendar/events" },
      created_at: "2026-12-01T09:00:00Z",
    });
    const result = buildUnifiedNotifications({
      notifications: [],
      pendingInteractions: [],
      interactionHistory: [
        {
          interaction: card("ix_allowed"),
          status: "resolved",
          resolved_at: "2026-12-01T09:01:00Z",
          resolution: { allow: true },
          ended_by: "device",
          answered_via: { kind: "device", device_id: "dev_web", device: "Work browser", platform: "web", role: "full", owner: true },
        },
        { interaction: card("ix_declined"), status: "resolved", resolved_at: "2026-12-01T09:02:00Z", resolution: { allow: false } },
        {
          interaction: card("ix_for_user"),
          status: "resolved",
          resolved_at: "2026-12-01T09:03:00Z",
          resolution: { allow: true, answered_by: "remembered" },
          ended_by: "remembered",
        },
      ],
      todos: [],
      conversations,
      agentSessions,
      machines,
      assistantMachineId: "mac-1",
      assistantMainId: "chat-main",
    });
    const byId = (id: string) => result.find((x) => x.id === `ix:${id}`)!;
    expect(byId("ix_allowed").outcomeKind).toBe("allowed");
    expect(byId("ix_allowed").answeredVia).toEqual({
      kind: "device",
      device_id: "dev_web",
      device: "Work browser",
      platform: "web",
      role: "full",
      owner: true,
    });
    expect(byId("ix_declined").outcomeKind).toBe("declined");
    expect(byId("ix_declined").answeredVia).toBeUndefined();
    // An answer given for the user is not the user's allow.
    expect(byId("ix_for_user").outcomeKind).toBe("resolved");
  });

  it("merges notify_user, needs_user, interactions, and routine_push in reverse chronological order with direct links", () => {
    const notifications: AssistantNotification[] = [
      {
        id: "ntf_1",
        kind: "notify_user",
        title: "Build succeeded",
        body: "All checks passed",
        at: "2026-12-01T12:00:00Z",
        machine_id: "mac-1",
        session_id: "sched-hidden-chat",
        task_id: "job-ci",
        task_title: "CI Watcher",
        todo_id: "todo_ci",
        ack: { state: "unhandled" },
      },
      {
        id: "run:r1",
        kind: "routine_push",
        source: "schedule_run",
        title: "Morning digest",
        body: "Upstream 503",
        at: "2026-12-01T09:00:00Z",
        machine_id: "mac-1",
        session_id: "sched-digest",
        task_id: "job-digest",
        task_title: "Morning digest",
        run_id: "r1",
        run_status: "failed",
        ack: { state: "handled", at: "2026-12-01T09:05:00Z" },
      },
    ];

    const pendingInteractions: Interaction[] = [
      {
        id: "ix_open",
        kind: "permission",
        machine_id: "mac-1",
        session_id: "agent-1",
        tool_name: "Bash",
        tool_input: { command: "git push origin feat" },
        created_at: "2026-12-01T13:00:00Z",
      },
    ];

    const interactionHistory: InteractionHistoryRecord[] = [
      // Duplicate of pending interaction: must be suppressed from Replied.
      {
        interaction: pendingInteractions[0],
        status: "resolved",
        resolved_at: "2026-12-01T13:01:00Z",
      },
      // Resolved question card from an assistant conversation.
      {
        interaction: {
          id: "ix_done",
          kind: "question",
          machine_id: "mac-1",
          session_id: "chat-main",
          questions: [{ header: "Deploy region", question: "Ship to EU first?" }],
          created_at: "2026-12-01T10:00:00Z",
        },
        status: "resolved",
        resolved_at: "2026-12-01T10:15:00Z",
        resolution: { option: "Yes, EU first", answered_by: "user" },
      },
    ];

    const todos: Todo[] = [
      // Open cross-direction needs_user decision.
      {
        id: "todo_open_decision",
        title: "Approve rollout percentage",
        origin: "dir-release",
        effective_direction_id: "dir-release",
        effective_direction_name: "Release Pipeline",
        created_at: "2026-12-01T11:00:00Z",
        updated_at: "2026-12-01T11:30:00Z",
        supervision: { supervisor: "dir-release", state: "needs_user", reviews: [{ at: "2026-12-01T11:30:00Z", verdict: "needs_user", reason: "Pick 10% or 50%" }] },
        ask: { outcome: "decide", asked_at: "2026-12-01T11:30:00Z", verdict: "Pick 10% or 50%", options: [{ label: "10%", leads_to: "" }, { label: "50%", leads_to: "" }] },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      },
      // Projected ledger: the latest needs_user decision survives before the final accepted review.
      {
        id: "todo_resolved_decision",
        title: "Rotate staging token",
        origin: "dir-release",
        effective_direction_id: "dir-release",
        effective_direction_name: "Release Pipeline",
        created_at: "2026-12-01T08:00:00Z",
        updated_at: "2026-12-01T08:30:00Z",
        done_at: "2026-12-01T08:30:00Z",
        supervision: {
          supervisor: "dir-release",
          state: "accepted",
          reviews: [
            { at: "2026-12-01T08:10:00Z", verdict: "needs_user", reason: "Confirm staging rotation" },
            { at: "2026-12-01T08:30:00Z", verdict: "accepted", note: "Approved" },
          ],
        },
      },
      // Pending agent_asks to-do: covered by pendingInteractions, must NOT appear (Needs you's) nor as handled.
      {
        id: "todo_agent_ask",
        title: "Push branch",
        created_at: "2026-12-01T12:50:00Z",
        updated_at: "2026-12-01T12:55:00Z",
        supervision: { supervisor: "dir-release", state: "needs_user", reviews: [{ at: "2026-12-01T12:55:00Z", verdict: "needs_user", reason: "Waiting on permission" }] },
        view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 },
      },
      // Deferred owner decision: visible in Needs you, never duplicated in History while pending.
      {
        id: "todo_briefing",
        title: "Defer cleanup",
        created_at: "2026-12-01T07:00:00Z",
        updated_at: "2026-12-01T07:05:00Z",
        supervision: { supervisor: "dir-release", state: "needs_user", reviews: [{ at: "2026-12-01T07:05:00Z", verdict: "needs_user", reason: "Can wait" }] },
        ask: { outcome: "decide", asked_at: "2026-12-01T07:05:00Z", verdict: "Can wait", for_briefing: true },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 1 },
      },
    ];

    const result = buildUnifiedNotifications({
      notifications,
      pendingInteractions,
      interactionHistory,
      todos,
      conversations,
      agentSessions,
      machines,
      assistantMachineId: "mac-1",
      assistantMainId: "chat-main",
    });

    // Strict reverse-chronological order: ntf_1 (12:00), ix_done (10:15), run:r1 (09:00), todo_resolved_decision (08:30).
    // The pending card (ix_open) and the open decision (todo_open_decision) wait in Needs you, their one home (#22964).
    expect(result.map((x) => x.id)).toEqual([
      "ntf:ntf_1",
      "ix:ix_done",
      "ntf:run:r1",
      "todo:todo_resolved_decision",
    ]);

    // Direct link checks: scheduled-task session not in sidebar Recent still routes directly with machine query.
    const ntfItem = result.find((x) => x.id === "ntf:ntf_1")!;
    expect(ntfItem.primaryLink?.kind).toBe("conversation");
    expect(routePath(ntfItem.primaryLink!.route)).toBe("/persona/sched-hidden-chat?machine=mac-1");
    expect(ntfItem.secondaryLink?.kind).toBe("todo");
    expect(routePath(ntfItem.secondaryLink!.route)).toBe("/todos?id=todo_ci");

    const doneIx = result.find((x) => x.id === "ix:ix_done")!;
    expect(doneIx.status).toBe("handled");
    expect(doneIx.outcomeKind).toBe("answered");
    expect(doneIx.outcomeText).toBe("Yes, EU first");
    expect(routePath(doneIx.primaryLink!.route)).toBe("/persona/chat-main?machine=mac-1");

    const resolvedTodo = result.find((x) => x.id === "todo:todo_resolved_decision")!;
    expect(resolvedTodo.status).toBe("handled");
    expect(routePath(resolvedTodo.primaryLink!.route)).toBe("/todos?id=todo_resolved_decision");
    expect(routePath(resolvedTodo.secondaryLink!.route)).toBe("/persona/dir-release?machine=mac-1");
    expect(resolvedTodo.outcomeKind).toBe("accepted");

    // The kind filter, the only one History has (#23235): All keeps every record, in order.
    expect(filterUnifiedNotifications(result, "all").map((x) => x.id)).toEqual(result.map((x) => x.id));
    expect(filterUnifiedNotifications(result).map((x) => x.id)).toEqual(result.map((x) => x.id));
    expect(filterUnifiedNotifications(result, "routine_push").map((x) => x.id)).toEqual(["ntf:run:r1"]);
    expect(filterUnifiedNotifications(result, "notify_user").map((x) => x.id)).toEqual(["ntf:ntf_1"]);
  });
});

describe("a card that asked several questions (#23282)", () => {
  const card = (answers: Record<string, string>): InteractionHistoryRecord => ({
    interaction: {
      id: "ix_three",
      kind: "question",
      machine_id: "mac-1",
      session_id: "chat-main",
      questions: [
        { header: "Project A", question: "Which option for project A?" },
        { header: "Project B", question: "Which option for project B?" },
        { header: "Project C", question: "Which option for project C?" },
      ],
      created_at: "2026-12-01T09:00:00Z",
    } as Interaction,
    status: "resolved",
    resolved_at: "2026-12-01T09:10:00Z",
    resolution: { answers, answered_by: "user" },
  });
  const build = (rec: InteractionHistoryRecord) =>
    buildUnifiedNotifications({ notifications: [], pendingInteractions: [], interactionHistory: [rec], todos: [], conversations, agentSessions, machines })[0];

  it("names every question and pairs each answer with its own, in the questions' order", () => {
    // keyed by each question's words, listed in another order than asked (a map keeps no order)
    const item = build(card({
      "Which option for project C?": "Option 3",
      "Which option for project A?": "Option 1",
      "Which option for project B?": "Option 2",
    }));
    expect(item.title).toBe("Project A、Project B和Project C"); // tests run in zh-Hans
    expect(item.summary).toBeUndefined();
    expect(item.outcomeKind).toBe("answered");
    expect(item.outcomeText).toBe("Project A：Option 1 · Project B：Option 2 · Project C：Option 3");
  });

  it("keeps an answer whose question is gone, after the paired ones, and pairs by header too", () => {
    const item = build(card({ "Project B": "Yes", "An old question": "Later" }));
    expect(item.outcomeText).toBe("Project B：Yes · Later");
  });

  it("gives the details panel each question with its own answer, in the questions' order (#23839)", () => {
    const item = build(card({
      "Which option for project C?": "Option 3",
      "Which option for project A?": "Option 1",
      "Which option for project B?": "Option 2",
    }));
    expect(item.answers).toEqual([
      { label: "Project A：Which option for project A?", answer: "Option 1" },
      { label: "Project B：Which option for project B?", answer: "Option 2" },
      { label: "Project C：Which option for project C?", answer: "Option 3" },
    ]);
    // a question card asks for nothing to run, so there is nothing to show as it came
    expect(item.raw).toBeUndefined();
  });

  it("leaves a one-question card as it was", () => {
    const one = card({ "Which option for project A?": "Option 1" });
    one.interaction = { ...one.interaction, questions: [one.interaction.questions![0]] };
    const item = build(one);
    expect(item.title).toBe("Project A");
    expect(item.summary).toBe("Which option for project A?");
    expect(item.outcomeText).toBe("Option 1");
  });
});

describe("where an answered card came from (#23839)", () => {
  const rec = (over: Partial<Interaction>): InteractionHistoryRecord => ({
    interaction: { id: "ix_from", kind: "permission", machine_id: "mac-1", tool_name: "Bash", created_at: "2026-12-01T09:00:00Z", ...over } as Interaction,
    status: "resolved",
    resolved_at: "2026-12-01T09:01:00Z",
    resolution: { allow: true },
  });
  const build = (r: InteractionHistoryRecord) =>
    buildUnifiedNotifications({ notifications: [], pendingInteractions: [], interactionHistory: [r], todos: [], conversations, agentSessions, machines })[0];

  it("is the session's name as the record carries it when this client has not loaded that session", () => {
    expect(build(rec({ session_id: "s-unknown", session_title: "Moving the blog to Astro" })).sourceLabel).toBe("Moving the blog to Astro");
  });

  it("is the machine's name when the record carries none", () => {
    expect(build(rec({ session_id: "s-unknown" })).sourceLabel).toBe("Studio Mac");
  });

  it("prefers the conversation this client knows over the record's own name", () => {
    expect(build(rec({ session_id: "chat-main", session_title: "Stale title" })).sourceLabel).toBe("Main chat");
  });
});

describe("what a permission card asked for (#23839)", () => {
  it("is the tool's name over its input, for the details panel", () => {
    const rec: InteractionHistoryRecord = {
      interaction: {
        id: "ix_perm",
        kind: "permission",
        machine_id: "mac-1",
        session_id: "agent-1",
        tool_name: "todo_complete",
        tool_input: { id: "td_42", title: "Tidy the reading notes" },
        created_at: "2026-12-01T09:00:00Z",
      } as Interaction,
      status: "resolved",
      resolved_at: "2026-12-01T09:01:00Z",
      resolution: { allow: true },
    };
    const item = buildUnifiedNotifications({ notifications: [], pendingInteractions: [], interactionHistory: [rec], todos: [], conversations, agentSessions, machines })[0];
    expect(item.raw).toBe('todo_complete\n{\n  "id": "td_42",\n  "title": "Tidy the reading notes"\n}');
    expect(item.outcomeKind).toBe("allowed");
    expect(item.answers).toEqual([]);
  });
});

describe("runsToFallbackNotifications", () => {
  it("maps non-skipped, non-quiet runs for older hubs without /assistant/notifications", () => {
    const runs: Run[] = [
      { id: "r-ok", kind: "routine", ref_id: "t1", title: "Daily brief", due: "2026-12-01T08:00:00Z", at: "2026-12-01T08:00:05Z", status: "ok", machine_id: "mac-1", session_id: "s-brief" },
      { id: "r-skip", kind: "routine", ref_id: "t1", title: "Daily brief", due: "2026-12-01T08:00:00Z", at: "2026-12-01T08:00:05Z", status: "skipped", owner_skipped: true, session_id: "s-brief" },
      { id: "r-fail", kind: "followup", ref_id: "t2", title: "Check deploy", due: "2026-12-01T09:00:00Z", at: "2026-12-01T09:00:02Z", status: "failed", error: "machine offline" },
      { id: "r-quiet", kind: "routine", ref_id: "t3", title: "Watch CI", due: "2026-12-01T10:00:00Z", at: "2026-12-01T10:00:03Z", status: "ok", quiet: true, summary: "CI passed", session_id: "s-ci" },
    ];
    const mapped = runsToFallbackNotifications(runs);
    expect(mapped.map((n) => n.id)).toEqual(["run:r-ok", "run:r-fail"]);
    expect(mapped[0].kind).toBe("routine_push");
    expect(mapped[1].body).toBe("machine offline");
  });
});

describe("notificationHeldReasonKey and held_reason propagation", () => {
  it("maps decision gate, push grading, and attention mode held reasons and falls back for unknown reasons", () => {
    expect(notificationHeldReasonKey(true, "decision_gate_not_owner_action")).toBe("held_reason_not_owner_action");
    expect(notificationHeldReasonKey(true, "decision_gate_quote_unverified")).toBe("held_reason_quote_unverified");
    expect(notificationHeldReasonKey(true, "decision_gate_quote_used")).toBe("held_reason_quote_used");
    expect(notificationHeldReasonKey(true, "ln_p1_held")).toBe("held_reason_briefing");
    expect(notificationHeldReasonKey(true, "ln_p2_silent")).toBe("held_reason_silent");
    expect(notificationHeldReasonKey(true, "ln_dedup_12h")).toBe("held_reason_dedup_12h");
    expect(notificationHeldReasonKey(true, "attn_fragment_batch")).toBe("held_reason_fragment_batch");
    expect(notificationHeldReasonKey(true, "attn_immersive_held")).toBe("held_reason_immersive");
    expect(notificationHeldReasonKey(true, "attn_quiet_held")).toBe("held_reason_quiet");
    expect(notificationHeldReasonKey(true, "attn_deep_deferred")).toBe("held_reason_deep_deferred");
    expect(notificationHeldReasonKey(true, "future_unknown_reason")).toBe("held_reason_generic");
    expect(notificationHeldReasonKey(true, "")).toBe("held_reason_generic");
    expect(notificationHeldReasonKey(true, undefined)).toBe("held_reason_generic");
    expect(notificationHeldReasonKey(false, "decision_gate_not_owner_action")).toBeUndefined();
    expect(notificationHeldReasonKey(undefined, "ln_p1_held")).toBeUndefined();
  });

  it("propagates heldReason only for held notifications", () => {
    const result = buildUnifiedNotifications({
      notifications: [
        {
          id: "ntf_held",
          kind: "notify_user",
          title: "Background status",
          at: "2026-12-01T12:00:00Z",
          held: true,
          held_reason: "decision_gate_not_owner_action",
          ack: { state: "unhandled" },
        },
        {
          id: "ntf_loud",
          kind: "notify_user",
          title: "Owner action needed",
          at: "2026-12-01T11:00:00Z",
          held: false,
          held_reason: "decision_gate_not_owner_action",
          ack: { state: "unhandled" },
        },
      ],
      pendingInteractions: [],
      interactionHistory: [],
      todos: [],
    });

    const held = result.find((x) => x.id === "ntf:ntf_held")!;
    const loud = result.find((x) => x.id === "ntf:ntf_loud")!;
    expect(held.held).toBe(true);
    expect(held.heldReason).toBe("decision_gate_not_owner_action");
    expect(loud.held).toBe(false);
    expect(loud.heldReason).toBeUndefined();
  });
});
