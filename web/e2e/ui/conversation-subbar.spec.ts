// The strips between a conversation header and its messages (automatic section notice, way-back strip, pinned outline
// bar) share one full-width hairline row on the header's padding grid. Real layout only: jsdom has neither layout nor
// container queries, so a centered 880px card would pass every class assertion there.
import type { Page } from "@playwright/test";
import { expect, test, type OpenAppOptions } from "./fixtures/mock-hub";

const OWNER = { kind: "hub_public", hub_scope: "mock", manager_id: "mock" };
const MACHINE = "demo";
const MAIN = "main-chat";
const DIRECTION = "direction-trip";
const LEGACY_DIRECTION = "direction-legacy";
const ORDINARY = "ordinary-chat";
const AGENT = "agent-chat";
const INBOX_ITEM = "item-1";
const AT = "2026-11-28T08:00:00Z";

const session = (sid: string, title: string, extra: Record<string, unknown> = {}) => ({
  machine_id: MACHINE, session_id: sid, title, name: title, state: "idle", status: "idle", cwd: "/demo",
  updated_at: AT, manager: "assistant", assistant: true,
  capabilities: { send: true, interrupt: true, approve: true, read: true }, ...extra,
});

const SESSIONS = {
  main: session(MAIN, "Persona"),
  direction: session(DIRECTION, "Trip planning", { origin: "inbox", origin_ref: INBOX_ITEM }),
  legacy: session(LEGACY_DIRECTION, "Garden plan"),
  ordinary: session(ORDINARY, "Release review", { origin: "inbox", origin_ref: INBOX_ITEM }),
  agent: session(AGENT, "Inspect release", {
    assistant: undefined, agent: "claude", state: "working", status: "working",
    origin: "inbox", origin_ref: INBOX_ITEM, capabilities: { send: true, interrupt: true, approve: true },
  }),
};

const ASSISTANT = {
  machine_id: MACHINE, main: MAIN, manager: "assistant",
  leaders: [DIRECTION, LEGACY_DIRECTION],
  conversations: [SESSIONS.main, SESSIONS.direction, SESSIONS.legacy, SESSIONS.ordinary],
  tasks: [], memory: [],
  auto_fresh_segment: {
    enabled: true, idle_minutes: 60, min_compactions: 2, idle_minutes_default: 60, idle_minutes_min: 10,
    idle_minutes_max: 120, min_compactions_default: 2, min_compactions_max: 10,
  },
};

const SEGMENTS = {
  enabled: true, epoch: 25,
  fresh_sessions: [{ ordinal: 25, after_seq: 0, kind: "auto" }],
  last_auto_fresh_segment: 25, last_auto_fresh_segment_after_seq: 0,
};

const OUTLINE_EMPTY = {
  direction_id: DIRECTION, group_by: "day", view: "all", today: "2026-11-28",
  sections: [], counts: { all: 0, unread: 0, read: 0, active_blocked: 0, cleared: 0 },
};

const OUTLINE_ITEMS = {
  direction_id: DIRECTION, group_by: "day", view: "all", today: "2026-11-28",
  sections: [{
    key: "today", label: "Today",
    nodes: [{
      id: "n1", direction_id: DIRECTION, parent_id: "", sort_order: 0, activity_date: "2026-11-28",
      kind: "question", source_kind: "chat", title: "Pick a hotel near the station", summary: "",
      status: "in_progress", source_conversation_id: DIRECTION, source_message_anchor: "", source_todo_id: "",
      revision: 1, read: false, acked_at: null, cleared_at: null, user_added: false, user_locked: false,
      updated_at: null, children: [],
    }],
  }],
  counts: { all: 1, unread: 1, read: 0, active_blocked: 0, cleared: 0 },
};

type InboxLink = "handling" | "chain" | "both";

const INBOX_ITEM_BASE = {
  id: INBOX_ITEM, source: "connector", kind: "dm", account: "account", account_name: "Account",
  title: "Launch planning", preview: "Synthetic preview", count: 1, updated_at: AT, tier: "action", version: "v1",
};

/** The Inbox item linked to `direction`'s persistent conversation through handling, its chain, or both. */
function inboxItem(direction: string, link: InboxLink) {
  return {
    ...INBOX_ITEM_BASE,
    ...(link === "chain" ? {} : { handling: { state: "done", machine_id: MACHINE, session_id: direction } }),
    ...(link === "handling" ? {} : {
      chain: [{ id: "link-1", kind: "session", text: "Handed to the direction",
        link: { type: "session", machine_id: MACHINE, session_id: direction } }],
    }),
  };
}

function placements() {
  const ids = [
    "core/conversation.nav-rail", "core/conversation.relation-bar", "core/conversation.topics-bar",
    "core/conversation.pinned-anchor-bar", "core/conversation.goal-bar", "core/conversation.running-status-bar",
    "core/conversation.queue-strip", "core/conversation.question-outline",
  ];
  const bucket = (scope: string) => ({
    scope, region_id: "core/conversation.chrome",
    entries: ids.map((id) => ({ id, visibility: "pinned", binding: { hosts: ["web"] } })),
  });
  const chosen = [bucket("web:regular"), bucket("web:compact")];
  return {
    layout: { owner: OWNER, revision: "rev-1", baseline: [bucket("global")], overrides: chosen },
    recommendation: { digest: "mock", baseline: [bucket("global")] },
    effective: chosen,
  };
}

const itemsFor = (sid: string) => [
  { id: `${sid}-u1`, seq: 1, role: "user", kind: "text", text: "Plan the weekend trip.", ts: AT },
  { id: `${sid}-a1`, seq: 2, role: "assistant", kind: "text", text: "Here is a plan for the weekend.", ts: AT },
];

interface HubOptions {
  outline?: typeof OUTLINE_EMPTY | typeof OUTLINE_ITEMS;
  direction?: string;
  inboxLink?: InboxLink;
}

function hub({ outline = OUTLINE_EMPTY, direction = DIRECTION, inboxLink = "both" }: HubOptions = {}) {
  const state = { inboxLists: 0 };
  const inboxRow = inboxItem(direction, inboxLink);
  const sessionById = new Map(Object.values(SESSIONS).map((row) => [row.session_id, row]));
  const options: OpenAppOptions = {
    features: ["ui_placements_v1", "assistant_new_segment"],
    hello: { ui_placements_owner: OWNER },
    storage: { "persona.labs.direction_outline": "1" },
    inboxItems: [inboxRow],
    api: ({ path, method }) => {
      if (path === "/assistant") return { body: ASSISTANT };
      if (path === "/managers") return { body: { default: "assistant", managers: [{ id: "assistant", name: "Persona", online: true, builtin: true, default: true, inbox_unread_needs_you: 0, inbox_has_open_handoffs: false }] } };
      if (path === "/sessions") return { body: { sessions: Object.values(SESSIONS) } };
      if (path === "/inbox" && method === "GET") {
        state.inboxLists++;
        return { body: { items: [inboxRow] } };
      }
      if (path === "/navigation/placements") return { body: placements() };
      if (path === "/assistant/overview-outline") return { body: { ...outline, direction_id: direction } };
      if (path.startsWith("/assistant/overview-outline/")) return { body: {} };
      if (path.startsWith("/assistant/conversations/") && path.endsWith("/segments")) return { body: SEGMENTS };
      if (path.startsWith("/assistant/conversations/") && path.endsWith("/feed")) return { body: { items: [], plans: {}, task_cards: [] } };
      if (path.startsWith("/sessions/") && path.endsWith("/items")) {
        const sid = path.split("/")[3] ?? "";
        return { body: { items: itemsFor(sid), has_more: false, history: "h1", from_seq: 1, to_seq: 2 } };
      }
      if (/^\/sessions\/[^/]+\/[^/]+$/.test(path)) {
        const sid = path.split("/")[3] ?? "";
        return { body: { session: sessionById.get(sid) ?? SESSIONS.agent } };
      }
      return undefined;
    },
  };
  return { options, state };
}

type Rect = {
  x: number; y: number; width: number; height: number; right: number; bottom: number;
  paddingLeft: string; paddingRight: string; borderBottomWidth: string; backgroundColor: string; fontSize: string;
};

async function rectOf(page: Page, selector: string): Promise<Rect> {
  return page.locator(selector).first().evaluate((el) => {
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    return {
      x: r.x, y: r.y, width: r.width, height: r.height, right: r.right, bottom: r.bottom,
      paddingLeft: cs.paddingLeft, paddingRight: cs.paddingRight,
      borderBottomWidth: cs.borderBottomWidth, backgroundColor: cs.backgroundColor, fontSize: cs.fontSize,
    };
  });
}

/** Every sub-bar row spans the header's grid, is one 32px hairline row, and stacks with no gap or overlap. */
async function expectUnifiedStack(page: Page, rows: { name: string; selector: string }[]) {
  const header = await rectOf(page, "[data-chat-header]");
  const measured: { name: string; rect: Rect }[] = [];
  for (const row of rows) {
    const rect = await rectOf(page, row.selector);
    measured.push({ name: row.name, rect });
    expect(rect.x, `${row.name} left edge aligns with the header`).toBeCloseTo(header.x, 0);
    expect(rect.width, `${row.name} spans the header width`).toBeCloseTo(header.width, 0);
    expect(rect.right, `${row.name} right edge aligns with the header`).toBeCloseTo(header.right, 0);
    expect(Math.round(rect.height), `${row.name} is one compact row`).toBe(32);
    expect(rect.borderBottomWidth, `${row.name} has the shared hairline`).toBe("1px");
    expect(rect.fontSize, `${row.name} uses the shared 12px text`).toBe("12px");
    expect(rect.backgroundColor, `${row.name} uses the page surface`).toBe(measured[0]!.rect.backgroundColor);
    expect(rect.paddingLeft, `${row.name} shares the header inline padding`).toBe(header.paddingLeft);
    expect(rect.paddingRight, `${row.name} shares the header inline padding`).toBe(header.paddingRight);
  }
  let previousBottom = header.bottom;
  for (const { name, rect } of measured) {
    expect(rect.y, `${name} sits directly under the row above`).toBeCloseTo(previousBottom, 0);
    previousBottom = rect.bottom;
  }
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
  expect(overflow, "no horizontal overflow").toBeLessThanOrEqual(0);
}

const SECTION = '[role="status"]:has-text("Session 25 started automatically")';

async function sectionRow(page: Page) {
  const status = page.locator(SECTION).first();
  await expect(status).toBeVisible();
  return status;
}

test.describe("conversation sub-bars", () => {
  for (const theme of ["light", "dark"] as const) {
    test(`a direction's section notice, way-back strip and closed outline share the header grid (${theme}, desktop)`, async ({ openApp, page }) => {
      const { options } = hub();
      await openApp({ ...options, theme, viewport: { width: 1280, height: 860 }, path: `/persona/${DIRECTION}?machine=${MACHINE}` });
      await sectionRow(page);
      await expect(page.locator("[data-inbox-back]")).toBeVisible();
      await expect(page.locator('[data-pinned-outline="closed"]')).toBeVisible();
      await expectUnifiedStack(page, [
        { name: "section notice", selector: '[role="status"]:has-text("Session 25 started automatically")' },
        { name: "Inbox way back", selector: "[data-inbox-back]" },
        { name: "outline bar", selector: '[data-pinned-outline="closed"]' },
      ]);
      // The back control's glyph starts on the row's padding edge, like the header's leading control.
      const alignment = await page.locator("[data-inbox-back]").evaluate((row) => {
        const rowRect = row.getBoundingClientRect();
        const cs = getComputedStyle(row);
        const button = row.querySelector("button")!;
        const buttonRect = button.getBoundingClientRect();
        return Math.round((buttonRect.x + Number.parseFloat(getComputedStyle(button).paddingLeft))
          - (rowRect.x + Number.parseFloat(cs.paddingLeft)));
      });
      expect(alignment).toBe(0);
    });
  }

  test("the same stack stays aligned on a narrow screen", async ({ openApp, page }) => {
    const { options } = hub();
    await openApp({ ...options, viewport: { width: 390, height: 844 }, path: `/persona/${DIRECTION}?machine=${MACHINE}` });
    await sectionRow(page);
    await expect(page.locator("[data-inbox-back]")).toBeVisible();
    await expect(page.locator('[data-pinned-outline="closed"]')).toBeVisible();
    await expectUnifiedStack(page, [
      { name: "section notice", selector: '[role="status"]:has-text("Session 25 started automatically")' },
      { name: "Inbox way back", selector: "[data-inbox-back]" },
      { name: "outline bar", selector: '[data-pinned-outline="closed"]' },
    ]);
  });

  test("an open outline panel and the rows above it share the header grid", async ({ openApp, page }) => {
    const { options } = hub({ outline: OUTLINE_ITEMS });
    await openApp({ ...options, viewport: { width: 1280, height: 860 }, path: `/persona/${DIRECTION}?machine=${MACHINE}` });
    await sectionRow(page);
    await expect(page.locator('[data-pinned-outline="open"]')).toBeVisible();
    await expect(page.locator('[data-pinned-outline="closed"]')).toHaveCount(0);
    await expectUnifiedStack(page, [
      { name: "section notice", selector: '[role="status"]:has-text("Session 25 started automatically")' },
      { name: "Inbox way back", selector: "[data-inbox-back]" },
    ]);
    const open = await rectOf(page, '[data-pinned-outline="open"]');
    const header = await rectOf(page, "[data-chat-header]");
    expect(open.x).toBeCloseTo(header.x, 0);
    expect(open.width).toBeCloseTo(header.width, 0);
    expect(open.paddingLeft).toBe(header.paddingLeft);
    expect(open.borderBottomWidth).toBe("1px");
    expect(open.height).toBeGreaterThan(32);
  });

  test("the main conversation's closed outline bar sits on the header grid", async ({ openApp, page }) => {
    const { options } = hub();
    await openApp({ ...options, viewport: { width: 1280, height: 860 }, path: `/persona/${MAIN}?machine=${MACHINE}` });
    await expect(page.locator('[data-pinned-outline="closed"]')).toBeVisible();
    await expect(page.locator('[role="status"]').filter({ hasText: "Session 25 started automatically" })).toHaveCount(0);
    await expectUnifiedStack(page, [{ name: "outline bar", selector: '[data-pinned-outline="closed"]' }]);
  });

  test("an Agent page's Inbox way back is a full-width hairline row, not a centered card", async ({ openApp, page }) => {
    const { options } = hub();
    await openApp({ ...options, viewport: { width: 1280, height: 860 }, path: `/s/${MACHINE}/${AGENT}` });
    await expect(page.locator("[data-inbox-back]")).toBeVisible();
    await expectUnifiedStack(page, [{ name: "Inbox way back", selector: "[data-inbox-back]" }]);
    const box = await page.locator("[data-inbox-back]").evaluate((el) => {
      const cs = getComputedStyle(el);
      return { maxWidth: cs.maxWidth, marginLeft: cs.marginLeft, marginRight: cs.marginRight };
    });
    expect(box.maxWidth).toBe("none");
    expect(box.marginLeft).toBe("0px");
    expect(box.marginRight).toBe("0px");
  });

  test("an Agent page's hand-off way back uses the same row", async ({ openApp, page }) => {
    const { options } = hub();
    await openApp({ ...options, viewport: { width: 1280, height: 860 }, path: `/s/${MACHINE}/${AGENT}` });
    await page.evaluate(() => history.replaceState({ ...(history.state || {}), handoff: { path: "/persona" } }, ""));
    await page.reload();
    await expect(page.locator("[data-handoff-back]")).toBeVisible();
    await expectUnifiedStack(page, [{ name: "hand-off way back", selector: "[data-handoff-back]" }]);
  });

  for (const link of ["handling", "chain"] as const) {
    test(`a direction linked to an Inbox item only through its ${link} shows no way back and reads no list`, async ({ openApp, page }) => {
      const { options, state } = hub({ direction: LEGACY_DIRECTION, inboxLink: link });
      await openApp({ ...options, viewport: { width: 1280, height: 860 }, path: `/persona/${LEGACY_DIRECTION}?machine=${MACHINE}` });
      await sectionRow(page);
      await expect(page.locator('[data-pinned-outline="closed"]')).toBeVisible();
      await expect(page.locator("[data-inbox-back]")).toHaveCount(0);
      await page.waitForTimeout(600);
      expect(state.inboxLists).toBe(0);

      // Load the Inbox so its linked item is in memory, then return to the direction without a reload.
      await page.evaluate(() => { history.pushState(null, "", "/inbox"); dispatchEvent(new PopStateEvent("popstate")); });
      await expect(page.getByText(INBOX_ITEM_BASE.title).first()).toBeVisible();
      state.inboxLists = 0;
      await page.evaluate((to) => { history.pushState(null, "", to); dispatchEvent(new PopStateEvent("popstate")); },
        `/persona/${LEGACY_DIRECTION}?machine=${MACHINE}`);
      await sectionRow(page);
      await expect(page.locator('[data-pinned-outline="closed"]')).toBeVisible();
      await expect(page.locator("[data-inbox-back]")).toHaveCount(0);
      await page.waitForTimeout(600);
      expect(state.inboxLists).toBe(0);
    });
  }
});
