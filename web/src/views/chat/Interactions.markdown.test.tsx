// @vitest-environment jsdom
// Script asks opt into the chat's Markdown renderer with format: "markdown" (#10857). Missing and unknown formats
// keep their literal card containers, and rendering a question never changes its original answer key.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
const calls = vi.hoisted(() => [] as { path: string; body: Record<string, unknown> }[]);
vi.mock("../../lib/ops", () => ({
  apiOp: vi.fn(async (path: string, init: { json: Record<string, unknown> }) => {
    calls.push({ path, body: init.json });
    return {};
  }),
}));
import { InteractionCard } from "./Interactions";
import { t } from "../../i18n";
import { getState } from "../../lib/store";
import type { Interaction, Session } from "../../lib/types";
import { loadPages } from "../../lib/lazy-page";

await loadPages();

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const source = [
  "**Deploy** the release?",
  "",
  "- Run tests",
  "- Check logs",
  "",
  "| Step | State |",
  "| --- | --- |",
  "| Build | Ready |",
].join("\n");

// The wire field predates its Interaction declaration: parse real JSON rather than widening the production model here.
const permission = (format?: string) => JSON.parse(JSON.stringify({
  id: "p_markdown", machine_id: "m", session_id: "s", kind: "permission", tool_name: "personad_ask",
  agent: "script", summary: source, ...(format === undefined ? {} : { format }),
})) as Interaction;
const question = (format?: string, patch: Partial<NonNullable<Interaction["questions"]>[number]> = {}) => JSON.parse(JSON.stringify({
  id: "q_markdown", machine_id: "m", session_id: "s", kind: "question", tool_name: "personad_ask",
  agent: "script", questions: [{ question: source, multi_select: false, options: [{ label: "A" }, { label: "B" }], ...patch }],
  ...(format === undefined ? {} : { format }),
})) as Interaction;

const plainFormats = [
  { name: "missing", value: undefined },
  { name: "unknown", value: "html" },
];

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); });
};
const show = (ix: Interaction) => act(() => root.render(<InteractionCard ix={ix} />));
const card = () => host.querySelector<HTMLElement>("[data-card]")!;
const preview = () => card().querySelector<HTMLElement>("[data-question-body]")!;

function expectChatMarkdown() {
  const rendered = card().querySelector<HTMLElement>(".prose-j");
  expect(rendered).not.toBeNull();
  expect(rendered!.querySelector("strong")?.textContent).toBe("Deploy");
  expect([...rendered!.querySelectorAll("ul > li")].map((li) => li.textContent)).toEqual(["Run tests", "Check logs"]);
  expect([...rendered!.querySelectorAll("table th")].map((th) => th.textContent)).toEqual(["Step", "State"]);
  expect([...rendered!.querySelectorAll("table td")].map((td) => td.textContent)).toEqual(["Build", "Ready"]);
}

function expectNoMarkdown() {
  expect(card().querySelector(".prose-j")).toBeNull();
  expect(card().querySelector("strong, ul, ol, table")).toBeNull();
}

beforeEach(() => {
  calls.length = 0;
  Object.assign(getState(), { sessions: { m: [{ machine_id: "m", session_id: "s" } as Session] }, interactions: [], answered: {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

describe("script permission summaries", () => {
  it("uses the chat Markdown renderer when format is markdown", () => {
    show(permission("markdown"));
    expectChatMarkdown();
  });

  it.each(plainFormats)("keeps the literal summary when format is $name", ({ value }) => {
    show(permission(value));
    // its literal words folded in the card rather than in a box of its own, empty lines left out while folded (#24195)
    const literal = host.querySelector<HTMLElement>("[data-card] [data-approval-context], [data-card] [data-approval-lead]");
    expect(literal?.textContent).toBe(source.replace(/\n\n+/g, "\n"));
    expect(literal?.className).toContain("whitespace-pre-wrap");
    expectNoMarkdown();
    // every character of it in Details (a sheet here, with no side panel on the page)
    act(() => host.querySelector<HTMLButtonElement>("[data-card] [data-card-text] > button[aria-expanded]")!.click());
    expect(document.querySelector("[data-card-whole-text]")?.textContent).toBe(source);
  });
});

describe("script question cards", () => {
  it("uses the chat Markdown renderer and preserves the raw answer key when format is markdown", async () => {
    show(question("markdown", { body: "Read the supporting note first." }));
    expectChatMarkdown();
    const prose = card().querySelector(".prose-j")!;
    expect(prose.parentElement?.classList.contains("font-normal")).toBe(true);
    expect(prose.parentElement?.classList.contains("whitespace-normal")).toBe(true);
    expect(prose.parentElement?.parentElement?.classList.contains("font-semibold")).toBe(true);
    const option = [...host.querySelectorAll<HTMLButtonElement>("button[aria-pressed]")].find((button) => button.textContent?.includes("A"))!;
    act(() => option.click());
    await flush();
    expect(calls).toEqual([{ path: "/interactions/q_markdown/resolve", body: { answers: { [source]: "A" } } }]);
  });

  it.each(plainFormats)("keeps the literal question title when format is $name", ({ value }) => {
    show(question(value));
    const literalTitle = [...card().querySelectorAll<HTMLElement>("div")].find((el) => el.children.length === 0 && el.textContent === source);
    expect(literalTitle).toBeDefined();
    expect(literalTitle!.classList.contains("whitespace-pre-wrap")).toBe(true);
    expect(literalTitle!.classList.contains("break-words")).toBe(true);
    expectNoMarkdown();
    expect(preview()).toBeNull();
  });
});

describe("question body previews", () => {
  it.each(plainFormats)("shows literal lines above evidence and options when the body format is $name", ({ value }) => {
    const body = "First line\n\n**Second line**\n<code>Literal text</code>";
    show({ ...question(undefined, { question: "Review this?", body, body_format: value }), context_view: { fallback: "Supporting evidence" } });
    const slot = preview();
    const text = slot.querySelector(".whitespace-pre-wrap.break-words");
    expect(slot.classList.contains("font-normal")).toBe(true);
    expect(text?.textContent).toBe(body);
    expect(slot.querySelector("strong, code")).toBeNull();
    expect(slot.compareDocumentPosition(card().querySelector("[data-context-view]")!)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    expect(slot.compareDocumentPosition(card().querySelector("button[aria-pressed]")!)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    expect(slot.querySelector("button")).toBeNull();
  });

  it("renders the Markdown display subset without loading media, HTML, views or diagrams", () => {
    const body = [
      "## Draft",
      "Use **bold**, *emphasis*, ~~old text~~ and `inline code`.",
      "- First choice\n- [x] Reviewed",
      "> Quoted text",
      "[Reference](https://example.com/reference) and [Unsafe](javascript:void%280%29)",
      "![Remote image](https://example.com/image.png)",
      "<div data-raw-preview>Raw block</div>",
      "Inline <button>raw element</button>.",
      "```persona-view\n{\"title\":\"Display as code\"}\n```",
      "```mermaid\nflowchart LR\n  A --> B\n```",
    ].join("\n\n");
    show(question(undefined, { question: "Review this?", body, body_format: " markdown " }));
    const slot = preview();
    expect(slot.querySelector("h2")?.textContent).toBe("Draft");
    expect(slot.querySelector("strong")?.textContent).toBe("bold");
    expect(slot.querySelector("em")?.textContent).toBe("emphasis");
    expect(slot.querySelector("del")?.textContent).toBe("old text");
    expect(slot.querySelector("ul > li")?.textContent).toBe("First choice");
    expect(slot.querySelector("p > code")?.textContent).toBe("inline code");
    expect(slot.querySelector("blockquote")?.textContent?.trim()).toBe("Quoted text");
    expect([...slot.querySelectorAll("a[href]")].map((link) => link.getAttribute("href"))).toEqual(["https://example.com/reference"]);
    expect(slot.textContent).toContain("Unsafe");
    expect(slot.querySelector("pre > code.language-persona-view")?.textContent).toBe('{"title":"Display as code"}\n');
    expect(slot.querySelector("pre > code.language-mermaid")?.textContent).toContain("flowchart LR");
    expect(slot.querySelector("button, input, img, iframe, svg, [data-raw-preview]")).toBeNull();
    expect(slot.textContent).not.toContain("Raw block");
  });

  it("discloses a tall body and keeps clipped links and disclosure keys away from the answer controls", async () => {
    vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockImplementation(function (this: HTMLElement) {
      if (this.classList.contains("question-body-limit")) return 220;
      return this.parentElement?.classList.contains("question-body-preview") ? 440 : 0;
    });
    show(question(undefined, {
      question: "Ready to send?",
      body: "Supporting text.\n\n".repeat(26) + "[Final reference](https://example.com/final)",
      body_format: "markdown",
    }));
    const toggle = preview().querySelector("button")!;
    const box = document.getElementById(toggle.getAttribute("aria-controls")!)!;
    expect(toggle.textContent).toBe(t("ui-disclosure.full_text"));
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(box.hasAttribute("data-folded")).toBe(true);
    expect(box.querySelector("a")).toBeNull();
    expect(card().querySelector("button[aria-pressed]")).not.toBeNull();
    toggle.focus();
    act(() => toggle.dispatchEvent(new KeyboardEvent("keydown", { key: "1", bubbles: true })));
    act(() => toggle.click());
    expect(toggle.textContent).toBe(t("ui-disclosure.show_less"));
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(box.hasAttribute("data-folded")).toBe(false);
    const link = box.querySelector("a")!;
    expect(link.getAttribute("href")).toBe("https://example.com/final");
    act(() => link.dispatchEvent(new KeyboardEvent("keydown", { key: "1", bubbles: true })));
    act(() => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(toggle);
    expect(box.hasAttribute("data-folded")).toBe(true);
    expect(box.querySelector("a")).toBeNull();
    await flush();
    expect(calls).toEqual([]);
  });
});
