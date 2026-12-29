// @vitest-environment jsdom
import { act, type ComponentProps } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PublicPlacements } from "../lib/ui-placements-client";
import {
  uIPlacementEntryVariantID,
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  uIPlacementVariantID,
  type UIPlacementBucket,
  type UIPlacementVisibility,
} from "../lib/ui-placements-wire";

const placementsState = vi.hoisted(() => ({
  value: undefined as PublicPlacements | undefined,
  patch: vi.fn(),
  readOnly: false,
  narrow: false,
  assistant: undefined as Record<string, unknown> | undefined,
  features: [] as string[],
  pins: undefined as { sessions: string[]; spaces: string[]; directories: string[] } | undefined,
  sessions: undefined as Record<string, unknown[]> | undefined,
}));

vi.hoisted(() => {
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

vi.mock("../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => placementsState.value,
  usePublicUIPlacementsReadOnly: () => placementsState.value && !placementsState.readOnly ? undefined : "not_ready",
  publicPlacementsReadOnly: () => placementsState.value && !placementsState.readOnly ? undefined : "not_ready",
  patchPublicUIPlacements: placementsState.patch,
  publicPlacementsSnapshot: () => placementsState.value,
}));

vi.mock("../lib/viewport", async (original) => ({
  ...(await original<typeof import("../lib/viewport")>()),
  useMedia: (query: string) => (query === "(display-mode: standalone)" ? false : placementsState.narrow),
}));

const MOCK_MACHINES = [
  { id: "m1", name: "Hub", online: true },
  { id: "m2", name: "Studio Mac", online: true },
] as never[];

vi.mock("../lib/store", async (original) => {
  const real = await original<typeof import("../lib/store")>();
  return {
    ...real,
    useStore: <T,>(sel: (s: ReturnType<typeof real.getState>) => T) =>
      real.useStore((s) =>
        sel({
          ...s,
          loaded: true,
          machines: MOCK_MACHINES,
          features: placementsState.features,
          pins: (placementsState.pins ?? s.pins) as never,
          sessions: (placementsState.sessions ?? s.sessions) as never,
          assistant: (placementsState.assistant ?? s.assistant) as never,
        }),
      ),
  };
});

import { initI18n, t } from "../i18n";
import { AGENT_ARCHIVES_FEATURE } from "../lib/agent-archives";
import { clearGroupPreview, groupPreview, previewGroupWrite } from "../lib/conversation-groups";
import { applyLeadersEvent, resetDirectionNames } from "../lib/direction-names";
import type { AssistantInfo, Session } from "../lib/types";
import { resetDirectionTree } from "../lib/direction-tree";
import { DEFAULT_ROW_DISPLAY, resetSidebarRowDisplay, setSidebarRowDisplayOption } from "../lib/sidebar-display";
import { setRecentCount } from "../lib/sidebar-recent";
import { HOME_FEATURE, setShellEntry } from "../lib/shell-entry";
import * as store from "../lib/store";
import { AllChatsPopover } from "./shell/navigation/AllChatsPopover";
import { AssistantSwitcherMenu } from "./AssistantSwitcherMenu";
import { Sidebar, SidebarRail } from "./shell/navigation/Sidebar";
import { SidebarRowDisplayMenu } from "./SidebarDisplayMenus";
import { SidebarDirectionsSection } from "./SidebarDirections";
import { SidebarRowHoverHost } from "./SidebarRowHover";
import { SessionRow, SidebarConversationsPlacementContext } from "./shell/navigation/SidebarRows";
import * as personaOrder from "./sidebar-persona-order";
import { sidebarOrderNow } from "./chat/ForwardDialog";
import { UsageBars } from "./UsageBars";
import { ConversationTopicsBarRow, MessageReactionsRow, RecentChatsRow, SidebarUsageRow } from "./settings/LookSettings";
import { CODE_PROJECTS_LABS_KEY, CODE_PROJECTS_VIEW_KEY } from "../lib/code-projects-preferences";
import { CONVERSATION_CHROME_REGION, CONVERSATION_TOPICS_BAR } from "./chat/conversation-chrome-placements";
import {
  NAV_CONVERSATION_CREATE,
  NAV_CONVERSATION_CREATE_DIRECTION,
  NAV_CONVERSATION_DIRECTION_DETAILS,
  NAV_CONVERSATION_DIRECTION_TODOS,
  NAV_CONVERSATION_DISPLAY,
  NAV_CONVERSATION_HOVER_CARD,
  NAV_CONVERSATION_PINNED_SECTION,
  NAV_CONVERSATION_RECENT_SECTION,
  NAV_CONVERSATION_ROW_DIRECTION_BADGE,
  NAV_CONVERSATION_ROW_MACHINE,
  NAV_CONVERSATION_ROW_ORIGIN,
  NAV_CONVERSATION_ROW_SECONDARY_HINTS,
  NAV_CONVERSATION_ROW_TIMESTAMP,
  NAV_CONVERSATION_ROW_TODO_TAG,
  NAV_CONVERSATION_STATUS_COUNTS,
  NAV_CONVERSATION_TAG_GROUPS,
  NAV_CONVERSATION_VIEW_ALL,
  NAV_CONVERSATION_WAITING_SECTION,
  NAV_FULLSCREEN,
  NAV_OPEN_SPLIT,
  NAV_SEARCH_CHATS,
  NAV_SIDEBAR_AGENTS_ADD,
  NAV_SIDEBAR_AGENTS_ARCHIVES,
  NAV_SIDEBAR_AGENTS_MARK_ALL_SEEN,
  NAV_SIDEBAR_AGENTS_COUNTS,
  NAV_SIDEBAR_AGENTS_DISPLAY,
  NAV_SIDEBAR_AGENTS_PINNED_CHIP,
  NAV_SIDEBAR_AGENTS_SECTION,
  NAV_SIDEBAR_HISTORY,
  NAV_SIDEBAR_SPACES,
  NAV_SIDEBAR_TERMINAL,
  NAV_SIDEBAR_USAGE,
  NAV_THEME,
  SIDEBAR_AGENTS_REGION,
  SIDEBAR_CONVERSATIONS_REGION,
  SIDEBAR_FOOTER_REGION,
  SIDEBAR_HEADER_REGION,
  projectSidebarAgents,
  projectSidebarConversations,
  projectSidebarFooter,
  projectSidebarHeader,
} from "./sidebar-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const owner = {
  kind: "hub_public" as const,
  hub_scope: "hub-1",
  manager_id: uIPlacementManagerID("default"),
};

const webEntry = (id: string, visibility: UIPlacementVisibility) => ({
  id: uIPlacementID(id),
  visibility,
  binding: { hosts: ["web"] },
});

const defaultHeaderBucket: UIPlacementBucket = {
  scope: uIPlacementScope("global"),
  region_id: uIPlacementRegionID(SIDEBAR_HEADER_REGION),
  entries: [
    webEntry(NAV_SEARCH_CHATS, "pinned"),
    webEntry(NAV_OPEN_SPLIT, "pinned"),
    webEntry(NAV_THEME, "pinned"),
    webEntry(NAV_FULLSCREEN, "hidden"),
  ],
};

const defaultConvBucket: UIPlacementBucket = {
  scope: uIPlacementScope("global"),
  region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
  limit: 5,
  entries: [
    webEntry(NAV_CONVERSATION_DISPLAY, "pinned"),
    webEntry(NAV_CONVERSATION_CREATE, "pinned"),
  ],
};

const defaultAgentsBucket: UIPlacementBucket = {
  scope: uIPlacementScope("global"),
  region_id: uIPlacementRegionID(SIDEBAR_AGENTS_REGION),
  entries: [
    webEntry(NAV_SIDEBAR_AGENTS_SECTION, "pinned"),
    webEntry(NAV_SIDEBAR_AGENTS_COUNTS, "pinned"),
    webEntry(NAV_SIDEBAR_AGENTS_PINNED_CHIP, "pinned"),
    webEntry(NAV_SIDEBAR_AGENTS_DISPLAY, "pinned"),
    webEntry(NAV_SIDEBAR_AGENTS_ADD, "pinned"),
    webEntry(NAV_SIDEBAR_HISTORY, "pinned"),
    webEntry(NAV_SIDEBAR_TERMINAL, "pinned"),
  ],
};

const defaultFooterBucket: UIPlacementBucket = {
  scope: uIPlacementScope("global"),
  region_id: uIPlacementRegionID(SIDEBAR_FOOTER_REGION),
  entries: [
    webEntry(NAV_SIDEBAR_SPACES, "pinned"),
    webEntry(NAV_SIDEBAR_USAGE, "pinned"),
  ],
};

/** The status counts start hidden (#44011). */
const shownCounts: UIPlacementBucket = {
  scope: uIPlacementScope("web:regular"), region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
  entries: [{ id: uIPlacementID(NAV_CONVERSATION_STATUS_COUNTS), visibility: "pinned" }],
};

function makeSnapshot(overrides: UIPlacementBucket[] = [], opts?: { includePhase7?: boolean; includePhase8?: boolean }): PublicPlacements {
  const phase8Entries = [
    webEntry(NAV_CONVERSATION_PINNED_SECTION, "pinned"),
    webEntry(NAV_CONVERSATION_TAG_GROUPS, "pinned"),
    webEntry(NAV_CONVERSATION_WAITING_SECTION, "pinned"),
    webEntry(NAV_CONVERSATION_RECENT_SECTION, "pinned"),
    webEntry(NAV_CONVERSATION_DIRECTION_TODOS, "pinned"),
    webEntry(NAV_CONVERSATION_DIRECTION_DETAILS, "pinned"),
    webEntry(NAV_CONVERSATION_ROW_TODO_TAG, "pinned"),
    webEntry(NAV_CONVERSATION_ROW_MACHINE, "hidden"),
    webEntry(NAV_CONVERSATION_ROW_ORIGIN, "pinned"),
    webEntry(NAV_CONVERSATION_ROW_TIMESTAMP, "pinned"),
    webEntry(NAV_CONVERSATION_ROW_SECONDARY_HINTS, "pinned"),
    webEntry(NAV_CONVERSATION_ROW_DIRECTION_BADGE, "hidden"),
    webEntry(NAV_CONVERSATION_CREATE_DIRECTION, "hidden"),
  ];
  const convBucket: UIPlacementBucket = opts?.includePhase7 || opts?.includePhase8
    ? {
        ...defaultConvBucket,
        entries: [
          ...(defaultConvBucket.entries ?? []),
          webEntry(NAV_CONVERSATION_STATUS_COUNTS, "pinned"),
          webEntry(NAV_CONVERSATION_HOVER_CARD, "pinned"),
          webEntry(NAV_CONVERSATION_VIEW_ALL, "pinned"),
          ...(opts?.includePhase8 ? phase8Entries : []),
        ],
      }
    : defaultConvBucket;
  const baseline = opts?.includePhase7 || opts?.includePhase8
    ? [defaultHeaderBucket, convBucket, defaultAgentsBucket, defaultFooterBucket]
    : [defaultHeaderBucket, defaultConvBucket];
  return {
    layout: {
      owner,
      revision: uIPlacementRevision("rev-1"),
      baseline,
      overrides,
    },
    recommendation: {
      digest: "digest-1",
      baseline: [
        defaultHeaderBucket,
        {
          ...defaultConvBucket,
          entries: [
            ...(defaultConvBucket.entries ?? []),
            webEntry(NAV_CONVERSATION_STATUS_COUNTS, "pinned"),
            webEntry(NAV_CONVERSATION_HOVER_CARD, "pinned"),
            webEntry(NAV_CONVERSATION_VIEW_ALL, "pinned"),
            ...phase8Entries,
          ],
        },
        defaultAgentsBucket,
        defaultFooterBucket,
      ],
    },
  };
}

describe("sidebar placement pure projections", () => {
  it("matches bundled defaults and Option A per-client scope overrides for sidebar-header", () => {
    const bundled = projectSidebarHeader(undefined, "regular");
    expect(bundled.barOrder).toEqual([NAV_SEARCH_CHATS, NAV_OPEN_SPLIT]);
    expect(bundled.showThemeInMenu).toBe(true);
    expect(bundled.showFullscreenInBar).toBe(false);

    const rec = projectSidebarHeader(makeSnapshot(), "regular");
    expect(rec.barOrder).toEqual([NAV_SEARCH_CHATS, NAV_OPEN_SPLIT]);
    expect(rec.showThemeInMenu).toBe(true);
    expect(rec.showFullscreenInBar).toBe(false);
    expect(rec.showFullscreenInMenu).toBe(false);

    const scoped = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_HEADER_REGION),
        order: [uIPlacementID(NAV_OPEN_SPLIT), uIPlacementID(NAV_SEARCH_CHATS)],
        entries: [
          { id: uIPlacementID(NAV_THEME), visibility: "hidden" },
          { id: uIPlacementID(NAV_FULLSCREEN), visibility: "pinned" },
        ],
      },
      {
        scope: uIPlacementScope("web:compact"),
        region_id: uIPlacementRegionID(SIDEBAR_HEADER_REGION),
        entries: [{ id: uIPlacementID(NAV_OPEN_SPLIT), visibility: "hidden" }],
      },
    ]);

    const reg = projectSidebarHeader(scoped, "regular");
    expect(reg.barOrder).toEqual([NAV_OPEN_SPLIT, NAV_SEARCH_CHATS, NAV_FULLSCREEN]);
    expect(reg.showThemeInMenu).toBe(false);
    expect(reg.showFullscreenInBar).toBe(true);

    const cmp = projectSidebarHeader(scoped, "compact");
    expect(cmp.barOrder).toEqual([NAV_SEARCH_CHATS]);
    expect(cmp.showThemeInMenu).toBe(true);
    expect(cmp.showFullscreenInBar).toBe(false);
  });

  it("uses the Hub default, explicit overrides and unlimited 0 before legacy local counts", () => {
    expect(projectSidebarConversations(makeSnapshot(), "regular", 5).recentLimit).toBe(5);
    expect(projectSidebarConversations(makeSnapshot(), "regular", 10).recentLimit).toBe(5);
    expect(projectSidebarConversations(undefined, "regular", 10).recentLimit).toBe(10);

    const limit3 = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        limit: 3,
      },
    ]);
    expect(projectSidebarConversations(limit3, "regular", 10).recentLimit).toBe(3);
    expect(projectSidebarConversations(limit3, "regular", 10, true).recentLimit).toBe(10);
    const noLimit = makeSnapshot();
    noLimit.layout.baseline = [];
    expect(projectSidebarConversations(noLimit, "regular", 25).recentLimit).toBe(5);
    expect(projectSidebarConversations(limit3, "compact", 5).recentLimit).toBe(5);

    const unlimited = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        limit: 0,
      },
    ]);
    expect(projectSidebarConversations(unlimited, "regular", 5).recentLimit).toBe(Number.MAX_SAFE_INTEGER);
  });

  it("keeps shipped Agents actions until adopted, with isolated choices at each width", () => {
    const legacy = makeSnapshot([], { includePhase7: true });
    const choices = {
      ...legacy,
      effective: [{
        scope: uIPlacementScope("web:compact"),
        region_id: uIPlacementRegionID(SIDEBAR_AGENTS_REGION),
        entries: [webEntry(NAV_SIDEBAR_AGENTS_ARCHIVES, "hidden"), webEntry(NAV_SIDEBAR_AGENTS_MARK_ALL_SEEN, "hidden")],
      }],
    };
    for (const snapshot of [undefined, legacy, choices]) {
      expect(projectSidebarAgents(snapshot, "regular")).toMatchObject({ showArchives: true, showMarkAllSeen: true });
      expect(projectSidebarAgents(snapshot, "compact")).toMatchObject({
        showArchives: snapshot !== choices, showMarkAllSeen: snapshot !== choices, showDisplay: true,
      });
    }
  });

  it("falls back to the released values for unadopted Phase 7-0 entries and honors per-scope hidden overrides across all 12 controls", () => {
    // Unadopted pre-Phase-7 baseline (sidebar-conversations lacks the 3 new entries; sidebar-agents and sidebar-footer buckets absent).
    const prePhase7 = makeSnapshot();
    const convUnadopted = projectSidebarConversations(prePhase7, "regular", 5);
    expect(convUnadopted.showStatusCounts).toBe(false);
    expect(convUnadopted.showHoverCard).toBe(true);
    expect(convUnadopted.showViewAll).toBe(true);
    expect(projectSidebarAgents(prePhase7, "regular")).toEqual({
      showSection: true,
      showCounts: true,
      showPinnedChip: false,
      showDisplay: true,
      showAdd: true,
      showArchives: true,
      showMarkAllSeen: true,
      showSnoozed: false,
      showHistory: false,
      showTerminal: true,
    });
    expect(projectSidebarFooter(prePhase7, "regular")).toEqual({
      showSpaces: true,
      showUsage: true,
      spacesVariant: "icon-label",
      usageVariant: "summary",
    });

    // Adopted snapshot with web:regular overrides hiding all 12 Phase 7-0 controls while web:compact stays pinned.
    const hiddenRegular = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          entries: [
            { id: uIPlacementID(NAV_CONVERSATION_STATUS_COUNTS), visibility: "hidden" },
            { id: uIPlacementID(NAV_CONVERSATION_HOVER_CARD), visibility: "hidden" },
            { id: uIPlacementID(NAV_CONVERSATION_VIEW_ALL), visibility: "hidden" },
          ],
        },
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_AGENTS_REGION),
          entries: [
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_SECTION), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_COUNTS), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_PINNED_CHIP), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_DISPLAY), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_ADD), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_HISTORY), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_TERMINAL), visibility: "hidden" },
          ],
        },
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_FOOTER_REGION),
          entries: [
            { id: uIPlacementID(NAV_SIDEBAR_SPACES), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_USAGE), visibility: "hidden" },
          ],
        },
      ],
      { includePhase7: true },
    );

    const convReg = projectSidebarConversations(hiddenRegular, "regular", 5);
    expect(convReg.showStatusCounts).toBe(false);
    expect(convReg.showHoverCard).toBe(false);
    expect(convReg.showViewAll).toBe(false);
    expect(projectSidebarAgents(hiddenRegular, "regular")).toEqual({
      showSection: false,
      showCounts: false,
      showPinnedChip: false,
      showDisplay: false,
      showAdd: false,
      showArchives: true,
      showMarkAllSeen: true,
      showSnoozed: false,
      showHistory: false,
      showTerminal: false,
    });
    expect(projectSidebarFooter(hiddenRegular, "regular")).toEqual({
      showSpaces: false,
      showUsage: false,
      spacesVariant: "icon-label",
      usageVariant: "summary",
    });

    // Compact scope remains unaffected (pinned).
    const convCompact = projectSidebarConversations(hiddenRegular, "compact", 5);
    expect(convCompact.showStatusCounts).toBe(true);
    expect(convCompact.showHoverCard).toBe(true);
    expect(convCompact.showViewAll).toBe(true);
    expect(projectSidebarAgents(hiddenRegular, "compact").showSection).toBe(true);
    expect(projectSidebarFooter(hiddenRegular, "compact")).toEqual({
      showSpaces: true,
      showUsage: true,
      spacesVariant: "icon-label",
      usageVariant: "summary",
    });
  });

  it("projects sidebar-header and sidebar-footer entry variants and safely falls back on unknown variants", () => {
    const bundledHeader = projectSidebarHeader(undefined, "regular");
    expect(bundledHeader.variants).toEqual({
      [NAV_SEARCH_CHATS]: "icon",
      [NAV_OPEN_SPLIT]: "icon",
      [NAV_THEME]: "icon",
      [NAV_FULLSCREEN]: "icon",
    });

    const styled = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_HEADER_REGION),
          entries: [
            { id: uIPlacementID(NAV_SEARCH_CHATS), variant: uIPlacementEntryVariantID("icon-label") },
            { id: uIPlacementID(NAV_OPEN_SPLIT), variant: uIPlacementEntryVariantID("bogus") },
            { id: uIPlacementID(NAV_THEME), visibility: "pinned", variant: uIPlacementEntryVariantID("icon-label") },
            { id: uIPlacementID(NAV_FULLSCREEN), visibility: "pinned", variant: uIPlacementEntryVariantID("icon-label") },
          ],
        },
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_FOOTER_REGION),
          entries: [
            { id: uIPlacementID(NAV_SIDEBAR_SPACES), variant: uIPlacementEntryVariantID("icon-badge") },
            { id: uIPlacementID(NAV_SIDEBAR_USAGE), variant: uIPlacementEntryVariantID("compact") },
          ],
        },
        {
          scope: uIPlacementScope("web:compact"),
          region_id: uIPlacementRegionID(SIDEBAR_FOOTER_REGION),
          entries: [
            { id: uIPlacementID(NAV_SIDEBAR_SPACES), variant: uIPlacementEntryVariantID("unknown") },
            { id: uIPlacementID(NAV_SIDEBAR_USAGE), variant: uIPlacementEntryVariantID("icon") },
          ],
        },
      ],
      { includePhase7: true },
    );

    const regHeader = projectSidebarHeader(styled, "regular");
    expect(regHeader.variants).toEqual({
      [NAV_SEARCH_CHATS]: "icon-label",
      [NAV_OPEN_SPLIT]: "icon",
      [NAV_THEME]: "icon-label",
      [NAV_FULLSCREEN]: "icon-label",
    });
    expect(regHeader.barOrder).toEqual([NAV_SEARCH_CHATS, NAV_OPEN_SPLIT, NAV_THEME, NAV_FULLSCREEN]);

    const regFooter = projectSidebarFooter(styled, "regular");
    expect(regFooter).toEqual({
      showSpaces: true,
      showUsage: true,
      spacesVariant: "icon-badge",
      usageVariant: "compact",
    });

    const cmpFooter = projectSidebarFooter(styled, "compact");
    expect(cmpFooter).toEqual({
      showSpaces: true,
      showUsage: true,
      spacesVariant: "icon-label",
      usageVariant: "icon",
    });
  });

  it("projects all 11 Phase 8-1 sidebar-conversations entries, preserves unadopted pinned fallback, reorders sections, and reconciles legacy sidebar-display opt-outs", () => {
    // Unadopted pre-Phase-8 snapshot keeps all 11 entries visible in canonical section order.
    const unadopted = projectSidebarConversations(makeSnapshot([], { includePhase7: true }), "regular", 5);
    expect(unadopted.sectionOrder).toEqual([
      NAV_CONVERSATION_PINNED_SECTION,
      NAV_CONVERSATION_TAG_GROUPS,
      NAV_CONVERSATION_WAITING_SECTION,
      NAV_CONVERSATION_RECENT_SECTION,
    ]);
    expect(unadopted.showPinnedSection).toBe(true);
    expect(unadopted.showTagGroups).toBe(true);
    expect(unadopted.showWaitingSection).toBe(true);
    expect(unadopted.showRecentSection).toBe(true);
    expect(unadopted.showDirectionTodos).toBe(true);
    expect(unadopted.showDirectionDetails).toBe(true);
    // Unadopted layout shows the released values, which are Web's defaults (#44011).
    expect(unadopted.rowDisplay).toEqual(DEFAULT_ROW_DISPLAY);

    // Adopted snapshot reordering Recent before Pinned and hiding waiting + direction details + origin/secondary hints.
    const customized = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          order: [
            uIPlacementID(NAV_CONVERSATION_RECENT_SECTION),
            uIPlacementID(NAV_CONVERSATION_PINNED_SECTION),
            uIPlacementID(NAV_CONVERSATION_TAG_GROUPS),
            uIPlacementID(NAV_CONVERSATION_WAITING_SECTION),
          ],
          entries: [
            { id: uIPlacementID(NAV_CONVERSATION_WAITING_SECTION), visibility: "hidden" },
            { id: uIPlacementID(NAV_CONVERSATION_DIRECTION_DETAILS), visibility: "hidden" },
            { id: uIPlacementID(NAV_CONVERSATION_ROW_TODO_TAG), visibility: "hidden" },
            { id: uIPlacementID(NAV_CONVERSATION_ROW_ORIGIN), visibility: "hidden" },
            { id: uIPlacementID(NAV_CONVERSATION_ROW_SECONDARY_HINTS), visibility: "hidden" },
          ],
        },
      ],
      { includePhase8: true },
    );
    const reg = projectSidebarConversations(customized, "regular", 5);
    expect(reg.sectionOrder).toEqual([
      NAV_CONVERSATION_RECENT_SECTION,
      NAV_CONVERSATION_PINNED_SECTION,
      NAV_CONVERSATION_TAG_GROUPS,
    ]);
    expect(reg.showWaitingSection).toBe(false);
    expect(reg.showDirectionTodos).toBe(true);
    expect(reg.showDirectionDetails).toBe(false);
    expect(reg.rowDisplay).toEqual({
      todoTag: false,
      directionBadge: false,
      machineBadge: false,
      originMark: false,
      timestamp: true,
      secondaryHints: false,
    });

    // Compact scope stays untouched.
    const cmp = projectSidebarConversations(customized, "compact", 5);
    expect(cmp.showWaitingSection).toBe(true);
    expect(cmp.showDirectionDetails).toBe(true);
    expect(cmp.rowDisplay.originMark).toBe(true);
    expect(cmp.rowDisplay.directionBadge).toBe(false);
    expect(cmp.rowDisplay.machineBadge).toBe(false);
  });

  it("hides rowDisplay.directionBadge and machineBadge by default on Web while honoring per-scope overrides (#44826)", () => {
    // 1. No placements: both start off (#44011).
    expect(projectSidebarConversations(undefined, "regular", 5).rowDisplay.directionBadge).toBe(false);
    expect(projectSidebarConversations(undefined, "compact", 5).rowDisplay.directionBadge).toBe(false);
    expect(projectSidebarConversations(undefined, "regular", 5).rowDisplay.machineBadge).toBe(false);
    expect(projectSidebarConversations(undefined, "compact", 5).rowDisplay.machineBadge).toBe(false);

    // 2. Upgraded Hub with unadopted layout (direction-badge absent from bucket): as released.
    const unadopted = makeSnapshot([], { includePhase7: true });
    expect(projectSidebarConversations(unadopted, "regular", 5).rowDisplay.directionBadge).toBe(false);
    expect(projectSidebarConversations(unadopted, "compact", 5).rowDisplay.directionBadge).toBe(false);

    // 3. Fresh install (server baseline includes direction-badge=hidden, machine=hidden)
    const fresh = makeSnapshot([], { includePhase8: true });
    expect(projectSidebarConversations(fresh, "regular", 5).rowDisplay.directionBadge).toBe(false);
    expect(projectSidebarConversations(fresh, "compact", 5).rowDisplay.directionBadge).toBe(false);
    expect(projectSidebarConversations(fresh, "regular", 5).rowDisplay.machineBadge).toBe(false);
    expect(projectSidebarConversations(fresh, "compact", 5).rowDisplay.machineBadge).toBe(false);

    // 4. Explicitly pinning directionBadge on web:regular enables regular only and leaves web:compact hidden.
    const enabled = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          entries: [
            { id: uIPlacementID(NAV_CONVERSATION_ROW_DIRECTION_BADGE), visibility: "pinned" },
            { id: uIPlacementID(NAV_CONVERSATION_ROW_MACHINE), visibility: "pinned" },
          ],
        },
      ],
      { includePhase8: true },
    );
    expect(projectSidebarConversations(enabled, "regular", 5).rowDisplay.directionBadge).toBe(true);
    expect(projectSidebarConversations(enabled, "compact", 5).rowDisplay.directionBadge).toBe(false);
    expect(projectSidebarConversations(enabled, "regular", 5).rowDisplay.machineBadge).toBe(true);
    expect(projectSidebarConversations(enabled, "compact", 5).rowDisplay.machineBadge).toBe(false);
  });

  it("defaults showCreateDirection to false on legacy, unadopted, and fresh installs, and enables per scope when pinned", () => {
    expect(projectSidebarConversations(undefined, "regular", 5).showCreateDirection).toBe(false);
    expect(projectSidebarConversations(undefined, "compact", 5).showCreateDirection).toBe(false);
    expect(projectSidebarConversations(makeSnapshot([], { includePhase7: true }), "regular", 5).showCreateDirection).toBe(false);
    expect(projectSidebarConversations(makeSnapshot([], { includePhase8: true }), "regular", 5).showCreateDirection).toBe(false);
    expect(projectSidebarConversations(makeSnapshot([], { includePhase8: true }), "compact", 5).showCreateDirection).toBe(false);

    const enabledRegular = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          entries: [{ id: uIPlacementID(NAV_CONVERSATION_CREATE_DIRECTION), visibility: "pinned" }],
        },
      ],
      { includePhase8: true },
    );
    expect(projectSidebarConversations(enabledRegular, "regular", 5).showCreateDirection).toBe(true);
    expect(projectSidebarConversations(enabledRegular, "compact", 5).showCreateDirection).toBe(false);
  });

  it("keeps unadopted New chat and Display options when editing only style, limit, origin icon, or partial entries, while honoring explicit hide", () => {
    const base = makeSnapshot();

    // 1. Style-only edit (three-column / compact) with no entries in bucket.
    for (const variant of ["three-column", "compact"] as const) {
      const styleOnly: PublicPlacements = {
        ...base,
        effective: [{
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          variant: uIPlacementVariantID(variant),
        }],
      };
      const projected = projectSidebarConversations(styleOnly, "regular", 5);
      expect(projected.variant).toBe(variant);
      expect(projected.actions).toEqual([NAV_CONVERSATION_DISPLAY, NAV_CONVERSATION_CREATE]);
      expect(projected.showDisplay).toBe(true);
      expect(projected.showCreate).toBe(true);
    }

    // 2. Limit-only edit with no entries in bucket.
    const limitOnly: PublicPlacements = {
      ...base,
      effective: [{
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        limit: 3,
      }],
    };
    const projectedLimit = projectSidebarConversations(limitOnly, "regular", 5);
    expect(projectedLimit.recentLimit).toBe(3);
    expect(projectedLimit.actions).toEqual([NAV_CONVERSATION_DISPLAY, NAV_CONVERSATION_CREATE]);
    expect(projectedLimit.showDisplay).toBe(true);
    expect(projectedLimit.showCreate).toBe(true);

    // 3. Hiding only the origin icon in a partial bucket.
    const originOnly: PublicPlacements = {
      ...base,
      effective: [{
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        entries: [webEntry(NAV_CONVERSATION_ROW_ORIGIN, "hidden")],
      }],
    };
    const projectedOrigin = projectSidebarConversations(originOnly, "regular", 5);
    expect(projectedOrigin.rowDisplay.originMark).toBe(false);
    expect(projectedOrigin.actions).toEqual([NAV_CONVERSATION_DISPLAY, NAV_CONVERSATION_CREATE]);
    expect(projectedOrigin.showDisplay).toBe(true);
    expect(projectedOrigin.showCreate).toBe(true);

    // 4. Partial entries + limit 3 (mirrors compact_focus / #36814 scenario).
    const partialWithLimit: PublicPlacements = {
      ...base,
      effective: [{
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        limit: 3,
        entries: [
          webEntry(NAV_CONVERSATION_STATUS_COUNTS, "hidden"),
          webEntry(NAV_CONVERSATION_HOVER_CARD, "hidden"),
          webEntry(NAV_CONVERSATION_VIEW_ALL, "hidden"),
        ],
      }],
    };
    const projectedPartial = projectSidebarConversations(partialWithLimit, "regular", 5);
    expect(projectedPartial.actions).toEqual([NAV_CONVERSATION_DISPLAY, NAV_CONVERSATION_CREATE]);
    expect(projectedPartial.showDisplay).toBe(true);
    expect(projectedPartial.showCreate).toBe(true);
    expect(projectedPartial.showStatusCounts).toBe(false);
    expect(projectedPartial.showHoverCard).toBe(false);
    expect(projectedPartial.showViewAll).toBe(false);
    expect(projectedPartial.recentLimit).toBe(3);

    // 5. Explicit hidden choice still removes the hidden action while keeping the sibling visible.
    const hideCreate: PublicPlacements = {
      ...base,
      effective: [{
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        entries: [webEntry(NAV_CONVERSATION_CREATE, "hidden")],
      }],
    };
    const projectedHideCreate = projectSidebarConversations(hideCreate, "regular", 5);
    expect(projectedHideCreate.actions).toEqual([NAV_CONVERSATION_DISPLAY]);
    expect(projectedHideCreate.showDisplay).toBe(true);
    expect(projectedHideCreate.showCreate).toBe(false);

    const hideDisplay: PublicPlacements = {
      ...base,
      effective: [{
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        entries: [webEntry(NAV_CONVERSATION_DISPLAY, "hidden")],
      }],
    };
    const projectedHideDisplay = projectSidebarConversations(hideDisplay, "regular", 5);
    expect(projectedHideDisplay.actions).toEqual([NAV_CONVERSATION_CREATE]);
    expect(projectedHideDisplay.showDisplay).toBe(false);
    expect(projectedHideDisplay.showCreate).toBe(true);
  });

  it("prefers server-computed resolved regions across sidebar header, conversations, agents, and footer", () => {
    const withResolved: PublicPlacements = {
      ...makeSnapshot(),
      resolved: [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_HEADER_REGION),
          count_rule: "overflow",
          limit: 2,
          entries: [
            { id: uIPlacementID(NAV_OPEN_SPLIT), visibility: "pinned", variant: uIPlacementEntryVariantID("icon-label"), source: "override" },
            { id: uIPlacementID(NAV_SEARCH_CHATS), visibility: "pinned", source: "released" },
            { id: uIPlacementID(NAV_THEME), visibility: "hidden", source: "override" },
            { id: uIPlacementID(NAV_FULLSCREEN), visibility: "pinned", source: "override" },
          ],
        },
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          count_rule: "content",
          limit: 3,
          variant: uIPlacementVariantID("three-column"),
          entries: [
            { id: uIPlacementID(NAV_CONVERSATION_CREATE), visibility: "pinned", source: "override" },
            { id: uIPlacementID(NAV_CONVERSATION_DISPLAY), visibility: "pinned", source: "released" },
            { id: uIPlacementID(NAV_CONVERSATION_ROW_ORIGIN), visibility: "hidden", source: "override" },
          ],
        },
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_AGENTS_REGION),
          count_rule: "none",
          entries: [
            { id: uIPlacementID(NAV_SIDEBAR_HISTORY), visibility: "hidden", source: "override" },
          ],
        },
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_FOOTER_REGION),
          count_rule: "none",
          entries: [
            { id: uIPlacementID(NAV_SIDEBAR_USAGE), visibility: "pinned", variant: uIPlacementEntryVariantID("compact"), source: "override" },
          ],
        },
      ],
    };

    const header = projectSidebarHeader(withResolved, "regular");
    expect(header.barOrder).toEqual([NAV_OPEN_SPLIT, NAV_SEARCH_CHATS]);
    expect(header.variants[NAV_OPEN_SPLIT]).toBe("icon-label");
    expect(header.showThemeInMenu).toBe(false);
    expect(header.fullscreenPinned).toBe(true);

    const conv = projectSidebarConversations(withResolved, "regular", 5);
    expect(conv.actions).toEqual([NAV_CONVERSATION_CREATE, NAV_CONVERSATION_DISPLAY]);
    expect(conv.recentLimit).toBe(3);
    expect(conv.variant).toBe("three-column");
    expect(conv.rowDisplay.originMark).toBe(false);

    const agents = projectSidebarAgents(withResolved, "regular");
    expect(agents.showHistory).toBe(false);
    expect(agents.showTerminal).toBe(true);

    const footer = projectSidebarFooter(withResolved, "regular");
    expect(footer.showSpaces).toBe(true);
    expect(footer.showUsage).toBe(true);
    expect(footer.usageVariant).toBe("compact");
  });
});

describe("Sidebar and AssistantSwitcherMenu runtime placement wiring", () => {
  let host: HTMLDivElement;
  let root: Root;

  const chats = Array.from({ length: 8 }, (_, idx) => ({
    machine_id: "m1",
    session_id: `chat-${idx + 1}`,
    title: `Chat ${idx + 1}`,
    cwd: "/work",
    status: "idle" as const,
    state: "idle" as const,
    assistant: true,
    updated_at: new Date(Date.UTC(2026, 11, 10, 12, 0, 50 - idx)).toISOString(),
  }));

  beforeEach(async () => {
    await initI18n("en");
    placementsState.value = undefined;
    placementsState.narrow = false;
    placementsState.assistant = {
      machine_id: "m1",
      main: "main-chat",
      conversations: [
        { machine_id: "m1", session_id: "main-chat", title: "Persona", cwd: "/work", status: "idle", state: "idle", assistant: true },
        ...chats,
      ],
    };
    setRecentCount(5);
    vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    document.body.innerHTML = "";
    placementsState.value = undefined;
    placementsState.narrow = false;
    placementsState.features = [];
    placementsState.readOnly = false;
    placementsState.patch.mockReset();
    placementsState.pins = undefined;
    placementsState.sessions = undefined;
    clearGroupPreview();
    resetDirectionNames();
    resetDirectionTree();
    resetSidebarRowDisplay();
    setShellEntry(false);
    setRecentCount(5);
    Reflect.deleteProperty(document, "fullscreenEnabled");
    Reflect.deleteProperty(document, "exitFullscreen");
    Reflect.deleteProperty(document.documentElement, "requestFullscreen");
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    await initI18n("zh-Hans");
  });

  it("keeps the sidebar and All Chats direction badge in sync across Hub upgrades and local fallback", () => {
    const chat = { ...chats[0]!, origin: "task", execution_machine_id: "m2" };
    placementsState.assistant = { machine_id: "m1", leaders: [chat.session_id], conversation_pins_orthogonal: true };
    const draw = (snapshot?: PublicPlacements) => {
      placementsState.value = snapshot;
      act(() => root.render(
        <SidebarConversationsPlacementContext.Provider value={projectSidebarConversations(snapshot, "regular")}>
          <SessionRow s={chat} k="j:chat-1" reg={() => () => {}} hover={() => {}} active={false}
            to={{ name: "persona", sid: chat.session_id }} go={() => () => {}} showState={false} isDirection onMenu={() => {}} />
          <AllChatsPopover open onClose={() => {}} anchor={host} chats={[chat]} activeKey=""
            routeOf={() => ({ name: "persona", sid: chat.session_id })} />
        </SidebarConversationsPlacementContext.Provider>,
      ));
    };
    const option = () => document.querySelector<HTMLElement>('[data-all-chats] [role="option"]')!;
    const checkHostBadge = (visible: boolean) => {
      const marks = host.querySelectorAll("[data-direction-indicator]");
      expect(marks).toHaveLength(visible ? 1 : 0);
      if (visible) expect(marks[0]).toHaveProperty("dataset.uiPlacement", NAV_CONVERSATION_ROW_DIRECTION_BADGE);
      // AllChatsPopover no longer renders inline direction badges (#44826).
      expect(option().querySelectorAll("[data-direction-indicator]")).toHaveLength(0);
    };

    draw();
    checkHostBadge(false);
    act(() => setSidebarRowDisplayOption("directionBadge", true));
    checkHostBadge(true);
    // A writable Hub supersedes the local choice.
    draw(makeSnapshot([], { includePhase7: true }));
    checkHostBadge(false);
    draw(makeSnapshot([], { includePhase8: true }));
    checkHostBadge(false);
    act(() => resetSidebarRowDisplay());
    draw(makeSnapshot([{
      scope: uIPlacementScope("web:regular"), region_id: defaultConvBucket.region_id,
      entries: [
        { id: uIPlacementID(NAV_CONVERSATION_ROW_DIRECTION_BADGE), visibility: "hidden" },
        { id: uIPlacementID(NAV_CONVERSATION_ROW_MACHINE), visibility: "hidden" },
        { id: uIPlacementID(NAV_CONVERSATION_ROW_ORIGIN), visibility: "hidden" },
      ],
    }], { includePhase8: true }));
    checkHostBadge(false);
    draw(makeSnapshot([{
      scope: uIPlacementScope("web:regular"), region_id: defaultConvBucket.region_id,
      entries: [
        { id: uIPlacementID(NAV_CONVERSATION_ROW_DIRECTION_BADGE), visibility: "pinned" },
        { id: uIPlacementID(NAV_CONVERSATION_ROW_MACHINE), visibility: "hidden" },
        { id: uIPlacementID(NAV_CONVERSATION_ROW_ORIGIN), visibility: "hidden" },
      ],
    }], { includePhase8: true }));
    checkHostBadge(true);
    // All Chats draws the sidebar's own row (#38161): the marks hidden on conversation rows are hidden there too
    expect(host.querySelector("[data-execution-machine], [data-origin-mark]")).toBeNull();
    expect(option().querySelector("[data-execution-machine], [data-origin-mark]")).toBeNull();
  });

  it("places the conversation direction indicator inline after the title and origin mark (#40373)", () => {
    act(() => { setSidebarRowDisplayOption("directionBadge", true); setSidebarRowDisplayOption("originMark", true); });
    const drawRow = (s: Session, extra?: Partial<ComponentProps<typeof SessionRow>>) => {
      act(() => {
        root.render(
          <SidebarConversationsPlacementContext.Provider value={projectSidebarConversations(undefined, "regular")}>
            <SessionRow
              s={s}
              k={`j:${s.session_id}`}
              reg={() => () => {}}
              hover={() => {}}
              active={false}
              to={{ name: "persona", sid: s.session_id }}
              go={() => () => {}}
              showState={false}
              isDirection
              onMenu={() => {}}
              {...extra}
            />
          </SidebarConversationsPlacementContext.Provider>,
        );
      });
      return host.querySelector<HTMLAnchorElement>("a")!;
    };

    // Direction-only row: the title stays compact at wide widths and grows only below the 264px give-way, and the
    // indicator is the last inline mark (owns mr-auto) without the hover-R0 fade class.
    const dirOnly = drawRow({ ...chats[0]!, session_id: "dir-only", title: "Direction Only Chat" });
    const dirOnlyTitle = [...dirOnly.querySelectorAll("span")].find((el) => el.textContent === "Direction Only Chat")!;
    const dirOnlyBadge = dirOnly.querySelector<HTMLElement>("[data-direction-indicator]")!;
    expect(dirOnlyTitle).not.toBeNull();
    expect(dirOnlyTitle.className).toContain("min-w-0");
    expect(dirOnlyTitle.className).toContain("@max-[264px]:flex-1");
    expect(dirOnlyBadge.className).toContain("-ml-1");
    expect(dirOnlyBadge.className).toContain("mr-auto");
    expect(dirOnlyBadge.className).toContain("@max-[264px]:hidden");
    expect(dirOnlyBadge.className).not.toContain("group-hover/row:opacity-0");
    expect(dirOnlyTitle.nextElementSibling).toBe(dirOnlyBadge);
    const dirOnlyTime = dirOnly.querySelector(`[data-ui-placement="${NAV_CONVERSATION_ROW_TIMESTAMP}"]`);
    expect(dirOnlyTime).not.toBeNull();
    expect(dirOnlyBadge.compareDocumentPosition(dirOnlyTime!) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);

    // Origin + direction: only the direction mark keeps mr-auto; the origin mark hugs the title and the indicator
    // follows it, both ahead of the trailing timestamp.
    const withOrigin = drawRow({ ...chats[1]!, session_id: "dir-origin", title: "Direction Origin Chat", origin: "task" });
    const originMark = withOrigin.querySelector<HTMLElement>("[data-origin-mark]")!;
    const originBadge = withOrigin.querySelector<HTMLElement>("[data-direction-indicator]")!;
    expect(originMark).not.toBeNull();
    expect(originMark.className).toContain("-ml-1");
    expect(originMark.className).not.toContain("mr-auto");
    expect(originMark.nextElementSibling).toBe(originBadge);
    expect(originBadge.className).toContain("mr-auto");
    const originTime = withOrigin.querySelector(`[data-ui-placement="${NAV_CONVERSATION_ROW_TIMESTAMP}"]`);
    expect(originTime).not.toBeNull();
    expect(originBadge.compareDocumentPosition(originTime!) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);

    // With a subtask badge the inline marks still precede it in the right trailing column.
    const withSubtask = drawRow({ ...chats[2]!, session_id: "dir-subtask", title: "Direction Subtask Chat" }, {
      subtask: { phase: "running", needsYou: 0, running: 2, starting: 0, activeCount: 2, userCheck: 0, items: [] },
    });
    const subtaskBadge = withSubtask.querySelector("[data-subtask-badge]");
    const subtaskDirBadge = withSubtask.querySelector("[data-direction-indicator]");
    expect(subtaskBadge).not.toBeNull();
    expect(subtaskDirBadge).not.toBeNull();
    expect(subtaskDirBadge!.compareDocumentPosition(subtaskBadge!) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
  });

  it("can reset row metadata on a hub that predates the direction badge", async () => {
    const snapshot = makeSnapshot([{
      scope: uIPlacementScope("web:regular"), region_id: defaultConvBucket.region_id,
      entries: [{ id: uIPlacementID(NAV_CONVERSATION_ROW_TIMESTAMP), visibility: "hidden" }],
    }], { includePhase8: true });
    for (const sheet of [snapshot.layout.baseline, snapshot.recommendation.baseline]) {
      const bucket = sheet.find((b) => b.region_id === SIDEBAR_CONVERSATIONS_REGION)!;
      bucket.entries = bucket.entries!.filter((entry) => entry.id !== NAV_CONVERSATION_ROW_DIRECTION_BADGE);
    }
    placementsState.value = snapshot;
    placementsState.patch.mockResolvedValueOnce({ status: "saved", revision: "rev-2" });
    await act(async () => root.render(<SidebarRowDisplayMenu anchor={host} onClose={() => {}} />));
    expect(document.body.textContent).not.toContain(t("sidebar-display.direction_badge"));
    const reset = [...document.body.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
      .find((button) => button.textContent?.includes(t("sidebar-display.reset")))!;
    await act(async () => reset.click());
    expect(placementsState.patch.mock.lastCall![0].operations).toEqual([
      { op: "set_visibility", target: { region_id: SIDEBAR_CONVERSATIONS_REGION, id: NAV_CONVERSATION_ROW_TODO_TAG }, visibility: "pinned" },
      { op: "set_visibility", target: { region_id: SIDEBAR_CONVERSATIONS_REGION, id: NAV_CONVERSATION_ROW_MACHINE }, visibility: "hidden" },
      { op: "set_visibility", target: { region_id: SIDEBAR_CONVERSATIONS_REGION, id: NAV_CONVERSATION_ROW_ORIGIN }, visibility: "hidden" },
      { op: "set_visibility", target: { region_id: SIDEBAR_CONVERSATIONS_REGION, id: NAV_CONVERSATION_ROW_TIMESTAMP }, visibility: "pinned" },
      { op: "set_visibility", target: { region_id: SIDEBAR_CONVERSATIONS_REGION, id: NAV_CONVERSATION_ROW_SECONDARY_HINTS }, visibility: "pinned" },
    ]);
  });

  it("adopts a newly offered row tag with its first edit, without clearing local preferences on conflict", async () => {
    placementsState.value = makeSnapshot();
    placementsState.narrow = true;
    placementsState.patch.mockResolvedValueOnce({ status: "conflict", reason: "revision_conflict" })
      .mockResolvedValueOnce({ status: "saved", revision: "rev-2" });
    localStorage.setItem("persona.sidebar-row-display", '{"todoTag":false}');
    await act(async () => root.render(<SidebarRowDisplayMenu anchor={host} onClose={() => {}} />));
    const tag = document.body.querySelector<HTMLButtonElement>('[role="menuitemcheckbox"]')!;
    expect(tag.getAttribute("aria-checked")).toBe("true");
    await act(async () => tag.click());
    const target = { region_id: SIDEBAR_CONVERSATIONS_REGION, id: NAV_CONVERSATION_ROW_TODO_TAG };
    expect(placementsState.patch).toHaveBeenCalledWith({
      base: placementsState.value, formFactor: "compact", operations: [
        { op: "adopt_recommendation", revision: "rev-1", recommendation_digest: "digest-1", confirmed: [{ target, leaf: "binding" }] },
        { op: "set_visibility", target, visibility: "hidden" },
      ],
    });
    expect(localStorage.getItem("persona.sidebar-row-display")).toBe('{"todoTag":false}');
    await act(async () => tag.click());
    expect(localStorage.getItem("persona.sidebar-row-display")).toBeNull();
  });

  it("turns on reactions across both web scopes with one appearance edit and hides the switch on older hubs", async () => {
    const saved = makeSnapshot();
    const render = () => act(() => root.render(<MessageReactionsRow />));
    const toggle = () => host.querySelector<HTMLButtonElement>('[role="switch"]');
    placementsState.value = saved;
    render();
    expect(toggle()).toBeNull();
    const region_id = uIPlacementRegionID("core/message.footer");
    const id = uIPlacementID("core/message.react");
    const footer = { scope: uIPlacementScope("global"), region_id, entries: [webEntry(id, "hidden")] };
    saved.layout.baseline.push(footer);
    saved.recommendation.baseline.push(footer);
    placementsState.patch.mockResolvedValue({ status: "saved", revision: "rev-2" });
    render();
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
    await act(async () => toggle()!.click());
    expect(placementsState.patch.mock.lastCall![0].operations).toEqual(["web:compact", "web:regular"].map(scope => ({
      op: "set_visibility", target: { id, scope, region_id }, visibility: "more",
    })));
    placementsState.readOnly = true;
    render();
    expect(toggle()).toBeNull();
  });

  it("reads compact Studio settings, saves only their leaves, and falls back to local values on a read-only connection", async () => {
    const scope = uIPlacementScope("web:compact");
    const snapshot = makeSnapshot([
      { scope, region_id: defaultConvBucket.region_id, limit: 0 },
      { scope, region_id: defaultFooterBucket.region_id, entries: [{ id: uIPlacementID(NAV_SIDEBAR_USAGE), visibility: "hidden" }] },
    ], { includePhase8: true });
    const chrome = { scope, region_id: uIPlacementRegionID(CONVERSATION_CHROME_REGION), entries: [webEntry(CONVERSATION_TOPICS_BAR, "pinned")] };
    snapshot.layout.baseline.push(chrome);
    snapshot.recommendation.baseline.push(chrome);
    placementsState.value = snapshot;
    placementsState.narrow = true;
    placementsState.patch.mockResolvedValue({ status: "saved", revision: "rev-2" });
    setRecentCount(15);
    localStorage.setItem("persona.sidebar-usage", "0");
    localStorage.setItem("persona.sidebar-usage-alert", "55");
    localStorage.setItem("persona.conversation-topics-bar", "false");
    const render = () => act(() => root.render(<><RecentChatsRow /><ConversationTopicsBarRow /><SidebarUsageRow /></>));
    const option = (label: string) => [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((button) => button.textContent === label)!;
    const topics = () => host.querySelector<HTMLButtonElement>('[role="switch"]')!;
    render();
    expect(option(t("sidebar-display.unlimited")).getAttribute("aria-checked")).toBe("true");
    expect(topics().getAttribute("aria-checked")).toBe("true");
    expect(option(t("ui-look.sidebar_usage_off")).getAttribute("aria-checked")).toBe("true");
    await act(async () => option("10").click());
    await act(async () => topics().click());
    await act(async () => option(t("ui-look.sidebar_usage_always")).click());
    expect(placementsState.patch.mock.calls.map(([request]) => [request.formFactor, request.operations])).toEqual([
      ["compact", [{ op: "set_limit", target: { region_id: SIDEBAR_CONVERSATIONS_REGION }, limit: 10 }]],
      ["compact", [{ op: "set_visibility", target: { region_id: CONVERSATION_CHROME_REGION, id: CONVERSATION_TOPICS_BAR }, visibility: "hidden" }]],
      ["compact", [{ op: "set_visibility", target: { region_id: SIDEBAR_FOOTER_REGION, id: NAV_SIDEBAR_USAGE }, visibility: "pinned" }]],
    ]);
    expect(localStorage.getItem("persona.sidebar-recent")).toBeNull();
    expect(localStorage.getItem("persona.conversation-topics-bar")).toBeNull();
    expect(localStorage.getItem("persona.sidebar-usage")).toBe("always");
    expect(localStorage.getItem("persona.sidebar-usage-alert")).toBe("55");
    placementsState.narrow = false;
    render();
    expect(option(t("ui-look.sidebar_usage_always")).getAttribute("aria-checked")).toBe("true");
    await act(async () => option(t("ui-look.sidebar_usage_off")).click());
    expect(placementsState.patch.mock.lastCall![0]).toMatchObject({ formFactor: "regular", operations: [{ visibility: "hidden" }] });
    expect(localStorage.getItem("persona.sidebar-usage")).toBe("always");
    placementsState.readOnly = true;
    placementsState.narrow = true;
    render();
    expect(topics().getAttribute("aria-checked")).toBe("false");
    await act(async () => option("25").click());
    await act(async () => topics().click());
    await act(async () => option(t("ui-look.sidebar_usage_off")).click());
    expect(placementsState.patch).toHaveBeenCalledTimes(4);
    expect(localStorage.getItem("persona.sidebar-recent")).toBe("25");
    expect(localStorage.getItem("persona.conversation-topics-bar")).toBe("true");
    expect(localStorage.getItem("persona.sidebar-usage")).toBe("0");
    localStorage.clear();
  });

  it("reorders, hides, and pins header controls while keeping AssistantSwitcher host-protected", () => {
    const enterFullscreen = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(document, "fullscreenEnabled", { configurable: true, value: true });
    Object.defineProperty(document, "exitFullscreen", { configurable: true, value: vi.fn().mockResolvedValue(undefined) });
    Object.defineProperty(document.documentElement, "requestFullscreen", { configurable: true, value: enterFullscreen });

    placementsState.value = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_HEADER_REGION),
        order: [uIPlacementID(NAV_OPEN_SPLIT), uIPlacementID(NAV_FULLSCREEN)],
        entries: [
          { id: uIPlacementID("core/navigation.switch-assistant"), visibility: "hidden" },
          { id: uIPlacementID(NAV_SEARCH_CHATS), visibility: "hidden" },
          { id: uIPlacementID(NAV_FULLSCREEN), visibility: "pinned" },
        ],
      },
    ]);

    act(() => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });

    // AssistantSwitcher remains host-protected and visible even if layout tries to hide it.
    expect(host.querySelector('[data-ui-placement="core/navigation.switch-assistant"][data-ui-protected="true"]')).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SEARCH_CHATS}"]`)).toBeNull();
    const headerControls = [
      ...host.querySelectorAll<HTMLElement>(`[data-ui-placement="${NAV_OPEN_SPLIT}"], [data-ui-placement="${NAV_FULLSCREEN}"]`),
    ].map((el) => el.dataset.uiPlacement);
    expect(headerControls).toEqual([NAV_OPEN_SPLIT, NAV_FULLSCREEN]);

    const fsBtn = host.querySelector<HTMLButtonElement>("[data-sidebar-fullscreen-btn]")!;
    act(() => fsBtn.click());
    expect(enterFullscreen).toHaveBeenCalledOnce();
  });

  it("honors sidebar-conversations action visibility, order, and Recent list Limit (5 default -> 3 -> 0 unlimited)", () => {
    placementsState.value = makeSnapshot();
    act(() => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    // Default Limit 5 shows 5 recent chats (chat-1..chat-5).
    expect(host.textContent).toContain("Chat 5");
    expect(host.textContent).not.toContain("Chat 6");

    // Reorder conversation-create before conversation-display and lower limit to 3.
    placementsState.value = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        limit: 3,
        order: [uIPlacementID(NAV_CONVERSATION_CREATE), uIPlacementID(NAV_CONVERSATION_DISPLAY)],
      },
    ]);
    act(() => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    expect(host.textContent).toContain("Chat 3");
    expect(host.textContent).not.toContain("Chat 4");
    const convButtons = [
      ...host.querySelectorAll<HTMLElement>(`[data-ui-placement="${NAV_CONVERSATION_CREATE}"], [data-ui-placement="${NAV_CONVERSATION_DISPLAY}"]`),
    ].map((el) => el.dataset.uiPlacement);
    expect(convButtons).toEqual([NAV_CONVERSATION_CREATE, NAV_CONVERSATION_DISPLAY]);

    // Limit 0 shows all 8 recent chats; hiding conversation-display removes its button.
    placementsState.value = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        limit: 0,
        entries: [{ id: uIPlacementID(NAV_CONVERSATION_DISPLAY), visibility: "hidden" }],
      },
    ]);
    act(() => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    expect(host.textContent).toContain("Chat 8");
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_DISPLAY}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_CREATE}"]`)).not.toBeNull();
  });

  it("hides theme rows in AssistantSwitcherMenu when core/navigation.theme is hidden while keeping Settings reachable", () => {
    placementsState.value = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_HEADER_REGION),
        entries: [{ id: uIPlacementID(NAV_THEME), visibility: "hidden" }],
      },
    ]);
    act(() => {
      root.render(
        <AssistantSwitcherMenu
          mode="sidebar"
          anchor={host}
          onClose={() => {}}
          hasAssistant
          roster={null}
          current=""
          badges={{}}
          now={0}
          onSwitch={() => {}}
          onShowCode={() => {}}
          onNewAssistant={() => {}}
          otherHubs={[]}
          settingsInSidebar={false}
          onDisconnect={() => {}}
        />,
      );
    });
    const menuText = document.querySelector('[role="menu"]')?.textContent ?? "";
    expect(menuText).not.toContain(t("sidebar.theme_light"));
    expect(menuText).not.toContain(t("sidebar.theme_dark"));
    // Settings and Disconnect remain reachable.
    expect(menuText).toContain(t("sidebar.nav_settings"));
    expect(menuText).toContain(t("sidebar.disconnect"));
  });

  it("hides search and new-chat in SidebarRail when hidden by placements", () => {
    placementsState.value = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_HEADER_REGION),
        entries: [{ id: uIPlacementID(NAV_SEARCH_CHATS), visibility: "hidden" }],
      },
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        entries: [{ id: uIPlacementID(NAV_CONVERSATION_CREATE), visibility: "hidden" }],
      },
    ]);
    act(() => {
      root.render(<SidebarRail route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    expect(host.querySelector(`button[aria-label="${t("sidebar.search_sessions")}"]`)).toBeNull();
    expect(host.querySelector(`a[aria-label="${t("sidebar.new_chat")}"]`)).toBeNull();
    // Main chat stays host-protected.
    expect(host.querySelector(`a[aria-label="${t("sidebar.main_chat")}"]`)).not.toBeNull();
  });

  it("updates the archive menu and mark-all-seen row without hiding the Agents menu", async () => {
    placementsState.assistant = { sidebar_derived_nav: false };
    placementsState.features = [AGENT_ARCHIVES_FEATURE];
    placementsState.sessions = {
      m1: [{ machine_id: "m1", session_id: "agent-1", kind: "agent", title: "Worker", cwd: "/work", state: "unread", status: "idle" }],
    };
    const render = async () => {
      await act(async () => root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />));
      await act(async () => { await vi.dynamicImportSettled(); });
    };
    localStorage.setItem("persona.agentFilter", "unread");
    try {
      await render();
    } finally {
      localStorage.removeItem("persona.agentFilter");
    }
    const markSeen = () => host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_MARK_ALL_SEEN}"]`);
    expect(markSeen()).not.toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="agents-list-menu"]')!.click());
    const menu = () => document.querySelector('[role="menu"]')?.textContent;
    expect(menu()).toContain(t("agentmenus.archived_agents"));

    placementsState.value = makeSnapshot();
    placementsState.value.effective = [{
      scope: uIPlacementScope("web:regular"),
      region_id: uIPlacementRegionID(SIDEBAR_AGENTS_REGION),
      entries: [webEntry(NAV_SIDEBAR_AGENTS_ARCHIVES, "hidden"), webEntry(NAV_SIDEBAR_AGENTS_MARK_ALL_SEEN, "hidden")],
    }];
    await render();
    expect(markSeen()).toBeNull();
    expect(menu()).toContain(t("sidebar.sort_title"));
    expect(menu()).not.toContain(t("agentmenus.archived_agents"));
  });

  it("wires Phase 7-0 conversation-status-counts, conversation-view-all, conversation-hover-card, sidebar-agents, history, terminal, spaces, and usage runtime controls", async () => {
    placementsState.features = [HOME_FEATURE];
    setShellEntry(true);
    placementsState.assistant = {
      machine_id: "m1",
      main: "main-chat",
      sidebar_derived_nav: false,
      leaders: ["leader-1"],
      conversations: [
        { machine_id: "m1", session_id: "main-chat", title: "Persona", cwd: "/work", status: "idle", state: "idle", assistant: true },
        { machine_id: "m1", session_id: "leader-1", title: "Project Alpha", cwd: "/work", status: "idle", state: "idle", assistant: true },
        ...chats,
      ],
    };
    applyLeadersEvent([
      { id: "leader-1", name: "Project Alpha", counts: { working: 1, needs_you: 2, user_check: 3 }, running: true } as never,
    ]);
    placementsState.pins = {
      sessions: ["m1/agent-1"],
      spaces: [],
      directories: [],
    };
    placementsState.sessions = {
      m1: [
        { machine_id: "m1", session_id: "agent-1", title: "Worker 1", cwd: "/work", status: "needs_you", state: "needs_you", kind: "agent" },
      ],
    };

    // 1. With everything placed, the sidebar has status counts, View all chats, hover card, Agents section, pinned chip, options menu, add button, History, and Terminal visible.
    placementsState.value = makeSnapshot([shownCounts], { includePhase7: true });
    await act(async () => {
      root.render(
        <>
          <Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />
          <SidebarRowHoverHost />
        </>,
      );
    });
    await act(async () => {
      await vi.dynamicImportSettled();
      await Promise.resolve();
    });
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_STATUS_COUNTS}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_VIEW_ALL}"]`)).not.toBeNull();
    expect(host.querySelector<HTMLElement>("[data-sidebar-root]")?.dataset.sidebarHoverCard).toBeUndefined();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_SECTION}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_PINNED_CHIP}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_DISPLAY}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_ADD}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_HISTORY}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_TERMINAL}"]`)).not.toBeNull();
    // CollapseButton stays host-protected.
    expect(host.querySelector("[data-sidebar-collapse]")).not.toBeNull();

    // Folding Agents reveals the Agents header status counts (sidebar-agents-counts).
    const agentsFoldBtn = host.querySelector<HTMLButtonElement>(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_SECTION}"] button[aria-expanded]`);
    expect(agentsFoldBtn).not.toBeNull();
    act(() => agentsFoldBtn!.click());
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_COUNTS}"]`)).not.toBeNull();

    // 2. Hiding status-counts, view-all, hover-card, agents counts/pinned-chip/display/add/history/terminal updates the live Sidebar DOM.
    placementsState.value = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          entries: [
            { id: uIPlacementID(NAV_CONVERSATION_STATUS_COUNTS), visibility: "hidden" },
            { id: uIPlacementID(NAV_CONVERSATION_VIEW_ALL), visibility: "hidden" },
            { id: uIPlacementID(NAV_CONVERSATION_HOVER_CARD), visibility: "hidden" },
          ],
        },
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_AGENTS_REGION),
          entries: [
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_COUNTS), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_PINNED_CHIP), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_DISPLAY), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_AGENTS_ADD), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_HISTORY), visibility: "hidden" },
            { id: uIPlacementID(NAV_SIDEBAR_TERMINAL), visibility: "hidden" },
          ],
        },
      ],
      { includePhase7: true },
    );
    await act(async () => {
      root.render(
        <>
          <Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />
          <SidebarRowHoverHost />
        </>,
      );
      await Promise.resolve();
    });
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_STATUS_COUNTS}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_VIEW_ALL}"]`)).toBeNull();
    expect(host.querySelector<HTMLElement>("[data-sidebar-root]")?.dataset.sidebarHoverCard).toBe("off");
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_SECTION}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_COUNTS}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_DISPLAY}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_ADD}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_HISTORY}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_TERMINAL}"]`)).toBeNull();
    // Unfold Agents and verify pinned chip stays hidden too.
    act(() => host.querySelector<HTMLButtonElement>(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_SECTION}"] button[aria-expanded]`)?.click());
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_PINNED_CHIP}"]`)).toBeNull();

    // 3. Hiding sidebar-agents-section removes AgentsBlock while keeping independent History & Terminal visible when pinned.
    placementsState.value = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_AGENTS_REGION),
          entries: [{ id: uIPlacementID(NAV_SIDEBAR_AGENTS_SECTION), visibility: "hidden" }],
        },
      ],
      { includePhase7: true },
    );
    act(() => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_AGENTS_SECTION}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_HISTORY}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_TERMINAL}"]`)).not.toBeNull();
    // Main chat, AssistantSwitcher, and CollapseButton stay host-protected.
    expect(host.querySelector('[data-ui-placement="core/navigation.switch-assistant"][data-ui-protected="true"]')).not.toBeNull();
    expect(host.querySelector("[data-main-chat-row]")).not.toBeNull();
    expect(host.querySelector("[data-sidebar-collapse]")).not.toBeNull();

    // 4. Hiding sidebar-agents-add removes the new-agent button in SidebarRail.
    placementsState.value = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_AGENTS_REGION),
          entries: [{ id: uIPlacementID(NAV_SIDEBAR_AGENTS_ADD), visibility: "hidden" }],
        },
      ],
      { includePhase7: true },
    );
    act(() => {
      root.render(<SidebarRail route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    expect(host.querySelector(`button[aria-label="${t("sidebar.new_agent")}"]`)).toBeNull();

    // 5. UsageBars carries core/navigation.sidebar-usage placement marker.
    act(() => {
      root.render(
        <UsageBars
          accounts={[
            {
              id: "acc-1",
              provider: "codex",
              name: "Codex",
              source: "api",
              windows: [{ label: "7d", remaining_percent: 50, used_percent: 50, resets_at: new Date(Date.now() + 86_400_000).toISOString() }],
            } as never,
          ]}
        />,
      );
    });
    expect(host.querySelector(`[data-ui-placement="${NAV_SIDEBAR_USAGE}"]`)).not.toBeNull();
  });

  it("keeps Persona chat ordering out of code-projects mode when the Agents section is hidden (#44888)", async () => {
    localStorage.setItem(CODE_PROJECTS_LABS_KEY, "1");
    localStorage.setItem(CODE_PROJECTS_VIEW_KEY, "1");
    placementsState.sessions = {
      m1: [{ machine_id: "m1", session_id: "agent-1", title: "Worker 1", cwd: "/work", status: "idle", state: "idle" }],
    };
    placementsState.assistant = {
      machine_id: "m1",
      main: "main-chat",
      sidebar_derived_nav: false,
      conversations: [
        { machine_id: "m1", session_id: "main-chat", title: "Persona", cwd: "/work", status: "idle", state: "idle", assistant: true },
        ...chats,
      ],
    };

    const orderSpy = vi.spyOn(personaOrder, "personaChatOrder");
    const renderSidebar = async () => {
      await act(async () => {
        root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
        await vi.dynamicImportSettled();
        await Promise.resolve();
      });
    };

    try {
      // Agents section hidden by Interface Layout: labs + the active code-projects lens must not reach chat ordering.
      placementsState.value = makeSnapshot([
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_AGENTS_REGION),
          entries: [{ id: uIPlacementID(NAV_SIDEBAR_AGENTS_SECTION), visibility: "hidden" }],
        },
      ], { includePhase8: true });
      await renderSidebar();

      expect(orderSpy.mock.calls.length).toBeGreaterThan(0);
      expect(orderSpy.mock.calls.map(([input]) => input.codeProjects).every((value) => value === false)).toBe(true);
      const recentSection = host.querySelector<HTMLElement>(`[data-ui-placement="${NAV_CONVERSATION_RECENT_SECTION}"]`);
      expect(recentSection).not.toBeNull();
      const recentHrefs = [...(recentSection?.querySelectorAll<HTMLAnchorElement>('a[href^="/persona/"]') ?? [])]
        .map((a) => a.getAttribute("href"));
      expect(recentHrefs).toEqual(Array.from({ length: 5 }, (_, idx) => `/persona/chat-${idx + 1}`));
      expect(host.querySelector("[data-code-project-chats]")).toBeNull();

      // Control: with the same preferences and the section visible, code-projects ordering does activate.
      orderSpy.mockClear();
      placementsState.value = makeSnapshot([], { includePhase8: true });
      await renderSidebar();
      expect(orderSpy.mock.calls.some(([input]) => input.codeProjects === true)).toBe(true);
    } finally {
      orderSpy.mockRestore();
      localStorage.removeItem(CODE_PROJECTS_LABS_KEY);
      localStorage.removeItem(CODE_PROJECTS_VIEW_KEY);
    }
  });

  it("wires Phase 8-1 conversation sections, direction to-dos/details, row todo tag, and synced row metadata with SidebarRowDisplayMenu compatibility", async () => {
    localStorage.clear();
    resetSidebarRowDisplay();
    placementsState.assistant = {
      machine_id: "m1",
      main: "main-chat",
      sidebar_derived_nav: false,
      leaders: ["leader-1"],
      conversation_groups: [{ tag: "Launch", color: "blue" }],
      conversations: [
        { machine_id: "m1", session_id: "main-chat", title: "Persona", cwd: "/work", status: "idle", state: "idle", assistant: true },
        { machine_id: "m1", execution_machine_id: "m2", session_id: "leader-1", title: "Project Alpha", cwd: "/work", status: "idle", state: "idle", assistant: true, origin: "spawned" },
        { machine_id: "m1", session_id: "tagged-1", title: "Tagged Chat", cwd: "/work", status: "idle", state: "idle", assistant: true, tags: ["Launch"], updated_at: "2026-12-10T12:00:55Z" },
        { machine_id: "m1", session_id: "waiting-1", title: "Waiting Chat", cwd: "/work", status: "needs_you", state: "needs_you", assistant: true, pending_interactions: 1, updated_at: "2026-12-10T12:00:54Z" },
        { machine_id: "m1", execution_machine_id: "m2", session_id: "recent-1", title: "Recent Chat", cwd: "/work", status: "idle", state: "idle", assistant: true, origin: "spawned", updated_at: "2026-12-10T12:00:53Z" },
      ],
    };
    applyLeadersEvent([
      { id: "leader-1", name: "Project Alpha", counts: { working: 1, needs_you: 1 }, running: true } as never,
    ]);

    // 1. Default unadopted renders Pinned, Tag Groups, Waiting, and Recent sections plus row metadata.
    placementsState.value = makeSnapshot([], { includePhase8: true });
    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
      await vi.dynamicImportSettled();
      await Promise.resolve();
    });
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_PINNED_SECTION}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_TAG_GROUPS}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_WAITING_SECTION}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_RECENT_SECTION}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_ROW_MACHINE}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_ROW_ORIGIN}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_ROW_TIMESTAMP}"]`)).not.toBeNull();

    // 2. Reordering Recent before Pinned, hiding Waiting & Tag Groups & row machine/origin/timestamp, and keeping View all chats visible when Recent is hidden.
    placementsState.value = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          order: [
            uIPlacementID(NAV_CONVERSATION_RECENT_SECTION),
            uIPlacementID(NAV_CONVERSATION_PINNED_SECTION),
            uIPlacementID(NAV_CONVERSATION_TAG_GROUPS),
            uIPlacementID(NAV_CONVERSATION_WAITING_SECTION),
          ],
          entries: [
            { id: uIPlacementID(NAV_CONVERSATION_TAG_GROUPS), visibility: "hidden" },
            { id: uIPlacementID(NAV_CONVERSATION_WAITING_SECTION), visibility: "hidden" },
            { id: uIPlacementID(NAV_CONVERSATION_ROW_MACHINE), visibility: "hidden" },
            { id: uIPlacementID(NAV_CONVERSATION_ROW_ORIGIN), visibility: "hidden" },
            // Differs from the defaults, so there is something to reset.
            { id: uIPlacementID(NAV_CONVERSATION_ROW_SECONDARY_HINTS), visibility: "hidden" },
          ],
        },
      ],
      { includePhase8: true },
    );
    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
      await Promise.resolve();
    });
    const sectionIds = [
      ...host.querySelectorAll<HTMLElement>(
        `[data-ui-placement="${NAV_CONVERSATION_RECENT_SECTION}"], [data-ui-placement="${NAV_CONVERSATION_PINNED_SECTION}"]`,
      ),
    ].map((el) => el.dataset.uiPlacement);
    expect(sectionIds).toEqual([NAV_CONVERSATION_RECENT_SECTION, NAV_CONVERSATION_PINNED_SECTION]);
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_TAG_GROUPS}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_WAITING_SECTION}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_ROW_MACHINE}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_ROW_ORIGIN}"]`)).toBeNull();

    placementsState.patch.mockReset().mockResolvedValue({ status: "saved", revision: "rev-2" });
    act(() => {
      setSidebarRowDisplayOption("machineBadge", false);
      setSidebarRowDisplayOption("timestamp", false);
    });
    const displayBtn = host.querySelector<HTMLButtonElement>("[data-sidebar-row-display-btn]")!;
    act(() => displayBtn.click());
    await act(async () => {
      await vi.dynamicImportSettled();
      await Promise.resolve();
    });
    const checks = [...document.body.querySelectorAll<HTMLButtonElement>('[role="menu"] [role="menuitemcheckbox"]')];
    const machineCheck = checks.find((c) => c.textContent?.includes(t("sidebar-display.machine_badge")))!;
    const timestampCheck = checks.find((c) => c.textContent?.includes(t("sidebar-display.timestamp")))!;
    expect(machineCheck.getAttribute("aria-checked")).toBe("false");
    expect(checks).toHaveLength(6);
    const directionCheck = checks.find((c) => c.textContent?.includes(t("sidebar-display.direction_badge")))!;
    expect(directionCheck.getAttribute("aria-checked")).toBe("false");
    expect(machineCheck.disabled).toBe(false);
    expect(timestampCheck.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_ROW_TIMESTAMP}"]`)).not.toBeNull();
    await act(async () => machineCheck.click());
    expect(placementsState.patch).toHaveBeenCalledWith({
      base: placementsState.value, formFactor: "regular",
      operations: [{ op: "set_visibility", target: { region_id: SIDEBAR_CONVERSATIONS_REGION, id: NAV_CONVERSATION_ROW_MACHINE }, visibility: "pinned" }],
    });
    expect(localStorage.getItem("persona.sidebar-row-display")).toBe('{"timestamp":false}');
    const reset = [...document.body.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((button) => button.textContent?.includes(t("sidebar-display.reset")))!;
    await act(async () => reset.click());
    expect(placementsState.patch.mock.lastCall![0].operations).toEqual([
      { op: "set_visibility", target: { region_id: SIDEBAR_CONVERSATIONS_REGION, id: NAV_CONVERSATION_ROW_TODO_TAG }, visibility: "pinned" },
      { op: "set_visibility", target: { region_id: SIDEBAR_CONVERSATIONS_REGION, id: NAV_CONVERSATION_ROW_DIRECTION_BADGE }, visibility: "hidden" },
      { op: "set_visibility", target: { region_id: SIDEBAR_CONVERSATIONS_REGION, id: NAV_CONVERSATION_ROW_MACHINE }, visibility: "hidden" },
      { op: "set_visibility", target: { region_id: SIDEBAR_CONVERSATIONS_REGION, id: NAV_CONVERSATION_ROW_ORIGIN }, visibility: "hidden" },
      { op: "set_visibility", target: { region_id: SIDEBAR_CONVERSATIONS_REGION, id: NAV_CONVERSATION_ROW_TIMESTAMP }, visibility: "pinned" },
      { op: "set_visibility", target: { region_id: SIDEBAR_CONVERSATIONS_REGION, id: NAV_CONVERSATION_ROW_SECONDARY_HINTS }, visibility: "pinned" },
    ]);
    expect(localStorage.getItem("persona.sidebar-row-display")).toBeNull();

    // Hiding Recent section still keeps View all chats visible.
    placementsState.value = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          entries: [{ id: uIPlacementID(NAV_CONVERSATION_RECENT_SECTION), visibility: "hidden" }],
        },
      ],
      { includePhase8: true },
    );
    act(() => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_RECENT_SECTION}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_VIEW_ALL}"]`)).not.toBeNull();

    // 3. Direction bound to-dos, Direction details link, and row bound to-do tag badge.
    const dirTree = {
      directions: [
        {
          id: "leader-1",
          name: "Project Alpha",
          running: false,
          counts: { doing: 0, needs_you: 1, user_check: 0 },
          tasks: [{ id: "td-1", title: "Ship Phase 8-1", state: "needs_you", agents: [] }],
          sessions: [],
        },
      ],
    } as never;
    const renderDirections = () =>
      act(() => {
        root.render(
          <SidebarConversationsPlacementContext.Provider value={projectSidebarConversations(placementsState.value, "regular", 5)}>
            <SidebarDirectionsSection
              directions={[{ id: "leader-1", conversation: { machine_id: "m1", session_id: "leader-1", title: "Project Alpha", cwd: "/work", status: "idle", state: "idle", assistant: true } }]}
              nameOf={() => "Project Alpha"}
              renderRow={() => (leading) => <div>{leading}<span>Project Alpha</span></div>}
              reg={() => () => {}}
              hover={() => {}}
              go={() => () => {}}
              directionTree={dirTree}
              agentSessions={[]}
              features={["direction_sessions"]}
            />
            <SessionRow
              s={{ machine_id: "m1", session_id: "todo-row", title: "Todo Chat", cwd: "/work", status: "idle", state: "idle", assistant: true, todo: { id: "td-1", title: "Ship Phase 8-1" } }}
              k="j:todo-row"
              reg={() => () => {}}
              hover={() => {}}
              active={false}
              to={{ name: "persona", sid: "todo-row" }}
              go={() => () => {}}
              showState={false}
              showTodoTag
              isDirection
              onMenu={() => {}}
            />
          </SidebarConversationsPlacementContext.Provider>,
        );
      });

    placementsState.value = makeSnapshot([{
      scope: uIPlacementScope("web:regular"), region_id: defaultConvBucket.region_id,
      entries: [{ id: uIPlacementID(NAV_CONVERSATION_ROW_SECONDARY_HINTS), visibility: "hidden" }],
    }], { includePhase8: true });
    renderDirections();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_ROW_TODO_TAG}"]`)).not.toBeNull();
    // Inline direction badges are retired from sidebar conversation rows (#44826).
    expect(host.querySelector("[data-direction-indicator]")).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_ROW_DIRECTION_BADGE}"]`)).toBeNull();
    const disclosureBtn = host.querySelector<HTMLButtonElement>(`button[data-ui-placement="${NAV_CONVERSATION_DIRECTION_TODOS}"]`)!;
    expect(disclosureBtn).not.toBeNull();
    act(() => disclosureBtn.click());
    await act(async () => {
      await vi.dynamicImportSettled();
      await Promise.resolve();
    });
    // The bottom "Direction details" link is retired from sidebar disclosure (moved to chat header overflow menu).
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_DIRECTION_DETAILS}"]`)).toBeNull();
    expect(host.querySelector("[data-direction-view-all]")).toBeNull();

    // Hiding row todo tag removes it while keeping the direction disclosure subtree intact.
    placementsState.value = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          entries: [
            { id: uIPlacementID(NAV_CONVERSATION_DIRECTION_DETAILS), visibility: "hidden" },
            { id: uIPlacementID(NAV_CONVERSATION_ROW_TODO_TAG), visibility: "hidden" },
          ],
        },
      ],
      { includePhase8: true },
    );
    renderDirections();
    await act(async () => {
      await Promise.resolve();
    });
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_DIRECTION_TODOS}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_DIRECTION_DETAILS}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_ROW_TODO_TAG}"]`)).toBeNull();

    // Hiding direction-todos removes the disclosure button and bound-todos subtree completely.
    placementsState.value = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          entries: [{ id: uIPlacementID(NAV_CONVERSATION_DIRECTION_TODOS), visibility: "hidden" }],
        },
      ],
      { includePhase8: true },
    );
    renderDirections();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_DIRECTION_TODOS}"]`)).toBeNull();
  });

  it("folds hidden Waiting and Tag Groups into Recent and keeps Forward in the sidebar's current profile and order", async () => {
    const waitingChat = {
      machine_id: "m1",
      session_id: "waiting-needs-you",
      title: "Waiting Approval Chat",
      cwd: "/work",
      status: "needs_you",
      state: "needs_you" as const,
      assistant: true,
      unread: true,
    };
    const taggedChat = {
      machine_id: "m1",
      session_id: "tagged-chat",
      title: "Tagged Launch Chat",
      cwd: "/work",
      status: "idle",
      state: "idle" as const,
      assistant: true,
      tags: ["Launch"],
    };
    const leaderChat = {
      machine_id: "m1",
      session_id: "leader-1",
      title: "Project Alpha",
      cwd: "/work",
      status: "idle",
      state: "idle" as const,
      assistant: true,
    };
    const assistant = {
      machine_id: "m1",
      main: "main-chat",
      leaders: ["leader-1"],
      conversation_groups: [{ tag: "Launch", color: "blue" }],
      conversations: [
        { machine_id: "m1", session_id: "main-chat", title: "Persona", cwd: "/work", status: "idle", state: "idle", assistant: true },
        leaderChat,
        waitingChat,
        taggedChat,
        ...chats.slice(0, 2),
      ],
    } satisfies AssistantInfo;
    placementsState.assistant = assistant;
    previewGroupWrite(assistant, [{ tag: "Release", color: "green" }], [{ id: taggedChat.session_id, tags: ["Release"] }]);

    // Hide Waiting and Tag Groups and reorder Recent before Pinned.
    placementsState.value = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          order: [
            uIPlacementID(NAV_CONVERSATION_RECENT_SECTION),
            uIPlacementID(NAV_CONVERSATION_PINNED_SECTION),
            uIPlacementID(NAV_CONVERSATION_TAG_GROUPS),
            uIPlacementID(NAV_CONVERSATION_WAITING_SECTION),
          ],
          entries: [
            { id: uIPlacementID(NAV_CONVERSATION_WAITING_SECTION), visibility: "hidden" },
            { id: uIPlacementID(NAV_CONVERSATION_TAG_GROUPS), visibility: "hidden" },
          ],
        },
      ],
      { includePhase8: true },
    );
    const projected = projectSidebarConversations(placementsState.value, "regular", 5);

    // Pure order + Forward target groups mirror section visibility/order and preserve waiting & tagged chats in Recent.
    const order = personaOrder.personaChatOrder({
      assistant,
      conversations: assistant.conversations,
      preview: groupPreview(assistant),
      recentCount: projected.recentLimit,
      mutes: { spaces: [], sessions: [] },
      sections: projected,
    });
    expect(order.plan.waiting).toEqual([]);
    expect(order.tagGroups).toEqual([]);
    expect(order.groupList).toEqual([{ tag: "Release", color: "green" }]);
    expect(order.plan.recent.map((c) => c.session_id)).toContain("waiting-needs-you");
    expect(order.plan.recent.find((c) => c.session_id === "tagged-chat")?.tags).toEqual(["Release"]);
    expect(assistant.conversation_groups).toEqual([{ tag: "Launch", color: "blue" }]);
    expect(taggedChat.tags).toEqual(["Launch"]);

    // Forward reads a store snapshot on open, not the component hook used by Sidebar.
    const state = store.getState();
    const snapshot = vi.spyOn(store, "getState").mockReturnValue({ ...state, assistant });
    const targets = sidebarOrderNow().persona;
    expect(targets.groups.map((g) => g.id)).toEqual(["recent", "directions"]);
    expect(targets.groups[0]?.sessions.map((c) => c.session_id)).toContain("waiting-needs-you");
    expect(targets.groups[0]?.sessions.find((c) => c.session_id === "tagged-chat")?.tags).toEqual(["Release"]);

    // Live Sidebar renders the same Recent, then uses only the current profile's preview when Tag Groups is shown again.
    const renderSidebar = () => act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await renderSidebar();
    await act(async () => {
      await vi.dynamicImportSettled();
      await Promise.resolve();
    });
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_WAITING_SECTION}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_TAG_GROUPS}"]`)).toBeNull();
    const recentSection = host.querySelector<HTMLElement>(`[data-ui-placement="${NAV_CONVERSATION_RECENT_SECTION}"]`);
    expect(recentSection).not.toBeNull();
    expect(recentSection?.textContent).toContain("Waiting Approval Chat");
    expect(recentSection?.textContent).toContain("Tagged Launch Chat");

    placementsState.value = makeSnapshot([], { includePhase8: true });
    await renderSidebar();
    await act(async () => { await vi.dynamicImportSettled(); });
    const tagOfRow = () => host.querySelector('a[href="/persona/tagged-chat"]')?.closest("[data-tag-group]")?.getAttribute("data-tag-group");
    expect(tagOfRow()).toBe("Release");
    const targetGroup = () => sidebarOrderNow().persona.groups.find((g) => g.sessions.some((c) => c.session_id === "tagged-chat"))?.id;
    expect(targetGroup()).toBe("tag:Release");
    const replacement = { ...assistant };
    placementsState.assistant = replacement;
    snapshot.mockReturnValue({ ...state, assistant: replacement });
    await renderSidebar();
    expect(tagOfRow()).toBe("Launch");
    expect(targetGroup()).toBe("tag:Launch");
  });

  it("renders sidebar-header icon-label actions in Sidebar while keeping SidebarRail compact icons, and renders UsageBars compact/icon variants", async () => {
    Object.defineProperty(document, "fullscreenEnabled", { configurable: true, value: true });
    Object.defineProperty(document, "exitFullscreen", { configurable: true, value: vi.fn().mockResolvedValue(undefined) });
    Object.defineProperty(document.documentElement, "requestFullscreen", { configurable: true, value: vi.fn().mockResolvedValue(undefined) });

    placementsState.value = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_HEADER_REGION),
          entries: [
            { id: uIPlacementID(NAV_SEARCH_CHATS), visibility: "pinned", variant: uIPlacementEntryVariantID("icon-label") },
            { id: uIPlacementID(NAV_OPEN_SPLIT), visibility: "pinned", variant: uIPlacementEntryVariantID("icon-label") },
            { id: uIPlacementID(NAV_THEME), visibility: "pinned", variant: uIPlacementEntryVariantID("icon-label") },
            { id: uIPlacementID(NAV_FULLSCREEN), visibility: "pinned", variant: uIPlacementEntryVariantID("icon-label") },
          ],
        },
      ],
      { includePhase7: true },
    );

    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await act(async () => {
      await vi.dynamicImportSettled();
      await Promise.resolve();
    });

    for (const id of [NAV_SEARCH_CHATS, NAV_OPEN_SPLIT, NAV_THEME, NAV_FULLSCREEN]) {
      const btn = host.querySelector<HTMLButtonElement>(`[data-ui-placement="${id}"]`);
      expect(btn).not.toBeNull();
      expect(btn?.dataset.uiVariant).toBe("icon-label");
      expect(btn?.querySelector("[data-sidebar-header-label]")?.textContent?.trim()).toBeTruthy();
    }

    // Rail stays compact icon-only even when header entries carry icon-label.
    act(() => {
      root.render(<SidebarRail route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    const railSearch = host.querySelector<HTMLButtonElement>(`[data-ui-placement="${NAV_SEARCH_CHATS}"]`);
    expect(railSearch).not.toBeNull();
    expect(railSearch?.querySelector("[data-sidebar-header-label]")).toBeNull();

    // UsageBars compact and icon variants preserve non-color alerts, accessible labels, and popover trigger.
    const now = Date.now();
    const accounts = [
      {
        id: "acct-tight",
        provider: "codex",
        name: "Codex Pro",
        sampled_at: new Date(now - 5_000).toISOString(),
        windows: [{ label: "5h", window_minutes: 300, used_percent: 98, resets_at: new Date(now + 3600_000).toISOString() }],
      },
      {
        id: "acct-ok",
        provider: "claude",
        name: "Claude Max",
        sampled_at: new Date(now - 5_000).toISOString(),
        windows: [{ label: "7d", window_minutes: 10080, used_percent: 20, resets_at: new Date(now + 86400_000).toISOString() }],
      },
    ];

    act(() => {
      root.render(<UsageBars accounts={accounts} now={now} variant="compact" />);
    });
    const compactWrap = host.querySelector<HTMLElement>('[data-usage-bars][data-usage-variant="compact"]')!;
    expect(compactWrap).not.toBeNull();
    expect(compactWrap.textContent).toContain("5h");
    expect(compactWrap.textContent).toContain("2%");
    expect(compactWrap.textContent).toContain("+1");
    expect(compactWrap.querySelector('[data-usage-alert="red"]')).not.toBeNull();
    const compactBtn = compactWrap.querySelector<HTMLButtonElement>("button")!;
    expect(compactBtn.getAttribute("aria-label")).toContain("Codex Pro");
    expect(compactBtn.getAttribute("aria-expanded")).toBe("false");
    await act(async () => {
      compactBtn.click();
      await vi.dynamicImportSettled();
    });
    expect(compactBtn.getAttribute("aria-expanded")).toBe("true");
    act(() => compactBtn.click());
    expect(compactBtn.getAttribute("aria-expanded")).toBe("false");

    await act(async () => {
      root.render(<UsageBars accounts={accounts} now={now} variant="icon" />);
    });
    const iconWrap = host.querySelector<HTMLElement>('[data-usage-bars][data-usage-variant="icon"]')!;
    expect(iconWrap).not.toBeNull();
    expect(iconWrap.querySelector('[data-usage-alert="red"]')).not.toBeNull();
    const iconBtn = iconWrap.querySelector<HTMLButtonElement>("button")!;
    expect(iconBtn.getAttribute("aria-label")).toContain("Codex Pro");
    expect(iconBtn.getAttribute("aria-haspopup")).toBe("dialog");
    await act(async () => {
      iconBtn.click();
      await vi.dynamicImportSettled();
    });
    expect(iconBtn.getAttribute("aria-expanded")).toBe("true");
    act(() => iconBtn.click());

    // Empty data renders no placeholder in compact/icon variants.
    act(() => {
      root.render(<UsageBars accounts={[]} now={now} variant="icon" />);
    });
    expect(host.querySelector("[data-usage-bars]")).toBeNull();
  });

  it("defaults to single-column, preserves legacy three-column opt-ins, and always honors explicit ui_placements variants", async () => {
    const baseAssistant = placementsState.assistant!;
    placementsState.sessions = {
      m1: [{ machine_id: "m1", session_id: "agent-1", title: "Worker 1", cwd: "/work", status: "idle", state: "idle" }],
    };
    // 1. Default branch: fresh baseline ("default" or unset) with no legacy opt-in renders single-column ("default").
    const freshBaseline = makeSnapshot();
    freshBaseline.layout.baseline = [
      ...freshBaseline.layout.baseline,
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        variant: "default" as never,
      },
    ];
    expect(projectSidebarConversations(freshBaseline, "regular").variant).toBe("default");
    placementsState.assistant = { ...baseAssistant, sidebar_derived_nav: false };
    placementsState.value = freshBaseline;
    localStorage.removeItem("persona.labs.sidebar_derived_nav");
    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
      await vi.dynamicImportSettled();
    });
    expect(host.querySelectorAll("[data-primary-tab]").length).toBe(0);
    expect(host.querySelector('[data-conv-variant="default"]')).not.toBeNull();

    // Local-only browser with absent key also defaults to single-column.
    placementsState.assistant = undefined;
    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
      await vi.dynamicImportSettled();
    });
    expect(host.querySelectorAll("[data-primary-tab]").length).toBe(0);

    // 2a. Legacy opt-in branch (server sidebar_derived_nav === true, no explicit ui_placements override) stays three-column.
    placementsState.assistant = { ...baseAssistant, sidebar_derived_nav: true };
    placementsState.value = freshBaseline;
    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
      await vi.dynamicImportSettled();
    });
    await act(async () => {
      await vi.dynamicImportSettled();
    });
    expect([...host.querySelectorAll<HTMLElement>("[data-primary-tab]")].map((el) => el.getAttribute("data-primary-tab"))).toEqual([
      "chats", "dispatched", "local",
    ]);

    // 2b. Legacy opt-in branch (browser localStorage "1", no explicit override, server false/absent) stays three-column.
    placementsState.assistant = { ...baseAssistant, sidebar_derived_nav: false };
    localStorage.setItem("persona.labs.sidebar_derived_nav", "1");
    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
      await vi.dynamicImportSettled();
    });
    expect([...host.querySelectorAll<HTMLElement>("[data-primary-tab]")].map((el) => el.getAttribute("data-primary-tab"))).toEqual([
      "chats", "dispatched", "local",
    ]);

    // 3a. Explicit ui_placements override ("default" / "compact") always wins over legacy opt-in (server true + localStorage "1").
    placementsState.assistant = { ...baseAssistant, sidebar_derived_nav: true };
    for (const savedVariant of ["default", "compact"] as const) {
      const customSnapshot = makeSnapshot([
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          variant: savedVariant as never,
        },
      ]);
      expect(projectSidebarConversations(customSnapshot, "regular").variant).toBe(savedVariant);
      placementsState.value = customSnapshot;
      await act(async () => {
        root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
        await vi.dynamicImportSettled();
      });
      expect(host.querySelectorAll("[data-primary-tab]").length).toBe(0);
      expect(host.querySelector(`[data-conv-variant="${savedVariant}"]`)).not.toBeNull();
    }

    // 3b. Explicit ui_placements override ("three-column") always wins even when server is false and localStorage is "0".
    localStorage.setItem("persona.labs.sidebar_derived_nav", "0");
    placementsState.assistant = { ...baseAssistant, sidebar_derived_nav: false };
    const threeColSnapshot = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        variant: "three-column" as never,
      },
    ]);
    expect(projectSidebarConversations(threeColSnapshot, "regular").variant).toBe("three-column");
    placementsState.value = threeColSnapshot;
    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
      await vi.dynamicImportSettled();
    });
    expect([...host.querySelectorAll<HTMLElement>("[data-primary-tab]")].map((el) => el.getAttribute("data-primary-tab"))).toEqual([
      "chats", "dispatched", "local",
    ]);
    localStorage.removeItem("persona.labs.sidebar_derived_nav");
  });

  it("gates the sidebar create-direction button behind NAV_CONVERSATION_CREATE_DIRECTION across Sidebar and SidebarDerived in both Pinned and Directions modes, including 0 directions", async () => {
    const enabledSnapshot = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          entries: [{ id: uIPlacementID(NAV_CONVERSATION_CREATE_DIRECTION), visibility: "pinned" }],
        },
      ],
      { includePhase8: true },
    );
    const hiddenSnapshot = makeSnapshot([], { includePhase8: true });

    const cases = [
      { hostKind: "Sidebar", derived: false, orthogonal: true, containerAttr: "[data-pinned-conversations]" },
      { hostKind: "Sidebar", derived: false, orthogonal: false, containerAttr: "[data-directions-section]" },
      { hostKind: "SidebarDerived", derived: true, orthogonal: true, containerAttr: "[data-pinned-conversations]" },
      { hostKind: "SidebarDerived", derived: true, orthogonal: false, containerAttr: "[data-directions-section]" },
    ] as const;

    for (const tc of cases) {
      placementsState.assistant = {
        machine_id: "m1",
        main: "main-chat",
        leaders: [],
        pinned_conversations: [],
        conversation_pins_orthogonal: tc.orthogonal,
        sidebar_derived_nav: tc.derived,
        features: [{ id: "sidebar_derived_nav", stage: "beta", effective: tc.derived, source: "override" }],
        conversations: [
          { machine_id: "m1", session_id: "main-chat", title: "Persona", cwd: "/work", status: "idle", state: "idle", assistant: true },
          chats[0]!,
        ],
      };

      // 1. Default hidden: 0 directions renders neither the empty heading nor the + button.
      placementsState.value = hiddenSnapshot;
      await act(async () => {
        root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
        await vi.dynamicImportSettled();
      });
      await act(async () => {
        await vi.dynamicImportSettled();
      });
      expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_CREATE_DIRECTION}"]`), `${tc.hostKind} orthogonal=${tc.orthogonal} hidden`).toBeNull();
      expect(host.querySelector(tc.containerAttr), `${tc.hostKind} orthogonal=${tc.orthogonal} hidden empty`).toBeNull();

      // 2. Enabled (pinned): keeps heading with + button even when 0 directions exist, and clicking opens CreateDirectionDialog.
      placementsState.value = enabledSnapshot;
      await act(async () => {
        root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
        await vi.dynamicImportSettled();
      });
      await act(async () => {
        await vi.dynamicImportSettled();
      });
      const container = host.querySelector(tc.containerAttr);
      expect(container, `${tc.hostKind} orthogonal=${tc.orthogonal} enabled container`).not.toBeNull();
      const trigger = container!.querySelector<HTMLButtonElement>(`[data-ui-placement="${NAV_CONVERSATION_CREATE_DIRECTION}"]`);
      expect(trigger, `${tc.hostKind} orthogonal=${tc.orthogonal} trigger`).not.toBeNull();
      expect(trigger!.getAttribute("aria-label")).toBe(t("sidebar.new_direction"));

      await act(async () => {
        trigger!.click();
        await vi.dynamicImportSettled();
      });
      await act(async () => {
        await vi.dynamicImportSettled();
      });
      expect(document.querySelector("[data-create-direction-dialog]"), `${tc.hostKind} orthogonal=${tc.orthogonal} dialog`).not.toBeNull();

      // Close the dialog before next matrix case.
      const cancelBtn = [...document.querySelectorAll<HTMLButtonElement>("[role='dialog'] button")].find(
        (btn) => btn.textContent?.trim() === t("common.cancel"),
      );
      expect(cancelBtn).not.toBeNull();
      await act(async () => {
        cancelBtn!.click();
      });
    }
  });

  it("renders visible and clickable New chat and Display options in Sidebar under partial style, limit, and origin-icon edits, and hides on explicit hidden", () => {
    const scenarios: Array<{ label: string; bucket: UIPlacementBucket }> = [
      {
        label: "style-only",
        bucket: {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          variant: uIPlacementVariantID("three-column"),
        },
      },
      {
        label: "limit-only",
        bucket: {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          limit: 3,
        },
      },
      {
        label: "origin-icon-hidden",
        bucket: {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          entries: [webEntry(NAV_CONVERSATION_ROW_ORIGIN, "hidden")],
        },
      },
      {
        label: "partial-entries-with-limit-3",
        bucket: {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
          limit: 3,
          entries: [
            webEntry(NAV_CONVERSATION_STATUS_COUNTS, "hidden"),
            webEntry(NAV_CONVERSATION_HOVER_CARD, "hidden"),
            webEntry(NAV_CONVERSATION_VIEW_ALL, "hidden"),
          ],
        },
      },
    ];

    for (const scenario of scenarios) {
      placementsState.value = { ...makeSnapshot(), effective: [scenario.bucket] };
      act(() => {
        root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
      });
      const createEl = host.querySelector<HTMLElement>(`[data-ui-placement="${NAV_CONVERSATION_CREATE}"]`);
      const displayEl = host.querySelector<HTMLButtonElement>(`[data-ui-placement="${NAV_CONVERSATION_DISPLAY}"]`);
      expect(createEl, `${scenario.label}: New chat visible`).not.toBeNull();
      expect(displayEl, `${scenario.label}: Display options visible`).not.toBeNull();
      expect(displayEl!.disabled, `${scenario.label}: Display options enabled`).toBe(false);
      // Clicking Display options opens its menu cleanly.
      act(() => displayEl!.click());
      expect(document.querySelector('[role="menu"]'), `${scenario.label}: Display options menu opens`).not.toBeNull();
      act(() => displayEl!.click());
    }

    // Explicit hidden removes New chat while keeping Display options visible.
    placementsState.value = {
      ...makeSnapshot(),
      effective: [{
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        entries: [webEntry(NAV_CONVERSATION_CREATE, "hidden")],
      }],
    };
    act(() => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_CREATE}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_DISPLAY}"]`)).not.toBeNull();
  });
});
