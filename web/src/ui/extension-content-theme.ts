import {
  THEME_BORDER_STRENGTHS, THEME_BUBBLE_STYLES, THEME_DENSITIES, THEME_SHADOWS, THEME_TYPOGRAPHIES,
  type ThemeTextSurface, type ThemeTokens,
} from "../lib/extension-wire";
import { contrast, MIN_TEXT_CONTRAST } from "./extension-theme";
import type { ThemeIdentity } from "./extension-theme-choice";

export interface ContentTheme extends ThemeIdentity {
  tokens: ThemeTokens;
}

function record(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function closed(value: unknown, keys: readonly string[]): value is Record<string, unknown> {
  return record(value) && Object.keys(value).every((key) => keys.includes(key));
}

function hex(value: unknown): value is string {
  return typeof value === "string" && value.length === 7 && /^#[0-9a-f]{6}$/i.test(value);
}

function textSurface(value: unknown): boolean {
  if (!closed(value, ["surface", "text", "muted_text"]) || !hex(value.surface) || !hex(value.text)) return false;
  return contrast(value.text, value.surface) >= MIN_TEXT_CONTRAST &&
    (!Object.hasOwn(value, "muted_text") || (hex(value.muted_text) && contrast(value.muted_text, value.surface) >= MIN_TEXT_CONTRAST));
}

function palette(value: unknown): boolean {
  return closed(value, ["content", "bubble"]) && textSurface(value.content) &&
    (!Object.hasOwn(value, "bubble") || textSurface(value.bubble));
}

function radius(value: unknown): boolean {
  return typeof value === "number" && Number.isInteger(value) && value >= 0 && value <= 24;
}

const oneOf = (values: readonly string[]) => (value: unknown) => typeof value === "string" && values.includes(value);
const checks = {
  colors: (value) => closed(value, ["light", "dark"]) && palette(value.light) && palette(value.dark),
  radii: (value) => closed(value, ["panel", "bubble"]) && radius(value.panel) && radius(value.bubble),
  shadow: oneOf(THEME_SHADOWS),
  border_strength: oneOf(THEME_BORDER_STRENGTHS),
  density: oneOf(THEME_DENSITIES),
  typography: oneOf(THEME_TYPOGRAPHIES),
  bubble_style: oneOf(THEME_BUBBLE_STYLES),
} satisfies Record<keyof ThemeTokens, (value: unknown) => boolean>;

export function validThemeTokens(value: unknown): value is ThemeTokens {
  return closed(value, Object.keys(checks)) && Object.keys(value).length > 0 &&
    Object.keys(checks).every((key) => !Object.hasOwn(value, key) || checks[key as keyof ThemeTokens](value[key]));
}

export function allowedContentTheme(value: unknown): value is ContentTheme {
  const id = /^[a-z0-9][a-z0-9_-]{0,31}$/;
  return record(value) && typeof value.extension === "string" && id.test(value.extension) &&
    typeof value.id === "string" && id.test(value.id) &&
    typeof value.name === "string" && !!value.name.trim() &&
    typeof value.extension_name === "string" && !!value.extension_name.trim() &&
    validThemeTokens(value.tokens);
}

// Admit only the markup produced by the prose renderers. An unrecognized control anywhere in a reply keeps the
// whole reply at its built-in appearance so even inherited colors and fonts stay out of that control.
const COPY_CODE = 'code[data-copy-code][role="button"]';
const CODE_HEAD = ".code-block[data-code-block] > div[data-code-head]";
const CODE_TOOLS = `${CODE_HEAD} > div[data-code-bar] > div`;
const QUOTE = "blockquote[data-reply-quote]";
const TABLE_COPY = ".md-table > span[data-table-copy]";
const REPLY_IMAGES = ":is(div, span)[data-reply-images]";
const IMAGE_GATE = 'button:is([data-external-image="gate"], [data-external-image="retry"])';
const KATEX_MATHML = ".katex > .katex-mathml > math";
const PROSE_BUTTON = `:is(
  ${CODE_TOOLS} > button:is([data-code-copy], [data-code-wrap], [data-put-in-terminal]),
  ${QUOTE} > button:is([data-quote-copy], [data-quote-fold]), ${TABLE_COPY} > button,
  ${REPLY_IMAGES} button:is([data-reply-picture], [data-local-image-retry]), ${IMAGE_GATE}
)[type="button"]`;
const PROSE_ICON = `:is(
  svg[aria-hidden="true"]:is(a.path-link .path-link-glyph, ${QUOTE} > .quote-mark, ${PROSE_BUTTON} svg),
  .katex > .katex-html[aria-hidden="true"] svg
)`;
const PROSE_ELEMENTS = `:is(
  a,blockquote,br,code,del,em,h1,h2,h3,h4,h5,h6,hr,img,li,ol,p,pre,small,span,strong,sub,sup,table,tbody,td,th,thead,tr,ul,
  input[type="checkbox"][disabled], div.md-table, div.code-block[data-code-block],
  ${CODE_HEAD}, ${CODE_HEAD} > div[data-code-bar], ${CODE_HEAD} > div[data-code-notice]:empty, ${CODE_TOOLS},
  ${REPLY_IMAGES}, ${REPLY_IMAGES} div, section[data-footnotes], div[data-math-pending="display"],
  ${KATEX_MATHML}, ${KATEX_MATHML} :not(button,iframe,input,select,summary,textarea),
  ${QUOTE} > div, ${PROSE_BUTTON}, ${PROSE_ICON}, ${PROSE_ICON} :is(g,path,rect,circle,ellipse,line,polyline,polygon)
)`;
const CARD = ":is(.card-ui, [data-assistant-card], [data-pending-card], [data-card], [data-html-recovery])";
const CONTROL = `:is(${CARD}, [contenteditable], :is([role], [tabindex]):not(${COPY_CODE}))`;
const NON_PROSE = `:is(:not(${PROSE_ELEMENTS}), ${CONTROL})`;
const TEXT_ONLY = `:not(${CONTROL}, :has(${NON_PROSE}))`;
const REPLY = "[data-answer] > .prose-j";
const BALLOON = "[data-user-bubble] [data-hit-target]";
const WORDS = "[data-bubble-text]";
const PLAIN_BUBBLE = `${BALLOON}:has(> ${WORDS}:only-child):not(${CONTROL}, :has(> ${WORDS}${CONTROL}, > ${WORDS} ${NON_PROSE}))`;
const SURFACES = {
  content: `${REPLY}${TEXT_ONLY}:not(${CARD} *)`,
  bubble: `:is(${PLAIN_BUBBLE}, ${BALLOON} > ${WORDS}:not(:only-child)${TEXT_ONLY}):not(${CARD} *)`,
};

const FONT: Record<string, string> = { system: "system-ui", sans: "var(--font-sans)", serif: "ui-serif, Georgia, serif" };
const SHADOW: Record<string, string> = { none: "", subtle: "var(--shadow-card)", raised: "var(--shadow-raised)" };
const BORDER: Record<string, number> = { subtle: 13, standard: 22, strong: 34 };
const PADDING: Record<string, string> = {
  compact: "calc(var(--spacing) * 1.5) calc(var(--spacing) * 2.5)",
  comfortable: "calc(var(--spacing) * 2.5) calc(var(--spacing) * 4)",
  spacious: "calc(var(--spacing) * 4) calc(var(--spacing) * 5)",
};

function surfaceRules(root: string, scope: keyof typeof SURFACES, tokens: ThemeTokens, pair?: ThemeTextSurface): string {
  const bubble = scope === "bubble";
  const selector = `${root} ${SURFACES[scope]}`;
  const radius = tokens.radii?.[bubble ? "bubble" : "panel"];
  const padding = tokens.density ? PADDING[tokens.density] : !bubble && pair ? PADDING.comfortable : undefined;
  const outlined = bubble && tokens.bubble_style === "outlined";
  const plain = bubble && tokens.bubble_style === "plain";
  const border = plain ? 0 : BORDER[tokens.border_strength ?? (outlined ? "standard" : "")];
  const stroke = border && `inset 0 0 0 ${outlined ? 2 : 1}px color-mix(in srgb, currentColor ${border}%, transparent)`;
  const shadows = [stroke, SHADOW[tokens.shadow ?? ""]].filter(Boolean);
  const declarations = [
    pair && `background-color: ${pair.surface}; color: ${pair.text};`,
    !pair && (outlined || plain) && "background-color: var(--canvas); color: var(--ink);",
    radius !== undefined && `border-radius: ${radius}px;`,
    padding && `padding: ${padding};`,
    tokens.typography && `font-family: ${FONT[tokens.typography]};`,
    (shadows.length || tokens.shadow === "none" || plain) && `box-shadow: ${shadows.join(", ") || "none"};`,
  ].filter(Boolean);
  if (!declarations.length) return "";
  const nativeFont = tokens.typography
    ? `${selector} :is(${CODE_HEAD}, ${REPLY_IMAGES}, ${IMAGE_GATE}) { font-family: var(--font-sans); }\n`
    : "";
  const muted = pair?.muted_text ?? pair?.text;
  const colors = pair && [
    `${selector} :is(${CODE_HEAD}, ${REPLY_IMAGES}) { color: var(--ink); }`,
    `${selector} :is(a, a code) { color: ${pair.text}; }`,
    `${selector} :is(h4, small, blockquote, th, code:not(a code, pre code)), ${selector} li::marker { color: ${muted}; }`,
    `${selector} code[data-copy-code] { background-color: transparent; }`,
    `${selector} code[data-copy-code]:hover { text-decoration: underline; }`,
    // Quotes and tables read on the validated content surface. Fences keep their own inset and syntax palette.
    `${selector} :is(blockquote, th) { background: none; }`,
    `${selector} :is(blockquote, hr, th, td) { border-color: color-mix(in srgb, currentColor ${BORDER.strong}%, transparent); }`,
    `${selector} ${QUOTE} > :is(.quote-mark, [data-quote-fold]) { color: inherit; }`,
    `${selector} :is(.code-block, pre, table) { box-shadow: none; }`,
    `${selector} pre {
      color: var(--ink);
      --hl-type: color-mix(in srgb, var(--term-cyan), var(--ink) 35%);
      --hl-keyword: color-mix(in srgb, var(--term-magenta), var(--ink) 35%);
    }`,
    `${selector} ${TABLE_COPY} { background-image: linear-gradient(to right, transparent, ${pair.surface} 40%); }`,
  ].join("\n");
  return `${selector} { ${declarations.join(" ")} }\n${nativeFont}${colors ?? ""}`;
}

/** Insert rules for both schemes so switching appearance updates the entire pair in the same paint. */
export function applyContentTheme(tokens: ThemeTokens): (() => void) | undefined {
  if (!validThemeTokens(tokens)) return;
  const style = document.createElement("style");
  style.dataset.extensionThemeTokens = "";
  style.textContent = (["light", "dark"] as const).map((scheme) => {
    const root = scheme === "dark" ? ":root.dark" : ":root:not(.dark)";
    const colors = tokens.colors?.[scheme];
    return [surfaceRules(root, "content", tokens, colors?.content), surfaceRules(root, "bubble", tokens, colors?.bubble)].join("\n");
  }).join("\n");
  document.head.appendChild(style);
  return () => style.remove();
}
