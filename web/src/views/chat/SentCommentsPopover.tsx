// A sent bubble's full comments, loaded when a row or the overflow control opens them.
import { useEffect, useLayoutEffect, useState, type RefObject } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import type { Item } from "../../lib/types";
import { EASE, toast } from "../../ui/atoms";
import { placeBeside } from "../../ui/place-beside";
import { CommentBlock, type SentComment } from "./CommentCard";
import { useInlineImageSrc } from "./Steps";

type Place = ReturnType<typeof placeBeside>;

export function SentCommentsPopover({ comments, mid, sid, chipRef, popRef, autoFocus, onClose, onPointerEnter, onPointerLeave }: {
  comments: readonly SentComment[];
  mid?: string;
  sid?: string;
  chipRef: RefObject<HTMLButtonElement | null>;
  popRef: RefObject<HTMLDivElement | null>;
  /** Opened from the keyboard: the first jump (or the card) takes the focus. */
  autoFocus?: boolean;
  onClose: () => void;
  onPointerEnter: (e: React.PointerEvent) => void;
  onPointerLeave: (e: React.PointerEvent) => void;
}) {
  const [place, setPlace] = useState<Place | null>(null);

  useLayoutEffect(() => {
    const update = () => {
      if (chipRef.current) setPlace(placeBeside(chipRef.current.getBoundingClientRect(), 380));
    };
    update();
    window.addEventListener("resize", update);
    window.addEventListener("scroll", update, true);
    return () => {
      window.removeEventListener("resize", update);
      window.removeEventListener("scroll", update, true);
    };
  }, [chipRef, comments.length]);
  useEffect(() => {
    if (autoFocus) (popRef.current?.querySelector<HTMLElement>("button") ?? popRef.current)?.focus({ preventScroll: true });
  }, [autoFocus, popRef]);

  return createPortal(
    <div
      ref={popRef}
      role="dialog"
      aria-label={t("chat-comments.list_label")}
      data-sent-comments-popover
      tabIndex={-1}
      onPointerEnter={onPointerEnter}
      onPointerLeave={onPointerLeave}
      className="fixed z-40 flex flex-col gap-1.5 overflow-y-auto overscroll-contain rounded-[12px] border border-line-strong bg-surface p-1.5 text-left text-ink shadow-overlay"
      style={{
        width: "min(380px, calc(100vw - 16px))",
        left: place?.left ?? 8,
        top: place?.top,
        bottom: place?.bottom,
        maxHeight: place?.maxHeight ?? 320,
        visibility: place ? undefined : "hidden",
        animation: `pop-in 140ms ${EASE} both`,
      }}
    >
      {comments.map(({ quote, n, open, images }) => (
        <CommentBlock key={n} quote={quote} n={n} open={open && (() => {
          if (!chipRef.current || open(chipRef.current) === false) {
            toast(t("chat-comments.jump_reply_gone"));
            return;
          }
          onClose();
        })}>
          {mid && sid && images?.map((item) => <CommentPicture key={item.id} item={item} mid={mid} sid={sid} />)}
        </CommentBlock>
      ))}
    </div>,
    document.body,
  );
}

function CommentPicture({ item, mid, sid }: { item: Item; mid: string; sid: string }) {
  const src = useInlineImageSrc(item, mid, sid);
  return src ? <img src={src} alt={t("chat-comments.attachment")} loading="lazy" decoding="async" className="max-h-48 max-w-full rounded-control object-contain" /> : null;
}
