// Settings v2 information architecture registry (#23352, #24153):
// - 4 balanced groups x 18 concise categories matching SETTINGS_CATEGORY_GROUPS
// - Zero compound "A & B" / "与" labels; zero group/item name collisions
// - Enabled feature modules open in-place under `modules`
import { enabledSettingsContributions, moduleOn, registeredModules } from "../../core/module-host";
import { MODULE_SWITCH_KEY } from "../../core/module-switch";
import { t } from "../../i18n";
import {
  resolveSettingsV2Route,
  SETTINGS_CATEGORY_GROUPS,
  type SettingsCategoryId,
  type SettingsModuleSubpage,
} from "../../lib/settings/compat-routes";
import type { IconName } from "../../ui/icons";
import { SURFACE_STYLE_KEY, TEXT_SIZE_KEY, UI_PRESET_KEY } from "../../ui/look";
import { searchSettings } from "../settings/search";

export type V2GroupId = keyof typeof SETTINGS_CATEGORY_GROUPS;
export type V2CategoryId = SettingsCategoryId;

export interface V2GroupMeta {
  id: V2GroupId;
  labelKey: string;
}

export interface V2CategoryMeta {
  id: V2CategoryId;
  group: V2GroupId;
  icon: IconName;
  labelKey: string;
  hintKey: string;
  /** Whether this category holds assistant-scoped settings (shows multi-assistant switcher when >1 assistant). */
  assistantScoped?: boolean;
}

export interface V2ModuleSubpageMeta {
  id: string;
  icon: IconName;
  label: () => string;
  hint: () => string;
  assistantScoped?: boolean;
  kind: "voice-meetings" | "module-tab";
}

export interface V2SearchResult {
  key: string;
  category: V2CategoryId;
  subpage?: SettingsModuleSubpage | string;
  integrationSub?: string;
  anchor?: string;
  title: string;
}

export const V2_GROUPS: readonly V2GroupMeta[] = [
  { id: "preferences", labelKey: "settings-v2.group_preferences" },
  { id: "intelligence", labelKey: "settings-v2.group_intelligence" },
  { id: "capabilities", labelKey: "settings-v2.group_capabilities" },
  { id: "system", labelKey: "settings-v2.group_system" },
];

/** Strictly 18 concise categories: 4 + 5 + 5 + 4. */
export const V2_CATEGORIES: readonly V2CategoryMeta[] = [
  // Preferences (4)
  { id: "general", group: "preferences", icon: "gear", labelKey: "settings-v2.cat_general", hintKey: "settings-v2.hint_general" },
  { id: "appearance", group: "preferences", icon: "sun", labelKey: "settings-v2.cat_appearance", hintKey: "settings-v2.hint_appearance" },
  { id: "notifications", group: "preferences", icon: "bell", labelKey: "settings-v2.cat_notifications", hintKey: "settings-v2.hint_notifications" },
  { id: "shortcuts", group: "preferences", icon: "keyboard", labelKey: "settings-v2.cat_shortcuts", hintKey: "settings-v2.hint_shortcuts" },

  // Intelligence (5)
  { id: "assistant", group: "intelligence", icon: "spark", labelKey: "settings-v2.cat_assistant", hintKey: "settings-v2.hint_assistant", assistantScoped: true },
  { id: "memory", group: "intelligence", icon: "book", labelKey: "settings-v2.cat_memory", hintKey: "settings-v2.hint_memory", assistantScoped: true },
  { id: "knowledge", group: "intelligence", icon: "filter", labelKey: "settings-v2.cat_knowledge", hintKey: "settings-v2.hint_knowledge", assistantScoped: true },
  { id: "automation", group: "intelligence", icon: "loop", labelKey: "settings-v2.cat_automation", hintKey: "settings-v2.hint_automation", assistantScoped: true },
  { id: "safety", group: "intelligence", icon: "shield", labelKey: "settings-v2.cat_safety", hintKey: "settings-v2.hint_safety", assistantScoped: true },

  // Capabilities (5)
  { id: "models", group: "capabilities", icon: "layers", labelKey: "settings-v2.cat_models", hintKey: "settings-v2.hint_models", assistantScoped: true },
  { id: "agents", group: "capabilities", icon: "terminal", labelKey: "settings-v2.cat_agents", hintKey: "settings-v2.hint_agents", assistantScoped: true },
  { id: "repositories", group: "capabilities", icon: "git", labelKey: "settings-v2.cat_repositories", hintKey: "settings-v2.hint_repositories", assistantScoped: true },
  { id: "skills", group: "capabilities", icon: "bolt", labelKey: "settings-v2.cat_skills", hintKey: "settings-v2.hint_skills", assistantScoped: true },
  { id: "integrations", group: "capabilities", icon: "plug", labelKey: "settings-v2.cat_integrations", hintKey: "settings-v2.hint_integrations", assistantScoped: true },

  // System (4)
  { id: "modules", group: "system", icon: "grid", labelKey: "settings-v2.cat_modules", hintKey: "settings-v2.hint_modules" },
  { id: "devices", group: "system", icon: "key", labelKey: "settings-v2.cat_devices", hintKey: "settings-v2.hint_devices" },
  { id: "hub", group: "system", icon: "hub", labelKey: "settings-v2.cat_hub", hintKey: "settings-v2.hint_hub" },
  { id: "labs", group: "system", icon: "sparkles", labelKey: "settings-v2.cat_labs", hintKey: "settings-v2.hint_labs" },
];

const BY_ID = new Map<V2CategoryId, V2CategoryMeta>(V2_CATEGORIES.map((c) => [c.id, c]));

export function categoryMeta(id: V2CategoryId): V2CategoryMeta {
  return BY_ID.get(id) ?? V2_CATEGORIES[0];
}

export function categoryLabel(meta: V2CategoryMeta): string {
  return t(meta.labelKey);
}

export function categoryHint(meta: V2CategoryMeta): string {
  return t(meta.hintKey);
}

export function groupLabel(group: V2GroupMeta): string {
  return t(group.labelKey);
}

/** Enabled feature modules that expose in-place configuration subpages under Modules. */
export function enabledModuleSubpages(): V2ModuleSubpageMeta[] {
  const out: V2ModuleSubpageMeta[] = [];
  if (moduleOn("voice") || moduleOn("recording")) {
    out.push({
      id: "voice-meetings",
      icon: "voice",
      label: () => t("settings-v2.module_voice_meetings"),
      hint: () => t("settings-v2.module_voice_meetings_hint"),
      assistantScoped: true,
      kind: "voice-meetings",
    });
  }
  for (const contribution of enabledSettingsContributions()) {
    if (contribution.kind !== "tab") continue;
    const { tab } = contribution;
    out.push({
      id: tab.key,
      icon: tab.icon,
      label: tab.label,
      hint: tab.hint,
      assistantScoped: tab.group === "assistant",
      kind: "module-tab",
    });
  }
  return out;
}

export function findModuleSubpage(id: string | null | undefined): V2ModuleSubpageMeta | null {
  if (!id) return null;
  if (id === "voice-meetings") {
    return {
      id: "voice-meetings",
      icon: "voice",
      label: () => t("settings-v2.module_voice_meetings"),
      hint: () => t("settings-v2.module_voice_meetings_hint"),
      assistantScoped: true,
      kind: "voice-meetings",
    };
  }
  const tab = registeredModules().flatMap((m) => m.settingsTabs ?? []).find((item) => item.key === id);
  if (!tab) return null;
  return {
    id: tab.key,
    icon: tab.icon,
    label: tab.label,
    hint: tab.hint,
    assistantScoped: tab.group === "assistant",
    kind: "module-tab",
  };
}

/** Extra Settings v2-specific search entries beyond the shared Settings index. */
export const V2_EXTRA_SEARCH: readonly {
  category: V2CategoryId;
  anchor: string;
  labelKey: string;
  keywordsKey: string;
}[] = [
  { category: "appearance", anchor: "ui-customization", labelKey: "settings-v2.presets_title", keywordsKey: "settings-v2.search_presets_keywords" },
  { category: "appearance", anchor: "safe-ui-escape", labelKey: "settings-v2.safe_ui_title", keywordsKey: "settings-v2.search_safe_ui_keywords" },
  { category: "appearance", anchor: "scroll-mode", labelKey: "settings-v2.scroll_mode_label", keywordsKey: "settings-v2.search_scroll_mode_keywords" },
  { category: "memory", anchor: "knows", labelKey: "settings-assistantsettings.about_me", keywordsKey: "settings-v2.search_about_me_keywords" },
  { category: "repositories", anchor: "repositories", labelKey: "settings-repositories.title", keywordsKey: "settings-v2.search_repositories_keywords" },
  { category: "skills", anchor: "cli-skills", labelKey: "settings-v2.skills_cli_title", keywordsKey: "settings-v2.search_cli_skills_keywords" },
  { category: "skills", anchor: "saved-prompts", labelKey: "settings-savedprompts.title", keywordsKey: "settings-v2.search_saved_prompts_keywords" },
];

const norm = (s: string) => s.toLocaleLowerCase().replace(/\s+/g, "");

/** Live cross-page search across all 18 categories, shared Settings rows, and v2 controls. */
export function searchV2Settings(
  rawQuery: string,
  hasInboxSources?: boolean,
  hasWebShells?: boolean,
  taskWorkspace?: boolean,
): { categories: V2CategoryMeta[]; items: V2SearchResult[] } {
  const q = rawQuery.trim().toLocaleLowerCase();
  const compact = norm(rawQuery);
  if (!q) return { categories: [], items: [] };

  const categories = V2_CATEGORIES.filter((meta) => {
    const hay = `${meta.id} ${categoryLabel(meta)} ${categoryHint(meta)}`.toLocaleLowerCase();
    return hay.includes(q) || norm(hay).includes(compact);
  });

  const seen = new Set<string>();
  const items: V2SearchResult[] = [];
  const push = (item: V2SearchResult) => {
    if (seen.has(item.key)) return;
    seen.add(item.key);
    items.push(item);
  };

  for (const extra of V2_EXTRA_SEARCH) {
    const title = t(extra.labelKey);
    const hay = `${title} ${t(extra.keywordsKey)}`.toLocaleLowerCase();
    if (hay.includes(q) || norm(hay).includes(compact)) {
      push({
        key: `${extra.category}/${extra.anchor}/${title}`,
        category: extra.category,
        anchor: extra.anchor,
        title,
      });
    }
  }

  const shared = searchSettings(rawQuery, hasInboxSources, hasWebShells);
  for (const g of shared.groups) {
    // Only the legacy assistant settings currently render the supervision digest editor.
    if (g.tab === "persona" && g.anchor === "supervision-digest") continue;
    const url = new URL(`/settings?tab=${encodeURIComponent(g.tab)}${g.anchor ? `#${encodeURIComponent(g.anchor)}` : ""}`, "https://example.invalid");
    const route = resolveSettingsV2Route(url, { taskWorkspace });
    const category: V2CategoryId = route?.category ?? "general";
    const subpage = route && route.category === "modules" ? route.subpage : undefined;
    const anchor = route?.anchor ?? g.anchor;
    push({
      key: `${category}/${subpage ?? ""}/${g.sub ?? ""}/${anchor ?? ""}/${g.group}`,
      category,
      subpage,
      integrationSub: category === "integrations" ? g.sub : undefined,
      anchor,
      title: g.group,
    });
  }

  return { categories, items: items.slice(0, 40) };
}

/** Lazily computes which categories currently have user-modified (non-default) settings. */
export function detectModifiedCategories(assistant?: Record<string, unknown> | null): Set<V2CategoryId> {
  const modified = new Set<V2CategoryId>();
  try {
    const read = (k: string) => localStorage.getItem(k);
    if (read("persona.theme") && read("persona.theme") !== "system") modified.add("appearance");
    if (read("persona.accent") && read("persona.accent") !== "default") modified.add("appearance");
    if (read(SURFACE_STYLE_KEY) && read(SURFACE_STYLE_KEY) !== "default") modified.add("appearance");
    if (read(UI_PRESET_KEY) && read(UI_PRESET_KEY) !== "default") modified.add("appearance");
    if (read(TEXT_SIZE_KEY) && read(TEXT_SIZE_KEY) !== "standard") modified.add("appearance");
    if (read("persona.settings.scroll-mode") === "1") modified.add("appearance");
    if (read("persona.language") && read("persona.language") !== "system") modified.add("general");
    if (read("persona.startPage")) modified.add("general");
    if (read("persona.shortcuts")) modified.add("shortcuts");
    const rawModulesOff = read(MODULE_SWITCH_KEY);
    if (rawModulesOff) {
      try {
        const parsed = JSON.parse(rawModulesOff);
        if (Array.isArray(parsed) && parsed.some((id) => typeof id === "string" && id.length > 0)) {
          modified.add("modules");
        }
      } catch {
        // ignore malformed JSON
      }
    }
  } catch {
    // ignore storage failures
  }
  if (assistant) {
    if (assistant.notes) modified.add("memory");
    if (assistant.memory_dreaming === true || (typeof assistant.memory_extension_standing_bytes === "number" && assistant.memory_extension_standing_bytes !== 4096)) {
      modified.add("memory");
    }
    if (assistant.main_tasks_quiet === false || assistant.idle_auto_rotate === true) modified.add("general");
    if (assistant.kb_topics === true) modified.add("knowledge");
    if (assistant.auto_supervision_mode && assistant.auto_supervision_mode !== "all") modified.add("automation");
    if (assistant.default_permission_mode && assistant.default_permission_mode !== "default") modified.add("safety");
    if (assistant.owner_reply_approval === true) modified.add("safety");
    if (assistant.meeting_attendance_default && assistant.meeting_attendance_default !== "off") modified.add("modules");
    if (typeof assistant.main_compact_window === "number" && assistant.main_compact_window !== 400_000) modified.add("models");
    if (assistant.todos_v2 === true || assistant.tasks_kernel === false || assistant.settings_v2 === false) modified.add("labs");
  }
  return modified;
}
