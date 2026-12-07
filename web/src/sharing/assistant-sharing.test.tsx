// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../i18n";
import { setToken } from "../lib/api";
import type { Session } from "../lib/types";
import { SharesClient } from "./client";
import { SharingModel } from "./model";
import SharingDialog, { sharingError } from "./SharingDialog";
import type { Catalog, ShareMetadata } from "./types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const response = (data: unknown, status = 200) =>
  new Response(JSON.stringify(data), { status, headers: { "Content-Type": "application/json" } });
const futureISO = () => new Date(Date.now() + 600_000).toISOString();

const assistantCatalog = (patch: Partial<Catalog> = {}): Catalog => ({
  can_share: true,
  reason: null,
  can_include_future: true,
  snapshot_id: "asst-snap-1",
  snapshot_version: "asst-ver-1",
  expires_at: futureISO(),
  complete: true,
  total_messages: 2,
  omitted_messages: 4,
  omissions: [
    "context_snapshot",
    "forwarded_content",
    "relayed_turn",
    "tool_output",
    "unattended_turn",
    "compaction_summary",
    "card_or_approval",
    "delegation_brief",
    "incomplete_or_unclosed",
    "unfinished_turn",
  ],
  omission_counts: {
    context_snapshot: 1,
    forwarded_content: 1,
    relayed_turn: 1,
    tool_output: 2,
    unattended_turn: 1,
    compaction_summary: 1,
    card_or_approval: 1,
    delegation_brief: 1,
    incomplete_or_unclosed: 1,
    unfinished_turn: 1,
  },
  automated_summary_warning: false,
  messages: [
    { message_id: "m1", role: "user", text: "Owner typed synthetic question", selectable: true },
    { message_id: "m2", role: "assistant", text: "Synthetic final assistant reply", selectable: true },
  ],
  next_cursor: null,
  ...patch,
});

const assistantShare = (patch: Partial<ShareMetadata> = {}): ShareMetadata => ({
  share_id: "asst-share-1",
  revision: 1,
  content_version: 1,
  selection: { mode: "all", count: 2 },
  include_future: false,
  show_tools: false,
  created_at: new Date().toISOString(),
  updated_at: new Date().toISOString(),
  expires_at: futureISO(),
  status: "active",
  publication_status: "frozen",
  pause_reason: null,
  ...patch,
});

async function flush() {
  for (let i = 0; i < 10; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

beforeEach(() => setToken("synthetic-credential-assistant"));
afterEach(async () => {
  vi.unstubAllGlobals();
  setToken("");
  await initI18n("zh-Hans");
});

describe("assistant conversation sharing client and model", () => {
  it("routes assistant sharing to dedicated /api/v1/assistant-shares endpoints and keeps show_tools forced false", async () => {
    const calls: { url: string; method: string; body?: Record<string, unknown> }[] = [];
    const fetchMock = vi.fn<typeof globalThis.fetch>(async (url, init) => {
      const path = String(url);
      const method = init?.method ?? "GET";
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      calls.push({ url: path, method, body });
      if (path.includes("/share-catalog")) return response(assistantCatalog());
      if (path.includes("/share-preview")) {
        return response({
          preview_id: "asst-pv-1",
          can_create: true,
          reason: null,
          policy_version: 1,
          expires_at: futureISO(),
          selected_count: 2,
          omitted_count: 4,
          omissions: ["tool_output", "delegation_brief"],
          omission_counts: { tool_output: 3, delegation_brief: 1 },
          automated_summary_warning: false,
          messages: [
            { message_id: "p1", role: "user", text: "Owner typed synthetic question" },
            { message_id: "p2", role: "assistant", text: "Synthetic final assistant reply" },
          ],
          next_cursor: null,
        });
      }
      if (method === "POST") {
        return response({ share: assistantShare(), public_url: `https://share.example.test/share/${"B".repeat(64)}` }, 201);
      }
      if (path.includes("/messages")) {
        return response({ revision: 1, content_version: 1, messages: [], next_cursor: null });
      }
      if (method === "DELETE") {
        return response({ share_id: "asst-share-1", revision: 2, status: "revoked" });
      }
      if (path.endsWith("/asst-share-1")) {
        return response({ share: assistantShare(), can_widen: true, reason: null });
      }
      return response({ shares: [assistantShare()] });
    });
    vi.stubGlobal("fetch", fetchMock);

    const client = new SharesClient("assistant-synthetic", "hub", "conv-1", () => true, "assistant");
    const model = new SharingModel(client, () => {});
    await model.list();
    await model.beginCreate();
    // Attempting to flip showTools in assistant mode must stay false.
    model.change({ showTools: true });
    expect(model.state.showTools).toBe(false);
    await model.preview();
    model.acknowledge(true);
    await model.save();
    expect(model.state.stage).toBe("created");

    await model.edit("asst-share-1");
    await model.revoke();
    expect(model.state.target?.status).toBe("revoked");

    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual([
      "GET /api/v1/assistant-shares?machine=hub&session_id=conv-1",
      "GET /api/v1/assistant-shares/conversations/hub/conv-1/share-catalog?limit=100",
      "POST /api/v1/assistant-shares/conversations/hub/conv-1/share-preview",
      "POST /api/v1/assistant-shares",
      "GET /api/v1/assistant-shares/asst-share-1",
      "GET /api/v1/assistant-shares/asst-share-1/messages?limit=100",
      "DELETE /api/v1/assistant-shares/asst-share-1",
    ]);
    // Verify no agent-shares or /sessions/ route was called and show_tools stayed false.
    expect(calls.some((c) => c.url.includes("/agent-shares") || c.url.includes("/sessions/"))).toBe(false);
    expect(calls[2].body?.show_tools).toBe(false);
    expect(calls[3].body?.show_tools).toBe(false);
    model.dispose();
  });

  it("refuses link creation when preview returns can_create: false (empty_after_filter)", async () => {
    const fetchMock = vi.fn<typeof globalThis.fetch>(async (url) => {
      if (String(url).includes("/share-catalog")) return response(assistantCatalog());
      if (String(url).includes("/share-preview")) {
        return response({
          preview_id: "",
          can_create: false,
          reason: "empty_after_filter",
          policy_version: 1,
          expires_at: futureISO(),
          selected_count: 0,
          omitted_count: 3,
          omissions: ["forwarded_content", "relayed_turn"],
          omission_counts: { forwarded_content: 2, relayed_turn: 1 },
          messages: [],
          next_cursor: null,
        });
      }
      return response({ shares: [] });
    });
    vi.stubGlobal("fetch", fetchMock);
    const client = new SharesClient("assistant-synthetic", "hub", "inbox-1", () => true, "assistant");
    const model = new SharingModel(client, () => {});
    await model.beginCreate();
    await model.preview();
    expect(model.previewValid()).toBe(false);
    model.acknowledge(true);
    expect(model.canSave()).toBe(false);
    model.dispose();
  });
});

describe("assistant SharingDialog UI and localization (en, zh-Hans, ja)", () => {
  it.each([
    {
      lang: "en",
      newBtn: "New link",
      previewBtn: "Preview",
      toolsLabel: "Include work details",
      omissionTool: "Tool calls, results, and intermediate work",
      omissionBrief: "Internal delegation brief",
      omissionRelayed: "Relayed messages and their replies",
      autoWarn: /automated scheduled summary/i,
      emptyHeading: /Nothing left to share/i,
      unboundGuide: /Sharing owners › Assistants/,
      unboundAdmin: /administrator/i,
      refreshBtn: "Refresh",
      lifetimeLabel: "Link lifetime",
      healthRefusal: "This kind of conversation can't be shared",
      clearedPause: /\/clear/,
      archivedPause: /archived/i,
    },
    {
      lang: "zh-Hans",
      newBtn: "新建链接",
      previewBtn: "预览",
      toolsLabel: "包含执行过程",
      omissionTool: "工具调用、结果与中间过程",
      omissionBrief: "派生对话开头的内部派活指令",
      omissionRelayed: "中继消息及其回复",
      autoWarn: /定时汇报|自动生成/,
      emptyHeading: /没有可公开的内容/,
      unboundGuide: /分享所有者 › 助手归属/,
      unboundAdmin: /管理员/,
      refreshBtn: "刷新",
      lifetimeLabel: "链接有效期",
      healthRefusal: "这类会话不支持分享",
      clearedPause: /\/clear/,
      archivedPause: /归档/,
    },
    {
      lang: "ja",
      newBtn: "新しいリンク",
      previewBtn: "プレビュー",
      toolsLabel: "作業の詳細を含める",
      omissionTool: "ツール呼び出し・結果・途中経過",
      omissionBrief: "派生会話冒頭の内部委任指示",
      omissionRelayed: "中継されたメッセージとその返信",
      autoWarn: /定期レポート|自動生成/,
      emptyHeading: /公開できる内容がありません/,
      unboundGuide: /共有所有者 › アシスタントの帰属/,
      unboundAdmin: /管理者/,
      refreshBtn: "更新",
      lifetimeLabel: "有効期間",
      healthRefusal: "この種類の会話は共有できません",
      clearedPause: /\/clear/,
      archivedPause: /アーカイブ/,
    },
  ])(
    "hides tools toggle, shows hidden breakdown, automated summary warning, empty_after_filter, manager_owner_unbound, health refusal, and pause reasons in $lang",
    async ({
      lang,
      newBtn,
      previewBtn,
      toolsLabel,
      omissionTool,
      omissionBrief,
      omissionRelayed,
      autoWarn,
      emptyHeading,
      unboundGuide,
      unboundAdmin,
      refreshBtn,
      lifetimeLabel,
      healthRefusal,
      clearedPause,
      archivedPause,
    }) => {
      await initI18n(lang);
      expect(sharingError("source_unsupported")).toContain(healthRefusal);
      expect(sharingError("manager_owner_unbound")).toMatch(unboundGuide);

      const sess = {
        machine_id: "hub",
        session_id: "asst-conv-1",
        manager: "assistant-synthetic",
        assistant: true,
      } as Session;

      // 1. Standalone scheduled-task conversation: hides tools toggle, lists hidden categories + counts in catalog and preview, shows automated summary warning.
      vi.stubGlobal(
        "fetch",
        vi.fn<typeof globalThis.fetch>(async (url) => {
          const s = String(url);
          if (s.includes("/share-catalog")) {
            return response(assistantCatalog({ automated_summary_warning: true }));
          }
          if (s.includes("/share-preview")) {
            return response({
              preview_id: "pv-scheduled",
              can_create: true,
              reason: null,
              policy_version: 1,
              expires_at: futureISO(),
              selected_count: 2,
              omitted_count: 11,
              omissions: ["tool_output", "delegation_brief", "relayed_turn"],
              omission_counts: { tool_output: 2, delegation_brief: 1, relayed_turn: 1 },
              automated_summary_warning: true,
              messages: [
                { message_id: "m1", role: "assistant", text: "Synthetic morning summary report" },
              ],
              next_cursor: null,
            });
          }
          return response({ shares: [assistantShare()] });
        }),
      );
      const host1 = document.createElement("div");
      document.body.append(host1);
      const root1 = createRoot(host1);
      try {
        await act(async () => root1.render(createElement(SharingDialog, { session: sess, targetKind: "assistant", onClose: () => {} })));
        await flush();
        // Existing share row omits tools_on/tools_off in assistant mode.
        expect(document.body.textContent).not.toContain(toolsLabel);
        const btn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === newBtn)!;
        await act(async () => btn.click());
        await flush();
        expect(document.body.textContent).not.toContain(toolsLabel);
        expect(document.body.textContent).toContain(omissionTool);
        expect(document.body.textContent).toContain(omissionBrief);
        expect(document.body.textContent).toContain(omissionRelayed);
        expect(document.querySelector("[data-sharing-automated-warning]")?.textContent).toMatch(autoWarn);

        const pvBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === previewBtn)!;
        await act(async () => pvBtn.click());
        await flush();
        const pvWarnings = document.querySelectorAll("[data-sharing-automated-warning]");
        expect(pvWarnings.length).toBeGreaterThanOrEqual(2);
        const omissionSections = document.querySelectorAll("[data-sharing-omissions]");
        expect(omissionSections.length).toBeGreaterThanOrEqual(2);
        expect(omissionSections[omissionSections.length - 1].textContent).toContain(omissionTool);
        expect(omissionSections[omissionSections.length - 1].textContent).toContain("2");
      } finally {
        await act(async () => root1.unmount());
        host1.remove();
      }

      // 2. empty_after_filter (e.g. inbox with only forwarded/relayed messages): explains what was hidden and refuses creation.
      vi.stubGlobal(
        "fetch",
        vi.fn<typeof globalThis.fetch>(async (url) => {
          if (String(url).includes("/share-catalog")) {
            return response({
              can_share: false,
              reason: "empty_after_filter",
              can_include_future: false,
              snapshot_id: "empty-snap",
              snapshot_version: "empty-ver",
              expires_at: futureISO(),
              complete: true,
              total_messages: 0,
              omitted_messages: 3,
              omissions: ["forwarded_content", "relayed_turn"],
              omission_counts: { forwarded_content: 2, relayed_turn: 1 },
              automated_summary_warning: false,
              messages: [],
              next_cursor: null,
            });
          }
          return response({ shares: [] });
        }),
      );
      const host2 = document.createElement("div");
      document.body.append(host2);
      const root2 = createRoot(host2);
      try {
        await act(async () => root2.render(createElement(SharingDialog, { session: sess, targetKind: "assistant", onClose: () => {} })));
        await flush();
        const btn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === newBtn)!;
        await act(async () => btn.click());
        await flush();
        const emptyBox = document.querySelector("[data-sharing-empty-after-filter]");
        expect(emptyBox).toBeTruthy();
        expect(emptyBox?.textContent).toMatch(emptyHeading);
        expect(emptyBox?.textContent).toContain(omissionRelayed);
      } finally {
        await act(async () => root2.unmount());
        host2.remove();
      }

      // 3. manager_owner_unbound guidance box via share-catalog can_share:false (with Refresh button and hidden policy controls)
      //    and via 409 error response.
      let catalogCalls = 0;
      vi.stubGlobal(
        "fetch",
        vi.fn<typeof globalThis.fetch>(async (url) => {
          if (String(url).includes("/share-catalog")) {
            catalogCalls++;
            return response({ can_share: false, reason: "manager_owner_unbound", can_include_future: false, messages: [] });
          }
          return response({ shares: [] });
        }),
      );
      const host3 = document.createElement("div");
      document.body.append(host3);
      const root3 = createRoot(host3);
      try {
        await act(async () => root3.render(createElement(SharingDialog, { session: sess, targetKind: "assistant", onClose: () => {} })));
        await flush();
        const btn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === newBtn)!;
        await act(async () => btn.click());
        await flush();
        const guide = document.querySelector('[data-sharing-guidance="manager_owner_unbound"]');
        expect(guide).toBeTruthy();
        expect(guide?.textContent).toMatch(unboundGuide);
        expect(guide?.textContent).toMatch(unboundAdmin);
        // Unusable policy controls and Preview button are hidden while blocked.
        expect(document.body.textContent).not.toContain(lifetimeLabel);
        expect([...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === previewBtn)).toBeUndefined();
        // Refresh button inside guidance re-fetches share-catalog.
        const refreshInGuide = [...(guide?.querySelectorAll<HTMLButtonElement>("button") ?? [])].find((b) => b.textContent?.trim() === refreshBtn);
        expect(refreshInGuide).toBeTruthy();
        await act(async () => refreshInGuide!.click());
        await flush();
        expect(catalogCalls).toBe(2);
      } finally {
        await act(async () => root3.unmount());
        host3.remove();
      }

      // 3b. manager_owner_unbound 409 error response renders guidance alert with exact Hub Admin path.
      vi.stubGlobal(
        "fetch",
        vi.fn<typeof globalThis.fetch>(async (url) => {
          if (String(url).includes("/share-catalog")) {
            return response({ code: "manager_owner_unbound", error: "manager unbound" }, 409);
          }
          return response({ shares: [] });
        }),
      );
      const host3b = document.createElement("div");
      document.body.append(host3b);
      const root3b = createRoot(host3b);
      try {
        await act(async () => root3b.render(createElement(SharingDialog, { session: sess, targetKind: "assistant", onClose: () => {} })));
        await flush();
        const btn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === newBtn)!;
        await act(async () => btn.click());
        await flush();
        const alertGuide = document.querySelector('[role="alert"] [data-sharing-guidance="manager_owner_unbound"]');
        expect(alertGuide).toBeTruthy();
        expect(alertGuide?.textContent).toMatch(unboundGuide);
        expect(alertGuide?.textContent).toMatch(unboundAdmin);
      } finally {
        await act(async () => root3b.unmount());
        host3b.remove();
      }

      // 4. Paused share displays specific reason for conversation_cleared and conversation_archived.
      for (const [pauseReason, pattern] of [
        ["conversation_cleared", clearedPause],
        ["conversation_archived", archivedPause],
      ] as const) {
        const paused = assistantShare({ publication_status: "paused", pause_reason: pauseReason });
        vi.stubGlobal(
          "fetch",
          vi.fn<typeof globalThis.fetch>(async (url) => {
            const s = String(url);
            if (s.includes("/messages")) return response({ revision: 1, content_version: 1, messages: [], next_cursor: null });
            if (s.includes("/asst-share-1")) return response({ share: paused, can_widen: true, reason: null });
            return response({ shares: [paused] });
          }),
        );
        const host4 = document.createElement("div");
        document.body.append(host4);
        const root4 = createRoot(host4);
        try {
          await act(async () => root4.render(createElement(SharingDialog, { session: sess, targetKind: "assistant", onClose: () => {} })));
          await flush();
          const editBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
            ["Edit", "编辑", "編集"].includes(b.textContent?.trim() ?? ""),
          )!;
          await act(async () => editBtn.click());
          await flush();
          expect(document.body.textContent).toMatch(pattern);
        } finally {
          await act(async () => root4.unmount());
          host4.remove();
        }
      }
    },
  );
});
