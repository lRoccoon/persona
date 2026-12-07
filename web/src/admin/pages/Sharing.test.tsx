// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
import { initI18n } from "../../i18n";
import { setCsrf, setTransport } from "../api";
import { adminCatalog } from "../catalog";
import { share } from "../store";
import type { AdminMachine, AdminOwnerOverviewResponse, AdminSessionsResponse, OwnershipInspection } from "../types";
import { Sharing } from "./Sharing";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement, root: Root;

interface RecordedCall {
  method: string;
  path: string;
  body: Record<string, unknown>;
  csrf?: string;
}

const flush = async () => {
  for (let i = 0; i < 14; i++) await act(async () => { await Promise.resolve(); });
};

const dialog = () => [...document.body.querySelectorAll('[role="dialog"]')].at(-1) ?? null;
const findButton = (rootEl: ParentNode, label: string) =>
  [...rootEl.querySelectorAll("button")].find((b) => b.textContent?.trim() === label || b.getAttribute("aria-label") === label);

const SAMPLE_MACHINES: AdminMachine[] = [
  { id: "workstation", name: "Workstation", kind: "local", online: true, state: "active" },
  { id: "laptop", name: "Laptop", kind: "link", online: false, state: "active" },
];

const SAMPLE_OVERVIEW: AdminOwnerOverviewResponse = {
  subjects: [
    {
      owner_subject: "sub-1",
      label: "我",
      revision: 1,
      devices: [
        { credential_id: "dev-1", name: "iPhone", kind: "phone", role: "full", status: "active", binding_revision: 1, last_seen: new Date().toISOString() },
        { credential_id: "dev-2", name: "Old Browser", kind: "other", role: "full", status: "revoked", binding_revision: 2, revoked_at: new Date().toISOString() },
      ],
      sessions: [
        { machine_id: "workstation", machine_name: "Workstation", session_id: "sess-owned", title: "Release notes review", updated_at: new Date().toISOString(), owner_revision: 1, attributed_at: new Date().toISOString() },
      ],
      shares: [
        {
          share_id: "sh-1",
          machine_id: "workstation",
          machine_name: "Workstation",
          session_id: "sess-owned",
          session_title: "Release notes review",
          status: "active",
          publication_status: "frozen",
          selection_count: 5,
          include_future: false,
          show_tools: false,
          created_at: new Date().toISOString(),
          expires_at: new Date(Date.now() + 48 * 3600 * 1000).toISOString(),
        },
      ],
    },
  ],
};

const SAMPLE_SESSIONS: AdminSessionsResponse = {
  machine: { id: "workstation", name: "Workstation", online: true },
  total: 2,
  sessions: [
    {
      machine_id: "workstation",
      machine_name: "Workstation",
      session_id: "sess-legacy",
      title: "Legacy refactor notes",
      agent: "claude",
      status: "idle",
      updated_at: new Date().toISOString(),
      owner_subject: null,
      owner_revision: 0,
    },
    {
      machine_id: "workstation",
      machine_name: "Workstation",
      session_id: "sess-owned",
      title: "Release notes review",
      agent: "codex",
      status: "idle",
      updated_at: new Date(Date.now() - 60_000).toISOString(),
      owner_subject: "sub-1",
      owner_label: "我",
      owner_revision: 1,
    },
  ],
};

const SAMPLE_INSPECTION: OwnershipInspection = {
  verification_id: "ver-1",
  verification_version: "ver-v1",
  incarnation: "inc-1",
  owner_subject: null,
  owner_revision: 0,
  source_kind: "claude",
  complete: true,
  message_count: 4,
  preview: [
    { message_id: "m1", role: "user", text: "Help me inspect the legacy session." },
    { message_id: "m2", role: "assistant", text: "Here is a sanitized preview." },
  ],
  expires_at: new Date(Date.now() + 5 * 60_000).toISOString(),
};

beforeEach(() => {
  setCsrf("csrf-tok");
  share({ mesh: null });
  history.replaceState(null, "", "/admin/sharing");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  document.body.innerHTML = "";
  setTransport((path, init) => fetch(path, init));
  setCsrf("");
  share({ mesh: null });
});

describe("Sharing Admin page", () => {
  it("lists owners with devices, sessions, and tokenless shares, and supports creating and renaming with expected_revision + audit reason", async () => {
    const calls: RecordedCall[] = [];
    let overview: AdminOwnerOverviewResponse = structuredClone(SAMPLE_OVERVIEW);

    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      const body = init?.body ? JSON.parse(String(init.body)) : {};
      const headers = (init?.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });

      if (url === "/api/v1/admin/owner-subjects/overview") return new Response(JSON.stringify(overview), { status: 200 });
      if (url === "/api/v1/admin/machines") return new Response(JSON.stringify({ machines: SAMPLE_MACHINES, tls: false, restart: { required: false, reasons: [] } }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects" && method === "POST") {
        const created = { owner_subject: "sub-2", label: String(body.label), revision: 1 };
        overview = {
          subjects: [...overview.subjects, { ...created, devices: [], sessions: [], shares: [] }],
        };
        return new Response(JSON.stringify(created), { status: 201 });
      }
      if (url === "/api/v1/admin/owner-subjects/sub-1" && method === "PUT") {
        const updated = { owner_subject: "sub-1", label: String(body.label), revision: 2 };
        overview = {
          subjects: overview.subjects.map((s) => (s.owner_subject === "sub-1" ? { ...s, label: updated.label, revision: updated.revision } : s)),
        };
        return new Response(JSON.stringify(updated), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Sharing />));
    await flush();

    // Renders owner name, bound devices (active & revoked), attributed sessions (computer + title), and share link status without any URL/token.
    expect(host.textContent).toContain("我");
    expect(host.textContent).toContain("iPhone");
    expect(host.textContent).toContain("Old Browser");
    expect(host.textContent).toContain("Workstation");
    expect(host.textContent).toContain("Release notes review");
    expect(host.textContent).not.toContain("/share/");
    expect(host.textContent).not.toContain("sub-1");

    // Rename owner subject sends expected_revision=1 and an automatic audit reason.
    const renameBtn = findButton(host, "改名")!;
    expect(renameBtn).toBeTruthy();
    await act(async () => renameBtn.click());
    await flush();
    const renameDlg = dialog()!;
    const input = renameDlg.querySelector<HTMLInputElement>("input")!;
    const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setValue.call(input, "主人");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const saveBtn = findButton(renameDlg, "保存")!;
    await act(async () => saveBtn.click());
    await flush();

    const putCall = calls.find((c) => c.method === "PUT" && c.path === "/api/v1/admin/owner-subjects/sub-1");
    expect(putCall?.csrf).toBe("csrf-tok");
    expect(putCall?.body).toMatchObject({ label: "主人", expected_revision: 1 });
    expect(typeof putCall?.body.reason).toBe("string");
    expect(String(putCall?.body.reason).length).toBeGreaterThan(0);
    expect(host.textContent).toContain("主人");

    // Create new owner subject sends automatic audit reason.
    const createBtn = findButton(host, "新建所有者")!;
    await act(async () => createBtn.click());
    await flush();
    const createDlg = dialog()!;
    const createInput = createDlg.querySelector<HTMLInputElement>("input")!;
    await act(async () => {
      setValue.call(createInput, "协作者");
      createInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => findButton(createDlg, "创建")!.click());
    await flush();

    const postCall = calls.find((c) => c.method === "POST" && c.path === "/api/v1/admin/owner-subjects");
    expect(postCall?.csrf).toBe("csrf-tok");
    expect(postCall?.body).toMatchObject({ label: "协作者" });
    expect(String(postCall?.body.reason).length).toBeGreaterThan(0);
    expect(host.textContent).toContain("协作者");
  });

  it("browses sessions by computer, inspects preview, requires explicit confirmation dialog before claiming, and updates owner state", async () => {
    const calls: RecordedCall[] = [];
    let sessionsResp: AdminSessionsResponse = structuredClone(SAMPLE_SESSIONS);

    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      const body = init?.body ? JSON.parse(String(init.body)) : {};
      const headers = (init?.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });

      if (url === "/api/v1/admin/owner-subjects/overview") return new Response(JSON.stringify(SAMPLE_OVERVIEW), { status: 200 });
      if (url === "/api/v1/admin/machines") return new Response(JSON.stringify({ machines: SAMPLE_MACHINES, tls: false, restart: { required: false, reasons: [] } }), { status: 200 });
      if (url.startsWith("/api/v1/admin/sessions?machine_id=workstation")) return new Response(JSON.stringify(sessionsResp), { status: 200 });
      if (url === "/api/v1/admin/sessions/workstation/sess-legacy/ownership-inspection") return new Response(JSON.stringify(SAMPLE_INSPECTION), { status: 200 });
      if (url === "/api/v1/admin/sessions/workstation/sess-legacy/owner" && method === "POST") {
        sessionsResp = {
          ...sessionsResp,
          sessions: sessionsResp.sessions.map((s) =>
            s.session_id === "sess-legacy" ? { ...s, owner_subject: "sub-1", owner_label: "我", owner_revision: 1 } : s,
          ),
        };
        return new Response(JSON.stringify({ owner_subject: "sub-1", owner_revision: 1, incarnation: "inc-1", audit_id: "aud-1" }), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    });

    history.replaceState(null, "", "/admin/sharing?tab=claim");
    await act(async () => root.render(<Sharing />));
    await flush();

    // Lists sessions by computer with title and owner status.
    expect(host.textContent).toContain("Legacy refactor notes");
    expect(host.textContent).toContain("Release notes review");
    expect(host.textContent).toContain("未归属");
    expect(host.textContent).toContain("我");

    // Click Review & claim on the unbound session.
    const claimBtn = findButton(host, "查看并认领")!;
    expect(claimBtn).toBeTruthy();
    await act(async () => claimBtn.click());
    await flush();

    // Inspection preview shows source kind, completeness, message count, and preview text; POST has NOT happened yet.
    const inspectDlg = dialog()!;
    expect(inspectDlg.textContent).toContain("claude");
    expect(inspectDlg.textContent).toContain("4");
    expect(inspectDlg.textContent).toContain("Help me inspect the legacy session.");
    expect(calls.some((c) => c.method === "POST" && c.path.endsWith("/owner"))).toBe(false);

    // Step 1 -> Step 2 explicit confirmation dialog.
    const nextBtn = findButton(inspectDlg, "下一步确认")!;
    await act(async () => nextBtn.click());
    await flush();
    expect(calls.some((c) => c.method === "POST" && c.path.endsWith("/owner"))).toBe(false);

    const confirmDlg = dialog()!;
    expect(confirmDlg.textContent).toContain("Legacy refactor notes");
    expect(confirmDlg.textContent).toContain("不可更改");
    const confirmBtn = findButton(confirmDlg, "确认归属")!;
    await act(async () => confirmBtn.click());
    await flush();

    const postOwner = calls.find((c) => c.method === "POST" && c.path === "/api/v1/admin/sessions/workstation/sess-legacy/owner");
    expect(postOwner?.csrf).toBe("csrf-tok");
    expect(postOwner?.body).toMatchObject({
      verification_id: "ver-1",
      verification_version: "ver-v1",
      owner_subject: "sub-1",
      expected_owner_revision: 0,
      confirmed: true,
    });
    expect(String(postOwner?.body.reason).length).toBeGreaterThan(0);
  });

  it("handles 409 conflicts: source_incomplete, inspection_changed, and ownership_conflict", async () => {
    let inspectMode: "incomplete" | "ok" = "incomplete";
    let postCode = "inspection_changed";

    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      if (url === "/api/v1/admin/owner-subjects/overview") return new Response(JSON.stringify(SAMPLE_OVERVIEW), { status: 200 });
      if (url === "/api/v1/admin/machines") return new Response(JSON.stringify({ machines: SAMPLE_MACHINES, tls: false, restart: { required: false, reasons: [] } }), { status: 200 });
      if (url.startsWith("/api/v1/admin/sessions?machine_id=workstation")) return new Response(JSON.stringify(SAMPLE_SESSIONS), { status: 200 });
      if (url === "/api/v1/admin/sessions/workstation/sess-legacy/ownership-inspection") {
        if (inspectMode === "incomplete") {
          return new Response(JSON.stringify({ code: "source_incomplete", error: "incomplete" }), { status: 409 });
        }
        return new Response(JSON.stringify(SAMPLE_INSPECTION), { status: 200 });
      }
      if (url === "/api/v1/admin/sessions/workstation/sess-legacy/owner" && method === "POST") {
        return new Response(JSON.stringify({ code: postCode, error: postCode }), { status: 409 });
      }
      return new Response("{}", { status: 200 });
    });

    history.replaceState(null, "", "/admin/sharing?tab=claim");
    await act(async () => root.render(<Sharing />));
    await flush();

    // 1. 409 source_incomplete during inspection blocks claiming with specific reason and next step.
    await act(async () => findButton(host, "查看并认领")!.click());
    await flush();
    expect(dialog()!.textContent).toContain("会话记录不完整");
    expect(dialog()!.querySelector('[data-claim-error="source_incomplete"]')?.textContent).toContain("重新预览");

    // 2. Retry succeeds, then POST returns 409 inspection_changed (stale preview).
    inspectMode = "ok";
    await act(async () => findButton(dialog()!, "重新预览")!.click());
    await flush();
    await act(async () => findButton(dialog()!, "下一步确认")!.click());
    await flush();
    await act(async () => findButton(dialog()!, "确认归属")!.click());
    await flush();
    expect(dialog()!.textContent).toContain("过期");

    // 3. POST returning 409 ownership_conflict tells administrator the session already has an owner.
    postCode = "ownership_conflict";
    await act(async () => findButton(dialog()!, "重新预览")!.click());
    await flush();
    await act(async () => findButton(dialog()!, "下一步确认")!.click());
    await flush();
    await act(async () => findButton(dialog()!, "确认归属")!.click());
    await flush();
    expect(dialog()!.textContent).toContain("已有所有者");
  });

  it("refuses mutations on a member hub and points administrators to the primary hub", async () => {
    share({
      mesh: {
        role: "member",
        center: { hub_id: "center-1", name: "书房 NAS", online: true },
        term: 1,
        hubs: [],
      },
    });
    setTransport(async () => new Response(JSON.stringify({ code: "member_hub", error: "Managed by center" }), { status: 409 }));

    await act(async () => root.render(<Sharing />));
    await flush();

    expect(host.textContent).toContain("书房 NAS");
    expect(findButton(host, "新建所有者")).toBeUndefined();
    expect(findButton(host, "查看并认领")).toBeUndefined();
  });

  it.each([
    {
      lang: "zh-Hans",
      reviewBtn: "查看并认领",
      retryBtn: "重新预览",
      cases: [
        { status: 409, code: "node_outdated", title: "这台电脑上的 Persona 需要更新", next: "更新这台电脑上的 Persona" },
        { status: 409, code: "source_unsupported", title: "这类会话不支持分享", next: "助手归属" },
        { status: 409, code: "source_incomplete", title: "会话记录不完整", next: "重新预览" },
        { status: 409, code: "source_limit", title: "超出安全分享上限", next: "较短的会话" },
        { status: 409, code: "source_changed", title: "会话内容已变化", next: "重新预览" },
        { status: 409, code: "inspection_changed", title: "预览已过期", next: "重新预览" },
        { status: 409, code: "ownership_conflict", title: "此会话已有所有者", next: "不可更改" },
        { status: 503, code: "machine_offline", title: "电脑当前不可用", next: "Persona Link" },
        { status: 409, code: "mesh_machine_unsupported", title: "通过其他 hub 连接的电脑暂不支持分享", next: "中心 hub" },
        { status: 409, code: "authority_unavailable", title: "负责这台电脑的助手当前不可用", next: "概览" },
        { status: 409, code: "manager_unsupported", title: "负责此电脑的助手暂不支持分享归属", next: "更新助手" },
        { status: 409, code: "member_hub", title: "请前往中心 hub 认领会话", next: "中心 hub" },
      ],
    },
    {
      lang: "en",
      reviewBtn: "Review & claim",
      retryBtn: "Re-inspect",
      cases: [
        { status: 409, code: "node_outdated", title: "Persona on this computer needs an update", next: "Update Persona on this computer" },
        { status: 409, code: "source_unsupported", title: "This kind of conversation can't be shared", next: "Assistants" },
        { status: 409, code: "source_incomplete", title: "Conversation transcript is incomplete", next: "Re-inspect" },
        { status: 409, code: "source_limit", title: "exceeds the sharing size limit", next: "shorter session" },
        { status: 409, code: "source_changed", title: "Conversation changed", next: "Re-inspect" },
        { status: 409, code: "inspection_changed", title: "Preview expired or changed", next: "Re-inspect" },
        { status: 409, code: "ownership_conflict", title: "already has an owner", next: "cannot be changed" },
        { status: 503, code: "machine_offline", title: "This computer is currently unavailable", next: "Persona Link" },
        { status: 409, code: "mesh_machine_unsupported", title: "connected through another hub", next: "primary hub" },
        { status: 409, code: "authority_unavailable", title: "assistant managing this computer is unavailable", next: "Overview" },
        { status: 409, code: "manager_unsupported", title: "doesn't support sharing ownership", next: "Update the assistant" },
        { status: 409, code: "member_hub", title: "Claim sessions on the primary hub", next: "primary hub" },
      ],
    },
    {
      lang: "ja",
      reviewBtn: "プレビューして帰属",
      retryBtn: "再プレビュー",
      cases: [
        { status: 409, code: "node_outdated", title: "このコンピューターの Persona の更新が必要です", next: "Persona を更新" },
        { status: 409, code: "source_unsupported", title: "この種類の会話は共有できません", next: "アシスタントの帰属" },
        { status: 409, code: "source_incomplete", title: "会話記録が不完全", next: "再プレビュー" },
        { status: 409, code: "source_limit", title: "共有の上限を超えています", next: "短い新しいセッション" },
        { status: 409, code: "source_changed", title: "会話内容が変更されました", next: "再プレビュー" },
        { status: 409, code: "inspection_changed", title: "プレビューの期限が切れた", next: "再プレビュー" },
        { status: 409, code: "ownership_conflict", title: "すでに所有者がいます", next: "変更できません" },
        { status: 503, code: "machine_offline", title: "コンピューターは現在利用できません", next: "Persona Link" },
        { status: 409, code: "mesh_machine_unsupported", title: "別のハブ経由で接続されたコンピューター", next: "メインハブ" },
        { status: 409, code: "authority_unavailable", title: "担当アシスタントが現在利用できません", next: "概要" },
        { status: 409, code: "manager_unsupported", title: "所有権管理にまだ対応していません", next: "更新してから" },
        { status: 409, code: "member_hub", title: "メインハブでセッションを帰属", next: "メインハブ" },
      ],
    },
  ])("shows specific claim preview reasons and next steps for every failure code in $lang", async ({ lang, reviewBtn, retryBtn, cases }) => {
    await initI18n(lang, adminCatalog);
    try {
      let failure: { status: number; code: string } = { status: cases[0].status, code: cases[0].code };
      setTransport(async (url) => {
        if (url === "/api/v1/admin/owner-subjects/overview") return new Response(JSON.stringify(SAMPLE_OVERVIEW), { status: 200 });
        if (url === "/api/v1/admin/machines") return new Response(JSON.stringify({ machines: SAMPLE_MACHINES, tls: false, restart: { required: false, reasons: [] } }), { status: 200 });
        if (url.startsWith("/api/v1/admin/sessions?machine_id=workstation")) return new Response(JSON.stringify(SAMPLE_SESSIONS), { status: 200 });
        if (url === "/api/v1/admin/sessions/workstation/sess-legacy/ownership-inspection") {
          return new Response(JSON.stringify({ code: failure.code, error: "generic raw error" }), { status: failure.status });
        }
        return new Response("{}", { status: 200 });
      });

      history.replaceState(null, "", "/admin/sharing?tab=claim");
      await act(async () => root.render(<Sharing />));
      await flush();

      await act(async () => findButton(host, reviewBtn)!.click());
      await flush();
      expect(dialog()!.textContent).toContain(cases[0].title);
      expect(dialog()!.querySelector(`[data-claim-error="${cases[0].code}"]`)?.textContent).toContain(cases[0].next);

      for (const next of cases.slice(1)) {
        failure = { status: next.status, code: next.code };
        await act(async () => findButton(dialog()!, retryBtn)!.click());
        await flush();
        expect(dialog()!.textContent).toContain(next.title);
        expect(dialog()!.querySelector(`[data-claim-error="${next.code}"]`)?.textContent).toContain(next.next);
      }
    } finally {
      await initI18n("zh-Hans", adminCatalog);
    }
  });

  it("shows automatic binding badge and timestamp for auto-bound built-in assistant", async () => {
    const overview: AdminOwnerOverviewResponse = {
      ...structuredClone(SAMPLE_OVERVIEW),
      managers: [
        {
          id: "assistant",
          name: "Persona Assistant",
          online: true,
          sharing_capable: true,
          owner_subject: "sub-1",
          owner_label: "我",
          binding_revision: 1,
          bound_at: new Date().toISOString(),
          auto_bound: true,
        },
      ],
    };
    setTransport(async (url) => {
      if (url === "/api/v1/admin/owner-subjects/overview") return new Response(JSON.stringify(overview), { status: 200 });
      if (url === "/api/v1/admin/machines") return new Response(JSON.stringify({ machines: SAMPLE_MACHINES, tls: false, restart: { required: false, reasons: [] } }), { status: 200 });
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Sharing />));
    await flush();

    expect(host.textContent).toContain("自动绑定");
    expect(host.textContent).toContain("自动绑定于");
  });

  it("binds and unbinds an assistant manager to a sharing owner once on the Owners tab", async () => {
    const calls: RecordedCall[] = [];
    let overview: AdminOwnerOverviewResponse = {
      ...structuredClone(SAMPLE_OVERVIEW),
      managers: [
        {
          id: "assistant",
          name: "Persona Assistant",
          online: true,
          sharing_capable: true,
          owner_subject: null,
          binding_revision: 0,
        },
      ],
    };

    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      const body = init?.body ? JSON.parse(String(init.body)) : {};
      const headers = (init?.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });
      if (url === "/api/v1/admin/owner-subjects/overview") return new Response(JSON.stringify(overview), { status: 200 });
      if (url === "/api/v1/admin/machines") return new Response(JSON.stringify({ machines: SAMPLE_MACHINES, tls: false, restart: { required: false, reasons: [] } }), { status: 200 });
      if (url === "/api/v1/admin/managers/assistant/owner" && method === "PUT") {
        overview = {
          ...overview,
          managers: [
            {
              id: "assistant",
              name: "Persona Assistant",
              online: true,
              sharing_capable: true,
              owner_subject: "sub-1",
              owner_label: "我",
              binding_revision: 1,
              bound_at: new Date().toISOString(),
            },
          ],
        };
        return new Response(JSON.stringify({ manager_id: "assistant", owner_subject: "sub-1", binding_revision: 1 }), { status: 200 });
      }
      if (url === "/api/v1/admin/managers/assistant/owner" && method === "DELETE") {
        overview = {
          ...overview,
          managers: [
            {
              id: "assistant",
              name: "Persona Assistant",
              online: true,
              sharing_capable: true,
              owner_subject: null,
              binding_revision: 2,
            },
          ],
        };
        return new Response(JSON.stringify({ manager_id: "assistant", owner_subject: null, binding_revision: 2 }), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Sharing />));
    await flush();

    expect(host.textContent).toContain("Persona Assistant");
    const bindBtn = findButton(host, "绑定所有者")!;
    expect(bindBtn).toBeTruthy();
    await act(async () => bindBtn.click());
    await flush();

    const bindDlg = dialog()!;
    const confirmBind = findButton(bindDlg, "确认绑定")!;
    await act(async () => confirmBind.click());
    await flush();

    const putCall = calls.find((c) => c.method === "PUT" && c.path === "/api/v1/admin/managers/assistant/owner");
    expect(putCall?.csrf).toBe("csrf-tok");
    expect(putCall?.body).toMatchObject({ owner_subject: "sub-1", expected_revision: 0 });
    expect(String(putCall?.body.reason).length).toBeGreaterThan(0);

    // Unbind manager
    const unbindBtn = findButton(host, "解除绑定")!;
    expect(unbindBtn).toBeTruthy();
    await act(async () => unbindBtn.click());
    await flush();
    const unbindDlg = dialog()!;
    const confirmUnbind = findButton(unbindDlg, "确认解绑")!;
    await act(async () => confirmUnbind.click());
    await flush();

    const delCall = calls.find((c) => c.method === "DELETE" && c.path === "/api/v1/admin/managers/assistant/owner");
    expect(delCall?.csrf).toBe("csrf-tok");
    expect(delCall?.body).toMatchObject({ expected_revision: 1 });
    expect(String(delCall?.body.reason).length).toBeGreaterThan(0);
  });

  it.each([
    { lang: "en", assistantTag: "Assistant", agentTag: "Agent", revokeBtn: "Revoke…", confirmBtn: "Revoke link" },
    { lang: "zh-Hans", assistantTag: "助手对话", agentTag: "Agent 会话", revokeBtn: "撤销…", confirmBtn: "撤销链接" },
    { lang: "ja", assistantTag: "アシスタント会話", agentTag: "Agent セッション", revokeBtn: "失効…", confirmBtn: "リンクを失効" },
  ])(
    "lists assistant and Agent share metadata without body/secret and requires a reason to revoke either in $lang",
    async ({ lang, assistantTag, agentTag, revokeBtn, confirmBtn }) => {
      await initI18n(lang, adminCatalog);
      try {
        const calls: RecordedCall[] = [];
        let overview: AdminOwnerOverviewResponse = {
          subjects: [
            {
              ...structuredClone(SAMPLE_OVERVIEW.subjects[0]),
              shares: [
                {
                  share_id: "sh-agent-1",
                  manager_id: "assistant",
                  target_kind: "agent",
                  revision: 1,
                  machine_id: "workstation",
                  machine_name: "Workstation",
                  session_id: "sess-owned",
                  session_title: "Agent synthesis chat",
                  status: "active",
                  publication_status: "frozen",
                  selection_count: 5,
                  include_future: false,
                  show_tools: false,
                  created_at: new Date().toISOString(),
                  expires_at: new Date(Date.now() + 48 * 3600 * 1000).toISOString(),
                },
                {
                  share_id: "sh-asst-1",
                  manager_id: "assistant",
                  target_kind: "assistant",
                  revision: 2,
                  conversation_role: "ordinary",
                  machine_id: "hub",
                  machine_name: "Persona Assistant",
                  session_id: "conv-1",
                  session_title: "Assistant synthesis chat",
                  status: "active",
                  publication_status: "live",
                  selection_count: 3,
                  include_future: true,
                  show_tools: false,
                  created_at: new Date().toISOString(),
                  expires_at: new Date(Date.now() + 72 * 3600 * 1000).toISOString(),
                },
              ],
            },
          ],
          managers: [],
        };

        setTransport(async (url, init) => {
          const method = init?.method ?? "GET";
          const body = init?.body ? JSON.parse(String(init.body)) : {};
          const headers = (init?.headers ?? {}) as Record<string, string>;
          calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });
          if (url === "/api/v1/admin/owner-subjects/overview") return new Response(JSON.stringify(overview), { status: 200 });
          if (url === "/api/v1/admin/machines") return new Response(JSON.stringify({ machines: SAMPLE_MACHINES, tls: false, restart: { required: false, reasons: [] } }), { status: 200 });
          if (method === "DELETE" && url.startsWith("/api/v1/admin/shares/")) {
            const shareId = url.slice("/api/v1/admin/shares/".length);
            const target = overview.subjects[0].shares.find((s) => s.share_id === shareId)!;
            const nextRev = (target.revision ?? 1) + 1;
            overview = {
              ...overview,
              subjects: [
                {
                  ...overview.subjects[0],
                  shares: overview.subjects[0].shares.map((s) => (s.share_id === shareId ? { ...s, status: "revoked", revision: nextRev } : s)),
                },
              ],
            };
            return new Response(
              JSON.stringify({
                share_id: shareId,
                revision: nextRev,
                status: "revoked",
                target_kind: target.target_kind,
                owner_subject: "sub-1",
                manager_id: "assistant",
                audit_id: `aud-${shareId}`,
                notified_credentials: 1,
              }),
              { status: 200 },
            );
          }
          return new Response("{}", { status: 200 });
        });

        await act(async () => root.render(<Sharing />));
        await flush();

        // Both Agent and Assistant shares show metadata only; no URL/token/create/preview/extend actions exist.
        expect(host.textContent).toContain("Agent synthesis chat");
        expect(host.textContent).toContain("Assistant synthesis chat");
        expect(host.textContent).toContain(agentTag);
        expect(host.textContent).toContain(assistantTag);
        expect(host.textContent).not.toContain("/share/");

        const setTextArea = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;

        // 1. Revoke assistant share: submit disabled while reason is blank, enabled once reason is entered.
        const revokeBtns = [...host.querySelectorAll("button")].filter((b) => b.textContent?.trim() === revokeBtn);
        expect(revokeBtns).toHaveLength(2);
        await act(async () => revokeBtns[1].click());
        await flush();

        const dlg1 = dialog()!;
        const submit1 = findButton(dlg1, confirmBtn)!;
        expect(submit1.disabled).toBe(true);
        const ta1 = dlg1.querySelector<HTMLTextAreaElement>("textarea")!;
        await act(async () => {
          setTextArea.call(ta1, "Accidental internal memo");
          ta1.dispatchEvent(new Event("input", { bubbles: true }));
        });
        expect(submit1.disabled).toBe(false);
        await act(async () => submit1.click());
        await flush();

        const delAsst = calls.find((c) => c.method === "DELETE" && c.path === "/api/v1/admin/shares/sh-asst-1");
        expect(delAsst?.csrf).toBe("csrf-tok");
        expect(delAsst?.body).toEqual({
          manager_id: "assistant",
          expected_revision: 2,
          reason: "Accidental internal memo",
        });

        // 2. Revoke Agent share too.
        const remainingRevoke = [...host.querySelectorAll("button")].filter((b) => b.textContent?.trim() === revokeBtn);
        expect(remainingRevoke).toHaveLength(1);
        await act(async () => remainingRevoke[0].click());
        await flush();

        const dlg2 = dialog()!;
        const ta2 = dlg2.querySelector<HTMLTextAreaElement>("textarea")!;
        await act(async () => {
          setTextArea.call(ta2, "Revoked Agent link per owner request");
          ta2.dispatchEvent(new Event("input", { bubbles: true }));
        });
        await act(async () => findButton(dlg2, confirmBtn)!.click());
        await flush();

        const delAgent = calls.find((c) => c.method === "DELETE" && c.path === "/api/v1/admin/shares/sh-agent-1");
        expect(delAgent?.csrf).toBe("csrf-tok");
        expect(delAgent?.body).toEqual({
          manager_id: "assistant",
          expected_revision: 1,
          reason: "Revoked Agent link per owner request",
        });
        expect([...host.querySelectorAll("button")].filter((b) => b.textContent?.trim() === revokeBtn)).toHaveLength(0);
      } finally {
        await initI18n("zh-Hans", adminCatalog);
      }
    },
  );

  it("displays pending-claim candidate status in Claim sessions and pre-selects the candidate in inspection", async () => {
    const subA = "00000000-0000-4000-8000-000000000001";
    const subB = "00000000-0000-4000-8000-000000000002";
    const now = new Date().toISOString();
    const exp = new Date(Date.now() + 5 * 60_000).toISOString();

    const resp = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
    setTransport(async (url) => {
      if (url === "/api/v1/admin/owner-subjects/overview") {
        return resp({
          subjects: [
            { owner_subject: subA, label: "Alice", revision: 1, devices: [], sessions: [], shares: [] },
            { owner_subject: subB, label: "Bob", revision: 1, devices: [], sessions: [], shares: [] },
          ],
          managers: [],
        });
      }
      if (url === "/api/v1/admin/machines") {
        return resp({ machines: [{ id: "m1", name: "Workstation", kind: "local", online: true, state: "active" }], tls: false, restart: { required: false, reasons: [] } });
      }
      if (url.startsWith("/api/v1/admin/sessions?")) {
        return resp({
          machine: { id: "m1", name: "Workstation", online: true },
          sessions: [
            {
              machine_id: "m1", session_id: "sess-pending", title: "Delegated schema check",
              agent: "claude", status: "idle", cwd: "~/work/db", updated_at: now,
              owner_subject: null, owner_revision: 0,
              claim_candidate_subject: subB, claim_candidate_label: "Bob", claim_recorded_at: now,
            },
            {
              machine_id: "m1", session_id: "sess-plain", title: "Legacy terminal session",
              agent: "codex", status: "idle", cwd: "~/work/legacy", updated_at: now,
              owner_subject: null, owner_revision: 0,
            },
          ],
          total: 2,
        });
      }
      if (url === "/api/v1/admin/sessions/m1/sess-pending/ownership-inspection") {
        return resp({
          verification_id: "v-p", verification_version: "vv-p", incarnation: "inc-p",
          owner_subject: null, owner_revision: 0, source_kind: "claude", complete: true,
          message_count: 2, preview: [{ message_id: "m1", role: "user", text: "Check schema" }],
          expires_at: exp,
        });
      }
      return resp({});
    });

    await act(async () => root.render(<Sharing />));
    await flush();

    await act(async () => findButton(host, "认领会话")!.click());
    await flush();

    // Pending-claim row shows the candidate's name distinctly alongside unbound status.
    expect(host.textContent).toContain("待本人确认：Bob");
    expect(host.textContent).toContain("未归属");

    // Clicking Review & claim on the pending session pre-selects candidate Bob and shows the candidate notice.
    const reviewButtons = [...host.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent?.trim() === "查看并认领");
    expect(reviewButtons.length).toBe(2);
    await act(async () => reviewButtons[0].click());
    await flush();

    const dlg = dialog()!;
    expect(dlg.textContent).toContain("Bob");
    const bobRadio = dlg.querySelector<HTMLInputElement>(`input[type="radio"][value="${subB}"]`)!;
    expect(bobRadio?.checked).toBe(true);
  });

  it("shows self-claimed session provenance, auto-enrolled device badges, and recent audit activity", async () => {
    const now = new Date().toISOString();
    const overview: AdminOwnerOverviewResponse = {
      subjects: [
        {
          owner_subject: "sub-sole",
          label: "我",
          revision: 1,
          devices: [
            {
              credential_id: "dev-phone",
              name: "Owner iPhone",
              kind: "phone",
              role: "full",
              status: "active",
              binding_revision: 1,
              last_seen: now,
            },
            {
              credential_id: "dev-web",
              name: "Work Browser",
              kind: "web",
              role: "full",
              status: "active",
              binding_revision: 1,
              last_seen: now,
              auto_enrolled: true,
              approved_by_device_name: "Owner iPhone",
            },
          ],
          sessions: [
            {
              machine_id: "m1",
              machine_name: "Workstation",
              session_id: "desktop-agy-1",
              title: "Local Desktop Debugging",
              updated_at: now,
              owner_revision: 1,
              attributed_at: now,
              attribution_actor_kind: "owner_self_claim",
              attribution_device_name: "Work Browser",
            },
          ],
          shares: [],
        },
      ],
      managers: [],
      enrollment_audits: [
        {
          audit_id: "ea-1",
          owner_subject: "sub-sole",
          owner_label: "我",
          credential_id: "dev-web",
          device_name: "Work Browser",
          approving_credential_id: "dev-phone",
          approving_device_name: "Owner iPhone",
          revision: 1,
          action: "auto_enrolled",
          actor_kind: "auto",
          reason: "Automatically enrolled via QR sign-in approved by Owner iPhone (dev-phone)",
          created_at: now,
        },
      ],
      attribution_audits: [
        {
          audit_id: "aa-1",
          machine_id: "m1",
          machine_name: "Workstation",
          session_id: "desktop-agy-1",
          session_title: "Local Desktop Debugging",
          owner_subject: "sub-sole",
          owner_label: "我",
          actor_kind: "owner_self_claim",
          credential_id: "dev-web",
          device_name: "Work Browser",
          binding_revision: 1,
          reason: "owner_self_claimed",
          created_at: now,
        },
      ],
    };

    setTransport(async (url) => {
      if (url === "/api/v1/admin/owner-subjects/overview") return new Response(JSON.stringify(overview), { status: 200 });
      if (url === "/api/v1/admin/machines") return new Response(JSON.stringify({ machines: SAMPLE_MACHINES, tls: false, restart: { required: false, reasons: [] } }), { status: 200 });
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Sharing />));
    await flush();

    // Device row shows auto-enrolled badge & approving device name; session row shows self-claimed badge.
    expect(host.textContent).toContain("自动登记");
    expect(host.textContent).toContain("由「Owner iPhone」扫码批准");
    expect(host.textContent).toContain("自助认领");

    // Recent audit activity card renders both automatic QR enrollment and owner self-claim entries.
    const auditLog = host.querySelector("[data-sharing-audit-log]");
    expect(auditLog).toBeTruthy();
    expect(auditLog!.textContent).toContain("Work Browser");
    expect(auditLog!.textContent).toContain("Owner iPhone");
    expect(auditLog!.textContent).toContain("Local Desktop Debugging");
    expect(auditLog!.textContent).toContain("自助认领");
    expect(auditLog!.textContent).toContain("自动登记");
  });
});
