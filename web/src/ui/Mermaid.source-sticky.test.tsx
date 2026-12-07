// @vitest-environment jsdom
// #25169: a long Mermaid SOURCE view keeps its tools (back to diagram, Copy) in reach: the hover strip rides a
// zero-height sticky anchor that uses the shared .code-sticky-head contract, so it pins to the outer scroller while
// the source block is in view. The diagram view keeps its absolute hover overlay unchanged.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

vi.mock("../lib/mermaid", () => ({
  cachedMermaid: vi.fn(() => null),
  renderMermaid: vi.fn(() => new Promise<string>(() => {})),
  mermaidProblem: vi.fn(() => ({ summary: "", detail: "" })),
}));

import { t } from "../i18n";
import * as mermaidLib from "../lib/mermaid";
import { MermaidBlock } from "./Mermaid";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.clearAllMocks();
});

describe("Mermaid source sticky tools (#25169)", () => {
  it("wraps the source hover strip in the sticky anchor and keeps a finger-sized Copy button", () => {
    act(() => root.render(<MermaidBlock code={"graph TD; A-->B\n" + "%% long source\n".repeat(60)} />));
    const anchor = host.querySelector<HTMLElement>("[data-mermaid-source-head]");
    expect(anchor).toBeTruthy();
    expect(anchor!.className).toContain("code-sticky-head");
    expect(anchor!.className).toContain("h-0");
    const copy = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("ui-mermaid.copy_code")}"]`)!;
    expect(copy).toBeTruthy();
    expect(copy.className).toContain("touch-hit");
    // the source <pre> is still the block's body with the raw code
    expect(host.querySelector("[data-mermaid] pre code")?.textContent).toContain("long source");
    // the sticky anchor is the strip's positioning box; the chips keep their corner placement
    const strip = anchor!.firstElementChild as HTMLElement;
    expect(strip.className).toContain("absolute");
    expect(strip.className).toContain("top-1.5");
    expect(strip.className).toContain("right-1.5");
  });

  it("leaves the drawn diagram's absolute hover strip as the overlay it was", () => {
    vi.mocked(mermaidLib.cachedMermaid).mockReturnValue('<svg data-drawn=""></svg>');
    act(() => root.render(<MermaidBlock code="graph TD; A-->B" />));
    expect(host.querySelector("[data-mermaid-source-head]")).toBeNull();
    const strip = [...host.querySelectorAll<HTMLElement>("div")].find((d) => d.className.includes("absolute top-1.5 right-1.5"));
    expect(strip).toBeTruthy();
    // the diagram itself is still drawn
    expect(host.querySelector("[data-mermaid-diagram] svg")).toBeTruthy();
  });
});
