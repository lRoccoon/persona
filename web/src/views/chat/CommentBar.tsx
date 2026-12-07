// Floating one-line comment bar (#11585, #18301): anchored at selected transcript words, a clicked pin, or a picked
// code line, clamped strictly inside its owning pane's bounds. On desktop, when the anchor scrolls out of view, it
// docks neatly inside the bottom of that pane (directly above the composer) with a jump-to-source action; on
// narrow/touch viewports (~390px or coarse pointer) it docks above the visual viewport / soft keyboard. Enter or ✓
// saves (empty note allowed), Esc cancels, and editing an existing pin offers an in-place delete button.
import { useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore, type RefObject, type SyntheticEvent } from "react";
import { createPortal } from "react-dom";
import { base64File } from "../../lib/attachments";
import { MAX_COMMENT_CHARS } from "../../lib/comments";
import type { CommentImage } from "../../lib/drafts";
import { useComposition } from "../../lib/ime";
import { enterSends, hasFinePointer, NO_HOVER, PHONE, useMedia } from "../../lib/viewport";
import { Button, copyText, cx, EASE, IconButton } from "../../ui/atoms";
import { AttachmentTray } from "../../ui/AttachmentTray";
import { Icon } from "../../ui/icons";
import { NumberDot } from "./CommentNumber";
import { t } from "../../i18n";

export interface CommentBarAnchor {
  /** Preferred left/right x coordinate in viewport pixels. */
  x: number;
  /** Top of the anchored selection/pin/line in viewport pixels. */
  top: number;
  /** Bottom of the anchored selection/pin/line in viewport pixels. */
  bottom: number;
}

export interface CommentBarBounds {
  /** Left edge of the owning pane in viewport pixels. */
  left: number;
  /** Top edge of the owning pane in viewport pixels. */
  top: number;
  /** Right edge of the owning pane in viewport pixels. */
  right: number;
  /** Bottom edge of the owning pane in viewport pixels. */
  bottom: number;
}

export interface CommentBarProps {
  /** Viewport anchor for desktop floating placement; null/omitted docks cleanly inside the owning pane (or mobile viewport). */
  anchor?: CommentBarAnchor | null;
  /** Owning pane viewport bounds (e.g. chat scroller or file viewer rect); clamps floating bars and scopes desktop docking. */
  bounds?: CommentBarBounds | null;
  /** Comment number badge (shown when editing a pin, or on narrow/pane dock to keep context clear). */
  number?: number;
  /** Short context preview (selected words or `file:line` location). Shown on dock and for code lines. */
  context?: string;
  /** Always show the context label even on desktop (e.g. code line `src/app.ts:12-14`). */
  showContextOnDesktop?: boolean;
  /** Initial note value (empty for new comment, existing note when editing a pin). */
  initialValue?: string;
  /** Auto-focus the input on mount (true for pin edit, code lines, or after C shortcut). */
  autoFocus?: boolean;
  /** Optional ref to the underlying text field so callers (e.g. C shortcut) can focus it. */
  inputRef?: RefObject<HTMLTextAreaElement | null>;
  /** Called when the user focuses the input (e.g. so selectionchange does not dismiss a new selection bar). */
  onInputFocus?: () => void;
  /** Called when focus leaves the comment bar completely. */
  onInputBlur?: () => void;
  /** Called when the user clicks the "Back to quote" action to scroll the source anchor back into view. */
  onJumpToSource?: () => void;
  /** Called on every edit so callers can flush dirty notes before switching pins or toggling popovers. */
  onDraftChange?: (body: string) => void;
  /** Called on Enter or ✓ click with the trimmed note (empty string allowed). */
  onSave: (body: string) => void;
  /** Called on Esc or explicit cancel button (reverts live-persisted edits when applicable). */
  onCancel: () => void;
  /** Called on outside pointerdown when clean/unchanged; defaults to onCancel. Live-persisted editors pass close-without-revert. */
  onDismiss?: () => void;
  /** Called when another CommentBar takes active ownership; closes cleanly without reverting live-persisted edits. */
  onYield?: () => void;
  /** When editing an existing comment, shows an in-place delete button. */
  onDelete?: () => void;
  /** Images belong to selection comments, including when they are reopened from a pin or the chip. */
  images?: readonly CommentImage[];
  onAddImages?: (files: File[], signal: AbortSignal) => Promise<void>;
  onRemoveImage?: (id: string) => void;
  /** Accessible label for the input field. */
  ariaLabel?: string;
  /** Elements matching this predicate do not trigger outside-click dismissal (e.g. code line gutters for shift-click range extension). */
  ignoreOutside?: (target: Element) => boolean;
  /** Intercept window-level Escape even if focus is outside the bar (true for explicit modals like pin edit / line box; false for unfocused text selection). */
  captureEscape?: boolean;
  /** Optional single-key shortcut badge (e.g. "C") shown while the bar is dormant/unfocused so users know how to focus it. */
  shortcutHint?: string;
  /** Exact text to copy from a text selection. Omitted for line picks and existing comments. */
  selectionText?: string;
  /** An available translation of this selection. Defer the request until invoked and abandon it if the preview closes. */
  onTranslateSelection?: (active: () => boolean) => Promise<string | undefined>;
  /** Optional portal target; defaults to `document.body`. */
  portal?: Element | null;
}

const BAR_MAX_W = 340;
const SELECTION_BAR_MAX_W = 392;
const DOCK_MAX_W = 680;
const FALLBACK_DOCK_MAX_W = 520;
const EDGE = 8;
const GAP = 8;
const selectionButtonClass = "[@media(pointer:coarse)]:size-11!";

type ActiveBar = { id: symbol; yieldControl: () => void };
let activeBar: ActiveBar | null = null;

type Translation = { kind: "loading" } | { kind: "ready"; text: string } | { kind: "failed" };

// Pointer actions in the popover leave the browser's selection on the source words. Keyboard focus still works.
function keepSelection(event: SyntheticEvent) {
  event.preventDefault();
}

function subscribeResize(onStoreChange: () => void) {
  if (typeof window === "undefined") return () => {};
  window.addEventListener("resize", onStoreChange);
  return () => window.removeEventListener("resize", onStoreChange);
}

function getViewportWidth() {
  return typeof window === "undefined" ? 1024 : window.innerWidth;
}

function getViewportHeight() {
  return typeof window === "undefined" ? 800 : window.innerHeight;
}

function effectiveBounds(vw: number, vh: number, bounds?: CommentBarBounds | null): CommentBarBounds | null {
  if (!bounds) return null;
  const left = Math.max(0, Math.min(vw, bounds.left));
  const right = Math.max(left, Math.min(vw, bounds.right));
  const top = Math.max(0, Math.min(vh, bounds.top));
  const bottom = Math.max(top, Math.min(vh, bounds.bottom));
  if (right - left < 1 || bottom - top < 1) return null;
  return { left, top, right, bottom };
}

/** Computes clamped viewport coordinates for the floating bar inside the owning pane bounds, flipping above when near the bottom. */
export function placeCommentBar(
  anchor: CommentBarAnchor,
  width: number,
  height: number,
  vw: number,
  vh: number,
  bounds?: CommentBarBounds | null,
): { left: number; top: number } {
  const box = effectiveBounds(vw, vh, bounds) ?? { left: 0, top: 0, right: vw, bottom: vh };
  const boxWidth = box.right - box.left;
  const w = Math.min(width, Math.max(160, boxWidth - EDGE * 2));
  const minLeft = box.left + EDGE;
  const maxLeft = Math.max(minLeft, box.right - w - EDGE);
  const left = Math.min(Math.max(anchor.x - w / 2, minLeft), maxLeft);
  const minTop = box.top + EDGE;
  const maxTop = Math.max(minTop, box.bottom - height - EDGE);
  const below = anchor.bottom + GAP;
  const above = anchor.top - height - GAP;
  const top =
    below >= minTop && below <= maxTop
      ? below
      : above >= minTop && above <= maxTop
        ? above
        : Math.min(Math.max(below, minTop), maxTop);
  return { left: Math.round(left), top: Math.round(top) };
}

/** Computes pane-scoped fixed coordinates for desktop docking when the anchor has scrolled out of view. */
export function placePaneDockedBar(
  vw: number,
  vh: number,
  bounds?: CommentBarBounds | null,
): { left: number; width: number; bottom: number; maxHeight: number } {
  const box = effectiveBounds(vw, vh, bounds);
  if (!box) {
    const width = Math.round(Math.min(FALLBACK_DOCK_MAX_W, Math.max(160, vw - EDGE * 2)));
    const left = Math.round(Math.max(EDGE, (vw - width) / 2));
    const maxHeight = Math.round(Math.max(96, Math.min(260, vh - EDGE * 2)));
    return { left, width, bottom: EDGE, maxHeight };
  }
  const boxWidth = box.right - box.left;
  const boxHeight = box.bottom - box.top;
  const pad = boxWidth >= 480 ? 16 : 12;
  const paddedWidth = Math.max(0, boxWidth - pad * 2);
  const edgeWidth = Math.max(0, boxWidth - EDGE * 2);
  const width = Math.round(Math.min(DOCK_MAX_W, paddedWidth >= 160 ? paddedWidth : edgeWidth > 0 ? edgeWidth : boxWidth));
  const left = Math.round(box.left + Math.max(0, (boxWidth - width) / 2));
  const bottom = Math.round(Math.max(EDGE, vh - box.bottom + EDGE));
  const maxHeight = Math.round(Math.max(96, Math.min(260, boxHeight - EDGE * 2)));
  return { left, width, bottom, maxHeight };
}

export function CommentBar({
  anchor,
  bounds,
  number,
  context,
  showContextOnDesktop = false,
  initialValue = "",
  autoFocus = false,
  inputRef,
  onInputFocus,
  onInputBlur,
  onJumpToSource,
  onDraftChange,
  onSave,
  onCancel,
  onDismiss,
  onYield,
  onDelete,
  images,
  onAddImages,
  onRemoveImage,
  ariaLabel,
  ignoreOutside,
  captureEscape = false,
  shortcutHint,
  selectionText,
  onTranslateSelection,
  portal,
}: CommentBarProps) {
  const [body, setBody] = useState(initialValue);
  const bodyRef = useRef(body);
  bodyRef.current = body;
  const initialRef = useRef(initialValue);
  initialRef.current = initialValue;
  const onSaveRef = useRef(onSave);
  onSaveRef.current = onSave;
  const onCancelRef = useRef(onCancel);
  onCancelRef.current = onCancel;
  const onDismissRef = useRef(onDismiss);
  onDismissRef.current = onDismiss;
  const onYieldRef = useRef(onYield);
  onYieldRef.current = onYield;
  const ime = useComposition();
  const fileInput = useRef<HTMLInputElement>(null);
  const reads = useRef<AbortController | null>(null);
  const [preparing, setPreparing] = useState(0);
  const [previews, setPreviews] = useState<{ id: string; name: string; url: string }[]>([]);
  const previewUrls = useRef(new Map<CommentImage, string>());
  useLayoutEffect(() => {
    const urls = previewUrls.current;
    return () => {
      urls.forEach((url) => URL.revokeObjectURL(url));
      urls.clear();
    };
  }, []);
  useLayoutEffect(() => {
    const urls = previewUrls.current;
    if (!urls.size && !images?.length) return;
    for (const [image, url] of urls) {
      if (images?.includes(image)) continue;
      URL.revokeObjectURL(url);
      urls.delete(image);
    }
    setPreviews((images ?? []).map((image) => {
      const { id, name, mime, data } = image;
      const url = urls.get(image) ?? URL.createObjectURL(base64File(name, mime, data));
      urls.set(image, url);
      return { id, name, url };
    }));
  }, [images]);
  const addImages = async (files: File[]) => {
    if (!onAddImages || !files.length) return;
    const { signal } = reads.current ??= new AbortController();
    setPreparing((n) => n + 1);
    try {
      await onAddImages(files, signal);
    } finally {
      if (!signal.aborted) setPreparing((n) => n - 1);
    }
  };
  const cancel = useCallback(() => {
    reads.current?.abort();
    onCancelRef.current();
  }, []);
  const [focused, setFocused] = useState(autoFocus);
  const [translation, setTranslation] = useState<Translation>();
  const translationRequest = useRef<symbol | undefined>(undefined);
  const translateButton = useRef<HTMLButtonElement>(null);
  const closeTranslation = useCallback(() => {
    translationRequest.current = undefined;
    setTranslation(undefined);
  }, []);
  useLayoutEffect(() => {
    closeTranslation();
    return () => { translationRequest.current = undefined; };
  }, [selectionText, onTranslateSelection, closeTranslation]);

  const showSelectionActions = !focused && body === "" && Boolean(selectionText?.trim());
  const preview = showSelectionActions ? translation : undefined;
  const startTranslation = async () => {
    if (!onTranslateSelection) return;
    const request = Symbol();
    translationRequest.current = request;
    const isCurrent = () => translationRequest.current === request;
    setTranslation({ kind: "loading" });
    try {
      const text = await onTranslateSelection(isCurrent);
      if (isCurrent()) setTranslation(text ? { kind: "ready", text } : undefined);
    } catch {
      if (isCurrent()) setTranslation({ kind: "failed" });
    }
  };
  const active = focused || captureEscape;
  // Keep a mounted dirty bar registered across blur until it is saved, cancelled, or yielded to another bar.
  const ownsBar = active || body !== initialValue || preparing > 0;
  const barRef = useRef<HTMLDivElement>(null);
  const localInput = useRef<HTMLTextAreaElement>(null);
  const field = inputRef ?? localInput;
  const isPhone = useMedia(PHONE);
  const isTouch = useMedia(NO_HOVER);
  const viewportWidth = useSyncExternalStore(subscribeResize, getViewportWidth, () => 1024);
  const viewportHeight = useSyncExternalStore(subscribeResize, getViewportHeight, () => 800);
  const narrow = isPhone || isTouch || viewportWidth <= 639;
  const mobileDocked = narrow;
  const paneDocked = !narrow && !anchor;
  const docked = mobileDocked || paneDocked;
  const visibleShortcut = focused || docked ? undefined : shortcutHint;
  // Reserve room for the selection actions without changing the width when the user starts typing.
  const floatingWidth = selectionText ? SELECTION_BAR_MAX_W : BAR_MAX_W;
  const clampBox = effectiveBounds(viewportWidth, viewportHeight, bounds);
  const floatingMaxW = clampBox ? Math.round(Math.max(160, clampBox.right - clampBox.left - EDGE * 2)) : undefined;
  const floatingMaxH = Math.max(0, (clampBox ? clampBox.bottom - clampBox.top : viewportHeight) - EDGE * 2);
  const paneDock = paneDocked ? placePaneDockedBar(viewportWidth, viewportHeight, bounds) : null;

  const [pos, setPos] = useState<{ left: number; top: number }>(() =>
    anchor ? placeCommentBar(anchor, floatingWidth, 44, viewportWidth, viewportHeight, bounds) : { left: EDGE, top: EDGE },
  );

  useEffect(() => {
    setBody(initialValue);
  }, [initialValue]);

  useLayoutEffect(() => {
    if (!ownsBar) return;
    const id = Symbol();
    const prev = activeBar;
    const mine: ActiveBar = {
      id,
      yieldControl: () => {
        if (onYieldRef.current) onYieldRef.current();
        else if (bodyRef.current !== initialRef.current) onSaveRef.current(bodyRef.current.trim());
        else onCancelRef.current();
      },
    };
    activeBar = mine;
    if (prev && prev.id !== id) prev.yieldControl();
    return () => {
      if (activeBar?.id === id) activeBar = null;
    };
  }, [ownsBar]);

  useLayoutEffect(() => {
    if (!autoFocus) return;
    const el = field.current;
    if (!el) return;
    el.focus({ preventScroll: true });
    el.setSelectionRange(el.value.length, el.value.length);
  }, [autoFocus, field]);

  useLayoutEffect(() => {
    const el = field.current;
    if (!el) return;
    el.style.height = "auto";
    if (el.scrollHeight > 0) el.style.height = `${Math.min(el.scrollHeight, 96)}px`;
  }, [body, field]);

  const boundsLeft = bounds?.left;
  const boundsTop = bounds?.top;
  const boundsRight = bounds?.right;
  const boundsBottom = bounds?.bottom;

  useLayoutEffect(() => {
    if (docked || !anchor || !barRef.current || typeof window === "undefined") return;
    // Use unscaled layout dimensions so CSS pop-in scale transforms do not under-measure width/height.
    const rawW = barRef.current.offsetWidth || floatingWidth;
    const w = floatingMaxW ? Math.min(rawW, floatingMaxW) : rawW;
    const h = barRef.current.offsetHeight || 44;
    const nextBounds =
      boundsLeft !== undefined && boundsTop !== undefined && boundsRight !== undefined && boundsBottom !== undefined
        ? { left: boundsLeft, top: boundsTop, right: boundsRight, bottom: boundsBottom }
        : null;
    setPos(placeCommentBar(anchor, w, h, viewportWidth, viewportHeight, nextBounds));
  }, [anchor, docked, floatingWidth, floatingMaxW, boundsLeft, boundsTop, boundsRight, boundsBottom, showContextOnDesktop, context, viewportWidth, viewportHeight, body, preparing, previews.length, preview]);

  // Dismiss on outside click only when the note is unchanged from initialValue (raw comparison so whitespace edits are kept).
  useEffect(() => {
    const onPointerDown = (e: PointerEvent) => {
      if (!(e.target instanceof Node)) return;
      if (barRef.current?.contains(e.target)) return;
      if (e.target instanceof Element && ignoreOutside?.(e.target)) return;
      if (bodyRef.current !== initialRef.current || preparing > 0) return;
      (onDismissRef.current ?? onCancelRef.current)();
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || ime.busy(e)) return;
      const inside = Boolean(barRef.current && document.activeElement && barRef.current.contains(document.activeElement));
      if (!inside && !captureEscape) return;
      e.preventDefault();
      e.stopPropagation();
      cancel();
    };
    document.addEventListener("pointerdown", onPointerDown, true);
    window.addEventListener("keydown", onKeyDown, true);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown, true);
      window.removeEventListener("keydown", onKeyDown, true);
    };
  }, [cancel, ignoreOutside, captureEscape, ime, preparing]);

  const submit = () => onSave(body.trim());
  const cleanContext = context ? context.replace(/\s+/g, " ").trim() : "";
  const showContext = (Boolean(cleanContext) && (docked || showContextOnDesktop)) || Boolean(onJumpToSource);

  const node = (
    <div
      ref={barRef}
      role={focused || captureEscape ? "dialog" : undefined}
      aria-label={ariaLabel ?? t("chat-comments.placeholder")}
      data-comment-bar
      data-dialog-footer={docked || undefined}
      data-focused={focused ? "true" : "false"}
      data-docked={docked ? "true" : undefined}
      data-dock-mode={mobileDocked ? "mobile" : paneDocked ? "pane" : undefined}
      onPointerDown={(e) => e.stopPropagation()}
      onClick={(e) => {
        if (e.target instanceof Element && e.target.closest("button, textarea, input, [data-comment-translation]")) return;
        field.current?.focus({ preventScroll: true });
      }}
      className={cx(
        "fixed z-40 flex flex-col gap-1 rounded-[12px] border p-1.5 text-ink transition-[border-color,box-shadow,background-color] duration-150",
        focused
          ? "border-accent bg-surface shadow-[0_0_0_1.5px_var(--accent),var(--shadow-overlay)]"
          : paneDocked
            ? "border-line bg-surface/95 shadow-overlay backdrop-blur-sm hover:border-line-strong"
            : "border-line bg-surface/95 shadow-raised hover:border-line-strong",
        mobileDocked && "inset-x-2 max-w-[calc(100vw-16px)]",
        (paneDocked || preview) && "overflow-y-auto",
      )}
      style={
        mobileDocked
          ? {
              // Ride above the visual viewport bottom (soft keyboard on iOS/Android) with safe-area padding.
              bottom: "calc(100dvh - var(--kb-top, 0px) - var(--kb-h, 100dvh) + env(safe-area-inset-bottom, 0px) + 8px)",
              maxHeight: preview ? "calc(var(--kb-h, 100dvh) - env(safe-area-inset-bottom, 0px) - 16px)" : undefined,
              animation: `pop-in 140ms ${EASE} both`,
            }
          : paneDock
            ? {
                left: paneDock.left,
                width: paneDock.width,
                bottom: paneDock.bottom,
                maxHeight: preview ? Math.min(paneDock.maxHeight, floatingMaxH) : paneDock.maxHeight,
                animation: `pop-in 140ms ${EASE} both`,
              }
            : {
                left: pos.left,
                top: pos.top,
                width: `min(${floatingWidth}px, calc(100vw - ${EDGE * 2}px))`,
                maxWidth: floatingMaxW,
                maxHeight: preview ? floatingMaxH : undefined,
                animation: `pop-in 140ms ${EASE} both`,
              }
      }
    >
      {showContext && (
        <div className="flex min-w-0 items-center gap-1.5 px-1 text-submeta text-ink-3" data-comment-bar-context>
          {number !== undefined && <NumberDot n={number} />}
          <span className={cx("min-w-0 flex-1 truncate", showContextOnDesktop && !docked && "font-mono")} title={cleanContext || undefined}>
            {cleanContext}
          </span>
          {onJumpToSource && (
            <button
              type="button"
              data-comment-jump
              aria-label={t("chat-comments.jump_to_source")}
              title={t("chat-comments.jump_to_source")}
              onPointerDown={(e) => e.preventDefault()}
              onMouseDown={(e) => e.preventDefault()}
              onClick={onJumpToSource}
              className="inline-flex h-5 shrink-0 cursor-pointer items-center gap-1 rounded-full px-1.5 text-submeta font-medium whitespace-nowrap text-accent-ink transition-colors hover:bg-hover-2"
            >
              <Icon name="cornerUpLeft" size={11} stroke={2.2} className="shrink-0" />
              <span>{t("chat-comments.jump_to_source")}</span>
            </button>
          )}
          {docked && (
            <button
              type="button"
              aria-label={t("chat-comments.cancel")}
              title={t("chat-comments.cancel")}
              onPointerDown={(e) => e.preventDefault()}
              onMouseDown={(e) => e.preventDefault()}
              onClick={cancel}
              className="flex size-5 shrink-0 items-center justify-center rounded-full text-ink-3 transition-colors hover:bg-hover-2 hover:text-ink"
            >
              <Icon name="x" size={11} stroke={2.4} />
            </button>
          )}
        </div>
      )}
      <div className="flex min-w-0 shrink-0 items-center gap-1.5">
        {!showContext && number !== undefined && <NumberDot n={number} className="ml-1" />}
        <div className={cx("flex min-w-0 flex-1 items-center gap-1", visibleShortcut && "border-r border-line pr-2")}>
          <textarea
            ref={field}
            rows={1}
            value={body}
            maxLength={MAX_COMMENT_CHARS}
            aria-label={ariaLabel ?? t("chat-comments.placeholder")}
            aria-keyshortcuts={visibleShortcut}
            placeholder={t("chat-comments.placeholder")}
            {...ime.handlers}
            onFocus={() => {
              setFocused(true);
              closeTranslation();
              onInputFocus?.();
            }}
            onBlur={(e) => {
              ime.onBlur();
              setFocused(false);
              if (!barRef.current?.contains(e.relatedTarget)) onInputBlur?.();
            }}
            onChange={(e) => {
              setBody(e.target.value);
              onDraftChange?.(e.target.value);
            }}
            onPaste={onAddImages && ((e) => {
              const files = Array.from(e.clipboardData.files ?? []).filter((file) => file.type.startsWith("image/"));
              if (!files.length) {
                for (const item of Array.from(e.clipboardData.items ?? [])) {
                  if (item.kind !== "file") continue;
                  const file = item.getAsFile();
                  if (file?.type.startsWith("image/")) files.push(file);
                }
              }
              if (!files.length) return;
              e.preventDefault();
              void addImages(files);
            })}
            onKeyDown={(e) => {
              if (ime.busy(e.nativeEvent)) return;
              if (enterSends(e, hasFinePointer())) {
                e.preventDefault();
                submit();
              } else if (e.key === "Escape") {
                e.preventDefault();
                e.stopPropagation();
                cancel();
              }
            }}
            className="max-h-24 min-h-7 min-w-0 flex-1 resize-none overflow-y-auto bg-transparent px-1.5 py-[5px] text-meta leading-[1.4] text-ink outline-none placeholder:text-ink-3"
          />
          {visibleShortcut && (
            <kbd
              data-comment-shortcut
              aria-hidden="true"
              title={t("chat-comments.focus_shortcut", { key: visibleShortcut })}
              className="shrink-0 rounded-[5px] border border-line-strong bg-inset px-1.5 py-0.5 font-sans text-submeta leading-none font-medium text-ink-3"
            >
              {visibleShortcut}
            </kbd>
          )}
        </div>
        {showSelectionActions && selectionText && (
          <div className="flex shrink-0 items-center gap-1" onPointerDown={keepSelection} onMouseDown={keepSelection}>
            <IconButton icon="copy" label={t("chat-comments.copy_selection")} className={selectionButtonClass} onClick={() => void copyText(selectionText)} />
            {onTranslateSelection && (
              <IconButton
                icon="translate"
                label={t("chat-comments.translate_selection")}
                pressed={Boolean(preview)}
                buttonRef={translateButton}
                className={selectionButtonClass}
                onClick={() => preview ? closeTranslation() : void startTranslation()}
              />
            )}
          </div>
        )}
        {onAddImages && (
          <>
            <IconButton icon="image" label={t("chat-comments.add_images")} className="shrink-0" onClick={() => fileInput.current?.click()} />
            <input ref={fileInput} type="file" accept="image/*" multiple hidden onChange={(e) => {
              void addImages(Array.from(e.currentTarget.files ?? []));
              e.currentTarget.value = "";
            }} />
          </>
        )}
        {onDelete && (
          <button
            type="button"
            data-comment-delete
            aria-label={t("chat-comments.remove")}
            title={t("chat-comments.remove")}
            onPointerDown={(e) => e.preventDefault()}
            onMouseDown={(e) => e.preventDefault()}
            onClick={() => {
              reads.current?.abort();
              onDelete();
            }}
            className="flex size-7 shrink-0 items-center justify-center rounded-[8px] text-ink-3 transition-colors hover:bg-hover-2 hover:text-red"
          >
            <Icon name="trash" size={13} />
          </button>
        )}
        <button
          type="button"
          data-comment-save
          aria-label={t("chat-comments.save")}
          title={t("chat-comments.save")}
          onPointerDown={(e) => e.preventDefault()}
          onMouseDown={(e) => e.preventDefault()}
          onClick={submit}
          className="flex size-7 shrink-0 items-center justify-center rounded-[8px] bg-accent-ink text-surface transition-[filter,transform] duration-150 hover:brightness-105 active:scale-[0.95]"
        >
          <Icon name="check" size={14} stroke={2.4} />
        </button>
      </div>
      {preview && (
        <section aria-label={t("chat-comments.translation")} data-comment-translation className="flex min-h-16 flex-col rounded-control border border-line bg-inset">
          <div className="flex shrink-0 items-center justify-between gap-1 border-b border-line px-2">
            <span className="text-submeta font-semibold text-ink-2">{t("chat-comments.translation")}</span>
            <div className="flex items-center gap-1" onPointerDown={keepSelection} onMouseDown={keepSelection}>
              {preview.kind === "ready" && (
                <IconButton icon="copy" label={t("chat-comments.copy_translation")} className={selectionButtonClass} onClick={() => void copyText(preview.text)} />
              )}
              <IconButton icon="x" label={t("common.close")} className={selectionButtonClass} onClick={(event) => {
                if (event.detail === 0) translateButton.current?.focus({ preventScroll: true });
                closeTranslation();
              }} />
            </div>
          </div>
          <div className="min-h-0 max-h-40 overflow-y-auto overscroll-contain px-2 py-1.5 text-meta">
            {preview.kind === "loading" && <p role="status" className="text-ink-3" onMouseDown={keepSelection}>{t("chat-messageactions.translating")}</p>}
            {preview.kind === "ready" && <p className="whitespace-pre-wrap wrap-anywhere" onMouseDown={keepSelection}>{preview.text}</p>}
            {preview.kind === "failed" && (
              <div className="flex flex-wrap items-center justify-between gap-1" onPointerDown={keepSelection} onMouseDown={keepSelection}>
                <p role="alert" className="text-red">{t("chat-messageactions.translation_failed")}</p>
                <Button tone="quiet" size="sm" onClick={() => { void startTranslation(); }}>{t("chat-chatview.retry")}</Button>
              </div>
            )}
          </div>
        </section>
      )}
      {preparing > 0 && <span role="status" className="px-1 text-submeta text-ink-3">{t("chat-comments.preparing_images")}</span>}
      <AttachmentTray attachments={previews} onRemove={onRemoveImage} />
    </div>
  );

  const target = portal ?? (typeof document !== "undefined" ? document.body : null);
  return target ? createPortal(node, target) : node;
}
