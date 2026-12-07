// @vitest-environment jsdom
// Explicit InboxFollow waiting targets (task / external_entity) and fallback check_at presentation in EventMark,
// HandlingLine/EventBody, and InboxList, plus strict zero-regression for counterparty / N-1 omitted / unknown kinds.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act } from "react";
import type { MouseEvent as ReactMouseEvent } from "react";
import { createRoot, type Root } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null,
    addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  Object.assign(globalThis, {
    ResizeObserver: globalThis.ResizeObserver ?? class { observe() {} unobserve() {} disconnect() {} },
    IntersectionObserver: globalThis.IntersectionObserver ?? class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } },
  });
  globalThis.CSS ??= { escape: (s: string) => s } as unknown as typeof CSS;
});

const calls = vi.hoisted(() => ({ items: [] as unknown[] }));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string) => {
    if (path === "/managers" && currentRoster()) return Promise.resolve(currentRoster());
    if (path.startsWith("/inbox?")) return Promise.resolve({ items: calls.items });
    if (path === "/mail/accounts") return Promise.resolve({ accounts: [] });
    return Promise.resolve({});
  },
}));
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
vi.mock("../../lib/store", async (orig) => {
  const m = await orig<typeof import("../../lib/store")>();
  return { ...m, useStore: <T,>(sel: (s: ReturnType<typeof m.getState>) => T) => m.useStore((s) => sel({ ...s, loaded: true })) };
});
vi.mock("../../lib/extension-slots", () => ({ useInboxItemPlace: () => undefined }));
vi.mock("../../lib/translate", () => ({
  useTranslatePrefs: () => ({ enabled: false }),
  hubTranslation: () => undefined,
  translatesChat: () => false,
  translatesMail: () => false,
  languageName: () => "",
}));

import { initI18n } from "../../i18n";
import { resetInboxForTests, type InboxItem } from "../../lib/inbox";
import { inboxReturnTo } from "../../lib/inbox-nav";
import type { InboxWorkScope } from "../../lib/inbox-work";
import { resetMailForTests } from "../../lib/mail";
import { settleRosterDefault } from "../../lib/manager-choice";
import { currentRoster, resetRoster } from "../../lib/managers";
import type { Route } from "../../lib/router";
import { taskID } from "../../lib/task-core-wire";
import { publishInboxWorkRoster } from "../../test/inbox-work-fixture";
import { EventBody, EventMark } from "./InboxEvent";
import { InboxList } from "./InboxList";

settleRosterDefault();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const baseItem = (patch: Partial<InboxItem> = {}): InboxItem => ({
  id: "lark:oc_wait:1",
  source: "chat",
  kind: "group",
  account: "chat",
  account_name: "Team chat",
  title: "Ship login fix",
  preview: "Waiting on the fix",
  count: 1,
  tier: "action",
  status: "working",
  now: "waiting",
  handling: { owner: "manager", state: "waiting", since: "2026-01-01T09:00:00Z" },
  ...patch,
});

const realZone = process.env.TZ;
let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  process.env.TZ = "UTC";
  resetInboxForTests();
  resetMailForTests();
  calls.items = [];
  history.replaceState(null, "", "/inbox/lark%3Aoc_wait%3A1");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  vi.useRealTimers();
  act(() => root.unmount());
  host.remove();
  resetRoster();
  settleRosterDefault();
  history.replaceState(null, "", "/");
  if (realZone === undefined) delete process.env.TZ;
  else process.env.TZ = realZone;
  await initI18n("zh-Hans");
});

describe("InboxEvent explicit follow waiting targets", () => {
  it("renders a clickable task link resolved from linked_tasks with fallback check_at and navigates via inboxWorkRoute", async () => {
    publishInboxWorkRoster();
    vi.useFakeTimers();
    vi.setSystemTime(new Date(2026, 0, 1, 12));
    const checkAt = new Date(2026, 0, 2, 9, 30).toISOString();
    const item = baseItem({
      manager: "assistant",
      linked_tasks: [{ id: taskID("task-101"), title: "修复登录竞态", phase: "working", via: "link", link_state: "confirmed" }],
      follow: {
        target_kind: "task",
        task_id: "task-101",
        who: "登录任务",
        check_at: checkAt,
        next: "回复最终 PR 链接",
      },
    });

    await act(async () => root.render(<EventBody item={item} onSource={() => {}} />));
    const status = host.querySelector('[data-event-now="waiting"]')!;
    expect(status.getAttribute("data-follow-target")).toBe("task");
    expect(status.textContent).toContain("等待任务：修复登录竞态");
    expect(status.textContent).toContain("明天 09:30 兜底检查");
    expect(status.textContent).not.toContain("再看");
    expect(status.textContent).toContain("回复最终 PR 链接");
    expect(status.querySelector("[data-follow-fallback-check]")?.textContent).toBe(" · 明天 09:30 兜底检查");

    const link = status.querySelector<HTMLAnchorElement>('a[data-follow-task="task-101"]')!;
    expect(link).not.toBeNull();
    expect(link.textContent).toBe("修复登录竞态");
    expect(link.getAttribute("href")).toBe("/tasks/task-101?manager=assistant");
    expect(link.className).toContain("inbox-follow-task-link");
    expect(link.className).not.toContain("outline-2");
    expect(link.className).not.toContain("focus-visible:outline-none");
    expect(link.className).not.toContain("focus-visible:bg-hover");
    expect(link.className).toContain("focus-visible:text-ink");
    expect(link.className).toContain("focus-visible:underline");

    // Modifier clicks keep native new-tab behavior without navigating in-place.
    act(() => { link.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, metaKey: true })); });
    expect(location.pathname).toBe("/inbox/lark%3Aoc_wait%3A1");

    // Plain click opens the task route and records the Inbox return address.
    act(() => link.click());
    expect(location.pathname + location.search).toBe("/tasks/task-101?manager=assistant");
    expect(inboxReturnTo(history.state)).toEqual({ id: item.id });
  });

  it("separates follow.next with a middle dot instead of double colons when check_at is absent across locales", async () => {
    publishInboxWorkRoster();
    const taskNoCheck = baseItem({
      manager: "assistant",
      linked_tasks: [{ id: taskID("task-101"), title: "Ship OAuth fix", phase: "working", via: "link", link_state: "confirmed" }],
      follow: { target_kind: "task", task_id: "task-101", next: "Share PR link" },
    });
    const externalNoCheck = baseItem({
      manager: "assistant",
      follow: { target_kind: "external_entity", external_ref: "github:pr/org/repo#88", who: "PR #88 CI", next: "Merge PR" },
    });

    for (const [lang, expectedTask, expectedExternal] of [
      ["zh-Hans", "等待任务：Ship OAuth fix · Share PR link", "等待外部进展：PR #88 CI · Merge PR"],
      ["en", "Waiting on task: Ship OAuth fix · Share PR link", "Waiting on external update: PR #88 CI · Merge PR"],
      ["ja", "タスク待ち：Ship OAuth fix · Share PR link", "外部の進展待ち：PR #88 CI · Merge PR"],
    ] as const) {
      await initI18n(lang);
      await act(async () => root.render(
        <>
          <EventMark it={taskNoCheck} />
          <EventBody item={taskNoCheck} onSource={() => {}} />
        </>,
      ));
      expect(host.querySelector('[data-event-mark="now"]')?.textContent).toBe(expectedTask);
      expect(host.querySelector('[data-event-now="waiting"]')?.textContent).toContain(expectedTask);
      expect(host.querySelector("[data-follow-fallback-check]")).toBeNull();

      await act(async () => root.render(<EventMark it={externalNoCheck} />));
      expect(host.querySelector('[data-event-mark="now"]')?.textContent).toBe(expectedExternal);
    }
  });

  it("falls back from linked_tasks to follow.who and then task_id, and handles missing check_at", async () => {
    publishInboxWorkRoster();
    const withWho = baseItem({
      manager: "assistant",
      linked_tasks: [{ id: taskID("task-other"), title: "Other task", phase: "working", via: "link" }],
      follow: { target_kind: "task", task_id: "task-202", who: "发布前回归测试" },
    });
    await act(async () => root.render(<EventBody item={withWho} onSource={() => {}} />));
    expect(host.querySelector('[data-follow-task="task-202"]')?.textContent).toBe("发布前回归测试");
    expect(host.querySelector("[data-follow-fallback-check]")).toBeNull();

    const withBlankLinkedTitle = baseItem({
      manager: "assistant",
      linked_tasks: [{ id: taskID("task-303"), title: "   ", phase: "working", via: "link" }],
      follow: { target_kind: "task", task_id: "  task-303  " },
    });
    await act(async () => root.render(<EventBody item={withBlankLinkedTitle} onSource={() => {}} />));
    const link = host.querySelector<HTMLAnchorElement>('a[data-follow-task="task-303"]')!;
    expect(link.textContent).toBe("task-303");
    expect(link.getAttribute("href")).toBe("/tasks/task-303?manager=assistant");
  });

  it("routes task links to the item's own manager and to /todos on legacy hubs", async () => {
    publishInboxWorkRoster();
    const workItem = baseItem({
      manager: "work",
      follow: { target_kind: "task", task_id: "task-work" },
    });
    await act(async () => root.render(<EventBody item={workItem} onSource={() => {}} />));
    const workLink = host.querySelector<HTMLAnchorElement>('a[data-follow-task="task-work"]')!;
    expect(workLink.getAttribute("href")).toBe("/tasks/task-work?manager=work");
    act(() => workLink.click());
    expect(location.pathname + location.search).toBe("/tasks/task-work?manager=work");

    const legacyItem = baseItem({
      manager: "legacy",
      follow: { target_kind: "task", task_id: "task-legacy" },
    });
    await act(async () => root.render(<EventBody item={legacyItem} onSource={() => {}} />));
    const legacyLink = host.querySelector<HTMLAnchorElement>('a[data-follow-task="task-legacy"]')!;
    expect(legacyLink.getAttribute("href")).toBe("/todos?id=task-legacy");
    act(() => legacyLink.click());
    expect(location.pathname + location.search).toBe("/todos?id=task-legacy");
  });

  it("supports controlled scope, resolveHref, and onRouteClick on both EventBody and EventMark", async () => {
    const scope: InboxWorkScope = { manager: "custom", tasksKernel: true, tasksInbox: true, personalTodos: false };
    const resolveHref = vi.fn((route: Route) => route.name === "tasks" ? `/panel/tasks/${route.id}?m=${route.manager}` : "/");
    const onRouteClick = vi.fn((event: ReactMouseEvent) => { event.preventDefault(); });
    const item = baseItem({
      follow: { target_kind: "task", task_id: "task-ctrl", who: "Controlled task" },
    });

    await act(async () => root.render(
      <>
        <EventMark it={item} scope={scope} resolveHref={resolveHref} onRouteClick={onRouteClick} />
        <EventBody item={item} onSource={() => {}} scope={scope} resolveHref={resolveHref} onRouteClick={onRouteClick} />
      </>,
    ));

    const links = [...host.querySelectorAll<HTMLAnchorElement>('a[data-follow-task="task-ctrl"]')];
    expect(links).toHaveLength(2);
    expect(links.map((a) => a.getAttribute("href"))).toEqual([
      "/panel/tasks/task-ctrl?m=custom",
      "/panel/tasks/task-ctrl?m=custom",
    ]);
    act(() => links[0].click());
    act(() => links[1].click());
    expect(onRouteClick).toHaveBeenCalledTimes(2);
    expect(onRouteClick).toHaveBeenNthCalledWith(1, expect.any(Object), { name: "tasks", id: "task-ctrl", manager: "custom" });
    expect(onRouteClick).toHaveBeenNthCalledWith(2, expect.any(Object), { name: "tasks", id: "task-ctrl", manager: "custom" });
    expect(location.pathname).toBe("/inbox/lark%3Aoc_wait%3A1");
  });

  it("renders waiting on task when only handling.state === 'waiting' or only now === 'waiting' is set", async () => {
    publishInboxWorkRoster();
    const handlingOnly = baseItem({
      manager: "assistant",
      now: undefined,
      handling: { owner: "manager", state: "waiting", since: "2026-01-01T09:00:00Z" },
      follow: { target_kind: "task", task_id: "task-h", who: "异步构建" },
    });
    await act(async () => root.render(
      <>
        <EventMark it={handlingOnly} />
        <EventBody item={handlingOnly} onSource={() => {}} />
      </>,
    ));
    expect(host.querySelector('[data-event-mark="working"][data-follow-target="task"] a[data-follow-task="task-h"]')?.textContent).toBe("异步构建");
    expect(host.querySelector('[data-event-handling="waiting"][data-follow-target="task"] a[data-follow-task="task-h"]')?.textContent).toBe("异步构建");
    expect(host.textContent).not.toContain("等待对方回复");

    const nowOnly = baseItem({
      manager: "assistant",
      now: "waiting",
      handling: undefined,
      follow: { target_kind: "task", task_id: "task-n", who: "端到端验证" },
    });
    await act(async () => root.render(<EventBody item={nowOnly} onSource={() => {}} />));
    const status = host.querySelector('[data-event-now="waiting"][data-follow-target="task"]')!;
    expect(status.querySelector("svg")).not.toBeNull();
    expect(status.querySelector('a[data-follow-task="task-n"]')?.textContent).toBe("端到端验证");
  });

  it("renders external_entity waiting targets preferring follow.who over external_ref without task links", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date(2026, 0, 1, 12));
    const checkAt = new Date(2026, 0, 1, 18, 0).toISOString();

    const named = baseItem({
      follow: { target_kind: "external_entity", external_ref: "github:pr/org/repo#88", who: "PR #88 流水线", check_at: checkAt },
    });
    await act(async () => root.render(<EventBody item={named} onSource={() => {}} />));
    const status = host.querySelector('[data-event-now="waiting"][data-follow-target="external_entity"]')!;
    expect(status.textContent).toContain("等待外部进展：PR #88 流水线");
    expect(status.textContent).toContain("18:00 兜底检查");
    expect(status.querySelector("a")).toBeNull();
    const label = status.querySelector('[data-follow-external="github:pr/org/repo#88"]')!;
    expect(label.textContent).toBe("PR #88 流水线");
    expect(label.getAttribute("title")).toBe("github:pr/org/repo#88");

    const refOnly = baseItem({
      follow: { target_kind: "external_entity", external_ref: "github:pr/org/repo#99" },
    });
    await act(async () => root.render(<EventMark it={refOnly} />));
    const mark = host.querySelector('[data-event-mark="now"][data-follow-target="external_entity"]')!;
    expect(mark.textContent).toBe("等待外部进展：github:pr/org/repo#99");
    expect(mark.querySelector('[data-follow-external="github:pr/org/repo#99"]')?.getAttribute("title")).toBeNull();
  });

  it("keeps counterparty, omitted (N-1), unknown target_kind, and blank refs byte-identical to legacy waiting copy", () => {
    const legacyWaiting = baseItem({
      follow: { who: "张三确认日期", next: "问周五行不行" },
    });
    const baselineMark = renderToStaticMarkup(<EventMark it={legacyWaiting} />);
    expect(baselineMark).toContain("等张三确认日期：问周五行不行");
    expect(baselineMark).not.toContain("data-follow-target");

    for (const follow of [
      { target_kind: "counterparty" as const, who: "张三确认日期", next: "问周五行不行" },
      { target_kind: "future_entity_v2" as const, who: "张三确认日期", next: "问周五行不行" },
      { target_kind: "task" as const, task_id: "   ", who: "张三确认日期", next: "问周五行不行" },
      { target_kind: "external_entity" as const, external_ref: "", who: "张三确认日期", next: "问周五行不行" },
    ]) {
      const html = renderToStaticMarkup(<EventMark it={baseItem({ follow })} />);
      expect(html).toBe(baselineMark);
    }
  });

  it("never renders live waiting targets on done or non-waiting items", async () => {
    publishInboxWorkRoster();
    const staleFollow = { target_kind: "task" as const, task_id: "task-stale", who: "Stale task" };

    const doneItem = baseItem({
      manager: "assistant",
      now: undefined,
      done_at: "2026-01-01T12:00:00Z",
      done_by: "user",
      handling: { owner: "manager", state: "waiting", machine_id: "m1", session_id: "s1" },
      follow: staleFollow,
    });
    await act(async () => root.render(<><EventMark it={doneItem} /><EventBody item={doneItem} onSource={() => {}} /></>));
    expect(host.querySelector("[data-follow-target]")).toBeNull();
    expect(host.querySelector("[data-follow-task]")).toBeNull();

    // Optimistic completion while now is still "waiting": never keep waiting copy or task links beside done state.
    const optimisticUserDone = baseItem({
      manager: "assistant",
      now: "waiting",
      done_at: "2026-01-01T12:00:00Z",
      done_by: "user",
      handling: { owner: "manager", state: "waiting", machine_id: "m1", session_id: "s1" },
      follow: staleFollow,
    });
    await act(async () => root.render(<><EventMark it={optimisticUserDone} /><EventBody item={optimisticUserDone} onSource={() => {}} /></>));
    expect(host.querySelector("[data-event-mark]")).toBeNull();
    expect(host.querySelector("[data-follow-target]")).toBeNull();
    expect(host.querySelector("[data-follow-task]")).toBeNull();
    expect(host.textContent).not.toContain("等待任务");
    expect(host.textContent).not.toContain("Stale task");
    expect(host.textContent).toContain("处理对话");

    const optimisticManagerDone = baseItem({
      manager: "assistant",
      now: "waiting",
      done_at: "2026-01-01T12:00:00Z",
      done_by: "manager",
      handling: { owner: "manager", state: "waiting" },
      follow: staleFollow,
    });
    await act(async () => root.render(<><EventMark it={optimisticManagerDone} /><EventBody item={optimisticManagerDone} onSource={() => {}} /></>));
    expect(host.querySelector('[data-event-mark="manager-done"]')?.textContent).toBe("已由助手处理");
    expect(host.querySelector("[data-event-manager-done]")?.textContent).toBe("已由助手处理");
    expect(host.querySelector("[data-follow-target]")).toBeNull();
    expect(host.querySelector("[data-follow-task]")).toBeNull();
    expect(host.textContent).not.toContain("等待任务");
    expect(host.textContent).not.toContain("Stale task");

    const checkDue = baseItem({
      manager: "assistant",
      now: "check_due",
      follow: { ...staleFollow, next: "催一下进展" },
    });
    await act(async () => root.render(<><EventMark it={checkDue} /><EventBody item={checkDue} onSource={() => {}} /></>));
    expect(host.querySelector("[data-follow-target]")).toBeNull();
    expect(host.querySelector("[data-follow-task]")).toBeNull();
    expect(host.textContent).toContain("到了再看的时间：催一下进展");
  });

  it("shows and opens the clickable waiting task link directly from InboxList rows", async () => {
    publishInboxWorkRoster();
    const rowItem = baseItem({
      id: "lark:oc_list:1",
      manager: "assistant",
      linked_tasks: [{ id: taskID("task-list-1"), title: "补齐单测", phase: "working", via: "link", link_state: "confirmed" }],
      follow: { target_kind: "task", task_id: "task-list-1" },
    });
    const optimisticDoneRow = baseItem({
      id: "lark:oc_list:done",
      manager: "assistant",
      done_at: "2026-01-01T12:00:00Z",
      done_by: "user",
      now: "waiting",
      follow: { target_kind: "task", task_id: "task-list-done", who: "已完成任务" },
    });
    calls.items = [rowItem, optimisticDoneRow];
    history.replaceState(null, "", "/inbox");

    await act(async () => root.render(<InboxList />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-bar-choice="all"]')!.click());
    const doneToggle = host.querySelector<HTMLButtonElement>('[data-section="done"] button');
    if (doneToggle) await act(async () => doneToggle.click());

    const doneRow = host.querySelector<HTMLElement>('[data-item="lark:oc_list:done"]')!;
    expect(doneRow).not.toBeNull();
    expect(doneRow.querySelector("[data-event-mark]")).toBeNull();
    expect(doneRow.querySelector("[data-follow-task]")).toBeNull();
    expect(doneRow.textContent).not.toContain("等待任务");

    const row = host.querySelector<HTMLElement>('[data-item="lark:oc_list:1"]')!;
    expect(row.className).toContain("inbox-item-row");
    expect(row.className).not.toContain("has-[a:focus-visible]:");
    const rowFocusCss = readFileSync(join(__dirname, "inbox-row-focus.css"), "utf8");
    expect(rowFocusCss).toContain(".inbox-item-row:has(> a:focus-visible)");
    expect(rowFocusCss).toContain(".inbox-follow-task-link:focus-visible");
    expect(rowFocusCss).toContain("outline: 2px solid transparent;");
    expect(rowFocusCss).toContain("box-shadow: inset 0 0 0 1.5px var(--accent);");

    const link = row.querySelector<HTMLAnchorElement>('[data-event-mark="now"][data-follow-target="task"] a[data-follow-task="task-list-1"]')!;
    expect(link).not.toBeNull();
    expect(link.textContent).toBe("补齐单测");
    expect(link.className).toContain("inbox-follow-task-link");
    expect(link.className).not.toContain("outline-2");
    expect(link.className).not.toContain("focus-visible:outline-none");
    expect(link.className).not.toContain("focus-visible:bg-hover");
    expect(link.className).toContain("focus-visible:text-ink");
    expect(link.className).toContain("focus-visible:underline");
    act(() => link.click());
    expect(location.pathname + location.search).toBe("/tasks/task-list-1?manager=assistant");
  });

  it("renders the waited-on confirmed task's status_line and Leader session deep-link in EventBody without nested anchors", async () => {
    publishInboxWorkRoster();
    const item = baseItem({
      manager: "assistant",
      linked_tasks: [{
        id: taskID("task-stage3-wait"),
        title: "修复登录竞态",
        phase: "working",
        via: "link",
        link_state: "confirmed",
        progress_state: "waiting_on_you",
        status_line: "等待你确认发布窗口",
        leader_name: "核心负责人",
        leader_machine_id: "mac-1",
        leader_session_id: "sess-leader-9",
      }],
      follow: { target_kind: "task", task_id: "task-stage3-wait" },
    });

    await act(async () => root.render(<EventBody item={item} onSource={() => {}} />));
    const progress = host.querySelector<HTMLElement>('[data-follow-task-progress="task-stage3-wait"]')!;
    expect(progress).not.toBeNull();
    expect(progress.querySelector('[data-follow-task-status-line="waiting_on_you"]')?.textContent).toBe("等待你确认发布窗口");

    const leaderLink = progress.querySelector<HTMLAnchorElement>('a[data-task-leader-link="task-stage3-wait"]')!;
    expect(leaderLink).not.toBeNull();
    expect(leaderLink.textContent).toBe("核心负责人");
    expect(leaderLink.getAttribute("href")).toBe("/s/mac-1/sess-leader-9");
    expect(leaderLink.closest(".truncate")).toBeNull();
    for (const anchor of host.querySelectorAll<HTMLAnchorElement>("a")) {
      expect(anchor.querySelector("a")).toBeNull();
      expect(anchor.parentElement?.closest("a")).toBeNull();
    }

    act(() => leaderLink.click());
    expect(location.pathname).toBe("/s/mac-1/sess-leader-9");
    expect(inboxReturnTo(history.state)).toEqual({ id: item.id });

    // Controlled routing callbacks also intercept the Leader session deep-link cleanly.
    const scope: InboxWorkScope = { manager: "custom", tasksKernel: true, tasksInbox: true, personalTodos: false };
    const resolveHref = vi.fn((route: Route) => route.name === "session" ? `/panel/s/${route.mid}/${route.sid}` : `/panel/t/${"id" in route ? route.id : ""}`);
    const onRouteClick = vi.fn((event: ReactMouseEvent) => { event.preventDefault(); });
    await act(async () => root.render(<EventBody item={item} onSource={() => {}} scope={scope} resolveHref={resolveHref} onRouteClick={onRouteClick} />));
    const ctrlLeader = host.querySelector<HTMLAnchorElement>('a[data-task-leader-link="task-stage3-wait"]')!;
    expect(ctrlLeader.getAttribute("href")).toBe("/panel/s/mac-1/sess-leader-9");
    act(() => ctrlLeader.click());
    expect(onRouteClick).toHaveBeenCalledWith(expect.any(Object), { name: "session", mid: "mac-1", sid: "sess-leader-9" });

    // Unconfirmed suggested link matching task_id never leaks into waiting task progress.
    const suggestedOnly = baseItem({
      manager: "assistant",
      linked_tasks: [{
        id: taskID("task-stage3-wait"),
        title: "修复登录竞态",
        phase: "working",
        via: "link",
        link_state: "suggested",
        status_line: "Unconfirmed status",
        leader_name: "Unconfirmed leader",
        leader_machine_id: "mac-1",
        leader_session_id: "sess-leader-9",
      }],
      follow: { target_kind: "task", task_id: "task-stage3-wait" },
    });
    await act(async () => root.render(<EventBody item={suggestedOnly} onSource={() => {}} />));
    expect(host.querySelector("[data-follow-task-progress]")).toBeNull();
  });

  it("renders done_superseded and external connector thread_state (merged / closed) across locales without noise on open threads", async () => {
    for (const [lang, supersededText, mergedText, closedText] of [
      ["zh-Hans", "已被新的一条取代", "已合并", "已关闭"],
      ["en", "Replaced by a newer item", "Merged", "Closed"],
      ["ja", "新しい項目に置き換え済み", "マージ済み", "クローズ済み"],
    ] as const) {
      await initI18n(lang);

      const supersededMerged = baseItem({
        source: "github",
        done_at: "2026-01-01T12:00:00Z",
        done_by: "superseded",
        now: "done_superseded",
        handling: { owner: "manager", state: "done", since: "2026-01-01T09:00:00Z" },
        connector: { thread: "org/repo#77", thread_state: "merged" },
      });
      await act(async () => root.render(
        <>
          <EventMark it={supersededMerged} />
          <EventBody item={supersededMerged} onSource={() => {}} />
        </>,
      ));
      const mark = host.querySelector('[data-event-mark="now"]')!;
      expect(mark.textContent).toContain(supersededText);
      expect(mark.querySelector('[data-external-thread-state="merged"]')?.textContent).toBe(mergedText);
      const detail = host.querySelector('[data-event-now="done_superseded"]')!;
      expect(detail.textContent).toContain(supersededText);
      expect(detail.querySelector('[data-external-thread-state="merged"]')?.textContent).toBe(mergedText);

      // Legacy superseded done item without `now` and closed external thread_state.
      const legacySupersededClosed = baseItem({
        source: "github",
        done_at: "2026-01-01T12:00:00Z",
        done_by: "superseded",
        now: undefined,
        handling: undefined,
        connector: { thread: "org/repo#78", thread_state: "closed" },
      });
      await act(async () => root.render(
        <>
          <EventMark it={legacySupersededClosed} />
          <EventBody item={legacySupersededClosed} onSource={() => {}} />
        </>,
      ));
      expect(host.querySelector('[data-event-mark="superseded"]')?.textContent).toContain(supersededText);
      expect(host.querySelector('[data-event-superseded]')?.textContent).toContain(supersededText);
      expect(host.querySelectorAll('[data-external-thread-state="closed"]')).toHaveLength(2);
      expect(host.querySelector('[data-external-thread-state="closed"]')?.textContent).toBe(closedText);

      // Open / unknown thread_state stays silent (zero external terminal badge).
      const openThread = baseItem({
        source: "github",
        now: "done_user",
        done_at: "2026-01-01T12:00:00Z",
        done_by: "user",
        connector: { thread: "org/repo#79", thread_state: "open" },
      });
      await act(async () => root.render(
        <>
          <EventMark it={openThread} />
          <EventBody item={openThread} onSource={() => {}} />
        </>,
      ));
      expect(host.querySelector("[data-external-thread-state]")).toBeNull();
    }
  });

  it("suppresses waiting task projection under preparing and failed cards and keeps ThreadStateBadge adjacent to status copy", async () => {
    publishInboxWorkRoster();
    const sharedTask = {
      id: taskID("task-proj-guard"),
      title: "修复竞态",
      phase: "working" as const,
      via: "link" as const,
      link_state: "confirmed" as const,
      progress_state: "working" as const,
      status_line: "正在跑回归测试",
      leader_name: "核心负责人",
      leader_machine_id: "mac-1",
      leader_session_id: "sess-1",
    };

    // Preparing card with stale waiting follow must not render an orphaned task-progress row, and Shimmer must not take flex-1.
    const preparingItem = baseItem({
      urgent: true,
      now: "waiting",
      handling: { owner: "manager", state: "looking", since: "2026-01-01T09:00:00Z" },
      follow: { target_kind: "task", task_id: "task-proj-guard" },
      linked_tasks: [sharedTask],
      connector: { thread: "org/repo#91", thread_state: "merged" },
    });
    await act(async () => root.render(<EventBody item={preparingItem} onSource={() => {}} />));
    const preparingEl = host.querySelector<HTMLElement>("[data-event-preparing]")!;
    expect(preparingEl).not.toBeNull();
    expect(host.querySelector("[data-follow-task-progress]")).toBeNull();
    const preparingBadge = preparingEl.querySelector<HTMLElement>('[data-external-thread-state="merged"]')!;
    expect(preparingBadge).not.toBeNull();
    expect(preparingBadge.previousElementSibling?.className).not.toContain("flex-1");

    // Failed card with stale waiting follow must not render an orphaned task-progress row, and status text must not take flex-1.
    const failedItem = baseItem({
      now: "waiting",
      handling: { owner: "manager", state: "failed", error: "Upstream timeout", since: "2026-01-01T09:00:00Z" },
      follow: { target_kind: "task", task_id: "task-proj-guard" },
      linked_tasks: [sharedTask],
      connector: { thread: "org/repo#92", thread_state: "closed" },
    });
    await act(async () => root.render(<EventBody item={failedItem} onSource={() => {}} />));
    const failedEl = host.querySelector<HTMLElement>("[data-event-failed]")!;
    expect(failedEl).not.toBeNull();
    expect(host.querySelector("[data-follow-task-progress]")).toBeNull();
    const failedBadge = failedEl.querySelector<HTMLElement>('[data-external-thread-state="closed"]')!;
    expect(failedBadge).not.toBeNull();
    expect(failedBadge.previousElementSibling?.className).not.toContain("flex-1");

    // Word branch (e.g. done_superseded + merged) keeps status text compact next to ThreadStateBadge while actions stay right-aligned.
    const supersededItem = baseItem({
      done_at: "2026-01-01T12:00:00Z",
      done_by: "superseded",
      now: "done_superseded",
      handling: { owner: "manager", state: "done", machine_id: "m1", session_id: "s1" },
      connector: { thread: "org/repo#93", thread_state: "merged" },
    });
    await act(async () => root.render(<EventBody item={supersededItem} onSource={() => {}} />));
    const wordEl = host.querySelector<HTMLElement>('[data-event-now="done_superseded"]')!;
    const wordBadge = wordEl.querySelector<HTMLElement>('[data-external-thread-state="merged"]')!;
    expect(wordBadge).not.toBeNull();
    expect(wordBadge.previousElementSibling?.className).not.toContain("flex-1");
    expect(wordEl.querySelector("[data-event-status-actions]")).not.toBeNull();

    // EventMark suggestion branch allows long suggestion labels to shrink so ThreadStateBadge is never pushed off-row.
    const suggestionItem = baseItem({
      now: undefined,
      handling: undefined,
      suggestion: {
        version: 1,
        kind: "handoff",
        target_title: "Very long session title that must shrink when a terminal badge is present",
        text: "Hand off the follow-up",
      },
      connector: { thread: "org/repo#94", thread_state: "merged" },
    });
    await act(async () => root.render(<EventMark it={suggestionItem} />));
    const suggestionMark = host.querySelector<HTMLElement>('[data-event-mark="suggestion"]')!;
    const suggestionTitleSpan = suggestionMark.querySelector("span")!;
    expect(suggestionTitleSpan.className).toContain("min-w-0");
    expect(suggestionTitleSpan.className).toContain("shrink");
    expect(suggestionTitleSpan.className).not.toContain("shrink-0");
    expect(suggestionMark.querySelector('[data-external-thread-state="merged"]')).not.toBeNull();
  });
});
