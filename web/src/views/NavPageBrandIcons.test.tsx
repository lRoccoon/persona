// @vitest-environment jsdom
// Monochrome alpha-mask template nav icons across all nav_page surfaces (#18267):
// desktop expanded Sidebar (the page list's rows, its More fold included), collapsed SidebarRail + More menu,
// mobile NavGrid + More menu, ExtensionNavPage top bar, Settings › Sidebar pages, and ⌘K Palette.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { UIPlace } from "../lib/extension-ui";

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

const TEMPLATE_ICON = "/api/v1/extensions/example-brand/-/nav-icon?v=2.0.0";
const FAIL_ICON = "/api/v1/extensions/example-fail/-/nav-icon?v=1.0.0";
const BROKEN_PNG_ICON = "/api/v1/extensions/example-corrupt/-/nav-icon?v=1.0.0";
const HIDDEN_ICON = "/api/v1/extensions/example-hidden/-/nav-icon?v=3.1.0";
const LEGACY_COLOR_ICON = "/api/v1/extensions/example-brand/-/icon?v=2.0.0";

const state = vi.hoisted(() => ({ places: [] as UIPlace[] }));

vi.mock("../lib/extension-slots", async (original) => ({
  ...(await original<typeof import("../lib/extension-slots")>()),
  useExtensionSlot: (placement: string) => state.places.filter((p) => p.placement === placement),
  useExtensionPlaceLookup: () => (extension: string, id: string) => state.places.find((p) => p.extension === extension && p.id === id),
}));

vi.mock("./settings/ExtensionView", () => ({
  ExtensionUI: () => null,
}));

import { initI18n } from "../i18n";
import { setToken } from "../lib/api";
import { setSidebarCollapsed } from "../lib/layout";
import { resetManagerChoice } from "../lib/manager-choice";
import { resetLocalEnabledNavPages, restoreLocalEnabledNavPages } from "../lib/sidebar-display";
import { setSidebarIconMode } from "../lib/sidebar-icons";
import { resetSidebarPrefs, setPageShown } from "../lib/sidebar-pages";
import { reset } from "../lib/store";
import { ExtensionNavPage } from "./extensions/ExtensionSlots";
import { Palette } from "./shell/overlays/Palette";
import { SidebarPagesGroup } from "./settings-v2/AppearancePagesCard";
import { NavGrid, Sidebar, SidebarRail, useNavPages, type NavPage } from "./shell/navigation/Sidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const VALID_PNG_BYTES = new Uint8Array(64);
const CORRUPT_PNG_BYTES = new Uint8Array(99);
let host: HTMLDivElement;
let root: Root;
let iconFetches: string[];
let blobCorrupt: Set<string>;
let revokedUrls: string[];

const flush = async () => {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const waitForEl = async <T extends Element>(query: () => T | null): Promise<T> => {
  let found: T | null = null;
  await vi.waitFor(async () => {
    await act(async () => {
      await Promise.resolve();
    });
    found = query();
    expect(found).not.toBeNull();
  });
  return found!;
};

function defaultPlaces(): UIPlace[] {
  return [
    {
      extension: "example-brand",
      extension_name: "Example Brand",
      id: "home",
      title: "Brand Home",
      placement: "nav_page",
      icon: "calendar",
      icon_color: "blue",
      nav_icon_url: TEMPLATE_ICON,
      badge: { text: "3", tone: "neutral" },
    },
    {
      extension: "example-plain",
      extension_name: "Example Plain",
      id: "notes",
      title: "Plain Notes",
      placement: "nav_page",
      icon: "list",
      icon_color: "green",
    },
    {
      extension: "-pages",
      extension_name: "Persona",
      id: "index",
      title: "Dashboards",
      placement: "nav_page",
      icon: "chart",
    },
  ];
}

const linkByLabel = (label: string) =>
  [...host.querySelectorAll<HTMLAnchorElement>("a")].find(
    (a) => (a.getAttribute("aria-label") ?? "").startsWith(label) || a.textContent?.includes(label) || a.title.startsWith(label),
  )!;

function expectTemplateGlyph(el: HTMLElement, expectedPx: number) {
  expect(el.getAttribute("aria-hidden")).toBe("true");
  expect(el.style.width).toBe(`${expectedPx}px`);
  expect(el.style.height).toBe(`${expectedPx}px`);
  expect(el.style.backgroundColor.toLowerCase()).toBe("currentcolor");
  const mask = el.style.maskImage || el.style.webkitMaskImage || el.getAttribute("style") || "";
  expect(mask).toContain("blob:nav-icon-");
  const rawStyle = el.getAttribute("style") ?? "";
  expect(rawStyle).toMatch(/mask-image:\s*url\(/i);
  expect(rawStyle).toMatch(/mask-size:\s*contain/i);
  expect(rawStyle).toMatch(/mask-repeat:\s*no-repeat/i);
  expect(rawStyle).toMatch(/mask-position:\s*center/i);
}

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  resetLocalEnabledNavPages();
  restoreLocalEnabledNavPages([
    "p:example-brand/home",
    "p:example-plain/notes",
    "p:-pages/index",
    "p:example-stale/legacy",
    "p:example-fail/missing",
    "p:example-corrupt/corrupt",
    "p:example-color/color",
    "p:example-hidden/more",
  ]);
  resetSidebarPrefs();
  resetManagerChoice();
  setSidebarCollapsed(false);
  setSidebarIconMode("monochrome");
  setToken(`synthetic-${Math.random()}`);
  state.places = defaultPlaces();
  iconFetches = [];
  blobCorrupt = new Set();
  revokedUrls = [];
  let blobSeq = 0;

  // Deterministic offscreen Image decoder stub for jsdom (valid PNGs fire onload; corrupt ones fire onerror).
  class MockImage {
    decoding = "";
    referrerPolicy = "";
    naturalWidth = 0;
    naturalHeight = 0;
    onload: (() => void) | null = null;
    onerror: (() => void) | null = null;
    private _src = "";
    get src() {
      return this._src;
    }
    set src(value: string) {
      this._src = value;
      queueMicrotask(() => {
        if (blobCorrupt.has(value)) {
          this.onerror?.();
          return;
        }
        this.naturalWidth = 64;
        this.naturalHeight = 64;
        this.onload?.();
      });
    }
  }
  vi.stubGlobal("Image", MockImage);

  Object.defineProperty(URL, "createObjectURL", {
    configurable: true,
    value: vi.fn((blob: Blob) => {
      const url = `blob:nav-icon-${++blobSeq}`;
      if (blob.size === CORRUPT_PNG_BYTES.byteLength) blobCorrupt.add(url);
      return url;
    }),
  });
  Object.defineProperty(URL, "revokeObjectURL", {
    configurable: true,
    value: vi.fn((u: string) => {
      revokedUrls.push(u);
    }),
  });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string) => {
      if (input.includes("/-/nav-icon") || input.includes("/-/icon")) {
        iconFetches.push(input);
        if (input.includes("example-fail")) {
          return new Response("not found", { status: 404, headers: { "Content-Type": "text/plain" } });
        }
        const body = input.includes("example-corrupt") ? CORRUPT_PNG_BYTES : VALID_PNG_BYTES;
        return new Response(body, { status: 200, headers: { "Content-Type": "image/png" } });
      }
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    }),
  );
  history.replaceState(null, "", "/");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
});

describe("nav_page monochrome template nav icons (#18267)", () => {
  it("exposes navIconUrl from UIPlace.nav_icon_url in useNavPages and omits it for plain extensions, built-ins, -pages, and stale icon_url", async () => {
    state.places = [
      ...defaultPlaces(),
      {
        extension: "example-stale",
        extension_name: "Example Stale",
        id: "legacy",
        title: "Stale Legacy",
        placement: "nav_page",
        icon: "doc",
        icon_url: LEGACY_COLOR_ICON,
      } as UIPlace,
    ];
    let captured: NavPage[] = [];
    function Capture() {
      captured = useNavPages().all;
      return null;
    }
    act(() => root.render(<Capture />));
    await flush();
    expect(captured.find((p) => p.k === "p:example-brand/home")?.navIconUrl).toBe(TEMPLATE_ICON);
    expect(captured.find((p) => p.k === "p:example-plain/notes")?.navIconUrl).toBeUndefined();
    expect(captured.find((p) => p.k === "p:-pages/index")?.navIconUrl).toBeUndefined();
    expect(captured.find((p) => p.k === "p:example-stale/legacy")?.navIconUrl).toBeUndefined();
    expect(captured.find((p) => p.k === "inbox")?.navIconUrl).toBeUndefined();
  });

  it("renders monochrome mask-image glyph in desktop Sidebar inheriting Monochrome and Colored icon_color, with zero <img> tags", async () => {
    // the extensions' pages wait under the page list's More: opened, so their rows are drawn
    localStorage.setItem("fold:pages:more", "0");
    // 1. Monochrome mode (default)
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    const brandRow = linkByLabel("Brand Home");
    const templateGlyph = await waitForEl(() => brandRow.querySelector<HTMLElement>("[data-nav-template-icon]"));
    expectTemplateGlyph(templateGlyph, 15);
    expect(brandRow.querySelector("img")).toBeNull();
    expect(brandRow.querySelector("svg")).toBeNull();
    // Sits inline inside the standard monochrome ink span (no tile background/border/backing)
    const iconWrapper = templateGlyph.parentElement!.parentElement!;
    expect(iconWrapper.className).toBe("text-ink-3");
    expect(iconWrapper.hasAttribute("style")).toBe(false);

    // 2. Colored sidebar icons mode (#10822): template glyph inherits icon_color when inactive and text-ink when active
    act(() => setSidebarIconMode("colored"));
    await flush();
    expect(iconWrapper.style.color).toBe("var(--hue-blue)");

    // Active state: keeps open row's text-ink and drops icon_color override
    act(() =>
      root.render(
        <Sidebar route={{ name: "extension", extension: "example-brand", ui: "home" }} onSearch={() => {}} onNewAgent={() => {}} />,
      ),
    );
    await flush();
    const activeBrandRow = linkByLabel("Brand Home");
    const activeGlyph = await waitForEl(() => activeBrandRow.querySelector<HTMLElement>("[data-nav-template-icon]"));
    expectTemplateGlyph(activeGlyph, 15);
    const activeIconWrapper = activeGlyph.parentElement!.parentElement!;
    expect(activeIconWrapper.className).toBe("text-ink");
    expect(activeIconWrapper.style.color).toBe("");

    // Plain extension and synthetic -pages never mount template masks or <img>
    const plainRow = linkByLabel("Plain Notes");
    expect(plainRow.querySelector("[data-nav-template-icon]")).toBeNull();
    expect(plainRow.querySelector("img")).toBeNull();
    expect(plainRow.querySelector("svg")!.parentElement!.style.color).toBe("var(--hue-green)");

    const dashRow = linkByLabel("Dashboards");
    expect(dashRow.querySelector("[data-nav-template-icon]")).toBeNull();
    expect(dashRow.querySelector("img")).toBeNull();
    expect(dashRow.querySelector("svg")).not.toBeNull();
  });

  it("falls back seamlessly to semantic <Icon> on 404 fetch, broken PNG decode, or full-color /-/icon URL", async () => {
    setSidebarIconMode("colored");
    state.places = [
      ...defaultPlaces(),
      {
        extension: "example-fail",
        extension_name: "Example Fail",
        id: "missing",
        title: "Missing Template",
        placement: "nav_page",
        icon: "bell",
        icon_color: "orange",
        nav_icon_url: FAIL_ICON,
      },
      {
        extension: "example-corrupt",
        extension_name: "Example Corrupt",
        id: "corrupt",
        title: "Corrupt Template",
        placement: "nav_page",
        icon: "star",
        icon_color: "purple",
        nav_icon_url: BROKEN_PNG_ICON,
      },
      {
        extension: "example-color",
        extension_name: "Example Color",
        id: "color",
        title: "Disallowed Color",
        placement: "nav_page",
        icon: "doc",
        icon_color: "teal",
        nav_icon_url: LEGACY_COLOR_ICON,
      },
    ];
    for (const k of ["p:example-brand/home", "p:example-fail/missing", "p:example-corrupt/corrupt", "p:example-color/color"]) {
      setPageShown(k, true);
    }

    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await waitForEl(() => linkByLabel("Brand Home").querySelector("[data-nav-template-icon]"));
    await flush();

    // 404 fetch -> semantic fallback with icon_color preserved
    const failRow = linkByLabel("Missing Template");
    expect(failRow.querySelector("[data-nav-template-icon]")).toBeNull();
    expect(failRow.querySelector("img")).toBeNull();
    expect(failRow.querySelector("svg")).not.toBeNull();
    expect(failRow.querySelector("svg")!.parentElement!.parentElement!.style.color).toBe("var(--hue-orange)");

    // Corrupt PNG decode -> semantic fallback with icon_color preserved and objectURL revoked
    const corruptRow = linkByLabel("Corrupt Template");
    expect(corruptRow.querySelector("[data-nav-template-icon]")).toBeNull();
    expect(corruptRow.querySelector("img")).toBeNull();
    expect(corruptRow.querySelector("svg")).not.toBeNull();
    expect(corruptRow.querySelector("svg")!.parentElement!.parentElement!.style.color).toBe("var(--hue-purple)");
    expect(revokedUrls.length).toBeGreaterThanOrEqual(1);

    // Full-color /-/icon URL passed in nav_icon_url -> never fetched, falls back to semantic icon
    const colorRow = linkByLabel("Disallowed Color");
    expect(colorRow.querySelector("[data-nav-template-icon]")).toBeNull();
    expect(colorRow.querySelector("img")).toBeNull();
    expect(colorRow.querySelector("svg")).not.toBeNull();
    expect(iconFetches).not.toContain(LEGACY_COLOR_ICON);
  });

  it("renders monochrome template icons under the desktop Sidebar's More when the put-away extension page is active", async () => {
    state.places = [
      ...defaultPlaces(),
      {
        extension: "example-hidden",
        extension_name: "Example Hidden",
        id: "more",
        title: "Hidden Template",
        placement: "nav_page",
        icon: "star",
        nav_icon_url: HIDDEN_ICON,
      },
    ];
    setPageShown("p:example-hidden/more", false);
    act(() =>
      root.render(
        <Sidebar route={{ name: "extension", extension: "example-hidden", ui: "more" }} onSearch={() => {}} onNewAgent={() => {}} />,
      ),
    );
    await flush();
    // a page put away waits under the page list's More (folded unless opened), which opens while the page is open
    const more = () => host.querySelector<HTMLElement>('[data-page-list] [data-page-group="more"]');
    expect(more()!.querySelector(":scope > button[aria-expanded]")!.getAttribute("aria-expanded")).toBe("true");
    const hiddenRow = () => [...(more()?.querySelectorAll<HTMLAnchorElement>("a") ?? [])].find((el) => el.textContent?.includes("Hidden Template")) ?? null;
    const hiddenGlyph = await waitForEl(() => hiddenRow()?.querySelector<HTMLElement>("[data-nav-template-icon]") ?? null);
    expectTemplateGlyph(hiddenGlyph, 15);
    expect(hiddenRow()!.querySelector("img")).toBeNull();
    // the open page's row is the current one
    expect(hiddenRow()!.getAttribute("aria-current")).toBe("page");
  });

  it("renders monochrome template icons in collapsed SidebarRail, mobile NavGrid, and their More overflow menu", async () => {
    setSidebarIconMode("colored");
    state.places = [
      ...defaultPlaces(),
      {
        extension: "example-hidden",
        extension_name: "Example Hidden",
        id: "more",
        title: "Hidden Template",
        placement: "nav_page",
        icon: "star",
        icon_color: "purple",
        nav_icon_url: HIDDEN_ICON,
      },
    ];
    setPageShown("p:example-hidden/more", false);
    // two placed in the list, so the rail draws them as icons; the others wait behind the rail's More (the list's More
    // is folded)
    setPageShown("p:example-brand/home", true);
    setPageShown("p:example-plain/notes", true);

    // 1. Collapsed SidebarRail + More menu
    act(() => root.render(<SidebarRail route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    const railLink = linkByLabel("Brand Home");
    const railGlyph = await waitForEl(() => railLink.querySelector<HTMLElement>("[data-nav-template-icon]"));
    expectTemplateGlyph(railGlyph, 17);
    expect(railLink.querySelector("img")).toBeNull();
    // Colored icon_color inherits cleanly onto the rail link & monochrome template glyph
    expect(railLink.style.color).toBe("var(--hue-blue)");
    // Badge dot remains present on the rail link
    expect(railLink.querySelector("span.rounded-full")).not.toBeNull();

    // Plain extension keeps Colored style too
    expect(linkByLabel("Plain Notes").style.color).toBe("var(--hue-green)");

    // Open More overflow menu from the rail (the head's assistant menu is a menu button too, above the pages)
    const railMoreBtn = host.querySelector<HTMLButtonElement>('nav button[aria-haspopup="menu"]')!;
    act(() => railMoreBtn.click());
    const menuGlyph = await waitForEl(() => {
      const menu = document.body.querySelector<HTMLElement>('[role="menu"]');
      const item = menu
        ? [...menu.querySelectorAll<HTMLElement>('[role="menuitem"]')].find((el) => el.textContent?.includes("Hidden Template"))
        : null;
      return item?.querySelector<HTMLElement>("[data-nav-template-icon]") ?? null;
    });
    expectTemplateGlyph(menuGlyph, 15);
    expect(menuGlyph.parentElement!.parentElement!.style.color).toBe("var(--hue-purple)");
    expect(document.body.querySelector('[role="menu"] img')).toBeNull();

    // 2. Mobile NavGrid
    function DrawerPages() {
      const { pages, more } = useNavPages();
      return <NavGrid pages={pages} more={more} activeKey="home" go={() => () => {}} />;
    }
    act(() => root.render(<DrawerPages />));
    const gridLink = linkByLabel("Brand Home");
    const gridGlyph = await waitForEl(() => gridLink.querySelector<HTMLElement>("[data-nav-template-icon]"));
    expectTemplateGlyph(gridGlyph, 17);
    expect(gridLink.querySelector("img")).toBeNull();
    expect(gridGlyph.parentElement!.parentElement!.style.color).toBe("var(--hue-blue)");
    // Badge count overlay ("3") remains rendered cleanly
    expect(gridLink.textContent).toContain("3");
  });

  it("renders monochrome template icon inside ExtensionNavPage header box and falls back cleanly otherwise", async () => {
    await act(async () => {
      root.render(<ExtensionNavPage extension="example-brand" ui="home" onToggleSidebar={() => {}} />);
    });
    const glyph = await waitForEl(() => host.querySelector<HTMLElement>("header [data-nav-template-icon]"));
    expectTemplateGlyph(glyph, 15);
    const header = host.querySelector("header")!;
    expect(header.querySelector("img")).toBeNull();
    const box = header.querySelector<HTMLElement>("span.size-7")!;
    expect(box.className).toContain("rounded-[8px]");
    expect(box.className).toContain("bg-field");
    expect(box.className).toContain("text-ink-2");
    expect(box.contains(glyph)).toBe(true);

    // Extension without nav_icon_url renders semantic fallback inside size-7 rounded-[8px] box
    await act(async () => {
      root.render(<ExtensionNavPage extension="example-plain" ui="notes" onToggleSidebar={() => {}} />);
    });
    await flush();
    expect(host.querySelector("header [data-nav-template-icon]")).toBeNull();
    expect(host.querySelector("header img")).toBeNull();
    expect(host.querySelector("header span.size-7 svg")).not.toBeNull();
  });

  it("renders monochrome template icons consistently in Settings › Sidebar pages and ⌘K Palette", async () => {
    // Settings › General › Sidebar pages
    act(() => root.render(<SidebarPagesGroup />));
    const brandItem = host.querySelector<HTMLElement>('li[data-page="p:example-brand/home"]')!;
    const settingsGlyph = await waitForEl(() => brandItem.querySelector<HTMLElement>("[data-nav-template-icon]"));
    expectTemplateGlyph(settingsGlyph, 15);
    expect(brandItem.querySelector("img")).toBeNull();
    const settingsBox = brandItem.querySelector<HTMLElement>("span.size-7")!;
    expect(settingsBox.className).toContain("rounded-control");
    expect(settingsBox.contains(settingsGlyph)).toBe(true);
    expect(host.querySelector('li[data-page="p:example-plain/notes"] [data-nav-template-icon]')).toBeNull();

    // ⌘K Palette "Go to"
    act(() => root.render(<Palette open onClose={() => {}} onNewAgent={() => {}} query="Brand" onQueryChange={() => {}} />));
    const paletteGlyph = await waitForEl(() => {
      const dialog = document.body.querySelector<HTMLElement>('[role="dialog"]');
      const option = dialog
        ? [...dialog.querySelectorAll<HTMLElement>('[role="option"]')].find((el) => el.textContent?.includes("Brand Home"))
        : null;
      return option?.querySelector<HTMLElement>("[data-nav-template-icon]") ?? null;
    });
    expectTemplateGlyph(paletteGlyph, 15);
    expect(document.body.querySelector('[role="dialog"] img')).toBeNull();
    expect(paletteGlyph.parentElement!.parentElement!.className).toContain("text-ink-3");
  });

  it("reuses the shared LRU cache across Sidebar, SidebarRail, and ExtensionNavPage with a single network fetch", async () => {
    // the list's More opened, so the extension's page is a row of the sidebar and an icon on the rail
    localStorage.setItem("fold:pages:more", "0");
    await act(async () => {
      root.render(
        <>
          <Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />
          <SidebarRail route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />
          <ExtensionNavPage extension="example-brand" ui="home" onToggleSidebar={() => {}} />
        </>,
      );
    });
    await vi.waitFor(async () => {
      await act(async () => {
        await Promise.resolve();
      });
      expect(host.querySelectorAll("[data-nav-template-icon]").length).toBe(3);
    });
    expect(host.querySelectorAll("[data-extension-logo] img").length).toBe(0);
    expect(host.querySelector("header img")).toBeNull();
    expect(linkByLabel("Brand Home").querySelector("img")).toBeNull();
    expect(iconFetches.filter((u) => u === TEMPLATE_ICON)).toHaveLength(1);

    // Unmounting revokes every created object URL cleanly
    act(() => root.render(null));
    expect(revokedUrls.length).toBe(3);
  });
});
