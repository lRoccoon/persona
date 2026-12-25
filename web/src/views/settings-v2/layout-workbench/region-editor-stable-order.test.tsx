// @vitest-environment jsdom
// Regression tests (#28869):
// Aggregated anti-jump UX guarantees across the Web Interface Layout Workbench:
// 1. RegionEditorBody & PrivateSavedPromptsEditor render as a single stable flat `.uil-linear-list`
//    with zero dynamic section splitting by visibility or slot.
// 2. SidebarPagesEditor keeps Hub-synced omitted pages in-place inside their original group/order
//    (no bottom omitted jump section), and RegionQuickPopover locks sidebar page row order while open.
// 3. ControlFloatBar / useFloatBarPosition locks at its last valid viewport-clamped coordinates when
//    an edited control detaches from the canvas, instead of jumping to `[data-uil-slot]` or dismissing.
// 4. Hidden / Modified filters in RegionEditorBody, PrivateSavedPromptsEditor, and WorkbenchFeed
//    retain edited rows and region cards in place until filter, region, or scope changes.
import { act, useRef, useState } from "react";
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

import { initI18n } from "../../../i18n";
import { setPairedToken } from "../../../lib/api";
import { UI_PLACEMENTS_FEATURE } from "../../../lib/early-contract";
import { resetManagerChoice } from "../../../lib/manager-choice";
import { resetRoster } from "../../../lib/managers";
import { resetHiddenNavPages, resetSidebarRowDisplay } from "../../../lib/sidebar-display";
import { adoptSidebarOmitted, adoptSidebarPrefs, getSidebarPrefs, resetSidebarPrefs } from "../../../lib/sidebar-pages";
import { connect, reset as resetStore } from "../../../lib/store";
import { publicPlacementsSnapshot, type PrivatePlacements, type PublicPlacements } from "../../../lib/ui-placements-client";
import {
  uIPlacementEntryVariantID,
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  uIPlacementSlotID,
  type UIPlacementEntry,
  type UIPlacementEntryChoices,
  type UIPlacementIndentChoices,
  type UIPlacementScope,
  type UIPlacementVisibility,
} from "../../../lib/ui-placements-wire";
import {
  COMPOSER_SAVED_PROMPTS_REGION,
  savedPromptPlacementID,
} from "../../chat/composer-saved-prompt-placements";
import {
  SIDEBAR_CONVERSATIONS_REGION,
  sidebarConversationsPlacementBinding,
} from "../../sidebar-placements";
import { WORKBENCH_REGIONS } from "../interface-layout-catalog";
import {
  applyOptimisticPlacementEdits,
  buildEntryDestinationOps,
  buildResetIndentOps,
  resolvePrivateSavedPromptsRegion,
  resolveWorkbenchRegion,
  type ComposerDestination,
  type ResolvedSavedPromptPlacement,
  type ResolvedWorkbenchItem,
  type ResolvedWorkbenchRegion,
} from "../interface-layout-model";
import { PrivateSavedPromptsEditor } from "./PrivateSavedPromptsEditor";
import { createWorkbenchProjection, selectFeedDomains, type FeedFilter } from "./projection";
import { RegionAdoptionDialog } from "./RegionAdoptionDialog";
import { RegionEditorBody } from "./RegionEditorBody";
import { RegionQuickPopover } from "./RegionQuickPopover";
import { SidebarPagesEditor } from "./SidebarPagesEditor";
import { useFloatBarPosition } from "./useAnchorPosition";
import type { WorkbenchController } from "./useWorkbenchController";
import type { FloatBarState, RegionPopoverState } from "./useWorkbenchNavigation";
import { OMITTED_DESTINATION, useWorkbenchSidebar } from "./useWorkbenchSidebar";
import { WorkbenchFeed } from "./WorkbenchFeed";
import { InterfaceLayoutPage } from "../InterfaceLayoutPage";
import { planOverallLayoutAdoption } from "../../../lib/ui-placements-edits";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeSocket {
  static OPEN = 1;
  static last: FakeSocket;
  readyState = FakeSocket.OPEN;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  sent: string[] = [];
  constructor() {
    FakeSocket.last = this;
  }
  send(message: string) {
    this.sent.push(message);
  }
  close() {
    this.readyState = 3;
  }
  push(message: Record<string, unknown>) {
    this.onmessage?.({ data: JSON.stringify(message) });
  }
}

const PUBLIC_OWNER = {
  kind: "hub_public" as const,
  hub_scope: "hub-test",
  manager_id: uIPlacementManagerID("m-owner"),
};

const PRIVATE_OWNER = {
  kind: "assistant_private" as const,
  hub_scope: "hub-test",
  manager_id: uIPlacementManagerID("m-assistant"),
};

const GLOBAL_SCOPE = uIPlacementScope("global");
const REGULAR_SCOPE = uIPlacementScope("web:regular");
const COMPACT_SCOPE = uIPlacementScope("web:compact");
const MESSAGE_FOOTER_REGION = uIPlacementRegionID("core/message.footer");
const COMPOSER_ACTIONS_REGION = uIPlacementRegionID("core/composer.actions");

const webEntry = (
  id: string,
  visibility: UIPlacementVisibility,
  extra?: Partial<UIPlacementEntry>,
): UIPlacementEntry => ({
  id: uIPlacementID(id),
  binding: { hosts: ["web"] },
  visibility,
  ...extra,
});

const flush = async (turns = 4) => {
  for (let i = 0; i < turns; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function makeRect(left: number, top: number, width: number, height: number): DOMRect {
  return {
    x: left,
    y: top,
    left,
    top,
    width,
    height,
    right: left + width,
    bottom: top + height,
    toJSON: () => ({}),
  } as DOMRect;
}

function makeMessageFooterSnapshot(opts?: {
  overrides?: PublicPlacements["layout"]["overrides"];
  entries?: UIPlacementEntry[];
}): PublicPlacements {
  const entries: UIPlacementEntry[] = opts?.entries ?? [
    webEntry("core/message.copy", "pinned"),
    webEntry("core/message.fork", "pinned"),
    webEntry("core/message.quote", "more"),
    webEntry("core/message.translate", "pinned"),
    webEntry("core/message.pin", "more"),
    webEntry("core/message.rewind-fork", "hidden"),
    // Placed in More so rewind-fork stays the fixture's one hidden row.
    webEntry("core/message.add-to-outline", "more"),
    webEntry("core/message.react", "more"),
    webEntry("core/message.delete", "more"),
  ];
  return {
    layout: {
      owner: PUBLIC_OWNER,
      revision: uIPlacementRevision("rev-msg-1"),
      baseline: [{ scope: GLOBAL_SCOPE, region_id: MESSAGE_FOOTER_REGION, entries }],
      overrides: opts?.overrides ?? [],
    },
    recommendation: {
      digest: "digest-msg-1",
      baseline: [{ scope: GLOBAL_SCOPE, region_id: MESSAGE_FOOTER_REGION, entries }],
    },
  };
}

function makeUnifiedComposerSnapshot(): PublicPlacements {
  const entries: UIPlacementEntry[] = [
    webEntry("core/composer.open-attachments", "pinned"),
    webEntry("core/composer.model", "pinned", {
      slot: uIPlacementSlotID("in-composer"),
      variant: uIPlacementEntryVariantID("full"),
    }),
    webEntry("module/voice/dictation", "pinned"),
    webEntry("core/composer.context-meter", "pinned", {
      slot: uIPlacementSlotID("bottom-bar"),
      variant: uIPlacementEntryVariantID("bar"),
    }),
    webEntry("core/composer.attach-local", "more"),
    webEntry("core/composer.permission-mode", "pinned", {
      slot: uIPlacementSlotID("in-composer"),
      variant: uIPlacementEntryVariantID("label"),
    }),
    webEntry("core/composer.status-source", "pinned", {
      slot: uIPlacementSlotID("bottom-bar"),
      variant: uIPlacementEntryVariantID("label"),
    }),
    webEntry("core/composer.status-workspace", "hidden", {
      slot: uIPlacementSlotID("bottom-bar"),
      variant: uIPlacementEntryVariantID("workspace-branch"),
    }),
  ];
  const slotEntryIds = [
    "core/composer.model",
    "core/composer.context-meter",
    "core/composer.permission-mode",
    "core/composer.status-source",
    "core/composer.status-workspace",
  ];
  const entryChoices: UIPlacementEntryChoices[] = slotEntryIds.map((id) => ({
    scope: REGULAR_SCOPE,
    region_id: COMPOSER_ACTIONS_REGION,
    id: uIPlacementID(id),
    slots: [uIPlacementSlotID("in-composer"), uIPlacementSlotID("bottom-bar")],
    variants: [],
    visibilities: ["pinned", "more", "hidden"],
  }));

  return {
    layout: {
      owner: PUBLIC_OWNER,
      revision: uIPlacementRevision("rev-composer-1"),
      baseline: [{ scope: GLOBAL_SCOPE, region_id: COMPOSER_ACTIONS_REGION, entries }],
      overrides: [],
    },
    recommendation: {
      digest: "digest-composer-1",
      baseline: [{ scope: GLOBAL_SCOPE, region_id: COMPOSER_ACTIONS_REGION, entries }],
      entry_choices: entryChoices,
    },
    effective: [{ scope: REGULAR_SCOPE, region_id: COMPOSER_ACTIONS_REGION, entries }],
  };
}

function makePrivateSavedPromptsSnapshot(opts?: {
  overrides?: PrivatePlacements["layout"]["overrides"];
}): PrivatePlacements {
  const entries: UIPlacementEntry[] = [
    webEntry(savedPromptPlacementID("p-review"), "pinned"),
    webEntry(savedPromptPlacementID("p-summarize"), "more"),
    webEntry(savedPromptPlacementID("p-explain"), "hidden"),
    webEntry(savedPromptPlacementID("p-translate"), "pinned"),
  ];
  return {
    layout: {
      owner: PRIVATE_OWNER,
      revision: uIPlacementRevision("rev-priv-1"),
      baseline: [{ scope: GLOBAL_SCOPE, region_id: COMPOSER_SAVED_PROMPTS_REGION, entries }],
      overrides: opts?.overrides ?? [],
    },
    recommendation: {
      digest: "digest-priv-1",
      baseline: [{ scope: GLOBAL_SCOPE, region_id: COMPOSER_SAVED_PROMPTS_REGION, entries }],
    },
  };
}

function makeStubController(overrides: {
  deckFilter: "all" | "hidden";
  setDeckFilter: (next: "all" | "hidden") => void;
  effectiveScope?: UIPlacementScope;
  privateResolved?: ReturnType<typeof resolvePrivateSavedPromptsRegion>;
  handleVisibilityChange?: (region: unknown, entry: ResolvedWorkbenchItem, mode: UIPlacementVisibility) => void;
  handleEntryDestinationChange?: (region: unknown, entry: ResolvedWorkbenchItem, dest: ComposerDestination) => void;
  handlePrivateVisibilityChange?: (entry: ResolvedSavedPromptPlacement, mode: UIPlacementVisibility) => void;
}): WorkbenchController {
  return {
    navigation: {
      deckFilter: overrides.deckFilter,
      setDeckFilter: overrides.setDeckFilter,
      focusedItemId: null,
      syncCanvasToRegion: vi.fn(),
      jumpToManagement: vi.fn(),
    },
    layout: {
      assistantName: "Persona",
      effectiveScope: overrides.effectiveScope ?? REGULAR_SCOPE,
      publicWritable: true,
      privateReadOnlyReason: null,
      privateResolved: overrides.privateResolved ?? {
        items: [],
        liveEntryIds: [],
        modified: false,
        hasRecommendedEntries: false,
      },
    },
    sidebar: {},
    status: {
      canWritePlacements: true,
      canWritePrivate: true,
      busy: false,
      canResetEntry: () => false,
      privateConflictNotice: null,
      dismissPrivateConflict: vi.fn(),
    },
    adoption: {
      plansByRegion: new Map(),
      expand: vi.fn(),
    },
    overallAdoption: {
      dismissed: false,
      dismiss: vi.fn(),
    },
    edits: {
      handleVisibilityChange: overrides.handleVisibilityChange ?? vi.fn(),
      handleEntryDestinationChange: overrides.handleEntryDestinationChange ?? vi.fn(),
      handleEntryVariantChange: vi.fn(),
      handleResetEntry: vi.fn(),
      handleReorder: vi.fn(),
      handleMoveItem: vi.fn(),
      handleVariantChange: vi.fn(),
      handleOverviewVisibilityChange: vi.fn(),
      handleOverviewReorder: vi.fn(),
      handleOverviewMoveItem: vi.fn(),
      handlePrivateVisibilityChange: overrides.handlePrivateVisibilityChange ?? vi.fn(),
      handlePrivateReorder: vi.fn(),
      handlePrivateMoveItem: vi.fn(),
    },
  } as unknown as WorkbenchController;
}

function rowIds(container: HTMLElement): string[] {
  return [...container.querySelectorAll<HTMLElement>("[data-deck-row]")].map(
    (el) => el.getAttribute("data-deck-row") ?? "",
  );
}

function assertSingleFlatList(container: HTMLElement) {
  expect(container.querySelector('[data-testid="uil-action-sections"]')).toBeNull();
  expect(container.querySelector('[data-testid="uil-private-action-sections"]')).toBeNull();
  expect(container.querySelector("[data-action-section]")).toBeNull();
  expect(container.querySelector(".uil-nav-groups")).toBeNull();
  expect(container.querySelector(".uil-nav-group-sec")).toBeNull();
  expect(container.querySelectorAll('.uil-linear-list[role="list"]').length).toBe(1);
}

describe("Workbench anti-jump stable list, popover, floatbar & filter retention (#28869)", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeAll(async () => {
    await initI18n("zh-Hans");
  });

  beforeEach(() => {
    localStorage.clear();
    resetHiddenNavPages();
    resetSidebarRowDisplay();
    resetSidebarPrefs();
    adoptSidebarOmitted([]);
    resetRoster();
    resetManagerChoice();
    resetStore();
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => {
      root.unmount();
    });
    host.remove();
    resetHiddenNavPages();
    resetSidebarRowDisplay();
    resetSidebarPrefs();
    adoptSidebarOmitted([]);
    resetRoster();
    resetManagerChoice();
    resetStore();
    localStorage.clear();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("keeps message footer row order completely stable when toggling pinned / more / hidden and filters hidden entries accurately", () => {
    const regionDef = WORKBENCH_REGIONS.find((r) => r.id === MESSAGE_FOOTER_REGION)!;

    function Harness({ compact }: { compact: boolean }) {
      const [snapshot, setSnapshot] = useState<PublicPlacements>(() => makeMessageFooterSnapshot());
      const [deckFilter, setDeckFilter] = useState<"all" | "hidden">("all");
      const resolved = resolveWorkbenchRegion(regionDef, snapshot, REGULAR_SCOPE, "regular");
      const controller = makeStubController({
        deckFilter,
        setDeckFilter,
        handleVisibilityChange: (_region, entry, mode) => {
          setSnapshot((prev) =>
            applyOptimisticPlacementEdits(prev, REGULAR_SCOPE, [
              {
                op: "set_visibility",
                target: { region_id: MESSAGE_FOOTER_REGION, id: uIPlacementID(entry.item.id) },
                visibility: mode,
              },
            ]),
          );
        },
      });
      return <RegionEditorBody resolved={resolved} compact={compact} controller={controller} />;
    }

    act(() => {
      root.render(<Harness compact={true} />);
    });

    assertSingleFlatList(host);
    const initialOrder = rowIds(host);
    expect(initialOrder.length).toBeGreaterThan(5);
    expect(initialOrder.slice(0, 4)).toEqual([
      "core/message.copy",
      "core/message.fork",
      "core/message.quote",
      "core/message.translate",
    ]);

    const clickVis = (id: string, mode: UIPlacementVisibility) => {
      const btn = host.querySelector<HTMLButtonElement>(`[data-vis-btn="${id}:${mode}"]`);
      expect(btn).not.toBeNull();
      act(() => {
        btn!.click();
      });
      expect(host.querySelector<HTMLButtonElement>(`[data-vis-btn="${id}:${mode}"]`)?.getAttribute("aria-pressed")).toBe("true");
    };

    clickVis("core/message.copy", "hidden");
    assertSingleFlatList(host);
    expect(rowIds(host)).toEqual(initialOrder);

    clickVis("core/message.fork", "more");
    assertSingleFlatList(host);
    expect(rowIds(host)).toEqual(initialOrder);

    clickVis("core/message.quote", "pinned");
    assertSingleFlatList(host);
    expect(rowIds(host)).toEqual(initialOrder);

    clickVis("core/message.rewind-fork", "pinned");
    assertSingleFlatList(host);
    expect(rowIds(host)).toEqual(initialOrder);

    // Filter to "Hidden (N)": only core/message.copy should be hidden now.
    const hiddenTab = host.querySelector<HTMLButtonElement>('[data-deck-filter="hidden"]');
    expect(hiddenTab?.textContent).toContain("1");
    act(() => {
      hiddenTab!.click();
    });
    assertSingleFlatList(host);
    expect(rowIds(host)).toEqual(["core/message.copy"]);

    // Restore back to "All" -> exact same initial order.
    const allTab = host.querySelector<HTMLButtonElement>('[data-deck-filter="all"]');
    act(() => {
      allTab!.click();
    });
    assertSingleFlatList(host);
    expect(rowIds(host)).toEqual(initialOrder);

    // Non-compact full-site feed mode uses the same single flat list.
    act(() => {
      root.render(<Harness compact={false} />);
    });
    assertSingleFlatList(host);
    expect(rowIds(host)).toEqual(initialOrder);
  });

  it("groups slot-bearing composer actions by real UI slot aligned 1:1 with resolveComposerLayout across destination transitions and retains rows in Hidden filter (#41611)", () => {
    const regionDef = WORKBENCH_REGIONS.find((r) => r.id === COMPOSER_ACTIONS_REGION)!;

    function Harness() {
      const [snapshot, setSnapshot] = useState<PublicPlacements>(() => makeUnifiedComposerSnapshot());
      const [deckFilter, setDeckFilter] = useState<"all" | "hidden">("all");
      const resolved = resolveWorkbenchRegion(regionDef, snapshot, REGULAR_SCOPE, "regular");
      const controller = makeStubController({
        deckFilter,
        setDeckFilter,
        handleEntryDestinationChange: (_region, entry, dest) => {
          setSnapshot((prev) => {
            const ops = buildEntryDestinationOps(prev, COMPOSER_ACTIONS_REGION, entry, dest, REGULAR_SCOPE);
            return applyOptimisticPlacementEdits(prev, REGULAR_SCOPE, ops);
          });
        },
        handleVisibilityChange: (_region, entry, mode) => {
          setSnapshot((prev) =>
            applyOptimisticPlacementEdits(prev, REGULAR_SCOPE, [
              {
                op: "set_visibility",
                target: { region_id: COMPOSER_ACTIONS_REGION, id: uIPlacementID(entry.item.id) },
                visibility: mode,
              },
            ]),
          );
        },
      });
      return <RegionEditorBody resolved={resolved} compact={true} controller={controller} />;
    }

    act(() => {
      root.render(<Harness />);
    });

    const groupRowIds = (groupId: string) =>
      [...host.querySelectorAll<HTMLElement>(`[data-composer-slot-group="${groupId}"] [data-deck-row]`)].map(
        (el) => el.getAttribute("data-deck-row") ?? "",
      );

    expect(host.querySelector('[data-testid="uil-composer-slot-groups"]')).not.toBeNull();
    expect(groupRowIds("in-composer-left")).toEqual(["core/composer.open-attachments", "core/composer.permission-mode"]);
    expect(groupRowIds("in-composer-right")).toEqual([
      "core/composer.model",
      "module/voice/call",
      "module/voice/dictation",
      "protected/composer.send",
    ]);
    expect(groupRowIds("bottom-bar")).toContain("core/composer.context-meter");
    expect(groupRowIds("bottom-bar")).toContain("core/composer.status-source");
    expect(groupRowIds("hidden")).toContain("core/composer.status-workspace");

    const chooseDest = (id: string, dest: ComposerDestination) => {
      const select = host.querySelector<HTMLSelectElement>(`[data-dest-select="${id}"]`);
      expect(select).not.toBeNull();
      act(() => {
        Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(select, dest);
        select!.dispatchEvent(new Event("change", { bubbles: true }));
      });
      expect(host.querySelector<HTMLSelectElement>(`[data-dest-select="${id}"]`)?.value).toBe(dest);
    };

    chooseDest("core/composer.model", "bottom-bar");
    expect(groupRowIds("bottom-bar")).toContain("core/composer.model");
    expect(groupRowIds("in-composer-right")).not.toContain("core/composer.model");

    chooseDest("core/composer.model", "more");
    expect(groupRowIds("more")).toContain("core/composer.model");

    chooseDest("core/composer.model", "hidden");
    expect(groupRowIds("hidden")).toContain("core/composer.model");

    chooseDest("core/composer.context-meter", "in-composer");
    expect(groupRowIds("in-composer-right")).toContain("core/composer.context-meter");

    chooseDest("core/composer.status-workspace", "in-composer");
    expect(groupRowIds("in-composer-right")).toContain("core/composer.status-workspace");

    // Filter to "Hidden (N)" -> core/composer.model is hidden (status-workspace was restored to in-composer).
    const hiddenTab = host.querySelector<HTMLButtonElement>('[data-deck-filter="hidden"]');
    expect(hiddenTab).not.toBeNull();
    act(() => {
      hiddenTab!.click();
    });
    const hiddenRows = rowIds(host);
    expect(hiddenRows).toContain("core/composer.model");
    expect(hiddenRows).not.toContain("core/composer.status-workspace");

    // Restoring core/composer.model while Hidden filter is active retains the row in place until filter changes.
    chooseDest("core/composer.model", "in-composer");
    expect(rowIds(host)).toContain("core/composer.model");
  });

  it("keeps PrivateSavedPromptsEditor row order completely stable when toggling pinned / more / hidden and retains edited rows during Hidden filter", () => {
    const promptCatalog = {
      manager: "m-assistant",
      rows: [
        { key: "saved:p-review", word: "/review", text: "Review diff", desc: "Review diff" },
        { key: "saved:p-summarize", word: "/summarize", text: "Summarize thread", desc: "Summarize thread" },
        { key: "saved:p-explain", word: "/explain", text: "Explain code", desc: "Explain code" },
        { key: "saved:p-translate", word: "/translate", text: "Translate selection", desc: "Translate selection" },
      ],
    };

    function Harness({
      compact = true,
      onlyHidden = false,
      scope = REGULAR_SCOPE,
    }: {
      compact?: boolean;
      onlyHidden?: boolean;
      scope?: UIPlacementScope;
    }) {
      const [snapshot, setSnapshot] = useState<PrivatePlacements>(() => makePrivateSavedPromptsSnapshot());
      const [deckFilter, setDeckFilter] = useState<"all" | "hidden">("all");
      const privateResolved = resolvePrivateSavedPromptsRegion(snapshot, scope, promptCatalog, "m-assistant");
      const controller = makeStubController({
        deckFilter,
        setDeckFilter,
        effectiveScope: scope,
        privateResolved,
        handlePrivateVisibilityChange: (entry, mode) => {
          setSnapshot((prev) =>
            applyOptimisticPlacementEdits(prev, scope, [
              {
                op: "set_visibility",
                target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, id: entry.id },
                visibility: mode,
              },
            ]),
          );
        },
      });
      return <PrivateSavedPromptsEditor compact={compact} onlyHidden={onlyHidden} controller={controller} />;
    }

    act(() => {
      root.render(<Harness compact={true} />);
    });

    assertSingleFlatList(host);
    const expectedOrder = [
      savedPromptPlacementID("p-review"),
      savedPromptPlacementID("p-summarize"),
      savedPromptPlacementID("p-explain"),
      savedPromptPlacementID("p-translate"),
    ];
    expect(rowIds(host)).toEqual(expectedOrder);

    const clickPromptVis = (promptId: string, mode: UIPlacementVisibility) => {
      const fullId = savedPromptPlacementID(promptId);
      const btn = host.querySelector<HTMLButtonElement>(`[data-vis-btn="${fullId}:${mode}"]`);
      expect(btn).not.toBeNull();
      act(() => {
        btn!.click();
      });
      expect(host.querySelector<HTMLButtonElement>(`[data-vis-btn="${fullId}:${mode}"]`)?.getAttribute("aria-pressed")).toBe("true");
    };

    clickPromptVis("p-review", "hidden");
    assertSingleFlatList(host);
    expect(rowIds(host)).toEqual(expectedOrder);

    clickPromptVis("p-explain", "pinned");
    assertSingleFlatList(host);
    expect(rowIds(host)).toEqual(expectedOrder);

    // Switch to Hidden-only view: p-review is shown; unhiding it retains the row in place so user can undo.
    act(() => {
      root.render(<Harness compact={false} onlyHidden={true} />);
    });
    assertSingleFlatList(host);
    expect(rowIds(host)).toEqual([savedPromptPlacementID("p-review")]);

    clickPromptVis("p-review", "pinned");
    assertSingleFlatList(host);
    expect(rowIds(host)).toEqual([savedPromptPlacementID("p-review")]);

    // Switching scope clears retention: p-review (only hidden/edited on web:regular) disappears,
    // while p-explain (still hidden in global baseline for web:compact) reflects the fresh scope filter.
    act(() => {
      root.render(<Harness compact={false} onlyHidden={true} scope={COMPACT_SCOPE} />);
    });
    expect(rowIds(host)).toEqual([savedPromptPlacementID("p-explain")]);
  });

  it("keeps SidebarPagesEditor omitted pages in-place inside their original group and order with zero bottom jump section", async () => {
    adoptSidebarPrefs({
      order: ["home", "inbox", "kb", "settings"],
      groups: [{ id: "u:work", title: "Work" }],
      assign: { inbox: "u:work", kb: "u:work" },
      shown: ["home", "inbox", "kb"],
      hidden: [],
    });

    setPairedToken("test-token");
    let omitted: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const pathname = new URL(String(input), window.location.origin).pathname;
        if (pathname === "/api/v1/navigation") {
          if (init?.method === "PATCH") {
            const body = JSON.parse(String(init.body)) as { op: string; page: string };
            if (body.op === "omit_page" && !omitted.includes(body.page)) omitted = [...omitted, body.page];
            if (body.op === "restore_page") omitted = omitted.filter((k) => k !== body.page);
            return Response.json({ sidebar_omitted: omitted });
          }
          return Response.json({ pages: getSidebarPrefs(), sidebar_omitted: omitted });
        }
        return Response.json({});
      }),
    );
    vi.stubGlobal("WebSocket", FakeSocket);
    connect();
    FakeSocket.last.onopen?.();
    FakeSocket.last.push({ type: "hello", features: ["navigation_sidebar_visibility_v1"], default_manager: "m-owner" });
    await flush();

    function SidebarHarness({ compact }: { compact: boolean }) {
      const sidebar = useWorkbenchSidebar(getSidebarPrefs(), (edit) => edit());
      return (
        <SidebarPagesEditor
          regionId="core/navigation.sidebar-pages"
          compact={compact}
          assistantName="Persona"
          focusedItemId={null}
          sidebar={sidebar}
          syncCanvasToRegion={() => {}}
          jumpToManagement={() => {}}
        />
      );
    }

    await act(async () => {
      root.render(<SidebarHarness compact={true} />);
    });
    await flush();

    expect(host.querySelector('[data-testid="uil-nav-omitted-section"]')).toBeNull();
    const workKeys = () =>
      [...host.querySelectorAll<HTMLElement>('[data-nav-group-section="u:work"] [data-nav-page-key]')].map(
        (el) => el.getAttribute("data-nav-page-key"),
      );
    const allNavOrder = () => rowIds(host);

    expect(workKeys()).toEqual(["inbox", "kb"]);
    const initialFullOrder = allNavOrder();

    // Hide `inbox` via eyeOff button -> row stays at index 0 of Work group, never jumps to bottom.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-omit-nav-page="inbox"]')!.click();
    });
    await flush();

    expect(host.querySelector('[data-testid="uil-nav-omitted-section"]')).toBeNull();
    expect(workKeys()).toEqual(["inbox", "kb"]);
    expect(allNavOrder()).toEqual(initialFullOrder);
    const hiddenInboxRow = host.querySelector<HTMLElement>('[data-nav-group-section="u:work"] [data-omitted-nav-page="inbox"]');
    expect(hiddenInboxRow).not.toBeNull();
    expect(hiddenInboxRow?.getAttribute("data-nav-hidden")).toBe("true");
    expect(hiddenInboxRow?.querySelector<HTMLSelectElement>('[data-group-select="inbox"]')?.value).toBe(
      OMITTED_DESTINATION,
    );

    // Restore `inbox` in-place -> still exact same position in Work group.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-restore-omitted-nav="inbox"]')!.click();
    });
    await flush();

    expect(workKeys()).toEqual(["inbox", "kb"]);
    expect(allNavOrder()).toEqual(initialFullOrder);
    expect(host.querySelector('[data-omitted-nav-page="inbox"]')).toBeNull();
  });

  it("locks RegionQuickPopover sidebar page row order while open and refreshes on reopen", async () => {
    adoptSidebarPrefs({
      order: ["home", "inbox", "kb", "settings"],
      groups: [],
      assign: {},
      shown: ["home", "inbox"],
      hidden: ["kb", "settings"],
    });

    const anchor = document.createElement("div");
    anchor.getBoundingClientRect = () => makeRect(200, 140, 180, 240);
    document.body.appendChild(anchor);

    const project = createWorkbenchProjection(undefined);
    const baseRegions = project(REGULAR_SCOPE, "regular");
    const regionsById = new Map(baseRegions.map((r) => [r.region.id, r]));

    function PopoverHarness() {
      const [prefsVersion, setPrefsVersion] = useState(0);
      const [regionPopover, setRegionPopover] = useState<RegionPopoverState | null>(() => ({
        regionId: "core/navigation.sidebar-pages",
        anchor,
      }));
      const regionPopoverRef = useRef<HTMLDivElement | null>(null);
      void prefsVersion;
      const sidebar = useWorkbenchSidebar(getSidebarPrefs(), (edit) => {
        edit();
        setPrefsVersion((v) => v + 1);
      });
      const controller = {
        navigation: {
          selection: { regionId: "core/navigation.sidebar-pages", itemId: null, scope: REGULAR_SCOPE, surface: "canvas" },
          fullscreen: false,
          inspectorOpen: false,
          regionPopover,
          setRegionPopover,
          regionPopoverRef,
          focusRegion: vi.fn(),
        },
        layout: {
          assistantName: "Persona",
          regionsById,
          privateResolved: { items: [], liveEntryIds: [], modified: false, hasRecommendedEntries: false },
        },
        sidebar,
        status: {
          canWritePlacements: true,
          canWritePrivate: true,
          canResetRegion: () => false,
          canResetEntry: () => false,
          canResetPrivate: false,
        },
        edits: {
          handleVisibilityChange: vi.fn(),
          handleEntryDestinationChange: vi.fn(),
          handleEntryVariantChange: vi.fn(),
          handleResetEntry: vi.fn(),
          handleReorder: vi.fn(),
          handleMoveItem: vi.fn(),
          handleVariantChange: vi.fn(),
          handleOverviewVisibilityChange: vi.fn(),
          handleOverviewReorder: vi.fn(),
          handleOverviewMoveItem: vi.fn(),
          handleResetRegion: vi.fn(),
          handlePrivateVisibilityChange: vi.fn(),
          handleResetPrivateSavedPrompts: vi.fn(),
        },
      } as unknown as WorkbenchController;

      return (
        <>
          <button
            type="button"
            data-testid="toggle-popover"
            onClick={() =>
              setRegionPopover((cur) =>
                cur ? null : { regionId: "core/navigation.sidebar-pages", anchor },
              )
            }
          >
            toggle
          </button>
          <RegionQuickPopover controller={controller} effectiveScale={1} />
        </>
      );
    }

    await act(async () => {
      root.render(<PopoverHarness />);
    });
    await flush();

    const popRowKeys = () =>
      [...document.body.querySelectorAll<HTMLElement>("[data-rpop-nav-row]")].map(
        (el) => el.getAttribute("data-rpop-nav-row") ?? "",
      );

    const initialPopOrder = popRowKeys();
    const homeIdx = initialPopOrder.indexOf("home");
    const inboxIdx = initialPopOrder.indexOf("inbox");
    const kbIdx = initialPopOrder.indexOf("kb");
    expect(homeIdx).toBeGreaterThanOrEqual(0);
    expect(inboxIdx).toBeGreaterThan(homeIdx);
    expect(kbIdx).toBeGreaterThan(inboxIdx);

    // Move `inbox` from Top ("") to More ("more") -> row MUST stay at its exact locked position while popover is open.
    const inboxSelect = document.body.querySelector<HTMLSelectElement>('[data-rpop-group-select="inbox"]')!;
    expect(inboxSelect.value).toBe("");
    await act(async () => {
      inboxSelect.value = "more";
      inboxSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    expect(popRowKeys()).toEqual(initialPopOrder);
    expect(document.body.querySelector<HTMLSelectElement>('[data-rpop-group-select="inbox"]')?.value).toBe("more");

    // Move `kb` from More ("more") to Top ("") -> row order STILL stays locked while open.
    const kbSelect = document.body.querySelector<HTMLSelectElement>('[data-rpop-group-select="kb"]')!;
    await act(async () => {
      kbSelect.value = "";
      kbSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(popRowKeys()).toEqual(initialPopOrder);

    // Close and re-open popover -> row order now refreshes to reflect the updated groups (`kb` before `inbox`).
    const toggleBtn = host.querySelector<HTMLButtonElement>('[data-testid="toggle-popover"]')!;
    await act(async () => {
      toggleBtn.click();
    });
    expect(document.body.querySelector('[data-testid="uil-region-popover"]')).toBeNull();
    await act(async () => {
      toggleBtn.click();
    });
    await flush();

    const reopenedOrder = popRowKeys();
    expect(reopenedOrder.indexOf("kb")).toBeLessThan(reopenedOrder.indexOf("inbox"));
    anchor.remove();
  });

  it("locks useFloatBarPosition in-place (with viewport clamp) when edited control hides, without jumping to [data-uil-slot] or dismissing", () => {
    const onDismiss = vi.fn();
    let latestCoords: { left: number; top: number } | null = null;
    const origInnerWidth = window.innerWidth;
    const origInnerHeight = window.innerHeight;
    Object.defineProperty(window, "innerWidth", { configurable: true, value: 1280 });
    Object.defineProperty(window, "innerHeight", { configurable: true, value: 800 });

    const workbenchEl = document.createElement("div");
    const slotEl = document.createElement("div");
    slotEl.setAttribute("data-uil-slot", "core/message.footer");
    slotEl.getBoundingClientRect = () => makeRect(40, 620, 640, 44);

    const itemEl = document.createElement("button");
    itemEl.setAttribute("data-ui-placement", "core/message.copy");
    itemEl.getBoundingClientRect = () => makeRect(520, 200, 32, 28);
    slotEl.appendChild(itemEl);
    workbenchEl.appendChild(slotEl);
    document.body.appendChild(workbenchEl);

    function FloatPosHarness({
      floatBar,
      reanchorKey,
    }: {
      floatBar: FloatBarState | null;
      reanchorKey: string;
    }) {
      const floatBarRef = useRef<HTMLDivElement | null>(null);
      const workbenchRef = useRef<HTMLDivElement | null>(workbenchEl);
      const coords = useFloatBarPosition({
        floatBar,
        floatBarRef,
        workbenchRef,
        reanchorKey,
        onDismiss,
        effectiveScale: 1,
        fullscreen: false,
        inspectorOpen: true,
      });
      latestCoords = coords;
      return <div ref={floatBarRef} data-testid="mock-floatbar" />;
    }

    const barState: FloatBarState = {
      regionId: "core/message.footer",
      itemId: "core/message.copy",
      anchor: itemEl,
    };

    try {
      act(() => {
        root.render(<FloatPosHarness floatBar={barState} reanchorKey="pinned::" />);
      });
      // Initial coords anchored below itemEl (rect.left=520, width=32, barW=240 -> left=416; rect.bottom=228+8 -> top=236).
      expect(latestCoords).toEqual({ left: 416, top: 236 });
      expect(onDismiss).not.toHaveBeenCalled();

      // Hide the control: itemEl detaches from DOM, while slotEl stays far away at top=620.
      itemEl.remove();
      act(() => {
        root.render(<FloatPosHarness floatBar={barState} reanchorKey="hidden::" />);
      });
      // Must stay locked at { left: 416, top: 236 }, NOT jump to slotEl (~top 672) and NOT dismiss!
      expect(latestCoords).toEqual({ left: 416, top: 236 });
      expect(onDismiss).not.toHaveBeenCalled();

      // Even if the entire region slot disappears from canvas, bar stays locked in place for undo.
      slotEl.remove();
      act(() => {
        root.render(<FloatPosHarness floatBar={barState} reanchorKey="hidden:slot-gone:" />);
      });
      expect(latestCoords).toEqual({ left: 416, top: 236 });
      expect(onDismiss).not.toHaveBeenCalled();

      // Narrow viewport resize still clamps locked coords safely inside the viewport.
      Object.defineProperty(window, "innerWidth", { configurable: true, value: 500 });
      act(() => {
        window.dispatchEvent(new Event("resize"));
      });
      expect(latestCoords).toEqual({ left: 248, top: 236 }); // 500 - 240 - 12 = 248
      expect(onDismiss).not.toHaveBeenCalled();

      // Restoring the control back to visible re-anchors smoothly to the newly mounted control.
      Object.defineProperty(window, "innerWidth", { configurable: true, value: 1280 });
      const restoredEl = document.createElement("button");
      restoredEl.setAttribute("data-ui-placement", "core/message.copy");
      restoredEl.getBoundingClientRect = () => makeRect(700, 300, 32, 28);
      workbenchEl.appendChild(restoredEl);
      act(() => {
        root.render(<FloatPosHarness floatBar={barState} reanchorKey="pinned::" />);
      });
      expect(latestCoords).toEqual({ left: 596, top: 336 });
      expect(onDismiss).not.toHaveBeenCalled();
    } finally {
      workbenchEl.remove();
      Object.defineProperty(window, "innerWidth", { configurable: true, value: origInnerWidth });
      Object.defineProperty(window, "innerHeight", { configurable: true, value: origInnerHeight });
    }
  });

  it("retains edited rows and cards in place during Hidden and Modified filters until filter, region, or scope changes", () => {
    const msgRegionDef = WORKBENCH_REGIONS.find((r) => r.id === MESSAGE_FOOTER_REGION)!;
    const promptCatalog = {
      manager: "m-assistant",
      rows: [
        { key: "saved:p-review", word: "/review", text: "Review diff", desc: "Review diff" },
        { key: "saved:p-explain", word: "/explain", text: "Explain code", desc: "Explain code" },
      ],
    };

    // Part A: Inspector Hidden tab row retention + clear on tab/scope switch.
    function InspectorFilterHarness({ scope = REGULAR_SCOPE }: { scope?: UIPlacementScope }) {
      const [snapshot, setSnapshot] = useState<PublicPlacements>(() => makeMessageFooterSnapshot());
      const [deckFilter, setDeckFilter] = useState<"all" | "hidden">("hidden");
      const resolved = resolveWorkbenchRegion(msgRegionDef, snapshot, scope, "regular");
      const controller = makeStubController({
        deckFilter,
        setDeckFilter,
        effectiveScope: scope,
        handleVisibilityChange: (_region, entry, mode) => {
          setSnapshot((prev) =>
            applyOptimisticPlacementEdits(prev, scope, [
              {
                op: "set_visibility",
                target: { region_id: MESSAGE_FOOTER_REGION, id: uIPlacementID(entry.item.id) },
                visibility: mode,
              },
            ]),
          );
        },
      });
      return <RegionEditorBody resolved={resolved} compact={true} controller={controller} />;
    }

    act(() => {
      root.render(<InspectorFilterHarness />);
    });
    expect(rowIds(host)).toEqual(["core/message.rewind-fork"]);

    // Unhide the ONLY hidden row -> row stays in place with `pinned` pressed so user can undo immediately.
    act(() => {
      host.querySelector<HTMLButtonElement>('[data-vis-btn="core/message.rewind-fork:pinned"]')!.click();
    });
    expect(rowIds(host)).toEqual(["core/message.rewind-fork"]);
    expect(
      host
        .querySelector<HTMLButtonElement>('[data-vis-btn="core/message.rewind-fork:pinned"]')
        ?.getAttribute("aria-pressed"),
    ).toBe("true");
    // True hidden count updates to 0 while the edited row remains retained in place.
    expect(host.querySelector('[data-deck-filter="hidden"]')?.textContent).toContain("0");

    // User can click hidden again in place.
    act(() => {
      host.querySelector<HTMLButtonElement>('[data-vis-btn="core/message.rewind-fork:hidden"]')!.click();
    });
    expect(host.querySelector('[data-deck-filter="hidden"]')?.textContent).toContain("1");

    // Unhide again, then switch to All -> back to Hidden: retention clears and list is now empty.
    act(() => {
      host.querySelector<HTMLButtonElement>('[data-vis-btn="core/message.rewind-fork:pinned"]')!.click();
    });
    expect(rowIds(host)).toEqual(["core/message.rewind-fork"]);
    act(() => {
      host.querySelector<HTMLButtonElement>('[data-deck-filter="all"]')!.click();
    });
    act(() => {
      host.querySelector<HTMLButtonElement>('[data-deck-filter="hidden"]')!.click();
    });
    expect(rowIds(host)).toEqual([]);
    expect(host.querySelector(".uil-empty-note")).not.toBeNull();

    // Part B: WorkbenchFeed Hidden & Modified card + row retention.
    function FeedHarness({ initialFilter }: { initialFilter: FeedFilter }) {
      const [scope, setScope] = useState<UIPlacementScope>(REGULAR_SCOPE);
      const [feedFilter, setFeedFilter] = useState<FeedFilter>(initialFilter);
      const [pubSnap, setPubSnap] = useState<PublicPlacements>(() =>
        makeMessageFooterSnapshot({
          overrides: [
            {
              scope: REGULAR_SCOPE,
              region_id: MESSAGE_FOOTER_REGION,
              entries: [webEntry("core/message.rewind-fork", "hidden")],
            },
          ],
        }),
      );
      const [privSnap, setPrivSnap] = useState<PrivatePlacements>(() => makePrivateSavedPromptsSnapshot());

      const resolvedMsg = resolveWorkbenchRegion(msgRegionDef, pubSnap, scope, "regular");
      const resolvedRegions: ResolvedWorkbenchRegion[] = [resolvedMsg];
      const privateResolved = resolvePrivateSavedPromptsRegion(privSnap, scope, promptCatalog, "m-assistant");
      const privateHiddenCount = privateResolved.items.filter((e) => e.visibility === "hidden").length;
      const feedDomains = selectFeedDomains(resolvedRegions, feedFilter);
      const showPrivateSavedPromptsInFeed =
        feedFilter === "all" ||
        feedFilter === "chat" ||
        (feedFilter === "modified" && privateResolved.modified) ||
        (feedFilter === "hidden" && privateHiddenCount > 0);

      const controller = {
        navigation: {
          selection: { regionId: MESSAGE_FOOTER_REGION, itemId: null, scope, surface: "feed" },
          feedFilter,
          setFeedFilter,
          deckFilter: "all" as const,
          setDeckFilter: vi.fn(),
          focusedItemId: null,
          openInfoRegionId: null,
          setOpenInfoRegionId: vi.fn(),
          feedCardRefs: { current: new Map() },
          focusRegion: vi.fn(),
          selectControl: vi.fn(),
          syncCanvasToRegion: vi.fn(),
          jumpToManagement: vi.fn(),
        },
        layout: {
          assistantName: "Persona",
          shownManagerId: "m-assistant",
          effectiveScope: scope,
          resolvedRegions,
          visibleRegions: resolvedRegions,
          privateResolved,
          privateReadOnlyReason: null,
          totalHiddenCount:
            resolvedMsg.items.filter((e) => e.visibility === "hidden").length + privateHiddenCount,
          modifiedRegionCount: (resolvedMsg.modified ? 1 : 0) + (privateResolved.modified ? 1 : 0),
          feedDomains,
          showPrivateSavedPromptsInFeed,
        },
        sidebar: {},
        status: {
          canWritePlacements: true,
          canWritePrivate: true,
          canResetRegion: (res: ResolvedWorkbenchRegion) => res.modified,
          canResetEntry: () => false,
          canResetPrivate: privateResolved.modified,
          privateConflictNotice: null,
          dismissPrivateConflict: vi.fn(),
        },
        adoption: { plansByRegion: new Map(), expand: vi.fn() },
        edits: {
          handleVisibilityChange: (_region: unknown, entry: ResolvedWorkbenchItem, mode: UIPlacementVisibility) => {
            setPubSnap((prev) =>
              applyOptimisticPlacementEdits(prev, scope, [
                {
                  op: "set_visibility",
                  target: { region_id: MESSAGE_FOOTER_REGION, id: uIPlacementID(entry.item.id) },
                  visibility: mode,
                },
              ]),
            );
          },
          handleResetRegion: () => {
            setPubSnap((prev) => ({ ...prev, layout: { ...prev.layout, overrides: [] } }));
          },
          handlePrivateVisibilityChange: (entry: ResolvedSavedPromptPlacement, mode: UIPlacementVisibility) => {
            setPrivSnap((prev) =>
              applyOptimisticPlacementEdits(prev, scope, [
                {
                  op: "set_visibility",
                  target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, id: entry.id },
                  visibility: mode,
                },
              ]),
            );
          },
          handleResetPrivateSavedPrompts: () => {
            setPrivSnap((prev) => ({ ...prev, layout: { ...prev.layout, overrides: [] } }));
          },
          handleEntryDestinationChange: vi.fn(),
          handleEntryVariantChange: vi.fn(),
          handleResetEntry: vi.fn(),
          handleReorder: vi.fn(),
          handleMoveItem: vi.fn(),
          handleVariantChange: vi.fn(),
          handleOverviewVisibilityChange: vi.fn(),
          handleOverviewReorder: vi.fn(),
          handleOverviewMoveItem: vi.fn(),
          handlePrivateReorder: vi.fn(),
          handlePrivateMoveItem: vi.fn(),
        },
      } as unknown as WorkbenchController;

      return (
        <>
          <button type="button" data-testid="switch-scope" onClick={() => setScope(COMPACT_SCOPE)}>
            scope
          </button>
          <WorkbenchFeed controller={controller} />
        </>
      );
    }

    // Feed "hidden": unhide the last hidden item in both public and private cards -> cards & rows stay in place.
    act(() => {
      root.render(<FeedHarness initialFilter="hidden" />);
    });
    expect(host.querySelector(`[data-feed-slot="${MESSAGE_FOOTER_REGION}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-feed-slot="${COMPOSER_SAVED_PROMPTS_REGION}"]`)).not.toBeNull();

    act(() => {
      host.querySelector<HTMLButtonElement>('[data-vis-btn="core/message.rewind-fork:pinned"]')!.click();
    });
    expect(host.querySelector(`[data-feed-slot="${MESSAGE_FOOTER_REGION}"]`)).not.toBeNull();
    expect(host.querySelector('[data-deck-row="core/message.rewind-fork"]')).not.toBeNull();

    const explainId = savedPromptPlacementID("p-explain");
    act(() => {
      host.querySelector<HTMLButtonElement>(`[data-vis-btn="${explainId}:pinned"]`)!.click();
    });
    expect(host.querySelector(`[data-feed-slot="${COMPOSER_SAVED_PROMPTS_REGION}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-deck-row="${explainId}"]`)).not.toBeNull();

    // Switching feedFilter to All and back to Hidden clears card/row retention.
    act(() => {
      host.querySelector<HTMLButtonElement>('[data-feed-filter="all"]')!.click();
    });
    act(() => {
      host.querySelector<HTMLButtonElement>('[data-feed-filter="hidden"]')!.click();
    });
    expect(host.querySelector(`[data-feed-slot="${MESSAGE_FOOTER_REGION}"]`)).toBeNull();
    expect(host.querySelector(`[data-feed-slot="${COMPOSER_SAVED_PROMPTS_REGION}"]`)).toBeNull();

    // Feed "modified": resetting a modified card keeps it visible in place until scope/filter changes.
    act(() => {
      root.render(<FeedHarness key="modified" initialFilter="modified" />);
    });
    expect(host.querySelector(`[data-feed-slot="${MESSAGE_FOOTER_REGION}"]`)).not.toBeNull();
    act(() => {
      host.querySelector<HTMLButtonElement>(`[data-feed-reset="${MESSAGE_FOOTER_REGION}"]`)!.click();
    });
    expect(host.querySelector(`[data-feed-slot="${MESSAGE_FOOTER_REGION}"]`)).not.toBeNull();

    // Switching scope clears retention and removes the now-unmodified card.
    act(() => {
      host.querySelector<HTMLButtonElement>('[data-testid="switch-scope"]')!.click();
    });
    expect(host.querySelector(`[data-feed-slot="${MESSAGE_FOOTER_REGION}"]`)).toBeNull();
  });

  it("keeps an indent-only modified region card in place when resetting indentation in the Modified filter until the filter changes", () => {
    const convRegionDef = WORKBENCH_REGIONS.find((r) => r.id === SIDEBAR_CONVERSATIONS_REGION)!;
    const convRegionId = uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION);
    const baseBucket = {
      scope: GLOBAL_SCOPE,
      region_id: convRegionId,
      limit: 5,
      entries: Object.entries(sidebarConversationsPlacementBinding.entries).map(([id, entry]) =>
        webEntry(id, entry.defaultVisibility),
      ),
    };
    const indentChoice: UIPlacementIndentChoices = {
      scope: REGULAR_SCOPE,
      region_id: convRegionId,
      min_heading_units: 0,
      max_heading_units: 4,
      default_heading_units: 3,
      min_row_units: 0,
      max_row_units: 8,
      default_row_units: 6,
      anchors: ["disclosure", "dot"],
      default_anchor: "disclosure",
    };
    const initialSnapshot: PublicPlacements = {
      layout: {
        owner: PUBLIC_OWNER,
        revision: uIPlacementRevision("rev-indent-only-1"),
        baseline: [baseBucket],
        overrides: [
          {
            scope: REGULAR_SCOPE,
            region_id: convRegionId,
            indent: { heading_units: 0, row_units: 4, anchor: "dot" },
          },
        ],
      },
      recommendation: {
        digest: "digest-indent-only-1",
        baseline: [baseBucket],
        indent_choices: [indentChoice],
      },
    };

    function IndentFilterHarness() {
      const [feedFilter, setFeedFilter] = useState<FeedFilter>("modified");
      const [snapshot, setSnapshot] = useState<PublicPlacements>(() => initialSnapshot);
      const resolved = resolveWorkbenchRegion(convRegionDef, snapshot, REGULAR_SCOPE, "regular");
      const resolvedRegions: ResolvedWorkbenchRegion[] = [resolved];
      const feedDomains = selectFeedDomains(resolvedRegions, feedFilter);
      const controller = {
        navigation: {
          selection: { regionId: convRegionId, itemId: null, scope: REGULAR_SCOPE, surface: "feed" },
          feedFilter,
          setFeedFilter,
          deckFilter: "all" as const,
          setDeckFilter: vi.fn(),
          focusedItemId: null,
          openInfoRegionId: null,
          setOpenInfoRegionId: vi.fn(),
          feedCardRefs: { current: new Map() },
          focusRegion: vi.fn(),
          selectControl: vi.fn(),
          syncCanvasToRegion: vi.fn(),
          jumpToManagement: vi.fn(),
        },
        layout: {
          assistantName: "Persona",
          shownManagerId: "m-assistant",
          effectiveScope: REGULAR_SCOPE,
          publicWritable: true,
          resolvedRegions,
          visibleRegions: resolvedRegions,
          privateResolved: { items: [], liveEntryIds: [], modified: false, hasRecommendedEntries: false },
          privateReadOnlyReason: null,
          totalHiddenCount: 0,
          modifiedRegionCount: resolved.modified ? 1 : 0,
          feedDomains,
          showPrivateSavedPromptsInFeed: false,
        },
        sidebar: {},
        status: {
          canWritePlacements: true,
          canWritePrivate: true,
          busy: false,
          canResetRegion: (res: ResolvedWorkbenchRegion) => res.modified,
          canResetIndent: (res: ResolvedWorkbenchRegion) => Boolean(res.indentOverridden),
          canResetEntry: () => false,
          privateConflictNotice: null,
          dismissPrivateConflict: vi.fn(),
        },
        adoption: { plansByRegion: new Map(), expand: vi.fn() },
        overallAdoption: { dismissed: false, dismiss: vi.fn() },
        edits: {
          handleVisibilityChange: vi.fn(),
          handleEntryDestinationChange: vi.fn(),
          handleEntryVariantChange: vi.fn(),
          handleResetEntry: vi.fn(),
          handleReorder: vi.fn(),
          handleMoveItem: vi.fn(),
          handleVariantChange: vi.fn(),
          handleOverviewVisibilityChange: vi.fn(),
          handleOverviewReorder: vi.fn(),
          handleOverviewMoveItem: vi.fn(),
          handlePrivateVisibilityChange: vi.fn(),
          handlePrivateReorder: vi.fn(),
          handlePrivateMoveItem: vi.fn(),
          handleResetRegion: vi.fn(),
          handleResetPrivateSavedPrompts: vi.fn(),
          handleLimitChange: vi.fn(),
          handleIndentChange: vi.fn(),
          handleResetIndent: (r: { id: string }) => {
            setSnapshot((prev) =>
              applyOptimisticPlacementEdits(
                prev,
                REGULAR_SCOPE,
                buildResetIndentOps(uIPlacementRegionID(r.id), prev, REGULAR_SCOPE),
              ),
            );
          },
        },
      } as unknown as WorkbenchController;

      return <WorkbenchFeed controller={controller} />;
    }

    act(() => {
      root.render(<IndentFilterHarness />);
    });

    expect(host.querySelector(`[data-feed-slot="${SIDEBAR_CONVERSATIONS_REGION}"]`)).not.toBeNull();
    const resetBtn = host.querySelector<HTMLButtonElement>(
      `[data-indent-reset="${SIDEBAR_CONVERSATIONS_REGION}"]`,
    );
    expect(resetBtn).not.toBeNull();

    act(() => {
      resetBtn!.click();
    });

    // Card stays in place even though the indent-only override is cleared and the region is no longer modified.
    expect(host.querySelector(`[data-feed-slot="${SIDEBAR_CONVERSATIONS_REGION}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-indent-reset="${SIDEBAR_CONVERSATIONS_REGION}"]`)).toBeNull();

    // Switching the feed filter clears retention and the now-clean region disappears from Modified.
    act(() => {
      host.querySelector<HTMLButtonElement>('[data-feed-filter="all"]')!.click();
    });
    act(() => {
      host.querySelector<HTMLButtonElement>('[data-feed-filter="modified"]')!.click();
    });
    expect(host.querySelector(`[data-feed-slot="${SIDEBAR_CONVERSATIONS_REGION}"]`)).toBeNull();
  });

  it("hides recommendation banners when only personal overrides remain (safeCount === 0) and syncs digest dismissal across overall, region banner, and dialog", async () => {
    const headerRegion = uIPlacementRegionID("core/conversation.header");
    const tasksId = uIPlacementID("core/conversation.tasks");
    const shareId = uIPlacementID("core/conversation.share");

    const overrideOnlySnap: PublicPlacements = {
      layout: {
        owner: PUBLIC_OWNER,
        revision: uIPlacementRevision("rev-ov-only-1"),
        baseline: [
          {
            scope: GLOBAL_SCOPE,
            region_id: headerRegion,
            entries: [webEntry("core/conversation.tasks", "pinned")],
          },
        ],
        overrides: [
          {
            scope: REGULAR_SCOPE,
            region_id: headerRegion,
            entries: [webEntry("core/conversation.tasks", "hidden")],
          },
        ],
      },
      recommendation: {
        digest: "digest-override-only",
        baseline: [
          {
            scope: GLOBAL_SCOPE,
            region_id: headerRegion,
            entries: [webEntry("core/conversation.tasks", "pinned")],
          },
        ],
      },
    };

    const withSafeSnap: PublicPlacements = {
      layout: {
        ...overrideOnlySnap.layout,
        revision: uIPlacementRevision("rev-safe-1"),
      },
      recommendation: {
        digest: "digest-safe-v1",
        baseline: [
          {
            scope: GLOBAL_SCOPE,
            region_id: headerRegion,
            entries: [
              webEntry("core/conversation.tasks", "pinned"),
              webEntry("core/conversation.share", "more"),
            ],
          },
        ],
      },
    };

    const nextDigestSnap: PublicPlacements = {
      ...withSafeSnap,
      layout: {
        ...withSafeSnap.layout,
        revision: uIPlacementRevision("rev-safe-2"),
      },
      recommendation: {
        ...withSafeSnap.recommendation,
        digest: "digest-safe-v2",
      },
    };

    // Sanity check model counts: override-only has safeCount === 0 && overrideCount === 1.
    const ovPlan = planOverallLayoutAdoption(overrideOnlySnap, REGULAR_SCOPE, [headerRegion]).regions[0]!.plan;
    expect(ovPlan.safeCount).toBe(0);
    expect(ovPlan.overrideCount).toBe(1);

    const safePlan = planOverallLayoutAdoption(withSafeSnap, REGULAR_SCOPE, [headerRegion]).regions[0]!.plan;
    expect(safePlan.safeCount).toBe(1);
    expect(safePlan.overrideCount).toBe(1);

    // 1. Direct RegionAdoptionDialog dismiss button triggers onDismissDigest.
    const onDismissDigest = vi.fn();
    const headerDef = WORKBENCH_REGIONS.find((r) => r.id === headerRegion)!;
    const headerResolved = resolveWorkbenchRegion(headerDef, withSafeSnap, REGULAR_SCOPE, "regular");
    act(() => {
      root.render(
        <RegionAdoptionDialog
          plan={safePlan}
          resolved={headerResolved}
          canWrite={true}
          busy={false}
          onConfirm={vi.fn()}
          onCancel={vi.fn()}
          onDismiss={onDismissDigest}
        />,
      );
    });
    const dialogDismissBtn = document.body.querySelector<HTMLButtonElement>('[data-testid="uil-adopt-dismiss"]');
    expect(dialogDismissBtn).not.toBeNull();
    act(() => {
      dialogDismissBtn!.click();
    });
    expect(onDismissDigest).toHaveBeenCalledTimes(1);

    // 2. Full InterfaceLayoutPage integration: override-only hides BOTH banners; safe updates show both & sync dismiss.
    let currentSnap: PublicPlacements = overrideOnlySnap;
    setPairedToken("test-token");
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const pathname = new URL(String(input), window.location.origin).pathname;
        if (pathname === "/api/v1/navigation/placements") {
          return Response.json(currentSnap);
        }
        return Response.json({});
      }),
    );
    vi.stubGlobal("WebSocket", FakeSocket);
    connect();
    FakeSocket.last.onopen?.();
    FakeSocket.last.push({
      type: "hello",
      features: [UI_PLACEMENTS_FEATURE],
      ui_placements_owner: PUBLIC_OWNER,
      default_manager: "m-owner",
    });
    await vi.waitFor(() =>
      expect(publicPlacementsSnapshot()?.layout.revision).toBe(overrideOnlySnap.layout.revision),
    );

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush(10);

    // Override-only (safeCount === 0, overrideCount === 1): neither overall banner nor region banner is shown!
    expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).toBeNull();
    expect(host.querySelector('[data-testid="uil-region-adopt-banner"]')).toBeNull();

    // Server publishes a digest with safeCount > 0 (shareId binding) + override (tasksId visibility).
    currentSnap = withSafeSnap;
    await act(async () => {
      FakeSocket.last.push({ type: "ui_placements_changed", owner: PUBLIC_OWNER });
    });
    await vi.waitFor(() => {
      expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).not.toBeNull();
      expect(host.querySelector('[data-adopt-region="core/conversation.header"]')).not.toBeNull();
    });

    // Clicking dismiss inside the single-region banner hides BOTH the region banner and the overall banner.
    const regionDismiss = host.querySelector<HTMLButtonElement>('[data-adopt-dismiss="core/conversation.header"]');
    expect(regionDismiss).not.toBeNull();
    await act(async () => {
      regionDismiss!.click();
    });
    await flush(6);
    expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).toBeNull();
    expect(host.querySelector('[data-testid="uil-region-adopt-banner"]')).toBeNull();

    // New recommendation.digest with safe updates resurfaces BOTH banners!
    currentSnap = nextDigestSnap;
    await act(async () => {
      FakeSocket.last.push({ type: "ui_placements_changed", owner: PUBLIC_OWNER });
    });
    await vi.waitFor(() => {
      expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).not.toBeNull();
      expect(host.querySelector('[data-adopt-region="core/conversation.header"]')).not.toBeNull();
    });

    // Open RegionAdoptionDialog -> shows both safe change and custom override, and clicking dialog dismiss hides everything!
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-adopt-trigger="core/conversation.header"]')!.click();
    });
    await flush(10);
    const liveDialog = document.body.querySelector<HTMLElement>('[data-testid="uil-adopt-dialog"]')!;
    expect(liveDialog).not.toBeNull();
    expect(liveDialog.querySelector(`[data-adopt-checkbox="${headerRegion}:${shareId}:binding"]`)).not.toBeNull();
    expect(liveDialog.querySelector(`[data-adopt-checkbox="${headerRegion}:${tasksId}:visibility"]`)).not.toBeNull();

    await act(async () => {
      liveDialog.querySelector<HTMLButtonElement>('[data-testid="uil-adopt-dismiss"]')!.click();
    });
    await flush(6);
    expect(document.body.querySelector('[data-testid="uil-adopt-dialog"]')).toBeNull();
    expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).toBeNull();
    expect(host.querySelector('[data-testid="uil-region-adopt-banner"]')).toBeNull();
  });
});
