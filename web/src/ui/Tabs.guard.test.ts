// @vitest-environment node
// One in-page tab bar on every web page (docs/design/DESIGN_SYSTEM.md 3.5, #24539): ui/Tabs.tsx. Nothing else writes its
// own role="tablist" (its own keyboard, its own look): it switches panels with Tabs, picks a value with Segmented (a
// radiogroup) and goes to a route with a link marked aria-current. The places written before Tabs are listed below with
// how many tab lists each still draws by hand; the list only shrinks (#24539 moves them in batches).
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { describe, expect, it } from "vitest";

const SRC = join(__dirname, "..");
const OWNER = "ui/Tabs.tsx";

/** Hand-written tab lists still to move, by file (relative to src/), and how many each draws. Lower a count, or drop the
 *  line, when a place moves; never raise one or add a line. */
const STILL_TO_MOVE: Record<string, number> = {
  "modules/weekly-review/Presenter.tsx": 1, // the slides' dots: a carousel's picker
  "views/chat/TeamPanel.tsx": 1, // scrolls with arrow buttons
  "views/session/files/SheetView.tsx": 1, // a spreadsheet's sheets, docked at the bottom
};

function sources(dir: string): string[] {
  return readdirSync(dir).flatMap((f) => {
    const p = join(dir, f);
    if (statSync(p).isDirectory()) return sources(p);
    return /\.tsx?$/.test(f) && !/\.test\.tsx?$/.test(f) ? [p] : [];
  });
}

// Read once, while the file is collected (lib/busy-motion.test.ts says why).
const SOURCES = sources(SRC).map((file) => ({ file: relative(SRC, file), text: readFileSync(file, "utf8") })).filter((s) => s.file !== OWNER);
const TABLIST = /\brole\s*(=|:)\s*\{?\s*["'`]tablist["'`]/g;
const drawn = new Map(SOURCES.map(({ file, text }) => [file, (text.match(TABLIST) ?? []).length] as const).filter(([, n]) => n > 0));

describe("a hand-written tab list", () => {
  it("is not written in a new place", () => {
    const fresh = [...drawn.keys()].filter((file) => !(file in STILL_TO_MOVE));
    expect(fresh, "switch panels with ui/Tabs.tsx, pick a value with Segmented, go to a route with an aria-current link").toEqual([]);
  });

  it("is not added where some are still to move", () => {
    const more = [...drawn].filter(([file, n]) => n > (STILL_TO_MOVE[file] ?? 0)).map(([file, n]) => `${file}: ${n} > ${STILL_TO_MOVE[file]}`);
    expect(more, "move it to ui/Tabs.tsx instead").toEqual([]);
  });

  it("is counted down when a place moves (the list only shrinks)", () => {
    const stale = Object.entries(STILL_TO_MOVE).filter(([file, n]) => (drawn.get(file) ?? 0) < n).map(([file, n]) => `${file}: ${drawn.get(file) ?? 0} < ${n}`);
    expect(stale, "lower the count in STILL_TO_MOVE, or drop the line").toEqual([]);
  });
});
