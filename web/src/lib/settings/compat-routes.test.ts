import { describe, expect, it } from "vitest";
import { DEEP_SETTINGS_TABS } from "../deep-links";
import { resolveSettingsV2Route, SETTINGS_CATEGORY_GROUPS } from "./compat-routes";

const resolve = (path: string) => resolveSettingsV2Route(new URL(path, "https://example.invalid"));

describe("Settings v2 destinations", () => {
  it("keeps the eighteen canonical categories in sidebar order", () => {
    expect(SETTINGS_CATEGORY_GROUPS).toEqual({
      preferences: ["general", "appearance", "notifications", "shortcuts"],
      intelligence: ["assistant", "memory", "knowledge", "automation", "safety"],
      capabilities: ["models", "agents", "repositories", "skills", "integrations"],
      system: ["modules", "devices", "hub", "labs"],
    });
    for (const category of Object.values(SETTINGS_CATEGORY_GROUPS).flat()) {
      expect(resolve(`/settings?tab=${category}`)).toEqual({ category });
      expect(resolve(`/settings/${category}`)).toEqual({ category });
    }
  });

  it("resolves every shared legacy Settings tab", () => {
    for (const tab of Object.keys(DEEP_SETTINGS_TABS)) {
      const result = resolve(`/settings?tab=${tab}`);
      expect(result).not.toBeNull();
      if (tab !== "general") expect(result?.category).not.toBe("general");
    }
  });

  it.each([
    ["system", "hub", undefined],
    ["recovery", "hub", "hub-recovery"],
    ["messaging", "notifications", undefined],
    ["persona", "assistant", undefined],
    ["managers", "assistant", "managers"],
    ["avatar", "assistant", "avatar"],
    ["prompts", "skills", "saved-prompts"],
    ["advanced", "safety", undefined],
    ["translate", "general", "settings-translation"],
    ["model-config", "models", "settings-model-config"],
    ["claude", "agents", "settings-claude"],
    ["codex", "agents", "settings-codex"],
    ["agy", "agents", "settings-agy"],
    ["omp", "agents", "settings-omp"],
    ["grok", "agents", "settings-grok"],
    ["channels", "integrations", undefined],
    ["connectors", "integrations", undefined],
    ["sources", "integrations", undefined],
    ["extensions", "integrations", undefined],
    ["plugins", "integrations", undefined],
    ["sent", "integrations", undefined],
  ])("maps the historical %s tab to %s", (tab, category, anchor) => {
    expect(resolve(`/settings?tab=${tab}`)).toEqual({ category, ...(anchor && { anchor }) });
  });

  it.each([
    ["voice", "voice-meetings"],
    ["meetings", "voice-meetings"],
    ["recordings", "voice-meetings"],
    ["voice-meetings", "voice-meetings"],
    ["weekly-review", "weekly-review"],
    ["task-workspace", "task-workspace"],
  ])("opens %s as a Modules subpage", (tab, subpage) => {
    expect(resolve(`/settings?tab=${tab}`)).toEqual({ category: "modules", subpage });
    expect(resolve(`/settings/modules/${tab}`)).toEqual({ category: "modules", subpage });
  });

  it.each([
    ["/settings?tab=general#theme", { category: "appearance", anchor: "theme" }],
    ["/settings?tab=advanced#glass-translucency", { category: "appearance", anchor: "glass-translucency" }],
    ["/settings?tab=advanced#outward-confirmation", { category: "safety", anchor: "outward-confirmation" }],
    ["/settings?tab=persona&manager=work#default-permissions", { category: "safety", anchor: "default-permissions" }],
    ["/settings/persona#repositories", { category: "repositories", anchor: "repositories" }],
    ["/settings?tab=persona#skills", { category: "skills", anchor: "skills" }],
    ["/settings#cli-skills", { category: "skills", anchor: "cli-skills" }],
    ["/settings#saved-prompts", { category: "skills", anchor: "saved-prompts" }],
    ["/settings?tab=persona#knows", { category: "memory", anchor: "knows" }],
    ["/settings?tab=persona#standing-memory", { category: "memory", anchor: "standing-memory" }],
    ["/settings?tab=persona#watches", { category: "automation", anchor: "watches" }],
    ["/settings?tab=persona#inbox-todo-forward", { category: "automation", anchor: "inbox-todo-forward" }],
    ["/settings?tab=integrations&integration=-sources%3Arules#inbox-todo-forward", { category: "integrations", anchor: "inbox-todo-forward" }],
    ["/settings?tab=general#configuration-features-example", { category: "modules", anchor: "configuration-features-example" }],
    ["/settings?tab=persona#recordings", { category: "modules", subpage: "voice-meetings", anchor: "recordings" }],
    ["/settings?tab=general#optional-features", { category: "modules", anchor: "optional-features" }],
    ["/settings?tab=task-workspace#attention-prefs", { category: "modules", subpage: "task-workspace", anchor: "attention-prefs" }],
    ["/settings?tab=modules&subpage=weekly-review#schedule", { category: "modules", subpage: "weekly-review", anchor: "schedule" }],
    ["/settings?tab=notifications#system", { category: "notifications", anchor: "system" }],
    ["/settings?tab=system#system", { category: "hub", anchor: "system" }],
    ["/settings?tab=messaging#messages-sources", { category: "notifications", anchor: "messages-sources" }],
    ["/settings?tab=translate#translate-auto", { category: "general", anchor: "translate-auto" }],
    ["/settings#settings-translation", { category: "general", anchor: "settings-translation" }],
    ["/settings#settings-providers", { category: "models", anchor: "settings-providers" }],
    ["/settings/knowledge#knowledge-items", { category: "knowledge", anchor: "knowledge-items" }],
    ["/settings?tab=model-config&purpose=assistant.supervise", { category: "models", anchor: "settings-model-config" }],
    ["/settings?tab=models&view=connections&add=1", { category: "models" }],
    ["/settings?tab=models&purpose=assistant.supervise#readonly-mode", { category: "models", anchor: "readonly-mode" }],
    ["/settings?tab=hub&page=recovery#recovery-bundles", { category: "hub", anchor: "recovery-bundles" }],
    ["/settings?tab=hub&manager=work#mirrors", { category: "integrations", anchor: "mirrors" }],
    ["/settings?tab=hub&manager=work", { category: "integrations", anchor: "mirrors" }],
    ["/settings/connectors@work/github", { category: "integrations" }],
    ["/settings/channels/voice", { category: "integrations" }],
    ["/settings/plugins/calendar@work/ui/setup#options", { category: "integrations", anchor: "options" }],
    ["/settings/extensions/calendar@work/ui/setup#theme", { category: "integrations", anchor: "theme" }],
    ["/settings?tab=connectors#lark", { category: "integrations", anchor: "lark-display" }],
    ["/settings?tab=extensions&extension=-channels%2Fvoice", { category: "integrations" }],
    ["/settings/sources@work/inbox%2Fdone", { category: "integrations" }],
    ["/settings/sent", { category: "integrations" }],
  ])("resolves %s", (path, destination) => {
    expect(resolve(path)).toEqual(destination);
  });

  it("opens direction notes in Task Workspace when it owns them", () => {
    const url = new URL("https://example.invalid/settings?tab=persona#direction-notes");
    expect(resolveSettingsV2Route(url)).toEqual({ category: "memory", anchor: "direction-notes" });
    expect(resolveSettingsV2Route(url, { taskWorkspace: true })).toEqual({
      category: "modules", subpage: "task-workspace", anchor: "direction-notes",
    });
  });

  it("leaves detail queries and non-anchor fragments for their existing owners", () => {
    const url = new URL("https://example.invalid/settings?tab=models&manager=work&purpose=assistant.supervise#import=payload");
    expect(resolveSettingsV2Route(url)).toEqual({ category: "models" });
    expect(url.searchParams.get("purpose")).toBe("assistant.supervise");
    expect(url.searchParams.get("manager")).toBe("work");
    expect(url.hash).toBe("#import=payload");
  });

  it("uses General for a bare or unknown Settings tab and leaves other routes alone", () => {
    expect(resolve("/settings/")).toEqual({ category: "general" });
    expect(resolve("/settings?tab=constructor")).toEqual({ category: "general" });
    expect(resolve("/settings?tab=modules&subpage=general")).toEqual({ category: "modules" });
    expect(resolve("/machines#settings-providers")).toBeNull();
  });
});
