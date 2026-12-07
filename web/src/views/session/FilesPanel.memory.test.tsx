// @vitest-environment jsdom
// What the Files panel keeps in this browser (#25359, lib/panel-memory.ts): the tree shown or hidden beside a file, Preview
// or Source per file, where a file was scrolled, and a folder or file it came back with that is gone since.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.mock("../../lib/use-fs-live", () => ({ useFsLive: () => {} }));
import { setToken } from "../../lib/api";
import { getState } from "../../lib/store";
import { t } from "../../i18n";
import { FilesPanel } from "./FilesPanel";
import { keepSpot, keptSource, STORE } from "../../lib/panel-memory";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
HTMLElement.prototype.scrollTo ??= () => {};
HTMLElement.prototype.scrollIntoView ??= () => {};

let narrowViewport = false;
window.matchMedia = ((media: string) => ({
  get matches() {
    return narrowViewport && media.includes("max-width");
  },
  media,
  addEventListener() {},
  removeEventListener() {},
})) as unknown as typeof window.matchMedia;

const LISTINGS: Record<string, unknown[]> = {
  "/work/app": [
    { name: "src", dir: true, size: 0 },
    { name: "README.md", dir: false, size: 12 },
    { name: "Preview.png", dir: false, size: 12 },
    { name: "Second.webp", dir: false, size: 12 },
  ],
  "/work/app/src": [
    { name: "views", dir: true, size: 0 },
    { name: "index.ts", dir: false, size: 24 },
  ],
  "/work/app/src/views": [
    { name: "Alpha.tsx", dir: false, size: 42 },
    { name: "Beta.tsx", dir: false, size: 38 },
  ],
};

const FILES: Record<string, { name: string; text: string; mime?: string }> = {
  "/work/app/src/views/Alpha.tsx": { name: "Alpha.tsx", text: "export const a = 1;\nexport const target = 2;\nexport const b = 3;\n" },
  "/work/app/src/views/Beta.tsx": { name: "Beta.tsx", text: "export const beta = true;\n" },
  "/work/app/src/index.ts": { name: "index.ts", text: "export * from './views/Alpha';\n" },
  "/work/app/README.md": { name: "README.md", text: "# App\n", mime: "text/markdown" },
  "/work/app/NOTES.md": { name: "NOTES.md", text: "# Notes\n", mime: "text/markdown" },
  "/work/app/long.ts": { name: "long.ts", text: Array.from({ length: 400 }, (_, i) => `export const line${i + 1} = ${i + 1};`).join("\n"), mime: "text/plain" },
  "/work/app/Preview.png": { name: "Preview.png", text: "", mime: "image/png" },
  "/work/app/Second.webp": { name: "Second.webp", text: "", mime: "image/webp" },
};

let host: HTMLDivElement;
let root: Root;
const original = { features: getState().features, machines: getState().machines };

const flush = async () => {
  for (let i = 0; i < 16; i++) await act(async () => { await Promise.resolve(); });
};

const button = (label: string) =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label || b.getAttribute("aria-label") === label);

beforeEach(() => {
  localStorage.clear();
  setToken("synthetic-A");
  narrowViewport = false;
  Object.assign(getState(), { features: ["file_edit", "file_write"], machines: [{ id: "m1", name: "Work computer", online: true, home: "/work", os: "linux" }] });
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
    const u = new URL(String(input), "http://local.invalid");
    if (u.pathname.endsWith("/git/status")) return Response.json({ is_repo: false, files: [], commits: [] });
    if (u.pathname.endsWith("/fs")) {
      const path = u.searchParams.get("path")!;
      if (!LISTINGS[path]) return Response.json({ error: "not found", code: "not_found" }, { status: 404 });
      return Response.json({ path, entries: LISTINGS[path], truncated: false });
    }
    if (u.pathname.endsWith("/file")) {
      const path = u.searchParams.get("path")!;
      const f = FILES[path];
      if (!f) return Response.json({ error: "not found", code: "not_found" }, { status: 404 });
      const body = f.mime?.startsWith("image/") ? { stream: true } : { text: f.text };
      return Response.json({ path, name: f.name, size: f.text.length, mime: f.mime ?? "text/plain", ...body, next: 0, revision: "r1", truncated: false, is_dir: false });
    }
    return Response.json({});
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  Object.assign(getState(), original);
  setToken("");
  vi.unstubAllGlobals();
});


const render = async (props: Partial<React.ComponentProps<typeof FilesPanel>> = {}) => {
  await act(async () => root.render(<FilesPanel mid="m1" sid="s1" cwd="/work/app" onClose={() => {}} {...props} />));
  await flush();
};
const again = async (props: Partial<React.ComponentProps<typeof FilesPanel>> = {}) => {
  act(() => root.unmount());
  root = createRoot(host);
  await render(props);
};
const radio = (label: string) => [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) => b.textContent === label);

describe("what the Files panel keeps (#25359)", () => {
  it("keeps the tree hidden beside a file on a wide panel", async () => {
    await render({ file: "/work/app/src/index.ts" });
    expect(host.querySelector('[data-testid="file-workbench-tree"]')).toBeTruthy();
    await act(async () => button(t("files-tree.hideTree"))!.click());
    await flush();
    expect(host.querySelector('[data-testid="file-workbench-tree"]')).toBeNull();

    await again({ file: "/work/app/src/index.ts" });
    expect(host.querySelector('[data-testid="file-workbench-tree"]')).toBeNull();
    await act(async () => button(t("files-tree.showTree"))!.click());
    await flush();
    await again({ file: "/work/app/src/index.ts" });
    expect(host.querySelector('[data-testid="file-workbench-tree"]')).toBeTruthy();
  });

  it("keeps Source for the file it was chosen for, not for every file", async () => {
    await render({ file: "/work/app/README.md" });
    expect(radio(t("session-files-fileview.mode_preview"))?.getAttribute("aria-checked")).toBe("true");
    await act(async () => radio(t("session-files-fileview.mode_source"))!.click());
    await flush();
    expect(keptSource("m1", "/work/app/README.md")).toBe(true);

    await again({ file: "/work/app/README.md" });
    expect(radio(t("session-files-fileview.mode_source"))?.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector('[data-testid="file-code"]')).toBeTruthy();

    await again({ file: "/work/app/NOTES.md" });
    expect(radio(t("session-files-fileview.mode_preview"))?.getAttribute("aria-checked")).toBe("true");
  });

  it("opens a file where it was scrolled, unless asked for a line", async () => {
    keepSpot("m1", "/work/app/long.ts", "rendered", { line: 300 });
    await render({ file: "/work/app/long.ts" });
    const code = host.querySelector<HTMLElement>('[data-testid="file-code"]')!;
    expect(code.scrollTop).toBe(8 + 299 * 20);

    await again({ file: "/work/app/long.ts", line: 5 });
    expect(host.querySelector<HTMLElement>('[data-testid="file-code"]')!.scrollTop).not.toBe(8 + 299 * 20);
  });

  it("brought back with a file gone since, shows its folder instead of a page saying so", async () => {
    await render({ kept: true, file: "/work/app/Gone.md" });
    expect(host.textContent).not.toContain(t("session-files-fileview.open_failed"));
    expect(host.querySelector('[data-testid="file-workbench"]')).toBeNull();
    expect(host.textContent).toContain("README.md");
  });

  it("opened at a file gone (a link, not brought back), still says so", async () => {
    await render({ file: "/work/app/Gone.md" });
    expect(host.textContent).toContain(t("session-files-fileview.open_failed"));
  });

  it("brought back at a folder gone since, shows the session's folder", async () => {
    await render({ kept: true, path: "/work/app/old" });
    expect(host.textContent).not.toContain(t("files-tree.openFailed"));
    expect(host.textContent).toContain("README.md");
  });

  it("forgets nothing of the old per-session folder keys it has not read", async () => {
    localStorage.setItem("persona.files.expanded.m1.other", JSON.stringify(["/work/app/src"]));
    await render({ path: "/work/app" });
    expect(localStorage.getItem("persona.files.expanded.m1.other")).toBe(JSON.stringify(["/work/app/src"]));
    expect(localStorage.getItem(STORE) ?? "").not.toContain("m1/other");
  });
});
