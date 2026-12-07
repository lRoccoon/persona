// @vitest-environment node
// #25169: the hand-written code views that bypass the shared CodeBlock (Mermaid source, the extension CodeView title
// bar, the Inbox history Raw row) pin their own bar with the same sticky contract as `[data-code-head]`:
// `position: sticky; top: var(--sticky-top, 0px)`, so the bar stays under the scroll area's own header and leaves
// with the block. The class is the shared contract; component tests assert the bars actually carry it.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";

const web = (file: string) => readFileSync(join(__dirname, "..", file), "utf8");

describe("hand-written code bars share the sticky-head contract (#25169)", () => {
  it("styles.css defines .code-sticky-head with the --sticky-top offset", () => {
    const css = web("styles.css");
    const rule = css.match(/\.code-sticky-head\s*\{([^}]*)\}/)?.[1] ?? "";
    expect(rule).toMatch(/position:\s*sticky;/);
    expect(rule).toMatch(/top:\s*var\(--sticky-top,\s*0px\);/);
    expect(rule).toMatch(/z-index:\s*\d+;/);
  });

  it("the extension CodeView card clips with overflow-clip and its title+tool head is the sticky head", () => {
    const src = web("views/extensions/CodeViews.tsx");
    expect(src).toContain('export const card = "overflow-clip rounded-card bg-surface shadow-card";');
    // the sticky wrapper opens right before the h-10 title bar and also wraps the find/goto tool row
    const headOpen = src.indexOf('className="code-sticky-head bg-surface"');
    expect(headOpen).toBeGreaterThan(0);
    const titleBar = src.indexOf('className="flex h-10 items-center gap-1 border-b border-line pr-2 pl-3.5"', headOpen);
    expect(titleBar).toBeGreaterThan(headOpen);
    const toolRow = src.indexOf('className="flex h-10 items-center gap-2 border-b border-line px-3"', titleBar);
    expect(toolRow).toBeGreaterThan(titleBar);
    // the code body keeps its own horizontal scroll and is not the head
    expect(src).toContain('className={cx("code-hl bg-inset font-mono text-[12px] outline-none", !wrap && "overflow-x-auto")}');
  });

  it("the Mermaid source view pins its hover strip through the sticky anchor; the diagram overlay stays absolute", () => {
    const src = web("ui/Mermaid.tsx");
    expect(src).toContain('className="code-sticky-head h-0"');
    // the shared strip keeps its corner placement and hover/touch reveal; both branches render it
    expect(src).toContain('"absolute top-1.5 right-1.5 flex gap-1 opacity-0 transition-opacity duration-150');
    expect(src).toContain("group-hover/code:opacity-100");
    expect(src).toContain("[@media(hover:none)]:opacity-100");
    // the sticky anchor is the first child, before the source <pre>, so sticky travel starts at the block top
    const anchorAt = src.indexOf('data-mermaid-source-head=""');
    const preAt = src.indexOf("<pre className={cx(!svg && !error");
    expect(anchorAt).toBeGreaterThan(0);
    expect(preAt).toBeGreaterThan(anchorAt);
  });

  it("the Inbox history Raw label/Copy row is the sticky head with the panel surface behind it", () => {
    const src = web("views/inbox/HistoryDetails.tsx");
    const rawPart = src.slice(src.indexOf("function Raw("), src.indexOf("function Ways("));
    expect(rawPart).toContain('className="code-sticky-head bg-surface flex items-center justify-between gap-2"');
    expect(rawPart).toContain('data-history-raw');
  });
});
