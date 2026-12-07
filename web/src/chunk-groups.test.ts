import { describe, expect, it } from "vitest";
import { closure, groupOf, type ChunkPlan, type ModuleGraph } from "./chunk-groups";

// A small app: main.tsx loads App at start; App and the admin page share lib/api; App has an idle page; a lazy page
// beyond them shares App's store.
const edges: Record<string, string[]> = {
  "main": ["lib/boot"],
  "lib/boot": [],
  "admin": ["lib/api"],
  "sw": [],
  "theme": ["ui/tokens"],
  "ui/tokens": [],
  "App": ["lib/store", "lib/api", "lib/boot", "views/Home"],
  "lib/store": [],
  "lib/api": [],
  "views/Home": ["lib/store"],
  "views/Palette": ["views/palette-list", "lib/store"],
  "views/palette-list": [],
  "views/Settings": ["lib/store", "views/settings-form"],
  "views/settings-form": [],
  "modules/standalone": [],
};
const graph: ModuleGraph = { getModuleInfo: (id) => (id in edges ? { importedIds: edges[id] } : null) };
const plan: ChunkPlan = { entries: ["main", "admin", "sw"], app: ["theme", "App"], idle: new Set(["views/Palette"]), standalone: new Set(["modules/standalone"]) };

describe("chunk groups", () => {
  it("follow static imports from their roots and stop where told", () => {
    expect([...closure(graph, ["App"])].sort()).toEqual(["App", "lib/api", "lib/boot", "lib/store", "views/Home"]);
    expect([...closure(graph, ["App"], new Set(["lib/api", "lib/boot"]))].sort()).toEqual(["App", "lib/store", "views/Home"]);
  });

  it("put what App loads at start in one chunk, but nothing an entry already loads", () => {
    const groups = groupOf(plan, graph);
    const app = [...groups].filter(([, g]) => g === "app-first").map(([id]) => id).sort();
    expect(app).toEqual(["App", "lib/store", "theme", "ui/tokens", "views/Home"]);
    // main's own module and the module the admin page shares with App stay with their entries
    expect(groups.has("lib/boot")).toBe(false);
    expect(groups.has("lib/api")).toBe(false);
  });

  it("give an idle page a chunk of what it loads beyond the first screen, and leave other lazy pages alone", () => {
    const groups = groupOf(plan, graph);
    expect(groups.get("views/Palette")).toBe("idle-0");
    expect(groups.get("views/palette-list")).toBe("idle-0");
    expect(groups.get("lib/store")).toBe("app-first"); // already in the first screen
    expect(groups.has("views/Settings")).toBe(false);
    expect(groups.has("views/settings-form")).toBe(false);
  });

  it("keep the modules-standalone chunk as it was", () => {
    expect(groupOf(plan, graph).get("modules/standalone")).toBe("modules-standalone");
  });

  it("stop at a root the graph does not hold, rather than group nothing (#25293)", () => {
    // On Windows a path from fileURLToPath has backslashes, while the bundler's module ids have forward slashes: App's
    // group matched nothing, and the idle page's group took App's code onto the first screen.
    const ids: Record<string, string[]> = { "C:/web/src/App.tsx": ["C:/web/src/lib/store.ts"], "C:/web/src/lib/store.ts": [], "C:/web/src/views/Palette.tsx": ["C:/web/src/lib/store.ts"] };
    const windows: ModuleGraph = { getModuleInfo: (id) => (id in ids ? { importedIds: ids[id] } : null) };
    const idle = new Set(["C:/web/src/views/Palette.tsx"]);
    expect(() => groupOf({ entries: [], app: ["C:\\web\\src\\App.tsx"], idle, standalone: new Set() }, windows)).toThrow(/C:\\web\\src\\App\.tsx is not a module of this build/);
    expect(groupOf({ entries: [], app: ["C:/web/src/App.tsx"], idle, standalone: new Set() }, windows).get("C:/web/src/lib/store.ts")).toBe("app-first");
  });
});
