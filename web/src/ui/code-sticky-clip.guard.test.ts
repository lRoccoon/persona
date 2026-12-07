// @vitest-environment node
// #25169: a rounded card that only clips its children to its corners must use `overflow-clip`, not
// `overflow-hidden`. `overflow: hidden` makes the card a scroll container even though it never scrolls, so a
// sticky code head inside a long block sticks to the card instead of the chat/scroll area (the head then stays at
// the block's top, losing Copy once the block is scrolled). `overflow: clip` clips the same corners without
// creating a scroll container. This pins the contract at every card surface the issue lists; the shared Collapse
// contract is covered in collapse.test.tsx / atoms.test.tsx.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";

const whole = (file: string) => readFileSync(join(__dirname, file), "utf8");

/** One function's source in a file holding several kinds of card. */
function part(file: string, name: string): string {
  const src = whole(file);
  const start = src.indexOf(`function ${name}(`);
  if (start < 0) throw new Error(`${name} is not in ${file}`);
  const next = src.slice(start + 1).search(/\n(?:export )?function \w+\(/);
  return next < 0 ? src.slice(start) : src.slice(start, start + 1 + next);
}

/** The JSX line in a component part that carries the card's className (comments may mention either token). */
function classNameLine(source: string, anchor: string): string {
  const line = source.split("\n").find((l) => l.includes("className=") && l.includes(anchor));
  if (!line) throw new Error(`no className line containing ${anchor}`);
  return line;
}

describe("rounded cards clip with overflow-clip so sticky code heads reach the outer scroller (#25169)", () => {
  it("the knowledge Card (KBParts) clips its rounded corners with overflow-clip", () => {
    const line = classNameLine(part("../views/knowledge/KBParts.tsx", "Card"), "rounded-card");
    expect(line).toContain("overflow-clip rounded-card");
    expect(line).not.toContain("overflow-hidden");
  });

  it("the GitHub thread card (ConnectorThread) uses overflow-clip while avatar clips stay hidden", () => {
    const line = classNameLine(part("../views/inbox/ConnectorThread.tsx", "Card"), "rounded-[12px]");
    expect(line).toContain("overflow-clip rounded-[12px]");
    expect(line).not.toContain("overflow-hidden");
    // the monogram/avatar tiles elsewhere in the file clip images, not code blocks: keep their hidden clip
    const src = whole("../views/inbox/ConnectorThread.tsx");
    expect(src).toContain("relative block overflow-hidden rounded-[14px]");
  });

  it("both HandoffGroup card roots (carried-over and dispatch) use overflow-clip", () => {
    const lines = whole("../views/assistant/HandoffGroup.tsx")
      .split("\n")
      .filter((line) => line.includes("data-handoff-group="));
    expect(lines).toHaveLength(2);
    for (const line of lines) {
      expect(line).toContain("overflow-clip rounded-card");
      expect(line).not.toContain("overflow-hidden");
    }
  });

  it("the session PRSection card uses overflow-clip while the folded comment clamp keeps its height clip", () => {
    const line = classNameLine(part("../views/session/GitPR.tsx", "PRSection"), "rounded-card");
    expect(line).toContain("divide-y divide-line overflow-clip rounded-card");
    expect(line).not.toContain("overflow-hidden");
    // ThreadRow's collapsed preview is an 8.5em height clamp whose class is dropped when unfolded; it is not a
    // rounded card and is outside #25169's card mapping.
    const thread = part("../views/session/GitPR.tsx", "ThreadRow");
    expect(thread).toContain("max-h-[8.5em] overflow-hidden");
  });

  it("the chat tool-view host chain (ToolViews article, ViewBody Run root, unified v14 card) clips too", () => {
    // the <article> wrapping every out-of-band tool view, including compact code views
    const toolViews = whole("../views/chat/ToolViews.tsx");
    expect(toolViews).toContain('data-tool-view={tv.id} className="overflow-clip rounded-card bg-surface shadow-card"');
    expect(toolViews).not.toContain('data-tool-view={tv.id} className="overflow-hidden');
    // the Run box that wraps compact section items (code items are non-standalone under `compact`)
    const viewBody = whole("../views/extensions/ViewBody.tsx");
    expect(viewBody).toContain('cx("overflow-clip", compact || bare ? "" :');
    // the unified UI v14 assistant card shell that wraps ViewSections in chat
    const css = whole("intelligent-card.css");
    const v14 = css.match(/\.p-v14-card\s*\{([^}]*)\}/)?.[1] ?? "";
    expect(v14).toMatch(/overflow:\s*clip;/);
    expect(v14).not.toMatch(/overflow:\s*hidden;/);
  });
});
