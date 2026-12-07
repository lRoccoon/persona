// How Rolldown (Vite 8) cuts the main bundle into chunks beyond its automatic split (#24981; docs/web/web.md "Vite 8 and its chunks").
// Left alone, Rolldown cuts what the first screen loads into hundreds of small files where Rollup made a few dozen:
// the same code, but small files compress worse one by one and each names its imports by hash, so the first screen
// came out 155 KB over FIRST_SCREEN_BUDGET (src/startup-preload.ts). These groups put back what Rollup's split gave:
// - `app-first`: what App (and its theme provider) loads at start beyond what an entry has already loaded;
// - one chunk per page loaded at idle (lazyPage(…, { idle: true })) for what it loads beyond those;
// - `modules-standalone`, as before (vite.config.ts STANDALONE_CHUNK).
// A group takes exactly its own modules (includeDependenciesRecursively: false): a module the entries load stays
// with them, so main.tsx, the admin page and the service worker load nothing more than before, and a group's chunk
// imports only from chunks already loaded before it.
// The plan names its roots as the bundler's module ids, which use forward slashes on every platform. A root the graph
// does not hold stops the build: on Windows, a path with backslashes once matched nothing, so App's group came out
// empty and the idle pages' groups took App's code, which put the idle pages on the first screen (#25293).
// Build time only.

/** The module graph as Rolldown's chunking context shows it. */
export interface ModuleGraph {
  getModuleInfo(id: string): { readonly importedIds: readonly string[] } | null;
}

/** The modules `roots` import statically, roots included, without going into or past `stop`. */
export function closure(graph: ModuleGraph, roots: Iterable<string>, stop: ReadonlySet<string> = new Set()): Set<string> {
  const seen = new Set<string>();
  const stack = [...roots];
  while (stack.length) {
    const id = stack.pop()!;
    if (seen.has(id) || stop.has(id)) continue;
    const info = graph.getModuleInfo(id);
    if (!info) continue;
    seen.add(id);
    stack.push(...info.importedIds);
  }
  return seen;
}

/** Where the groups start, as absolute module ids. */
export interface ChunkPlan {
  /** The bundle's entries (main.tsx, the admin page, the service worker, the font loader). */
  entries: readonly string[];
  /** What main.tsx imports to draw the app's first screen (App and its theme provider). */
  app: readonly string[];
  /** The pages loaded at idle, as startup-preload finds them while it transforms (filled in before chunking starts). */
  idle: ReadonlySet<string>;
  /** The modules-standalone chunk's modules. */
  standalone: ReadonlySet<string>;
}

/** Each module's group under `plan` in one graph: "app-first", "idle-<n>", "modules-standalone" or none. Throws when
 *  one of the plan's roots is not a module of the graph. */
export function groupOf(plan: ChunkPlan, graph: ModuleGraph): Map<string, string> {
  const missing = [...plan.entries, ...plan.app, ...plan.idle, ...plan.standalone].filter((id) => !graph.getModuleInfo(id));
  if (missing.length) {
    throw new Error(`chunk-groups: ${missing.join(", ")} ${missing.length === 1 ? "is not a module" : "are not modules"} of this build; name a root by its module id, with forward slashes on every platform (vite.config.ts src(), normalizePath)`);
  }
  const out = new Map<string, string>();
  for (const id of plan.standalone) out.set(id, "modules-standalone");
  const loaded = new Set([...closure(graph, plan.entries), ...plan.standalone]);
  const app = closure(graph, plan.app, loaded);
  for (const id of app) out.set(id, "app-first");
  const before = new Set([...loaded, ...app]);
  [...plan.idle].sort().forEach((root, i) => {
    for (const id of closure(graph, [root], before)) if (!out.has(id)) out.set(id, `idle-${i}`);
  });
  return out;
}

/** Rolldown's output.codeSplitting for `plan`: one group that names each module's chunk, computed once per graph. */
export function codeSplitting(plan: ChunkPlan) {
  const cache = new WeakMap<ModuleGraph, Map<string, string>>();
  const name = (id: string, graph: ModuleGraph) => {
    let groups = cache.get(graph);
    if (!groups) cache.set(graph, (groups = groupOf(plan, graph)));
    return groups.get(id) ?? null;
  };
  return { groups: [{ name, includeDependenciesRecursively: false }] };
}
