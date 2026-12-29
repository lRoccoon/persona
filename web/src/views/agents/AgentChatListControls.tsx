// The Agents list's parts drawn only while the chat-list view or a filter is on (both off at first paint: the view is a
// choice off by default, the filters are not stored): the view's rows, the chips of what filters the list, and the
// filters' rules the list applies (lib/agent-chatlist-filter.ts). A chunk of their own, loaded on that need
// (AgentFilterEntry.tsx chatListParts), so the first screen carries none of them.
import { memo, useMemo, useState } from "react";
import { t } from "../../i18n";
import { flipPin } from "../../lib/agent-actions";
import {
  buildEvidenceSnippet,
  SEARCH_SCOPES,
  sessionHasError,
  sessionModelId,
  sessionProjectName,
  type AgentDimensionFilters,
  type AgentFacetCounts,
  type EvalContext,
  type SearchPlan,
} from "../../lib/agent-chatlist-filter";
import { awaitsReply, justFinished, sessionSource, sourceName, type AgentMutes } from "../../lib/agent-groups";
import { activityOf, backgroundWaiting, sessionPreview, sessionTitle, stateOf, tabLabel } from "../../lib/format";
import { rowCards } from "../../lib/supervisor-held";
import { ownRow } from "../../lib/folded-rows";
import { useComposition } from "../../lib/ime";
import { machineWithHub } from "../../lib/mesh";
import { plainMarkdown } from "../../lib/plain-markdown";
import { openPaletteWith } from "../../lib/palette-state";
import { href, type Route } from "../../lib/router";
import { draftLine, rowLine } from "../../lib/row-line";
import { useLeftDraft } from "../../lib/drafts";
import { rememberSessionRow, useStore } from "../../lib/store";
import type { Session } from "../../lib/types";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { ultracodeMarkShown } from "../../lib/ultracode";
import { PHONE, useMedia } from "../../lib/viewport";
import { CodingAgentAvatar } from "../../ui/CodingAgentAvatar";
import { BackgroundStallHint } from "../../ui/BackgroundStallHint";
import { BotMark } from "../../ui/ChannelMark";
import { cx } from "../../ui/atoms";
import { contextMenuProps } from "../../ui/context-menu";
import { Icon } from "../../ui/icons";
import { UltraMark } from "../chat/Ultracode";
import { CURRENT_ROW, type GoFn, type RegFn, type RowMenuFn, useRowMenuSource } from "../SidebarParts";
import { sidebarRowHover } from "../SidebarRowHover";
import { FACET_PAGES, resetOf } from "./agent-filter-shared";
import { AGENT_ROW_PIN, projectAgentRowMenu } from "./agent-row-menu-placements";
import { projectAgentsDirectory } from "./agents-directory-placements";
import { agentSelectionDomKey, isSelectableAgentSession } from "../../lib/agent-selection-key";
import { useAgentSelection } from "../../lib/agent-selection-context";

export { applyDimensionFilters, buildAgentFacets } from "../../lib/agent-chatlist-filter";

// What filters the list, above it and only while something does (#4397): each filter a chip with ×, the query ⌘K put on
// the list among them (its text opens ⌘K with it, to change it), then Reset; and with Search as Code on, its plan bar.
export function AgentFilterChips({
  filters,
  onChange,
  facets,
  plan,
}: {
  filters: AgentDimensionFilters;
  onChange: (next: AgentDimensionFilters) => void;
  facets: AgentFacetCounts;
  /** Search as Code's plan, for its bar: a list without it (the hub's paged list) shows none. */
  plan?: SearchPlan;
}) {
  const [editingPlan, setEditingPlan] = useState(false);
  const planIme = useComposition();
  const publicPlacements = usePublicUIPlacements();
  const formFactor = useMedia(PHONE) ? "compact" : "regular";
  const dirPlacements = useMemo(() => projectAgentsDirectory(publicPlacements, formFactor), [publicPlacements, formFactor]);
  const activeScope = SEARCH_SCOPES.find((s) => s.key === filters.scope) ?? SEARCH_SCOPES[0];

  const chips: { key: string; label: string; onRemove: () => void; onEdit?: () => void }[] = [];
  const query = filters.query.trim();
  if (query) {
    chips.push({
      key: "query",
      label: `${t("lib-agent-filter.query_chip")}: ${query}`,
      onRemove: () => onChange({ ...filters, query: "" }),
      onEdit: () => openPaletteWith(query),
    });
  }
  if (filters.scope !== "all") {
    chips.push({ key: "scope", label: `${t("lib-agent-filter.search_in")}: ${t(activeScope.labelKey)}`, onRemove: () => onChange({ ...filters, scope: "all" }) });
  }
  if (filters.pinnedOnly) {
    chips.push({ key: "pinned", label: t("lib-agent-filter.filter_pinned"), onRemove: () => onChange({ ...filters, pinnedOnly: false }) });
  }
  for (const f of FACET_PAGES) {
    for (const id of filters[f.key]) {
      const label = facets[f.key].find((x) => x.id === id)?.label ?? id;
      chips.push({
        key: `${f.key}:${id}`,
        label: `${t(f.labelKey)}: ${label}`,
        onRemove: () => onChange({ ...filters, [f.key]: filters[f.key].filter((x) => x !== id) }),
      });
    }
  }
  if (filters.since) {
    chips.push({ key: "since", label: `since:${filters.since}`, onRemove: () => onChange({ ...filters, since: undefined }) });
  }
  if (!dirPlacements.showFilters || (chips.length === 0 && !filters.searchAsCode)) return null;

  return (
    <div className="mt-1.5 flex flex-col gap-1.5 px-1" data-testid="agent-filter-chips">
      {chips.length > 0 && (
        <div className="flex flex-wrap items-center gap-1 text-[11px]" data-testid="scoped-filter-strip">
          {chips.map((chip) => (
            <span
              key={chip.key}
              data-chip={chip.key}
              className="inline-flex max-w-full items-center gap-1 rounded-full bg-inset py-0.5 pr-1 pl-2 font-medium text-ink shadow-hairline"
            >
              {chip.onEdit ? (
                /* edits the active query chip inside projected filter strip */
                <button type="button" onClick={chip.onEdit} title={t("sidebar.search_sessions")} className="min-w-0 truncate text-left hover:text-accent-ink">
                  {chip.label}
                </button>
              ) : (
                <span className="min-w-0 truncate">{chip.label}</span>
              )}
              {/* removes one active filter chip */}
              <button
                type="button"
                aria-label={t("lib-agent-filter.remove_filter", { name: chip.label })}
                onClick={chip.onRemove}
                className="flex size-4 shrink-0 items-center justify-center rounded-full text-ink-3 hover:bg-hover hover:text-ink"
              >
                <Icon name="x" size={9} stroke={2.4} />
              </button>
            </span>
          ))}
          {/* resets active filter chips */}
          <button
            type="button"
            data-testid="scoped-filter-reset"
            onClick={() => onChange(resetOf(filters))}
            className="ml-auto shrink-0 whitespace-nowrap rounded-control px-1.5 py-0.5 font-medium text-accent-ink hover:bg-hover"
          >
            {t("lib-agent-filter.reset_filters")}
          </button>
        </div>
      )}

      {filters.searchAsCode && plan && (
        <div
          data-testid="search-as-code-plan"
          className="flex items-center gap-1.5 rounded-control bg-inset px-2 py-1 text-[11px] shadow-hairline ring-1 ring-accent/25"
        >
          <Icon name="code" size={12} stroke={2} className="shrink-0 text-accent-ink" />
          {editingPlan ? (
            <input
              autoFocus
              data-testid="search-as-code-input"
              aria-label={t("lib-agent-filter.search_plan")}
              value={filters.customPlanCode ?? plan.code}
              onChange={(e) => onChange({ ...filters, customPlanCode: e.target.value })}
              {...planIme.handlers}
              onBlur={() => { planIme.onBlur(); setEditingPlan(false); }}
              onKeyDown={(e) => {
                if (planIme.busy(e.nativeEvent)) return;
                if (e.key === "Enter" || e.key === "Escape") setEditingPlan(false);
              }}
              className="min-w-0 flex-1 bg-transparent font-mono text-ink outline-none"
            />
          ) : (
            /* edits the search-as-code query plan */
            <button
              type="button"
              onClick={() => setEditingPlan(true)}
              title={`${t("lib-agent-filter.search_plan")}: ${plan.code}`}
              className="min-w-0 flex-1 truncate text-left font-mono text-ink hover:text-accent-ink"
            >
              {plan.code}
            </button>
          )}
          {/* turns off search-as-code plan bar */}
          <button
            type="button"
            data-testid="search-as-code-off"
            aria-label={t("lib-agent-filter.search_as_code_off")}
            title={t("lib-agent-filter.search_as_code_off")}
            onClick={() => {
              setEditingPlan(false);
              onChange({ ...filters, searchAsCode: false, customPlanCode: undefined });
            }}
            className="flex size-4 shrink-0 items-center justify-center rounded-full text-ink-3 hover:bg-hover hover:text-ink"
          >
            <Icon name="x" size={9} stroke={2.4} />
          </button>
        </div>
      )}
    </div>
  );
}

/** IM Chat-List style Agent Session Row:
 *  - Left: Harness avatar tile + live status dot badge on the bottom-right corner
 *  - Top line: Bold session title (+ Ultracode / Pinned indicator)
 *  - Second line: Role-attributed search evidence snippet (with highlighted match) OR live last message / tool summary
 *  - Bottom compact chips: `Machine · Project · Tab · Model`
 *  - Right action: One-click Pin / Unpin button + `⋯` actions menu
 */
export const AgentChatListRow = memo(function AgentChatListRow({
  s,
  k,
  reg,
  hover,
  active,
  to,
  go,
  pinned,
  mutes,
  filters,
  ctx,
  onMenu,
}: {
  s: Session;
  k: string;
  reg: RegFn;
  hover: (k: string | null) => void;
  active: boolean;
  to: Route;
  go: GoFn;
  pinned: boolean;
  mutes: AgentMutes;
  filters: AgentDimensionFilters;
  ctx: EvalContext;
  onMenu?: RowMenuFn;
}) {
  const { ix, heldOnly } = useStore((state) => rowCards(state.interactions, s.machine_id, s.session_id));
  const row = !s.view && heldOnly && stateOf(s) === "needs_you" ? { ...s, state: "working" as const, pending_interactions: 0 } : s;
  const st = activityOf(row);
  const title = sessionTitle(s);
  const awaiting = awaitsReply(row, mutes);
  const finished = justFinished(row, mutes);
  const draft = draftLine(useLeftDraft(`${s.machine_id}/${s.session_id}`));
  const line: { lead?: string; text: string; tone?: "needs" | "reply" } | undefined = draft ?? rowLine(row, ix, awaiting, finished);
  const previewText = line?.text || plainMarkdown(sessionPreview(s)) || s.activity || "";
  const ultra = ultracodeMarkShown(s);
  const hasErr = sessionHasError(s, ctx.interactions);

  const evidence = useMemo(
    () => (filters.query.trim() || filters.scope === "errors" ? buildEvidenceSnippet(s, filters.query, filters.scope, ctx) : null),
    [s, filters.query, filters.scope, ctx],
  );

  const machineLabel = machineWithHub(s.machine_id, ctx.machines) || s.machine_id;
  const projectLabel = sessionProjectName(s);
  const hasTabAssociation = !!(s.slot_id?.trim() || s.tab_id?.trim());
  const associatedTab = hasTabAssociation ? tabLabel(s) : "";
  const tabIdentity = associatedTab ? t("sidebar.tab_named", { label: associatedTab }) : "";
  const modelLabel = sessionModelId(s);
  const source = sessionSource(s);
  const regRow = useMemo(() => reg(k), [reg, k]);
  const readSource = useRowMenuSource(ownRow(s));
  const publicPlacements = usePublicUIPlacements();
  const formFactor = useMedia(PHONE) ? "compact" : "regular";
  const showPinButton = useMemo(
    () => projectAgentRowMenu(publicPlacements, formFactor).visibility[AGENT_ROW_PIN] !== "hidden",
    [publicPlacements, formFactor],
  );
  const selection = useAgentSelection();
  const selecting = Boolean(selection?.active && isSelectableAgentSession(s));
  const selected = selecting && selection!.isSelected(s);

  return (
    <div
      data-testid="agent-chatlist-row"
      data-session-id={s.session_id}
      data-pinned={pinned ? "true" : "false"}
      className={cx(
        "group/row relative rounded-[10px] transition-colors",
        pinned && !active && !selected && "bg-inset/45 ring-1 ring-line/60",
      )}
    >
      <a
        ref={regRow}
        href={href(to)}
        role={selecting ? "checkbox" : undefined}
        aria-checked={selecting ? selected : undefined}
        aria-label={selecting ? title : undefined}
        data-agent-select-key={selecting ? agentSelectionDomKey(s) : undefined}
        data-agent-selected={selecting ? (selected ? "true" : "false") : undefined}
        onClick={(e) => {
          if (selecting) {
            e.preventDefault();
            e.stopPropagation();
            selection!.toggle(s);
            return;
          }
          rememberSessionRow(s);
          go(to)(e);
        }}
        {...(selecting
          ? {
              onKeyDown: (e: React.KeyboardEvent) => {
                if (e.key !== " " && e.key !== "Enter") return;
                e.preventDefault();
                e.stopPropagation();
                selection!.toggle(s);
              },
            }
          : onMenu ? contextMenuProps((at, el) => onMenu(s, el, at, readSource)) : {})}
        {...sidebarRowHover(() => ({ title, session: row, draft, tab: associatedTab }))}
        onMouseEnter={() => hover(k)}
        onFocus={() => hover(k)}
        onBlur={() => hover(null)}
        aria-current={!selecting && active ? "page" : undefined}
        className={cx(
          "relative z-10 flex w-full items-start gap-2.5 rounded-[10px] px-2.5 py-2 transition-colors",
          selecting && "cursor-pointer select-none",
          selected ? "bg-accent-tint ring-1 ring-inset ring-accent" : active ? CURRENT_ROW : "hover:bg-hover",
        )}
      >
        {selecting && (
          <span
            aria-hidden
            data-agent-select-checkbox={selected ? "checked" : "unchecked"}
            className={cx(
              "mt-1.5 flex size-4 shrink-0 items-center justify-center rounded-chip border transition-colors",
              selected ? "border-accent bg-accent text-white" : "border-line-strong bg-surface",
            )}
          >
            {selected && <Icon name="check" size={11} stroke={2.6} />}
          </span>
        )}
        {/* Left: Bare colored Agent mark + top-right live status + bottom-right cutout hosting engine badge */}
        <CodingAgentAvatar
          session={row}
          size={28}
          markSize={25}
          ring="canvas"
          status={{ state: stateOf(row), awaiting, finished, waiting: backgroundWaiting(row) }}
          className="mt-0.5"
        />

        {/* Center column: Title, evidence snippet or latest message, and metadata chips */}
        <span className="flex min-w-0 flex-1 flex-col gap-0.5">
          {/* Line 1: Session title + Ultracode + pinned badge */}
          <span className="flex min-w-0 items-center gap-1.5">
            {pinned && (
              <span className="shrink-0 text-accent" title={t("sidebar.pinned")}>
                <Icon name="pin" size={11} stroke={2.3} />
              </span>
            )}
            <span
              className={cx(
                "min-w-0 flex-1 truncate text-[13px] leading-tight",
                active || st === "unread" || st === "needs_you" ? "font-semibold text-ink" : st === "offline" ? "text-ink-3" : "font-medium text-ink-2",
              )}
            >
              {title}
            </span>
            {s.bot && <BotMark />}
            {ultra && <UltraMark size={10} />}
          </span>

          {/* Line 2: Role-attributed Evidence Snippet when searching, else Last message / status line */}
          {evidence ? (
            <span data-testid="agent-evidence-snippet" className="truncate text-[11.5px] leading-4 text-ink-2">
              <span
                className={cx(
                  "mr-1 font-semibold",
                  evidence.role === "error" ? "text-red" : evidence.role === "user" ? "text-accent-ink" : "text-ink-2",
                )}
              >
                {evidence.roleLabel}
              </span>
              <span>{evidence.before}</span>
              {evidence.match && (
                <mark className="rounded-[3px] bg-accent-tint px-0.5 font-medium text-accent-ink">
                  {evidence.match}
                </mark>
              )}
              <span>{evidence.after}</span>
            </span>
          ) : (
            (line?.lead || previewText) && (
              <span className="truncate text-submeta leading-4 text-ink-3">
                {line?.lead && (
                  <span className={cx("mr-1 font-medium", line.tone === "reply" ? "text-green" : "text-status-needs-ink")}>
                    {line.lead}
                  </span>
                )}
                {previewText}
              </span>
            )
          )}

          <BackgroundStallHint session={s} className="text-submeta leading-4" />

          {/* Line 3: Compact metadata capsules (Machine · Project · Tab · Model) */}
          <span className="mt-0.5 flex flex-wrap items-center gap-1 text-[10.5px] leading-4 text-ink-3" data-testid="agent-chatlist-chips">
            {machineLabel && (
              <span className="inline-flex max-w-[96px] items-center gap-0.5 truncate rounded bg-inset px-1.5 py-px">
                <Icon name="machine" size={9} stroke={2} />
                <span className="truncate">{machineLabel}</span>
              </span>
            )}
            {projectLabel && (
              <span className="inline-flex max-w-[110px] items-center gap-0.5 truncate rounded bg-inset px-1.5 py-px">
                <Icon name="folder" size={9} stroke={2} />
                <span className="truncate">{projectLabel}</span>
              </span>
            )}
            {tabIdentity && (
              <span className="inline-flex max-w-[96px] items-center gap-0.5 truncate rounded bg-inset px-1.5 py-px" title={tabIdentity}>
                <span className="truncate">{tabIdentity}</span>
              </span>
            )}
            {modelLabel && (
              <span className="inline-flex max-w-[110px] items-center gap-0.5 truncate rounded bg-inset px-1.5 py-px font-mono text-[10px]">
                <span className="truncate">{modelLabel}</span>
              </span>
            )}
            {!s.bot && source && (
              <span className="inline-flex items-center rounded bg-inset px-1 py-px" title={sourceName(source)}>
                {sourceName(source)}
              </span>
            )}
            {hasErr && st !== "needs_you" && (
              <span className="inline-flex items-center gap-0.5 rounded bg-red/10 px-1.5 py-px font-medium text-red">
                <Icon name="warning" size={9} stroke={2.2} />
              </span>
            )}
          </span>
        </span>
      </a>

      {/* Hover / right actions: One-click Pin/Unpin button + More menu button */}
      {(showPinButton || onMenu) && (
        <div className={cx("absolute top-1.5 right-1.5 z-20 hidden items-center gap-0.5 group-hover/row:flex [@media(hover:none)]:flex", selecting && "!hidden")}>
          {showPinButton && (
            /* projected core/agents.row-pin quick action */
            <button
              type="button"
              data-testid="agent-row-pin-button"
              aria-label={pinned ? t("sidebar.unpin") : t("sidebar.pin")}
              title={pinned ? t("sidebar.unpin") : t("sidebar.pin")}
              onClick={(e) => {
                e.preventDefault();
                e.stopPropagation();
                void flipPin(s);
              }}
              className={cx(
                "flex size-6 items-center justify-center rounded-[6px] bg-hover transition-colors hover:bg-hover-2",
                pinned ? "text-accent" : "text-ink-3 hover:text-ink",
              )}
            >
              <Icon name="pin" size={12} stroke={2.1} />
            </button>
          )}
          {onMenu && (
            /* host-protected row overflow trigger */
            <button
              type="button"
              aria-label={t("sidebar.agent_actions")}
              aria-haspopup="menu"
              title={t("sidebar.more")}
              onClick={(e) => {
                e.preventDefault();
                e.stopPropagation();
                onMenu(s, e.currentTarget.parentElement ?? e.currentTarget, undefined, readSource);
              }}
              className="flex size-6 items-center justify-center rounded-[6px] bg-hover text-ink-3 hover:bg-hover-2 hover:text-ink"
            >
              <Icon name="more" size={13} />
            </button>
          )}
        </div>
      )}
    </div>
  );
});
