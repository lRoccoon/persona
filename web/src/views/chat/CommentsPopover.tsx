// The comments chip's click-open popover, loaded on demand (CommentCard.tsx keeps the chip, sent cards and editor).
import { useLayoutEffect, useState, type RefObject } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import type { DraftQuote } from "../../lib/drafts";
import { cx, EASE } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { whereOf } from "./CommentCard";
import { NumberDot } from "./CommentNumber";

const POPOVER_MAX_W = 340;
const EDGE = 8;
const GAP = 6;

export function CommentsPopover({ draftKey, comments, chipRef, popRef, onJump, onEdit, onRemove, onClose }: {
  draftKey?: string;
  comments: readonly DraftQuote[];
  chipRef: RefObject<HTMLButtonElement | null>;
  popRef: RefObject<HTMLDivElement | null>;
  onJump: (quote: DraftQuote) => void;
  onEdit: (quote: DraftQuote, n: number) => void;
  onRemove: (id: string) => void;
  onClose: () => void;
}) {
  const [place, setPlace] = useState<{ left: number; bottom: number; maxHeight: number } | null>(null);

  useLayoutEffect(() => {
    if (!chipRef.current || typeof window === "undefined") return;
    const update = () => {
      const btn = chipRef.current;
      if (!btn) return;
      const r = btn.getBoundingClientRect();
      const w = Math.min(POPOVER_MAX_W, Math.max(180, window.innerWidth - EDGE * 2));
      const left = Math.min(Math.max(r.left, EDGE), Math.max(EDGE, window.innerWidth - w - EDGE));
      const bottom = Math.max(EDGE, window.innerHeight - r.top + GAP);
      const maxHeight = Math.max(120, Math.min(280, r.top - GAP - EDGE));
      setPlace({ left: Math.round(left), bottom: Math.round(bottom), maxHeight: Math.round(maxHeight) });
    };
    update();
    window.addEventListener("resize", update);
    window.addEventListener("scroll", update, true);
    return () => {
      window.removeEventListener("resize", update);
      window.removeEventListener("scroll", update, true);
    };
  }, [chipRef, comments.length]);

  if (typeof document === "undefined") return null;
  return createPortal(
    <div
      ref={popRef}
      role="dialog"
      aria-label={t("chat-comments.list_label")}
      data-comment-popover
      className="fixed z-40 flex w-[min(340px,calc(100vw-16px))] flex-col gap-0.5 overflow-y-auto overscroll-contain rounded-[12px] border border-line-strong bg-surface p-1.5 text-ink shadow-overlay"
      style={{
        left: place?.left ?? EDGE,
        bottom: place?.bottom ?? EDGE,
        maxHeight: place?.maxHeight ?? 280,
        animation: `pop-in 140ms ${EASE} both`,
      }}
    >
      {comments.map((q, idx) => {
        const n = idx + 1;
        const c = q.comment!;
        const where = whereOf(c);
        const note = c.body.trim();
        return (
          <div
            key={q.id ?? idx}
            data-comment-item={n}
            className="flex min-w-0 items-start gap-1.5 rounded-[5px] p-1 transition-colors hover:bg-hover"
          >
            <button
              type="button"
              data-comment-jump={n}
              title={t("chat-comments.jump")}
              onClick={() => {
                onJump(q);
                onClose();
              }}
              className="flex min-w-0 flex-1 items-start gap-2 rounded-[6px] px-1 py-0.5 text-left focus-visible:outline-2 focus-visible:outline-accent"
            >
              <NumberDot n={n} className="mt-0.5" />
              <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                <span className={cx("text-label leading-[1.35] whitespace-pre-wrap text-accent-ink [overflow-wrap:anywhere]", where && "font-mono text-submeta")}>{where || q.text}</span>
                {note && <span className="text-tree-row leading-[1.35] whitespace-pre-wrap text-ink [overflow-wrap:anywhere]">{note}</span>}
              </span>
            </button>
            {draftKey && q.id && (
              <button
                type="button"
                data-comment-edit={n}
                aria-label={t("chat-comments.edit")}
                title={t("chat-comments.edit")}
                onClick={() => onEdit(q, n)}
                className="mt-0.5 flex size-6 shrink-0 items-center justify-center rounded-full text-ink-3 transition-colors hover:bg-hover-2 hover:text-ink"
              >
                <Icon name="pencil" size={12} />
              </button>
            )}
            <button
              type="button"
              data-comment-remove={n}
              aria-label={t("chat-comments.remove")}
              title={t("chat-comments.remove")}
              onClick={() => onRemove(q.id!)}
              className="mt-0.5 flex size-6 shrink-0 items-center justify-center rounded-full text-ink-3 transition-colors hover:bg-hover-2 hover:text-ink"
            >
              <Icon name="x" size={12} stroke={2.4} />
            </button>
          </div>
        );
      })}
    </div>,
    document.body,
  );
}
