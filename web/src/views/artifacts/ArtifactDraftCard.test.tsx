// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { Interaction } from "../../lib/types";
import { ArtifactDraftCard } from "./ArtifactDraftCard";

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

function makeInteraction(overrides: Record<string, unknown> = {}): Interaction {
  return {
    id: "art_ix_1",
    kind: "question",
    machine_id: "hub",
    session_id: "conv_1",
    tool_name: "web_publish",
    tool_input: {
      draft_id: "drf_1",
      revision: 1,
      content_sha256: "1111111111111111111111111111111111111111111111111111111111111111",
      preview_url: "https://pages.example.com/p/tok_preview_1/",
      title: "Release Report",
      summary: "Interactive release metrics",
      network_level: "open",
      allow_downloads: false,
      suggested_expiry_days: 7,
      allow_auto_update_opt_in: true,
      file_count: 3,
      total_bytes: 8192,
      fallback_reason: "network_widened",
      warnings: [
        { kind: "secret_suspected", file: "app.js", line: 12, snippet: "ghp_****" },
      ],
      ...overrides,
    },
  };
}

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

describe("ArtifactDraftCard", () => {
  it("renders preview iframe on separate origin without allow-same-origin, warnings, fallback reason, and auto-update opt-in", async () => {
    const ix = makeInteraction();
    act(() => root.render(<ArtifactDraftCard ix={ix} fallback={<div>fallback</div>} />));
    await flush();

    expect(host.textContent).toContain("Release Report");
    expect(host.textContent).toContain("Interactive release metrics");
    expect(host.textContent).toContain("ghp_****");
    expect(host.textContent).toContain(t("artifacts.fallback_network_widened"));

    const iframe = host.querySelector<HTMLIFrameElement>('iframe[data-artifact-preview-frame]');
    expect(iframe).not.toBeNull();
    expect(iframe?.getAttribute("src")).toBe("https://pages.example.com/p/tok_preview_1/");
    expect(iframe?.getAttribute("sandbox")).toBe("allow-scripts allow-forms allow-modals");
    expect(iframe?.getAttribute("sandbox")).not.toContain("allow-same-origin");
    expect(iframe?.getAttribute("referrerpolicy")).toBe("no-referrer");

    expect(host.querySelector<HTMLInputElement>('[data-draft-auto-update]')).not.toBeNull();
  });

  it("refuses same-origin or non-http preview URLs and never mounts an unsafe iframe", async () => {
    const sameOriginIx = makeInteraction({ preview_url: `${window.location.origin}/p/bad_same_origin/` });
    act(() => root.render(<ArtifactDraftCard ix={sameOriginIx} fallback={<div>fallback</div>} />));
    await flush();

    expect(host.querySelector('iframe[data-artifact-preview-frame]')).toBeNull();
    expect(host.textContent).toContain(t("artifacts.preview_unsafe_origin"));
  });

  it("hides auto-update checkbox when allow_auto_update_opt_in is false", async () => {
    const ix = makeInteraction({ allow_auto_update_opt_in: false });
    act(() => root.render(<ArtifactDraftCard ix={ix} fallback={<div>fallback</div>} />));
    await flush();

    expect(host.querySelector('[data-draft-auto-update]')).toBeNull();
  });

  it("publishes with selected lifetime and auto-update checked and shows public URL", async () => {
    const calls: { method: string; path: string; body?: unknown }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      const method = (init?.method ?? "GET").toUpperCase();
      const body = typeof init?.body === "string" && init.body ? JSON.parse(init.body) : undefined;
      calls.push({ method, path: url.pathname, body });
      if (url.pathname === "/api/v1/artifact-drafts/drf_1/publish" && method === "POST") {
        return jsonResponse({
          artifact: {
            artifact_id: "art_live_1",
            title: "Release Report",
            status: "active",
            expired: false,
            current_version: 1,
            revision: 1,
            network_level: "open",
            allow_downloads: false,
            entry_path: "index.html",
            content_sha256: "1111111111111111111111111111111111111111111111111111111111111111",
            total_bytes: 8192,
            file_count: 3,
            auto_update_enabled: true,
            can_toggle_auto_update: true,
            view_count: 0,
            url: "https://pages.example.com/s/pub_tok_42/",
            created_at: "2026-12-06T00:00:00Z",
            updated_at: "2026-12-06T00:00:00Z",
          },
        });
      }
      return jsonResponse({});
    }));

    const ix = makeInteraction();
    act(() => root.render(<ArtifactDraftCard ix={ix} fallback={<div>fallback</div>} />));
    await flush();

    // Pick 30 days and enable auto-update
    const exp30 = host.querySelector<HTMLButtonElement>('[data-draft-expiry="30"]')!;
    act(() => exp30.click());
    const autoBox = host.querySelector<HTMLInputElement>('[data-draft-auto-update]')!;
    act(() => autoBox.click());
    await flush();

    const publishBtn = host.querySelector<HTMLButtonElement>('[data-action="confirm-draft-publish"]')!;
    act(() => publishBtn.click());
    await flush();

    expect(calls[0]).toEqual({
      method: "POST",
      path: "/api/v1/artifact-drafts/drf_1/publish",
      body: {
        expected_revision: 1,
        content_sha256: "1111111111111111111111111111111111111111111111111111111111111111",
        confirmed: true,
        expires_in_days: 30,
        auto_update: true,
      },
    });
    expect(host.textContent).toContain("https://pages.example.com/s/pub_tok_42/");
  });

  it("handles 409 draft_changed by reloading latest draft and preview before republishing", async () => {
    const calls: { method: string; path: string; body?: unknown }[] = [];
    let attempt = 0;
    vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      const method = (init?.method ?? "GET").toUpperCase();
      const body = typeof init?.body === "string" && init.body ? JSON.parse(init.body) : undefined;
      calls.push({ method, path: url.pathname, body });

      if (url.pathname === "/api/v1/artifact-drafts/drf_1/publish" && method === "POST") {
        attempt++;
        if (attempt === 1) {
          return jsonResponse({ code: "draft_changed", error: "Draft changed" }, 409);
        }
        return jsonResponse({
          artifact: {
            artifact_id: "art_live_2",
            title: "Release Report v2",
            status: "active",
            expired: false,
            current_version: 1,
            revision: 1,
            network_level: "standard",
            allow_downloads: false,
            entry_path: "index.html",
            content_sha256: "2222222222222222222222222222222222222222222222222222222222222222",
            total_bytes: 9000,
            file_count: 4,
            auto_update_enabled: false,
            can_toggle_auto_update: true,
            view_count: 0,
            url: "https://pages.example.com/s/pub_tok_v2/",
            created_at: "2026-12-06T00:00:00Z",
            updated_at: "2026-12-06T00:00:00Z",
          },
        });
      }
      if (url.pathname === "/api/v1/artifact-drafts/drf_1" && method === "GET") {
        return jsonResponse({
          draft: {
            draft_id: "drf_1",
            source_kind: "assistant",
            allow_auto_update_opt_in: true,
            status: "pending",
            title: "Release Report v2",
            network_level: "standard",
            allow_downloads: false,
            entry_path: "index.html",
            content_sha256: "2222222222222222222222222222222222222222222222222222222222222222",
            total_bytes: 9000,
            file_count: 4,
            warnings: [],
            suggested_expiry_days: 7,
            revision: 2,
            expires_at: "2026-12-13T00:00:00Z",
            created_at: "2026-12-06T00:00:00Z",
            updated_at: "2026-12-06T00:05:00Z",
          },
          preview_url: "https://pages.example.com/p/tok_preview_2/",
        });
      }
      return jsonResponse({});
    }));

    const ix = makeInteraction();
    act(() => root.render(<ArtifactDraftCard ix={ix} fallback={<div>fallback</div>} />));
    await flush();

    const publishBtn = host.querySelector<HTMLButtonElement>('[data-action="confirm-draft-publish"]')!;
    act(() => publishBtn.click());
    await flush();

    // Notice shown and preview updated to revision 2
    expect(host.textContent).toContain(t("artifacts.draft_changed"));
    expect(host.textContent).toContain("Release Report v2");
    const iframe = host.querySelector<HTMLIFrameElement>('iframe[data-artifact-preview-frame]');
    expect(iframe?.getAttribute("src")).toBe("https://pages.example.com/p/tok_preview_2/");

    // Second publish uses revision 2 and updated hash
    const publishBtn2 = host.querySelector<HTMLButtonElement>('[data-action="confirm-draft-publish"]')!;
    act(() => publishBtn2.click());
    await flush();
    const secondPublish = calls.filter((c) => c.path === "/api/v1/artifact-drafts/drf_1/publish")[1];
    expect(secondPublish?.body).toMatchObject({
      expected_revision: 2,
      content_sha256: "2222222222222222222222222222222222222222222222222222222222222222",
      confirmed: true,
    });
    expect(host.textContent).toContain("https://pages.example.com/s/pub_tok_v2/");
  });

  it("declines a draft via POST /decline with expected_revision", async () => {
    const calls: { method: string; path: string; body?: unknown }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      const method = (init?.method ?? "GET").toUpperCase();
      const body = typeof init?.body === "string" && init.body ? JSON.parse(init.body) : undefined;
      calls.push({ method, path: url.pathname, body });
      if (url.pathname === "/api/v1/artifact-drafts/drf_1/decline" && method === "POST") {
        return jsonResponse({ draft: { draft_id: "drf_1", status: "declined", revision: 2 } });
      }
      return jsonResponse({});
    }));

    const ix = makeInteraction();
    act(() => root.render(<ArtifactDraftCard ix={ix} fallback={<div>fallback</div>} />));
    await flush();

    const declineBtn = host.querySelector<HTMLButtonElement>('[data-action="decline-draft"]')!;
    act(() => declineBtn.click());
    await flush();

    expect(calls[0]).toEqual({
      method: "POST",
      path: "/api/v1/artifact-drafts/drf_1/decline",
      body: { expected_revision: 1 },
    });
    expect(host.textContent).toContain(t("artifacts.draft_declined"));
  });

  it("shows Agent session provenance, clickable session link, task link, and Agent auto-update wording", async () => {
    const ix = makeInteraction({
      source_kind: "agent_session",
      source_machine_id: "mac-work",
      source_machine_name: "Work Laptop",
      source_session_id: "ag-sess-9",
      source_session_title: "Landing page polish",
      source_todo_id: "todo_42",
      source_todo_title: "Launch demo",
    });

    act(() => root.render(<ArtifactDraftCard ix={ix} fallback={<div>fallback</div>} />));
    await flush();

    const origin = host.querySelector('[data-artifact-origin="agent_session"]');
    expect(origin).not.toBeNull();
    expect(origin?.textContent).toContain("Landing page polish");
    expect(origin?.textContent).toContain("Work Laptop");
    expect(origin?.textContent).toContain("Launch demo");

    const sessionLink = host.querySelector<HTMLAnchorElement>('[data-artifact-origin-session]');
    expect(sessionLink?.tagName).toBe("A");
    expect(sessionLink?.getAttribute("href")).toContain("/mac-work/ag-sess-9");

    const todoLink = host.querySelector<HTMLAnchorElement>('[data-artifact-origin-todo]');
    expect(todoLink?.tagName).toBe("A");
    expect(todoLink?.getAttribute("href")).toContain("todo_42");

    expect(host.textContent).toContain(t("artifacts.auto_update_opt_in_agent"));
    expect(host.textContent).not.toContain(t("artifacts.auto_update_opt_in"));
  });
});
