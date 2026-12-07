// @vitest-environment jsdom
// Which list rows get a state line (#6611 E11, DECISIONS D3 "四端对比后统一": every row with a known `now` draws one) and
// which keep hiding it: an FYI row the AI filed without handling, a done row filed by the user, an older hub's row, and a
// key this app does not know (no empty line left behind).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

const hub = vi.hoisted(() => ({ items: [] as unknown[] }));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string) => {
    if (path === "/mail/accounts") return Promise.resolve({ accounts: [{ id: "a1", email: "me@example.com" }] });
    if (path.startsWith("/inbox")) return Promise.resolve({ items: structuredClone(hub.items) });
    if (path === "/sessions") return Promise.resolve({ sessions: [] });
    if (path === "/interactions") return Promise.resolve({ interactions: [] });
    if (path === "/machines") return Promise.resolve({ machines: [] });
    return Promise.resolve({});
  },
}));

import { reloadInbox, resetInboxForTests } from "../../lib/inbox";
import { resetMailForTests } from "../../lib/mail";
import { refresh, reset } from "../../lib/store";
import { InboxList } from "./InboxList";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const item = (id: string, patch: Record<string, unknown> = {}) => ({
  id, source: "chat", kind: "group", account: "chat", account_name: "Team chat", title: id, preview: `${id} 的最新一句`,
  count: 1, tier: "action", updated_at: "2026-05-01T10:00:00Z", ...patch,
});

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); });
};
const rowOf = (id: string) => host.querySelector(`[data-item="${id}"]`)!;

beforeEach(async () => {
  localStorage.clear();
  resetInboxForTests();
  resetMailForTests();
  // an FYI row the AI filed (no handling, no suggestion): its state line used to be hidden
  // a done row the user replied in the source: the manager's key says "你回过了"
  // an unknown key, and an older hub's plain row
  hub.items = [
    item("fyi", { tier: "fyi", now: "fyi" }),
    item("replied", { now: "done_replied", done_at: "2026-05-01T11:00:00Z", done_by: "replied" }),
    item("folded", { tier: "noise", now: "folded" }),
    item("future", { now: "a_key_from_a_newer_hub" }),
  ];
  await act(() => refresh());
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() => root.render(<InboxList />));
  await flush();
  // the section bar opens on 需要你 (#9053): these rows are in every section, 全部
  act(() => host.querySelector<HTMLButtonElement>('[data-bar-choice="all"]')!.click());
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
});

describe("收件箱列表：有 now 的行都画状态行", () => {
  it("draws the FYI row's own state line, with no leading icon", async () => {
    const mark = rowOf("fyi").querySelector('[data-event-mark="now"]')!;
    expect(mark).not.toBeNull();
    expect(mark.textContent).toBe("知悉即可");
    expect(mark.getAttribute("data-event-icon")).toBe("none");
  });

  it("draws a done row filed in the source, not by the manager", async () => {
    // 已处理 folds by default: open it
    const toggle = [...host.querySelectorAll("button")].find((b) => (b.textContent ?? "").startsWith("已处理"));
    if (toggle) await act(async () => toggle.click());
    await act(async () => { void reloadInbox(); });
    await flush();
    const mark = rowOf("replied").querySelector('[data-event-mark="now"]')!;
    expect(mark.textContent).toBe("你回过了");
    expect(mark.getAttribute("data-event-icon")).toBe("check");
  });

  it("draws a folded row's state line too, with no leading icon", async () => {
    const toggle = [...host.querySelectorAll("button")].find((b) => (b.textContent ?? "").startsWith("已折叠"));
    if (toggle) await act(async () => toggle.click());
    const mark = rowOf("folded").querySelector('[data-event-mark="now"]')!;
    expect(mark.textContent).toBe("已折叠");
    expect(mark.getAttribute("data-event-icon")).toBe("none");
  });

  it("leaves an unknown key exactly as an older hub's row, with no empty line", async () => {
    expect(rowOf("future").querySelector("[data-event-mark]")).toBeNull();
    // and no leftovers from an empty state line: the row's own words are the only added lines
    expect(rowOf("future").querySelectorAll("p").length).toBe(0);
  });
});

describe("Stage 3 任务进展投影与外部实体终态", () => {
  it("shows only the primary confirmed task's status_line, suppresses duplicates on waiting-on-task rows, and renders superseded/thread_state", async () => {
    hub.items = [
      // Plain needs_you row with confirmed primary task -> shows confirmed status_line (skips suggested ahead of it).
      item("confirmed-task", {
        now: "needs_you",
        linked_tasks: [
          { id: "task-sugg-first", title: "Candidate", phase: "working", via: "link", link_state: "suggested", progress_state: "working", status_line: "Suggested progress must stay hidden" },
          { id: "task-conf-main", title: "Primary work", phase: "working", via: "link", link_state: "confirmed", progress_state: "working", status_line: "正在跑 CI 回归测试" },
        ],
      }),
      // Row with only a suggested linked task -> never leaks suggested status_line into InboxList.
      item("suggested-only", {
        now: "needs_you",
        linked_tasks: [
          { id: "task-sugg-only", title: "Candidate only", phase: "working", via: "link", link_state: "suggested", progress_state: "working", status_line: "Unconfirmed candidate status" },
        ],
      }),
      // Row waiting on a task via follow -> EventMark owns the waiting-on-task line, so no duplicate task status_line row.
      item("waiting-on-task", {
        status: "working",
        now: "waiting",
        handling: { owner: "manager", state: "waiting", since: "2026-05-01T09:00:00Z" },
        follow: { target_kind: "task", task_id: "task-wait-1", who: "修复登录竞态" },
        linked_tasks: [
          { id: "task-wait-1", title: "修复登录竞态", phase: "working", via: "link", link_state: "confirmed", progress_state: "working", status_line: "正在等待 CI 通过" },
        ],
      }),
      // Pure Core / N-1 linked task without status_line -> no empty status row.
      item("legacy-linked", {
        now: "needs_you",
        linked_tasks: [
          { id: "task-legacy", title: "Older hub task", phase: "working", via: "link", link_state: "confirmed" },
        ],
      }),
      // Resolved superseded row + merged external PR state.
      item("superseded-merged", {
        now: "done_superseded",
        done_at: "2026-05-01T11:30:00Z",
        done_by: "superseded",
        source: "github",
        connector: { thread: "org/repo#42", thread_state: "merged" },
        linked_tasks: [
          { id: "task-done", title: "Done PR task", phase: "done", via: "link", link_state: "confirmed", status_line: "Should not show on done row" },
        ],
      }),
      // Resolved row without now carrying closed external thread_state.
      item("closed-thread", {
        done_at: "2026-05-01T11:20:00Z",
        done_by: "user",
        source: "github",
        connector: { thread: "org/repo#43", thread_state: "closed" },
      }),
      // Open row with thread_state="open" -> no noisy external terminal badge.
      item("open-thread", {
        now: "needs_you",
        source: "github",
        connector: { thread: "org/repo#44", thread_state: "open" },
      }),
    ];

    await act(async () => { await reloadInbox(); });
    await flush();
    const doneToggle = host.querySelector<HTMLButtonElement>('[data-section="done"] button');
    if (doneToggle && doneToggle.getAttribute("aria-expanded") !== "true") {
      await act(async () => doneToggle.click());
    }

    const confirmedStatus = rowOf("confirmed-task").querySelector<HTMLElement>('[data-inbox-task-status="working"]')!;
    expect(confirmedStatus).not.toBeNull();
    expect(confirmedStatus.dataset.inboxTaskStatusId).toBe("task-conf-main");
    expect(confirmedStatus.textContent).toBe("正在跑 CI 回归测试");
    expect(rowOf("confirmed-task").textContent).not.toContain("Suggested progress must stay hidden");

    expect(rowOf("suggested-only").querySelector("[data-inbox-task-status]")).toBeNull();
    expect(rowOf("suggested-only").textContent).not.toContain("Unconfirmed candidate status");

    expect(rowOf("waiting-on-task").querySelector('[data-event-mark="now"][data-follow-target="task"]')).not.toBeNull();
    expect(rowOf("waiting-on-task").querySelector("[data-inbox-task-status]")).toBeNull();

    expect(rowOf("legacy-linked").querySelector("[data-inbox-task-status]")).toBeNull();
    expect(rowOf("legacy-linked").querySelectorAll("p").length).toBe(0);

    const supersededRow = rowOf("superseded-merged");
    const supersededMark = supersededRow.querySelector('[data-event-mark="now"]')!;
    expect(supersededMark.textContent).toContain("已被新的一条取代");
    expect(supersededRow.querySelector('[data-external-thread-state="merged"]')?.textContent).toBe("已合并");
    expect(supersededRow.querySelector("[data-inbox-task-status]")).toBeNull();

    const closedRow = rowOf("closed-thread");
    expect(closedRow.querySelector('[data-event-mark="thread-state"]')).not.toBeNull();
    expect(closedRow.querySelector('[data-external-thread-state="closed"]')?.textContent).toBe("已关闭");

    expect(rowOf("open-thread").querySelector("[data-external-thread-state]")).toBeNull();
  });

  it("picks the primary confirmed task deterministically by active phase, urgency, following, progress_at, and array order", async () => {
    hub.items = [
      // Earlier lexicographical done/cancelled tasks must not shadow an active working task.
      item("done-before-working", {
        now: "needs_you",
        linked_tasks: [
          { id: "task-01-done", title: "Finished", phase: "done", via: "link", link_state: "confirmed", progress_state: "waiting_on_you", status_line: "旧任务已结束" },
          { id: "task-02-cancelled", title: "Cancelled", phase: "cancelled", via: "link", link_state: "confirmed", progress_state: "stuck", status_line: "已取消任务" },
          { id: "task-03-working", title: "Active", phase: "working", via: "link", link_state: "confirmed", progress_state: "working", status_line: "正在构建镜像" },
        ],
      }),
      // Earlier working task must not shadow waiting_on_you or stuck tasks.
      item("working-before-urgent", {
        now: "needs_you",
        linked_tasks: [
          { id: "task-01-working", title: "Working", phase: "working", via: "link", link_state: "confirmed", progress_state: "working", status_line: "常规执行中" },
          { id: "task-02-stuck", title: "Stuck", phase: "needs_you", via: "link", link_state: "confirmed", progress_state: "stuck", status_line: "卡在权限审批" },
          { id: "task-03-waiting", title: "Waiting", phase: "needs_you", via: "link", link_state: "confirmed", progress_state: "waiting_on_you", status_line: "等你确认发布单" },
        ],
      }),
      // Working before stuck when no waiting_on_you is present -> stuck wins.
      item("working-before-stuck", {
        now: "needs_you",
        linked_tasks: [
          { id: "task-01-unknown", title: "Unknown", phase: "working", via: "link", link_state: "confirmed", progress_state: "future_state", status_line: "未知状态" },
          { id: "task-02-review", title: "Review", phase: "pending_review", via: "link", link_state: "confirmed", progress_state: "done_for_review", status_line: "待你验收" },
          { id: "task-03-stuck", title: "Stuck", phase: "needs_you", via: "link", link_state: "confirmed", progress_state: "stuck", status_line: "构建失败需介入" },
        ],
      }),
      // Same urgency -> following=true wins over non-following; then newer progress_at; then original order.
      item("tie-breakers", {
        now: "needs_you",
        linked_tasks: [
          { id: "task-01-older", title: "Older", phase: "working", via: "link", link_state: "confirmed", progress_state: "working", progress_at: "2026-05-01T08:00:00Z", status_line: "较早的普通任务" },
          { id: "task-02-follow-old", title: "Following old", phase: "working", via: "entity", following: true, progress_state: "working", progress_at: "2026-05-01T09:00:00Z", status_line: "持续跟进（旧）" },
          { id: "task-03-follow-new", title: "Following new", phase: "working", via: "entity", following: true, progress_state: "working", progress_at: "2026-05-01T10:30:00Z", status_line: "持续跟进（新）" },
          { id: "task-04-follow-tie", title: "Following tie", phase: "working", via: "entity", following: true, progress_state: "working", progress_at: "2026-05-01T10:30:00Z", status_line: "持续跟进（同时间第二项）" },
        ],
      }),
    ];

    await act(async () => { await reloadInbox(); });
    await flush();

    const doneVsWorking = rowOf("done-before-working").querySelector<HTMLElement>("[data-inbox-task-status]")!;
    expect(doneVsWorking.dataset.inboxTaskStatusId).toBe("task-03-working");
    expect(doneVsWorking.textContent).toBe("正在构建镜像");

    const workingVsUrgent = rowOf("working-before-urgent").querySelector<HTMLElement>("[data-inbox-task-status]")!;
    expect(workingVsUrgent.dataset.inboxTaskStatusId).toBe("task-03-waiting");
    expect(workingVsUrgent.textContent).toBe("等你确认发布单");

    const workingVsStuck = rowOf("working-before-stuck").querySelector<HTMLElement>("[data-inbox-task-status]")!;
    expect(workingVsStuck.dataset.inboxTaskStatusId).toBe("task-03-stuck");
    expect(workingVsStuck.textContent).toBe("构建失败需介入");

    const tieBreaker = rowOf("tie-breakers").querySelector<HTMLElement>("[data-inbox-task-status]")!;
    expect(tieBreaker.dataset.inboxTaskStatusId).toBe("task-03-follow-new");
    expect(tieBreaker.textContent).toBe("持续跟进（新）");
  });

  it("deduplicates task status_line only against an actually rendered now mark", async () => {
    hub.items = [
      // Plain needs_you row hides EventMark ("需要你"), so a task status_line matching "需要你" must still render.
      item("plain-same-as-now", {
        now: "needs_you",
        linked_tasks: [
          { id: "task-plain-match", title: "Needs approval", phase: "needs_you", via: "link", link_state: "confirmed", progress_state: "waiting_on_you", status_line: "需要你" },
        ],
      }),
      // FYI row renders EventMark ("知悉即可"), so an identical task status_line is deduplicated.
      item("rendered-same-as-now", {
        tier: "fyi",
        now: "fyi",
        linked_tasks: [
          { id: "task-fyi-dup", title: "FYI dup", phase: "working", via: "link", link_state: "confirmed", progress_state: "working", status_line: "知悉即可" },
        ],
      }),
    ];

    await act(async () => { await reloadInbox(); });
    await flush();

    const plainRow = rowOf("plain-same-as-now");
    expect(plainRow.querySelector("[data-event-mark]")).toBeNull();
    const plainStatus = plainRow.querySelector<HTMLElement>('[data-inbox-task-status="waiting_on_you"]')!;
    expect(plainStatus).not.toBeNull();
    expect(plainStatus.textContent).toBe("需要你");

    const renderedRow = rowOf("rendered-same-as-now");
    expect(renderedRow.querySelector('[data-event-mark="now"]')?.textContent).toBe("知悉即可");
    expect(renderedRow.querySelector("[data-inbox-task-status]")).toBeNull();
  });
});
