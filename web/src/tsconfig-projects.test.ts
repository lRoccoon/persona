import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import ts from "typescript";
import { describe, expect, it } from "vitest";

// The web type check is five projects, not one program (#24682; docs/web/web.md "Type-check and build memory"): the
// split must not check a file less than the one program did. These are the files each project starts from, as `tsc -b`
// finds them (include / exclude); what they import follows. Nothing here type-checks.
const web = fileURLToPath(new URL("..", import.meta.url));
const parse = (name: string) => {
  const file = path.join(web, name);
  const read = ts.readConfigFile(file, ts.sys.readFile);
  if (read.error) throw new Error(ts.flattenDiagnosticMessageText(read.error.messageText, "\n"));
  return ts.parseJsonConfigFileContent(read.config, ts.sys, web, undefined, file);
};
const rel = (f: string) => path.relative(web, f).split(path.sep).join("/");
const isTest = (f: string) => /\.test\.tsx?$/.test(f);
const walk = (dir: string): string[] =>
  fs.readdirSync(path.join(web, dir), { withFileTypes: true }).flatMap((e) => {
    const p = `${dir}/${e.name}`;
    return e.isDirectory() ? walk(p) : /\.tsx?$/.test(e.name) ? [p] : [];
  });
const all = [...walk("src"), ...walk("public-share")];
const handwritten = all.filter((f) => f.endsWith(".d.ts"));
const ours = all.filter((f) => !f.endsWith(".d.ts"));
const solution = parse("tsconfig.json");
const refs = (solution.projectReferences ?? []).map((r) => path.basename(r.path));
const groups = refs.filter((r) => r.startsWith("tsconfig.tests-"));
const source = parse("tsconfig.src.json");
const sourceFiles = new Set(source.fileNames.map(rel));
const groupFiles = new Map(groups.map((g) => [g, new Set(parse(g).fileNames.map(rel))]));

describe("the type check's projects", () => {
  it("are the source project and every test group, and nothing else", () => {
    expect(solution.fileNames).toEqual([]);
    expect(refs[0]).toBe("tsconfig.src.json");
    const onDisk = fs.readdirSync(web).filter((f) => /^tsconfig\.tests-.+\.json$/.test(f)).sort();
    expect([...groups].sort()).toEqual(onDisk);
    expect(groups.length).toBeGreaterThan(1);
  });

  it("check every test in exactly one group, and never in the source project", () => {
    const tests = ours.filter(isTest);
    expect(tests.length).toBeGreaterThan(1000);
    const where = tests.map((t) => [t, groups.filter((g) => groupFiles.get(g)!.has(t))] as const);
    expect(where.filter(([, gs]) => gs.length !== 1).map(([t, gs]) => `${t}: ${gs.join(", ") || "no group"}`)).toEqual([]);
    expect(tests.filter((t) => sourceFiles.has(t))).toEqual([]);
  });

  it("check every other file in src/ and public-share/ in the source project, with the Vite configs", () => {
    expect(ours.filter((f) => !isTest(f) && !sourceFiles.has(f))).toEqual([]);
    expect(sourceFiles).toContain("vite.config.ts");
    expect(sourceFiles).toContain("vite.public.config.ts");
  });

  it("let each group read the source's declarations and the handwritten declaration files", () => {
    expect(source.options.composite).toBe(true);
    expect(source.options.emitDeclarationOnly).toBe(true);
    expect(handwritten.length).toBeGreaterThan(0);
    for (const g of groups) {
      const p = parse(g);
      expect((p.projectReferences ?? []).map((r) => path.basename(r.path)), g).toEqual(["tsconfig.src.json"]);
      expect(handwritten.filter((d) => !groupFiles.get(g)!.has(d)), g).toEqual([]);
    }
  });
});
