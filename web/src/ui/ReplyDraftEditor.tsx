import { useEffect, useId, useLayoutEffect, useRef, type ComponentPropsWithoutRef } from "react";
import { cx } from "./atoms";

const autoHeight = "--reply-draft-height";

function fitDraft(field: HTMLTextAreaElement) {
  // The browser writes inline height when the user drags. Automatic sizing owns only the CSS variable.
  if (field.style.height) return;
  const holder = field.parentElement;
  const holderHeight = holder?.offsetHeight ?? 0;
  const holderMinimum = holder?.style.minHeight ?? "";
  // Hold the surrounding layout while the field briefly shrinks for the scrollHeight read.
  if (holder && holderHeight) holder.style.minHeight = `${holderHeight}px`;
  const scrollTop = field.scrollTop;
  const previousHeight = field.style.getPropertyValue(autoHeight);
  field.style.removeProperty(autoHeight);
  // Measure the complete wrapped value at the full text width, including padding but excluding the border.
  field.style.overflowY = "hidden";
  const contentHeight = field.scrollHeight;
  const borderHeight = field.offsetHeight - field.clientHeight;
  field.style.setProperty(autoHeight, contentHeight ? `${contentHeight + borderHeight}px` : previousHeight);
  field.style.overflowY = "";
  field.scrollTop = scrollTop;
  if (holder && holderHeight) holder.style.minHeight = holderMinimum;
}

type Props = Omit<ComponentPropsWithoutRef<"textarea">, "rows" | "value"> & {
  value: string;
  editHint?: string;
};

export function ReplyDraftEditor({ className, value, readOnly, disabled, editHint, "aria-describedby": description, ...props }: Props) {
  const ref = useRef<HTMLTextAreaElement>(null);
  const hintId = useId();
  const hint = !readOnly && !disabled && editHint;
  useLayoutEffect(() => {
    if (ref.current) fitDraft(ref.current);
  }, [value, readOnly, className]);

  useEffect(() => {
    const field = ref.current!;
    const doc = field.ownerDocument;
    let frame: number | undefined;
    const queueFit = () => {
      frame ??= requestAnimationFrame(() => {
        frame = undefined;
        fitDraft(field);
      });
    };
    let width = field.getBoundingClientRect().width;
    const resize = typeof ResizeObserver !== "undefined" ? new ResizeObserver(() => {
      const nextWidth = field.getBoundingClientRect().width;
      if (width === nextWidth) return;
      width = nextWidth;
      queueFit();
    }) : undefined;
    resize?.observe(field, { box: "border-box" });
    const textSize = new MutationObserver(queueFit);
    textSize.observe(doc.documentElement, { attributes: true, attributeFilter: ["data-text-size"] });
    window.addEventListener("resize", queueFit);
    doc.fonts?.addEventListener("loadingdone", queueFit);
    return () => {
      resize?.disconnect();
      textSize.disconnect();
      window.removeEventListener("resize", queueFit);
      doc.fonts?.removeEventListener("loadingdone", queueFit);
      if (frame !== undefined) cancelAnimationFrame(frame);
    };
  }, []);

  return (
    <>
      {hint && <span id={hintId} className="self-end text-label text-ink-3">{hint}</span>}
      <textarea
        {...props}
        ref={ref}
        rows={2}
        value={value}
        readOnly={readOnly}
        disabled={disabled}
        aria-describedby={hint ? [description, hintId].filter(Boolean).join(" ") : description}
        className={cx(
          "h-[var(--reply-draft-height,auto)] max-h-[45vh] min-h-11 w-full min-w-0 overflow-y-auto rounded-control border px-2.5 py-2 text-ink outline-hidden focus-visible:ring-2 focus-visible:ring-accent",
          readOnly ? "resize-none border-transparent bg-transparent" : "resize-y border-line bg-field enabled:hover:not-focus:border-line-strong focus:border-accent",
          className,
        )}
      />
    </>
  );
}
