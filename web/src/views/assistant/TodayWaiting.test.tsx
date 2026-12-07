// @vitest-environment jsdom
// The "Today" card's "Needs you" section says what each waiting task waits on (#4478), not only how many wait: one row per
// task (S16, the digest look), its ask under its title; a task the store has no card for keeps its title alone.
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeAll, describe, expect, it } from "vitest";
import { loadPages } from "../../lib/lazy-page";
import type { FeedItem, TodayBody } from "../../lib/feed";
import { getState } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import type { Interaction, Session } from "../../lib/types";
import { FeedLineView } from "./Tasks";
beforeAll(() => loadPages(), 60_000);

const now = new Date().toISOString();
const todo = (id: string, sid: string): Todo => ({ id, title: id, origin: "c1", created_at: now, updated_at: now, agents: [{ machine_id: "m1", session_id: sid }] }) as Todo;
const session = (sid: string) => ({ machine_id: "m1", session_id: sid, title: sid, state: "needs_you", status: "blocked", updated_at: now }) as Session;
const permission: Interaction = { id: "ix1", machine_id: "m1", session_id: "s1", kind: "permission", tool_name: "Bash", tool_input: { command: "swift test" } };

const seed = (patch: Record<string, unknown>) => Object.assign(getState() as unknown as Record<string, unknown>, patch);
const before = { ...getState() };
afterEach(() => seed(before));

const today = (body: TodayBody): FeedItem => ({ id: "f1", conversation: "c1", at: now, kind: "today", body: body as unknown as Record<string, unknown> });

describe("the 今天 card's 需要你 section", () => {
  const rows = (html: string) => [...html.matchAll(/data-digest-row="waiting"[\s\S]*?<\/button>/g)].map((m) => m[0]);
  it("says what the one waiting task asks", () => {
    seed({ todos: [todo("修测试", "s1")], sessions: { m1: [session("s1")] }, interactions: [permission], answered: {} });
    const html = renderToStaticMarkup(<FeedLineView item={today({ date: now, waiting: [{ id: "修测试", title: "修测试" }] })} />);
    expect(html).toContain("需要你");
    expect(rows(html)).toHaveLength(1);
    expect(rows(html)[0]).toContain("修测试");
    expect(rows(html)[0]).toContain("等待你批准：swift test");
  });

  it("lists several, each by title and what it asks, a title alone without a card", () => {
    seed({ todos: [todo("修测试", "s1"), todo("写文档", "s2")], sessions: { m1: [session("s1"), session("s2")] }, interactions: [permission], answered: {} });
    const html = renderToStaticMarkup(<FeedLineView item={today({ date: now, waiting: [{ id: "修测试", title: "修测试" }, { id: "写文档", title: "写文档" }] })} />);
    // the section's one line names it and how many it holds
    const head = html.match(/data-digest-section="needs"[\s\S]*?role="heading"[^>]*>([\s\S]*?)<\/div>/)?.[1]?.replace(/<[^>]+>/g, "");
    expect(head).toBe("需要你· 2");
    const [first, second] = rows(html);
    expect(first).toContain("修测试");
    expect(first).toContain("等待你批准：swift test");
    expect(second).toContain("写文档");
    expect(second).not.toContain("swift test");
  });

  it("shows three and says how many more past them", () => {
    const ids = ["a", "b", "c", "d", "e"];
    seed({ todos: ids.map((id) => todo(id, `s-${id}`)), sessions: { m1: ids.map((id) => session(`s-${id}`)) }, interactions: [], answered: {} });
    const html = renderToStaticMarkup(<FeedLineView item={today({ date: now, waiting: ids.map((id) => ({ id, title: id })) })} />);
    expect(rows(html)).toHaveLength(3);
    expect(html).toContain("还有 2 项");
  });

  it("does not list a card just answered here", () => {
    const answered = { [permission.id]: { ix: permission, resolution: { allow: true }, at: Date.now() } };
    seed({ todos: [todo("修测试", "s1")], sessions: { m1: [session("s1")] }, interactions: [], answered });
    const html = renderToStaticMarkup(<FeedLineView item={today({ date: now, waiting: [{ id: "修测试", title: "修测试" }] })} />);
    expect(html).not.toContain("swift test");
  });
});
