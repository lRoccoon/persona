// What the main conversation still needs, above its composer (docs/assistant/onboarding.md 4.4): the first missing step as a card
// (a title, one line why, one button), the "chat only" note, a refused start or send as a card with the original text under
// "Error details" (4.6), and the help those buttons and the local example questions open in place (ReadinessHelp.tsx, a chunk of
// its own). "Add computer" and "Confirm computer" open the
// machines page's own flow (views/machines/AddComputer.tsx) in place where the hub has it (machines_add, machine_trust).
import { Suspense, useEffect, useState, type ComponentProps } from "react";
import { lazyPage } from "../../lib/lazy-page";
import { canAddComputer, canConfirmComputer, pendingToConfirm } from "../../lib/computer-reads";
import { NEW_CONVERSATION, usePickedLauncher } from "../../lib/assistant-chat";
import { canonicalLauncher } from "../../lib/assistant-models";
import { mainConversationMachine } from "../../lib/feed-cache";
import { requestModelPicker } from "../../lib/model-switch";
import {
  blockingStep, readinessChanged, refreshReadiness, retryWhileBlocked, runAction, sendLabel, stepActions, useReadiness,
  type HelpTopic, type Readiness, type ReadinessStep,
} from "../../lib/readiness";
import { navigate } from "../../lib/router";
import { getSession, getState, useStore } from "../../lib/store";
import { assistantPickerKey } from "../chat/ModelPill";
import type { PendingComputer } from "../machines/AddComputer";
import { lazyDialog, lazyOverlay } from "../LazyOverlay";

// the machines page's dialog loads on its first open, not with the main conversation
const AddComputer = lazyDialog(() => import("../machines/AddComputer").then((m) => m.AddComputer));

/** The help a card's button or a local example question opens (ReadinessHelp.tsx): its chunk loads once something that
 *  opens it is on screen (useReadinessGate, FailureCard), so the tap draws it at once; elsewhere on the first open. */
export const HelpDialog = lazyOverlay(() => import("./ReadinessHelp").then((m) => m.HelpDialog));
/** A blocking step's title (ReadinessCards.tsx): a size with no named twin, declared here where the card was (#20767). */
export const STEP_TITLE = "text-[13.5px] font-semibold text-ink";
export const preloadHelp = () => void HelpDialog.preload().catch(() => {});

// ── the gate ────────────────────────────────────────────

export interface ReadinessGate {
  readiness: Readiness | null;
  /** The step the card shows; null: nothing missing (or a hub without readiness). */
  step: ReadinessStep | null;
  /** The send button's stand-in while a step is missing: its words and what it opens. Nothing is queued (4.4).
   *  `onNudge`: a send was tried anyway (Enter): the card draws the eye to what is missing. */
  blocked?: { label: string; onClick?: () => void; onNudge?: () => void };
  /** How many times a send was tried while blocked: the card replays its nudge on each. */
  nudged: number;
  help: (topic: HelpTopic) => void;
  /** "Confirm computer": the confirm screen of the computer waiting to be confirmed (the machines page on an older hub). */
  confirm: () => void;
  /** "Try it" is running (the hub gives it up to PROBE_HUB_MS: the one-word check, then the self-check). */
  probing: boolean;
  /** The last "Try it" got no answer: why ("" none). It stands in for the try's result. */
  probeError: string;
  /** Another model was picked for the main chat since its model step said it can't run that one: "Try it" leads (stepActions). */
  picked?: boolean;
  /** "Choose another model": opens the main chat's own model panel; false when it has none (runAction then opens Settings › Models). */
  onPickModel?: () => boolean;
  /** The help dialog and the add / confirm computer flow, to render once beside the card. */
  dialog: React.ReactNode;
}

/** The main conversation's gate: the readiness, its card's step, the send button's stand-in and the help dialog. */
export function useReadinessGate(on = true): ReadinessGate {
  const { readiness, probing, probeError } = useReadiness(on);
  const [topic, setTopic] = useState<HelpTopic | null>(null);
  // the add computer flow: a new one ({}), or the one waiting to be confirmed
  const [computer, setComputer] = useState<{ confirm?: PendingComputer } | null>(null);
  const [nudged, setNudged] = useState(0);
  const canAdd = useStore((s) => canAddComputer(s.features));
  const canConfirm = useStore((s) => canConfirmComputer(s.features));
  const r = on ? readiness : null;
  // The main chat not started yet starts on the new chat's own pick (start-conversation.ts sends its launcher with the
  // first message), which the hub's readiness does not know of: a model step it judged on another launcher (Main chat's
  // configured one) says nothing of that start, so it must not hold the only send that would run the pick.
  const draft = usePickedLauncher(NEW_CONVERSATION);
  const unstarted = useStore((s) => !s.assistant?.main);
  const judged = blockingStep(r);
  const judgedLauncher = judged?.launcher || r?.launcher || "";
  const pickedElsewhere = Boolean(judged?.id === "model" && unstarted && draft && judgedLauncher &&
    canonicalLauncher(draft) !== canonicalLauncher(judgedLauncher));
  const step = pickedElsewhere ? null : judged;
  const machine = r?.machine?.name ?? "";
  // "Add computer" is the in-app flow where a signed-in device can add one; the how-to pointing at /admin on an older hub
  const help = (h: HelpTopic) => (h === "add_computer" && canAdd ? setComputer({}) : setTopic(h));
  // the machine list is read on the click, not subscribed to: every chat and the Persona page hold this gate, and a
  // machines push or refresh replaces the whole list
  const confirm = () => {
    const m = canConfirm ? pendingToConfirm(getState().machines, step?.machine) : undefined;
    if (m) setComputer({ confirm: { id: m.id, name: m.name } });
    else navigate("/machines");
  };
  // the main chat's own model panel, its pill's (read on the click, as the machine list is)
  const onPickModel = () => {
    const a = getState().assistant;
    return Boolean(a?.main) && requestModelPicker(assistantPickerKey(mainConversationMachine(a)!, a!.main!));
  };
  const act = (id: string) => runAction(id, { launcher: step?.launcher, code: step?.code, onHelp: help, onConfirm: confirm, onPickModel });
  // A model the main chat can't run: a pick of another one (here, in its model error's Fix it, in its pill) is what "Try it"
  // checks next. The pick it had when the step came up, or when its last try ended, is the one already tried.
  const route = step?.code === "model_route";
  const pick = useStore((s) => (route && s.assistant?.main ? JSON.stringify(getSession(mainConversationMachine(s.assistant)!, s.assistant.main)?.model_pick) : ""));
  const [[wasRoute, wasProbing, tried], setTried] = useState([route, probing, pick] as const);
  if (wasRoute !== route || wasProbing !== probing) setTried([route, probing, probing && wasRoute === route ? tried : pick]);
  const picked = route && pick !== tried;
  const [main] = step ? stepActions(step, picked) : [];
  // a step can be done without this page hearing of it: ask again while it holds the button, and at once when the user tries
  const isBlocked = Boolean(step);
  useEffect(() => (isBlocked ? retryWhileBlocked() : undefined), [isBlocked]);
  // something that opens the help is on screen: a step's card, the chat-only note, a local example question
  const helpNear = isBlocked || r?.mode === "chat_only" || Boolean(r?.suggestions?.some((x) => x.local));
  useEffect(() => (helpNear ? preloadHelp() : undefined), [helpNear]);
  const blocked = step
    ? {
        label: sendLabel(step, main),
        onClick: () => {
          void refreshReadiness({ force: true });
          if (main) act(main);
        },
        onNudge: () => {
          void refreshReadiness({ force: true });
          setNudged((n) => n + 1);
        },
      }
    : undefined;
  return {
    readiness: r,
    step,
    blocked,
    nudged,
    help,
    confirm,
    probing: on && probing,
    probeError: on ? probeError : "",
    picked,
    onPickModel,
    dialog: (
      <>
        {topic && <HelpDialog topic={topic} machine={machine} step={step} onClose={() => setTopic(null)} onAction={act} />}
        {on && (
          <AddComputer
            open={!!computer}
            confirm={computer?.confirm}
            onClose={() => {
              setComputer(null);
              void readinessChanged(); // added, confirmed or removed: the card follows now
            }}
          />
        )}
      </>
    ),
  };
}

// ── the card ────────────────────────────────────────────

// ── the cards (ReadinessCards.tsx, loaded when one has something to say) ──

const ReadinessCardLazy = lazyPage(() => import("./ReadinessCards").then((m) => m.ReadinessCard));
const ChatOnlyNoteLazy = lazyPage(() => import("./ReadinessCards").then((m) => m.ChatOnlyNote));
const FailureCardLazy = lazyPage(() => import("./ReadinessCards").then((m) => m.FailureCard));

/** The step that blocks the main chat, if any. */
export function ReadinessCard({ gate }: { gate: ReadinessGate }) {
  return gate.step ? <Suspense fallback={null}><ReadinessCardLazy gate={gate} /></Suspense> : null;
}
/** The note that the assistant can only chat here (no computer). */
export function ChatOnlyNote({ gate }: { gate: ReadinessGate }) {
  return gate.readiness?.mode === "chat_only" ? <Suspense fallback={null}><ChatOnlyNoteLazy gate={gate} /></Suspense> : null;
}
/** A failed start or send, with what to do about it. */
export function FailureCard(props: ComponentProps<typeof FailureCardLazy>) {
  return <Suspense fallback={null}><FailureCardLazy {...props} /></Suspense>;
}
