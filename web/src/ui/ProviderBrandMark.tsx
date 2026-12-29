// Brand marks for built-in model providers in Settings › Model providers (Add provider wizard, ProviderWizard.tsx).
// Drawn as published (CLAUDE.md: brand marks are not redrawn): monochrome template marks use CSS masks in the text
// color so they stay legible in light and dark themes; multi-color marks keep their official colors. Each file is
// loaded with `?no-inline` and watched via `useMarkFailed`, falling back cleanly to the generic icon when unavailable.
//
// Asset sources (also recorded in THIRD_PARTY_NOTICES.md):
//   anthropic   Simple Icons 16.36.0 `claude.svg` (coral #D97757, shared with AgentMark)
//   openai      OpenAI Blossom `chatgpt-blossom-black.svg` (monochrome template, shared with AgentMark)
//   deepseek    Simple Icons 16.36.0 `deepseek.svg` in official #4D6BFE blue (shared with AgentMark)
//   kimi        Simple Icons 16.36.0 `kimi.svg` (monochrome template, shared with AgentMark)
//   grok        Lobe Icons 1.104.0 `grok.svg` (monochrome template, shared with AgentMark)
//   zhipu       Lobe Icons 1.107.0 `zhipu-color.svg` (viewBox cropped to glyph)
//   bailian     Lobe Icons 1.107.0 `bailian-color.svg` (viewBox cropped to glyph)
//   minimax     Lobe Icons 1.107.0 `minimax-color.svg` (viewBox cropped to glyph)
//   volcengine  Lobe Icons 1.107.0 `volcengine-color.svg` (viewBox cropped to glyph)
import { BUILTIN_PLUGIN, type LauncherPreset } from "../lib/launcher-presets";
import { Icon, type IconName } from "./icons";
import { useMarkFailed } from "./mark-file";
import claudeMark from "./brands/claude.svg?no-inline";
import codexMark from "./brands/codex.svg?no-inline";
import dshMark from "./brands/dsh.svg?no-inline";
import kimiMark from "./brands/kimi.svg?no-inline";
import grokMark from "./brands/grok.svg?no-inline";
import zhipuMark from "./brands/zhipu.svg?no-inline";
import bailianMark from "./brands/bailian.svg?no-inline";
import minimaxMark from "./brands/minimax.svg?no-inline";
import volcengineMark from "./brands/volcengine.svg?no-inline";

export type ProviderBrandId =
  | "anthropic"
  | "openai"
  | "deepseek"
  | "kimi"
  | "zhipu"
  | "bailian"
  | "minimax"
  | "volcengine"
  | "grok";

// `fit`: optical share of the mark box (typically 18px inside a 32px tile) so round, wide and dense marks balance visually.
const MARKS: Record<ProviderBrandId, { src: string; template?: boolean; fit: number }> = {
  anthropic: { src: claudeMark, fit: 1 },
  openai: { src: codexMark, template: true, fit: 1 },
  deepseek: { src: dshMark, fit: 1 },
  kimi: { src: kimiMark, template: true, fit: 0.88 },
  zhipu: { src: zhipuMark, fit: 1 },
  bailian: { src: bailianMark, fit: 0.96 },
  minimax: { src: minimaxMark, fit: 1 },
  volcengine: { src: volcengineMark, fit: 0.96 },
  grok: { src: grokMark, template: true, fit: 1 },
};

const PRESET_BRANDS: Record<string, ProviderBrandId> = {
  "builtin/anthropic": "anthropic",
  "builtin/openai": "openai",
  "builtin/deepseek": "deepseek",
  "builtin/kimi": "kimi",
  "builtin/kimi-intl": "kimi",
  "builtin/glm": "zhipu",
  "builtin/bailian": "bailian",
  "builtin/minimax": "minimax",
  "builtin/minimax-intl": "minimax",
  "builtin/volcengine": "volcengine",
  "builtin/volcengine-coding": "volcengine",
  "builtin/volcengine-agent": "volcengine",
  "builtin/grok": "grok",
};

const GROUP_BRANDS: Record<string, ProviderBrandId> = {
  volcengine: "volcengine",
};

/** Resolve a built-in provider preset to its brand mark id, or undefined for unknown / extension presets. */
export function providerPresetBrand(preset: Pick<LauncherPreset, "id" | "plugin" | "group">): ProviderBrandId | undefined {
  if (preset.plugin !== BUILTIN_PLUGIN) return undefined;
  const exact = PRESET_BRANDS[preset.id];
  if (exact) return exact;
  const group = preset.group?.trim();
  return group ? GROUP_BRANDS[group] : undefined;
}

/** Resolve a provider group entry (e.g. `volcengine`) to its brand mark id, falling back to its first preset. */
export function providerGroupBrand(groupKey: string, presets: readonly Pick<LauncherPreset, "id" | "plugin" | "group">[]): ProviderBrandId | undefined {
  return GROUP_BRANDS[groupKey.trim()] ?? (presets.length ? providerPresetBrand(presets[0]!) : undefined);
}

/** The file a provider's brand mark is drawn from (watched by ui/mark-file.ts). */
export const providerBrandMarkFile = (brand: ProviderBrandId): string => MARKS[brand].src;

/**
 * Draws a built-in model provider's brand mark inside a fixed box, falling back to `fallbackIcon` if the SVG asset
 * cannot load. Decorative by default because the provider name sits right beside it.
 */
export function ProviderBrandMark({
  brand,
  size = 18,
  fallbackIcon = "spark",
  fallbackSize = 15,
  className = "",
}: {
  brand: ProviderBrandId;
  size?: number;
  fallbackIcon?: IconName;
  fallbackSize?: number;
  className?: string;
}) {
  const { src, template, fit } = MARKS[brand];
  const px = Math.round(size * fit);
  const broken = useMarkFailed(src);
  if (broken) {
    return (
      <span
        aria-hidden
        data-provider-brand-fallback={brand}
        className={`inline-flex shrink-0 items-center justify-center ${className}`}
        style={{ width: size, height: size }}
      >
        <Icon name={fallbackIcon} size={fallbackSize} />
      </span>
    );
  }
  if (template) {
    const mask = `url("${src}") center / contain no-repeat`;
    return (
      <span
        aria-hidden
        data-provider-brand={brand}
        className={`inline-flex shrink-0 items-center justify-center text-ink ${className}`}
        style={{ width: size, height: size }}
      >
        <span className="block bg-current" style={{ width: px, height: px, mask, WebkitMask: mask }} />
      </span>
    );
  }
  return (
    <span
      aria-hidden
      data-provider-brand={brand}
      className={`inline-flex shrink-0 items-center justify-center ${className}`}
      style={{ width: size, height: size }}
    >
      <img src={src} alt="" aria-hidden width={px} height={px} className="object-contain" style={{ width: px, height: px }} />
    </span>
  );
}
