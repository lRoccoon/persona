// Focused "Quick start & readiness" section for Settings › Assistant (A1 presets, A5 readiness matrix, A6 onboarding,
// plus explicit live self-check via /assistant/readiness?probe=1 and direct repair jumps).
// Quietly hides when all opt-in routes are unavailable (404 / switches off), shows honest read-only on 403,
// and strictly isolates reads & writes per assistant + credential owner.
import { useCallback, useEffect, useId, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { credentialOwner, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { canAddComputer, canConfirmComputer, isPending, pendingToConfirm } from "../../lib/computer-reads";
import { useShownManager } from "../../lib/manager-choice";
import { actionLabel, knownAction, stepActions, type HelpTopic, type ReadinessStep } from "../../lib/readiness";
import { navigate } from "../../lib/router";
import { getState, reconnectNow, refreshAssistant, useStore } from "../../lib/store";
import { Button, cx, Loading, Pill, toast, type PillTone } from "../../ui/atoms";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { Icon, type IconName } from "../../ui/icons";
import { lazyDialog, lazyOverlay } from "../LazyOverlay";
import type { PendingComputer } from "../machines/AddComputer";
import { FROM_LIST } from "../settings/nav";
import { Group, SettingsHint } from "../settings/SettingsParts";
import type { CategoryNavigationOptions } from "./CategoryContent";
import { plainErrorText } from "./plain-error-text";
import {
  applyOnboardPresetConditional, captureSetupScope, classifySetupError, fetchAssistantReadiness, fetchCapabilityMatrix,
  fetchOnboarding, fetchOnboardPresets, isAssistantOfflineError,
  isKnownMatrixAction, isKnownMatrixReason, isKnownPresetKey, isSetupScopeCurrent, makeOnboardingReceiptId,
  presetBooleanValue, previewOnboardPreset, probeAssistantReadiness, probeOnboardPresetConditionalApply,
  settleOnboardingStep, startOnboarding, SetupProtocolError,
  type AssistantReadiness, type AssistantReadinessProbe, type AssistantReadinessStep, type CapabilityMatrix,
  type CapabilityMatrixAction, type CapabilityMatrixId, type CapabilityMatrixState, type OnboardingAction,
  type OnboardingState, type OnboardingStepId, type OnboardPreset, type OnboardPresetConditionalValue,
  type OnboardPresetConflict, type OnboardPresetDiff, type OnboardPresetId, type OnboardPresetKey,
  type OnboardPresetPreview, type OnboardPresetUnsupported, type SetupScope,
} from "./quick-start-api";
import {
  ConditionalMachine, PRODUCTION_CONDITIONAL_POLICY,
  type ConditionalAction, type ConditionalEffect, type ConditionalState, type FailureState, type MutationFailure,
  type PreviewFailure,
} from "./quick-start-conditional-machine";
import type { V2CategoryId } from "./registry";

const HelpDialog = lazyOverlay(() => import("../assistant/ReadinessHelp").then((m) => m.HelpDialog));
const AddComputer = lazyDialog(() => import("../machines/AddComputer").then((m) => m.AddComputer));

type Slice<T> = { status: "loading" | "disabled" | "unsupported" | "forbidden" } | { status: "ready"; data: T } | { status: "error"; message: string };
type ReadinessSlice = { status: "idle" | "loading" | "unsupported" | "forbidden" | "unavailable" } | { status: "ready"; data: AssistantReadiness } | { status: "error"; message: string };
type ProbeState =
  | { status: "idle" | "checking" | "no_result" | "unsupported" | "forbidden" }
  | { status: "passed"; result: AssistantReadinessProbe; targetSig: string }
  | { status: "failed"; message: string; result?: AssistantReadinessProbe };
interface SetupViewState {
  presets: Slice<OnboardPreset[]>;
  matrix: Slice<CapabilityMatrix>;
  onboarding: Slice<OnboardingState>;
  readiness: ReadinessSlice;
  probe: ProbeState;
  onboardingBusy: string | null;
  onboardingError: string;
  onboardingNotice: string;
  onboardingReadOnly: boolean;
  resumed: boolean;
}

const initialState = (): SetupViewState => ({
  presets: { status: "loading" },
  matrix: { status: "loading" },
  onboarding: { status: "loading" },
  readiness: { status: "idle" },
  probe: { status: "idle" },
  onboardingBusy: null,
  onboardingError: "",
  onboardingNotice: "",
  onboardingReadOnly: false,
  resumed: false,
});

const PRESET_ICON: Record<OnboardPresetId, IconName> = { daily: "sun", development: "code", multi_machine: "monitor", read_only: "shield" };
const CAP_ICON: Record<CapabilityMatrixId, IconName> = { model: "layers", launcher: "terminal", hub: "hub", push: "bell", channel: "plug" };
const MATRIX_TONE: Record<CapabilityMatrixState, PillTone> = { ok: "green", degraded: "orange", blocked: "red" };
const PRESET_KEY_LABEL: Record<OnboardPresetKey, string> = {
  "assistant.readonly_mode": "settings-quickstart.key_readonly_mode",
  "assistant.task_workspace_preference": "settings-quickstart.key_workspace_preference",
  "assistant.auto_supervision_mode": "settings-quickstart.key_supervision_mode",
  "assistant.autopull_idle_directions": "settings-quickstart.key_autopull_idle",
};
const PRESET_TEXT_VALUES: Record<string, string> = {
  "assistant.readonly_mode:sandbox": "settings-quickstart.val_sandbox",
  "assistant.readonly_mode:prompt": "settings-quickstart.val_prompt",
  "assistant.task_workspace_preference:prefer-existing": "settings-quickstart.val_prefer_existing",
  "assistant.task_workspace_preference:prefer-new": "settings-quickstart.val_prefer_new",
  "assistant.auto_supervision_mode:all": "settings-quickstart.val_supervision_all",
  "assistant.auto_supervision_mode:outcomes": "settings-quickstart.val_supervision_outcomes",
  "assistant.auto_supervision_mode:off": "settings-quickstart.val_supervision_off",
};
const NON_BLOCKING_PROBLEM_CODES = new Set([
  "rate_limited",
  "model_fallback_unavailable",
  "tool_search_unsupported",
  "images_too_large",
  "context_stalled",
  "foreground_unconfirmed",
  "media_budget_exceeded",
  "context_too_long",
  "upstream_unavailable",
  "capacity_unavailable",
  "node_reconnecting",
]);
const COMPUTER_HELPER_ACTIONS = new Set(["add_computer", "confirm_computer", "wake_computer", "install_claude", "login_claude"]);

function presetValueLabel(key: OnboardPresetKey, value: OnboardPresetConditionalValue | undefined): string {
  if (!value || value.kind === "unset") return t("settings-quickstart.preview_unset");
  if (value.kind === "boolean") return t(presetBooleanValue(value) ? "settings-quickstart.val_on" : "settings-quickstart.val_off");
  const mapped = PRESET_TEXT_VALUES[`${key}:${value.text}`];
  return mapped ? t(mapped) : value.text;
}

function mapSliceError(err: unknown): Slice<never> {
  const kind = classifySetupError(err);
  return kind === "forbidden" ? { status: "forbidden" } : kind === "unsupported" ? { status: "unsupported" } : kind === "unavailable" ? { status: "disabled" } : { status: "error", message: plainErrorText(err) };
}

// A protocol mismatch from our own validator carries an English engineering sentence; replace it with the same plain
// wording for every language. Real ApiErrors already localize through plainErrorText, without a status tail.
function setupErrorDetail(err: unknown): string {
  return err instanceof SetupProtocolError ? t("settings-quickstart.response_unexpected") : plainErrorText(err);
}

function previewFailureFromError(err: unknown): PreviewFailure {
  if (err instanceof SetupProtocolError) return { kind: "protocol" };
  const kind = classifySetupError(err);
  const message = plainErrorText(err);
  if (kind === "forbidden") return { kind: "forbidden", message };
  if (kind === "unsupported") return { kind: "unsupported", message, unsupportedRoute: true };
  if (kind === "unavailable") return { kind: "unavailable", message, unsupportedRoute: !isAssistantOfflineError(err) };
  return { kind: "error", message };
}

function mutationFailureFromError(err: unknown): MutationFailure {
  if (err instanceof SetupProtocolError) return { kind: "protocol" };
  const kind = classifySetupError(err);
  const message = plainErrorText(err);
  if (kind === "forbidden") return { kind: "forbidden", message };
  if (kind === "unsupported") return { kind: "unsupported", message };
  if (kind === "unavailable") return { kind: "unavailable", message };
  if (kind === "conflict") return { kind: "conflict", message };
  return { kind: "error", message };
}

function previewFailureText(failure: PreviewFailure): string {
  if (failure.kind === "protocol") return t("settings-quickstart.response_unexpected");
  return t("settings-quickstart.preview_error", { error: failure.message || t("settings-quickstart.response_unexpected") });
}

function mutationFailureText(failure: FailureState): string {
  if (failure.kind === "forbidden") return t("settings-quickstart.apply_read_only");
  if (failure.kind === "unsupported") return t("settings-quickstart.apply_unsupported");
  if (failure.kind === "protocol") return t("settings-quickstart.apply_error", { error: t("settings-quickstart.response_unexpected") });
  if (failure.kind === "conflict") return t("settings-quickstart.apply_conflict");
  return t("settings-quickstart.apply_error", { error: failure.message || t("settings-quickstart.response_unexpected") });
}

function blockingReadinessSteps(readiness: AssistantReadiness | null): AssistantReadinessStep[] {
  if (!readiness) return [];
  return readiness.steps.filter((step) => {
    if (step.id === "first_message") return false;
    if (step.state === "todo") return true;
    return step.state === "problem" && (!step.code || !NON_BLOCKING_PROBLEM_CODES.has(step.code));
  });
}

function readinessTargetSignature(readiness: AssistantReadiness): string {
  const modelStep = readiness.steps.find((s) => s.id === "model");
  return JSON.stringify([readiness.machine?.id ?? "", readiness.launcher ?? "", modelStep?.launcher ?? ""]);
}

function readinessConfirmsVerifiedModel(readiness: AssistantReadiness): boolean {
  if (!readiness.ready || blockingReadinessSteps(readiness).length > 0) return false;
  const computer = readiness.steps.find((s) => s.id === "computer");
  if (computer && computer.state !== "ok") return false;
  const claude = readiness.steps.find((s) => s.id === "claude");
  if (claude && claude.state !== "ok" && claude.state !== "skipped") return false;
  const model = readiness.steps.find((s) => s.id === "model");
  return Boolean(model && model.state === "ok");
}

function readinessHasCheckingStep(readiness: AssistantReadiness | null): boolean {
  return Boolean(readiness?.steps.some((step) => step.id !== "first_message" && step.state === "checking"));
}

function readinessStepActions(
  step: AssistantReadinessStep,
  opts: { readOnly: boolean; hasMainChat: boolean },
): { primary?: string; alts: string[]; unknownAction?: string } {
  const [rawMain, rawAlts] = stepActions(step as ReadinessStep);
  if (!rawMain) {
    const unknownAction = step.action?.id && !knownAction(step.action.id) ? step.action.id : undefined;
    const alts = rawAlts.filter((id) => !(opts.readOnly && id === "test_assistant"));
    return { alts, unknownAction };
  }
  const primary = opts.readOnly && rawMain === "test_assistant" ? undefined : rawMain;
  const alts = rawAlts.filter((id) => !(opts.readOnly && id === "test_assistant"));
  // When main chat picked a broken model (model_route -> pick_model opens that chat), keep default model settings
  // available as a backup repair action so the user can change either the chat's pick or the default model.
  if (primary === "pick_model" && opts.hasMainChat && !alts.includes("main_chat_model")) {
    alts.push("main_chat_model");
  }
  return { primary, alts };
}

function buildSettingsTargetUrl(cat: V2CategoryId, opts: CategoryNavigationOptions | undefined, navManager: string | undefined): string {
  const q = new URLSearchParams();
  q.set("tab", cat);
  if (opts?.sub) q.set(cat === "hub" ? "page" : "sub", opts.sub);
  if (cat === "models" && opts?.view) q.set("view", opts.view);
  if ((cat === "models" || cat === "integrations" || cat === "safety" || cat === "automation") && navManager) {
    q.set("manager", navManager);
  }
  const hash = opts?.anchor ? `#${opts.anchor}` : "";
  return `/settings?${q.toString()}${hash}`;
}

function readinessStepIcon(id: string): IconName {
  if (id === "computer") return "machine";
  if (id === "claude") return "terminal";
  return "layers";
}

function applyOfflineToMatrix(matrix: CapabilityMatrix, isOffline: boolean): CapabilityMatrix {
  if (!isOffline) return matrix;
  const capabilities = matrix.capabilities.map((entry) =>
    entry.id === "hub"
      ? { ...entry, state: "degraded" as const, code: "hub_offline", next: "reconnect_hub" }
      : entry,
  );
  const state: CapabilityMatrixState = capabilities.some((entry) => entry.state === "blocked") ? "blocked" : "degraded";
  return { ...matrix, state, capabilities };
}

function previewBreakdown(catalogPreset: OnboardPreset | undefined, preview: OnboardPresetPreview): {
  changes: OnboardPresetDiff[];
  unchanged: OnboardPreset["settings"];
  unsupported: OnboardPresetUnsupported[];
} {
  const changedKeys = new Set<string>(preview.changes.map((c) => c.key));
  const unsupported: OnboardPresetUnsupported[] = [];
  const unsupportedKeys = new Set<string>();
  for (const item of preview.unsupported ?? []) {
    if (unsupportedKeys.has(item.key)) continue;
    unsupportedKeys.add(item.key);
    unsupported.push(item);
  }
  const previewSettingKeys = new Set<string>(preview.preset.settings.map((s) => s.key));
  for (const setting of catalogPreset?.settings ?? []) {
    if (!previewSettingKeys.has(setting.key) && !changedKeys.has(setting.key) && !unsupportedKeys.has(setting.key)) {
      unsupportedKeys.add(setting.key);
      unsupported.push({ key: setting.key });
    }
  }
  const unchanged = preview.preset.settings.filter(
    (setting) => !changedKeys.has(setting.key) && !unsupportedKeys.has(setting.key),
  );
  return { changes: preview.changes, unchanged, unsupported };
}

export interface QuickStartSetupSectionProps {
  manager?: string;
  linkedManager?: string;
  phone?: boolean;
  mainChat?: { sid?: string; mid?: string };
  onIntegrations: () => void;
  onNavigate?: (cat: V2CategoryId, opts?: CategoryNavigationOptions) => void;
}

export function QuickStartSetupSection({ manager, linkedManager, phone, mainChat, onIntegrations, onNavigate }: QuickStartSetupSectionProps) {
  const shown = useShownManager();
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const conn = useStore((s) => s.conn);
  const link = useStore((s) => s.link);
  const readOnlySession = useStore((s) => s.readOnlySession);
  const features = useStore((s) => s.features);
  const isOffline = conn === "offline" || !link.networkUp || (conn === "connecting" && (link.lastOnline > 0 || link.restarting));
  const canAdd = canAddComputer(features);
  const canConfirm = canConfirmComputer(features);

  const targetManager = linkedManager ?? (shown || manager || "");
  const navManager = linkedManager ?? (targetManager && targetManager !== shown ? targetManager : undefined);
  const storeAssistant = useStore((s) => s.assistant);
  const fallbackMainSid = !linkedManager || targetManager === shown ? storeAssistant?.main : undefined;
  const fallbackMainMid = !linkedManager || targetManager === shown ? (storeAssistant?.main_machine_id || storeAssistant?.machine_id) : undefined;
  const resolvedMainSid = mainChat?.sid || fallbackMainSid || "";
  const resolvedMainMid = mainChat?.mid || fallbackMainMid || "";
  const hasMainChat = Boolean(resolvedMainSid);
  const advancedBodyId = useId();
  const [view, setView] = useState<SetupViewState>(initialState);
  const [helpTopic, setHelpTopic] = useState<{ topic: HelpTopic; step: ReadinessStep | null } | null>(null);
  const [computerDialog, setComputerDialog] = useState<{ confirm?: PendingComputer } | null>(null);
  const patch = useCallback((p: Partial<SetupViewState>) => setView((prev) => ({ ...prev, ...p })), []);

  const machineRef = useRef<ConditionalMachine | null>(null);
  if (!machineRef.current) machineRef.current = new ConditionalMachine(PRODUCTION_CONDITIONAL_POLICY);
  const machine = machineRef.current;
  const cond = useSyncExternalStore(machine.subscribe, machine.getState, machine.getState);

  const mountedRef = useRef(true);
  const genRef = useRef(0);
  const targetRef = useRef(targetManager);
  targetRef.current = targetManager;
  const isOfflineRef = useRef(isOffline);
  isOfflineRef.current = isOffline;
  const readOnlySessionRef = useRef(readOnlySession);
  readOnlySessionRef.current = readOnlySession;

  const readAbortRef = useRef<AbortController | null>(null);
  const previewAbortRef = useRef<AbortController | null>(null);
  const applyAbortRef = useRef<AbortController | null>(null);
  const conditionalProbeAbortRef = useRef<AbortController | null>(null);
  const onboardingAbortRef = useRef<AbortController | null>(null);
  const readinessAbortRef = useRef<AbortController | null>(null);
  const probeAbortRef = useRef<AbortController | null>(null);
  const probeMatrixAbortRef = useRef<AbortController | null>(null);

  const onboardingMutationSeqRef = useRef(0);
  const onboardingBusyRef = useRef(false);
  const matrixSeqRef = useRef(0);
  const readinessSeqRef = useRef(0);
  const probeSeqRef = useRef(0);
  const probingRef = useRef(false);
  const pendingReceiptRef = useRef<{ key: string; id: string } | null>(null);

  const isAlive = useCallback(
    (scope: SetupScope, gen: number) => mountedRef.current && genRef.current === gen && isSetupScopeCurrent(scope, targetRef.current),
    [],
  );
  const isMachineAlive = useCallback(
    (scope: SetupScope, generation: number) =>
      mountedRef.current && machine.getState().generation === generation && isSetupScopeCurrent(scope, targetRef.current),
    [machine],
  );
  const abortAll = useCallback(() => {
    readAbortRef.current?.abort();
    previewAbortRef.current?.abort();
    applyAbortRef.current?.abort();
    conditionalProbeAbortRef.current?.abort();
    onboardingAbortRef.current?.abort();
    readinessAbortRef.current?.abort();
    probeAbortRef.current?.abort();
    probeMatrixAbortRef.current?.abort();
    readAbortRef.current = previewAbortRef.current = applyAbortRef.current = conditionalProbeAbortRef.current = onboardingAbortRef.current = readinessAbortRef.current = probeAbortRef.current = probeMatrixAbortRef.current = null;
  }, []);

  const loadReadiness = useCallback(async (scope: SetupScope, gen: number) => {
    // Never race a live explicit probe with a passive read that could carry pre-probe state.
    if (probingRef.current) return;
    readinessAbortRef.current?.abort();
    const controller = new AbortController();
    readinessAbortRef.current = controller;
    const seq = ++readinessSeqRef.current;
    setView((prev) => (prev.readiness.status === "idle" ? { ...prev, readiness: { status: "loading" } } : prev));
    try {
      const reply = await fetchAssistantReadiness(scope, controller.signal);
      if (!isAlive(scope, gen) || readinessSeqRef.current !== seq || probingRef.current || controller.signal.aborted) return;
      if (!reply) {
        setView((prev) => ({
          ...prev,
          readiness: { status: "unsupported" },
          probe: prev.probe.status === "passed" ? { status: "idle" } : prev.probe,
        }));
        return;
      }
      setView((prev) => {
        let nextProbe = prev.probe;
        const verified = readinessConfirmsVerifiedModel(reply);
        const sig = readinessTargetSignature(reply);
        if (prev.probe.status === "passed" && (!verified || prev.probe.targetSig !== sig)) {
          nextProbe = { status: "idle" };
        } else if ((prev.probe.status === "failed" || prev.probe.status === "no_result") && reply.ready && blockingReadinessSteps(reply).length === 0) {
          nextProbe = { status: "idle" };
        } else if (prev.probe.status === "unsupported" || prev.probe.status === "forbidden") {
          nextProbe = { status: "idle" };
        }
        return { ...prev, readiness: { status: "ready", data: reply }, probe: nextProbe };
      });
    } catch (err) {
      if (isAbort(err) || !isAlive(scope, gen) || readinessSeqRef.current !== seq || probingRef.current) return;
      const kind = classifySetupError(err);
      setView((prev) => {
        const nextProbe = prev.probe.status === "checking" ? prev.probe : { status: "idle" as const };
        if (kind === "forbidden") return { ...prev, readiness: { status: "forbidden" }, probe: nextProbe };
        if (kind === "unsupported") return { ...prev, readiness: { status: "unsupported" }, probe: nextProbe };
        if (kind === "unavailable") return { ...prev, readiness: { status: "unavailable" }, probe: nextProbe };
        return { ...prev, readiness: { status: "error", message: setupErrorDetail(err) }, probe: nextProbe };
      });
    }
  }, [isAlive]);

  const runProbeEffect = useCallback(async (generation: number, scope: SetupScope) => {
    conditionalProbeAbortRef.current?.abort();
    const controller = new AbortController();
    conditionalProbeAbortRef.current = controller;
    try {
      const result = await probeOnboardPresetConditionalApply(scope, controller.signal);
      if (!isMachineAlive(scope, generation) || controller.signal.aborted) return;
      const action: ConditionalAction = result.kind === "supported"
        ? { type: "probeV2", gen: generation }
        : result.kind === "version1"
          ? { type: "probeV1", gen: generation }
          : { type: "probeFail", gen: generation };
      machine.dispatch(action);
    } catch (err) {
      if (isAbort(err) || !isMachineAlive(scope, generation) || controller.signal.aborted) return;
      machine.dispatch({ type: "probeFail", gen: generation });
    } finally {
      if (conditionalProbeAbortRef.current === controller) conditionalProbeAbortRef.current = null;
    }
  }, [isMachineAlive, machine]);

  const loadAll = useCallback(async (silent = false) => {
    if (!targetManager) return;
    const machineGen = machine.getState().generation;
    if (silent) {
      const effects = machine.dispatch({ type: "refreshStart", gen: machineGen });
      if (!effects.some((effect) => effect.type === "refresh")) return;
    }
    readAbortRef.current?.abort();
    probeMatrixAbortRef.current?.abort();
    probeMatrixAbortRef.current = null;
    const controller = new AbortController();
    readAbortRef.current = controller;
    const gen = genRef.current;
    const mSeq = ++matrixSeqRef.current;
    const scope = captureSetupScope(targetManager);
    const onboardMutationSeq = onboardingMutationSeqRef.current;

    // On an explicit Refresh while active, re-read passive readiness in parallel unless a live probe is in flight.
    if (silent && !probingRef.current) void loadReadiness(scope, gen);

    const [presetRes, matrixRes, onboardRes] = await Promise.allSettled([
      fetchOnboardPresets(scope, controller.signal),
      fetchCapabilityMatrix(scope, controller.signal),
      fetchOnboarding(scope, controller.signal),
    ]);
    if (!isAlive(scope, gen) || controller.signal.aborted) return;

    const next: Partial<SetupViewState> = {};
    if (presetRes.status === "fulfilled") next.presets = presetRes.value ? { status: "ready", data: presetRes.value.presets } : { status: "unsupported" };
    else if (!isAbort(presetRes.reason)) next.presets = mapSliceError(presetRes.reason);
    if (next.presets?.status === "ready") {
      const effects = machine.dispatch({ type: "probeStart", gen: machineGen });
      if (effects.some((effect) => effect.type === "probe")) {
        await runProbeEffect(machineGen, scope);
        if (!isAlive(scope, gen) || controller.signal.aborted) return;
      }
    } else if (next.presets) {
      machine.dispatch({ type: "probeFail", gen: machineGen });
    }
    if (matrixSeqRef.current === mSeq) {
      if (matrixRes.status === "fulfilled") next.matrix = matrixRes.value ? { status: "ready", data: matrixRes.value } : { status: "unsupported" };
      else if (!isAbort(matrixRes.reason)) next.matrix = mapSliceError(matrixRes.reason);
    }
    // A read that overlapped a mutation must not overwrite its error, notice or state.
    const onboardMutationCurrent = onboardingMutationSeqRef.current === onboardMutationSeq;
    if (onboardRes.status === "fulfilled" && onboardMutationCurrent) {
      // A fresh authoritative read clears a stale mutation error or conflict notice the user has since retried/refresh.
      next.onboardingError = "";
      next.onboardingNotice = "";
      const reply = onboardRes.value;
      if (!reply) next.onboarding = { status: "unsupported" };
      else if (!reply.state.enabled) next.onboarding = { status: "disabled" };
      else {
        next.onboarding = { status: "ready", data: reply.state };
        next.resumed = reply.state.status === "in_progress" && reply.state.receipts.length > 0;
      }
    } else if (onboardRes.status === "rejected" && !isAbort(onboardRes.reason) && onboardMutationCurrent) {
      next.onboarding = mapSliceError(onboardRes.reason);
    }
    patch(next);
    if (silent) machine.dispatch({ type: "refreshDone", gen: machineGen });

    // Only read /assistant/readiness automatically when at least one opt-in Quick Start route is enabled,
    // avoiding wasted node self-checks when Quick Start stays hidden.
    const nextAnyReady = next.presets?.status === "ready" || next.matrix?.status === "ready" || next.onboarding?.status === "ready";
    if (!silent && nextAnyReady) {
      void loadReadiness(scope, gen);
    }
  }, [targetManager, isAlive, patch, loadReadiness, machine, runProbeEffect]);

  // Immediately abort, clear, and reload on assistant switch or credential change (ABA-safe via genRef).
  useEffect(() => {
    mountedRef.current = true;
    abortAll();
    genRef.current += 1;
    matrixSeqRef.current += 1;
    readinessSeqRef.current += 1;
    probeSeqRef.current += 1;
    machine.dispatch({ type: "mount" });
    onboardingBusyRef.current = false;
    probingRef.current = false;
    onboardingMutationSeqRef.current = 0;
    pendingReceiptRef.current = null;
    setHelpTopic(null);
    setComputerDialog(null);
    setView(initialState());
    void loadAll();
    return () => {
      abortAll();
      genRef.current += 1;
      matrixSeqRef.current += 1;
      readinessSeqRef.current += 1;
      probeSeqRef.current += 1;
      machine.dispatch({ type: "unmount" });
      onboardingBusyRef.current = false;
      probingRef.current = false;
    };
  }, [targetManager, owner, abortAll, loadAll, machine]);

  // Going offline invalidates all in-flight operations and transient state (probe, preview, apply/undo errors, busy
  // flags) so a dead socket cannot hang locks and coming back online never resurrects pre-outage state.
  useEffect(() => {
    if (!isOffline) return;
    abortAll();
    matrixSeqRef.current += 1;
    readinessSeqRef.current += 1;
    probeSeqRef.current += 1;
    onboardingMutationSeqRef.current += 1;
    onboardingBusyRef.current = false;
    probingRef.current = false;
    machine.dispatch({ type: "offline" });
    setView((prev) => ({
      ...prev,
      readiness: prev.readiness.status === "loading" || prev.readiness.status === "error" || prev.readiness.status === "unavailable"
        ? { status: "idle" }
        : prev.readiness,
      probe: { status: "idle" },
      onboardingBusy: null,
      onboardingError: "",
      onboardingNotice: "",
    }));
  }, [isOffline, abortAll, machine]);

  useEffect(() => {
    mountedRef.current = true;
    return () => { mountedRef.current = false; abortAll(); };
  }, [abortAll]);

  const runConditionalEffects = useCallback((effects: ConditionalEffect[], scope: SetupScope) => {
    for (const effect of effects) {
      if (effect.type === "probe") {
        void runProbeEffect(effect.generation, scope);
      } else if (effect.type === "refresh") {
        // loadAll(true) already owns the accepted refresh.
      } else if (effect.type === "preview" || (effect.type === "reload" && effect.presetId !== null)) {
        const presetId = effect.type === "preview" ? effect.presetId : effect.presetId!;
        previewAbortRef.current?.abort();
        const controller = new AbortController();
        previewAbortRef.current = controller;
        void (async () => {
          try {
            const res = await previewOnboardPreset(scope, { preset: presetId }, controller.signal);
            if (!isMachineAlive(scope, effect.generation) || controller.signal.aborted) return;
            if (res.preset.id !== presetId) throw new SetupProtocolError("mismatched preset preview");
            machine.dispatch({ type: "previewSuccess", gen: effect.generation, token: effect.token, preview: res });
          } catch (err) {
            if (isAbort(err) || !isMachineAlive(scope, effect.generation) || controller.signal.aborted) return;
            machine.dispatch({ type: "previewFail", gen: effect.generation, token: effect.token, failure: previewFailureFromError(err) });
          } finally {
            if (previewAbortRef.current === controller) previewAbortRef.current = null;
          }
        })();
      } else if (effect.type === "reload") {
        // Undo conflict recovery: the stale undo handle is already cleared; reload the latest settings from the server.
        void loadAll(true);
      } else if (effect.type === "apply" || effect.type === "undo") {
        previewAbortRef.current?.abort();
        previewAbortRef.current = null;
        applyAbortRef.current?.abort();
        const controller = new AbortController();
        applyAbortRef.current = controller;
        void (async () => {
          try {
            const res = await applyOnboardPresetConditional(scope, effect.request, controller.signal);
            if (!isMachineAlive(scope, effect.generation) || controller.signal.aborted) return;
            if (res.status === "conflict") {
              machine.dispatch(effect.type === "apply"
                ? { type: "applyConflict409", gen: effect.generation, conflicts: res.conflicts }
                : { type: "undoConflict409", gen: effect.generation, conflicts: res.conflicts });
              return;
            }
            if (effect.type === "apply") {
              machine.dispatch({ type: "applySuccess", gen: effect.generation, response: res.response });
              toast(res.response.applied
                ? t("settings-quickstart.apply_done", { preset: t(`settings-quickstart.preset_${effect.presetId}_title`) })
                : t("settings-quickstart.apply_unchanged"), "ok");
            } else {
              machine.dispatch({ type: "undoSuccess", gen: effect.generation, response: res.response });
              toast(t(res.response.applied ? "settings-quickstart.apply_undone" : "settings-quickstart.apply_unchanged"), "ok");
            }
            if (!linkedManager) void refreshAssistant().catch(() => {});
          } catch (err) {
            if (isAbort(err) || !isMachineAlive(scope, effect.generation) || controller.signal.aborted) return;
            machine.dispatch(effect.type === "apply"
              ? { type: "applyError", gen: effect.generation, failure: mutationFailureFromError(err) }
              : { type: "undoError", gen: effect.generation, failure: mutationFailureFromError(err) });
          } finally {
            if (applyAbortRef.current === controller) applyAbortRef.current = null;
          }
        })();
      } else if (effect.type === "legacyApply") {
        // Never produced by the production policy; kept inert so no legacy unconditional write can run.
      }
    }
  }, [isMachineAlive, linkedManager, loadAll, machine, runProbeEffect]);

  const handleSelectPreset = (presetId: OnboardPresetId) => {
    if (!targetManager) return;
    const scope = captureSetupScope(targetManager);
    const gen = machine.getState().generation;
    runConditionalEffects(machine.dispatch({ type: "preview", gen, presetId }), scope);
  };

  const closePreview = () => {
    previewAbortRef.current?.abort();
    previewAbortRef.current = null;
    machine.dispatch({ type: "closePreview" });
  };

  const handleApplyPreset = () => {
    if (!targetManager || isOfflineRef.current || readOnlySessionRef.current) return;
    const scope = captureSetupScope(targetManager);
    const gen = machine.getState().generation;
    runConditionalEffects(machine.dispatch({ type: "apply", gen }), scope);
  };

  const handleUndoPreset = () => {
    if (!targetManager || isOfflineRef.current || readOnlySessionRef.current) return;
    const scope = captureSetupScope(targetManager);
    const gen = machine.getState().generation;
    runConditionalEffects(machine.dispatch({ type: "undo", gen }), scope);
  };

  const handleReloadLatestSettings = () => {
    if (!targetManager) return;
    const scope = captureSetupScope(targetManager);
    const gen = machine.getState().generation;
    runConditionalEffects(machine.dispatch({ type: "reload", gen }), scope);
  };

  const runOnboardingMutation = async (busyKey: string, action: OnboardingAction, stepId?: OnboardingStepId) => {
    if (!targetManager || onboardingBusyRef.current || isOfflineRef.current || readOnlySessionRef.current) return;
    const gen = genRef.current;
    const scope = captureSetupScope(targetManager);
    if (!isAlive(scope, gen)) return;
    onboardingBusyRef.current = true;
    onboardingAbortRef.current?.abort();
    const controller = new AbortController();
    onboardingAbortRef.current = controller;
    // A read already in flight is stale once a mutation starts.
    onboardingMutationSeqRef.current += 1;
    const receiptKey = `${targetManager}:${action}:${stepId ?? ""}`;
    const receiptId = pendingReceiptRef.current?.key === receiptKey
      ? pendingReceiptRef.current.id
      : (pendingReceiptRef.current = { key: receiptKey, id: makeOnboardingReceiptId(action, stepId) }).id;
    patch({ onboardingBusy: busyKey, onboardingError: "", onboardingNotice: "" });
    try {
      const reply = action === "start"
        ? await startOnboarding(scope, receiptId, controller.signal)
        : await settleOnboardingStep(scope, action, stepId!, receiptId, controller.signal);
      if (!isAlive(scope, gen) || controller.signal.aborted) return;
      pendingReceiptRef.current = null;
      onboardingMutationSeqRef.current += 1;
      patch({ onboardingBusy: null, resumed: false, onboarding: reply.state.enabled ? { status: "ready", data: reply.state } : { status: "disabled" } });
    } catch (err) {
      if (isAbort(err) || !isAlive(scope, gen)) return;
      // This failure is newer than any read in flight.
      onboardingMutationSeqRef.current += 1;
      const kind = classifySetupError(err);
      if (kind === "forbidden") {
        pendingReceiptRef.current = null;
        patch({ onboardingBusy: null, onboardingReadOnly: true, onboardingError: t("settings-quickstart.read_only_notice") });
      } else if (kind === "conflict") {
        pendingReceiptRef.current = null;
        try {
          // Reconcile over the same controller so a manager switch or unmount cancels this read too.
          const latest = await fetchOnboarding(scope, controller.signal);
          if (!isAlive(scope, gen) || controller.signal.aborted) return;
          if (!latest) throw new SetupProtocolError("invalid onboarding reply");
          patch({
            onboardingBusy: null,
            onboardingNotice: t("settings-quickstart.onboarding_conflict"),
            onboarding: latest.state.enabled ? { status: "ready", data: latest.state } : { status: "disabled" },
            resumed: latest.state.enabled && latest.state.status === "in_progress",
          });
        } catch (refreshError) {
          if (isAbort(refreshError) || !isAlive(scope, gen) || controller.signal.aborted) return;
          patch({ onboardingBusy: null, onboardingError: t("settings-quickstart.onboarding_error", { error: setupErrorDetail(refreshError) }) });
        }
      } else {
        patch({ onboardingBusy: null, onboardingError: t("settings-quickstart.onboarding_error", { error: setupErrorDetail(err) }) });
      }
    } finally {
      if (genRef.current === gen && onboardingAbortRef.current === controller) {
        onboardingBusyRef.current = false;
        onboardingAbortRef.current = null;
      }
    }
  };

  const runReadinessProbe = useCallback(async () => {
    if (!targetManager || probingRef.current || isOfflineRef.current || readOnlySessionRef.current) return;
    const gen = genRef.current;
    const scope = captureSetupScope(targetManager);
    if (!isAlive(scope, gen)) return;
    probingRef.current = true;
    const pSeq = ++probeSeqRef.current;
    // Fence any passive readiness read already in flight so it cannot overwrite the probe result.
    readinessSeqRef.current += 1;
    readinessAbortRef.current?.abort();
    probeAbortRef.current?.abort();
    const controller = new AbortController();
    probeAbortRef.current = controller;
    patch({ probe: { status: "checking" } });
    try {
      const reply = await probeAssistantReadiness(scope, controller.signal);
      if (!isAlive(scope, gen) || probeSeqRef.current !== pSeq || controller.signal.aborted) return;
      // Fence again at commit time in case anything started a passive readiness read mid-probe.
      readinessSeqRef.current += 1;
      readinessAbortRef.current?.abort();
      const probeResult = reply.probe;
      const verified = readinessConfirmsVerifiedModel(reply);
      const nextProbe: ProbeState = !probeResult
        ? { status: "no_result" }
        : probeResult.ok
          ? (verified ? { status: "passed", result: probeResult, targetSig: readinessTargetSignature(reply) } : { status: "idle" })
          : {
              status: "failed",
              message: (probeResult.error ? plainErrorText(probeResult.error) : "") || t("settings-quickstart.selfcheck_probe_failed_generic"),
              result: probeResult,
            };
      setView((prev) => ({
        ...prev,
        readiness: { status: "ready", data: reply },
        probe: nextProbe,
      }));
      // Silently refresh capability matrix under its own dedicated controller and monotonic sequence fence.
      probeMatrixAbortRef.current?.abort();
      const matrixController = new AbortController();
      probeMatrixAbortRef.current = matrixController;
      const mSeq = ++matrixSeqRef.current;
      void fetchCapabilityMatrix(scope, matrixController.signal)
        .then((freshMatrix) => {
          if (!freshMatrix || !isAlive(scope, gen) || matrixSeqRef.current !== mSeq || matrixController.signal.aborted) return;
          setView((prev) => (prev.matrix.status === "ready" || prev.matrix.status === "error"
            ? { ...prev, matrix: { status: "ready", data: freshMatrix } }
            : prev));
        }, () => {})
        .finally(() => {
          if (probeMatrixAbortRef.current === matrixController) probeMatrixAbortRef.current = null;
        });
    } catch (err) {
      if (isAbort(err) || !isAlive(scope, gen) || probeSeqRef.current !== pSeq) return;
      const kind = classifySetupError(err);
      if (kind === "forbidden") {
        setView((prev) => ({ ...prev, readiness: { status: "forbidden" }, probe: { status: "forbidden" } }));
      } else if (kind === "unsupported") {
        setView((prev) => ({ ...prev, readiness: { status: "unsupported" }, probe: { status: "unsupported" } }));
      } else if (kind === "unavailable") {
        setView((prev) => ({
          ...prev,
          readiness: { status: "unavailable" },
          probe: { status: "failed", message: t("settings-quickstart.selfcheck_assistant_offline_note") },
        }));
      } else {
        setView((prev) => ({ ...prev, probe: { status: "failed", message: setupErrorDetail(err) } }));
      }
    } finally {
      if (genRef.current === gen && probeSeqRef.current === pSeq) {
        probingRef.current = false;
        probeAbortRef.current = null;
      }
    }
  }, [targetManager, isAlive, patch]);

  const openSettingsTarget = useCallback((cat: V2CategoryId, opts?: CategoryNavigationOptions) => {
    // On narrow mobile screens, SettingsV2Shell's navigateCategory uses replaceState which would drop Assistant from
    // history; push a new history entry marked 1 step back so both browser Back and the mobile header Back return here.
    if (phone) {
      navigate(buildSettingsTargetUrl(cat, opts, navManager), false, { [FROM_LIST]: 1 });
      return;
    }
    if (onNavigate) {
      if (opts) onNavigate(cat, opts);
      else onNavigate(cat);
      return;
    }
    navigate(buildSettingsTargetUrl(cat, opts, navManager));
  }, [phone, onNavigate, navManager]);

  const openModelProviderTarget = useCallback((mode: "connect" | "edit", launcher?: string) => {
    const trimmed = launcher?.trim();
    const pushState = phone ? { [FROM_LIST]: 1 } : null;
    if (trimmed) {
      const q = new URLSearchParams();
      q.set("tab", "models");
      q.set("launcher", trimmed);
      if (navManager) q.set("manager", navManager);
      navigate(`/settings?${q.toString()}#settings-providers`, false, pushState);
      return;
    }
    if (mode === "connect") {
      const q = new URLSearchParams();
      q.set("tab", "models");
      q.set("add", "1");
      if (navManager) q.set("manager", navManager);
      navigate(`/settings?${q.toString()}#settings-providers`, false, pushState);
      return;
    }
    openSettingsTarget("models", { view: "connections", anchor: "settings-providers" });
  }, [phone, openSettingsTarget, navManager]);

  const openHelpOrComputer = useCallback((topic: HelpTopic, step: ReadinessStep | null) => {
    if (topic === "add_computer" && canAdd && !readOnlySessionRef.current) {
      setComputerDialog({});
      return;
    }
    setHelpTopic({ topic, step });
  }, [canAdd]);

  const handleReadinessAction = useCallback((actionId: string, step: AssistantReadinessStep | null) => {
    if (!knownAction(actionId)) return;
    const rStep = step as ReadinessStep | null;
    switch (actionId) {
      case "add_computer":
      case "wake_computer":
      case "install_claude":
      case "login_claude":
        openHelpOrComputer(actionId, rStep);
        return;
      case "confirm_computer": {
        if (readOnlySessionRef.current) {
          navigate("/machines");
          return;
        }
        const requestedId = step?.machine?.trim() || "";
        const machines = getState().machines;
        // When a specific computer is named, require an exact pending match and never substitute another pending computer.
        const target = canConfirm
          ? requestedId
            ? machines.find((m) => m.id === requestedId && isPending(m))
            : pendingToConfirm(machines)
          : undefined;
        if (target) {
          setComputerDialog({ confirm: { id: target.id, name: target.name } });
        } else {
          if (requestedId) void loadAll(true);
          navigate("/machines");
        }
        return;
      }
      case "connect_model": {
        const trimmed = step?.launcher?.trim();
        const isMissingOrBuiltin = step?.code === "claude_missing" || step?.code === "launcher_missing" || trimmed?.toLowerCase() === "claude";
        openModelProviderTarget("connect", isMissingOrBuiltin ? undefined : trimmed);
        return;
      }
      case "edit_provider":
        openModelProviderTarget("edit", step?.launcher);
        return;
      case "pick_model":
        if (resolvedMainSid) {
          navigate({
            name: "persona",
            sid: resolvedMainSid,
            ...(resolvedMainMid ? { mid: resolvedMainMid } : {}),
            ...(navManager ? { manager: navManager } : {}),
          });
          return;
        }
        openSettingsTarget("models", { view: "uses", anchor: "settings-model-config" });
        return;
      case "main_chat_model":
        openSettingsTarget("models", { view: "uses", anchor: "settings-model-config" });
        return;
      case "test_assistant":
        void runReadinessProbe();
        return;
      case "enable_tls":
      case "open_admin":
        window.open("/admin", "_blank", "noopener,noreferrer");
        return;
    }
  }, [canConfirm, loadAll, openHelpOrComputer, openModelProviderTarget, resolvedMainSid, resolvedMainMid, navManager, openSettingsTarget, runReadinessProbe]);

  const handleCapabilityAction = useCallback((action: string) => {
    if (!isKnownMatrixAction(action)) return;
    if (action === "configure_model") {
      openSettingsTarget("models", { view: "connections", anchor: "settings-providers" });
      return;
    }
    if (action === "install_launcher") {
      const readinessData = view.readiness.status === "ready" ? view.readiness.data : null;
      const computerBlocker = blockingReadinessSteps(readinessData).find(
        (step) => (step.id === "computer" || step.id === "claude") && step.action && COMPUTER_HELPER_ACTIONS.has(step.action.id),
      );
      if (computerBlocker?.action) {
        handleReadinessAction(computerBlocker.action.id, computerBlocker);
      } else {
        navigate("/machines");
      }
      return;
    }
    if (action === "reconnect_hub") {
      openSettingsTarget("hub");
      return;
    }
    if (action === "enable_push") {
      openSettingsTarget("notifications", { anchor: "system" });
      return;
    }
    if (action === "connect_channel") {
      if (phone) openSettingsTarget("integrations");
      else onIntegrations();
    }
  }, [view.readiness, handleReadinessAction, openSettingsTarget, phone, onIntegrations]);

  const allLoading = view.presets.status === "loading" && view.matrix.status === "loading" && view.onboarding.status === "loading";
  const anyReady = view.presets.status === "ready" || view.matrix.status === "ready" || view.onboarding.status === "ready";
  const anyForbidden = view.presets.status === "forbidden" || view.matrix.status === "forbidden" || view.onboarding.status === "forbidden";
  const anyError = view.presets.status === "error" || view.matrix.status === "error" || view.onboarding.status === "error";
  if (allLoading || (!anyReady && !anyForbidden && !anyError)) return null;

  if (!anyReady && !anyError && anyForbidden) {
    return (
      <Group anchor="quick-start" title={t("settings-quickstart.title")} right={<Pill data-quickstart-readonly="true">{t("settings-quickstart.read_only_badge")}</Pill>}>
        <div className="flex items-start gap-2.5 px-4 py-3 text-meta text-ink-2" data-quickstart-section="readonly">
          <Icon name="shield" size={15} className="mt-0.5 shrink-0 text-ink-3" />
          <p className="min-w-0 flex-1 leading-relaxed">{t("settings-quickstart.read_only_notice")}</p>
        </div>
      </Group>
    );
  }

  const effectiveMatrixSlice: Slice<CapabilityMatrix> = view.matrix.status === "ready"
    ? { status: "ready", data: applyOfflineToMatrix(view.matrix.data, isOffline) }
    : view.matrix;

  const readinessData = view.readiness.status === "ready" ? view.readiness.data : null;
  const activeBlockers = !isOffline ? blockingReadinessSteps(readinessData) : [];
  const effectiveReadOnlySelfCheck = readOnlySession || view.readiness.status === "forbidden" || view.probe.status === "forbidden";
  const nextOnboardingStep = view.onboarding.status === "ready" && view.onboarding.data.status === "in_progress"
    ? view.onboarding.data.next_step_id
    : undefined;
  const promotedBlocker = nextOnboardingStep
    ? activeBlockers.find((step) => step.id === nextOnboardingStep)
    : undefined;
  const promotedStepId = promotedBlocker && readinessStepActions(promotedBlocker, { readOnly: effectiveReadOnlySelfCheck, hasMainChat }).primary
    ? promotedBlocker.id
    : undefined;

  const hasOnboardingBlock = view.onboarding.status === "ready" || view.onboarding.status === "error";
  const matrixBlock = (effectiveMatrixSlice.status === "ready" || effectiveMatrixSlice.status === "error") ? (
    <CapabilityMatrixBlock slice={effectiveMatrixSlice} onRetry={() => void loadAll(true)} onAction={handleCapabilityAction} />
  ) : null;
  const presetsBlock = (view.presets.status === "ready" || view.presets.status === "error") ? (
    <PresetsBlock
      cond={cond}
      slice={view.presets}
      isOffline={isOffline}
      readOnlySession={readOnlySession}
      onRetry={() => void loadAll(true)}
      onSelect={handleSelectPreset}
      onClosePreview={closePreview}
      onApply={handleApplyPreset}
      onUndo={handleUndoPreset}
      onReloadLatest={handleReloadLatestSettings}
      onOpenManualSettings={openSettingsTarget}
    />
  ) : null;
  const hasAdvanced = Boolean(matrixBlock || presetsBlock);
  const advancedHint = matrixBlock && presetsBlock
    ? t("settings-quickstart.advanced_hint")
    : matrixBlock
      ? t("settings-quickstart.advanced_hint_matrix")
      : t("settings-quickstart.advanced_hint_presets");

  const showSelfCheck = anyReady || view.readiness.status !== "idle" || view.probe.status !== "idle";
  const readinessMachineName = view.readiness.status === "ready" ? (view.readiness.data.machine?.name ?? "") : "";

  return (
    <Group
      anchor="quick-start"
      title={t("settings-quickstart.title")}
      right={<Button size="sm" tone="quiet" icon="retry" busy={cond.refreshing} testId="quickstart-refresh" onClick={() => void loadAll(true)}>{t("settings-quickstart.refresh")}</Button>}
    >
      <div className="divide-y divide-line" data-quickstart-section="active" data-quickstart-manager={targetManager}>
        {view.onboarding.status === "ready" && (
          <OnboardingBlock
            state={view.onboarding.data}
            view={view}
            blockers={activeBlockers}
            isOffline={isOffline}
            readOnlySession={readOnlySession}
            hasMainChat={hasMainChat}
            onStart={() => void runOnboardingMutation("start", "start")}
            onComplete={(id) => void runOnboardingMutation(`complete:${id}`, "complete", id)}
            onSkip={(id) => void runOnboardingMutation(`skip:${id}`, "skip", id)}
            onRepairAction={handleReadinessAction}
          />
        )}
        {view.onboarding.status === "error" && (
          <div className="px-4 py-3.5" data-quickstart-onboarding="error">
            <RetryRow text={t("settings-quickstart.onboarding_load_error")} onRetry={() => void loadAll(true)} alert testAttr="data-onboarding-load-error" />
          </div>
        )}
        {showSelfCheck && (
          <SelfCheckBlock
            readiness={view.readiness}
            probe={view.probe}
            isOffline={isOffline}
            readOnlySession={readOnlySession}
            hasMainChat={hasMainChat}
            promotedStepId={promotedStepId}
            onProbe={() => void runReadinessProbe()}
            onRetryRead={() => void loadAll(true)}
            onReconnect={() => { reconnectNow(); }}
            onOpenHub={() => openSettingsTarget("hub")}
            onAction={handleReadinessAction}
          />
        )}
        {hasAdvanced && (hasOnboardingBlock ? (
          <DisclosureSection
            key={`${targetManager}:${owner}`}
            lazy
            data-quickstart-advanced=""
            testId="quickstart-advanced"
            headerTestId="quickstart-advanced-toggle"
            bodyId={advancedBodyId}
            chevron="start"
            chevronClassName="text-ink-3"
            headerClassName="touch-hit flex w-full min-w-0 cursor-pointer items-center gap-2.5 px-4 py-3 text-left transition-colors hover:bg-hover pointer-coarse:min-h-11"
            bodyClassName="border-t border-line"
            header={
              <span className="min-w-0 flex-1">
                <span className="block text-meta font-medium text-ink-2">{t("settings-quickstart.advanced_title")}</span>
                <span className="mt-0.5 block text-submeta leading-snug text-ink-3">{advancedHint}</span>
              </span>
            }
          >
            <div className="divide-y divide-line">
              {matrixBlock}
              {presetsBlock}
            </div>
          </DisclosureSection>
        ) : (
          <>
            {matrixBlock}
            {presetsBlock}
          </>
        ))}
        {anyForbidden && <SettingsHint>{t("settings-quickstart.read_only_notice")}</SettingsHint>}
      </div>
      {helpTopic && (
        <HelpDialog
          topic={helpTopic.topic}
          machine={readinessMachineName}
          step={helpTopic.step}
          onClose={() => setHelpTopic(null)}
          onAction={(id) => handleReadinessAction(id, helpTopic.step)}
        />
      )}
      {computerDialog && (
        <AddComputer
          open
          confirm={computerDialog.confirm}
          onClose={() => {
            setComputerDialog(null);
            void loadAll(true);
          }}
        />
      )}
    </Group>
  );
}

function RetryRow({ text, onRetry, alert, testAttr }: { text: string; onRetry: () => void; alert?: boolean; testAttr: string }) {
  return (
    <div className={cx("flex flex-wrap items-center justify-between gap-2", !alert && "rounded-control bg-inset px-3 py-2.5")} {...{ [testAttr]: "" }}>
      <p role={alert ? "alert" : undefined} className={cx("min-w-0 flex-1 break-words text-submeta", alert ? "text-red" : "text-ink-2")}>{text}</p>
      <Button size="sm" tone="secondary" icon="retry" onClick={onRetry}>{t("settings-quickstart.retry")}</Button>
    </div>
  );
}

function SelfCheckBlock({
  readiness,
  probe,
  isOffline,
  readOnlySession,
  hasMainChat,
  promotedStepId,
  onProbe,
  onRetryRead,
  onReconnect,
  onOpenHub,
  onAction,
}: {
  readiness: ReadinessSlice;
  probe: ProbeState;
  isOffline: boolean;
  readOnlySession: boolean;
  hasMainChat: boolean;
  promotedStepId?: string;
  onProbe: () => void;
  onRetryRead: () => void;
  onReconnect: () => void;
  onOpenHub: () => void;
  onAction: (actionId: string, step: AssistantReadinessStep) => void;
}) {
  const readinessData = readiness.status === "ready" ? readiness.data : null;
  const blockers = blockingReadinessSteps(readinessData);
  const reconnecting = !isOffline && readinessHasCheckingStep(readinessData);
  const readOnly = readOnlySession || readiness.status === "forbidden" || probe.status === "forbidden";
  const unsupported = readiness.status === "unsupported" || probe.status === "unsupported";
  const unavailable = readiness.status === "unavailable";
  const checking = probe.status === "checking";
  const loadingReadiness = readiness.status === "loading";

  type EffectiveStatus = "offline" | "checking" | "forbidden" | "unsupported" | "unavailable" | "error" | "blocked" | "passed" | "failed" | "no_result" | "idle";
  let effectiveStatus: EffectiveStatus = "idle";
  if (isOffline) effectiveStatus = "offline";
  else if (checking) effectiveStatus = "checking";
  else if (readOnly) effectiveStatus = "forbidden";
  else if (unsupported) effectiveStatus = "unsupported";
  else if (unavailable) effectiveStatus = "unavailable";
  else if (probe.status === "failed") effectiveStatus = "failed";
  else if (readiness.status === "error") effectiveStatus = "error";
  else if (blockers.length > 0) effectiveStatus = "blocked";
  else if (loadingReadiness) effectiveStatus = "checking";
  else if (probe.status === "passed") effectiveStatus = "passed";
  else if (probe.status === "no_result") effectiveStatus = "no_result";

  const pillMeta: Record<EffectiveStatus, { label: string; tone?: PillTone }> = {
    offline: { label: t("settings-quickstart.selfcheck_status_offline"), tone: "orange" },
    checking: { label: t("settings-quickstart.selfcheck_status_checking"), tone: "accent" },
    forbidden: { label: t("settings-quickstart.read_only_badge") },
    unsupported: { label: t("settings-quickstart.selfcheck_status_unsupported") },
    unavailable: { label: t("settings-quickstart.selfcheck_status_unavailable"), tone: "orange" },
    passed: { label: t("settings-quickstart.selfcheck_status_passed"), tone: "green" },
    failed: { label: t("settings-quickstart.selfcheck_status_failed"), tone: "red" },
    no_result: { label: t("settings-quickstart.selfcheck_status_no_result"), tone: "orange" },
    blocked: { label: t("settings-quickstart.selfcheck_status_blocked"), tone: "red" },
    error: { label: t("settings-quickstart.matrix_state_unknown"), tone: "orange" },
    idle: { label: t("settings-quickstart.selfcheck_status_idle") },
  };
  const pill = pillMeta[effectiveStatus];
  // 503 assistant_offline is transient: keep Test AI model visible and usable alongside Retry/Reconnect.
  const showProbeButton = !unsupported && !readOnly;
  const probeBusy = checking || loadingReadiness;

  return (
    <div className="space-y-2.5 px-4 py-3.5" data-quickstart-selfcheck={effectiveStatus}>
      <div className="space-y-1.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <span className="text-meta font-semibold text-ink">{t("settings-quickstart.selfcheck_title")}</span>
            <Pill tone={pill.tone} data-selfcheck-status={effectiveStatus}>{pill.label}</Pill>
          </div>
          {showProbeButton && (
            <Button
              size="sm"
              tone="secondary"
              busy={probeBusy}
              disabled={probeBusy || isOffline}
              testId="quickstart-run-probe"
              onClick={onProbe}
            >
              {probeBusy ? t("settings-quickstart.selfcheck_status_checking") : t("settings-quickstart.selfcheck_run_probe")}
            </Button>
          )}
        </div>
        <p className="text-submeta leading-snug text-ink-3">{t("settings-quickstart.selfcheck_hint")}</p>
      </div>

      {effectiveStatus === "offline" && (
        <div role="status" className="flex flex-col gap-2 rounded-control bg-inset px-3 py-2.5 sm:flex-row sm:items-center sm:justify-between" data-selfcheck-offline="">
          <p className="min-w-0 flex-1 break-words text-submeta leading-snug text-ink-2">{t("settings-quickstart.selfcheck_offline_note")}</p>
          <div className="flex flex-wrap items-center gap-1.5">
            <Button size="sm" tone="secondary" icon="retry" testId="selfcheck-reconnect" onClick={onReconnect}>{t("settings-quickstart.selfcheck_retry_connection")}</Button>
            <Button size="sm" tone="quiet" testId="selfcheck-open-hub" onClick={onOpenHub}>{t("settings-quickstart.action_reconnect_hub")}</Button>
          </div>
        </div>
      )}

      {effectiveStatus === "unavailable" && (
        <div role="status" className="flex flex-col gap-2 rounded-control bg-inset px-3 py-2.5 sm:flex-row sm:items-center sm:justify-between" data-selfcheck-unavailable="">
          <p className="min-w-0 flex-1 break-words text-submeta leading-snug text-ink-2">{t("settings-quickstart.selfcheck_assistant_offline_note")}</p>
          <div className="flex flex-wrap items-center gap-1.5">
            <Button size="sm" tone="secondary" icon="retry" testId="selfcheck-retry-unavailable" onClick={onRetryRead}>{t("settings-quickstart.retry")}</Button>
            <Button size="sm" tone="quiet" testId="selfcheck-reconnect-unavailable" onClick={onReconnect}>{t("settings-quickstart.selfcheck_retry_connection")}</Button>
            <Button size="sm" tone="quiet" testId="selfcheck-open-hub-unavailable" onClick={onOpenHub}>{t("settings-quickstart.action_reconnect_hub")}</Button>
          </div>
        </div>
      )}

      {effectiveStatus === "unsupported" && (
        <p className="text-submeta leading-snug text-ink-3" data-selfcheck-unsupported="">{t("settings-quickstart.selfcheck_unsupported")}</p>
      )}

      {effectiveStatus === "forbidden" && (
        <p className="text-submeta leading-snug text-ink-3" data-selfcheck-forbidden="">{t("settings-quickstart.read_only_notice")}</p>
      )}

      {readiness.status === "error" && !isOffline && !unsupported && !readOnly && (
        <RetryRow text={t("settings-quickstart.selfcheck_read_error")} onRetry={onRetryRead} testAttr="data-selfcheck-read-error" />
      )}

      {reconnecting && effectiveStatus !== "passed" && (
        <p role="status" className="rounded-control bg-inset px-3 py-2 text-submeta leading-snug text-ink-2" data-selfcheck-reconnecting="">
          {t("settings-quickstart.selfcheck_reconnecting_note")}
        </p>
      )}

      {effectiveStatus === "passed" && (
        <div role="status" className="flex items-start gap-2 rounded-control bg-green-tint px-3 py-2 text-submeta text-green" data-selfcheck-passed="">
          <Icon name="check" size={13} className="mt-0.5 shrink-0" />
          <p className="min-w-0 flex-1 break-words leading-snug">{t("settings-quickstart.selfcheck_probe_passed_note")}</p>
        </div>
      )}

      {probe.status === "no_result" && !isOffline && !unsupported && !readOnly && !unavailable && (
        <p role="status" className="rounded-control bg-inset px-3 py-2 text-submeta leading-snug text-ink-2" data-selfcheck-no-result="">
          {t("settings-quickstart.selfcheck_probe_no_result")}
        </p>
      )}

      {probe.status === "failed" && !isOffline && !unsupported && !readOnly && !unavailable && (
        <p role="alert" className="break-words text-submeta leading-snug text-red" data-selfcheck-failed="">
          {t("settings-quickstart.selfcheck_probe_failed", { error: probe.message })}
        </p>
      )}

      {!isOffline && blockers.length > 0 && (
        <div className="space-y-1.5" role="list" aria-label={t("settings-quickstart.selfcheck_title")}>
          {blockers.map((step) => {
            const { primary, alts, unknownAction } = readinessStepActions(step, { readOnly, hasMainChat });
            const hasButtons = Boolean(primary || alts.length > 0);
            const stackButtons = alts.length > 0;
            return (
              <div
                key={step.id}
                role="listitem"
                data-readiness-blocker={step.id}
                data-readiness-state={step.state}
                className={cx(
                  "flex flex-col gap-2 rounded-control bg-inset px-3 py-2",
                  !stackButtons && "sm:flex-row sm:items-center sm:justify-between",
                )}
              >
                <div className="flex min-w-0 flex-1 items-start gap-2.5">
                  <span className="mt-0.5 flex size-6 shrink-0 items-center justify-center rounded-control bg-surface text-ink-2 shadow-hairline">
                    <Icon name={readinessStepIcon(step.id)} size={13} />
                  </span>
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="text-meta font-medium text-ink">
                        {step.title || t("settings-quickstart.selfcheck_blocker_fallback_title")}
                      </span>
                      <Pill tone={step.state === "problem" ? "orange" : "red"}>
                        {t(step.state === "problem" ? "settings-quickstart.matrix_row_degraded" : "settings-quickstart.matrix_row_blocked")}
                      </Pill>
                    </div>
                    {step.detail && <p className="mt-0.5 break-words text-submeta leading-snug text-ink-3">{step.detail}</p>}
                    {unknownAction && (
                      <p className="mt-0.5 break-words text-submeta leading-snug text-ink-3" data-unknown-action={unknownAction}>
                        {t("settings-quickstart.action_unknown_fallback")}
                      </p>
                    )}
                  </div>
                </div>
                {hasButtons && (
                  <div className={cx("flex flex-wrap items-center gap-1.5 pl-8", !stackButtons && "sm:pl-0")}>
                    {primary && (
                      <Button
                        size="sm"
                        tone={promotedStepId === step.id ? "secondary" : "primary"}
                        busy={primary === "test_assistant" && checking}
                        disabled={primary === "test_assistant" && checking}
                        testId={`readiness-action-${step.id}`}
                        onClick={() => onAction(primary, step)}
                      >
                        <span>{actionLabel(primary)}</span>
                        <Icon name="chevronRight" size={12} />
                      </Button>
                    )}
                    {alts.map((altId) => (
                      <Button
                        key={altId}
                        size="sm"
                        tone="quiet"
                        busy={altId === "test_assistant" && checking}
                        disabled={altId === "test_assistant" && checking}
                        testId={`readiness-alt-${step.id}-${altId}`}
                        onClick={() => onAction(altId, step)}
                      >
                        <span>{actionLabel(altId)}</span>
                        <Icon name="chevronRight" size={12} />
                      </Button>
                    ))}
                  </div>
                )}
              </div>
            );
          })}
          <p className="text-submeta leading-snug text-ink-3">{t("settings-quickstart.selfcheck_return_hint")}</p>
        </div>
      )}
    </div>
  );
}

function OnboardingBlock({ state, view, blockers, isOffline, readOnlySession, hasMainChat, onStart, onComplete, onSkip, onRepairAction }: {
  state: OnboardingState;
  view: SetupViewState;
  blockers: AssistantReadinessStep[];
  isOffline: boolean;
  readOnlySession: boolean;
  hasMainChat: boolean;
  onStart: () => void;
  onComplete: (id: OnboardingStepId) => void;
  onSkip: (id: OnboardingStepId) => void;
  onRepairAction: (actionId: string, step: AssistantReadinessStep) => void;
}) {
  const completedCount = state.steps.filter((s) => s.status === "completed").length;
  const skippedCount = state.steps.filter((s) => s.status === "skipped").length;
  const hasSkipped = skippedCount > 0;
  const effectiveReadOnly = view.onboardingReadOnly || readOnlySession;
  const selfCheckReadOnly = readOnlySession || view.readiness.status === "forbidden" || view.probe.status === "forbidden";
  const probeChecking = view.probe.status === "checking";
  // Skipping a step records only that the user skipped it; never count skipped steps as done or style as green pass.
  const badge: { label: string; tone?: PillTone } = state.status === "complete"
    ? hasSkipped
      ? { label: t("settings-quickstart.onboarding_status_settled_with_skips", { count: skippedCount }) }
      : { label: t("settings-quickstart.onboarding_status_complete"), tone: "green" }
    : state.status === "in_progress"
      ? { label: t("settings-quickstart.onboarding_status_in_progress", { done: completedCount, total: state.steps.length }), tone: "accent" }
      : { label: t("settings-quickstart.onboarding_status_not_started") };

  return (
    <div
      className="space-y-3 px-4 py-3.5"
      data-quickstart-onboarding={state.status}
      data-onboarding-has-skipped={hasSkipped ? "true" : undefined}
    >
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-meta font-semibold text-ink">{t("settings-quickstart.onboarding_title")}</span>
            <Pill tone={badge.tone} data-onboarding-status={state.status}>{badge.label}</Pill>
          </div>
          <p className="mt-0.5 text-submeta leading-snug text-ink-3">
            {state.status === "complete"
              ? hasSkipped
                ? t("settings-quickstart.onboarding_skipped_note")
                : t("settings-quickstart.onboarding_complete_note")
              : view.resumed
                ? t("settings-quickstart.onboarding_resumed_note")
                : t("settings-quickstart.onboarding_hint")}
          </p>
        </div>
        {state.status === "not_started" && !effectiveReadOnly && (
          <Button size="sm" tone="primary" busy={view.onboardingBusy === "start"} disabled={view.onboardingBusy !== null || isOffline} testId="onboarding-start" onClick={onStart}>{t("settings-quickstart.onboarding_start")}</Button>
        )}
      </div>
      {hasSkipped && state.status !== "complete" && (
        <p className="text-submeta leading-snug text-ink-3" data-onboarding-skipped-note="">{t("settings-quickstart.onboarding_skipped_note")}</p>
      )}
      {view.onboardingNotice && <p role="status" className="break-words text-submeta text-accent-ink" data-onboarding-notice="">{view.onboardingNotice}</p>}
      {view.onboardingError && <p role="alert" className="break-words text-submeta text-red" data-onboarding-error="">{view.onboardingError}</p>}
      <ol className="space-y-1.5" aria-label={t("settings-quickstart.onboarding_title")}>
        {state.steps.map((step, index) => {
          const done = step.status === "completed";
          const skipped = step.status === "skipped";
          const isNext = state.status === "in_progress" && state.next_step_id === step.id;
          const stepBlocker = isNext && !isOffline ? blockers.find((b) => b.id === step.id) : undefined;
          const repairActions = stepBlocker
            ? readinessStepActions(stepBlocker, { readOnly: selfCheckReadOnly, hasMainChat })
            : undefined;
          const hasPrimaryRepair = Boolean(stepBlocker && repairActions?.primary);
          return (
            <li
              key={step.id}
              data-onboarding-step={step.id}
              data-step-status={step.status}
              aria-current={isNext ? "step" : undefined}
              className={cx(
                "flex flex-col gap-2 rounded-control bg-inset px-3 py-2",
                !hasPrimaryRepair && "sm:flex-row sm:items-center sm:justify-between",
                isNext && "ring-1 ring-accent",
              )}
            >
              <div className={cx("flex min-w-0 flex-1 gap-2.5", isNext ? "items-start" : "items-center")}>
                <span aria-hidden="true" className={cx("flex size-5 shrink-0 items-center justify-center rounded-full text-submeta font-medium tabular-nums", isNext && "mt-0.5", done ? "bg-green-tint text-green" : isNext ? "bg-accent-tint text-accent-ink" : "bg-field text-ink-3")}>
                  {done ? <Icon name="check" size={11} /> : skipped ? <Icon name="arrow-right" size={11} /> : index + 1}
                </span>
                <div className="min-w-0 flex-1">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className={cx("text-meta font-medium", done || skipped ? "text-ink-2" : "text-ink")}>{t(`settings-quickstart.onboarding_step_${step.id}_title`)}</span>
                    {isNext && <Pill tone="accent">{t("settings-quickstart.onboarding_step_next")}</Pill>}
                  </div>
                  {isNext && <p className="text-submeta leading-snug text-ink-3" data-onboarding-step-hint="">{stepBlocker?.detail || t(`settings-quickstart.onboarding_step_${step.id}_hint`)}</p>}
                </div>
              </div>
              <div className={cx("flex flex-wrap items-center gap-1.5 pl-7", !hasPrimaryRepair && "sm:pl-0")}>
                {done && <Pill tone="green">{t("settings-quickstart.onboarding_step_completed")}</Pill>}
                {skipped && <Pill>{t("settings-quickstart.onboarding_step_skipped")}</Pill>}
                {stepBlocker && repairActions?.primary && (
                  <Button
                    size="sm"
                    tone="primary"
                    busy={repairActions.primary === "test_assistant" && probeChecking}
                    disabled={repairActions.primary === "test_assistant" && probeChecking}
                    testId={`onboarding-repair-${step.id}`}
                    onClick={() => onRepairAction(repairActions.primary!, stepBlocker)}
                  >
                    <span>{actionLabel(repairActions.primary)}</span>
                    <Icon name="chevronRight" size={12} />
                  </Button>
                )}
                {stepBlocker && repairActions?.alts.map((altId) => (
                  <Button
                    key={altId}
                    size="sm"
                    tone="quiet"
                    busy={altId === "test_assistant" && probeChecking}
                    disabled={altId === "test_assistant" && probeChecking}
                    testId={`onboarding-repair-alt-${step.id}-${altId}`}
                    onClick={() => onRepairAction(altId, stepBlocker)}
                  >
                    <span>{actionLabel(altId)}</span>
                    <Icon name="chevronRight" size={12} />
                  </Button>
                ))}
                {isNext && !effectiveReadOnly && (
                  <>
                    <Button size="sm" tone={hasPrimaryRepair ? "quiet" : "secondary"} busy={view.onboardingBusy === `complete:${step.id}`} disabled={view.onboardingBusy !== null || isOffline} testId={`onboarding-complete-${step.id}`} onClick={() => onComplete(step.id)}>{t("settings-quickstart.onboarding_mark_done")}</Button>
                    <Button size="sm" tone="quiet" busy={view.onboardingBusy === `skip:${step.id}`} disabled={view.onboardingBusy !== null || isOffline} testId={`onboarding-skip-${step.id}`} onClick={() => onSkip(step.id)}>{t("settings-quickstart.onboarding_skip")}</Button>
                  </>
                )}
              </div>
            </li>
          );
        })}
      </ol>
    </div>
  );
}

function CapabilityMatrixBlock({ slice, onRetry, onAction }: {
  slice: Extract<Slice<CapabilityMatrix>, { status: "ready" | "error" }>;
  onRetry: () => void;
  onAction: (action: CapabilityMatrixAction) => void;
}) {
  const overall = slice.status === "ready" ? slice.data.state : "unknown";
  return (
    <div className="space-y-3 px-4 py-3.5" data-quickstart-matrix={overall}>
      <div>
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-meta font-semibold text-ink">{t("settings-quickstart.matrix_title")}</span>
          <Pill tone={slice.status === "ready" ? MATRIX_TONE[slice.data.state] : undefined} data-matrix-overall={overall}>
            {slice.status === "ready" ? t(`settings-quickstart.matrix_state_${slice.data.state}`) : t("settings-quickstart.matrix_state_unknown")}
          </Pill>
        </div>
        <p className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-quickstart.matrix_hint")}</p>
      </div>
      {slice.status === "error" ? (
        <RetryRow text={t("settings-quickstart.matrix_error")} onRetry={onRetry} testAttr="data-matrix-error" />
      ) : (
        <div className="space-y-1.5" role="list" aria-label={t("settings-quickstart.matrix_title")}>
          {slice.data.capabilities.map((entry) => {
            const knownNext = isKnownMatrixAction(entry.next) ? entry.next : undefined;
            const unknownNext = entry.state !== "ok" && entry.next && !knownNext ? entry.next : undefined;
            const reasonText = entry.state === "ok" || !entry.code
              ? t("settings-quickstart.cap_ready")
              : isKnownMatrixReason(entry.code)
                ? t(`settings-quickstart.reason_${entry.code}`)
                : t("settings-quickstart.reason_unknown");
            return (
              <div key={entry.id} role="listitem" data-capability-row={entry.id} data-capability-state={entry.state} className="flex flex-col gap-2 rounded-control bg-inset px-3 py-2 sm:flex-row sm:items-center sm:justify-between">
                <div className="flex min-w-0 flex-1 items-start gap-2.5">
                  <span className="mt-0.5 flex size-6 shrink-0 items-center justify-center rounded-control bg-surface text-ink-2 shadow-hairline"><Icon name={CAP_ICON[entry.id]} size={13} /></span>
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="text-meta font-medium text-ink">{t(`settings-quickstart.cap_${entry.id}`)}</span>
                      <Pill tone={MATRIX_TONE[entry.state]}>{t(`settings-quickstart.matrix_row_${entry.state}`)}</Pill>
                      {entry.queued && <Pill tone="orange" data-capability-queued="true">{t("settings-quickstart.matrix_queued")}</Pill>}
                    </div>
                    <p className="mt-0.5 break-words text-submeta leading-snug text-ink-3">{reasonText}</p>
                    {unknownNext && (
                      <p className="mt-0.5 break-words text-submeta leading-snug text-ink-3" data-unknown-action={unknownNext}>
                        {t("settings-quickstart.action_unknown_fallback")}
                      </p>
                    )}
                  </div>
                </div>
                {entry.state !== "ok" && knownNext && (
                  <div className="flex shrink-0 pl-8 sm:pl-0">
                    <Button size="sm" tone="quiet" testId={`capability-action-${entry.id}`} onClick={() => onAction(knownNext)}>
                      <span>{t(`settings-quickstart.action_${knownNext}`)}</span>
                      <Icon name="chevronRight" size={12} />
                    </Button>
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}

function ConflictPanel({ scope, conflicts, busy, onReloadLatest }: {
  scope: "apply" | "undo";
  conflicts: OnboardPresetConflict[];
  busy: boolean;
  onReloadLatest: () => void;
}) {
  return (
    <div role="alert" data-preset-conflicts={scope} className="space-y-1.5 rounded-control bg-surface px-3 py-2 text-submeta shadow-hairline">
      <div className="break-words font-medium text-ink">
        {t(scope === "apply" ? "settings-quickstart.apply_conflict" : "settings-quickstart.conflict_undo_title")}
      </div>
      <p className="break-words leading-snug text-ink-3">{t("settings-quickstart.conflict_note")}</p>
      <ul className="space-y-1" role="list">
        {conflicts.map((conflict) => (
          <li key={conflict.key} role="listitem" data-conflict-row={conflict.key} className="break-words leading-snug text-ink-2">
            <span className="font-medium text-ink">{t(PRESET_KEY_LABEL[conflict.key])}</span>
            <span className="mx-1 text-ink-3">{"\u00b7"}</span>
            <span>{t("settings-quickstart.conflict_expected", { value: presetValueLabel(conflict.key, conflict.expected) })}</span>
            <span className="mx-1 text-ink-3">{"\u00b7"}</span>
            <span>{t("settings-quickstart.conflict_actual", { value: presetValueLabel(conflict.key, conflict.actual) })}</span>
          </li>
        ))}
      </ul>
      <div className="pt-1">
        <Button size="sm" tone="secondary" icon="retry" busy={busy} testId="preset-reload-latest" onClick={onReloadLatest}>
          {t("settings-quickstart.preview_refresh")}
        </Button>
      </div>
    </div>
  );
}

function PresetsBlock({ cond, slice, isOffline, readOnlySession, onRetry, onSelect, onClosePreview, onApply, onUndo, onReloadLatest, onOpenManualSettings }: {
  cond: ConditionalState;
  slice: Extract<Slice<OnboardPreset[]>, { status: "ready" | "error" }>;
  isOffline: boolean;
  readOnlySession: boolean;
  onRetry: () => void;
  onSelect: (id: OnboardPresetId) => void;
  onClosePreview: () => void;
  onApply: () => void;
  onUndo: () => void;
  onReloadLatest: () => void;
  onOpenManualSettings: (cat: V2CategoryId, opts?: CategoryNavigationOptions) => void;
}) {
  const effectiveApplyReadOnly = cond.applyReadOnly || readOnlySession || cond.preview?.can_apply === false;
  const effectiveApplyUnsupported = cond.capability !== "supported" || cond.applyUnsupported || cond.preview?.conditional_apply === false;
  // Conditional apply version 2 returns the exact undo request (including restoring unset), so every real change can be
  // undone right after applying. The summary promises it only when apply itself is enabled and the hub is supported.
  const previewUndoable = Boolean(
    cond.preview
    && !effectiveApplyReadOnly
    && !effectiveApplyUnsupported
    && cond.preview.changes.length > 0,
  );
  const selectedCatalogPreset = slice.status === "ready" && cond.selectedPreset
    ? slice.data.find((item) => item.id === cond.selectedPreset)
    : undefined;
  const breakdown = cond.preview ? previewBreakdown(selectedCatalogPreset, cond.preview) : null;
  const hasUnsupported = Boolean(breakdown && breakdown.unsupported.length > 0);
  const needsManualSafety = Boolean(breakdown?.changes.some((c) => c.key === "assistant.readonly_mode"));
  const needsManualWorkspace = Boolean(breakdown?.changes.some((c) => c.key === "assistant.task_workspace_preference"));
  const needsManualAutomation = Boolean(breakdown?.changes.some((c) =>
    c.key === "assistant.task_workspace_preference"
    || c.key === "assistant.auto_supervision_mode"
    || c.key === "assistant.autopull_idle_directions",
  ));
  const applyConflict = cond.conflicts?.scope === "apply" ? cond.conflicts.items : null;
  const undoConflict = cond.conflicts?.scope === "undo" ? cond.conflicts.items : null;
  const showApplyErrorInPreview = Boolean(
    cond.applyFailure
    && cond.applyFailure.kind !== "conflict"
    && cond.applyFailure.kind !== "forbidden"
    && cond.applyFailure.kind !== "unsupported"
    && cond.selectedPreset,
  );
  const showApplyErrorUnderBanner = Boolean(cond.applied && cond.applyFailure && cond.applyFailure.kind !== "conflict" && !cond.selectedPreset);

  return (
    <div className="space-y-3 px-4 py-3.5" data-quickstart-presets="">
      <div>
        <div className="text-meta font-semibold text-ink">{t("settings-quickstart.presets_title")}</div>
        <p className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-quickstart.presets_hint")}</p>
      </div>
      {slice.status === "error" ? (
        <RetryRow text={t("settings-quickstart.presets_error")} onRetry={onRetry} testAttr="data-presets-error" />
      ) : (
        <>
          <div className="grid grid-cols-1 gap-2 sm:grid-cols-2" data-preset-grid="">
            {slice.data.map((preset) => {
              const selected = cond.selectedPreset === preset.id;
              return (
                <button key={preset.id} type="button" aria-pressed={selected} disabled={cond.applying} data-preset-card={preset.id} onClick={() => onSelect(preset.id)} className={cx("flex min-w-0 items-start gap-2.5 rounded-control px-3 py-2.5 text-left transition-colors hover:bg-hover disabled:opacity-50", selected ? "bg-accent-tint/40 ring-1 ring-accent" : "bg-inset shadow-hairline")}>
                  <span className="mt-0.5 flex size-6 shrink-0 items-center justify-center rounded-control bg-surface text-ink-2 shadow-hairline"><Icon name={PRESET_ICON[preset.id]} size={13} /></span>
                  <span className="min-w-0 flex-1">
                    <span className="block text-meta font-medium text-ink">{t(`settings-quickstart.preset_${preset.id}_title`)}</span>
                    <span className="mt-0.5 block text-submeta leading-snug text-ink-3">{t(`settings-quickstart.preset_${preset.id}_hint`)}</span>
                  </span>
                </button>
              );
            })}
          </div>
          {cond.applied && (
            <div role="status" data-preset-applied={cond.applied.presetId} className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-green-tint px-3 py-2 text-submeta text-green">
              <span className="flex min-w-0 flex-1 items-center gap-1.5">
                <Icon name="check" size={13} className="shrink-0" />
                <span className="min-w-0 break-words">{cond.applied.applied ? t("settings-quickstart.apply_done", { preset: t(`settings-quickstart.preset_${cond.applied.presetId}_title`) }) : t("settings-quickstart.apply_unchanged")}</span>
              </span>
              {cond.applied.undo && !cond.conflicts && !effectiveApplyReadOnly && !effectiveApplyUnsupported && !isOffline && (
                <Button size="sm" tone="secondary" icon="undo" busy={cond.applying} testId="preset-undo" onClick={onUndo}>{t("settings-quickstart.apply_undo")}</Button>
              )}
            </div>
          )}
          {undoConflict && (
            <ConflictPanel scope="undo" conflicts={undoConflict} busy={cond.refreshing} onReloadLatest={onReloadLatest} />
          )}
          {showApplyErrorUnderBanner && cond.applyFailure && (
            <p role="alert" className="break-words text-submeta text-red" data-preset-apply-error="">{mutationFailureText(cond.applyFailure)}</p>
          )}
          {cond.selectedPreset && (
            <div className="space-y-2.5 rounded-control bg-inset p-3 shadow-hairline" data-preset-preview={cond.selectedPreset}>
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex min-w-0 flex-wrap items-center gap-2">
                  <span className="text-meta font-semibold text-ink">{t("settings-quickstart.preview_title", { preset: t(`settings-quickstart.preset_${cond.selectedPreset}_title`) })}</span>
                  {cond.preview && breakdown && !cond.previewLoading && (
                    <Pill
                      tone={breakdown.changes.length > 0 ? "accent" : hasUnsupported ? "orange" : "green"}
                      data-preview-count={String(breakdown.changes.length)}
                      data-preview-has-unsupported={hasUnsupported ? "true" : undefined}
                    >
                      {breakdown.changes.length > 0
                        ? t("settings-quickstart.preview_changes", { count: breakdown.changes.length })
                        : hasUnsupported
                          ? t("settings-quickstart.preview_supported_no_changes")
                          : t("settings-quickstart.preview_no_changes")}
                    </Pill>
                  )}
                </div>
                <Button size="sm" tone="quiet" disabled={cond.applying} onClick={onClosePreview}>{t("common.close")}</Button>
              </div>
              {cond.previewLoading && <Loading label={t("settings-quickstart.preview_loading")} />}
              {cond.previewError && (
                cond.previewUnsupportedRoute ? (
                  <p className="break-words text-submeta leading-snug text-ink-3" data-preview-unsupported-route="true">{t("settings-quickstart.preview_unsupported_route")}</p>
                ) : (
                  <RetryRow text={previewFailureText(cond.previewError)} onRetry={() => onSelect(cond.selectedPreset!)} alert testAttr="data-preview-error" />
                )
              )}
              {cond.preview && breakdown && !cond.previewLoading && (
                <>
                  <div className="text-submeta font-medium text-ink-3" data-preview-comparison-header="">
                    {t("settings-quickstart.preview_now_after")}
                  </div>
                  {breakdown.changes.length === 0 ? (
                    <p className="text-submeta text-ink-2" data-preview-no-changes-note="">
                      {t(hasUnsupported ? "settings-quickstart.preview_supported_already_matches" : "settings-quickstart.preview_already_matches")}
                    </p>
                  ) : (
                    <>
                      <p className="text-submeta leading-snug text-ink-2" data-preset-preview-summary="" data-preview-undoable={previewUndoable ? "true" : "false"}>
                        {t(previewUndoable ? "settings-quickstart.preview_summary_undo" : "settings-quickstart.preview_summary", {
                          count: breakdown.changes.length,
                          items: breakdown.changes
                            .map((diff) => t(PRESET_KEY_LABEL[diff.key]))
                            .join(t("settings-quickstart.list_separator")),
                        })}
                      </p>
                      <div className="space-y-1.5" data-preview-group="changes">
                        <div className="text-submeta font-medium text-ink-2">{t("settings-quickstart.preview_group_changes")}</div>
                        <ul className="divide-y divide-line rounded-control bg-surface px-2.5 shadow-hairline" data-preview-diff-list="">
                          {breakdown.changes.map((diff) => (
                            <li key={diff.key} data-preview-diff={diff.key} className="flex flex-col gap-0.5 py-1.5 text-submeta sm:flex-row sm:items-center sm:justify-between sm:gap-2">
                              <span className="font-medium text-ink">{t(PRESET_KEY_LABEL[diff.key])}</span>
                              <span className="flex flex-wrap items-center gap-1 text-ink-2">
                                <span className="text-ink-3">{presetValueLabel(diff.key, diff.before)}</span>
                                <Icon name="arrow-right" size={11} className="shrink-0 text-ink-3" />
                                <span className="font-medium text-ink">{presetValueLabel(diff.key, diff.after)}</span>
                              </span>
                            </li>
                          ))}
                        </ul>
                      </div>
                    </>
                  )}
                  {breakdown.unchanged.length > 0 && (
                    <div className="space-y-1.5" data-preview-group="unchanged">
                      <div className="text-submeta font-medium text-ink-3">{t("settings-quickstart.preview_group_unchanged")}</div>
                      <ul className="divide-y divide-line rounded-control bg-surface px-2.5 shadow-hairline" data-preview-unchanged-list="">
                        {breakdown.unchanged.map((setting) => (
                          <li key={setting.key} data-preview-unchanged={setting.key} className="flex flex-col items-start gap-0.5 py-1.5 text-submeta sm:flex-row sm:items-center sm:justify-between sm:gap-2">
                            <span className="text-ink-2">{t(PRESET_KEY_LABEL[setting.key])}</span>
                            <span className="flex flex-wrap items-center gap-1.5 text-ink-3">
                              <span>{presetValueLabel(setting.key, setting.value)}</span>
                              <Pill>{t("settings-quickstart.preview_unchanged_badge")}</Pill>
                            </span>
                          </li>
                        ))}
                      </ul>
                    </div>
                  )}
                  {breakdown.unsupported.length > 0 && (
                    <div className="space-y-1.5" data-preview-group="unsupported">
                      <div className="text-submeta font-medium text-ink-3">{t("settings-quickstart.preview_group_unsupported")}</div>
                      <ul className="divide-y divide-line rounded-control bg-surface px-2.5 shadow-hairline" data-preview-unsupported-list="">
                        {breakdown.unsupported.map((item) => (
                          <li key={item.key} data-preview-unsupported={item.key} className="flex flex-col items-start gap-0.5 py-1.5 text-submeta sm:flex-row sm:items-center sm:justify-between sm:gap-2">
                            <span className="text-ink-2">
                              {isKnownPresetKey(item.key) ? t(PRESET_KEY_LABEL[item.key]) : t("settings-quickstart.preview_unsupported_other")}
                            </span>
                            <Pill tone="orange">{t("settings-quickstart.preview_unsupported_badge")}</Pill>
                          </li>
                        ))}
                      </ul>
                    </div>
                  )}
                  {applyConflict && (
                    <ConflictPanel scope="apply" conflicts={applyConflict} busy={cond.previewLoading} onReloadLatest={onReloadLatest} />
                  )}
                  {showApplyErrorInPreview && cond.applyFailure && (
                    <p role="alert" className="break-words text-submeta text-red" data-preset-apply-error="">{mutationFailureText(cond.applyFailure)}</p>
                  )}
                  {breakdown.changes.length > 0 && !applyConflict && (
                    <div className="flex flex-col gap-2 pt-1">
                      {effectiveApplyReadOnly ? (
                        <p className="min-w-0 flex-1 break-words text-submeta text-ink-3" data-preset-apply-readonly="true">{t("settings-quickstart.apply_read_only")}</p>
                      ) : effectiveApplyUnsupported ? (
                        <div className="flex flex-col gap-2" data-preset-apply-unsupported="true">
                          <p className="min-w-0 flex-1 break-words text-submeta leading-snug text-ink-3">{t("settings-quickstart.apply_unsupported")}</p>
                          {(needsManualSafety || needsManualAutomation) && (
                            <div className="flex flex-wrap items-center gap-1.5">
                              {needsManualSafety && (
                                <Button
                                  size="sm"
                                  tone="secondary"
                                  testId="preset-manual-safety"
                                  onClick={() => onOpenManualSettings("safety", { anchor: "assistant-write-boundary" })}
                                >
                                  <span>{t("settings-quickstart.preset_manual_safety")}</span>
                                  <Icon name="chevronRight" size={12} />
                                </Button>
                              )}
                              {needsManualAutomation && (
                                <Button
                                  size="sm"
                                  tone="secondary"
                                  testId="preset-manual-automation"
                                  onClick={() => onOpenManualSettings("automation", { anchor: needsManualWorkspace ? "workspace-preference" : "dispatch-tasks" })}
                                >
                                  <span>{t("settings-quickstart.preset_manual_automation")}</span>
                                  <Icon name="chevronRight" size={12} />
                                </Button>
                              )}
                            </div>
                          )}
                        </div>
                      ) : isOffline ? (
                        <p className="min-w-0 flex-1 break-words text-submeta text-ink-3" data-preset-apply-offline="true">{t("settings-quickstart.apply_offline")}</p>
                      ) : (
                        <div className="flex flex-wrap items-center justify-end gap-2">
                          <Button size="sm" tone="quiet" disabled={cond.applying} onClick={onClosePreview}>{t("common.cancel")}</Button>
                          <Button size="sm" tone="primary" busy={cond.applying} testId="preset-apply-confirm" onClick={onApply}>{t("settings-quickstart.apply_confirm")}</Button>
                        </div>
                      )}
                    </div>
                  )}
                </>
              )}
            </div>
          )}
          {cond.selectedPreset && !cond.preview && !cond.previewLoading && cond.applyFailure && cond.applyFailure.kind !== "conflict" && !applyConflict && (
            <p role="alert" className="break-words text-submeta text-red" data-preset-apply-error="">{mutationFailureText(cond.applyFailure)}</p>
          )}
        </>
      )}
    </div>
  );
}
