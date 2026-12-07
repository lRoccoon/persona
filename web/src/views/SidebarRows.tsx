// The sidebar's rows: Persona's main conversation, the pinned heading, a page's row, an agent's row and the personal
// agents. Imports only SidebarParts among the sidebar's files.
import { createContext, memo, useCallback, useContext, useMemo, useState, useSyncExternalStore, type ComponentPropsWithRef, type ReactNode } from "react";
import { formatList, t } from "../i18n";
import { awaitsReply, justFinished, sessionSource, sourceName } from "../lib/agent-groups";
import { addSection, arrangeSessions, assignSection, GROUP_LABEL, isDefaultView, providerLabel, refreshAgentSessions, removeSection, resetView, setView, SHOW_LABEL, SORT_LABEL, toggleProvider, togglePin, totalUnread, updateAgentPrefs, useAgentList, useAgentPrefs, viewOf, type AgentPrefs, type AgentSession, type GroupBy, type ShowMode, type SortBy } from "../lib/agents";
import { stateCount, stateName } from "../lib/state-labels";
import { useAgentRowStyle } from "../lib/agents-display";
import { activityOf, backgroundWaiting, baseName, externalLink, sessionDisplayTab, sessionTitle, sessionTitleDetail, stateOf, tabLabel } from "../lib/format";
import { useHerdrTabName } from "../lib/agents-display";
import { firstAndCurrent } from "../lib/persona-nav";
import { executionMachineId, isSwitchedMachine, machineWithHub } from "../lib/mesh";
import { pickMainChat } from "../lib/handoff";
import { stripBase } from "../lib/base";
import { href, navigate, parse, routePath, type Route } from "../lib/router";
import { recordSmartSessionFocus } from "../lib/smart-agent-sort";
import { endSplitDrag, startSplitDrag } from "../lib/split-drag";
import { rememberSessionRow, useStore } from "../lib/store";
import { draftLine, rowLine } from "../lib/row-line";
import { usageLimitLabel } from "../lib/usage-limit";
import { useLeftDraft } from "../lib/drafts";
import { planInRow, planLabel, planLine } from "../lib/plan";
import { answeredSession, answerPending, lastAnsweredAt } from "./assistant/answered-lookup";
import { PersonaAvatar } from "./assistant/Persona";
import type { AgentState, Session } from "../lib/types";
import { cx, EASE, Menu, sidebarFoldMotion, useMenu, useNow, type MenuItem } from "../ui/atoms";
import { askConfirm } from "../ui/confirm";
import { StateTally, StatusMark } from "../ui/StatusMark";
import { When } from "../ui/When";
import { runningWorkflows, workflowLine, workflowShortLine } from "../lib/workflows";
import { ultracodeMarkShown } from "../lib/ultracode";
import { Rolling } from "../ui/Rolling";
import { BrandMark } from "../ui/BrandMark";
import { OriginMark } from "../ui/ChannelMark";
import { autoOrigin } from "../lib/conversation-origins";
import { InfoTip } from "../ui/InfoTip";
import { Icon, type IconName } from "../ui/icons";
import { UltraMark } from "./chat/Ultracode";
import { contextMenuProps } from "../ui/context-menu";
import type { MenuAt } from "../ui/menu-model";
import { rowDetail, useAgentDetails } from "../lib/context-usage";
import { ContextUsageBar } from "../ui/ContextUsageBar";
import { AgentMark } from "../ui/AgentMark";
import { CodingAgentAvatar } from "../ui/CodingAgentAvatar";
import { AgentAvatar } from "./agents/AgentAvatar";
import { useFolded } from "../lib/use-folded";
import { ariaKeyshortcuts, formatChord } from "../lib/shortcuts";
import { PagedSessionList } from "./agents/PagedSessionList";
import { useAccountGroups } from "./agents/account-groups";
import { runtimeIdentity } from "../lib/runtime-list";
import { heldSeen } from "../lib/seen-outbox";
import { heldLaunchWorking, launchForSession } from "../lib/launch-handoff";
import { childRollup } from "../lib/child-sessions";
import { foldedRow, ownRow } from "../lib/folded-rows";
import { rowCards } from "../lib/supervisor-held";
import { countSides, foldedStateWith, hubSides, unreadSides } from "../lib/side-fold";
import { useChildSessions, useHeldSides } from "../lib/use-child-sessions";
import { askSide } from "../lib/side-panel";
import { askOverviewSubagents } from "../lib/subagent-link";
import { backgroundStall } from "../lib/background-work";
import { SESSIONS_LIST_FEATURE } from "../lib/session-list";
import { personalHideDeps, personalOrder, personalSessions, removeAgentSession, useGoingIds } from "../lib/agents";
import { BADGE_CLASS, CURRENT_ROW, type GoFn, GroupCount, pageIconStyle, type RegFn, ROW_TITLE_MIN, type RowMenuFn, Section, useRowMenuSource } from "./SidebarParts";
import { NavPageIcon } from "./extensions/NavPageIcon";
import { sidebarRowHover } from "./SidebarRowHover";
import { requestDirectWaiting } from "../lib/direct-waiting";
import { needsYouAutoOpen } from "../lib/needs-you-auto-open";
import type { UIColor } from "../lib/extension-ui-v6";
import { deliverySummary } from "../lib/undelivered";
import { ListLoading } from "../ui/ListError";
import { spaceLabel } from "../lib/space-name";

function UnseenResultMark({ small = false }: { small?: boolean }) {
  const label = t("sidebar.unseen_result");
  return (
    <span data-unseen-result="" role="img" aria-label={label} title={label} className="inline-flex shrink-0 text-[var(--status-unread)]">
      <Icon name="check" size={small ? 11 : 14} stroke={2.4} />
    </span>
  );
}

// The main conversation is an icon at the sidebar's head: the home symbol beside the assistant's name,
// its waiting count a badge on it, its state a mark when nothing waits. The shortcut is in its tooltip, not on the row.
// Its menu (Copy session ID, End…: iOS's long press on the main row) opens on a right click or the menu key.
// Memoized like SessionRow: a push that leaves the main conversation as it was does not render it again.
export const PersonaRow = memo(function PersonaRow({ active, go, main, chord, waiting, onMenu: menuOf, row = false, leading }: { active: boolean; go: GoFn; main?: Session; /** The "Open Persona" shortcut as bound now ("": none). */ chord?: string; /** The main conversation's exact direct-user waiting count. */ waiting?: number; /** The conversation rows' menu, opened on `main`: none without it. */ onMenu?: RowMenuFn; /** The first row of Persona chats, pinned (the owner, 2026-12-01), not the head's icon (a phone's drawer keeps that). */ row?: boolean; /** Optional disclosure control rendered inside the row highlight container (wide sidebar Labs main-chat tasks). */ leading?: ReactNode }) {
  const to: Route = { name: "persona" };
  const st = main ? activityOf(main) : undefined;
  const pending = waiting ?? main?.pending_interactions ?? 0;
  const seenMark = useStore((store) => main?.unseen_result ? store.seen[runtimeIdentity(main)] : undefined);
  const execMachine = useStore((store) =>
    main && isSwitchedMachine(main, store.assistant?.machine_id) ? machineWithHub(executionMachineId(main), store.machines) : "",
  );
  const result = pending > 0 && main?.unseen_result && heldSeen(main, seenMark, Date.now()).unseen_result;
  const description = result ? [t("sidebar.persona_main"), t("sidebar.unseen_result")].join(" · ") : t("sidebar.persona_main");
  const onMenu = main && menuOf ? (anchor: HTMLElement, at?: MenuAt) => menuOf(main, anchor, at) : undefined;
  // words left unsent in the main conversation's box, once you are not in it (#5568): its hover card says them
  const draft = draftLine(useLeftDraft(main ? `${main.machine_id}/${main.session_id}` : null));
  const open = (e: React.MouseEvent) => {
    // set to Full page, picked from another place it opens the page the conversation kept over it (#13164)
    go(to, () => pickMainChat(active))(e);
    if (e.defaultPrevented && main && pending > 0 && needsYouAutoOpen()) requestDirectWaiting(main.session_id);
  };
  const label = t("sidebar.main_chat");
  const pendingLabel = pending > 0 ? t("sidebar.main_waiting_badge_title", { count: pending }) : label;
  const mark = pending > 0 ? (
    <span aria-hidden className="flex h-4 min-w-4 shrink-0 items-center justify-center rounded-full bg-field px-1 text-label font-semibold text-status-needs-ink tabular-nums">{pending}</span>
  ) : st === "working" || st === "needs_you" || st === "unread" ? <span aria-hidden className="flex shrink-0"><StatusMark state={st} /></span> : null;
  if (row) {
    const anchor = (
      <a
        href={href(to)}
        onClick={open}
        data-main-chat-row
        {...(onMenu ? contextMenuProps((at, el) => onMenu(el, at)) : {})}
        {...(main && sidebarRowHover(() => ({ title: sessionTitle(main), session: main, draft })))}
        aria-current={active ? "page" : undefined}
        aria-keyshortcuts={chord ? ariaKeyshortcuts(chord) : undefined}
        aria-label={pendingLabel}
        aria-description={description}
        title={pending > 0 ? pendingLabel : chord ? `${label} ${formatChord(chord)}` : label}
        data-main-waiting={pending > 0 ? pending : undefined}
        className={cx(
          "relative z-10 flex items-center gap-2 rounded-[7px] sidebar-row transition-transform duration-150 active:scale-[0.98] [@media(pointer:coarse)]:min-h-11",
          leading ? "min-w-0 flex-1 pl-1 pr-2" : cx("w-full px-2", active ? CURRENT_ROW : "hover:bg-hover"),
        )}
      >
        <span className="relative inline-flex shrink-0">
          <PersonaAvatar size={18} />
          {result && <span className="absolute -bottom-1 -right-1 flex rounded-full bg-canvas"><UnseenResultMark small /></span>}
        </span>
        <span className="min-w-0 flex-1 truncate text-meta font-medium text-ink">{label}</span>
        {execMachine && main && (
          <span
            data-execution-machine={main.execution_machine_id}
            title={t("chat-chatview.running_on_computer", { computer: execMachine })}
            className="max-w-24 shrink-0 truncate rounded-full bg-field px-1.5 py-0.5 text-label text-ink-3"
          >
            {execMachine}
          </span>
        )}
        {mark}
      </a>
    );
    if (!leading) return anchor;
    return (
      <div className={cx("group/row relative z-10 flex w-full items-center rounded-[7px] pl-1.5 [@media(pointer:coarse)]:min-h-11", active ? CURRENT_ROW : "hover:bg-hover")}>
        {leading}
        {anchor}
      </div>
    );
  }
  return (
    <a
      href={href(to)}
      onClick={open}
      {...(onMenu ? contextMenuProps((at, el) => onMenu(el, at)) : {})}
      {...(main && sidebarRowHover(() => ({ title: sessionTitle(main), session: main, draft })))}
      aria-current={active ? "page" : undefined}
      aria-keyshortcuts={chord ? ariaKeyshortcuts(chord) : undefined}
      aria-label={pendingLabel}
      aria-description={description}
      title={pending > 0 ? pendingLabel : chord ? `${label} ${formatChord(chord)}` : label}
      data-main-waiting={pending > 0 ? pending : undefined}
      className={cx("touch-hit relative flex size-7 shrink-0 items-center justify-center rounded-control transition-[background-color,transform] duration-150 active:scale-[0.96]", active ? "bg-hover text-ink" : "text-ink-2 hover:bg-hover hover:text-ink")}
    >
      <Icon name="home" size={16} stroke={1.8} />
      {result && <span className="absolute -bottom-1 -left-1 flex rounded-full bg-canvas"><UnseenResultMark small /></span>}
      {pending > 0 ? (
        <span aria-hidden className="absolute -top-1 -right-1 flex h-4 min-w-4 items-center justify-center rounded-full bg-surface px-1 text-[10.5px] font-semibold text-status-needs-ink tabular-nums shadow-hairline">{pending}</span>
      ) : st === "working" || st === "needs_you" || st === "unread" ? (
        <span aria-hidden className="absolute -top-0.5 -right-0.5 flex"><StatusMark state={st} /></span>
      ) : null}
    </a>
  );
});

/** A subgroup title with a tally for folded rows and optional scope help when expanded. */
const SUB_HEADING_TYPE = "text-[11px] font-semibold text-ink-3";
export function SubHeading({ label, folded, onToggle, help, tally }: { label: string; folded?: boolean; onToggle?: () => void; help?: string; tally?: ReactNode }) {
  return (
    <div className="flex items-center gap-1 px-2 py-0.5">
      <div role="heading" aria-level={3} className={cx("min-w-0 flex-1", !onToggle && "truncate", SUB_HEADING_TYPE)}>
        {onToggle ? (
          <button type="button" aria-expanded={!folded} onClick={onToggle} className="touch-hit relative flex w-full min-w-0 items-center gap-1 whitespace-nowrap rounded-[5px] text-left hover:text-ink-2 [@media(pointer:coarse)]:min-h-11">
            <span className="min-w-0 truncate">{label}</span>
            <Icon name="chevron" size={10} stroke={2.4} className="shrink-0 transition-transform" style={{ ...sidebarFoldMotion(!folded), transform: folded ? "rotate(-90deg)" : "none" }} />
          </button>
        ) : label}
      </div>
      {tally}
      {!folded && help && <InfoTip name={label} text={help} className="[@media(pointer:coarse)]:size-11" />}
    </div>
  );
}

type NavRowProps = { onMenu?: (at: MenuAt, el: HTMLElement, button: boolean) => void; menuLabel?: string; k: string; reg: RegFn; hover: (k: string | null) => void; active: boolean; to: Route; go: GoFn; icon: IconName; /** Optional monochrome template nav icon URL (`UIPlace.nav_icon_url`, #18267). */ navIconUrl?: string; manager?: string; /** Engine mark ID shown in place of `icon` (e.g. a starting agent placeholder's resolved engine). */ agent?: string; label: string; badge?: number | string; badgeTone?: keyof typeof BADGE_CLASS; /** Spoken for the badge in place of its digits (NavPage). */ badgeLabel?: string; hint?: string; title?: string; /** A state shown as a dot before the hint ("Automatic"'s rows: some run). */ dot?: AgentState; /** A page's icon color (NavPage.color, #10822). */ color?: UIColor };

// The pages take nothing from the sessions, yet every sessions push re-renders the sidebar: memoized like SessionRow
// (sameProps), a page row renders again only when its own props change (a badge, the highlight).
/** Rows on a group's fill (SidebarTree GROUP_FILL): the sidebar's gliding hover box is drawn behind the fill, so such a
 *  row lights itself on hover, the same colour. */
export const InGroupFill = createContext(false);

export function SidebarFooterLink({ label, align = "default", className, children, ...link }: ComponentPropsWithRef<"a"> & { label: string; align?: "default" | "branch" }) {
  const inFill = useContext(InGroupFill);
  const active = link["aria-current"] === "page";
  return (
    <a {...link} className={cx(
      "relative z-10 flex sidebar-row items-center gap-1 rounded-[7px] text-label font-medium transition-colors focus-visible:outline-2 focus-visible:outline-accent motion-reduce:transition-none [@media(pointer:coarse)]:min-h-11",
      align === "branch" ? "sidebar-branch-start pr-2" : "px-2",
      active ? cx(CURRENT_ROW, "text-ink") : "text-ink-3 hover:text-ink-2",
      inFill && !active && "hover:bg-hover",
      className,
    )}>
      <span className="truncate">{label}</span>
      <Icon name="chevronRight" size={11} stroke={2.2} className="shrink-0" />
      {children}
    </a>
  );
}

/** Rows inside the sidebar (data-sidebar-root), where a pointer's hover card (SidebarRowHover) names an Agent's tab; any
 *  other list of rows (the Agents page) has no card, so the row's end names it. */
export const InSidebarRoot = createContext(false);

/** State cards' stripe down a card's side: its state's colour, grey when nothing goes on. */
type Stripe = "needs" | "error" | "working" | "done" | "idle";
const STRIPE: Record<Stripe, string> = { needs: "var(--status-needs)", error: "var(--red)", working: "var(--orange)", done: "var(--green)", idle: "var(--line-strong)" };
function stripeOf(st: string, phase: string, working: boolean): Stripe {
  return phase === "error" ? "error" : st === "needs_you" ? "needs" : st === "working" || working ? "working" : st === "unread" ? "done" : "idle";
}

export const NavRow = memo(function NavRow({ k, reg, hover, active, to, go, icon, navIconUrl, manager, agent, label, badge, badgeTone, badgeLabel, hint, title, onMenu, menuLabel, dot, color }: NavRowProps) {
  const inFill = useContext(InGroupFill);
  // one ref for the row's life, so a re-render does not let go of it and register it again (useGlide's reg)
  const ref = useMemo(() => reg(k), [reg, k]);
  const link = (
    <a
      ref={ref}
      {...(onMenu ? contextMenuProps((at, el) => onMenu(at, el, false)) : {})}
      href={href(to)}
      title={title}
      onClick={go(to)}
      onMouseEnter={() => hover(k)}
      onFocus={() => hover(k)}
      onBlur={() => hover(null)}
      aria-current={active ? "page" : undefined}
      // inside a group's fill the hover fill fades in (150 ms) with the press, instead of snapping
      className={cx("relative z-10 flex w-full items-center gap-2 rounded-[7px] px-2 sidebar-row duration-150 active:scale-[0.98] [@media(pointer:coarse)]:min-h-11", inFill ? "transition-[background-color,transform]" : "transition-transform", active && CURRENT_ROW, inFill && !active && "hover:bg-hover", onMenu && (active ? "pr-8" : "group-hover/row:pr-8"), onMenu && "[@media(hover:none)]:pr-11")}
    >
      <span className={active ? "text-ink" : "text-ink-3"} style={pageIconStyle(color, active)}>
        {agent ? <AgentMark agent={agent} size={14} decorative />
          : <NavPageIcon icon={icon} navIconUrl={navIconUrl} manager={manager} size={14} templateSize={15} stroke={1.8} />}
      </span>
      <span className={cx("min-w-0 flex-1 truncate text-[13px]", active ? "font-medium text-ink" : "text-ink-2")}>{label}</span>
      {dot && <StatusMark state={dot} size="sm" />}
      {hint && <span className="text-[11px] text-ink-3 tabular-nums">{hint}</span>}
      {badge !== undefined && (
        <span className={cx("flex h-4.5 min-w-4.5 shrink-0 items-center justify-center whitespace-nowrap rounded-full px-1 text-[10.5px] font-semibold tabular-nums", BADGE_CLASS[badgeTone ?? "accent"])} style={{ animation: `pop-in 250ms ${EASE} both` }} key={badge}>
          {badgeLabel ? <><span aria-hidden>{badge}</span><span className="sr-only">{badgeLabel}</span></> : badge}
        </span>
      )}
    </a>
  );
  if (!onMenu) return link;
  // the ⋯ shows over the row's end on hover (a pointer); on a touch screen it stays, in the room the row leaves for it
  return (
    <div className="group/row relative">
      {link}
      <button
        type="button"
        aria-label={menuLabel}
        aria-haspopup="menu"
        title={t("sidebar.more")}
        tabIndex={-1}
        onClick={(e) => {
          const box = e.currentTarget.parentElement ?? e.currentTarget;
          onMenu({ anchor: box }, box, true);
        }}
        className="absolute top-1/2 right-1 z-20 hidden size-6 -translate-y-1/2 items-center justify-center rounded-chip text-ink-3 hover:bg-hover-2 hover:text-ink group-hover/row:flex [@media(hover:none)]:right-0 [@media(hover:none)]:flex [@media(hover:none)]:size-11 [@media(hover:none)]:bg-transparent"
      >
        <Icon name="more" size={14} />
      </button>
    </div>
  );
}, sameProps);

type ShellRowProps = {
  k: string;
  reg: RegFn;
  hover: (k: string | null) => void;
  active: boolean;
  to: Route;
  go: GoFn;
  label: string;
  hint?: string;
  title?: string;
  onMenu?: (at: MenuAt, el: HTMLElement, button: boolean) => void;
  menuLabel?: string;
};

/** An active non-Agent shell tab row inside a workspace group. Reserves the exact same leading column width as
 *  SessionRow (`16px` framed terminal mark + `gap-2` + `14px` status-dot slot + `gap-2`) so shell titles and
 *  Agent titles start on the exact same vertical X pixel. */
export const ShellRow = memo(function ShellRow({ k, reg, hover, active, to, go, label, hint, title, onMenu, menuLabel }: ShellRowProps) {
  const ref = useMemo(() => reg(k), [reg, k]);
  const link = (
    <a
      ref={ref}
      {...(onMenu ? contextMenuProps((at, el) => onMenu(at, el, false)) : {})}
      href={href(to)}
      title={title}
      onClick={go(to)}
      onMouseEnter={() => hover(k)}
      onFocus={() => hover(k)}
      onBlur={() => hover(null)}
      aria-current={active ? "page" : undefined}
      data-shell-row={k}
      className={cx(
        "relative z-10 flex w-full items-center gap-2 rounded-[7px] px-2 sidebar-row transition-transform duration-150 active:scale-[0.98] [@media(pointer:coarse)]:min-h-11",
        active && CURRENT_ROW,
        onMenu && (active ? "pr-8" : "group-hover/row:pr-8"),
        onMenu && "[@media(hover:none)]:pr-11",
      )}
    >
      <span
        aria-hidden
        data-shell-mark
        className={cx(
          "inline-flex size-4 shrink-0 items-center justify-center rounded-[3.5px] border border-line bg-inset",
          active ? "text-ink" : "text-ink-3",
        )}
      >
        <Icon name="terminal" size={10} stroke={2} />
      </span>
      <span aria-hidden data-shell-status className="flex size-3.5 shrink-0 items-center justify-center">
        <span className="size-1.5 rounded-full bg-ink-3/50" />
      </span>
      <span className={cx("min-w-0 flex-1 truncate text-meta", active ? "font-medium text-ink" : "text-ink-2")}>{label}</span>
      {hint && <span className={cx("max-w-[72px] min-w-6 shrink-[20] truncate text-[11px] text-ink-3", !active && "group-hover/row:invisible")}>{hint}</span>}
    </a>
  );
  if (!onMenu) return link;
  return (
    <div className="group/row relative">
      {link}
      <button
        type="button"
        aria-label={menuLabel}
        aria-haspopup="menu"
        title={t("sidebar.more")}
        tabIndex={-1}
        onClick={(e) => {
          const box = e.currentTarget.parentElement ?? e.currentTarget;
          onMenu({ anchor: box }, box, true);
        }}
        className={cx(
          "absolute top-1/2 right-1 z-20 size-6 -translate-y-1/2 items-center justify-center rounded-chip text-ink-3 hover:text-ink group-hover/row:flex [@media(hover:none)]:right-0 [@media(hover:none)]:flex [@media(hover:none)]:size-11 [@media(hover:none)]:bg-transparent",
          active ? "flex hover:bg-hover" : "hidden hover:bg-hover-2",
        )}
      >
        <Icon name="more" size={14} />
      </button>
    </div>
  );
}, sameProps);

// The list's one-line notes (loading, no match), as each writes it.
const NOTE = "px-2 py-1 text-label text-ink-3";

// Two shapes as well as two tones, so they tell apart without color: a framed terminal prompt and a window with a title bar.
const SOURCE_ICON = { terminal: { name: "terminal", tone: "text-ink-3" }, desktop: { name: "appWindow", tone: "text-source-desktop" } } as const;

/** Where the agent was opened (#2526), as a mark: a terminal or a desktop app's window in its own color, Lark's mark for a
 *  Lark group (a click opens its Feishu topic). Nothing for other sources. Its name is the tooltip and what a screen reader
 *  reads. At the row's end, so the title starts where an unmarked one does (#3043). */
function SourceTag({ s, className }: { s: Session; className?: string }) {
  const source = sessionSource(s);
  if (!source) return null;
  const label = sourceName(source);
  const mark = source === "feishu" ? <BrandMark brand="lark" size={16} fit="badge" /> : <Icon name={SOURCE_ICON[source].name} size={14} className={SOURCE_ICON[source].tone} />;
  const cls = cx("flex size-4 shrink-0 items-center justify-center", className);
  const ext = source === "feishu" ? externalLink(s) : undefined;
  if (ext) {
    // a link inside the row's link: opened by hand, so the row does not navigate too
    const open = (e: React.SyntheticEvent) => {
      e.preventDefault();
      e.stopPropagation();
      window.open(ext, "_blank", "noopener,noreferrer");
    };
    const title = t("lib-agent-groups.open_feishu_topic");
    return (
      <span data-source={source} role="link" tabIndex={0} title={`${label} · ${title}`} aria-label={`${label} · ${title}`} onClick={open} onKeyDown={(e) => e.key === "Enter" && open(e)} className={cx(cls, "cursor-pointer rounded-[4px] hover:bg-hover-2")}>
        {mark}
      </span>
    );
  }
  return <span data-source={source} role="img" title={label} aria-label={label} className={cls}>{mark}</span>;
}

/** A row's line under its title (rowLine, or draftLine): the red lead, then the words. */
function SecondLine({ line, draft }: { line: { lead?: string; text: string; tone?: "needs" | "reply" }; draft: boolean }) {
  return (
    <span data-row-line data-draft={draft ? "" : undefined} className="truncate text-[11.5px] leading-4 text-ink-3">
      {line.lead && <span className={cx("font-medium", line.tone === "reply" ? "text-green" : "text-status-needs-ink")}>{line.lead}</span>}
      {line.text}
    </span>
  );
}

/** Only unread chats hidden by a fold count here, not Just finished. */
export function UnreadTally({ n }: { n: number }) {
  return n > 0 ? <StateTally chats counts={{ needs_you: 0, working: 0, bg_waiting: 0, unread: n }} /> : null;
}

/** Unread as the rows draw it: a turn a usage limit stopped is drawn seen (it goes on by itself once the limit resets).
 *  A folded Persona chats or Recent heading counts the chats it hides that are (#13425). Just finished is not counted
 *  there, as in the Agents list's folded tally (docs/protocol/agent-states.md "Just finished"). */
export function unreadShown(s: Session): boolean {
  return activityOf(s) === "unread" && !usageLimitLabel(s);
}

/** Reads a parent's folded rows while its row names an unread side session (useChildSessions): they are held for the
 *  row (useHeldSides), each seen by this page's own mark, so the line can name them and a side seen here clears the row
 *  at once. Draws nothing. */
function HoldSides({ mid, sid }: { mid: string; sid: string }) {
  useChildSessions(mid, sid, true);
  return null;
}

/** The line under a parent's title while a side session folded into it has a reply nobody has seen (#13299: the row's
 *  green dot was the side's, and opening the parent never cleared it). It names the most recent such side, "+N" for the
 *  others, and opens it in the parent's Side sessions panel in one click (the side's own link, lib/side-panel.ts), where
 *  it is seen as any chat is. Before the side rows are read (`sides` absent) it only says how many there are. */
function SideUnreadLine({ sides, count, open }: { sides?: readonly Session[]; count: number; open: (side: Session, e: React.MouseEvent) => void }) {
  const first = sides?.[0];
  // in the unread tint, as the dot it explains: told apart from the parent's own words under its title
  const cls = "flex h-4 min-w-0 items-center gap-1 text-submeta leading-4 text-green";
  const mark = <Icon name="sideSessions" size={10} stroke={2.2} className="shrink-0" />;
  if (!first) {
    const words = t("sidebar.side_unread_count", { count });
    return <span data-side-unread="" title={words} className={cls}>{mark}<span className="truncate">{words}</span></span>;
  }
  const name = sessionTitle(first);
  const words = t("sidebar.side_unread", { title: name });
  const rest = sides!.slice(1);
  const hint = [t("sidebar.side_unread_open", { title: name }), rest.length ? t("sidebar.side_unread_also", { titles: formatList(rest.map((w) => sessionTitle(w))) }) : ""].filter(Boolean);
  const go = (e: React.MouseEvent) => {
    // a link inside the row's link: the row does not open the parent as well
    e.stopPropagation();
    open(first, e);
  };
  // the line's own width decides whether the lead fits beside the title (a container, as the row's column can be narrow)
  return (
    <span className="@container/side-line block min-w-0">
      <span
        data-side-unread={first.session_id}
        role="link"
        tabIndex={0}
        title={hint.join("\n")}
        aria-label={[words, ...hint].join(". ")}
        onClick={go}
        onKeyDown={(e) => {
          if (e.key !== "Enter") return;
          e.preventDefault();
          e.stopPropagation();
          e.currentTarget.click();
        }}
        className={cx(cls, "w-fit max-w-full cursor-pointer rounded-[4px] hover:text-ink focus-visible:text-ink")}
      >
        {mark}
        {/* the side's title keeps the room: the lead shows only where both fit (the sentence is in the tooltip and the
            spoken name either way) */}
        <span data-side-lead className="hidden shrink-0 font-medium @[10rem]/side-line:inline">{t("todos.kicker_line", { kicker: t("sidebar.side_unread_kicker") }).trimEnd()}</span>
        <span className="min-w-0 truncate">{name}</span>
        {rest.length > 0 && <span className="shrink-0 tabular-nums">{t("sidebar.side_unread_more", { count: rest.length })}</span>}
      </span>
    </span>
  );
}

// `prefix`: a word before the title (a tab's name, a pane's agent), in `prefixClass`
type SessionRowProps = { menuLabel?: string; /** The mark at the start of a row that does not show its state (a Persona conversation's chat icon), drawn while it neither works nor holds a reply nobody has opened (#5862, #13425). */ icon?: IconName; s: Session; k: string; reg: RegFn; hover: (k: string | null) => void; active: boolean; /** null: a targetless external direction, drawn as the same non-link row. */ to: Route | null; go: GoFn; tab?: boolean; /** Plain space and tab label for older nodes without a tab association. */ tabFallback?: string; label?: string; prefix?: string; prefixClass?: string; /** A conversation a press and hold can move (hold-arrange-trigger.ts): its id on the row. */ arrangeId?: string; hint?: string; /** A lead's hint stays whole when there is room; the title keeps its minimum and the hint truncates first. */ hintFull?: boolean; host?: string; showState?: boolean; showTodoTag?: boolean; onMenu?: RowMenuFn; endRoom?: boolean; /** A lead row whose own conversation is idle while something under it runs (the direction tree's `running`, #6626): draw the working arc anyway (#6230). An own needs-you / unread state still takes precedence. */ workingMark?: boolean;
  /** Pinned directions (#6214): keep the attention count visible on hover, with a separate slot for the menu. */
  keepTrailing?: boolean;
  /** Do not show the hidden raw title under an intentionally substituted label. */
  hideTitleDetail?: boolean;
  /** Optional leading control (such as a direction fold chevron) rendered inside the unified row highlight container. */
  leading?: ReactNode;
  /** Quiet fallback subtitle (e.g. Highlights reason label) shown only when no draft or active rowLine is present. */
  subline?: string;
  /** Session-pinned indicator shown alongside row trailing metadata (used by Highlights). */
  pinned?: boolean;
  /** Disable native anchor/split drag so an outer draggable header owns drag-and-drop reordering. */
  noNativeDrag?: boolean };

// Every sessions push re-renders the sidebar and the Agents list, while lib/sessions-delta.ts keeps the object of each
// session that did not change: a row renders again only when one of its props did. The props compare by identity
// (`go` and the menus are stable), except the route, which the call sites build anew and which is its path (routePath).
function sameProps<P extends { to: Route | null }>(a: P, b: P): boolean {
  const keys = Object.keys(a) as (keyof P)[];
  if (keys.length !== Object.keys(b).length) return false;
  return keys.every((key) => (key === "to" ? (a.to && b.to ? routePath(a.to) === routePath(b.to) : a.to === b.to) : Object.is(a[key], b[key])));
}

/** Base-aware Split Stage route check (supports reverse-proxy sub-paths like `/persona/split` and trailing slashes). */
export function isSplitStagePath(pathname: string, base?: string): boolean {
  return parse(stripBase(pathname, base)).name === "split";
}

export const SessionRow = memo(function SessionRow({ s: row, k, reg, hover, active, to, go, tab, tabFallback, label, prefix, prefixClass, arrangeId, hint, hintFull, host, showState = true, showTodoTag, onMenu, menuLabel = t("sidebar.agent_actions"), endRoom, icon = "chat", workingMark = false, keepTrailing = false, hideTitleDetail, leading, subline, pinned = false, noNativeDrag = false }: SessionRowProps) {
  // a parent of child sessions in its folded state (#5120): one of them waiting makes it need you, one working makes it
  // work; the rows of the paged list come as the hub sends them, the other lists' folded already (lib/folded-rows.ts)
  // its side sessions' part from their rows when an open chat holds them (#7944): a side seen here shows at once
  const sides = useHeldSides(row.machine_id, row.session_id, Boolean(row.children?.sides));
  const given = foldedRow(row, sides && countSides(sides));
  // what it asks you, or what it did, under its title (#3195): no hover or click needed to see why it is red or green;
  // its own card first, else what one of its child sessions asks (the card's home is this row's page). Cards a task's
  // supervisor holds (lib/supervisor-held.ts) are not the user's yet: left out of the line, the count and the dot.
  const { ix, kidCount, ownHeld, heldOnly } = useStore((st) => rowCards(st.interactions, given.machine_id, given.session_id));
  const pendingCount = Math.max(0, (given.pending_interactions ?? 0) - ownHeld) + kidCount;
  // a card answered here takes its red dot and "Has a question" line away at once, not at the hub's next push (#4286)
  const justAnswered = useStore((st) => lastAnsweredAt(st.answered, given.machine_id, given.session_id));
  const pending = useStore((st) => answerPending(st.answered, given.machine_id, given.session_id));
  // seen on this page and not yet recorded by the hub (lib/seen-outbox.ts): the paged list's rows come from the list
  // itself, not the store, so the row holds it seen too; newly launched first-turn sessions stay working across handoff (#12380)
  const seenMark = useStore((st) => st.seen[runtimeIdentity(given)]);
  const launch = useStore((st) => launchForSession(st.launches, given));
  const nowHandoff = Date.now();
  // the page's own mark on the parent clears its own part only: a side session's unread reply keeps it Unread, and its
  // line below says which (#13299). `own`: the row in its own state, as the hub sent it.
  const ownSeen = heldSeen(ownRow(row), seenMark, nowHandoff);
  const readSource = useRowMenuSource(ownSeen);
  const marked = heldSeen(answeredSession(given, Boolean(ix), justAnswered, pending), seenMark, nowHandoff);
  const keptBySide = marked.state !== given.state && activityOf(given) === "unread" && foldedStateWith(ownSeen, sides && countSides(sides)) === "unread";
  const base = heldLaunchWorking(keptBySide ? { ...marked, state: "unread" } : marked, launch, nowHandoff);
  const s = !base.view && heldOnly && stateOf(base) === "needs_you" ? { ...base, state: "working" as const, pending_interactions: 0 } : base;
  const preferTab = useHerdrTabName();
  const title = sessionTitle(s, preferTab);
  const displayTitle = label ?? title;
  const st = activityOf(s);
  // The mark draws the activity, which tells Unread, Just finished and Awaiting reply apart within `done`; an `error`
  // phase (a refused start, a usage limit, an interrupted session) has no activity of its own, so it draws the phase.
  const phase = stateOf(s);
  // Awaiting Reply (#5096): seen, but it asked you something you have not answered
  const awaiting = useStore((x) => awaitsReply(s, x.mutes));
  // Just finished (#9751): done before you looked, less than three hours ago
  const finished = useStore((x) => justFinished(s, x.mutes));
  // A Persona conversation's row (showState off) keeps its chat icon at rest; the same slot draws its mark while it works
  // (#5862) and while it holds a reply nobody has opened (#13425): Unread's glowing dot, with the Agent rows' unread
  // weight on its title, or Just finished's plain one. Opening the chat takes it away at once: viewSession marks it
  // seen, and the seen outbox (heldSeen above) keeps it so until the hub has it.
  const unread = !showState && unreadShown(s);
  const unseen = unread || (!showState && finished);
  // A lead row whose own conversation is idle while something under it runs (the tree's `running`: an Agent at work,
  // #6626) carries the working arc anyway (#6230). Its own needs-you, working or Unread state still wins, as iOS's
  // RowStateMark has it; Just finished, ranked after Working, gives way to the arc. Agent rows (showState) keep their
  // own state.
  const leadActive = workingMark && !showState && st !== "working" && st !== "needs_you" && !unread;
  // where it was opened, marked at the row's end: not on a tab with several panes (endRoom), where a herdr tab is a
  // terminal by definition, each pane's row under it says so, and the mark's room is the title's
  const source = showState && !s.assistant && !endRoom ? sessionSource(s) : undefined;
  // a Persona conversation the hub opened by itself (#3758, #5195): what opened it, in the source mark's place
  const origin = source ? undefined : autoOrigin(s);
  const hasTabAssociation = !!(s.slot_id?.trim() || s.tab_id?.trim());
  const primaryTab = sessionDisplayTab(s, preferTab);
  const associatedTab = hasTabAssociation && !primaryTab ? tabLabel(s) : "";
  // A structural tab row keeps its old plain-text fallback.
  const structuralTabHint = !hasTabAssociation && tabFallback || (tab && !primaryTab ? tabLabel(s) : "");
  // the tab an Agent is associated with is in the sidebar's hover card, not the row's end: capped beside the source mark
  // it only ever read as one character and an ellipsis ("标…"), and it took the title's room. Lists without the card
  // (the Agents page, wide) keep it at the end.
  const hoverCard = useContext(InSidebarRoot);
  const tabIdentity = associatedTab && !hoverCard ? t("sidebar.tab_named", { label: associatedTab }) : "";
  const tail = [hintFull ? hint : "", tabIdentity || structuralTabHint].filter(Boolean).join(" · ");
  // Settings › Appearance › show details on agent rows (#2430): a second line under an agent's title — folder · model · context · age
  const details = useAgentDetails();
  const withDetail = details && showState && !s.assistant;
  // The row ends in when it last moved (<When>, which keeps its own clock) unless something waits on you there; the
  // detail line then leaves its age out rather than say the same thing twice.
  const endsInTime = showState && !s.assistant && pendingCount === 0 && !awaiting && !!s.updated_at;
  // The clock only updates rows with time-sensitive inline details or active work.
  const showsAge = withDetail && !!s.updated_at && !endsInTime;
  const now = useNow(60_000, showsAge || runningWorkflows(s).length > 0 || s.turn_error_kind === "usage_limit" || Boolean(s.background_stalled_since));
  // background commands that look stuck (#13744): it is still Working, the row says they are quiet
  const stall = showState && !s.assistant ? backgroundStall(s, now) : null;
  // a logical conversation's input that has not gone in (#17431): said on its row, never an idle row that swallowed it
  const delivery = deliverySummary(s.undelivered);
  const undelivered = delivery.expired.length
    ? { expired: true, text: t("sidebar.undelivered_expired", { count: delivery.expired.length }) }
    : delivery.waiting ? { expired: false, text: t("sidebar.undelivered_waiting", { count: delivery.waiting }) } : null;
  const detail = withDetail ? rowDetail(s, now, { age: !endsInTime }) : [];
  const workflow = showState && !s.assistant && st !== "offline" ? workflowShortLine(s) : "";
  const workflowTitle = workflow ? workflowLine(s, now) : "";
  // its own task list (#5302): 3/5 · the step in progress
  const plan = showState && !s.assistant && st !== "offline" && planInRow(s, st === "working") ? planLine(s) : "";
  // Unified parent-row subagent rollup (#27, Principle 4): waiting children > running subagents > quiet.
  // Clear an optimistic needs_you count once answered locally so the subtitle stays aligned with the status mark.
  const rollupSource = s !== given && st !== "needs_you" && s.children?.needs_you
    ? { ...s, children: { ...s.children, needs_you: 0 } }
    : s;
  const rollup = showState && !s.assistant ? childRollup(rollupSource) : null;
  const childLine = rollup
    ? t(rollup.kind === "needs_you" ? "sidebar.subagents_need_you" : "sidebar.subagents_running", { count: rollup.count })
    : "";
  const openSubagents = useCallback((e: React.MouseEvent) => {
    if (!to || e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
    e.stopPropagation();
    rememberSessionRow(row);
    askOverviewSubagents(row.machine_id, row.session_id);
    go(to)(e);
  }, [row, go, to]);
  // Rows with an in-flow leading disclosure or trailing menu share one highlight container so active and hover pills
  // cleanly wrap the chevron, row content and ⋯ action together instead of splitting them into separate pieces.
  const unified = keepTrailing || Boolean(leading);
  const overlayMenu = Boolean(onMenu) && !unified;
  // what sits at the row's end steps aside only for an overlay hover ⋯; menu-less rows, in-flow menus and the open row keep it visible
  const aside = overlayMenu && !active ? "group-hover/row:invisible" : undefined;
  // A 常驻 row's counts stay on screen while the ⋯ fades in beside them (#6214).
  const hintAside = keepTrailing ? undefined : aside;
  // Behind a prefix or beside a lead's full hint, the title keeps room for a few characters: secondary text gives way first.
  const titleMin = prefix || (hintFull && tail) ? ROW_TITLE_MIN : "min-w-0";
  // The tab's name gives way before the session title does.
  const titleFirst = tail ? "basis-auto" : undefined;
  const heldCards = heldOnly || (s.view?.reason?.kind === "cards" && s.view.reason.held);
  const result = pendingCount > 0 && st === "needs_you" && !heldCards && s.unseen_result;
  const stateMark = <StatusMark state={leadActive ? "working" : phase === "error" ? "error" : usageLimitLabel(s) && st === "unread" ? "idle" : st} awaiting={awaiting} finished={finished} waiting={backgroundWaiting(s)} />;
  const pendingLabel = pendingCount > 0 ? stateCount("needs_you", pendingCount) : "";
  const pendingBadge = pendingCount > 0 && (
    <span title={pendingLabel} className={cx("flex h-4 min-w-4 shrink-0 items-center justify-center rounded-full bg-field px-1 text-[10px] font-semibold text-status-needs-ink tabular-nums", aside)}>
      <span aria-hidden>{pendingCount}</span><span className="sr-only">{pendingLabel}</span>
    </span>
  );
  // an Agent's own row (not a Persona chat's): the one-line list of the phone's Compact List
  const thin = showState && !s.assistant;
  // the row style the list is drawn in (#18851): the one-line list, or the phone's other three for an Agent's row
  const chosenStyle = useAgentRowStyle();
  const style = thin ? chosenStyle : "list";
  const preview = style === "list" ? "" : (s.last_text ?? "").replace(/\s+/g, " ").trim();
  // a Persona chat's row (the sidebar's chat mark, the same on every row): no mark before its title, its working arc or
  // unread dot at the end as an Agent row's state
  const chatRow = !showState && icon === "chat";
  const execMachine = useStore((st) =>
    chatRow && isSwitchedMachine(s, st.assistant?.machine_id) ? machineWithHub(executionMachineId(s), st.machines) : "",
  );
  // a tab's name or a pane's code (#2, perf) after the title, not before it: the title is what a row is read by. A long
  // title no longer squeezes the name away (the owner, 2026-12-02): the name keeps its width up to 40% of the line,
  // truncated past that, and the title gives way
  const after = prefix ? <span className={cx(prefixClass, "shrink-0")} style={{ maxWidth: "40%" }}>{prefix}</span> : null;
  // one ref per key, so letting go takes out only this row's entry (keyedRefs)
  const regRow = useMemo(() => reg(k), [reg, k]);
  // words left unsent in its box, once you are not in it (#5568): in place of what it asks or did
  const draft = draftLine(useLeftDraft(`${given.machine_id}/${given.session_id}`));
  // a side session folded into it with a reply nobody has seen (#13299): named under the title while the row shows
  // Unread, read for the row while the hub's rollup or the held rows say there is one (HoldSides: kept while the hub still
  // counts it, so a side seen here does not drop the rows and bring the hub's count back for a moment)
  const sideWatch = showState && !s.assistant && to !== null;
  const hubUnread = sideWatch ? hubSides(given)?.unread ?? 0 : 0;
  const sidesUnread = useMemo(() => (sides ? unreadSides(sides) : undefined), [sides]);
  const holdSides = sideWatch && (hubUnread > 0 || (sidesUnread?.length ?? 0) > 0);
  const sideCount = sidesUnread ? sidesUnread.length : hubUnread;
  const sideLine = holdSides && st === "unread" && sideCount > 0;
  // only its sides are unread: what it did itself was seen, so its own last words do not stand under the green dot
  const sideOnly = sideLine && activityOf(ownSeen) !== "unread";
  const openSide = useCallback((side: Session, e: React.MouseEvent) => {
    if (!to || e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
    rememberSessionRow(row);
    rememberSessionRow(side);
    askSide(row.machine_id, row.session_id, side.session_id);
    go(to)(e);
  }, [row, go, to]);
  const stateLine = showState && !s.assistant && !sideOnly ? rowLine(s, ix, awaiting, finished) : undefined;
  const quietState = s.view?.reason?.kind === "seen" || s.view?.reason?.kind === "not_running";
  const line = draft ?? (subline && quietState ? { text: subline } : stateLine ?? (subline ? { text: subline } : undefined));
  // ultracode on (#3428): the workflow mark in the AI colour right after the title; a row without it is drawn as before.
  // Not on an offline row: the node keeps the last value it saw after the process is gone, and a resume starts it off.
  const ultra = showState && ultracodeMarkShown(s);
  const RowTag = to ? "a" : "div";
  const inFill = useContext(InGroupFill);
  const destination = to ? {
    href: href(to),
    onClick: (event: React.MouseEvent) => {
      rememberSessionRow(row);
      if (!row.assistant) recordSmartSessionFocus(row.machine_id, row.session_id);
      // While on Split Stage (/split), a plain click opens or focuses the session inside the active split pane
      // instead of kicking the user out of Split Stage (still running useGo's drawer-close callback on narrow screens);
      // Cmd/Ctrl/Shift+Click still opens the full single-chat page.
      if (
        !row.assistant &&
        typeof window !== "undefined" &&
        isSplitStagePath(window.location.pathname)
      ) {
        go(to, () => {
          void import("../lib/split-stage").then((m) =>
            m.openInFocusedOrEmptySplitPane({ mid: row.machine_id, sid: row.session_id }),
          );
          return true;
        })(event);
        return;
      }
      go(to)(event);
    },
  } : {};
  const splitDragProps = !noNativeDrag && !row.assistant && to ? {
    draggable: true,
    onDragStart: (event: React.DragEvent) => {
      startSplitDrag(
        { kind: "session", mid: row.machine_id, sid: row.session_id, title: displayTitle },
        event.dataTransfer,
      );
    },
    onDragEnd: () => {
      endSplitDrag();
    },
  } : noNativeDrag ? { draggable: false } : {};
  const link = (
    <RowTag
      ref={unified ? undefined : regRow}
      {...destination}
      {...splitDragProps}
      data-arrange-row={arrangeId}
      // right click (at the pointer), the menu key and Shift+F10 (beside the row): the row's menu, the same as its ⋯
      {...(onMenu ? contextMenuProps((at, el) => onMenu(s, el, at, readSource)) : {})}
      {...sidebarRowHover(() => ({
        title: displayTitle, session: s, titleDetail: hideTitleDetail ? undefined : displayTitle !== title ? title : sessionTitleDetail(s, preferTab),
        draft, working: leadActive, tab: associatedTab || structuralTabHint,
      }))}
      onMouseEnter={unified ? undefined : () => hover(k)}
      onFocus={unified ? undefined : () => hover(k)}
      onBlur={unified ? undefined : () => hover(null)}
      aria-current={active ? "page" : undefined}
      // a touch screen: rows a finger can hit (44), and room at the end for the ⋯ that is always there; the open row
      // keeps its ⋯ too, so it has room for it
      className={cx(
        "relative z-10 flex w-full gap-2 rounded-[7px] sidebar-row duration-150 active:scale-[0.98] [@media(pointer:coarse)]:min-h-11",
        // inside a group's fill the hover fill fades in (150 ms) with the press, instead of snapping
        inFill ? "transition-[background-color,transform]" : "transition-transform",
        unified ? (leading ? "pl-1" : "pl-0") : "px-2",
        style === "list" ? "items-center" : "items-start py-1.5",
        style === "cards" && "rounded-[9px] pl-3.5 shadow-hairline",
        style === "cards" && !active && "bg-surface",
        !unified && active && CURRENT_ROW,
        !unified && inFill && !active && !onMenu && "hover:bg-hover",
        // room for "N agents" and the ⋯ beside it (instead of the ⋯'s own)
        endRoom ? "pr-[108px] [@media(hover:none)]:pr-[120px]" : keepTrailing
          // the ⋯ is an in-flow slot of its own, so the anchor itself leaves no room for an overlay
          ? "pr-1 [@media(hover:none)]:pr-1"
          : unified
            ? "pr-0"
            : cx(onMenu && (active ? "pr-8" : "group-hover/row:pr-8"), onMenu && "[@media(hover:none)]:pr-11"),
      )}
    >
      {/* the coding Agent's bare colored mark + bottom-right cutout hosting engine badge, before its state */}
      {/* an Agent's row is one line, as the phone's Compact List: its coding agent's mark, its state, the title, then the
          time; a row without the agent's mark keeps the state in its own slot at the start */}
      {style === "cards" && <span aria-hidden className="absolute inset-y-2 left-1 w-1 rounded-full" style={{ background: STRIPE[stripeOf(st, phase, leadActive)] }} />}
      {style === "avatar" ? (
        <span className="relative mt-0.5 flex shrink-0">
          <CodingAgentAvatar session={s} size={28} markSize={26} ring="canvas" />
          <span className="absolute -top-1 -left-1 flex rounded-full bg-canvas p-px">{stateMark}</span>
        </span>
      ) : thin ? (
        <>
          <CodingAgentAvatar session={s} size={16} markSize={15} ring="canvas" />
          {/* the state right after the agent's mark, before the title (the phone's row, Mail's unread dot): read down
              the left edge, and never under the ⋯. Nothing to do is the grey dot; an Agent waiting on your reply is grey
              here too and says "Awaiting reply" in green at the row's end, as the phone does, so it never reads as unread */}
          <span className="flex size-3.5 shrink-0 items-center justify-center">{stateMark}</span>
        </>
      ) : chatRow ? (
        // a Persona chat's row reads as an Agent's without the brand mark: its state first (working, unread, else the
        // grey dot), the title, then when it last moved
        <span className="flex size-3.5 shrink-0 items-center justify-center">{result ? <UnseenResultMark /> : st === "working" || unseen || leadActive ? stateMark : <StatusMark state="idle" />}</span>
      ) : (
        <span className="flex size-3.5 shrink-0 items-center justify-center">{showState || st === "working" || unseen || leadActive ? stateMark : <Icon name={icon} size={12} className="text-ink-3" />}</span>
      )}
      {/* with the mark, the title sits in the column whether a second line shows or not: the same element through a
          workflow's start and end, so the mark does not fade in again */}
      {holdSides && <HoldSides mid={row.machine_id} sid={row.session_id} />}
      {ultra || detail.length > 0 || stall || undelivered || style !== "list" || (thin && subline) || !thin && (workflow || line || sideLine || childLine || plan) ? (
        <span className={cx("flex flex-1 flex-col", titleMin, titleFirst)}>
          {ultra ? (
            <span className="flex min-w-0 items-center gap-1">
              <span className={cx("min-w-0 truncate text-[13px]", active ? "font-medium text-ink" : "text-ink-2", st === "unread" && !active && !usageLimitLabel(s) && "font-medium text-ink")}>
                {displayTitle}
              </span>
              <UltraMark size={10} />
              {after}
            </span>
          ) : (
            <span className="flex min-w-0 items-baseline gap-1.5">
              <span className={cx("min-w-0 truncate text-[13px]", active ? "font-medium text-ink" : st === "offline" ? "text-ink-3" : "text-ink", (st === "unread" && !usageLimitLabel(s) || st === "needs_you") && !active && "font-medium text-ink")}>
                {displayTitle}
              </span>
              {after}
            </span>
          )}
          {/* Two lines and State cards: one line of what it last said; Avatar: two, then where it runs */}
          {preview && <span className={cx("text-submeta leading-4 text-ink-3", style === "avatar" ? "line-clamp-2" : "truncate")}>{preview}</span>}
          {style === "avatar" && (s.space_name || s.cwd) && <span className="truncate text-submeta leading-4 text-ink-3">{spaceLabel(s) || baseName(s.cwd)}</span>}
          {/* one line per Agent: what it said, a question's lead, side sessions and sub-agents are in its hover card; what
              went wrong (a stall, an undelivered message) and the details asked for in Settings still show */}
          {/* a one-line row keeps only a line its list asks for (Highlights' reason) */}
          {(!thin || subline) && line && <SecondLine line={line} draft={!!draft} />}
          {!thin && sideLine && <SideUnreadLine sides={sidesUnread} count={sideCount} open={openSide} />}
          {!thin && rollup && childLine && (
            <span
              data-children-line={rollup.kind}
              role={to ? "link" : undefined}
              tabIndex={to ? 0 : undefined}
              title={`${childLine} · ${t("chat-chatview.session_overview")}`}
              onClick={to ? openSubagents : undefined}
              onKeyDown={to ? (e) => {
                if (e.key !== "Enter") return;
                e.preventDefault();
                e.stopPropagation();
                e.currentTarget.click();
              } : undefined}
              className={cx(
                "flex h-4 w-fit max-w-full min-w-0 items-center gap-1 rounded-[4px] text-submeta leading-4 whitespace-nowrap",
                rollup.kind === "needs_you" ? "font-medium text-status-needs-ink" : "text-ink-3",
                to && "cursor-pointer hover:text-ink focus-visible:text-ink",
              )}
            >
              {rollup.kind === "needs_you"
                ? <Icon name="agent" size={10} stroke={2.2} className="shrink-0" />
                : <StatusMark state="working" size="sm" label={false} />}
              <span className="truncate tabular-nums">{childLine}</span>
            </span>
          )}
          {stall && (
            <span data-bg-stalled title={stall.title} className="flex h-4 min-w-0 items-center gap-1 text-submeta leading-4 text-ink-3">
              <Icon name="clock" size={10} stroke={2.2} className="shrink-0" />
              <span className="truncate">{stall.text}</span>
            </span>
          )}
          {undelivered && (
            <span data-undelivered-line={undelivered.expired ? "expired" : "waiting"} role={undelivered.expired ? "alert" : "status"} title={undelivered.text}
              className={cx("flex h-4 min-w-0 items-center gap-1 text-submeta leading-4", undelivered.expired ? "font-medium text-red" : "text-orange")}>
              <Icon name={undelivered.expired ? "warning" : "clock"} size={10} stroke={2.2} className="shrink-0" />
              <span className="truncate tabular-nums">{undelivered.text}</span>
            </span>
          )}
          {!thin && plan && (
            <span data-plan-line title={planLabel(s)} aria-label={planLabel(s)} className="flex h-4 min-w-0 items-center gap-1 text-[11px] leading-4 text-ink-3">
              <Icon name="list" size={10} stroke={2.2} className="shrink-0" />
              <span className="truncate tabular-nums">{plan}</span>
            </span>
          )}
          {/* one line high: a piece that does not fit wraps out of sight instead of squeezing the others */}
          {!thin && workflow && (
            <span data-workflow-line title={workflowTitle} aria-label={workflowTitle} className="flex h-4 min-w-0 items-center gap-1 text-[11px] leading-4 text-ai">
              <Icon name="workflow" size={10} stroke={2.2} className="shrink-0" />
              {/* its count rolls to the new one (#3434); the name and phase fade in when they change */}
              <span className="truncate tabular-nums"><Rolling value={workflow} /></span>
            </span>
          )}
          {detail.length > 0 && <span className="flex h-4 min-w-0 flex-wrap gap-x-1 overflow-hidden whitespace-nowrap text-submeta leading-4 text-ink-3">
            {detail.map((d, i) => (
              <span key={i} title={d.title} className={cx("flex shrink-0 items-center gap-1 tabular-nums", d.danger ? "font-medium text-orange" : d.warn && "font-medium text-orange")}>
                {i > 0 && <span aria-hidden="true">·</span>}
                {d.usage && <ContextUsageBar usage={d.usage} className="h-1 w-5" />}
                {d.text}
              </span>
            ))}
          </span>}
        </span>
      ) : keepTrailing ? (
        // a lead's name reads as a row, even with nothing second to say: the ⋯'s reserved slot must not take the title's
        // place. Drawn here, in place of the plain title, so the name shows once (it was drawn twice, "Per… Per…"). An
        // unread reply takes the Agent rows' unread weight (#13425)
        <span className={cx("flex-1 truncate text-meta", titleMin, titleFirst, active || unread ? "font-medium text-ink" : "text-ink-2")}>
          {displayTitle}
        </span>
      ) : after ? (
        <span className={cx("flex flex-1 items-baseline gap-1.5", titleMin, titleFirst)}>
          <span className={cx("min-w-0 truncate text-meta", active ? "font-medium text-ink" : st === "offline" ? "text-ink-3" : "text-ink", ((st === "unread" && !usageLimitLabel(s)) || st === "needs_you") && !active && "font-medium text-ink")}>
            {displayTitle}
          </span>
          {after}
        </span>
      ) : (
        <span className={cx("flex-1 truncate text-meta", titleMin, titleFirst, active ? "font-medium text-ink" : st === "offline" ? "text-ink-3" : "text-ink", ((st === "unread" && !usageLimitLabel(s)) || st === "needs_you") && !active && "font-medium text-ink")}>
          {displayTitle}
        </span>
      )}
      {host && <span className={cx("shrink-0 rounded bg-hover px-1 text-[10px] leading-4 text-ink-3", aside)}>{host}</span>}
      {showTodoTag && !thin && s.todo && (
        <span
          className={cx("flex shrink-0 items-center justify-center rounded bg-hover px-1 py-0.5 text-ink-3", aside)}
          title={t("sidebar.todo_tag", { title: s.todo.title })}
          aria-label={t("sidebar.todo_tag", { title: s.todo.title })}
        >
          <Icon name="todo" size={10} stroke={2} />
        </span>
      )}
      {pinned && <Icon name="pin" size={10} stroke={2} className={cx("shrink-0 text-ink-3", aside)} />}
      {execMachine && (
        <span
          data-execution-machine={s.execution_machine_id}
          title={t("chat-chatview.running_on_computer", { computer: execMachine })}
          className={cx("max-w-24 shrink-0 truncate rounded-full bg-field px-1.5 py-0.5 text-label text-ink-3", aside)}
        >
          {execMachine}
        </span>
      )}
      {origin && <OriginMark origin={origin} size={16} className={aside} session={s} />}
      {/* the row's ⋯ takes the end on hover: what is there steps aside instead of showing half under it */}
      {tail && <span className={cx(hintFull ? "min-w-0 shrink-[20] truncate tabular-nums" : "max-w-[72px] min-w-6 shrink-[20] truncate", "text-[11px] text-ink-3", hintAside)}>{tail}</span>}
      {/* the row's end says one thing (S-D4): what waits on you when something does (a count, or Awaiting reply, its mark the
          same green), else when it last moved, by the one time rule (<When>, DESIGN_SYSTEM.md "5.8 Times": "Just now",
          minutes, hours within today, the date before it; the exact time on hover), as the phone's list does;
          a Lark group or desktop app keeps its mark, which opens where it came from, while a terminal (most rows) needs none */}
      {source && source !== "terminal" && pendingCount === 0 && <SourceTag s={s} className={aside} />}
      {thin && awaiting && pendingCount === 0 && <span className={cx("shrink-0 whitespace-nowrap text-submeta font-medium text-green", aside)}>{stateName("awaits_reply")}</span>}
      {endsInTime && <When at={s.updated_at} className={cx("shrink-0 whitespace-nowrap text-submeta text-ink-3", aside)} />}
      {!chatRow && result ? (
        <span className={cx("inline-flex shrink-0 items-center gap-1", aside)}>
          <UnseenResultMark small />
          {pendingBadge}
        </span>
      ) : pendingBadge}
      {chatRow && !tail && s.updated_at && <When at={s.updated_at} className={cx("shrink-0 whitespace-nowrap text-submeta text-ink-3", aside)} />}
    </RowTag>
  );
  // 常驻 rows keep their counts on hover (#6214): the ⋯ lives in a reserved end slot that fades in instead of an
  // absolute button covering the row's words. Other rows keep the overlay they always had.
  const menuButton = (inFlow: boolean) => (
    <button
      type="button"
      aria-label={menuLabel}
      aria-haspopup="menu"
      title={t("sidebar.more")}
      tabIndex={-1}
      onClick={(e) => onMenu!(s, e.currentTarget.parentElement ?? e.currentTarget, undefined, readSource)}
      className={inFlow
        ? cx("touch-hit relative z-20 flex size-(--sidebar-inline-menu-size) shrink-0 items-center justify-center self-center rounded-[5px] text-ink-3 transition-[opacity,background-color,color] hover:text-ink",
          active ? "opacity-100 hover:bg-hover" : "opacity-0 group-hover/row:opacity-100 focus-visible:opacity-100 hover:bg-hover-2 [@media(hover:none)]:opacity-100")
        : cx("absolute top-1/2 right-1 z-20 size-6 -translate-y-1/2 items-center justify-center rounded-chip text-ink-3 hover:text-ink group-hover/row:flex [@media(hover:none)]:right-0 [@media(hover:none)]:flex [@media(hover:none)]:size-11 [@media(hover:none)]:bg-transparent", active ? "flex hover:bg-hover" : "hidden hover:bg-hover-2")}
    >
      <Icon name="more" size={14} />
    </button>
  );
  if (unified) {
    return (
      <div
        ref={regRow}
        data-sidebar-trailing={keepTrailing ? (onMenu ? "menu" : "plain") : undefined}
        onMouseEnter={() => hover(k)}
        onFocus={() => hover(k)}
        onBlur={(e) => { if (!e.currentTarget.contains(e.relatedTarget as Node | null)) hover(null); }}
        className={cx(
          "group/row relative z-10 flex w-full items-center rounded-[7px]",
          leading ? "pl-1.5" : "pl-2",
          onMenu ? "pr-1.5" : "pr-2",
          active && CURRENT_ROW,
          inFill && "transition-colors",
          inFill && !active && "hover:bg-hover",
        )}
      >
        {leading}
        <span className="min-w-0 flex-1">{link}</span>
        {onMenu && menuButton(true)}
      </div>
    );
  }
  if (!onMenu) return link;
  return (
    <div className={cx("group/row relative rounded-[7px]", inFill && "transition-colors", inFill && !active && "hover:bg-hover")}>
      {link}
      {menuButton(false)}
    </div>
  );
}, sameProps);

// Personal agents: the Lark gateway's personal agents with a view menu (group / sort / show), a search field, pins and custom
// sections — the prefs live on the hub so iOS sees the same pins.
type MenuPage = "root" | "group" | "sort" | "show";
function agentViewItems(page: MenuPage, setPage: (p: MenuPage) => void, p: AgentPrefs, providers: string[]): MenuItem[] {
  const v = viewOf(p);
  const back: MenuItem = { key: "back", label: t("sidebar.back"), keepOpen: true, onSelect: () => setPage("root") };
  if (page === "group")
    return [back, ...(Object.keys(GROUP_LABEL) as GroupBy[]).map((g, i) => ({ key: g, label: GROUP_LABEL[g], divider: i === 0, checked: v.group === g, onSelect: () => updateAgentPrefs((x) => setView(x, { group: g })) }))];
  if (page === "sort")
    return [back, ...(Object.keys(SORT_LABEL) as SortBy[]).map((s, i) => ({ key: s, label: SORT_LABEL[s], divider: i === 0, checked: v.sort === s, onSelect: () => updateAgentPrefs((x) => setView(x, { sort: s })) }))];
  if (page === "show")
    return [
      back,
      ...(Object.keys(SHOW_LABEL) as ShowMode[]).map((s, i) => ({ key: s, label: SHOW_LABEL[s], divider: i === 0, checked: v.show === s, keepOpen: true, onSelect: () => updateAgentPrefs((x) => setView(x, { show: s })) })),
      ...providers.map((pr, i) => ({ key: `p:${pr}`, label: providerLabel(pr), hint: i === 0 ? t("sidebar.sources") : undefined, divider: i === 0, checked: !v.providers.length || v.providers.includes(pr), keepOpen: true, onSelect: () => updateAgentPrefs((x) => (viewOf(x).providers.length ? toggleProvider(x, pr) : setView(x, { providers: providers.filter((y) => y !== pr) }))) })),
    ];
  const showHint = v.show !== "all" ? SHOW_LABEL[v.show] : v.providers.length ? t("sidebar.source_count", { count: v.providers.length }) : SHOW_LABEL.all;
  return [
    { key: "group", label: t("sidebar.group_by"), hint: GROUP_LABEL[v.group], submenu: true, onSelect: () => setPage("group") },
    { key: "sort", label: t("sidebar.sort_by"), hint: SORT_LABEL[v.sort], submenu: true, onSelect: () => setPage("sort") },
    { key: "show", label: t("sidebar.show"), hint: showHint, submenu: true, onSelect: () => setPage("show") },
    {
      key: "section",
      label: t("sidebar.new_group"),
      icon: "plus",
      divider: true,
      onSelect: () => {},
      // the row turns into the name's input (Enter adds the group, Esc leaves it), not the browser's prompt()
      rename: { value: "", placeholder: t("sidebar.group_name"), commit: (name) => updateAgentPrefs((x) => addSection(x, name)) },
    },
    { key: "reset", label: t("sidebar.reset_view"), divider: true, disabled: isDefaultView(p), onSelect: () => updateAgentPrefs(resetView) },
    { key: "all", label: t("sidebar.view_all"), onSelect: () => navigate({ name: "agents" }) },
  ];
}


// Row actions (⋯ and right click): pin, move to a custom section, remove a section, remove from the list.
function agentRowItems(s: AgentSession, p: AgentPrefs): MenuItem[] {
  const pinned = p.pins.includes(s.id);
  const cur = p.assign[s.id];
  return [
    { key: "pin", label: pinned ? t("sidebar.unpin") : t("sidebar.pin"), icon: "pin", onSelect: () => updateAgentPrefs((x) => togglePin(x, s.id)) },
    ...p.sections.map((sec, i) => ({ key: `sec:${sec.id}`, label: t("sidebar.move_to_group", { name: sec.name }), divider: i === 0, checked: cur === sec.id, onSelect: () => updateAgentPrefs((x) => assignSection(x, s.id, cur === sec.id ? null : sec.id)) })),
    ...(cur ? [{ key: "unsec", label: t("sidebar.remove_from_group"), onSelect: () => updateAgentPrefs((x) => assignSection(x, s.id, null)) }] : []),
    { key: "hide", label: t("lib-agents.remove"), icon: "archive", divider: true, onSelect: () => void removeAgentSession(s, personalHideDeps) },
  ];
}

// memoized: its props are stable (reg, hover, go) or a string, and it reads the agents from their own store, so a
// sessions push does not reach it
const personalIdentity = (s: AgentSession) => s.id;
export const PersonalAgents = memo(function PersonalAgents(props: { reg: RegFn; hover: (k: string | null) => void; activeKey: string; go: GoFn }) {
  const bounded = useStore((s) => s.features.includes(SESSIONS_LIST_FEATURE));
  const { loaded, sources } = useAgentList();
  // Keep the subscription mounted while hidden so setup changes can reveal the section without a reload.
  if (!loaded || !sources?.length || sources.some((s) => !s.enabled || ["missing", "disabled", "no_accounts"].includes(s.setup ?? "") || s.accounts?.length === 0)) return null;
  return bounded ? <BoundedPersonalAgents {...props} /> : <LegacyPersonalAgents {...props} />;
});

function BoundedPersonalAgents({ reg, hover, activeKey, go }: { reg: RegFn; hover: (k: string | null) => void; activeKey: string; go: GoFn }) {
  const prefs = useAgentPrefs();
  const [rowMenu, setRowMenu] = useState<{ s: AgentSession; el: HTMLElement } | null>(null);
  const onMenu = useCallback((s: AgentSession, el: HTMLElement) => setRowMenu({ s, el }), []);
  const [folded, toggle] = useFolded("personal-agents", false, { holds: activeKey.startsWith("a:") });
  const page = useSyncExternalStore(personalSessions.subscribe, personalSessions.getSnapshot, personalSessions.getSnapshot);
  const going = useGoingIds();
  const accounts = useAccountGroups();
  if (!page.loaded || !page.rows.some((s) => !going.has(s.id))) return null;
  return <Section top title={t("sidebar.personal_agents")} folded={folded} onToggle={toggle} right={<GroupCount n={page.total} label={t("sidebar.agent_count", { count: page.total })} />}>
    {!folded && <PagedSessionList root={personalSessions} path="/agents/sessions" identity={personalIdentity} compare={personalOrder} event="agents" personal label={accounts.label} accountMark={accounts.accountMark}
      renderRow={(s) => (going.has(s.id) ? null : <AgentRow s={s} reg={reg} hover={hover} active={activeKey === `a:${s.id}`} go={go} pinned={prefs.pins.includes(s.id)} onMenu={onMenu} />)} />}
    {rowMenu && <Menu anchor={rowMenu.el} onClose={() => setRowMenu(null)} align="right" width={200} items={agentRowItems(rowMenu.s, prefs)} />}
  </Section>;
}

const LegacyPersonalAgents = memo(function LegacyPersonalAgents({ reg, hover, activeKey, go }: { reg: RegFn; hover: (k: string | null) => void; activeKey: string; go: GoFn }) {
  const { sessions: listed, loaded, error } = useAgentList();
  // a row removed here leaves at once, before the hub's re-pull
  const going = useGoingIds();
  const sessions = useMemo(() => (going.size ? listed.filter((s) => !going.has(s.id)) : listed), [listed, going]);
  const [retrying, setRetrying] = useState(false);
  const retry = async () => {
    if (retrying) return;
    setRetrying(true);
    try {
      await refreshAgentSessions();
    } finally {
      setRetrying(false);
    }
  };
  const prefs = useAgentPrefs();
  const [folded, toggle] = useFolded("personal-agents", false, { holds: activeKey.startsWith("a:") });
  const [q, setQ] = useState("");
  const [searching, setSearching] = useState(false);
  const [all, setAll] = useState<Record<string, boolean>>({});
  const menu = useMenu();
  const [page, setPage] = useState<MenuPage>("root");
  const [rowMenu, setRowMenu] = useState<{ s: AgentSession; el: HTMLElement } | null>(null);
  // the same function on every render, so the memoized rows skip a re-render
  const onRowMenu = useCallback((s: AgentSession, el: HTMLElement) => setRowMenu({ s, el }), []);
  if (!loaded || !sessions.length) return null;
  const groups = arrangeSessions(sessions, prefs, q);
  const unread = totalUnread(sessions);
  const providers = [...new Set(sessions.map((s) => s.provider))];
  const filtered = !isDefaultView(prefs) || !!q;
  const sectionOf = (key: string) => (key.startsWith("sec:") ? key.slice(4) : "");
  return (
    <Section
      top
      title={t("sidebar.personal_agents")}
      folded={folded}
      onToggle={toggle}
      right={
        <>
          {unread ? <span title={t("sidebar.unread_messages_count", { count: unread })} className="flex h-4 min-w-4 items-center justify-center rounded-full bg-accent-tint px-1 text-[10px] font-semibold text-accent-ink tabular-nums"><span aria-hidden>{unread}</span><span className="sr-only">{t("sidebar.unread_messages_count", { count: unread })}</span></span> : sessions.length > 0 && <GroupCount n={sessions.length} label={t("sidebar.agent_count", { count: sessions.length })} />}
          <button type="button" title={t("sidebar.search_personal")} aria-label={t("sidebar.search_personal")} onClick={() => setSearching((x) => !x || !!q)} className={cx("touch-hit relative z-10 flex size-5 items-center justify-center rounded-[5px] text-ink-3 hover:bg-hover hover:text-ink-2", (searching || q) && "text-ink-2")}>
            <Icon name="search" size={12} />
          </button>
          <button
            type="button"
            title={t("sidebar.filter_sort")}
            aria-label={t("sidebar.filter_sort")}
            aria-haspopup="menu"
            onClick={(e) => {
              setPage("root");
              menu.open(e);
            }}
            className={cx("touch-hit relative z-10 flex size-5 items-center justify-center rounded-[5px] hover:bg-hover hover:text-ink-2", filtered ? "text-accent" : "text-ink-3", menu.anchor && "bg-hover")}
          >
            <Icon name="filter" size={12} />
          </button>
          {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} align="right" width={220} items={agentViewItems(page, setPage, prefs, providers)} />}
        </>
      }
    >
      {!loaded && <ListLoading />}
      {error && <div className="relative z-10 px-2 py-1">
        <p role="alert" className="text-[12px] break-words text-red">{t("sidebar.personal_failed", { reason: error })}</p>
        <button type="button" disabled={retrying} onClick={() => void retry()} className="touch-hit mt-1 rounded-control px-2 py-1 text-xs leading-normal whitespace-nowrap text-accent-ink hover:bg-hover disabled:cursor-wait disabled:opacity-50">
          {t(retrying ? "sidebar.loading" : "sidebar.retry")}
        </button>
      </div>}
      {(searching || q) && (
        <input
          autoFocus
          value={q}
          onChange={(e) => setQ(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Escape") {
              setQ("");
              setSearching(false);
            }
          }}
          placeholder={t("sidebar.search_personal")}
          className="relative z-10 mx-1 mb-1 h-7 rounded-control bg-inset px-2 text-[12px] text-ink shadow-hairline outline-none placeholder:text-ink-3"
        />
      )}
      {loaded && !error && !groups.length && <p className={NOTE}>{t("sidebar.no_match")}</p>}
      {groups.map((g) => {
        const more = !q && !all[g.key] && g.key !== "pinned" && g.sessions.length > 5;
        const isOpen = (s: AgentSession) => activeKey === `a:${s.id}`;
        const rows = more ? firstAndCurrent(g.sessions, 5, isOpen) : g.sessions;
        const sec = sectionOf(g.key);
        return (
          <div key={g.key} className="flex flex-col gap-px">
            {g.label && (groups.length > 1 || g.key === "pinned" || sec) && (
              <div className="group/g flex items-center gap-1.5 px-2 pt-1.5 pb-0.5 text-[11px] text-ink-3">
                {g.key === "pinned" && <Icon name="pin" size={10} />}
                <span className="min-w-0 flex-1 truncate">{g.label}</span>
                {g.unread > 0 && <span className="tabular-nums text-accent-ink">{g.unread}</span>}
                {sec && (
                  <button type="button" title={t("sidebar.delete_group")} aria-label={t("sidebar.delete_group_named", { name: g.label })} onClick={() => void askConfirm({ title: t("sidebar.delete_group_title"), message: t("sidebar.delete_group_confirm", { name: g.label }), confirmLabel: t("sidebar.delete_group"), destructive: true }).then((ok) => ok && updateAgentPrefs((x) => removeSection(x, sec)))} className="relative z-10 opacity-0 group-hover/g:opacity-100 hover:text-ink-2">
                    <Icon name="x" size={10} />
                  </button>
                )}
              </div>
            )}
            {rows.map((s) => (
              <AgentRow key={s.id} s={s} reg={reg} hover={hover} active={isOpen(s)} go={go} pinned={prefs.pins.includes(s.id)} onMenu={onRowMenu} />
            ))}
            {g.sessions.length > 5 && !q && g.key !== "pinned" && (
              <button type="button" onClick={() => setAll((x) => ({ ...x, [g.key]: !x[g.key] }))} className="relative z-10 w-full rounded-[7px] px-2 py-1 text-left text-[12px] text-ink-3 hover:text-ink-2">
                {more ? t("sidebar.show_more", { count: g.sessions.length - rows.length }) : t("sidebar.show_less")}
              </button>
            )}
          </div>
        );
      })}
      {rowMenu && <Menu anchor={rowMenu.el} onClose={() => setRowMenu(null)} align="right" width={200} items={agentRowItems(rowMenu.s, prefs)} />}
    </Section>
  );
});

// memoized (props by identity: `s` is kept while the agent is unchanged, the functions are stable)
export const AgentRow = memo(function AgentRow({ s, reg, hover, active, go, pinned, onMenu }: { s: AgentSession; reg: RegFn; hover: (k: string | null) => void; active: boolean; go: GoFn; pinned: boolean; onMenu: (s: AgentSession, el: HTMLElement) => void }) {
  const k = `a:${s.id}`;
  // one ref for the row's life, so a re-render does not let go of it and register it again (useGlide's reg)
  const regRow = useMemo(() => reg(k), [reg, k]);
  const to: Route = { name: "agents", id: s.id };
  const unread = s.unreadCount > 0;
  const title = s.title || t("lib-format.untitled_session");
  return (
    <div className="group/row relative" onContextMenu={(e) => {
      e.preventDefault();
      onMenu(s, e.currentTarget);
    }}>
      <a
        ref={regRow}
        href={href(to)}
        onClick={go(to)}
        {...sidebarRowHover(() => ({ title, agent: s }))}
        onMouseEnter={() => hover(k)}
        onFocus={() => hover(k)}
        onBlur={() => hover(null)}
        aria-current={active ? "page" : undefined}
        className={cx("relative z-10 flex w-full items-center gap-2 rounded-[7px] px-2 sidebar-row transition-transform duration-150 active:scale-[0.98] [@media(hover:none)]:pr-11 [@media(pointer:coarse)]:min-h-11", active && cx(CURRENT_ROW, "pr-7"))}
      >
        <AgentAvatar s={s} size={16} />
        <span className={cx("min-w-0 flex-1 truncate text-[13px]", active || unread ? "font-medium text-ink" : "text-ink-2")}>{title}</span>
        {unread && <span className={cx("flex h-4 min-w-4 shrink-0 items-center justify-center rounded-full bg-accent px-1 text-[10px] font-semibold text-white tabular-nums", !active && "group-hover/row:invisible")}>{s.unreadCount}</span>}
      </a>
      <button
        type="button"
        title={pinned ? t("sidebar.unpin") : t("sidebar.pin")}
        aria-label={pinned ? t("sidebar.unpin") : t("sidebar.pin")}
        onClick={() => updateAgentPrefs((x) => togglePin(x, s.id))}
        className={cx("absolute top-1/2 right-1 z-20 flex size-5 -translate-y-1/2 items-center justify-center rounded-[5px] hover:bg-hover group-hover/row:opacity-100 focus-visible:opacity-100 [@media(hover:none)]:hidden", active ? "opacity-100" : "opacity-0", pinned ? "text-accent" : "text-ink-3")}
      >
        <Icon name="pin" size={11} />
      </button>
      {/* a touch screen has no hover pin and no right click: the row's menu ("Pin" is in it) behind a ⋯ that stays */}
      <button
        type="button"
        aria-label={t("sidebar.personal_actions")}
        aria-haspopup="menu"
        title={t("sidebar.more")}
        onClick={(e) => onMenu(s, e.currentTarget.parentElement ?? e.currentTarget)}
        className="absolute top-1/2 right-0 z-20 hidden size-11 -translate-y-1/2 items-center justify-center text-ink-3 [@media(hover:none)]:flex"
      >
        <Icon name="more" size={14} />
      </button>
    </div>
  );
});
