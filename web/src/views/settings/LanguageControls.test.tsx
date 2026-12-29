// @vitest-environment jsdom
// Settings › Appearance has two distinct language controls: this browser's UI language stays local, while the
// account-wide assistant/hub language uses only GET/PUT /settings/account-language.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

type Call = { path: string; method: string; json?: unknown; resolve: (v: unknown) => void; reject: (e: unknown) => void };
const calls = vi.hoisted(() => [] as Call[]);
const ui = vi.hoisted(() => ({ pref: "system", setPreference: vi.fn() }));

vi.mock("../../i18n", () => ({
  LANG_NAMES: { "zh-Hans": "简体中文", en: "English", ja: "日本語" },
  LANGS: ["zh-Hans", "en", "ja"],
  languagePreference: () => ui.pref,
  setLanguagePreference: (pref: string) => {
    ui.setPreference(pref);
    if (pref === "system") localStorage.removeItem("persona.language");
    else localStorage.setItem("persona.language", pref);
    ui.pref = pref;
  },
  systemLanguage: () => "en",
  t: (key: string) => key,
}));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string, init?: { method?: string; json?: unknown }) =>
    new Promise((resolve, reject) => calls.push({ path, method: init?.method ?? "GET", json: init?.json, resolve, reject })),
}));

const { LanguageRow } = await import("./LanguageRow");
const { AccountLanguageRow } = await import("./AccountLanguageRow");

let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  ui.pref = "system";
  ui.setPreference.mockReset();
  localStorage.setItem("persona.language", "en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
});

function choose(trigger: HTMLButtonElement, label: string) {
  act(() => trigger.click());
  const item = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')]
    .find((el) => el.textContent?.trim() === label);
  if (!item) throw new Error(`menu option not found: ${label}`);
  act(() => item.click());
}

describe("language controls", () => {
  it("uses system fonts for native non-Latin names in both language pickers", async () => {
    act(() => root.render(<><LanguageRow /><AccountLanguageRow /></>));
    await act(async () => calls[0].resolve({ locale: "ja", configured: true }));
    const pickers = [...host.querySelectorAll<HTMLButtonElement>("[data-settings-select]")];
    expect(pickers).toHaveLength(2);
    // Selected Japanese label on the account picker carries lang + system font on the trigger itself.
    const accountLabel = pickers[1]!.querySelector<HTMLSpanElement>("span[lang]")!;
    expect(accountLabel.lang).toBe("ja");
    expect(accountLabel.classList.contains("font-system")).toBe(true);

    for (const picker of pickers) {
      act(() => picker.click());
      const items = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')];
      for (const [lang, name] of [["zh-Hans", "简体中文"], ["ja", "日本語"], ["en", "English"]] as const) {
        const row = items.find((el) => el.textContent?.trim() === name);
        expect(row, name).toBeDefined();
        const span = row!.querySelector<HTMLSpanElement>("span[lang]")!;
        expect(span.lang).toBe(lang);
        expect(span.classList.contains("font-system")).toBe(lang !== "en");
      }
      // Close menu before opening the next picker.
      act(() => picker.click());
    }
  });

  it("persists the current fallback when no account language has been seeded", async () => {
    act(() => root.render(<AccountLanguageRow />));
    await act(async () => calls[0].resolve({ locale: "zh-Hans", configured: false }));
    const apply = [...host.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent === "language.account_apply")!;
    act(() => apply.click());
    expect(calls.at(-1)).toMatchObject({ path: "/settings/account-language", method: "PUT", json: { locale: "zh-Hans" } });
    await act(async () => calls.at(-1)!.resolve({ locale: "zh-Hans", configured: true }));
    expect(host.textContent).not.toContain("language.account_apply");
  });

  it("keeps the account reply language separate from this browser's UI language", async () => {
    act(() => root.render(<><LanguageRow /><AccountLanguageRow /></>));
    expect(calls[0]).toMatchObject({ path: "/settings/account-language", method: "GET" });
    await act(async () => calls[0].resolve({ locale: "zh-Hans", configured: false }));
    expect(host.textContent).toContain("language.account_unset_hint");

    const account = host.querySelector<HTMLButtonElement>('[data-settings-select][aria-label="language.account_label"]')!;
    choose(account, "日本語");
    expect(calls.at(-1)).toMatchObject({ path: "/settings/account-language", method: "PUT", json: { locale: "ja" } });
    expect(localStorage.getItem("persona.language")).toBe("en");
    expect(ui.setPreference).not.toHaveBeenCalled();
    await act(async () => calls.at(-1)!.resolve({ locale: "ja", configured: true }));
    expect(account.dataset.value).toBe("ja");
    expect(host.textContent).toContain("language.account_hint");
    expect(host.textContent).not.toContain("language.account_unset_hint");

    const browser = host.querySelector<HTMLButtonElement>('[data-settings-select][aria-label="language.label"]')!;
    const before = calls.length;
    choose(browser, "日本語");
    expect(ui.setPreference).toHaveBeenCalledWith("ja");
    expect(localStorage.getItem("persona.language")).toBe("ja");
    expect(calls).toHaveLength(before); // the UI selector made no account API request
    expect(account.dataset.value).toBe("ja");
  });
});
