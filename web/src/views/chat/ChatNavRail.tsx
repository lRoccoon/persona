import { lazy, memo, Suspense, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { indexedNavTicks, navRailTicks, overlayPinnedTicks } from "../../lib/nav-rail";
import { overlayLocalHighlights } from "../../lib/nav-rail-highlights";
import { useMessagePins } from "../../lib/message-pins";
import { useNavRailSide } from "../../lib/nav-rail-side";
import type { QuestionMark } from "../../lib/question-states";
import { useStarredHubWritable, useStarredRowsSnapshot } from "../../lib/starred-rows";
import { useStore } from "../../lib/store";
import { chatLines, type ChatLine } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { userInputRevision, type UserInputPosition } from "../../lib/user-input-index";
import { useChatActions } from "./chat-actions";
import { NavRail } from "./NavRail";
import { buildTurnStarControl, type TurnStarControl } from "./timeline-star";
import { useInputPreviews } from "./useInputPreviews";
import { useUserInputs } from "./useUserInputs";

const QuestionMarksHost = lazy(() => import("./QuestionMarksHost"));
const TimelineHighlightsDrawer = lazy(() => import("./TimelineHighlightsDrawer").then((m) => ({ default: m.TimelineHighlightsDrawer })));


/** The rail shows from the third message of your own: with one or two there is nothing to move between, and a lone mark
 *  reads as a stray dash beside the chat. */
const NAV_RAIL_MIN_INPUTS = 3;
export interface IndexedJump {
  input: UserInputPosition;
  history: string;
  historyChanged: () => void;
}

/** The full index and preview cache load with the rail. The transcript keeps its own live read. */
export const ChatNavRail = memo(function ChatNavRail({ mid, sid, lines, items, retained, history, replaceEpoch, includeBeforeClear, stretchStart, reload,
  scroller, onJump, questionsOn, loading, busy, retainedBusy, highlightsOn = false, drawerOpen = false, onCloseDrawer }: {
  mid: string; sid: string; lines: ChatLine[]; items: Item[]; retained?: Item[];
  history?: string; replaceEpoch?: number; includeBeforeClear?: boolean; stretchStart?: number; reload: () => void;
  scroller: HTMLDivElement | null; onJump: (id: string, indexed?: IndexedJump, pinItemId?: string) => Promise<boolean | void>;
  questionsOn: boolean; loading: boolean; busy?: string; retainedBusy?: boolean;
  highlightsOn?: boolean; drawerOpen?: boolean; onCloseDrawer?: () => void;
}) {
  const navRailSide = useNavRailSide();
  const hasItems = (retained ?? items).length > 0;
  const revision = useMemo(() => userInputRevision(retained ?? items), [retained, items]);
  const { scope, index, invalidated, historyChanged, refresh } = useUserInputs(mid, sid, history, revision, !loading && (hasItems || includeBeforeClear === true), reload, replaceEpoch, highlightsOn, includeBeforeClear);
  const railStableKey = `${mid}/${sid}/${replaceEpoch ?? 0}/${highlightsOn ? 1 : 0}/${includeBeforeClear ? 1 : 0}`;
  const lastStableIndex = useRef<{ key: string; index: NonNullable<typeof index> } | null>(null);
  const activeIndex = loading || !hasItems || invalidated ? null : index;
  if (loading || !hasItems || invalidated) {
    if (lastStableIndex.current?.key === railStableKey) lastStableIndex.current = null;
  } else if (activeIndex) {
    lastStableIndex.current = { key: railStableKey, index: activeIndex };
  }
  const effectiveIndex = activeIndex ?? (!loading && hasItems && !invalidated && lastStableIndex.current?.key === railStableKey ? lastStableIndex.current.index : null);
  const inputIndex = useMemo(() => {
    if (!effectiveIndex || stretchStart === undefined) return effectiveIndex;
    // In A → B → A, previous stretches have their own rows and remain outside the live stretch's navigation.
    const inputs = effectiveIndex.inputs.filter((input) => input.seq >= stretchStart);
    return { ...effectiveIndex, total: inputs.length, inputs };
  }, [effectiveIndex, stretchStart]);
  const live = useMemo(() => retained ? { items: retained, lines: chatLines(retained) } : undefined, [retained]);
  const markLines = useMemo(() => {
    if (!live) return lines;
    const seen = new Set(lines.map((line) => line.id));
    return [...lines, ...live.lines.filter((line) => !seen.has(line.id))];
  }, [lines, live]);
  const lastBusy = retainedBusy ? live?.lines.findLast((line) => line.kind === "segment")?.id : busy;
  const baseTicks = useMemo(() => {
    return inputIndex ? indexedNavTicks(inputIndex, lines, items, live) : navRailTicks(lines);
  }, [inputIndex, lines, items, live]);
  const starredRows = useStarredRowsSnapshot();
  const hubCanStar = useStarredHubWritable();
  const chat = useChatActions();
  // Only warm the compact starred index when timeline_highlights is explicitly enabled in Labs (#19893).
  useEffect(() => {
    if (!highlightsOn) return;
    void import("../../lib/starred").then((m) => m.startStarred(), () => {});
  }, [highlightsOn]);
  const interactions = useStore((s) => s.interactions);
  const sessionPendingCount = useMemo(
    () => (highlightsOn ? interactions.filter((ix) => ix.machine_id === mid && ix.session_id === sid && !ix.folded_under && !ix.folded_side && !ix.delegating && !ix.mirror_of).length : 0),
    [highlightsOn, interactions, mid, sid],
  );
  const sessionKey = `${mid}/${sid}`;
  const prevPending = useRef({ key: sessionKey, count: sessionPendingCount });
  useEffect(() => {
    const prev = prevPending.current;
    prevPending.current = { key: sessionKey, count: sessionPendingCount };
    if (highlightsOn && prev.key === sessionKey && prev.count > sessionPendingCount) refresh();
  }, [highlightsOn, sessionKey, sessionPendingCount, refresh]);

  const overlayItems = useMemo(() => (live ? [...items, ...live.items] : items), [items, live]);
  const pins = useMessagePins(mid, sid);
  const highlightedTicks = useMemo(() => {
    if (!highlightsOn) return baseTicks;
    return overlayLocalHighlights(baseTicks, markLines, overlayItems, mid, sid, starredRows, interactions);
  }, [highlightsOn, baseTicks, markLines, overlayItems, mid, sid, starredRows, interactions]);
  const ticks = useMemo(
    () => overlayPinnedTicks(highlightedTicks, pins, markLines),
    [highlightedTicks, pins, markLines],
  );
  const staleHistory = Boolean(history && inputIndex?.history && inputIndex.history !== history);
  const { loadPreview, previewAt } = useInputPreviews(mid, sid, scope, staleHistory ? index : inputIndex, ticks, historyChanged, highlightsOn);
  const [marks, setMarks] = useState<ReadonlyMap<string, QuestionMark>>();
  const questionOpened = useRef<((id: string) => void) | undefined>(undefined);
  const setOpened = useCallback((callback: ((id: string) => void) | undefined) => { questionOpened.current = callback; }, []);
  const openQuestion = useCallback(async (id: string) => {
    const input = inputIndex && !staleHistory ? inputIndex.inputs.find((item) => id === `seg:${item.id}`) : undefined;
    const pinItemId = ticks.find((item) => item.id === id)?.pin?.id;
    if (await onJump(id, input && inputIndex ? { input, history: inputIndex.history, historyChanged } : undefined, pinItemId)) {
      questionOpened.current?.(id);
    }
  }, [onJump, inputIndex, staleHistory, historyChanged, ticks]);
  const turnStar = useMemo(() => {
    if (!highlightsOn || !hubCanStar || !chat) return undefined;
    return (tick: (typeof ticks)[number], nextTickSeq?: number): TurnStarControl | undefined =>
      buildTurnStarControl({ tick, nextTickSeq, mid, sid, lines: markLines, items: overlayItems, starredRows, chat });
  }, [highlightsOn, hubCanStar, chat, mid, sid, markLines, overlayItems, starredRows]);
  return (
    <>
      {questionsOn && (
        <Suspense fallback={null}>
          <QuestionMarksHost mid={mid} sid={sid} on={!loading} lines={markLines} busy={lastBusy} ticks={ticks} scroller={scroller} onMarks={setMarks} onOpened={setOpened} />
        </Suspense>
      )}
      {(Math.max(ticks.length, inputIndex?.total ?? 0) >= NAV_RAIL_MIN_INPUTS || (pins.length > 0 && ticks.length > 0)) && <NavRail ticks={ticks} total={inputIndex?.total} scroller={scroller} onJump={openQuestion} reset={`${mid}/${sid}/${replaceEpoch ?? 0}`} marks={marks}
        highlights={highlightsOn} onPreview={loadPreview} previewAt={previewAt} turnStar={turnStar} side={navRailSide} />}
      {highlightsOn && drawerOpen && onCloseDrawer && (
        <Suspense fallback={null}>
          <TimelineHighlightsDrawer open={drawerOpen} onClose={onCloseDrawer} ticks={ticks} onJump={openQuestion}
            onPreview={loadPreview} previewAt={previewAt} pending={Boolean(inputIndex?.highlights_pending)} turnStar={turnStar} />
        </Suspense>
      )}
    </>
  );
});
