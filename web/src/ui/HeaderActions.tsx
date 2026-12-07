// A panel header's buttons that fold into ⋯ when the header is too narrow for them (#25359; the owner, 2026-12-07: "at
// least keep a ⋯ that opens the list of actions"). The ones at the end fold first; ⋯ then always shows, and its menu
// lists them with their icons and words, before any rows of its own (`menu`, a ⋯ that is always there). The title keeps
// TITLE_MIN before anything folds; × and the header's other buttons never do.
//
// What fits is measured, not guessed: each button's width while all show (when the set of buttons changes), the
// header's room as it resizes. Before the header is laid out (a test's DOM) everything shows.
import { useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { IconButton, Menu, useMenu } from "./atoms";
import type { MenuItem } from "./menu-model";

export interface HeaderAction {
  key: string;
  /** In the header: the control itself (an icon button, a switch). */
  node: ReactNode;
  /** In ⋯ once it has folded: its rows (a switch has one per choice), each with an icon and words. */
  menu: MenuItem[];
}

/** The narrowest the header's title (`data-header-title`) gets before buttons fold. */
export const TITLE_MIN = 64;
/** ⋯'s width (an IconButton). */
const DOTS = 28;

/** How many of the buttons (their widths, in order) fit in `slot`'s header, ⋯ counted when some do not or `dots`. */
export function fitting(header: HTMLElement, slot: HTMLElement, widths: number[], dots: boolean): number {
  const width = header.clientWidth;
  if (!width) return widths.length;
  const hs = getComputedStyle(header);
  const gap = parseFloat(hs.columnGap) || 0;
  let room = width - (parseFloat(hs.paddingLeft) || 0) - (parseFloat(hs.paddingRight) || 0);
  for (const c of header.children) {
    if (c === slot || !(c instanceof HTMLElement)) continue;
    room -= gap + (c.dataset.headerTitle !== undefined ? TITLE_MIN : c.getBoundingClientRect().width);
  }
  const inner = parseFloat(getComputedStyle(slot).columnGap) || 0;
  const sum = (n: number) => widths.slice(0, n).reduce((s, w) => s + w, 0) + inner * Math.max(0, n - 1);
  const withDots = (n: number) => sum(n) + DOTS + (n ? inner : 0);
  if (dots ? withDots(widths.length) <= room : sum(widths.length) <= room) return widths.length;
  let n = widths.length - 1;
  while (n > 0 && withDots(n) > room) n--;
  return n;
}

export function HeaderActions({ items, menu = [], label }: {
  items: HeaderAction[];
  /** Rows ⋯ always has (it then always shows), after the folded buttons'. */
  menu?: MenuItem[];
  /** ⋯'s name. */
  label: string;
}) {
  const slot = useRef<HTMLDivElement>(null);
  const widths = useRef(new Map<string, number>());
  const more = useMenu();
  const sig = items.map((i) => i.key).join("\u0000");
  const dots = menu.length > 0;
  const [fit, setFit] = useState({ sig, shown: items.length });
  // a new set of buttons shows whole once, to be measured
  const shown = fit.sig === sig ? fit.shown : items.length;

  useLayoutEffect(() => {
    const box = slot.current;
    const header = box?.parentElement;
    if (!box || !header) return;
    for (const el of box.querySelectorAll<HTMLElement>(":scope > [data-header-action]")) widths.current.set(el.dataset.headerAction!, el.getBoundingClientRect().width);
    const keys = sig ? sig.split("\u0000") : [];
    const place = () => {
      const n = fitting(header, box, keys.map((k) => widths.current.get(k) ?? 0), dots);
      setFit((f) => (f.sig === sig && f.shown === n ? f : { sig, shown: n }));
    };
    place();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(place);
    ro.observe(header);
    return () => ro.disconnect();
  }, [sig, dots]);

  const folded = items.slice(shown).flatMap((i, n) => i.menu.map((row, j) => ({ ...row, divider: row.divider || (n > 0 && j === 0) })));
  // a row ⋯ has anyway (Upload, say) is listed once
  const own = menu.filter((row) => !folded.some((f) => f.key === row.key));
  const rows = [...folded, ...own.map((row, j) => ({ ...row, divider: row.divider || (j === 0 && folded.length > 0) }))];
  return (
    <div ref={slot} className="flex shrink-0 items-center gap-1" data-header-actions>
      {items.slice(0, shown).map((i) => (
        <div key={i.key} data-header-action={i.key} className="flex shrink-0 items-center">
          {i.node}
        </div>
      ))}
      {rows.length > 0 && <IconButton icon="more" label={label} onClick={more.open} active={Boolean(more.anchor)} />}
      {more.anchor && rows.length > 0 && <Menu anchor={more.anchor} onClose={more.close} align="right" items={rows} />}
    </div>
  );
}
