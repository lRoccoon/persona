// Settings v2's sidebar destinations and compatibility with saved Settings links (#23352).
import { parseSettingsPath } from "../deep-links";
import type { AgentTab, CoreTab } from "../settings-href";
import { decodeURIComponentSafe } from "../uri";

export const SETTINGS_CATEGORY_GROUPS = {
  preferences: ["general", "appearance", "notifications", "shortcuts"],
  intelligence: ["assistant", "memory", "knowledge", "automation", "safety"],
  capabilities: ["models", "agents", "repositories", "skills", "integrations"],
  system: ["modules", "devices", "hub", "labs"],
} as const;

export type SettingsCategoryId = (typeof SETTINGS_CATEGORY_GROUPS)[keyof typeof SETTINGS_CATEGORY_GROUPS][number];
export const SETTINGS_MODULE_SUBPAGES = ["voice-meetings", "weekly-review", "task-workspace"] as const;
export type SettingsModuleSubpage = (typeof SETTINGS_MODULE_SUBPAGES)[number];

export type SettingsV2Route = Readonly<{ anchor?: string } & (
  | { category: Exclude<SettingsCategoryId, "modules"> }
  | { category: "modules"; subpage?: SettingsModuleSubpage }
)>;

const CATEGORIES = Object.values(SETTINGS_CATEGORY_GROUPS).flat();
const VOICE = { category: "modules", subpage: "voice-meetings" } as const;
const TASK_WORKSPACE = { category: "modules", subpage: "task-workspace" } as const;
const RECOVERY = { category: "hub", anchor: "hub-recovery" } as const;
const LEGACY_TABS = new Map<string, SettingsV2Route>(Object.entries({
  system: { category: "hub" },
  recovery: RECOVERY,
  messaging: { category: "notifications" },
  persona: { category: "assistant" },
  avatar: { category: "assistant", anchor: "avatar" },
  managers: { category: "assistant", anchor: "managers" },
  prompts: { category: "skills", anchor: "saved-prompts" },
  advanced: { category: "safety" },
  translate: { category: "general", anchor: "settings-translation" },
  "model-config": { category: "models", anchor: "settings-model-config" },
  claude: { category: "agents", anchor: "settings-claude" },
  codex: { category: "agents", anchor: "settings-codex" },
  agy: { category: "agents", anchor: "settings-agy" },
  omp: { category: "agents", anchor: "settings-omp" },
  grok: { category: "agents", anchor: "settings-grok" },
  channels: { category: "integrations" },
  connectors: { category: "integrations" },
  extensions: { category: "integrations" },
  plugins: { category: "integrations" },
  sources: { category: "integrations" },
  sent: { category: "integrations" },
  voice: VOICE,
  meetings: VOICE,
  recordings: VOICE,
} satisfies Record<Exclude<CoreTab, SettingsCategoryId> | AgentTab, SettingsV2Route> & Record<string, SettingsV2Route>));

// Fragments that identify a page on their own, including sections moved out of General, Advanced or Persona.
// Other fragments keep their original spelling and use the destination of their tab.
const ANCHORED_CATEGORIES = {
  general: ["settings-translation", "translate-auto", "translate-model", "translate-reply-display"],
  appearance: [
    "appearance", "theme", "text-size", "surface-style", "glass-translucency", "theme-color", "extension-theme",
    "typography", "font", "icons-nav", "agent-icon-backdrop", "agent-engine-badge", "sidebar-icons", "sidebar-pages",
    "phone-nav", "turn-loading", "turn-loading-icon", "turn-loading-surface", "conversation-topics-bar", "nav-rail-side",
    "recent-chats", "sidebar-usage", "sidebar-usage-alert", "usage",
  ],
  notifications: ["messages-entry", "messages-sources", "messages-agents", "system", "notify-system", "notify-quiet", "done"],
  shortcuts: ["shortcuts-all", "shortcuts-terminal"],
  assistant: ["avatar", "managers"],
  memory: ["knows", "memory-dreaming", "standing-memory", "direction-notes", "task-lessons"],
  knowledge: ["knowledge-topics", "knowledge-items", "knowledge-messages", "knowledge-docs"],
  automation: [
    "proactive", "routines", "watches", "inbox-twin", "quiet-tasks", "background-folded", "follow-up-behavior",
    "relay-replies", "recent-task-chats", "next-suggestions", "dashboards", "main-auto-rotate",
    "dispatch-tasks", "start-requested", "workspace-preference", "task-trust", "agents", "inbox-todo-forward",
    "advanced-automation", "main-supervises", "auto-supervision-mode", "supervision-triage", "delivery-gate",
    "orchestration-policy", "claude-interactive", "model-led-bundle", "triage", "triage-decide", "triage-auto-continue",
    "triage-wake", "triage-tool-loop", "triage-closeout", "triage-closeout-ask", "triage-reply-reminder",
  ],
  safety: [
    "default-permissions", "outward-confirmation", "readonly-mode", "approval-mirror-main", "owner-reply-approval",
    "standing-authorizations",
  ],
  models: [
    "settings-providers", "settings-model-config", "settings-runtimes", "settings-execution-channels",
    "settings-model-groups", "model-profiles", "discovered-tools", "settings-discovered-tools", "execution-channels",
    "main-compact-window", "idle-auto-compact", "agy-idle-auto-compact", "idle-release",
  ],
  agents: ["settings-claude", "settings-codex", "settings-agy", "settings-omp", "settings-grok", "agent-preferences", "agent-open", "agent-details"],
  repositories: ["repositories"],
  skills: ["skills", "cli-skills", "saved-prompts"],
  integrations: ["integrations"],
  modules: ["optional-features"],
  devices: ["devices", "this-browser", "hub-address", "computers", "install-app", "disconnect"],
  hub: ["hub-recovery", "hub-version", "hub-update", "hubs", "about-persona"],
  labs: ["labs"],
} satisfies Record<SettingsCategoryId, readonly string[]>;

const ANCHORS = new Map<string, SettingsV2Route>([
  ...CATEGORIES.flatMap((category) => ANCHORED_CATEGORIES[category].map(
    (anchor): [string, SettingsV2Route] => [anchor, { category }],
  )),
  ["meetings", VOICE],
  ["meeting-reminders", VOICE],
  ["voice-dictation", VOICE],
  ["recordings", VOICE],
  ["task-workspace-settings", TASK_WORKSPACE],
]);
const LEGACY_SECTION_TABS = new Set(["general", "advanced", "persona", "assistant"]);

function tabRoute(tab: string | null): SettingsV2Route | undefined {
  const category = CATEGORIES.find((id) => id === tab);
  if (category) return { category };
  const subpage = SETTINGS_MODULE_SUBPAGES.find((id) => id === tab);
  if (subpage) return { category: "modules", subpage };
  return tab ? LEGACY_TABS.get(tab) : undefined;
}

/** Read a Settings address after removing the app's base path. The page still owns its detail query parameters. */
export function resolveSettingsV2Route(
  { pathname, search, hash }: Pick<URL, "pathname" | "search" | "hash">,
  { taskWorkspace = false } = {},
): SettingsV2Route | null {
  if (pathname !== "/settings" && !pathname.startsWith("/settings/")) return null;
  const query = new URLSearchParams(search);
  const [, , pathTab, pathSubpage] = pathname.split("/");
  const tab = (parseSettingsPath(pathname)?.tab ?? decodeURIComponentSafe(pathTab ?? "")) || query.get("tab");
  const fragment = hash.startsWith("#") ? hash.slice(1) : "";
  const anchor = /^[A-Za-z0-9_-]+$/.test(fragment) ? fragment : undefined;

  if (tab === "hub") {
    if (query.get("page") === "recovery") return anchor ? { ...RECOVERY, anchor } : RECOVERY;
    if (anchor === "mirrors" || (!hash && query.has("manager"))) return { category: "integrations", anchor: "mirrors" };
  }

  const route = tabRoute(tab);
  const child = tab === "modules" ? tabRoute(decodeURIComponentSafe(pathSubpage ?? "") || query.get("subpage")) : undefined;
  const selected = child?.category === "modules" ? child : route ?? { category: "general" };
  if (!anchor) return selected;
  if (selected.category === "modules" && selected.subpage) return { ...selected, anchor };
  if (selected.category === "integrations" && anchor === "lark") return { ...selected, anchor: "lark-display" };
  // An explicit detail page owns its fragments, including when it reuses a Settings section's name.
  const anchored: SettingsV2Route | undefined = anchor === "direction-notes" && taskWorkspace
    ? TASK_WORKSPACE
    : anchor.startsWith("configuration-features-")
      ? { category: "modules" }
      : ANCHORS.get(anchor);
  const canMove = !route || LEGACY_SECTION_TABS.has(tab ?? "") || (tab === "modules" && anchored?.category === "modules");
  return { ...((canMove && anchored) || selected), anchor };
}
