import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { plan } from "./typecheck.mjs";

test("the source project is built first, then every test group is checked in a process of its own", () => {
  const steps = plan();
  assert.deepEqual(steps[0], ["-b", "tsconfig.src.json"]);
  const groups = steps.slice(1);
  assert.ok(groups.length > 1);
  for (const step of groups) assert.match(step.join(" "), /^-p tsconfig\.tests-[a-z]+\.json$/);
  const refs = JSON.parse(readFileSync(new URL("../tsconfig.json", import.meta.url), "utf8").replace(/^\s*\/\/.*$/gm, "")).references;
  assert.deepEqual(steps.map((s) => s[1]), refs.map((r) => r.path.replace(/^\.\//, "")));
});

test("options given to the check reach every step", () => {
  for (const step of plan(["--extendedDiagnostics"])) assert.equal(step.at(-1), "--extendedDiagnostics");
});
