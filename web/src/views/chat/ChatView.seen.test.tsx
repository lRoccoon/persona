// @vitest-environment jsdom
// An agent's chat on screen is seen (lib/store.ts viewSession): opened, it registers; closed or switched, it lets go.
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { withQuoteBlock } from "../../lib/drafts";
import type { Item, Session } from "../../lib/types";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  HTMLElement.prototype.scrollTo = () => {};
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

const captured = vi.hoisted(() => ({
  main: false,
  session: { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "done", state: "unread" } as Session,
  send: undefined as undefined | ((out: { text: string; images: [] }) => Promise<boolean>),
  views: [] as string[],
  released: [] as string[],
}));

vi.mock("./Composer", async (importOriginal) => ({ ...await importOriginal<typeof import("./Composer")>(), Composer: ({ onSend }: { onSend: NonNullable<typeof captured.send> }) => { captured.send = onSend; return null; } }));
const transcript = vi.hoisted(() => ({ items: [] as Item[], firstRead: false, loading: false, error: "", hasMore: false, streaming: "" }));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../../lib/store", async (importOriginal) => {
  const store = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...store,
    getSession: () => captured.session,
    useStore: <T,>(select: (s: ReturnType<typeof store.getState>) => T) => {
      const state = store.getState();
      return select({ ...state, assistant: captured.main ? { ...state.assistant, main: "c1" } as typeof state.assistant : state.assistant, sessions: { hub: [captured.session] } });
    },
    viewSession: (mid: string, sid: string) => {
      captured.views.push(`${mid}/${sid}`);
      return () => captured.released.push(`${mid}/${sid}`);
    },
  };
});
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../../lib/router", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/router")>(),
  useRoute: () => ({ name: "session", mid: "hub", id: "c1" }),
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
vi.mock("../assistant/AssistantChat", () => ({
  AssistantFace: () => null,
  CompactionStrip: () => null,
  useAssistantMenu: () => ({ items: [], dialogs: null }),
}));
vi.mock("../assistant/Tasks", () => ({
  DayLine: () => null,
  FeedLineView: () => null,
  QuickResultCard: () => null,
  RouteChip: () => null,
  AssistantActionBar: () => null,
}));

const { ChatView } = await import("./ChatView");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  captured.main = false;
  transcript.items = [];
  transcript.firstRead = false;
  captured.send = undefined;
  captured.views = [];
  captured.released = [];
  localStorage.clear();
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}", { status: 200 }))));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

it("reconciles an identity-preserving owner replay after an empty main-chat supervision turn", async () => {
  captured.main = true;
  transcript.firstRead = true;
  captured.session = { machine_id: "hub", session_id: "c1", title: "Main", cwd: "/code", state: "working", status: "working", background_working: true };
  const at = Date.now() - 120_000;
  const supervision: Item[] = [
    { id: "supervision#0", seq: 1, role: "user", kind: "text", text: "Review a synthetic task", injected: { kind: "system", state: "supervise", line: "Review a synthetic task" }, ts: new Date(at).toISOString() },
    { id: "supervision-work#0", seq: 2, role: "assistant", kind: "thinking", text: "Checking a task", ts: new Date(at + 13_000).toISOString() },
  ];
  transcript.items = supervision;
  const render = () => root.render(<StrictMode><ChatView mid="hub" sid="c1" assistant /></StrictMode>);
  const text = withQuoteBlock([{ text: "A selected passage", comment: { body: "Check this passage" } }], "");
  await act(async () => render());
  await act(async () => { expect(await captured.send!({ text, images: [] })).toBe(true); });
  const request = vi.mocked(fetch).mock.calls.find(([url]) => String(url).endsWith("/messages"));
  const id = JSON.parse(request![1]!.body as string).client_msg_id as string;
  const bubbles = () => [...host.querySelectorAll("[data-user-bubble]")].filter((el) => el.querySelector("[data-sent-comment-rows]"));
  await act(async () => { await vi.dynamicImportSettled(); });
  expect(bubbles()).toHaveLength(1);

  captured.session = { ...captured.session, queued: [text] };
  await act(async () => render());
  expect(bubbles()).toHaveLength(1);

  // Exercise the identity-preserving replay hypothesis after a main-chat supervision turn settles without
  // final prose. This fixture does not establish the reported incident's record or client identities.
  captured.session = { ...captured.session, state: "unread", status: "done", background_working: false, queued: [],
    state_since: new Date(at + 26_000).toISOString(), updated_at: new Date(at + 26_000).toISOString() };
  const first: Item = { id: "first-owner-record#0", seq: 3, role: "user", kind: "text", text, client_msg_id: id, ts: new Date(at + 13_000).toISOString() };
  transcript.items = [...supervision, first,
    { id: "owner-work#0", seq: 4, role: "assistant", kind: "thinking", text: "Inspecting the quoted passage", ts: new Date(at + 26_000).toISOString() },
  ];
  await act(async () => render());
  await act(async () => { await vi.dynamicImportSettled(); });
  expect(bubbles()).toHaveLength(1);
  expect(host.textContent).toContain("未返回正文");
  expect(host.textContent).toMatch(/已工作\s*13\s*秒/);

  captured.session = { ...captured.session, state: "working", status: "working" };
  transcript.items = [...transcript.items, { ...first, id: "resumed-owner-record#0", seq: 5 }];
  await act(async () => render());
  expect(bubbles()).toHaveLength(1);
  expect(bubbles()[0].getAttribute("data-items")).toBe("resumed-owner-record#0");
  expect(host.textContent).not.toContain("未返回正文");

  transcript.items = [...transcript.items, { id: "owner-answer#0", seq: 6, role: "assistant", kind: "text", text: "Passage checked" }];
  captured.session = { ...captured.session, state: "unread", status: "done" };
  await act(async () => render());
  expect(bubbles()).toHaveLength(1);
  expect(host.textContent).toContain("Passage checked");
});
it("settles one main-chat owner record when its send identity is corrected", async () => {
  captured.main = true;
  transcript.firstRead = true;
  captured.session = { machine_id: "hub", session_id: "c1", title: "Main", cwd: "/code", state: "working", status: "working", background_working: true };
  const text = withQuoteBlock([{ text: "A shared passage", comment: { body: "Verify the deployed result" } }], "");
  const render = () => root.render(<StrictMode><ChatView mid="hub" sid="c1" assistant /></StrictMode>);
  await act(async () => render());
  await act(async () => { expect(await captured.send!({ text, images: [] })).toBe(true); });
  const request = vi.mocked(fetch).mock.calls.find(([url]) => String(url).endsWith("/messages"));
  const id = JSON.parse(request![1]!.body as string).client_msg_id as string;
  const at = Date.now() - 120_000;
  const owner: Item = { id: "single-owner-record#0", seq: 1, role: "user", kind: "text", text, client_msg_id: "older-unmatched-comment", ts: new Date(at).toISOString() };
  transcript.items = [owner, { id: "owner-work#0", seq: 2, role: "assistant", kind: "thinking", text: "Checking", ts: new Date(at + 13_000).toISOString() }];
  const bubbles = () => [...host.querySelectorAll("[data-user-bubble]")].filter((el) => el.querySelector("[data-sent-comment-rows]"));
  await act(async () => render());
  await act(async () => { await vi.dynamicImportSettled(); });
  // A different authoritative send ID cannot settle this send by equal words.
  // One canonical record plus its unmatched optimistic copy reproduces two rows.
  expect(bubbles()).toHaveLength(2);
  expect(host.textContent).toContain("未返回正文");
  expect(host.textContent).toMatch(/已工作\s*13\s*秒/);
  expect(bubbles().filter((el) => el.getAttribute("data-items") === owner.id)).toHaveLength(1);
  transcript.items = [{ ...owner, client_msg_id: id }, transcript.items[1]];
  await act(async () => render());
  expect(bubbles()).toHaveLength(1);
  expect(bubbles()[0].getAttribute("data-items")).toBe(owner.id);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("an agent's chat on screen", () => {
  it("is viewed while it is shown, and let go when another one opens", () => {
    act(() => root.render(<ChatView mid="hub" sid="c1" inPage />));
    expect(captured.views).toEqual(["hub/c1"]);
    act(() => root.render(<ChatView mid="hub" sid="c2" inPage />));
    expect(captured.released).toEqual(["hub/c1"]);
    expect(captured.views).toEqual(["hub/c1", "hub/c2"]);
  });

  it("is not viewed again on every push (a state change is the store's to follow)", () => {
    act(() => root.render(<ChatView mid="hub" sid="c1" inPage />));
    captured.session = { ...captured.session, state: "working", status: "working" };
    act(() => root.render(<ChatView mid="hub" sid="c1" inPage />));
    captured.session = { ...captured.session, state: "unread", status: "done" };
    act(() => root.render(<ChatView mid="hub" sid="c1" inPage />));
    expect(captured.views).toEqual(["hub/c1"]);
  });
});

it("removes the sending bubble when its transcript echo arrives under StrictMode", async () => {
  const text = "Example message for StrictMode";
  const render = () => root.render(<StrictMode><ChatView mid="hub" sid="c1" inPage /></StrictMode>);
  await act(async () => render());
  await act(async () => { expect(await captured.send!({ text, images: [] })).toBe(true); });
  expect(host.querySelectorAll("[data-user-bubble]:not([data-items])")).toHaveLength(1);
  expect(host.querySelector("[data-user-bubble]")?.textContent).toContain(text);

  transcript.items = [{ id: "echo-1", seq: 1, role: "user", kind: "text", text, ts: new Date().toISOString() } as Item];
  await act(async () => render());
  expect(host.querySelectorAll("[data-user-bubble]:not([data-items])")).toHaveLength(0);
  expect(host.querySelectorAll("[data-user-bubble]")).toHaveLength(1);
  expect(host.querySelector('[data-user-bubble][data-items="echo-1"]')?.textContent).toContain(text);
});

it.each([false, true])("settles a five-comment reply before dense supervision pushes it past four segments (tagged: %s)", async (tagged) => {
  const text = withQuoteBlock(Array.from({ length: 5 }, (_, i) => ({ text: `Synthetic quote ${i + 1}`, comment: { body: `Synthetic note ${i + 1}` } })), "Apply the reviewed changes");
  captured.session = { ...captured.session, state: "working", status: "working" };
  const render = () => root.render(<StrictMode><ChatView mid="hub" sid="c1" assistant /></StrictMode>);
  await act(async () => render());
  await act(async () => { expect(await captured.send!({ text, images: [] })).toBe(true); });
  const request = vi.mocked(fetch).mock.calls.find(([url]) => String(url).endsWith("/messages"));
  expect(request).toBeDefined();
  const id = JSON.parse(request![1]!.body as string).client_msg_id as string;
  transcript.items = [
    { id: "quoted#0", seq: 1, role: "user", kind: "text", text, queued: true, ts: new Date().toISOString(), ...(tagged ? { client_msg_id: id } : {}) },
    { id: "reply#0", seq: 2, role: "assistant", kind: "text", text: "Applied the changes" },
    ...Array.from({ length: 7 }, (_, i): Item => ({ id: `supervise-${i}#0`, seq: i + 3, role: "user", kind: "text", text: "Review a synthetic task", injected: { kind: "system", state: "supervise", line: "Review a synthetic task" } })),
  ];
  await act(async () => render());
  captured.session = { ...captured.session, state: "unread", status: "done" };
  await act(async () => render());
  expect(host.querySelectorAll("[data-user-bubble]:not([data-items])")).toHaveLength(0);
  expect(host.querySelectorAll('[data-user-bubble][data-items="quoted#0"]')).toHaveLength(1);
  const chip = host.querySelector<HTMLButtonElement>('[data-items="quoted#0"] [data-sent-comments-chip]')!;
  expect(chip).not.toBeNull();
  await act(async () => { chip.click(); });
  await vi.waitFor(() => expect(document.querySelector("[data-sent-comments-popover]")).not.toBeNull());
  const comments = document.querySelector("[data-sent-comments-popover]")!;
  expect(comments.querySelectorAll("[data-comment-block]")).toHaveLength(5);
  expect(comments.textContent?.match(/Synthetic quote [1-5]/g)).toHaveLength(5);
  await act(async () => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
  expect(host.textContent).not.toContain("未返回正文");
});

it("keeps immediate feedback when repeating the last untagged message before its new echo arrives", async () => {
  const text = "Continue";
  transcript.items = [{ id: "older#0", seq: 1, role: "user", kind: "text", text, ts: new Date().toISOString() }];
  captured.session = { ...captured.session, state: "unread", status: "done" };
  const render = () => root.render(<ChatView mid="hub" sid="c1" inPage />);
  await act(async () => render());
  await act(async () => { expect(await captured.send!({ text, images: [] })).toBe(true); });
  expect(host.querySelectorAll("[data-user-bubble]:not([data-items])")).toHaveLength(1);
  transcript.items = [...transcript.items, { id: "newer#0", seq: 2, role: "user", kind: "text", text, ts: new Date().toISOString() }];
  await act(async () => render());
  expect(host.querySelectorAll("[data-user-bubble]:not([data-items])")).toHaveLength(0);
});

it.each([false, true])("renders a replayed quote-only input once, with or without a local send (local: %s)", async (local) => {
  const text = withQuoteBlock([{ text: "A selected passage", comment: { body: "Review this passage" } }], "");
  captured.session = { ...captured.session, state: "working", status: "working" };
  const render = () => root.render(<StrictMode><ChatView mid="hub" sid="c1" assistant /></StrictMode>);
  await act(async () => render());
  let id = "sent-from-another-client";
  if (local) {
    await act(async () => { expect(await captured.send!({ text, images: [] })).toBe(true); });
    const request = vi.mocked(fetch).mock.calls.find(([url]) => String(url).endsWith("/messages"));
    id = JSON.parse(request![1]!.body as string).client_msg_id as string;
  }
  transcript.items = [
    { id: "first-record#0", seq: 1, role: "user", kind: "text", text, queued: true, client_msg_id: id },
    { id: "work#0", seq: 2, role: "assistant", kind: "thinking", text: "Reviewing the passage" },
    { id: "replayed-record#0", seq: 3, role: "user", kind: "text", text, client_msg_id: id },
  ];
  await act(async () => render());
  expect(host.querySelectorAll("[data-user-bubble]")).toHaveLength(1);
  expect(host.querySelector('[data-user-bubble][data-items="replayed-record#0"]')).not.toBeNull();
  expect(host.textContent).not.toContain("未返回正文");

  transcript.items = [...transcript.items, { id: "answer#0", seq: 4, role: "assistant", kind: "text", text: "Passage reviewed" }];
  captured.session = { ...captured.session, state: "unread", status: "done" };
  await act(async () => render());
  expect(host.querySelectorAll("[data-user-bubble]")).toHaveLength(1);
  expect(host.textContent).toContain("Passage reviewed");
  expect(host.textContent).not.toContain("未返回正文");
});
