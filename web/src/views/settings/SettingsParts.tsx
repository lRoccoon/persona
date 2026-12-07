import { createContext, useContext, useEffect, useId, useRef } from "react";
import { t } from "../../i18n";
import { Button, Collapse, cx, EASE, Pill } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { InsideTocGroupContext, useTocItem } from "./SettingsToc";

/** Settings' one field look: every select, text, number and time box on its pages has this height, size, fill and focus
 *  ring (the owner, 2026-12-02: one design language for the controls of the long page). */
const FIELD =
  "h-8 rounded-control bg-field px-2.5 text-meta text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";
/** A field across its row or form. */
export const settingsInputClass = `w-full ${FIELD}`;
/** A field as wide as its content within a row (a select, a time); a finger's height on a touch screen. */
export const settingsFieldClass = `min-w-0 max-w-full ${FIELD} pointer-coarse:min-h-11`;

/** Settings as one long page explains the row under the pointer or the focus on the right (SettingsOverview.tsx), so
 *  a row's hint stays one line there even where it would wrap. */
export const HintsInPanel = createContext(false);

/** Settings v2 keeps row hints to a single crisp line with the full text on hover. */
export const CompactRowHints = createContext(false);

export function Group({
  title,
  tocTitle,
  footer,
  children,
  right,
  anchor,
  toc = true,
}: {
  title?: React.ReactNode;
  /** Optional override label registered in SettingsToc when autoGroupToc is active (defaults to rendered title text). */
  tocTitle?: string;
  footer?: React.ReactNode;
  children: React.ReactNode;
  right?: React.ReactNode;
  anchor?: string;
  /** Whether this top-level Group registers into SettingsToc when autoGroupToc is active (default: true). */
  toc?: boolean;
}) {
  const fallbackId = useId();
  const sectionRef = useRef<HTMLElement>(null);
  const titleRef = useRef<HTMLHeadingElement>(null);
  const hasTocTitle = title != null || Boolean(tocTitle?.trim());
  const { mode, autoGroupToc } = useTocItem(
    anchor ? `group-${anchor}-${fallbackId}` : `group-${fallbackId}`,
    sectionRef,
    titleRef,
    toc && hasTocTitle,
    title,
    tocTitle,
  );
  return (
    <section
      ref={sectionRef}
      className={cx("mb-6", autoGroupToc && toc && hasTocTitle && (mode === "pills" ? "scroll-mt-14" : "scroll-mt-6"))}
      data-group=""
      data-settings-group={anchor}
    >
      {(title || right) && (
        <div className="mb-1.5 flex items-end gap-2 px-1">
          <h2 ref={titleRef} data-group-title="" className="flex-1 text-[12px] font-medium text-ink-3">{title}</h2>
          {right}
        </div>
      )}
      <InsideTocGroupContext.Provider value={true}>
        <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card">{children}</div>
      </InsideTocGroupContext.Provider>
      {footer && <p data-group-footer="" className="mt-1.5 px-1 text-[11.5px] leading-relaxed text-ink-3">{footer}</p>}
    </section>
  );
}

/** "Advanced": folded by default. */
export function Disclosure({ title, open, onToggle, children, badge }: { title: string; open: boolean; onToggle: () => void; children: React.ReactNode; badge?: string }) {
  const panelId = useId();
  return (
    <div className="rounded-card bg-inset shadow-hairline">
      <button type="button" onClick={onToggle} aria-expanded={open} aria-controls={panelId} className="touch-hit flex w-full items-center gap-2 px-3 py-2.5 text-left text-[12.5px] font-medium text-ink-2 hover:text-ink">
        <Icon name="chevron" size={10} stroke={2.4} className="transition-transform duration-150" style={{ transform: open ? "none" : "rotate(-90deg)" }} />
        <span className="whitespace-nowrap">{title}</span>
        {badge && <span className="truncate text-[11px] font-normal text-ink-3">{badge}</span>}
      </button>
      <div id={panelId}>
        <Collapse open={open} lazy>
          <div className="flex flex-col gap-3 px-3 pt-1 pb-3">{children}</div>
        </Collapse>
      </div>
    </div>
  );
}

/** A host-owned settings area containing several cards (extension configuration, for example). */
/** A section of an extension's page; `showTitle` false keeps its name for assistive technology only (#8853). */
export function SettingsSection({ name, title, showTitle = true, children }: { name: string; title: string; showTitle?: boolean; children: React.ReactNode }) {
  return (
    <section data-extension-section={name} aria-label={title}>
      {showTitle && <h2 className="mb-1.5 px-1 text-label font-medium text-ink-3">{title}</h2>}
      {children}
    </section>
  );
}

export function SettingsHint({ children, id, caution, alert }: { children: React.ReactNode; id?: string; caution?: boolean; alert?: boolean }) {
  return <p id={id} role={alert ? "alert" : undefined} className={cx("px-4 py-2.5 text-[11.5px] leading-relaxed", alert ? "text-red" : caution ? "text-orange" : "text-ink-3")}>{children}</p>;
}

// A row's destructive action, confirmed in the row itself: the trigger gives way to "Cancel" and the confirm button. A
// popover under the trigger would be clipped by the card (Group's overflow-hidden) on the card's last row (#1504).
export function RowConfirm({ open, trigger, confirm, busy, onCancel, onConfirm, alignEnd }: {
  open: boolean;
  trigger: React.ReactNode;
  confirm: string;
  busy?: boolean;
  onCancel: () => void;
  onConfirm: () => void;
  /** Keep the trigger and confirmation in one right-aligned flex item in a card footer. */
  alignEnd?: boolean;
}) {
  // Settings rows lay out the controls directly. A card footer orders the whole group as its last flex item.
  const box = useRef<HTMLSpanElement>(null);
  // which of the trigger's controls had the focus, counted from the end (ShortcutSettings' recorder keeps its place there
  // while the reset / clear buttons before it come and go), so closing hands it back to the same one
  const fromEnd = useRef(-1);
  const was = useRef(open);
  useEffect(() => {
    if (was.current === open) return;
    was.current = open;
    const el = box.current;
    if (!el) return;
    const list = [...el.querySelectorAll<HTMLElement>(FOCUSABLE)];
    // open: the trigger that had the focus is gone, so it goes to "Cancel" rather than dropping to <body>
    if (open) return list[0]?.focus({ preventScroll: true });
    // closed: back to the trigger, unless the focus has already moved somewhere else on purpose
    const active = document.activeElement;
    if (active && active !== document.body && !el.contains(active)) return;
    (list[list.length - 1 - fromEnd.current] ?? list[0])?.focus({ preventScroll: true });
  }, [open]);
  const remember = (e: React.FocusEvent) => {
    if (open || !box.current) return;
    const list = [...box.current.querySelectorAll<HTMLElement>(FOCUSABLE)];
    const i = list.indexOf(e.target as HTMLElement);
    if (i >= 0) fromEnd.current = list.length - 1 - i;
  };
  return (
    <span ref={box} className={alignEnd ? "ml-auto flex min-w-0 justify-end" : "contents"} onFocus={remember}>
      {open ? (
        <span
          className="flex shrink-0 items-center gap-1"
          style={{ animation: `pop-in 160ms ${EASE} both`, transformOrigin: alignEnd ? "right" : undefined }}
          onKeyDown={(e) => {
            if (e.key !== "Escape" || busy) return;
            e.preventDefault();
            e.stopPropagation();
            onCancel();
          }}
        >
          <Button tone="quiet" disabled={busy} onClick={onCancel}>
            {t("common.cancel")}
          </Button>
          <Button tone="danger" busy={busy} onClick={onConfirm}>
            {confirm}
          </Button>
        </span>
      ) : (
        trigger
      )}
    </span>
  );
}

const FOCUSABLE = 'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

/** `wrapHint`: the hint wraps onto more lines instead of being cut at one (a sentence that says what the row does).
 *  `anchor`: the row's `data-settings-row`, where a settings search result (settings/search.ts) scrolls to. */
export function Row({ label, hint, children, onClick, mono, icon, wrapHint, wrapValue, stackOnNarrow, wrapLabel, anchor }: { label: React.ReactNode; hint?: React.ReactNode; children?: React.ReactNode; onClick?: () => void; mono?: boolean; icon?: IconName; wrapHint?: boolean; wrapValue?: boolean; stackOnNarrow?: boolean; wrapLabel?: boolean; anchor?: string }) {
  const inPanel = useContext(HintsInPanel);
  const compactHints = useContext(CompactRowHints);
  const wraps = wrapHint && !inPanel && !compactHints;
  const hintTitle = compactHints && typeof hint === "string" ? hint : undefined;
  const body = (
    <>
      {icon && (
        <span className="flex size-7 shrink-0 items-center justify-center rounded-control bg-inset text-ink-2 shadow-hairline">
          <Icon name={icon} size={14} />
        </span>
      )}
      <div className="min-w-0 flex-1">
        <div data-row-label="" className={cx("text-meta text-ink", wrapLabel ? "whitespace-normal leading-snug" : "truncate")}>{label}</div>
        {hint && (
          <div
            data-row-hint=""
            data-compact-hint={compactHints ? "" : undefined}
            title={hintTitle}
            className={cx("mt-0.5 text-submeta text-ink-3", wraps ? "whitespace-normal leading-snug" : "truncate")}
          >
            {hint}
          </div>
        )}
      </div>
      {children !== undefined && <div className={cx("flex min-w-0 items-center gap-2 text-[12.5px] text-ink-2", wrapValue ? "max-w-1/2 shrink break-all" : "shrink-0", stackOnNarrow && "max-sm:w-full", mono && "font-mono")}>{children}</div>}
      {onClick && <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />}
    </>
  );
  return onClick ? (
    <button type="button" onClick={onClick} data-row="" data-settings-row={anchor} className="flex w-full items-center gap-3 whitespace-nowrap px-4 py-2.5 text-left transition-colors hover:bg-hover pointer-coarse:min-h-11">
      {body}
    </button>
  ) : (
    <div data-row="" data-settings-row={anchor} className={cx("flex gap-3 px-4 py-2.5", stackOnNarrow ? "flex-col items-stretch sm:flex-row sm:items-center" : "items-center")}>{body}</div>
  );
}

/** A group's content that could not be read: what went wrong, and a button to read it again. */
export function RowFailed({ text, retry, onRetry }: { text: React.ReactNode; retry: string; onRetry: () => void }) {
  return (
    <div className="flex items-center gap-3 px-4 py-3">
      <p className="min-w-0 flex-1 text-[12.5px] text-red">{text}</p>
      <Button tone="secondary" icon="retry" onClick={onRetry}>
        {retry}
      </Button>
    </div>
  );
}

// The switch lives with the other atoms now (the chat's ultracode switch uses it too, #3428), and so does the pill (the idle
// extension renderer uses it, and SettingsParts is not on the first screen); settings pages keep importing both from here.
const settingsMetaLabels = {
  device: "settings-meta.device",
  synced: "settings-meta.synced",
  assistant: "settings-meta.assistant",
  server: "settings-meta.server",
  nextSession: "settings-meta.next_session",
  restart: "settings-meta.restart",
} as const;

/** Scope or timing for a setting whose effect would otherwise be easy to misread. */
export function SettingMetaBadge({ kind }: { kind: keyof typeof settingsMetaLabels }) {
  return <Pill tone={kind === "restart" ? "orange" : undefined} wrap>{t(settingsMetaLabels[kind])}</Pill>;
}

export { Pill, Switch } from "../../ui/atoms";
