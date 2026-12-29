// @vitest-environment jsdom
// Live meeting companion tests: real-time explanation cards, mid-meeting toggle/context PUT,
// meeting_live event refresh, one-click Follow up into direct Private Ask, >3 private Q&As
// displayed without truncation, disabled hiding, and main_chat fallback.
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { LiveExplanation, PrivateAsk } from "../../../lib/kb";
import type { JustMeRef } from "./just-me";
import type { Recording } from "./recorder";

const mockHub = vi.hoisted(() => ({
  listeners: new Map<string, Set<(msg: Record<string, unknown>) => void>>(),
  sessionListeners: new Map<string, Set<{ rev?: () => void }>>(),
  explainerSupported: true,
  explainer: { enabled: false, context: "" },
  explanations: [] as LiveExplanation[],
  privateAsks: [] as PrivateAsk[],
  privateAskEnabled: true,
  privateAskMode: "direct" as "direct" | "main_chat",
  revs: { explainer: 0, explanations: 0, private_asks: 0 },
  explainerPuts: [] as Array<Record<string, unknown>>,
  justMePosts: [] as Array<Record<string, unknown>>,
  justMeHandler: null as null | ((body: Record<string, unknown>) => Record<string, unknown>),
  sessionItems: [] as Array<Record<string, unknown>>,
}));

vi.mock("../../../lib/store", async (orig) => ({
  ...(await orig<typeof import("../../../lib/store")>()),
  onHubEvent: (type: string, cb: (msg: Record<string, unknown>) => void) => {
    let set = mockHub.listeners.get(type);
    if (!set) {
      set = new Set();
      mockHub.listeners.set(type, set);
    }
    set.add(cb);
    return () => set?.delete(cb);
  },
  listenSession: (mid: string, sid: string, listener: { rev?: () => void }) => {
    const k = `${mid}\0${sid}`;
    let set = mockHub.sessionListeners.get(k);
    if (!set) {
      set = new Set();
      mockHub.sessionListeners.set(k, set);
    }
    set.add(listener);
    return () => set?.delete(listener);
  },
}));

vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: vi.fn(async (path: string, init?: { method?: string; json?: Record<string, unknown> }) => {
    if (path.endsWith("/live")) {
      return {
        next: 10,
        fed: 0,
        attendance: "off",
        ...(mockHub.explainerSupported ? { explainer: { ...mockHub.explainer } } : {}),
        explanations: [...mockHub.explanations],
        private_asks: [...mockHub.privateAsks],
        private_ask_enabled: mockHub.privateAskEnabled,
        private_ask_mode: mockHub.privateAskMode,
        revs: { ...mockHub.revs },
      };
    }
    if (path.includes("/items?")) {
      return { items: [...mockHub.sessionItems] };
    }
    if (path.endsWith("/explainer") && init?.method === "PUT") {
      mockHub.explainerPuts.push(init.json ?? {});
      if (typeof init.json?.enabled === "boolean") mockHub.explainer.enabled = init.json.enabled;
      if (typeof init.json?.context === "string") mockHub.explainer.context = init.json.context;
      mockHub.revs.explainer++;
      return { explainer: { ...mockHub.explainer }, rev: mockHub.revs.explainer };
    }
    if (path.endsWith("/just-me") && init?.method === "POST") {
      const body = init.json ?? {};
      mockHub.justMePosts.push(body);
      if (mockHub.justMeHandler) return mockHub.justMeHandler(body);
      const ask: PrivateAsk = {
        id: String(body.id ?? "a1"),
        question: String(body.text ?? ""),
        mode: "direct",
        ref_explanation_id: typeof body.ref_explanation_id === "string" ? body.ref_explanation_id : undefined,
        ref_term: typeof body.ref_term === "string" ? body.ref_term : undefined,
        ref_at: typeof body.ref_at === "number" ? body.ref_at : undefined,
        state: "answered",
        answer: `Direct answer for: ${String(body.text ?? "")}`,
        model: "fast-direct",
        asked_at: "2026-12-24T10:02:00Z",
      };
      mockHub.privateAsks = [...mockHub.privateAsks, ask];
      mockHub.revs.private_asks++;
      return { mode: "direct", private_ask: ask };
    }
    return {};
  }),
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const baseRec: Recording = {
  phase: "recording",
  id: "11111111-1111-4111-8111-111111111111",
  title: "Systems Seminar",
  source: "mic",
  shared: false,
  screen: false,
  startedAt: Date.parse("2026-12-24T10:00:00Z"),
  seconds: 95,
  lines: [{ n: 0, start: 12, text: "PagedAttention manages KV cache in fixed blocks." }],
  interim: null,
  link: "live",
  problem: null,
  error: null,
  bookmarks: [],
};

function setInputValue(el: HTMLInputElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
  setter?.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

function fireHub(type: string, msg: Record<string, unknown>) {
  for (const cb of mockHub.listeners.get(type) ?? []) cb(msg);
}

function fireSessionRev(mid: string, sid: string) {
  for (const l of mockHub.sessionListeners.get(`${mid}\0${sid}`) ?? []) l.rev?.();
}

async function flushMicrotasks() {
  await act(async () => {
    for (let i = 0; i < 6; i++) await Promise.resolve();
  });
}

beforeEach(async () => {
  vi.resetModules();
  const { addCatalogs, initI18n } = await import("../../../i18n");
  const { recording } = await import("../module");
  await initI18n("en");
  if (recording.locales) await addCatalogs(recording.locales);
  mockHub.listeners.clear();
  mockHub.sessionListeners.clear();
  mockHub.explainerSupported = true;
  mockHub.explainer = { enabled: false, context: "" };
  mockHub.explanations = [];
  mockHub.privateAsks = [];
  mockHub.privateAskEnabled = true;
  mockHub.privateAskMode = "direct";
  mockHub.revs = { explainer: 0, explanations: 0, private_asks: 0 };
  mockHub.explainerPuts = [];
  mockHub.justMePosts = [];
  mockHub.justMeHandler = null;
  mockHub.sessionItems = [];
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

async function mountHarness() {
  const { LiveExplainer, useMeetingCompanionLive } = await import("./LiveExplainer");
  const { LiveAsk } = await import("./LiveAsk");
  function Harness() {
    const companion = useMeetingCompanionLive(baseRec.id, true);
    const [followUp, setFollowUp] = useState<JustMeRef | null>(null);
    return (
      <>
        <LiveExplainer
          companion={companion}
          canFollowUp={companion.privateAskEnabled}
          onFollowUp={(ref) => setFollowUp(ref)}
        />
        <LiveAsk
          rec={baseRec}
          enabled={companion.privateAskEnabled}
          mode={companion.privateAskMode}
          followUp={followUp}
          onClearFollowUp={() => setFollowUp(null)}
          onAfterSend={companion.refreshNow}
        />
      </>
    );
  }
  await act(async () => {
    root.render(<Harness />);
  });
  await act(async () => {});
}

describe("LiveExplainer + LiveAsk parallel companion", () => {
  it("toggles explainer and updates context mid-meeting, refreshes on meeting_live, and follows up into direct private ask", async () => {
    mockHub.explanations = [
      {
        id: "exp_1",
        term: "PagedAttention",
        at: 12,
        clock: "10:00",
        explanation: "Splits KV cache into fixed-size memory blocks like OS virtual memory pages.",
      },
    ];
    mockHub.revs.explanations = 1;

    await mountHarness();

    // Toggle explainer on mid-meeting.
    const toggle = host.querySelector('[data-testid="meeting-explainer-toggle"]') as HTMLButtonElement;
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    await act(async () => {
      toggle.click();
    });
    expect(mockHub.explainerPuts[0]).toEqual({ enabled: true });
    expect(toggle.getAttribute("aria-checked")).toBe("true");

    // Edit and save context mid-meeting.
    await act(async () => {
      (host.querySelector('[data-testid="meeting-explainer-context-btn"]') as HTMLButtonElement).click();
    });
    const ctxInput = host.querySelector('[data-testid="meeting-explainer-context-input"]') as HTMLInputElement;
    await act(async () => {
      setInputValue(ctxInput, "LLM serving & systems");
    });
    await act(async () => {
      (host.querySelector('[data-testid="meeting-explainer-context-save"]') as HTMLButtonElement).click();
    });
    expect(mockHub.explainerPuts[1]).toEqual({ context: "LLM serving & systems" });

    // Receive new explanation pushed via meeting_live event.
    mockHub.explanations.push({
      id: "exp_2",
      term: "Speculative Decoding",
      at: 45,
      clock: "10:00",
      explanation: "Uses a small draft model to propose tokens verified in parallel by the target model.",
    });
    mockHub.revs.explanations = 2;
    await act(async () => {
      fireHub("meeting_live", {
        type: "meeting_live",
        recording_id: baseRec.id,
        changed: ["explanations"],
        revs: { explanations: 2 },
      });
    });
    const cards = [...host.querySelectorAll('[data-testid="meeting-explanation-card"]')];
    expect(cards).toHaveLength(2);
    expect(cards[1].textContent).toContain("Speculative Decoding");

    // Click Follow up on card 1 -> chip appears -> submit direct private question.
    const followBtn = cards[0].querySelector('[data-testid="meeting-explanation-followup"]') as HTMLButtonElement;
    await act(async () => {
      followBtn.click();
    });
    expect(host.querySelector('[data-testid="meeting-ask-followup-chip"]')?.textContent).toContain("PagedAttention");

    const askInput = host.querySelector('[data-testid="meeting-ask-input"]') as HTMLInputElement;
    await act(async () => {
      setInputValue(askInput, "How much fragmentation does it eliminate?");
    });
    await act(async () => {
      (host.querySelector('[data-testid="meeting-ask-send"]') as HTMLButtonElement).click();
    });

    expect(mockHub.justMePosts).toHaveLength(1);
    expect(mockHub.justMePosts[0]).toMatchObject({
      text: "How much fragmentation does it eliminate?",
      accept_direct: true,
      ref_explanation_id: "exp_1",
      ref_term: "PagedAttention",
      ref_at: 12,
    });
    const askRows = [...host.querySelectorAll('[data-testid="meeting-ask"]')];
    expect(askRows).toHaveLength(1);
    expect(askRows[0].getAttribute("data-state")).toBe("answered");
    expect(askRows[0].textContent).toContain("Direct answer for: How much fragmentation does it eliminate?");
    expect(askRows[0].textContent).toContain("fast-direct");
  });

  it("reads direct POST answers immediately from private_ask without waiting for a live GET poll", async () => {
    mockHub.justMeHandler = (body) => ({
      mode: "direct",
      private_ask: {
        id: String(body.id),
        question: String(body.text),
        mode: "direct",
        state: "answered",
        answer: "Immediate direct reply from POST",
        model: "instant-model",
        asked_at: "2026-12-24T10:03:00Z",
      },
    });
    // Note: mockHub.privateAsks stays empty so live GET cannot backfill the answer.
    await mountHarness();

    const askInput = host.querySelector('[data-testid="meeting-ask-input"]') as HTMLInputElement;
    await act(async () => {
      setInputValue(askInput, "Fast question?");
    });
    await act(async () => {
      (host.querySelector('[data-testid="meeting-ask-send"]') as HTMLButtonElement).click();
    });

    const row = host.querySelector('[data-testid="meeting-ask"]') as HTMLElement;
    expect(row.getAttribute("data-state")).toBe("answered");
    expect(row.textContent).toContain("Immediate direct reply from POST");
    expect(row.textContent).toContain("instant-model");
  });

  it("preserves main_chat mode and conversation coordinates across subsequent live syncs", async () => {
    mockHub.privateAskMode = "main_chat";
    mockHub.justMeHandler = (body) => {
      const id = String(body.id);
      const clientMsgId = `just-me-${id}`;
      const record: PrivateAsk = {
        id,
        question: String(body.text),
        mode: "main_chat",
        state: "answered",
        conversation: { machine_id: "m1", session_id: "s-main" },
        client_msg_id: clientMsgId,
        asked_at: "2026-12-24T10:04:00Z",
      };
      mockHub.privateAsks = [record];
      mockHub.revs.private_asks++;
      mockHub.sessionItems = [
        { role: "user", kind: "text", client_msg_id: clientMsgId, text: String(body.text) },
        { role: "assistant", kind: "text", text: "Answer read from main chat." },
      ];
      return {
        mode: "main_chat",
        conversation: { machine_id: "m1", session_id: "s-main" },
        client_msg_id: clientMsgId,
        private_ask: record,
      };
    };

    await mountHarness();

    const askInput = host.querySelector('[data-testid="meeting-ask-input"]') as HTMLInputElement;
    await act(async () => {
      setInputValue(askInput, "Check my notes");
    });
    await act(async () => {
      (host.querySelector('[data-testid="meeting-ask-send"]') as HTMLButtonElement).click();
    });
    // Trigger another live refresh to confirm sync does not clobber main_chat mode or coordinates.
    await act(async () => {
      fireHub("meeting_live", {
        type: "meeting_live",
        recording_id: baseRec.id,
        changed: ["private_asks"],
        revs: { private_asks: mockHub.revs.private_asks + 1 },
      });
    });

    const row = host.querySelector('[data-testid="meeting-ask"]') as HTMLElement;
    expect(row.getAttribute("data-state")).toBe("answered");
    expect(row.textContent).toContain("Answer read from main chat.");
    expect(row.textContent).toContain("Open in the main chat");
  });

  it("hides explainer controls when an older manager omits live explainer support", async () => {
    mockHub.explainerSupported = false;
    await mountHarness();

    expect(host.querySelector('[data-testid="meeting-explainer-panel"]')).toBeNull();
    expect(host.querySelector('[data-testid="meeting-explainer-toggle"]')).toBeNull();
    expect(mockHub.explainerPuts).toHaveLength(0);
  });

  it("displays all private Q&As without the legacy 3-item truncation", async () => {
    mockHub.privateAsks = Array.from({ length: 5 }, (_, i) => ({
      id: `ask-${i + 1}`,
      question: `Question number ${i + 1}`,
      state: "answered",
      answer: `Answer number ${i + 1}`,
      asked_at: `2026-12-24T10:0${i}:00Z`,
    }));
    mockHub.revs.private_asks = 5;

    await mountHarness();

    const askRows = [...host.querySelectorAll('[data-testid="meeting-ask"]')];
    expect(askRows).toHaveLength(5);
    expect(askRows[0].textContent).toContain("Question number 1");
    expect(askRows[4].textContent).toContain("Answer number 5");
  });

  it("hides the private ask panel and follow-up buttons when private questions are disabled", async () => {
    mockHub.privateAskEnabled = false;
    mockHub.explanations = [
      { id: "exp_1", term: "RoPE", at: 10, explanation: "Rotary positional embedding." },
    ];
    mockHub.revs.explanations = 1;

    await mountHarness();

    expect(host.querySelector('[data-testid="meeting-ask-panel"]')).toBeNull();
    expect(host.querySelector('[data-testid="meeting-explanation-followup"]')).toBeNull();
  });

  it("auto-scrolls LiveExplainer cards, pauses on scroll up, and resumes via Jump button or scrolling near bottom", async () => {
    mockHub.explanations = [
      { id: "exp_1", term: "KV Cache", at: 10, clock: "10:00", explanation: "Caches attention keys and values." },
    ];
    mockHub.revs.explanations = 1;

    await mountHarness();

    const list = host.querySelector('[data-testid="meeting-explanations"]') as HTMLDivElement;
    const metrics = { scrollHeight: 800, clientHeight: 300, scrollTop: 500 };
    Object.defineProperty(list, "scrollHeight", { get: () => metrics.scrollHeight, configurable: true });
    Object.defineProperty(list, "clientHeight", { get: () => metrics.clientHeight, configurable: true });
    Object.defineProperty(list, "scrollTop", {
      get: () => metrics.scrollTop,
      set: (v: number) => {
        metrics.scrollTop = v;
      },
      configurable: true,
    });

    // Incoming explanation while following scrolls to bottom.
    metrics.scrollHeight = 950;
    mockHub.explanations.push({ id: "exp_2", term: "RoPE", at: 20, clock: "10:00", explanation: "Rotary position embedding." });
    mockHub.revs.explanations = 2;
    await act(async () => {
      fireHub("meeting_live", { type: "meeting_live", recording_id: baseRec.id, changed: ["explanations"], revs: { explanations: 2 } });
    });
    expect(metrics.scrollTop).toBe(950);
    expect(host.querySelector('[data-testid="meeting-explainer-jump-latest"]')).toBeNull();

    // User scrolls up to read history.
    metrics.scrollTop = 40;
    await act(async () => {
      list.dispatchEvent(new Event("scroll"));
    });
    expect(host.querySelector('[data-testid="meeting-explainer-jump-latest"]')).not.toBeNull();

    // New card arrives while paused: keep scrollTop at 40 and highlight button.
    metrics.scrollHeight = 1150;
    mockHub.explanations.push({ id: "exp_3", term: "FlashAttention", at: 30, clock: "10:00", explanation: "IO-aware exact attention." });
    mockHub.revs.explanations = 3;
    await act(async () => {
      fireHub("meeting_live", { type: "meeting_live", recording_id: baseRec.id, changed: ["explanations"], revs: { explanations: 3 } });
    });
    expect(metrics.scrollTop).toBe(40);
    expect(host.querySelector('[data-testid="meeting-explainer-jump-latest"]')?.getAttribute("data-has-new")).toBe("true");

    // Clicking Jump returns to bottom and resumes following.
    await act(async () => {
      (host.querySelector('[data-testid="meeting-explainer-jump-latest"]') as HTMLButtonElement).click();
    });
    expect(metrics.scrollTop).toBe(1150);
    expect(host.querySelector('[data-testid="meeting-explainer-jump-latest"]')).toBeNull();

    // Scroll up, then manually scroll back near bottom (within 40px) -> resumes.
    metrics.scrollTop = 10;
    await act(async () => {
      list.dispatchEvent(new Event("scroll"));
    });
    expect(host.querySelector('[data-testid="meeting-explainer-jump-latest"]')).not.toBeNull();

    metrics.scrollTop = 830; // 1150 - 830 - 300 = 20 <= 40
    await act(async () => {
      list.dispatchEvent(new Event("scroll"));
    });
    expect(host.querySelector('[data-testid="meeting-explainer-jump-latest"]')).toBeNull();
  });

  it("renders LiveAsk as side-chat with smart auto-scroll and focus on Follow up", async () => {
    mockHub.explanations = [
      { id: "exp_1", term: "GQA", at: 15, clock: "10:00", explanation: "Grouped-query attention." },
    ];
    mockHub.revs.explanations = 1;
    mockHub.privateAsks = [
      { id: "a1", question: "Why GQA?", state: "answered", answer: "Reduces KV cache memory.", asked_at: "2026-12-24T10:00:15Z" },
    ];
    mockHub.revs.private_asks = 1;

    await mountHarness();

    const panel = host.querySelector('[data-testid="meeting-ask-panel"]')!;
    expect(panel.getAttribute("data-layout")).toBe("side-chat");

    const list = host.querySelector('[data-testid="meeting-ask-list"]') as HTMLDivElement;
    const metrics = { scrollHeight: 700, clientHeight: 280, scrollTop: 420 };
    Object.defineProperty(list, "scrollHeight", { get: () => metrics.scrollHeight, configurable: true });
    Object.defineProperty(list, "clientHeight", { get: () => metrics.clientHeight, configurable: true });
    Object.defineProperty(list, "scrollTop", {
      get: () => metrics.scrollTop,
      set: (v: number) => {
        metrics.scrollTop = v;
      },
      configurable: true,
    });

    // Follow-up focuses the side chat input and populates chip.
    const followBtn = host.querySelector('[data-testid="meeting-explanation-followup"]') as HTMLButtonElement;
    await act(async () => {
      followBtn.click();
    });
    const askInput = host.querySelector('[data-testid="meeting-ask-input"]') as HTMLInputElement;
    expect(document.activeElement).toBe(askInput);
    expect(host.querySelector('[data-testid="meeting-ask-followup-chip"]')?.textContent).toContain("GQA");

    // Pause auto-scroll by scrolling upward.
    metrics.scrollTop = 20;
    await act(async () => {
      list.dispatchEvent(new Event("scroll"));
    });
    expect(host.querySelector('[data-testid="meeting-ask-jump-latest"]')).not.toBeNull();

    // New answer pushed via meeting_live while paused keeps scrollTop at 20.
    metrics.scrollHeight = 920;
    mockHub.privateAsks = [
      ...mockHub.privateAsks,
      { id: "a2", question: "Any latency impact?", state: "answered", answer: "Faster decode throughput.", asked_at: "2026-12-24T10:01:00Z" },
    ];
    mockHub.revs.private_asks = 2;
    await act(async () => {
      fireHub("meeting_live", { type: "meeting_live", recording_id: baseRec.id, changed: ["private_asks"], revs: { private_asks: 2 } });
    });
    expect(metrics.scrollTop).toBe(20);
    expect(host.querySelector('[data-testid="meeting-ask-jump-latest"]')?.getAttribute("data-has-new")).toBe("true");

    // Submitting a new question jumps to latest and clears paused state.
    metrics.scrollHeight = 1050;
    await act(async () => {
      setInputValue(askInput, "Compare MHA vs GQA?");
    });
    await act(async () => {
      (host.querySelector('[data-testid="meeting-ask-send"]') as HTMLButtonElement).click();
    });
    expect(metrics.scrollTop).toBe(1050);
    expect(host.querySelector('[data-testid="meeting-ask-jump-latest"]')).toBeNull();
  });

  it("marks arriving and growing main_chat answers as new while paused and follows them when unpaused", async () => {
    mockHub.privateAskMode = "main_chat";
    mockHub.privateAsks = [
      {
        id: "a1",
        question: "First question?",
        mode: "main_chat",
        state: "sent",
        conversation: { machine_id: "m1", session_id: "s-main" },
        client_msg_id: "just-me-a1",
        asked_at: "2026-12-24T10:00:00Z",
      },
      {
        id: "a2",
        question: "Second question?",
        mode: "main_chat",
        state: "sent",
        conversation: { machine_id: "m1", session_id: "s-main" },
        client_msg_id: "just-me-a2",
        asked_at: "2026-12-24T10:01:00Z",
      },
    ];
    mockHub.revs.private_asks = 2;
    mockHub.sessionItems = [
      { role: "user", kind: "text", client_msg_id: "just-me-a1", text: "First question?" },
      { role: "assistant", kind: "text", text: "First main chat reply." },
      { role: "user", kind: "text", client_msg_id: "just-me-a2", text: "Second question?" },
    ];

    await mountHarness();
    await flushMicrotasks();

    const initialRows = [...host.querySelectorAll('[data-testid="meeting-ask"]')];
    expect(initialRows).toHaveLength(2);
    expect(initialRows[0].getAttribute("data-state")).toBe("answered");
    expect(initialRows[1].getAttribute("data-state")).toBe("sent");

    const list = host.querySelector('[data-testid="meeting-ask-list"]') as HTMLDivElement;
    const metrics = { scrollHeight: 700, clientHeight: 280, scrollTop: 420 };
    Object.defineProperty(list, "scrollHeight", { get: () => metrics.scrollHeight, configurable: true });
    Object.defineProperty(list, "clientHeight", { get: () => metrics.clientHeight, configurable: true });
    Object.defineProperty(list, "scrollTop", {
      get: () => metrics.scrollTop,
      set: (v: number) => {
        metrics.scrollTop = v;
      },
      configurable: true,
    });

    // Scroll upward to read earlier questions.
    metrics.scrollTop = 20;
    await act(async () => {
      list.dispatchEvent(new Event("scroll"));
    });
    const jumpBefore = host.querySelector('[data-testid="meeting-ask-jump-latest"]');
    expect(jumpBefore).not.toBeNull();
    expect(jumpBefore?.getAttribute("data-has-new")).toBeNull();

    // First main_chat answer arrives while paused.
    mockHub.sessionItems = [
      ...mockHub.sessionItems,
      { role: "assistant", kind: "text", text: "Main chat reply part 1" },
    ];
    metrics.scrollHeight = 920;
    await act(async () => {
      fireSessionRev("m1", "s-main");
    });
    await flushMicrotasks();

    const updatedRows = [...host.querySelectorAll('[data-testid="meeting-ask"]')];
    expect(updatedRows[1].getAttribute("data-state")).toBe("answered");
    expect(updatedRows[1].textContent).toContain("Main chat reply part 1");
    expect(metrics.scrollTop).toBe(20);
    expect(host.querySelector('[data-testid="meeting-ask-jump-latest"]')?.getAttribute("data-has-new")).toBe("true");

    // Clicking jump scrolls to bottom and clears paused state.
    await act(async () => {
      (host.querySelector('[data-testid="meeting-ask-jump-latest"]') as HTMLButtonElement).click();
    });
    expect(metrics.scrollTop).toBe(920);
    expect(host.querySelector('[data-testid="meeting-ask-jump-latest"]')).toBeNull();

    // Scroll up again and verify growing answer sets hasNew again.
    metrics.scrollTop = 30;
    await act(async () => {
      list.dispatchEvent(new Event("scroll"));
    });
    expect(host.querySelector('[data-testid="meeting-ask-jump-latest"]')?.getAttribute("data-has-new")).toBeNull();

    mockHub.sessionItems = [
      ...mockHub.sessionItems,
      { role: "assistant", kind: "text", text: "Main chat reply part 2" },
    ];
    metrics.scrollHeight = 1100;
    await act(async () => {
      fireSessionRev("m1", "s-main");
    });
    await flushMicrotasks();

    expect(metrics.scrollTop).toBe(30);
    expect(host.querySelector('[data-testid="meeting-ask-jump-latest"]')?.getAttribute("data-has-new")).toBe("true");

    // Resume following and verify subsequent growth auto-scrolls.
    await act(async () => {
      (host.querySelector('[data-testid="meeting-ask-jump-latest"]') as HTMLButtonElement).click();
    });
    expect(metrics.scrollTop).toBe(1100);
    expect(host.querySelector('[data-testid="meeting-ask-jump-latest"]')).toBeNull();

    mockHub.sessionItems = [
      ...mockHub.sessionItems,
      { role: "assistant", kind: "text", text: "Main chat reply part 3" },
    ];
    metrics.scrollHeight = 1280;
    await act(async () => {
      fireSessionRev("m1", "s-main");
    });
    await flushMicrotasks();

    expect(metrics.scrollTop).toBe(1280);
    expect(host.querySelector('[data-testid="meeting-ask-jump-latest"]')).toBeNull();
  });
});
