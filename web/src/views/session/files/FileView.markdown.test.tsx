// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FileContent } from "../../../lib/files";
import { forgetMarkdown } from "../../../ui/markdown-cache";
import { compileMarkdownSync } from "../../../ui/markdown-compile";
import { resetMarkdownWorkerForTests } from "../../../ui/markdown-worker";
import type { MarkdownWorkerReply, MarkdownWorkerRequest } from "../../../ui/markdown-worker-protocol";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

const requested: string[] = [];
let markdownFile: FileContent;
let pendingSign: Promise<void> | undefined;
let referencedFile: FileContent | undefined;
const referencedFiles = new Map<string, FileContent | (() => FileContent | Promise<FileContent>)>();
vi.mock("../../../lib/api", async (original) => {
  const { mockUrlSignResponse } = await import("../../../test/url-sign-fixture");
  return {
    ...(await original<typeof import("../../../lib/api")>()),
    getToken: () => "tok",
    api: async (route: string, init?: { json?: unknown }) => {
      if (route === "/auth/url-sign") {
        await pendingSign;
        return mockUrlSignResponse(init);
      }
      requested.push(route);
      const path = new URL(route, "https://hub.invalid").searchParams.get("path");
      if (path === markdownFile.path) return markdownFile;
      if (path && referencedFiles.has(path)) {
        const entry = referencedFiles.get(path)!;
        return typeof entry === "function" ? entry() : entry;
      }
      if (path === referencedFile?.path) return referencedFile;
      throw new Error(`unexpected request: ${route}`);
    },
  };
});
vi.mock("../../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../../ui/atoms")>()), toast: vi.fn() }));

const { FileView } = await import("./FileView");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const file = (over: Partial<FileContent>): FileContent => ({
  path: "/w/diagram.png",
  name: "diagram.png",
  size: 9,
  mime: "image/png",
  truncated: false,
  is_dir: false,
  ...over,
});
const flush = async () => {
  for (let i = 0; i < 16; i++) await act(async () => { await Promise.resolve(); await new Promise((resolve) => setTimeout(resolve, 0)); });
};

let host: HTMLDivElement;
let root: Root;

class FakeWorker {
  static instances: FakeWorker[] = [];
  static handler: ((worker: FakeWorker, message: MarkdownWorkerRequest) => void) | null = null;
  onmessage: ((event: MessageEvent<MarkdownWorkerReply>) => void) | null = null;
  onerror: ((event: ErrorEvent) => void) | null = null;
  onmessageerror: (() => void) | null = null;
  posted: MarkdownWorkerRequest[] = [];
  terminated = false;
  constructor(readonly url: URL, readonly options?: WorkerOptions) {
    FakeWorker.instances.push(this);
  }
  postMessage(message: MarkdownWorkerRequest) {
    this.posted.push(message);
    FakeWorker.handler?.(this, message);
  }
  terminate() {
    this.terminated = true;
  }
  reply(reply: MarkdownWorkerReply) {
    if (!this.terminated) this.onmessage?.({ data: reply } as MessageEvent<MarkdownWorkerReply>);
  }
}

beforeEach(() => {
  requested.length = 0;
  referencedFile = undefined;
  referencedFiles.clear();
  FakeWorker.instances = [];
  FakeWorker.handler = null;
  resetMarkdownWorkerForTests();
  forgetMarkdown();
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetMarkdownWorkerForTests();
  forgetMarkdown();
  FakeWorker.instances = [];
  FakeWorker.handler = null;
  pendingSign = undefined;
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

async function renderMarkdown(text: string, { mid = "machine", path = "/w/guide/README.md", cwd = "/w" } = {}) {
  markdownFile = file({ path, name: "README.md", size: text.length, mime: "text/markdown", text, next: 0, revision: "doc-r1" });
  const onOpenPath = vi.fn();
  await act(async () => root.render(<FileView mid={mid} path={path} cwd={cwd} onClose={() => {}} onOpenPath={onOpenPath} />));
  await flush();
  return onOpenPath;
}

async function open(mid: string, reply: FileContent) {
  referencedFile = reply;
  await renderMarkdown(`![asset](${reply.name})`, { mid, path: "/w/README.md" });
  const img = host.querySelector<HTMLImageElement>('[data-testid="file-markdown"] img');
  expect(img).not.toBeNull();
  expect(img!.dataset.machine).toBe(reply.path);
  expect(requested.filter((route) => new URL(route, "https://hub.invalid").searchParams.get("path") === reply.path)).toHaveLength(1);
  return img!;
}

describe("FileView Markdown machine images", () => {
  it("uses a short-lived signed inline download URL for a streamed PNG descriptor", async () => {
    const img = await open("stream-machine", file({ stream: true, revision: "9-1" }));
    expect(img.getAttribute("src")).toBe("/api/v1/machines/stream-machine/file/download?path=%2Fw%2Fdiagram.png&cwd=&inline=1&sig=v1.test");
  });

  it("keeps a legacy base64 PNG as a data URL", async () => {
    const img = await open("legacy-machine", file({ data: "cG5nLWRhdGE=" }));
    expect(img.getAttribute("src")).toBe("data:image/png;base64,cG5nLWRhdGE=");
  });

  it("does not turn a referenced non-image into an image source", async () => {
    const img = await open("text-machine", file({ path: "/w/notes.txt", name: "notes.txt", size: 10, mime: "text/plain", data: "bm90ZXMgYm9keQ==" }));
    expect(img.getAttribute("src")).toBeNull();
  });

  it("renders a local UTF-8 SVG as a data URL when mime is image/svg+xml", async () => {
    const svg = `<svg xmlns="http://www.w3.org/2000/svg"><circle r="4"/></svg>`;
    const img = await open("svg-mime-machine", file({ path: "/w/diagram.svg", name: "diagram.svg", size: svg.length, mime: "image/svg+xml", text: svg }));
    expect(img.getAttribute("src")).toBe(`data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`);
  });

  it("keeps older-node UTF-8 SVGs working when mime is text/plain", async () => {
    const svg = `<svg xmlns="http://www.w3.org/2000/svg"><rect width="4" height="4"/></svg>`;
    const img = await open("svg-legacy-node-machine", file({ path: "/w/legacy.svg", name: "legacy.svg", size: svg.length, mime: "text/plain; charset=utf-8", text: svg }));
    expect(img.getAttribute("src")).toBe(`data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`);
  });

  it("uses a signed inline download URL for a truncated UTF-8 SVG", async () => {
    const prefix = `<svg xmlns="http://www.w3.org/2000/svg"><path d="M0 0`;
    const img = await open("svg-truncated-machine", file({ path: "/w/big.svg", name: "big.svg", size: 3 << 20, mime: "image/svg+xml", text: prefix, truncated: true }));
    expect(img.getAttribute("src")).toBe("/api/v1/machines/svg-truncated-machine/file/download?path=%2Fw%2Fbig.svg&cwd=&inline=1&sig=v1.test");
  });

  it("resolves local SVG and PNG images after cold-cache async Markdown worker compilation", async () => {
    vi.stubGlobal("Worker", FakeWorker);
    resetMarkdownWorkerForTests();
    forgetMarkdown();
    const svg = `<svg xmlns="http://www.w3.org/2000/svg"><circle r="2"/></svg>`;
    referencedFiles.set("/w/diagram.svg", file({ path: "/w/diagram.svg", name: "diagram.svg", size: svg.length, mime: "image/svg+xml", text: svg }));
    referencedFiles.set("/w/shot.png", file({ path: "/w/shot.png", name: "shot.png", size: 9, mime: "image/png", stream: true, revision: "1-1" }));

    await renderMarkdown("![svg](./diagram.svg)\n\n![png](./shot.png)", { mid: "worker-machine", path: "/w/README.md" });
    expect(FakeWorker.instances).toHaveLength(1);
    const worker = FakeWorker.instances[0];
    const compile = worker.posted.find((m): m is Extract<MarkdownWorkerRequest, { kind: "compile" }> => m.kind === "compile");
    expect(compile).toBeDefined();
    expect(host.querySelectorAll('[data-testid="file-markdown"] img')).toHaveLength(0);

    await act(async () => {
      worker.reply({ kind: "compile-result", id: compile!.id, result: compileMarkdownSync(compile!.request) });
    });
    await flush();

    const imgs = [...host.querySelectorAll<HTMLImageElement>('[data-testid="file-markdown"] img')];
    expect(imgs).toHaveLength(2);
    expect(imgs[0].dataset.machine).toBe("/w/diagram.svg");
    expect(imgs[0].getAttribute("src")).toBe(`data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`);
    expect(imgs[1].dataset.machine).toBe("/w/shot.png");
    expect(imgs[1].getAttribute("src")).toBe("/api/v1/machines/worker-machine/file/download?path=%2Fw%2Fshot.png&cwd=&inline=1&sig=v1.test");
    for (const img of imgs) {
      expect(img.getAttribute("src")).not.toMatch(/^\.\//);
    }
  });

  it("evicts transient fetch failures so a later mount retries", async () => {
    const svg = `<svg xmlns="http://www.w3.org/2000/svg"><circle r="3"/></svg>`;
    let calls = 0;
    referencedFiles.set("/w/retry.svg", () => {
      calls += 1;
      if (calls === 1) return Promise.reject(new Error("transient network error"));
      return file({ path: "/w/retry.svg", name: "retry.svg", size: svg.length, mime: "image/svg+xml", text: svg });
    });

    await renderMarkdown("![retry](./retry.svg)", { mid: "retry-machine", path: "/w/README.md" });
    const first = host.querySelector<HTMLImageElement>('[data-testid="file-markdown"] img');
    expect(first).not.toBeNull();
    expect(first!.getAttribute("src")).toBeNull();
    expect(calls).toBe(1);

    await act(async () => root.unmount());
    root = createRoot(host);
    await renderMarkdown("![retry](./retry.svg)", { mid: "retry-machine", path: "/w/README.md" });
    const second = host.querySelector<HTMLImageElement>('[data-testid="file-markdown"] img');
    expect(second).not.toBeNull();
    expect(second!.getAttribute("src")).toBe(`data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`);
    expect(calls).toBe(2);
  });

  it("does not intercept external https images", async () => {
    await renderMarkdown("![remote](https://example.com/pic.png)", { mid: "external-img-machine", path: "/w/README.md" });
    expect(requested.some((route) => route.includes("pic.png"))).toBe(false);
    for (const img of host.querySelectorAll<HTMLImageElement>('[data-testid="file-markdown"] img')) {
      expect(img.dataset.machine).toBeUndefined();
    }
  });
});

function markdownLink() {
  const link = host.querySelector<HTMLAnchorElement>('[data-testid="file-markdown"] a');
  expect(link).not.toBeNull();
  return link!;
}

describe("FileView Markdown links", () => {
  it.each([
    ["../x.md", "/w/x.md"],
    ["x.md", "/w/guide/x.md"],
    ["docs/x.md", "/w/guide/docs/x.md"],
    ["./x.md", "/w/guide/x.md"],
  ])("opens %s relative to the displayed file", async (ref, path) => {
    const onOpenPath = await renderMarkdown(`[Open](${ref})`);
    const link = markdownLink();
    await act(async () => link.click());
    expect(onOpenPath).toHaveBeenCalledExactlyOnceWith(path);
    expect(link.hasAttribute("href")).toBe(false);
  });

  it("opens a local POSIX file URI from a Markdown preview", async () => {
    const onOpenPath = await renderMarkdown("[Open](file:///tmp/Project%20notes.md)");
    await act(async () => markdownLink().click());
    expect(onOpenPath).toHaveBeenCalledExactlyOnceWith("/tmp/Project notes.md");
  });

  it("opens a Windows relative link written with a backslash", async () => {
    const onOpenPath = await renderMarkdown(String.raw`[Open](..\x.md)`, { path: String.raw`C:\work\guide\README.md`, cwd: String.raw`C:\work` });
    await act(async () => markdownLink().click());
    expect(onOpenPath).toHaveBeenCalledExactlyOnceWith(String.raw`C:\work\x.md`);
  });

  it("keeps the source line when following a Windows file URI inside a preview", async () => {
    const onOpenPath = await renderMarkdown("[Open](file:///C:/workspace/src/example.cs:28:5)");
    await act(async () => markdownLink().click());
    expect(onOpenPath).toHaveBeenCalledExactlyOnceWith(String.raw`C:\workspace\src\example.cs`, 28);
  });

  it("exposes a focusable link that opens with Enter", async () => {
    const onOpenPath = await renderMarkdown("[Open](../x.md)");
    const link = markdownLink();
    expect(link.getAttribute("role")).toBe("link");
    expect(link.tabIndex).toBe(0);
    link.focus();
    expect(document.activeElement).toBe(link);
    await act(async () => {
      document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    expect(onOpenPath).toHaveBeenCalledExactlyOnceWith("/w/x.md");
  });

  it("opens modified primary clicks in the viewer and ignores middle clicks", async () => {
    const onOpenPath = await renderMarkdown("[Open](./x.md)");
    const link = markdownLink();
    await act(async () => {
      link.dispatchEvent(new MouseEvent("auxclick", { button: 1, bubbles: true, cancelable: true }));
    });
    expect(onOpenPath).not.toHaveBeenCalled();
    expect(link.hasAttribute("href")).toBe(false);
    for (const modifier of [{ metaKey: true }, { ctrlKey: true }]) {
      await act(async () => {
        link.dispatchEvent(new MouseEvent("click", { ...modifier, bubbles: true, cancelable: true }));
      });
    }
    expect(onOpenPath.mock.calls).toEqual([["/w/guide/x.md"], ["/w/guide/x.md"]]);
  });

  it("keeps a fragment link in the current preview", async () => {
    const onOpenPath = await renderMarkdown("[Jump](#heading)\n\n## Heading");
    const link = markdownLink();
    const event = new MouseEvent("click", { bubbles: true, cancelable: true });
    await act(async () => { link.dispatchEvent(event); });
    expect(link.getAttribute("href")).toBe("#heading");
    expect(event.defaultPrevented).toBe(true);
    expect(onOpenPath).not.toHaveBeenCalled();
  });

  it("leaves an external HTTPS link to the browser", async () => {
    const onOpenPath = await renderMarkdown("[Open](https://example.com/x.md)");
    const link = markdownLink();
    const event = new MouseEvent("click", { bubbles: true, cancelable: true });
    await act(async () => { link.dispatchEvent(event); });
    expect(link.getAttribute("href")).toBe("https://example.com/x.md");
    expect(link.target).toBe("_blank");
    expect(event.defaultPrevented).toBe(false);
    expect(onOpenPath).not.toHaveBeenCalled();
  });
});

it.each([["image/png", "img"], ["application/pdf", "iframe"]])("versions the signed %s preview URL on change", async (mime, selector) => {
  const { fsLive } = await import("../../../lib/fs-live");
  let change: () => void;
  vi.spyOn(fsLive, "watch").mockImplementation((opts, notify) => {
    change = () => notify({ dirs: opts.paths, git: false });
    return { stop: vi.fn(), update: vi.fn() };
  });
  markdownFile = file({ mime, stream: true, revision: "one" });
  await act(async () => root.render(<FileView mid={`preview-${selector}`} path={markdownFile.path} onClose={() => {}} onOpenPath={() => {}} />));
  await flush();
  const src = () => host.querySelector(selector)?.getAttribute("src");
  expect(src()).toContain("revision=one&sig=");
  const original = host.querySelector(selector);
  let release!: () => void;
  pendingSign = new Promise<void>((resolve) => { release = resolve; });
  markdownFile = { ...markdownFile, revision: "two" };
  act(() => change());
  await flush();
  expect(host.querySelector(selector)).toBe(original);
  expect(src()).toContain("revision=one&sig=");
  await act(async () => release());
  await flush();
  expect(host.querySelector(selector)).toBe(original);
  expect(src()).toContain("revision=two&sig=");
});
