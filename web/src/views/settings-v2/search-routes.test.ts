import { describe, expect, it } from "vitest";
import { t } from "../../i18n";
import { resolveSettingsV2Route, type SettingsV2Route } from "../../lib/settings/compat-routes";
import { LOCAL_SHORTCUTS, SHORTCUTS } from "../../lib/shortcut-catalog";
import { MODULES } from "../../modules";
import { requestedModelsPage } from "../settings/models-pages";
import type { Tab } from "../settings/nav";
import { SEARCH_INDEX, searchSettings, type SearchGroup } from "../settings/search";
import { searchV2Settings, V2_EXTRA_SEARCH } from "./registry";

// The rendered owners in CategoryContent and its pages, independent of the compatibility map.
// Include unchanged routes so a new indexed address requires an explicit ownership decision.
const owners: readonly [tab: Tab, route: SettingsV2Route, anchors: readonly string[]][] = [
  ["general", { category: "general" }, [
    "general-basics", "language", "account-language", "reply-motion", "starred-messages", "needs-you-auto-open",
    "main-chat-return-position", "start-page", "open-on", "settings-translation", "translate-auto", "translate-model",
    "translate-reply-display",
  ]],
  ["general", { category: "appearance" }, ["recent-chats", "sidebar-usage", "sidebar-usage-alert", "usage", "sidebar-pages"]],
  ["general", { category: "agents" }, ["agent-preferences", "agent-open", "agent-details"]],
  ["general", { category: "devices" }, ["this-browser", "hub-address", "computers", "install-app", "disconnect"]],
  ["general", { category: "hub" }, ["hubs", "about-persona"]],
  ["general", { category: "safety" }, ["outward-confirmation"]],
  ["appearance", { category: "appearance" }, [
    "appearance", "theme", "surface-style", "theme-color", "extension-theme", "typography", "text-size", "font",
    "icons-nav", "agent-icon-backdrop", "agent-engine-badge", "sidebar-icons", "phone-nav", "turn-loading",
    "turn-loading-icon", "turn-loading-surface", "conversation-topics-bar", "nav-rail-side",
  ]],
  ["persona", { category: "automation" }, [
    "inbox-twin", "routines", "watches", "quiet-tasks", "background-folded", "follow-up-behavior", "relay-replies",
    "recent-task-chats", "next-suggestions", "dashboards", "start-requested", "workspace-preference", "task-trust",
    "agents", "inbox-todo-forward", "advanced-automation", "main-supervises", "auto-supervision-mode", "supervision-triage",
    "delivery-gate", "orchestration-policy", "claude-interactive", "main-auto-rotate", "triage", "triage-decide",
    "triage-auto-continue", "triage-wake", "triage-tool-loop", "triage-closeout", "triage-closeout-ask", "triage-reply-reminder",
  ]],
  ["persona", { category: "models" }, ["main-compact-window", "idle-auto-compact", "agy-idle-auto-compact", "idle-release"]],
  ["persona", { category: "safety" }, [
    "default-permissions", "readonly-mode", "approval-mirror-main", "owner-reply-approval", "standing-authorizations",
  ]],
  ["persona", { category: "modules", subpage: "voice-meetings" }, ["meetings", "meeting-reminders", "voice-dictation", "recordings"]],
  ["persona", { category: "memory" }, ["knows", "memory-dreaming", "standing-memory", "direction-notes", "task-lessons"]],
  ["persona", { category: "repositories" }, ["repositories"]],
  ["persona", { category: "skills" }, ["skills"]],
  ["persona", { category: "assistant" }, ["runs-on", "runs-on-machine", "runs-on-cwd"]],
  ["avatar", { category: "assistant" }, ["avatar"]],
  ["hub", { category: "hub" }, [
    "agent-group", "hub-recovery", "hub-version", "hub-channel", "hub-update", "hub-auto-update", "hub-dev-backup", "workflow-board",
  ]],
  ["models", { category: "models" }, [
    "settings-providers", "settings-model-config", "settings-runtimes", "settings-execution-channels", "settings-model-groups", "model-profiles",
  ]],
  ["agents", { category: "agents" }, [
    "settings-claude", "settings-codex", "settings-agy", "settings-omp", "settings-grok", "turn-changes-card",
    "botmux-display", "botmux-transcript-format", "agents-sort-by-activity", "herdr-tab-session-name",
    "agents-keep-seen-unread", "quiet-agent-introduced-unread", "settings-herdr-sessions",
  ]],
  ["knowledge", { category: "knowledge" }, [
    "knowledge-topics", "knowledge-topics-switch", "knowledge-items", "knowledge-messages", "knowledge-docs",
  ]],
  ["messaging", { category: "notifications" }, ["messages-entry", "messages-sources", "messages-agents"]],
  ["notifications", { category: "notifications" }, [
    "system", "notify-system", "notify-system-always", "notify-sound", "notify-urgent-computers", "notify-input",
    "done", "notify-quiet", "low-distraction",
  ]],
  ["shortcuts", { category: "shortcuts" }, [
    "shortcuts-all", "shortcuts-terminal", ...[...SHORTCUTS, ...LOCAL_SHORTCUTS].map((shortcut) => `shortcut-${shortcut.id}`),
  ]],
  ["labs", { category: "labs" }, [
    "labs", "todo-detail-layout-lab", "verify-drawer-lab", "review-report-lab", "configuration-assistant-todos-v2-todos_v2",
    "configuration-assistant-tasks-kernel-tasks_kernel", "configuration-assistant-timeline-highlights-timeline_highlights",
    "configuration-assistant-agents-highlights-agents_highlights", "configuration-terminal-renderer",
  ]],
  ["devices", { category: "devices" }, ["devices", "browser-extension"]],
  ["integrations", { category: "integrations" }, [
    "", "mirrors", "mail", "lark-display", "sent", "inbox-sources", "inbox-todo-forward", "integrations",
    "configuration-channel-routing-feishu-thread_mode", "configuration-channel-routing-feishu-thread_idle_hours",
  ]],
];

const legacyOnly = "persona#supervision-digest";
const keyOf = ({ tab, anchor }: SearchGroup) => `${tab}#${anchor}`;
const routeByKey = new Map<string, SettingsV2Route>(owners.flatMap(([tab, route, anchors]) =>
  anchors.map((anchor) => [`${tab}#${anchor}`, route] as const),
));
const address = ({ tab, anchor }: SearchGroup) =>
  new URL(`/settings?tab=${tab}${anchor ? `#${anchor}` : ""}`, "https://example.invalid");

function verifyResult(group: SearchGroup, route: SettingsV2Route, hasInboxSources = false, taskWorkspace = false) {
  expect(resolveSettingsV2Route(address(group), { taskWorkspace }), keyOf(group)).toEqual({
    ...route,
    ...(group.anchor && { anchor: group.anchor }),
  });
  expect(searchV2Settings(group.group, hasInboxSources, true, taskWorkspace).items, keyOf(group)).toContainEqual(
    expect.objectContaining({
      category: route.category,
      subpage: route.category === "modules" ? route.subpage : undefined,
      anchor: group.anchor,
      integrationSub: group.sub,
      title: group.group,
    }),
  );
}

describe("Settings v2 search destinations", () => {
  it("holds every shared anchor to its audited page and preserves detail links", () => {
    expect(new Set(SEARCH_INDEX.map(keyOf))).toEqual(new Set([...routeByKey.keys(), legacyOnly]));

    for (const group of SEARCH_INDEX) {
      const hasInboxSources = group.sub?.startsWith("-sources") ?? false;
      if (group.anchor === "mail" && !MODULES.length) continue;
      expect(searchSettings(group.group, hasInboxSources, true).groups, keyOf(group)).toContainEqual(group);
      if (keyOf(group) === legacyOnly) {
        expect(searchV2Settings(group.group).items.some((item) => item.anchor === group.anchor)).toBe(false);
      } else {
        verifyResult(group, routeByKey.get(keyOf(group))!, hasInboxSources);
      }
    }
  });

  it("holds every v2-only index entry to the page with its group or row", () => {
    const extraOwners: Record<string, SettingsV2Route["category"]> = {
      // AppearanceCustomization + AppearancePage
      "ui-customization": "appearance", "safe-ui-escape": "appearance", "scroll-mode": "appearance",
      // MemoryPage, RepositoriesPage, SkillsPage
      knows: "memory", repositories: "repositories", "cli-skills": "skills", "saved-prompts": "skills",
    };
    expect(new Set(V2_EXTRA_SEARCH.map(({ anchor }) => anchor))).toEqual(new Set(Object.keys(extraOwners)));
    for (const { anchor, labelKey } of V2_EXTRA_SEARCH) {
      expect(searchV2Settings(t(labelKey)).items).toContainEqual(
        expect.objectContaining({ anchor, category: extraOwners[anchor], title: t(labelKey) }),
      );
    }
  });

  it("routes conditional search entries to their owning pages", () => {
    const shell = searchSettings(t("settings-webshell.label"), false, true).groups.find(({ anchor }) => anchor === "web-shell")!;
    verifyResult(shell, { category: "appearance" });

    const directions = SEARCH_INDEX.find(({ anchor }) => anchor === "direction-notes")!;
    verifyResult(directions, { category: "modules", subpage: "task-workspace" }, false, true);

    const switches = MODULES.length
      ? [["modules", t("settings-features.features_group")], ...MODULES.map((module) => [module.id, module.title()])]
      : [];
    for (const [id, group] of switches) {
      const anchor = `configuration-features-${id}`;
      const entry = searchSettings(group).groups.find((item) => item.anchor === anchor);
      expect(entry, anchor).toBeDefined();
      verifyResult(entry!, { category: "modules" });
    }

    for (const entry of MODULES.flatMap((module) => module.settingsSearch ?? [])) {
      const group = searchSettings(entry.group()).groups.find((item) => item.anchor === entry.anchor);
      expect(group, entry.anchor).toBeDefined();
      verifyResult(group!, { category: "models" });
      expect(requestedModelsPage("", `#${entry.anchor}`, null)).toBe(entry.modelsPage);
    }
  });
});
