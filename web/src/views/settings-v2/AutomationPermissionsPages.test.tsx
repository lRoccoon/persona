/// <reference types="node" />
// @vitest-environment jsdom
// Unit tests for Settings v2 AutomationPage and PermissionsPage (#23508).
import { readFileSync } from "node:fs";
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";

const mediaState = vi.hoisted(() => ({ phone: false }));
vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    get matches() {
      if (query.includes("max-width")) return mediaState.phone;
      return false;
    },
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { initI18n, t } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { SettingsV2Shell } from "./SettingsV2Shell";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let appShell: HTMLDivElement;
let root: Root;

const json = (body: unknown) =>
  new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });

const flush = async (times = 10) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function installMockObservers(scrollerWidth = 1080) {
  class FakeResizeObserver {
    private cb: ResizeObserverCallback;
    constructor(cb: ResizeObserverCallback) {
      this.cb = cb;
    }
    observe(target: Element) {
      Object.defineProperty(target, "clientWidth", { configurable: true, value: scrollerWidth });
      this.cb([{ contentRect: { width: scrollerWidth } } as ResizeObserverEntry], {} as ResizeObserver);
    }
    unobserve() {}
    disconnect() {}
  }

  class FakeIntersectionObserver {
    observe() {}
    unobserve() {}
    disconnect() {}
  }

  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
}

const fullAssistantProfile = {
  manager: "assistant",
  main_tasks_quiet: true,
  main_background_folded: true,
  interject_background: false,
  fold_routine_relay_replies: true,
  recent_task_chats: false,
  next_suggestions: false,
  idle_auto_rotate: true,
  idle_auto_rotate_minutes: 60,
  idle_auto_rotate_turns: 40,
  idle_auto_rotate_days: 7,
  start_requested_tasks: true,
  task_workspace_preference: "prefer-existing",
  agent_auto_naming: true,
  agent_auto_naming_max: 2,
  agent_auto_naming_interval_hours: 24,
  agent_tasks: false,
  close_ended_terminals: false,
  agent_card_supervision: "main_only",
  inbox_signals: true,
  inbox_todo_forward: false,
  idle_close_hours: 12,
  archive_closed_days: 14,
  main_supervises_own_tasks: false,
  auto_supervision_mode: "all",
  supervision_triage: false,
  delivery_gate: "merged",
  orchestration_policy: "guided",
  claude_interactive: false,
  main_compact_window: 400_000,
  idle_auto_compact: true,
  idle_auto_compact_minutes: 30,
  idle_auto_compact_tokens: 300_000,
  agy_idle_auto_compact: true,
  agy_idle_auto_compact_minutes: 10,
  agy_idle_auto_compact_tokens: 200_000,
  idle_release_minutes: 20,
  default_permission_mode: "default",
  readonly_mode: "sandbox",
  approval_mirror_main: true,
  approval_plain_explain: true,
  owner_reply_approval: false,
  persistent_owner_action_cards: false,
  owner_reply_approval_phrases: ["approve", "confirm"],
};

const modelConfigPayload = {
  default_permission_mode: "default",
  providers: [
    { id: "claude-main", name: "Claude", kind: "launcher", agent: "claude", permission_modes: ["default", "plan", "bypassPermissions"] },
  ],
  purposes: [
    {
      id: "assistant",
      name: "New Persona chats",
      kind: "launcher",
      fields: ["permission_mode"],
      effective: { provider: "claude-main", permission_mode: "default" },
      effective_permission: { mode: "default", source_kind: "global_default", source_label: "Global default" },
      revision: 1,
    },
    {
      id: "agent.new",
      name: "Coding Agents",
      kind: "launcher",
      fields: ["permission_mode"],
      effective: { provider: "claude-main", permission_mode: "default" },
      effective_permission: { mode: "default", source_kind: "global_default", source_label: "Global default" },
      revision: 1,
    },
  ],
};

function installApiMock(onPut?: (url: string, body: Record<string, unknown>) => unknown) {
  const fetcher = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const raw = String(input);
    const path = raw.split("?")[0];
    const method = (init?.method ?? "GET").toUpperCase();
    if (method === "PUT" && path.endsWith("/assistant")) {
      const parsed = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
      const override = onPut?.(path, parsed);
      return json(override ?? { ...fullAssistantProfile, ...parsed });
    }
    if (path.endsWith("/assistant")) return json(fullAssistantProfile);
    if (path.endsWith("/assistant/tasks")) {
      return json({
        tasks: [
          { id: "t1", title: "Morning brief", enabled: true, cron: "0 9 * * *" },
        ],
      });
    }
    if (path.endsWith("/settings/inbox-twin")) return json({ enabled: true, writable: true });
    if (path.endsWith("/agents/triage")) {
      return json({ enabled: true, auto_continue: false, wake: false, decide: true, reply_reminder: true });
    }
    if (path.endsWith("/model-config")) return json(modelConfigPayload);
    if (path.endsWith("/assistant/outbound-messages")) return json({ identity: "bot", privacy: "rules_and_model" });
    if (path.endsWith("/assistant/standing-authorizations")) return json({ revision: 2, authorizations: [] });
    if (path.endsWith("/managers")) return json({ default: "assistant", managers: [{ id: "assistant", name: "Personal" }] });
    return json({});
  });
  vi.stubGlobal("fetch", fetcher);
  return fetcher;
}

beforeAll(async () => {
  await loadPages();
});

beforeEach(async () => {
  mediaState.phone = false;
  localStorage.clear();
  writeSettingsScrollMode(false);
  resetManagerChoice();
  setRosterDefault("assistant");
  await initI18n("en");
  installMockObservers(1080);

  appShell = document.createElement("div");
  appShell.setAttribute("data-app-shell", "");
  host = document.createElement("div");
  appShell.append(host);
  document.body.append(appShell);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  appShell.remove();
  localStorage.clear();
  writeSettingsScrollMode(false);
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe.each([false, true])("Settings v2 reply search (narrow screen: %s)", (phone) => {
  it.each([
    ["follow-up-behavior", "automation", "settings-assistantsettings.follow_up_behavior"],
    ["relay-replies", "automation", "settings-assistantsettings.relay_replies"],
    ["owner-reply-approval", "safety", "settings-assistantsettings.owner_approval_title"],
    ["triage-reply-reminder", "automation", "settings-triagesettings.reply_reminder"],
  ])("shows the category and scrolls to %s on %s", async (anchor, category, labelKey) => {
    await initI18n("zh-Hans");
    installApiMock();
    mediaState.phone = phone;
    history.replaceState(null, "", "/settings");
    const scrolled: { element: HTMLElement; block?: ScrollLogicalPosition }[] = [];
    const originalScroll = HTMLElement.prototype.scrollIntoView;
    HTMLElement.prototype.scrollIntoView = function (options) {
      scrolled.push({ element: this, block: typeof options === "object" ? options.block : undefined });
    };
    onTestFinished(() => { HTMLElement.prototype.scrollIntoView = originalScroll; });
    await act(async () => {
      root.render(<SettingsV2Shell onToggleSidebar={() => {}} />);
    });

    const search = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, "回复");
      search.dispatchEvent(new Event("input", { bubbles: true }));
    });

    const result = [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")]
      .find((button) => button.textContent?.includes(t(labelKey)));
    expect(result?.textContent).toBe(`${t(`settings-v2.cat_${category}`)}›${t(labelKey)}`);
    await act(async () => result!.click());
    await flush();

    expect(location.search + location.hash).toBe(`?tab=${category}#${anchor}`);
    expect(host.querySelector("h1")?.textContent).toBe(t(`settings-v2.cat_${category}`));
    const target = host.querySelector<HTMLElement>(`[data-settings-row="${anchor}"], [data-settings-group="${anchor}"]`);
    expect(target).not.toBeNull();
    expect(scrolled).toContainEqual({ element: target, block: target?.hasAttribute("data-settings-row") ? "center" : "start" });
    expect((target?.querySelector<HTMLElement>(":scope > .rounded-card") ?? target)?.style.boxShadow).toContain("var(--accent)");
  });
});

describe("Settings v2 lazy chunk boundaries", () => {
  it("keeps InboxTwinSettings, OutboundMessages, and StandingAuthorizations behind dynamic imports and PageBoundary + Suspense", () => {
    const automationSrc = readFileSync("src/views/settings-v2/AutomationPage.tsx", "utf8");
    const permissionsSrc = readFileSync("src/views/settings-v2/PermissionsPage.tsx", "utf8");
    const categorySrc = readFileSync("src/views/settings-v2/CategoryContent.tsx", "utf8");

    expect(automationSrc).not.toMatch(/^import[^;]*from\s+["'][^"']*InboxTwinSettings["']/m);
    expect(automationSrc).toMatch(/import\(\s*["']\.\.\/settings\/InboxTwinSettings["']\s*\)/);
    expect(automationSrc).toMatch(/<PageBoundary page="inbox-twin">[\s\S]*?<Suspense[\s\S]*?<InboxTwinSettings /);

    expect(permissionsSrc).not.toMatch(/^import[^;]*from\s+["'][^"']*OutboundMessages["']/m);
    expect(permissionsSrc).not.toMatch(/^import[^;]*from\s+["'][^"']*StandingAuthorizations["']/m);
    expect(permissionsSrc).toMatch(/import\(\s*["']\.\.\/settings\/OutboundMessages["']\s*\)/);
    expect(permissionsSrc).toMatch(/import\(\s*["']\.\.\/settings\/StandingAuthorizations["']\s*\)/);
    expect(permissionsSrc).toMatch(/<PageBoundary page="outbound-messages">[\s\S]*?<Suspense[\s\S]*?<OutboundMessages /);
    expect(permissionsSrc).toMatch(/<PageBoundary page="standing-authorizations">[\s\S]*?<Suspense[\s\S]*?<StandingAuthorizations /);

    // CategoryContent mounts only AutomationPage and PermissionsPage without legacy AssistantSettings on these cases
    expect(categorySrc).toContain("<AutomationPage");
    expect(categorySrc).toContain("<PermissionsPage");
    expect(categorySrc).not.toContain("function AutomationV2");
    expect(categorySrc).not.toContain("function SafetyV2");
  });
});

describe("Settings v2 AutomationPage", () => {
  it("consolidates proactive runs, conversation flow, dispatch, follow-up, flat supervision, triage, and compaction with 1:1 right-rail TOC", async () => {
    const puts: Record<string, unknown>[] = [];
    installApiMock((_url, body) => {
      puts.push(body);
      return { ...fullAssistantProfile, ...body };
    });

    history.replaceState(null, "", "/settings?tab=automation");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    // Every rendered <Group> has a visible title (zero untitled orphan cards)
    const groups = [...host.querySelectorAll<HTMLElement>("[data-group]")];
    expect(groups.length).toBeGreaterThanOrEqual(6);
    for (const group of groups) {
      const heading = group.querySelector("[data-group-title]")?.textContent?.trim();
      expect(heading, `Group ${group.dataset.settingsGroup ?? "(unknown)"} must have a title`).toBeTruthy();
    }

    // Core consolidated sections & anchors are present
    expect(host.querySelector('[data-settings-group="proactive"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="routines"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="watches"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="inbox-twin"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="conversation-flow"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="quiet-tasks"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="follow-up-behavior"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="main-auto-rotate"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="dispatch-tasks"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="task-trust"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="agents"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="advanced-automation"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="triage"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="auto-compaction"]')).not.toBeNull();

    // No legacy AssistantSettings leakage (About me / Memory / Permissions / Meetings)
    expect(host.querySelector('[data-settings-group="knows"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="runs-on"]')).toBeNull();
    expect(host.querySelector('[data-settings-row="default-permissions"]')).toBeNull();

    // 1:1 right-rail TOC registration matches top-level <Group title>
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const tocItems = [...rail!.querySelectorAll("button")].map((b) => b.textContent);
    expect(tocItems).toContain(t("settings-assistantsettings.proactive_title"));
    expect(tocItems).toContain(t("settings-v2.section_conversation_flow"));
    expect(tocItems).toContain(t("settings-assistantsettings.start_title"));
    expect(tocItems).toContain(t("settings-assistantsettings.agents_title"));
    expect(tocItems).toContain(t("settings-v2.section_supervision"));
    expect(tocItems).toContain(t("settings-triagesettings.title"));
    expect(tocItems).toContain(t("settings-autocompact.title"));

    // Editing a consolidated compaction value enables Save and submits to PUT /assistant
    const mainWindowInput = host.querySelector<HTMLInputElement>('[data-settings-row="main-compact-window"] input')!;
    expect(mainWindowInput.value).toBe("400000");
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setter.call(mainWindowInput, "250000");
      mainWindowInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const saveBtn = [...host.querySelectorAll<HTMLButtonElement>('button[type="submit"]')].find(
      (b) => b.textContent === t("settings-autocompact.save"),
    )!;
    expect(saveBtn.disabled).toBe(false);
    await act(async () => saveBtn.click());
    await flush();
    expect(puts).toContainEqual({ main_compact_window: 250000 });
  });
});

describe("Settings v2 PermissionsPage", () => {
  it("renders SafetyApprovals, protection routing, LocalApproval, exact approval replies, lazy OutboundMessages, and lazy StandingAuthorizations with 1:1 TOC", async () => {
    const puts: Record<string, unknown>[] = [];
    installApiMock((_url, body) => {
      puts.push(body);
      return { ...fullAssistantProfile, ...body };
    });

    history.replaceState(null, "", "/settings?tab=safety");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    // Every rendered <Group> has a visible title
    const groups = [...host.querySelectorAll<HTMLElement>("[data-group]")];
    expect(groups.length).toBeGreaterThanOrEqual(6);
    for (const group of groups) {
      const heading = group.querySelector("[data-group-title]")?.textContent?.trim();
      expect(heading, `Group ${group.dataset.settingsGroup ?? "(unknown)"} must have a title`).toBeTruthy();
    }

    // Safety & approvals (with enabled global default selector because manager is guaranteed via ConfigurationManager)
    const globalSelect = host.querySelector<HTMLSelectElement>('[data-testid="safety-global-default-select"]');
    expect(globalSelect).not.toBeNull();
    expect(globalSelect?.disabled).toBe(false);
    expect(globalSelect?.value).toBe("default");

    // Protection & approval routing controls
    const readonlySelect = host.querySelector<HTMLSelectElement>('[data-settings-row="readonly-mode"] select')!;
    expect(readonlySelect.value).toBe("sandbox");
    expect(host.querySelector('[data-settings-row="approval-mirror-main"]')).not.toBeNull();

    // Local device approval confirmation
    expect(host.querySelector('[data-settings-group="outward-confirmation"]')).not.toBeNull();

    // Exact approval replies with full security disclosure footer preserved
    const ownerApprovalGroup = host.querySelector('[data-settings-group="owner-reply-approval"]');
    expect(ownerApprovalGroup).not.toBeNull();
    expect(ownerApprovalGroup?.textContent).toContain(t("settings-assistantsettings.owner_approval_footer"));

    // Lazy OutboundMessages & StandingAuthorizations mounted
    expect(host.querySelector('[data-settings-group="outbound-messages"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="standing-authorizations"]')).not.toBeNull();

    // 1:1 right-rail TOC registration
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const tocItems = [...rail!.querySelectorAll("button")].map((b) => b.textContent);
    expect(tocItems).toContain(t("settings-modelconfiguration.safety_approvals_title"));
    expect(tocItems).toContain(t("settings-v2.section_protection_routing"));
    expect(tocItems).toContain(t("approval-impact.approvals"));
    expect(tocItems).toContain(t("settings-assistantsettings.owner_approval_title"));
    expect(tocItems).toContain(t("settings-outbound.title"));
    expect(tocItems).toContain(t("settings-standing.title"));

    // Changing read-only protection sends confirmed PUT /assistant
    await act(async () => {
      readonlySelect.value = "prompt";
      readonlySelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(puts).toContainEqual({ readonly_mode: "prompt" });
  });
});
