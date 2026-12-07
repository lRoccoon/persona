import { dirname, join, posix } from "node:path";
import { fileURLToPath } from "node:url";
import type { Plugin } from "vite";
import earlyEntries from "./src/i18n/early-entries.json";

const sourceDir = join(dirname(fileURLToPath(import.meta.url)), "src");
export const earlyEntryIds = new Set(earlyEntries.map((entry) => join(sourceDir, entry).replace(/\\/g, "/")));

/** The strings a lazy import waits for, by the module that imports and the module it loads: none for the admin page,
 *  a catalog or a module's standalone page, the early catalog for an early entry, the rest for any other lazy import
 *  but main.tsx's own (main.tsx loads App and the first screen's pieces before any catalog but the startup one). */
export function holdGate(moduleId: string, targetModuleId: string | null): "__personaI18nEarly" | "__personaI18nRest" | null {
  if (moduleId.includes("/src/admin/") || targetModuleId?.startsWith("\0i18n-catalog:") || /\/src\/modules\/[^/]+\/standalone\.tsx$/.test(targetModuleId ?? "")) return null;
  const early = earlyEntryIds.has(targetModuleId ?? "");
  if (!early && moduleId.endsWith("/src/main.tsx")) return null;
  return early ? "__personaI18nEarly" : "__personaI18nRest";
}

// A lazy import in a chunk's code before minification: import("./Page-<hash placeholder>.js").
const LAZY_IMPORT = /\bimport\((["'`])(\.{1,2}\/[^"'`]+)\1\)/g;

// Vite can preload a lazy chunk and its static dependencies while its import waits for strings. startupPreload
// checks the statically reachable code of both the unwrapped startup imports and the early entries.
// Each lazy import in a chunk becomes Promise.resolve(globalThis.<gate>?.()).then(()=>import("…")), inside Vite's
// preload call, so the chunk's files load at once and its code runs once the strings are in. Rolldown (Vite 8) has
// no renderDynamicImport hook, so this reads each import's target from the chunk graph (meta.chunks) and each
// importer from the code of the modules whose imports follow other rules (main.tsx's, the admin page's) (#24981).
export const holdLazyImports = {
  name: "hold-lazy-imports",
  apply: "build",
  renderChunk(code, chunk, _options, meta) {
    const chunks = new Map(Object.values(meta.chunks).map((c) => [c.fileName, c]));
    const spans: { id: string; start: number; end: number }[] = [];
    for (const [id, m] of Object.entries(chunk.modules)) {
      if (!m.code || !(id.includes("/src/admin/") || id.endsWith("/src/main.tsx"))) continue;
      const start = code.indexOf(m.code);
      if (start < 0) this.error(`hold-lazy-imports: ${id}'s code is not as rendered in ${chunk.fileName}, so its lazy imports cannot be told apart`);
      spans.push({ id, start, end: start + m.code.length });
    }
    let changed = false;
    const out = code.replace(LAZY_IMPORT, (whole: string, _quote: string, spec: string, offset: number) => {
      const target = chunks.get(posix.join(posix.dirname(chunk.fileName), spec));
      if (!target) return whole; // not a chunk of this build (an asset, a URL)
      const importer = spans.find((s) => offset >= s.start && offset < s.end)?.id ?? chunk.fileName;
      if (!target.facadeModuleId) {
        // A chunk that is not one module's: its lazy imports all wait for the rest of the strings, which is right
        // unless it holds a module that must load otherwise.
        const special = target.moduleIds.find((id) => holdGate(importer, id) !== "__personaI18nRest");
        if (special) this.error(`hold-lazy-imports: ${chunk.fileName} imports ${target.fileName}, which holds ${special} but is not its chunk alone, so the strings it waits for are unknown (src/chunk-groups.ts)`);
      }
      const gate = holdGate(importer, target.facadeModuleId);
      if (!gate) return whole;
      changed = true;
      return `Promise.resolve(globalThis.${gate}?.()).then(()=>${whole})`;
    });
    return changed ? out : null;
  },
} satisfies Plugin;
