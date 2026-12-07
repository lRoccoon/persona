// @vitest-environment jsdom
// A decision in the Needs you tray is answered on its row (#3804): the question, the background, what each option
// leads to, the options as buttons with the recommended one first, what happens by default, an inline custom-reply
// input under the options, and the answers that are no option in the ⋯ menu. An ask without options keeps the row it had.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { getFeedState, loadFeed, setRoute, type FeedItem, type TaskPlan } from "../../lib/feed";
import { clock } from "../../lib/format";
import { setAgentOpenMode } from "../../lib/agent-open";
import { closePanel, getPanel } from "../../lib/panel";
import { decisionLaterKey } from "../../lib/assistant-entries";
import { storedValue } from "../../lib/compatibility";
import { getQuotes, parseQuote, setQuotes, splitQuote, storeDraft, withQuoteBlock } from "../../lib/drafts";
import { getState, putTodo, refresh, refreshTodos, reset } from "../../lib/store";
import type { Todo, TodoAsk } from "../../lib/todos";
import { DecisionRow } from "./DecisionRow";
import { AssistantActionBar } from "./Tasks";
import * as atoms from "../../ui/atoms";
import { conversationID, machineID, sessionID } from "../../lib/ids-wire";

// where a click went as a page (set to Full page, #5096); the side panel says where it went otherwise (getPanel)
const opened = () => location.pathname + location.search;

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const at = "2026-11-10T08:00:00Z";
const deadline = "2026-11-11T06:00:00Z";
const conversation = "decision-demo";
const plan: TaskPlan = { id: "decision-plan", conversation, state: "started", created_at: at, tasks: [{ title: "Demo release", prompt: "Demo", cwd: "/demo", machine: "demo", todo_id: "decision-task" }] };
const feed: FeedItem[] = [
  { id: "decision-plan-event", conversation, at, kind: "plan", ref: plan.id },
  { id: "decision-task-event", conversation, at, kind: "task", ref: "decision-task" },
];
const decision: TodoAsk = {
  outcome: "decide",
  verdict: "Needs your decision: release to everyone now, or to 10% first",
  recommend: "10% first",
  asked_at: at,
  question: "Release to everyone now, or to 10% first?",
  why_owner: "priority",
  options: [
    { label: "10% first", leads_to: "one more day, a bad build reaches few people" },
    { label: "Everyone now", leads_to: "ships today, a bad build reaches all" },
    { label: "Hold the release", leads_to: "nothing ships this week" },
  ],
  cost_of_waiting: "the release slips a day",
  background: "From the main conversation, Nov 10 · merged and checked in staging",
  deadline,
  default: "taken",
  responses: ["decide_yourself", "not_what_i_asked", "explain_first"],
};

let ask: TodoAsk | undefined;
let todo: Todo;
let host: HTMLDivElement;
let root: Root;
let posts: { path: string; body: unknown }[];
let status: number;
let turnError: boolean;
let needsInput: boolean;
let postGate: Promise<void> | undefined;
let listStatus: number;
let assistantStatus: number;
let assistantMain: string;
let refusal: Record<string, unknown> | undefined; // a POST's error body other than the offline one
let listedTodo: Todo | undefined; // the row GET /todos returns when it differs from the mounted one

async function mount() {
  todo = { id: "decision-task", title: "Demo release", origin: conversation, plan_id: plan.id, created_at: at, updated_at: at,
    agents: [{ machine_id: "demo", session_id: "worker", linked_at: at }], supervision: { supervisor: conversation, state: "needs_user", reviews: [{ at, verdict: "needs_user", note: "The example checks passed; release approval is still needed." }] }, decision_review: { review_at: at }, ask };
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const path = String(url);
    if (init?.method === "POST") {
      posts.push({ path, body: JSON.parse(String(init.body)) });
      if (postGate) await postGate;
      if (status !== 200) return new Response(JSON.stringify(refusal ?? { error: "The computer is offline" }), { status, headers: { "Content-Type": "application/json" } });
      if (path.endsWith("/decision-dismiss")) {
        todo = { ...todo, decision_review: { review_at: at, dismissal_id: "dismiss-demo" } };
        return new Response(JSON.stringify(todo.decision_review), { headers: { "Content-Type": "application/json" } });
      }
      if (path.endsWith("/decision-undo-dismiss")) {
        todo = { ...todo, decision_review: { review_at: at } };
        return new Response(JSON.stringify(todo.decision_review), { headers: { "Content-Type": "application/json" } });
      }
      return new Response(JSON.stringify(refusal ?? { ok: true }), { headers: { "Content-Type": "application/json" } });
    }
    if (path.includes("/todos") && listStatus !== 200) return new Response("{}", { status: listStatus });
    if (path.endsWith("/assistant") && assistantStatus !== 200) return new Response("{}", { status: assistantStatus });
    const body = path.includes("/feed") ? { items: feed, plans: { [plan.id]: plan }, task_cards: [{ id: `plan:${plan.id}:0`, plan_id: plan.id, index: 0, todo_id: todo.id, at, updated_at: at, state: "accepted" }] }
      : path.includes("/todos") ? { todos: [listedTodo ?? todo] }
      : path.endsWith("/assistant") ? { machine_id: "new-chat-node", main_machine_id: "main-node", main: assistantMain, conversations: [] }
      : path.includes("/sessions") ? { sessions: [{ machine_id: "demo", session_id: "worker", title: "Demo agent", state: needsInput ? "needs_you" : "idle", status: "idle", updated_at: at, ...(turnError ? { turn_error: "Synthetic transient error", turn_error_kind: "transient" } : {}) }] } : {};
    return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  }));
  await act(async () => {
    await refresh();
    await loadFeed(conversation);
    await refreshTodos();
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() => root.render(<AssistantActionBar conversation={conversation} />));
  act(() => host.querySelector<HTMLButtonElement>('[data-tray-entry="needs"]')!.click());
  await act(async () => void (await import("./TaskDecision"))); // the row's code arrives with the first decision
  // the row is folded to a line until opened (#5569)
  await act(async () => host.querySelector<HTMLButtonElement>('button[data-needs-row="task:decision-task"]')?.click());
  // The row is a lazy chunk: React.lazy suspends once on its first render even when the module is in, so the row is
  // drawn a little after the click, as late as the machine is slow. Each poll runs in act so React's retry can flush.
  if (ask?.options?.length) {
    await vi.waitFor(async () => {
      await act(async () => { await new Promise((r) => setTimeout(r, 20)); });
      expect(row().querySelector("[data-decision-row]")).not.toBeNull();
    }, { timeout: 5000, interval: 20 });
  }
}

beforeEach(() => {
  setRoute(conversation, null);
  ask = decision;
  posts = [];
  status = 200;
  turnError = false;
  needsInput = false;
  postGate = undefined;
  listStatus = 200;
  assistantStatus = 200;
  assistantMain = "main-chat";
  refusal = undefined;
  listedTodo = undefined;
});
afterEach(() => {
  act(() => root.unmount());
  setRoute("main-chat", null);
  setQuotes("main-node/main-chat", []);
  setQuotes("persona-new", []);
  storeDraft("main-node/main-chat", "");
  host.remove();
  history.replaceState(null, "", "/");
  setAgentOpenMode("panel");
  closePanel();
  reset();
  delete getFeedState().plans[plan.id];
  delete getFeedState().feeds[conversation];
  delete getFeedState().taskCards[conversation];
  delete getFeedState().later[decisionLaterKey(todo)];
  vi.unstubAllGlobals();
});

const row = () => host.querySelector<HTMLElement>('[data-needs-row="task:decision-task"]')!;
const optionButtons = () => [...row().querySelectorAll<HTMLElement>("[data-decision-option]")].map((s) => s.closest("button")!);
const menuRows = () => [...document.querySelectorAll<HTMLButtonElement>("[role=menuitem]")];
const openMenu = () => act(() => row().querySelector<HTMLButtonElement>(`button[aria-label="${t("assistant-decisionrow.more")}"]`)!.click());
/** Opens the custom answer when it is still folded behind "Write another answer" (#23364). */
const openWrite = () => {
  const open = (row() ?? host).querySelector<HTMLButtonElement>("[data-decision-write]");
  if (open) act(() => open.click());
};
/** A ⋯ menu row by its label (its detail follows it), opening the menu first when it is closed. */
const menuRow = (label: string) => {
  if (!menuRows().length) openMenu();
  return menuRows().find((r) => r.textContent?.startsWith(label))!;
};
/** Later (0) or Don't handle (1): in the ⋯ menu of a decision with options (#23314), buttons under a review without. */
const aside = (which: 0 | 1) => {
  const buttons = row().querySelector("[data-decision-actions]")?.querySelectorAll<HTMLButtonElement>("button");
  if (buttons?.length) return buttons[which];
  return menuRow(t(which === 0 ? "assistant-task-actions.later" : "assistant-task-actions.dismiss_draft"));
};
const flush = () => act(async () => { await Promise.resolve(); await Promise.resolve(); });

describe("a decision in the Needs you tray", () => {
  it("opens the existing main composer with a decision quote and clears an earlier task reply route", async () => {
    await mount();
    const key = "main-node/main-chat";
    const question = decision.recommend!; // even words equal to an option can be discussed there
    storeDraft(key, question);
    act(() => setRoute("main-chat", todo.id, at));
    let open = menuRow(t("assistant-decisionrow.ask_in_main_chat")); // in ⋯ (#23314)
    expect(open).toBeDefined();
    assistantStatus = 503;
    await act(async () => open!.click());
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(getQuotes(key).list).toHaveLength(0);
    expect(getFeedState().routes["main-chat"]).toEqual({ todoId: todo.id, askedAt: at });
    expect(storedValue(`draft:${key}`)).toBe(question);
    assistantStatus = 200;
    open = menuRow(t("assistant-decisionrow.ask_in_main_chat"));
    await act(async () => { open!.click(); open!.click(); });
    expect(posts).toHaveLength(0); // attaching a quote leaves the send to the owner
    expect(opened()).toBe("/persona/main-chat");
    expect(getFeedState().routes["main-chat"]).toBeUndefined();
    expect(getQuotes(key).list).toHaveLength(1);
    expect(storedValue(`draft:${key}`)).toBe(question);
    const split = splitQuote(withQuoteBlock(getQuotes(key).list, question))!;
    const quoted = parseQuote(split.quote);
    expect(split.rest).toBe(question);
    expect(quoted.task).toEqual({ title: todo.title, id: todo.id });
    expect(quoted.text).toContain(decision.question);
    for (const option of decision.options!) {
      expect(quoted.text).toContain(`${option.label}: ${option.leads_to}`);
    }
    expect(quoted.text).toContain(t("assistant-brief.recommend", { option: question }));
    expect(quoted.text).toContain(t("assistant-decisionrow.ask_discussion_context"));
    expect(getState().todos.find((value) => value.id === todo.id)?.ask).toEqual(decision);
    expect(row()).toBeNull(); // the discussion has the full chat viewport
    act(() => host.querySelector<HTMLButtonElement>('[data-tray-entry="needs"]')!.click());
    await act(async () => host.querySelector<HTMLButtonElement>('button[data-needs-row="task:decision-task"]')?.click());
    await vi.waitFor(async () => {
      await act(async () => {});
      expect(row()?.querySelector("[data-decision-row]")).toBeTruthy();
    });
    expect(optionButtons().every((button) => !button.disabled)).toBe(true);
  });

  it("attaches the quote to the main starter when the current assistant has no main chat yet", async () => {
    assistantMain = "";
    await mount();
    const open = menuRow(t("assistant-decisionrow.ask_in_main_chat"));
    await act(async () => open.click());
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(opened()).toBe("/");
    expect(getQuotes("persona-new").list[0]?.task?.id).toBe(todo.id);
    expect(posts).toHaveLength(0);
  });

  it("opens a legacy manual-resume option on its terminal without answering the decision", async () => {
    ask = { ...decision, terminal_option: decision.options![0].label, resume_terminal: { machine_id: machineID("demo"), session_id: sessionID("worker") } };
    await mount();
    act(() => optionButtons()[0].click());
    await flush();
    expect(opened()).toMatch(/\/s\/demo\/worker\b.*view=term/);
    expect(posts).toHaveLength(0);
  });

  it("offers a separate terminal link alongside a replacement decision", async () => {
    ask = { ...decision, resume_terminal: { machine_id: machineID("demo"), session_id: sessionID("worker") } };
    await mount();
    const open = [...row().querySelectorAll("button")].find((button) => button.textContent === t("assistant-decisionrow.open_terminal"))!;
    act(() => open.click());
    expect(opened()).toMatch(/\/s\/demo\/worker\b.*view=term/);
    expect(posts).toHaveLength(0);
  });

  it("shows the question, each option as a row with what it leads to, the default, and the background under Details", async () => {
    await mount();
    expect(row().querySelector("[data-decision-row]")).not.toBeNull();
    expect(row().querySelector("[data-decision-question]")!.textContent).toBe(decision.question);
    // the background is one Details press away, not on the card (#23243)
    expect(row().querySelector("[data-decision-background]")).toBeNull();
    const details = row().querySelector<HTMLButtonElement>('[data-testid="decision-expand"]')!;
    expect(details.textContent).toBe(t("ui-disclosure.details"));
    act(() => details.click());
    expect(row().querySelector("[data-decision-background]")!.textContent).toBe(decision.background);
    act(() => details.click());
    const buttons = optionButtons();
    expect(buttons.map((b) => b.querySelector("[data-decision-option]")!.textContent)).toEqual(["10% first", "Everyone now", "Hold the release"]);
    expect(buttons[0].textContent).toContain(t("chat-interactions.recommended"));
    // what each option leads to is on its own row, beside its label
    expect(buttons.map((b) => b.querySelector("[data-decision-leads]")?.textContent)).toEqual([
      "one more day, a bad build reaches few people", "ships today, a bad build reaches all", "nothing ships this week",
    ]);
    expect(row().querySelector('[data-decision-default="taken"]')!.textContent).toBe(t("assistant-decisionrow.default_at", { time: clock(deadline) }));
    expect(row().querySelector("[data-decision-cost]")!.textContent).toBe(t("assistant-decisionrow.cost", { cost: "the release slips a day" }));
    expect(buttons[0].className).toContain("ring-status-needs"); // the recommended one is ringed, not solid
    // a press answers: no "›" on a row, which would read as "opens something"
    for (const b of buttons) expect(b.querySelector("svg")).toBeNull();
    for (const b of buttons) expect(b.className).not.toContain("bg-ink");
    for (const b of row().querySelectorAll("button")) expect(b.className).not.toMatch(/whitespace-normal|flex-wrap/);
    expect([...row().querySelectorAll("button")].some((b) => b.textContent === t("assistant-decisionrow.another"))).toBe(false);
    // the custom answer is folded behind its own entry and takes the focus when it is opened (#23364)
    expect(row().querySelector("[data-decision-reply]")).toBeNull();
    openWrite();
    const replyInput = row().querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    expect(replyInput).not.toBeNull();
    expect(replyInput.placeholder).toBe(t("assistant-decisionrow.reply_placeholder"));
    expect(replyInput.getAttribute("aria-label")).toBe(t("assistant-decisionrow.another_row", { title: todo.title }));
    expect(document.activeElement).toBe(replyInput);
    const replySend = row().querySelector<HTMLButtonElement>('[data-decision-reply] button[type="submit"]')!;
    expect(replySend.textContent).toBe(t("assistant-decisionrow.reply_send"));
    expect(replySend.disabled).toBe(true);
    expect(replySend.className).not.toContain("bg-ink"); // recommended option remains the only solid button while draft is empty
    // the fixed answers are in the menu, not buttons on the row
    expect(row().textContent).not.toContain(t("assistant-decisionrow.decide_yourself"));
    // ⋯: put it aside, then the other ways to answer (#23314)
    openMenu();
    expect([...document.querySelectorAll('[role="presentation"]')].map((h) => h.textContent)).toEqual(
      expect.arrayContaining([t("assistant-decisionrow.menu_aside"), t("assistant-decisionrow.menu_another")]),
    );
    expect(menuRows().map((r) => r.textContent)).toEqual([
      t("assistant-task-actions.later") + t("assistant-task-actions.later_detail"),
      t("assistant-task-actions.dismiss_draft") + t("assistant-task-actions.dismiss_decision_detail"),
      t("assistant-decisionrow.ask_in_main_chat") + t("assistant-decisionrow.ask_in_main_detail"),
      t("assistant-decisionrow.decide_yourself") + t("assistant-decisionrow.decide_yourself_detail"),
      t("assistant-decisionrow.not_what_i_asked") + t("assistant-decisionrow.not_what_i_asked_detail"),
      t("assistant-decisionrow.explain_first") + t("assistant-decisionrow.explain_first_detail"),
    ]);
    // no row of Later / Don't handle buttons on the card itself
    expect(row().querySelector("[data-decision-actions]")).toBeNull();
  });

  it("marks a decision others will see or that cannot be undone, in the decision queue's words (#23243)", async () => {
    await mount();
    expect(row().querySelector("[data-decision-mark]")).toBeNull(); // a plain priority call has no mark
    act(() => root.unmount());
    host.remove();
    ask = { ...decision, why_owner: "visible_to_others" };
    await mount();
    expect(row().querySelector('[data-decision-mark="visible_to_others"]')!.textContent).toBe(t("assistant-decisionrow.visible_to_others"));
    act(() => root.unmount());
    host.remove();
    ask = { ...decision, why_owner: "irreversible", default: "never", deadline: undefined };
    await mount();
    expect(row().querySelector('[data-decision-mark="irreversible"]')!.textContent).toBe(t("assistant-decisionrow.irreversible"));
  });

  it("shows four options as rows and puts any more in the menu (#23243)", async () => {
    ask = { ...decision, options: ["A", "B", "C", "D", "E"].map((label) => ({ label, leads_to: `${label} happens` })), recommend: "A" };
    await mount();
    expect(optionButtons().map((b) => b.querySelector("[data-decision-option]")!.textContent)).toEqual(["A", "B", "C", "D"]);
    const fifth = menuRow("E");
    expect(fifth.textContent).toBe("E" + "E happens");
    act(() => fifth.click());
    await flush();
    expect(posts).toEqual([{ path: expect.stringContaining("/todos/decision-task/accept"), body: { asked_at: at, option: "E" } }]);
  });

  it("opens the custom answer on request and keeps what was typed when Escape is pressed (#23364)", async () => {
    await mount();
    const entry = () => row().querySelector<HTMLButtonElement>("[data-decision-write]");
    const field = () => row().querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea");
    expect(entry()).not.toBeNull();
    expect(field()).toBeNull();
    openWrite();
    expect(entry()).toBeNull();
    expect(document.activeElement).toBe(field());
    // empty: Escape puts it away again
    act(() => field()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    expect(field()).toBeNull();
    expect(entry()).not.toBeNull();
    // with words in it: Escape only takes the focus off, the words stay
    openWrite();
    const typed = field()!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(typed, "Roll out on Thursday instead.");
      typed.dispatchEvent(new Event("input", { bubbles: true }));
    });
    act(() => typed.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    expect(field()).not.toBeNull();
    expect(field()!.value).toBe("Roll out on Thursday instead.");
    expect(posts).toEqual([]);
  });

  it("leads with the hub's headline and keeps the rest under Details, never drawing question as well (#23462)", async () => {
    ask = {
      ...decision,
      headline: "Release to everyone now, or to 10% first…",
      detail: "Release to everyone now, or to 10% first? The canary has been green for two hours.",
      follow_up_preview: "Sends to the release channel: “Rolling out to 10% first.”",
    };
    await mount();
    expect(row().querySelector("[data-decision-question]")!.textContent).toBe(ask.headline);
    // the glued question is never drawn beside the pieces
    expect(row().textContent).not.toContain(decision.question);
    expect(row().querySelector("[data-decision-detail]")).toBeNull();
    act(() => row().querySelector<HTMLButtonElement>('[data-testid="decision-expand"]')!.click());
    expect(row().querySelector("[data-decision-detail]")!.textContent).toBe(ask.detail);
    expect(row().querySelector("[data-decision-background]")!.textContent).toBe(decision.background);
    expect(row().querySelector("[data-decision-follow-up]")!.textContent).toContain(ask.follow_up_preview!);
    expect(row().querySelector("[data-decision-follow-up]")!.textContent).toContain(t("assistant-decisionrow.follow_up_head"));
  });

  it("keeps drawing the glued question on a manager that sends no headline (#23462)", async () => {
    await mount();
    expect(row().querySelector("[data-decision-question]")!.textContent).toBe(decision.question);
    expect(row().querySelector("[data-decision-detail]")).toBeNull();
    act(() => row().querySelector<HTMLButtonElement>('[data-testid="decision-expand"]')!.click());
    expect(row().querySelector("[data-decision-detail]")).toBeNull();
    expect(row().querySelector("[data-decision-background]")!.textContent).toBe(decision.background);
  });

  it("says where a decision came from, from the hub's fields, never beside the glued line (#23556)", async () => {
    const open = () => act(() => row().querySelector<HTMLButtonElement>('[data-testid="decision-expand"]')!.click());
    const source = () => row().querySelector("[data-decision-source]");
    // a caller outside a supervisor: the kind and the name the hub authenticated
    ask = { ...decision, outside: { kind: "extension", name: "Calendar" }, stands: "nothing booked yet", from: undefined };
    await mount();
    open();
    expect(source()!.textContent).toContain(t("assistant-decisionrow.source_outside_extension", { name: "Calendar" }));
    expect(source()!.textContent).toContain(t("assistant-decisionrow.source_stands", { stands: "nothing booked yet" }));
    expect(row().querySelector("[data-decision-background]")).toBeNull();
    act(() => root.unmount());
    host.remove();

    // a kind this build does not know: it says something outside raised it, and never prints the raw word
    ask = { ...decision, outside: { kind: "watch-face", name: "Calendar" } as never, from: undefined };
    await mount();
    open();
    expect(source()!.textContent).toContain(t("assistant-decisionrow.source_outside_other", { name: "Calendar" }));
    expect(source()!.textContent).not.toContain("watch-face");
    act(() => root.unmount());
    host.remove();

    // a supervisor's decision: the conversation it came out of, the date and the words
    ask = { ...decision, from: { conversation: conversationID("c1"), title: "Release", at, message: "ship it when canary is green" }, stands: "canary is green" };
    await mount();
    open();
    expect(source()!.textContent).toContain("Release");
    expect(source()!.textContent).toContain("ship it when canary is green");
    expect(row().querySelector("[data-decision-background]")).toBeNull();
  });

  it("keeps the glued source line on a manager that sends no fields (#23556)", async () => {
    ask = { ...decision, outside: undefined, from: undefined, stands: undefined };
    await mount();
    act(() => row().querySelector<HTMLButtonElement>('[data-testid="decision-expand"]')!.click());
    expect(row().querySelector("[data-decision-source]")).toBeNull();
    expect(row().querySelector("[data-decision-background]")!.textContent).toBe(decision.background);
  });

  it("says an irreversible decision is never taken by default", async () => {
    ask = { ...decision, why_owner: "irreversible", default: "never", deadline: undefined };
    await mount();
    expect(row().querySelector('[data-decision-default="never"]')!.textContent).toBe(t("assistant-decisionrow.default_never"));
  });

  it("takes two presses for an option of an irreversible decision", async () => {
    ask = { ...decision, why_owner: "irreversible", default: "never", deadline: undefined };
    await mount();
    const [first] = optionButtons();
    act(() => first.click());
    await flush();
    expect(posts).toEqual([]);
    expect(row().querySelector("[data-decision-armed]")!.textContent).toBe(t("assistant-decisionrow.confirm", { option: "10% first" }));
    expect(optionButtons()[0].querySelector("svg")).not.toBeNull(); // the armed press sends: it shows the send mark
    act(() => optionButtons()[0].click());
    await flush();
    expect(posts).toEqual([{ path: expect.stringContaining("/todos/decision-task/accept"), body: { asked_at: at, option: "10% first" } }]);
  });

  it("posts the option chosen with the round, once, and says it was answered", async () => {
    await mount();
    const [, second] = optionButtons();
    act(() => second.click());
    act(() => second.click());
    await flush();
    expect(posts).toEqual([{ path: expect.stringContaining("/todos/decision-task/accept"), body: { asked_at: at, option: "Everyone now" } }]);
    expect(row().querySelector("[data-decision-done]")!.textContent).toBe(t("assistant-decisionrow.chosen", { option: "Everyone now" }));
    expect(optionButtons()).toEqual([]);
  });

  it("records the decision when the hub says no Agent received it", async () => {
    refusal = { delivered: "none", ok: true };
    await mount();
    act(() => optionButtons()[0].click());
    await flush();
    expect(row().querySelector("[data-decision-done]")!.textContent).toBe(t("assistant-brief.recorded_not_delivered"));
    expect(optionButtons()).toEqual([]);
  });

  it("reconciles the current row carried by ask_stale instead of showing a retryable failure", async () => {
    const toast = vi.spyOn(atoms, "toast");
    await mount();
    status = 409;
    const current: Todo = { ...todo, ask: undefined, supervision: { ...todo.supervision!, state: "rework" } };
    listedTodo = current;
    refusal = {
      code: "ask_stale", delivered: "none", error: "Already answered",
      todo: current,
    };
    act(() => optionButtons()[0].click());
    await act(async () => { await Promise.resolve(); await new Promise((r) => setTimeout(r, 0)); });
    await vi.waitFor(() => {
      expect(getState().todos.find((value) => value.id === todo.id)?.ask).toBeUndefined();
      expect(getState().todos.find((value) => value.id === todo.id)?.supervision?.state).toBe("rework");
    });
    expect(posts).toHaveLength(1);
    expect(toast).not.toHaveBeenCalled();
    toast.mockRestore();
  });

  it("retires an expired card on a list refresh before the owner presses it", async () => {
    await mount();
    expect(row()).not.toBeNull();
    listedTodo = { ...todo, ask: undefined, decision_review: undefined,
      supervision: { ...todo.supervision!, state: "rework" } };
    await act(async () => { await refreshTodos(); });
    expect(posts).toEqual([]); // no answer request was needed
    expect(getState().todos.find((value) => value.id === todo.id)?.ask).toBeUndefined();
  });

  it("reconciles the to-do list when the tab becomes visible again", async () => {
    await mount();
    const todoReads = () => vi.mocked(fetch).mock.calls.filter(([url, init]) =>
      String(url).includes("/todos") && (init?.method ?? "GET") === "GET").length;
    const before = todoReads();
    act(() => {
      Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(todoReads()).toBe(before);
    act(() => {
      Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await vi.waitFor(() => expect(todoReads()).toBeGreaterThan(before));
  });

  it("posts a fixed response from the menu", async () => {
    await mount();
    const response = menuRow(t("assistant-decisionrow.not_what_i_asked"));
    act(() => response.click());
    await flush();
    expect(posts).toEqual([{ path: expect.stringContaining("/todos/decision-task/accept"), body: { asked_at: at, response: "not_what_i_asked" } }]);
    expect(row().querySelector("[data-decision-done]")!.textContent).toBe(t("assistant-decisionrow.responded"));
  });

  it("keeps the buttons when the answer did not go, and says a round already answered is handled", async () => {
    status = 502;
    await mount();
    act(() => optionButtons()[0].click());
    await flush();
    expect(posts).toHaveLength(1);
    expect(row().querySelector("[data-decision-done]")).toBeNull();
    expect(optionButtons()[0].hasAttribute("disabled")).toBe(false);
    status = 409;
    act(() => optionButtons()[0].click());
    await flush();
    expect(row().querySelector("[data-decision-done]")!.textContent).toBe(t("assistant-brief.handled"));
  });

  // A dialog in the Agent's terminal kept the answer from it (#7343): 423 dialog_open, which is not "handled". The row
  // keeps its buttons and says so itself, with the dialog's first line and the way to that terminal; while the hub
  // answered it 409, the row read it as an answered round and showed nothing, so the press seemed to do nothing.
  it("says a dialog in the Agent's terminal blocks the answer, and opens that terminal", async () => {
    setAgentOpenMode("page");
    status = 423;
    refusal = { code: "dialog_open", delivered: "none", retryable: false, error: "a dialog is open", dialog: "Approaching rate limits", machine_id: "demo", session_id: "worker" };
    const toast = vi.spyOn(atoms, "toast");
    await mount();
    act(() => optionButtons()[0].click());
    await flush();
    expect(posts).toHaveLength(1);
    expect(row().querySelector("[data-decision-done]")).toBeNull();
    const blocked = row().querySelector<HTMLElement>("[data-decision-blocked]")!;
    expect(blocked.textContent).toContain(t("assistant-decisionrow.dialog_open", { dialog: "Approaching rate limits" }));
    expect(blocked.textContent).toContain("Approaching rate limits");
    expect(toast).not.toHaveBeenCalled();
    expect(optionButtons()[0].hasAttribute("disabled")).toBe(false);
    const open = [...blocked.querySelectorAll("button")].find((b) => b.textContent === t("assistant-decisionrow.open_terminal"))!;
    act(() => open.click());
    expect(opened()).toMatch(/\/s\/demo\/worker\b.*view=term/);
    // pressed again once the dialog is gone: the notice goes and the answer is taken
    status = 200;
    act(() => optionButtons()[0].click());
    await flush();
    expect(row().querySelector("[data-decision-blocked]")).toBeNull();
    expect(row().querySelector("[data-decision-done]")).not.toBeNull();
    toast.mockRestore();
  });

  // A hub that answered the refusal 409 (#7350 before 423) is not taken for an answered round either: its code says why.
  it("says a dialog blocks it without its line or a terminal to open when the hub did not say them", async () => {
    status = 409;
    refusal = { code: "dialog_open", delivered: "none", error: "a dialog is open" };
    await mount();
    act(() => optionButtons()[0].click());
    await flush();
    const blocked = row().querySelector<HTMLElement>("[data-decision-blocked]")!;
    expect(blocked.textContent).toBe(t("assistant-decisionrow.dialog_open_unnamed"));
    expect(blocked.querySelector("button")).toBeNull();
    expect(row().querySelector("[data-decision-done]")).toBeNull();
  });

  it("shows a recorded choice while Agent delivery is still pending, without a failure toast", async () => {
    status = 202;
    refusal = { ok: true, delivered: "pending" };
    const toast = vi.spyOn(atoms, "toast");
    await mount();
    act(() => optionButtons()[0].click());
    await flush();
    expect(posts).toHaveLength(1);
    expect(row().querySelector("[data-decision-done]")?.textContent).toBe(t("assistant-brief.recorded_pending_delivery"));
    expect(optionButtons()).toEqual([]);
    expect(toast).not.toHaveBeenCalled();
    // The settled row cannot issue a second accept for the same round.
    act(() => row().querySelector<HTMLButtonElement>("[data-decision-actions] button")?.click());
    expect(posts).toHaveLength(1);
    toast.mockRestore();
  });

  it("keeps a recorded answer and the terminal action when a new hub returns 423 after committing it", async () => {
    setAgentOpenMode("page");
    status = 423;
    refusal = { code: "dialog_open", delivered: "pending", recorded: true, retryable: false, error: "a dialog is open", dialog: "Approaching rate limits", machine_id: "demo", session_id: "worker" };
    const toast = vi.spyOn(atoms, "toast");
    await mount();
    act(() => optionButtons()[0].click());
    await flush();
    expect(posts).toHaveLength(1);
    expect(row().querySelector("[data-decision-done]")?.textContent).toBe(t("assistant-brief.recorded_pending_delivery"));
    expect(row().querySelector("[data-decision-blocked]")?.textContent).toContain("Approaching rate limits");
    expect(optionButtons()).toEqual([]);
    expect(toast).not.toHaveBeenCalled();
    toast.mockRestore();
  });

  it("answers in own words directly inline, keeping an unrelated conversation draft route intact", async () => {
    await mount();
    history.replaceState(null, "", "/todos");
    setRoute(conversation, "another-task");
    let release!: () => void;
    postGate = new Promise<void>((done) => { release = done; });
    openWrite();
    const input = row().querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    expect(input).not.toBeNull();
    expect(document.activeElement).toBe(input);
    expect(posts).toEqual([]);
    const send = row().querySelector<HTMLButtonElement>('[data-decision-reply] button[type="submit"]')!;
    expect(send.disabled).toBe(true);
    act(() => {
      input.focus();
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(input, "  Roll out on Thursday instead.  ");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(send.disabled).toBe(false);
    expect(send.className).toContain("bg-ink");
    const firstOption = optionButtons()[0];
    const footerButtons = () => [...row().querySelectorAll<HTMLButtonElement>("[data-decision-actions] button")];
    act(() => { send.click(); send.click(); firstOption.click(); });
    expect(row().querySelector("[role=status]")?.textContent).toBe(t("assistant-decisionrow.reply_sending"));
    expect(input.disabled).toBe(false);
    expect(input.readOnly).toBe(true);
    expect(document.activeElement).toBe(input);
    expect(optionButtons().every((button) => button.disabled)).toBe(true);
    expect(footerButtons().every((button) => button.disabled)).toBe(true);
    expect(posts).toEqual([{
      path: `/api/v1/assistant/conversations/${conversation}/route`,
      body: { todo_id: todo.id, asked_at: at, text: "Roll out on Thursday instead." },
    }]);
    await act(async () => release());
    expect(row().querySelector("[data-decision-done]")?.textContent).toBe(t("assistant-decisionrow.answer_recorded"));
    expect(optionButtons()).toEqual([]);
    // Settled custom reply keeps footer actions disabled until the list refresh removes the row.
    expect(footerButtons().every((button) => button.disabled)).toBe(true);
    expect(opened()).toBe("/todos");
    expect(getFeedState().routes[conversation]).toBe("another-task");
    expect(getPanel()).toBeNull();
  });

  it("keeps the text, focus, and the current page after the hub refuses the reply", async () => {
    setAgentOpenMode("page");
    await mount();
    status = 502;
    refusal = { code: "node_unreachable", delivered: "none", error: "The computer is offline" };
    let release!: () => void;
    postGate = new Promise<void>((done) => { release = done; });
    openWrite();
    const input = row().querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    act(() => {
      input.focus();
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(input, "Pause the rollout.");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const send = row().querySelector<HTMLButtonElement>('[data-decision-reply] button[type="submit"]')!;
    act(() => send.click());
    expect(input.disabled).toBe(false);
    expect(input.readOnly).toBe(true);
    expect(document.activeElement).toBe(input);
    await act(async () => release());
    expect(input.value).toBe("Pause the rollout.");
    expect(input.disabled).toBe(false);
    expect(input.readOnly).toBe(false);
    expect(document.activeElement).toBe(input);
    expect(send.disabled).toBe(false);
    expect(optionButtons().every((button) => !button.disabled)).toBe(true);
    expect([...row().querySelectorAll<HTMLButtonElement>("[data-decision-actions] button")].every((button) => !button.disabled)).toBe(true);
    expect(row().querySelector("[role=alert]")?.textContent).toBe(t("assistant-decisionrow.failed", { error: t("lib-api.computer_offline") }));
    expect(opened()).toBe("/");
    expect(getPanel()).toBeNull();
  });

  it("uses the projected decision's ask for an in-place reply when there is no originating conversation", async () => {
    await mount();
    const own = { id: `todo:decision@${at}`, kind: "decision", home: "todo", round: at } as const;
    await act(async () => putTodo({ ...todo, origin: undefined, view: { ...todo.view, asks: [own] } as Todo["view"] }));
    history.replaceState(null, "", "/todos");
    refusal = { outcome: "answered", ask: own.id, delivered: "none" };
    openWrite();
    const input = row().querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(input, "Try again tomorrow.");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => row().querySelector<HTMLButtonElement>('[data-decision-reply] button[type="submit"]')!.click());
    expect(posts).toEqual([{ path: `/api/v1/todos/${todo.id}/asks/${encodeURIComponent(own.id)}/answer`, body: { text: "Try again tomorrow." } }]);
    expect(row().querySelector("[data-decision-done]")?.textContent).toBe(t("assistant-brief.recorded_not_delivered"));
    expect(optionButtons()).toEqual([]);
    expect(getPanel()).toBeNull();
    expect(opened()).toBe("/todos");
    expect(getFeedState().routes[conversation]).toBeUndefined();
  });

  it("blocks inline reply while an option answer is in flight and hides it once the option settles", async () => {
    await mount();
    let release!: () => void;
    postGate = new Promise<void>((done) => { release = done; });
    openWrite();
    const input = row().querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(input, "Custom instruction");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const send = row().querySelector<HTMLButtonElement>('[data-decision-reply] button[type="submit"]')!;
    act(() => { optionButtons()[0].click(); send.click(); });
    expect(input.disabled).toBe(true);
    expect(send.disabled).toBe(true);
    expect(posts).toEqual([{ path: expect.stringContaining("/todos/decision-task/accept"), body: { asked_at: at, option: "10% first" } }]);
    await act(async () => release());
    expect(row().querySelector("[data-decision-reply]")).toBeNull();
    expect(row().querySelector("[data-decision-done]")?.textContent).toBe(t("assistant-decisionrow.chosen", { option: "10% first" }));
  });

  it("disables options and locks the composer when delivery is uncertain (send_in_doubt)", async () => {
    await mount();
    status = 502;
    refusal = { code: "send_in_doubt", delivered: "unknown", error: "Delivery uncertain" };
    openWrite();
    const input = row().querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(input, "Check staging first.");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => row().querySelector<HTMLButtonElement>('[data-decision-reply] button[type="submit"]')!.click());
    expect(row().querySelector("[role=alert]")?.textContent).toBe("Delivery uncertain");
    expect(input.readOnly).toBe(true);
    expect(row().querySelector<HTMLButtonElement>('[data-decision-reply] button[type="submit"]')!.disabled).toBe(true);
    expect(optionButtons().every((button) => button.disabled)).toBe(true);
    expect(row().querySelector<HTMLButtonElement>(`button[aria-label="${t("assistant-decisionrow.more")}"]`)!.disabled).toBe(true);
  });

  it("settles the row as already handled when the custom reply returns 409 ask_stale", async () => {
    await mount();
    const own = { id: `todo:decision@${at}`, kind: "decision", home: "todo", round: at } as const;
    await act(async () => putTodo({ ...todo, origin: undefined, view: { ...todo.view, asks: [own] } as Todo["view"] }));
    status = 409;
    refusal = { code: "ask_stale", error: "Already handled" };
    openWrite();
    const input = row().querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(input, "Skip this round.");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => row().querySelector<HTMLButtonElement>('[data-decision-reply] button[type="submit"]')!.click());
    expect(row().querySelector("[data-decision-done]")?.textContent).toBe(t("assistant-brief.handled"));
    expect(optionButtons()).toEqual([]);
    expect([...row().querySelectorAll<HTMLButtonElement>("[data-decision-actions] button")].every((button) => button.disabled)).toBe(true);
  });

  it("does not let an in-flight custom reply from an earlier round freeze the next round on the same DecisionRow", async () => {
    const AT_2 = "2026-11-11T09:00:00Z";
    const resolvers: Array<(res: Response) => void> = [];
    vi.stubGlobal("fetch", vi.fn((_url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        return new Promise<Response>((resolve) => { resolvers.push(resolve); });
      }
      return Promise.resolve(new Response(JSON.stringify({ todos: [] }), { headers: { "Content-Type": "application/json" } }));
    }));

    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    todo = { id: "decision-direct", title: "Direct task", origin: conversation, created_at: at, updated_at: at };
    const admission = { current: false };
    const onBusyChange = vi.fn();

    act(() => root.render(
      <DecisionRow todo={todo} ask={decision} admission={admission} onBusyChange={onBusyChange} />,
    ));

    openWrite();
    const input1 = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(input1, "Round 1 reply");
      input1.dispatchEvent(new Event("input", { bubbles: true }));
    });
    act(() => host.querySelector<HTMLButtonElement>('[data-decision-reply] button[type="submit"]')!.click());
    expect(admission.current).toBe(true);
    expect(onBusyChange).toHaveBeenLastCalledWith(true);

    // Switch ask round on the same DecisionRow without re-keying DecisionRow.
    act(() => root.render(
      <DecisionRow todo={todo} ask={{ ...decision, asked_at: AT_2 }} admission={admission} onBusyChange={onBusyChange} />,
    ));

    expect(admission.current).toBe(false);
    expect(onBusyChange).toHaveBeenLastCalledWith(false);
    const buttons2 = [...host.querySelectorAll<HTMLElement>("[data-decision-option]")].map((s) => s.closest("button")!);
    expect(buttons2.every((b) => !b.disabled)).toBe(true);
    openWrite(); // a new round folds the custom answer again (#23364)
    const input2 = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    expect(input2.disabled).toBe(false);
    expect(input2.readOnly).toBe(false);
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(input2, "Round 2 reply");
      input2.dispatchEvent(new Event("input", { bubbles: true }));
    });
    act(() => host.querySelector<HTMLButtonElement>('[data-decision-reply] button[type="submit"]')!.click());
    expect(resolvers).toHaveLength(2);
    expect(admission.current).toBe(true);
  });

  it("falls back to todo:decision@<asked_at> when origin and view are absent on a todo_asks-capable hub", async () => {
    await mount();
    Object.assign(getState() as unknown as Record<string, unknown>, { features: ["todo_asks"] });
    await act(async () => putTodo({ ...todo, origin: undefined, view: undefined }));
    openWrite();
    const input = row().querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    expect(input).not.toBeNull();
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(input, "Use the fallback route.");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => row().querySelector<HTMLButtonElement>('[data-decision-reply] button[type="submit"]')!.click());
    expect(posts).toEqual([{
      path: `/api/v1/todos/${todo.id}/asks/${encodeURIComponent(`todo:decision@${at}`)}/answer`,
      body: { text: "Use the fallback route." },
    }]);
    expect(row().querySelector("[data-decision-done]")?.textContent).toBe(t("assistant-decisionrow.answer_recorded"));
  });

  it("says it went back to Persona while a decision answered with a fixed response still waits", async () => {
    ask = { ...decision, response: "explain_first", default: "never", deadline: undefined };
    await mount();
    const row = host.querySelector("[data-decision-row]")!;
    expect(row.querySelector("[data-decision-response]")?.textContent).toBe(t("assistant-decisionrow.responded"));
    expect(row.querySelector("[data-decision-option]")).not.toBeNull(); // the options can still be chosen
  });

  it("defers only this decision round without writing or completing the task", async () => {
    await mount();
    openMenu();
    expect(menuRows().slice(0, 3).map((r) => r.textContent)).toEqual([
      t("assistant-task-actions.later") + t("assistant-task-actions.later_detail"),
      t("assistant-task-actions.dismiss_draft") + t("assistant-task-actions.dismiss_decision_detail"),
      t("assistant-decisionrow.ask_in_main_chat") + t("assistant-decisionrow.ask_in_main_detail"),
    ]);
    { const press = aside(0); act(() => press.click()); }
    expect(row()).toBeNull();
    expect(posts).toEqual([]);
    const next = "2026-11-11T08:00:00Z";
    await act(async () => putTodo({ ...todo, supervision: { ...todo.supervision!, reviews: [{ at: next, verdict: "needs_user" }] }, decision_review: { review_at: next }, ask: { ...decision, asked_at: next } }));
    expect(row()).not.toBeNull();
  });

  it("dismisses the exact review, never accepts an option or completes the task", async () => {
    await mount();
    const firstOption = optionButtons()[0];
    const dismissRow = aside(1);
    const laterRow = aside(0);
    await act(async () => { dismissRow.click(); firstOption.click(); laterRow.click(); });
    expect(posts).toEqual([{ path: expect.stringContaining("/todos/decision-task/decision-dismiss"), body: { review_at: at } }]);
    expect(row()).toBeNull();
    expect(todo.done_at).toBeUndefined();
    expect(todo.ask).toEqual(decision);
    expect(todo.supervision?.state).toBe("needs_user");
  });

  it("keeps dismiss and later on a legacy review without inventing acceptance options", async () => {
    ask = undefined;
    await mount();
    expect(row().querySelector("[data-decision-legacy]")?.textContent).toContain("release approval is still needed");
    expect(row().querySelector("[data-decision-option]")).toBeNull();
    expect(row().textContent).toContain(t("assistant-decisionrow.missing_options"));
    { const press = aside(1); await act(async () => press.click()); } // a review without options keeps its buttons
    expect(posts).toEqual([{ path: expect.stringContaining("/decision-dismiss"), body: { review_at: at } }]);
    expect(row()).toBeNull();
  });

  it("does not let a stale dismissal projection hide a newly pushed review", async () => {
    await mount();
    { const press = aside(1); await act(async () => press.click()); }
    const next = "2026-11-11T09:00:00Z";
    await act(async () => putTodo({ ...todo, supervision: { ...todo.supervision!, reviews: [{ at: next, verdict: "needs_user" }] }, ask: { ...decision, asked_at: next } }));
    // a new round of the same task asks folded again (#5569)
    expect(row()).not.toBeNull();
    expect(row().querySelector("[data-decision-option]")).toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('button[data-needs-row="task:decision-task"]')?.click());
    expect(row().querySelector("[data-decision-option]")).not.toBeNull();
  });

  it("allows retry after dismiss fails and blocks dismissal after option acceptance starts", async () => {
    status = 503;
    await mount();
    { const press = aside(1); await act(async () => press.click()); }
    expect(row()).not.toBeNull();
    expect(aside(1).disabled).toBe(false);
    status = 200;
    const dismiss = aside(1);
    await act(async () => { optionButtons()[0].click(); dismiss.click(); });
    expect(posts.map((p) => p.path.split("/").at(-1))).toEqual(["decision-dismiss", "accept"]);
  });

  it.each(["legacy", "structured"])("optimistically hides an interrupted %s review through stale reads, confirmation, refresh and Undo", async (kind) => {
    if (kind === "legacy") ask = undefined;
    turnError = true;
    await mount();
    const toast = vi.spyOn(atoms, "toast");
    let finish!: () => void;
    postGate = new Promise<void>((resolve) => { finish = resolve; });
    const deferredKey = decisionLaterKey(todo);
    { const press = aside(1); act(() => press.click()); }
    expect(row()).toBeNull();
    expect(getFeedState().later[deferredKey]).toBe(true);
    await act(async () => refreshTodos());
    expect(row()).toBeNull();
    await act(async () => { finish(); await Promise.resolve(); });
    expect(getFeedState().later[deferredKey]).toBeFalsy();
    expect(row()).toBeNull();
    await act(async () => refreshTodos());
    expect(row()).toBeNull();
    expect(todo.done_at).toBeUndefined();
    const undo = toast.mock.calls.find(([text]) => text === t("assistant-decisionrow.dismissed"))?.[2];
    expect(undo).toBeDefined();
    await act(async () => undo!.run());
    expect(row()).not.toBeNull();
    expect(posts.map((p) => p.path.split("/").at(-1))).toEqual(["decision-dismiss", "decision-undo-dismiss"]);
    toast.mockRestore();
  });

  it.each(["legacy", "structured"])("restores an optimistically hidden interrupted %s review only on failure", async (kind) => {
    if (kind === "legacy") ask = undefined;
    turnError = true;
    await mount();
    const toast = vi.spyOn(atoms, "toast");
    let finish!: () => void;
    postGate = new Promise<void>((resolve) => { finish = resolve; });
    const deferredKey = decisionLaterKey(todo);
    { const press = aside(1); act(() => press.click()); }
    expect(row()).toBeNull();
    status = 503;
    await act(async () => { finish(); await Promise.resolve(); });
    expect(row()).not.toBeNull();
    expect(getFeedState().later[deferredKey]).toBeFalsy();
    expect(aside(1).disabled).toBe(false);
    expect(toast).toHaveBeenCalledWith(expect.stringContaining("The computer is offline"), "error");
    status = 200;
    { const press = aside(1); await act(async () => press.click()); }
    expect(row()).toBeNull();
    expect(posts).toHaveLength(2);
    toast.mockRestore();
  });

  it.each(["legacy", "structured"])("Later also hides an interrupted %s review, but not a new round", async (kind) => {
    if (kind === "legacy") ask = undefined;
    turnError = true;
    await mount();
    { const press = aside(0); act(() => press.click()); }
    expect(row()).toBeNull();
    await act(async () => refreshTodos());
    expect(row()).toBeNull();
    expect(posts).toEqual([]);
    const next = "2026-11-11T08:00:00.123456789Z";
    await act(async () => putTodo({ ...todo, supervision: { ...todo.supervision!, reviews: [{ at: next, verdict: "needs_user" }] }, decision_review: { review_at: next }, ask: ask && { ...ask, asked_at: next } }));
    expect(row()).not.toBeNull();
  });

  it("keeps a successful dismissal hidden even if its follow-up list read fails", async () => {
    turnError = true;
    await mount();
    listStatus = 503;
    { const press = aside(1); await act(async () => press.click()); }
    expect(row()).toBeNull();
    expect(getFeedState().later[decisionLaterKey(todo)]).toBeFalsy();
  });

  it("keeps real Agent input visible and finishes loading after dismissal succeeds", async () => {
    needsInput = true;
    await mount();
    { const press = aside(1); await act(async () => press.click()); }
    expect(row()).not.toBeNull();
    const dismiss = aside(1);
    expect(dismiss.disabled).toBe(false);
    expect(dismiss.querySelector("[role=status]")).toBeNull(); // no spinner left on Don't handle
  });

  it("leaves an ask without options as it was: one Take button, no decision row", async () => {
    ask = { outcome: "decide", verdict: decision.verdict, recommend: "10% first", asked_at: at };
    await mount();
    expect(row().querySelector("[data-decision-row]")).toBeNull();
    expect(row().querySelector('[data-brief-row="accept"]')).not.toBeNull();
    expect(row().textContent).toContain(t("assistant-brief.take"));
    expect(row().querySelector("[data-decision-option]")).toBeNull();
  });

  it.each([
    { name: "GitHub PR", url: "https://github.com/nwverse/persona/pull/14659", label: "PR #14659" },
    { name: "GitLab MR", url: "https://gitlab.example.com/team/app/-/merge_requests/1468", label: "MR !1468" },
    { name: "GitHub Issue", url: "https://github.com/nwverse/persona/issues/14659", label: "Issue #14659" },
    { name: "generic external URL (never its host, #23243)", url: "https://docs.example.com/specs/rollout", label: t("assistant-decisionrow.open_link") },
  ])("renders a concise external evidence link for $name", async ({ url, label }) => {
    ask = { ...decision, link: url };
    await mount();
    const link = row().querySelector<HTMLAnchorElement>('[data-decision-link="external"]')!;
    expect(link).not.toBeNull();
    expect(link.href).toBe(url);
    expect(link.target).toBe("_blank");
    expect(link.rel).toBe("noopener noreferrer");
    expect(link.title).toBe(url);
    expect(link.textContent).toBe(label);
    expect(link.getAttribute("aria-label")).toBe(t("assistant-decisionrow.open_link_aria", { label }));
  });

  it("navigates safely in-app for a same-origin Persona link without answering the decision", async () => {
    const internal = `${location.origin}/s/demo/worker?view=chat`;
    ask = { ...decision, link: internal };
    await mount();
    const link = row().querySelector<HTMLAnchorElement>('[data-decision-link="internal"]')!;
    expect(link).not.toBeNull();
    expect(link.target).toBe("");
    expect(link.rel).toBe("");
    expect(link.textContent).toBe(t("assistant-decisionrow.open_link"));
    act(() => link.click());
    expect(opened()).toBe("/s/demo/worker?view=chat");
    expect(posts).toHaveLength(0);
  });

  it.each([
    { name: "same-origin self-link", url: `${location.origin}/todos/decision-task` },
    { name: "self-link with trailing slash", url: "https://hub.example.com/todos/decision-task/" },
    { name: "javascript scheme", url: "javascript:alert(1)" },
    { name: "data scheme", url: "data:text/html,hi" },
    { name: "non-URL text", url: "not-a-valid-url" },
  ])("omits invalid or redundant self-link: $name", async ({ url }) => {
    ask = { ...decision, link: url };
    await mount();
    expect(row().querySelector("[data-decision-link]")).toBeNull();
  });

  it("shows Details when the question is cut or there is a background, and never cuts what an option leads to", async () => {
    const longQuestion = "Line 1: " + "a".repeat(160) + "\n\nLine 2: " + "b".repeat(160);
    ask = {
      ...decision,
      question: longQuestion,
      background: "Long background ".repeat(20),
      options: [
        { label: "Ship now", leads_to: "Detailed consequence ".repeat(20) },
        { label: "Hold", leads_to: "Waits for another review cycle." },
      ],
    };
    const origScrollHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollHeight");
    const origClientHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
    Object.defineProperty(HTMLElement.prototype, "scrollHeight", {
      configurable: true,
      get() {
        return this.hasAttribute("data-decision-question") ? 180 : 40;
      },
    });
    Object.defineProperty(HTMLElement.prototype, "clientHeight", {
      configurable: true,
      get() {
        return this.hasAttribute("data-decision-question") ? 80 : 40;
      },
    });
    try {
      await mount();
      const questionEl = row().querySelector<HTMLElement>("[data-decision-question]")!;
      const leadsEl = row().querySelector<HTMLElement>("[data-decision-leads]")!;
      const toggle = row().querySelector<HTMLButtonElement>('[data-testid="decision-expand"]')!;
      expect(toggle).not.toBeNull();
      expect(toggle.getAttribute("aria-expanded")).toBe("false");
      expect(toggle.textContent).toBe(t("ui-disclosure.details"));
      expect(questionEl.className).toContain("line-clamp-2");
      expect(row().querySelector("[data-decision-background]")).toBeNull();
      expect(leadsEl.className).not.toContain("line-clamp"); // an effect wraps whole, never with an ellipsis

      act(() => toggle.click());
      expect(toggle.getAttribute("aria-expanded")).toBe("true");
      expect(toggle.textContent).toBe(t("ui-disclosure.hide"));
      expect(questionEl.className).not.toContain("line-clamp-2");
      expect(row().querySelector("[data-decision-background]")!.className).not.toContain("line-clamp");

      act(() => toggle.click());
      expect(toggle.getAttribute("aria-expanded")).toBe("false");
      expect(questionEl.className).toContain("line-clamp-2");
      expect(posts).toHaveLength(0);
    } finally {
      if (origScrollHeight) Object.defineProperty(HTMLElement.prototype, "scrollHeight", origScrollHeight);
      else delete (HTMLElement.prototype as { scrollHeight?: number }).scrollHeight;
      if (origClientHeight) Object.defineProperty(HTMLElement.prototype, "clientHeight", origClientHeight);
      else delete (HTMLElement.prototype as { clientHeight?: number }).clientHeight;
    }
  });
});


it("shows every evidence link on a decision row (#22595)", async () => {
  ask = { ...decision, ...{ links: [
    { label: "Preview", url: "https://example.com/preview" },
    { label: "Report", url: "https://example.com/report" },
  ] } };
  await mount();
  expect([...host.querySelectorAll<HTMLAnchorElement>("a[data-decision-link]")].map(a => a.href)).toEqual([
    "https://example.com/preview", "https://example.com/report",
  ]);
});

it("shows the lazy Second Opinion entry point only when module.second-opinion is enabled", async () => {
  ask = decision;
  await mount();
  expect(host.querySelector("[data-decision-second-opinion]")).toBeNull();

  act(() => {
    Object.assign(getState(), { features: ["module.second-opinion"] });
    root.render(<DecisionRow todo={todo} ask={decision} />);
  });
  expect(host.querySelector("[data-decision-second-opinion]")).not.toBeNull();
});
