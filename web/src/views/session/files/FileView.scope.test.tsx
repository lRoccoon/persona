// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import type { MarkdownAnchor } from "../../../lib/comments";
import { ApiError } from "../../../lib/api";
import { fsLive } from "../../../lib/fs-live";
import { FILE_WRITE_FEATURE } from "../../../lib/file-ops";
import type { FileContent } from "../../../lib/files";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

type PendingRequest = {
  route: string;
  signal?: AbortSignal;
  resolve: (value: FileContent) => void;
  reject: (err: unknown) => void;
};

const pendingRequests: PendingRequest[] = [];
let apiHandler: ((route: string, options?: { signal?: AbortSignal }) => Promise<FileContent>) | null = null;

vi.mock("../../../lib/api", async (original) => ({
  ...(await original<typeof import("../../../lib/api")>()),
  api: (route: string, options?: { signal?: AbortSignal }) => {
    if (apiHandler) return apiHandler(route, options);
    return new Promise<FileContent>((resolve, reject) => {
      pendingRequests.push({ route, signal: options?.signal, resolve, reject });
    });
  },
}));
vi.mock("../../../ui/atoms", async (original) => ({
  ...(await original<typeof import("../../../ui/atoms")>()),
  toast: vi.fn(),
}));
vi.mock("../../../lib/store", async (original) => {
  const real = await original<typeof import("../../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T): T =>
      select({ ...real.getState(), features: [FILE_WRITE_FEATURE] }),
  };
});
vi.mock("./FileEdit", async (original) => ({
  ...(await original<typeof import("./FileEdit")>()),
  FileEdit: ({ file }: { file: FileContent }) => <div data-testid="file-edit-stub">{file.path}</div>,
}));

const { FileView } = await import("./FileView");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const mdFile = (path: string, text = "# Title\n\nline 2\nline 3\n"): FileContent => ({
  path,
  name: path.split("/").pop() || "README.md",
  size: text.length,
  mime: "text/markdown",
  text,
  next: 0,
  truncated: false,
  is_dir: false,
  revision: "r1",
});

const byLabel = (label: string) =>
  [...document.querySelectorAll("button")].find(
    (b) => b.getAttribute("aria-label") === label || b.textContent?.trim() === label,
  ) as HTMLButtonElement | undefined;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  pendingRequests.length = 0;
  apiHandler = null;
  localStorage.clear();
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  URL.createObjectURL = () => "blob:x";
  URL.revokeObjectURL = () => {};
  vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("FileView prop scoping without remount", () => {
  it("resynchronizes Preview/Source mode when line or markdown anchor changes while preserving manual toggles", async () => {
    apiHandler = async () => mdFile("/w/README.md");

    await act(async () => {
      root.render(<FileView mid="m1" path="/w/README.md" cwd="/w" onClose={() => {}} onOpenPath={() => {}} />);
    });
    await flush();
    expect(host.querySelector('[data-testid="file-markdown"]')).not.toBeNull();

    // Jumping to a source line on the already-open file must switch to Source mode.
    await act(async () => {
      root.render(<FileView mid="m1" path="/w/README.md" cwd="/w" line={3} onClose={() => {}} onOpenPath={() => {}} />);
    });
    await flush();
    expect(host.querySelector('[data-testid="file-markdown"]')).toBeNull();

    // User manually toggles back to Preview while line=3 stays the same; an equivalent re-render keeps Preview.
    const previewBtn = byLabel(t("session-files-fileview.mode_preview"));
    expect(previewBtn).toBeTruthy();
    await act(async () => previewBtn!.click());
    await flush();
    expect(host.querySelector('[data-testid="file-markdown"]')).not.toBeNull();

    await act(async () => {
      root.render(<FileView mid="m1" path="/w/README.md" cwd="/w" line={3} onClose={() => {}} onOpenPath={() => {}} />);
    });
    await flush();
    expect(host.querySelector('[data-testid="file-markdown"]')).not.toBeNull();

    // Switching manually to Source, then receiving a markdown anchor must switch back to Preview.
    const sourceBtn = byLabel(t("session-files-fileview.mode_source"));
    expect(sourceBtn).toBeTruthy();
    await act(async () => sourceBtn!.click());
    await flush();
    expect(host.querySelector('[data-testid="file-markdown"]')).toBeNull();

    const anchor: MarkdownAnchor = {
      v: 1,
      mid: "m1",
      path: "/w/README.md",
      revision: "r1",
      block: [0],
      offset: 0,
      exact: "Title",
      prefix: "",
      suffix: "",
    };
    await act(async () => {
      root.render(<FileView mid="m1" path="/w/README.md" cwd="/w" markdown={anchor} onClose={() => {}} onOpenPath={() => {}} />);
    });
    await flush();
    expect(host.querySelector('[data-testid="file-markdown"]')).not.toBeNull();
  });

  it("closes editing mode when path, cwd, or readOnly changes without remounting", async () => {
    apiHandler = async (route) => {
      const u = new URL(route, "https://hub.invalid");
      const p = u.searchParams.get("path") || "";
      const c = u.searchParams.get("cwd") || "";
      return mdFile(p.startsWith("/") ? p : `${c}/${p}`);
    };

    await act(async () => {
      root.render(<FileView mid="m1" path="notes.md" cwd="/w/a" onClose={() => {}} onOpenPath={() => {}} />);
    });
    await flush();

    const editBtn = byLabel(t("files-editor.edit"));
    expect(editBtn).toBeTruthy();
    await act(async () => editBtn!.click());
    await flush();
    expect(host.querySelector('[data-testid="file-edit-stub"]')?.textContent).toBe("/w/a/notes.md");

    // Changing cwd for the same relative path must exit editing instead of editing the new file.
    await act(async () => {
      root.render(<FileView mid="m1" path="notes.md" cwd="/w/b" onClose={() => {}} onOpenPath={() => {}} />);
    });
    await flush();
    expect(host.querySelector('[data-testid="file-edit-stub"]')).toBeNull();

    // Enter editing again, then switch path -> must exit editing.
    const editBtn2 = byLabel(t("files-editor.edit"));
    expect(editBtn2).toBeTruthy();
    await act(async () => editBtn2!.click());
    await flush();
    expect(host.querySelector('[data-testid="file-edit-stub"]')?.textContent).toBe("/w/b/notes.md");

    await act(async () => {
      root.render(<FileView mid="m1" path="other.md" cwd="/w/b" onClose={() => {}} onOpenPath={() => {}} />);
    });
    await flush();
    expect(host.querySelector('[data-testid="file-edit-stub"]')).toBeNull();
  });

  it("isolates in-flight download saving state when switching files without remounting", async () => {
    await act(async () => {
      root.render(<FileView mid="m1" path="/w/first.log" cwd="/w" onClose={() => {}} onOpenPath={() => {}} />);
    });
    expect(pendingRequests).toHaveLength(1);
    await act(async () => {
      pendingRequests[0].resolve({
        path: "/w/first.log",
        name: "first.log",
        size: 100,
        mime: "text/plain",
        text: "part1\n",
        next: 6,
        truncated: true,
        is_dir: false,
      });
    });
    await flush();

    // Start legacy Blob download (awaits doc.all() -> triggers offset=6 fetch).
    const dl1 = byLabel(t("session-files-fileview.download"));
    expect(dl1).toBeTruthy();
    await act(async () => dl1!.click());
    expect(pendingRequests).toHaveLength(2);
    expect(byLabel(t("session-files-fileview.downloading"))?.disabled).toBe(true);

    // Switch to a second file while first.log's continuation fetch is still pending.
    await act(async () => {
      root.render(<FileView mid="m1" path="/w/second.log" cwd="/w" onClose={() => {}} onOpenPath={() => {}} />);
    });
    expect(pendingRequests).toHaveLength(3);
    await act(async () => {
      pendingRequests[2].resolve({
        path: "/w/second.log",
        name: "second.log",
        size: 10,
        mime: "text/plain",
        text: "second\n",
        next: 0,
        truncated: false,
        is_dir: false,
      });
    });
    await flush();

    // second.log's download button must NOT be stuck disabled by first.log's obsolete download.
    const dl2 = byLabel(t("session-files-fileview.download"));
    expect(dl2).toBeTruthy();
    expect(dl2!.disabled).toBe(false);

    // Late rejection of first.log's continuation request must stay silent.
    await act(async () => {
      pendingRequests[1].reject(new DOMException("aborted", "AbortError"));
    });
    await flush();
    expect(byLabel(t("session-files-fileview.download"))?.disabled).toBe(false);
  });

  // ARK P2 on #26598: an in-flight download whose generation is invalidated by
  // a navigation target change must still release its own scope's saving state,
  // otherwise returning to that file leaves the download control disabled forever.
  it("releases the old scope's saving state when an obsolete download finishes after switching back", async () => {
    await act(async () => {
      root.render(<FileView mid="m1" path="/w/first.log" cwd="/w" onClose={() => {}} onOpenPath={() => {}} />);
    });
    expect(pendingRequests).toHaveLength(1);
    await act(async () => {
      pendingRequests[0].resolve({
        path: "/w/first.log",
        name: "first.log",
        size: 100,
        mime: "text/plain",
        text: "part1\n",
        next: 6,
        truncated: true,
        is_dir: false,
      });
    });
    await flush();

    const dl1 = byLabel(t("session-files-fileview.download"));
    expect(dl1).toBeTruthy();
    await act(async () => dl1!.click());
    expect(pendingRequests).toHaveLength(2);
    expect(byLabel(t("session-files-fileview.downloading"))?.disabled).toBe(true);

    // Navigate away to second.log, then back to first.log while the first
    // download's continuation page is still in flight.
    await act(async () => {
      root.render(<FileView mid="m1" path="/w/second.log" cwd="/w" onClose={() => {}} onOpenPath={() => {}} />);
    });
    expect(pendingRequests).toHaveLength(3);
    await act(async () => {
      pendingRequests[2].resolve({
        path: "/w/second.log",
        name: "second.log",
        size: 10,
        mime: "text/plain",
        text: "second\n",
        next: 0,
        truncated: false,
        is_dir: false,
      });
    });
    await flush();

    await act(async () => {
      root.render(<FileView mid="m1" path="/w/first.log" cwd="/w" onClose={() => {}} onOpenPath={() => {}} />);
    });
    expect(pendingRequests).toHaveLength(4);
    await act(async () => {
      pendingRequests[3].resolve({
        path: "/w/first.log",
        name: "first.log",
        size: 100,
        mime: "text/plain",
        text: "part1 again\n",
        next: 0,
        truncated: false,
        is_dir: false,
      });
    });
    await flush();

    // The obsolete first download's continuation finally completes after the
    // scope round-trip; its generation was invalidated by the scope changes.
    await act(async () => {
      pendingRequests[1].resolve({
        path: "/w/first.log",
        name: "first.log",
        size: 100,
        mime: "text/plain",
        text: "page2\n",
        next: 0,
        truncated: false,
        is_dir: false,
      });
    });
    await flush();

    const back = byLabel(t("session-files-fileview.download"));
    expect(back).toBeTruthy();
    expect(back!.disabled).toBe(false);
  });
});

function watchFile() {
  let change: () => void;
  const watch = vi.spyOn(fsLive, "watch").mockImplementation((opts, notify) => {
    change = () => notify({ dirs: opts.paths, git: false });
    return { stop: vi.fn(), update: vi.fn() };
  });
  return { watch, change: () => act(() => change()) };
}

it.each(["preview", "source", "text"])("refreshes %s in place without resetting the scroller", async (mode) => {
  const live = watchFile();
  const path = mode === "text" ? "note.txt" : "note.md";
  const file = { ...mdFile(`/w/${path}`, "old"), mime: "text/plain" };
  await act(async () => root.render(<FileView mid="m" path={path} cwd="/w" onClose={() => {}} onOpenPath={() => {}} />));
  await act(async () => pendingRequests[0].resolve(file));
  if (mode === "source") act(() => byLabel(t("session-files-fileview.mode_source"))!.click());
  const selector = `[data-testid="file-${mode === "preview" ? "markdown" : "code"}"]`;
  const el = host.querySelector(selector)!;
  el.scrollTop = 75;
  live.change();
  expect(el.textContent).toContain("old");
  expect(host.querySelector(selector)).toBe(el);
  await act(async () => pendingRequests[1].resolve({ ...file, revision: "r2", text: "new" }));
  expect(host.querySelector(selector)).toBe(el);
  expect(el.scrollTop).toBe(75);
  expect(el.textContent).toContain("new");
});

it("watches a resolved parent without cwd and fences an outstanding read when editing starts", async () => {
  const live = watchFile();
  const file = mdFile("/w/n.md");
  await act(async () => root.render(<FileView mid="m" path={file.path} onClose={() => {}} onOpenPath={() => {}} />));
  await act(async () => pendingRequests[0].resolve(file));
  expect(live.watch.mock.calls[0][0]).toMatchObject({ cwd: "/w", paths: ["/w"] });
  live.change();
  act(() => byLabel(t("files-editor.edit"))!.click());
  const editor = host.querySelector('[data-testid="file-edit-stub"]');
  expect(editor).not.toBeNull();
  expect(pendingRequests[1].signal?.aborted).toBe(true);
  live.change();
  await act(async () => pendingRequests[1].resolve({ ...file, revision: "r2", text: "external" }));
  expect(pendingRequests).toHaveLength(2);
  expect(host.querySelector('[data-testid="file-edit-stub"]')).toBe(editor);
});

it("restores the partial top line after deletion and recreation without a second browser scroll adjustment", async () => {
  const live = watchFile();
  const file = { ...mdFile("/w/n.txt", "line\n".repeat(400)), mime: "text/plain" };
  await act(async () => root.render(<FileView mid="m" path={file.path} onClose={() => {}} onOpenPath={() => {}} />));
  await act(async () => pendingRequests[0].resolve(file));
  const scroller = () => host.querySelector<HTMLElement>('[data-testid="file-code"]');
  const original = scroller()!;
  original.scrollTop = 2300;
  await act(async () => {
    original.dispatchEvent(new Event("scroll"));
    await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
  });
  live.change();
  await act(async () => pendingRequests[1].reject(new ApiError(404, "gone", { code: "not_found" })));
  expect(scroller()).toBeNull();
  live.change();
  await act(async () => pendingRequests[2].resolve({ ...file, revision: "r2" }));
  expect(scroller()?.scrollTop).toBe(2300);
  expect(scroller()?.style.overflowAnchor).toBe("none");
});
