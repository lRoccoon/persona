// What you can do with a message (iOS MessageMenu.swift: "Copy" / "Select" / "Quote" / "Forward" / "Edit"): every item on
// right-click; on a touch screen, a long press opens them (and "Select" shows the text to select, since the press no longer
// selects). With a mouse, a small bar on hover too: beside your own bubbles (under one that leaves it no room), and
// under a turn's last reply cindy's bar
// (ReplyBar, #5314: Copy message, Start a new session, ⋯, the time); the other replies (narration in a work summary, words
// still streaming) have the menus only, and on a touch screen the last reply has a copy button and a ⋯ under it. "Quote" puts
// it as a quote in front of the draft, "Edit" (your own messages) puts it back in the composer to change and send again.
// "Forward" (#3899) opens Forward to: Persona or any Agent, the message over that chat's box with a note to type
// (lib/forward.ts); it took the place of "Hand to Persona". "Use as context" attaches it to this chat's next message. Sharing
// as a card is the phone's. "Start a new session" (#2137: a new conversation with what was said up to this reply) is there
// when the session can branch. Beside your own bubbles, Forward and Use as context live in ⋯ to keep the hover bar compact.
// The right-click / long-press menu ends in Select messages (#9469), after a line: picking starts with the message picked.
// While the chat picks messages to forward at once (#3838, Forward to's Select messages…), a message with a Forward has a
// checkbox over it (Picking.tsx PickRow, which comes with Forward to): a click anywhere on it picks it or unpicks it, the
// tick before it; its menus and bars are off. Not picking, the row is drawn as it always was.
import { lazy, Suspense, useContext, useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { clock } from "../../lib/format";
import { sendDraft, type QuotedTask } from "../../lib/drafts";
import type { ForwardPick } from "../../lib/forward";
import { addContext, newContext } from "../../lib/links";
import type { StarOrigin } from "../../lib/starred-rows";
import type { MessagePinSource } from "../../lib/message-pins";
import type { UserMessage } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { copyText, cx, type MenuItem } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { NO_HOVER, useMedia } from "../../ui/media-query";
import { scrollBehavior } from "../../ui/stream/motion";
import { useChatActions, type ChatActions } from "./chat-actions";
import { pickParts } from "./picking-parts";
import { LatestReplyId, useIsLatestMessage } from "./latest-message-time";
import { offersTranslation, useReplyTranslation, type ReplyTranslationSource } from "../../lib/reply-translation";
import { loadTranslationView, ReplyTranslationButton } from "./ReplyTranslationButton";
import { MarkdownOverride } from "../../ui/markdown-context";
import { lazyDialog, lazyOverlay } from "../LazyOverlay";

// Keep the reply controls in a separate chunk, with a reserved row while they load under a finished reply.
const replyBar = () => import("./ReplyBar");
let placeSideBarNow: ((row: HTMLElement, bar: HTMLElement, setBelow: (below: boolean) => void) => void) | null = null;
const StarAvailability = lazy(() => replyBar().then((m) => ({ default: m.StarAvailability })));
const MessageMarks = lazy(() => replyBar().then((m) => ({ default: m.MessageMarks })));
const ReplyBar = lazy(() => replyBar().then((m) => ({ default: m.ReplyBar })));
// What the exchange cost, at the end of a touch screen's row or the desktop reply bar.
const TurnUsage = lazy(() => replyBar().then((m) => ({ default: m.TurnUsage })));
const SelectMessageText = lazyDialog(() => replyBar().then((m) => m.SelectMessageText));
const MessageMenu = lazyOverlay(() => replyBar().then((m) => m.MessageMenu));
// A reply's translation in place of it, and what is said under it, with the translation code: loaded once one is
// asked for. Bilingual draws through the reply's own Markdown (MarkdownOverride), which stays mounted.
const ReplyTranslationView = lazy(loadTranslationView);
const ReplyTranslationStatus = lazy(() => loadTranslationView().then((m) => ({ default: m.ReplyTranslationStatus })));


/** The actions of one message; empty when there is nothing to act on. */
export interface Action extends Pick<MenuItem, "hint" | "disabled" | "danger" | "confirm" | "inline" | "children"> {
  key: string;
  label: string;
  icon: IconName;
  onSelect: () => void | Promise<unknown>;
}

function runWithText(text: string, load: (() => Promise<string>) | undefined, fn: (value: string) => unknown) {
  if (!load) { void fn(text); return; }
  void load().catch(() => text).then(fn);
}

function messageActions(
  chat: ChatActions | null,
  text: string,
  isUser: boolean,
  ts: string | undefined,
  task: QuotedTask | undefined,
  forward?: ForwardPick,
  editText?: string,
  editMeta?: { messageId?: string; userMessage?: UserMessage; images?: Item[]; imageOnly?: boolean },
  shown?: () => string | Promise<string>,
  loadFull?: () => Promise<string>,
): { actions: Action[]; inPlaceEdit: boolean } {
  if (editMeta?.imageOnly || !text.trim()) return { actions: [], inPlaceEdit: false };
  const out: Action[] = [{
    key: "copy", label: t("chat-messageactions.copy"), icon: "copy",
    onSelect: () => {
      const value = shown?.() ?? text;
      if (typeof value === "string") void copyText(value);
      else void value.then((resolved) => copyText(resolved));
    },
  }];
  if (chat?.canCompose) {
    out.push({ key: "quote", label: t("chat-messageactions.quote"), icon: "quote", onSelect: () => runWithText(text, loadFull, (value) => sendDraft(chat.draftKey, { type: "quote", text: value, from: isUser ? t("chat-messageactions.me") : chat.speaker, ts, task })) });
  }
  out.push(...messageContextActions(text, chat, forward, loadFull));
  let inPlaceEdit = false;
  if (chat?.canCompose && isUser && !chat.viewingHistory) {
    const um = editMeta?.userMessage;
    inPlaceEdit = Boolean(
      editMeta?.messageId && chat.rewind && chat.inPlaceEdit &&
      !um?.beforeCompact && !um?.retiredSegment &&
      (!editMeta.images?.length || chat.rewind.editInPlace),
    );
    out.push({
      key: "edit",
      label: t(inPlaceEdit ? "chat-messageactions.edit_in_place" : "chat-messageactions.edit"),
      icon: "pencil",
      onSelect: inPlaceEdit
        ? () => chat.inPlaceEdit?.start(um ?? { id: editMeta!.messageId!, text, images: editMeta?.images ?? [], contexts: [] }, editText)
        : () => void sendDraft(chat.draftKey, { type: "replace", text: editText ?? text }),
    });
  }
  return { actions: out, inPlaceEdit };
}

/** The message goes on to another chat (Forward, a message in the transcript: `forward` names it), or to its own
 *  conversation's next message (Android MessageMenu). */
export function messageContextActions(text: string, chat: ChatActions | null, forward?: ForwardPick, loadFull?: () => Promise<string>): Action[] {
  if (!chat || !text.trim()) return [];
  const title = t("chat-messageactions.context_title", { title: chat.title });
  const out: Action[] = [];
  const send = chat.forward;
  if (send && forward) out.push({ key: "forward", label: t("chat-forward.forward"), icon: "forward", onSelect: () => send(forward) });
  if (chat.canCompose) out.push({
    key: "context", label: t("chat-messageactions.use_as_context"), icon: "clip",
    onSelect: () => runWithText(text, loadFull, (value) => addContext(chat.draftKey, newContext("context", title, "", value))),
  });
  return out;
}

/** Wraps a message: right-click / long press opens its menu. A hover bar goes beside it (`side`, your own bubbles: they had
 *  no row under them, so the layout does not move; the time leads that bar, #5285), over its top right corner (`corner`, a
 *  task's card: no row under it either), or under it (`bar`, a finished turn's last reply: ReplyBar). Without any of those
 *  it has the menus only. `task`: "Quote" quotes it as that task. The latest finished reply keeps its bar visible on
 *  desktop (#15428) and shows its time in the touch row. Your last user bubble keeps its time under it (#5285). */
export function MessageActions({
  text,
  editText,
  isUser,
  ts,
  side,
  corner,
  bar,
  task,
  itemId,
  messageId,
  userMessage,
  imageOnly,
  images,
  photos,
  onDelete,
  usage,
  usageMs,
  ttftMs,
  translationSource,
  textLang,
  loadFull,
  starSource,
  pinSource,
  disabled,
  children,
  className,
}: {
  text: string;
  /** Explicit selections kept when editing or rewinding; Copy, Quote and Forward use visible words only. */
  editText?: string;
  isUser?: boolean;
  ts?: string;
  side?: boolean;
  corner?: boolean;
  bar?: boolean;
  task?: QuotedTask;
  /** The reply's transcript item: where "Start a new session" branches off, and what Forward forwards. */
  itemId?: string;
  /** Your message (UserMessage.id): where "Rewind to here" goes back to, and what Forward forwards. */
  messageId?: string;
  /** Full UserMessage metadata for in-place editing and boundary checks (#18238). */
  userMessage?: UserMessage;
  /** An image-only user bubble: hides text actions while allowing Rewind when `edit_in_place` is enabled (#18238). */
  imageOnly?: boolean;
  /** Your message's pictures, which go with a forward of it. */
  images?: Item[];
  photos?: string[];
  /** A message only on this device (a failed send): "Delete" ends its menus (#4626). */
  onDelete?: () => void;
  /** With `bar`: what the exchange used (lib/turn-usage.ts usageKey), its work time, and streaming TTFT (ms) (#5426, #13054). */
  usage?: string;
  usageMs?: number;
  ttftMs?: number;
  /** A hub-paged reply must load all its words before translation, without changing its in-flight identity. */
  translationSource?: ReplyTranslationSource;
  /** The reply's language as the hub tells it (Item.text_lang): one already in the interface language gets Translate in
   *  its menus rather than a button under it (#21695). */
  textLang?: string;
  /** Loads complete text for hub-paged items before copy, quote, context, or selection. */
  loadFull?: () => Promise<string>;
  /** The persisted source item, separate from the Forward / Rewind identifiers. */
  starSource?: StarOrigin;
  /** Per-conversation reading anchor target, completely independent of global Star. */
  pinSource?: MessagePinSource;
  /** Suppresses interaction, hover bars, stars, and picking while keeping the wrapper tree invariant. */
  disabled?: boolean;
  children: React.ReactNode;
  className?: string;
}) {
  const [selecting, setSelecting] = useState(false);
  const translation = useReplyTranslation(text, translationSource);
  const canTranslate = bar && !isUser && Boolean(text.trim());
  // A reply already in the interface language has no Translate button, only Translate in its menus; the button comes
  // back while a translation runs or shows, to stop it or go back to the original (#21695).
  const translateButton = canTranslate && (offersTranslation(textLang) || translation.shown || translation.pending || translation.streaming);
  const completeText = loadFull ?? translationSource?.load;
  // Copy copies what is on screen: the translation while it shows (ReplyTranslationView's copiedText), else full text when paged.
  const shownText = (): string | Promise<string> => (canTranslate && translation.shown && translation.copy?.()) || (completeText ? completeText().catch(() => text) : text);
  const touch = useMedia(NO_HOVER);
  const latest = useIsLatestMessage(ts);
  const latestReplyId = useContext(LatestReplyId);
  const pinned = Boolean(itemId && itemId === latestReplyId);
  const forwarded = itemId ?? messageId;
  const pick: ForwardPick | undefined = forwarded ? { itemId: forwarded, text, isUser: Boolean(isUser), ts, images, photos } : undefined;
  const chat = useChatActions();
  const [starAvailable, setStarAvailable] = useState<"read" | "write" | null>(null);
  const [copied, setCopied] = useState(false);
  const copyTimer = useRef<number | null>(null);
  const rootRef = useRef<HTMLDivElement>(null);
  const interactive = !disabled;
  const { actions: plain, inPlaceEdit } = messageActions(chat, text, Boolean(isUser), ts, task, pick, editText, { messageId, userMessage, images, imageOnly }, shownText, completeText);
  const actions = canTranslate && !translateButton ? [plain[0], {
    key: "translate", label: t("chat-messageactions.translate"), icon: "translate",
    onSelect: () => {
      if (!translation.entry) void loadTranslationView();
      translation.toggle();
    },
  } satisfies Action, ...plain.slice(1)] : plain;
  // the chat picks messages to forward (#3838): the checkbox over this one, when it is one to forward
  const picker = interactive && chat?.forward ? chat.pick : undefined;
  const picking = Boolean(picker);
  const PickRow = picker && pick && text.trim() ? pickParts.Row : null;
  // Right-click and the side bar's More are entries to the same overlay, never two menus.
  const [menu, setMenu] = useState<{ anchor: HTMLElement | { x: number; y: number }; more?: boolean } | null>(null);
  const moreAnchor = menu?.more;
  const canFork = Boolean(itemId && chat?.fork && !itemId.startsWith("line") && itemId.includes("#"));
  const canRewindHere = Boolean(isUser && messageId && !chat?.viewingHistory && chat?.rewind && ((editText ?? text).trim() || (imageOnly && chat.rewind.editInPlace)));
  const hasMore = Boolean((starAvailable === "write" && starSource) || (pinSource && !imageOnly && text.trim()) || canFork || onDelete || ((side || isUser) && !imageOnly && chat?.canCompose) ||
    (side && !imageOnly && chat?.forward && pick) || canRewindHere);
  // Your bubble's hover bar sits to its left; in a narrow window a wide bubble leaves no room there and the bar fell
  // off the screen, its buttons still reached by Tab (audit item 73). Measured when the pointer comes or focus moves in
  // (not for every bubble as the chat opens): with no room, the same buttons sit under the bubble instead, so the one
  // focused stays focused and in sight.
  const barRef = useRef<HTMLDivElement>(null);
  const [below, setBelow] = useState(false);
  const placeBar = (row: HTMLElement) => {
    const bar = barRef.current;
    if (!side || !bar) return;
    if (placeSideBarNow) return placeSideBarNow(row, bar, setBelow);
    // Below is safe while the intent-loaded placement code arrives; keep the same focused buttons.
    setBelow(true);
    void replyBar().then(({ placeSideBar }) => {
      placeSideBarNow = placeSideBar;
      placeSideBar(row, bar, setBelow);
    }, () => {}); // A failed chunk leaves the working controls below; the next intent can try again.
  };
  const press = useRef<{ timer: number; x: number; y: number } | null>(null);
  const opened = useRef(0);

  useEffect(() => () => {
    if (copyTimer.current) clearTimeout(copyTimer.current);
  }, []);

  const triggerCopy = () => {
    const value = shownText();
    if (typeof value === "string") void copyText(value);
    else void value.then((resolved) => copyText(resolved));
    setCopied(true);
    if (copyTimer.current) clearTimeout(copyTimer.current);
    copyTimer.current = window.setTimeout(() => setCopied(false), 1500);
  };

  const scrollToTop = () => {
    const el = rootRef.current;
    if (!el) return;
    el.scrollIntoView({ behavior: scrollBehavior(), block: "start" });
  };

  const openAt = (x: number, y: number) => setMenu({ anchor: { x, y } });
  const close = () => setMenu(null);

  const cancelPress = () => {
    if (press.current) clearTimeout(press.current.timer);
    press.current = null;
  };

  useEffect(() => {
    if (!disabled) return;
    if (press.current) clearTimeout(press.current.timer);
    press.current = null;
    setMenu(null);
    setSelecting(false);
  }, [disabled]);

  if (!actions.length && !hasMore) return <div className={className}>{children}</div>;

  return (
    <div
      ref={rootRef}
      className={cx("group/msg", (side || corner || PickRow || (interactive && (starAvailable || Boolean(pinSource)))) && "relative", PickRow && (side ? "isolate" : "isolate pl-7"), className)}
      onPointerEnter={interactive && side ? (e) => e.pointerType !== "touch" && placeBar(e.currentTarget) : undefined}
      onFocus={interactive && side ? (e) => placeBar(e.currentTarget) : undefined}
    >
      {interactive && !picking && (starSource || pinSource) && (
        <Suspense fallback={null}>
          {starSource && <StarAvailability origin={starSource} chat={chat} report={setStarAvailable} />}
          {(starAvailable || pinSource) && <MessageMarks star={starAvailable ? starSource : undefined} pin={pinSource} />}
        </Suspense>
      )}
      {PickRow && picker && pick && <PickRow pick={picker} message={pick} side={side} />}
      <div
        inert={(interactive && picking) || undefined}
        className="[@media(hover:none)]:select-none [@media(hover:none)]:[-webkit-touch-callout:none]"
        onContextMenu={!interactive ? undefined : (e) => {
          if (Date.now() - opened.current < 1000) {
            e.preventDefault(); // the long press already opened ours
            return;
          }
          // a selection inside the message (the browser's menu copies it), a link, a picture or code: the browser's own
          const sel = getSelection();
          if (sel && !sel.isCollapsed && sel.anchorNode && e.currentTarget.contains(sel.anchorNode)) return;
          if ((e.target as Element).closest?.("a, img, pre")) return;
          e.preventDefault();
          openAt(e.clientX, e.clientY);
        }}
        onPointerDown={!interactive ? undefined : (e) => {
          if (e.pointerType !== "touch") return;
          cancelPress();
          const x = e.clientX,
            y = e.clientY;
          press.current = {
            x,
            y,
            timer: window.setTimeout(() => {
              press.current = null;
              opened.current = Date.now();
              openAt(x, y);
            }, 450),
          };
        }}
        onPointerMove={!interactive ? undefined : (e) => {
          const p = press.current;
          if (p && Math.hypot(e.clientX - p.x, e.clientY - p.y) > 8) cancelPress();
        }}
        onPointerUp={interactive ? cancelPress : undefined}
        onPointerCancel={interactive ? cancelPress : undefined}
        // the finger lifting after the press opened the menu: no mouse events after it, whose mousedown would land
        // outside the menu and close it at once
        onTouchEnd={!interactive ? undefined : (e) => {
          if (Date.now() - opened.current < 1000) e.preventDefault();
        }}
      >
        {interactive && canTranslate && translation.inPlace ? (
          <Suspense fallback={children}>
            <ReplyTranslationView entry={translation.entry!} itemId={itemId} fingerprint={starSource?.fingerprint} />
          </Suspense>
        ) : <MarkdownOverride.Provider value={interactive ? translation.override : null}>{children}</MarkdownOverride.Provider>}
      </div>
      {interactive && canTranslate && translation.entry && <Suspense fallback={null}><ReplyTranslationStatus entry={translation.entry} /></Suspense>}
      {interactive && canTranslate && translation.error && <p role="alert" className="mt-1 text-xs text-red">{translation.error}</p>}
      {interactive && canTranslate && translation.notice && <p role="status" className="mt-1 text-xs text-ink-3">{translation.notice}</p>}
      {!interactive || picking ? null : bar ? (
        <Suspense fallback={<div data-reply-bar="loading" className="mt-1.5 hidden h-6 [@media(hover:hover)]:block" />}>
          <ReplyBar text={text} copy={shownText} ts={ts} pinned={pinned} itemId={itemId} more={actions} star={starAvailable ? starSource : undefined} pin={pinSource} loadStar={completeText} usage={usage} usageMs={usageMs} ttftMs={ttftMs} persona={chat?.assistant} translation={translateButton ? translation : undefined} />
        </Suspense>
      ) : (side || corner) && (
      <div
        ref={barRef}
        data-side-bar={side ? (below ? "below" : "beside") : undefined}
        data-chat-find-skip="true"
        className={cx(
          "hidden h-6 items-center gap-0.5 opacity-0 transition-opacity duration-200 group-hover/msg:opacity-100 focus-within:opacity-100 [@media(hover:hover)]:flex",
          moreAnchor && "opacity-100", // the ⋯ menu is open: its bar stays while the pointer is in the menu
          side
            ? below
              ? // over what comes next while shown only: hidden, it takes no clicks meant for that; a bridge over the gap
                // keeps the pointer on its way down from the bubble in the hover
                cx("absolute top-full right-0 z-10 mt-1 rounded-control bg-surface px-0.5 shadow-hairline before:absolute before:inset-x-0 before:-top-1 before:h-1",
                  moreAnchor ? "pointer-events-auto" : "pointer-events-none group-hover/msg:pointer-events-auto focus-within:pointer-events-auto")
              : "absolute right-full bottom-0.5 mr-1.5"
            : "absolute top-2 right-2 rounded-[8px] bg-surface px-0.5 shadow-hairline",
        )}
      >
        {side && ts && !latest && <span className="mr-1 text-[12px] whitespace-nowrap text-ink-3 tabular-nums">{clock(ts)}</span>}
        {actions
          .filter((a) => !(side && (a.key === "forward" || a.key === "context")))
          .map((a) => {
            const isCopy = a.key === "copy";
            return (
              <button
                key={a.key}
                type="button"
                aria-label={isCopy ? (isUser ? t("chat-messageactions.copy_message") : t("chat-messageactions.copy_reply")) : a.label}
                title={isCopy && copied ? t("lib-terminal-clipboard.copied") : a.label}
                onClick={isCopy ? triggerCopy : a.onSelect}
                className={cx(
                  "flex size-6 items-center justify-center rounded-[6px] transition-colors hover:bg-hover-2",
                  isCopy && copied ? "text-green" : "text-ink-3 hover:text-ink-2",
                )}
              >
                <Icon name={isCopy && copied ? "check" : a.icon} size={14} />
              </button>
            );
          })}
        {!side && !isUser && (
          <button
            type="button"
            aria-label={t("chat-messageactions.scroll_to_top")}
            title={t("chat-messageactions.scroll_to_top")}
            onClick={scrollToTop}
            className="flex size-6 items-center justify-center rounded-[6px] text-ink-3 transition-colors hover:bg-hover-2 hover:text-ink-2"
          >
            <Icon name="arrowUp" size={14} />
          </button>
        )}
        {hasMore && (
          <button
            type="button"
            aria-label={t("chat-messageactions.more")}
            title={t("chat-messageactions.more")}
            aria-haspopup="menu"
            aria-expanded={Boolean(moreAnchor)}
            onClick={(e) => setMenu(moreAnchor ? null : { anchor: e.currentTarget, more: true })}
            className={cx("flex size-6 items-center justify-center rounded-[6px] text-ink-3 transition-colors hover:bg-hover-2 hover:text-ink-2", moreAnchor && "bg-hover-2 text-ink-2")}
          >
            <Icon name="more" size={14} />
          </button>
        )}
      </div>
      )}
      {interactive && touch && bar && !picking && (
        <div data-reply-touch-bar className="mt-1 flex h-6 items-center gap-5">
          <button type="button" aria-label={t("chat-messageactions.copy_reply")} title={t("chat-messageactions.copy")} onClick={() => { const v = shownText(); if (typeof v === "string") void copyText(v); else void v.then((r) => copyText(r)); }} className="touch-hit flex size-6 items-center justify-center rounded-[6px] text-ink-3">
            <Icon name="copy" size={14} />
          </button>
          {translateButton && <ReplyTranslationButton translation={translation} touch />}
          <button
            type="button"
            aria-label={t("chat-messageactions.more")}
            title={t("chat-messageactions.more")}
            aria-haspopup="menu"
            aria-expanded={Boolean(menu)}
            onClick={(e) => (menu ? close() : setMenu({ anchor: e.currentTarget }))}
            className="touch-hit flex size-6 items-center justify-center rounded-[6px] text-ink-3"
          >
            <Icon name="more" size={14} />
          </button>
          {pinned && ts && <span data-latest-time className="-ml-3 text-[12px] whitespace-nowrap text-ink-3 tabular-nums">{clock(ts)}</span>}
          {usage && (
            <Suspense fallback={null}>
              <TurnUsage usage={usage} ms={usageMs} ttftMs={ttftMs} persona={chat?.assistant} touch />
            </Suspense>
          )}
        </div>
      )}
      {interactive && menu && !picking && <MessageMenu
        anchor={menu.anchor} onClose={close} primary={actions} more={menu.more}
        itemId={itemId} text={text} ts={ts} star={starAvailable ? starSource : undefined} pin={pinSource} loadStar={completeText} rewindText={editText ?? text} messageId={messageId} isUser={isUser} onDelete={onDelete} pick={pick}
        beforeCompact={userMessage?.beforeCompact} retiredSegment={userMessage?.retiredSegment} imageOnly={imageOnly} inPlaceEdit={inPlaceEdit}
        onSelectText={() => setSelecting(true)}
      />}
      {interactive && <SelectMessageText open={selecting} onClose={() => setSelecting(false)} text={text} load={completeText} />}
    </div>
  );
}
