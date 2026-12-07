// How a View's sections look (docs/extensions/extensions.md "Declarative UI" "UI slots"), with the web's design system: every kind of
// item — text, metric, progress, row (with an icon, a picture or a thumbnail), button, link, field, divider, chart,
// stat_grid, segmented, UI version 3's markdown, table, empty and loading, and UI version 4's code hosting components
// (CodeViews.tsx: header, breadcrumb, file_tree, code, diff, comment_thread, composer) and split layout — and a
// section's "Load more". An unknown item is left out. Shared by an extension's pages (settings/ExtensionView.tsx, which loads them and carries out what a
// press answers) and the assistant's cards (ui/AssistantCard.tsx, which says which actions may be pressed now, which
// one was answered, and when the fields are locked). A tone becomes a role color.
import { createContext, Suspense, useContext, useEffect, useRef, type ReactNode } from "react";
import { useNativeState, type NativeLocal } from "./native-state";
import { onDemand } from "../../lib/on-demand";
import { lazyPage } from "../../lib/lazy-page";
import { openLink } from "../../lib/links";
import { useLinkManager } from "../../lib/manager-choice";
import { blocks, initials, isHttps, numberProblem, percent, toneOf } from "../../lib/extension-ui-presentation";
import type { UIAction, UIItem, UIMore, UISection, UITone, UIView } from "../../lib/extension-ui";
import { evalBindableBoolean } from "../../lib/view-expr";
import { presenceStyle, usePresence, type Present } from "../../ui/motion";
import { Rolling } from "../../ui/Rolling";
import { scrollBehavior } from "../../ui/stream/motion";
import { t } from "../../i18n";
import { Button, cx, EASE, Loading, Spinner, Switch } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ChartFrame, LABEL_H, plotHeight } from "./ChartFrame";
import { ExtensionChart, GraphCanvas, SceneCanvas } from "./view-sections-lazy";
import { ROW_ICON } from "./icon-map";
import { SegmentedTrack } from "../../ui/Segmented";
import { colorOf, hue, hueTint } from "../../lib/extension-ui-v6";
import { Badge, Carousel, DateInput, glyphOf, Grid, ImageItem, MultiChoice, MultilineInput, SliderLine, Sparkline, TrailingControl, useImage, useRowMenu, type V6Handlers } from "./ViewBody6";
import { PINNED_BREAK, pinnedBadgeInk, usePinnedCardLook } from "./pinned-look";
import { ViewTable } from "./ViewTable";

const ViewBody14Item = lazyPage<{
  item: UIItem;
  model?: Record<string, unknown>;
  onModelChange?: (key: string, value: string | number | boolean) => void;
  exportMode?: boolean;
}>(() => import("./ViewBody14").then((m) => m.ViewBody14Item));

// UI version 4's code hosting items (CodeViews.tsx, DiffReview.tsx) are their own chunks too: only an extension's code
// review or file browser draws them, never the assistant's cards (ui/AssistantCard.tsx), which bring this file into the
// app's first chunk (#1794). They load with the first such item, not at idle (lib/lazy-page.ts), and each is drawn under
// CodeItem's Suspense, so the page-level one never shows.
const codeViews = () => import("./CodeViews");
const Header = lazyPage(() => codeViews().then((m) => m.Header));
const Breadcrumb = lazyPage(() => codeViews().then((m) => m.Breadcrumb));
const FileTree = lazyPage(() => codeViews().then((m) => m.FileTree));
const CodeView = lazyPage(() => codeViews().then((m) => m.CodeView));
const CommentThread = lazyPage(() => codeViews().then((m) => m.CommentThread));
const Composer = lazyPage(() => codeViews().then((m) => m.Composer));
const DiffView = lazyPage(() => import("./DiffReview").then((m) => m.DiffView));

// UI version 8's columns layout and a section's icon and link (ViewBody8.tsx) are a chunk of their own too: only an
// extension's dashboard page draws them. They load with the first view that has them, not at idle, and that view shows
// Loading meanwhile; ViewBody8 then draws it through ViewSections again, with its own head for the sections.
const Sections8 = lazyPage<ViewHandlers & { view: UIView; embedded?: boolean; compact?: boolean }>(() => import("./ViewBody8").then((m) => m.Sections8));

// Graph and scene canvases have separate on-demand chunks, registered in view-sections-lazy.tsx. Their shared fallback
// keeps a compact card's 200 px preview height while the chunk arrives.

// UI version 12's interactive vector map canvas (ViewBody12.tsx) is its own lazy chunk: only loaded when an extension
// page, card or chat tool view renders a `map` item, keeping the first screen and idle preload clear.
const MapCanvas = lazyPage<
  {
    item: UIItem;
    compact?: boolean;
    busy: string;
    onPress: (a: UIAction, destructive?: boolean) => void;
    canPress?: (a: UIAction) => boolean;
  }
>(() => import("./ViewBody12").then((m) => m.MapCanvas));

function CodeItem({ children }: { children: ReactNode }) {
  return <Suspense fallback={<Loading />}>{children}</Suspense>;
}

// Only chart items draw it (ExtensionChart): registered on the first screen in view-sections-lazy.tsx, so the idle
// preload still fetches it now that this file is a chunk of its own (#3614).

const TEXT: Record<UITone, string> = { neutral: "text-ink", positive: "text-green", caution: "text-orange", danger: "text-red" };
const BAR: Record<UITone, string> = { neutral: "bg-accent", positive: "bg-green", caution: "bg-orange", danger: "bg-red" };

const inputClass =
  "h-8 w-full rounded-control bg-field px-2.5 text-[12.5px] text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

/** What every item of a view is drawn with: the fields' values, what is busy, and what a press does. */
export interface ViewHandlers extends V6Handlers {
  values: Record<string, string>;
  setValue: (name: string, v: string) => void;
  /** The id of the action under way ("" none). */
  busy: string;
  onPress: (a: UIAction, destructive?: boolean) => void;
  onChoose: (item: UIItem, value: string) => void;
  /** A section's "Load more" (by scrolling to it or pressing it). */
  onMore?: (more: UIMore) => void;
  /** Opt-in observation deduplication across native stream remounts; explicit presses still use onMore. */
  onObserveMore?: (more: UIMore) => boolean;
  /** Whether an action may be pressed now (all of them when absent). */
  canPress?: (a: UIAction) => boolean;
  /** The id of the action answered: marked, the others stay as they are. */
  chosen?: string;
  /** The fields cannot be changed (an answered card: what was sent shows). */
  locked?: boolean;
  /** UI version 4: an action sent with values of the component's own (a file's path, a line, a comment typed); resolves
   *  to whether it was done when the page can tell (CodeViews.tsx, CodeHandlers.act). */
  onAct?: (a: UIAction, values?: Record<string, string>) => void | Promise<boolean>;
  onNativeAct?: (a: UIAction, values?: Record<string, string>) => Promise<boolean>;
  /** Opt-in native stream binding: callbacks and controlled drafts belong to the stable node, not an action ID. */
  nodeHandlers?: (key: string) => ViewHandlers;
  draft?: { value: string; setValue: (value: string) => void };
  nativeAvailable?: () => boolean;
  nativeFetch?: (a: UIAction, values?: Record<string, string>) => Promise<import("../../lib/extension-ui").UIActionResult | null>;
  local?: NativeLocal;
  /** Native-only vocabulary supplement; undefined delegates to the unchanged legacy drawing. */
  renderItem?: (item: UIItem, handlers: ViewHandlers) => ReactNode | undefined;
  /** An assistant card's html component (#4215): drawn only by a caller that runs it; extensions never pass this. */
  renderHtml?: (item: UIItem) => ReactNode;
  /** UI version 8 (ViewBody8.tsx): a section's title with its icon and link, or undefined for the plain one. */
  head?: (at: SectionHeadAt, handlers: ViewHandlers) => ReactNode;
  /** UI version 14: client-local reactive DataModel snapshot and zero-roundtrip mutator. */
  model?: Record<string, unknown>;
  onModelChange?: (key: string, value: string | number | boolean) => void;
  /** Export / Share as Image mode: renders live state cleanly while disabling interactive controls. */
  exportMode?: boolean;
  /** Evidence omits interactive canvas and table controls. */
  readOnly?: boolean;
}

/** Where a section's title is drawn: the section, the kind of place it is in, and whether it heads several cards.
 *  `pinned`: in the conversation's pinned card (pinned-look.ts). */
export type SectionHeadAt = { section: UISection; card?: boolean; compact?: boolean; embedded?: boolean; bare?: boolean; runs: number; pinned?: boolean };

export { INERT } from "./view-sections-lazy";

export function sectionVisible(section: UISection, model?: UIView["model"]) {
  return evalBindableBoolean(section.visible, model ?? {}, true);
}

/** A view's sections. `embedded`: inside another page (lighter); `compact`: a card (no chrome, small charts); `unified`: single outer UI v14 card with 1px hairlines. */
export function ViewSections({ view, embedded, compact, unified, ...handlers }: ViewHandlers & { view: UIView; embedded?: boolean; compact?: boolean; unified?: boolean }) {
  handlers.model ??= view.model;
  if (!handlers.head && (view.layout === "columns" || view.sections.some((s) => s.icon || s.link || s.columns)))
    return <Suspense fallback={<Loading />}><Sections8 view={view} embedded={embedded} compact={compact} {...handlers} /></Suspense>;
  if (view.layout === "split" && !compact && !embedded) return <SplitSections view={view} {...handlers} />;
  const body = view.sections.map((s, i) => sectionVisible(s, handlers.model) && (
    <Section key={s.key ?? i} section={s} embedded={embedded} compact={compact} unified={unified} {...handlers} />
  ));
  return unified ? <div className="p-v14-sections">{body}</div> : <>{body}</>;
}

/** Scrolls the page to a file's diff (a file tree without an action, on a page of diffs). */
function revealDiff(path: string) {
  const el = [...document.querySelectorAll<HTMLElement>("[data-diff-path]")].find((e) => e.dataset.diffPath === path);
  el?.scrollIntoView({ behavior: scrollBehavior(), block: "start" });
}

/** The side pane's title on a narrow screen: its first section's, with how many files its tree has. */
function sideLabel(sections: UISection[], model: UIView["model"]): string {
  const title = sections.find((s) => s.title)?.title || t("extensions-viewbody.side_pane");
  const files = sections.flatMap((s) => s.items)
    .filter((it) => it.type === "file_tree" && evalBindableBoolean(it.visible, model ?? {}, true))
    .reduce((n, it) => n + (it.entries ?? []).filter((e) => e.kind !== "dir").length, 0);
  return files ? `${title} · ${files}` : title;
}

/**
 * A split view (UI version 4): wide, the side pane's sections in a column at the start that stays in view, the rest
 * beside it; narrow, the side pane folds into a bar on top that opens in place (and closes once a file is picked).
 */
function SplitSections({ view, ...handlers }: ViewHandlers & { view: UIView }) {
  const sections = view.sections.map((section, index) => ({ section, index }))
    .filter(({ section }) => sectionVisible(section, handlers.model));
  const side = sections.filter(({ section }) => section.pane === "side");
  const main = sections.filter(({ section }) => section.pane !== "side");
  const [open, setOpen] = useNativeState(handlers.local, "side-open", false);
  const label = sideLabel(side.map(({ section }) => section), handlers.model);
  const picked = () => setOpen(false);
  return (
    <div className="flex flex-col gap-4 lg:grid lg:grid-cols-[minmax(240px,300px)_minmax(0,1fr)] lg:items-start lg:gap-5">
      {side.length > 0 && (
        <aside aria-label={label} className="min-w-0 lg:sticky lg:top-4 lg:max-h-[calc(100dvh-8rem)] lg:overflow-y-auto lg:rounded-card lg:bg-surface lg:shadow-card">
          <button
            type="button"
            onClick={() => setOpen((o) => !o)}
            aria-expanded={open}
            className="flex h-10 w-full items-center gap-2 rounded-card bg-surface px-4 text-left text-[13px] font-medium whitespace-nowrap text-ink shadow-card transition-colors hover:bg-hover lg:hidden"
          >
            <Icon name="list" size={14} className="shrink-0 text-ink-3" />
            <span className="min-w-0 flex-1 truncate">{label}</span>
            <Icon name="chevronRight" size={12} stroke={2.2} className={cx("shrink-0 text-ink-3 transition-transform duration-150", open && "rotate-90")} />
          </button>
          <div className={cx(open ? "mt-2 block overflow-hidden rounded-card bg-surface shadow-card" : "hidden", "lg:mt-0 lg:block lg:rounded-none lg:bg-transparent lg:shadow-none")}>
            {side.map(({ section, index }) => (
              <Section key={section.key ?? index} section={section} bare onPicked={picked} {...handlers} />
            ))}
          </div>
        </aside>
      )}
      <div className="flex min-w-0 flex-col gap-6">
        {main.map(({ section, index }) => (
          <Section key={section.key ?? index} section={section} {...handlers} />
        ))}
      </div>
    </div>
  );
}

interface SectionProps extends ViewHandlers {
  section: UISection;
  embedded?: boolean;
  compact?: boolean;
  /** Unified UI v14 single-card mode: no nested section boxes, separated by 1px hairlines. */
  unified?: boolean;
  /** In a split view's side pane: no card of its own (the pane is one). */
  bare?: boolean;
  /** UI version 8: in a card of a columns view (ViewBody8.tsx draws the card and the title): no card of its own. */
  card?: boolean;
  /** A file was picked in the side pane. */
  onPicked?: () => void;
}

/** The components drawn as cards of their own, one under another, not inside the section's card. */
const STANDALONE = new Set(["code", "diff", "comment_thread", "grid", "carousel", "html"]);

export function Section({ section, embedded, compact, unified, bare, card, onPicked, ...rest }: SectionProps) {
  const pinned = usePinnedCardLook();
  // Section-level callbacks (including MoreLine) use the section's key under the explicit stream adapter.
  if (section.key && rest.nodeHandlers) rest = { ...rest, ...rest.nodeHandlers(section.key), nodeHandlers: rest.nodeHandlers };
  const allItems = section.items ?? [];
  const sourceIndexes = allItems.some((it) => it.visible !== undefined)
    ? new Map(allItems.map((it, index) => [it, index]))
    : undefined;
  const model = rest.model ?? {};
  const items = sourceIndexes ? allItems.filter((it) => evalBindableBoolean(it.visible, model, true)) : allItems;
  const more = section.more && rest.onMore ? section.more : undefined;
  if (sourceIndexes && !items.length && !section.title && !section.footer && !section.link && !section.icon && !more) return null;
  // runs of ordinary items share the section's card; a code, a diff or a thread is a card of its own
  const runs: { standalone: boolean; items: UIItem[] }[] = [];
  for (const it of items) {
    const standalone = STANDALONE.has(it.type) && !compact && !unified && !bare && !card;
    const last = runs[runs.length - 1];
    if (last && !standalone && !last.standalone) last.items.push(it);
    else runs.push({ standalone, items: [it] });
  }
  if (!runs.length) runs.push({ standalone: false, items: [] });
  const head = rest.head?.({ section, card, compact, embedded, bare, runs: runs.length, pinned }, rest);
  return (
    <section style={{ animation: `fade-up 280ms ${EASE} both` }} className={cx(runs.length > 1 && "flex flex-col gap-3", bare && "py-0.5")}>
      {head ?? (section.title && (
        <h3
          className={
            unified
              ? "p-v14-section-title"
              : cx("font-medium text-ink-3", compact ? "px-4 pt-1 text-[11.5px]" : embedded ? "mb-1.5 px-1 text-[11.5px]" : bare ? "px-3 pt-2 pb-0.5 text-[11.5px]" : "mb-1.5 px-1 text-[12px]", runs.length > 1 && "-mb-1.5")
          }
        >
          {section.title}
        </h3>
      ))}
      {runs.map((run, ri) =>
        run.standalone ? (
          <div key={run.items[0].key ?? `s${sourceIndexes?.get(run.items[0]) ?? ri}`}>
            <Item item={run.items[0]} compact={compact} unified={unified} onPicked={onPicked} {...rest} />
          </div>
        ) : (
          <Run key={sourceIndexes ? `conditional${ri}` : run.items[0]?.key ?? `r${ri}`} items={run.items} sourceIndexes={sourceIndexes} embedded={embedded} compact={compact} unified={unified} bare={bare || card || unified} cols={section.columns} onPicked={onPicked} more={ri === runs.length - 1 ? more : undefined} {...rest} />
        ),
      )}
      {more && runs[runs.length - 1].standalone && <MoreLine more={more} busy={rest.busy} onMore={rest.onMore!} onObserveMore={rest.onObserveMore} preserveObserver={!!rest.nodeHandlers} divided={false} />}
      {section.footer && <p className={cx("leading-relaxed text-ink-3", compact ? "px-4 pb-1 text-[11px]" : card ? "px-4 pt-1.5 pb-1 text-submeta" : "mt-1.5 px-1 text-[11.5px]")}>{section.footer}</p>}
    </section>
  );
}

// UI version 8: a section's rows side by side once its card is wide enough for each to keep about 18rem, everything else
// across the whole width; side by side, rows have no hairlines between them
const COLS: Record<number, string> = { 2: "grid @min-[36rem]:grid-cols-2", 3: "grid @min-[36rem]:grid-cols-2 @min-[54rem]:grid-cols-3" };

function Run({ items, sourceIndexes, embedded, compact, unified, bare, onPicked, more, cols, ...rest }: Omit<SectionProps, "section"> & { items: UIItem[]; sourceIndexes?: ReadonlyMap<UIItem, number>; more?: UIMore; cols?: number }) {
  const bs = blocks(items);
  // in the pinned card: no hairlines between rows, and a mark under each block where its open height may end
  const pinned = usePinnedCardLook();
  const mark = pinned ? { [PINNED_BREAK]: "" } : {};
  // the first row of the run: a row after it begins the list's next entry even when the one before has more lines under
  // its row (a progress, a text: an account and its quota), so the hairline goes above it too
  const firstRow = bs.findIndex((b) => b.kind === "item" && b.item.type === "row");
  // each block by its key: one the extension adds comes in, one it takes away fades out where it was (#2757)
  const list: Present[] = bs.map((b, i) => {
    // rows that follow each other read as a list, and charts one under another as separate charts: a hairline between them
    const prev = i > 0 && bs[i - 1].kind === "item" ? (bs[i - 1] as { item: UIItem }).item.type : "";
    const nextEntry = b.kind === "item" && b.item.type === "row" && firstRow >= 0 && i > firstRow && prev !== "divider";
    const afterRow = b.kind === "item" && (nextEntry || (b.item.type === "chart" && prev === "chart"));
    // an item's key keeps it (and the list's place) when the extension draws the view again
    const first = b.kind === "item" ? b.item : b.items[0];
    const key = first?.key ?? `#${sourceIndexes?.get(first) ?? i}`;
    // UI version 8: with rows side by side, anything else takes the whole width
    const span = cols ? (b.kind === "item" && b.item.type === "row" ? "@min-[36rem]:border-t-0" : "col-span-full") : undefined;
    if (b.kind === "metrics" && !rest.renderItem) return { key, draw: (style) => <Metrics key={key} items={b.items} style={style} className={span} /> };
    if (b.kind === "metrics") return { key, draw: (style) => <div key={key} className={span} style={style}>{b.items.map((item) => <Item key={item.key} item={item} unified={unified} {...rest} />)}</div> };
    if (b.kind === "buttons")
      return { key, draw: (style) => (
        <div key={key} {...mark} className={cx(pinned ? "flex flex-col gap-2 px-4 py-2" : unified ? "p-v14-action-row" : "flex flex-wrap items-center gap-2 px-4 py-2.5", span)} style={style}>
          {b.items.map((it, j) => (
            <ItemButton key={it.key ?? j} item={it} unified={unified} busy={rest.busy} onPress={rest.onPress} nodeHandlers={rest.nodeHandlers} canPress={rest.canPress} chosen={rest.chosen} />
          ))}
        </div>
      ) };
    const divided = afterRow || (b.kind === "item" && i > 0 && b.item.type === "composer");
    const isControlStack = unified && b.item.type === "control_bar";
    const unifiedSplit = unified && !isControlStack;
    return { key, draw: (style) => (
      <div
        key={key}
        {...mark}
        data-v14-item-wrap={unifiedSplit ? "" : undefined}
        data-v14-control-stack={isControlStack ? "" : undefined}
        className={cx(divided && !unified && !pinned && "border-t border-line", span)}
        style={style}
      >
        <Item item={b.item} compact={compact} unified={unified} onPicked={onPicked} {...rest} />
      </div>
    ) };
  });
  // Conditional content disappears immediately, including its keyboard and accessibility targets.
  const drawn = usePresence(list).map(({ entry, phase }) =>
    sourceIndexes && phase === "out" ? null : entry.draw(presenceStyle(phase)),
  );
  return (
      // #25169: overflow-clip rather than hidden: this Run box still clips rounded corners, but it must not become
      // the scroll container a standalone code view's sticky head sticks to (compact tool-view cards included).
      <div className={cx("overflow-clip", compact || bare ? "" : embedded ? "rounded-control bg-inset shadow-hairline" : "rounded-card bg-surface shadow-card", !!cols && "@container")}>
        {cols ? <div className={COLS[cols]}>{drawn}</div> : drawn}
        {more && <MoreLine more={more} busy={rest.busy} onMore={rest.onMore!} onObserveMore={rest.onObserveMore} preserveObserver={!!rest.nodeHandlers} divided={bs.length > 0} />}
      </div>
  );
}

/**
 * "Load more" at a section's end: asked for once when it scrolls into view (the extension answers with the longer view), or
 * when pressed. The line is a new one each time the view changes, so the next page is asked for when it shows again.
 */
function MoreLine({ more, busy, onMore, onObserveMore, divided, preserveObserver = false }: { more: UIMore; busy: string; onMore: (m: UIMore) => void; onObserveMore?: (m: UIMore) => boolean; divided: boolean; preserveObserver?: boolean }) {
  const ref = useRef<HTMLButtonElement>(null);
  const asked = useRef(false);
  const latestOnMore = useRef<(m: UIMore) => boolean | void>(onObserveMore ?? onMore);
  latestOnMore.current = onObserveMore ?? onMore;
  const observerCallback = preserveObserver ? undefined : onMore;
  const pending = busy === more.action.id;
  useEffect(() => {
    asked.current = false; // a new view: its "Load more" may ask once
    const el = ref.current;
    if (!el || typeof IntersectionObserver === "undefined") return;
    const io = new IntersectionObserver((entries) => {
      if (preserveObserver && busy) return;
      if (entries.some((e) => e.isIntersecting) && !asked.current) {
        const accepted = latestOnMore.current(more);
        asked.current = !preserveObserver || accepted !== false;
      }
    }, { rootMargin: "120px" });
    io.observe(el);
    return () => io.disconnect();
    // Stream handlers are version-bound; rebinding alone must not replay an unchanged callback.
  }, [more, observerCallback, preserveObserver ? !!busy : undefined]);
  return (
    <button
      ref={ref}
      type="button"
      disabled={!!busy}
      onClick={() => onMore(more)}
      className={cx("flex w-full items-center justify-center gap-2 px-4 py-2.5 text-[12.5px] whitespace-nowrap text-accent-ink transition-colors enabled:hover:bg-hover disabled:text-ink-3", divided && "border-t border-line")}
    >
      {pending && <Spinner />}
      <span className="truncate">{pending ? t("extensions-viewbody.loading") : more.title || t("extensions-viewbody.load_more")}</span>
    </button>
  );
}

function Metrics({ items, style, className }: { items: UIItem[]; style?: React.CSSProperties; className?: string }) {
  const alone = items.length === 1;
  return (
    <div className={cx("grid gap-x-4 gap-y-3 px-4 py-3", alone ? "grid-cols-1" : items.length === 2 ? "grid-cols-2" : "grid-cols-2 sm:grid-cols-3", className)} style={style}>
      {items.map((it, i) => (
        <div key={i} className="min-w-0">
          <div className="flex min-w-0 items-center gap-1.5 text-[11.5px] text-ink-3">
            {/* UI version 6: the metric's icon, in its color */}
            {glyphOf(it.icon, ROW_ICON) && <Icon name={glyphOf(it.icon, ROW_ICON)!} size={13} className="shrink-0" style={it.icon_color ? { color: hue(it.icon_color) } : undefined} />}
            <span className={cx("min-w-0", alone ? "line-clamp-2 break-words" : "truncate")}>{it.label}</span>
          </div>
          <div className="mt-0.5 flex min-w-0 items-end gap-2">
            <span className={cx("min-w-0 truncate text-[20px] leading-tight font-semibold tabular-nums", TEXT[toneOf(it.tone)])}>{it.value && <Rolling value={it.value} />}</span>
            {it.spark && <Sparkline spark={it.spark} width={64} height={22} className="mb-0.5" />}
          </div>
          {it.detail && <div className="mt-0.5 break-words text-[11.5px] text-ink-3">{it.detail}</div>}
        </div>
      ))}
    </div>
  );
}

function ItemButton(props: { item: UIItem; unified?: boolean; busy: string; onPress: SectionProps["onPress"]; canPress?: ViewHandlers["canPress"]; chosen?: string; nodeHandlers?: ViewHandlers["nodeHandlers"] }) {
  const scoped = props.item.key ? props.nodeHandlers?.(props.item.key) : undefined;
  return <NativeItemButton {...props} {...scoped} />;
}

function NativeItemButton({ item, unified, busy, onPress, canPress, chosen }: { item: UIItem; unified?: boolean; busy: string; onPress: SectionProps["onPress"]; canPress?: ViewHandlers["canPress"]; chosen?: string }) {
  const pinned = usePinnedCardLook();
  if (!item.action) return null;
  const destructive = item.role === "destructive";
  const picked = !!chosen && chosen === item.action.id;
  const disabled = (!!busy && busy !== item.action.id) || (canPress ? !canPress(item.action) : false);
  if (pinned)
    // in the pinned card: a tinted capsule the card's width, the accent's words on its wash over the surface, lighter
    // than the card's gray in light and darker in dark, so they hold 4.5:1 (pinned-look.ts)
    return (
      <button
        type="button"
        disabled={disabled || busy === item.action.id}
        aria-busy={busy === item.action.id || undefined}
        onClick={() => onPress(item.action!, destructive)}
        title={item.title}
        className={cx(
          "flex h-10 w-full min-w-0 items-center justify-center gap-1.5 rounded-full px-4 text-meta font-semibold transition-[background-color,color,transform,opacity,filter] duration-150 enabled:hover:brightness-105 enabled:active:scale-[0.96] disabled:opacity-45",
          destructive ? "text-red" : "text-accent-ink",
        )}
        style={{ background: `color-mix(in srgb, ${destructive ? "var(--red)" : "var(--accent)"} 14%, var(--surface))` }}
      >
        {busy === item.action.id ? <Spinner /> : picked ? <Icon name="check" size={14} stroke={2.1} /> : null}
        <span className="truncate">{item.title}</span>
      </button>
    );
  if (unified) {
    return (
      <button
        type="button"
        disabled={disabled || busy === item.action.id}
        aria-busy={busy === item.action.id || undefined}
        onClick={() => onPress(item.action!, destructive)}
        title={item.title}
        data-primary={item.action.submit ? "true" : undefined}
        className={cx("p-v14-cta-btn", destructive && "text-red")}
      >
        {busy === item.action.id ? <Spinner /> : picked ? <Icon name="check" size={14} stroke={2.1} /> : null}
        <span className="truncate">{item.title}</span>
      </button>
    );
  }
  return (
    <Button
      tone={item.action.submit ? "primary" : "secondary"}
      busy={busy === item.action.id}
      icon={picked ? "check" : undefined}
      disabled={disabled}
      onClick={() => onPress(item.action!, destructive)}
      title={item.title}
      className={cx("max-w-full min-w-0", destructive && "text-red")}
    >
      {/* one line: a title too long for the card is cut short, never wider than it */}
      <span className="truncate">{item.title}</span>
    </Button>
  );
}

function Item(props: Omit<SectionProps, "section" | "embedded" | "onMore" | "bare"> & { item: UIItem }) {
  const scoped = props.item.key ? props.nodeHandlers?.(props.item.key) : undefined;
  if (!scoped) return <NativeItem {...props} />;
  const handlers = { ...props, ...scoped };
  const custom = props.renderItem?.(props.item, handlers);
  return <div data-native-key={props.item.key}>{custom === undefined ? <NativeItem {...handlers} /> : custom}</div>;
}

function NativeItem({ item: it, compact, unified, values, setValue, busy, onPress, onChoose, canPress, chosen, locked, onAct, onPicked, draft, local, nativeFetch, nativeAvailable, renderHtml, model, onModelChange, exportMode, readOnly, ...v6 }: Omit<SectionProps, "section" | "embedded" | "onMore" | "bare"> & { item: UIItem }) {
  const manager = useLinkManager();
  const pressable = (a: UIAction) => (canPress ? canPress(a) : true);
  const tiles = { glyphs: ROW_ICON, busy, onPress, canPress, ...v6 };
  const code = { act: onAct ?? ((a: UIAction) => onPress(a)), busy: locked ? busy || "stream-locked" : busy, reveal: revealDiff, local, fetch: nativeFetch, canFetch: nativeAvailable };
  switch (it.type) {
    case "html":
      return renderHtml ? renderHtml(it) : null;
    case "header":
      return <CodeItem><Header item={it} native={!!local} /></CodeItem>;
    case "breadcrumb":
      return <CodeItem><Breadcrumb item={it} {...code} /></CodeItem>;
    case "file_tree":
      return <CodeItem><FileTree item={it} onPicked={onPicked} {...code} /></CodeItem>;
    case "code":
      return <CodeItem><CodeView item={it} {...code} /></CodeItem>;
    case "diff":
      return <CodeItem key={local?.identity}><DiffView item={it} {...code} /></CodeItem>;
    case "comment_thread":
      return <CodeItem><CommentThread item={it} {...code} /></CodeItem>;
    case "composer":
      return locked && !local ? null : <CodeItem><Composer item={it} draft={draft} {...code} /></CodeItem>;
    case "chart":
      return (
        // the chart's own frame (header, detail) around an empty plot of its height while its chunk loads, so the
        // page-level Suspense never shows and nothing jumps
        <Suspense fallback={<ChartFrame item={it} compact={compact}><div aria-hidden data-chart-placeholder style={{ height: plotHeight(compact) + LABEL_H }} /></ChartFrame>}>
          <ExtensionChart item={it} compact={compact} />
        </Suspense>
      );
    // UI version 6
    case "image":
      return <ImageItem item={it} compact={compact} onImageFailed={v6.onImageFailed} />;
    case "grid":
      return <Grid item={it} compact={compact} {...tiles} />;
    case "carousel":
      return <Carousel item={it} compact={compact} {...tiles} />;
    case "markdown":
      return <ViewMarkdown text={it.text ?? ""} compact={compact} />;
    case "table":
      return <ViewTable item={it} compact={compact} readOnly={readOnly || exportMode} />;
    case "empty":
      return <Empty item={it} compact={compact} busy={busy} onPress={onPress} />;
    case "loading":
      return (
        <div className={cx("flex items-center justify-center gap-2 px-4 text-[12.5px] text-ink-3", compact ? "py-3" : "py-6")}>
          <Spinner />
          <span className="truncate">{it.title || t("extensions-viewbody.loading")}</span>
        </div>
      );
    // UI version 10: a graph is a canvas of its own (ViewBody10.tsx), drawn from its own chunk; the space keeps its
    // height meanwhile, so the page does not jump when it comes in. The canvas itself reads whose view it is (the
    // extension, else the page's own path) from lib/extension-owner.tsx's context, so two owners' canvases never share
    // what a key keeps.
    case "graph":
    case "scene": {
      const Canvas = it.type === "graph" ? GraphCanvas : SceneCanvas;
      return (
        <div className={compact ? "" : "graph-shell"}>
          <Suspense fallback={<div className={compact ? "px-4 py-3" : "graph-canvas w-full"} aria-hidden>{compact && <div className="graph-preview" />}</div>}>
            <Canvas item={it} compact={compact} busy={busy} onPress={onPress} canPress={canPress} readOnly={readOnly} />
          </Suspense>
        </div>
      );
    }
    case "map":
      return (
        <Suspense
          fallback={(
            <div className={compact ? "px-4 py-3" : "w-full"} style={compact ? undefined : { height: "clamp(320px, 70dvh, 900px)" }} aria-hidden>
              {compact && <div style={{ height: 200 }} />}
            </div>
          )}
        >
          <MapCanvas item={it} compact={compact} busy={busy} onPress={onPress} canPress={canPress} />
        </Suspense>
      );
    case "stat_grid":
      return <StatGrid item={it} compact={compact} unified={unified} exportMode={exportMode} />;
    case "segmented":
      return <Segmented item={it} value={values[it.name ?? ""] ?? it.value ?? ""} busy={!!busy || locked || (it.action ? !pressable(it.action) : false)} pending={busy === it.action?.id} onChoose={(v) => onChoose(it, v)} />;
    case "text": {
      const style = it.style ?? "body";
      if (style === "code")
        return (
          <div className="px-4 py-2.5">
            <pre className="overflow-x-auto rounded-[8px] bg-inset px-2.5 py-2 font-mono text-[11.5px] leading-relaxed whitespace-pre-wrap break-all text-ink-2 shadow-hairline select-text">{it.text}</pre>
          </div>
        );
      // UI version 6: a section's big title and a small heading (headings, so a screen reader can move by them)
      if (style === "title" || style === "headline") {
        const H = style === "title" ? "h3" : "h4";
        return <H className={cx("px-4 break-words text-ink select-text", style === "title" ? "pt-3 pb-1 text-[17px] leading-snug font-semibold" : "pt-2.5 pb-0.5 text-[14px] leading-snug font-semibold")}>{it.text}</H>;
      }
      return (
        <p className={cx("px-4 py-2.5 leading-relaxed whitespace-pre-wrap break-words select-text", style === "secondary" ? "text-[12.5px] text-ink-2" : style === "caption" ? "text-[11.5px] text-ink-3" : "text-[13px] text-ink")}>
          {it.text}
        </p>
      );
    }
    case "metric":
      return <Metrics items={[it]} />;
    case "progress": {
      const pct = percent(it.ratio);
      const tone = toneOf(it.tone);
      return (
        <div className="px-4 py-2.5">
          <div className="flex items-baseline gap-3">
            <span className="min-w-0 flex-1 truncate text-[13px] text-ink">{it.label}</span>
            {it.detail && <span className={cx("shrink-0 truncate text-[12px] tabular-nums", tone === "neutral" ? "text-ink-3" : TEXT[tone])}>{it.detail}</span>}
          </div>
          <div className="mt-1.5 h-1.5 overflow-hidden rounded-full bg-hover-2" role="progressbar" aria-label={it.label} aria-valuenow={pct} aria-valuemin={0} aria-valuemax={100}>
            <div className={cx("h-full rounded-full transition-[width] duration-300", BAR[tone])} style={{ width: `${pct}%`, transitionTimingFunction: EASE }} />
          </div>
        </div>
      );
    }
    case "row":
      return <Row item={it} busy={busy} onPress={onPress} pressable={pressable} chosen={chosen} h={v6} />;
    case "button":
      return (
        <div className={unified ? "p-v14-action-row" : "px-4 py-2.5"}>
          <ItemButton item={it} unified={unified} busy={busy} onPress={onPress} canPress={canPress} chosen={chosen} />
        </div>
      );
    case "link": {
      if (!isHttps(it.url)) return null;
      const host = new URL(it.url!).host;
      return (
        <a
          href={it.url}
          target="_blank"
          rel="noreferrer noopener"
          onClick={(e) => {
            if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey) return;
            e.preventDefault();
            openLink(it.url!, it.title, manager);
          }}
          className="flex items-center gap-3 px-4 py-2.5 whitespace-nowrap transition-colors hover:bg-hover"
        >
          <span className="min-w-0 flex-1 truncate text-[13px] text-accent-ink">{it.title || host}</span>
          <span className="min-w-0 shrink truncate text-[12px] text-ink-3">{host}</span>
          <Icon name="external" size={12} className="shrink-0 text-ink-3" />
        </a>
      );
    }
    case "field":
      return <><Field item={it} value={values[it.name ?? ""] ?? ""} locked={locked || !!local && it.kind === "secret"} onChange={(v) => it.name && setValue(it.name, v)} />{local && it.detail !== undefined && <p className="px-4 pb-2 text-xs text-ink-3">{it.detail}</p>}</>;
    case "divider":
      return <div role="separator" className="mx-4 my-1 border-t border-line" />;
    // UI version 14: native reactive visual primitives & local control bar (lazy chunk, off idle tier)
    case "cell_strip":
    case "matrix_grid":
    case "diagram":
    case "formula":
    case "control_bar":
      return (
        <Suspense fallback={null}>
          <ViewBody14Item item={it} model={model} onModelChange={readOnly ? undefined : onModelChange} exportMode={readOnly || exportMode} />
        </Suspense>
      );
    default:
      return null;
  }
}

// stat_grid: 2 a row when narrow, 3 when there is room, all in one row when wide (a container query: a card is narrow
// on a wide page)
const STAT_COLS: Record<number, string> = {
  1: "grid-cols-1",
  2: "grid-cols-2",
  3: "grid-cols-2 @xs:grid-cols-3",
  4: "grid-cols-2 @lg:grid-cols-4",
  5: "grid-cols-2 @xs:grid-cols-3 @2xl:grid-cols-5",
  6: "grid-cols-2 @xs:grid-cols-3 @2xl:grid-cols-6",
};

const STAT_UNIT_SPACE_RE = /^([+-]?\d[\d,.]*)(\s+)([A-Za-z/%][A-Za-z0-9/%._-]*|\/\s*\d+)$/;
const STAT_UNIT_PCT_RE = /^([+-]?\d[\d,.]*)(%)$/;

function splitStatValue(raw: string): { main: string; sep: string; unit: string } | null {
  const m1 = STAT_UNIT_SPACE_RE.exec(raw);
  if (m1) return { main: m1[1], sep: m1[2], unit: m1[3] };
  const m2 = STAT_UNIT_PCT_RE.exec(raw);
  if (m2) return { main: m2[1], sep: "", unit: m2[2] };
  return null;
}

function StatGrid({ item, compact, unified, exportMode }: { item: UIItem; compact?: boolean; unified?: boolean; exportMode?: boolean }) {
  const stats = (item.stats ?? []).slice(0, 6);
  if (unified) {
    return (
      <div className="@container">
        <div className="p-v14-stat-grid" data-cols={Math.min(3, Math.max(1, stats.length))}>
          {stats.map((st, i) => {
            const tone = toneOf(st.tone);
            const parts = splitStatValue(st.value);
            return (
              <div key={i} className="p-v14-stat-cell">
                <div className="p-v14-stat-label truncate">{st.label}</div>
                <div className="p-v14-stat-value-row" title={st.value}>
                  {parts ? (
                    <>
                      <span className="p-v14-stat-num">{exportMode ? parts.main : <Rolling value={parts.main} />}</span>
                      {parts.sep}
                      <span className="p-v14-stat-unit" data-tight={parts.sep ? undefined : "1"}>{parts.unit}</span>
                    </>
                  ) : (
                    <span className="p-v14-stat-num truncate">{exportMode ? st.value : <Rolling value={st.value} />}</span>
                  )}
                </div>
                {st.spark && <Sparkline spark={st.spark} width={64} height={18} className="mt-1.5" />}
                {st.detail && (
                  <div className="p-v14-stat-detail" data-tone={tone}>
                    {tone !== "neutral" && <span className="p-v14-dot" data-tone={tone} aria-hidden="true" />}
                    <span className="truncate">{st.detail}</span>
                  </div>
                )}
              </div>
            );
          })}
        </div>
      </div>
    );
  }
  return (
    <div className="@container">
      <div className={cx("grid gap-x-4 gap-y-3 px-4", compact ? "py-2" : "py-3", STAT_COLS[stats.length] ?? STAT_COLS[6])}>
        {stats.map((st, i) => {
          const tone = toneOf(st.tone);
          return (
            <div key={i} className="min-w-0">
              <div className="truncate text-[11.5px] text-ink-3">{st.label}</div>
              <div className={cx("mt-0.5 truncate leading-tight font-semibold text-ink", compact ? "text-[18px]" : "text-[20px]")} title={st.value}>
                {exportMode ? st.value : <Rolling value={st.value} />}
              </div>
              {/* UI version 6: the stat's trend, under its number (beside it, a narrow column would cut the number short) */}
              {st.spark && <Sparkline spark={st.spark} width={64} height={18} className="mt-1" />}
              {st.detail && <div className={cx("mt-0.5 truncate text-[11.5px] tabular-nums", tone === "neutral" ? "text-ink-3" : TEXT[tone])}>{st.detail}</div>}
            </div>
          );
        })}
      </div>
    </div>
  );
}

/** segmented: one of a few, acting as soon as it is chosen (the choice shows at once, the view follows). */
function Segmented({ item, value, busy, pending, onChoose }: { item: UIItem; value: string; busy: boolean; pending: boolean; onChoose: (v: string) => void }) {
  const choices = item.choices ?? [];
  return (
    <div className="flex items-center gap-2 px-4 py-2.5">
      <SegmentedTrack role="radiogroup" label={item.label || item.name || ""} className="flex max-w-full items-center gap-0.5 overflow-x-auto rounded-control p-0.5" thumbClassName="rounded-[6px]">
        {choices.map((c) => {
          const on = c.value === value;
          return (
            <button
              key={c.value}
              type="button"
              role="radio"
              aria-checked={on}
              data-selected={on}
              disabled={busy && !on}
              onClick={() => !on && onChoose(c.value)}
              className={cx(
                "relative z-[1] flex h-7 shrink-0 items-center whitespace-nowrap rounded-[6px] px-2.5 text-[12px] transition-colors duration-150 disabled:opacity-60",
                on ? "font-medium text-ink" : "text-ink-3 hover:text-ink-2",
              )}
            >
              {c.title || c.value}
            </button>
          );
        })}
      </SegmentedTrack>
      {pending && <Spinner />}
    </div>
  );
}

function Field({ item: it, value, locked, onChange }: { item: UIItem; value: string; locked?: boolean; onChange: (v: string) => void }) {
  const id = `extension-ui-${it.name}`;
  if (it.kind === "toggle")
    return (
      <div className="px-4 py-2.5">
        <div className="flex items-center gap-3">
          <span className="min-w-0 flex-1 truncate text-[13px] text-ink">{it.label}</span>
          <Switch on={value === "true"} disabled={locked} onChange={(on) => onChange(on ? "true" : "false")} label={it.label || it.name || ""} />
        </div>
        {it.detail && <p className="mt-1 text-[11.5px] leading-relaxed text-ink-3">{it.detail}</p>}
      </div>
    );
  const problem = it.kind === "number" ? numberProblem(value) : "";
  let control: React.ReactNode;
  // UI version 6
  if (it.kind === "date" || it.kind === "time" || it.kind === "datetime") control = <DateInput id={id} item={it} value={value} locked={locked} onChange={onChange} />;
  else if (it.kind === "multiline") control = <MultilineInput id={id} item={it} value={value} locked={locked} onChange={onChange} />;
  else if (it.kind === "multichoice") control = <MultiChoice id={id} item={it} value={value} locked={locked} onChange={onChange} />;
  else if (it.kind === "choice") {
    const choices = it.choices ?? [];
    control =
      choices.length <= 4 ? (
        <div id={id} role="radiogroup" aria-label={it.label} className="flex flex-wrap gap-1.5">
          {choices.map((c) => {
            const on = value === c.value;
            return (
              <button
                key={c.value}
                type="button"
                role="radio"
                aria-checked={on}
                disabled={locked}
                onClick={() => onChange(c.value)}
                className={cx(
                  "flex h-7 items-center gap-1.5 whitespace-nowrap rounded-full px-2.5 text-[12px] transition-[background-color,box-shadow,color] duration-150 disabled:opacity-60",
                  on ? "bg-accent-tint font-medium text-accent-ink shadow-[inset_0_0_0_1px_var(--accent)]" : "text-ink-2 shadow-hairline hover:bg-hover",
                )}
              >
                {on && <Icon name="check" size={12} stroke={2.2} />}
                {c.title || c.value}
              </button>
            );
          })}
        </div>
      ) : (
        <select id={id} value={value} disabled={locked} onChange={(e) => onChange(e.target.value)} className={cx(inputClass, "max-w-[320px]")}>
          {choices.map((c) => (
            <option key={c.value} value={c.value}>
              {c.title || c.value}
            </option>
          ))}
        </select>
      );
  } else {
    control = (
      <input
        id={id}
        type={it.kind === "secret" ? "password" : "text"}
        inputMode={it.kind === "number" ? "decimal" : undefined}
        value={value}
        disabled={locked}
        onChange={(e) => onChange(e.target.value)}
        placeholder={it.placeholder}
        spellCheck={false}
        autoComplete={it.kind === "secret" ? "new-password" : "off"}
        autoCapitalize="off"
        className={cx(inputClass, it.kind === "number" && "max-w-[200px] font-mono", it.kind === "secret" && "font-mono", problem && "shadow-[inset_0_0_0_1px_var(--red)]")}
      />
    );
  }
  return (
    <div className="px-4 py-2.5">
      <label htmlFor={id} className="mb-1.5 block text-[12px] font-medium text-ink-2">
        {it.label}
      </label>
      {control}
      {it.detail && <p className="mt-1 text-[11.5px] leading-relaxed text-ink-3">{it.detail}</p>}
      {problem && (
        <p role="alert" className="mt-1 text-[11.5px] text-red">
          {problem}
        </p>
      )}
    </div>
  );
}


// ── UI version 3 ─────────────────────────────────────────

/** A row's icon from the fixed vocabulary, as one of the web's icons (icon-map.ts, shared with a nav_page's, #16281). */
export { ROW_ICON };

/** What leads a row: its icon (UI version 6: in its color), a picture (its initials until it loads, or when it does not), or a thumbnail. */
function RowLead({ item, onImageFailed }: { item: UIItem; onImageFailed?: () => void }) {
  // UI version 6: an https url, or the hub's path for the extension's own picture (ref)
  const thumb = useImage(item.thumbnail, onImageFailed);
  const avatar = useImage(item.avatar, onImageFailed);
  if (item.thumbnail) {
    const wide = item.thumbnail.aspect === "wide";
    return (
      <span className={cx("flex shrink-0 items-center justify-center overflow-hidden rounded-[8px] bg-inset shadow-hairline", wide ? "h-9 w-16" : "size-10")}>
        {thumb.url ? <img src={thumb.url} alt="" referrerPolicy="no-referrer" loading="lazy" onError={thumb.onError} className="size-full object-cover" /> : <Icon name="image" size={14} className="text-ink-3" />}
      </span>
    );
  }
  if (item.avatar) {
    return (
      <span className="flex size-8 shrink-0 items-center justify-center overflow-hidden rounded-full bg-accent-tint text-[12px] font-medium text-accent-ink">
        {avatar.url ? <img src={avatar.url} alt="" referrerPolicy="no-referrer" loading="lazy" onError={avatar.onError} className="size-full object-cover" /> : initials(item.avatar.text, item.title)}
      </span>
    );
  }
  const glyph = glyphOf(item.icon, ROW_ICON);
  if (!glyph) return null;
  const colored = !!colorOf(item.icon_color);
  return (
    <span
      className={cx("flex size-7 shrink-0 items-center justify-center rounded-[8px]", colored ? "" : "bg-inset text-ink-2 shadow-hairline")}
      style={colored ? { background: hueTint(item.icon_color), color: hue(item.icon_color) } : undefined}
    >
      <Icon name={glyph} size={14} />
    </span>
  );
}

/**
 * A row: what leads it, its title and subtitle, its value (UI version 6: with a spark), its badge; pressing it does its
 * action. UI version 6: a switch or a stepper at its end (a slider on a line under it), and its extra actions in a
 * menu (right click, a long press, the … button). The control and the … sit beside the row's button, never in it.
 */
function Row({ item: it, busy, onPress, pressable, chosen, h }: { item: UIItem; busy: string; onPress: ViewHandlers["onPress"]; pressable: (a: UIAction) => boolean; chosen?: string; h: V6Handlers }) {
  const menu = useRowMenu(it.actions, ROW_ICON, onPress, !busy);
  const pinned = usePinnedCardLook();
  const c = it.control;
  const slider = c?.kind === "slider";
  const body = (
    <>
      <RowLead item={it} onImageFailed={h.onImageFailed} />
      {pinned ? (
        <PinnedRowLines item={it} />
      ) : (
      <div className="min-w-0 flex-1">
        <div className="truncate text-[13px] text-ink">{it.title}</div>
        {/* read, not cut at one line: two lines at most, as iOS draws it (#13605); the row's button never wraps */}
        {it.subtitle && <div className="mt-0.5 line-clamp-2 text-submeta break-words whitespace-normal text-ink-3">{it.subtitle}</div>}
      </div>
      )}
      {it.spark && <Sparkline spark={it.spark} />}
      {it.value && !slider && <span className="min-w-0 max-w-[45%] truncate text-[12.5px] text-ink-2 tabular-nums"><Rolling value={it.value} /></span>}
      {/* a slider's row says the value it is at, as the thumb moves */}
      {slider && <span className="shrink-0 truncate text-[12.5px] text-ink-2 tabular-nums">{sliderText(c, h)}</span>}
      {it.badge?.text && !pinned && <Badge badge={it.badge} />}
      {it.action && (busy === it.action.id ? <Spinner /> : <Icon name={chosen === it.action.id ? "check" : "chevronRight"} size={12} stroke={2} className={cx("shrink-0", chosen === it.action.id ? "text-accent" : "text-ink-3")} />)}
    </>
  );
  const line = it.action ? (
    <button
      type="button"
      disabled={!!busy || !pressable(it.action)}
      aria-pressed={chosen ? chosen === it.action.id : undefined}
      onClick={() => onPress(it.action!)}
      className={cx("flex min-w-0 flex-1 w-full items-center gap-3", pinned ? "py-1.5" : "py-2.5", "pl-4 text-left whitespace-nowrap transition-colors enabled:hover:bg-hover", chosen === it.action.id && "bg-accent-tint", c && !slider ? "pr-2" : menu.button ? "pr-1" : "pr-4")}
    >
      {body}
    </button>
  ) : (
    <div className={cx("flex min-w-0 flex-1 items-center gap-3", pinned ? "py-1.5" : "py-2.5", "pl-4 whitespace-nowrap", c && !slider ? "pr-2" : menu.button ? "pr-1" : "pr-4")}>{body}</div>
  );
  if (!c && !menu.button) return line;
  return (
    <div {...menu.props} className="group/row">
      <div className="flex items-center">
        {line}
        {c && !slider && (
          <span className={cx("flex shrink-0 items-center", menu.button ? "pr-1" : "pr-4")}>
            <TrailingControl control={c} label={it.title || c.name} h={h} />
          </span>
        )}
        {menu.button && <span className="flex shrink-0 items-center pr-3">{menu.button}</span>}
      </div>
      {slider && <SliderLine control={c} label={it.title || c.name} h={h} />}
      {menu.menu}
    </div>
  );
}

/**
 * A row's lines in the pinned card (pinned-look.ts): its title in the card's size, its subtitle in two lines at most,
 * and its badge leading the subtitle as words in its color before " · ", or, without a subtitle, the title as a tag on
 * a 14% wash of its color (the iPhone's `pinnedLines`).
 */
function PinnedRowLines({ item: it }: { item: UIItem }) {
  const badge = it.badge?.text ? it.badge : undefined;
  const ink = badge ? pinnedBadgeInk(badge) : undefined;
  const wash = badge && (colorOf(badge.color) && toneOf(badge.tone) === "neutral" ? hueTint(badge.color) : `color-mix(in srgb, ${ink} 14%, transparent)`);
  return (
    <div className="min-w-0 flex-1">
      <div className="flex min-w-0 items-center gap-1.5">
        {badge && !it.subtitle && <span className="shrink-0 rounded-chip px-1.5 text-label font-semibold" style={{ color: ink, background: wash }}>{badge.text}</span>}
        <span className="min-w-0 truncate text-meta text-ink">{it.title}</span>
      </div>
      {it.subtitle && (
        <div className="mt-0.5 line-clamp-2 text-label leading-snug break-words whitespace-normal text-ink-2">
          {badge && <><span className="font-semibold" style={{ color: ink }}>{badge.text}</span>{" · "}</>}
          {it.subtitle}
        </div>
      )}
    </div>
  );
}

/** A slider row's value as shown (the user's while it is on its way). */
function sliderText(c: NonNullable<UIItem["control"]>, h: V6Handlers): string {
  const v = Number(h.controls?.[c.name] ?? c.value ?? c.min ?? 0);
  return c.display && v === c.value ? c.display : `${v}${c.unit ? ` ${c.unit}` : ""}`;
}

const markdown = onDemand(() => import("./ViewMarkdown"));

/** A renderer supplied by image export so the capture measures rich card content on its first draw. */
export const ViewMarkdownRenderer = createContext<typeof import("./ViewMarkdown").ViewMarkdown | null>(null);

export function ViewMarkdown({ text, compact }: { text: string; compact?: boolean }) {
  const supplied = useContext(ViewMarkdownRenderer);
  const module = markdown.useModule(!supplied && Boolean(text));
  const Render = supplied ?? module?.ViewMarkdown;
  const body = text.slice(0, 20_000);
  return (
    <div className={cx("prose-j prose-sm px-4 py-2.5 select-text", compact && "prose-compact")}>
      {Render ? <Render text={body} /> : <div className="whitespace-pre-wrap break-words">{body}</div>}
    </div>
  );
}

/** empty: nothing here yet, in the web's empty-state look, with a button to do something about it. */
function Empty({ item, compact, busy, onPress }: { item: UIItem; compact?: boolean; busy: string; onPress: ViewHandlers["onPress"] }) {
  const glyph = glyphOf(item.icon, ROW_ICON);
  // UI version 6: the icon in its color
  const tinted = colorOf(item.icon_color) ? { background: hueTint(item.icon_color), color: hue(item.icon_color) } : undefined;
  return (
    <div className={cx("flex flex-col items-center gap-2 px-6 text-center", compact ? "py-4" : "py-8")}>
      <span className={cx("flex size-9 items-center justify-center rounded-[10px]", tinted ? "" : "bg-inset text-ink-3 shadow-hairline")} style={tinted}>
        <Icon name={glyph ?? "extension"} size={16} />
      </span>
      <p className="text-[13px] font-medium text-ink">{item.title}</p>
      {item.detail && <p className="max-w-[420px] text-[12px] leading-relaxed break-words text-ink-3">{item.detail}</p>}
      {item.button && (
        <Button tone="secondary" busy={busy === item.button.action.id} disabled={!!busy && busy !== item.button.action.id} onClick={() => onPress(item.button!.action)} className="mt-1">
          {item.button.title}
        </Button>
      )}
    </div>
  );
}
