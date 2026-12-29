// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { api, ApiError } from "../../lib/api";
import { agentOpenMode } from "../../lib/agent-open";
import { chooseManager, resetManagerChoice } from "../../lib/manager-choice";
import { defaultReplyMode } from "../../lib/reply-translation-mode";
import { reset as resetStore } from "../../lib/store";
import { resetTurnChangesSettingForTest } from "../../lib/turn-changes-shown";
import { AgentsPage } from "../settings-v2/AgentsPage";
import { GeneralPage } from "../settings-v2/GeneralPage";
import { LabsSettings } from "./Labs";
import { CompactRowHints } from "./SettingsParts";
import { TriageSettings } from "./TriageSettings";

vi.mock("../../lib/api", async (original) => ({
  ...(await original<typeof import("../../lib/api")>()),
  api: vi.fn(),
}));

const motion = vi.hoisted(() => {
  const media = new EventTarget();
  const state = { reduced: false, media };
  window.matchMedia = ((query: string) => ({
    get matches() { return query === "(prefers-reduced-motion: reduce)" && state.reduced; },
    media: query,
    addEventListener: media.addEventListener.bind(media),
    removeEventListener: media.removeEventListener.bind(media),
  })) as typeof window.matchMedia;
  return state;
});

const request = vi.mocked(api);
let host: HTMLDivElement;
let root: Root;
beforeAll(async () => { await initI18n("en"); });
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  localStorage.clear();
  motion.reduced = false;
  request.mockReset();
  request.mockResolvedValue({});
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetTurnChangesSettingForTest();
  resetManagerChoice();
  resetStore();
  localStorage.clear();
});

async function render(child: ReactNode) {
  await act(async () => root.render(<CompactRowHints.Provider value={true}>{child}</CompactRowHints.Provider>));
}

const find = <T extends HTMLElement = HTMLElement>(selector: string, within: HTMLElement = host): T => {
  const element = within.querySelector<T>(selector);
  if (!element) throw new Error(`Missing ${selector}`);
  return element;
};
const preview = (name: string) => find(`[data-settings-preview="${name}"]`);
const value = (name: string) => preview(name).dataset.previewValue;
const replySegments = () => Array.from(preview("reply-motion").querySelectorAll(".stream-word"), (span) => span.textContent);
const click = async (selector: string, within: HTMLElement = host) => act(async () => find<HTMLButtonElement>(selector, within).click());
const triageExample = (kind: string) => find(`[data-triage-preview="${kind}"]`);
const field = (id: string) => find(`[data-configuration-field="${id}"]`);

describe("live Settings previews", () => {
  it("uses the Labs form's pending density, rolls it back on failure, and expands only the example", async () => {
    chooseManager("sample");
    const saved = { manager: "sample", visual_answers_density: "auto", intelligent_ui_v1: false, visual_answers_lane2b: false };
    let finish!: (v: unknown) => void;
    let fail!: (e: unknown) => void;
    request.mockImplementation((path, init) => path !== "/assistant" ? Promise.resolve({})
      : init?.method === "PUT" ? new Promise((resolve, reject) => { finish = resolve; fail = reject; })
      : Promise.resolve(saved));
    await render(<LabsSettings trackVisit={false} />);

    const radios = () => [...field("visual_answers_density").querySelectorAll<HTMLButtonElement>('[role="radio"]')];
    expect(value("visual-density")).toBe("auto");
    expect(find("[data-preview-chart]", preview("visual-density")).closest("[hidden]")).toBeNull();
    await act(async () => radios()[1].click());
    expect(value("visual-density")).toBe("compact");
    await act(async () => finish({ ...saved, visual_answers_density: "compact" }));
    const previewButton = () => find<HTMLButtonElement>('button[aria-expanded]', preview("visual-density"));
    expect(previewButton().getAttribute("aria-expanded")).toBe("false");
    expect(find("[data-preview-chart]", preview("visual-density")).closest("[hidden]")).not.toBeNull();
    const appRequests = request.mock.calls.length;
    await act(async () => previewButton().click());
    expect(previewButton().getAttribute("aria-expanded")).toBe("true");
    expect(find("[data-preview-chart]", preview("visual-density")).closest("[hidden]")).toBeNull();
    expect(request).toHaveBeenCalledTimes(appRequests);

    await act(async () => radios()[2].click());
    expect(value("visual-density")).toBe("text_only");
    expect(preview("visual-density").querySelector("[data-preview-chart]")).toBeNull();
    await act(async () => fail(new ApiError(403, "read only", { code: "configuration_read_only" }, true)));
    expect(value("visual-density")).toBe("compact");
    expect(radios()[1].getAttribute("aria-checked")).toBe("true");
  });

  it("shows Labs card style and sandbox in order, and the example's position controls only affect the drawing", async () => {
    chooseManager("sample");
    let saved = { manager: "sample", visual_answers_density: "auto", intelligent_ui_v1: false, visual_answers_lane2b: false };
    request.mockImplementation(async (path, init) => {
      if (path !== "/assistant") return {};
      if (init?.method === "PUT") saved = { ...saved, ...init.json as typeof saved };
      return saved;
    });
    await render(<LabsSettings trackVisit={false} />);
    expect([...find('[data-configuration="assistant-visual-answers"]').querySelectorAll<HTMLElement>("[data-configuration-field]")]
      .map((item) => item.dataset.configurationField)).toEqual(["visual_answers_density", "intelligent_ui_v1", "visual_answers_lane2b"]);
    expect(value("visual-frame")).toBe("framed");
    await click('[role="switch"]', field("intelligent_ui_v1"));
    expect(value("visual-frame")).toBe("frameless");
    const buttons = [...preview("visual-frame").querySelectorAll("button")];
    const appRequests = request.mock.calls.length;
    await act(async () => buttons[1].click());
    expect(find("[data-preview-card-mode]").dataset.previewCardMode).toBe("side_panel");
    await act(async () => buttons[2].click());
    expect(find("[data-preview-card-mode]").dataset.previewCardMode).toBe("fullscreen");
    expect(request).toHaveBeenCalledTimes(appRequests);
    await click('[role="switch"]', field("intelligent_ui_v1"));
    expect(value("visual-frame")).toBe("framed");
  });

  it("selects the Agent opening layout by keyboard and updates the detail and changed-files examples", async () => {
    let shown = false;
    request.mockImplementation(async (path, init) => {
      if (path !== "/agents/turn-changes/settings") return {};
      if (init?.method === "PUT") shown = (init.json as { shown: boolean }).shown;
      return { shown, configured: true, can_write: true };
    });
    await render(<AgentsPage section={null} />);

    const [panel, page] = [...find('[data-settings-row="agent-open"]').querySelectorAll<HTMLButtonElement>('[role="radio"]')];
    expect(panel.getAttribute("aria-checked")).toBe("true");
    expect(panel.querySelector('[data-agent-open-sketch="panel"]')).not.toBeNull();
    expect(page.querySelector('[data-agent-open-sketch="page"]')).not.toBeNull();
    act(() => {
      panel.focus();
      panel.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }));
    });
    expect(document.activeElement).toBe(page);
    expect(page.getAttribute("aria-checked")).toBe("true");
    expect(agentOpenMode()).toBe("page");
    await act(async () => panel.click());
    expect(agentOpenMode()).toBe("panel");

    expect(preview("agent-details").querySelector("[data-preview-detail]")).toBeNull();
    await click('[data-settings-row="agent-details"] [role="switch"]');
    expect(preview("agent-details").querySelector("[data-preview-detail]")).not.toBeNull();
    await click('[data-settings-row="agent-details"] [role="switch"]');
    expect(value("agent-details")).toBe("false");

    expect(preview("changed-files").querySelector("[data-preview-file-card]")).toBeNull();
    await click('[data-settings-row="turn-changes-card"] [role="switch"]');
    expect(preview("changed-files").querySelector("[data-preview-file-card]")).not.toBeNull();
    await click('[data-settings-row="turn-changes-card"] [role="switch"]');
    expect(value("changed-files")).toBe("false");
  });

  it("replays one sample fade, shows a still reply with reduced motion, and follows the translation selector", async () => {
    await render(<GeneralPage onModel={() => {}} />);
    expect(value("reply-motion")).toBe("fade");
    const word = find(".stream-word", preview("reply-motion"));
    await click("button", preview("reply-motion"));
    expect(find(".stream-word", preview("reply-motion"))).not.toBe(word);
    act(() => {
      motion.reduced = true;
      motion.media.dispatchEvent(new Event("change"));
    });
    expect(value("reply-motion")).toBe("static");
    expect(preview("reply-motion").textContent).toBe(t("settings-general.preview_reply"));
    expect(preview("reply-motion").querySelector("button")).toBeNull();
    await click('[data-settings-row="reply-motion"] [role="switch"]');
    act(() => {
      motion.reduced = false;
      motion.media.dispatchEvent(new Event("change"));
    });
    expect(value("reply-motion")).toBe("static");

    expect(preview("translation").querySelector("[data-preview-original]")).not.toBeNull();
    const select = find<HTMLButtonElement>('[data-settings-row="translate-reply-display"] [data-settings-select]');
    act(() => select.click());
    const translationOnly = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')]
      .find((el) => el.textContent?.trim() === t("chat-messageactions.translation_only"));
    if (!translationOnly) throw new Error("Missing translation_only menu item");
    act(() => translationOnly.click());
    expect(value("translation")).toBe("translation");
    expect(defaultReplyMode()).toBe("translation");
    expect(preview("translation").querySelector("[data-preview-original]")).toBeNull();
  });

  it("shows six examples controlled by the main check-in switch and one independent reminder", async () => {
    let saved = { enabled: false, decide: true, auto_continue: true, wake: true, tool_loop: true, closeout: true, closeout_ask: true, reply_reminder_minutes: 45 };
    request.mockImplementation(async (_path, init) => {
      if (init?.method === "PUT") saved = init.json as typeof saved;
      return saved;
    });
    await render(<TriageSettings />);
    const group = (id: string) => find(`[role="group"][aria-labelledby]:has([data-triage-preview="${id}"])`);
    const followUp = group("auto_continue");
    const reminder = group("reply_reminder");
    const dependent = [...followUp.querySelectorAll<HTMLButtonElement>('[role="switch"]')];
    expect(dependent).toHaveLength(6);
    expect(dependent.every((item) => item.disabled && item.getAttribute("aria-checked") === "true")).toBe(true);
    expect([...followUp.querySelectorAll<HTMLElement>("[data-triage-preview]")].every((item) => item.dataset.previewValue === "false")).toBe(true);
    expect(triageExample("reply_reminder").dataset.previewValue).toBe("true");
    expect(triageExample("reply_reminder").textContent).toContain("45");

    await click('[role="switch"]', reminder);
    expect(triageExample("reply_reminder").dataset.previewValue).toBe("false");
    const master = find<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-triagesettings.title")}"]`);
    await act(async () => master.click());
    expect(dependent.every((item) => !item.disabled)).toBe(true);
    expect(triageExample("enabled").textContent).toContain(t("settings-triage.waiting_for_checks"));
    expect(triageExample("wake").dataset.previewValue).toBe("true");
    expect(triageExample("reply_reminder").dataset.previewValue).toBe("false");
    await click('[data-settings-row="triage-wake"] [role="switch"]');
    expect(triageExample("wake").dataset.previewValue).toBe("false");
  });

  it.each([
    { lang: "en", segments: ["put", "the", "main", "points", "in", "short", "list", "for", "you", " ", "."] },
    { lang: "zh-Hans", segments: ["重点", "整理", "方便", "查看", "，", "。"] },
    { lang: "ja", segments: ["要点", "短い", "リスト", "まとめ", "。"] },
  ])("fades in whole words and preserves the sample text in $lang", async ({ lang, segments }) => {
    await initI18n(lang);
    await render(<GeneralPage onModel={() => {}} />);

    const rendered = replySegments();
    expect(rendered.join("")).toBe(t("settings-general.preview_reply"));
    expect(rendered).toEqual(expect.arrayContaining(segments));
  });

  it("keeps words and spaces readable without Intl.Segmenter", async () => {
    vi.resetModules();
    vi.stubGlobal("Intl", Object.create(Intl, { Segmenter: { value: undefined } }));
    try {
      const i18n = await import("../../i18n");
      await i18n.initI18n("en");
      const { ReplyMotionPreview } = await import("./GeneralSettingPreviews");
      await render(<ReplyMotionPreview />);

      const rendered = replySegments();
      expect(rendered).toContain("put ");
      expect(rendered.join("")).toBe(i18n.t("settings-general.preview_reply"));
    } finally {
      vi.unstubAllGlobals();
    }
  });
});
