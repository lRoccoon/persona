import { DEFAULT_LANGUAGE_PREFERENCE, languagePreference, setLanguagePreference } from "../../i18n";
import { AGENT_DEFAULT_VIEW_KEY, DEFAULT_AGENT_VIEW, type AgentDefaultView } from "../agent-default-view";
import { readSidebarConversationTreeEnabled, writeSidebarConversationTreeEnabled } from "../sidebar-conversation-tree";
import { DEFAULT_TEXT_SIZE, DEFAULT_THEME } from "./appearance-prefs";
import { devicePrefCallID, parseDevicePrefKey, type DevicePrefKey, type DevicePrefReceipt, type DevicePrefResult, type DevicePrefValue } from "./device-prefs-wire";
import { DEFAULT_SETTINGS_SCROLL_MODE, readSettingsScrollMode, writeSettingsScrollMode } from "./scroll-mode";

export const DEVICE_PREFS_FEATURE = "device_prefs_v1";

type ThemeChoice = Extract<DevicePrefValue, "system" | "light" | "dark">;
type TextSizeChoice = Extract<DevicePrefValue, "small" | "standard" | "large">;
type AccentPrefChoice = Extract<DevicePrefValue, "default" | "persona" | "blue" | "indigo" | "lavender" | "rose" | "coral" | "green" | "teal" | "lark">;
type ReplyHighlightPrefChoice = Extract<DevicePrefValue, "off" | "auto" | "soft" | "warm" | "cool" | "accent">;
type SurfaceStylePrefChoice = Extract<DevicePrefValue, "default" | "liquid-glass">;
type UiPresetPrefChoice = Extract<DevicePrefValue, "default" | "compact" | "editorial" | "high-contrast">;
type TonePrefChoice = Extract<DevicePrefValue, "default" | "graphite" | "dimmed" | "warm" | "midnight" | "oled" | "forest" | "lavender" | "paper">;
type ChatWidthPrefChoice = Extract<DevicePrefValue, "focus" | "comfort" | "wide">;
type ChatComposerWidthPrefChoice = Extract<DevicePrefValue, "match" | "wide">;
type TrayHeightPrefChoice = Extract<DevicePrefValue, "pct50" | "pct60" | "pct70" | "pct80" | "pct90">;
type OnOff = Extract<DevicePrefValue, "on" | "off">;

const ON_OFF = ["on", "off"] as const;
const ACCENT_VALUES = ["default", "persona", "blue", "indigo", "lavender", "rose", "coral", "green", "teal", "lark"] as const;
const REPLY_HIGHLIGHT_VALUES = ["off", "auto", "soft", "warm", "cool", "accent"] as const;
const SURFACE_STYLE_VALUES = ["default", "liquid-glass"] as const;
const UI_PRESET_VALUES = ["default", "compact", "editorial", "high-contrast"] as const;
const TONE_VALUES = ["default", "graphite", "dimmed", "warm", "midnight", "oled", "forest", "lavender", "paper"] as const;
const CHAT_WIDTH_VALUES = ["focus", "comfort", "wide"] as const;
const CHAT_COMPOSER_WIDTH_VALUES = ["match", "wide"] as const;
const TRAY_HEIGHT_VALUES = ["pct50", "pct60", "pct70", "pct80", "pct90"] as const;
const AGENT_DEFAULT_VIEW_VALUES: readonly AgentDefaultView[] = ["chat", "term"];

const onOffValue = (enabled: boolean): OnOff => (enabled ? "on" : "off");

interface LocalSetting<T extends string> {
  read: () => string;
  write: (value: T) => void;
}

interface DevicePrefSetters {
  theme: LocalSetting<ThemeChoice>;
  textSize: LocalSetting<TextSizeChoice>;
  accent?: LocalSetting<AccentPrefChoice>;
  replyHighlight?: LocalSetting<ReplyHighlightPrefChoice>;
  surfaceStyle?: LocalSetting<SurfaceStylePrefChoice>;
  uiPreset?: LocalSetting<UiPresetPrefChoice>;
  lightTone?: LocalSetting<TonePrefChoice>;
  darkTone?: LocalSetting<TonePrefChoice>;
  chatWidth?: LocalSetting<ChatWidthPrefChoice>;
  chatComposerWidth?: LocalSetting<ChatComposerWidthPrefChoice>;
  trayHeight?: LocalSetting<TrayHeightPrefChoice>;
  followLanguage: () => void;
}

function record(raw: unknown): raw is Record<string, unknown> {
  return raw !== null && typeof raw === "object" && !Array.isArray(raw);
}

function readRaw(key: string): string | null {
  return localStorage.getItem(key);
}

function writeRaw(key: string, next: string | null, extraEvents?: readonly string[]) {
  const oldValue = localStorage.getItem(key);
  if (next === null) localStorage.removeItem(key);
  else localStorage.setItem(key, next);
  if (localStorage.getItem(key) !== next) throw new Error("storage write unconfirmed");
  if (typeof window !== "undefined") {
    try {
      window.dispatchEvent(new StorageEvent("storage", { key, oldValue, newValue: next }));
    } catch {
      window.dispatchEvent(new Event("storage"));
    }
    if (extraEvents) {
      for (const name of extraEvents) window.dispatchEvent(new Event(name));
    }
  }
}

/** Local boolean stored as "1" when on and removed when off (default off). */
function flagOn1(key: string, opts?: { acceptTrue?: boolean; explicitOff?: string; extraEvents?: readonly string[] }): LocalSetting<OnOff> {
  return {
    read: () => {
      const raw = readRaw(key);
      return onOffValue(raw === "1" || (opts?.acceptTrue === true && raw === "true"));
    },
    write: (value) => {
      const next = value === "on" ? "1" : (opts?.explicitOff ?? null);
      writeRaw(key, next, opts?.extraEvents);
    },
  };
}

/** Local boolean stored as "0" when off and removed (or "1") when on (default on). */
function flagDefaultOn(key: string, opts?: { explicitOn?: string; extraEvents?: readonly string[] }): LocalSetting<OnOff> {
  return {
    read: () => onOffValue(readRaw(key) !== "0"),
    write: (value) => {
      const next = value === "off" ? "0" : (opts?.explicitOn ?? null);
      writeRaw(key, next, opts?.extraEvents);
    },
  };
}

/** Local closed enum stored directly under key, removed when equal to defaultValue (unless keepDefault is true). */
function localEnum<T extends string>(
  key: string,
  values: readonly T[],
  defaultValue: T,
  opts?: { keepDefault?: boolean; extraEvents?: readonly string[] },
): LocalSetting<T> {
  return {
    read: () => {
      const raw = readRaw(key);
      return values.find((v) => v === raw) ?? defaultValue;
    },
    write: (value) => {
      const next = !opts?.keepDefault && value === defaultValue ? null : value;
      writeRaw(key, next, opts?.extraEvents);
    },
  };
}

function preference<T extends string>(values: readonly T[], defaultValue: T, setting: LocalSetting<T>) {
  const accepts = (value: unknown): value is T => values.some((allowed) => allowed === value);
  const read = () => {
    const value = setting.read();
    return accepts(value) ? value : undefined;
  };
  return (change: unknown): DevicePrefResult => {
    const before = read();
    if (before === undefined) return { status: "unconfirmed" };
    if (change === undefined) return { status: "ok", value: before as DevicePrefValue, default: defaultValue as DevicePrefValue };
    if (!record(change) || !accepts(change.before) || !accepts(change.after)) return { status: "invalid" };
    if (before !== change.before) return { status: "conflict" };
    setting.write(change.after);
    const value = read();
    if (value !== change.after) return { status: "unconfirmed" };
    return { status: "ok", value: value as DevicePrefValue };
  };
}

function systemNotifyPreference(): (change: unknown) => DevicePrefResult {
  const key = "persona.systemNotify";
  const read = (): OnOff => onOffValue(readRaw(key) === "1");
  return (change: unknown): DevicePrefResult => {
    const before = read();
    if (change === undefined) return { status: "ok", value: before, default: "off" };
    if (!record(change) || (change.before !== "on" && change.before !== "off") || (change.after !== "on" && change.after !== "off")) {
      return { status: "invalid" };
    }
    if (before !== change.before) return { status: "conflict" };
    if (change.after === "on") {
      const desktop = typeof window !== "undefined" && Boolean((window as unknown as { personaDesktop?: unknown }).personaDesktop);
      const granted = typeof Notification !== "undefined" && Notification.permission === "granted";
      if (!desktop && !granted) return { status: "user_gesture_required" };
    }
    writeRaw(key, change.after === "on" ? "1" : null);
    const value = read();
    if (value !== change.after) return { status: "unconfirmed" };
    return { status: "ok", value };
  };
}

function shortcutsEnabledSetting(): LocalSetting<OnOff> {
  const key = "persona.shortcuts";
  return {
    read: () => {
      const raw = readRaw(key);
      if (!raw) return "on";
      try {
        const parsed = JSON.parse(raw) as { off?: unknown } | null;
        return parsed?.off === true ? "off" : "on";
      } catch {
        return "on";
      }
    },
    write: (value) => {
      let overrides: Record<string, string> = {};
      let disabled: string[] = [];
      const raw = readRaw(key);
      if (raw) {
        try {
          const parsed = JSON.parse(raw) as { overrides?: Record<string, string>; disabled?: string[] } | null;
          if (parsed && typeof parsed === "object") {
            if (parsed.overrides && typeof parsed.overrides === "object") overrides = parsed.overrides;
            if (Array.isArray(parsed.disabled)) disabled = parsed.disabled.filter((item): item is string => typeof item === "string");
          }
        } catch {
          // Malformed JSON falls back to empty overrides/disabled.
        }
      }
      const off = value === "off";
      const empty = !off && Object.keys(overrides).length === 0 && disabled.length === 0;
      writeRaw(key, empty ? null : JSON.stringify({ overrides, disabled, off }));
    },
  };
}

/** Handles a request from this page's authenticated hub socket, with one local writer and one read-back receipt. */
export function devicePrefReceiver(setters: DevicePrefSetters, send: (receipt: DevicePrefReceipt) => void) {
  let followLanguage = false;
  const gesture = (): DevicePrefResult => ({ status: "user_gesture_required" });
  const execute = {
    "device.theme": preference(["system", "light", "dark"], DEFAULT_THEME, setters.theme),
    "device.text_size": preference(["small", "standard", "large"], DEFAULT_TEXT_SIZE, setters.textSize),
    "device.language": preference(["system", "en", "zh-Hans", "ja"], DEFAULT_LANGUAGE_PREFERENCE, {
      read: languagePreference,
      write: (value) => setLanguagePreference(value, () => { followLanguage = true; }),
    }),
    "device.settings_scroll_mode": preference(ON_OFF, onOffValue(DEFAULT_SETTINGS_SCROLL_MODE), {
      read: () => onOffValue(readSettingsScrollMode()),
      write: (value) => { writeSettingsScrollMode(value === "on"); },
    }),
    "device.pwa_install": gesture,
    "device.notification_permission": gesture,

    // Graduated browser-local Labs kept on the wire for A6 rolling-upgrade compatibility (#40233).
    // Always reports "on" (default "on") without touching localStorage so older hubs/CLIs never receive invalid.
    "device.labs.staged_new_agent": (change: unknown): DevicePrefResult => {
      if (change === undefined) return { status: "ok", value: "on", default: "on" };
      if (!record(change) || !ON_OFF.some((v) => v === change.before) || !ON_OFF.some((v) => v === change.after)) {
        return { status: "invalid" };
      }
      if (change.before !== "on") return { status: "conflict" };
      if (change.after === "on") return { status: "ok", value: "on" };
      return { status: "unconfirmed" };
    },

    // Browser-local Labs switches (keep first-screen bundle light by writing storage + dispatching StorageEvent).
    "device.labs.terminal_local_output": preference(ON_OFF, "off", flagOn1("persona.labs.terminal_local_output")),
    "device.labs.graph_narrow": preference(ON_OFF, "off", flagOn1("persona.labs.graph_narrow")),
    "device.labs.kb_topic_tree": preference(ON_OFF, "off", flagOn1("persona.labs.kb_topic_tree")),
    "device.labs.side_workspace": preference(ON_OFF, "off", flagOn1("persona.labs.side_workspace")),
    "device.labs.selection_menu": preference(ON_OFF, "off", flagOn1("persona.labs.selection_menu")),
    "device.labs.selection_autofocus": preference(ON_OFF, "off", flagOn1("persona.labs.selection_autofocus", { explicitOff: "0" })),
    "device.labs.direction_outline": preference(ON_OFF, "off", flagOn1("persona.labs.direction_outline")),
    "device.labs.session_insights": preference(ON_OFF, "off", flagOn1("persona.labs.session_insights")),
    // Withdrawn browser-local Health Labs kept on the wire for A6 rolling-upgrade compatibility (#41609).
    // Always reports "off" (default "off") without touching localStorage so older hubs/CLIs never receive invalid.
    "device.labs.health_workspace": (change: unknown): DevicePrefResult => {
      if (change === undefined) return { status: "ok", value: "off", default: "off" };
      if (!record(change) || !ON_OFF.some((v) => v === change.before) || !ON_OFF.some((v) => v === change.after)) {
        return { status: "invalid" };
      }
      if (change.before !== "off") return { status: "conflict" };
      if (change.after === "off") return { status: "ok", value: "off" };
      return { status: "unconfirmed" };
    },
    "device.labs.health_dashboard": (change: unknown): DevicePrefResult => {
      if (change === undefined) return { status: "ok", value: "off", default: "off" };
      if (!record(change) || !ON_OFF.some((v) => v === change.before) || !ON_OFF.some((v) => v === change.after)) {
        return { status: "invalid" };
      }
      if (change.before !== "off") return { status: "conflict" };
      if (change.after === "off") return { status: "ok", value: "off" };
      return { status: "unconfirmed" };
    },

    // Appearance, layout, and typography local preferences.
    "device.settings_focus_mode": preference(ON_OFF, "off", flagOn1("persona.settings.focus_mode")),
    "device.accent": preference(ACCENT_VALUES, "default", setters.accent ?? localEnum("persona.accent", ACCENT_VALUES, "default")),
    "device.reply_highlight": preference(REPLY_HIGHLIGHT_VALUES, "off", setters.replyHighlight ?? localEnum("persona.reply-highlight", REPLY_HIGHLIGHT_VALUES, "off")),
    "device.surface_style": preference(SURFACE_STYLE_VALUES, "default", setters.surfaceStyle ?? localEnum("persona.surface-style", SURFACE_STYLE_VALUES, "default")),
    "device.ui_preset": preference(UI_PRESET_VALUES, "default", setters.uiPreset ?? localEnum("persona.uiPreset", UI_PRESET_VALUES, "default")),
    "device.light_tone": preference(TONE_VALUES, "default", setters.lightTone ?? localEnum("persona.lightTheme", TONE_VALUES, "default")),
    "device.dark_tone": preference(TONE_VALUES, "default", setters.darkTone ?? localEnum("persona.darkTheme", TONE_VALUES, "default")),
    "device.chat_width": preference(CHAT_WIDTH_VALUES, "comfort", setters.chatWidth ?? localEnum("persona.chat-width", CHAT_WIDTH_VALUES, "comfort")),
    "device.chat_composer_width": preference(CHAT_COMPOSER_WIDTH_VALUES, "match", setters.chatComposerWidth ?? localEnum("persona.chat-composer-width", CHAT_COMPOSER_WIDTH_VALUES, "match")),
    "device.tray_height": preference(TRAY_HEIGHT_VALUES, "pct70", setters.trayHeight ?? {
      read: () => {
        const raw = readRaw("persona.tray-height");
        return raw === "50" || raw === "60" || raw === "70" || raw === "80" || raw === "90" ? `pct${raw}` : "pct70";
      },
      write: (value) => {
        const digits = value.slice(3);
        writeRaw("persona.tray-height", digits === "70" ? null : digits);
      },
    }),
    "device.assistant_token_speed": preference(ON_OFF, "off", flagOn1("persona.assistantTokenSpeed", { acceptTrue: true })),
    "device.agent_icon_backdrop": preference(["none", "circle"] as const, "none", localEnum("persona.agent-icon-backdrop", ["none", "circle"] as const, "none")),
    "device.agent_engine_badge": preference(ON_OFF, "on", flagDefaultOn("persona.agent-engine-badge")),
    "device.turn_loading_icon": preference(["auto", "persona", "arc", "ring", "grid", "pulse"] as const, "auto", localEnum("persona.turn-loading-icon", ["auto", "persona", "arc", "ring", "grid", "pulse"] as const, "auto")),
    "device.turn_loading_surface": preference(["plain", "capsule", "glow"] as const, "plain", localEnum("persona.turn-loading-surface", ["plain", "capsule", "glow"] as const, "plain")),

    // Sidebar and navigation local preferences.
    "device.sidebar_icons": preference(["monochrome", "colored"] as const, "monochrome", localEnum("persona.sidebar-icons", ["monochrome", "colored"] as const, "monochrome")),
    "device.phone_nav": preference(["switch", "tabs"] as const, "switch", localEnum("persona.phone-nav", ["switch", "tabs"] as const, "switch")),
    "device.nav_rail_side": preference(["right", "left"] as const, "right", localEnum("persona.nav-rail-side", ["right", "left"] as const, "right")),
    "device.sidebar_conversation_tree": preference(ON_OFF, "on", {
      read: () => onOffValue(readSidebarConversationTreeEnabled()),
      write: (value) => {
        if (!writeSidebarConversationTreeEnabled(value === "on")) throw new Error("storage write unconfirmed");
      },
    }),
    "device.sidebar_directions_order": preference(["manual", "recent"] as const, "manual", localEnum("persona.sidebar-directions-order", ["manual", "recent"] as const, "manual")),
    "device.sidebar_time_sort": preference(["off", "minute", "hour", "day"] as const, "off", localEnum("persona.sidebar-time-sort", ["off", "minute", "hour", "day"] as const, "off")),
    "device.sidebar_usage_mode": preference(["off", "attention", "always"] as const, "attention", {
      read: () => {
        const raw = readRaw("persona.sidebar-usage");
        return raw === "0" ? "off" : raw === "always" ? "always" : "attention";
      },
      write: (value) => {
        const next = value === "off" ? "0" : value === "always" ? "always" : null;
        writeRaw("persona.sidebar-usage", next);
      },
    }),
    "device.sidebar_recent_count": preference(["count_5", "count_10", "count_15", "count_25"] as const, "count_5", {
      read: () => {
        const raw = readRaw("persona.sidebar-recent");
        return raw === "5" || raw === "10" || raw === "15" || raw === "25" ? `count_${raw}` : "count_5";
      },
      write: (value) => {
        const digits = value.slice(6);
        writeRaw("persona.sidebar-recent", digits === "5" ? null : digits);
      },
    }),
    "device.conversation_topics_bar": preference(ON_OFF, "off", {
      read: () => {
        const raw = readRaw("persona.conversation-topics-bar");
        return onOffValue(raw === "true" || raw === "1");
      },
      write: (value) => {
        writeRaw("persona.conversation-topics-bar", value === "on" ? "true" : null);
      },
    }),

    // General, chat, and translation local preferences.
    "device.reply_motion": preference(ON_OFF, "on", flagDefaultOn("persona.replyMotion")),
    "device.starred_messages": preference(ON_OFF, "off", flagOn1("persona.starredMessages")),
    "device.needs_you_auto_open": preference(ON_OFF, "off", flagOn1("persona.needsYouAutoOpen")),
    "device.main_chat_return_position": preference(["latest", "restore"] as const, "latest", localEnum("persona.main-chat-return-position", ["latest", "restore"] as const, "latest")),
    "device.translate_reply_mode": preference(["bilingual", "translation"] as const, "bilingual", localEnum("translate.replyMode", ["bilingual", "translation"] as const, "bilingual", { keepDefault: true })),

    // Notification and messaging local preferences.
    "device.attention_sound": preference(ON_OFF, "off", flagOn1("persona.attentionSound")),
    "device.system_notify": systemNotifyPreference(),
    "device.system_notify_always": preference(ON_OFF, "off", flagOn1("persona.systemNotifyAlways")),
    "device.messages_home": preference(ON_OFF, "off", flagOn1("messages.home", { explicitOff: "0" })),
    "device.messages_mix_agents": preference(ON_OFF, "on", flagDefaultOn("messages.mixAgents", { explicitOn: "1" })),
    "device.messages_mix_coding_agents": preference(ON_OFF, "off", flagOn1("messages.mixCodingAgents", { explicitOff: "0" })),

    // Safety confirmation preference (owner confirmation enforced server-side; protected from unattended CLI writes).
    "device.confirm_outward_actions": preference(ON_OFF, "on", flagDefaultOn("persona.confirmOutwardActions", {
      extraEvents: ["persona.confirmOutwardActions"],
    })),

    // Agents, terminal, shortcuts, integrations, usage, and code-view local preferences.
    "device.agent_open": preference(["panel", "page"] as const, "panel", localEnum("agent.open", ["panel", "page"] as const, "panel")),
    "device.terminal_default_mode": preference(["full", "pane", "last"] as const, "full", localEnum("persona.terminal.defaultMode", ["full", "pane", "last"] as const, "full")),
    "device.terminal_appearance": preference(["page", "light", "dark"] as const, "page", localEnum("persona.terminal.appearance", ["page", "light", "dark"] as const, "page")),
    "device.terminal_cursor_style": preference(["block", "bar", "underline"] as const, "block", localEnum("persona.terminal.cursorStyle", ["block", "bar", "underline"] as const, "block")),
    "device.terminal_cursor_blink": preference(ON_OFF, "off", flagOn1("persona.terminal.cursorBlink")),
    "device.terminal_wrap": preference(ON_OFF, "off", flagOn1("persona.terminal.wrap")),
    "device.terminal_watch": preference(ON_OFF, "off", flagOn1("persona.terminal.watch")),
    "device.terminal_mouse": preference(["local", "program"] as const, "local", localEnum("persona.terminal.mouse", ["local", "program"] as const, "local")),
    "device.sidebar_terminals": preference(ON_OFF, "off", flagOn1("sidebar.terminals")),
    "device.sidebar_shell": preference(ON_OFF, "off", flagOn1("sidebar.shell")),
    "device.put_in_terminal": preference(ON_OFF, "on", flagDefaultOn("chat.putInTerminal")),
    "device.agent_details": preference(ON_OFF, "off", flagOn1("agent.details")),
    "device.botmux_transcript_mode": preference(["decode", "all"] as const, "decode", localEnum("persona.agentBotmuxMode", ["decode", "all"] as const, "decode", {
      keepDefault: true,
      extraEvents: ["persona-botmux-mode"],
    })),
    "device.agent_settings_apply_all": preference(ON_OFF, "on", flagDefaultOn("persona.agentSettings.applyAll", { explicitOn: "1" })),
    "device.shortcuts_enabled": preference(ON_OFF, "on", shortcutsEnabledSetting()),
    "device.integrations_hide_unconfigured": preference(ON_OFF, "off", flagOn1("persona.integrations.hideUnconfigured")),
    "device.integrations_layout": preference(["flat", "grouped"] as const, "flat", localEnum("persona.integrations.layout", ["flat", "grouped"] as const, "flat")),
    "device.usage_percent_scale": preference(["remaining", "used"] as const, "remaining", localEnum("persona.usage.percentScale", ["remaining", "used"] as const, "remaining")),
    "device.usage_view_mode": preference(["cards", "table"] as const, "cards", localEnum("persona.usage.viewMode", ["cards", "table"] as const, "cards")),
    "device.usage_timeline_open": preference(ON_OFF, "off", flagOn1("persona.usage.timelineOpen")),
    "device.diff_mode": preference(["unified", "split"] as const, "unified", {
      read: () => (readRaw("persona.diff.mode") === "split" ? "split" : "unified"),
      write: (value) => {
        writeRaw("persona.diff.mode", value);
        if (typeof window !== "undefined") {
          window.dispatchEvent(new CustomEvent("persona.diff.mode", { detail: value }));
        }
      },
    }),
    "device.code_wrap": preference(ON_OFF, "off", flagOn1("persona.code.wrap", { explicitOff: "0" })),
    "device.diff_whitespace": preference(ON_OFF, "off", flagOn1("persona.diff.whitespace", { explicitOff: "0" })),
  } satisfies Record<DevicePrefKey, (change: unknown) => DevicePrefResult>;

  // Browser-local preferences not yet in the server wire schema (#40706).
  const webLocalExecute: Record<string, (change: unknown) => DevicePrefResult> = {
    "device.agent_default_view": preference(
      AGENT_DEFAULT_VIEW_VALUES,
      DEFAULT_AGENT_VIEW,
      localEnum(AGENT_DEFAULT_VIEW_KEY, AGENT_DEFAULT_VIEW_VALUES, DEFAULT_AGENT_VIEW),
    ),
  };

  return (msg: unknown) => {
    if (!record(msg) || msg.type !== "device_pref_request" || typeof msg.call_id !== "string" || !/^[a-f0-9]{24}$/.test(msg.call_id)) return;
    const query = msg.query;
    const rawKey = record(query) && typeof query.key === "string" ? query.key : "";
    const key = parseDevicePrefKey(rawKey);
    const handler = typeof key === "string" ? execute[key] : Object.hasOwn(webLocalExecute, rawKey) ? webLocalExecute[rawKey] : undefined;
    let result: DevicePrefResult = { status: "invalid" };
    followLanguage = false;
    if (handler && record(query)) {
      try {
        result = handler(query.change);
      } catch {
        result = { status: "unconfirmed" };
      }
    }
    send({ type: "device_pref_receipt", call_id: devicePrefCallID(msg.call_id), result });
    // A language change can reload the tab. Queue the receipt first.
    if (followLanguage && result.status === "ok") setters.followLanguage();
  };
}
