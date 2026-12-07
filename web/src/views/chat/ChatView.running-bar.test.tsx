// @vitest-environment jsdom
// While the main Persona conversation runs a foreground turn, its state is said in exactly one place for the whole turn:
// the message stream (sending/preparing feedback, then the live work line). The dock's running status bar never repeats
// it, including across transcript loads and state pushes; it returns only for work that outlives the turn (background
// workflow / subagent / wait / working command). Agent chats keep the full dock bar (#6230, rework after live verification).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AssistantInfo, Item, Session } from "../../lib/types";
import { initI18n, t } from "../../i18n";

await initI18n("zh-Hans");

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

const captured = vi.hoisted(() => ({
  session: { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "idle", state: "idle" } as Session,
  assistant: undefined as AssistantInfo | undefined,
  conn: "online" as "online" | "connecting" | "offline",
}));
const transcript = vi.hoisted(() => ({ items: [] as Item[], loading: false, error: "", hasMore: false, streaming: "", streamEnded: false, streamEndedThrough: undefined as number | undefined }));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../../lib/store", async (importOriginal) => {
  const store = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...store,
    getSession: () => captured.session,
    useStore: <T,>(select: (s: ReturnType<typeof store.getState>) => T) =>
      select({ ...store.getState(), conn: captured.conn, sessions: { hub: [captured.session] }, ...(captured.assistant && { assistant: captured.assistant }) }),
  };
});
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../../lib/router", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/router")>(), useRoute: () => ({ name: "session", mid: "hub", id: "c1" }) }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const { ChatView } = await import("./ChatView");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  // The first dock bar suspends while its module loads. Timer ticks alone can finish before it renders.
  await act(() => vi.dynamicImportSettled());
  for (let i = 0; i < 6; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const dockBar = () => host.querySelector("[data-running-status]");
const liveWorkLine = () => host.querySelector('[data-work-group="live"]');
const sendFeedback = () => host.querySelector("[data-message-feedback]");
// Activity stays in the stream: receipt feedback, the live work line, then the answer itself while it streams.
const inStreamIndicator = () => liveWorkLine() ?? sendFeedback() ?? host.querySelector('[data-answer="streaming"]');

beforeEach(async () => {
  localStorage.clear();
  const { setOutbox } = await import("../../lib/store");
  for (const key of Object.keys((await import("../../lib/store")).getState().outbox)) setOutbox(key, []);
  transcript.items = [{ id: "u1#0", seq: 1, role: "user", kind: "text", text: "What should I do today?", ts: "2026-11-13T01:00:00Z" }];
  transcript.loading = false;
  transcript.streaming = "";
  transcript.streamEnded = false;
  transcript.streamEndedThrough = undefined;
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } })));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  captured.assistant = undefined;
  host.remove();
  vi.unstubAllGlobals();
});

describe("follow-up delivery while a reply is running", () => {
  const working: Session = {
    machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code",
    agent: "agy", assistant: true, source_kind: "runtime", launcher: "agy", model: "model-a", effort: "medium",
    status: "working", state: "working", capabilities: { send: true, queue_send_now: true },
  };
  const draw = async () => {
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant={captured.session.assistant} />));
    await flush();
  };
  const expectDelivery = (placeholder: string, label: string, title: string) => {
    expect(host.querySelector("textarea")?.placeholder).toBe(placeholder);
    const button = host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]');
    expect(button?.getAttribute("aria-label")).toBe(label);
    expect(button?.title).toBe(title);
  };
  const expectQueue = (placeholder = t("chat-chatview.queue_placeholder")) =>
    expectDelivery(placeholder, t("chat-composer.queue"), t("chat-composer.queue_hint"));
  const expectImmediate = () => expectDelivery("补充消息，立即发送", "立即发送", "立即发送（Enter）");
  const setPreference = (on: boolean) => {
    captured.assistant = { machine_id: "hub", conversations: [], interject_background: on };
  };

  it("switches the Assistant composer between queue and immediate delivery in the open chat", async () => {
    captured.session = working;
    setPreference(false);
    await draw();
    expectQueue();
    setPreference(true);
    await draw();
    expectImmediate();
    setPreference(false);
    await draw();
    expectQueue();
  });

  it.each<[string, Partial<Session>]>([
    ["compaction", { compaction: { state: "running", started_at: "2026-11-13T01:00:01Z" } }],
    ["an approval wait", { status: "blocked", state: "needs_you" }],
    ["an approval before the phase changes", { pending_interactions: 1 }],
    ["a native queued follow-up", { queued: ["Earlier follow-up", "Assistant update"], queued_relayed: 1 }],
    ["a new model", { model_pick: { launcher: "agy", model: "model-b" } }],
    ["a new effort", { model_pick: { launcher: "agy", model: "model-a", effort: "high" } }],
    ["a launcher switch", { pending_switch: { launcher: "other" } }],
    ["a pending permission change", { bypass_pending: true }],
    ["a runtime without interjection support", { agent: "other", source_kind: "runtime" }],
  ])("keeps queue delivery during %s with immediate delivery enabled", async (_reason, patch) => {
    captured.session = { ...working, ...patch };
    setPreference(true);
    await draw();
    expectQueue();
  });

  it("keeps the background wait prompt when Antigravity holds its queue", async () => {
    captured.session = { ...working, background_waiting: true };
    setPreference(true);
    await draw();
    expectQueue(t("chat-chatview.queue_placeholder_background"));
  });

  it("sends immediately on native Claude and queues when it is on the Agent SDK", async () => {
    captured.session = { ...working, agent: "claude", source_kind: undefined, launcher: "claude" };
    setPreference(true);
    await draw();
    expectImmediate();
    captured.session = { ...captured.session, runtime: "agentsdk" };
    await draw();
    expectQueue();
  });

  it("keeps a different Assistant manager's preference out of this conversation", async () => {
    captured.session = { ...working, manager: "work" };
    captured.assistant = { manager: "assistant", machine_id: "hub", conversations: [], interject_background: true };
    await draw();
    expectQueue();
  });

  it("sends immediately on direct Codex peers and queues on Codex peers with a queue", async () => {
    setPreference(false);
    captured.session = { ...working, assistant: false, agent: "codex", source_kind: "codex_app_server", capabilities: { send: true } };
    await draw();
    expectImmediate();
    captured.session = { ...captured.session, capabilities: { send: true, queue_send_now: true } };
    await draw();
    expectQueue();
  });
});

describe("the Persona conversation says its foreground turn exactly once (#6230)", () => {
  it.each([true, false])("shows one compaction status with queued input and relays (Assistant route: %s)", async (assistant) => {
    captured.session = {
      machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code",
      state: "working", status: "working", assistant: true,
      capabilities: { send: true, interrupt: false },
      compaction: { state: "running", started_at: "2026-11-13T01:00:01Z" },
      // i18n-ignore: match the hub's relay prefix.
      queued: ["Owner's next request", "来自「Example chat」：Background update"],
      queued_relayed: 1,
      undelivered: [{
        id: "waiting", text: "Waiting for delivery", at: "2026-11-13T01:00:02Z",
        state: "waiting", reason: "queued", error: "Will send after the current reply",
      }],
    };
    const render = () => act(() => root.render(<ChatView mid="hub" sid="c1" assistant={assistant} />));
    render();
    await flush();

    const compaction = [...host.querySelectorAll('[role="status"]')].filter(el => el.textContent === t("assistant-assistantchat.compacting"));
    expect(compaction).toHaveLength(1);
    expect(compaction[0].classList.contains("shadow-card")).toBe(false);
    expect(inStreamIndicator()).toBeNull();
    expect(host.textContent).not.toContain(t("chat-empty-response.no_response"));
    expect(dockBar()).toBeNull();
    expect(host.querySelector("[data-queue-header], [data-delivery-banner]")).toBeNull();
    expect(host.querySelector("[data-queue-row]")?.textContent).toContain("Owner's next request");
    const relay = host.querySelector<HTMLButtonElement>("[data-queue-relayed-summary]")!;
    expect(relay.getAttribute("aria-expanded")).toBe("false");
    expect(relay.querySelector("[data-queue-relayed-when]")).toBeNull();
    act(() => relay.click());
    expect(host.querySelector("[data-queue-relayed-list]")?.textContent).toContain("Background update");

    const footnote = host.querySelector('[data-undelivered="waiting"] [role="status"] span');
    expect(footnote?.classList.contains("text-ink-2")).toBe(true);
    expect(footnote?.textContent).toBe(t("chat-undeliveredbubbles.queued_default"));
    expect(host.querySelector("textarea")?.placeholder).toBe("补充消息，排队发送");
    expect(host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')?.title).toBe("排队发送（Enter）");

    transcript.streaming = "An actual streamed reply";
    render();
    await flush();
    expect(host.querySelector('[data-answer="streaming"]')?.textContent).toContain(transcript.streaming);
  });

  it("closes the task tray before Escape can interrupt a foreground turn", async () => {
    captured.session = { ...captured.session, status: "working", state: "working", capabilities: { send: true, interrupt: true } };
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    const entry = host.querySelector<HTMLButtonElement>('[data-tray-entry="needs"]')!;
    const composer = host.querySelector<HTMLElement>("[data-composer-input]")!;
    const escape = (target: EventTarget, repeat = false) => target.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true, repeat }));
    act(() => entry.click());
    await flush();
    act(() => { composer.focus(); escape(composer); });
    expect(entry.getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(entry);
    act(() => { escape(entry, true); });
    expect(vi.mocked(fetch).mock.calls.some(([url]) => String(url).endsWith("/interrupt"))).toBe(false);
  });

  it("hides the dock bar across the whole working turn, keeping one in-stream indicator", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z" } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    expect(liveWorkLine()).not.toBeNull();
    expect(dockBar()).toBeNull();

    // Reloading with cached history keeps the live work line in place and leaves the dock hidden.
    act(() => { transcript.loading = true; root.render(<ChatView mid="hub" sid="c1" assistant />); });
    await flush();
    expect(dockBar()).toBeNull();
    expect(liveWorkLine()).not.toBeNull();
    expect(sendFeedback()).toBeNull();
    expect(host.querySelectorAll('[data-work-group="live"], [data-message-feedback]')).toHaveLength(1);

    // The streamed answer remains visible while the reload is still pending.
    act(() => { transcript.streaming = "The answer so far"; root.render(<ChatView mid="hub" sid="c1" assistant />); });
    await flush();
    expect(dockBar()).toBeNull();
    expect(sendFeedback()).toBeNull();
    expect(host.querySelector('[data-answer="streaming"]')?.textContent).toContain("The answer so far");
    act(() => { transcript.loading = false; transcript.streaming = ""; root.render(<ChatView mid="hub" sid="c1" assistant />); });
    await flush();
    expect(dockBar()).toBeNull();
    expect(liveWorkLine()).not.toBeNull();
  });

  it("shows Processing feedback on a brand-new working Persona conversation before its first transcript item arrives", async () => {
    const { noteSent } = await import("../../lib/outbox");
    transcript.items = [];
    noteSent("hub", "c1", { text: "Inspect the current workspace" });
    captured.session = { machine_id: "hub", session_id: "c1", title: "", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z" } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant starting />));
    await flush();
    expect(dockBar()).toBeNull();
    expect(sendFeedback()?.getAttribute("data-message-feedback")).toBe("processing");
    expect(inStreamIndicator()).not.toBeNull();
  });

  // The sending / awaiting window (an outbox message on its way, before the hub reports working) is covered end to end in
  // ChatView.failure.test.tsx, which drives the real message-send feedback and asserts the dock bar is null while the
  // in-stream "sending"/"processing" feedback is the one indicator.

  it("brings the dock bar back for background-only work the turn leaves behind", async () => {
    // state stays "working" but only background commands wait, so the turn is drawn finished (backgroundOnly): the stream
    // shows only quiet fold rows and the dock bar is allowed again.
    captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", background_waiting: true } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    expect(dockBar()).not.toBeNull();
    act(() => { transcript.loading = true; root.render(<ChatView mid="hub" sid="c1" assistant />); });
    await flush();
    expect(dockBar()).not.toBeNull();
    expect(sendFeedback()).toBeNull();
  });

  it("draws an ended turn with a working background command finished and brings the dock bar back", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", background_working: true,
      background: [{ id: "build", kind: "shell", description: "Build release", command: "make release", started_at: "2026-11-13T01:00:02Z" }] } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    expect(liveWorkLine()).toBeNull();
    expect(dockBar()).not.toBeNull();
    expect(dockBar()?.getAttribute("data-running-background")).toBe("command");
  });

  it("still draws the dock bar throughout in an Agent chat", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z" } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(dockBar()).not.toBeNull();
    act(() => { transcript.loading = true; root.render(<ChatView mid="hub" sid="c1" />); });
    await flush();
    expect(dockBar()).not.toBeNull();
  });

  it("keeps an Agent's existing wait and subagent bars while the answer streams", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", background_working: true, background_waiting: true,
      background: [{ id: "wait", kind: "shell", description: "Wait for CI", command: "gh pr checks --watch", started_at: "2026-11-13T01:00:02Z" }] } as Session;
    transcript.streaming = "The answer so far";
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(liveWorkLine()).not.toBeNull();
    expect(dockBar()?.getAttribute("data-running-background")).toBe("waiting");

    captured.session = { ...captured.session, background_waiting: false,
      subagents: [{ id: "a", session_id: "c1@a", running: true, background: true }] } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(liveWorkLine()).not.toBeNull();
    expect(dockBar()?.getAttribute("data-running-background")).toBe("subtasks");
  });
});

// A Persona conversation opened from the generic agent session route (/s/<mid>/<sid>) mounts ChatView without the
// `assistant` prop; only session.assistant marks it. The foreground turn still says its state once (#6230, follow-up:
// supervisor and other non-main Persona chats showed the line twice on that route).
describe("a Persona conversation on the generic session route says its foreground turn exactly once (#6230)", () => {
  it("hides the dock bar across the whole working turn without the assistant prop, keeping one in-stream indicator", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Supervisor", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: true } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(liveWorkLine()).not.toBeNull();
    expect(dockBar()).toBeNull();

    // The generic route still uses the cached work line during a reload.
    act(() => { transcript.loading = true; root.render(<ChatView mid="hub" sid="c1" />); });
    await flush();
    expect(dockBar()).toBeNull();
    expect(liveWorkLine()).not.toBeNull();
    expect(sendFeedback()).toBeNull();
    expect(host.querySelectorAll('[data-work-group="live"], [data-message-feedback]')).toHaveLength(1);

    // An empty transcript while loading renders only the single "Loading chat" loader, never a second "Processing…" spinner.
    const cached = transcript.items;
    act(() => { transcript.items = []; root.render(<ChatView mid="hub" sid="c1" />); });
    await flush();
    expect(dockBar()).toBeNull();
    expect(liveWorkLine()).toBeNull();
    expect(sendFeedback()).toBeNull();
    const statuses = [...host.querySelectorAll('[role="status"]')];
    expect(statuses).toHaveLength(1);
    expect(statuses[0]?.textContent).toContain("正在加载对话");
    expect(host.textContent).not.toContain("处理中…");
    act(() => { transcript.items = cached; transcript.loading = false; root.render(<ChatView mid="hub" sid="c1" />); });
    await flush();
    expect(dockBar()).toBeNull();
    expect(liveWorkLine()).not.toBeNull();

    // streaming the answer: still one place, never the dock bar
    act(() => { transcript.streaming = "The answer so far"; root.render(<ChatView mid="hub" sid="c1" />); });
    await flush();
    expect(dockBar()).toBeNull();
    expect(inStreamIndicator()).not.toBeNull();
    act(() => { transcript.streaming = ""; root.render(<ChatView mid="hub" sid="c1" />); });
  });

  it("brings the dock bar back for background-only work on the generic route", async () => {
    // state stays "working" but only a background wait remains, so the turn is drawn finished (backgroundOnly): the
    // stream shows only quiet fold rows and the dock bar is allowed again, keeping background work announced once.
    captured.session = { machine_id: "hub", session_id: "c1", title: "Supervisor", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: true, background_waiting: true } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(dockBar()).not.toBeNull();
  });

  it("keeps the dock bar for a plain Agent session on the generic route even when a session object carries no prop", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Agent", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: false } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(dockBar()).not.toBeNull();
  });
});

describe("Agent chats never render duplicate competing Working… timers (#12380)", () => {
  const workClocks = () => host.querySelectorAll("[data-work-elapsed]");
  const dockClocks = () => host.querySelectorAll("[data-running-elapsed]");

  it("renders only the dock status bar timer before any tool steps arrive after launch handoff", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Agent", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: false } as Session;
    transcript.items = [{ id: "u1#0", seq: 1, role: "user", kind: "text", text: "Fix the bug", ts: "2026-11-13T01:00:00Z" }];
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(dockBar()).not.toBeNull();
    expect(dockClocks()).toHaveLength(1);
    expect(liveWorkLine()).toBeNull();
    expect(workClocks()).toHaveLength(0);
  });

  it("keeps the expandable live work summary when tool steps exist without duplicating foreground verb or elapsed timer", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Agent", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: false } as Session;
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Fix the bug", ts: "2026-11-13T01:00:00Z" },
      { id: "t1#0", seq: 2, role: "assistant", kind: "tool_use", tool_name: "Bash", tool_use_id: "call-1", tool_input: { command: "git status" }, ts: "2026-11-13T01:00:01Z" },
      { id: "t1-r#0", seq: 3, role: "user", kind: "tool_result", tool_use_id: "call-1", text: "clean", ts: "2026-11-13T01:00:02Z" },
    ];
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(dockBar()).not.toBeNull();
    expect(dockBar()?.querySelector("[data-running-verb]")).toBeNull();
    expect(dockClocks()).toHaveLength(0);
    expect(liveWorkLine()?.textContent).toContain("进行中");
    expect(liveWorkLine()?.querySelector<HTMLButtonElement>(":scope > button")?.getAttribute("aria-expanded")).toBe("false");
    expect(workClocks()).toHaveLength(1);
  });

  it("keeps the live work line above batched streamed text in an Agent chat with only one elapsed timer", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Agent", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: false } as Session;
    transcript.items = [{ id: "u1#0", seq: 1, role: "user", kind: "text", text: "Fix the bug", ts: "2026-11-13T01:00:00Z" }];
    transcript.streaming = "Investigating now.";
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(dockBar()).not.toBeNull();
    expect(dockClocks()).toHaveLength(0);
    expect(liveWorkLine()).not.toBeNull();
    expect(workClocks()).toHaveLength(1);
  });

  it("still shows the in-stream elapsed timer in Persona chats where the dock bar is hidden", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Persona", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: true } as Session;
    transcript.items = [{ id: "u1#0", seq: 1, role: "user", kind: "text", text: "What is next?", ts: "2026-11-13T01:00:00Z" }];
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    expect(dockBar()).toBeNull();
    expect(liveWorkLine()).not.toBeNull();
    expect(workClocks()).toHaveLength(1);
  });

  it("renders a single Loading chat spinner when entering a working Assistant chat whose history is still loading", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Persona", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: true } as Session;
    transcript.items = [];
    transcript.loading = true;
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    expect(dockBar()).toBeNull();
    expect(sendFeedback()).toBeNull();
    const loaders = [...host.querySelectorAll('[role="status"]')];
    expect(loaders).toHaveLength(1);
    expect(loaders[0]?.textContent).toContain("正在加载对话");
    expect(host.textContent).not.toContain("处理中…");
  });
});

describe("launch handoff pending message state (#16657)", () => {
  it("renders an accepted launch handoff bubble as sent, shows Processing only before working, and settles on client_msg_id", async () => {
    const { getState, putLaunch } = await import("../../lib/store");
    const launch = {
      id: "local-16657",
      machineId: "hub",
      cwd: "/code",
      launcher: "agy",
      text: "Check the broken view",
      attachments: [],
      phase: "ready" as const,
      session: { machine_id: "hub", session_id: "c1", title: "Agent", cwd: "/code", status: "idle" as const, state: "idle" as const, launcher: "agy" },
      outgoing: { text: "Check the broken view", images: [{ mime: "image/png", data: "iVBORw0KGgo=" }] },
      uploaded: {},
      startOpId: "start-16657",
      startPromptOpId: "start-prompt-16657",
      messageId: "msg-launch-16657",
      handoffAt: Date.now(),
    };
    putLaunch(launch);
    try {
      // Before the hub reports working and before the transcript echoes the first prompt:
      // POST /messages has already succeeded, so the handed-off bubble is "sent" (not dimmed "sending")
      // and the inline feedback says "Processing…" rather than "Sending…".
      captured.session = { machine_id: "hub", session_id: "c1", title: "Agent", cwd: "/code", status: "idle", state: "idle", launcher: "agy" } as Session;
      transcript.items = [];
      act(() => root.render(<ChatView mid="hub" sid="c1" />));
      await flush();
      const bubble = host.querySelector("[data-user-bubble]");
      expect(bubble?.getAttribute("data-send-state")).toBe("sent");
      expect(sendFeedback()?.getAttribute("data-message-feedback")).toBe("processing");

      // Once the session is already working (even before the transcript echoes the prompt):
      // never show a competing "Sending…" spinner underneath the live work state.
      captured.session = { ...captured.session, status: "working", state: "working", state_since: "2026-11-13T01:00:01Z" } as Session;
      act(() => root.render(<ChatView mid="hub" sid="c1" />));
      await flush();
      expect(host.querySelector("[data-user-bubble]")?.getAttribute("data-send-state")).toBe("sent");
      expect(sendFeedback()).toBeNull();

      // Once the transcript item arrives with the matching client_msg_id (even without the attached image in the
      // transcript item), the pending launch bubble settles immediately with no duplicate bubble.
      transcript.items = [{
        id: "u1#0",
        seq: 1,
        role: "user",
        kind: "text",
        text: "Check the broken view",
        client_msg_id: "msg-launch-16657",
        ts: "2026-11-13T01:00:00Z",
      }];
      act(() => root.render(<ChatView mid="hub" sid="c1" />));
      await flush();
      const bubbles = host.querySelectorAll("[data-user-bubble]");
      expect(bubbles).toHaveLength(1);
      expect(bubbles[0]?.hasAttribute("data-send-state")).toBe(false);
      expect(sendFeedback()).toBeNull();
      expect(getState().launches[launch.id]?.outgoing).toBeUndefined();
    } finally {
      putLaunch({ ...launch, phase: "failed", outgoing: undefined, handoffAt: undefined });
    }
  });
});

describe("foreground Stop and Esc are hidden when only background work remains", () => {
  const stopBtn = () => host.querySelector<HTMLButtonElement>(`[data-testid="composer-stop"]`);
  const barInterruptBtn = () => dockBar()?.querySelector<HTMLButtonElement>(`button`);
  const composerInput = () => host.querySelector<HTMLTextAreaElement>("textarea");
  const escapeKey = () => act(() => {
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
  });

  it("hides dock interrupt, composer Stop, queue placeholder, and Esc shortcut during background-only state", async () => {
    const fetchMock = vi.fn(async (_url: string | URL | Request, _init?: RequestInit) => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    vi.stubGlobal("fetch", fetchMock);
    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Agent",
      agent: "agy",
      source_kind: "runtime",
      capabilities: { send: true, interrupt: true },
      cwd: "/code",
      status: "working",
      state: "working",
      state_since: "2026-11-13T01:00:01Z",
      background_working: true,
      background: [{ id: "hub/task-1", kind: "monitor", description: "Timer: 3m", started_at: "2026-11-13T01:00:02Z" }],
    } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();

    expect(dockBar()).not.toBeNull();
    expect(barInterruptBtn()).toBeNull();
    expect(stopBtn()).toBeNull();
    expect(composerInput()?.getAttribute("placeholder")).toBe(t("chat-chatview.agent_placeholder"));

    const callsBefore = fetchMock.mock.calls.length;
    escapeKey();
    await flush();
    expect(fetchMock.mock.calls.slice(callsBefore).some(([url]) => String(url).includes("/interrupt"))).toBe(false);
  });

  it("keeps dock interrupt, composer Stop, queue placeholder, and Esc shortcut during a foreground turn", async () => {
    const fetchMock = vi.fn(async (_url: string | URL | Request, _init?: RequestInit) => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    vi.stubGlobal("fetch", fetchMock);
    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Agent",
      agent: "agy",
      source_kind: "runtime",
      capabilities: { send: true, interrupt: true },
      cwd: "/code",
      status: "working",
      state: "working",
      state_since: "2026-11-13T01:00:01Z",
      background_working: false,
    } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();

    expect(dockBar()).not.toBeNull();
    expect(barInterruptBtn()).not.toBeNull();
    expect(stopBtn()).not.toBeNull();
    expect(composerInput()?.getAttribute("placeholder")).toBe(t("chat-chatview.queue_placeholder"));

    escapeKey();
    await flush();
    expect(fetchMock.mock.calls.some(([url]) => String(url).endsWith("/interrupt"))).toBe(true);
  });

  it("also hides Stop and Esc for background-only runtime agents/workflows where backgroundTurn returns null", async () => {
    const fetchMock = vi.fn(async (_url: string | URL | Request, _init?: RequestInit) => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    vi.stubGlobal("fetch", fetchMock);
    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Agent",
      agent: "agy",
      source_kind: "runtime",
      capabilities: { send: true, interrupt: true },
      cwd: "/code",
      status: "working",
      state: "working",
      state_since: "2026-11-13T01:00:01Z",
      background_working: true,
      background: [{ id: "hub/task-2", kind: "agent", description: "Subagent", started_at: "2026-11-13T01:00:02Z" }],
    } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();

    expect(barInterruptBtn()).toBeNull();
    expect(stopBtn()).toBeNull();
    expect(composerInput()?.getAttribute("placeholder")).toBe(t("chat-chatview.agent_placeholder"));

    const callsBefore = fetchMock.mock.calls.length;
    escapeKey();
    await flush();
    expect(fetchMock.mock.calls.slice(callsBefore).some(([url]) => String(url).includes("/interrupt"))).toBe(false);
  });

  it("clears stopping state immediately when interrupting transitions into background-only work", async () => {
    const fetchMock = vi.fn(async (_url: string | URL | Request, _init?: RequestInit) => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    vi.stubGlobal("fetch", fetchMock);
    const fg = {
      machine_id: "hub",
      session_id: "c1",
      title: "Agent",
      agent: "agy",
      source_kind: "runtime",
      capabilities: { send: true, interrupt: true },
      cwd: "/code",
      status: "working",
      state: "working",
      state_since: "2026-11-13T01:00:01Z",
      background_working: false,
    } as Session;
    captured.session = fg;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();

    act(() => { stopBtn()!.click(); });
    await flush();

    // State remains "working" because background work continues; stopping lock must clear right away.
    captured.session = {
      ...fg,
      background_working: true,
      background: [{ id: "hub/task-2", kind: "agent", description: "Subagent", started_at: "2026-11-13T01:00:02Z" }],
    } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(stopBtn()).toBeNull();

    // Starting another foreground turn sees an enabled Stop button rather than staying disabled for STOP_SETTLE_MS.
    captured.session = fg;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(stopBtn()?.disabled).toBe(false);
  });

  it("does not route new sends into QueuePanel while only background work runs", async () => {
    let resolveSend!: (r: Response) => void;
    const fetchMock = vi.fn(() => new Promise<Response>((res) => { resolveSend = res; }));
    vi.stubGlobal("fetch", fetchMock);
    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Agent",
      agent: "claude",
      capabilities: { send: true, interrupt: true, queue_edit: true },
      cwd: "/code",
      status: "working",
      state: "working",
      state_since: "2026-11-13T01:00:01Z",
      background_working: true,
      background: [{ id: "hub/task-2", kind: "agent", description: "Subagent", started_at: "2026-11-13T01:00:02Z" }],
    } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();

    const box = composerInput()!;
    const setValue = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    act(() => {
      setValue.call(box, "Start next turn");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    act(() => {
      box.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    await flush();

    expect(host.querySelector("[data-queue-panel]")).toBeNull();
    resolveSend(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    await flush();
  });

  it("never shows message feedback alongside a live work group when the echoed turn renders while state is still idle", async () => {
    const { resetMessageFeedback } = await import("../../lib/message-send");
    let resolveSend!: (r: Response) => void;
    let clientMsgId = "";
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input).includes("/messages") && init?.method === "POST") {
        clientMsgId = JSON.parse(String(init.body ?? "{}")).client_msg_id ?? "";
        return new Promise<Response>((res) => { resolveSend = res; });
      }
      return Promise.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    }));
    captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "idle", state: "idle", capabilities: { send: true } } as Session;
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "What should I do today?", ts: "2026-11-13T01:00:00Z" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Ready to help.", ts: "2026-11-13T01:00:00Z" },
    ];
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    const box = composerInput()!;
    const setValue = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    act(() => {
      setValue.call(box, "Also check test coverage");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    act(() => {
      host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-composer.send")}"]`)!.click();
    });
    await flush();
    expect(clientMsgId).not.toBe("");
    expect(sendFeedback()?.getAttribute("data-message-feedback")).toBe("sending");

    resolveSend(new Response(JSON.stringify({ ok: true }), { status: 200, headers: { "Content-Type": "application/json" } }));
    await flush();
    expect(sendFeedback()?.getAttribute("data-message-feedback")).toBe("processing");
    expect(liveWorkLine()).toBeNull();

    // Even when the echoed user item renders without clearing message-send first and session.state is still "idle",
    // liveSeg takes ownership of the turn indicator so Processing… and Working… never overlap.
    act(() => {
      transcript.items = [
        ...transcript.items,
        { id: "u2#0", seq: 3, role: "user", kind: "text", text: "Also check test coverage", ts: new Date().toISOString() },
      ];
      root.render(<ChatView mid="hub" sid="c1" assistant />);
    });
    await flush();

    expect(liveWorkLine()).not.toBeNull();
    expect(sendFeedback()).toBeNull();
    expect(host.querySelectorAll('[data-work-group="live"], [data-message-feedback]')).toHaveLength(1);
    act(() => resetMessageFeedback());
  });

  it("Agent chats show the active action, completed steps and one elapsed timer together", async () => {
    const { turnCapsule } = await import("./TurnStatusCapsule");
    await turnCapsule.load();
    captured.session = { machine_id: "hub", session_id: "c1", title: "Agent", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: false } as Session;
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Inspect and test", ts: "2026-11-13T01:00:00Z" },
      { id: "t1#0", seq: 2, role: "assistant", kind: "tool_use", tool_name: "Read", tool_use_id: "call-1", tool_input: { file_path: "src/a.ts" }, ts: "2026-11-13T01:00:01Z" },
      { id: "t1-r#0", seq: 3, role: "user", kind: "tool_result", tool_use_id: "call-1", text: "ok", ts: "2026-11-13T01:00:02Z" },
      { id: "t2#0", seq: 4, role: "assistant", kind: "tool_use", tool_name: "Bash", tool_use_id: "call-2", tool_input: { command: "npm test" }, ts: "2026-11-13T01:00:03Z" },
    ];
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();

    expect(dockBar()?.querySelector("[data-running-verb]")).toBeNull();
    expect(dockBar()?.querySelectorAll("[data-running-elapsed]")).toHaveLength(0);
    const live = liveWorkLine();
    expect(live?.textContent).toContain("正在跑测试");
    expect(live?.querySelector(".chat-shimmer")).not.toBeNull();
    expect(live?.textContent).not.toContain("读取 1 个文件");
    expect(live?.textContent).not.toContain("运行 1 条命令");
    expect(live?.textContent).not.toContain("进行中");
    expect(live?.querySelector("[data-work-elapsed]")).not.toBeNull();
    expect(live?.querySelector("[data-work-steps]")?.textContent).toBe("已完成 1 步");
  });
});


describe("previous reply translation while another turn starts (#19309)", () => {
  it.each([true, false])("keeps translation through pending send and streaming (assistant=%s)", async (assistant) => {
    const { setOutbox } = await import("../../lib/store");
    const { outboxKey } = await import("../../lib/outbox");
    const { setToken } = await import("../../lib/api");
    setToken(`translation-19309-${assistant}`);
    const translated = vi.fn();
    vi.stubGlobal("fetch", vi.fn(async (url: string | URL | Request) => {
      const isTranslation = String(url).endsWith("/translate/message");
      if (isTranslation) translated();
      return new Response(JSON.stringify(isTranslation ? { text: "Translated previous reply" } : {}),
        { status: 200, headers: { "Content-Type": "application/json" } });
    }));
    captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "idle", state: "idle" } as Session;
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "First question" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Completed previous reply" },
    ];
    const draw = async () => {
      await act(async () => {
        root.render(<ChatView mid="hub" sid="c1" assistant={assistant} />);
        await vi.dynamicImportSettled();
      });
      await flush();
      await act(async () => { await vi.dynamicImportSettled(); });
    };
    const previous = () => host.querySelector('[data-items="a1#0"]')?.closest("[data-segment]");
    const toggle = () => previous()?.querySelector<HTMLButtonElement>('[data-reply-bar] button[aria-pressed]');
    await draw();
    expect(toggle()).toBeTruthy();
    await act(async () => { toggle()!.click(); await vi.dynamicImportSettled(); });
    await flush();
    expect(previous()?.querySelector("[data-reply-translation]")?.textContent).toBe("Translated previous reply");
    // A new prompt is still local; the transcript ends at the completed answer.
    setOutbox(outboxKey("hub", "c1"), [{ id: "next-prompt", text: "Next question", images: [], at: Date.now(), state: "sending" }]);
    await draw();
    expect(previous()?.querySelector("[data-reply-translation]")?.textContent).toBe("Translated previous reply");
    expect(toggle()?.disabled).toBe(false);
    await act(async () => toggle()!.click());
    expect(previous()?.textContent).toContain("Completed previous reply");
    await act(async () => toggle()!.click());
    expect(translated).toHaveBeenCalledTimes(1);
    // The stream can beat the prompt's transcript echo. It belongs after the pending bubble,
    // never inside the previous answer (including the end-marker / saved-item gap).
    captured.session = { ...captured.session, status: "working", state: "working" } as Session;
    transcript.streaming = "New words before the prompt echo";
    await draw();
    const pendingStream = host.querySelector('[data-answer="streaming"]');
    expect(pendingStream?.textContent).toContain("New words before the prompt echo");
    const pendingBubble = [...host.querySelectorAll("[data-user-bubble]")].at(-1)!;
    expect(pendingBubble.compareDocumentPosition(pendingStream!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(previous()?.querySelector("[data-reply-translation]")?.textContent).toBe("Translated previous reply");
    transcript.streamEnded = true;
    transcript.streamEndedThrough = 2;
    captured.session = { ...captured.session, status: "idle", state: "idle" } as Session;
    await draw();
    expect(previous()?.querySelector("[data-reply-translation]")?.textContent).toBe("Translated previous reply");
    expect(host.querySelector('[data-answer="streaming"]')?.textContent).toContain("New words before the prompt echo");
    transcript.streamEnded = false;
    transcript.streamEndedThrough = undefined;
    // The next turn is echoed and streaming; the previous translation stays mounted.
    setOutbox(outboxKey("hub", "c1"), []);
    transcript.items = [...transcript.items, { id: "u2#0", seq: 3, role: "user", kind: "text", text: "Next question" }];
    captured.session = { ...captured.session, status: "working", state: "working" } as Session;
    transcript.streaming = "The next answer is growing";
    await draw();
    expect(host.querySelector('[data-answer="streaming"]')?.textContent).toContain("The next answer is growing");
    expect(previous()?.querySelector("[data-reply-translation]")?.textContent).toBe("Translated previous reply");
    await act(async () => toggle()!.click());
    expect(previous()?.textContent).toContain("Completed previous reply");
    await act(async () => toggle()!.click());
    expect(previous()?.querySelector("[data-reply-translation]")?.textContent).toBe("Translated previous reply");
    expect(translated).toHaveBeenCalledTimes(1);
  });
});

describe("composer background wait slot (#21108)", () => {
  const drawChat = async (assistant: boolean) => {
    await act(async () => {
      root.render(<ChatView mid="hub" sid="c1" assistant={assistant} />);
      await vi.dynamicImportSettled();
    });
    await flush();
    await act(async () => {
      await vi.dynamicImportSettled();
    });
  };

  const bgTask = {
    id: "bg-1",
    kind: "shell" as const,
    command: "npm run dev",
    started_at: new Date(Date.now() - 60_000).toISOString(),
    output_file: "/tmp/bg-1.log",
  };

  it("shows ambient wait bar + queue placeholder in Assistant chat once reply is written, and merges cleanly on queue", async () => {
    const { getPanel, closePanel } = await import("../../lib/panel");
    closePanel();

    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Conversation",
      cwd: "/code",
      status: "working",
      state: "working",
      capabilities: { send: true, interrupt: true },
      queued: [],
      background: [bgTask],
    } as Session;
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Start dev server" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Server is running in background." },
    ];
    transcript.streaming = "";

    await drawChat(true);

    // Assistant chat suppresses the generic RunningStatusBar when only held background work remains,
    // surfacing the 1-line ambient wait bar and honest composer placeholder instead.
    expect(host.querySelector("[data-queue-ambient-wait]")).toBeTruthy();
    expect(host.querySelector("[data-queue-header]")).toBeNull();
    expect(host.querySelector('[data-work-bar]')).toBeNull();
    const ta = host.querySelector<HTMLTextAreaElement>("textarea");
    expect(ta?.placeholder).toContain("后台");

    // Adding a queued message merges into the single [data-queue-header] row with cause pill.
    captured.session = { ...captured.session, queued: ["Check logs next"] } as Session;
    await drawChat(true);
    expect(host.querySelector("[data-queue-ambient-wait]")).toBeNull();
    expect(host.querySelector("[data-queue-header]")?.querySelector("[data-queue-wait-toggle]")).toBeTruthy();

    // Expanding inspector lets View output open the background detail panel.
    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-queue-wait-toggle]")!.click();
    });
    const inspector = host.querySelector("[data-queue-wait-inspector]");
    expect(inspector).toBeTruthy();
    await act(async () => {
      inspector!.querySelector<HTMLButtonElement>('[data-wait-output="bg-1"]')!.click();
    });
    expect(getPanel()).toEqual({ kind: "background", mid: "hub", sid: "c1", task: "bg-1" });

    // First Escape closes the inspector without firing /interrupt; second Escape interrupts the foreground turn.
    const interrupts = vi.fn();
    vi.stubGlobal("fetch", vi.fn(async (url: string | URL | Request) => {
      if (String(url).includes("/interrupt")) interrupts();
      return new Response(JSON.stringify({}), { status: 200, headers: { "Content-Type": "application/json" } });
    }));
    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    expect(host.querySelector<HTMLButtonElement>("[data-queue-wait-toggle]")?.getAttribute("aria-expanded")).toBe("false");
    expect(interrupts).not.toHaveBeenCalled();
    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    await flush();
    expect(interrupts).toHaveBeenCalledTimes(1);

    closePanel();
  });

  it("suppresses the wait bar while foreground streaming or a running tool is active", async () => {
    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Conversation",
      cwd: "/code",
      status: "working",
      state: "working",
      capabilities: { send: true, interrupt: true },
      queued: [],
      background: [bgTask],
    } as Session;
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Run checks" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Started checks." },
    ];
    transcript.streaming = "Still streaming more output...";

    await drawChat(true);
    expect(host.querySelector("[data-queue-ambient-wait]")).toBeNull();
    expect(host.querySelector("[data-queue-panel]")).toBeNull();
  });

  it("keeps Agent chat without ambient wait before queueing, then shows cause pill inside header once queued", async () => {
    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Conversation",
      cwd: "/code",
      status: "working",
      state: "working",
      capabilities: { send: true, interrupt: true },
      queued: [],
      background: [bgTask],
    } as Session;
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Run dev server" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Started dev server." },
    ];
    transcript.streaming = "";

    await drawChat(false);
    expect(host.querySelector("[data-queue-ambient-wait]")).toBeNull();
    expect(host.querySelector("[data-queue-panel]")).toBeNull();

    captured.session = { ...captured.session, queued: ["Run lint"] } as Session;
    await drawChat(false);
    expect(host.querySelector("[data-queue-ambient-wait]")).toBeNull();
    expect(host.querySelector("[data-queue-header]")?.querySelector("[data-queue-wait-toggle]")).toBeTruthy();

    // When background_working flips true while messages are already queued, keep cause pill visible without Stop waiting.
    captured.session = { ...captured.session, background_working: true } as Session;
    await drawChat(false);
    const pill = host.querySelector<HTMLButtonElement>("[data-queue-header] [data-queue-wait-toggle]");
    expect(pill).toBeTruthy();
    await act(async () => {
      pill!.click();
    });
    expect(host.querySelector("[data-queue-wait-inspector]")).toBeTruthy();
    expect(host.querySelector("[data-queue-wait-stop]")).toBeNull();
  });

  it("does not show background queue placeholder on non-queuing runtime Agent sessions", async () => {
    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Runtime Agent",
      cwd: "/code",
      source_kind: "runtime",
      status: "working",
      state: "working",
      capabilities: { send: true, interrupt: true },
      queued: [],
      background: [bgTask],
    } as Session;
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Start dev server" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Started." },
    ];
    transcript.streaming = "";

    await drawChat(false);
    const ta = host.querySelector<HTMLTextAreaElement>("textarea");
    expect(ta?.placeholder).not.toContain("后台");
    expect(ta?.placeholder).toBe(t("chat-chatview.queue_placeholder"));
  });
});
