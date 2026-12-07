/// <reference types="vitest/config" />
import { fileURLToPath } from "node:url";
import { defineConfig, minify, normalizePath, type Logger, type Plugin } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import { brotliCopies, earlyCatalogBytes, EARLY_CATALOG_BUDGET, firstScreenBytes, firstScreenOverBudget, firstScreenRoom, fontStartupScript, gzipBytes, IDLE_TIER_BUDGET, idleImports, localeDirs, preloadAfterBase, preloadScript, standalonePages, startupGaps, startupSurplus } from "./src/startup-preload";
import { codeSplitting } from "./src/chunk-groups";
import { textScale } from "./src/lib/text-scale";
import { classicWorkerProblem } from "./src/sw-entry-check";
import { clientKeys, earlyEntries, i18nCatalogs, i18nTestCatalogs, moduleIds, namespaceModule, startupEntries } from "./i18n-catalogs";
import { earlyEntryIds, holdLazyImports } from "./hold-lazy-imports";
import { pageTokensPlugin } from "./page-tokens";
import { thirdPartyLicenses } from "./third-party-licenses";
import { compatBootstrap } from "./compat-bootstrap";
import { testCompileCacheEnv, testWorkerLimit } from "./test-scheduling";
import { CORE_ONLY, coreOnly } from "./core-only";
import { configDefaults } from "vitest/config";
import { browserExtensionAsset } from "./scripts/browser-extension-zip";

// `npm run dev` talks to a hub through Vite's proxy: PERSONA_HUB_URL (eval "$(python3 ../scripts/persona_config.py env)").
const environment = (globalThis as { process?: { env: Record<string, string | undefined> } }).process?.env ?? {};
const hub = environment.PERSONA_HUB_URL || "http://127.0.0.1:18660";

// The hub admin UI (docs/operations/admin.md) is its own page, admin/index.html. Its code goes under admin/assets/, which the hub
// serves only to sources inside admin.access; the client's bundle never references it.
// The admin UI's strings (src/i18n/locales/<lang>/admin.ts and its admin-*.json) are admin code too.
const adminStrings = /\/src\/i18n\/locales\/[^/]+\/(?:admin-[\w-]+\.json|_meta\.json\?catalog=admin)$/;
const adminOnly = (ids: string[]) =>
  ids.length > 0 && ids.every((id) => id.includes("/src/admin/") || id.endsWith("/admin/index.html") || (adminStrings.test(id) || id.startsWith("\0i18n-catalog:admin:")));

const markdownParser = /\/node_modules\/(?:react-markdown|unified|remark-[^/]+|micromark[^/]*|mdast-[^/]+|hast-[^/]+)\/|\/src\/(?:ui\/(?:Markdown|stream\/Chunk)|views\/extensions\/ViewMarkdown)\.tsx$/;

// Dev only: /admin and its client-side routes get admin/index.html (Vite's own fallback is the root index.html).
const adminFallback: Plugin = {
  name: "admin-fallback",
  apply: "serve",
  configureServer(server) {
    server.middlewares.use((req, _res, next) => {
      const r = req as unknown as { url?: string };
      const [path, query] = (r.url ?? "").split(/\?(.*)/s);
      if ((path === "/admin" || path.startsWith("/admin/")) && !path.split("/").pop()!.includes(".")) {
        r.url = "/admin/index.html" + (query ? `?${query}` : "");
      }
      next();
    });
  },
};

// Dev only: the component showcase's pictures (showcase.html, #829). The hub serves an extension's own picture (a ref) at
// /api/v1/extensions/<id>/-/image/<token>; the showcase's fake hub writes "dev-showcase.<ref>" as the token (a real one
// never starts so), and this serves the file of that name from src/showcase/images (anything else goes on to the hub).
const showcaseImages: Plugin = {
  name: "showcase-images",
  apply: "serve",
  configureServer(server) {
    const dir = fileURLToPath(new URL("./src/showcase/images/", import.meta.url));
    server.middlewares.use(async (req, res, next) => {
      const m = /^\/api\/v1\/extensions\/showcase\/-\/image\/dev-showcase\.([A-Za-z0-9_.-]+)(?:\?|$)/.exec(req.url ?? "");
      if (!m || m[1].includes("..")) return next();
      const { readFile } = await import("node:fs/promises");
      try {
        const body = await readFile(dir + m[1] + ".png");
        res.setHeader("Content-Type", "image/png");
        res.setHeader("X-Content-Type-Options", "nosniff");
        res.end(body);
      } catch {
        res.statusCode = 404;
        res.end();
      }
    });
  },
};

// Build only: main.tsx loads the language catalog, then React, then App, each a dynamic import that starts only when
// the one before is in, so a cold first load waits for them one after another. This lets the client page's <head>
// start fetching all of them at once (modulepreload fetches and parses, it does not run them: App still runs after
// the catalog is set). The catalog is the preferred language's, picked like i18n/index.ts preferredLanguage (the
// script is src/startup-preload.ts, tested against it); a module's page of its own (core/module-host.ts
// `standalonePages`, the live screen's /screen/<machine>) never loads App, so it gets the catalog and its standalone.tsx.
//
// The preloaded catalog is client-startup (web/i18n-catalogs.ts). Check key literals in the startup chunks and in
// the static closure of the lazy entries allowed to run with client-early.
//
// The preload files, main and its static imports, the early entry chunks, and the later catalog tiers get brotli
// copies (name.br, src/startup-preload.ts brotliCopies), which the hub sends as stored to a browser that takes br
// (docs/web/web.md "Precompressed assets"). The build then fails if any language's first screen sends more than
// FIRST_SCREEN_BUDGET, counted with the hashes of the files it names and the minified names its files import from
// each other as fixed strings (src/startup-preload.ts firstScreenBytes). Under it, the build prints each language's
// count and the room left (firstScreenRoom), a warning when that is under FIRST_SCREEN_LOW_ROOM.
//
// After start the page also fetches, once the browser is idle, the chunks of each lazyPage(…, { idle: true }) and
// what they import beyond those files (src/lib/lazy-page.ts): the build fails if they send more than IDLE_TIER_BUDGET.
function startupPreload(idle: Set<string>): Plugin {
  let enforceBudgets = true;
  let building = false;
  const appHTML = normalizePath(fileURLToPath(new URL("./index.html", import.meta.url)));
  // The inline scripts are classic scripts, so their top-level names stay as written (Oxc mangles only within them).
  const compact = async (script: string) => {
    const out = await minify("startup-inline.js", script, { compress: { target: "es2022" } });
    if (out.errors.length) throw new Error(`startup-preload: minifying an inline script: ${out.errors.map((e) => e.message).join("; ")}`);
    return out.code.trim();
  };
  let startup: string[] | undefined; // the first screen's files, set by transformIndexHtml for the client page
  let screens: [string, string[]][] = []; // each language's first screen of the App (not the live screen)
  let earlyFiles: string[] = []; // the main conversation's early entry chunks and their static dependencies, set by transformIndexHtml
  let earlyCatalogs: [string, string][] = [];
  let idleFiles: string[] = []; // their files beyond the first screen's, set by transformIndexHtml
  let logger: Logger | undefined;
  return {
    name: "startup-preload",
    configResolved(config) {
      building = config.command === "build";
      enforceBudgets = config.mode !== "development-update";
      logger = config.logger;
    },
    async transform(code, id) {
      if (!building || !id.includes("/src/") || !code.includes("lazyPage(")) return;
      let specs: string[];
      try {
        specs = idleImports(code);
      } catch (e) {
        this.error(`startup-preload: ${(e as Error).message}`); // Rollup names the file
      }
      for (const spec of specs) {
        const target = await this.resolve(spec, id);
        if (!target) this.error(`startup-preload: ${id} loads ${spec} at idle, which does not resolve`);
        idle.add(target.id);
      }
    },
    buildEnd(error) {
      if (!building || error) return;
      for (const id of earlyEntryIds) {
        if (!this.getModuleInfo(id)?.dynamicImporters.length) {
          this.error(`startup-preload: ${id} is no longer a lazy entry; remove it from src/i18n/early-entries.json`);
        }
      }
    },
    async writeBundle({ dir }, bundle) {
      if (!startup) this.error("startup-preload: index.html was not transformed, so the first screen's files are unknown");
      await brotliCopies(dir!, [...new Set([...startup, ...earlyFiles])]);
      // The Web development updater gates on compilation. Release builds retain
      // their performance budgets; all modes still validate modules and resources.
      if (!enforceBudgets) return;
      const bytes = await firstScreenBytes(dir!, screens, Object.keys(bundle));
      const overBudget = firstScreenOverBudget(bytes);
      if (overBudget) this.error(overBudget);
      const room = firstScreenRoom(bytes);
      if (room.low) logger?.warn(room.line);
      else logger?.info(room.line);
      const earlyBytes = await earlyCatalogBytes(dir!, earlyCatalogs);
      const sizes = earlyBytes.map(([lang, size]) => `${lang} ${size.toLocaleString("en-US")} B`).join(", ");
      const earlyLine = `startup-preload: client-early ${sizes}; EARLY_CATALOG_BUDGET ${EARLY_CATALOG_BUDGET.toLocaleString("en-US")} B per language`;
      if (earlyBytes.some(([, size]) => size > EARLY_CATALOG_BUDGET)) this.error(`${earlyLine} exceeded`);
      logger?.info(earlyLine);
      const idleBytes = await gzipBytes(dir!, idleFiles);
      if (idleBytes > IDLE_TIER_BUDGET) {
        this.error(`startup-preload: the pages loaded at idle send ${idleBytes} B, over their budget of ${IDLE_TIER_BUDGET} B (src/startup-preload.ts IDLE_TIER_BUDGET): load one on intent (lazyPage routes) instead`);
      }
      logger?.info(`startup-preload: idle tier ${idleBytes.toLocaleString("en-US")} B; ${(IDLE_TIER_BUDGET - idleBytes).toLocaleString("en-US")} B left under IDLE_TIER_BUDGET`);
    },
    transformIndexHtml: {
      order: "post",
      async handler(html, ctx) {
        const fontTag = (script: string) => ({ tag: "script", children: script, injectTo: "body" as const });
        if (!ctx.bundle) return normalizePath(ctx.filename) === appHTML ? [fontTag(fontStartupScript("src/ui/font-startup.ts"))] : html;
        if (ctx.chunk?.name !== "main") return html; // not admin/index.html
        const chunks = Object.values(ctx.bundle).filter((c) => c.type === "chunk");
        // react-dom/client shares a chunk with other modules (no facade): look a module up by the chunk holding it.
        const byModule = (path: string) => chunks.find((c) => c.moduleIds.some((id) => id.endsWith(path)));
        const find = (path: string) => {
          const chunk = byModule(path);
          if (!chunk) throw new Error(`startup-preload: no chunk holds ${path}`);
          return chunk;
        };
        // Each group: the chunks of its roots and everything they import statically, the JS and the CSS, minus the
        // files the page already loads (main and its static imports have their tags; a page group skips the shared one).
        const group = (roots: (typeof chunks)[number][], loaded: Set<string>) => {
          const files: string[] = [];
          const visit = (chunk: (typeof chunks)[number]) => {
            if (loaded.has(chunk.fileName)) return;
            loaded.add(chunk.fileName);
            files.push(chunk.fileName, ...(chunk.viteMetadata?.importedCss ?? []));
            for (const name of chunk.imports) visit(chunks.find((c) => c.fileName === name)!);
          };
          roots.forEach(visit);
          return files;
        };
        const langs = localeDirs(fileURLToPath(new URL("./src/i18n/locales", import.meta.url)));
        const meta = (lang: string) => fileURLToPath(new URL(`./src/i18n/locales/${lang}/_meta.json`, import.meta.url));
        const catalogs = (kind: string) => Object.fromEntries(Object.keys(langs).map((lang) => [lang, find(`i18n-catalog:${kind}:${meta(lang)}.js`).fileName]));
        const main = new Set([ctx.chunk.fileName, ...ctx.chunk.imports]);
        // main, what it imports statically and their CSS: the page's own tags (Vite preloads the whole static closure)
        const entry = group([ctx.chunk], new Set());
        const shared = group(["/react-dom/client.js", "/src/lib/pwa.ts"].map(find), main);
        const page = (roots: string[]) => group(roots.map(find), new Set([...main, ...shared]));
        const files = {
          shared,
          app: page(["/src/ui/extension-theme-provider.tsx", "/src/App.tsx"]),
          // the modules with such pages, which main.tsx reads first, then the page's own code; the core-only lane builds
          // no module, so it has none of their pages
          standalone: Object.fromEntries((CORE_ONLY ? [] : standalonePages()).map(({ base, module }) => [base, { module, files: page(["/src/modules/standalone.ts", `/src/modules/${module}/standalone.tsx`]) }])),
          catalogs: catalogs("client-startup"),
          matches: Object.fromEntries(Object.entries(langs).flatMap(([lang, ms]) => ms.map((m) => [m.toLowerCase(), lang]))),
        };
        const script = preloadScript(files, { earlyAssistant: true });
        // What runs with only the startup catalog: the groups and main.tsx's other imports (not preloaded).
        const own = Object.values(files.standalone).flatMap((p) => p.files);
        const first = new Set([...entry, ...shared, ...files.app, ...own, ...group(["/src/lib/back-close.ts", "/src/lib/error-reports-start.ts"].map(find), new Set())]);
        const fonts = find("/src/ui/font-startup.ts");
        if (first.has(fonts.fileName)) this.error("startup-preload: web fonts must load after the first screen");
        // a module's own strings load with its code (core/module-host.ts loadModule), before a page of its own draws
        const modules = moduleIds(meta("en"));
        const keys = clientKeys(meta("en")).filter((key) => !namespaceModule(key.slice(0, key.indexOf(".")), modules));
        const startupKeys = startupEntries(meta("en"));
        const firstCode = chunks.filter((c) => first.has(c.fileName)).map((c) => c.code);
        const gaps = startupGaps(firstCode, keys, startupKeys);
        // the other way (#23435): entries whose words the first screen carries though none of its code can read them
        const surplus = startupSurplus(firstCode, keys, startupKeys);
        if (surplus.length) {
          logger?.warn(`startup-preload: src/i18n/startup-namespaces.json lists ${surplus.length} entries the first screen's code cannot read (their words could load after startup): ${surplus.join(", ")}`);
        }
        if (gaps.length) {
          throw new Error(`startup-preload: the first screen's code names ${gaps.join(", ")}, which the page reads before the rest of the catalog is in: add them to src/i18n/startup-namespaces.json (a key there takes every key that begins with it, a namespace all of it; list a namespace whole only when the first screen reads most of it)`);
        }
        const early = new Set(group([...earlyEntryIds].map(find), new Set(first)));
        earlyFiles = [...early];
        const earlyGaps = startupGaps(chunks.filter((c) => early.has(c.fileName)).map((c) => c.code), keys, [...startupKeys, ...earlyEntries(meta("en"))]);
        if (earlyGaps.length) {
          throw new Error(`startup-preload: the main conversation's early entries read ${earlyGaps.join(", ")} before the rest of the catalog is in: add them to src/i18n/early-namespaces.json (a key there takes every key that begins with it, a namespace all of it)`);
        }
        const earlyCatalogFiles = catalogs("client-early");
        earlyCatalogs = Object.entries(earlyCatalogFiles);
        startup = [...new Set([...entry, ...shared, ...files.app, ...own, ...Object.values(files.catalogs), ...Object.values(earlyCatalogFiles), ...Object.values(catalogs("client-rest"))])];
        if (!idle.size) throw new Error("startup-preload: no lazyPage(…, { idle: true }) was found, so the idle tier's budget would check nothing");
        idleFiles = group([...idle].map(find), new Set([...first, ...startup]));
        const idleSet = new Set(idleFiles);
        for (const chunk of chunks) {
          const tier = first.has(chunk.fileName) ? "first screen" : idleSet.has(chunk.fileName) ? "idle tier" : undefined;
          const parser = tier && chunk.moduleIds.find((id) => markdownParser.test(id));
          if (parser) this.error(`startup-preload: Markdown parser ${parser} is in the ${tier} (${chunk.fileName}); load it on demand`);
        }
        screens = Object.entries(files.catalogs).map(([lang, catalog]) => [lang, [...new Set([...entry, ...shared, ...files.app, catalog])]]);
        // Keep the shell small as the deferred startup adds an inline loader. Compile the adjacent before-paint
        // scripts too, since the HTML entry's classic scripts do not go through the normal JS minifier.
        for (const [tag, source] of html.matchAll(/<script>([\s\S]*?)<\/script>/g)) {
          html = html.replace(tag, `<script>${await compact(source)}</script>`);
        }
        return {
          html: preloadAfterBase(html, await compact(script)),
          tags: [fontTag(await compact(fontStartupScript(fonts.fileName)))],
        };
      },
    },
  };
}

// Build only: when this build was made, in .build.json beside index.html (SOURCE_DATE_EPOCH when set, for a
// reproducible build). The hub reads it to tell whether its data dir's copy is older than the one built into personad,
// which then serves instead (server/internal/hub/web.go `webFrom`; docs/web/web.md "Running it"). A dot file: never served.
const buildStamp: Plugin = {
  name: "build-stamp",
  apply: "build",
  generateBundle() {
    const epoch = Number(process.env.SOURCE_DATE_EPOCH);
    const at = Number.isFinite(epoch) && epoch > 0 ? new Date(epoch * 1000) : new Date();
    this.emitFile({ type: "asset", fileName: ".build.json", source: JSON.stringify({ built_at: at.toISOString() }) + "\n" });
  },
};

// Build only: sw.js must not import anything (src/sw-entry-check.ts); the build fails, saying why and how to fix it.
const classicWorker: Plugin = {
  name: "classic-worker",
  apply: "build",
  generateBundle(_, bundle) {
    const sw = bundle["sw.js"];
    const problem = sw?.type === "chunk" ? classicWorkerProblem(sw.code, [...sw.imports, ...sw.dynamicImports]) : undefined;
    if (problem) this.error(problem);
  },
};

// KaTeX's CSS (src/ui/stream/math.ts) lists each font as woff2, woff and ttf. Every browser the build targets (es2022)
// takes woff2, so the other two are only bytes in every personad: drop them from @font-face, and Rollup no longer
// emits those 40 files. The build fails if a KaTeX update writes its fonts some other way.
const katexFonts: Plugin = {
  name: "katex-fonts",
  enforce: "pre",
  transform(code, id) {
    if (!/\/katex\/dist\/katex(?:\.min)?\.css$/.test(id.split("?")[0])) return;
    const css = code.replace(/,\s*url\([^)]*\)\s*format\(["'](?:woff|truetype)["']\)/g, "");
    if (/\.(?:woff|ttf)\b/.test(css) || !css.includes(".woff2")) this.error(`katex-fonts: ${id} still lists woff or ttf fonts, or no woff2`);
    return { code: css, map: null };
  },
};

// A module id as the bundler writes it: fileURLToPath gives backslashes on Windows, module ids forward slashes (#25293).
const src = (path: string) => normalizePath(fileURLToPath(new URL(`./src/${path}`, import.meta.url)));
/** The files of the "modules-standalone" chunk (codeSplitting below); none in the core-only lane, which builds no module. */
const STANDALONE_CHUNK: ReadonlySet<string> = new Set(CORE_ONLY ? [] : [
  src("modules/standalone.ts"), src("core/module-switch.ts"), src("core/module-flags.ts"),
  ...[...new Set(standalonePages().map((p) => p.module))].map((id) => src(`modules/${id}/module.ts`)),
]);
/** The pages lazyPage loads at idle: startup-preload finds them while it transforms, before Rolldown cuts the chunks. */
const IDLE_PAGES = new Set<string>();

export default defineConfig({
  // Under Vitest the catalogs reach the tests' module runner as files it reads (web/i18n-catalogs.ts, the file form).
  plugins: [coreOnly(), testWorkerLimit(), katexFonts, environment.VITEST ? i18nTestCatalogs : i18nCatalogs, pageTokensPlugin, react(), tailwindcss(), adminFallback, showcaseImages, startupPreload(IDLE_PAGES), holdLazyImports, classicWorker, buildStamp, thirdPartyLicenses, browserExtensionAsset(),
    compatBootstrap(fileURLToPath(new URL("./public/compatibility-bootstrap.js", import.meta.url)))],
  // Text size (src/lib/text-scale.ts): font sizes become calc(size * var(--text-scale, 1)), after Tailwind wrote them.
  css: { postcss: { plugins: [textScale()] } },
  server: {
    host: "127.0.0.1",
    // web/ is a sub-package of the Go monorepo (its own package-lock makes Vite's workspace-root
    // search stop at web/), but production code and tests import JSON schemas from the repository-root
    // schema/ directory via ?raw (e.g. src/lib/extension-ui-stream.ts). Vite 7.3's transform-time
    // fs access check denies those ids under the default allow root; allow the repository root, which
    // also covers web/. The default fs.deny list (.env, .git, ...) still applies.
    fs: { allow: [fileURLToPath(new URL("..", import.meta.url))] },
    proxy: { "/api": { target: hub, changeOrigin: true, ws: true } },
  },
  // The bundle's files are relative to the page's <base>, which the hub points at the sub-path a reverse proxy serves
  // it under (docs/web/web.md "Subpath"); at the root that is "/", as before.
  base: "./",
  // The terminal loads xterm only when opened: pre-bundle it, or the first open in dev re-optimizes and reloads the page.
  // QuickJS too (the html card worker, #4215): found on the first card instead, it reloads the page mid-session.
  optimizeDeps: { include: ["quickjs-emscripten-core", "@jitl/quickjs-wasmfile-release-sync/ffi", "@jitl/quickjs-wasmfile-release-sync/emscripten-module", "@xterm/xterm", "@xterm/addon-fit", "@xterm/addon-clipboard", "@xterm/addon-web-links", "@xterm/addon-search", "@xterm/addon-webgl"] },
  // Tests run in zh-Hans, the source language, so their expectations read like the interface (src/i18n/test-setup.ts).
  // Node 25+ has its own localStorage, undefined without --localstorage-file, and it hides jsdom's: turn it off.
  // A node_modules that isn't what package-lock.json pins stops the run before any test (scripts/installed-deps.mjs, #4776).
  // The core-only lane (web/core-only.ts, #13932) leaves the modules' own tests out: their code is not in that build.
  // Each test file's worker reuses the code V8 compiled for jsdom, React and Vitest in earlier ones (src/test-compile-cache.ts).
  test: {
    globalSetup: ["scripts/installed-deps.mjs"],
    setupFiles: ["src/i18n/test-setup.ts", "src/test-compile-cache.ts"],
    env: testCompileCacheEnv(),
    execArgv: ["--no-experimental-webstorage"],
    // A late console line (a React act warning from a lazy chunk that settles as the file ends) is forwarded to the
    // runner over the worker's RPC; if the worker is already closing, Vitest fails the whole run with
    // EnvironmentTeardownError even though every test passed. Writing straight to the worker's stdio has no RPC to race.
    disableConsoleIntercept: true,
    exclude: [...configDefaults.exclude, "e2e/ui/**", ...(CORE_ONLY ? ["src/modules/**"] : [])],
  },
  build: {
    target: "es2022",
    sourcemap: false,
    chunkSizeWarningLimit: 900,
    rolldownOptions: {
      // The service worker (src/sw.ts) is its own entry at a fixed /sw.js: its scope is the folder it's served from.
      input: { main: "index.html", admin: "admin/index.html", sw: "src/sw.ts", fonts: "src/ui/font-startup.ts" },
      output: {
        entryFileNames: (chunk) => (chunk.name === "sw" ? "sw.js" : chunk.name === "admin" ? "admin/assets/[name]-[hash].js" : "assets/[name]-[hash].js"),
        chunkFileNames: (chunk) => {
          const tier = /^\0i18n-catalog:(client-early|client-rest):/.exec(chunk.facadeModuleId ?? "")?.[1];
          if (tier) return `assets/${tier}-[hash].js`;
          return adminOnly(chunk.moduleIds) ? "admin/assets/[name]-[hash].js" : "assets/[name]-[hash].js";
        },
        // src/chunk-groups.ts: what App loads at start in one chunk, one per page loaded at idle, and what main.tsx
        // reads before App of the modules with a page of their own (src/modules/standalone.ts, the descriptors it
        // lists, this browser's switch, the flag names) in one: App shares all of it, and main.tsx's top-level await
        // keeps shared code out of main's own chunk, so it would be four chunks under 1 KB, which the first screen
        // counts uncompressed (src/startup-preload.ts firstScreenBytes).
        codeSplitting: codeSplitting({
          entries: [src("main.tsx"), src("admin/main.tsx"), src("sw.ts"), src("ui/font-startup.ts")],
          app: [src("ui/extension-theme-provider.tsx"), src("App.tsx")],
          idle: IDLE_PAGES,
          standalone: STANDALONE_CHUNK,
        }),
        assetFileNames: (asset) => ((asset.names ?? []).some((n) => n.startsWith("admin")) ? "admin/assets/[name]-[hash][extname]" : "assets/[name]-[hash][extname]"),
      },
    },
  },
});
