// @vitest-environment jsdom
// A waiting card taller than the room left for it in the dock keeps its answers in view at the box's bottom edge, while
// what they answer is out of view above them (audit item 10): the answer row then says what it answers (the card's title
// and its command), a click on that brings the whole card into view, and the stack's first card says how many it holds.
// The browser check of the real layout is web/e2e/pending-cards-cut.mjs.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
// Each card's observer (its end mark and its title), driven by the test through `say`; `options` is what it was made with.
type Watcher = { els: Element[]; call: (entries: unknown[]) => void; options?: IntersectionObserverInit };
const io = vi.hoisted(() => ({ watchers: [] as Watcher[] }));
vi.hoisted(() => {
  (globalThis as { IntersectionObserver?: unknown }).IntersectionObserver = class {
    private me: Watcher;
    constructor(call: (entries: unknown[]) => void, options?: IntersectionObserverInit) {
      this.me = { els: [], call, options };
      io.watchers.push(this.me);
    }
    observe(el: Element) { this.me.els.push(el); }
    unobserve() {}
    disconnect() { io.watchers = io.watchers.filter((w) => w !== this.me); }
    takeRecords() { return []; }
  };
});

import { PendingCards } from "./Interactions";
import { cutBelow } from "./card-cut";
import { getState, reset, upsertSession } from "../../lib/store";
import * as ops from "../../lib/ops";
import { t } from "../../i18n";
import type { Interaction, Session } from "../../lib/types";
import { loadPages } from "../../lib/lazy-page";

await loadPages();

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const question = { id: "q_1", machine_id: "m", session_id: "s", kind: "question", questions: [{ question: "Which test framework?", options: [{ label: "Swift Testing" }, { label: "XCTest" }] }] } as Interaction;
const permission = { id: "p_1", machine_id: "m", session_id: "s", kind: "permission", tool_name: "Bash", tool_input: { command: "swift test" } } as Interaction;

let host: HTMLDivElement;
let root: Root;
const card = (id: string) => host.querySelector(`[data-card="${id}"]`)!;
const watcher = (id: string) => io.watchers.find((w) => w.els.length > 0 && card(id).contains(w.els[0]))!;
/** The card's end out of view below its answer row (`below`) or not; its title wholly in view (`title`, the default) or not. */
const say = (id: string, below: boolean, title = true) => act(() => {
  const [end, head] = watcher(id).els;
  watcher(id).call([
    { target: end, isIntersecting: !below, intersectionRatio: below ? 0 : 1, boundingClientRect: { top: below ? 900 : 300 }, rootBounds: { bottom: 700 } },
    { target: head, isIntersecting: title, intersectionRatio: title ? 1 : 0, boundingClientRect: { top: 200 }, rootBounds: { bottom: 700 } },
  ]);
});
/** Opens every waiting card, as a tap on the first one's "2 / 6" does (the stack folds to that first card otherwise). */
const openAll = () => act(() => host.querySelector<HTMLButtonElement>("[data-chat-cards-position]")!.click());
const draw = (cards: Interaction[], narrow = false) => act(() => root.render(<PendingCards interactions={cards} answered={[]} narrow={narrow} keyboard={false} onDismissKeyboard={() => {}} />));

beforeEach(() => {
  io.watchers = [];
  upsertSession({ machine_id: "m", session_id: "s", title: "Demo", state: "needs_you" } as Session);
  Object.assign(getState(), { interactions: [question, permission], answered: {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.restoreAllMocks();
});

describe("a waiting card cut off below the dock's box", () => {
  it("is told apart from one in view or above it", () => {
    expect(cutBelow(false, { top: 720 }, 700)).toBe(true);
    expect(cutBelow(true, { top: 680 }, 700)).toBe(false);
    expect(cutBelow(false, { top: 40 }, 700)).toBe(false); // scrolled up past it: its row is not at the bottom edge
  });

  it("says in its answer row what the row answers, its title and command, and nothing while it is in view", () => {
    draw([question, permission]);
    openAll();
    expect(host.querySelector("[data-card-answers]")).toBeNull();
    say("p_1", true);
    const line = card("p_1").querySelector<HTMLButtonElement>("[data-card-answers]")!;
    expect(line.closest("[data-card-actions]")).not.toBeNull();
    const title = t("approval-action.sentence", { actions: t("approval-action.action_unknown") });
    expect(line.textContent).toBe(`${title} · swift test`);
    // a pointer reads the whole of it, however much the line truncates
    expect(line.title).toBe(line.textContent);
    expect(line.getAttribute("aria-label")).toBe(`${t("chat-interactions.show_card")}: ${line.textContent}`);
    // beside the answers it is about, which stay as they were
    const answers = [...card("p_1").querySelectorAll("[data-card-actions] button")].map((b) => b.textContent);
    expect(answers).toEqual(expect.arrayContaining([t("chat-interactions.deny"), t("chat-interactions.allow")]));
    say("p_1", false);
    expect(host.querySelector("[data-card-answers]")).toBeNull();
  });

  it("brings the whole card into view on a click on that line, with the focus on the card", () => {
    draw([question, permission]);
    openAll();
    say("p_1", true);
    const scrolled = vi.fn();
    const whole = card("p_1").querySelector<HTMLElement>("[data-pending-card]")!;
    whole.scrollIntoView = scrolled;
    act(() => card("p_1").querySelector<HTMLButtonElement>("[data-card-answers]")!.click());
    expect(scrolled).toHaveBeenCalledWith({ block: "nearest" });
    expect(document.activeElement).toBe(whole);
  });

  it("only previews the current question when scrolling hides its title", () => {
    const second = "Where should the reports go?";
    draw([{ ...question, questions: [...question.questions!, { question: second }] }], true);
    const next = card(question.id).querySelector<HTMLButtonElement>(`[role="group"] button[aria-label="${t("chat-interactions.next_question")}"]`)!;
    act(() => next.click());
    say(question.id, true);
    expect(card(question.id).querySelector("[data-card-answers]")).toBeNull();
    say(question.id, true, false);
    expect(card(question.id).querySelector("[data-card-answers]")?.textContent).toBe(second);
  });

  it("keeps the permission action group in the trailing flex item across clipping and confirmation", () => {
    draw([{ ...permission, tool_name: "persona_settings", summary: "Change the default model profile", decision_class: "money" }]);
    const footer = card("p_1").querySelector("[data-card-actions]")!;
    const trailing = footer.lastElementChild!;
    const button = (label: string) => [...footer.querySelectorAll("button")].find((b) => b.textContent === label)!;
    const preview = () => footer.querySelector("[data-card-answers]");
    const expectTrailing = (label: string) => {
      expect(footer.lastElementChild).toBe(trailing);
      expect(trailing.classList.contains("flex")).toBe(true);
      expect(trailing.classList.contains("ml-auto")).toBe(true);
      expect(trailing.contains(button(label))).toBe(true);
    };
    const allow = t("chat-interactions.allow");
    const confirm = t("approval-impact.confirm");

    say("p_1", true);
    expect(preview()).not.toBeNull();
    expect(footer.classList.contains("[&>:last-child]:order-2")).toBe(true);
    expectTrailing(allow);

    say("p_1", false);
    expect(preview()).toBeNull();
    expectTrailing(allow);
    act(() => button(allow).click());
    expectTrailing(confirm);
    expect(trailing.contains(button(t("common.cancel")))).toBe(true);
    expect(button(confirm).parentElement?.style.transformOrigin).toBe("right");

    say("p_1", true);
    expect(preview()).not.toBeNull();
    expectTrailing(confirm);
  });

  it("requires a fresh confirmation when a settings card's decision class changes", () => {
    const settings = { ...permission, tool_name: "persona_settings", decision_class: "outward" };
    draw([settings]);
    const footer = card("p_1").querySelector("[data-card-actions]")!;
    const button = (label: string) => [...footer.querySelectorAll("button")].find((b) => b.textContent === label);
    act(() => button(t("chat-interactions.allow"))!.click());
    expect(button(t("approval-impact.confirm"))).toBeDefined();

    draw([{ ...settings, decision_class: "irreversible" }]);
    expect(button(t("approval-impact.confirm"))).toBeUndefined();
    expect(button(t("chat-interactions.allow"))).toBeDefined();
  });

  it("allows direction-classified built-in tools in one click and resets open confirmation on class change", async () => {
    const apiOpSpy = vi.spyOn(ops, "apiOp").mockResolvedValue({});
    const routine: Interaction = {
      ...permission,
      tool_name: "schedule_routine",
      tool_input: { cron: "0 9 * * *" },
      summary: "Check daily summary at 09:00",
      decision_class: "direction",
    };
    draw([routine]);
    const el = card("p_1");
    const footer = el.querySelector("[data-card-actions]")!;
    const button = (label: string) => [...footer.querySelectorAll("button")].find((b) => b.textContent === label);
    expect(el.textContent).toContain(t("approval-action.local_change"));
    expect(el.textContent).not.toContain(t("approval-impact.unknown"));
    expect(el.textContent).not.toContain(t("approval-action.action_unknown"));
    await act(async () => { button(t("chat-interactions.allow"))!.click(); });
    expect(button(t("approval-impact.confirm"))).toBeUndefined();
    expect(apiOpSpy).toHaveBeenCalledTimes(1);
    expect(apiOpSpy).toHaveBeenCalledWith(expect.any(String), expect.objectContaining({ json: { allow: true } }));

    const archive: Interaction = {
      ...permission,
      id: "p_2",
      tool_name: "agent_archive",
      tool_input: { close: true },
      summary: "Archive and close agent session",
      decision_class: "outward",
    };
    draw([archive]);
    const archiveCard = card("p_2");
    const archiveFooter = archiveCard.querySelector("[data-card-actions]")!;
    const archiveButton = (label: string) => [...archiveFooter.querySelectorAll("button")].find((b) => b.textContent === label);
    expect(archiveCard.textContent).toContain(t("approval-impact.external"));
    act(() => archiveButton(t("chat-interactions.allow"))!.click());
    expect(archiveButton(t("approval-impact.confirm"))).toBeDefined();

    draw([{ ...archive, decision_class: "irreversible" }]);
    expect(archiveCard.textContent).toContain(t("approval-impact.irreversible"));
    expect(archiveButton(t("approval-impact.confirm"))).toBeUndefined();
    expect(archiveButton(t("chat-interactions.allow"))).toBeDefined();
  });

  it("uses the gated risk and tool reference in the sticky footer", () => {
    const command = "set -e\npython3 - <<'PY'\nprint('example')\nPY";
    draw([{
      ...permission,
      summary: command,
      tool_input: { command, description: "Just checking status" },
      gated_command: { risk: "unknown", script: true, references: ["lark-cli auth status"], line_count: 4 },
    }], true);
    expect(card("p_1").querySelector("[data-card-answers]")).toBeNull();
    say("p_1", true);
    expect(card("p_1").querySelector("[data-card-answers]")).toBeNull();
    say("p_1", true, false);
    const line = card("p_1").querySelector<HTMLButtonElement>("[data-card-answers]")!;
    expect(line.textContent).toBe(`${t("lib-inbox.gated_unknown")} · lark-cli auth status`);
    expect(line.title).toBe(line.textContent);
    expect(line.title).not.toContain("set -e");
    expect(line.title).not.toContain("Just checking status");
  });

  it("has the stack's first card say how many the stack holds while any is cut off once all are opened, and only then", () => {
    draw([question, permission]);
    // folded to the first card, it says where it stands instead; opened, the same chip folds them back
    say("q_1", true);
    expect(host.querySelector("[data-chat-cards-count]")).toBeNull();
    expect(card("q_1").querySelector("[data-chat-cards-position]")?.getAttribute("aria-expanded")).toBe("false");
    openAll();
    expect(card("q_1").querySelector("[data-chat-cards-position]")?.textContent).toBe(t("chat-interactions.first_only"));
    say("q_1", false);
    expect(host.querySelector("[data-chat-cards-count]")).toBeNull();
    say("p_1", true);
    const count = host.querySelector("[data-chat-cards-count]")!;
    expect(count.textContent).toBe(t("chat-interactions.pending", { count: 2 }));
    expect(card("q_1").contains(count)).toBe(true);
    say("p_1", false);
    expect(host.querySelector("[data-chat-cards-count]")).toBeNull();
    // a lone card has no stack to count
    draw([permission]);
    say("p_1", true);
    expect(host.querySelector("[data-chat-cards-count]")).toBeNull();
    expect(host.querySelector("[data-card-answers]")).not.toBeNull();
  });

  it("measures the cut above the answer row stuck at the box's bottom edge: what is under that row is out of view too", () => {
    const height = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
    Object.defineProperty(HTMLElement.prototype, "offsetHeight", { configurable: true, get(this: HTMLElement) { return this.hasAttribute("data-card-actions") ? 46 : 0; } });
    try {
      draw([permission]);
      expect(watcher("p_1").options?.rootMargin).toBe("0px 0px -46px 0px");
    } finally {
      if (height) Object.defineProperty(HTMLElement.prototype, "offsetHeight", height);
    }
  });

  it("does not repeat a question whose title is in view: only once the question is out of view as well", () => {
    draw([question, permission]);
    openAll();
    say("q_1", true);
    expect(card("q_1").querySelector("[data-card-answers]")).toBeNull();
    // the stack still says it goes on below
    expect(host.querySelector("[data-chat-cards-count]")?.textContent).toBe(t("chat-interactions.pending", { count: 2 }));
    say("q_1", true, false);
    expect(card("q_1").querySelector("[data-card-answers]")?.textContent).toBe("Which test framework?");
    // a tool approval's line says its command, which its title does not, title in view or not
    say("p_1", true);
    expect(card("p_1").querySelector("[data-card-answers]")).not.toBeNull();
  });

  it("keeps the next card mounted, with what was typed in it, when the card above it goes", () => {
    draw([permission, question]);
    openAll();
    const next = card("q_1");
    const field = next.querySelector<HTMLInputElement>(`input[aria-label="${t("chat-interactions.custom_answer")}"]`)!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, "Quick");
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
    act(() => field.focus());
    draw([question]);
    expect(card("q_1")).toBe(next);
    expect(next.querySelector<HTMLInputElement>(`input[aria-label="${t("chat-interactions.custom_answer")}"]`)?.value).toBe("Quick");
    expect(document.activeElement).toBe(field);
  });

  it("says how many a narrow stack holds once it is opened in full, and where it stands while folded to the first", () => {
    draw([question, permission], true);
    say("q_1", true);
    // folded: the first card only, with its place in the run instead of the count
    expect(host.querySelector("[data-chat-cards-count]")).toBeNull();
    expect(card("q_1").querySelector("[data-chat-cards-position]")).not.toBeNull();
    openAll();
    say("p_1", true);
    expect(host.querySelector("[data-chat-cards-count]")?.textContent).toBe(t("chat-interactions.pending", { count: 2 }));
    expect(card("q_1").contains(host.querySelector("[data-chat-cards-count]"))).toBe(true);
  });
});
