// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../i18n";
import { setToken } from "../lib/api";
import type { Session } from "../lib/types";
import { SharesClient } from "./client";
import { SharingModel } from "./model";
import SharingDialog, { displayTime, isoTime, localTime, selectedCount, sharingError } from "./SharingDialog";
import type { Catalog, ShareMetadata } from "./types";
const response = (data: unknown, status = 200) => new Response(JSON.stringify(data), { status, headers: { "Content-Type": "application/json" } });
const now = () => new Date(Date.now() + 600000).toISOString();
const catalog: Catalog = { can_share: true, reason: null, can_include_future: true, snapshot_id: "snapshot-1", snapshot_version: "version-1", expires_at: now(), complete: true, total_messages: 101, omitted_messages: 1, omissions: ["source_unsupported"], messages: [{ message_id: "catalog-1", role: "user", text: "Synthetic first input", selectable: true }], next_cursor: "catalog-next" };
const share = (patch: Partial<ShareMetadata> = {}): ShareMetadata => ({ share_id: "share-1", revision: 1, content_version: 1, selection: { mode: "all", count: 101 }, include_future: false, show_tools: false, created_at: new Date().toISOString(), updated_at: new Date().toISOString(), expires_at: now(), status: "active", publication_status: "frozen", pause_reason: null, ...patch });
function setup(fetch: typeof globalThis.fetch) { vi.stubGlobal("fetch", fetch); const client = new SharesClient("assistant-synthetic", "computer-synthetic", "session-synthetic", () => true); return new SharingModel(client, () => {}); }
beforeEach(() => setToken("synthetic-credential-a"));
afterEach(() => { vi.unstubAllGlobals(); setToken(""); });
describe("sharing uses the frozen HTTP contract", () => {
  it("pins explicit authority, never retries creation, and fences credential A/B/A", async () => {
    let finish!: (res: Response) => void; let current = true;
    const fetch = vi.fn<typeof globalThis.fetch>(() => new Promise((resolve) => { finish = resolve; })); vi.stubGlobal("fetch", fetch);
    const client = new SharesClient("assistant-synthetic", "computer-synthetic", "session-synthetic", () => current);
    const list = client.list(); const init = fetch.mock.calls[0][1]!;
    expect(init).toMatchObject({ credentials: "omit", cache: "no-store", redirect: "error" });
    expect(init.headers).toMatchObject({ Authorization: "Bearer synthetic-credential-a", "X-Persona-Manager": "assistant-synthetic" });
    setToken("synthetic-credential-b"); setToken("synthetic-credential-a"); finish(response({ shares: [] })); await expect(list).rejects.toMatchObject({ code: "scope_changed" });
    current = false; await expect(client.list()).rejects.toMatchObject({ code: "scope_changed" }); expect(fetch).toHaveBeenCalledTimes(1); client.dispose();
  });
  it("uses the existing CSPRNG UUID fallback when an HTTP app has no crypto.randomUUID", async () => {
    const real = crypto; vi.stubGlobal("crypto", { getRandomValues: (a: Uint8Array) => real.getRandomValues(a) });
    const fetch = vi.fn<typeof globalThis.fetch>(async () => response({ share: share(), public_url: `https://share.example.test/share/${"A".repeat(64)}` })); vi.stubGlobal("fetch", fetch);
    const client = new SharesClient("assistant-synthetic", "computer-synthetic", "session-synthetic", () => true);
    await client.create({ snapshot_id: "snapshot-1", snapshot_version: "version-1", selection: { mode: "all" }, include_future: false, show_tools: false, expires_in_days: 3 }, { sensitive_content: true, policy_version: 1, preview_id: "preview" });
    expect(JSON.parse(String(fetch.mock.calls[0][1]?.body)).client_request_id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/); client.dispose();
  });
  it("all means the complete server catalog, not the loaded tail; exact preview acknowledgement binds create", async () => {
    const calls: { path: string; body: Record<string, unknown> }[] = [];
    const fetch = vi.fn<typeof globalThis.fetch>(async (url, init) => {
      const path = String(url); const body = init?.body ? JSON.parse(String(init.body)) : {}; calls.push({ path, body });
      if (path.includes("share-catalog")) return response(catalog);
      if (path.includes("share-preview")) return response({ preview_id: "preview-1", policy_version: 1, expires_at: now(), selected_count: 101, omitted_count: 1, messages: [], next_cursor: null });
      return response({ share: share(), public_url: `https://share.example.test/share/${"A".repeat(64)}` });
    }); const model = setup(fetch);
    await model.beginCreate(); expect(model.state).toMatchObject({ days: 3, includeFuture: false, showTools: false });
    expect(model.state.catalog?.messages).toHaveLength(1); await model.preview(); model.acknowledge(true); await model.save();
    expect(calls.at(-1)?.body).toMatchObject({ machine: "computer-synthetic", session_id: "session-synthetic", selection: { mode: "all" }, expires_in_days: 3, include_future: false, show_tools: false, acknowledgement: { sensitive_content: true, preview_id: "preview-1", policy_version: 1 } });
    expect(model.state.stage).toBe("created"); await model.list(); expect(model.state.publicURL).toBeNull(); model.dispose();
  });
  it("pagination retains snapshot identity and policy changes invalidate consent, including away/back", async () => {
    const fetch = vi.fn<typeof globalThis.fetch>(async (url) => String(url).includes("cursor=") ? response({ ...catalog, messages: [{ message_id: "catalog-older", role: "assistant", text: "Synthetic older result", selectable: true }], next_cursor: null }) : String(url).includes("share-catalog") ? response(catalog) : response({ preview_id: "preview-1", policy_version: 1, expires_at: now(), selected_count: 101, omitted_count: 0, messages: [], next_cursor: null }));
    const model = setup(fetch); await model.beginCreate(); await model.moreCatalog(); expect(model.state.catalog?.messages).toHaveLength(2);
    expect(String(fetch.mock.calls[1][0])).toContain("snapshot_id=snapshot-1");
    model.change({ selection: { mode: "from", from_message_id: "catalog-older" } }); await model.preview(); model.acknowledge(true); expect(model.canSave()).toBe(true);
    model.change({ days: 7 }); model.change({ days: 3 }); expect(model.canSave()).toBe(false); expect(model.state.preview).toBeNull(); model.dispose();
  });
  it("requires complete preview pagination and recovers a lost creation without replay", async () => {
    let pages = 0; const expiry = now(); const fetch = vi.fn<typeof globalThis.fetch>(async (url, init) => {
      if (String(url).includes("share-catalog")) return response(catalog);
      if (String(url).includes("share-preview")) return response({ preview_id: "preview-1", policy_version: 1, expires_at: expiry, selected_count: 101, omitted_count: 0, messages: [], next_cursor: pages++ === 0 ? "preview-next" : null });
      if (init?.method === "POST") throw new TypeError("synthetic connection interruption");
      return response({ shares: [share()] });
    }); const model = setup(fetch); await model.beginCreate(); await model.preview(); model.acknowledge(true); expect(model.canSave()).toBe(false); await model.morePreview(); model.acknowledge(true);
    const saving = model.save(); void model.save(); await saving; expect(model.state.error).toBe("lost"); expect(fetch.mock.calls.filter(([, init]) => init?.method === "POST" && !String(init.body).includes("operation"))).toHaveLength(1);
    await model.list(); expect(model.state.shares).toHaveLength(1); expect(model.state.publicURL).toBeNull(); model.dispose();
  });
  it("narrows sealed selections and revokes offline without catalog or preview; revision conflicts cannot revive", async () => {
    let revision = 1;
    const fetch = vi.fn<typeof globalThis.fetch>(async (url, init) => {
      if (String(url).includes("/messages")) return response({ revision, content_version: revision, messages: [{ message_id: "editor-1", role: "user", text: "Synthetic sealed input" }], next_cursor: null });
      if (init?.method === "PATCH") { const body = JSON.parse(String(init.body)); expect(body).toEqual({ expected_revision: 1, remove_message_ids: ["editor-1"] }); revision++; return response({ share: share({ revision, content_version: revision }) }); }
      if (init?.method === "DELETE") return response({ share_id: "share-1", revision: ++revision, status: "revoked" });
      return response({ share: share(), can_widen: false, reason: "authority_unavailable" });
    }); const model = setup(fetch); await model.edit("share-1"); model.change({ removed: ["editor-1"] }); expect(model.canSave()).toBe(true); await model.save(); await model.revoke(); expect(model.policy()).toBeNull(); expect(model.state.target?.status).toBe("revoked");
    expect(fetch.mock.calls.some(([url]) => /share-catalog|share-preview/.test(String(url)))).toBe(false); model.dispose();
  });
  it("expiry extension/tools/future/replacement all require a new exact policy preview", async () => {
    const fetch = vi.fn<typeof globalThis.fetch>(async (url) => String(url).includes("/messages") ? response({ revision: 1, content_version: 1, messages: [], next_cursor: null }) : String(url).includes("share-preview") ? response({ preview_id: "update-preview", policy_version: 1, expires_at: now(), selected_count: 1, omitted_count: 0, messages: [], next_cursor: null }) : response({ share: share(), can_widen: true, reason: null }));
    const model = setup(fetch); await model.edit("share-1"); model.change({ showTools: true, includeFuture: true, expiresAt: new Date(Date.now() + 86400000).toISOString() });
    expect(model.canSave()).toBe(false); await model.preview(); expect(JSON.parse(String(fetch.mock.calls.at(-1)?.[1]?.body))).toMatchObject({ operation: "update", share_id: "share-1", expected_revision: 1, expected_content_version: 1, include_future: true, show_tools: true });
    model.acknowledge(true); expect(model.canSave()).toBe(true); model.change({ expiresAt: new Date(Date.now() + 31 * 86400000).toISOString() }); expect(model.policy()).toBeNull(); model.dispose();
  });
  it("accepts an independent HTTP origin only after a separately bound transport acknowledgement", async () => {
    const fetch = vi.fn<typeof globalThis.fetch>(async (url) => {
      if (String(url).includes("share-catalog")) return response(catalog);
      if (String(url).includes("share-preview")) return response({ preview_id: "http-preview", policy_version: 1, expires_at: now(), selected_count: 1, omitted_count: 0, messages: [], next_cursor: null, requires_insecure_transport_ack: true });
      return response({ share: share(), public_url: `http://localhost:10306/share/${"A".repeat(64)}` });
    });
    const model = setup(fetch); await model.beginCreate(); await model.preview(); model.acknowledge(true);
    expect(model.canSave()).toBe(false); model.acknowledgeTransport(true); expect(model.canSave()).toBe(true);
    model.change({ days: 7 }); expect(model.state.transportAcknowledged).toBe(false);
    await model.preview(); model.acknowledge(true); model.acknowledgeTransport(true); await model.save();
    expect(JSON.parse(String(fetch.mock.calls.at(-1)?.[1]?.body)).acknowledgement).toEqual({ sensitive_content: true, policy_version: 1, preview_id: "http-preview", insecure_transport: true });
    expect(model.state.stage).toBe("created"); model.dispose();
  });
  it.each(["http://localhost:10306", "https://share.example.test"])("rejects an unacknowledged HTTP or same-origin capability response: %s", async (origin) => {
    const url = origin.startsWith("https") ? location.origin : origin;
    const model = setup(vi.fn<typeof globalThis.fetch>(async (path) => String(path).includes("share-catalog") ? response(catalog) : String(path).includes("share-preview") ? response({ preview_id: "preview", policy_version: 1, expires_at: now(), selected_count: 1, omitted_count: 0, messages: [], next_cursor: null }) : response({ share: share(), public_url: `${url}/share/${"A".repeat(64)}` })));
    await model.beginCreate(); await model.preview(); model.acknowledge(true); await model.save(); expect(model.state.publicURL).toBeNull(); expect(model.state.error).toBe("lost"); model.dispose();
  });
  it("denied catalogs never permit preview/create", async () => {
    const model = setup(vi.fn<typeof globalThis.fetch>(async () => response({ can_share: false, reason: "ownership_unbound", can_include_future: false, messages: [] })));
    await model.beginCreate(); expect(model.policy()).toBeNull(); await model.preview(); expect(model.state.preview).toBeNull(); model.dispose();
  });
  it("sends exactly one selection shape: individual IDs, from a message, or all", async () => {
    const bodies: Record<string, unknown>[] = [];
    const fetch = vi.fn<typeof globalThis.fetch>(async (url, init) => {
      if (init?.body) bodies.push(JSON.parse(String(init.body)));
      if (String(url).includes("share-catalog")) return response({ ...catalog, next_cursor: null, messages: [...catalog.messages, { message_id: "catalog-2", role: "assistant", text: "Synthetic answer", selectable: true }] });
      return response({ preview_id: "preview-i", policy_version: 1, expires_at: now(), selected_count: 1, omitted_count: 0, messages: [], next_cursor: null });
    }); const model = setup(fetch); await model.beginCreate();
    model.change({ selection: { mode: "individual", message_ids: [] } }); expect(model.policy()).toBeNull();
    model.change({ selection: { mode: "individual", message_ids: ["catalog-2"] } }); await model.preview();
    expect(bodies.at(-1)).toEqual({ operation: "create", snapshot_id: "snapshot-1", snapshot_version: "version-1", selection: { mode: "individual", message_ids: ["catalog-2"] }, include_future: false, show_tools: false, expires_in_days: 3 });
    model.change({ selection: { mode: "from", from_message_id: "" } }); expect(model.policy()).toBeNull(); model.dispose();
    const c = { total_messages: 101, messages: [{ message_id: "a" }, { message_id: "b" }] };
    expect([selectedCount(c, { mode: "all" }), selectedCount(c, { mode: "from", from_message_id: "b" }), selectedCount(c, { mode: "individual", message_ids: ["a", "b"] }), selectedCount(c, { mode: "from", from_message_id: "" })]).toEqual([101, 100, 2, null]);
  });
  it("discards a late catalog after the dialog's scope changes", async () => {
    let finish!: (res: Response) => void; let current = true;
    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(() => new Promise((resolve) => { finish = resolve; })));
    const model = new SharingModel(new SharesClient("assistant-synthetic", "computer-synthetic", "session-synthetic", () => current), () => {});
    const opening = model.beginCreate(); current = false; finish(response(catalog)); await opening;
    expect(model.state.catalog).toBeNull(); expect(model.state.error).toBe("scope_changed"); model.dispose();
  });

  it("renders edit expiry safely on malformed created_at/expires_at and rejects out-of-range or rollover datetime-local values", async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    // Direct helper coverage for year boundaries (incl. 9999 crossing into 10000 in UTC+ zones) and calendar rollover.
    expect(displayTime("not-a-date")).toBe("—");
    expect(isoTime("2026-02-30T10:00")).toBe("");
    expect(isoTime("275761-01-01T00:00")).toBe("");
    expect(isoTime("2026-12-05T10:30")).toBe(new Date("2026-12-05T10:30").toISOString());
    expect(localTime("+010000-01-02T00:00:00.000Z")).toBe("");
    expect(localTime("-000001-01-01T00:00:00.000Z")).toBe("");

    const validFuture = new Date(Date.now() + 86400000).toISOString();
    const badShare = share({ share_id: "share-bad", created_at: "not-a-date", expires_at: "also-bad" });
    const goodShare = share({ share_id: "share-good", expires_at: validFuture });
    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (url) => {
      const s = String(url);
      if (s.includes("/messages")) return response({ revision: 1, content_version: 1, messages: [], next_cursor: null });
      if (s.includes("share-bad")) return response({ share: badShare, can_widen: true, reason: null });
      if (s.includes("share-good")) return response({ share: goodShare, can_widen: true, reason: null });
      return response({ shares: [badShare, goodShare] });
    }));
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const sess = { machine_id: "computer-synthetic", session_id: "session-synthetic", manager: "assistant-synthetic" } as Session;
    try {
      await act(async () => root.render(createElement(SharingDialog, { session: sess, onClose: () => {} })));
      for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
      expect(document.body.textContent).not.toContain("Invalid Date");
      const editBtns = [...document.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent?.trim() === "Edit" || b.textContent?.trim() === "编辑");
      expect(editBtns.length).toBe(2);

      // 1. Malformed created_at & expires_at: renders without crash and omits max.
      await act(async () => editBtns[0].click());
      for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
      let input = document.querySelector<HTMLInputElement>('input[type="datetime-local"]')!;
      expect(input).toBeTruthy();
      expect(input.value).toBe("");
      expect(input.getAttribute("max")).toBeNull();
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "275761-01-01T00:00");
      await act(async () => { input.dispatchEvent(new Event("input", { bubbles: true })); input.dispatchEvent(new Event("change", { bubbles: true })); });
      expect(input.value).toBe("");

      // 2. Valid share edited to out-of-range year or calendar rollover (Feb 30) safely clears to "" instead of crashing or rolling over.
      const backBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "Back" || b.textContent?.trim() === "返回")!;
      await act(async () => backBtn.click());
      for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
      const editBtns2 = [...document.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent?.trim() === "Edit" || b.textContent?.trim() === "编辑");
      await act(async () => editBtns2[1].click());
      for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
      input = document.querySelector<HTMLInputElement>('input[type="datetime-local"]')!;
      expect(input.value).toBe(localTime(validFuture));
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "2026-02-30T10:00");
      await act(async () => { input.dispatchEvent(new Event("input", { bubbles: true })); input.dispatchEvent(new Event("change", { bubbles: true })); });
      expect(input.value).toBe("");
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "275761-01-01T00:00");
      await act(async () => { input.dispatchEvent(new Event("input", { bubbles: true })); input.dispatchEvent(new Event("change", { bubbles: true })); });
      expect(input.value).toBe("");
    } finally {
      await act(async () => root.unmount());
      host.remove();
    }
  });

  it.each([
    {
      lang: "zh-Hans",
      newBtn: "新建链接",
      unboundCause: /登记之前|助手|Agent/,
      unboundNext: /认领会话/,
      enrollNext: /设备/,
    },
    {
      lang: "en",
      newBtn: "New link",
      unboundCause: /before your device was enrolled|assistant or Agent/,
      unboundNext: /Claim sessions/,
      enrollNext: /Devices/,
    },
    {
      lang: "ja",
      newBtn: "新しいリンク",
      unboundCause: /登録する前|アシスタント|Agent/,
      unboundNext: /セッションを帰属/,
      enrollNext: /デバイス/,
    },
  ])("shows plain-language ownership_unbound and owner_enrollment_required guidance in $lang", async ({ lang, newBtn, unboundCause, unboundNext, enrollNext }) => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n(lang);
    try {
      // Direct sharingError() text also explains both causes and next steps.
      expect(sharingError("ownership_unbound")).toMatch(unboundCause);
      expect(sharingError("ownership_unbound")).toMatch(unboundNext);
      expect(sharingError("owner_enrollment_required")).toMatch(enrollNext);

      const sess = { machine_id: "computer-synthetic", session_id: "session-synthetic", manager: "assistant-synthetic" } as Session;

      // 1. ownership_unbound from share-catalog renders structured guidance without extra fetches.
      const unboundFetch = vi.fn<typeof globalThis.fetch>(async (url) => {
        if (String(url).includes("share-catalog")) {
          return response({ can_share: false, reason: "ownership_unbound", can_include_future: false, messages: [] });
        }
        return response({ shares: [] });
      });
      vi.stubGlobal("fetch", unboundFetch);
      const host1 = document.createElement("div");
      document.body.append(host1);
      const root1 = createRoot(host1);
      try {
        await act(async () => root1.render(createElement(SharingDialog, { session: sess, onClose: () => {} })));
        for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
        const btn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === newBtn)!;
        expect(btn).toBeTruthy();
        await act(async () => btn.click());
        for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
        const box = document.querySelector('[data-sharing-guidance="ownership_unbound"]');
        expect(box).toBeTruthy();
        expect(box?.textContent).toMatch(unboundCause);
        expect(box?.textContent).toMatch(unboundNext);
        expect(unboundFetch).toHaveBeenCalledTimes(2);
      } finally {
        await act(async () => root1.unmount());
        host1.remove();
      }

      // 2. owner_enrollment_required from /api/v1/agent-shares renders structured guidance inside alert.
      const enrollFetch = vi.fn<typeof globalThis.fetch>(async () => response({ code: "owner_enrollment_required", error: "Device not enrolled" }, 403));
      vi.stubGlobal("fetch", enrollFetch);
      const host2 = document.createElement("div");
      document.body.append(host2);
      const root2 = createRoot(host2);
      try {
        await act(async () => root2.render(createElement(SharingDialog, { session: sess, onClose: () => {} })));
        for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
        const alertBox = document.querySelector('[role="alert"] [data-sharing-guidance="owner_enrollment_required"]');
        expect(alertBox).toBeTruthy();
        expect(alertBox?.textContent).toMatch(enrollNext);
        expect(enrollFetch).toHaveBeenCalledTimes(1);
      } finally {
        await act(async () => root2.unmount());
        host2.remove();
      }
    } finally {
      await initI18n("zh-Hans");
    }
  });

  it.each([
    {
      lang: "zh-Hans",
      newBtn: "新建链接",
      unsupported: "这类会话不支持分享",
      outdated: "这台电脑上的 Persona 需要更新",
      offline: "电脑当前不可用",
      mesh: "通过其他 hub 连接的电脑暂不支持分享",
    },
    {
      lang: "en",
      newBtn: "New link",
      unsupported: "This kind of conversation can't be shared",
      outdated: "Persona on this computer needs an update",
      offline: "This computer is currently unavailable",
      mesh: "connected through another hub",
    },
    {
      lang: "ja",
      newBtn: "新しいリンク",
      unsupported: "この種類の会話は共有できません",
      outdated: "このコンピューターの Persona の更新が必要です",
      offline: "コンピューターは現在利用できません",
      mesh: "別のハブ経由で接続されたコンピューター",
    },
  ])("maps unshareable, outdated node, offline computer, and mesh-carried computer failures in $lang", async ({ lang, newBtn, unsupported, outdated, offline, mesh }) => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n(lang);
    try {
      expect(sharingError("source_unsupported")).toContain(unsupported);
      expect(sharingError("source_incomplete")).toContain(unsupported);
      expect(sharingError("node_outdated")).toContain(outdated);
      expect(sharingError("machine_offline")).toContain(offline);
      expect(sharingError("mesh_machine_unsupported")).toContain(mesh);

      const sess = { machine_id: "computer-synthetic", session_id: "session-synthetic", manager: "assistant-synthetic" } as Session;
      for (const [reason, expected] of [
        ["source_unsupported", unsupported],
        ["source_incomplete", unsupported],
        ["node_outdated", outdated],
        ["machine_offline", offline],
        ["mesh_machine_unsupported", mesh],
      ] as const) {
        vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (url) => {
          if (String(url).includes("share-catalog")) {
            return response({ can_share: false, reason, can_include_future: false, messages: [] });
          }
          return response({ shares: [] });
        }));
        const host = document.createElement("div");
        document.body.append(host);
        const root = createRoot(host);
        try {
          await act(async () => root.render(createElement(SharingDialog, { session: sess, onClose: () => {} })));
          for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
          const btn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === newBtn)!;
          await act(async () => btn.click());
          for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
          expect(document.body.textContent).toContain(expected);
        } finally {
          await act(async () => root.unmount());
          host.remove();
        }
      }
    } finally {
      await initI18n("zh-Hans");
    }
  });

  it("supports candidate ownership preview, explicit confirmation, and error recovery", async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n("en");
    const sess = { machine_id: "computer-synthetic", session_id: "session-delegated", manager: "assistant-synthetic" } as Session;
    let claimed = false;
    let postError: string | null = null;
    const calls: { method: string; url: string; body?: unknown }[] = [];

    const mockFetch = vi.fn<typeof globalThis.fetch>(async (input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
      calls.push({ method, url, body });
      if (url.includes("/share-catalog")) {
        if (!claimed) {
          return response({ can_share: false, reason: "ownership_unbound", can_claim: true, can_include_future: false, messages: [] });
        }
        return response({
          can_share: true, reason: null, can_include_future: true,
          snapshot_id: "snap-claimed", snapshot_version: "sv-1", expires_at: now(), complete: true,
          total_messages: 2, omitted_messages: 0, omissions: [],
          messages: [
            { message_id: "m1", role: "user", text: "Fix login bug", selectable: true },
            { message_id: "m2", role: "assistant", text: "Patched login handler.", selectable: true },
          ],
          next_cursor: null,
        });
      }
      if (url.includes("/ownership-claim") && method === "GET") {
        return response({
          verification_id: "ver-claim-1",
          verification_version: "vv-claim-1",
          incarnation: "inc-1",
          source_kind: "claude",
          complete: true,
          message_count: 2,
          preview: [
            { message_id: "p1", role: "user", text: "Fix login bug" },
            { message_id: "p2", role: "assistant", text: "Patched login handler." },
          ],
          next_cursor: null,
          expires_at: now(),
        });
      }
      if (url.includes("/ownership-claim") && method === "POST") {
        if (postError) {
          return response({ code: postError }, 409);
        }
        claimed = true;
        return response({ owner_subject: "sub-a", owner_revision: 1, incarnation: "inc-1", audit_id: "aud-1" });
      }
      return response({ shares: [] });
    });
    vi.stubGlobal("fetch", mockFetch);

    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };
    const findBtn = (labelText: string) => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === labelText);

    try {
      await act(async () => root.render(createElement(SharingDialog, { session: sess, onClose: () => {} })));
      await flush();

      // Open New link -> share-catalog returns ownership_unbound + can_claim: true.
      await act(async () => findBtn("New link")!.click());
      await flush();

      const claimPanel = document.querySelector("[data-sharing-claim]");
      expect(claimPanel).toBeTruthy();
      expect(document.querySelector('[data-sharing-guidance="ownership_unbound"]')).toBeNull();
      expect(findBtn("Create link")).toBeUndefined();
      expect(document.querySelectorAll('[role="switch"]').length).toBe(0);

      // Step 1: Load sealed preview via GET /ownership-claim.
      const reviewBtn = findBtn("Review & confirm ownership")!;
      expect(reviewBtn).toBeTruthy();
      await act(async () => reviewBtn.click());
      await flush();

      expect(claimPanel?.textContent).toContain("Fix login bug");
      expect(claimPanel?.textContent).toContain("Patched login handler.");
      const confirmBtn = findBtn("Confirm ownership")!;
      expect(confirmBtn).toBeTruthy();
      expect(confirmBtn.disabled).toBe(true);

      // Tick explicit confirmation checkbox -> enables Confirm ownership.
      const checkbox = claimPanel!.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
      expect(checkbox).toBeTruthy();
      await act(async () => { checkbox.click(); });
      await flush();
      expect(confirmBtn.disabled).toBe(false);

      // Verify conflict recovery (source_changed clears stale preview and surfaces localized error).
      postError = "source_changed";
      await act(async () => confirmBtn.click());
      await flush();
      expect(document.querySelector('[role="alert"]')?.textContent).toMatch(/changed/i);

      // Reload preview and confirm successfully -> transitions into shareable catalog!
      postError = null;
      await act(async () => findBtn("Review & confirm ownership")!.click());
      await flush();
      const checkbox2 = document.querySelector<HTMLInputElement>('[data-sharing-claim] input[type="checkbox"]')!;
      await act(async () => { checkbox2.click(); });
      await flush();
      await act(async () => findBtn("Confirm ownership")!.click());
      await flush();

      const postCall = calls.find((c) => c.method === "POST" && c.url.includes("/ownership-claim"));
      expect(postCall?.body).toEqual({
        verification_id: "ver-claim-1",
        verification_version: "vv-claim-1",
        confirmed: true,
      });
      // Now share catalog is loaded and ready to share!
      expect(document.querySelector("[data-sharing-claim]")).toBeNull();
      expect(document.querySelector("[data-sharing-selected]")?.textContent).toContain("2");
    } finally {
      await act(async () => root.unmount());
      host.remove();
      await initI18n("zh-Hans");
    }
  });

  it("supports single-owner self-claim for unattributed local CLI / Antigravity Desktop sessions", async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n("en");
    const sess = { machine_id: "computer-synthetic", session_id: "desktop-agy-c0000000-0000-4000-8000-000000000099", manager: "assistant-synthetic" } as Session;
    let claimed = false;

    const mockFetch = vi.fn<typeof globalThis.fetch>(async (input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url.includes("/share-catalog")) {
        if (!claimed) {
          return response({
            can_share: false,
            reason: "ownership_unbound",
            can_claim: true,
            claim_kind: "single_owner",
            can_include_future: false,
            messages: [],
          });
        }
        return response({
          can_share: true,
          reason: null,
          can_include_future: true,
          snapshot_id: "snap-self-claimed",
          snapshot_version: "sv-self-1",
          expires_at: now(),
          complete: true,
          total_messages: 1,
          omitted_messages: 1,
          omissions: ["unknown_provenance"],
          messages: [{ message_id: "m1", role: "assistant", text: "Desktop verified summary.", selectable: true }],
          next_cursor: null,
        });
      }
      if (url.includes("/ownership-claim") && method === "GET") {
        return response({
          verification_id: "ver-self-1",
          verification_version: "vv-self-1",
          incarnation: "inc-self-1",
          source_kind: "agy",
          complete: true,
          message_count: 1,
          preview: [{ message_id: "p1", role: "assistant", text: "Desktop verified summary." }],
          next_cursor: null,
          expires_at: now(),
        });
      }
      if (url.includes("/ownership-claim") && method === "POST") {
        claimed = true;
        return response({ owner_subject: "sub-sole", owner_revision: 1, incarnation: "inc-self-1", audit_id: "aud-self-1" });
      }
      return response({ shares: [] });
    });
    vi.stubGlobal("fetch", mockFetch);

    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };
    const findBtn = (labelText: string) => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === labelText);

    try {
      await act(async () => root.render(createElement(SharingDialog, { session: sess, onClose: () => {} })));
      await flush();

      await act(async () => findBtn("New link")!.click());
      await flush();

      const claimPanel = document.querySelector<HTMLElement>('[data-sharing-claim-kind="single_owner"]');
      expect(claimPanel).toBeTruthy();
      expect(claimPanel!.textContent).toContain("Antigravity Desktop");

      await act(async () => findBtn("Review & confirm ownership")!.click());
      await flush();
      expect(claimPanel!.textContent).toContain("Desktop verified summary.");

      const checkbox = claimPanel!.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
      await act(async () => { checkbox.click(); });
      await flush();
      await act(async () => findBtn("Confirm ownership")!.click());
      await flush();

      expect(document.querySelector("[data-sharing-claim]")).toBeNull();
      expect(document.querySelector("[data-sharing-selected]")?.textContent).toContain("1");
    } finally {
      await act(async () => root.unmount());
      host.remove();
      await initI18n("zh-Hans");
    }
  });
});
