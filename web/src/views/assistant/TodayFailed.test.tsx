// @vitest-environment jsdom
// The "Today" card's rows for what did not go through overnight (#4124): one row each (S16, the digest look) by its title,
// how it ended and why, and when by the one time rule in the row's time column; past three, how many more (failed_total
// counts past the hub's newest 8).
// A hub before it sends nothing: the card is as it was.
import { renderToStaticMarkup } from "react-dom/server";
import { beforeAll, describe, expect, it } from "vitest";
import { loadPages } from "../../lib/lazy-page";
import { failedLine, type BriefFailed, type FeedItem, type TodayBody } from "../../lib/feed";
import { when } from "../../lib/format";
import { FeedLineView } from "./Tasks";
beforeAll(() => loadPages(), 60_000);

const now = new Date().toISOString();
const at = "2026-11-03T03:12:00+08:00";
const time = when(at);
const task: BriefFailed = { kind: "task", id: "todo_task_align", title: "设置页按钮对齐", at, why: "rpc: connection closed" };
const run: BriefFailed = { kind: "routine", id: "rt_weekly", title: "周报", at, why: " " };
const skipped: BriefFailed = { kind: "routine", id: "evening", title: "晚间回顾", at, skipped: true };
const today = (body: TodayBody): FeedItem => ({ id: "f1", conversation: "c1", at: now, kind: "today", body: body as unknown as Record<string, unknown> });
const card = (body: TodayBody) => renderToStaticMarkup(<FeedLineView item={today(body)} />);

const failedRows = (html: string) => html.match(/data-digest-row="failed"/g)?.length ?? 0;

describe("the 今天 card's rows for what did not go through", () => {
  it("are not there when nothing failed, or from a hub before it", () => {
    const plain: TodayBody = { date: now, working: 1 };
    expect(card({ ...plain, failed: [], failed_total: 0 })).toBe(card(plain));
    expect(card(plain)).not.toContain('data-digest-section="past"');
  });

  it("say each by its title, how it ended, when and why", () => {
    expect(failedLine(task)).toBe("未能启动 — rpc: connection closed");
    expect(failedLine(run)).toBe("运行失败");
    expect(failedLine(skipped)).toBe("已跳过");
    const html = card({ date: now, failed: [task], failed_total: 1 });
    expect(failedRows(html)).toBe(1);
    expect(html).toContain("设置页按钮对齐");
    expect(html).toContain("未能启动 — rpc: connection closed");
    // when, by the one time rule, in the row's time column
    expect(html).toContain(time);
    // the whole row opens it: no resident 查看 button (S16)
    expect(html).not.toContain(">查看<");
  });

  it("show three and how many more past them, counting what the hub left out", () => {
    const html = card({ date: now, failed: [run, skipped, task], failed_total: 5 });
    expect(failedRows(html)).toBe(3);
    expect(html).toContain("还有 2 项");
  });

  // the card's head says when the hub wrote it (its feed item's time), by the one time rule (S16)
  it("the head says when the card was written", () => {
    const html = card({ date: now, failed: [task], failed_total: 1 });
    const head = html.match(/data-digest-head[\s\S]*?<\/div>/)?.[0] ?? "";
    expect(head).toContain(`dateTime="${now}"`);
  });
});
