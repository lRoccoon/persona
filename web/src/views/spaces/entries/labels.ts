// Static i18n key maps for the space entries. The keys are full literals here (the i18n key-literal guard allows a
// whole key held in a variable); callers index these maps instead of building `t(\`ns.${x}\`)` at runtime.
import { t } from "../../../i18n";
import type { AttentionMode } from "../../../lib/space-entries";

export const CAPTURE_STATUS_KEY: Record<string, string> = {
  new: "space-entries.capture_status_new",
  sorted: "space-entries.capture_status_sorted",
  filed: "space-entries.capture_status_filed",
  dismissed: "space-entries.capture_status_dismissed",
  failed: "space-entries.capture_status_failed",
};

export function captureStatusLabel(status: string): string {
  return t(CAPTURE_STATUS_KEY[status] ?? "space-entries.capture_status_new");
}

// The seven CaptureSource values the server accepts (assistantwire/captures.go): a capture may arrive from any of the
// user's devices and surfaces, so the list must label each real source instead of hard-coding Web. Unknown newer
// sources fall back to the raw wire string.
export const CAPTURE_SOURCE_KEY: Record<string, string> = {
  web: "space-entries.capture_source_web",
  share_ios: "space-entries.capture_source_share_ios",
  share_android: "space-entries.capture_source_share_android",
  watch: "space-entries.capture_source_watch",
  siri: "space-entries.capture_source_siri",
  feishu: "space-entries.capture_source_feishu",
  shortcut: "space-entries.capture_source_shortcut",
};

export function captureSourceLabel(source: string | undefined): string {
  if (!source) return "";
  const key = CAPTURE_SOURCE_KEY[source];
  return key ? t(key) : source;
}

export const ATTENTION_MODE_KEY: Record<AttentionMode, string> = {
  normal: "space-entries.mode_normal",
  fragment: "space-entries.mode_fragment",
  immersive: "space-entries.mode_immersive",
  quiet: "space-entries.mode_quiet",
};

export function attentionModeLabel(mode: string): string {
  return t(ATTENTION_MODE_KEY[(mode as AttentionMode)] ?? ATTENTION_MODE_KEY.normal);
}

export const RECORDING_KIND_KEY: Record<string, string> = {
  meeting: "space-entries.recording_kind_meeting",
  note: "space-entries.recording_kind_note",
  day: "space-entries.recording_kind_day",
};

export function recordingKindLabel(kind: string | undefined): string {
  return t(RECORDING_KIND_KEY[kind ?? ""] ?? "space-entries.recording_kind_note");
}

export const RECORDING_STATE_KEY: Record<string, string> = {
  pending: "space-entries.recording_state_pending",
  ready: "space-entries.recording_state_ready",
  failed: "space-entries.recording_state_failed",
};

export function recordingStateLabel(state: string | undefined): string | null {
  if (!state) return null;
  return t(RECORDING_STATE_KEY[state] ?? "space-entries.recording_state_pending");
}

/** Preset interval choices for the compact task form, in minutes; the labels are catalog keys. */
export const TASK_INTERVAL_OPTIONS: readonly { minutes: number; key: string; testId: string }[] = [
  { minutes: 30, key: "space-entries.interval_30", testId: "space-task-interval-30" },
  { minutes: 60, key: "space-entries.interval_60", testId: "space-task-interval-60" },
  { minutes: 120, key: "space-entries.interval_120", testId: "space-task-interval-120" },
  { minutes: 360, key: "space-entries.interval_360", testId: "space-task-interval-360" },
];

/** Preset attention durations, in minutes; the labels are catalog keys. */
export const ATTENTION_DURATION_OPTIONS: readonly { minutes: number; key: string }[] = [
  { minutes: 30, key: "space-entries.duration_30" },
  { minutes: 60, key: "space-entries.duration_60" },
  { minutes: 120, key: "space-entries.duration_120" },
  { minutes: 240, key: "space-entries.duration_240" },
  { minutes: 480, key: "space-entries.duration_480" },
];
