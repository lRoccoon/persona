// Pending and sent comments share the same compact preview. Their details open on demand.
import { useCallback, useEffect, useRef, useState, type MouseEventHandler, type ReactNode } from "react";
import { jumpToComment, readElementBounds, sameBounds } from "../../lib/comment-marks";
import { diffLabel, rangeLabel, type CodeSpot, type ElementSpot } from "../../lib/comments";
import { openSpot } from "../../lib/open-comment-spot";
import { openPanel, type Panel } from "../../lib/panel";
import { getSession } from "../../lib/store";
import { uuid } from "../../lib/format";
import { addressOf } from "../../lib/preview";
import { cancelNote, setCommentImages, setNote, type CommentImage, type CommentImagePicker, type DraftQuote } from "../../lib/drafts";
import { cx, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { useHoverPopover } from "../../ui/useHoverPopover";
import type { Item } from "../../lib/types";
import type { CommentBarAnchor, CommentBarBounds } from "./CommentBar";
import { CommentBarOverlay, preloadCommentBar } from "./CommentBarOverlay";
import { NumberDot } from "./CommentNumber";
import { lazyOverlay } from "../LazyOverlay";
import { t } from "../../i18n";

/** `staged`, `unstaged`, `commit 1a2b3c4d`, worded for the reader. */
export function diffName(d: NonNullable<CodeSpot["diff"]>): string {
  if (d.kind === "review") {
    if (d.scope === "uncommitted") return t("chat-comments.review_uncommitted");
    return t(d.scope === "branch" ? "chat-comments.review_branch" : d.scope === "turn" ? "chat-comments.review_turn" : "chat-comments.review_since", { sha: d.base });
  }
  return d.kind === "commit" ? t("chat-comments.commit", { sha: diffLabel(d).slice(7) }) : t(d.kind === "staged" ? "chat-comments.staged" : "chat-comments.unstaged");
}

/** `src/app.ts:12-14 · staged`, worded for the reader. */
export function spotWhere(s: CodeSpot): string {
  return [`${s.file}:${rangeLabel(s.from, s.to)}`, s.old ? t("chat-comments.side_old") : "", s.diff ? diffName(s.diff) : ""].filter(Boolean).join(" · ");
}

/** `button.save · /settings`: an element comment's element and the page it is on. */
export function elementWhere(e: ElementSpot): string {
  return [e.selector, e.port ? addressOf(e.url, e.port) : e.url].join(" · ");
}

/** Where a comment points in a reply, a file, or a preview. */
export function whereOf(c: NonNullable<DraftQuote["comment"]>): string {
  if (c.image) return t("chat-comments.image_target", { src: c.image.src });
  if (c.file) return c.file.location;
  return c.element ? elementWhere(c.element) : c.spot ? spotWhere(c.spot) : "";
}

/** Lines of code (or of an element's HTML) a comment carries beyond the ones sent. */
function omittedOf(c: NonNullable<DraftQuote["comment"]>): number {
  return c.element?.omitted ?? c.spot?.omitted ?? 0;
}

/** Recover the viewer target from a sent comment in its Agent session. Drafts already carry the original target. */
export function fileCommentPanel(file: NonNullable<DraftQuote["comment"]>["file"], mid?: string, sid?: string): Extract<Panel, { kind: "file" }> | undefined {
  if (!file) return;
  if (file.panel) return file.markdown ? { ...file.panel, markdown: file.markdown } : file.panel;
  if (!mid || !sid) return;
  const cwd = getSession(mid, sid)?.cwd;
  if (file.markdown) {
    if (file.markdown.mid !== mid) return;
    return { kind: "file", mid, sid, cwd, path: file.markdown.path, markdown: file.markdown };
  }
  const range = /^(.+):([1-9]\d*)(?:-([1-9]\d*))?$/.exec(file.location);
  if (range) {
    const line = Number(range[2]);
    const to = Number(range[3] ?? range[2]);
    if (Number.isSafeInteger(line) && Number.isSafeInteger(to) && to >= line) {
      return { kind: "file", mid, sid, cwd, path: range[1], line, to };
    }
  }
  return { kind: "file", mid, sid, cwd, path: file.location };
}

export interface CommentPreviewTarget {
  mid: string;
  sid: string;
  cwd: string;
  port: number;
  path: string;
  element: ElementSpot;
}

export interface CommentNavigationHandlers {
  /** Machine and session context for resolving sent file comments when no panel target is stored. */
  mid?: string;
  sid?: string;
  /** Opens a file viewer panel for a file comment instead of the default side-panel singleton. */
  openFile?: (target: Extract<Panel, { kind: "file" }>) => boolean | void;
  /** Opens a preview panel for an element comment instead of the default side-panel singleton. */
  openPreview?: (target: CommentPreviewTarget) => boolean | void;
  /** Opens a code or diff spot instead of the default `openSpot` singleton. */
  openSpot?: (spot: CodeSpot) => boolean;
  /** Scrolls to a text comment in the transcript instead of the default `jumpToComment` singleton. */
  jumpToText?: (id: string) => boolean;
  /** Reports a jump-unavailable notice instead of the default `toast` singleton. */
  onNotice?: (message: string) => void;
}

/** Goes back to where the comment was made: the words in the transcript, or the file / diff at its lines. */
export function goToComment(q: DraftQuote, handlers?: CommentNavigationHandlers): boolean {
  const c = q.comment;
  if (!c) return false;
  const notice = handlers?.onNotice ?? toast;
  if (c.image) {
    const { item, src } = c.image;
    const key = `${handlers?.mid}/${handlers?.sid}`;
    const chat = [...document.querySelectorAll<HTMLElement>("[data-chat-draft-key]")].find((el) => el.dataset.chatDraftKey === key);
    const reply = [...chat?.querySelectorAll<HTMLElement>("[data-items]") ?? []].find((el) => el.dataset.items?.split(/\s+/).includes(item));
    if (!reply) {
      notice(t("chat-comments.jump_reply_gone"));
      return false;
    }
    // A gallery only draws its first six tiles. The reply remains the entry point for the rest.
    const tile = [...reply.querySelectorAll<HTMLButtonElement>("button[data-reply-picture-src]")].find((el) => el.dataset.replyPictureSrc === src);
    (tile ?? reply).scrollIntoView({ block: "center" });
    tile?.focus({ preventScroll: true });
    return true;
  }
  const file = fileCommentPanel(c.file, handlers?.mid, handlers?.sid);
  if (file) {
    // Jump again even if the same file is open and the viewer has switched modes or scrolled away.
    const target = { ...file, navigationId: uuid() };
    if (handlers?.openFile) {
      const ok = handlers.openFile(target) !== false;
      if (!ok) notice(t("chat-comments.jump_code_gone"));
      return ok;
    }
    openPanel(target);
    return true;
  }
  if (c.element) {
    const e = c.element;
    // the preview of that session, at the page the element was on
    if (!e.mid || !e.sid || !e.cwd || !e.port) {
      notice(t("chat-comments.jump_code_gone"));
      return false;
    }
    const rawPath = addressOf(e.url, e.port);
    const path = rawPath.startsWith("/") ? rawPath : "/";
    if (handlers?.openPreview) {
      const ok = handlers.openPreview({ mid: e.mid, sid: e.sid, cwd: e.cwd, port: e.port, path, element: e }) !== false;
      if (!ok) notice(t("chat-comments.jump_code_gone"));
      return ok;
    }
    openPanel({ kind: "preview", mid: e.mid, sid: e.sid, cwd: e.cwd, port: e.port, path });
    return true;
  }
  if (c.spot) {
    const ok = handlers?.openSpot ? handlers.openSpot(c.spot) : openSpot(c.spot);
    if (!ok) notice(t("chat-comments.jump_code_gone"));
    return ok;
  }
  if (q.id && (handlers?.jumpToText ?? jumpToComment)(q.id)) return true;
  notice(t("chat-chatview.search_not_found"));
  return false;
}

const CommentsPopover = lazyOverlay(() => import("./CommentsPopover").then((m) => m.CommentsPopover));
export const preloadCommentsPopover = CommentsPopover.preload;

const INLINE_COMMENTS = 3;
const COMMENT_ACTION = "flex size-6 shrink-0 items-center justify-center rounded-control text-ink-3 hover:bg-hover-2 hover:text-ink pointer-coarse:min-h-11 pointer-coarse:min-w-11";
const COMMENT_LIST_ACTION = "inline-flex h-6 max-w-full items-center gap-1 self-start rounded-control px-1.5 text-submeta font-medium text-accent-ink hover:bg-hover-2 hover:brightness-95 pointer-coarse:min-h-11 dark:hover:brightness-110";

function previewExcerpt(q: DraftQuote): string {
  return whereOf(q.comment!) || q.text.replace(/\s+/g, " ").trim();
}

function CommentPreview({ quote, onJump, children }: { quote: DraftQuote; onJump?: MouseEventHandler<HTMLButtonElement>; children: ReactNode }) {
  const excerpt = previewExcerpt(quote);
  const note = quote.comment!.body.trim();
  const excerptClass = cx("min-w-0 truncate text-accent-ink", note && "max-w-[45%]");
  return (
    <div className="flex min-w-0 items-center gap-1.5 text-tree-row leading-snug" data-comment-preview>
      <Icon name="quote" size={12} className="shrink-0 text-ink-3" />
      {excerpt && (onJump ? (
        <button type="button" data-comment-preview-excerpt onClick={onJump} title={t("chat-comments.jump")}
          className={cx(excerptClass, "rounded-control text-left hover:underline pointer-coarse:min-h-11 pointer-coarse:min-w-11")}>{excerpt}</button>
      ) : (
        <span data-comment-preview-excerpt className={excerptClass}>{excerpt}</span>
      ))}
      {note && <span className="min-w-0 truncate text-ink" data-comment-preview-note>{note}</span>}
      {children}
    </div>
  );
}

/** How many comments the preview leaves for the full list. */
function MoreComments({ count }: { count: number }) {
  return <span className="truncate">{t("chat-comments.more", { count })}</span>;
}

function readChipPaneBounds(chip: HTMLElement | null): CommentBarBounds | null {
  if (!chip) return null;
  const pane = chip.closest("[data-chat-pane]");
  const scroller = pane?.querySelector("[data-chat-scroll]");
  const scrollBounds = readElementBounds(scroller);
  if (scrollBounds) return scrollBounds;
  const paneBounds = readElementBounds(pane);
  if (paneBounds) return paneBounds;
  const dock = chip.closest("[data-chat-dock]");
  const dockBounds = readElementBounds(dock);
  if (dockBounds) {
    const chipRect = chip.getBoundingClientRect();
    const bottom = chipRect.top > 0 ? chipRect.top : dockBounds.bottom;
    return { left: dockBounds.left, top: 0, right: dockBounds.right, bottom };
  }
  return null;
}

/** Pending comments, with inline actions and a full list when a preview is truncated or folded away. */
export function CommentsChip({ draftKey, comments, onRemove, onAddImages }: {
  draftKey?: string; comments: readonly DraftQuote[]; onRemove: (id: string) => void; onAddImages?: CommentImagePicker;
}) {
  const [open, setOpen] = useState(false);
  const [editing, setEditing] = useState<{
    id: string; n: number; context: string; originalBody: string; originalImages?: readonly CommentImage[]; anchor: CommentBarAnchor | null;
  } | null>(null);
  const [paneBounds, setPaneBounds] = useState<CommentBarBounds | null>(null);
  const editedQuote = editing && comments.find((q) => q.id === editing.id);
  const chipRef = useRef<HTMLButtonElement>(null);
  const popRef = useRef<HTMLDivElement>(null);

  const syncPaneBounds = useCallback(() => {
    const next = readChipPaneBounds(chipRef.current);
    setPaneBounds((prev) => (sameBounds(prev, next) ? prev : next));
  }, []);

  useEffect(() => {
    if (editing && !editedQuote) setEditing(null);
  }, [editing, editedQuote]);

  useEffect(() => {
    if (!editing) return;
    syncPaneBounds();
    const chip = chipRef.current;
    const container = chip?.closest("[data-chat-pane]") ?? chip?.closest("[data-chat-dock]") ?? null;
    const scroller = container?.querySelector("[data-chat-scroll]") ?? null;
    const ro = typeof ResizeObserver !== "undefined" ? new ResizeObserver(syncPaneBounds) : null;
    if (ro && container) ro.observe(container);
    if (ro && scroller) ro.observe(scroller);
    window.addEventListener("resize", syncPaneBounds);
    return () => {
      ro?.disconnect();
      window.removeEventListener("resize", syncPaneBounds);
    };
  }, [editing, syncPaneBounds]);

  const dismissCleanup = useRef<(() => void) | null>(null);
  const close = () => {
    dismissCleanup.current?.();
    dismissCleanup.current = null;
    setOpen(false);
  };
  const armDismissal = () => {
    dismissCleanup.current?.();
    const onDown = (e: PointerEvent) => {
      if (!(e.target instanceof Node)) return;
      if (chipRef.current?.contains(e.target) || popRef.current?.contains(e.target)) return;
      close();
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      e.preventDefault();
      e.stopPropagation();
      close();
      chipRef.current?.focus({ preventScroll: true });
    };
    document.addEventListener("pointerdown", onDown, true);
    window.addEventListener("keydown", onKey, true);
    dismissCleanup.current = () => {
      document.removeEventListener("pointerdown", onDown, true);
      window.removeEventListener("keydown", onKey, true);
    };
  };
  useEffect(() => () => dismissCleanup.current?.(), []);

  if (!comments.length) return null;

  const overflow = comments.length - INLINE_COMMENTS;
  const jump = (q: DraftQuote) => {
    const [mid, ...sid] = draftKey?.split("/") ?? [];
    return goToComment(q, draftKey ? { mid, sid: sid.join("/") } : undefined);
  };
  const edit = (q: DraftQuote, n: number, trigger: HTMLElement | null) => {
    const r = trigger?.getBoundingClientRect();
    close();
    syncPaneBounds();
    setEditing({
      id: q.id!,
      n,
      context: previewExcerpt(q),
      originalBody: q.comment!.body,
      originalImages: q.images,
      anchor: r && (r.width > 0 || r.height > 0) ? { x: (r.left + r.right) / 2, top: r.top, bottom: r.bottom } : null,
    });
  };
  const popover = open ? (
    <CommentsPopover
      draftKey={draftKey}
      comments={comments}
      chipRef={chipRef}
      popRef={popRef}
      onClose={close}
      onRemove={onRemove}
      onJump={jump}
      onEdit={(q, n) => edit(q, n, chipRef.current)}
    />
  ) : null;

  return (
    <div className="flex min-w-0 flex-col" data-comment-chip-row>
      {comments.slice(0, INLINE_COMMENTS).map((q, index) => (
        <CommentPreview key={q.id ?? index} quote={q} onJump={() => jump(q)}>
          {draftKey && q.id && (
            <button type="button" aria-label={t("chat-comments.edit")} title={t("chat-comments.edit")}
              data-comment-preview-edit className={COMMENT_ACTION} onClick={(e) => edit(q, index + 1, e.currentTarget)}>
              <Icon name="pencil" size={12} />
            </button>
          )}
          <button type="button" aria-label={t("chat-comments.remove")} title={t("chat-comments.remove")}
            data-comment-preview-remove className={COMMENT_ACTION} onClick={() => onRemove(q.id!)}>
            <Icon name="x" size={12} stroke={2.4} />
          </button>
        </CommentPreview>
      ))}
      <button
        ref={chipRef}
        type="button"
        data-comment-chip
        aria-expanded={open}
        aria-haspopup="dialog"
        onClick={() => {
          if (open) close();
          else {
            if (draftKey) void preloadCommentBar().catch(() => {});
            armDismissal();
            setOpen(true);
          }
          // Edits are live-persisted to the quote store via onDraftChange, so closing the editor keeps any typed note.
          setEditing(null);
        }}
        className={COMMENT_LIST_ACTION}
      >
        {overflow > 0 ? <MoreComments count={overflow} /> : t("chat-comments.list_label")}
        <Icon name="chevron" size={11} className={cx("shrink-0", open && "rotate-180")} />
      </button>
      {popover}
      {editing && editedQuote && draftKey && (
        <CommentBarOverlay
          key={editing.id}
          anchor={editing.anchor}
          bounds={paneBounds}
          number={editing.n}
          context={editing.context}
          showContextOnDesktop
          initialValue={editing.originalBody}
          images={editedQuote.images}
          onAddImages={onAddImages && !editedQuote.comment?.spot && !editedQuote.comment?.element
            ? (files, signal) => onAddImages(editing.id, files, signal) : undefined}
          onRemoveImage={(id) => setCommentImages(draftKey, editing.id, (images) => images.filter((image) => image.id !== id))}
          autoFocus
          captureEscape
          onJumpToSource={
            editedQuote.comment?.anchor || editedQuote.comment?.image || editedQuote.comment?.file || editedQuote.comment?.spot || editedQuote.comment?.element
              ? () => {
                  if (jump(editedQuote) && editedQuote.comment?.image) setEditing(null);
                }
              : undefined
          }
          onDraftChange={(next) => {
            setNote(draftKey, editing.id, next, true);
          }}
          onSave={(body) => {
            setNote(draftKey, editing.id, body, true);
            setEditing(null);
          }}
          onCancel={() => {
            cancelNote(draftKey, editing.id, editing.originalBody, editing.originalImages);
            setEditing(null);
          }}
          onDismiss={() => setEditing(null)}
          onYield={() => setEditing(null)}
          onDelete={() => {
            onRemove(editing.id);
            setEditing(null);
          }}
          ariaLabel={t("chat-comments.note_label", { n: editing.n })}
        />
      )}
    </div>
  );
}

/** One comment of a sent bubble, with a jump scoped to its trigger and any attached images. */
export interface SentComment {
  quote: DraftQuote;
  n: number;
  open?: (origin: HTMLElement) => boolean | void;
  images?: Item[];
}

const SentCommentsPopover = lazyOverlay(() => import("./SentCommentsPopover").then((m) => m.SentCommentsPopover));
const preloadSentCommentsPopover = () => SentCommentsPopover.preload().catch(() => {});

/** Show the first few comments in the bubble, with details per row and a full list for overflow. */
export function SentCommentsChip({ comments, mid, sid }: { comments: readonly SentComment[]; mid?: string; sid?: string }) {
  if (!comments.length) return null;
  const overflow = comments.length - INLINE_COMMENTS;
  return (
    <div className="flex min-w-0 flex-col" data-sent-comment-rows>
      {comments.slice(0, INLINE_COMMENTS).map((comment) => (
        <SentCommentDisclosure key={comment.n} comments={[comment]} preview={comment} mid={mid} sid={sid} />
      ))}
      {overflow > 0 && <SentCommentDisclosure comments={comments} overflow={overflow} mid={mid} sid={sid} />}
    </div>
  );
}

function SentCommentDisclosure({ comments, preview, overflow = 0, mid, sid }: {
  comments: readonly SentComment[]; preview?: SentComment; overflow?: number; mid?: string; sid?: string;
}) {
  const pop = useHoverPopover(preloadSentCommentsPopover);
  const label = preview ? t("chat-comments.details", { n: preview.n }) : undefined;
  const button = (
    <button
      ref={pop.anchorRef}
      type="button"
      data-sent-comment-details={preview?.n}
      data-sent-comments-chip={preview ? undefined : ""}
      aria-label={label}
      title={label}
      aria-expanded={Boolean(pop.open)}
      aria-haspopup="dialog"
      onPointerEnter={pop.enter}
      onPointerLeave={pop.leave}
      onClick={pop.toggle}
      className={preview ? COMMENT_ACTION : COMMENT_LIST_ACTION}
    >
      {preview ? <Icon name="more" size={12} /> : <><MoreComments count={overflow} /><Icon name="chevron" size={11} className={cx("shrink-0", pop.open && "rotate-180")} /></>}
    </button>
  );
  return (
    <>
      {preview ? (
        <CommentPreview quote={preview.quote} onJump={(e) => {
          if (preview.open && preview.open(e.currentTarget) !== false) pop.close();
          else pop.toggle(e);
        }}>
          {button}
        </CommentPreview>
      ) : button}
      {pop.open && (
        <SentCommentsPopover comments={comments} mid={mid} sid={sid} chipRef={pop.anchorRef} popRef={pop.popRef}
          autoFocus={pop.byKeyboard} onClose={pop.close} onPointerEnter={pop.enter} onPointerLeave={pop.leave} />
      )}
    </>
  );
}

export interface CommentBlockProps {
  quote: DraftQuote;
  n: number;
  /** Explicit click handler for jumping back to the commented spot. */
  open?: () => void;
  /** Controlled navigation handlers used when `open` is omitted. */
  navigation?: CommentNavigationHandlers;
  children?: ReactNode;
}

/** A comment in a sent bubble: its number and where, the words or the code, the note. The code one opens its file or
 *  diff when the session's folder is known (`cwd`). */
export function CommentBlock({ quote, n, open, navigation, children }: CommentBlockProps) {
  const c = quote.comment!;
  const where = whereOf(c);
  const onOpen = open ?? (navigation ? () => { goToComment(quote, navigation); } : undefined);
  const head = (
    <>
      <NumberDot n={n} />
      <span className="shrink-0">{t("chat-comments.comment_n", { n })}</span>
    </>
  );
  const headClass = "flex max-w-full min-w-0 items-center gap-1.5 text-[12px] font-medium whitespace-nowrap text-ink-3";
  return (
    <div className="flex min-w-0 gap-2 rounded-[8px] bg-ink/[0.05] py-1.5 pr-2.5 pl-2 whitespace-normal" data-quote data-comment-block={n}>
      <span aria-hidden className="w-[3px] shrink-0 self-stretch rounded-full bg-accent/60" />
      <div className="flex min-w-0 flex-1 flex-col items-start gap-1">
        {onOpen ? (
          <button type="button" onClick={onOpen} title={t("chat-comments.jump")} className={cx(headClass, "rounded-[6px] transition-colors hover:bg-hover-2")}>
            {head}
          </button>
        ) : (
          <span className={headClass}>{head}</span>
        )}
        {where && <span className="max-w-full font-mono text-[11px] text-ink-3 [overflow-wrap:anywhere]">{where}</span>}
        {!c.image && quote.text.trim() && (
          <span data-comment-excerpt className={cx("max-w-full text-tree-row leading-normal whitespace-pre-wrap text-ink-2 [overflow-wrap:anywhere]", (c.spot || c.element) && "font-mono")}>
            {quote.text}
          </span>
        )}
        {omittedOf(c) > 0 && <span className="text-[11px] text-ink-3">{t("chat-comments.omitted", { count: omittedOf(c) })}</span>}
        {c.body && <span className="text-[13px] leading-[1.55] whitespace-pre-wrap text-ink [overflow-wrap:anywhere]">{c.body}</span>}
        {children}
      </div>
    </div>
  );
}
