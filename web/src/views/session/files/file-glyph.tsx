// Chat links, the files panel and the palette share these glyphs. Keep them apart from parts.tsx (#17321).
import { extOf, glyphOf } from "../../../lib/files";
import { Icon } from "../../../ui/icons";

// File-type glyphs not in the shared icon set (same 24-unit stroke grammar as ui/icons.tsx).
const GLYPH = {
  code: <path d="m16 18 6-6-6-6M8 6l-6 6 6 6" />,
  sheet: (
    <>
      <rect x="3" y="3" width="18" height="18" rx="2" />
      <path d="M3 9h18M3 15h18M9 3v18" />
    </>
  ),
  data: <path d="M8 3H7a2 2 0 0 0-2 2v5a2 2 0 0 1-2 2 2 2 0 0 1 2 2v5a2 2 0 0 0 2 2h1M16 21h1a2 2 0 0 0 2-2v-5a2 2 0 0 1 2-2 2 2 0 0 1-2-2V5a2 2 0 0 0-2-2h-1" />,
  python: <path d="M8 8V5a2 2 0 0 1 2-2h6a2 2 0 0 1 2 2v5a2 2 0 0 1-2 2H8a2 2 0 0 0-2 2v5a2 2 0 0 0 2 2h6a2 2 0 0 0 2-2v-3M11 6h.01M13 18h.01M8 8H5a2 2 0 0 0-2 2v4a2 2 0 0 0 2 2h1m10 0h3a2 2 0 0 0 2-2v-4a2 2 0 0 0-2-2h-1" />,
  go: <path d="M12 7a5 5 0 1 0 0 10v-5H9m12 2a3 3 0 1 1-6 0 3 3 0 0 1 6 0Z" />,
  typescript: <path d="M3 7h8M7 7v10M21 7h-4a2.5 2.5 0 0 0 0 5h1.5a2.5 2.5 0 0 1 0 5H14" />,
  javascript: <path d="M11 7v7a3 3 0 0 1-6 0M21 7h-4a2.5 2.5 0 0 0 0 5h1.5a2.5 2.5 0 0 1 0 5H14" />,
  markdown: <path d="M3 17V7l4 5 4-5v10m3-3 3.5 3.5L21 14m-3.5 3.5V7" />,
  shell: <path d="m4 6 6 6-6 6m10 0h6" />,
  sql: (
    <>
      <ellipse cx="12" cy="5" rx="8" ry="3" />
      <path d="M4 5v14c0 1.7 3.6 3 8 3s8-1.3 8-3V5M4 12c0 1.7 3.6 3 8 3s8-1.3 8-3" />
    </>
  ),
};

const INLINE_GLYPH = new Map<string, keyof typeof GLYPH>([
  ["py", "python"], ["go", "go"], ["ts", "typescript"], ["tsx", "typescript"],
  ["js", "javascript"], ["jsx", "javascript"], ["md", "markdown"], ["markdown", "markdown"],
  ["sh", "shell"], ["bash", "shell"], ["zsh", "shell"], ["sql", "sql"],
]);

/** Listings use the base file families. Inline marks inherit the link color and distinguish common languages. */
export function FileGlyph({ name, dir, size = 16, inline }: { name: string; dir?: boolean; size?: number; inline?: boolean }) {
  const className = inline ? "path-link-glyph" : "shrink-0 text-ink-3";
  if (dir) return <Icon name="folder" size={size} className={className} />;
  const glyph = (inline ? INLINE_GLYPH.get(extOf(name)) : undefined) ?? glyphOf(name);
  if (glyph === "image" || glyph === "doc" || glyph === "pdf" || glyph === "file") {
    return <Icon name={glyph === "image" ? "image" : glyph === "doc" ? "book" : "read"} size={size} className={className} />;
  }
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth={1.9} strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" className={className}>
      {GLYPH[glyph]}
    </svg>
  );
}
