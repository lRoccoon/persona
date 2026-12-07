import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { HEAP_MB, nodeOptions } from "./heap.mjs";

const launcher = fileURLToPath(new URL("./heap.mjs", import.meta.url));
const probe = ["-e", "console.log(require('v8').getHeapStatistics().heap_size_limit / 1048576)"];

function heapLimitMB(nodeOptionsValue) {
  const env = { ...process.env };
  if (nodeOptionsValue === undefined) delete env.NODE_OPTIONS;
  else env.NODE_OPTIONS = nodeOptionsValue;
  const r = spawnSync(process.execPath, [launcher, process.execPath, ...probe], { env, encoding: "utf8" });
  assert.equal(r.status, 0, r.stderr);
  return Number(r.stdout.trim());
}

test("the cap is added to NODE_OPTIONS, keeping the options already there", () => {
  assert.equal(nodeOptions(""), `--max-old-space-size=${HEAP_MB}`);
  assert.equal(nodeOptions("  --enable-source-maps "), `--enable-source-maps --max-old-space-size=${HEAP_MB}`);
});

test("a cap already in NODE_OPTIONS wins", () => {
  for (const value of ["--max-old-space-size=2048", "--enable-source-maps --max-old-space-size 12288"]) {
    assert.equal(nodeOptions(value), value);
  }
  assert.equal(nodeOptions("--max-old-space-size-x=1"), `--max-old-space-size-x=1 --max-old-space-size=${HEAP_MB}`);
});

test("the command runs with the cap and its exit status passes through", () => {
  // V8 reports the old-space cap plus the young generation, so compare from below.
  assert.ok(heapLimitMB(undefined) >= HEAP_MB, "the default cap reaches the child");
  const own = heapLimitMB("--max-old-space-size=3072");
  assert.ok(own >= 3072 && own < HEAP_MB, `NODE_OPTIONS's own cap wins (${own} MB)`);
  const r = spawnSync(process.execPath, [launcher, process.execPath, "-e", "process.exit(3)"], { encoding: "utf8" });
  assert.equal(r.status, 3);
  assert.equal(spawnSync(process.execPath, [launcher], { encoding: "utf8" }).status, 2);
});

test("typecheck and every tsc and vite step of the builds go through the launcher", () => {
  const scripts = JSON.parse(readFileSync(new URL("../package.json", import.meta.url), "utf8")).scripts;
  // typecheck.mjs runs each project of the type check with the launcher's cap (typecheck.node-test.mjs)
  assert.equal(scripts.typecheck, "node scripts/typecheck.mjs");
  for (const name of ["build", "build:development"]) {
    const steps = scripts[name].split("&&").map((s) => s.trim());
    for (const step of steps.filter((s) => /^(tsc|vite)\b/.test(s) || s.includes("heap.mjs"))) {
      assert.match(step, /^node scripts\/heap\.mjs (tsc|vite) /, `${name}: ${step}`);
    }
    assert.equal(steps[0], "node scripts/typecheck.mjs", `${name} type-checks first`);
    assert.doesNotMatch(scripts[name], /NODE_OPTIONS|max-old-space-size/, `${name} sets no cap of its own`);
  }
});
