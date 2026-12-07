import { storeValue } from "../lib/compatibility";
import { api, errorText } from "../lib/api";
// The Persona tab: the headless assistant on the hub's machine (docs/assistant/assistant.md). `/` (and the old `/persona`) is the main
// conversation, `/persona/<id>` one of them, `/persona/new` a new one-off conversation. With no main conversation yet, the first
// message on `/` starts it.
import { lazy, Suspense, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { MentionSource } from "./chat/ComposerPanel";
import { startConversation, type StartRetry } from "../lib/assistant-start";
import { feedCacheScope, mainConversationMachine, readFeedCache } from "../lib/feed-cache";
import { openFirstScreenGate, startFirstScreenItemsCap } from "../lib/first-screen-gate";
import { startOfDay } from "../lib/feed";
import { uuid } from "../lib/format";
import { codedFailure, helpTopic, passesBySelf, refreshReadiness, type CodedFailure } from "../lib/readiness";
import { conversationPage, spacePage } from "../lib/conversation-page";
import { healthModuleOff, healthReadOnly } from "../lib/health-archive";
import { navigate } from "../lib/router";
import { stripBase } from "../lib/base";
import { sendLinkText } from "../lib/drafts";
import { LINK_TEXT_MAX, LINK_TEXT_PAGE, linkTextParam, readLinkText, withoutLinkText } from "../lib/link-text";
import { hubHas, refreshAssistant, useStore } from "../lib/store";
import { effectiveLauncher, NEW_CONVERSATION, pickedExecutionRoute, pickedEffort, pickedLauncher, pickedModel, pickedServiceTier, pickedStartMachine, pickEffort, pickLauncher, pickServiceTier, pickStartMachine, usePickedLauncher, usePickedStartMachine } from "../lib/assistant-chat";
import { ASSISTANT_START_SERVICE_TIER_FEATURE } from "../lib/assistant-models";
import { adoptedConversation, noteSent, outboxMessage } from "../lib/outbox";
import { CLEAR_MAIN_FEATURE, isClearCommand, mainCommands, useMainCleared } from "../lib/main-clear";
import { cx, EASE, IconButton, Loading, toast } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { warmMarkdown } from "../ui/MarkdownOnDemand";
import { whenIdle } from "../ui/stream/idle";
import { ChatView, Header } from "./chat/ChatView";
import { MainRotationNotice } from "./assistant/MainRotationNotice";
import { MainRuntimeSlot } from "./assistant/MainRuntimeSlot";
import { UserBubble } from "./chat/SegmentView";
import { Composer, type Outgoing } from "./chat/Composer";
import { AssistantModelPill } from "./chat/ModelPill";
import { PersonaAvatar, usePersona } from "./assistant/Persona";
import { ChatOnlyNote, FailureCard, ReadinessCard, useReadinessGate } from "./assistant/Readiness";
import { DayLine } from "./assistant/Tasks";
import { ShellHeaderSlots, ShellSwitch } from "./ShellSwitch";
import { StartSessionButton } from "./StartSessionButton";
import { conversationTitle } from "./assistant/conversations";
import { t } from "../i18n";
import { useAssistantTitle, useShownOffline } from "./ManagerParts";
import { chosenManager, defaultManager, noteConversation, noteRoutedConversation, ownerHeaders, sameManager, shownManager, useShownManager } from "../lib/manager-choice";
import { rosterMain, useRoster } from "../lib/managers";
import type { AssistantInfo, Session } from "../lib/types";

/** Every computer's tokens a day under the things to ask (#9506): a lazy chunk, not on the first screen. */
const TokenCalendar = lazy(() => import("./assistant/TokenCalendar"));
const LoadFailed = lazy(() => import("./assistant/AssistantLoadFailed"));

/** The example questions of a hub without readiness (its `suggestions` replace them, docs/assistant/onboarding.md 4.7). */
const SUGGESTIONS = [t("personaassistant.suggestion_meetings"), t("personaassistant.suggestion_agents"), t("personaassistant.suggestion_lark"), t("personaassistant.suggestion_projects")];

const starting = new Set<string>();

/** How long a start may take before the page says it is still at it (#1697). */
export const SLOW_START_MS = 8000;
/** The input box's move between the page's middle and the bottom, and the conversation coming in (#1697). */
const MOVE_MS = 220;
const NO_SESSIONS: never[] = [];
const noop = () => {};

// @ in a new conversation: other sessions as context; no chat yet, so no files it touched (typed / and ~ paths still browse)

/** What a conversation's address says of it (lib/conversation-page.ts): the computer it runs on, its manager when
 *  another than the default. */
export interface RoutedConversation {
  mid?: string;
  manager?: string;
}

/** Where a conversation runs that is not (known to be) the current assistant's own: `machine` "" when only its manager
 *  is known (its assistant's computer is read then), `other` whether it is another assistant's than the current one. */
export interface ConversationHome {
  machine: string;
  other: boolean;
}

/**
 * Where conversation sid runs (opened from an inbox item's hand-off, a link, the palette, a to-do's origin, or a reload of
 * any of these), or null for the current assistant's own, on its computer: its own list has it, or nothing says
 * otherwise. Else the row the hub gave for it (the exact lookup ChatView makes puts it in the store; a hub with the
 * paged list pushes no rows), a hand-off this tab made (lib/outbox.ts adoptConversation), and last what its address
 * names (`?machine=`, `?manager=`): what this tab noted is gone after a reload or in a new tab, the address is not.
 */
export function conversationHome(sid: string, shown: string, assistant: AssistantInfo | null, sessions: Record<string, Session[]>, routed: RoutedConversation = {}): ConversationHome | null {
  if (assistant && (assistant.main === sid || assistant.conversations.some((c) => c.session_id === sid))) return null;
  for (const list of Object.values(sessions)) {
    const s = list.find((x) => x.session_id === sid);
    if (s) return { machine: s.machine_id, other: !sameManager(s.manager, shown) };
  }
  const adopted = adoptedConversation(sid);
  if (adopted) return { machine: adopted.machine, other: !sameManager(adopted.manager, shown) };
  if (routed.mid) return { machine: routed.mid, other: !sameManager(routed.manager, shown) };
  if (routed.manager && !sameManager(routed.manager, shown)) return { machine: "", other: true };
  return null;
}

// The computer each manager's assistant runs on, read for a conversation whose address names its manager only (a
// to-do's origin): its conversations run there. A failed read is not kept.
const assistantMachines = new Map<string, Promise<string>>();

function assistantMachineOf(manager: string): Promise<string> {
  let read = assistantMachines.get(manager);
  if (!read) {
    read = api<AssistantInfo>("/assistant", { headers: ownerHeaders(manager) }).then((a) => a.machine_id || Promise.reject(new Error(t("chat-chatview.session_gone"))));
    read.catch(() => assistantMachines.delete(manager));
    assistantMachines.set(manager, read);
  }
  return read;
}

/** manager's assistant computer once read ("" meanwhile, or with none to read), or why it could not be read. */
function useAssistantMachine(manager: string | undefined): { machine: string; error: string } {
  const [state, setState] = useState<{ manager: string; machine: string; error: string }>({ manager: "", machine: "", error: "" });
  useEffect(() => {
    if (!manager) return;
    let live = true;
    assistantMachineOf(manager).then(
      (machine) => live && setState({ manager, machine, error: "" }),
      (e) => live && setState({ manager, machine: "", error: errorText(e) }),
    );
    return () => void (live = false);
  }, [manager]);
  return manager && state.manager === manager ? state : { machine: "", error: "" };
}

/** Applies the address's `text` (lib/link-text.ts) to the box with this draft key once, then takes it off the address
 *  so a reload or Back does not fill the box again. It only fills the box: nothing is sent. */
function useLinkText(key: string | null) {
  const raw = typeof location !== "undefined" && LINK_TEXT_PAGE.test(stripBase(location.pathname)) ? linkTextParam(location.search) : null;
  useEffect(() => {
    if (raw === null || key === null) return;
    navigate(withoutLinkText(stripBase(location.pathname), location.search), true);
    const link = readLinkText(raw);
    if (!link) return;
    if ("tooLong" in link) {
      toast(t("chat-composer.link_text_too_long", { max: LINK_TEXT_MAX }), "error");
      return;
    }
    if (sendLinkText(key, link.text)) toast(t("chat-composer.link_text_added"), "ok");
  }, [raw, key]);
}

export function PersonaAssistant({ sid, fresh, routed, at, onToggleSidebar }: { sid?: string; fresh?: boolean; routed?: RoutedConversation; at?: string; onToggleSidebar: () => void }) {
  const assistant = useStore((s) => s.assistant);
  const assistantError = useStore((s) => s.assistantError);
  const loaded = useStore((s) => s.loaded);
  // another assistant's conversation opens as itself, on its own computer, and the current assistant stays
  // (docs/assistant/managers.md "Clients")
  const shown = useShownManager();
  const routedMid = routed?.mid;
  const routedManager = routed?.manager;
  // the address's manager, for the plan and briefing requests when no row says better (conversationHeaders)
  useEffect(() => {
    if (!sid || !routedManager) return;
    noteRoutedConversation(sid, routedManager);
    return () => noteRoutedConversation(sid, undefined);
  }, [sid, routedManager]);
  const home = useStore((s) => {
    const h = sid && !fresh ? conversationHome(sid, shown, s.assistant, s.sessions, { mid: routedMid, manager: routedManager }) : null;
    return h ? `${h.other ? 1 : 0}${h.machine}` : "";
  });
  const homeOther = home.startsWith("1");
  const homeMachine = home.slice(1);
  // named by its manager only: that manager's assistant computer
  const read = useAssistantMachine(home && !homeMachine ? routedManager : undefined);
  // the shown manager offline (with several, ManagerParts): its history stays, nothing goes; another's conversation
  // says its own (ChatView, by the session's manager)
  const shownOffline = useShownOffline();
  const offline = homeOther ? null : shownOffline;
  const scope = feedCacheScope();
  const manager = chosenManager() ?? "";
  // A reloaded conversation link needs its machine before the socket reconnects, so its saved outbox can appear.
  useEffect(() => {
    if (sid && !fresh && !assistant && !assistantError) void refreshAssistant({ coalesce: true }).catch(() => {});
  }, [sid, fresh, assistant, assistantError, manager]);
  // A stored Health conversation whose module is off is the read-only archive, not this writer chat: a `/persona/<id>`
  // link (a starred message's `?at=` one included) moves there once the session list says it is Health's, target kept.
  // With the module on the selector does no scanning. Off, summary rows count too (a paged hub lists a conversation
  // only there), and before the first list arrives a cold start waits instead of mounting the writer chat.
  const healthArchive = useStore((s) => {
    if (!sid || fresh || !healthModuleOff()) return "";
    let row: Session | undefined;
    for (const list of Object.values(s.sessions)) {
      row = list.find((x) => x.session_id === sid);
      if (row) break;
    }
    row ??= s.sessionSummaries.find((x) => x.session_id === sid) ?? s.assistant?.conversations.find((x) => x.session_id === sid);
    if (row?.assistant && row.space && healthReadOnly(row.space)) return row.space;
    return !row && !s.loaded && healthModuleOff(true) ? "wait" : "";
  });
  useEffect(() => {
    if (healthArchive && healthArchive !== "wait" && sid) navigate(spacePage(healthArchive, sid, at), true);
  }, [healthArchive, sid, at]);
  const cached = useMemo(() => {
    if (sid || fresh || assistant) return null;
    const page = readFeedCache(scope);
    return page && (page.manager ?? "") === manager ? page : null;
  }, [scope, manager, sid, fresh, assistant]);
  const roster = useRoster();
  const hinted = !sid && !fresh && !assistant && !cached ? rosterMain(roster, manager) : null;
  const main = assistant?.main ?? cached?.sessionID ?? hinted?.sessionID;
  // this tab cleared the main conversation's context (/clear, lib/main-clear.ts): until the next one starts, its page
  // keeps the conversation's layout
  const cleared = useMainCleared(manager);
  const ownConvMachine = sid ? assistant?.conversations.find((c) => c.session_id === sid)?.machine_id : undefined;
  const machine = home ? homeMachine || read.machine : ((sid && sid !== main ? (ownConvMachine || assistant?.machine_id) : mainConversationMachine(assistant)) ?? cached?.machineID ?? hinted?.machineID);
  const id = sid ?? main;
  const mainPage = !fresh && !sid;
  const waitingForAssistant = !loaded && !assistant && !assistantError;
  // Start the renderer while the hub is still resolving the main conversation and its first messages.
  useEffect(() => {
    if (import.meta.env.PROD && mainPage) return whenIdle(warmMarkdown);
  }, [mainPage]);

  useEffect(() => {
    if (mainPage && !id && !waitingForAssistant) openFirstScreenGate();
  }, [mainPage, id, waitingForAssistant]);
  // a link's prefilled text (?text=, lib/link-text.ts) goes to the box this page shows, once it is on screen: the
  // conversation's, or the new-conversation box when there is none yet
  const linkKey = healthArchive ? null
    : fresh ? "persona-new"
    : id ? (machine ? `${machine}/${id}` : null)
    : waitingForAssistant || (!sid && assistantError && !assistant && !offline) ? null
    : "persona-new";
  useLinkText(linkKey);
  if (healthArchive) return <Centered><Loading /></Centered>;
  if (fresh) return <Starter onToggleSidebar={onToggleSidebar} />;
  if (id) {
    if (home && !machine) {
      // another assistant's, its computer being read
      return <Centered>{read.error ? <p className="px-6 text-center text-[13px] text-ink-2">{read.error}</p> : <Loading />}</Centered>;
    }
    if (!machine) {
      // an offline manager's read fails as expected: its page says so (Starter) rather than offering Retry
      if (assistantError && !offline) return <AssistantLoadFailed error={assistantError} onToggleSidebar={onToggleSidebar} />;
      return <Centered><Loading /></Centered>;
    }
    // the main conversation is the phone's assistant page: "Assistant | Agents" in its top bar (ChatView's `topCenter`, narrow only)
    const topCenter = id === main ? <ShellSwitch page="assistant" /> : undefined;
    // keyed by the conversation, not its computer: the cached first view's computer giving way to the hub's answer is the
    // same chat, and a new key would take the typing person's words, pictures and focus with the old page (#11237)
    return (
      <ChatView
        key={`${scope}/${manager}/${id}`}
        mid={machine}
        sid={id}
        assistant
        assistantManager={homeOther ? routedManager ?? defaultManager() : shown}
        starting={starting.has(id)}
        onToggleSidebar={onToggleSidebar}
        topCenter={topCenter}
        mainCache={id === main && scope ? { scope, manager } : undefined}
        onNewestItemsRequested={mainPage ? startFirstScreenItemsCap : undefined}
        onFirstItemsRead={mainPage ? openFirstScreenGate : undefined}
        refreshError={id === main ? assistantError ?? undefined : undefined}
        onRefresh={id === main ? () => void refreshAssistant().catch(() => {}) : undefined}
        offline={offline?.composer}
        landAt={at}
      />
    );
  }
  if (waitingForAssistant) return <Centered><Loading /></Centered>;
  if (!sid && assistantError && !assistant && !offline) {
    return <AssistantLoadFailed error={assistantError} onToggleSidebar={onToggleSidebar} />;
  }
  return <Starter main cleared={cleared} onToggleSidebar={onToggleSidebar} />;
}

function AssistantLoadFailed(props: { error: string; onToggleSidebar: () => void }) {
  return <Suspense fallback={<Centered><Loading /></Centered>}><LoadFailed {...props} /></Suspense>;
}

function Centered({ children }: { children: React.ReactNode }) {
  return <div className="flex h-full items-center justify-center">{children}</div>;
}

/** A new conversation's page: the centered box with the example questions, or, for the main conversation this tab just
 *  cleared (`cleared`, as Cindy's /clear leaves an empty chat), the conversation's own layout with nothing in it yet. */
function Starter({ main, cleared, onToggleSidebar }: { main?: boolean; cleared?: boolean; onToggleSidebar: () => void }) {
  const assistant = useStore((s) => s.assistant);
  const manager = useShownManager();
  const selectedLauncher = usePickedLauncher(NEW_CONVERSATION);
  const mention = useMemo<MentionSource>(() => ({ self: "persona-new", files: () => [], workspaces: true, repositories: manager,
    skills: { manager, launcher: selectedLauncher, environment: assistant?.launcher ?? "" },
  }), [manager, selectedLauncher, assistant?.launcher]);
  const persona = usePersona();
  const [seed, setSeed] = useState(0);

  const gate = useReadinessGate();
  const [failure, setFailure] = useState<CodedFailure | null>(null);
  // the message whose start produced the card: a transient reconnect/restart failure offers a one-tap retry that
  // re-sends the exact Outgoing (text + images) instead of asking the user to press send again (#19177 web follow-up)
  const [failedOut, setFailedOut] = useState<Outgoing | null>(null);
  const [retryingFailure, setRetryingFailure] = useState(false);
  const offline = useShownOffline();
  const mainTitle = useAssistantTitle();
  // the first message while its start is on its way (#1697): the page is the conversation's already, the message at its
  // top and "Preparing" under it, the box at the bottom, so nothing moves when the conversation itself takes over
  const startRetry = useRef<StartRetry["current"]>(null);
  const [sending, setSending] = useState<{ out: Outgoing; launcher: string; at: number } | null>(null);
  const slow = useSlowStart(Boolean(sending));
  // the conversation's layout (its header, the box docked at the bottom): while the first message's start is on its
  // way, and in place of the main conversation just cleared, so nothing moves when it empties or when it starts again
  const docked = Boolean(sending) || Boolean(main && (cleared || assistant?.main_rotated_from));
  // /clear on the main conversation's page while there is none: nothing to clear, and never its first message
  const clearable = useStore((s) => Boolean(main) && hubHas(s.features, CLEAR_MAIN_FEATURE));
  const startServiceTier = useStore((s) => hubHas(s.features, ASSISTANT_START_SERVICE_TIER_FEATURE));
  const commands = useMemo(() => (clearable && docked ? mainCommands() : []), [clearable, docked]);
  // the box is the same element in both layouts (a refused start gets its words and pictures back in it): it moves
  const box = useRef<HTMLDivElement>(null);
  const boxFrom = useRef<number | null>(null);
  const moveBox = (next: typeof sending) => {
    boxFrom.current = box.current?.getBoundingClientRect().top ?? null;
    setSending(next);
  };
  useLayoutEffect(() => {
    const el = box.current;
    const from = boxFrom.current;
    boxFrom.current = null;
    if (!el || from === null || typeof el.animate !== "function" || matchMedia?.("(prefers-reduced-motion: reduce)").matches) return;
    const dy = from - el.getBoundingClientRect().top;
    if (Math.abs(dy) > 1) el.animate([{ transform: `translateY(${dy}px)` }, { transform: "none" }], { duration: MOVE_MS, easing: EASE });
  }, [sending]);

  const start = async (out: Outgoing): Promise<boolean> => {
    if (clearable && isClearCommand(out.text, out.images.length)) return true;
    setFailure(null);
    setFailedOut(null);
    moveBox({ out, launcher: effectiveLauncher({ isNew: true, picked: pickedLauncher(NEW_CONVERSATION), config: assistant?.launcher }), at: Date.now() });
    const sent = await startOnce(out);
    // started: the page moves to the conversation, where the message is; refused: back to this page, its words in the box
    if (!sent) moveBox(null);
    return sent;
  };

  // Explicit Retry on a transient reconnect/restart card: re-run the same Outgoing through start(), which clears the
  // card and the docked box state and issues a fresh op id. The button is busy while the new start is in flight.
  const retryFailedStart = async () => {
    const out = failedOut;
    if (!out || retryingFailure) return;
    setRetryingFailure(true);
    try {
      await start(out);
    } finally {
      setRetryingFailure(false);
    }
  };

  const startOnce = async (out: Outgoing): Promise<boolean> => {
    // what the model pill picked for this new chat (#5033): launcher, model, effort and native speed stay independent
    const launcher = pickedLauncher(NEW_CONVERSATION);
    const route = pickedExecutionRoute(NEW_CONVERSATION);
    const targetMachine = !main ? pickedStartMachine() : undefined;
    const machine_id = targetMachine && targetMachine !== assistant?.machine_id ? targetMachine : undefined;
    // written for the manager shown now: its retries go there even if the switcher moves meanwhile
    const chosen = chosenManager() ?? undefined;
    const body = { ...route, prompt: out.text, images: out.images.length ? out.images : undefined, launcher, model: launcher || route ? pickedModel(NEW_CONVERSATION) : undefined, effort: pickedEffort(NEW_CONVERSATION), service_tier: startServiceTier && !chosen ? pickedServiceTier() : undefined, ...(machine_id ? { machine_id } : {}), main: main || undefined };
    const headers = ownerHeaders(chosen);
    const from = shownManager();
    // one op id for this message, its quiet retries included (#1382); sent again after a refusal, it gets a new one
    const opId = uuid();
    for (let attempt = 0; ; attempt++) {
      try {
        const r = await startConversation(body, headers, opId, startRetry);
        // its own requests (feed, stop…) go to the manager it started with, whatever the page shows later
        noteConversation(r.session.session_id, chosen);
        starting.add(r.session.session_id);
        // the prompt shows in the conversation at once (it started with it), until its transcript has it
        noteSent(r.session.machine_id, r.session.session_id, out);
        if (launcher || route) pickLauncher(NEW_CONVERSATION, undefined);
        pickEffort(NEW_CONVERSATION, undefined);
        pickServiceTier(undefined);
        pickStartMachine(undefined);
        void refreshAssistant().catch(() => {});
        navigate(conversationPage(r.session.session_id, r.session.machine_id, from, undefined, Boolean(r.session.machine_id && r.session.machine_id !== assistant?.machine_id)));
        return true;
      } catch (e) {
        // the assistant restarting: a few seconds, tried again without a word (docs/assistant/onboarding.md 4.6)
        if (passesBySelf(e) && attempt < 3) {
          await new Promise((done) => setTimeout(done, 2000));
          // the page moved to another manager meanwhile: this one's words stay in the box, nothing goes elsewhere
          if (shownManager() !== from) return false;
          continue;
        }
        // a card, not a toast (4.4); the readiness changed with it, most likely
        const coded = codedFailure(e);
        setFailure(coded);
        setFailedOut(coded?.retryable ? out : null);
        void refreshReadiness({ force: true });
        return false;
      }
    }
  };

  const fill = (text: string) => {
    storeValue("draft:persona-new", text);
    setSeed((x) => x + 1);
  };

  // the hub's example questions when it gives them: a local one opens help here and is not sent (4.4)
  const hubSuggestions = gate.readiness?.suggestions;
  const suggestions: { key: string; title: string; onClick: () => void; hint?: string }[] = hubSuggestions
    ? hubSuggestions.map((x) => ({
        key: x.id,
        title: x.title,
        hint: x.needs?.includes("phone_calendar") ? t("personaassistant.needs_calendar") : undefined,
        onClick: () => (x.local ? gate.help(helpTopic(x.id)) : fill(x.prompt || x.title)),
      }))
    : SUGGESTIONS.map((x) => ({ key: x, title: x, onClick: () => fill(x) }));
  const pickedStartMid = usePickedStartMachine();
  const setup = Boolean(gate.step);
  const mid = (!main && pickedStartMid) || assistant?.machine_id || "";
  return (
    // data-new-conversation: the page the shared sync scenarios start a conversation from (spec/fixtures/sync, #1382)
    <div className="flex h-full flex-col" data-new-conversation>
      {docked ? (
        // the conversation page's own header, as it will read once the conversation is there
        <Header
          title={main ? mainTitle : conversationTitle({ title: "" })}
          machineName=""
          assistant
          main={main}
          siblings={NO_SESSIONS}
          onToggleSidebar={onToggleSidebar}
          onInterrupt={noop}
          topCenter={main ? <ShellSwitch page="assistant" /> : undefined}
          actions={main ? <StartSessionButton compact /> : undefined}
        />
      ) : (
      <header className="flex h-14 shrink-0 items-center gap-2 px-3 sm:px-4">
        {/* a phone's assistant page: "Assistant | Agents" between the same side slots as ChatView's and the Agents page's */}
        {main ? (
          <ShellHeaderSlots page="assistant" onToggleSidebar={onToggleSidebar} end={<><StartSessionButton compact /><IconButton icon="info" label={t("personaassistant.profile")} onClick={() => navigate({ name: "profile" })} /></>} />
        ) : (
          <IconButton icon="sidebar" label={t("personaassistant.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
        )}
        <span className={cx("flex-1", main && "max-lg:hidden")} />
        {main && <StartSessionButton className="max-lg:hidden" />}
        <button type="button" onClick={() => navigate({ name: "profile" })} className={cx("flex h-7 items-center gap-1.5 rounded-[8px] px-2 text-[12px] font-medium whitespace-nowrap text-ink-2 shadow-btn hover:bg-hover hover:text-ink", main && "max-lg:hidden")}>
          <PersonaAvatar size={16} fallback={<Icon name="info" size={13} />} /> {t("personaassistant.profile")}
        </button>
      </header>
      )}
      <MainRuntimeSlot starting={Boolean(main && sending)} />
      {main && <MainRotationNotice manager={manager} />}
      <div className={docked ? "flex min-h-0 flex-1 flex-col" : "flex min-h-0 flex-1 flex-col items-center justify-center overflow-y-auto px-5 pb-[10vh]"}>
        <div className={docked ? "contents" : "w-full max-w-[640px]"} style={docked ? undefined : { animation: `fade-up 450ms ${EASE} backwards` }}>
          {sending ? (
            // the conversation page's middle (ChatView): match ChatView's [data-chat-content] padding and gap so the
            // first bubble stays at the same vertical position when ChatView takes over
            <div className="relative min-h-0 flex-1 overflow-y-auto" data-start-pending>
              <div className="mx-auto flex w-full max-w-[880px] flex-col gap-3.5 px-5 pt-7 pb-10 sm:px-8" style={main && cleared ? undefined : { animation: `fade-up ${MOVE_MS}ms ${EASE} ${MOVE_MS / 2}ms both` }}>
                {/* what the conversation page opens with, before and after its transcript comes (ChatView's `opening`) */}
                <div className="text-center text-[11.5px] text-ink-3">{t("chat-chatview.chat_start")}</div>
                <DayLine date={startOfDay(sending.at)} />
                <div className="flex flex-col gap-1.5">
                  <UserBubble msg={outboxMessage({ id: "starting", text: sending.out.text, images: sending.out.images, at: sending.at, state: "sending" })} mid={mid} sid="" sendState="sending" starting />
                </div>
                <div className="flex items-center gap-2.5">
                  <Loading label={slow ? t("personaassistant.still_starting", { launcher: sending.launcher }) : t("chat-chatview.preparing")} />
                </div>
              </div>
            </div>
          ) : docked ? (
            // The main conversation's empty layout after a clear or an automatic rotation.
            <div className="min-h-0 flex-1" data-main-cleared={cleared || undefined} />
          ) : (
          <div className="mb-6 flex flex-col items-center text-center">
            <PersonaAvatar
              size={56}
              className="mb-4 shadow-raised"
              fallback={
                <span className="mb-4 flex size-11 items-center justify-center rounded-[12px] bg-ink text-surface shadow-raised">
                  <Icon name="spark" size={20} />
                </span>
              }
            />
            <h1 className="text-[22px] font-semibold tracking-tight text-ink">{t("personaassistant.empty_title")}</h1>
            <p className="mt-1.5 text-[13px] text-ink-2">
              {/* no computers named: the calendar under the questions took their place (#9506) */}
              {offline ? offline.body : setup ? t("personaassistant.empty_body_setup") : t("personaassistant.empty_body")}
            </p>
          </div>
          )}
          {/* files go to the assistant's machine, as in its conversations (iOS StarterComposer) */}
          {!sending && (gate.step || failure || gate.readiness?.mode === "chat_only") && (
            <div className={cx("mb-2.5 flex flex-col gap-2", docked && "mx-auto w-full max-w-[880px] px-4 sm:px-7")}>
              {failure ? <FailureCard failure={failure} onClose={() => { setFailure(null); setFailedOut(null); }} onHelp={gate.help} onConfirm={gate.confirm} onRetry={retryFailedStart} retrying={retryingFailure} /> : <ReadinessCard gate={gate} />}
              <ChatOnlyNote gate={gate} />
            </div>
          )}
          {gate.dialog}
          {/* the box: in the page's middle, or docked at the bottom as the conversation's (ChatView's dock) while the start is on its way */}
          <div ref={box} className={docked ? "mx-auto flex w-full max-w-[880px] flex-col justify-end gap-2 px-4 pb-4 sm:px-7 [@media(max-height:500px)]:pb-2" : undefined}>
            <Composer key={seed} blocked={offline ? undefined : gate.blocked} disabled={Boolean(offline) || Boolean(sending)} draftKey="persona-new" placeholder={offline ? offline.composer : t("personaassistant.ask_placeholder", { name: persona.name })} machineId={mid || undefined} mention={mention} onSend={start} autoFocus commands={commands} trailing={assistant && !sending ? <AssistantModelPill mainStart={main} /> : undefined} />
          </div>
          {!docked && (
          <div className="mt-4 grid grid-cols-1 gap-1.5 sm:grid-cols-2">
            {/* an offline manager takes nothing: no questions to fill in */}
            {!offline && suggestions.map((x, i) => (
              <button
                key={x.key}
                type="button"
                onClick={x.onClick}
                title={x.hint}
                className="flex items-center gap-2 rounded-[10px] px-3 py-2 text-left text-[12.5px] text-ink-2 shadow-hairline transition-colors hover:bg-hover hover:text-ink"
                style={{ animation: `fade-up 380ms ${EASE} ${120 + i * 60}ms both` }}
              >
                <Icon name={hubSuggestions?.[i]?.local ? "info" : "chevronRight"} size={12} stroke={2.2} className="shrink-0 text-ink-3" />
                <span className="min-w-0 flex-1 truncate">{x.title}</span>
                {x.hint && <span className="shrink-0 text-[11px] whitespace-nowrap text-ink-3">{x.hint}</span>}
              </button>
            ))}
          </div>
          )}
          {!docked && !offline && !setup && !sending && (
            <Suspense fallback={null}>
              <TokenCalendar />
            </Suspense>
          )}
        </div>
      </div>
    </div>
  );
}

/** True once a start has taken SLOW_START_MS: "Preparing" gives way to "Still starting claude…" so it doesn't look stuck. */
function useSlowStart(on: boolean): boolean {
  const [slow, setSlow] = useState(false);
  useEffect(() => {
    setSlow(false);
    if (!on) return;
    const timer = setTimeout(() => setSlow(true), SLOW_START_MS);
    return () => clearTimeout(timer);
  }, [on]);
  return slow;
}
