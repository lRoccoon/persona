// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { languagePreference } from "../../i18n";
import { devicePrefReceiver } from "./device-prefs";
import { devicePrefCallID, type DevicePrefKey, type DevicePrefReceipt, type DevicePrefRequest } from "./device-prefs-wire";
import { readSettingsScrollMode } from "./scroll-mode";

const callID = devicePrefCallID("0123456789abcdef01234567");
function command(key: DevicePrefKey, change?: DevicePrefRequest["query"]["change"]): DevicePrefRequest {
  return { type: "device_pref_request", call_id: callID, query: { key, change } };
}

function client() {
  let theme = "system";
  let textSize = "standard";
  const writeTheme = vi.fn((value: string) => { theme = value; });
  const writeTextSize = vi.fn((value: string) => { textSize = value; });
  const send = vi.fn<(value: DevicePrefReceipt) => void>();
  const followLanguage = vi.fn();
  const receive = devicePrefReceiver({
    theme: { read: () => theme, write: writeTheme },
    textSize: { read: () => textSize, write: writeTextSize },
    followLanguage,
  }, send);
  return { receive, send, writeTheme, writeTextSize, followLanguage };
}

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
  delete (window as unknown as { personaDesktop?: unknown }).personaDesktop;
});

it.each([
  ["device.theme", "system"],
  ["device.text_size", "standard"],
  ["device.language", "system"],
  ["device.settings_scroll_mode", "off"],
  ["device.labs.staged_new_agent", "on"],
  ["device.labs.terminal_local_output", "off"],
  ["device.labs.graph_narrow", "off"],
  ["device.labs.kb_topic_tree", "off"],
  ["device.labs.side_workspace", "off"],
  ["device.labs.selection_menu", "off"],
  ["device.labs.selection_autofocus", "off"],
  ["device.labs.direction_outline", "off"],
  ["device.labs.session_insights", "off"],
  ["device.labs.health_workspace", "off"],
  ["device.labs.health_dashboard", "off"],
  ["device.settings_focus_mode", "off"],
  ["device.accent", "default"],
  ["device.reply_highlight", "off"],
  ["device.surface_style", "default"],
  ["device.ui_preset", "default"],
  ["device.light_tone", "default"],
  ["device.dark_tone", "default"],
  ["device.chat_width", "comfort"],
  ["device.chat_composer_width", "match"],
  ["device.tray_height", "pct70"],
  ["device.assistant_token_speed", "off"],
  ["device.agent_icon_backdrop", "none"],
  ["device.agent_engine_badge", "on"],
  ["device.turn_loading_icon", "auto"],
  ["device.turn_loading_surface", "plain"],
  ["device.sidebar_icons", "monochrome"],
  ["device.phone_nav", "switch"],
  ["device.nav_rail_side", "right"],
  ["device.sidebar_conversation_tree", "on"],
  ["device.sidebar_directions_order", "manual"],
  ["device.sidebar_time_sort", "off"],
  ["device.sidebar_usage_mode", "attention"],
  ["device.sidebar_recent_count", "count_5"],
  ["device.conversation_topics_bar", "off"],
  ["device.reply_motion", "on"],
  ["device.starred_messages", "off"],
  ["device.needs_you_auto_open", "off"],
  ["device.main_chat_return_position", "latest"],
  ["device.translate_reply_mode", "bilingual"],
  ["device.attention_sound", "off"],
  ["device.system_notify", "off"],
  ["device.system_notify_always", "off"],
  ["device.messages_home", "off"],
  ["device.messages_mix_agents", "on"],
  ["device.messages_mix_coding_agents", "off"],
  ["device.confirm_outward_actions", "on"],
  ["device.agent_open", "panel"],
  ["device.terminal_default_mode", "full"],
  ["device.terminal_appearance", "page"],
  ["device.terminal_cursor_style", "block"],
  ["device.terminal_cursor_blink", "off"],
  ["device.terminal_wrap", "off"],
  ["device.terminal_watch", "off"],
  ["device.terminal_mouse", "local"],
  ["device.sidebar_terminals", "off"],
  ["device.sidebar_shell", "off"],
  ["device.put_in_terminal", "on"],
  ["device.agent_details", "off"],
  ["device.botmux_transcript_mode", "decode"],
  ["device.agent_settings_apply_all", "on"],
  ["device.shortcuts_enabled", "on"],
  ["device.integrations_hide_unconfigured", "off"],
  ["device.integrations_layout", "flat"],
  ["device.usage_percent_scale", "remaining"],
  ["device.usage_view_mode", "cards"],
  ["device.usage_timeline_open", "off"],
  ["device.diff_mode", "unified"],
  ["device.code_wrap", "off"],
  ["device.diff_whitespace", "off"],
] as const)("reports the original default for %s on a fresh browser", (key, value) => {
  const { receive, send } = client();
  receive(command(key));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value, default: value });
});

it("reads, changes, and resets only the requested preference", () => {
  const { receive, send, writeTheme, writeTextSize } = client();
  receive(command("device.theme"));
  expect(send).toHaveBeenLastCalledWith({
    type: "device_pref_receipt", call_id: callID, result: { status: "ok", value: "system", default: "system" },
  });
  expect(writeTheme).not.toHaveBeenCalled();
  receive(command("device.theme", { before: "system", after: "dark" }));
  receive(command("device.text_size", { before: "standard", after: "large" }));
  receive(command("device.theme", { before: "dark", after: "system" }));
  expect(send.mock.calls.slice(1).map(([r]) => r.result)).toEqual([
    { status: "ok", value: "dark" }, { status: "ok", value: "large" }, { status: "ok", value: "system" },
  ]);
  expect(writeTheme.mock.calls).toEqual([["dark"], ["system"]]);
  expect(writeTextSize.mock.calls).toEqual([["large"]]);
});

it("toggles active browser-local lab device.labs.terminal_local_output and keeps retired device.labs.staged_new_agent compatible on the wire", () => {
  const { receive, send } = client();
  receive(command("device.labs.terminal_local_output", { before: "off", after: "on" }));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "on" });
  expect(localStorage.getItem("persona.labs.terminal_local_output")).toBe("1");

  receive(command("device.labs.terminal_local_output", { before: "on", after: "off" }));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "off" });
  expect(localStorage.getItem("persona.labs.terminal_local_output")).toBeNull();

  // Rolling upgrade (A6): an older hub/CLI reading or idempotently enabling the graduated key reads back "on"
  // instead of "invalid", rejects stale before with "conflict", refuses turning off with "unconfirmed", and never mutates storage.
  receive(command("device.labs.staged_new_agent"));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "on", default: "on" });
  receive(command("device.labs.staged_new_agent", { before: "on", after: "on" }));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "on" });
  receive(command("device.labs.staged_new_agent", { before: "off", after: "on" }));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "conflict" });
  receive(command("device.labs.staged_new_agent", { before: "on", after: "off" }));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "unconfirmed" });
  receive({ ...command("device.labs.staged_new_agent"), query: { key: "device.labs.staged_new_agent", change: { before: "on", after: "bogus" } } });
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "invalid" });
  expect(localStorage.getItem("persona.labs.staged_new_agent")).toBeNull();
});

it("keeps withdrawn browser-local Health labs readable as off without touching storage", () => {
  const { receive, send } = client();
  for (const key of ["device.labs.health_workspace", "device.labs.health_dashboard"] as const) {
    receive(command(key));
    expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "off", default: "off" });
    receive(command(key, { before: "off", after: "off" }));
    expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "off" });
    receive(command(key, { before: "on", after: "off" }));
    expect(send.mock.lastCall?.[0].result).toEqual({ status: "conflict" });
    receive(command(key, { before: "off", after: "on" }));
    expect(send.mock.lastCall?.[0].result).toEqual({ status: "unconfirmed" });
    receive({ ...command(key), query: { key, change: { before: "off", after: "bogus" } } });
    expect(send.mock.lastCall?.[0].result).toEqual({ status: "invalid" });
  }
  expect(localStorage.getItem("persona.labs.health_workspace")).toBeNull();
  expect(localStorage.getItem("persona.labs.health_dashboard")).toBeNull();
});

it("round-trips representative local labs and settings with exact storage formats", () => {
  const { receive, send } = client();

  receive(command("device.labs.selection_autofocus", { before: "off", after: "on" }));
  expect(localStorage.getItem("persona.labs.selection_autofocus")).toBe("1");
  receive(command("device.labs.selection_autofocus", { before: "on", after: "off" }));
  expect(localStorage.getItem("persona.labs.selection_autofocus")).toBe("0");

  receive(command("device.tray_height", { before: "pct70", after: "pct80" }));
  expect(localStorage.getItem("persona.tray-height")).toBe("80");
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "pct80" });

  receive(command("device.sidebar_recent_count", { before: "count_5", after: "count_15" }));
  expect(localStorage.getItem("persona.sidebar-recent")).toBe("15");
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "count_15" });

  receive(command("device.sidebar_usage_mode", { before: "attention", after: "off" }));
  expect(localStorage.getItem("persona.sidebar-usage")).toBe("0");
  receive(command("device.sidebar_usage_mode", { before: "off", after: "always" }));
  expect(localStorage.getItem("persona.sidebar-usage")).toBe("always");
  receive(command("device.sidebar_usage_mode", { before: "always", after: "attention" }));
  expect(localStorage.getItem("persona.sidebar-usage")).toBeNull();

  receive(command("device.agent_engine_badge", { before: "on", after: "off" }));
  expect(localStorage.getItem("persona.agent-engine-badge")).toBe("0");
  receive(command("device.agent_engine_badge", { before: "off", after: "on" }));
  expect(localStorage.getItem("persona.agent-engine-badge")).toBeNull();
});

it("preserves pre-upgrade sidebar conversation tree opt-out through device_pref_request", () => {
  const { receive, send } = client();
  localStorage.setItem("persona.theme", "dark");
  receive(command("device.sidebar_conversation_tree"));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "off", default: "on" });
  expect(localStorage.getItem("persona.sidebar-conversation-tree")).toBe("0");

  receive(command("device.sidebar_conversation_tree", { before: "off", after: "on" }));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "on" });
  expect(localStorage.getItem("persona.sidebar-conversation-tree")).toBeNull();
  expect(localStorage.getItem("persona.sidebar-conversation-tree.v2")).toBe("1");
});

it("preserves custom shortcut overrides when toggling device.shortcuts_enabled", () => {
  const { receive, send } = client();
  localStorage.setItem("persona.shortcuts", JSON.stringify({ overrides: { "nav.settings": "mod+," }, disabled: ["nav.search"], off: false }));
  receive(command("device.shortcuts_enabled", { before: "on", after: "off" }));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "off" });
  expect(JSON.parse(localStorage.getItem("persona.shortcuts") ?? "{}")).toEqual({
    overrides: { "nav.settings": "mod+," },
    disabled: ["nav.search"],
    off: true,
  });
  receive(command("device.shortcuts_enabled", { before: "off", after: "on" }));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "on" });
  expect(JSON.parse(localStorage.getItem("persona.shortcuts") ?? "{}")).toEqual({
    overrides: { "nav.settings": "mod+," },
    disabled: ["nav.search"],
    off: false,
  });
});

it("gates device.system_notify on granted browser permission or desktop host", () => {
  const { receive, send } = client();
  receive(command("device.system_notify", { before: "off", after: "on" }));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "user_gesture_required" });
  expect(localStorage.getItem("persona.systemNotify")).toBeNull();

  (window as unknown as { personaDesktop?: unknown }).personaDesktop = {};
  receive(command("device.system_notify", { before: "off", after: "on" }));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "on" });
  expect(localStorage.getItem("persona.systemNotify")).toBe("1");

  receive(command("device.system_notify", { before: "on", after: "off" }));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "off" });
  expect(localStorage.getItem("persona.systemNotify")).toBeNull();
});

it("reports conflicts and failed read-back without echoing unsupported input or exposing credentials", () => {
  const { receive, send, writeTheme } = client();
  localStorage.setItem("persona.token", "secret-token-never-exposed");
  receive(command("device.theme", { before: "light", after: "dark" }));
  receive(command("device.theme", { before: "system", after: "large" }));
  receive({ ...command("device.theme"), query: { key: "device.password", change: { after: "untrusted text" } } });
  receive({ ...command("device.theme"), query: { key: "persona.token" } });
  expect(send.mock.calls.map(([r]) => r.result)).toEqual([
    { status: "conflict" }, { status: "invalid" }, { status: "invalid" }, { status: "invalid" },
  ]);
  expect(writeTheme).not.toHaveBeenCalled();
  writeTheme.mockImplementation(() => {});
  receive(command("device.theme", { before: "system", after: "dark" }));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "unconfirmed" });
  receive({ ...command("device.theme"), call_id: "invalid" });
  expect(send).toHaveBeenCalledTimes(5);
  expect(localStorage.getItem("persona.token")).toBe("secret-token-never-exposed");
});

it("uses the browser's scroll setting and reports storage failure", () => {
  const { receive, send } = client();
  receive(command("device.settings_scroll_mode", { before: "off", after: "on" }));
  expect(readSettingsScrollMode()).toBe(true);
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "on" });
  vi.spyOn(Storage.prototype, "removeItem").mockImplementationOnce(() => { throw new Error("blocked"); });
  receive(command("device.settings_scroll_mode", { before: "on", after: "off" }));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "unconfirmed" });
  receive(command("device.settings_scroll_mode", { before: "on", after: "off" }));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "off" });
  expect(localStorage.getItem("persona.settings.scroll-mode")).toBeNull();
});

it("reads back the saved language and queues its receipt before reloading", () => {
  const { receive, send, followLanguage } = client();
  receive(command("device.language", { before: "system", after: "ja" }));
  expect(languagePreference()).toBe("ja");
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "ja" });
  expect(followLanguage).toHaveBeenCalledOnce();
  expect(send.mock.invocationCallOrder[0]).toBeLessThan(followLanguage.mock.invocationCallOrder[0]);
});

it.each(["device.pwa_install", "device.notification_permission"] as const)("reports that %s needs a local gesture", (key) => {
  const { receive, send, writeTheme, writeTextSize, followLanguage } = client();
  receive(command(key, { before: "off", after: "on" }));
  expect(send.mock.lastCall?.[0].result).toEqual({ status: "user_gesture_required" });
  expect(writeTheme).not.toHaveBeenCalled();
  expect(writeTextSize).not.toHaveBeenCalled();
  expect(followLanguage).not.toHaveBeenCalled();
});

it("reads and updates device.agent_default_view with default chat, CAS validation, and StorageEvent", () => {
  const { receive, send } = client();
  const storageEvents: (string | null)[] = [];
  const onStorage = (event: StorageEvent) => { storageEvents.push(event.key); };
  window.addEventListener("storage", onStorage);
  try {
    receive({ type: "device_pref_request", call_id: callID, query: { key: "device.agent_default_view" } });
    expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "chat", default: "chat" });

    receive({ type: "device_pref_request", call_id: callID, query: { key: "device.agent_default_view", change: { before: "term", after: "chat" } } });
    expect(send.mock.lastCall?.[0].result).toEqual({ status: "conflict" });

    receive({ type: "device_pref_request", call_id: callID, query: { key: "device.agent_default_view", change: { before: "chat", after: "invalid" } } });
    expect(send.mock.lastCall?.[0].result).toEqual({ status: "invalid" });

    receive({ type: "device_pref_request", call_id: callID, query: { key: "device.agent_default_view", change: { before: "chat", after: "term" } } });
    expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "term" });
    expect(localStorage.getItem("persona.agentDefaultView")).toBe("term");

    receive({ type: "device_pref_request", call_id: callID, query: { key: "device.agent_default_view", change: { before: "term", after: "chat" } } });
    expect(send.mock.lastCall?.[0].result).toEqual({ status: "ok", value: "chat" });
    expect(localStorage.getItem("persona.agentDefaultView")).toBeNull();
    expect(storageEvents).toContain("persona.agentDefaultView");
  } finally {
    window.removeEventListener("storage", onStorage);
  }
});
