import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { ApiError, errorText } from "../../lib/api";
import { stateOf } from "../../lib/format";
import { isSessionReview, SESSION_REVIEW_FEATURE } from "../../lib/types";
import { hubHas, useStore } from "../../lib/store";
import {
  loadSessionReview,
  startSessionReview,
  type SessionReviewStartOptions,
  type SessionReviewStatus,
} from "../../lib/session-review-agent";
import type { Interaction, Session } from "../../lib/types";
import type { HeaderMenuItem } from "./fixed-chat-placements";
import { toast } from "../../ui/atoms";
import { t } from "../../i18n";

type ReviewItem = HeaderMenuItem<"session-review" | "session-review-with">;

type ReviewKey =
  | "this_work"
  | "review_with"
  | "default_tag"
  | "busy"
  | "running"
  | "no_change"
  | "not_git"
  | "checking"
  | "starting"
  | "requested"
  | "failed";
function reviewT(key: ReviewKey, vars?: { error: string }): string {
  return t(`chat-session-review.${key}`, vars);
}

function isNotGitError(error: unknown): boolean {
  if (error instanceof ApiError && error.code === "not_git") return true;
  return /not a git repository/i.test(errorText(error));
}

function reviewMenuItems(
  reviewers: SessionReviewStatus["reviewers"] = [],
  defaultLauncher: SessionReviewStatus["default_launcher"],
  detail: string | undefined,
  start: (opts?: SessionReviewStartOptions) => Promise<void>,
) {
  const disabled = Boolean(detail);
  const items: ReviewItem[] = [{
    key: "session-review",
    label: reviewT("this_work"),
    icon: "pullRequest",
    disabled,
    detail,
    onSelect: () => start(),
  }];
  const defaultInReviewers = reviewers.some((option) => option.launcher === defaultLauncher);
  if (disabled || reviewers.length === 0 || (reviewers.length === 1 && defaultInReviewers)) return items;
  items.push({
    key: "session-review-with",
    label: reviewT("review_with"),
    icon: "pullRequest",
    children: reviewers.map((option) => ({
      key: `session-review-with-${option.launcher}`,
      label: option.label,
      tag: defaultLauncher === option.launcher ? reviewT("default_tag") : undefined,
      onSelect: () => start({ launcher: option.launcher }),
    })),
    onSelect: () => {},
  });
  return items;
}

/** Loads the explicit session-review menu item only when ⋯ opens, keeping its API and words off the first screen. */
export function SessionReviewMenuItem({ session, busy: starting, ix: interactions, onItem }: {
  session?: Session;
  busy: boolean;
  ix: Interaction[];
  onItem: (items: ReviewItem[]) => void;
}) {
  const enabled = useStore((s) => hubHas(s.features, SESSION_REVIEW_FEATURE)) && Boolean(session && !session.unlisted);
  const [status, setStatus] = useState<SessionReviewStatus>();
  const [checking, setChecking] = useState(false);
  const [checkFailed, setCheckFailed] = useState(false);
  const [startingReview, setStartingReview] = useState(false);
  const inFlight = useRef(false);
  const mid = session?.machine_id ?? "";
  const sid = session?.session_id ?? "";
  useEffect(() => {
    if (!enabled) return;
    let live = true;
    setStatus(undefined);
    setCheckFailed(false);
    setChecking(true);
    void loadSessionReview(mid, sid).then((next) => {
      if (live) setStatus(next);
    }).catch((e: unknown) => {
      if (!live) return;
      if (isNotGitError(e)) {
        setStatus({ running: false, has_changes: false, not_git_repo: true });
      } else {
        setCheckFailed(true);
      }
    }).finally(() => {
      if (live) setChecking(false);
    });
    return () => { live = false; };
  }, [enabled, mid, sid]);
  const pendingReviews = interactions.filter(isSessionReview).length;
  const otherPending = interactions.length - pendingReviews;
  const unlistedOther = Math.max(0, (session?.pending_interactions ?? 0) - interactions.length);
  const sourceState = session ? stateOf(session) : "unknown";
  const sourceBusy = Boolean(starting || session?.starting || session?.status === "starting" || sourceState === "working" || otherPending > 0 || unlistedOther > 0 || (sourceState === "needs_you" && pendingReviews === 0));
  const detail = startingReview ? reviewT("starting")
    : sourceBusy ? reviewT("busy")
    : checking ? reviewT("checking")
    : status?.not_git_repo ? reviewT("not_git")
    : status?.running ? reviewT("running")
    : status && !status.has_changes ? reviewT("no_change")
    : !status && !checkFailed ? reviewT("checking") : undefined;
  const disabled = Boolean(detail);
  const start = useCallback(async (opts?: SessionReviewStartOptions) => {
    if (inFlight.current || disabled) return;
    inFlight.current = true;
    setStartingReview(true);
    toast(reviewT("starting"), "info");
    try {
      await startSessionReview(mid, sid, opts);
      setStatus((current) => ({ ...current, running: true, has_changes: current?.has_changes ?? true }));
      toast(reviewT("requested"), "ok");
    } catch (e) {
      toast(reviewT("failed", { error: errorText(e) }), "error");
    } finally {
      inFlight.current = false;
      setStartingReview(false);
    }
  }, [disabled, mid, sid]);
  const items = useMemo(
    () => reviewMenuItems(status?.reviewers, status?.default_launcher, detail, start),
    [status?.reviewers, status?.default_launcher, detail, start],
  );
  useLayoutEffect(() => {
    onItem(enabled ? items : []);
    return () => onItem([]);
  }, [enabled, items, onItem]);
  return null;
}
