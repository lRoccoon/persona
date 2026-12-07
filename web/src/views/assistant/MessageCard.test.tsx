import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import type { FeedItem } from "../../lib/feed";
import { draftTasks } from "./Tasks";
import MessageDraft from "./MessageDraft";
import { when, whenExact } from "../../lib/format";
import { t } from "../../i18n";

// The card "Reply drafted from the task's progress" (#1519): drawn from what the hub records on it, so a reload keeps it sent.
describe("a message card", () => {
  const card = (body: Record<string, unknown> = {}): FeedItem => ({
    id: "m1", conversation: "c1", at: new Date().toISOString(), kind: "message", ref: "example:1",
    body: { source: "github", sender: "reviewer", chat: "example-org/example-repo#12", text: "clearBadges 删记录时不广播？", draft: "确实是 bug，谢谢指出", ...body },
  });

  it("offers the draft to send while it is not sent", () => {
    const html = renderToStaticMarkup(<MessageDraft tasks={draftTasks} item={card()} />);
    expect(html).toContain("根据任务进度起草的回复");
    expect(html).toContain("<textarea");
    expect(html).toContain("发送");
  });

  it("offers its ⋯ (Later, Don't handle) as the hub declares them, and as before without a declaration (#24222)", () => {
    const more = `aria-label="${t("assistant-task-actions.more_actions")}"`;
    expect(renderToStaticMarkup(<MessageDraft tasks={draftTasks} item={card()} />)).toContain(more);
    expect(renderToStaticMarkup(<MessageDraft tasks={draftTasks} item={card({ card: { card_class: "confirm_send", actions: [{ key: "later" }] } })} />)).toContain(more);
    expect(renderToStaticMarkup(<MessageDraft tasks={draftTasks} item={card({ card: { card_class: "confirm_send" } })} />)).not.toContain(more);
  });

  it("names the draft's editor by its visible heading (axe: label)", () => {
    const html = renderToStaticMarkup(<MessageDraft tasks={draftTasks} item={card()} />);
    const by = html.match(/<textarea[^>]*aria-labelledby="([^"]+)"/)?.[1];
    expect(by).toBeTruthy();
    // the reply block's label (card audit P1: the shell's neutral block, its label over the editor)
    const at = html.indexOf(`id="${by}"`);
    expect(at).toBeGreaterThanOrEqual(0);
    expect(html.slice(at, html.indexOf("</div>", at))).toContain("根据任务进度起草的回复");
  });

  it("identifies the editable draft and draws a token field with hover, focus and vertical resize", () => {
    const html = renderToStaticMarkup(<MessageDraft tasks={draftTasks} item={card()} />);
    const describedBy = html.match(/<textarea[^>]*aria-describedby="([^"]+)"/)?.[1];
    expect(describedBy).toBeTruthy();
    expect(html).toContain(`id="${describedBy}"`);
    expect(html).toContain("可编辑");
    expect(html).toMatch(/<textarea[^>]*rows="2"/);
    const cls = html.match(/<textarea[^>]*class="([^"]+)"/)?.[1] ?? "";
    expect(cls).toContain("bg-field");
    expect(cls).toContain("enabled:hover:not-focus:border-line-strong");
    expect(cls).toContain("focus:border-accent");
    expect(cls).toContain("focus-visible:ring-2");
    expect(cls).toContain("focus-visible:ring-accent");
    expect(cls).toContain("resize-y");
    expect(cls).toContain("max-h-[45vh]");
  });

  it("shows what went out, and no 发送, once the hub says it was sent", () => {
    const html = renderToStaticMarkup(<MessageDraft tasks={draftTasks} item={card({ sent_at: "2026-11-04T10:23:00Z", sent: "确实是 bug，谢谢指出（改过）" })} />);
    expect(html).toContain("已以你的名义回复");
    expect(html).toContain("确实是 bug，谢谢指出（改过）");
    expect(html).not.toContain("<textarea");
    expect(html).not.toContain("可编辑");
    expect(html).not.toContain("发送");
    expect(html).not.toContain("稍后");
  });

  it("writes the send's time by the one time rule, with the exact time for hover and screen readers", () => {
    const at = "2026-11-04T10:23:00Z";
    const html = renderToStaticMarkup(<MessageDraft tasks={draftTasks} item={card({ sent_at: at, sent: "确实是 bug，谢谢指出（改过）" })} />);
    expect(html).toContain("<time");
    expect(html).toContain(at); // the moment itself, for anything reading the markup
    expect(html).toContain(`title="${whenExact(at)}"`); // hover
    expect(html).toContain(`<span class="sr-only">${whenExact(at)}</span>`); // screen readers
    expect(html).toContain(`>${when(at)}<`); // the words on screen: how long ago today, the date before today
  });

  it("keeps a recorded send without showing the draft as the sent text", () => {
    const html = renderToStaticMarkup(<MessageDraft tasks={draftTasks} item={card({ sent_at: "2026-11-04T10:23:00Z" })} />);
    expect(html).toContain("已以你的名义回复");
    expect(html).not.toContain("确实是 bug，谢谢指出");
    expect(html).not.toContain("发送");
  });

  it("offers no 发送 or editor once the thing was handled elsewhere, and says nothing went out (#4797)", () => {
    const html = renderToStaticMarkup(<MessageDraft tasks={draftTasks} item={card({ filed_at: "2026-11-05T09:00:00Z", draft: "确实是 bug，【预计几点前】修好" })} />);
    expect(html).toContain("该事项此前已处理，未发送任何消息");
    expect(html).not.toContain("已以你的名义回复");
    expect(html).not.toContain("<textarea");
    expect(html).not.toContain("可编辑");
    expect(html).not.toContain("<button");
    expect(html).not.toContain("草稿中仍有未填写的");
  });

  it("draws a handled card plainly, not as a draft waiting on you (#5095)", () => {
    const html = renderToStaticMarkup(<MessageDraft tasks={draftTasks} item={card({ filed_at: "2026-11-05T09:00:00Z" })} />);
    expect(html).not.toContain("根据任务进度起草的回复");
    expect(html).not.toContain("bg-accent-tint");
    expect(html).toContain("已处理");
    expect(html).toContain("确实是 bug，谢谢指出");
  });

  it("holds a draft with a blank to fill in", () => {
    const html = renderToStaticMarkup(<MessageDraft tasks={draftTasks} item={card({ draft: "确实是 bug，【预计今晚 / 几点前】修好" })} />);
    expect(html).toContain("草稿中仍有未填写的「【预计今晚 / 几点前】」");
    expect(html).toMatch(/<button[^>]*disabled[^>]*>(?:(?!<\/button>).)*发送/);
  });
});
