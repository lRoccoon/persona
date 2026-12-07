// node scripts/typecheck.mjs [tsc options...]: the web type check (npm run typecheck, and the first step of the builds),
// one process per project of tsconfig.json (#24682; docs/web/web.md "Type-check and build memory"). The source project
// is built first (`tsc -b`, which writes the declarations the test groups read), then each test group is checked on its
// own (`tsc -p`, so an error in the source is reported once, not once per group). A separate process per project gives
// its memory back before the next starts: one `tsc -b` over all five keeps much of the source project's heap while it
// checks the groups (on 2026-12-07, 4,577 MB against 2,618 MB for the source project alone, Node 26 on macOS). Every
// step runs with heap.mjs's cap and every group is checked even after one fails; the exit status is the first failure's.
import { spawnSync } from "node:child_process";
import { createRequire } from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { nodeOptions } from "./heap.mjs";

const web = fileURLToPath(new URL("..", import.meta.url));
const require = createRequire(import.meta.url);

// plan returns the tsc arguments of each step: the source project built, then each test group checked.
export function plan(extra = []) {
  const ts = require("typescript");
  const read = ts.readConfigFile(path.join(web, "tsconfig.json"), ts.sys.readFile);
  if (read.error) throw new Error(ts.flattenDiagnosticMessageText(read.error.messageText, "\n"));
  const refs = (read.config.references ?? []).map((r) => r.path.replace(/^\.\//, ""));
  const [source, ...groups] = refs;
  if (source !== "tsconfig.src.json" || groups.length === 0) {
    throw new Error(`tsconfig.json must list tsconfig.src.json first, then the test groups (it lists ${refs.join(", ") || "nothing"})`);
  }
  return [["-b", source, ...extra], ...groups.map((g) => ["-p", g, ...extra])];
}

function main(argv) {
  const tsc = require.resolve("typescript/bin/tsc");
  const env = { ...process.env, NODE_OPTIONS: nodeOptions(process.env.NODE_OPTIONS ?? "") };
  let status = 0;
  for (const args of plan(argv)) {
    const r = spawnSync(process.execPath, [tsc, ...args], { stdio: "inherit", env, cwd: web });
    const code = r.error ? 127 : r.signal ? 128 : (r.status ?? 1);
    if (r.error) console.error(`typecheck.mjs: tsc ${args.join(" ")}: ${r.error.message}`);
    if (code !== 0 && status === 0) status = code;
  }
  return status;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) process.exit(main(process.argv.slice(2)));
