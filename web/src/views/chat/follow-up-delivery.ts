import { canonicalLauncher, sessionActualLauncher } from "../../lib/assistant-models";
import { explicitLauncherModel } from "../../lib/compatibility";
import { activityOf } from "../../lib/format";
import type { Session } from "../../lib/types";
import { versionTooOld } from "../../lib/ultracode";

export type FollowUpDeliveryMode = "send" | "immediate" | "queue";

interface TurnOptions {
  launcher?: string;
  model?: string;
  effort?: string;
  permissionMode?: string;
}

function hasNativeQueue(row: Session): boolean {
  return (row.queued?.length ?? 0) > (row.queued_relayed ?? 0);
}

/** The writing capabilities and legacy native queues the hub exposes on Agent rows. */
export function agentQueuesFollowUp(row: Session): boolean {
  return hasNativeQueue(row) || Boolean(row.capabilities?.queue_edit || row.capabilities?.queue_send_now) ||
    row.space_kind === "codex_app" || row.agent === "agy" ||
    (row.source_kind !== "runtime" && (!row.agent || row.agent === "claude"));
}

function changesTurnOptions(row: Session, next?: TurnOptions): boolean {
  if (!next) return false;
  const launcher = sessionActualLauncher(row);
  const model = explicitLauncherModel(next.model);
  return Boolean(
    (next.launcher && launcher && canonicalLauncher(next.launcher) !== canonicalLauncher(launcher)) ||
    (model && model !== row.model && model !== row.requested_model) ||
    (next.effort && next.effort !== row.effort) ||
    (next.permissionMode && row.permission_mode && next.permissionMode !== row.permission_mode),
  );
}

/** Pre-send UI prediction from the visible row and settings. The receipt owns races and runtime-only fallbacks. */
export function followUpDeliveryMode(row: Session | undefined, {
  assistant, interject, backgroundEnded, heldBackground, cardWaits, next, claudeVersion,
}: {
  assistant: boolean;
  interject: boolean;
  backgroundEnded: boolean;
  heldBackground: boolean;
  cardWaits: boolean;
  next?: TurnOptions;
  claudeVersion?: string;
}): FollowUpDeliveryMode {
  if (!row) return "send";
  const state = activityOf(row);
  if (row.compaction?.state === "running" || state === "needs_you" || (cardWaits && state !== "offline")) return "queue";
  if (state !== "working") return "send";
  if (heldBackground) return "queue";
  if (backgroundEnded) return "send";
  if (row.pending_interactions || row.pending_switch || row.bypass_pending) return "queue";

  if (!assistant) {
    if (agentQueuesFollowUp(row)) return "queue";
    return row.agent === "codex" ? "immediate" : "send";
  }
  if (!interject || hasNativeQueue(row) || changesTurnOptions(row, next)) return "queue";
  // Antigravity can steer an ordinary turn. Native Claude Code can move its current work to the background.
  const agy = row.agent === "agy" && row.status === "working" && !row.guest && row.origin !== "inbox";
  const claude = row.agent === "claude" && row.source_kind !== "runtime" && !row.runtime && !versionTooOld(claudeVersion, [2, 1, 139]);
  return agy || claude ? "immediate" : "queue";
}
