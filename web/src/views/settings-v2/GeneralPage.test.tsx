// @vitest-environment jsdom
// Settings v2 GeneralPage consolidation, 1:1 SSOT right-rail TOC, real read/write controls,
// and cross-domain boundary checks (#23352 PR 3).
import { act, Suspense } from "react";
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
import { feedCacheScope, scopedKey } from "../../lib/feed-cache";
import { loadPages } from "../../lib/lazy-page";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { defaultReplyMode } from "../../lib/reply-translation-mode";
import { writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { keepStartPage } from "../../lib/start-page";
import { getState, reset as resetStore } from "../../lib/store";
import { getTranslatePrefs, setTranslatePrefs } from "../../lib/translate";
import { Toasts } from "../../ui/atoms";
import { SettingsV2Shell } from "./SettingsV2Shell";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let appShell: HTMLDivElement;
let root: Root;

const json = (body: unknown) =>
  new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });

const flush = async (times = 8) => {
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
      this.cb(
        [{ contentRect: { width: scrollerWidth } } as ResizeObserverEntry],
        {} as ResizeObserver,
      );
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

beforeAll(async () => {
  await loadPages();
});

beforeEach(async () => {
  mediaState.phone = false;
  mediaState.reduced = false;
  localStorage.clear();
  writeSettingsScrollMode(false);
  await initI18n("en");
  installMockObservers(1052);
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.includes("/settings/account-language")) {
        return Promise.resolve(json({ locale: "en", configured: true }));
      }
      if (url.includes("/model-config/purposes/translate")) {
        return Promise.resolve(
          json({
            purpose: { id: "translate", effective: { provider: "openai", model: "gpt-4o-mini" } },
            providers: [{ id: "openai", name: "OpenAI" }],
          }),
        );
      }
      return Promise.resolve(json({}));
    }),
  );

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
  delete (window as { personaDesktop?: unknown }).personaDesktop;
  localStorage.clear();
  setTranslatePrefs({ enabled: false });
  writeSettingsScrollMode(false);
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

async function revealGroup(anchor: string) {
  const group = host.querySelector<HTMLElement>(`[data-settings-group="${anchor}"]`)!;
  const toggle = group.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]')!;
  expect(toggle).not.toBeNull();
  if (toggle.getAttribute("aria-expanded") === "false") {
    await act(async () => toggle.click());
    await flush();
  }
}

async function searchAndPick(query: string, title: string) {
  const input = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
  const nativeSetter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  await act(async () => {
    nativeSetter.call(input, query);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await flush();
  const results = [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")];
  const result = results.find((button) => button.textContent?.includes(title));
  expect(result, title).not.toBeUndefined();
  await act(async () => result!.click());
  await flush();
}

describe("Settings v2 GeneralPage", () => {
  it("consolidates General into 5 titled cards with 1:1 right-rail TOC, zero footers, and zero cross-domain clutter", async () => {
    history.replaceState(null, "", "/settings?tab=general");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Exactly 5 top-level titled cards, zero untitled cards, zero outer footers.
    const groups = [...host.querySelectorAll<HTMLElement>("[data-group]")];
    expect(groups).toHaveLength(5);
    const titles = groups.map((g) => g.querySelector("[data-group-title]")?.textContent?.trim());
    expect(titles).toEqual(["Language", "Translation", "Start & Main Chat", "Templates", "About Persona"]);
    expect(host.querySelectorAll("[data-group-footer]")).toHaveLength(0);

    // SSOT right-rail TOC matches the 5 cards 1:1.
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const tocItems = [...rail!.querySelectorAll("button")].map((b) => b.textContent?.trim());
    expect(tocItems).toEqual(titles);

    const hints = [...host.querySelectorAll<HTMLElement>("[data-row-hint]")];
    expect(hints.length).toBeGreaterThanOrEqual(6);
    expect(hints.every((hint) => hint.classList.contains("whitespace-normal") && !hint.hasAttribute("data-compact-hint"))).toBe(true);

    // Cross-domain sections (Approvals, Hub list, This browser, Agent preferences) are absent from General.
    expect(host.querySelector('[data-settings-group="outward-confirmation"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="agent-preferences"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="hubs"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="this-browser"]')).toBeNull();

    // About Persona links to the repository and renders Developing Persona toggle.
    const repoLink = host.querySelector<HTMLAnchorElement>('a[href="https://github.com/nwverse/persona"]');
    expect(repoLink).not.toBeNull();
    expect(host.querySelector('[data-settings-row="developing-persona"]')).not.toBeNull();
  });

  it("folds low-frequency cards by default while language stays direct and expanded controls still write", async () => {
    history.replaceState(null, "", "/settings?tab=general");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const language = host.querySelector<HTMLElement>('[data-settings-group="general-basics"]')!;
    expect(language.querySelector('[data-group-title] [aria-expanded]')).toBeNull();
    expect(language.querySelector("[data-settings-select]")!.closest("[inert]")).toBeNull();

    for (const anchor of ["settings-translation", "start-page", "templates", "about-persona"]) {
      const group = host.querySelector<HTMLElement>(`[data-settings-group="${anchor}"]`)!;
      const toggle = group.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]');
      expect(toggle, anchor).not.toBeNull();
      expect(toggle!.getAttribute("aria-expanded"), anchor).toBe("false");
      expect(group.querySelector("[data-settings-row]")!.closest("[inert]"), anchor).not.toBeNull();
    }

    const translation = host.querySelector<HTMLElement>('[data-settings-group="settings-translation"]')!;
    const toggle = translation.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]')!;
    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("true");

    const autoSwitch = translation.querySelector<HTMLButtonElement>('[data-settings-row="translate-auto"] [role="switch"]')!;
    expect(autoSwitch.closest("[inert]")).toBeNull();
    expect(autoSwitch.getAttribute("aria-checked")).toBe("false");
    await act(async () => autoSwitch.click());
    expect(autoSwitch.getAttribute("aria-checked")).toBe("true");
    expect(getTranslatePrefs().enabled).toBe(true);
    await act(async () => autoSwitch.click());
    expect(autoSwitch.getAttribute("aria-checked")).toBe("false");
    expect(getTranslatePrefs().enabled).toBe(false);
  });

  it("opens a folded card automatically for a row deep link", async () => {
    history.replaceState(null, "", "/settings?tab=general#reply-motion");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const group = host.querySelector<HTMLElement>('[data-settings-group="start-page"]')!;
    const toggle = group.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]');
    expect(toggle).not.toBeNull();
    expect(toggle!.getAttribute("aria-expanded")).toBe("true");
    expect(group.querySelector('[data-settings-row="reply-motion"]')!.closest("[inert]")).toBeNull();
  });

  it("expands a folded group from the right-rail TOC", async () => {
    history.replaceState(null, "", "/settings?tab=general");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const button = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-toc="rail"] button')]
      .find((item) => item.textContent?.trim() === "Translation")!;
    await act(async () => button.click());
    await flush();

    const group = host.querySelector<HTMLElement>('[data-settings-group="settings-translation"]')!;
    expect(group.querySelector('[data-group-title] button[aria-expanded]')!.getAttribute("aria-expanded")).toBe("true");
    expect(group.querySelector('[data-settings-row="translate-auto"]')!.closest("[inert]")).toBeNull();
  });

  it("expands a folded group from a settings search result", async () => {
    history.replaceState(null, "", "/settings?tab=general");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    await searchAndPick("自动翻译", "自动翻译");

    expect(location.hash).toBe("#translate-auto");
    const group = host.querySelector<HTMLElement>('[data-settings-group="settings-translation"]')!;
    expect(group.querySelector('[data-group-title] button[aria-expanded]')!.getAttribute("aria-expanded")).toBe("true");
    expect(group.querySelector('[data-settings-row="translate-auto"]')!.closest("[inert]")).toBeNull();
  });

  it("keeps folded navigation working with Modified and Scroll all", async () => {
    localStorage.setItem("persona.startPage", "inbox");
    history.replaceState(null, "", "/settings?tab=general");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const modified = host.querySelector<HTMLButtonElement>("[data-settings-modified-filter]")!;
    await act(async () => modified.click());
    await flush();
    expect(modified.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-settings-v2-tab="general"]')).not.toBeNull();

    const tocButton = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-toc="rail"] button')]
      .find((item) => item.textContent?.trim() === "Translation")!;
    await act(async () => tocButton.click());
    await flush();
    expect(host.querySelector('[data-settings-group="settings-translation"] [data-group-title] button[aria-expanded]')!.getAttribute("aria-expanded")).toBe("true");

    await act(async () => host.querySelector<HTMLButtonElement>("[data-settings-scroll-mode-toggle]")!.click());
    await act(async () => vi.dynamicImportSettled());
    await flush();
    expect(host.querySelector("[data-settings-v2-stream]")).not.toBeNull();
    expect(host.querySelector('[data-settings-v2-stream-section="general"]')?.getAttribute("data-settings-v2-mounted")).toBe("true");

    let toggle = host.querySelector<HTMLButtonElement>('[data-settings-group="settings-translation"] [data-group-title] button[aria-expanded]')!;
    if (toggle.getAttribute("aria-expanded") === "true") {
      await act(async () => toggle.click());
      await flush();
    }
    await searchAndPick("自动翻译", "自动翻译");

    toggle = host.querySelector<HTMLButtonElement>('[data-settings-group="settings-translation"] [data-group-title] button[aria-expanded]')!;
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector('[data-settings-row="translate-auto"]')!.closest("[inert]")).toBeNull();
    expect(modified.getAttribute("aria-pressed")).toBe("true");
  });

  it("switches translation off for the assistant, holds the rows that need it, and brings them back", async () => {
    const purpose = { id: "translate", revision: 4, can_disable: true, disabled: false, effective: { provider: "openai", model: "gpt-4o-mini" } };
    const writes: unknown[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (!String(input).includes("/model-config/purposes/translate")) return Promise.resolve(json({}));
      if (init?.method === "PATCH") {
        const body = JSON.parse(String(init.body)) as { disabled: boolean };
        writes.push(body);
        purpose.revision += 1;
        purpose.disabled = body.disabled;
      }
      return Promise.resolve(json({ purpose: { ...purpose }, providers: [{ id: "openai", name: "OpenAI" }] }));
    }));
    history.replaceState(null, "", "/settings?tab=general");
    await act(async () => root.render(<Suspense fallback={null}><SettingsV2Shell onToggleSidebar={() => {}} /></Suspense>));
    await flush();
    await revealGroup("settings-translation");
    const row = (anchor: string) => host.querySelector<HTMLElement>(`[data-settings-row="${anchor}"]`);
    const toggle = (anchor: string) => row(anchor)!.querySelector<HTMLButtonElement>('[role="switch"]')!;
    expect(toggle("translate-allow").getAttribute("aria-checked")).toBe("true");
    await act(async () => toggle("translate-auto").click());
    expect(row("translate-target")).not.toBeNull();

    await act(async () => toggle("translate-allow").click());
    await flush();
    expect(writes).toEqual([{ revision: 4, disabled: true }]);
    expect(toggle("translate-allow").getAttribute("aria-checked")).toBe("false");
    expect(toggle("translate-auto").disabled).toBe(true);
    expect(row("translate-auto")!.textContent).toContain("Turn on Allow translation above to use this.");
    expect(row("translate-target")).toBeNull();
    expect(getTranslatePrefs().enabled).toBe(true); // this browser's own choice is kept

    await act(async () => toggle("translate-allow").click());
    await flush();
    expect(writes[1]).toEqual({ revision: 5, disabled: false });
    expect(toggle("translate-auto").getAttribute("aria-checked")).toBe("true");
    expect(row("translate-target")).not.toBeNull();
    await act(async () => toggle("translate-auto").click()); // the preference outlives the page in this module
  });

  it("has no assistant-wide translation switch on a hub that cannot switch it off", async () => {
    history.replaceState(null, "", "/settings?tab=general");
    await act(async () => root.render(<Suspense fallback={null}><SettingsV2Shell onToggleSidebar={() => {}} /></Suspense>));
    await flush();
    await revealGroup("settings-translation");
    expect(host.querySelector('[data-settings-row="translate-auto"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="translate-allow"]')).toBeNull();
  });

  it("keeps the Lark chat picker recoverable after a load failure without a misleading empty list", async () => {
    let failConversations = true;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/lark/pinned")) return Promise.resolve(json({ conversations: [] }));
      if (url.includes("/lark/conversations")) {
        if (failConversations) {
          return Promise.resolve(
            new Response(JSON.stringify({ error: "boom" }), {
              status: 500,
              headers: { "Content-Type": "application/json" },
            }),
          );
        }
        return Promise.resolve(json({ conversations: [{ id: "c1", name: "Design review" }] }));
      }
      if (url.includes("/model-config/purposes/translate")) {
        return Promise.resolve(
          json({ purpose: { id: "translate", can_disable: false, effective: {} }, providers: [] }),
        );
      }
      return Promise.resolve(json({}));
    }));
    history.replaceState(null, "", "/settings?tab=general");
    await act(async () => root.render(<Suspense fallback={null}><SettingsV2Shell onToggleSidebar={() => {}} /></Suspense>));
    await flush();
    await revealGroup("settings-translation");

    const row = (anchor: string) => host.querySelector<HTMLElement>(`[data-settings-row="${anchor}"]`)!;
    await act(async () => row("translate-auto").querySelector<HTMLButtonElement>('[role="switch"]')!.click());
    await flush();
    await act(async () => row("translate-lark-chats").click());
    await flush();

    // Dialog portals into document.body.
    const dialog = document.body;
    const larkError = dialog.querySelector("[data-lark-chat-load-error]")!;
    expect(larkError).not.toBeNull();
    expect(larkError.textContent).toContain("The service ran into a problem");
    expect(larkError.textContent).not.toContain("HTTP 500");
    expect(dialog.textContent).not.toContain("No Lark chats");
    const retry = dialog.querySelector<HTMLButtonElement>('[data-testid="lark-chat-retry"]');
    expect(retry).not.toBeNull();

    failConversations = false;
    await act(async () => retry!.click());
    await flush();
    expect(dialog.querySelector("[data-lark-chat-load-error]")).toBeNull();
    expect(dialog.textContent).toContain("Design review");
  });

  it.each([
    ["without selected chats", []],
    ["with a selected chat", [{ id: "c1", name: "Design review" }]],
  ])(
    "keeps loading feedback visible while retrying Lark chats (%s)",
    async (_label, selectedChats) => {
      if (selectedChats.length) setTranslatePrefs({ chats: selectedChats });
      let conversationsCalls = 0;
      let resolveRetry: ((response: Response) => void) | null = null;
      vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
        const url = String(input);
        if (url.includes("/lark/pinned")) return Promise.resolve(json({ conversations: [] }));
        if (url.includes("/lark/conversations")) {
          conversationsCalls += 1;
          if (conversationsCalls === 1) {
            return Promise.resolve(
              new Response(JSON.stringify({ error: "boom" }), {
                status: 500,
                headers: { "Content-Type": "application/json" },
              }),
            );
          }
          return new Promise<Response>((resolve) => {
            resolveRetry = resolve;
          });
        }
        if (url.includes("/model-config/purposes/translate")) {
          return Promise.resolve(
            json({ purpose: { id: "translate", can_disable: false, effective: {} }, providers: [] }),
          );
        }
        return Promise.resolve(json({}));
      }));
      history.replaceState(null, "", "/settings?tab=general");
      await act(async () => root.render(<Suspense fallback={null}><SettingsV2Shell onToggleSidebar={() => {}} /></Suspense>));
      await flush();
      await revealGroup("settings-translation");

      const row = (anchor: string) => host.querySelector<HTMLElement>(`[data-settings-row="${anchor}"]`)!;
      await act(async () => row("translate-auto").querySelector<HTMLButtonElement>('[role="switch"]')!.click());
      await flush();
      await act(async () => row("translate-lark-chats").click());
      await flush();

      const dialog = document.querySelector<HTMLElement>('[role="dialog"]')!;
      expect(dialog.querySelector("[data-lark-chat-load-error]")).not.toBeNull();
      const retry = dialog.querySelector<HTMLButtonElement>('[data-testid="lark-chat-retry"]')!;

      // The retry is still in flight: the empty state must not replace the error retry, and a loading indicator stays.
      await act(async () => retry.click());
      await flush(3);
      expect(resolveRetry).not.toBeNull();
      expect(dialog.textContent).not.toContain("No Lark chats");
      const loading = dialog.querySelector('[role="status"]');
      expect(loading).not.toBeNull();
      expect(loading?.textContent).toContain("Loading Lark chats");
      if (selectedChats.length) {
        // Already chosen rows stay visible while the new list loads, with the loading hint alongside them.
        expect(dialog.textContent).toContain("Design review");
      }

      await act(async () => resolveRetry!(json({ conversations: [{ id: "c2", name: "Engineering" }] })));
      await flush();
      expect(dialog.querySelector("[data-lark-chat-load-error]")).toBeNull();
      expect(dialog.textContent).toContain("Engineering");
      expect(dialog.querySelector('[role="status"]')).toBeNull();
    },
  );

  it("keeps Translation in one card when Auto-translate turns on and persists real controls", async () => {
    history.replaceState(null, "", "/settings?tab=general");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();
    await revealGroup("settings-translation");

    // Turn on Auto-translate: target language and mail toggle appear inside the same Translation card.
    const autoSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="translate-auto"] [role="switch"]',
    )!;
    expect(autoSwitch.getAttribute("aria-checked")).toBe("false");
    expect(host.querySelector('[data-settings-row="translate-target"]')).toBeNull();

    await act(async () => autoSwitch.click());
    await flush();

    expect(autoSwitch.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector('[data-settings-row="translate-target"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="translate-mail"]')).not.toBeNull();
    // Still strictly 5 cards (zero fragmented sub-cards).
    expect(host.querySelectorAll("[data-group]")).toHaveLength(5);

    // Change target language and reply display mode.
    const targetSelect = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="translate-target"] [data-settings-select]',
    )!;
    await act(async () => targetSelect.click());
    const jaOption = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')]
      .find((el) => el.textContent?.includes("日本語"))!;
    await act(async () => jaOption.click());
    expect(getTranslatePrefs().target).toBe("ja");

    const replySelect = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="translate-reply-display"] [data-settings-select]',
    )!;
    await act(async () => replySelect.click());
    const translationOnly = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')]
      .find((el) => el.textContent?.includes("Translation only") || el.textContent?.includes("仅显示译文"))!;
    await act(async () => translationOnly.click());
    expect(defaultReplyMode()).toBe("translation");

    // Toggle main chat controls and verify persistence.
    await revealGroup("start-page");
    const starredSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="starred-messages"] [role="switch"]',
    )!;
    await act(async () => starredSwitch.click());
    expect(starredSwitch.getAttribute("aria-checked")).toBe("true");

    const returnSelect = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="main-chat-return-position"] [data-settings-select]',
    )!;
    await act(async () => returnSelect.click());
    const menuItems = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')];
    await act(async () => menuItems[1]!.click());
    expect(returnSelect.dataset.value).toBe("restore");

    // Clicking Translation model navigates to Models › uses › translate.
    const modelRow = host.querySelector<HTMLButtonElement>('[data-settings-row="translate-model"]')!;
    await act(async () => modelRow.click());
    await flush();
    expect(location.search).toContain("tab=models");
    expect(location.search).toContain("purpose=translate");
  });

  it("includes Desktop app local options inside About Persona when running in Persona Desktop", async () => {
    const openLocalSettings = vi.fn();
    (window as { personaDesktop?: unknown }).personaDesktop = { openLocalSettings };

    history.replaceState(null, "", "/settings?tab=general");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Still 5 titled cards — Desktop options lives cleanly inside About Persona.
    expect(host.querySelectorAll("[data-group]")).toHaveLength(5);
    await revealGroup("about-persona");
    const desktopBtn = host.querySelector<HTMLButtonElement>('[data-settings-row="desktop-options"]')!;
    expect(desktopBtn).not.toBeNull();
    await act(async () => desktopBtn.click());
    expect(openLocalSettings).toHaveBeenCalledOnce();
  });

  it("opens a shared template link in preview mode without writing any setting automatically", async () => {
    const encoded = btoa(JSON.stringify({
      persona_template: 1,
      id: "phone-console",
      name: "Phone Console",
      browser: { phone_nav: "tabs" },
    })).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");

    history.replaceState(null, "", `/settings?tab=general&template=${encoded}`);
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Preview dialog opens with link notice, parameter is stripped, and phone_nav is untouched until Apply.
    expect(location.search).toBe("?tab=general");
    expect(localStorage.getItem("persona.phone-nav")).toBeNull();
    const dialog = document.body.querySelector<HTMLElement>('[role="dialog"]');
    expect(dialog).not.toBeNull();
    expect(dialog!.textContent).toContain("Phone Console");
    expect(dialog!.textContent).toContain("This template came from a link");
    expect(dialog!.querySelector("[data-template-items]")?.textContent).toContain("Phone navigation");
  });

  it("resolves legacy saved 'health' start page to standalone p:health/home in Settings v2 Start & Main Chat", async () => {
    setRosterDefault("assistant");
    Object.assign(getState(), { conn: "online", features: ["extensions", "extension_ui_slots"] });
    const healthPlace = { extension: "health", extension_name: "Health", id: "home", title: "Health", placement: "nav_page", icon: "heart" };
    const prevFetch = vi.mocked(fetch).getMockImplementation();
    vi.mocked(fetch).mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.includes("/extensions/-/ui") || url.includes("/plugins/-/ui")) return Promise.resolve(json({ ui: [healthPlace] }));
      return prevFetch ? prevFetch(input, init) : Promise.resolve(json({}));
    });
    const cacheKey = scopedKey(feedCacheScope(), "ext-places:assistant")!;
    localStorage.setItem(cacheKey, JSON.stringify([healthPlace]));
    keepStartPage("health");
    try {
      history.replaceState(null, "", "/settings?tab=general");
      await act(async () => {
        root.render(
          <Suspense fallback={null}>
            <SettingsV2Shell onToggleSidebar={() => {}} />
          </Suspense>,
        );
      });
      await flush();
      await revealGroup("start-page");

      const row = host.querySelector<HTMLElement>('[data-settings-row="open-on"]')!;
      const select = row.querySelector<HTMLButtonElement>("[data-settings-select]")!;
      expect(select.dataset.value).toBe("p:health/home");
      await act(async () => select.click());
      const options = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')];
      expect(options.some((o) => o.disabled)).toBe(false);
      await act(async () => select.click());
      expect(row.textContent).not.toContain("isn't available");
    } finally {
      keepStartPage("");
      resetStore();
      resetManagerChoice();
    }
  });
  it("strips the HTTP status tail from a failed translation save toast", async () => {
    const purpose = { id: "translate", revision: 4, can_disable: true, disabled: false, effective: { provider: "openai", model: "gpt-4o-mini" } };
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (!String(input).includes("/model-config/purposes/translate")) return Promise.resolve(json({}));
      if (init?.method === "PATCH") {
        return Promise.resolve(new Response(JSON.stringify({ user_message: "Translation setting could not be saved." }), {
          status: 500,
          headers: { "Content-Type": "application/json" },
        }));
      }
      return Promise.resolve(json({ purpose: { ...purpose }, providers: [{ id: "openai", name: "OpenAI" }] }));
    }));
    history.replaceState(null, "", "/settings?tab=general");
    await act(async () => root.render(<Suspense fallback={null}><SettingsV2Shell onToggleSidebar={() => {}} /><Toasts /></Suspense>));
    await flush();
    await revealGroup("settings-translation");
    const row = host.querySelector<HTMLElement>('[data-settings-row="translate-allow"]')!;
    await act(async () => row.querySelector<HTMLButtonElement>('[role="switch"]')!.click());
    await flush();
    expect(document.body.textContent).toContain("Translation setting could not be saved.");
    expect(document.body.textContent).not.toContain("HTTP 500");
  });

});
