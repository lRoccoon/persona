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
import { MESSAGE_REACT, projectMessageReactions } from "../../chat/message-reaction-placements";
import { lazy, Suspense, useContext, useEffect, useRef, useState } from "react";
import { withUse, wrapUseItem } from "../../../lib/ui-placement-activation";
import { t } from "../../../i18n";
import { clock } from "../../../lib/format";
import { sendDraft, type QuotedTask } from "../../../lib/drafts";
import type { ForwardPick } from "../../../lib/forward";
import { useDirectionOutlineLab } from "../../../lib/labs";
import { addContext, newContext } from "../../../lib/links";
import { useReactionCanWrite } from "../../../lib/message-reactions";
import type { StarOrigin } from "../../../lib/starred-rows";
import type { MessagePinSource } from "../../../lib/message-pins";
import type { UserMessage } from "../../../lib/turns";
import type { Item } from "../../../lib/types";
import { footerIDs, indexFooterActions, useMessageFooter, type MessageActionKey } from "./message-action-model";
import { showsTurnUsage } from "./message-display-mode";
import { copyText, cx, type MenuItem } from "../../../ui/atoms";
import { Icon, type IconName } from "../../../ui/icons";
import { NO_HOVER, useMedia } from "../../../ui/media-query";
import { scrollBehavior } from "../../../ui/stream/motion";
import { useChatActions, type ChatActions } from "../../chat/chat-actions";
import { messageMoreVisibility, type MessageFooterEntryID } from "../../chat/message-footer-placements";
import { useMessageOutlineDirection } from "../../chat/message-outline-eligibility";
import { MESSAGE_ADD_TO_OUTLINE, projectMessageOutline } from "../../chat/message-outline-placements";
import { pickParts } from "../../chat/picking-parts";
import { LatestReplyId, useIsLatestMessage } from "../../chat/latest-message-time";
import { offersTranslation, useReplyTranslation, type ReplyTranslationSource } from "../../../lib/reply-translation";
import { loadTranslationView } from "../../chat/reply-translation-view";
import { ReplyCardContext, type ReplyCard } from "../../chat/reply-card";
import { MarkdownOverride } from "../../../ui/markdown-context";
import { lazyDialog, lazyOverlay } from "../../LazyOverlay";

// Keep the reply controls in a separate chunk, with a reserved row while they load under a finished reply.
let replyControls: typeof import("./ReplyBar") | undefined;
const replyBar = () => import("./ReplyBar").then((module) => (replyControls = module));
const StarAvailability = lazy(() => replyBar().then((m) => ({ default: m.StarAvailability })));
const MessageMarks = lazy(() => replyBar().then((m) => ({ default: m.MessageMarks })));
const ReplyBar = lazy(() => replyBar().then((m) => ({ default: m.ReplyBar })));
const TouchReplyBar = lazy(() => replyBar().then((m) => ({ default: m.TouchReplyBar })));
const SideBarExtraButton = lazy(() => replyBar().then((m) => ({ default: m.SideBarExtraButton })));
const SelectMessageText = lazyDialog(() => replyBar().then((m) => m.SelectMessageText));
const MessageMenu = lazyOverlay(() => replyBar().then((m) => m.MessageMenu));
// A reply's translation in place of it, and what is said under it, with the translation code: loaded once one is
// asked for. Bilingual draws through the reply's own Markdown (MarkdownOverride), which stays mounted.
const ReplyTranslationView = lazy(loadTranslationView);
const ReplyTranslationStatus = lazy(() => loadTranslationView().then((m) => ({ default: m.ReplyTranslationStatus })));
// "+ Add to outline" (#38708, `core/message.add-to-outline`, hidden until placed): its code loads once it is placed.
const MessageReactionForm = lazy(() => import("../../chat/MessageReactions").then(m => ({ default: m.MessageReactionForm })));
const MessageOutlineSlot = lazy(() => import("../../chat/MessageOutlineSlot").then((m) => ({ default: m.MessageOutlineSlot })));


/** The actions of one message; empty when there is nothing to act on. */
export interface Action extends Pick<MenuItem, "hint" | "disabled" | "danger" | "confirm" | "inline" | "children"> {
  key: MessageActionKey;
  /** The footer placement a projected-only action is the face of. */
  placementId?: MessageFooterEntryID;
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
  copy: () => Promise<boolean>,
  isUser: boolean,
  ts: string | undefined,
  task: QuotedTask | undefined,
  forward?: ForwardPick,
  editText?: string,
  editMeta?: { messageId?: string; userMessage?: UserMessage; images?: Item[]; imageOnly?: boolean },
  loadFull?: () => Promise<string>,
): { actions: Action[]; inPlaceEdit: boolean } {
  if (editMeta?.imageOnly || !text.trim()) return { actions: [], inPlaceEdit: false };
  const out: Action[] = [
    // copy action bound by the message footer
    {
      key: "copy", label: t("chat-messageactions.copy"), icon: "copy",
      onSelect: copy,
    },
  ];
  if (chat?.canCompose) {
    out.push(
      // quote action bound by the message footer
      { key: "quote", label: t("chat-messageactions.quote"), icon: "quote", onSelect: () => runWithText(text, loadFull, (value) => sendDraft(chat.draftKey, { type: "quote", text: value, from: isUser ? t("chat-messageactions.me") : chat.speaker, ts, task })) },
    );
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
    out.push(
      // the message menu owns edits to the current message
      {
        key: "edit",
        label: t(inPlaceEdit ? "chat-messageactions.edit_in_place" : "chat-messageactions.edit"),
        icon: "pencil",
        onSelect: inPlaceEdit
          ? () => chat.inPlaceEdit?.start(um ?? { id: editMeta!.messageId!, text, images: editMeta?.images ?? [], contexts: [] }, editText)
          : () => void sendDraft(chat.draftKey, { type: "replace", text: editText ?? text }),
      },
    );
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
  if (send && forward) out.push(
    // forward action bound by the message footer
    { key: "forward", label: t("chat-forward.forward"), icon: "forward", onSelect: () => send(forward) },
  );
  if (chat.canCompose) out.push(
    // uses this message as context from the message menu
    {
      key: "context", label: t("chat-messageactions.use_as_context"), icon: "clip",
      onSelect: () => runWithText(text, loadFull, (value) => addContext(chat.draftKey, newContext("context", title, "", value))),
    },
  );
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
  copyAsMarkdown,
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
  replyModel,
  translationSource,
  translationId,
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
  /** Saved views that render the user's text as Markdown use the same format when copying. */
  copyAsMarkdown?: boolean;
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
  /** With `bar`: the id of the model that wrote the reply (ReplyModel's `answered`), which its cost card names; whether
   *  there is a card is handed to the words (reply-card.ts), whose quiet model label gives way to it (#28697). */
  replyModel?: string;
  /** A hub-paged reply must load all its words before translation, without changing its in-flight identity. */
  translationSource?: ReplyTranslationSource;
  /** The reply as the browser remembers its translation (lib/reply-translation-memory.ts replyTranslationId): one left
   *  showing shows again when the reply is drawn again (its chat opened again, scrolled back into view, the page reloaded). */
  translationId?: string;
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
  const canTranslate = bar && !isUser && Boolean(text.trim());
  const translation = useReplyTranslation(text, translationSource, canTranslate && !disabled ? translationId : undefined);
  // A reply already in the interface language has no Translate button, only Translate in its menus; the button comes
  // back while a translation runs or shows, to stop it or go back to the original (#21695).
  const translateButton = canTranslate && (offersTranslation(textLang) || translation.shown || translation.pending || translation.streaming);
  const completeText = loadFull ?? translationSource?.load;
  // Copy copies what is on screen: the translation while it shows (ReplyTranslationView's copiedText), else full text when paged.
  const shownText = (): string | Promise<string> => (canTranslate && translation.shown && translation.copy?.()) || (completeText ? completeText().catch(() => text) : text);
  const plain = Boolean(isUser && !copyAsMarkdown);
  const copyShown = () => {
    const value = shownText();
    if (plain) return typeof value === "string" ? copyText(value) : value.then((words) => copyText(words));
    return replyControls?.copyMessage(value) ?? replyBar().then(({ copyMessage }) => copyMessage(value), async () => copyText(await value));
  };
  const touch = useMedia(NO_HOVER);
  const footerPlacements = useMessageFooter();
  const translateVisibility = footerPlacements.visibility["core/message.translate"];
  const turnUsageVisible = showsTurnUsage(footerPlacements);
  const showTranslateButton = translateButton && translateVisibility === "pinned";
  const showTranslateInMenu = canTranslate && (translateVisibility === "more" || (translateVisibility === "pinned" && !translateButton));
  // Pinned: a row of its own under the message; More: a row in its menus that opens the form (or the outline).
  const outline = projectMessageOutline(footerPlacements);
  const [outlineOpened, setOutlineOpened] = useState(false);
  const latest = useIsLatestMessage(ts);
  const latestReplyId = useContext(LatestReplyId);
  const forwarded = itemId ?? messageId;
  const pinned = Boolean(forwarded && forwarded === latestReplyId);
  const pick: ForwardPick | undefined = forwarded ? { itemId: forwarded, text, isUser: Boolean(isUser), ts, images, photos } : undefined;
  const chat = useChatActions();
  const [starAvailable, setStarAvailable] = useState<"read" | "write" | null>(null);
  const [copied, setCopied] = useState(false);
  const copyTimer = useRef<number | null>(null);
  const rootRef = useRef<HTMLDivElement>(null);
  const interactive = !disabled;
  const { actions: message, inPlaceEdit } = messageActions(chat, text, copyShown, Boolean(isUser), ts, task, pick, editText, { messageId, userMessage, images, imageOnly }, completeText);
  // A finished reply (`bar`) or your own bubble (`side`) of a Persona conversation, with the ?at= anchor it is opened at.
  const outlineConversation = chat?.source?.sid;
  const outlineAnchor = itemId ?? messageId;
  // The same direction and manager check MessageOutlineSlot makes, so More never offers a row the slot would refuse.
  const outlineDirection = useMessageOutlineDirection(outlineConversation, chat?.sourceManager);
  const directionOutlineOn = useDirectionOutlineLab();
  const canOutline = Boolean(directionOutlineOn && interactive && (bar || side) && !imageOnly && outlineConversation && outlineDirection !== undefined && outlineAnchor && text.trim());
  if (outline.inMenu && canOutline) message.push(
    // add-to-outline action bound by the message footer
    { key: "add-to-outline", placementId: MESSAGE_ADD_TO_OUTLINE, label: t("chat-messageactions.add_to_outline"), icon: "list", onSelect: () => setOutlineOpened(true) },
  );
  const actions = showTranslateInMenu ? [
    message[0],
    // translation row for the projected message action
    {
      key: "translate", label: t(translation.shown ? "chat-messageactions.show_original" : "chat-messageactions.translate"), icon: "translate",
      onSelect: () => {
        if (!translation.entry) void loadTranslationView();
        translation.toggle();
      },
    } satisfies Action,
    ...message.slice(1),
  ] : message;
  // the chat picks messages to forward (#3838): the checkbox over this one, when it is one to forward
  const picker = interactive && chat?.forward ? chat.pick : undefined;
  const picking = Boolean(picker);
  const reactions = projectMessageReactions(footerPlacements);
  const reactionSource = reactions.visible && interactive && !picking && chat?.assistant && !chat.viewingHistory ? starSource : undefined;
  const canWriteReactions = useReactionCanWrite(reactionSource, chat?.history, chat?.sourceManager, Boolean(chat?.canCompose));
  const reactionForm = (menuClose?: () => void) => reactions.visible && reactionSource ? (
    <Suspense fallback={null}>
      <MessageReactionForm placementId={MESSAGE_REACT} source={reactionSource} footer={footerPlacements} menuClose={menuClose} />
    </Suspense>
  ) : undefined;
  // whether the bar's usage has a cost card (TurnUsage), for the words above it: undefined until the bar says
  const [priced, setPriced] = useState<boolean | undefined>(undefined);
  const card: ReplyCard = !(interactive && !picking && bar && usage && turnUsageVisible) ? "none" : priced === undefined ? "pending" : priced ? "card" : "none";
  const PickRow = picker && pick && text.trim() ? pickParts.Row : null;
  // Right-click and the side bar's More are entries to the same overlay, never two menus.
  const [menu, setMenu] = useState<{ anchor: HTMLElement | { x: number; y: number }; more?: boolean } | null>(null);
  const moreAnchor = menu?.more;
  const canFork = Boolean(itemId && chat?.fork && !itemId.startsWith("line") && itemId.includes("#"));
  const canRewindHere = Boolean(isUser && messageId && !chat?.viewingHistory && chat?.rewind && ((editText ?? text).trim() || (imageOnly && chat.rewind.editInPlace)));
  const canSaveAsPrompt = Boolean(isUser && chat?.canCompose && !chat?.viewingHistory && text.trim());
  const canScrollToTop = Boolean(!side && !isUser && corner);
  const canSelectText = Boolean(!imageOnly && text.trim());
  const rawScrollToTop = () => {
    const el = rootRef.current;
    if (!el) return;
    el.scrollIntoView({ behavior: scrollBehavior(), block: "start" });
  };
  const scrollToTop = withUse("core/message.scroll-to-top", rawScrollToTop);
  type SideBarEntry =
    | { kind: "action"; action: Action; placementId?: MessageFooterEntryID }
    | { kind: "extra"; placementId: MessageFooterEntryID };
  const projectSideBar = (): { entries: SideBarEntry[]; overflow: boolean } => {
    if (!footerPlacements.live) {
      const entries = actions
        .filter((a) => !(side && (a.key === "forward" || a.key === "context")))
        .map((action) => ({ kind: "action" as const, action }));
      const overflow = Boolean((starAvailable === "write" && starSource) || (pinSource && canSelectText) || canFork || onDelete ||
        ((side || isUser) && !imageOnly && chat?.canCompose) || (side && !imageOnly && (chat?.forward || chat?.shareImage) && pick) || canRewindHere);
      return { entries, overflow };
    }
    const byId = indexFooterActions(actions);
    if (canScrollToTop) {
      byId.set("core/message.scroll-to-top", {
        key: "scroll-to-top",
        label: t("chat-messageactions.scroll_to_top"),
        icon: "arrowUp",
        onSelect: scrollToTop,
      });
    }
    // Eligibility for the lazy controls is shared by the pinned row and its More trigger.
    const extras: Partial<Record<MessageFooterEntryID, boolean>> = {
      "core/message.share-image": Boolean(chat?.shareImage && pick && canSelectText),
      "core/message.save-as-prompt": canSaveAsPrompt,
      "core/message.pin": Boolean(pinSource && canSelectText),
      "core/message.star": Boolean(starAvailable === "write" && starSource),
      "core/message.fork": canFork,
      "core/message.select-text": canSelectText,
      "core/message.rewind-conversation": canRewindHere,
      "core/message.rewind-code": Boolean(canRewindHere && chat?.rewind && chat.rewind.code !== false && !(chat.rewind.assistant ?? chat.assistant)),
      "core/message.rewind-fork": Boolean(canRewindHere && chat?.draftKey && chat.rewind?.checkpointFork),
      "core/message.delete": Boolean(onDelete),
    };
    const pinnedSide: SideBarEntry[] = [];
    for (const id of footerPlacements.pinned) {
      const action = byId.get(id);
      if (action) pinnedSide.push({ kind: "action", action, placementId: id });
      else if (extras[id]) pinnedSide.push({ kind: "extra", placementId: id });
    }
    const inlineContext = !side && !footerPlacements.adopted.has("core/message.use-as-context");
    const context = byId.get("core/message.use-as-context");
    if (inlineContext && context) pinnedSide.push({ kind: "action", action: context });
    const overflow = footerPlacements.more.some(id =>
      id !== "core/message.translate" && id !== "core/message.select-text" &&
      !(id === "core/message.use-as-context" && inlineContext) && (byId.has(id) || extras[id]))
      || Boolean(extras["core/message.pin"] && messageMoreVisibility(footerPlacements, "core/message.read-side-threads", "side") !== "hidden");
    return { entries: pinnedSide, overflow };
  };
  const { entries: sideBarActions, overflow } = projectSideBar();
  const hasMore = overflow || Boolean(pick && chat?.forward && !chat.pick
    && messageMoreVisibility(footerPlacements, "core/message.pick-for-forward", "side") !== "hidden");
  // Your bubble's hover bar sits to its left; in a narrow window a wide bubble leaves no room there and the bar fell
  // off the screen, its buttons still reached by Tab (audit item 73). Measured when the pointer comes or focus moves in
  // (not for every bubble as the chat opens): with no room, the same buttons sit under the bubble instead, so the one
  // focused stays focused and in sight.
  const barRef = useRef<HTMLDivElement>(null);
  const [below, setBelow] = useState(false);
  const placeBar = (row: HTMLElement) => {
    const bar = barRef.current;
    if (!side || !bar) return;
    if (replyControls) return replyControls.placeSideBar(row, bar, setBelow);
    // Below is safe while the intent-loaded placement code arrives; keep the same focused buttons.
    setBelow(true);
    void replyBar().then(({ placeSideBar }) => placeSideBar(row, bar, setBelow), () => {});
  };
  const press = useRef<{ timer: number; x: number; y: number } | null>(null);
  const opened = useRef(0);

  useEffect(() => () => {
    if (copyTimer.current) clearTimeout(copyTimer.current);
  }, []);

  const triggerCopy = withUse("core/message.copy", async () => {
    const ok = await copyShown();
    if (!ok || !rootRef.current) return;
    setCopied(true);
    if (copyTimer.current) clearTimeout(copyTimer.current);
    copyTimer.current = window.setTimeout(() => setCopied(false), 1500);
  });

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

  if (!actions.length && !sideBarActions.length && !hasMore) return <div className={className}>{children}</div>;

  return (
    <div
      ref={rootRef}
      data-reaction-message={reactionSource ? "" : undefined}
      data-message-overlay={interactive && (menu || selecting) ? "" : undefined}
      className={cx("group/msg", (side || corner || reactionSource || PickRow || (interactive && (starAvailable || Boolean(pinSource)))) && "relative", PickRow && (side ? "isolate" : "isolate pl-7"), className)}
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
          // The Mac shell also offers playback and Finder on the inline video itself.
          const target = e.target as Element;
          if (target.closest?.("a, img, pre") || (window.personaDesktop?.platform === "darwin" && target.closest?.("video"))) return;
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
        <ReplyCardContext.Provider value={card}>
          {interactive && canTranslate && translation.inPlace ? (
            <Suspense fallback={children}>
              <ReplyTranslationView entry={translation.entry!} itemId={itemId} fingerprint={starSource?.fingerprint} />
            </Suspense>
          ) : <MarkdownOverride.Provider value={interactive ? translation.override : null}>{children}</MarkdownOverride.Provider>}
        </ReplyCardContext.Provider>
      </div>
      {reactionForm()}
      {interactive && canTranslate && translation.entry && <Suspense fallback={null}><ReplyTranslationStatus entry={translation.entry} /></Suspense>}
      {interactive && canTranslate && translation.error && <p role="alert" className="mt-1 text-xs text-red">{translation.error}</p>}
      {interactive && canTranslate && translation.notice && <p role="status" className="mt-1 text-xs text-ink-3">{translation.notice}</p>}
      {!interactive || picking ? null : bar ? (
        <Suspense fallback={<div data-reply-bar="loading" className="mt-1.5 hidden h-6 [@media(hover:hover)]:block" />}>
          <ReplyBar text={text} copy={shownText} plain={plain} ts={ts} pinned={pinned} itemId={itemId} isUser={isUser} pick={pick} more={actions} star={starAvailable ? starSource : undefined} pin={pinSource} loadStar={completeText} usage={usage} usageMs={usageMs} ttftMs={ttftMs} persona={chat?.assistant} model={replyModel} onPriced={setPriced} translation={showTranslateButton ? translation : undefined} onSelectText={canSelectText ? () => setSelecting(true) : undefined} onDelete={onDelete} placements={footerPlacements} />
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
        {sideBarActions.map((entry) => {
            if (entry.kind === "extra") {
              return (
                <Suspense key={entry.placementId} fallback={null}>
                  <SideBarExtraButton
                    id={entry.placementId}
                    text={text}
                    ts={ts}
                    itemId={itemId}
                    messageId={messageId}
                    rewindText={editText ?? text}
                    beforeCompact={userMessage?.beforeCompact}
                    retiredSegment={userMessage?.retiredSegment}
                    imageOnly={imageOnly}
                    isUser={isUser}
                    pick={pick}
                    star={starAvailable ? starSource : undefined}
                    pin={pinSource}
                    loadStar={completeText}
                    onDelete={onDelete}
                    onSelectText={canSelectText ? () => setSelecting(true) : undefined}
                  />
                </Suspense>
              );
            }
            const { action: rawAction, placementId } = entry;
            const isCopy = rawAction.key === "copy";
            const useId = placementId ?? footerIDs[rawAction.key as keyof typeof footerIDs];
            const a = !isCopy && useId && rawAction.key !== "scroll-to-top" ? wrapUseItem(useId, rawAction) : rawAction;
            return (
              // renders projected footer actions and native message edits
              <button
                key={a.key}
                type="button"
                data-ui-placement={placementId}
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
        {!footerPlacements.live && !side && !isUser && (
          // returns to the top of the transcript in bundled fallback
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
          // opens overflow for the message actions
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
      {outline.visible && canOutline && !picking && (outline.inline || outlineOpened) && (
        <div className={side ? "flex justify-end" : undefined}>
          <Suspense fallback={null}>
            <MessageOutlineSlot
              placementId={MESSAGE_ADD_TO_OUTLINE}
              conversation={outlineConversation} anchor={outlineAnchor} text={text} manager={chat?.sourceManager}
              opened={outline.inline ? undefined : true} onClose={() => setOutlineOpened(false)}
            >
              {({ inOutline, label, open }) => outline.inline && (
                // the pinned add-to-outline action bound by the message footer
                <button
                  type="button"
                  data-ui-placement={MESSAGE_ADD_TO_OUTLINE}
                  onClick={open}
                  className={cx("rounded-control px-1 py-0.5 text-submeta transition-colors hover:bg-hover", inOutline ? "text-accent" : "text-ink-3 hover:text-ink")}
                >
                  {label}
                </button>
              )}
            </MessageOutlineSlot>
          </Suspense>
        </div>
      )}
      {interactive && touch && bar && !picking && (
        <Suspense fallback={<div className="mt-1 h-6" />}>
          <TouchReplyBar text={text} copy={copyShown} menuOpen={Boolean(menu)} onMore={(anchor) => setMenu(menu ? null : { anchor })}
            ts={pinned ? ts : undefined} itemId={itemId} isUser={isUser} pick={pick} actions={actions} star={starAvailable ? starSource : undefined} pin={pinSource} loadStar={completeText}
            usage={usage} usageMs={usageMs} ttftMs={ttftMs} persona={chat?.assistant} model={replyModel} onPriced={setPriced} translation={showTranslateButton ? translation : undefined}
            onSelectText={canSelectText ? () => setSelecting(true) : undefined} onDelete={onDelete} placements={footerPlacements} />
        </Suspense>
      )}
      {interactive && menu && !picking && <MessageMenu
        reactionPicker={canWriteReactions ? reactionForm(close) : undefined}
        anchor={menu.anchor} onClose={close} primary={actions} more={menu.more}
        itemId={itemId} text={text} ts={ts} star={starAvailable ? starSource : undefined} pin={pinSource} loadStar={completeText} rewindText={editText ?? text} messageId={messageId} isUser={isUser} onDelete={onDelete} pick={pick}
        beforeCompact={userMessage?.beforeCompact} retiredSegment={userMessage?.retiredSegment} imageOnly={imageOnly} inPlaceEdit={inPlaceEdit}
        onSelectText={() => setSelecting(true)}
        onScrollToTop={canScrollToTop ? rawScrollToTop : undefined}
        placements={footerPlacements}
      />}
      {interactive && <SelectMessageText open={selecting} onClose={() => setSelecting(false)} text={text} load={completeText} plain={plain} />}
    </div>
  );
}
