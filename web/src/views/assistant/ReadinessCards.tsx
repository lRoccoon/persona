// The readiness cards (the step that blocks the main chat, a failed start or send, the chat-only note): drawn only when
// there is one, so they load then, off the first screen (#20767); the gate that decides stays in Readiness.tsx.
// What the main conversation still needs, above its composer (docs/assistant/onboarding.md 4.4): the first missing step as a card
// (a title, one line why, one button), the "chat only" note, a refused start or send as a card with the original text under
// "Error details" (4.6), and the help those buttons and the local example questions open in place (ReadinessHelp.tsx, a chunk of
// its own). "Add computer" and "Confirm computer" open the
// machines page's own flow (views/machines/AddComputer.tsx) in place where the hub has it (machines_add, machine_trust).
import { useEffect, useRef, useState } from "react";
import {
  agentCLIErrorText,
  classifyAgentCLIUnavailable,
  fetchAgentCLIInstallStatus,
  startAgentCLIInstall,
  type AgentCLIInstallState,
} from "../../lib/agent-cli-install";
import { actionLabel, knownAction, refreshReadiness, runAction, stepActions, type CodedFailure, type HelpTopic, type ReadinessStep } from "../../lib/readiness";
import { Button, cx } from "../../ui/atoms";
import { ErrorDetailsText, ErrorNotice } from "../../ui/ErrorNotice";
import { Icon, type IconName } from "../../ui/icons";
import { t } from "../../i18n";
import { preloadHelp, STEP_TITLE, type ReadinessGate } from "./Readiness";

const CLAUDE_INSTALL_POLL_MS = 2_000;

function stepIcon(step: ReadinessStep): IconName {
  if (step.id === "computer") return "machine";
  if (step.id === "claude") return "terminal";
  return "key";
}

/** The first missing step: its title and line from the hub, its button and the other ways (alt_actions). */
export function ReadinessCard({ gate }: { gate: ReadinessGate }) {
  const step = gate.step;
  const machineId = step?.machine || gate.readiness?.machine?.id || "";
  const canAutoInstallClaude = Boolean(step && step.id === "claude" && step.code === "claude_missing" && machineId);
  const [installState, setInstallState] = useState<AgentCLIInstallState | null>(null);
  const [installError, setInstallError] = useState("");
  const [autoUnsupported, setAutoUnsupported] = useState(false);
  const pollRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const abortRef = useRef<AbortController | null>(null);

  useEffect(() => {
    setInstallState(null);
    setInstallError("");
    setAutoUnsupported(false);
    return () => {
      if (pollRef.current) clearTimeout(pollRef.current);
      abortRef.current?.abort();
    };
  }, [machineId, step?.code]);

  if (!step) return null;
  const runStepAction = (id: string) => runAction(id, { launcher: step.launcher, code: step.code, onHelp: gate.help, onConfirm: gate.confirm, onPickModel: gate.onPickModel });
  const [main, alts] = stepActions(step, gate.picked);
  const problem = step.state === "problem";
  const probe = gate.readiness?.probe;
  const installing = installState?.state === "installing";
  const installed = installState?.state === "installed";

  const stopInstallPoll = () => {
    if (pollRef.current) {
      clearTimeout(pollRef.current);
      pollRef.current = null;
    }
    abortRef.current?.abort();
    abortRef.current = null;
  };

  const pollClaudeInstall = (mid: string) => {
    const ctrl = new AbortController();
    abortRef.current = ctrl;
    const tick = async () => {
      try {
        const rep = await fetchAgentCLIInstallStatus(mid, { cli: "claude", invalidateIfInstalled: true, signal: ctrl.signal });
        if (ctrl.signal.aborted) return;
        const cl = rep.clis.find((c) => c.cli === "claude");
        if (!cl) return;
        setInstallState(cl);
        if (cl.state === "installing") {
          pollRef.current = setTimeout(() => void tick(), CLAUDE_INSTALL_POLL_MS);
          return;
        }
        if (cl.state === "installed") {
          setInstallError("");
          void refreshReadiness({ changed: true });
          return;
        }
        if (cl.state === "failed") {
          setInstallError(cl.error || t("assistant-readiness.auto_install_claude_failed", { error: "" }));
        }
      } catch (err) {
        if (ctrl.signal.aborted) return;
        const unavail = classifyAgentCLIUnavailable(err);
        if (unavail === "old_node" || unavail === "old_hub") {
          setAutoUnsupported(true);
          setInstallState(null);
          gate.help("install_claude");
          return;
        }
        setInstallError(agentCLIErrorText(err));
        setInstallState({ cli: "claude", state: "failed" });
      }
    };
    pollRef.current = setTimeout(() => void tick(), CLAUDE_INSTALL_POLL_MS);
  };

  const runAutoInstallClaude = async () => {
    if (!machineId || installing) return;
    stopInstallPoll();
    setInstallError("");
    setInstallState({ cli: "claude", state: "installing", step: "starting" });
    try {
      const st = await startAgentCLIInstall(machineId, "claude");
      setInstallState(st);
      if (st.state === "installed") {
        void refreshReadiness({ changed: true });
      } else if (st.state === "failed") {
        setInstallError(st.error || "");
      } else {
        pollClaudeInstall(machineId);
      }
    } catch (err) {
      const unavail = classifyAgentCLIUnavailable(err);
      if (unavail === "old_node" || unavail === "old_hub") {
        setAutoUnsupported(true);
        setInstallState(null);
        gate.help("install_claude");
        return;
      }
      setInstallState({ cli: "claude", state: "failed" });
      setInstallError(agentCLIErrorText(err));
    }
  };

  const showAutoPrimary = canAutoInstallClaude && main === "install_claude" && !autoUnsupported;
  const MANUAL_HELP_ID = "install_claude_manual";
  const act = (id: string) => {
    if (id === MANUAL_HELP_ID) {
      runStepAction("install_claude");
      return;
    }
    if (showAutoPrimary && id === "install_claude") {
      void runAutoInstallClaude();
      return;
    }
    runStepAction(id);
  };
  const labelFor = (id: string) => {
    if (id === MANUAL_HELP_ID) return actionLabel("install_claude");
    if (!showAutoPrimary || id !== "install_claude") return actionLabel(id);
    if (installing) return t("assistant-readiness.auto_installing_claude");
    if (installState?.state === "failed") return t("assistant-readiness.auto_install_claude_retry");
    return t("assistant-readiness.auto_install_claude");
  };
  const shownAlts = showAutoPrimary ? [MANUAL_HELP_ID, ...alts] : alts;

  return (
    <div
      // a new key replays the nudge: Enter while blocked lights the card up (and gives it a small shake)
      key={gate.nudged}
      role="status"
      data-testid="readiness-card"
      data-step={step.id}
      data-code={step.code}
      data-nudged={gate.nudged || undefined}
      className="flex items-start gap-3 rounded-card bg-surface px-3.5 py-3 shadow-card"
      style={{ animation: gate.nudged ? "ready-nudge 700ms ease-out both" : "fade-up 220ms ease-out both" }}
    >
      <span className={cx("flex size-8 shrink-0 items-center justify-center rounded-control", problem ? "bg-orange-tint text-orange" : "bg-accent-tint text-accent-ink")}>
        <Icon name={stepIcon(step)} size={15} stroke={2} />
      </span>
      <div className="flex min-w-0 flex-1 flex-col gap-0.5">
        <span className={STEP_TITLE}>{step.title || t("assistant-readiness.one_more_step")}</span>
        {step.detail && <span className="text-tree-row leading-relaxed text-ink-2">{step.detail}</span>}
        {installing && (
          <span data-testid="readiness-claude-installing" className="text-tree-row leading-relaxed text-ink-2">
            {installState?.step
              ? t("assistant-readiness.auto_installing_claude_step", { step: installState.step })
              : t("assistant-readiness.auto_installing_claude")}
          </span>
        )}
        {installed && (
          <span data-testid="readiness-claude-installed" className="text-tree-row leading-relaxed text-green">
            {installState?.version
              ? t("assistant-readiness.auto_install_claude_done", { version: installState.version })
              : t("assistant-readiness.auto_install_claude_done_no_ver")}
          </span>
        )}
        {installError && !installing && (
          <span data-testid="readiness-claude-install-error" className="text-tree-row leading-relaxed text-red">
            {t("assistant-readiness.auto_install_claude_failed", { error: installError })}
          </span>
        )}
        {gate.probeError && !gate.probing ? (
          <span data-testid="readiness-probe" data-failed="" className="text-tree-row leading-relaxed text-red">
            {t("assistant-readiness.probe_failed", { error: gate.probeError })}
          </span>
        ) : (
          probe &&
          !gate.probing && (
            <span data-testid="readiness-probe" className={cx("text-tree-row leading-relaxed", probe.ok ? "text-ink-2" : "text-red")}>
              {probe.ok ? t("assistant-readiness.probe_ok", { answer: probe.answer ?? "" }) : t("assistant-readiness.probe_failed", { error: probe.error ?? "" })}
            </span>
          )
        )}
        {(main || alts.length > 0) && (
          <div className="mt-2 flex flex-wrap items-center gap-1.5">
            {main && (
              <Button
                testId={showAutoPrimary ? "readiness-auto-install-claude" : undefined}
                tone="primary"
                busy={(main === "test_assistant" && gate.probing) || (showAutoPrimary && installing)}
                disabled={showAutoPrimary && installed}
                onClick={() => act(main)}
              >
                {labelFor(main)}
              </Button>
            )}
            {shownAlts.map((id) => (
              <Button key={id} tone="quiet" busy={id === "test_assistant" && gate.probing} onClick={() => act(id)}>
                {labelFor(id)}
              </Button>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}

/** "Chat only" (P1, 4.4): the hub answers by itself without a computer; sending stays as it is. */
export function ChatOnlyNote({ gate }: { gate: ReadinessGate }) {
  if (gate.readiness?.mode !== "chat_only") return null;
  return (
    <div role="status" className="flex min-h-9 items-center gap-2 rounded-[12px] bg-accent-tint px-3 py-1.5 text-tree-row text-ink-2">
      <Icon name="chat" size={13} className="shrink-0 text-accent-ink" />
      <span className="min-w-0 flex-1">{t("assistant-readiness.chat_only")}</span>
      <Button tone="quiet" onClick={() => gate.help("add_computer")}>
        {actionLabel("add_computer")}
      </Button>
    </div>
  );
}

// ── a refused start or send ─────────────────────────────

/** A start or a send that did not go: the hub's words, a button for its code, the original under "Error details" (4.6).
 *  A send's own Retry is its failed bubble's, in the chat above: the card has none, so there is one way to send again. */
export function FailureCard({ failure, onClose, onHelp, onConfirm, onRetry }: { failure: CodedFailure; onClose: () => void; onHelp: (topic: HelpTopic) => void; onConfirm?: () => void; /** Re-send the failed start/send for a transient reconnect/restart code after quiet retries were exhausted: the
 *  button is busy, and presses nothing more, until what it returns settles. */ onRetry?: () => unknown }) {
  const action = failure.action && knownAction(failure.action) ? failure.action : undefined;
  const retryable = Boolean(failure.retryable && onRetry);
  // busy from the press until what it started settles; the ref also turns away a second press before the busy state draws
  const [retrying, setRetrying] = useState(false);
  const pressed = useRef(false);
  const retry = async () => {
    if (pressed.current || !onRetry) return;
    pressed.current = true;
    setRetrying(true);
    try {
      await onRetry();
    } finally {
      pressed.current = false;
      setRetrying(false);
    }
  };
  useEffect(() => (action ? preloadHelp() : undefined), [action]);
  const raw = [failure.detail, failure.requestId && t("assistant-readiness.request_id", { id: failure.requestId })].filter(Boolean).join("\n");
  // the same error notice as a model error over the composer (#5313): the hub's sentence, its buttons, the original
  // folded under Error details, and ✕
  return (
    <ErrorNotice
      role="alert"
      data-testid="readiness-failure"
      data-code={failure.code}
      message={failure.error}
      onDismiss={onClose}
      actions={
        <>
          {retryable && (
            <Button tone="primary" size="sm" className="touch-hit" icon="retry" busy={retrying} onClick={() => void retry()}>
              {t("assistant-readiness.action_retry")}
            </Button>
          )}
          {action && (
            <Button tone="primary" size="sm" className="touch-hit" onClick={() => runAction(action, { launcher: failure.launcher, code: failure.code, onHelp, onConfirm })}>
              {actionLabel(action)}
            </Button>
          )}
        </>
      }
      details={raw ? <ErrorDetailsText text={raw} /> : undefined}
      detailsKind="raw"
    />
  );
}
