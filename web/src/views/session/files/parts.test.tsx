// The empty state every page shares (Empty): its line under the title wraps between words, so an English sentence is
// never cut inside a word ("make sure t / he hub", web usability audit item 86); only a string too long for a line of
// its own (a path, an id) may break inside it. Chrome's line breaking itself is checked by web/e2e/shell-connection.mjs.
import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { Empty, FileGlyph } from "./parts";

describe("Empty", () => {
  it("wraps its detail between words and breaks only an unbroken string that can't fit", () => {
    const html = renderToStaticMarkup(<Empty icon="hub" title="Offline" detail="Can't reach the hub. Check your network, or make sure the hub machine is on." />);
    const detail = /<div class="([^"]*)">Can&#x27;t reach the hub/.exec(html)?.[1].split(" ") ?? [];
    expect(detail).toContain("[overflow-wrap:anywhere]");
    expect(detail).not.toContain("break-all");
    expect(detail).not.toContain("break-words");
  });
});

describe("FileGlyph", () => {
  it("renders restrained neutral text-ink-3 glyphs for both folders and files", () => {
    const folder = renderToStaticMarkup(<FileGlyph name="src" dir size={14} />);
    expect(folder).toContain("text-ink-3");
    expect(folder).not.toContain("text-accent");

    const file = renderToStaticMarkup(<FileGlyph name="app.ts" size={14} />);
    expect(file).toContain("text-ink-3");
    expect(file).not.toContain("text-accent");
  });

  it("uses distinct inline glyphs and reuses each glyph across its extensions", () => {
    const groups = [
      ["app.py", "app.PY"], ["main.go"], ["app.ts", "app.tsx"], ["app.js", "app.jsx"],
      ["README.md", "README.markdown"], ["script.sh", "script.bash", "script.zsh"], ["seed.sql"],
      ["data.json", "data.jsonl", "data.yml", "data.yaml", "data.toml", "data.xml"],
      ["Package.swift", "index.html"], ["notes.txt", "notes.docx"], ["table.csv", "table.xlsx"],
      ["photo.png", "photo.jpeg"], ["Makefile", "backup.zip", "paper.pdf"],
    ];
    const glyph = (name: string) => renderToStaticMarkup(<FileGlyph name={name} inline />);
    const variants = groups.map(([first, ...aliases]) => {
      const html = glyph(first);
      expect(html).toContain('stroke="currentColor"');
      expect(html).toContain('aria-hidden="true"');
      for (const alias of aliases) expect(glyph(alias)).toBe(html);
      return html;
    });
    expect(new Set(variants).size).toBe(groups.length);
    const folder = renderToStaticMarkup(<FileGlyph name="folder.py" dir inline />);
    expect(variants).not.toContain(folder);
  });
});
