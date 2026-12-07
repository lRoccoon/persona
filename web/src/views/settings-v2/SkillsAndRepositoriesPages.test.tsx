// @vitest-environment jsdom
// Settings v2 dedicated RepositoriesPage & multi-CLI SkillsPage (#24153):
// - RepositoriesPage: preserves lazyPage boundary, renders @repository intro and expanded catalog.
// - SkillsPage: 3-card IA with 1:1 right-rail TOC, dynamic per-CLI launcher switcher calling
//   GET /api/v1/assistant/skills?machine_id=...&launcher=..., source grouping + inline detail preview,
//   error recovery, Persona shared skills (SkillsGroup), and Saved Prompts.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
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

import { initI18n } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { MANAGER_HEADER, setRosterDefault } from "../../lib/manager-choice";
import { resetSavedPrompts } from "../../lib/saved-prompts";
import { writeSettingsFocusMode } from "../../lib/settings/focus-mode";
import { writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { getState, reset } from "../../lib/store";
import { SettingsV2Shell } from "./SettingsV2Shell";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let appShell: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const flush = async (times = 12) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function installMockObservers(scrollerWidth = 1052) {
  class FakeResizeObserver {
    private cb: ResizeObserverCallback;
    constructor(cb: ResizeObserverCallback) {
      this.cb = cb;
    }
    observe(target: Element) {
      Object.defineProperty(target, "clientWidth", { configurable: true, value: scrollerWidth });
      this.cb([{ contentRect: { width: scrollerWidth } } as ResizeObserverEntry], {} as ResizeObserver);
    }
    unobserve() {}
    disconnect() {}
  }

  class FakeIntersectionObserver {
    observe() {}
    unobserve() {}
    disconnect() {}
  }

  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
}

function installHubFetch(opts?: { failCodex?: boolean }) {
  const requests: { method: string; path: string; manager: string | null }[] = [];

  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://localhost");
      const method = (init?.method ?? "GET").toUpperCase();
      const manager = new Headers(init?.headers).get(MANAGER_HEADER);
      requests.push({ method, path: url.pathname + url.search, manager });

      if (url.pathname.endsWith("/assistant")) {
        return json({
          manager: manager ?? "assistant",
          machine_id: "mac-studio",
          launcher: "agy",
          cwd: "/workspace/persona",
        });
      }
      if (url.pathname.includes("/machines/mac-studio/launchers")) {
        return json({
          default: { provider: "launcher.agy" },
          launchers: [
            { name: "agy", agent: "agy", assistant: true, display_name: "Antigravity" },
            { name: "claude", agent: "claude", source: "builtin" },
            { name: "codex", agent: "codex", source: "builtin" },
          ],
        });
      }
      if (url.pathname.endsWith("/assistant/skills")) {
        const launcher = url.searchParams.get("launcher");
        if (launcher === "agy") {
          return json({
            catalog_version: 1,
            complete: false,
            skills: [
              { id: "s1", name: "frontend-motion", description: "UI and motion polish on web/iOS/Android.", source: "project · ." },
              { id: "s2", name: "daily-brief", description: "Prepare daily briefing notes.", source: "user" },
              { id: "s3", name: "antigravity-guide", description: "Built-in Antigravity CLI reference.", source: "builtin" },
            ],
          });
        }
        if (launcher === "claude") {
          return json({
            catalog_version: 1,
            complete: false,
            skills: [
              { id: "c1", name: "review-pr", description: "Review pull requests thoroughly.", source: "user" },
            ],
          });
        }
        if (launcher === "codex") {
          if (opts?.failCodex) {
            return json({ error: "codex runtime offline" }, 503);
          }
          return json({
            catalog_version: 1,
            complete: true,
            skills: [
              { id: "x1", name: "codex-refactor", description: "Structured refactor workflow.", source: "user · ~/.codex/skills" },
            ],
          });
        }
        return json({ catalog_version: 1, complete: true, skills: [] });
      }
      if (url.pathname.endsWith("/skills")) {
        return json({
          machine: "Mac Studio",
          skills: [
            { name: "persona-builtin", description: "Persona shared builtin skill", source: "builtin" },
          ],
        });
      }
      if (url.pathname.endsWith("/saved-prompts") || url.pathname.endsWith("/assistant/saved-prompts")) {
        return json({
          prompts: [
            { id: "p1", name: "review", text: "Review this change for edge cases." },
          ],
        });
      }
      if (url.pathname.endsWith("/assistant/repositories")) {
        return json({
          manager: manager ?? "assistant",
          catalog_revision: 1,
          supports_repository_references: true,
          repositories: [
            {
              id: "repo_1",
              provider: "github",
              instance_url: "https://github.com",
              path: "nwverse/persona",
              canonical_url: "https://github.com/nwverse/persona",
              name: "Persona",
              aliases: ["core"],
              verification_status: "verified",
              verified_at: "2026-12-01T09:00:00Z",
            },
          ],
        });
      }
      if (url.pathname.endsWith("/assistant/repositories/providers")) {
        return json({
          manager: manager ?? "assistant",
          providers: [{ id: "github", name: "GitHub", builtin: true, hosts: ["github.com"], state: "available" }],
        });
      }
      return json({});
    }),
  );

  return { requests };
}

beforeAll(async () => {
  await loadPages();
});

beforeEach(async () => {
  localStorage.clear();
  writeSettingsScrollMode(false);
  writeSettingsFocusMode(false);
  resetSavedPrompts();
  reset();
  setRosterDefault("assistant");
  Object.assign(getState(), {
    loaded: true,
    machines: [{ id: "mac-studio", name: "Mac Studio", online: true }],
    assistant: { manager: "assistant", machine_id: "mac-studio", settings_v2: true },
  });
  await initI18n("en");
  installMockObservers(1052);

  appShell = document.createElement("div");
  appShell.setAttribute("data-app-shell", "");
  host = document.createElement("div");
  appShell.append(host);
  document.body.append(appShell);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  appShell.remove();
  reset();
  resetSavedPrompts();
  localStorage.clear();
  writeSettingsScrollMode(false);
  writeSettingsFocusMode(false);
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("Settings v2 RepositoriesPage", () => {
  it("keeps Repositories behind a lazyPage boundary", () => {
    const source = readFileSync(join(__dirname, "RepositoriesPage.tsx"), "utf8");
    expect(source).toContain('lazyPage(() => import("../settings/Repositories").then((m) => m.Repositories))');
    expect(source).not.toMatch(/^import\s+(?!type\b)[^;]*from\s+["']\.\.\/settings\/Repositories["']/m);
  });

  it("renders intro guidance and expanded repository catalog under Capabilities › Repositories", async () => {
    installHubFetch();
    history.replaceState(null, "", "/settings?tab=repositories");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Repositories");
    expect(host.querySelector("[data-sv2-repositories-page]")).not.toBeNull();
    expect(host.querySelector('[data-settings-group="repositories-intro"]')?.textContent).toContain("@repository");
    expect(host.querySelector('[data-settings-group="repositories"]')).not.toBeNull();
    expect(host.querySelector('[data-repository="repo_1"]')).not.toBeNull();
  });
});

describe("Settings v2 SkillsPage", () => {
  it("renders 3 cohesive cards with 1:1 TOC, switches CLI engines against /assistant/skills, and expands skill details", async () => {
    const { requests } = installHubFetch();
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Skills");
    expect(host.querySelector("[data-sv2-skills-page]")).not.toBeNull();

    // 3 cards with 1:1 right-rail TOC
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const tocItems = [...rail!.querySelectorAll("button")].map((b) => b.textContent);
    expect(tocItems).toEqual(["Active CLI Skills", "Persona Shared Skills", "Saved Prompts"]);

    // Default launcher (agy) selected and fetched via /assistant/skills?machine_id=mac-studio&launcher=agy
    const tabs = [...host.querySelectorAll<HTMLButtonElement>("[data-testid^=\"skills-cli-tab-\"]")];
    expect(tabs.map((b) => b.dataset.tab)).toEqual(["agy", "claude", "codex"]);
    expect(tabs[0].getAttribute("aria-selected")).toBe("true");
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "GET",
        path: "/api/v1/assistant/skills?machine_id=mac-studio&launcher=agy",
        manager: "assistant",
      }),
    );

    // Grouped by source: workspace, user, builtin
    expect(host.querySelector('[data-skills-source-group="workspace"]')).not.toBeNull();
    expect(host.querySelector('[data-skills-source-group="user"]')).not.toBeNull();
    expect(host.querySelector('[data-skills-source-group="builtin"]')).not.toBeNull();

    // Clicking a skill toggles read-only detail panel with description, source, engine, and path/location
    const skillBtn = host.querySelector<HTMLButtonElement>('[data-cli-skill="frontend-motion"]')!;
    expect(skillBtn.getAttribute("aria-expanded")).toBe("false");
    await act(async () => skillBtn.click());
    await flush();

    expect(skillBtn.getAttribute("aria-expanded")).toBe("true");
    const detail = host.querySelector('[data-cli-skill-detail="frontend-motion"]');
    expect(detail).not.toBeNull();
    expect(detail?.textContent).toContain("UI and motion polish on web/iOS/Android.");
    expect(detail?.textContent).toContain("project · .");
    expect(detail?.textContent).toContain("/workspace/persona");
    expect(detail?.textContent).toContain("@frontend-motion");

    // Switching to Codex queries /assistant/skills?machine_id=mac-studio&launcher=codex
    const codexTab = host.querySelector<HTMLButtonElement>('[data-testid="skills-cli-tab-codex"]')!;
    await act(async () => codexTab.click());
    await flush();

    expect(codexTab.getAttribute("aria-selected")).toBe("true");
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "GET",
        path: "/api/v1/assistant/skills?machine_id=mac-studio&launcher=codex",
        manager: "assistant",
      }),
    );
    expect(host.querySelector('[data-cli-skill="codex-refactor"]')).not.toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-cli-skill="codex-refactor"]')!.click());
    await flush();
    expect(host.querySelector('[data-cli-skill-detail="codex-refactor"]')?.textContent).toContain("~/.codex/skills");

    // ArrowLeft keyboard navigation switches Codex -> Claude Code
    await act(async () => {
      codexTab.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true }));
    });
    await flush();
    expect(host.querySelector('[data-testid="skills-cli-tab-claude"]')?.getAttribute("aria-selected")).toBe("true");
    expect(host.querySelector('[data-cli-skill="review-pr"]')).not.toBeNull();

    // Card 2 (Persona Shared Skills) & Card 3 (Saved Prompts) render cleanly
    expect(host.querySelector('[data-settings-group="skills"]')?.textContent).toContain("persona-builtin");
    expect(host.querySelector('[data-settings-group="saved-prompts"]')?.textContent).toContain("/review");
  });

  it("shows recoverable retry state when a CLI engine fails to return its skill catalog", async () => {
    installHubFetch({ failCodex: true });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="skills-cli-tab-codex"]')!.click());
    await flush();

    const panel = host.querySelector('[data-skills-cli-panel="codex"]')!;
    expect(panel.textContent).toContain("codex runtime offline");
    expect(panel.querySelector("button")?.textContent).toContain("Try again");
  });
});
