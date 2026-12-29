// @vitest-environment jsdom
// Regression tests for Phase 10-7 (browser-local mask aggregation & zero-upload recovery)
// and Phase 11-9 (4-destination sidebar editor with atomic PATCH sidebar_omitted, Settings
// protection, legacy Hub degradation, and PreviewSidebar synchronization).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { setPairedToken } from "../../../lib/api";
import * as extensionSlots from "../../../lib/extension-slots";
import { resetManagerChoice } from "../../../lib/manager-choice";
import { resetRoster } from "../../../lib/managers";
import {
  getHiddenNavPages,
  getLocalEnabledNavPages,
  getSidebarRowDisplay,
  isDefaultRowDisplay,
  resetHiddenNavPages,
  resetLocalEnabledNavPages,
  resetSidebarRowDisplay,
  restoreLocalEnabledNavPages,
  setLocalEnabledNavPage,
  setNavPageHidden,
  setSidebarRowDisplayOption,
} from "../../../lib/sidebar-display";
import {
  adoptSidebarEnabled,
  adoptSidebarOmitted,
  adoptSidebarPrefs,
  getSidebarEnabled,
  getSidebarPrefs,
  resetSidebarPrefs,
} from "../../../lib/sidebar-pages";
import { connect, reset as resetStore } from "../../../lib/store";
import { uIPlacementScope } from "../../../lib/ui-placements-wire";
import { Toasts } from "../../../ui/atoms";
import { SidebarPagesGroup } from "../AppearancePagesCard";
import { showTurnedOnPage } from "../../../lib/sidebar-page-more";
import { createWorkbenchProjection, withNavigationPreferences } from "./projection";
import { PreviewSidebar } from "./preview/PreviewSidebar";
import { SidebarPagesEditor } from "./SidebarPagesEditor";
import { OMITTED_DESTINATION, useWorkbenchSidebar } from "./useWorkbenchSidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeSocket {
  static OPEN = 1;
  static last: FakeSocket;
  readyState = FakeSocket.OPEN;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  onclose?: (event: { code: number; reason: string }) => void;
  sent: string[] = [];
  constructor() {
    FakeSocket.last = this;
  }
  send(message: string) {
    this.sent.push(message);
  }
  close() {
    this.readyState = 3;
    this.onclose?.({ code: 1006, reason: "offline" });
  }
  push(message: Record<string, unknown>) {
    this.onmessage?.({ data: JSON.stringify(message) });
  }
}

const flush = async (times = 6) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

let host: HTMLDivElement;
let root: Root;

function buildRegions(sidebarVariant?: string) {
  const project = createWorkbenchProjection(undefined);
  const base = project(uIPlacementScope("web:regular"), "regular");
  const withNav = withNavigationPreferences(base, [], false);
  if (!sidebarVariant) return withNav.regionsById;
  const next = new Map(withNav.regionsById);
  const header = next.get("core/navigation.sidebar-header")!;
  next.set("core/navigation.sidebar-header", { ...header, variant: sidebarVariant });
  return next;
}

function EditorHarness({
  compact = false,
  focusedItemId = null,
  syncCanvasToRegion = () => {},
}: {
  compact?: boolean;
  focusedItemId?: string | null;
  syncCanvasToRegion?: (regionId: string) => void;
}) {
  const sidebarPrefs = getSidebarPrefs();
  const sidebar = useWorkbenchSidebar(sidebarPrefs, (edit) => edit());
  return (
    <SidebarPagesEditor
      regionId="core/navigation.sidebar-pages"
      compact={compact}
      assistantName="Persona"
      focusedItemId={focusedItemId}
      sidebar={sidebar}
      syncCanvasToRegion={syncCanvasToRegion}
      jumpToManagement={() => {}}
    />
  );
}

function PreviewHarness({
  showHidden = false,
  sidebarVariant,
  onSelectZone = () => {},
  onSelectItem = () => {},
}: {
  showHidden?: boolean;
  sidebarVariant?: string;
  onSelectZone?: (regionId: string, anchor: HTMLElement | null) => void;
  onSelectItem?: (regionId: string, itemId: string, anchor: HTMLElement | null) => void;
}) {
  const sidebarPrefs = getSidebarPrefs();
  const sidebar = useWorkbenchSidebar(sidebarPrefs, (edit) => edit());
  const regionsById = buildRegions(sidebarVariant);
  return (
    <PreviewSidebar
      assistantName="Persona"
      regionsById={regionsById}
      navArrangement={sidebar.navArrangement}
      activeRegionId="core/navigation.sidebar-pages"
      focusedItemId={null}
      showHidden={showHidden}
      onSelectZone={onSelectZone}
      onSelectItem={onSelectItem}
    />
  );
}

async function connectHub(opts: {
  features: string[];
  initialOmitted?: string[];
  initialEnabled?: string[];
  onPatch?: (body: { op: string; page: string }) => Response | Promise<Response>;
}) {
  setPairedToken("test-token");
  const patchCalls: Array<{ op: string; page: string }> = [];
  const putCalls: Array<Record<string, unknown>> = [];
  let omitted = [...(opts.initialOmitted ?? [])];
  let enabled = [...(opts.initialEnabled ?? [])];

  const fetchSpy = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const pathname = new URL(String(input), window.location.origin).pathname;
    if (pathname === "/api/v1/navigation") {
      if (init?.method === "PATCH") {
        const body = JSON.parse(String(init.body)) as { op: string; page: string };
        patchCalls.push(body);
        if (opts.onPatch) return opts.onPatch(body);
        if (body.op === "omit_page") {
          if (!omitted.includes(body.page)) omitted.push(body.page);
          return Response.json({ sidebar_omitted: omitted });
        }
        if (body.op === "restore_page") {
          omitted = omitted.filter((k) => k !== body.page);
          return Response.json({ sidebar_omitted: omitted });
        }
        if (body.op === "enable_page") {
          if (!enabled.includes(body.page)) enabled.push(body.page);
          return Response.json({ sidebar_enabled: enabled });
        }
        if (body.op === "disable_page") {
          enabled = enabled.filter((k) => k !== body.page);
          return Response.json({ sidebar_enabled: enabled });
        }
        return Response.json({ sidebar_omitted: omitted });
      }
      if (init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as Record<string, unknown>;
        putCalls.push(body);
        if (Array.isArray(body.sidebar_omitted)) omitted = [...(body.sidebar_omitted as string[])];
        if (Array.isArray(body.sidebar_enabled)) enabled = [...(body.sidebar_enabled as string[])];
        return Response.json({
          pages: getSidebarPrefs(),
          ...(opts.features.includes("navigation_sidebar_visibility_v1") ? { sidebar_omitted: omitted } : {}),
          ...(opts.features.includes("navigation_sidebar_visibility_v2") ? { sidebar_enabled: enabled } : {}),
        });
      }
      return Response.json({
        pages: getSidebarPrefs(),
        ...(opts.features.includes("navigation_sidebar_visibility_v1") ? { sidebar_omitted: omitted } : {}),
        ...(opts.features.includes("navigation_sidebar_visibility_v2") ? { sidebar_enabled: enabled } : {}),
      });
    }
    return Response.json({});
  });
  vi.stubGlobal("fetch", fetchSpy);
  vi.stubGlobal("WebSocket", FakeSocket);

  connect();
  FakeSocket.last.onopen?.();
  FakeSocket.last.push({
    type: "hello",
    features: opts.features,
    default_manager: "m-owner",
  });
  await flush();
  return { fetchSpy, patchCalls, putCalls, getOmitted: () => omitted, getEnabled: () => enabled };
}

beforeEach(async () => {
  localStorage.clear();
  resetHiddenNavPages();
  resetLocalEnabledNavPages();
  resetSidebarRowDisplay();
  resetSidebarPrefs();
  adoptSidebarOmitted([]);
  adoptSidebarEnabled([]);
  resetRoster();
  resetManagerChoice();
  resetStore();
  await initI18n("en");
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  resetHiddenNavPages();
  resetLocalEnabledNavPages();
  resetSidebarRowDisplay();
  resetSidebarPrefs();
  adoptSidebarOmitted([]);
  adoptSidebarEnabled([]);
  resetRoster();
  resetManagerChoice();
  resetStore();
  localStorage.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("SidebarPagesEditor & PreviewSidebar (Phase 10-7 + 11-9)", () => {
  it("shares opt-in built-in visibility with Appearance and keeps settings toggleable", async () => {
    const hub = await connectHub({
      features: ["navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2"],
      initialEnabled: ["kb"],
    });
    await act(async () => root.render(<><SidebarPagesGroup /><EditorHarness /></>));
    const option = (key: string, state: "sidebar" | "more" | "hidden") =>
      host.querySelector<HTMLButtonElement>(`[data-placement-control="${key}"] [data-placement-option="${state}"]`)!;
    expect(option("settings", "hidden").disabled).toBe(false);
    expect(option("settings", "hidden").getAttribute("aria-checked")).toBe("true");
    expect(option("inbox", "hidden").getAttribute("aria-checked")).toBe("true");
    expect(option("kb", "hidden").getAttribute("aria-checked")).toBe("false");
    await act(async () => option("inbox", "sidebar").click());
    expect(host.querySelector('[data-omitted-nav-page="inbox"]')).toBeNull();
    await act(async () => option("settings", "sidebar").click());
    expect(option("settings", "sidebar").getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector('[data-omitted-nav-page="settings"]')).toBeNull();
    await act(async () => option("kb", "hidden").click());
    expect(host.querySelector('[data-omitted-nav-page="kb"]')).not.toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-restore-omitted-nav="kb"]')!.click());
    expect(option("kb", "hidden").getAttribute("aria-checked")).toBe("false");
    expect(hub.patchCalls).toEqual([
      { op: "enable_page", page: "inbox" },
      { op: "enable_page", page: "settings" },
      { op: "disable_page", page: "kb" },
      { op: "enable_page", page: "kb" },
    ]);
  });

  it("aggregates browser-local hidden pages and row metadata masks and recovers them with zero server writes", async () => {
    const fetchSpy = vi.fn(() => Promise.resolve(Response.json({})));
    vi.stubGlobal("fetch", fetchSpy);

    restoreLocalEnabledNavPages(["home", "inbox", "todos", "routines", "kb", "machines", "settings"]);
    setNavPageHidden("routines", true);
    setNavPageHidden("kb", true);
    setSidebarRowDisplayOption("todoTag", false);
    setSidebarRowDisplayOption("timestamp", false);

    await act(async () => {
      root.render(<EditorHarness />);
    });
    await flush();

    // Local masks card aggregates both hidden pages and row metadata overrides.
    const localCard = host.querySelector('[data-testid="uil-local-masks-section"]');
    expect(localCard).not.toBeNull();
    expect(localCard!.textContent).toContain("This browser only");
    expect(host.querySelector('[data-local-hidden-page="routines"]')).not.toBeNull();
    expect(host.querySelector('[data-local-hidden-page="kb"]')).not.toBeNull();
    expect(host.querySelector('[data-local-hidden-row="todoTag"]')).not.toBeNull();
    expect(host.querySelector('[data-local-hidden-row="timestamp"]')).not.toBeNull();
    // Hidden pages are excluded from visible Top/Groups/More until recovered.
    expect(host.querySelector('[data-nav-page-key="routines"]')).toBeNull();

    // Recover one page locally -> returns to visible sidebar groups with zero network uploads.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-restore-local-nav="routines"]')!.click();
    });
    await flush();
    expect(getHiddenNavPages().has("routines")).toBe(false);
    expect(getHiddenNavPages().has("kb")).toBe(true);
    expect(host.querySelector('[data-local-hidden-page="routines"]')).toBeNull();
    expect(host.querySelector('[data-nav-page-key="routines"]')).not.toBeNull();

    // Recover one row metadata option locally.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-restore-local-row="todoTag"]')!.click();
    });
    await flush();
    expect(getSidebarRowDisplay().todoTag).toBe(true);
    expect(getSidebarRowDisplay().timestamp).toBe(false);

    // One-click "Use synced settings" clears all remaining local overrides without touching Hub.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-clear-local-masks"]')!.click();
    });
    await flush();
    expect(getHiddenNavPages().size).toBe(0);
    expect(isDefaultRowDisplay(getSidebarRowDisplay())).toBe(true);
    expect(host.querySelector('[data-testid="uil-local-masks-section"]')).toBeNull();
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it("supports 4 destinations via atomic PATCH disable_page / enable_page for built-ins and extensions without writing pages.hidden", async () => {
    adoptSidebarPrefs({
      order: ["home", "inbox", "kb", "p:steam/library", "settings"],
      groups: [{ id: "u:work", title: "Work" }],
      assign: { inbox: "u:work" },
      shown: ["home", "inbox"],
      hidden: ["kb"],
    });
    vi.spyOn(extensionSlots, "useLoadedExtensionSlot").mockReturnValue([
      {
        extension: "steam",
        id: "library",
        title: "Steam Library",
        placement: "nav_page",
        group: { id: "ext:games", title: "Games" },
      } as never,
    ]);

    const hub = await connectHub({
      features: ["navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2"],
      initialEnabled: ["home", "inbox", "kb", "settings", "p:steam/library"],
    });
    hub.putCalls.length = 0;

    await act(async () => {
      root.render(<EditorHarness />);
    });
    await flush();

    // Clear semantic note is visible on capable Hub.
    expect(host.querySelector('[data-testid="uil-nav-semantic-note"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="uil-nav-legacy-hub-note"]')).toBeNull();

    // Inbox select has all 4 destinations including Hide entry only.
    const inboxSelect = host.querySelector<HTMLSelectElement>('[data-group-select="inbox"]')!;
    expect([...inboxSelect.options].some((o) => o.value === OMITTED_DESTINATION)).toBe(true);

    // Choose "Hide entry only" on Inbox -> sends PATCH disable_page and NEVER touches pages.hidden.
    await act(async () => {
      inboxSelect.value = OMITTED_DESTINATION;
      inboxSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    expect(hub.patchCalls).toEqual([{ op: "disable_page", page: "inbox" }]);
    expect(hub.putCalls).toHaveLength(0);
    expect(getSidebarPrefs().hidden).toEqual(["kb"]);
    expect(getSidebarPrefs().assign?.inbox).toBe("u:work");
    expect(getSidebarEnabled().has("inbox")).toBe(false);

    // Inbox stays in-place inside its Work group (no bottom omitted jump section) with hidden state and restore control.
    expect(host.querySelector('[data-testid="uil-nav-omitted-section"]')).toBeNull();
    const workSection = host.querySelector('[data-nav-group-section="u:work"]')!;
    const omittedInboxRow = workSection.querySelector('[data-omitted-nav-page="inbox"]')!;
    expect(omittedInboxRow).not.toBeNull();
    expect(omittedInboxRow.getAttribute("data-nav-page-key")).toBe("inbox");
    expect(omittedInboxRow.getAttribute("data-nav-hidden")).toBe("true");
    expect(omittedInboxRow.querySelector<HTMLSelectElement>('[data-group-select="inbox"]')?.value).toBe(
      OMITTED_DESTINATION,
    );

    // Dynamic extension page can also be hidden in-place with the quick hide button via disable_page.
    const omitExtBtn = host.querySelector<HTMLButtonElement>('[data-omit-nav-page="p:steam/library"]')!;
    expect(omitExtBtn).not.toBeNull();
    await act(async () => {
      omitExtBtn.click();
    });
    await flush();
    expect(hub.patchCalls.slice(-2)).toEqual([
      { op: "disable_page", page: "p:steam/library" },
      { op: "omit_page", page: "p:steam/library" },
    ]);
    expect(host.querySelector('[data-omitted-nav-page="p:steam/library"]')).not.toBeNull();

    // Clicking Restore on Inbox sends atomic PATCH enable_page and restores it in-place inside Work without rewriting pages.hidden.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-restore-omitted-nav="inbox"]')!.click();
    });
    await flush();
    expect(hub.patchCalls.at(-1)).toEqual({ op: "enable_page", page: "inbox" });
    expect(hub.putCalls).toHaveLength(0);
    expect(getSidebarEnabled().has("inbox")).toBe(true);
    expect(workSection.querySelector('[data-nav-page-key="inbox"]')).not.toBeNull();
    expect(workSection.querySelector('[data-omitted-nav-page="inbox"]')).toBeNull();
    expect(getSidebarPrefs().assign?.inbox).toBe("u:work");

    // Restoring a hidden extension page straight to More sends PATCH enable_page then updates placement.
    const extSelect = host.querySelector<HTMLSelectElement>('[data-group-select="p:steam/library"]')!;
    expect(extSelect.value).toBe(OMITTED_DESTINATION);
    await act(async () => {
      extSelect.value = "more";
      extSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(hub.patchCalls.slice(-2)).toEqual([
      { op: "enable_page", page: "p:steam/library" },
      { op: "restore_page", page: "p:steam/library" },
    ]);
    expect(getSidebarEnabled().has("p:steam/library")).toBe(true);
    expect(getSidebarPrefs().hidden).toContain("p:steam/library");
  });

  it("allows omitting Settings and degrades gracefully on legacy Hubs without navigation_sidebar_visibility_v1", async () => {
    setNavPageHidden("review-center", true);

    await connectHub({ features: [] });

    await act(async () => {
      root.render(<EditorHarness />);
    });
    await flush();

    // Settings starts hidden by default like every other built-in page, with no permanent lock badge.
    expect(host.querySelector('[data-nav-page-key="settings"]')).not.toBeNull();
    expect(host.querySelector('[data-nav-protected="settings"]')).toBeNull();
    expect(host.querySelector('[data-omitted-nav-page="settings"]')).not.toBeNull();
    const settingsSelect = host.querySelector<HTMLSelectElement>('[data-group-select="settings"]')!;
    expect(settingsSelect.value).toBe(OMITTED_DESTINATION);

    // Legacy Hub: clear degradation note and local mask recovery still works cleanly.
    expect(host.querySelector('[data-testid="uil-nav-legacy-hub-note"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="uil-nav-omitted-section"]')).toBeNull();
    expect(host.querySelector('[data-local-hidden-page="review-center"]')).not.toBeNull();
  });

  it("surfaces PATCH errors cleanly without retrying or falling back to pages.hidden", async () => {
    const hub = await connectHub({
      features: ["navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2"],
      initialEnabled: ["inbox"],
      onPatch: () => Response.json({ error: "Navigation conflict" }, { status: 409 }),
    });
    hub.putCalls.length = 0;

    await act(async () => {
      root.render(<EditorHarness />);
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-omit-nav-page="inbox"]')!.click();
    });
    await flush();

    expect(hub.patchCalls).toEqual([{ op: "disable_page", page: "inbox" }]);
    expect(hub.putCalls).toHaveLength(0);
    expect(getSidebarPrefs().hidden).not.toContain("inbox");
    expect(host.querySelector('[data-testid="uil-nav-omission-error"]')?.textContent).toContain("Navigation conflict");
  });

  it("ignores local page masks when synced while row metadata still falls back independently", async () => {
    adoptSidebarPrefs({ order: ["home", "inbox"], shown: ["home", "inbox"], hidden: [] });
    const hub = await connectHub({
      features: ["navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2"],
      initialEnabled: ["home"],
      initialOmitted: ["inbox"],
    });
    setNavPageHidden("inbox", true);
    setNavPageHidden("review-center", true);
    setSidebarRowDisplayOption("timestamp", false);

    const onSelectItem = vi.fn();
    await act(async () => {
      root.render(<PreviewHarness onSelectItem={onSelectItem} />);
    });
    await flush();

    // Hidden nav entries are absent from normal preview slots and surfaced via collapsible Hidden tray.
    expect(host.querySelector('[data-ui-placement="nav:inbox"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="nav:review-center"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="nav:home"]')).not.toBeNull();

    // Row metadata local mask hides the time in normal mode and displays local mask recovery strip.
    expect(host.querySelector('[data-ui-placement="core/navigation.conversation-row-timestamp"]')).toBeNull();
    expect(host.querySelector('[data-testid="uil-preview-local-row-mask"]')).not.toBeNull();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-preview-hidden-nav-toggle="true"]')!.click();
    });
    await flush();

    const sharedRow = host.querySelector('[data-preview-hidden-nav="inbox"]')!;
    const localRow = host.querySelector('[data-preview-hidden-nav="review-center"]')!;
    expect(sharedRow.getAttribute("data-mask-source")).toBe("shared");
    expect(localRow).toBeNull();

    // Clicking locate selects sidebar-pages with anchor=null so the editor highlights the hidden row.
    await act(async () => {
      sharedRow.querySelector<HTMLButtonElement>(".uil-preview-hidden-locate")!.click();
    });
    expect(onSelectItem).toHaveBeenCalledWith("core/navigation.sidebar-pages", "nav:inbox", null);

    // Direct restore on default-hidden + omitted inbox sends atomic PATCH enable_page and restore_page.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-preview-restore-nav="inbox"]')!.click();
    });
    await flush();
    expect(hub.patchCalls).toEqual([
      { op: "enable_page", page: "inbox" },
      { op: "restore_page", page: "inbox" },
    ]);
    expect(host.querySelector('[data-ui-placement="nav:inbox"]')).not.toBeNull();

    expect(getHiddenNavPages().has("inbox")).toBe(false);
    expect(getHiddenNavPages().has("review-center")).toBe(true);

    // With showHidden=true, locally masked row metadata appears ghosted with data-local-masked="true".
    await act(async () => {
      root.render(<PreviewHarness showHidden onSelectItem={onSelectItem} />);
    });
    await flush();
    const ghostTime = host.querySelector('[data-ui-placement="core/navigation.conversation-row-timestamp"]');
    expect(ghostTime).not.toBeNull();
    expect(ghostTime!.getAttribute("data-ui-ghost")).toBe("true");
    expect(ghostTime!.getAttribute("data-local-masked")).toBe("true");

    // Clicking "Use synced settings" in PreviewSidebar clears local row masks.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-preview-clear-row-masks"]')!.click();
    });
    await flush();
    expect(isDefaultRowDisplay(getSidebarRowDisplay())).toBe(true);
    expect(host.querySelector('[data-testid="uil-preview-local-row-mask"]')).toBeNull();

    // Rail mode shows compact hidden indicator when an entry is hidden.
    await act(async () => {
      adoptSidebarOmitted(["kb"]);
      root.render(<PreviewHarness sidebarVariant="rail" />);
    });
    await flush();
    expect(host.querySelector('[data-preview-rail-hidden-nav="true"]')).not.toBeNull();
  });

  it("hides shared restore button for omitted extension pages on legacy Hubs while keeping local restore functional", async () => {
    vi.spyOn(extensionSlots, "useLoadedExtensionSlot").mockReturnValue([
      { extension: "steam", id: "library", title: "Steam Library", placement: "nav_page" } as never,
    ]);
    await connectHub({ features: [] });
    adoptSidebarOmitted(["p:steam/library"]);
    setNavPageHidden("review-center", true);

    await act(async () => {
      root.render(<PreviewHarness showHidden />);
    });
    await flush();

    expect(host.querySelector('[data-preview-hidden-nav="p:steam/library"]')).not.toBeNull();
    expect(host.querySelector('[data-preview-restore-nav="p:steam/library"]')).toBeNull();
    expect(host.querySelector('[data-preview-restore-nav="review-center"]')).not.toBeNull();
  });

  it("projects legacy health sidebar omission onto p:health/home in SidebarPagesEditor and PreviewSidebar without a dormant health row", async () => {
    vi.spyOn(extensionSlots, "useLoadedExtensionSlot").mockReturnValue([
      {
        extension: "health",
        id: "home",
        title: "Health",
        placement: "nav_page",
        icon: "heart",
      } as never,
    ]);
    const hub = await connectHub({
      features: ["navigation_sidebar_visibility_v1"],
      initialOmitted: ["health"],
    });

    await act(async () => {
      root.render(
        <>
          <EditorHarness />
          <PreviewHarness showHidden />
        </>,
      );
    });
    await flush();

    // Editor shows p:health/home as omitted and does not show a redundant dormant "health" row.
    expect(host.querySelector('[data-omitted-nav-page="p:health/home"]')).not.toBeNull();
    expect(host.querySelector('[data-omitted-nav-page="health"]')).toBeNull();
    // Preview hidden tray shows p:health/home and does not show a duplicate dormant "health" row.
    expect(host.querySelector('[data-preview-hidden-nav="p:health/home"]')).not.toBeNull();
    expect(host.querySelector('[data-preview-hidden-nav="health"]')).toBeNull();

    // Restoring p:health/home clears both p:health/home and legacy health on the server.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-restore-omitted-nav="p:health/home"]')!.click();
    });
    await flush();
    expect(hub.patchCalls).toEqual([
      { op: "restore_page", page: "p:health/home" },
      { op: "restore_page", page: "health" },
    ]);
    expect(host.querySelector('[data-omitted-nav-page="p:health/home"]')).toBeNull();
    expect(host.querySelector('[data-preview-hidden-nav="p:health/home"]')).toBeNull();
  });

  it("hides p:health/home on the first local-only click when explicit prefs.shown overrides stale local legacy health", async () => {
    const healthNav = [
      {
        extension: "health",
        id: "home",
        title: "Health",
        placement: "nav_page",
        icon: "heart",
      } as never,
    ];
    vi.spyOn(extensionSlots, "useLoadedExtensionSlot").mockReturnValue(healthNav);
    vi.spyOn(extensionSlots, "useExtensionSlot").mockImplementation((placement) =>
      placement === "nav_page" ? healthNav : [],
    );
    adoptSidebarPrefs({
      order: ["home", "p:health/home", "settings"],
      groups: [],
      assign: {},
      shown: ["p:health/home"],
      hidden: [],
    });
    setLocalEnabledNavPage("health", true);
    setNavPageHidden("health", true);
    await connectHub({ features: [] });

    await act(async () => {
      root.render(<SidebarPagesGroup />);
    });
    await flush();

    const healthSidebar = host.querySelector<HTMLButtonElement>('[data-placement-control="p:health/home"] [data-placement-option="sidebar"]')!;
    const healthHidden = host.querySelector<HTMLButtonElement>('[data-placement-control="p:health/home"] [data-placement-option="hidden"]')!;
    expect(healthSidebar).not.toBeNull();
    expect(healthSidebar.getAttribute("aria-checked")).toBe("true");

    await act(async () => {
      healthHidden.click();
    });
    await flush();

    expect(host.querySelector<HTMLButtonElement>('[data-placement-control="p:health/home"] [data-placement-option="hidden"]')?.getAttribute("aria-checked")).toBe("true");
    expect(getLocalEnabledNavPages().has("p:health/home")).toBe(false);
    expect(getLocalEnabledNavPages().has("health")).toBe(false);
  });

  it("renders natural localized copy in en, zh-Hans, and ja", async () => {
    await connectHub({ features: ["navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2"] });
    setSidebarRowDisplayOption("todoTag", false);

    for (const [lang, expectedLocal, expectedNote, expectedHidden] of [
      ["en", "This browser only", "Hiding an entry only removes it from the sidebar", "Hidden"],
      ["zh-Hans", "仅本机隐藏", "仅隐藏侧栏入口，不关闭功能", "已隐藏"],
      ["ja", "このブラウザのみ", "入口のみを非表示にします", "非表示"],
    ] as const) {
      await initI18n(lang);
      await act(async () => {
        root.render(<EditorHarness />);
      });
      await flush();
      expect(host.textContent).toContain(expectedLocal);
      expect(host.textContent).toContain(expectedNote);
      expect(host.textContent).toContain(expectedHidden);
    }
  });

  it("keeps negotiated v2 shared enabled pages visible while reconnecting/offline (#44501)", async () => {
    await connectHub({
      features: ["navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2"],
      initialEnabled: ["kb", "settings"],
    });

    await act(async () => {
      root.render(
        <>
          <SidebarPagesGroup />
          <PreviewHarness showHidden />
        </>,
      );
    });
    await flush();

    expect(host.querySelector<HTMLButtonElement>('[data-placement-control="kb"] [data-placement-option="hidden"]')?.getAttribute("aria-checked")).toBe("false");
    expect(host.querySelector<HTMLButtonElement>('[data-placement-control="settings"] [data-placement-option="hidden"]')?.getAttribute("aria-checked")).toBe("false");
    expect(host.querySelector('[data-preview-hidden-nav="kb"]')).toBeNull();

    // Simulate transient socket drop (conn leaves "online" while features stay negotiated for this Hub).
    await act(async () => {
      FakeSocket.last.close();
    });
    await flush();

    expect(host.querySelector<HTMLButtonElement>('[data-placement-control="kb"] [data-placement-option="hidden"]')?.getAttribute("aria-checked")).toBe("false");
    expect(host.querySelector<HTMLButtonElement>('[data-placement-control="settings"] [data-placement-option="hidden"]')?.getAttribute("aria-checked")).toBe("false");
    expect(host.querySelector('[data-preview-hidden-nav="kb"]')).toBeNull();
  });

  it("restores local built-in opt-ins when undoing Reset on an online v1-only hub (#44501)", async () => {
    vi.spyOn(extensionSlots, "useExtensionSlot").mockImplementation((placement) =>
      placement === "nav_page"
        ? [{ extension: "demo", id: "board", title: "Demo Board", placement: "nav_page" } as never]
        : [],
    );
    setLocalEnabledNavPage("kb", true);
    setLocalEnabledNavPage("settings", true);
    const hub = await connectHub({
      features: ["navigation_sidebar_visibility_v1"],
      initialOmitted: ["p:demo/board"],
    });

    await act(async () => {
      root.render(
        <>
          <SidebarPagesGroup />
          <Toasts />
        </>,
      );
    });
    await flush();

    expect(host.querySelector<HTMLButtonElement>('[data-placement-control="kb"] [data-placement-option="hidden"]')?.getAttribute("aria-checked")).toBe("false");
    expect(host.querySelector<HTMLButtonElement>('[data-placement-control="p:demo/board"] [data-placement-option="hidden"]')?.getAttribute("aria-checked")).toBe("true");

    const resetBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "Reset")!;
    expect(resetBtn).toBeDefined();
    await act(async () => {
      resetBtn.click();
    });
    await flush();

    expect(getLocalEnabledNavPages().size).toBe(0);
    expect(hub.getOmitted()).toEqual([]);

    const undoBtn = [...document.body.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent?.trim() === "Undo").at(-1)!;
    expect(undoBtn).toBeDefined();
    await act(async () => {
      undoBtn.click();
    });
    await flush();

    expect(getLocalEnabledNavPages().has("kb")).toBe(true);
    expect(getLocalEnabledNavPages().has("settings")).toBe(true);
    expect(hub.getOmitted()).toEqual(["p:demo/board"]);
  });

  it("enables v1 built-in pages in local storage when restoring a shared omission from PreviewSidebar (#44501)", async () => {
    const hub = await connectHub({
      features: ["navigation_sidebar_visibility_v1"],
      initialOmitted: ["routines"],
    });

    await act(async () => {
      root.render(<PreviewHarness showHidden />);
    });
    await flush();

    const restoreBtn = host.querySelector<HTMLButtonElement>('[data-preview-restore-nav="routines"]')!;
    expect(restoreBtn).not.toBeNull();
    await act(async () => {
      restoreBtn.click();
    });
    await flush();

    expect(hub.patchCalls).toContainEqual({ op: "restore_page", page: "routines" });
    expect(getLocalEnabledNavPages().has("routines")).toBe(true);
    expect(host.querySelector('[data-preview-hidden-nav="routines"]')).toBeNull();
  });

  it("clears legacy health omission when restoring p:health/home from PreviewSidebar on a v2 hub (#44501)", async () => {
    vi.spyOn(extensionSlots, "useLoadedExtensionSlot").mockReturnValue([
      { extension: "health", id: "home", title: "Health", placement: "nav_page", icon: "heart" } as never,
    ]);
    const hub = await connectHub({
      features: ["navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2"],
      initialOmitted: ["health"],
    });

    await act(async () => {
      root.render(<PreviewHarness showHidden />);
    });
    await flush();

    const restoreBtn = host.querySelector<HTMLButtonElement>('[data-preview-restore-nav="p:health/home"]')!;
    expect(restoreBtn).not.toBeNull();
    await act(async () => {
      restoreBtn.click();
    });
    await flush();

    expect(hub.patchCalls).toEqual([
      { op: "enable_page", page: "p:health/home" },
      { op: "restore_page", page: "p:health/home" },
      { op: "restore_page", page: "health" },
    ]);
    expect(host.querySelector('[data-preview-hidden-nav="p:health/home"]')).toBeNull();
  });

  it("surfaces an error toast when showTurnedOnPage enable_page PATCH fails on a v2 hub (#44501)", async () => {
    await connectHub({
      features: ["navigation_sidebar_visibility_v1", "navigation_sidebar_visibility_v2"],
      onPatch: () => Response.json({ error: "db write failed" }, { status: 500 }),
    });

    await act(async () => {
      root.render(<Toasts />);
    });
    await flush();

    await act(async () => {
      showTurnedOnPage("workspace-board");
    });
    await flush();

    expect(document.body.textContent).toContain("Couldn’t save this display setting. Try again.");
  });
});
