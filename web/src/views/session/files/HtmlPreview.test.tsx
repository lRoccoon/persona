// @vitest-environment jsdom
// An HTML preview's reads of the files beside the page: one the machine never answers gives up after READ_TIMEOUT_MS
// and counts as missing, so the page still shows; closing the file or pressing reload aborts the reads still pending.
import { act } from "react";
import { Blob as NodeBlob } from "node:buffer";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import { READ_TIMEOUT_MS } from "../../../lib/api";
import { HtmlPreview } from "./HtmlPreview";
import { INLINE_LIMITS } from "../../../lib/html-inline";

// The Publish button's availability probe (GET /artifacts/config) goes through the same global fetch these tests stub,
// so it would take the single Response a test hands out before the sibling read does. Publishing is off here.
vi.mock("../../../lib/artifacts-availability", async (original) => ({
  ...(await original<typeof import("../../../lib/artifacts-availability")>()),
  useArtifactsEnabled: () => false,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const PAGE = '<html><head><link rel="stylesheet" href="style.css"></head><body>hi</body></html>';
const flush = async () => {
  for (let i = 0; i < 10; i++) await act(async () => { await Promise.resolve(); });
};
const frame = () => document.querySelector("iframe");

let host: HTMLDivElement;
let root: Root;
let signals: AbortSignal[];

/** A fetch that never answers until its signal aborts. */
const stalled = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
  const signal = init?.signal ?? undefined;
  if (signal) signals.push(signal);
  return new Promise<Response>((_resolve, reject) => {
    signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")), { once: true });
  });
});

function render(props: Partial<{ html: string; path: string }> = {}) {
  act(() => root.render(<HtmlPreview html={props.html ?? PAGE} title="page" mid="m1" path={props.path ?? "/w/index.html"} />));
}

beforeEach(() => {
  vi.stubGlobal("Blob", NodeBlob);
  signals = [];
  stalled.mockClear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("HtmlPreview sibling files", () => {
  it.each([true, false])("stops an oversized sibling read (declared length %s)", async declared => {
    const cancel = vi.fn();
    let pulls = 0;
    const body = new ReadableStream<Uint8Array>({
      pull(controller) {
        if (++pulls === 1) controller.enqueue(Uint8Array.of(1, 2, 3));
        else controller.close();
      }, cancel,
    }, { highWaterMark: 0 });
    const response = new Response(body, { headers: declared ? { "Content-Length": "3" } : {} });
    vi.stubGlobal("fetch", vi.fn(async () => response));
    const original = INLINE_LIMITS.fileBytes;
    try {
      INLINE_LIMITS.fileBytes = 2;
      render();
      await flush();
      expect(cancel).toHaveBeenCalledTimes(1);
      expect(pulls).toBe(declared ? 0 : 1);
      expect(body.locked).toBe(false);
      expect(host.textContent).toContain(t("session-files-htmlpreview.missing", { count: 1 }));
    } finally { INLINE_LIMITS.fileBytes = original; }
  });

  it("shows the page with the file missing once a stalled read times out", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("fetch", stalled);
    render({ html: PAGE.replace("</head>", '<link rel="stylesheet" href="next.css"></head>') });
    await flush();
    expect(stalled).toHaveBeenCalledTimes(1);
    expect(frame()).toBeNull();
    expect(host.textContent).toContain(t("session-files-htmlpreview.loading_local", { count: 2 }));

    await act(async () => { vi.advanceTimersByTime(READ_TIMEOUT_MS - 1); });
    await flush();
    expect(frame(), "still waiting just before the time").toBeNull();

    await act(async () => { vi.advanceTimersByTime(1); });
    await flush();
    expect(signals[0].aborted).toBe(true);
    expect(frame(), "the second stylesheet gets its own timeout").toBeNull();
    expect(signals[1].aborted).toBe(false);
    await act(async () => { vi.advanceTimersByTime(READ_TIMEOUT_MS); });
    await flush();
    expect(frame(), "page shown after both timeouts").not.toBeNull();
    expect(host.textContent).toContain(t("session-files-htmlpreview.missing", { count: 2 }));
    expect(stalled).toHaveBeenCalledTimes(2);
  });

  it("aborts the pending read when the preview closes", async () => {
    vi.stubGlobal("fetch", stalled);
    render();
    await flush();
    expect(signals).toHaveLength(1);
    expect(signals[0].aborted).toBe(false);
    act(() => root.unmount());
    expect(signals[0].aborted).toBe(true);
    root = createRoot(host);
  });

  it("starts no new read after the preview closes", async () => {
    // style.css answers with two imports, read one after the other: a.css stalls until the close aborts it, and
    // the inliner then moves on to b.css, which must not be fetched on an already-closed preview
    const css = '@import "a.css"; @import "b.css";';
    const sheetThenStall = vi.fn((input: RequestInfo | URL, init?: RequestInit) =>
      String(input).includes(encodeURIComponent("/w/style.css"))
        ? Promise.resolve(new Response(css))
        : stalled(input, init),
    );
    vi.stubGlobal("fetch", sheetThenStall);
    render();
    await flush();
    expect(sheetThenStall).toHaveBeenCalledTimes(2);
    expect(String(sheetThenStall.mock.calls[1]?.[0])).toContain(encodeURIComponent("/w/a.css"));
    act(() => root.unmount());
    await flush();
    expect(signals[0].aborted).toBe(true);
    expect(sheetThenStall, "no read of b.css after the close").toHaveBeenCalledTimes(2);
    root = createRoot(host);
  });

  it("aborts the pending read on reload and reads again", async () => {
    vi.stubGlobal("fetch", stalled);
    render();
    await flush();
    const reload = host.querySelector(`button[aria-label="${t("session-files-htmlpreview.reload")}"]`) as HTMLButtonElement;
    expect(reload, "reload button").toBeTruthy();
    await act(async () => reload.click());
    await flush();
    expect(signals).toHaveLength(2);
    expect(signals[0].aborted).toBe(true);
    expect(signals[1].aborted).toBe(false);
  });

  it("still inlines a sibling the machine answers", async () => {
    const css = "body { color: red }";
    const ok = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) => new Response(css));
    vi.stubGlobal("fetch", ok);
    render();
    await flush();
    expect(ok).toHaveBeenCalledTimes(1);
    expect(String(ok.mock.calls[0]?.[0])).toContain(encodeURIComponent("/w/style.css"));
    const f = frame();
    expect(f).not.toBeNull();
    expect(f!.getAttribute("srcdoc")).toContain("color: red");
    expect(host.textContent).toContain(t("session-files-htmlpreview.loaded", { count: 1 }));
    expect(host.textContent).not.toContain(t("session-files-htmlpreview.missing", { count: 1 }));
  });

  it("inlines a <style> @import sibling when the page has no src or href attributes", async () => {
    const css = "body { background: rgb(1, 2, 3) }";
    const ok = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) => new Response(css));
    vi.stubGlobal("fetch", ok);
    render({ html: '<html><head><style>@import "theme.css";</style></head><body>hi</body></html>' });
    await flush();
    expect(ok).toHaveBeenCalledTimes(1);
    expect(String(ok.mock.calls[0]?.[0])).toContain(encodeURIComponent("/w/theme.css"));
    expect(frame()?.getAttribute("srcdoc")).toContain("background: rgb(1, 2, 3)");
  });
});
