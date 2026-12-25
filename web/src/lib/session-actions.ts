// What the chat's ⋯ menu changes on a session: notifications (mutes), the run modes, the name
// (docs/protocol/protocol.md `/mutes`, `/modes`, `/rename`; iOS Pins.togglingMute, SessionModes).
import { t } from "../i18n";
import type { AgentMutes } from "./agent-groups";
import { lookupActiveDescriptor } from "./driver-store";
import { sessionCan, sessionHasRenameTab, sessionHasRenameTitle } from "./format";
import type { DriverDescriptorWire, Session } from "./types";

export interface ModeOption {
  id: string;
  title: string;
  detail: string;
}

interface OptionSpec {
  id: string;
  titleKey: string;
  detailKey: string;
}

// Only ids and catalog keys are fixed at module scope. Translate when an option is read: a catalog can arrive after
// this module, and a module-scope t() result would permanently stay the key it returned before the entry existed.
function option({ id, titleKey, detailKey }: OptionSpec): ModeOption {
  return { id, title: t(titleKey), detail: t(detailKey) };
}

const PERMISSION_MODE_SPECS: OptionSpec[] = [
  { id: "default", titleKey: "lib-session-actions.mode_default", detailKey: "lib-session-actions.mode_default_detail" },
  { id: "acceptEdits", titleKey: "lib-session-actions.mode_accept_edits", detailKey: "lib-session-actions.mode_accept_edits_detail" },
  { id: "plan", titleKey: "lib-session-actions.mode_plan", detailKey: "lib-session-actions.mode_plan_detail" },
  { id: "auto", titleKey: "lib-session-actions.mode_auto", detailKey: "lib-session-actions.mode_auto_detail" },
  { id: "bypassPermissions", titleKey: "lib-session-actions.mode_bypass_permissions", detailKey: "lib-session-actions.mode_bypass_permissions_detail" },
];

export const PERMISSION_MODE_IDS: string[] = PERMISSION_MODE_SPECS.map((m) => m.id);

export function permissionModes(): ModeOption[] {
  return PERMISSION_MODE_SPECS.map((m) => option(m));
}

const commonEfforts = ["low", "medium", "high", "xhigh", "max"];

// The tier names are shared. Each engine keeps its own descriptions.
function effortSpecs(ids: string[], detailPrefix: string): OptionSpec[] {
  return ids.map((id) => ({
    id,
    titleKey: `lib-session-actions.effort_${id}`,
    detailKey: `lib-session-actions.${detailPrefix}_${id}_detail`,
  }));
}

const EFFORT_SPECS = effortSpecs(commonEfforts, "effort");
const CODEX_EFFORT_SPECS = effortSpecs(["minimal", ...commonEfforts, "ultra"], "codex_effort");

export const EFFORT_IDS: string[] = EFFORT_SPECS.map((e) => e.id);
/** Codex's reasoning efforts (node/codex_effort.go). A thread offers those of its model in `Session.efforts`. */
export const CODEX_EFFORT_IDS: string[] = CODEX_EFFORT_SPECS.map((e) => e.id);

export function efforts(): ModeOption[] {
  return EFFORT_SPECS.map((e) => option(e));
}

export function codexEfforts(): ModeOption[] {
  return CODEX_EFFORT_SPECS.map((e) => option(e));
}

export const BYPASS_MODE = "bypassPermissions";

/** What "Allow all" means, said in red where it is on (iOS's warning). */
export function bypassWarning(): string {
  return t("lib-session-actions.bypass_warning");
}

/** An assistant conversation (the main one too) switches to any mode, "Allow all" included: the hub restarts its
 * Claude with the new mode (#2416). So does an agent whose Claude was started with a flag that puts "Allow all" in
 * its mode cycle (`bypass`: Session.bypass_available, or it is in that mode now; #1379). Other agents omit it. */
export function switchableModes(
  assistant: boolean | undefined,
  agent?: string,
  bypass?: boolean,
  driver?: DriverDescriptorWire,
): ModeOption[] {
  const live = lookupActiveDescriptor({ agent, driver });
  const companion = live ? Boolean(live.dispatch?.companion) : agent === "agy";
  const all = assistant || companion || bypass;
  const declared = live ? (live.chat_permission_modes ?? (live.refuses_start_permission_modes ? [] : live.permission_modes)) : undefined;
  return permissionModes()
    .filter((m) => (!declared?.length || declared.includes(m.id)) && (all || m.id !== BYPASS_MODE))
    .map((m) => m.id === BYPASS_MODE && all
      ? { ...m, detail: t("lib-session-actions.mode_bypass_permissions_assistant_detail") }
      : m);
}

/** Whether a running agent's Claude can be switched to "Allow all" (see switchableModes). */
export function canSwitchToBypass(s: Session): boolean {
  return Boolean(s.bypass_available || s.permission_mode === BYPASS_MODE);
}

export function permissionMode(id: string | undefined): ModeOption | undefined {
  const spec = PERMISSION_MODE_SPECS.find((m) => m.id === id);
  return spec ? option(spec) : undefined;
}

export function modeTitle(id?: string): string {
  return id ? (permissionMode(id)?.title ?? id) : "";
}

export function effortTitle(id?: string): string {
  // "auto": no effort set, the model decides (#26534): the panel's "Default", never the raw word
  if (id === "auto") return t("lib-session-actions.effort_auto");
  const spec = id ? CODEX_EFFORT_SPECS.find((e) => e.id === id) : undefined;
  return spec ? t(spec.titleKey) : (id ?? "");
}

/** The two chips (Claude Code's TUI bottom bar). The node says where they work (`capabilities.modes`, #1843): a runtime
 *  that applies them (Orca, Antigravity), never a Claude outside Persona's terminals nor an agent in a terminal whose mode
 *  is its start's (cursor, agy: the node refuses the switch). An older node does not say, and the chips follow the agent:
 *  Claude Code in Persona's terminals, Antigravity's runtime; Codex, agy in a terminal pane and other sources not, as on
 *  iOS and Android (`canChangeModes`). */
export function hasModes(s: Session | undefined): boolean {
  if (!s || s.assistant) return false;
  const c = s.capabilities;
  if (c && c.send === false && !c.terminal) return false;
  if (typeof c?.modes === "boolean") return c.modes;
  const live = lookupActiveDescriptor(s);
  if (s.source_kind) return live ? Boolean(live.dispatch?.companion) : s.agent === "agy";
  return live ? live.family?.toLowerCase() === "claude" : (!s.agent || s.agent === "claude");
}

/** A session's own approval, the first of the modes a session lists (`listedModesOf`): "Launcher default", not "Ask",
 *  since the agent's own settings may already approve everything (#8261). */
function launcherDefault(): ModeOption {
  return { id: "default", title: t("lib-session-actions.mode_launcher_default"), detail: t("lib-session-actions.mode_launcher_default_detail") };
}

/** The permission modes the composer switches a session of an agent that is not Claude Code between (#8261, the node's
 *  `capabilities.permission_modes`): its own approval and Full access, on Paseo's Grok, OpenCode or Codex. Undefined with
 *  fewer than two, for a Persona conversation, and where Claude Code's chips stand (`hasModes`). */
export function listedModesOf(s: Session | undefined): string[] | undefined {
  const modes = s?.capabilities?.permission_modes;
  if (s && nativeCodexModes(s)) return modes?.length ? modes : undefined;
  if (!s || s.assistant || hasModes(s) || !modes || modes.length < 2) return undefined;
  return modes;
}

// Unlike a launcher-backed provider, the native app-server restores a restricted workspace.
// A single advertised choice can restore that boundary when the last change is unconfirmed.
export function nativeCodexModes(s: Session): boolean {
  return codexThread(s) && !olderCodexNode(s);
}

/** A Codex conversation on the native app-server, whatever its node reports: a model or level picked for it waits for the
 *  next message, as the model pill says. */
export function codexThread(s: Session): boolean {
  return s.agent === "codex" && s.source_kind !== "runtime";
}

/** A Persona conversation on Codex whose node reports no `permission_modes` at all, as a node older than them does: it keeps
 *  a pick for the next turn, so the modes are offered as before the choices were reported, during a turn too. False where
 *  the node lists its choices or withdrew them (`[]`), and for a Codex Agent, whose pick such a node refuses. */
export function olderCodexNode(s: Session): boolean {
  return Boolean(s.assistant) && codexThread(s) && !s.capabilities?.permission_modes;
}

/** The listed mode `s` runs in: the one it reports when listed, else its own (`default`): no mode reported is its own. */
export function listedModeNow(s: Session, listed: string[]): string {
  return s.permission_mode && listed.includes(s.permission_mode) ? s.permission_mode : "default";
}

/** A listed mode's name and description: its own approval is "Launcher default", Full access says it can be switched
 *  back (a switch, unlike Claude Code's start-only Full access), the rest as Claude Code names them. */
export function sessionModeOption(id: string, session?: Session): ModeOption {
  if (id === "default" && session && nativeCodexModes(session)) {
    return { id, title: t("chat-sessiondialogs.permission_workspace"), detail: t("chat-sessiondialogs.permission_workspace_detail") };
  }
  return listedModeOption(id);
}

export function listedModeOption(id: string): ModeOption {
  if (id === "default") return launcherDefault();
  if (id === BYPASS_MODE) return { id, title: t("lib-session-actions.mode_bypass_permissions"), detail: t("lib-session-actions.mode_bypass_listed_detail") };
  return permissionMode(id) ?? { id, title: id, detail: "" };
}

/** Thinking effort for sessions with advertised levels and no permission menu. */
export function hasEffortOnly(s: Session | undefined): boolean {
  return Boolean(s && !s.assistant && !hasModes(s) && s.efforts?.length && sessionCan(s, "send"));
}

/** The effort menu's choices: the session's own levels when the node lists them, else live descriptor levels, else Claude Code's. */
export function effortOptions(s: Session): ModeOption[] {
  const ids = s.efforts?.length
    ? s.efforts
    : lookupActiveDescriptor(s)?.effort_levels?.filter((id) => CODEX_EFFORT_IDS.includes(id));
  if (!ids?.length) return efforts();
  return ids.map((id) => {
    const spec = CODEX_EFFORT_SPECS.find((e) => e.id === id);
    return spec ? option(spec) : { id, title: id, detail: "" };
  });
}

const key = (s: Pick<Session, "machine_id" | "session_id">) => `${s.machine_id}/${s.session_id}`;

/** Whether the hub sends this agent's notifications (the rule of GET /mutes). */
export function isMuted(s: Pick<Session, "machine_id" | "session_id" | "space_name">, m: AgentMutes): boolean {
  if (m.sessions.includes(key(s))) return true;
  if (m.allowed?.includes(key(s))) return false;
  return Boolean(s.space_name && m.spaces.includes(`${s.machine_id}/${s.space_name}`));
}

/** The mutes after flipping one agent: its own switch sits on top of its space's (iOS Pins.togglingMute). */
export function toggleMute(s: Pick<Session, "machine_id" | "session_id" | "space_name">, m: AgentMutes): AgentMutes {
  const k = key(s);
  const sessions = m.sessions.filter((x) => x !== k);
  const allowed = (m.allowed ?? []).filter((x) => x !== k);
  const spaceMuted = Boolean(s.space_name && m.spaces.includes(`${s.machine_id}/${s.space_name}`));
  if (isMuted(s, m)) return { spaces: m.spaces, sessions, allowed: spaceMuted ? [...allowed, k] : allowed };
  return { spaces: m.spaces, sessions: spaceMuted ? sessions : [...sessions, k], allowed };
}

/** The one-name rename (UX review G15): the user types a single name and Persona writes it to every renameable target
 *  the product owns — the engine tab (herdr/Orca/…) and, where the CLI supports it, the session name (Claude/Codex).
 *  Returns null when the trimmed name is empty or already equals every target, so Save stays disabled / Enter closes. */
export function renameUnifiedBody(s: Session, name: string): { tab_name?: string; title?: string } | null {
  const n = name.trim();
  if (!n) return null;
  const hasTab = sessionHasRenameTab(s);
  const hasTitle = sessionHasRenameTitle(s);
  if (!hasTab && !hasTitle) return null;
  const body: { tab_name?: string; title?: string } = {};
  // A target whose current name differs converges to the one typed name, even when the field opened on the other
  // target's current value (the two underlying names had drifted apart).
  if (hasTab && n !== (s.slot_name ?? "")) body.tab_name = n;
  if (hasTitle && n !== s.title) body.title = n;
  return Object.keys(body).length ? body : null;
}
