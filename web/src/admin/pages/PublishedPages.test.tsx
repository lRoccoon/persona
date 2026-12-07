// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({
    matches: false,
    media,
    addEventListener() {},
    removeEventListener() {},
  })) as typeof window.matchMedia;
});
vi.mock("../../ui/atoms", async (original) => ({
  ...(await original<typeof import("../../ui/atoms")>()),
  toast: vi.fn(),
}));
import { initI18n, t } from "../../i18n";
import { setCsrf, setTransport } from "../api";
import { adminCatalog } from "../catalog";
import { share } from "../store";
import type { AdminArtifactsListResponse } from "../types";
import { PublishedPages } from "./PublishedPages";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface RecordedCall {
  method: string;
  path: string;
  body?: Record<string, unknown>;
  csrf?: string;
}

const SAMPLE_LIST: AdminArtifactsListResponse = {
  enabled: true,
  public_origin: "https://pages.example.com",
  mode: "path",
  default_network: "standard",
  paused: false,
  pause_reason: "",
  pause_updated_at: null as string | null,
  storage_bytes: 1_572_864,
  blob_count: 14,
  limits: {
    max_site_bytes: 20_971_520,
    max_file_bytes: 10_485_760,
    max_files_per_site: 200,
    max_active_per_owner: 50,
    max_versions_per_site: 20,
    max_pending_drafts_per_owner: 10,
    max_total_hub_bytes: 536_870_912,
  },
  artifacts: [
    {
      artifact_id: "art_1",
      owner_subject: "sub_alice",
      owner_label: "Alice",
      title: "Q2 Status Board",
      status: "active",
      expired: false,
      current_version: 3,
      revision: 6,
      network_level: "standard",
      allow_downloads: false,
      total_bytes: 42_000,
      file_count: 5,
      auto_update_enabled: true,
      view_count: 31,
      expires_at: "2026-12-14T00:00:00Z",
      created_at: "2026-12-01T10:00:00Z",
      updated_at: "2026-12-06T12:00:00Z",
    },
    {
      artifact_id: "art_2",
      owner_subject: "sub_bob",
      owner_label: "Bob",
      title: "Open Network Tool",
      status: "active",
      expired: false,
      current_version: 1,
      revision: 2,
      network_level: "open",
      allow_downloads: true,
      total_bytes: 18_400,
      file_count: 2,
      auto_update_enabled: false,
      view_count: 8,
      expires_at: null,
      created_at: "2026-12-02T09:00:00Z",
      updated_at: "2026-12-02T09:00:00Z",
    },
    {
      artifact_id: "art_3",
      owner_subject: "sub_alice",
      owner_label: "Alice",
      title: "Revoked Draft Demo",
      status: "revoked",
      expired: false,
      current_version: 1,
      revision: 3,
      network_level: "offline",
      allow_downloads: false,
      total_bytes: 4_096,
      file_count: 1,
      auto_update_enabled: false,
      view_count: 2,
      revoked_at: "2026-12-05T15:00:00Z",
      revoked_by_kind: "admin",
      revoked_reason: "Prior audit takedown",
      created_at: "2026-12-01T08:00:00Z",
      updated_at: "2026-12-05T15:00:00Z",
    },
  ],
};

let host: HTMLDivElement;
let root: Root;

async function flush() {
  for (let i = 0; i < 12; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

function jsonResponse(body: unknown, status = 200) {
  return Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

beforeEach(async () => {
  await initI18n("en", adminCatalog);
  setCsrf("csrf-admin-1");
  share({ mesh: { role: "center", peers: [] } as never });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

describe("Admin PublishedPages", () => {
  it("renders unconfigured notice when artifacts.public_origin is not set", async () => {
    setTransport((url) => {
      if (url === "/api/v1/admin/artifacts") {
        return jsonResponse({ ...SAMPLE_LIST, enabled: false, public_origin: "", artifacts: [] });
      }
      return jsonResponse({});
    });

    act(() => root.render(<PublishedPages />));
    await flush();

    expect(host.textContent).toContain(t("admin-pages-published.disabled_title"));
  });

  it("shows member-hub read-only notice on member_hub 409", async () => {
    setTransport(() => jsonResponse({ code: "member_hub", error: "managed by center" }, 409));

    act(() => root.render(<PublishedPages />));
    await flush();

    expect(host.textContent).toContain(t("admin-pages-published.member_detail"));
  });

  it("renders tokenless inventory without exposing any public links, and pauses/resumes globally", async () => {
    const calls: RecordedCall[] = [];
    let state = structuredClone(SAMPLE_LIST);

    setTransport((url, init) => {
      const method = (init.method ?? "GET").toUpperCase();
      const body = typeof init.body === "string" && init.body ? JSON.parse(init.body) : undefined;
      const headers = (init.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });

      if (url === "/api/v1/admin/artifacts" && method === "GET") {
        return jsonResponse(state);
      }
      if (url === "/api/v1/admin/artifacts/pause" && method === "PUT") {
        const paused = Boolean(body?.paused);
        const reason = String(body?.reason ?? "");
        const updatedAt = "2026-12-06T20:00:00Z";
        state = { ...state, paused, pause_reason: reason, pause_updated_at: updatedAt };
        return jsonResponse({ paused, pause_reason: reason, pause_updated_at: updatedAt });
      }
      return jsonResponse({});
    });

    act(() => root.render(<PublishedPages />));
    await flush();

    expect(host.textContent).toContain("Q2 Status Board");
    expect(host.textContent).toContain("Alice");
    expect(host.textContent).toContain("Open Network Tool");
    expect(host.textContent).toContain("Prior audit takedown");
    expect(host.textContent).toContain(t("admin-pages-published.no_links_note"));
    // Privacy invariant: zero published site links (/s/) or preview links (/p/) anywhere in DOM.
    expect(host.innerHTML).not.toContain("/s/");
    expect(host.innerHTML).not.toContain("/p/");

    // Pause all public pages with a reason
    const pauseBtn = host.querySelector<HTMLButtonElement>('[data-action="open-pause"]')!;
    act(() => pauseBtn.click());
    await flush();

    const reasonInput = document.body.querySelector<HTMLInputElement | HTMLTextAreaElement>('[role="dialog"] input, [role="dialog"] textarea')!;
    act(() => {
      const proto = reasonInput instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
      Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(reasonInput, "Emergency maintenance");
      reasonInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();

    const confirmPause = document.body.querySelector<HTMLButtonElement>('[data-action="confirm-pause"]')!;
    act(() => confirmPause.click());
    await flush();

    const pauseCall = calls.find((c) => c.path === "/api/v1/admin/artifacts/pause" && c.method === "PUT");
    expect(pauseCall).toEqual({
      method: "PUT",
      path: "/api/v1/admin/artifacts/pause",
      body: { paused: true, reason: "Emergency maintenance" },
      csrf: "csrf-admin-1",
    });
    expect(host.textContent).toContain("Emergency maintenance");

    // Resume publishing
    const resumeBtn = host.querySelector<HTMLButtonElement>('[data-action="resume-publishing"]')!;
    act(() => resumeBtn.click());
    await flush();

    const resumeCall = calls.filter((c) => c.path === "/api/v1/admin/artifacts/pause")[1];
    expect(resumeCall?.body).toEqual({ paused: false, reason: "" });
  });

  it("forces an active page offline only when a non-empty reason is supplied", async () => {
    const calls: RecordedCall[] = [];
    let state = structuredClone(SAMPLE_LIST);

    setTransport((url, init) => {
      const method = (init.method ?? "GET").toUpperCase();
      const body = typeof init.body === "string" && init.body ? JSON.parse(init.body) : undefined;
      const headers = (init.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });

      if (url === "/api/v1/admin/artifacts" && method === "GET") return jsonResponse(state);
      if (url === "/api/v1/admin/artifacts/art_2/revoke" && method === "POST") {
        const reason = String(body?.reason ?? "");
        state = {
          ...state,
          artifacts: state.artifacts.map((a) =>
            a.artifact_id === "art_2"
              ? { ...a, status: "revoked", revoked_by_kind: "admin", revoked_reason: reason, revoked_at: "2026-12-06T20:10:00Z" }
              : a,
          ),
        };
        return jsonResponse({ artifact_id: "art_2", status: "revoked", reason });
      }
      return jsonResponse({});
    });

    act(() => root.render(<PublishedPages />));
    await flush();

    const forceOfflineBtn = host.querySelector<HTMLButtonElement>('[data-action="force-offline"][data-artifact-id="art_2"]')!;
    act(() => forceOfflineBtn.click());
    await flush();

    // Confirm button must be disabled while reason is blank
    const confirmRevoke = document.body.querySelector<HTMLButtonElement>('[data-action="confirm-force-offline"]')!;
    expect(confirmRevoke.disabled).toBe(true);

    const reasonInput = document.body.querySelector<HTMLInputElement | HTMLTextAreaElement>('[role="dialog"] input, [role="dialog"] textarea')!;
    act(() => {
      const proto = reasonInput instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
      Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(reasonInput, "Leaked internal report");
      reasonInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();

    expect(confirmRevoke.disabled).toBe(false);
    act(() => confirmRevoke.click());
    await flush();

    const revokeCall = calls.find((c) => c.path === "/api/v1/admin/artifacts/art_2/revoke");
    expect(revokeCall).toEqual({
      method: "POST",
      path: "/api/v1/admin/artifacts/art_2/revoke",
      body: { reason: "Leaked internal report" },
      csrf: "csrf-admin-1",
    });
    expect(host.textContent).toContain("Leaked internal report");
  });

  it("permanently deletes a revoked page only with a non-empty reason and expected_revision", async () => {
    const calls: RecordedCall[] = [];
    let state = structuredClone(SAMPLE_LIST);

    setTransport((url, init) => {
      const method = (init.method ?? "GET").toUpperCase();
      const body = typeof init.body === "string" && init.body ? JSON.parse(init.body) : undefined;
      const headers = (init.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });

      if (url === "/api/v1/admin/artifacts" && method === "GET") return jsonResponse(state);
      if (url === "/api/v1/admin/artifacts/art_3/permanent-delete" && method === "POST") {
        const reason = String(body?.reason ?? "");
        state = {
          ...state,
          artifacts: state.artifacts.filter((a) => a.artifact_id !== "art_3"),
        };
        return jsonResponse({
          artifact_id: "art_3",
          deleted: true,
          reason,
          audit_id: "99",
          notified_credentials: 1,
        });
      }
      return jsonResponse({});
    });

    act(() => root.render(<PublishedPages />));
    await flush();

    // Permanent delete is shown ONLY on already-revoked art_3, never on active art_1 or art_2.
    expect(host.querySelector('[data-action="permanent-delete"][data-artifact-id="art_1"]')).toBeNull();
    expect(host.querySelector('[data-action="permanent-delete"][data-artifact-id="art_2"]')).toBeNull();
    const deleteBtn = host.querySelector<HTMLButtonElement>('[data-action="permanent-delete"][data-artifact-id="art_3"]');
    expect(deleteBtn).not.toBeNull();

    act(() => deleteBtn!.click());
    await flush();

    const dialog = document.body.querySelector('[role="dialog"]');
    expect(dialog?.textContent).toContain("Revoked Draft Demo");
    expect(dialog?.textContent).toContain("Alice");

    // Confirm button stays disabled until a non-empty reason is entered.
    const confirmBtn = document.body.querySelector<HTMLButtonElement>('[data-action="confirm-permanent-delete"]')!;
    expect(confirmBtn.disabled).toBe(true);

    const reasonInput = document.body.querySelector<HTMLInputElement | HTMLTextAreaElement>('[role="dialog"] input, [role="dialog"] textarea')!;
    act(() => {
      const proto = reasonInput instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
      Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(reasonInput, "Retention cleanup");
      reasonInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();

    expect(confirmBtn.disabled).toBe(false);
    act(() => confirmBtn.click());
    await flush();

    const deleteCall = calls.find((c) => c.path === "/api/v1/admin/artifacts/art_3/permanent-delete");
    expect(deleteCall).toEqual({
      method: "POST",
      path: "/api/v1/admin/artifacts/art_3/permanent-delete",
      body: { expected_revision: 3, reason: "Retention cleanup" },
      csrf: "csrf-admin-1",
    });
    expect(host.textContent).not.toContain("Revoked Draft Demo");
    expect(host.textContent).toContain("Q2 Status Board");
  });
});
