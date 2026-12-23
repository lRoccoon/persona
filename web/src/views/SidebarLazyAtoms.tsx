// Lazy-loaded pure presentational sidebar atoms shared between deferred sidebar modules
// (`SidebarDerived`, `SidebarSpaces`, `SidebarTagGroups`, `PinnedQuickChip`, `SidebarRowHoverCard`,
// `UsageBars`, `UsagePopover`, `MenuRow`) and the Layout Workbench preview (`PreviewSidebar`,
// `PreviewSidebarOverlays`). Kept separate from `SidebarAtoms.tsx` so none of these modules or styles
// enter the cold first-screen bundle, and kept free of interactive elements (`<button>`, `<a>`,
// click handlers) so production hosts and previews keep their own interaction ownership.
import type { CSSProperties, ReactNode } from "react";
import { ORIGIN_BRAND, ORIGIN_ICON, type AutoOrigin } from "../lib/conversation-origin-reads";
import { hue, tagGroupCapsuleStyle } from "../lib/extension-ui-colors";
import { cx, SidebarFoldChevron } from "../ui/atoms";
import { BrandMark } from "../ui/BrandMark";
import { Icon, type IconName } from "../ui/icons";
import { SegmentedTrack } from "../ui/Segmented";
import { SECTION_ADD_BASE } from "./SectionAdd";
import { SIDEBAR_FOOTER_ROW_BASE, SIDEBAR_HEADER_BTN_BASE, SIDEBAR_HEADER_LABELED_BASE } from "./SidebarAtoms";
import { SIDEBAR_ROW_DISPLAY_BASE } from "./SidebarDisplayControls";
import { CURRENT_ROW } from "./SidebarParts";
import { TREE_BRANCH_ROW_BASE } from "./SidebarTree";

export const RAIL_ITEM = "touch-hit relative flex size-9 shrink-0 items-center justify-center rounded-control transition-[background-color,color,transform] duration-150 active:scale-[0.94]";

export function sidebarFooterRowClass(align: "default" | "branch" = "default", active?: boolean, inFill?: boolean, className?: string): string {
  return cx(
    SIDEBAR_FOOTER_ROW_BASE,
    align === "branch" ? "sidebar-branch-start pr-2" : "px-2",
    active ? cx(CURRENT_ROW, "text-ink") : "text-ink-3 hover:text-ink-2",
    inFill && !active && "hover:bg-hover",
    className,
  );
}

export function sidebarRowDisplayClass(open?: boolean, className?: string): string {
  return cx(
    SIDEBAR_ROW_DISPLAY_BASE,
    open ? "bg-hover-2 text-ink" : "bg-hover text-ink-2 hover:bg-hover-2 hover:text-ink dark:bg-field",
    className,
  );
}

export function sectionAddClass(active?: boolean, className?: string): string {
  return cx(SECTION_ADD_BASE, className, active ? "bg-hover text-ink" : "text-ink-3");
}

export function sidebarHeaderItemClass(labeled?: boolean, active?: boolean, className?: string): string {
  return cx(
    SIDEBAR_HEADER_BTN_BASE,
    labeled ? SIDEBAR_HEADER_LABELED_BASE : "size-7",
    active ? "bg-hover text-ink" : "text-ink-2",
    className,
  );
}

export function treeBranchRowClass(alignDirectionEnd?: boolean, className?: string): string {
  return cx(TREE_BRANCH_ROW_BASE, alignDirectionEnd ? "gap-2 pl-6 sidebar-direction-end" : "gap-1.5 pl-2 pr-2", className);
}

export function SectionAddFace({ icon = "plus", iconNode }: { icon?: IconName; iconNode?: ReactNode }) {
  return <>{iconNode ?? <Icon name={icon} size={12} stroke={2} />}</>;
}

export function SidebarHeaderItemFace({ icon, label, labeled, iconSize = 15 }: { icon: IconName; label: string; labeled?: boolean; iconSize?: number }) {
  return (
    <>
      <Icon name={icon} size={labeled ? 14 : iconSize} stroke={1.8} className="shrink-0" />
      {labeled && <span data-sidebar-header-label className="max-w-16 truncate @max-[200px]:hidden">{label}</span>}
    </>
  );
}

export function PageFoldHeaderFace({ title, open, waiting, waitingLabel, trailing }: {
  title: string;
  open: boolean;
  waiting?: number;
  waitingLabel?: string;
  trailing?: ReactNode;
}) {
  return (
    <>
      <span aria-hidden className="flex size-4 shrink-0 items-center justify-center text-ink-3">
        <SidebarFoldChevron open={open} size={11} stroke={2.2} />
      </span>
      <span className="min-w-0 flex-1 truncate font-medium">{title}</span>
      {!!waiting && waiting > 0 && (
        <span title={waitingLabel} className="shrink-0 text-label font-semibold text-status-needs-ink tabular-nums">
          <span aria-hidden>{waiting}</span>
          {waitingLabel && <span className="sr-only">{waitingLabel}</span>}
        </span>
      )}
      {trailing}
    </>
  );
}

export function SidebarSubHeadingFace({ label, folded, collapsible, tally }: {
  label: string;
  folded?: boolean;
  collapsible?: boolean;
  tally?: ReactNode;
}) {
  return (
    <div data-conv-heading="" className="flex items-center gap-1 px-2 py-0.5">
      <div role="heading" aria-level={3} className={cx("min-w-0 flex-1 text-submeta font-semibold text-ink-3", !collapsible && "truncate")}>
        {collapsible ? (
          <span className="flex w-full min-w-0 items-center gap-1 whitespace-nowrap text-left">
            <span className="min-w-0 truncate">{label}</span>
            <SidebarFoldChevron open={!folded} className="shrink-0 transition-transform" />
          </span>
        ) : label}
      </div>
      {tally}
    </div>
  );
}

export function SidebarFooterRowFace({ label, children }: { label: string; children?: ReactNode }) {
  return (
    <>
      <span className="truncate">{label}</span>
      <Icon name="chevronRight" size={11} stroke={2.2} className="shrink-0" />
      {children}
    </>
  );
}

export function TreeBranchIconFace({ icon, alignDirectionEnd }: { icon: IconName; alignDirectionEnd?: boolean }) {
  return alignDirectionEnd ? (
    <span className="inline-flex w-5 shrink-0 items-center justify-center">
      <Icon name={icon} size={13} stroke={1.9} className="shrink-0 text-ink-3" />
    </span>
  ) : (
    <Icon name={icon} size={11} stroke={2} className="shrink-0 text-ink-3" />
  );
}

/** Shared class builder for three-column sidebar camp segments (`SidebarDerived.tsx` & preview). */
export function campSegmentClass(segment: string, active: boolean): string {
  return cx(
    "relative z-[1] flex h-7 min-w-0 items-center justify-center rounded-chip text-label transition-colors",
    segment,
    active ? "font-medium text-ink" : "text-ink-2 hover:text-ink",
  );
}

/** Pure non-interactive visual rendering of `CampSegments` for the Layout Workbench preview. */
export function CampSegmentsVisual<T extends string>({ segments, value, label, className }: {
  segments: readonly { id: T; label: string; count: number; countClass?: string; segment: string; attrs?: Record<string, string> }[];
  value: T;
  label: string;
  className: string;
}) {
  return (
    <SegmentedTrack role="radiogroup" label={label} className={className} thumbClassName="rounded-chip">
      {segments.map((o) => {
        const on = o.id === value;
        return (
          <span key={o.id} data-selected={on} {...o.attrs} className={campSegmentClass(o.segment, on)}>
            <span className="truncate">{o.label}</span>
            {o.count > 0 && <span className={cx("shrink-0 rounded-full bg-field px-1.5 text-submeta font-medium tabular-nums", o.countClass ?? "text-ink-2")}>{o.count}</span>}
          </span>
        );
      })}
    </SegmentedTrack>
  );
}

/** Shared styles & capsule visual for conversation tag groups (`SidebarTagGroups.tsx` & preview). */
export { tagGroupCapsuleStyle };

export const tagGroupBarStyle = (color: string, offset: number): CSSProperties => ({
  position: "absolute",
  left: `max(1px, calc(var(--conv-row-indent, 12px) - ${offset}px))`,
  top: 3,
  bottom: 3,
  width: 2,
  borderRadius: 1,
  background: hue(color),
});

export function TagGroupCapsuleVisual({ label, open, color = "blue", className }: {
  label: string;
  open: boolean;
  color?: string;
  className?: string;
}) {
  return (
    <span
      style={tagGroupCapsuleStyle(color)}
      className={cx("touch-hit relative inline-flex h-5 max-w-full min-w-0 items-center gap-1 rounded-full pr-1.5 pl-2 text-label font-semibold whitespace-nowrap text-ink [@media(pointer:coarse)]:min-h-11", className)}
    >
      <span className="min-w-0 truncate">{label}</span>
      <SidebarFoldChevron open={open} className="shrink-0 text-ink-2 transition-transform" />
    </span>
  );
}

/** Shared compact trigger class & inner face for `SidebarSpaces` (`icon` / `icon-badge`). */
export function sidebarSpacesTriggerClass(withBadge: boolean, active?: boolean, className?: string): string {
  return cx(
    "touch-hit inline-flex items-center justify-center rounded-control text-ink-2 transition-[background-color,color,transform] duration-150 hover:bg-hover hover:text-ink active:scale-[0.96]",
    withBadge ? "h-7 gap-1 px-1.5" : "size-7",
    active && "bg-hover text-ink",
    className,
  );
}

export function SidebarSpacesTriggerFace({ withBadge, count }: { withBadge: boolean; count: number }) {
  return (
    <>
      <Icon name="layers" size={withBadge ? 14 : 15} stroke={1.8} className="shrink-0" />
      {withBadge && (
        <span
          data-spaces-badge
          className="inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-field px-1 text-submeta leading-none font-semibold text-ink-2 tabular-nums"
        >
          {count}
        </span>
      )}
    </>
  );
}

/** Shared class & inner face for `PinnedQuickChip` (`Agents` pinned quick chip). */
export const PINNED_QUICK_CHIP_DEFAULT_CLASS = "touch-hit relative z-10 flex size-6 shrink-0 items-center justify-center gap-0.5 rounded-chip hover:bg-hover hover:text-ink-2";

export function PinnedQuickChipFace({ count, needs = false, countClassName }: {
  count: number;
  needs?: boolean;
  countClassName?: string;
}) {
  return (
    <>
      <span className="relative shrink-0">
        <Icon name="pin" size={12} stroke={2} />
        {needs && <span aria-hidden data-pinned-quick-needs className="absolute -top-0.5 -right-0.5 size-1.5 rounded-full bg-attention ring-1 ring-canvas" />}
      </span>
      <span className={countClassName ?? "text-submeta tabular-nums leading-none"}>{count}</span>
    </>
  );
}

/** Pure decorative origin mark glyph matching `ChannelMark.tsx` `OriginMark` (`PreviewSidebar.tsx`). */
export function OriginMarkVisual({ origin, size, className }: { origin: AutoOrigin; size: number; className?: string }) {
  const brand = ORIGIN_BRAND[origin];
  const r = Math.max(3, Math.round(size * 0.28));
  return (
    <span data-origin-mark={origin} aria-hidden className={cx("flex shrink-0 items-center justify-center", className)} style={{ width: size, height: size }}>
      {brand ? (
        <span className="flex shrink-0 items-center justify-center bg-[var(--extension-logo-backing)] shadow-hairline" style={{ width: size, height: size, borderRadius: r }}>
          <BrandMark brand={brand} size={size} fit="tile" />
        </span>
      ) : (
        <Icon name={ORIGIN_ICON[origin]} size={size - 2} className="text-ink-2" />
      )}
    </span>
  );
}

/** Shared surface, chip, and detail rows for `SidebarRowHoverCard.tsx` & `PreviewSidebarOverlays.tsx`. */
export const HOVER_CARD_SURFACE_CLASS = "overflow-hidden rounded-nav-preview border border-line bg-surface p-4 text-left shadow-nav-preview";

export function HoverCardDetailVisual({ label, icon, placementId, children }: {
  label: string;
  icon: IconName;
  placementId?: string;
  children: ReactNode;
}) {
  if (!children) return null;
  return (
    <div data-ui-placement={placementId} className="flex min-w-0 items-start gap-2">
      <Icon name={icon} size={13} className="mt-0.5 shrink-0 text-ink-3" />
      <dt className="sr-only">{label}</dt>
      <dd className="min-w-0 wrap-anywhere text-ink-2">{children}</dd>
    </div>
  );
}

export function HoverCardChipVisual({ label, icon, children }: { label: string; icon?: IconName; children: ReactNode }) {
  if (!children) return null;
  return (
    <span className="flex max-w-full min-w-0 items-center gap-1 rounded-full bg-hover px-2 py-0.5 text-ink-2">
      {icon && <Icon name={icon} size={12} className="shrink-0 text-ink-3" />}
      <span className="sr-only">{label}</span>
      <span className="min-w-0 truncate">{children}</span>
    </span>
  );
}

/** Shared segmented track & option styling for `UsagePopover.tsx` (`UsageScaleToggle` / `UsageViewToggle`) & preview. */
export const USAGE_SEGMENT_TRACK_CLASS = "inline-flex shrink-0 items-center rounded-control border border-line bg-inset p-0.5 text-submeta";

export function usageSegmentOptionClass(active: boolean): string {
  return cx(
    "whitespace-nowrap rounded-chip px-2 py-0.5 transition-colors",
    active ? "bg-surface font-medium text-ink shadow-hairline" : "text-ink-3 hover:text-ink",
  );
}

export function UsageSegmentedVisual({ segments }: { segments: readonly { label: string; active: boolean }[] }) {
  return (
    <span className={USAGE_SEGMENT_TRACK_CLASS}>
      {segments.map((opt) => (
        <span key={opt.label} className={usageSegmentOptionClass(opt.active)}>
          {opt.label}
        </span>
      ))}
    </span>
  );
}

/** Shared visual styling & inner face for `MenuRow` (`ui/atoms.tsx` & conversation context menu preview). */
export function menuRowClass({ danger, accent, dim, embedded, tall, className }: {
  danger?: boolean;
  accent?: boolean;
  dim?: boolean;
  embedded?: boolean;
  tall?: boolean;
  className?: string;
} = {}): string {
  return cx(
    "relative z-10 flex w-full items-center gap-2 rounded-control px-2 pointer-coarse:min-h-11 text-left text-meta disabled:opacity-40 hover:bg-hover",
    embedded ? "min-h-11 py-1.5" : tall ? "min-h-8 py-1.5" : "h-8",
    danger ? "text-red" : accent ? "text-mode-acts" : dim ? "text-ink-2" : "text-ink",
    className,
  );
}

export function MenuRowFace({ icon, label, danger, accent, hint, submenu }: {
  icon?: IconName;
  label: string;
  danger?: boolean;
  accent?: boolean;
  hint?: string;
  submenu?: boolean;
}) {
  return (
    <>
      {icon && <Icon name={icon} size={14} className={danger || accent ? "" : "text-ink-3"} />}
      <span className="min-w-0 flex-1 truncate">{label}</span>
      {hint && <span className="shrink-0 text-label text-ink-3">{hint}</span>}
      {submenu && <Icon name="chevron" size={12} className="-rotate-90 text-ink-3" />}
    </>
  );
}
