import { afterEach, describe, expect, it } from "vitest";
import { initI18n } from "../i18n";
import { isPhoneSettingsURL, outcome, PHONE_SETTINGS_URL, phoneSettingsNote } from "./extension-ui";

describe("the phone's own settings link from an extension action", () => {
  afterEach(async () => {
    await initI18n("zh-Hans");
  });

  it("matches only the exact link the hub allows", () => {
    expect(PHONE_SETTINGS_URL).toBe("persona://settings/connectors/phone");
    expect(isPhoneSettingsURL(PHONE_SETTINGS_URL)).toBe(true);
    for (const lookAlike of [
      "",
      "persona://settings/connectors/phone/",
      "persona://settings/connectors/phone?tab=safety",
      "persona://settings/connectors/phone#section",
      "persona://settings/connectors/phone/extra",
      "persona://settings/connectors/phone/../mail",
      "persona://settings/connectors/PHONE",
      "PERSONA://settings/connectors/phone",
      " persona://settings/connectors/phone",
      "persona://settings/connectors/mail",
      "persona://settings/connectors",
      "persona://settings/extensions/phone",
      "http://settings/connectors/phone",
      "https://settings/connectors/phone",
      "javascript:alert(1)",
    ]) {
      expect(isPhoneSettingsURL(lookAlike), lookAlike).toBe(false);
    }
  });

  it.each([
    ["en", "Open this on your Android phone to change what Persona can do there"],
    ["ja", "Persona がスマートフォンでできることを変えるには、Android のスマートフォンで開いてください"],
    ["zh-Hans", "请在安卓手机上打开，管理 Persona 在手机上能做什么"],
  ] as const)("says in %s where the page is instead of opening anything", async (lang, note) => {
    await initI18n(lang);
    expect(phoneSettingsNote()).toBe(note);
    // The note replaces the extension's own toast; nothing opens and the view does not reload.
    expect(outcome({ open_url: PHONE_SETTINGS_URL, toast: "Opening settings" }, undefined, "example-phone")).toEqual({
      view: undefined,
      reload: false,
      toast: note,
      url: undefined,
    });
  }, 15_000);

  it("leaves every other link as it was", () => {
    expect(outcome({ open_url: "persona://settings/connectors/phone/", toast: "Kept" })).toMatchObject({ toast: "Kept", url: undefined });
    expect(outcome({ open_url: "https://example.com/help", toast: "Kept" })).toMatchObject({ toast: "Kept", url: "https://example.com/help" });
    expect(outcome({ open_url: "persona://settings/extensions/example-phone" }, undefined, "example-phone")).toMatchObject({ settings: {} });
  });
});
