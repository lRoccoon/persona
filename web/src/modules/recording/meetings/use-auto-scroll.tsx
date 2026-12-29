// Shared smart auto-scroll hook and floating jump-to-latest pill for live meeting panels
// (Live captions, Live explanations, and the right-hand Private questions side chat):
// - Pins scrollTop to the bottom synchronously when content grows while following.
// - Pauses following when the user scrolls upward away from the bottom threshold, never
//   stealing the scrollbar, and marks new updates until the user returns or clicks Jump.
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { t } from "../../../i18n";
import { Icon } from "../../../ui/icons";

export const AUTO_SCROLL_BOTTOM_THRESHOLD_PX = 40;

export function isNearBottom(el: HTMLElement, threshold = AUTO_SCROLL_BOTTOM_THRESHOLD_PX): boolean {
  return el.scrollHeight - el.scrollTop - el.clientHeight <= threshold;
}

export interface AutoScrollState {
  scrollRef: React.RefObject<HTMLDivElement | null>;
  contentRef: React.RefObject<HTMLDivElement | null>;
  paused: boolean;
  hasNew: boolean;
  onScroll: () => void;
  jumpToLatest: () => void;
}

export function useAutoScroll({
  contentKey,
  resetKey,
  active = true,
  threshold = AUTO_SCROLL_BOTTOM_THRESHOLD_PX,
}: {
  contentKey: string;
  resetKey: string;
  active?: boolean;
  threshold?: number;
}): AutoScrollState {
  const scrollRef = useRef<HTMLDivElement>(null);
  const contentRef = useRef<HTMLDivElement>(null);
  const followingRef = useRef(true);
  const prevContentKeyRef = useRef(contentKey);
  const prevResetKeyRef = useRef(resetKey);
  const [paused, setPaused] = useState(false);
  const [hasNew, setHasNew] = useState(false);

  useLayoutEffect(() => {
    if (!active) {
      prevResetKeyRef.current = resetKey;
      prevContentKeyRef.current = contentKey;
      followingRef.current = true;
      setPaused(false);
      setHasNew(false);
      return;
    }
    const el = scrollRef.current;
    if (prevResetKeyRef.current !== resetKey) {
      prevResetKeyRef.current = resetKey;
      prevContentKeyRef.current = contentKey;
      followingRef.current = true;
      setPaused(false);
      setHasNew(false);
      if (el) el.scrollTop = el.scrollHeight;
      return;
    }

    const changed = contentKey !== prevContentKeyRef.current;
    prevContentKeyRef.current = contentKey;

    if (followingRef.current) {
      if (el) el.scrollTop = el.scrollHeight;
    } else if (changed) {
      setHasNew(true);
    }
  }, [contentKey, resetKey, active]);

  useEffect(() => {
    if (!active) return;
    const content = contentRef.current;
    if (!content || typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(() => {
      const el = scrollRef.current;
      if (el && followingRef.current) {
        el.scrollTop = el.scrollHeight;
      }
    });
    ro.observe(content);
    return () => ro.disconnect();
  }, [resetKey, active]);

  const onScroll = useCallback(() => {
    const el = scrollRef.current;
    if (!el) return;
    if (isNearBottom(el, threshold)) {
      if (!followingRef.current) {
        followingRef.current = true;
        setPaused(false);
        setHasNew(false);
      }
    } else if (followingRef.current) {
      followingRef.current = false;
      setPaused(true);
    }
  }, [threshold]);

  const jumpToLatest = useCallback(() => {
    followingRef.current = true;
    setPaused(false);
    setHasNew(false);
    const el = scrollRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, []);

  return { scrollRef, contentRef, paused, hasNew, onScroll, jumpToLatest };
}

export function JumpToLatestButton({
  visible,
  hasNew,
  onClick,
  testId,
}: {
  visible: boolean;
  hasNew: boolean;
  onClick: () => void;
  testId: string;
}) {
  if (!visible) return null;
  return (
    <div className="pointer-events-none absolute inset-x-0 bottom-3 z-10 flex justify-center px-3">
      <button
        type="button"
        data-testid={testId}
        data-has-new={hasNew ? "true" : undefined}
        onClick={onClick}
        className="pointer-events-auto inline-flex items-center gap-1.5 whitespace-nowrap rounded-full border border-line-strong bg-surface/95 px-3 py-1.5 text-label font-medium text-ink shadow-raised backdrop-blur-xs hover:bg-hover"
      >
        {hasNew && <span className="size-1.5 shrink-0 rounded-full bg-accent" aria-hidden="true" />}
        <Icon name="arrowDown" size={12} className="shrink-0 text-accent-ink" />
        <span>{hasNew ? t("recording.meet_jump_latest_new") : t("recording.meet_jump_latest")}</span>
      </button>
    </div>
  );
}
