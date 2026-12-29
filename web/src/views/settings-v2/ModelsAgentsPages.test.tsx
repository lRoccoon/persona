// @vitest-environment jsdom
// Settings v2 polished ModelsPageV2 & AgentsPage (Refs #23508):
// - ModelsPageV2: sub-view switching, purpose/translation/agent jumps, consolidated Context Compaction card
// - AgentsPage: frequency-ordered consolidated cards (without duplicate Repositories), single tabbed CLI Engines
//   card (preserving #settings-* deep links without duplicate "Machines" TOC entries), 1:1 right-rail TOC.
import { act, Suspense, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const mediaState = vi.hoisted(() => ({ phone: false, reduced: false }));
vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    get matches() {
      if (query === "(prefers-reduced-motion: reduce)") return mediaState.reduced;
      if (query.includes("max-width")) return mediaState.phone;
      return false;
    },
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
import { setToken } from "../../lib/api";
import { clearExecutionCatalogCache } from "../../lib/execution";
import { loadPages } from "../../lib/lazy-page";
import { writeSettingsFocusMode } from "../../lib/settings/focus-mode";
import { writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { readCompactionDraft, resetCompactionDraftsForTest } from "../../lib/settings/compaction-drafts";
import { writeCompactionSingleEditorLab } from "../../lib/settings/compaction-single-editor-lab";
import { getState, reset } from "../../lib/store";
import { resetWorkspaceBoardSettingForTest } from "../../lib/workspace-board-setting";
import { AgentsPage } from "./AgentsPage";
import { Group } from "../settings/SettingsParts";
import { ModelsPageV2 } from "./ModelsPageV2";
import { SettingsV2Shell } from "./SettingsV2Shell";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let appShell: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) => {
  const payload = body && typeof body === "object" && !Array.isArray(body) && "sort_by_activity" in body && !("configured" in body)
    ? { ...body, configured: true }
    : body;
  return new Response(JSON.stringify(payload), { status, headers: { "Content-Type": "application/json" } });
};

const flush = async (times = 10) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

async function expandGroup(anchor: string) {
  const group = host.querySelector<HTMLElement>(`[data-settings-group="${anchor}"]`)!;
  const toggle = group.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]')!;
  expect(toggle).not.toBeNull();
  if (toggle.getAttribute("aria-expanded") === "false") {
    await act(async () => toggle.click());
    await flush();
  }
  expect(toggle.getAttribute("aria-expanded")).toBe("true");
  expect(group.querySelector(".rounded-card")!.closest("[inert]")).toBeNull();
}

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

function stubApiFetch(opts?: {
  includeCompaction?: boolean;
  failAgentsDisplay?: boolean;
  failEngine?: boolean;
  herdrSessions?: { sessions: unknown[]; blocked: string[]; live: boolean };
  boardEnabled?: boolean;
}) {
  const includeCompaction = opts?.includeCompaction ?? true;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/execution/catalog")) {
        return json({
          runtimes: [{ runtime: "claude", protocols: ["anthropic_messages"], efforts: ["medium", "high"], live_switch: ["model"] }],
          channels: [],
          machines: [{ machine: "m1", name: "Mac Studio", online: true, runtimes: ["claude"] }],
        });
      }
      if (url.includes("/execution/channels")) {
        return json({ revision: 1, channels: [], rollbacks: [] });
      }
      if (url.includes("/execution/health")) {
        return json({ records: [] });
      }
      if (url.includes("/execution/discovered")) {
        return json({ version: 1, tools: [], machines: [], entries: [] });
      }
      if (url.includes("/launchers")) {
        return json({ launchers: [], sync: [] });
      }
      if (url.includes("/model-config")) {
        return json({
          providers: [{ id: "anthropic", name: "Anthropic", agent: "claude", kind: "api" }],
          purposes: [
            { id: "assistant", name: "Assistant", category: "assistant", effective: { provider: "anthropic", model: "claude-sonnet-4-5" }, override: {} },
            { id: "translate", name: "Translation", category: "assistant", effective: { provider: "anthropic", model: "claude-haiku-4-5" }, override: {} },
          ],
        });
      }
      if (url.includes("/model-profiles")) {
        return json({ revision: 1, profiles: [] });
      }
      if (url.includes("/assistant/repositories")) {
        return json({ manager: "default", repositories: [], supports_references: false });
      }
      if (url.includes("/assistant")) {
        if (!includeCompaction) return json({ manager: "default" });
        return json({
          manager: "default",
          main_compact_window: 400_000,
          idle_auto_compact: true,
          idle_auto_compact_minutes: 30,
          idle_auto_compact_tokens: 300_000,
          agy_idle_auto_compact: true,
          agy_idle_auto_compact_minutes: 10,
          agy_idle_auto_compact_tokens: 200_000,
          idle_release_minutes: 20,
        });
      }
      if (url.includes("/agent-dirs/hidden")) {
        return json({ rules: [], home: "/Users/me" });
      }
      if (url.includes("/herdr/sessions")) {
        return json(opts?.herdrSessions ?? { sessions: [], blocked: [], live: true });
      }
      if (url.includes("/claude-settings") || url.includes("/codex-settings") || url.includes("/agy-settings") || url.includes("/omp-settings") || url.includes("/grok-settings")) {
        if (opts?.failEngine) return json({ error: "read failed" }, 500);
        return json({ settings: [{ key: "model", title: "Default model", detail: "Model used by new sessions", type: "string", value: "claude-sonnet-4-5" }] });
      }
      if (url.includes("/live-replies")) {
        return json({ on: true });
      }
      if (url.includes("/claude-dirs")) {
        return json({ dirs: [], blocked: [], live: true, home: "/Users/me" });
      }
      if (url.includes("/workspace-board")) {
        return json({ enabled: opts?.boardEnabled ?? false, can_write: true });
      }
      if (url.includes("/agents/display-settings")) {
        if (opts?.failAgentsDisplay) return json({ error: "read failed" }, 500);
        return json({ show_botmux: false, sort_by_activity: true, use_herdr_tab_name: false });
      }
      if (url.includes("/turn-changes-shown")) {
        return json({ shown: true, can_write: true });
      }
      return json({});
    }),
  );
}

beforeAll(async () => {
  await loadPages();
});

beforeEach(async () => {
  clearExecutionCatalogCache();
  mediaState.phone = false;
  mediaState.reduced = false;
  localStorage.clear();
  writeSettingsScrollMode(false);
  writeSettingsFocusMode(false);
  await initI18n("en");
  reset();
  resetWorkspaceBoardSettingForTest();
  Object.assign(getState(), {
    loaded: true,
    features: ["sessions_dimensions", "herdr_client"],
    machines: [{ id: "m1", name: "Mac Studio", online: true }],
  });
  installMockObservers(1052);
  stubApiFetch();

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
  setToken("");
  resetCompactionDraftsForTest();
  sessionStorage.clear();
  localStorage.clear();
  writeSettingsScrollMode(false);
  writeSettingsFocusMode(false);
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("ModelsPageV2", () => {
  it("supports modelsPage view switching and renders the consolidated Context Compaction card", async () => {
    const onNavigate = vi.fn();
    await act(async () => {
      root.render(
        <ModelsPageV2
          requested="connections"
          manager="default"
          linkedManager="default"
          purpose={null}
          onNavigate={onNavigate}
        />,
      );
    });
    await flush();

    expect(host.querySelector("[data-sv2-models-page]")).not.toBeNull();
    expect(host.querySelector('[data-models-page="connections"]')).not.toBeNull();
    expect(host.querySelector("#settings-providers")).not.toBeNull();
    expect(host.querySelector("#settings-execution-channels")).not.toBeNull();

    // Switch to Computers and Uses sub-views via the segmented control
    const radios = [...host.querySelectorAll<HTMLButtonElement>('[data-models-page] > [role="radiogroup"] [role="radio"]')];
    expect(radios.length).toBeGreaterThanOrEqual(3);
    await act(async () => radios[1].click());
    expect(onNavigate).toHaveBeenCalledWith("models", { view: "computers" });
    await act(async () => radios[2].click());
    expect(onNavigate).toHaveBeenCalledWith("models", { view: "uses" });

    // Consolidated Context Compaction card mounts with flattened nested groups
    const compaction = host.querySelector('[data-settings-group="auto-compaction"]');
    expect(compaction).not.toBeNull();
    expect(compaction?.querySelector("[data-sv2-flat-groups]")).not.toBeNull();
  });

  it("omits Context Compaction cleanly when /assistant lacks compaction fields", async () => {
    stubApiFetch({ includeCompaction: false });
    await act(async () => {
      root.render(
        <ModelsPageV2
          requested="uses"
          manager="default"
          linkedManager="default"
          purpose="translate"
          onNavigate={vi.fn()}
        />,
      );
    });
    await flush();

    expect(host.querySelector('[data-models-page="uses"]')).not.toBeNull();
    expect(host.querySelector("#settings-model-config")).not.toBeNull();
    expect(host.querySelector("[data-sv2-models-compaction]")).toBeNull();
  });

  it("rejects wrong-assistant compaction replies and ignores late saves after manager switch in ModelsPageV2 (#28109)", async () => {
    let putReply!: (response: Response) => void;
    let putCount = 0;
    let wrongAssistant = true;
    const baseFetch = globalThis.fetch;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.includes("/assistant") && !url.includes("/repositories")) {
          const mgr = new Headers(init?.headers).get("X-Persona-Manager") ?? "default";
          if (init?.method === "PUT") {
            putCount++;
            const patch = JSON.parse(String(init.body));
            if (wrongAssistant) {
              return json({ manager: "other-assistant", ...patch });
            }
            return new Promise<Response>((resolve) => {
              putReply = resolve;
            });
          }
          return json({
            manager: mgr,
            main_compact_window: mgr === "default" ? 400_000 : 600_000,
            idle_auto_compact: true,
            idle_auto_compact_minutes: 30,
            idle_auto_compact_tokens: 300_000,
            agy_idle_auto_compact: true,
            agy_idle_auto_compact_minutes: 10,
            agy_idle_auto_compact_tokens: 200_000,
            idle_release_minutes: mgr === "default" ? 20 : 35,
          });
        }
        return baseFetch(input, init);
      }),
    );

    const onNavigate = vi.fn();
    await act(async () => {
      root.render(
        <ModelsPageV2 requested="connections" manager="default" linkedManager="default" purpose={null} onNavigate={onNavigate} />,
      );
    });
    await flush();
    await expandGroup("auto-compaction");

    const releaseInput = () =>
      host.querySelector<HTMLInputElement>('[data-settings-group="idle-release"] input')!;
    const submitBtn = () =>
      host.querySelector<HTMLButtonElement>('[data-settings-chapter="auto-compaction"] button[type="submit"]')!;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;

    await act(async () => {
      setter.call(releaseInput(), "25");
      releaseInput().dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => submitBtn().click());
    await flush();

    // 1. Wrong-assistant reply must show an error and must NOT display Saved or overwrite state.
    const alert = host.querySelector('[data-settings-chapter="auto-compaction"] [role="alert"]')?.textContent;
    expect(alert).toContain("selected assistant");
    expect(releaseInput().valueAsNumber).toBe(25);
    expect(putCount).toBe(1);

    // 2. Switching linkedManager while a PUT is in flight resets draft/feedback and ignores the late reply.
    wrongAssistant = false;
    await act(async () => submitBtn().click());
    await flush();
    expect(putCount).toBe(2);

    await act(async () => {
      root.render(
        <ModelsPageV2 requested="connections" manager="secondary" linkedManager="secondary" purpose={null} onNavigate={onNavigate} />,
      );
    });
    await flush();
    expect(releaseInput().valueAsNumber).toBe(35);

    await act(async () => putReply(json({ manager: "default", idle_release_minutes: 25 })));
    await flush();
    expect(releaseInput().valueAsNumber).toBe(35);
  });

  it("mounts cleanly in SettingsV2Shell, preserves General -> Translation jump, and updates right-rail TOC across Models sub-views", async () => {
    installMockObservers(840);
    history.replaceState(null, "", "/settings?tab=models");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush(12);

    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Models");
    expect(host.querySelector("[data-sv2-models-page]")).not.toBeNull();
    expect(host.querySelector('[data-models-page="connections"]')).not.toBeNull();

    const readToc = () =>
      [...host.querySelectorAll<HTMLButtonElement>('[data-settings-toc="rail"] button')].map((b) => b.textContent?.trim() ?? "");

    // Default Connections sub-view registers clear, deduplicated right-rail TOC entries.
    const connectionsToc = readToc();
    expect(connectionsToc).toEqual(["Model accounts added in Persona", "Shared model gateways", "Context Compaction"]);
    expect(new Set(connectionsToc).size).toBe(connectionsToc.length);

    // Switching to Computers replaces Connections TOC items with Computers groups (no stale hidden-panel entries).
    const radios = [...host.querySelectorAll<HTMLButtonElement>('[data-models-page] > [role="radiogroup"] [role="radio"]')];
    await act(async () => radios[1].click());
    await flush(12);
    expect(host.querySelector('[data-models-page="computers"]')).not.toBeNull();
    const computersToc = readToc();
    expect(computersToc).toEqual(["Engines", "Discovered local tools", "Context Compaction"]);
    expect(computersToc).not.toContain("Shared model gateways");

    // Switching to Uses replaces Computers TOC items with Uses groups (and omits collapsed override groups).
    await act(async () => radios[2].click());
    await flush(12);
    expect(host.querySelector('[data-models-page="uses"]')).not.toBeNull();
    const usesToc = readToc();
    expect(usesToc).toContain("Context Compaction");
    expect(usesToc.length).toBeGreaterThanOrEqual(2);
    expect(usesToc).not.toContain("Engines");
    expect(usesToc).not.toContain("Shared model gateways");
    expect(new Set(usesToc).size).toBe(usesToc.length);
  });

  it("preserves General -> Translation model jump into Uses sub-view", async () => {
    history.replaceState(null, "", "/settings?tab=models&view=uses&purpose=translate");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Models");
    expect(host.querySelector("[data-sv2-models-page]")).not.toBeNull();
    expect(host.querySelector('[data-models-page="uses"]')).not.toBeNull();
  });

  it("removes the duplicate compaction card and skips /assistant reads in ModelsPageV2 when single-editor trial is on", async () => {
    localStorage.setItem("persona.labs.compaction_single_editor", "1");
    const requestedUrls: string[] = [];
    const baseFetch = globalThis.fetch;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        requestedUrls.push(String(input));
        return baseFetch(input, init);
      }),
    );

    installMockObservers(840);
    history.replaceState(null, "", "/settings?tab=models");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush(12);

    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Models");
    expect(host.querySelector("[data-sv2-models-page]")).not.toBeNull();
    expect(host.querySelector("[data-sv2-models-compaction]")).toBeNull();
    expect(host.querySelector('[data-settings-group="auto-compaction"]')).toBeNull();
    // Must not issue the standalone GET /assistant call from ModelsAutoCompactInner.
    expect(requestedUrls.some((url) => /\/assistant(?:\?|$)/.test(url))).toBe(false);

    const toc = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-toc="rail"] button')].map(
      (b) => b.textContent?.trim() ?? "",
    );
    expect(toc).not.toContain("Context Compaction");

    // All three Models sub-views keep compaction absent and TOC clean while trial is ON.
    const radios = [...host.querySelectorAll<HTMLButtonElement>('[data-models-page] > [role="radiogroup"] [role="radio"]')];
    await act(async () => radios[1].click());
    await flush(10);
    expect(host.querySelector("[data-sv2-models-compaction]")).toBeNull();
    expect([...host.querySelectorAll<HTMLButtonElement>('[data-settings-toc="rail"] button')].map((b) => b.textContent?.trim())).not.toContain("Context Compaction");
    await act(async () => radios[2].click());
    await flush(10);
    expect(host.querySelector("[data-sv2-models-compaction]")).toBeNull();
    expect([...host.querySelectorAll<HTMLButtonElement>('[data-settings-toc="rail"] button')].map((b) => b.textContent?.trim())).not.toContain("Context Compaction");

    // Live rollback (ON -> OFF) restores the previous Models Context Compaction card.
    await act(async () => {
      writeCompactionSingleEditorLab(false);
    });
    await flush(10);
    expect(host.querySelector("[data-sv2-models-compaction]")).not.toBeNull();
  });

  it("enforces readOnlySession and preserves fields on partial replies in ModelsPageV2 while trial is off", async () => {
    const puts: Record<string, unknown>[] = [];
    const baseFetch = globalThis.fetch;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (init?.method === "PUT" && /\/assistant(?:\?|$)/.test(url)) {
          puts.push(JSON.parse(String(init.body)));
          // Partial reply omitting idle_release_minutes must not disable the field.
          return json({ manager: "default" });
        }
        return baseFetch(input, init);
      }),
    );

    Object.assign(getState(), { readOnlySession: true });
    await act(async () => {
      root.render(
        <ModelsPageV2 requested="connections" manager="default" linkedManager="default" purpose={null} onNavigate={vi.fn()} />,
      );
    });
    await flush();
    await expandGroup("auto-compaction");
    const releaseInput = () => host.querySelector<HTMLInputElement>('[data-settings-group="idle-release"] input')!;
    expect(releaseInput().disabled).toBe(true);
    expect(host.querySelector('[data-settings-chapter="auto-compaction"] button[type="submit"]')).toBeNull();

    // Writable session with omitted field in PUT reply keeps field editable for retry.
    Object.assign(getState(), { readOnlySession: false });
    await act(async () => {
      root.render(
        <ModelsPageV2 requested="connections" manager="default" linkedManager="default" purpose={null} onNavigate={vi.fn()} />,
      );
    });
    await flush();
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setter.call(releaseInput(), "28");
      releaseInput().dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-settings-chapter="auto-compaction"] button[type="submit"]')!.click();
    });
    await flush();
    expect(puts).toEqual([{ idle_release_minutes: 28 }]);
    expect(releaseInput().disabled).toBe(false);
    expect(releaseInput().value).toBe("28");
  });

  it("routes legacy Models compaction deep links with ?manager= directly to Automation and reveals the folded row when single-editor trial is on", async () => {
    localStorage.setItem("persona.labs.compaction_single_editor", "1");
    const seenManagers: string[] = [];
    const baseFetch = globalThis.fetch;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (/\/assistant(?:\?|$)/.test(url)) {
          const mgr = new Headers(init?.headers).get("X-Persona-Manager") ?? "default";
          seenManagers.push(mgr);
          return json({
            manager: mgr,
            main_compact_window: 400_000,
            idle_auto_compact: true,
            idle_auto_compact_minutes: 30,
            idle_auto_compact_tokens: 300_000,
            agy_idle_auto_compact: true,
            agy_idle_auto_compact_minutes: 10,
            agy_idle_auto_compact_tokens: 200_000,
            idle_release_minutes: 27,
          });
        }
        return baseFetch(input, init);
      }),
    );

    history.replaceState(null, "", "/settings?tab=models&manager=work#idle-release");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush(12);

    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Automation");
    expect(host.querySelector("[data-sv2-models-page]")).toBeNull();
    expect(seenManagers).toContain("work");
    const group = host.querySelector<HTMLElement>('[data-settings-group="auto-compaction"]')!;
    expect(group).not.toBeNull();
    expect(group.querySelector('[data-group-title] button[aria-expanded]')?.getAttribute("aria-expanded")).toBe("true");
    const releaseInput = group.querySelector<HTMLInputElement>('[data-settings-row="idle-release"] input')!;
    expect(releaseInput.closest("[inert]")).toBeNull();
    expect(releaseInput.valueAsNumber).toBe(27);
  });

  it("preserves #idle-release across Continuous Scroll's initial URL rewrite without ?manager= and scrolls once the lazy form mounts", async () => {
    writeCompactionSingleEditorLab(true);
    writeSettingsScrollMode(true);
    let resolveAssistant!: (response: Response) => void;
    stubApiFetch();
    const baseFetch = globalThis.fetch;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const path = url.split("?")[0];
      if ((init?.method ?? "GET").toUpperCase() === "GET" && path.endsWith("/assistant")) {
        return new Promise<Response>((resolve) => {
          resolveAssistant = resolve;
        });
      }
      return baseFetch(input, init);
    }));

    const scrolled: HTMLElement[] = [];
    const origScrollIntoView = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = function (this: HTMLElement) {
      scrolled.push(this);
    };

    try {
      history.replaceState(null, "", "/settings?tab=models#idle-release");
      await act(async () => {
        root.render(
          <Suspense fallback={null}>
            <SettingsV2Shell onToggleSidebar={() => {}} />
          </Suspense>,
        );
      });
      await act(async () => vi.dynamicImportSettled());
      await flush(12);

      // Continuous Scroll is active and rewrites ?tab=models to ?tab=automation WITHOUT dropping #idle-release.
      expect(host.querySelector("[data-settings-v2-stream]")).not.toBeNull();
      expect(location.pathname + location.search + location.hash).toBe("/settings?tab=automation#idle-release");

      // Once the lazy Automation compaction form arrives, the folded group expands and scrollIntoView targets #idle-release.
      await act(async () => resolveAssistant(json({
        manager: "assistant",
        main_compact_window: 400_000,
        idle_auto_compact: true,
        idle_auto_compact_minutes: 30,
        idle_auto_compact_tokens: 300_000,
        agy_idle_auto_compact: true,
        agy_idle_auto_compact_minutes: 10,
        agy_idle_auto_compact_tokens: 200_000,
        idle_release_minutes: 34,
      })));
      await flush(12);

      expect(location.pathname + location.search + location.hash).toBe("/settings?tab=automation#idle-release");
      const automationSection = host.querySelector<HTMLElement>('[data-settings-v2-stream-section="automation"]')!;
      const group = automationSection.querySelector<HTMLElement>('[data-settings-group="auto-compaction"]')!;
      expect(group).not.toBeNull();
      expect(group.querySelector('[data-group-title] button[aria-expanded]')?.getAttribute("aria-expanded")).toBe("true");
      const releaseRow = group.querySelector<HTMLElement>('[data-settings-row="idle-release"]')!;
      expect(releaseRow.querySelector<HTMLInputElement>("input")?.valueAsNumber).toBe(34);
      expect(scrolled).toContain(releaseRow);
    } finally {
      Element.prototype.scrollIntoView = origScrollIntoView;
      writeSettingsScrollMode(false);
    }
  });

  it("preserves temporary idle-toggle drafts, guards against stale saves, and remembers 403 on Models when trial is off", async () => {
    writeCompactionSingleEditorLab(false);
    let mode: "pending" | "forbid" = "pending";
    let putReply!: (response: Response) => void;
    const puts: Record<string, unknown>[] = [];
    stubApiFetch();
    const baseFetch = globalThis.fetch;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const path = url.split("?")[0];
      if ((init?.method ?? "GET").toUpperCase() === "PUT" && path.endsWith("/assistant")) {
        puts.push(JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>);
        if (mode === "forbid") return json({ error: "forbidden", user_message: "Read-only permission" }, 403);
        return new Promise<Response>((resolve) => {
          putReply = resolve;
        });
      }
      if ((init?.method ?? "GET").toUpperCase() === "GET" && path.endsWith("/assistant")) {
        return json({
          manager: "assistant",
          main_compact_window: 400_000,
          idle_auto_compact: false,
          idle_auto_compact_minutes: 30,
          idle_auto_compact_tokens: 300_000,
          agy_idle_auto_compact: true,
          agy_idle_auto_compact_minutes: 10,
          agy_idle_auto_compact_tokens: 200_000,
          idle_release_minutes: 20,
        });
      }
      return baseFetch(input, init);
    }));

    const typeInput = async (el: HTMLInputElement, value: string) => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      await act(async () => {
        setter.call(el, value);
        el.dispatchEvent(new Event("input", { bubbles: true }));
      });
      await flush();
    };

    history.replaceState(null, "", "/settings?tab=models&manager=assistant");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush(12);

    const openModelsCompaction = async () => {
      const toggle = host.querySelector<HTMLButtonElement>('[data-sv2-models-compaction] [data-group-title] button[aria-expanded]')!;
      if (toggle.getAttribute("aria-expanded") !== "true") {
        await act(async () => toggle.click());
        await flush();
      }
      return host.querySelector<HTMLElement>("[data-sv2-models-compaction]")!;
    };

    let card = await openModelsCompaction();
    const idleSwitch = card.querySelector<HTMLButtonElement>('[data-settings-group="idle-auto-compact"] [role="switch"]')!;
    const idleMinutes = card.querySelectorAll<HTMLInputElement>('[data-settings-group="idle-auto-compact"] input')[0]!;
    // Toggle ON -> type invalid "0" -> toggle OFF -> toggle ON -> "0" survives.
    await act(async () => idleSwitch.click());
    await flush();
    await typeInput(idleMinutes, "0");
    expect(idleMinutes.getAttribute("aria-invalid")).toBe("true");
    await act(async () => idleSwitch.click());
    await flush();
    await act(async () => idleSwitch.click());
    await flush();
    expect(idleMinutes.value).toBe("0");
    await typeInput(idleMinutes, "30");
    await act(async () => idleSwitch.click());
    await flush();

    // Save 28 -> leave -> return -> edit to 29 -> stale 28 arrives -> 29 survives.
    const releaseInput = () => host.querySelector<HTMLInputElement>('[data-sv2-models-compaction] [data-settings-group="idle-release"] input')!;
    const submitBtn = () => host.querySelector<HTMLButtonElement>('[data-sv2-models-compaction] button[type="submit"]');
    await typeInput(releaseInput(), "28");
    await act(async () => submitBtn()!.click());
    await flush(3);
    expect(puts).toHaveLength(1);

    await act(async () => host.querySelector<HTMLButtonElement>('[data-settings-v2-tab="general"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-settings-v2-tab="models"]')!.click());
    await flush(12);
    card = await openModelsCompaction();
    expect(submitBtn()?.disabled).toBe(true);
    await typeInput(releaseInput(), "29");
    await act(async () => putReply(json({ manager: "assistant", idle_release_minutes: 28 })));
    await flush();
    expect(releaseInput().value).toBe("29");
    expect(readCompactionDraft("assistant")?.draft).toEqual({ idle_release_minutes: "29" });

    // 403 refusal persists across leaving and returning until credential changes.
    mode = "forbid";
    await act(async () => submitBtn()!.click());
    await flush();
    expect(submitBtn()).toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-settings-v2-tab="general"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-settings-v2-tab="models"]')!.click());
    await flush(12);
    await openModelsCompaction();
    expect(submitBtn()).toBeNull();

    await act(async () => setToken("models-fresh-token", "tok-m2"));
    await flush(12);
    await openModelsCompaction();
    expect(submitBtn()).not.toBeNull();
  });
});

describe("AgentsPage", () => {
  it("renders frequency-ordered consolidated cards without Repositories, tabbed CLI engines, and 1:1 right-rail TOC without duplicate Machines", async () => {
    history.replaceState(null, "", "/settings?tab=agents");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush(12);

    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Agents");
    expect(host.querySelector("[data-sv2-agents-page]")).not.toBeNull();

    // Consolidated Agent Preferences includes opening mode, details, and workflow board
    expect(host.querySelector('[data-settings-group="agent-preferences"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="agent-open"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="agent-details"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="workflow-board"]')).not.toBeNull();

    // List Display, CLI Engines, Agent Folders, and Named Sessions (Repositories moved to dedicated page)
    expect(host.querySelector('[data-settings-group="agents-display"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="repositories"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="agent-engines"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="herdr-sessions"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="agent-folders"]')).not.toBeNull();

    // The high-order terminal groups join the other specialist cards: folded by default, content preserved.
    for (const anchor of ["agent-preferences", "agents-display", "agent-engines", "agent-folders", "herdr-sessions"]) {
      const group = host.querySelector<HTMLElement>(`[data-settings-group="${anchor}"]`)!;
      const toggle = group.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]')!;
      expect(toggle, anchor).not.toBeNull();
      expect(toggle.getAttribute("aria-expanded"), anchor).toBe("false");
      expect(group.querySelector("[data-row], .sv2-engine-bar")!.closest("[inert]"), anchor).not.toBeNull();
    }

    const engineToggle = host.querySelector<HTMLButtonElement>('[data-settings-group="agent-engines"] [data-group-title] button[aria-expanded]')!;
    await act(async () => engineToggle.click());
    await flush();
    expect(engineToggle.getAttribute("aria-expanded")).toBe("true");

    // All 5 CLI engine tabs are present with legacy #settings-* anchor IDs
    const tabs = [...host.querySelectorAll<HTMLButtonElement>("[data-testid^=\"agent-engine-tab-\"]")];
    expect(tabs.map((b) => b.dataset.tab)).toEqual(["claude", "codex", "agy", "omp", "grok"]);
    expect(host.querySelector("#settings-claude")?.getAttribute("aria-selected")).toBe("true");
    expect(host.querySelector("#settings-codex")).not.toBeNull();

    // Switching tab updates active panel cleanly
    await act(async () => host.querySelector<HTMLButtonElement>("#settings-codex")!.click());
    await flush();
    expect(host.querySelector("#settings-codex")?.getAttribute("aria-selected")).toBe("true");
    expect(host.querySelector('[data-agent-engine-panel="codex"]')).not.toBeNull();

    // 1:1 right-rail TOC lists top-level Groups in order and NEVER leaks duplicate "Machines" or "Repositories" entries
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const tocLabels = [...rail!.querySelectorAll("button")].map((b) => b.textContent);
    expect(tocLabels).toEqual([
      "Agent preferences",
      "List Display",
      "CLI Engines",
      "Agent folders",
      "Named Sessions",
    ]);
    expect(tocLabels).not.toContain("Machines");
    expect(tocLabels).not.toContain("Repositories");
  });

  it("reveals CLI Engines from Settings search and still supports manual folding", async () => {
    history.replaceState(null, "", "/settings?tab=agents");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush(12);

    const group = host.querySelector<HTMLElement>('[data-settings-group="agent-engines"]')!;
    const toggle = group.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]')!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");

    const input = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "Codex");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    const result = [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")]
      .find((button) => button.textContent?.endsWith("›Codex"));
    expect(result).not.toBeUndefined();
    await act(async () => result!.click());
    await flush();

    expect(location.hash).toBe("#settings-codex");
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("#settings-codex")!.closest("[inert]")).toBeNull();
    expect(host.querySelector("#settings-codex")?.getAttribute("aria-selected")).toBe("true");

    await act(async () => toggle.click());
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 500));
    });
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector("#settings-codex")!.closest("[inert]")).not.toBeNull();
    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
  });

  it("reveals every folded Agents group when Modified only selects their category", async () => {
    history.replaceState(null, "", "/settings?tab=agents");
    Object.assign(getState(), {
      assistant: {
        manager: "default",
        agents_highlights: true,
        features: [{
          id: "agents_highlights",
          stage: "beta",
          effective: true,
          source: "override",
          cost: "none",
          display_placement: "advanced",
          settings_target: "agents.highlights",
        }],
      },
    });
    expect(getState().assistant?.agents_highlights).toBe(true);

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush(12);

    for (const anchor of ["agents-display", "agent-engines", "agent-folders"]) {
      expect(host.querySelector(`[data-settings-group="${anchor}"] [data-group-title] button[aria-expanded]`)?.getAttribute("aria-expanded")).toBe("false");
    }
    await act(async () => host.querySelector<HTMLButtonElement>("[data-settings-modified-filter]")!.click());
    await flush();

    expect(host.querySelector("[data-settings-modified-filter]")?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-settings-v2-tab="agents"]')).not.toBeNull();
    for (const anchor of ["agents-display", "agent-engines", "agent-folders"]) {
      const group = host.querySelector<HTMLElement>(`[data-settings-group="${anchor}"]`)!;
      expect(group.querySelector('[data-group-title] button[aria-expanded]')?.getAttribute("aria-expanded"), anchor).toBe("true");
      expect(group.querySelector("[data-row], .sv2-engine-bar")!.closest("[inert]"), anchor).toBeNull();
    }
  });

  it("reveals folded Agents groups when their settings fail to load", async () => {
    stubApiFetch({ failAgentsDisplay: true, failEngine: true });
    history.replaceState(null, "", "/settings?tab=agents");
    await act(async () => {
      root.render(<AgentsPage section={null} />);
    });
    await flush(12);

    for (const anchor of ["agents-display", "agent-engines"]) {
      const group = host.querySelector<HTMLElement>(`[data-settings-group="${anchor}"]`)!;
      expect(group.querySelector('[role="alert"]'), anchor).not.toBeNull();
      expect(group.querySelector('[data-group-title] button[aria-expanded]')?.getAttribute("aria-expanded"), anchor).toBe("true");
      expect(group.querySelector('[role="alert"]')!.closest("[inert]"), anchor).toBeNull();
    }

    const toggle = host.querySelector<HTMLButtonElement>('[data-settings-group="agent-engines"] [data-group-title] button[aria-expanded]')!;
    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
  });

  it("reveals CLI Engines for a direct engine section without a hash and does not undo a later manual fold", async () => {
    history.replaceState(null, "", "/settings?tab=agents");
    expect(location.hash).toBe("");
    await act(async () => {
      root.render(<AgentsPage section="codex" />);
    });
    await flush();

    const group = host.querySelector<HTMLElement>('[data-settings-group="agent-engines"]')!;
    const toggle = group.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]')!;
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("#settings-codex")!.closest("[inert]")).toBeNull();
    expect(host.querySelector("#settings-codex")?.getAttribute("aria-selected")).toBe("true");

    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    await act(async () => {
      root.render(<AgentsPage section="codex" />);
    });
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
  });

  it("reveals CLI Engines for a legacy engine tab route without a hash", async () => {
    history.replaceState(null, "", "/settings?tab=codex");
    expect(location.hash).toBe("");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush(12);

    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Agents");
    expect(host.querySelector('[data-settings-group="agent-engines"] [data-group-title] button[aria-expanded]')?.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("#settings-codex")!.closest("[inert]")).toBeNull();
    expect(host.querySelector("#settings-codex")?.getAttribute("aria-selected")).toBe("true");
  });

  it("deep-links #settings-codex directly to the Codex engine tab and supports keyboard navigation", async () => {
    history.replaceState(null, "", "/settings?tab=agents#settings-codex");
    await act(async () => {
      root.render(<AgentsPage section="codex" />);
    });
    await flush();

    const codexTab = host.querySelector<HTMLButtonElement>("#settings-codex")!;
    expect(host.querySelector('[data-settings-group="agent-engines"] [data-group-title] button[aria-expanded]')?.getAttribute("aria-expanded")).toBe("true");
    expect(codexTab.closest("[inert]")).toBeNull();
    expect(codexTab.getAttribute("aria-selected")).toBe("true");
    expect(host.querySelector('[data-agent-engine-panel="codex"]')).not.toBeNull();

    // ArrowRight moves from codex -> agy
    await act(async () => {
      codexTab.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }));
    });
    await flush();
    expect(host.querySelector("#settings-agy")?.getAttribute("aria-selected")).toBe("true");
    expect(host.querySelector('[data-agent-engine-panel="agy"]')).not.toBeNull();
  });
});

describe("Agents advanced groups are single-layer folds", () => {
  async function renderAgents(section: Parameters<typeof AgentsPage>[0]["section"] = null) {
    await act(async () => {
      root.render(<AgentsPage section={section} />);
    });
    await flush(12);
  }
  const toggleOf = (anchor: string) =>
    host.querySelector<HTMLButtonElement>(`[data-settings-group="${anchor}"] [data-group-title] button[aria-expanded]`)!;
  const isOpen = (anchor: string) => toggleOf(anchor).getAttribute("aria-expanded") === "true";

  it("starts Agent preferences and Named Sessions collapsed under defaults and keeps controls mounted", async () => {
    await renderAgents();
    expect(toggleOf("agent-preferences").getAttribute("aria-expanded")).toBe("false");
    expect(toggleOf("herdr-sessions").getAttribute("aria-expanded")).toBe("false");
    // Folded content stays mounted (inert), so deep links and state survive the fold.
    expect(host.querySelector('[data-settings-row="agent-open"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="agent-details"]')).not.toBeNull();
    expect(host.querySelector("#settings-herdr-sessions")).not.toBeNull();
    expect(host.querySelector('[data-settings-row="agent-open"]')!.closest("[inert]")).not.toBeNull();
  });

  it.each([
    ["agent.details=1", () => localStorage.setItem("agent.details", "1")],
    ["agent.open=page", () => localStorage.setItem("agent.open", "page")],
    ["persona.agentDefaultView=term", () => localStorage.setItem("persona.agentDefaultView", "term")],
    ["persona.terminal.defaultMode=pane", () => localStorage.setItem("persona.terminal.defaultMode", "pane")],
  ])("reveals Agent preferences for the non-default preference %s", async (_label, setup) => {
    setup();
    await renderAgents();
    expect(isOpen("agent-preferences")).toBe(true);
    expect(host.querySelector('[data-settings-row="agent-details"]')!.closest("[inert]")).toBeNull();
  });

  it("reveals Agent preferences when the sidebar shell switch is on", async () => {
    Object.assign(getState(), { features: ["sessions_dimensions", "herdr_client", "pane_home_space"] });
    localStorage.setItem("sidebar.shell", "1");
    await renderAgents();
    expect(isOpen("agent-preferences")).toBe(true);
    expect(host.querySelector('[data-settings-row="sidebar-shell"]')!.closest("[inert]")).toBeNull();
  });

  it("reveals Agent preferences when always show sidebar Agents is on", async () => {
    localStorage.setItem("sidebar.agents.always_show", "1");
    await renderAgents();
    expect(isOpen("agent-preferences")).toBe(true);
    expect(host.querySelector('[data-settings-row="sidebar-agents-always-show"]')!.closest("[inert]")).toBeNull();
  });

  it("reveals Agent preferences when put in terminal is off", async () => {
    Object.assign(getState(), { features: ["sessions_dimensions", "herdr_client", "pane_home_space"] });
    localStorage.setItem("chat.putInTerminal", "0");
    await renderAgents();
    expect(isOpen("agent-preferences")).toBe(true);
    expect(host.querySelector('[data-settings-row="put-in-terminal"]')!.closest("[inert]")).toBeNull();
  });

  it("reveals Agent preferences when the workspace board is enabled", async () => {
    stubApiFetch({ boardEnabled: true });
    await renderAgents();
    expect(isOpen("agent-preferences")).toBe(true);
    expect(host.querySelector('[data-settings-row="workflow-board"]')!.closest("[inert]")).toBeNull();
  });

  it("reveals Named Sessions when a detected session exists", async () => {
    stubApiFetch({
      herdrSessions: { sessions: [{ name: "worker-1", running: true, blocked: false }], blocked: [], live: true },
    });
    await renderAgents();
    expect(isOpen("herdr-sessions")).toBe(true);
    expect(host.textContent).toContain("worker-1");
    expect(host.querySelector("#settings-herdr-sessions")!.closest("[inert]")).toBeNull();
  });

  it("reveals Named Sessions when a stored block has no detected session", async () => {
    stubApiFetch({ herdrSessions: { sessions: [], blocked: ["legacy-name"], live: true } });
    await renderAgents();
    expect(isOpen("herdr-sessions")).toBe(true);
    expect(host.textContent).toContain("legacy-name");
  });

  it("lets each group fold and unfold by hand and never nests a second fold inside Named Sessions", async () => {
    await renderAgents();
    for (const anchor of ["agent-preferences", "herdr-sessions"] as const) {
      const toggle = toggleOf(anchor);
      expect(toggle.getAttribute("aria-expanded")).toBe("false");
      await act(async () => toggle.click());
      await flush();
      expect(toggle.getAttribute("aria-expanded")).toBe("true");
      await act(async () => toggle.click());
      await flush();
      expect(toggle.getAttribute("aria-expanded")).toBe("false");
    }
    const herdrGroup = host.querySelector<HTMLElement>('[data-settings-group="herdr-sessions"]')!;
    // Exactly one disclosure trigger: the group header. The old inner DisclosureSection is gone.
    expect(herdrGroup.querySelectorAll("button[aria-expanded]").length).toBe(1);
    expect(herdrGroup.querySelector("#settings-herdr-sessions > button[aria-expanded]")).toBeNull();
  });

  it("does not reopen a manually folded preferences group from a late local preference read", async () => {
    await renderAgents();
    const toggle = toggleOf("agent-preferences");
    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");

    // The terminal row writes this non-default choice after mount; a later unrelated render must
    // not recompute the mount-time reveal signal and override the manual fold.
    localStorage.setItem("persona.terminal.defaultMode", "pane");
    await act(async () => {
      root.render(<AgentsPage section={null} />);
    });
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
  });

  it.each([
    ["#agent-preferences", "agent-preferences"],
    ["#agent-details", "agent-preferences"],
    ["#workflow-board", "agent-preferences"],
    ["#herdr-sessions", "herdr-sessions"],
  ])("reveals the group for the hash %s", async (hash, anchor) => {
    history.replaceState(null, "", `/settings?tab=agents${hash}`);
    await renderAgents();
    expect(isOpen(anchor)).toBe(true);
  });

  it("reveals Agent preferences from the #sidebar-shell row hash when home shells exist", async () => {
    Object.assign(getState(), { features: ["sessions_dimensions", "herdr_client", "pane_home_space"] });
    history.replaceState(null, "", "/settings?tab=agents#sidebar-shell");
    await renderAgents();
    expect(isOpen("agent-preferences")).toBe(true);
    expect(host.querySelector('[data-settings-row="sidebar-shell"]')!.closest("[inert]")).toBeNull();
  });

  it("reveals Named Sessions from Settings search and supports manual folding afterwards", async () => {
    history.replaceState(null, "", "/settings?tab=agents");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush(12);

    const toggle = toggleOf("herdr-sessions");
    expect(toggle.getAttribute("aria-expanded")).toBe("false");

    const input = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "herdr");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    // "herdr" is the language-neutral proper noun in the frozen search index and uniquely surfaces this entry.
    const results = [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")];
    expect(results.length).toBe(1);
    await act(async () => results[0].click());
    await flush();

    expect(location.hash).toBe("#settings-herdr-sessions");
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("#settings-herdr-sessions")!.closest("[inert]")).toBeNull();

    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
  });
});

let updateAlertText: ((value: string) => void) | undefined;
function AlertProbe({ initial }: { initial: string }) {
  const [text, setText] = useState(initial);
  updateAlertText = setText;
  return (
    <Group title="Advanced" anchor="alert-probe" collapsible>
      <p role="alert">{text}</p>
    </Group>
  );
}

describe("Collapsible settings alert edges", () => {
  it("does not reopen for unrelated DOM changes after a manual fold", async () => {
    await act(async () => {
      root.render(<AlertProbe initial="Read failed" />);
    });
    await flush();
    const group = host.querySelector<HTMLElement>('[data-settings-group="alert-probe"]')!;
    const toggle = group.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]')!;
    expect(toggle.getAttribute("aria-expanded")).toBe("true");

    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    await act(async () => {
      group.querySelector(".rounded-card")!.append(document.createElement("span"));
    });
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
  });

  it("opens when an existing empty alert gains text", async () => {
    await act(async () => {
      root.render(<AlertProbe initial="" />);
    });
    await flush();
    const group = host.querySelector<HTMLElement>('[data-settings-group="alert-probe"]')!;
    const toggle = group.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]')!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");

    await act(async () => updateAlertText?.("Read failed"));
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(group.querySelector('[role="alert"]')!.closest("[inert]")).toBeNull();
  });
});
