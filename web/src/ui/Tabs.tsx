// In-page tabs (docs/design/DESIGN_SYSTEM.md 3.5, #24539): a row of tabs that switches which panel of a page is shown
// (the Tasks workspace's Overview / Decisions / Conflicts, Settings › Integrations › Data flow). One keyboard stop:
// Arrow keys, Home and End move along the row and show that tab's panel at once; a disabled tab is skipped. Each tab
// names its panel and each panel its tab (`idBase` + TabPanel), so a screen reader hears "tab 2 of 4" and where it
// leads. The row scrolls sideways when it does not fit, the chosen tab kept in view; `end` holds the page's controls
// for the shown panel at the row's end, or under the tabs when the row is too narrow (so the tabs never move).
// Picking a value (a view, a filter, a mode) is not a tab bar: that is Segmented (role radiogroup). A route is a link
// with aria-current. No page hand-writes role="tablist" (src/ui/Tabs.guard.test.ts).
import { useLayoutEffect, useRef, type HTMLAttributes, type KeyboardEvent, type ReactNode } from "react";
import { cx } from "./atoms";
import { CountBadge, type CountTone } from "./CountBadge";
import { Icon, type IconName } from "./icons";

export interface TabItem<T extends string> {
  id: T;
  /** The tab's words (one line, never wrapped). */
  label: string;
  icon?: IconName;
  /** How many the panel holds (CountBadge, nothing at zero). */
  count?: number;
  countTone?: CountTone;
  /** What a screen reader hears for the count, when the digits alone do not say it. */
  countLabel?: string;
  disabled?: boolean;
  /** Drawn after the words (a spinner while the tab's panel is being read, a small tag). */
  trailing?: ReactNode;
  testId?: string;
}

/** The id of a tab and of its panel under one `idBase` (React useId in the page). */
export const tabElementId = (idBase: string, id: string) => `${idBase}-tab-${id}`;
export const tabPanelElementId = (idBase: string, id: string) => `${idBase}-panel-${id}`;

/** Where an arrow key, Home or End moves from `i`, skipping disabled tabs; undefined for any other key. */
export function nextEnabled(i: number, key: string, disabled: readonly boolean[]): number | undefined {
  const n = disabled.length;
  const step = key === "ArrowRight" ? 1 : key === "ArrowLeft" ? -1 : 0;
  if (key === "Home" || key === "End") {
    const order = key === "Home" ? [...disabled.keys()] : [...disabled.keys()].reverse();
    return order.find((j) => !disabled[j]);
  }
  if (!step) return undefined;
  for (let k = 1; k <= n; k++) {
    const j = (i + step * k + n * k) % n;
    if (!disabled[j]) return j;
  }
  return undefined;
}

// The look in one place: an underline under the chosen tab, the owner's choice over a filled pill (#24539).
const LOOK = {
  row: "flex w-full min-w-0 flex-wrap items-center justify-between gap-x-4 gap-y-2",
  // the hairline under the tabs, beneath the row that scrolls, so the chosen tab's bar sits on it
  track: "relative min-w-0 flex-[1_1_16rem]",
  line: "pointer-events-none absolute inset-x-0 bottom-0 h-px bg-line",
  list: "relative flex items-end gap-4 overflow-x-auto scrollbar-none",
  tab: "group/tab relative inline-flex h-9 shrink-0 items-center gap-1.5 px-0.5 text-meta font-medium whitespace-nowrap text-ink-3 transition-colors motion-reduce:transition-none enabled:hover:text-ink-2 disabled:opacity-50 aria-selected:text-ink focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent pointer-coarse:h-11",
  bar: "pointer-events-none absolute inset-x-0 bottom-0 h-0.5 rounded-full bg-ink opacity-0 group-aria-selected/tab:opacity-100",
  end: "ml-auto flex shrink-0 items-center gap-2",
};

export function Tabs<T extends string>({ items, value, onChange, label, idBase, elementIds, end, className, ...rest }: {
  items: readonly TabItem<T>[];
  value: T;
  onChange: (id: T) => void;
  /** The row's name for a screen reader ("Workspace views"). */
  label: string;
  /** From useId in the page: each tab then names its panel (TabPanel with the same idBase). */
  idBase?: string;
  /** Ids the page already uses for its tabs and their panels (a link or a settings search goes to `#settings-claude`),
   *  in place of `idBase`'s. */
  elementIds?: { tab: (id: T) => string; panel: (id: T) => string };
  /** The shown panel's controls, at the row's end. */
  end?: ReactNode;
  className?: string;
} & Omit<HTMLAttributes<HTMLDivElement>, "onChange" | "className" | "role">) {
  const list = useRef<HTMLDivElement>(null);
  // the chosen tab scrolled into view inside the row, never the page (scrollIntoView would move the page too)
  useLayoutEffect(() => {
    const row = list.current;
    const el = row?.querySelector<HTMLElement>('[role="tab"][aria-selected="true"]');
    if (!row || !el || row.scrollWidth <= row.clientWidth) return;
    const pad = 8;
    if (el.offsetLeft - pad < row.scrollLeft) row.scrollLeft = Math.max(0, el.offsetLeft - pad);
    else if (el.offsetLeft + el.offsetWidth + pad > row.scrollLeft + row.clientWidth) row.scrollLeft = el.offsetLeft + el.offsetWidth + pad - row.clientWidth;
  }, [value, items.length]);

  const disabled = items.map((it) => Boolean(it.disabled));
  // one keyboard stop: the chosen tab, or the first that can be chosen when the chosen one is not in the row
  const stop = items.some((it) => it.id === value && !it.disabled) ? value : items.find((it) => !it.disabled)?.id;
  const onKey = (e: KeyboardEvent<HTMLButtonElement>, i: number) => {
    const j = nextEnabled(i, e.key, disabled);
    if (j === undefined) return;
    e.preventDefault();
    const next = items[j]!;
    if (next.id !== value) onChange(next.id);
    list.current?.querySelectorAll<HTMLButtonElement>('[role="tab"]')[j]?.focus();
  };

  const tabs = (
    <div className={LOOK.track}>
      <span aria-hidden className={LOOK.line} />
      <div ref={list} role="tablist" aria-label={label} aria-orientation="horizontal" className={LOOK.list}>
        {items.map((it, i) => {
          const on = it.id === value;
          return (
            <button
              key={it.id}
              type="button"
              role="tab"
              id={elementIds ? elementIds.tab(it.id) : idBase ? tabElementId(idBase, it.id) : undefined}
              aria-controls={elementIds ? elementIds.panel(it.id) : idBase ? tabPanelElementId(idBase, it.id) : undefined}
              aria-selected={on}
              tabIndex={it.id === stop ? 0 : -1}
              disabled={it.disabled}
              data-tab={it.id}
              data-testid={it.testId}
              onClick={() => { if (!on) onChange(it.id); }}
              onKeyDown={(e) => onKey(e, i)}
              className={LOOK.tab}
            >
              {it.icon && <Icon name={it.icon} size={14} className="shrink-0" />}
              <span>{it.label}</span>
              {it.count !== undefined && <CountBadge count={it.count} tone={it.countTone ?? "neutral"} label={it.countLabel} />}
              {it.trailing}
              <span aria-hidden className={LOOK.bar} />
            </button>
          );
        })}
      </div>
    </div>
  );
  return (
    <div {...rest} data-tabs className={cx(LOOK.row, className)}>
      {tabs}
      {end && <div className={LOOK.end}>{end}</div>}
    </div>
  );
}

/** The panel a tab shows: named by its tab. Render only the shown one (the others are not in the page). */
export function TabPanel({ idBase, id, className, children, ...rest }: { idBase: string; id: string; className?: string; children: ReactNode } & Omit<HTMLAttributes<HTMLDivElement>, "id" | "role" | "className" | "children">) {
  return <div {...rest} role="tabpanel" id={tabPanelElementId(idBase, id)} aria-labelledby={tabElementId(idBase, id)} className={className}>{children}</div>;
}
