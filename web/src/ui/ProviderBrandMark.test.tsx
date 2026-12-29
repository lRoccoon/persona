/// <reference types="node" />
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import {
  ProviderBrandMark,
  providerBrandMarkFile,
  providerGroupBrand,
  providerPresetBrand,
  type ProviderBrandId,
} from "./ProviderBrandMark";

const BUILTIN_PRESETS_PATH = new URL("../../../server/internal/assistant/models/presets_builtin.json", import.meta.url);

describe("ProviderBrandMark", () => {
  it("maps every built-in preset in presets_builtin.json to a brand mark", () => {
    const raw = JSON.parse(readFileSync(BUILTIN_PRESETS_PATH, "utf8")) as { id: string; group?: string }[];
    expect(raw.length).toBeGreaterThanOrEqual(10);
    for (const preset of raw) {
      const brand = providerPresetBrand({ id: preset.id, plugin: "builtin", group: preset.group });
      expect(brand, preset.id).toBeDefined();
      expect(providerBrandMarkFile(brand!)).toBeTruthy();
    }
  });

  it("maps grouped presets and international variants consistently", () => {
    expect(providerPresetBrand({ id: "builtin/anthropic", plugin: "builtin" })).toBe("anthropic");
    expect(providerPresetBrand({ id: "builtin/openai", plugin: "builtin" })).toBe("openai");
    expect(providerPresetBrand({ id: "builtin/deepseek", plugin: "builtin" })).toBe("deepseek");
    expect(providerPresetBrand({ id: "builtin/kimi", plugin: "builtin" })).toBe("kimi");
    expect(providerPresetBrand({ id: "builtin/kimi-intl", plugin: "builtin" })).toBe("kimi");
    expect(providerPresetBrand({ id: "builtin/glm", plugin: "builtin" })).toBe("zhipu");
    expect(providerPresetBrand({ id: "builtin/bailian", plugin: "builtin" })).toBe("bailian");
    expect(providerPresetBrand({ id: "builtin/minimax", plugin: "builtin" })).toBe("minimax");
    expect(providerPresetBrand({ id: "builtin/minimax-intl", plugin: "builtin" })).toBe("minimax");
    expect(providerPresetBrand({ id: "builtin/volcengine", plugin: "builtin", group: "volcengine" })).toBe("volcengine");
    expect(providerPresetBrand({ id: "builtin/volcengine-coding", plugin: "builtin", group: "volcengine" })).toBe("volcengine");
    expect(providerPresetBrand({ id: "builtin/volcengine-agent", plugin: "builtin", group: "volcengine" })).toBe("volcengine");
    expect(providerPresetBrand({ id: "builtin/grok", plugin: "builtin" })).toBe("grok");
    expect(providerGroupBrand("volcengine", [{ id: "builtin/volcengine", plugin: "builtin", group: "volcengine" }])).toBe("volcengine");
  });

  it("returns undefined for unknown built-in presets and extension presets", () => {
    expect(providerPresetBrand({ id: "builtin/unknown-vendor", plugin: "builtin" })).toBeUndefined();
    expect(providerPresetBrand({ id: "example-gateway/team", plugin: "example-gateway" })).toBeUndefined();
    expect(providerPresetBrand({ id: "builtin/glm", plugin: "third-party" })).toBeUndefined();
    expect(providerGroupBrand("other-group", [{ id: "builtin/unknown", plugin: "builtin" }])).toBeUndefined();
  });

  it("renders monochrome marks with CSS mask and color marks with <img>", () => {
    const templates: ProviderBrandId[] = ["openai", "kimi", "grok"];
    const colored: ProviderBrandId[] = ["anthropic", "deepseek", "zhipu", "bailian", "minimax", "volcengine"];
    for (const b of templates) {
      const html = renderToStaticMarkup(<ProviderBrandMark brand={b} size={18} />);
      expect(html, b).toContain(`data-provider-brand="${b}"`);
      expect(html, b).toContain("mask:");
      expect(html, b).not.toContain("<img");
    }
    for (const b of colored) {
      const html = renderToStaticMarkup(<ProviderBrandMark brand={b} size={18} />);
      expect(html, b).toContain(`data-provider-brand="${b}"`);
      expect(html, b).toContain("<img");
      expect(html, b).toContain("src=");
    }
  });
});
