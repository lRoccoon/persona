// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
import { setCsrf, setTransport } from "../api";
import { share } from "../store";
import type { Device, OwnerSubject } from "../types";
import { Devices } from "./Devices";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement, root: Root;

interface RecordedCall {
  method: string;
  path: string;
  body: Record<string, unknown>;
  csrf?: string;
}

const flush = async () => {
  for (let i = 0; i < 12; i++) await act(async () => { await Promise.resolve(); });
};

const rowOf = (name: string) => [...host.querySelectorAll("span.truncate")].find((s) => s.textContent === name)?.closest("div.flex-wrap") ?? null;
const dialog = () => document.body.querySelector('[role="dialog"]');
const findButton = (rootEl: ParentNode, label: string) =>
  [...rootEl.querySelectorAll("button")].find((b) => b.textContent?.trim() === label || b.getAttribute("aria-label") === label);

beforeEach(() => {
  setCsrf("csrf-tok");
  share({ mesh: null });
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

describe("Devices sharing owner enrollment", () => {
  it("shows enrollment status, ineligible reasons, and the new-session attribution note", async () => {
    const subjects: OwnerSubject[] = [{ owner_subject: "sub-1", label: "我", revision: 1 }];
    const devices: Device[] = [
      {
        id: "d-phone", name: "iPhone", kind: "phone", role: "full",
        sharing_owner: { owner_subject: "sub-1", binding_revision: 1, revoked: false, enrollable: false },
      },
      {
        id: "d-web", name: "Chrome", kind: "other", role: "full",
        sharing_owner: { owner_subject: null, binding_revision: 0, revoked: false, enrollable: true },
      },
      {
        id: "d-watch", name: "Apple Watch", kind: "watch", role: "answer",
        sharing_owner: { owner_subject: null, binding_revision: 0, revoked: false, enrollable: false, ineligible_reason: "answer_only_credential" },
      },
      {
        id: "d-link", name: "Desktop Link", kind: "link", role: "link",
        sharing_owner: { owner_subject: null, binding_revision: 0, revoked: false, enrollable: false, ineligible_reason: "link_credential" },
      },
    ];
    setTransport(async (url) => {
      if (url === "/api/v1/admin/devices") return new Response(JSON.stringify({ devices }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects") return new Response(JSON.stringify({ subjects }), { status: 200 });
      if (url === "/api/v1/admin/password-login") return new Response(JSON.stringify({ enabled: false, configured: false, revision: "1" }), { status: 200 });
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Devices />));
    await flush();

    // Attribution note for newly started Claude / Codex sessions.
    expect(host.textContent).toContain("Claude");
    expect(host.textContent).toContain("Codex");
    expect(host.textContent).toContain("认领");

    // Enrolled phone shows owner label and no Allow sharing button.
    const phoneRow = rowOf("iPhone")!;
    expect(phoneRow.textContent).toContain("可分享");
    expect(phoneRow.textContent).toContain("我");
    expect(findButton(phoneRow, "允许分享")).toBeUndefined();

    // Eligible browser shows unbound tag and Allow sharing button.
    const webRow = rowOf("Chrome")!;
    expect(webRow.textContent).toContain("未登记分享");
    expect(findButton(webRow, "允许分享")).toBeTruthy();

    // Ineligible watch & link show reason and no Allow sharing button.
    const watchRow = rowOf("Apple Watch")!;
    expect(watchRow.textContent).toContain("不支持分享");
    expect(watchRow.textContent).toContain("只答");
    expect(findButton(watchRow, "允许分享")).toBeUndefined();

    const linkRow = rowOf("Desktop Link")!;
    expect(linkRow.textContent).toContain("不支持分享");
    expect(linkRow.textContent).toContain("Persona Link");
    expect(findButton(linkRow, "允许分享")).toBeUndefined();
  });

  it("creates a default owner subject when none exist and binds the device", async () => {
    const calls: RecordedCall[] = [];
    let subjects: OwnerSubject[] = [];
    let devices: Device[] = [
      {
        id: "d-phone", name: "iPhone", kind: "phone", role: "full",
        sharing_owner: { owner_subject: null, binding_revision: 0, revoked: false, enrollable: true },
      },
    ];
    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      const body = typeof init?.body === "string" && init.body ? (JSON.parse(init.body) as Record<string, unknown>) : {};
      const headers = (init?.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });
      if (url === "/api/v1/admin/devices" && method === "GET") return new Response(JSON.stringify({ devices }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects" && method === "GET") return new Response(JSON.stringify({ subjects }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects" && method === "POST") {
        const created: OwnerSubject = { owner_subject: "sub-new", label: String(body.label), revision: 1 };
        subjects = [...subjects, created];
        return new Response(JSON.stringify(created), { status: 201 });
      }
      if (url === "/api/v1/admin/devices/d-phone/owner" && method === "PUT") {
        const sub = String(body.owner_subject);
        devices = devices.map((d) => (d.id === "d-phone" ? { ...d, sharing_owner: { owner_subject: sub, binding_revision: 1, revoked: false, enrollable: false } } : d));
        return new Response(JSON.stringify({ credential_id: "d-phone", owner_subject: sub, binding_revision: 1, revoked: false }), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Devices />));
    await flush();

    await act(async () => findButton(rowOf("iPhone")!, "允许分享")!.click());
    await flush();

    const dlg = dialog()!;
    expect(dlg).toBeTruthy();
    const input = dlg.querySelector("input") as HTMLInputElement;
    expect(input.value).toBe("我");

    await act(async () => findButton(dlg, "允许分享")!.click());
    await flush();

    const postSub = calls.find((c) => c.method === "POST" && c.path === "/api/v1/admin/owner-subjects");
    const putOwner = calls.find((c) => c.method === "PUT" && c.path === "/api/v1/admin/devices/d-phone/owner");
    expect(postSub).toBeTruthy();
    expect(postSub!.csrf).toBe("csrf-tok");
    expect(postSub!.body.label).toBe("我");
    expect(String(postSub!.body.reason ?? "").length).toBeGreaterThan(0);

    expect(putOwner).toBeTruthy();
    expect(putOwner!.csrf).toBe("csrf-tok");
    expect(putOwner!.body.owner_subject).toBe("sub-new");
    expect(putOwner!.body.expected_revision).toBe(0);
    expect(String(putOwner!.body.reason ?? "").length).toBeGreaterThan(0);

    expect(rowOf("iPhone")!.textContent).toContain("可分享");
    expect(rowOf("iPhone")!.textContent).toContain("我");
  });

  it("reuses a newly created owner subject when the subsequent device bind fails and is retried", async () => {
    const calls: RecordedCall[] = [];
    let subjects: OwnerSubject[] = [];
    let putAttempts = 0;
    let devices: Device[] = [
      {
        id: "d-phone", name: "iPhone", kind: "phone", role: "full",
        sharing_owner: { owner_subject: null, binding_revision: 0, revoked: false, enrollable: true },
      },
    ];
    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      const body = typeof init?.body === "string" && init.body ? (JSON.parse(init.body) as Record<string, unknown>) : {};
      calls.push({ method, path: url, body });
      if (url === "/api/v1/admin/devices" && method === "GET") return new Response(JSON.stringify({ devices }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects" && method === "GET") return new Response(JSON.stringify({ subjects }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects" && method === "POST") {
        const created: OwnerSubject = { owner_subject: "sub-once", label: String(body.label), revision: 1 };
        subjects = [...subjects, created];
        return new Response(JSON.stringify(created), { status: 201 });
      }
      if (url === "/api/v1/admin/devices/d-phone/owner" && method === "PUT") {
        putAttempts++;
        if (putAttempts === 1) return new Response(JSON.stringify({ code: "enrollment_conflict", error: "conflict" }), { status: 409 });
        const sub = String(body.owner_subject);
        devices = devices.map((d) => (d.id === "d-phone" ? { ...d, sharing_owner: { owner_subject: sub, binding_revision: 1, revoked: false, enrollable: false } } : d));
        return new Response(JSON.stringify({ credential_id: "d-phone", owner_subject: sub, binding_revision: 1, revoked: false }), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Devices />));
    await flush();

    await act(async () => findButton(rowOf("iPhone")!, "允许分享")!.click());
    await flush();
    await act(async () => findButton(dialog()!, "允许分享")!.click());
    await flush();

    // Dialog stays open after PUT failure, switched to the already-created subject.
    expect(dialog()).toBeTruthy();
    await act(async () => findButton(dialog()!, "允许分享")!.click());
    await flush();

    expect(calls.filter((c) => c.method === "POST" && c.path === "/api/v1/admin/owner-subjects")).toHaveLength(1);
    expect(calls.filter((c) => c.method === "PUT" && c.path === "/api/v1/admin/devices/d-phone/owner")).toHaveLength(2);
    expect(rowOf("iPhone")!.textContent).toContain("可分享");
  });

  it("lets the administrator pick an existing owner subject without creating a duplicate", async () => {
    const calls: RecordedCall[] = [];
    const subjects: OwnerSubject[] = [
      { owner_subject: "sub-1", label: "我", revision: 1 },
      { owner_subject: "sub-2", label: "工作", revision: 1 },
    ];
    let devices: Device[] = [
      {
        id: "d-web", name: "Chrome", kind: "other", role: "full",
        sharing_owner: { owner_subject: null, binding_revision: 0, revoked: false, enrollable: true },
      },
    ];
    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      const body = typeof init?.body === "string" && init.body ? (JSON.parse(init.body) as Record<string, unknown>) : {};
      calls.push({ method, path: url, body });
      if (url === "/api/v1/admin/devices" && method === "GET") return new Response(JSON.stringify({ devices }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects" && method === "GET") return new Response(JSON.stringify({ subjects }), { status: 200 });
      if (url === "/api/v1/admin/devices/d-web/owner" && method === "PUT") {
        const sub = String(body.owner_subject);
        devices = devices.map((d) => (d.id === "d-web" ? { ...d, sharing_owner: { owner_subject: sub, binding_revision: 1, revoked: false, enrollable: false } } : d));
        return new Response(JSON.stringify({ credential_id: "d-web", owner_subject: sub, binding_revision: 1, revoked: false }), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Devices />));
    await flush();

    await act(async () => findButton(rowOf("Chrome")!, "允许分享")!.click());
    await flush();

    const dlg = dialog()!;
    const workRadio = dlg.querySelector('input[type="radio"][value="sub-2"]') as HTMLInputElement;
    expect(workRadio).toBeTruthy();
    await act(async () => workRadio.click());
    await flush();

    await act(async () => findButton(dlg, "允许分享")!.click());
    await flush();

    expect(calls.some((c) => c.method === "POST" && c.path === "/api/v1/admin/owner-subjects")).toBe(false);
    const putOwner = calls.find((c) => c.method === "PUT" && c.path === "/api/v1/admin/devices/d-web/owner");
    expect(putOwner?.body.owner_subject).toBe("sub-2");
    expect(putOwner?.body.expected_revision).toBe(0);
    expect(rowOf("Chrome")!.textContent).toContain("工作");
  });

  it("requires explicit sign-out confirmation before withdrawing sharing enrollment", async () => {
    const calls: RecordedCall[] = [];
    const subjects: OwnerSubject[] = [{ owner_subject: "sub-1", label: "我", revision: 1 }];
    let devices: Device[] = [
      {
        id: "d-phone", name: "iPhone", kind: "phone", role: "full",
        sharing_owner: { owner_subject: "sub-1", binding_revision: 1, revoked: false, enrollable: false },
      },
    ];
    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      const body = typeof init?.body === "string" && init.body ? (JSON.parse(init.body) as Record<string, unknown>) : {};
      const headers = (init?.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });
      if (url === "/api/v1/admin/devices" && method === "GET") return new Response(JSON.stringify({ devices }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects" && method === "GET") return new Response(JSON.stringify({ subjects }), { status: 200 });
      if (url === "/api/v1/admin/devices/d-phone/owner" && method === "DELETE") {
        devices = [];
        return new Response(JSON.stringify({ credential_id: "d-phone", owner_subject: "sub-1", binding_revision: 2, revoked: true }), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Devices />));
    await flush();

    await act(async () => findButton(rowOf("iPhone")!, "撤销分享")!.click());
    await flush();

    // Must explain that the device will be signed out and must not delete before confirmation.
    const dlg = dialog()!;
    expect(dlg).toBeTruthy();
    expect(dlg.textContent).toContain("退出登录");
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);

    // Canceling leaves the device untouched.
    await act(async () => findButton(dlg, "取消")!.click());
    await flush();
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);

    // Reopening and confirming calls DELETE .../owner with expected_revision and CSRF.
    await act(async () => findButton(rowOf("iPhone")!, "撤销分享")!.click());
    await flush();
    await act(async () => findButton(dialog()!, "撤销并退出登录")!.click());
    await flush();

    const del = calls.find((c) => c.method === "DELETE" && c.path === "/api/v1/admin/devices/d-phone/owner");
    expect(del).toBeTruthy();
    expect(del!.csrf).toBe("csrf-tok");
    expect(del!.body.expected_revision).toBe(1);
    expect(String(del!.body.reason ?? "").length).toBeGreaterThan(0);
    expect(rowOf("iPhone")).toBeNull();
  });

  it("directs administrators to the primary hub on member hubs", async () => {
    share({
      mesh: {
        role: "member",
        center: { hub_id: "c1", name: "书房", online: true },
        term: 1,
        hubs: [],
      },
    });
    setTransport(async (url) => {
      if (url === "/api/v1/admin/devices" || url === "/api/v1/admin/owner-subjects") {
        return new Response(JSON.stringify({ code: "member_hub", error: "managed by primary" }), { status: 409 });
      }
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Devices />));
    await flush();

    expect(host.textContent).toContain("中心 hub");
    expect(host.textContent).toContain("允许分享");
    expect(findButton(host, "允许分享")).toBeUndefined();
  });

  it("falls back to per-device owner lookup on hubs that omit sharing_owner", async () => {
    const subjects: OwnerSubject[] = [{ owner_subject: "sub-legacy", label: "我", revision: 1 }];
    const devices: Device[] = [
      { id: "d-phone", name: "Legacy Phone", kind: "phone", role: "full" },
      { id: "d-web", name: "Legacy Browser", kind: "other", role: "full" },
    ];
    setTransport(async (url) => {
      if (url === "/api/v1/admin/devices") return new Response(JSON.stringify({ devices }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects") return new Response(JSON.stringify({ subjects }), { status: 200 });
      if (url === "/api/v1/admin/devices/d-phone/owner") return new Response(JSON.stringify({ credential_id: "d-phone", owner_subject: "sub-legacy", binding_revision: 1, revoked: false }), { status: 200 });
      if (url === "/api/v1/admin/devices/d-web/owner") return new Response(JSON.stringify({ credential_id: "d-web", owner_subject: null, binding_revision: 0, revoked: false }), { status: 200 });
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Devices />));
    await flush();

    expect(rowOf("Legacy Phone")!.textContent).toContain("可分享");
    expect(rowOf("Legacy Phone")!.textContent).toContain("我");
    expect(rowOf("Legacy Browser")!.textContent).toContain("未登记分享");
    expect(findButton(rowOf("Legacy Browser")!, "允许分享")).toBeTruthy();
  });

  it("shows automatic QR enrollment badge and approving device on Devices page", async () => {
    const subjects: OwnerSubject[] = [{ owner_subject: "sub-sole", label: "我", revision: 1 }];
    const devices: Device[] = [
      {
        id: "d-web-auto",
        name: "Work Browser",
        kind: "web",
        role: "full",
        sharing_owner: {
          owner_subject: "sub-sole",
          binding_revision: 1,
          revoked: false,
          enrollable: false,
          auto_enrolled: true,
          approved_by_device_name: "Owner iPhone",
        },
      },
    ];
    setTransport(async (url) => {
      if (url === "/api/v1/admin/devices") return new Response(JSON.stringify({ devices }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects") return new Response(JSON.stringify({ subjects }), { status: 200 });
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Devices />));
    await flush();

    const row = rowOf("Work Browser")!;
    expect(row).toBeTruthy();
    expect(row.textContent).toContain("可分享 · 我");
    expect(row.textContent).toContain("自动登记");
    expect(row.textContent).toContain("由「Owner iPhone」扫码批准");
  });
});
