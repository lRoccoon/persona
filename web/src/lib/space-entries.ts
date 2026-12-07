// The four space core entries (#24958) on a domain space's home (`/tracks/<slug>`): quick capture (#13530),
// attention modes (#13531), the space's scheduled tasks and its recordings (#13529). Every `space` here is a domain
// track slug (`lib/tracks.ts`), never the older machine-workspace `space_name` of `views/SpacePage.tsx`.
//
// The server contracts are stable and live:
// - GET/POST /api/v1/assistant/captures (CaptureCreate/Capture in server/internal/assistantwire/captures.go)
// - GET/PUT  /api/v1/assistant/attention (Attention/AttentionSet in server/internal/assistantwire/attention.go)
// - GET/POST/PUT/DELETE /api/v1/assistant/tasks with `space` and `topic_policy`
//   (server/internal/assistant/schedule/schedule_space.go; `topic_policy` maps to fresh_each_run)
// - GET /api/v1/recordings merges track-saved recordings, each row carrying `space`
//   (server/internal/modules/recording/kb_recordings.go, recordingwire.RecordingState)
import { api, enc } from "./api";
import { taskBody, type Task } from "./routines";

// ── Quick capture (#13530) ──────────────────────────────────────────────────

export type CaptureKind = "text" | "url" | "voice";
export type CaptureStatus = "new" | "sorted" | "filed" | "dismissed" | "failed";

export interface CaptureSort {
  track?: string;
  action?: string;
  title?: string;
  deep?: boolean;
  confidence?: number;
  model?: string;
  at?: string;
  auto_file?: boolean;
}

export interface CaptureFiledTo {
  kind: "space_file";
  track?: string;
  ref: string;
}

/** assistantwire.Capture as the web reads it; unknown newer fields stay on the wire but are not modelled. */
export interface Capture {
  id: string;
  client_id: string;
  created_at: string;
  source: string;
  kind: CaptureKind | string;
  text: string;
  url?: string;
  space_hint?: string;
  status: CaptureStatus | string;
  sort?: CaptureSort | null;
  filed_to?: CaptureFiledTo | null;
  categories?: string[];
  tagged?: boolean;
}

export interface CaptureAccepted {
  id: string;
  status: string;
  duplicate?: boolean;
}

/** A device-made id for one capture, sent again on retry so the hub delivers it once (CaptureCreate.ClientID). */
export function newCaptureClientId(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") return crypto.randomUUID();
  return `web-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
}

/** Accepts a pasted link with or without a scheme; returns the canonical http(s) URL or null when it is not a link. */
export function normalizeCaptureUrl(raw: string): string | null {
  const value = raw.trim();
  if (!value) return null;
  const withScheme = /^[a-z][a-z0-9+.-]*:\/\//i.test(value) ? value : `https://${value}`;
  try {
    const url = new URL(withScheme);
    if (url.protocol !== "http:" && url.protocol !== "https:") return null;
    if (!url.hostname) return null;
    return url.toString();
  } catch {
    return null;
  }
}

/** GET /assistant/captures[?status=], newest first. An answer without a list is an empty list. */
export async function listCaptures(status?: string, signal?: AbortSignal): Promise<Capture[]> {
  const query = status ? `?status=${enc(status)}` : "";
  const reply = await api<{ captures?: Capture[] }>(`/assistant/captures${query}`, { signal });
  return Array.isArray(reply?.captures) ? reply.captures : [];
}

export interface CreateCaptureInput {
  text?: string;
  url?: string;
  kind?: CaptureKind;
  /** The track the capture belongs to: the hub tags it and never sorts it elsewhere. */
  spaceHint?: string;
  clientId?: string;
}

/** POST /assistant/captures with source "web". 202 for a new capture, 200 with duplicate=true on a client-id retry. */
export async function createCapture(input: CreateCaptureInput): Promise<CaptureAccepted> {
  const url = input.url ? normalizeCaptureUrl(input.url) ?? undefined : undefined;
  const body: Record<string, unknown> = {
    client_id: input.clientId ?? newCaptureClientId(),
    source: "web",
    kind: input.kind ?? (url ? "url" : "text"),
  };
  const text = input.text?.trim();
  if (text) body.text = text;
  if (url) body.url = url;
  if (input.spaceHint) body.space_hint = input.spaceHint;
  return api<CaptureAccepted>("/assistant/captures", { method: "POST", json: body });
}

/** Captures still waiting for the sorter (the card's badge number). */
export function pendingCaptureCount(captures: readonly Capture[]): number {
  return captures.filter((c) => c.status === "new" || c.status === "failed").length;
}

// ── Attention modes (#13531) ────────────────────────────────────────────────

export type AttentionMode = "normal" | "fragment" | "immersive" | "quiet";

/** The modes a client may set, normal first (assistantwire.AttentionModes). */
export const ATTENTION_MODES: readonly AttentionMode[] = ["normal", "fragment", "immersive", "quiet"];

/** Minutes choices for a timed mode; the server accepts 1..1440. */
export const ATTENTION_DURATION_PRESETS: readonly number[] = [30, 60, 120, 240, 480];

export interface AttentionFocus {
  track?: string;
  machine_id?: string;
  session_id?: string;
}

/** assistantwire.Attention: the mode in force. */
export interface AttentionState {
  mode: AttentionMode | string;
  until?: string;
  set_by?: string;
  set_at?: string;
  focus?: AttentionFocus | null;
}

/** GET /assistant/attention's answer. `can_write` is false for a scoped client that may only read. */
export interface AttentionReply {
  attention: AttentionState;
  modes?: string[];
  can_write?: boolean;
  max_minutes?: number;
}

export async function getAttention(signal?: AbortSignal): Promise<AttentionReply> {
  return api<AttentionReply>("/assistant/attention", { signal });
}

export interface SetAttentionInput {
  mode: AttentionMode;
  /** Minutes for a timed mode; ignored for normal. Defaults to one hour. */
  minutes?: number;
  /** Immersive focus; the space entry passes `{ track: slug }`. */
  focus?: AttentionFocus | null;
}

/** PUT /assistant/attention. Every mode but normal needs minutes 1..1440 and ends by itself. */
export async function setAttention(input: SetAttentionInput): Promise<AttentionReply> {
  const body: Record<string, unknown> = { mode: input.mode };
  if (input.mode !== "normal") {
    body.minutes = input.minutes ?? 60;
    if (input.focus) body.focus = input.focus;
  }
  return api<AttentionReply>("/assistant/attention", { method: "PUT", json: body });
}

/** Mirrors the server's Effective(): a timed mode is active only while its `until` is still in the future. */
export function attentionActive(attention: Pick<AttentionState, "mode" | "until"> | null | undefined, now: number = Date.now()): boolean {
  if (!attention || attention.mode === "normal" || !ATTENTION_MODES.includes(attention.mode as AttentionMode)) return false;
  if (!attention.until) return false;
  return new Date(attention.until).getTime() > now;
}

/** Whole milliseconds left in a timed mode (0 once it has ended). */
export function attentionRemainingMs(attention: Pick<AttentionState, "until"> | null | undefined, now: number = Date.now()): number {
  if (!attention?.until) return 0;
  return Math.max(0, new Date(attention.until).getTime() - now);
}

// ── Space scheduled tasks (#13529 on /assistant/tasks) ─────────────────────

export type SpaceTaskSchedule = "daily" | "weekdays" | "interval";
export type SpaceTopicPolicy = "continue" | "new";

export interface SpaceTaskCreate {
  space: string;
  title: string;
  prompt: string;
  schedule: SpaceTaskSchedule;
  /** "HH:MM" in the user's time zone for daily/weekdays. */
  time?: string;
  /** Interval length in minutes (server bounds 5..10080). */
  everyMinutes?: number;
  topicPolicy: SpaceTopicPolicy;
}

/** Builds the POST body for the compact space task form. It sends only the rule the form owns; the server fills the
 *  rest and CheckTask validates it (daily needs HH:MM, interval needs 5..10080 minutes). */
export function spaceTaskBody(input: SpaceTaskCreate): Record<string, unknown> {
  const body: Record<string, unknown> = {
    title: input.title.trim(),
    prompt: input.prompt.trim(),
    enabled: true,
    space: input.space,
    topic_policy: input.topicPolicy,
  };
  if (input.schedule === "interval") {
    body.repeat = "interval";
    body.every_minutes = input.everyMinutes ?? 60;
    body.time = "";
    body.weekdays = [];
  } else {
    body.repeat = "daily";
    body.time = input.time || "09:00";
    // 1 = Monday … 7 = Sunday; the server stores an empty list for all seven days.
    body.weekdays = input.schedule === "weekdays" ? [1, 2, 3, 4, 5] : [];
    body.every_minutes = 0;
  }
  return body;
}

/** GET /assistant/tasks (the assistant's scheduled routines, all spaces); an answer without a list is empty. */
export async function listAssistantTasks(signal?: AbortSignal): Promise<Task[]> {
  const reply = await api<{ tasks?: Task[] }>("/assistant/tasks", { signal });
  return Array.isArray(reply?.tasks) ? reply.tasks : [];
}

/** The tasks that belong to one domain space (#13529 `Task.space`); the assistant's own tasks have no space. */
export function tasksForSpace(tasks: readonly Task[], slug: string): Task[] {
  return tasks.filter((task) => (task.space ?? "") === slug);
}

/** POST /assistant/tasks with the space and topic policy. */
export async function createSpaceTask(input: SpaceTaskCreate): Promise<Task> {
  const reply = await api<{ task: Task }>("/assistant/tasks", { method: "POST", json: spaceTaskBody(input) });
  return reply.task;
}

/** Enables or pauses a task, echoing the full saved row through the same body builder the Routines page uses so the
 *  sparse toggle cannot drop rule fields. */
export async function setSpaceTaskEnabled(task: Task, enabled: boolean): Promise<Task> {
  const next: Task = { ...task, enabled };
  const reply = await api<{ task: Task }>(`/assistant/tasks/${enc(task.id)}`, {
    method: "PUT",
    json: taskBody(next, task),
  });
  return reply.task;
}

export async function deleteAssistantTask(id: string): Promise<void> {
  await api(`/assistant/tasks/${enc(id)}`, { method: "DELETE" });
}

/** How many of a space's tasks are switched on (the card badge). */
export function enabledTaskCount(tasks: readonly Task[]): number {
  return tasks.filter((task) => task.enabled).length;
}

// ── Space recordings (#13529 on GET /recordings) ───────────────────────────

/** The subset of recordingwire.RecordingState the space list renders; `space` is the track slug for track-saved rows. */
export interface SpaceRecordingRow {
  id: string;
  started_at?: string;
  name?: string;
  name_source?: string;
  kind?: string;
  day?: string;
  space?: string;
  complete?: boolean;
  duration?: number;
  duration_seconds?: number;
  recap_state?: string;
  recap_final?: boolean;
  trimmed_at?: string;
}

/** GET /recordings merges knowledge-base and track-saved recordings newest-first; there is no server space filter. */
export async function listRecordings(signal?: AbortSignal): Promise<SpaceRecordingRow[]> {
  const reply = await api<{ recordings?: SpaceRecordingRow[] }>("/recordings", { signal });
  return Array.isArray(reply?.recordings) ? reply.recordings : [];
}

/** The recordings saved into one domain space. */
export function recordingsForSpace(recordings: readonly SpaceRecordingRow[], slug: string): SpaceRecordingRow[] {
  return recordings.filter((recording) => recording.space === slug);
}

/** The row's display title: the hub's name when it has one, else a localized-ish start label supplied by the view. */
export function recordingName(recording: SpaceRecordingRow): string {
  return recording.name?.trim() || "";
}
