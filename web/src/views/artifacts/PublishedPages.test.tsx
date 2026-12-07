// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { ArtifactDTO } from "../../lib/artifacts";
import { PublishedPages } from "./PublishedPages";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

function jsonResponse(body: unknown, status = 200) {
  return Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

const BASE_CONFIG = {
  enabled: true,
  public_origin: "https://pages.example.com",
  mode: "path",
  default_network: "standard",
  default_allow_downloads: false,
  default_expiry_days: 7,
  globally_paused: false,
  limits: {
    max_site_bytes: 20 * 1024 * 1024,
    max_file_bytes: 10 * 1024 * 1024,
    max_files_per_site: 200,
    max_active_per_owner: 50,
    max_versions_per_site: 20,
    max_pending_drafts_per_owner: 10,
    max_total_hub_bytes: 512 * 1024 * 1024,
  },
};

const ACTIVE_ARTIFACT: ArtifactDTO = {
  artifact_id: "art_1",
  title: "Weekly Dashboard",
  summary: "Interactive Q2 metrics",
  status: "active",
  expired: false,
  current_version: 2,
  revision: 5,
  network_level: "standard",
  allow_downloads: false,
  entry_path: "index.html",
  content_sha256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  total_bytes: 12480,
  file_count: 4,
  auto_update_enabled: true,
  auto_update_conversation: "conv_1",
  can_toggle_auto_update: true,
  expires_at: "2026-12-14T00:00:00Z",
  view_count: 18,
  created_at: "2026-12-01T10:00:00Z",
  updated_at: "2026-12-06T12:00:00Z",
};

const REVOKED_BY_ADMIN: ArtifactDTO = {
  artifact_id: "art_2",
  title: "Old Prototype",
  summary: "Deprecated demo",
  status: "revoked",
  expired: false,
  current_version: 1,
  revision: 3,
  network_level: "open",
  allow_downloads: true,
  entry_path: "index.html",
  content_sha256: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
  total_bytes: 4096,
  file_count: 2,
  auto_update_enabled: false,
  can_toggle_auto_update: false,
  view_count: 7,
  revoked_at: "2026-12-05T08:00:00Z",
  revoked_by_kind: "admin",
  revoked_reason: "Policy review required",
  created_at: "2026-12-01T08:00:00Z",
  updated_at: "2026-12-05T08:00:00Z",
};

const EXPIRED_ARTIFACT: ArtifactDTO = {
  artifact_id: "art_3",
  title: "Expired Notes",
  status: "active",
  expired: true,
  current_version: 1,
  revision: 2,
  network_level: "offline",
  allow_downloads: false,
  entry_path: "index.html",
  content_sha256: "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
  total_bytes: 1024,
  file_count: 1,
  auto_update_enabled: false,
  can_toggle_auto_update: false,
  expires_at: "2026-12-02T00:00:00Z",
  view_count: 3,
  created_at: "2026-12-01T00:00:00Z",
  updated_at: "2026-12-01T00:00:00Z",
};

let host: HTMLDivElement;
let root: Root;

async function flush() {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

beforeEach(() => {
  localStorage.clear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("PublishedPages", () => {
  it("shows an unconfigured notice when publishing is disabled on the hub", async () => {
    vi.stubGlobal("fetch", vi.fn((input: string) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/artifacts/config") return jsonResponse({ ...BASE_CONFIG, enabled: false, public_origin: "" });
      return jsonResponse({});
    }));

    act(() => root.render(<PublishedPages />));
    await flush();

    expect(host.textContent).toContain(t("artifacts.disabled_title"));
  });

  it("renders list, globally paused banner, admin revoke reason, search, and status filter", async () => {
    vi.stubGlobal("fetch", vi.fn((input: string) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/artifacts/config") return jsonResponse({ ...BASE_CONFIG, globally_paused: true });
      if (url.pathname === "/api/v1/artifacts") {
        return jsonResponse({ artifacts: [ACTIVE_ARTIFACT, REVOKED_BY_ADMIN, EXPIRED_ARTIFACT], globally_paused: true });
      }
      if (url.pathname === "/api/v1/artifact-drafts") return jsonResponse({ drafts: [] });
      return jsonResponse({});
    }));

    act(() => root.render(<PublishedPages />));
    await flush();

    expect(host.textContent).toContain(t("artifacts.paused_banner"));
    expect(host.textContent).toContain("Weekly Dashboard");
    expect(host.textContent).toContain("Old Prototype");
    expect(host.textContent).toContain("Policy review required");
    expect(host.textContent).toContain("Expired Notes");

    // Filter to Revoked
    const revokedBtn = host.querySelector<HTMLButtonElement>('[data-filter-status="revoked"]')!;
    act(() => revokedBtn.click());
    await flush();
    expect(host.textContent).toContain("Old Prototype");
    expect(host.textContent).not.toContain("Weekly Dashboard");

    // Back to All and search
    const allBtn = host.querySelector<HTMLButtonElement>('[data-filter-status="all"]')!;
    act(() => allBtn.click());
    await flush();
    const search = host.querySelector<HTMLInputElement>(`input[placeholder="${t("artifacts.search_placeholder")}"]`)!;
    act(() => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setter.call(search, "Dashboard");
      search.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    expect(host.textContent).toContain("Weekly Dashboard");
    expect(host.textContent).not.toContain("Old Prototype");
  });

  it("copies public link via GET /link and surfaces link_key_unavailable clearly", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });

    let failKey = false;
    vi.stubGlobal("fetch", vi.fn((input: string) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/artifacts/config") return jsonResponse(BASE_CONFIG);
      if (url.pathname === "/api/v1/artifacts") return jsonResponse({ artifacts: [ACTIVE_ARTIFACT], globally_paused: false });
      if (url.pathname === "/api/v1/artifact-drafts") return jsonResponse({ drafts: [] });
      if (url.pathname === "/api/v1/artifacts/art_1/link") {
        if (failKey) return jsonResponse({ code: "link_key_unavailable", error: "key unavailable" }, 409);
        return jsonResponse({ url: "https://pages.example.com/s/tok_abc123/" });
      }
      return jsonResponse({});
    }));

    act(() => root.render(<PublishedPages />));
    await flush();

    const copyBtn = host.querySelector<HTMLButtonElement>('[data-action="copy-link"][data-artifact-id="art_1"]')!;
    act(() => copyBtn.click());
    await flush();
    expect(writeText).toHaveBeenCalledWith("https://pages.example.com/s/tok_abc123/");

    failKey = true;
    act(() => copyBtn.click());
    await flush();
    expect(host.textContent).toContain(t("artifacts.link_key_unavailable"));
  });

  it("extends expiry, disables auto-update, rolls back a version, revokes, and republishes", async () => {
    const requests: { method: string; path: string; body?: unknown }[] = [];
    let current: ArtifactDTO = { ...ACTIVE_ARTIFACT };

    vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      const method = (init?.method ?? "GET").toUpperCase();
      const body = typeof init?.body === "string" && init.body ? JSON.parse(init.body) : undefined;
      requests.push({ method, path: url.pathname, body });

      if (url.pathname === "/api/v1/artifacts/config") return jsonResponse(BASE_CONFIG);
      if (url.pathname === "/api/v1/artifacts" && method === "GET") return jsonResponse({ artifacts: [current], globally_paused: false });
      if (url.pathname === "/api/v1/artifact-drafts") return jsonResponse({ drafts: [] });
      if (url.pathname === "/api/v1/artifacts/art_1" && method === "PATCH") {
        const patch = body as { expected_revision: number; expires_in_days?: number; auto_update_enabled?: boolean };
        current = {
          ...current,
          revision: current.revision + 1,
          ...(patch.expires_in_days !== undefined ? { expires_at: patch.expires_in_days === 0 ? undefined : "2027-01-05T00:00:00Z" } : {}),
          ...(patch.auto_update_enabled !== undefined ? { auto_update_enabled: patch.auto_update_enabled } : {}),
        };
        return jsonResponse({ artifact: current });
      }
      if (url.pathname === "/api/v1/artifacts/art_1/versions" && method === "GET") {
        return jsonResponse({
          versions: [
            { version: 2, title: "Weekly Dashboard", network_level: "standard", allow_downloads: false, content_sha256: "aaa", total_bytes: 12480, file_count: 4, by_kind: "auto_update", created_at: "2026-12-06T12:00:00Z" },
            { version: 1, title: "Weekly Dashboard", network_level: "standard", allow_downloads: false, content_sha256: "111", total_bytes: 10240, file_count: 3, by_kind: "owner", created_at: "2026-12-01T10:00:00Z" },
          ],
        });
      }
      if (url.pathname === "/api/v1/artifacts/art_1/restore" && method === "POST") {
        current = { ...current, current_version: 3, revision: current.revision + 1, auto_update_enabled: false };
        return jsonResponse({ artifact: current });
      }
      if (url.pathname === "/api/v1/artifacts/art_1" && method === "DELETE") {
        current = { ...current, status: "revoked", revision: current.revision + 1, auto_update_enabled: false, revoked_at: "2026-12-06T13:00:00Z", revoked_by_kind: "owner" };
        return jsonResponse({ artifact: current });
      }
      if (url.pathname === "/api/v1/artifacts/art_1/republish" && method === "POST") {
        current = { ...current, status: "active", expired: false, revision: current.revision + 1, url: "https://pages.example.com/s/new_tok_999/" };
        return jsonResponse({ artifact: current });
      }
      return jsonResponse({});
    }));

    act(() => root.render(<PublishedPages />));
    await flush();

    // 1) Extend to 30 days
    const extend30 = host.querySelector<HTMLButtonElement>('[data-action="extend-30"][data-artifact-id="art_1"]')!;
    act(() => extend30.click());
    await flush();
    expect(requests.some((r) => r.method === "PATCH" && r.path === "/api/v1/artifacts/art_1" && (r.body as { expires_in_days?: number }).expires_in_days === 30 && (r.body as { expected_revision?: number }).expected_revision === 5)).toBe(true);

    // 2) Turn auto-update off
    const disableAuto = host.querySelector<HTMLButtonElement>('[data-action="disable-auto-update"][data-artifact-id="art_1"]')!;
    act(() => disableAuto.click());
    await flush();
    expect(requests.some((r) => r.method === "PATCH" && r.path === "/api/v1/artifacts/art_1" && (r.body as { auto_update_enabled?: boolean }).auto_update_enabled === false && (r.body as { expected_revision?: number }).expected_revision === 6)).toBe(true);

    // 3) Open versions and restore v1
    const versionsBtn = host.querySelector<HTMLButtonElement>('[data-action="versions"][data-artifact-id="art_1"]')!;
    act(() => versionsBtn.click());
    await flush();
    const restoreV1 = host.querySelector<HTMLButtonElement>('[data-action="restore-version"][data-version="1"]')!;
    act(() => restoreV1.click());
    await flush();
    expect(requests.some((r) => r.method === "POST" && r.path === "/api/v1/artifacts/art_1/restore" && (r.body as { version?: number; expected_revision?: number }).version === 1 && (r.body as { expected_revision?: number }).expected_revision === 7)).toBe(true);
    expect(host.textContent).toContain("v3");

    // 4) Revoke (inline two-step confirm)
    const revokeBtn = host.querySelector<HTMLButtonElement>('[data-action="revoke"][data-artifact-id="art_1"]')!;
    act(() => revokeBtn.click());
    await flush();
    const confirmRevoke = host.querySelector<HTMLButtonElement>('[data-action="confirm-revoke"][data-artifact-id="art_1"]')!;
    act(() => confirmRevoke.click());
    await flush();
    expect(requests.some((r) => r.method === "DELETE" && r.path === "/api/v1/artifacts/art_1")).toBe(true);

    // 5) Republish revoked page
    const republishBtn = host.querySelector<HTMLButtonElement>('[data-action="republish"][data-artifact-id="art_1"]')!;
    act(() => republishBtn.click());
    await flush();
    expect(requests.some((r) => r.method === "POST" && r.path === "/api/v1/artifacts/art_1/republish")).toBe(true);
    expect(host.textContent).toContain("https://pages.example.com/s/new_tok_999/");
  });

  it("opens preview on the separate publishing origin without allow-same-origin", async () => {
    vi.stubGlobal("fetch", vi.fn((input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      const method = (init?.method ?? "GET").toUpperCase();
      if (url.pathname === "/api/v1/artifacts/config") return jsonResponse(BASE_CONFIG);
      if (url.pathname === "/api/v1/artifacts") return jsonResponse({ artifacts: [ACTIVE_ARTIFACT], globally_paused: false });
      if (url.pathname === "/api/v1/artifact-drafts") return jsonResponse({ drafts: [] });
      if (url.pathname === "/api/v1/artifacts/art_1/preview-token" && method === "POST") {
        return jsonResponse({ preview_url: "https://pages.example.com/p/prev_tok_1/", expires_at: "2026-12-06T12:05:00Z" });
      }
      return jsonResponse({});
    }));

    act(() => root.render(<PublishedPages />));
    await flush();

    const previewBtn = host.querySelector<HTMLButtonElement>('[data-action="preview"][data-artifact-id="art_1"]')!;
    act(() => previewBtn.click());
    await flush();

    const iframe = document.body.querySelector<HTMLIFrameElement>('iframe[data-artifact-preview-frame]');
    expect(iframe).not.toBeNull();
    expect(iframe?.getAttribute("src")).toBe("https://pages.example.com/p/prev_tok_1/");
    const sandbox = iframe?.getAttribute("sandbox") ?? "";
    expect(sandbox).toContain("allow-scripts");
    expect(sandbox).not.toContain("allow-same-origin");
    expect(iframe?.getAttribute("referrerpolicy")).toBe("no-referrer");
  });

  it("supports direct HTML draft creation, preview, and confirmed publish", async () => {
    const requests: { method: string; path: string; body?: unknown }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      const method = (init?.method ?? "GET").toUpperCase();
      const body = typeof init?.body === "string" && init.body ? JSON.parse(init.body) : undefined;
      requests.push({ method, path: url.pathname, body });

      if (url.pathname === "/api/v1/artifacts/config") return jsonResponse(BASE_CONFIG);
      if (url.pathname === "/api/v1/artifacts") return jsonResponse({ artifacts: [], globally_paused: false });
      if (url.pathname === "/api/v1/artifact-drafts" && method === "GET") return jsonResponse({ drafts: [] });
      if (url.pathname === "/api/v1/artifact-drafts" && method === "POST") {
        return jsonResponse({
          draft: {
            draft_id: "drf_upload_1",
            source_kind: "owner_upload",
            allow_auto_update_opt_in: false,
            status: "pending",
            title: "My Static Site",
            network_level: "standard",
            allow_downloads: false,
            entry_path: "index.html",
            content_sha256: "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",
            total_bytes: 512,
            file_count: 1,
            warnings: [{ kind: "secret_suspected", file: "index.html", line: 4, snippet: "sk_live_****" }],
            suggested_expiry_days: 7,
            revision: 1,
            expires_at: "2026-12-13T00:00:00Z",
            created_at: "2026-12-06T00:00:00Z",
            updated_at: "2026-12-06T00:00:00Z",
          },
          preview_url: "https://pages.example.com/p/upload_prev_1/",
        }, 201);
      }
      if (url.pathname === "/api/v1/artifact-drafts/drf_upload_1/publish" && method === "POST") {
        return jsonResponse({
          artifact: {
            ...ACTIVE_ARTIFACT,
            artifact_id: "art_new_1",
            title: "My Static Site",
            url: "https://pages.example.com/s/live_site_1/",
          },
        });
      }
      return jsonResponse({});
    }));

    act(() => root.render(<PublishedPages />));
    await flush();

    const uploadBtn = host.querySelector<HTMLButtonElement>('[data-action="open-upload"]')!;
    act(() => uploadBtn.click());
    await flush();

    const titleInput = document.body.querySelector<HTMLInputElement>('[data-upload-title]')!;
    const htmlInput = document.body.querySelector<HTMLTextAreaElement>('[data-upload-html]')!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(titleInput, "My Static Site");
      titleInput.dispatchEvent(new Event("input", { bubbles: true }));
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(htmlInput, "<!doctype html><h1>Hello</h1>");
      htmlInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();

    const createDraftBtn = document.body.querySelector<HTMLButtonElement>('[data-action="create-draft"]')!;
    act(() => createDraftBtn.click());
    await flush();

    // Preview step shows warning + sandboxed iframe on publishing origin
    expect(document.body.textContent).toContain("sk_live_****");
    const iframe = document.body.querySelector<HTMLIFrameElement>('iframe[data-artifact-preview-frame]');
    expect(iframe?.getAttribute("src")).toBe("https://pages.example.com/p/upload_prev_1/");
    expect(iframe?.getAttribute("sandbox")).not.toContain("allow-same-origin");

    const confirmPublishBtn = document.body.querySelector<HTMLButtonElement>('[data-action="confirm-draft-publish"]')!;
    act(() => confirmPublishBtn.click());
    await flush();

    const publishReq = requests.find((r) => r.method === "POST" && r.path === "/api/v1/artifact-drafts/drf_upload_1/publish");
    expect(publishReq?.body).toMatchObject({
      expected_revision: 1,
      content_sha256: "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",
      confirmed: true,
      expires_in_days: 7,
      auto_update: false,
    });
    expect(document.body.textContent).toContain("https://pages.example.com/s/live_site_1/");
  });

  it("offers permanent delete only for revoked pages with irreversible confirmation dialog", async () => {
    const requests: { method: string; path: string; body?: unknown }[] = [];
    let list = [ACTIVE_ARTIFACT, REVOKED_BY_ADMIN, EXPIRED_ARTIFACT];
    let drafts = [
      {
        draft_id: "drf_target_revoked",
        source_kind: "assistant_tool",
        allow_auto_update_opt_in: false,
        target_artifact_id: "art_2",
        status: "pending",
        title: "Pending Update For Old Prototype",
        network_level: "open",
        allow_downloads: true,
        entry_path: "index.html",
        content_sha256: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
        total_bytes: 512,
        file_count: 1,
        warnings: [],
        suggested_expiry_days: 7,
        revision: 1,
        expires_at: "2026-12-20T00:00:00Z",
        created_at: "2026-12-06T00:00:00Z",
        updated_at: "2026-12-06T00:00:00Z",
      },
    ];

    vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      const method = (init?.method ?? "GET").toUpperCase();
      const body = typeof init?.body === "string" && init.body ? JSON.parse(init.body) : undefined;
      requests.push({ method, path: url.pathname, body });

      if (url.pathname === "/api/v1/artifacts/config") return jsonResponse(BASE_CONFIG);
      if (url.pathname === "/api/v1/artifacts" && method === "GET") return jsonResponse({ artifacts: list, globally_paused: false });
      if (url.pathname === "/api/v1/artifact-drafts" && method === "GET") return jsonResponse({ drafts });
      if (url.pathname === "/api/v1/artifacts/art_2/permanent-delete" && method === "POST") {
        list = list.filter((a) => a.artifact_id !== "art_2");
        drafts = drafts.filter((d) => d.target_artifact_id !== "art_2");
        return jsonResponse({ artifact_id: "art_2", deleted: true, audit_id: "17" });
      }
      return jsonResponse({});
    }));

    act(() => root.render(<PublishedPages />));
    await flush();

    // Permanent delete appears ONLY on the revoked page (art_2), never on active (art_1) or expired (art_3).
    expect(host.querySelector('[data-action="permanent-delete"][data-artifact-id="art_1"]')).toBeNull();
    expect(host.querySelector('[data-action="permanent-delete"][data-artifact-id="art_3"]')).toBeNull();
    const deleteBtn = host.querySelector<HTMLButtonElement>('[data-action="permanent-delete"][data-artifact-id="art_2"]');
    expect(deleteBtn).not.toBeNull();

    // Clicking opens confirmation dialog explaining deletion cannot be undone and link cannot be republished.
    act(() => deleteBtn!.click());
    await flush();

    const dialog = document.body.querySelector('[role="dialog"]');
    expect(dialog).not.toBeNull();
    expect(dialog?.textContent).toContain("Old Prototype");
    expect(dialog?.textContent).toContain(t("artifacts.permanent_delete_dialog_body", { title: "Old Prototype" }));

    // Confirm sends POST /permanent-delete with expected_revision and removes both page and targeting draft.
    const confirmBtn = document.body.querySelector<HTMLButtonElement>('[data-action="confirm-permanent-delete"]')!;
    act(() => confirmBtn.click());
    await flush();

    const deleteReq = requests.find((r) => r.method === "POST" && r.path === "/api/v1/artifacts/art_2/permanent-delete");
    expect(deleteReq?.body).toEqual({ expected_revision: 3 });
    expect(host.textContent).not.toContain("Old Prototype");
    expect(host.textContent).not.toContain("Pending Update For Old Prototype");
    expect(host.textContent).toContain("Weekly Dashboard");
  });

  it("displays Agent session provenance and session links on published pages and pending drafts", async () => {
    const agentArtifact: ArtifactDTO = {
      ...ACTIVE_ARTIFACT,
      artifact_id: "art_agent_1",
      title: "Agent Demo Site",
      source_kind: "agent_session",
      source_machine_id: "mac-studio",
      source_machine_name: "Studio Mac",
      source_session_id: "ag-42",
      source_session_title: "Build Demo Site",
      source_todo_id: "todo_7",
      source_todo_title: "Publish Demo",
      auto_update_source_kind: "agent_session",
      auto_update_machine_id: "mac-studio",
      auto_update_conversation: "ag-42",
    };
    const agentDraft = {
      draft_id: "drf_agent_1",
      source_kind: "agent_session",
      source_machine_id: "mac-studio",
      source_machine_name: "Studio Mac",
      source_session_id: "ag-42",
      source_session_title: "Build Demo Site",
      source_todo_id: "todo_7",
      source_todo_title: "Publish Demo",
      allow_auto_update_opt_in: true,
      status: "pending",
      title: "Draft From Agent",
      summary: "Ready for review",
      network_level: "standard",
      allow_downloads: false,
      entry_path: "index.html",
      content_sha256: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
      total_bytes: 1024,
      file_count: 1,
      warnings: [],
      suggested_expiry_days: 7,
      revision: 1,
      expires_at: "2026-12-13T00:00:00Z",
      created_at: "2026-12-06T00:00:00Z",
      updated_at: "2026-12-06T00:00:00Z",
    };

    vi.stubGlobal("fetch", vi.fn(async (input: string) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/artifacts/config") return jsonResponse(BASE_CONFIG);
      if (url.pathname === "/api/v1/artifacts") return jsonResponse({ artifacts: [agentArtifact], globally_paused: false });
      if (url.pathname === "/api/v1/artifact-drafts") return jsonResponse({ drafts: [agentDraft] });
      if (url.pathname === "/api/v1/artifact-drafts/drf_agent_1") {
        return jsonResponse({ draft: agentDraft, preview_url: "https://pages.example.com/p/ag_prev_1/" });
      }
      return jsonResponse({});
    }));

    act(() => root.render(<PublishedPages />));
    await flush();

    const origins = host.querySelectorAll('[data-artifact-origin="agent_session"]');
    expect(origins.length).toBe(2);
    for (const el of origins) {
      expect(el.textContent).toContain("Build Demo Site");
      expect(el.textContent).toContain("Studio Mac");
      expect(el.textContent).toContain("Publish Demo");
      const link = el.querySelector<HTMLAnchorElement>('[data-artifact-origin-session]');
      expect(link?.getAttribute("href")).toContain("/mac-studio/ag-42");
    }

    // Opening the pending draft review dialog shows Agent provenance and Agent auto-update wording.
    const reviewBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes(t("artifacts.review_draft")))!;
    act(() => reviewBtn.click());
    await flush();

    expect(document.body.textContent).toContain(t("artifacts.auto_update_opt_in_agent"));
  });
});
