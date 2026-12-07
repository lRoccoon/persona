import { cx } from "../../ui/atoms";

/** The same number in the transcript, editor and comment details. */
export function NumberDot({ n, className }: { n: number; className?: string }) {
  return (
    <span aria-hidden className={cx("flex size-4 shrink-0 items-center justify-center rounded-full bg-accent text-submeta leading-none font-semibold text-white tabular-nums", className)}>
      {n}
    </span>
  );
}
