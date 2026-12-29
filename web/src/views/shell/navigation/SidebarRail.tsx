// ── the rail: the sidebar folded to its icons on a wide screen (#2524) ──
import { useLayoutEffect, useMemo, useRef, useState } from "react";
import { t } from "../../../i18n";
import { conversationDirections, hasConversationHomes, secretaryDirection, useDirectionTree } from "../../../lib/direction-tree";
import { useSidebarConversationTreeEnabled } from "../../../lib/sidebar-conversation-tree";
import { sidebarConversations } from "../../../lib/direction-conversations";
import { useFolded } from "../../../lib/use-folded";
import { useTagGroupFolds } from "../../../lib/use-tag-group-folds";
import { useGroupPreview } from "../../../lib/conversation-groups";
import { useRecentCount } from "../../../lib/sidebar-recent";
import { useSidebarDerivedNav } from "../../../lib/labs";
import { isExtensionPageGroupId, useAgentsSidebar } from "../../../lib/looks";
import { useShownManager } from "../../../lib/manager-choice";
import { storedValue } from "../../../lib/compatibility";
import { useTaskChatFallback } from "../../../lib/task-chat-origins";
import { personaChatOrder, SIDEBAR_PRIMARY_TAB_KEY, visibleChatIds } from "../../sidebar-persona-order";
import { activityOf } from "../../../lib/format";
import { href, type Route } from "../../../lib/router";
import { pickMainChat } from "../../../lib/handoff";
import { useStore } from "../../../lib/store";
import { cx, Menu } from "../../../ui/atoms";
import { StatusMark } from "../../../ui/StatusMark";
import { Icon } from "../../../ui/icons";
import { formatChord, jumpHint, useBindings } from "../../../lib/shortcuts";
import { takeFocusHandoff, toggleSidebarColumn } from "../../../lib/layout";
import { CURRENT_ROW, DOT_CLASS, morePagesLabel, morePagesMenu, pageLabel, type NavPage, pageIconStyle, useActiveKey, useGo, useNavPages } from "../../SidebarParts";
import { AssistantSwitcher } from "../../AssistantSwitcher";
import { NavPageIcon } from "../../extensions/NavPageIcon";
import { arrangePageList, railPageRuns } from "../../SidebarPageList";
import { requestDirectWaiting } from "../../../lib/direct-waiting";
import { needsYouAutoOpen } from "../../../lib/needs-you-auto-open";
import { mainScopeCounts, sidebarHomes, useMainWaiting } from "../../assistant/use-main-waiting";
import type { UIColor } from "../../../lib/extension-ui-v6";
import { ShellLive } from "../../../core/ShellSlots";
import { usePublicUIPlacements } from "../../../lib/ui-placements-client";
import { useEffectiveSidebarAgentsPlacement } from "../../../lib/sidebar-agents-visibility";
import { NAV_SEARCH_CHATS, NAV_SIDEBAR_AGENTS_ADD, projectSidebarAgents, projectSidebarConversations, projectSidebarHeader } from "../../sidebar-placements";
import { countUse, withUse } from "../../../lib/ui-placement-activation";
import { SIDEBAR_CONTROL } from "../../SidebarAtoms";
export { SIDEBAR_CONTROL };

/** The button that folds the sidebar to the rail and opens it again (⌘⌥B by default; the hint follows a rebinding). */
export function CollapseButton({ collapsed, chord, size = "md", onToggle }: { collapsed: boolean; chord?: string; size?: "sm" | "md"; onToggle?: (keepFocus: boolean) => void }) {
  const label = collapsed ? t("sidebar.expand") : t("sidebar.collapse");
  // pressed with the focus on it, this one takes the focus when it is in the active (non-inert) layer,
  // including mid-flight animation reversals where an already-mounted CollapseButton becomes active again.
  const self = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    const el = self.current;
    if (el && !el.closest("[inert]") && takeFocusHandoff()) el.focus({ preventScroll: true });
  });
  return (
    // keeps sidebar collapse and reopen reachable
    <button
      ref={self}
      type="button"
      onClick={(e) => (onToggle ?? toggleSidebarColumn)(document.activeElement === e.currentTarget)}
      aria-label={label}
      aria-expanded={!collapsed}
      data-sidebar-collapse
      title={chord ? `${label} (${formatChord(chord)})` : label}
      className={cx(SIDEBAR_CONTROL, size === "sm" ? "size-7" : "size-8")}
    >
      <Icon name="sidebar" size={15} stroke={1.8} />
    </button>
  );
}

/** The folded "Pages" title's right side: a dot when a page in it has a badge, so folding hides nothing to look at. */
export function PagesTally({ pages }: { pages: NavPage[] }) {
  const counted = pages.filter((p) => p.badge !== undefined);
  const tones = [...new Set(counted.map((p) => p.badgeTone ?? "accent"))];
  if (!tones.length) return null;
  const label = counted.map(pageLabel).join(t("sidebar.list_separator"));
  return (
    <span title={label} className="flex items-center gap-1">
      <span className="sr-only">{label}</span>
      {tones.map((tone) => <span key={tone} aria-hidden className={cx("size-1.5 rounded-full", DOT_CLASS[tone])} />)}
    </span>
  );
}

/** The rail items' corner, shared with the navigation display button the rail shows (#28251). */
const RAIL_RADIUS = "rounded-[9px]";
const RAIL_ITEM = `touch-hit relative flex size-9 shrink-0 items-center justify-center ${RAIL_RADIUS} transition-[background-color,color,transform] duration-150 active:scale-[0.94]`;

/**
 * The sidebar folded on a wide screen: one column of icons, the open page filled, a page's count turned into a dot on
 * its icon (the count is in its label and tooltip). Why a rail rather than nothing: the pages stay one click away, and
 * the way back is on screen, so the fold can be kept across reloads (lib/layout.ts). The Agents' list and the
 * conversations are what fold away; ⌘K finds any of them.
 */
export function SidebarRail({ route, onSearch: rawOnSearch, onNewAgent: rawOnNewAgent, hideCollapse = false, onPeek }: { route: Route; onSearch: () => void; onNewAgent: () => void; hideCollapse?: boolean; /** A mouse or a pen came onto it (true) or left it (false): it may unfold over the page (SidebarPeek). */ onPeek?: (on: boolean) => void }) {
  const onSearch = withUse(NAV_SEARCH_CHATS, rawOnSearch);
  const onNewAgent = withUse(NAV_SIDEBAR_AGENTS_ADD, rawOnNewAgent);
  const { phase, online, total, main, more: allMore, sections: allSections } = useNavPages();
  const agentsSidebar = useAgentsSidebar();
  const sections = useMemo(
    () => (agentsSidebar ? allSections.filter((g) => isExtensionPageGroupId(g.id)) : allSections),
    [agentsSidebar, allSections],
  );
  // the open sidebar's order, standing up: the assistant, search, the main chat and a new chat, then the pages in the
  // open sidebar's groups, a line between groups (P-D4); a folded group's pages and More wait behind the rail's More
  const list = arrangePageList(sections, agentsSidebar ? [] : allMore);
  const { runs, tucked: more } = railPageRuns(list);
  const assistant = useStore((s) => s.assistant);
  const hasAssistant = Boolean(assistant);
  const recentCount = useRecentCount();
  const publicPlacements = usePublicUIPlacements();
  const headerPlacement = useMemo(() => projectSidebarHeader(publicPlacements, "regular"), [publicPlacements]);
  const convPlacement = useMemo(() => projectSidebarConversations(publicPlacements, "regular", recentCount), [publicPlacements, recentCount]);
  const agentsPlacement = useEffectiveSidebarAgentsPlacement(
    useMemo(() => projectSidebarAgents(publicPlacements, "regular"), [publicPlacements]),
    true,
  );
  const [moreMenu, setMoreMenu] = useState<HTMLElement | null>(null);
  const bindings = useBindings();
  const activeKey = useActiveKey(route);
  const go = useGo();
  const st = main ? activityOf(main) : undefined;
  const mainWaiting = useMainWaiting(main);
  const tree = useDirectionTree();
  const conversationTreeEnabled = useSidebarConversationTreeEnabled();
  const unifiedTree = conversationTreeEnabled && hasConversationHomes(tree) ? tree : undefined;
  const conversations = conversationDirections(unifiedTree);
  const manager = useShownManager();
  const live = useStore((s) => assistant && s.sessions[assistant.machine_id]);
  const mutes = useStore((s) => s.mutes);
  const derived = useSidebarDerivedNav();
  const chats = useMemo(() => sidebarConversations(assistant?.conversations ?? [], live ?? [], manager), [assistant, live, manager]);
  const taskChats = useTaskChatFallback(chats, assistant?.main, assistant?.background_supervisor);
  const preview = useGroupPreview(assistant);
  const order = useMemo(() => personaChatOrder({
    assistant, conversations: chats, taskChats, derivedKey: derived ? activeKey : undefined,
    preview, mutes, recentCount: convPlacement.recentLimit, sections: convPlacement,
    treeRunningIds: new Set(conversations.filter((c) => c.running).map((c) => c.id)),
    treeNeedsYouIds: new Set(tree?.directions.filter((d) => d.counts.needs_you).map((d) => d.id)),
  }), [assistant, chats, taskChats, derived, activeKey, preview, mutes, convPlacement, conversations, tree]);
  const { isFolded } = useTagGroupFolds(order.tagGroups, activeKey);
  const [recentFolded] = useFolded("recent-chats", false, { holds: order.plan.recent.some((c) => activeKey === `j:${c.session_id}`) });
  const directions = convPlacement.showPinnedSection ? order.directions.filter((d) => !order.orthogonal || !d.conversation) : [];
  // Expanding the rail restores the saved primary tab and starts the Chats panel on Mine.
  const tab = derived && agentsPlacement.showSection ? storedValue(SIDEBAR_PRIMARY_TAB_KEY) : null;
  const visible = tab === "local" || tab === "dispatched" ? new Set<string>()
    : visibleChatIds(directions, order.displayedPins, order.tagGroups, isFolded, order.plan.waiting,
      convPlacement.showRecentSection ? order.plan.recent : [], recentFolded);
  const homes = sidebarHomes(tree, conversations, visible, assistant?.background_supervisor);
  const mainScope = mainScopeCounts(secretaryDirection(unifiedTree, main?.session_id), mainWaiting, homes);
  const background = mainScope.counts;
  const pending = mainScope.total;
  const status = conversationTreeEnabled && (st === "working" || background.running)
    ? "working"
    : pending === 0 && (st === "working" || st === "needs_you" || st === "unread") ? st : undefined;
  // `color`: a page's icon color (NavPage.color, #10822), kept under the pointer as well
  const link = (k: string, to: Route, label: string, icon: React.ReactNode, dot?: React.ReactNode, title?: string, color?: UIColor, after?: () => void) => {
    const active = activeKey === k;
    return (
      <a
        key={k}
        href={href(to)}
        // Main Chat opens the page its conversation kept, as the sidebar's row does (#13164)
        onClick={(e) => { go(to, k === "persona" ? () => pickMainChat(active) : undefined)(e); if (e.defaultPrevented) after?.(); }}
        aria-label={label}
        title={title ?? label}
        aria-current={active ? "page" : undefined}
        className={cx(RAIL_ITEM, active ? cx(CURRENT_ROW, "text-ink") : "text-ink-3 hover:bg-hover hover:text-ink")}
        style={pageIconStyle(color, active)}
      >
        {icon}
        {dot}
      </a>
    );
  };
  return (
    <aside data-sidebar-rail onPointerEnter={(e) => e.pointerType !== "touch" && !document.documentElement.classList.contains("is-spatial") && onPeek?.(true)} onPointerLeave={() => onPeek?.(false)} className="flex h-full w-full flex-col items-center bg-canvas py-2.5">
      {!hideCollapse && (
        <div data-rail-top-controls className="flex flex-col items-center">
          <CollapseButton collapsed chord={bindings["left-sidebar"]} />
        </div>
      )}
      <div className="mt-1 flex flex-col items-center gap-0.5">
        <AssistantSwitcher compact phase={phase} online={online} total={total} route={route} settingsInSidebar={list.top.some((p) => p.k === "settings")} />
        {!hideCollapse && headerPlacement.showSearch && (
          // projected search on the collapsed sidebar
          <button type="button" data-ui-placement={NAV_SEARCH_CHATS} onClick={onSearch} aria-label={t("sidebar.search_sessions")} title={`${t("sidebar.search_sessions")} (${jumpHint(bindings)})`} className={cx(RAIL_ITEM, "mt-1 text-ink-3 hover:bg-hover hover:text-ink")}>
            <Icon name="search" size={15} stroke={1.8} />
          </button>
        )}
        {link(
          "persona",
          { name: "persona" },
          pending > 0 ? t("sidebar.main_waiting_badge_title", { count: pending }) : t("sidebar.main_chat"),
          <Icon name="home" size={16} stroke={1.8} />,
          <>
            {pending > 0 && <span aria-hidden className="absolute top-1 right-1 size-2 rounded-full bg-status-needs ring-2 ring-canvas" />}
            {status && (
              <span aria-hidden className={cx("absolute right-0.5 flex rounded-full ring-2 ring-canvas", pending > 0 ? "bottom-0.5" : "top-0.5")}>
                <StatusMark state={status} />
              </span>
            )}
          </>,
          pending > 0 ? t("sidebar.main_waiting_badge_title", { count: pending }) : bindings.persona ? `${t("sidebar.main_chat")} (${formatChord(bindings.persona)})` : t("sidebar.main_chat"),
          undefined,
          () => { if (main && mainWaiting.count > 0 && needsYouAutoOpen()) requestDirectWaiting(main.session_id); },
        )}
        {hasAssistant && convPlacement.showCreate && link("j:new", { name: "persona-new" }, t("sidebar.new_chat"), <Icon name="compose" size={15} stroke={1.8} />, undefined, undefined, undefined, () => countUse("core/navigation.conversation-create"))}
      </div>
      <span aria-hidden className="my-2 h-px w-6 shrink-0 bg-line" />
      <nav aria-label={t("sidebar.pages")} className="flex min-h-0 w-full flex-1 flex-col items-center gap-0.5 overflow-y-auto overscroll-contain">
        {runs.flatMap((run, i) => [
          ...(i > 0 ? [<span key={`rule:${i}`} aria-hidden className="my-1 h-px w-5 shrink-0 bg-line" />] : []),
          ...run.map((p) => link(
          p.k,
          p.to,
          pageLabel(p),
          <NavPageIcon icon={p.icon} navIconUrl={p.navIconUrl} manager={p.manager} size={16} templateSize={17} stroke={1.8} />,
          p.badge !== undefined ? <span aria-hidden className={cx("absolute top-1.5 right-1.5 size-2 rounded-full ring-2 ring-canvas", DOT_CLASS[p.badgeTone ?? "accent"])} /> : null,
          [p.title ?? p.label, p.badge ?? p.hint].filter((x) => x !== undefined).join(" · "),
          p.color,
        )),
        ])}
        {more.length > 0 && (
          // keeps tucked pages reachable on the collapsed sidebar
          <button
            type="button"
            onClick={(e) => setMoreMenu(moreMenu ? null : e.currentTarget)}
            aria-haspopup="menu"
            aria-expanded={!!moreMenu}
            aria-label={morePagesLabel(more)}
            title={morePagesLabel(more)}
            className={cx(RAIL_ITEM, more.some((p) => p.k === activeKey) ? cx(CURRENT_ROW, "text-ink") : "text-ink-3 hover:bg-hover hover:text-ink")}
          >
            <Icon name="more" size={16} stroke={1.8} />
            {more.some((p) => p.badge !== undefined) && <span aria-hidden className={cx("absolute top-1.5 right-1.5 size-2 rounded-full ring-2 ring-canvas", DOT_CLASS[more.find((p) => p.badge !== undefined)!.badgeTone ?? "accent"])} />}
          </button>
        )}
        {moreMenu &&
          // lists the tucked pages on the collapsed sidebar
          <Menu anchor={moreMenu} onClose={() => setMoreMenu(null)} width={220} header={t("sidebar.more_pages")} items={morePagesMenu(more, activeKey)} />}
      </nav>
      {/* what a module keeps live away from its page (a voice call, #20622) */}
      <ShellLive place="rail" />
      {/* a new Agent at the foot; hidden on fresh 0-session accounts until Agents are shown */}
      {agentsPlacement.showAdd && (
        <button type="button" data-ui-placement={NAV_SIDEBAR_AGENTS_ADD} onClick={onNewAgent} aria-label={t("sidebar.new_agent")} title={t("sidebar.new_agent")} className={cx(RAIL_ITEM, "mt-2 text-ink-3 hover:bg-hover hover:text-ink")}>
          <Icon name="plus" size={15} stroke={1.8} />
        </button>
      )}
    </aside>
  );
}
