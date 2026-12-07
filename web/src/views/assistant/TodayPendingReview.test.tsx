// @vitest-environment jsdom
// Review is a separate reason for a task to need attention, even when its agent has stopped (#4889).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it } from "vitest";
import { loadPages } from "../../lib/lazy-page";
import { initI18n, t } from "../../i18n";
import type { FeedItem, TodayBody } from "../../lib/feed";
import { closePanel, getPanel } from "../../lib/panel";
import { FeedLineView } from "./Tasks";
beforeAll(() => loadPages(), 60_000);

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  closePanel();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  closePanel();
  await initI18n("zh-Hans");
});

function draw(body: Partial<TodayBody>) {
  const item: FeedItem = {
    id: "today-review",
    conversation: "main",
    at: "2026-11-07T00:00:00Z",
    kind: "today",
    body: { date: "2026-11-07", ...body },
  };
  act(() => root.render(<FeedLineView item={item} />));
}

const first = { id: "review-first", title: "Update settings" };
const second = { id: "review-second", title: "Write documentation" };

const row = (kind: string, id?: string) => [...host.querySelectorAll<HTMLElement>(`[data-digest-row="${kind}"]`)]
  .find((r) => !id || r.textContent?.includes(id));

describe("Today tasks awaiting review", () => {
  it.each([
    { lang: "en", section: "Needs you", detail: "Waiting for your check" },
    { lang: "zh-Hans", section: "需要你", detail: "等你验收" },
    { lang: "ja", section: "要対応", detail: "確認待ち" },
  ])("lists each task to check as a row that opens it, in $lang (S16)", async ({ lang, section, detail }) => {
    await initI18n(lang);
    draw({ pending_review: [first] });
    expect(host.querySelector('[data-digest-section="needs"]')?.textContent).toContain(section);
    expect(host.textContent).not.toContain(t("assistant-tasks.today_empty"));
    let r = row("review", first.title)!;
    expect(r.textContent).toContain(detail);
    act(() => r.click());
    expect(getPanel()).toEqual({ kind: "task", todo: first.id });

    closePanel();
    draw({ pending_review: [second, first] });
    expect(host.querySelectorAll('[data-digest-row="review"]')).toHaveLength(2);
    r = row("review", second.title)!;
    act(() => r.click());
    expect(getPanel()).toEqual({ kind: "task", todo: second.id });
  });

  it.each([{ pending_review: undefined }, { pending_review: [] }])("keeps the empty card when pending_review is $pending_review", ({ pending_review }) => {
    draw(pending_review === undefined ? {} : { pending_review });
    expect(host.textContent).toContain(t("assistant-tasks.today_empty"));
    expect(host.querySelector("button")).toBeNull();
  });

  it("keeps done, waiting and review apart, each row opening its own task", () => {
    draw({
      done: [{ id: "done", title: "Finished work" }],
      waiting: [{ id: "waiting", title: "Choose a format" }],
      pending_review: [first],
      working: 1,
    });
    expect(row("done", "Finished work")).toBeDefined();
    expect(row("waiting", "Choose a format")).toBeDefined();
    expect(row("review", "Update settings")).toBeDefined();
    expect(row("working")?.textContent).toContain("1 个任务进行中");
    // no resident 查看 button: the whole row opens (S16), the row itself a button
    expect([...host.querySelectorAll("button")].some((b) => b.textContent === "查看")).toBe(false);
    act(() => row("done")!.click());
    expect(getPanel()).toEqual({ kind: "task", todo: "done" });
    act(() => row("waiting")!.click());
    expect(getPanel()).toEqual({ kind: "task", todo: "waiting" });
    act(() => row("review")!.click());
    expect(getPanel()).toEqual({ kind: "task", todo: first.id });
  });

  // each row says when (#25119): the hub's `at` in the row's time column, by the one time rule; a card written by a hub
  // before it has none, and its rows show no time
  it("says when each row's task was done or began to wait, and nothing for a card without it", () => {
    const at = new Date(Date.now() - 30 * 60_000).toISOString();
    draw({ waiting: [{ id: "waiting", title: "Choose a format", at }], pending_review: [{ ...first, at }], done: [{ id: "done", title: "Finished work", at }] });
    for (const kind of ["waiting", "review", "done"]) {
      expect(row(kind)?.querySelector("time")?.getAttribute("dateTime"), kind).toBe(at);
    }
    draw({ waiting: [{ id: "waiting", title: "Choose a format" }], pending_review: [first], done: [{ id: "done", title: "Finished work" }] });
    for (const kind of ["waiting", "review", "done"]) {
      expect(row(kind)?.querySelector("time"), kind).toBeNull();
    }
  });
});
