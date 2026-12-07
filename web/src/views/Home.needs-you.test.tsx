import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { Todo } from "../lib/todos";
import type { Interaction, Machine, Session } from "../lib/types";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  const kept = new Map<string, string>();
  g.localStorage = { getItem: (k: string) => kept.get(k) ?? null, setItem: (k: string, v: string) => void kept.set(k, v), removeItem: (k: string) => void kept.delete(k) };
});

const fake = vi.hoisted(() => ({
  sessions: [] as Session[],
  interactions: [] as Interaction[],
  machines: [] as Machine[],
  todos: [] as Todo[],
}));

vi.mock("../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T) =>
      select({ ...real.getState(), loaded: true, machines: fake.machines, interactions: fake.interactions, todos: fake.todos }),
  };
});

vi.mock("../lib/sessions", async (importOriginal) => {
  const real = await importOriginal<typeof import("../lib/sessions")>();
  return { ...real, useAgentSessions: () => fake.sessions };
});

vi.mock("./extensions/ExtensionPlaces", () => ({
  OverviewCards: () => null,
  OverviewArrangeButton: () => null,
  OverviewArranging: () => null,
}));

const { Home } = await import("./Home");
const { loadPages } = await import("../lib/lazy-page");
const { t } = await import("../i18n");

const at = "2026-12-01T10:00:00Z";

describe("Home cross-direction needs_user decisions", () => {
  it("surfaces cross-direction needs_user to-do decisions in Overview with direction label and waiting count", async () => {
    await loadPages();
    fake.interactions = [];
    fake.todos = [
      {
        id: "todo_dir_decision",
        title: "Approve canary rollout",
        origin: "dir-release",
        effective_direction_id: "dir-release",
        effective_direction_name: "Release Pipeline",
        created_at: at,
        updated_at: at,
        supervision: { supervisor: "dir-release", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Choose traffic split" }] },
        ask: { outcome: "decide", asked_at: at, verdict: "Choose traffic split", recommend: "50%", options: [{ label: "50%", leads_to: "" }, { label: "10%", leads_to: "" }] },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      },
    ];
    try {
      const html = renderToStaticMarkup(<Home onToggleSidebar={() => {}} />);
      expect(html).toContain("data-overview-needs-you");
      expect(html).toContain('data-overview-decision="todo_dir_decision"');
      expect(html).toContain("Release Pipeline");
      expect(html).toContain(t("overview-morning.needs", { count: 1 }));
    } finally {
      fake.todos = [];
    }
  });

  it("does not duplicate or double-count a needs_user to-do whose view reason is agent_asks or held for_briefing", async () => {
    await loadPages();
    const ix: Interaction = { id: "ix_agent_ask", kind: "permission", machine_id: "mac", session_id: "s1", tool_name: "Bash", tool_input: { command: "git status" } };
    fake.interactions = [ix];
    fake.todos = [
      {
        id: "todo_cw_agent",
        title: "Finalize dining list",
        origin: "dir-travel",
        effective_direction_id: "dir-travel",
        effective_direction_name: "Travel",
        created_at: at,
        updated_at: at,
        agents: [{ machine_id: "mac", session_id: "s1", linked_at: at }],
        supervision: { supervisor: "dir-travel", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Deferred decision" }] },
        ask: { outcome: "decide", asked_at: at, verdict: "Deferred decision", for_briefing: true, options: [{ label: "A", leads_to: "" }, { label: "B", leads_to: "" }] },
        view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 },
      },
      {
        id: "todo_active_agent_ask",
        title: "Ship migration",
        origin: "dir-infra",
        effective_direction_id: "dir-infra",
        effective_direction_name: "Infra",
        created_at: at,
        updated_at: at,
        agents: [{ machine_id: "mac", session_id: "s1", linked_at: at }],
        supervision: { supervisor: "dir-infra", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Waiting on run" }] },
        ask: { outcome: "decide", asked_at: at, verdict: "Waiting on run", options: [{ label: "Go", leads_to: "" }] },
        view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 },
      },
    ];
    try {
      const html = renderToStaticMarkup(<Home onToggleSidebar={() => {}} />);
      expect(html).toContain(t("overview-morning.needs", { count: 1 }));
      expect(html).not.toContain("data-overview-needs-you");
      expect(html).not.toContain('data-overview-decision="todo_cw_agent"');
      expect(html).not.toContain('data-overview-decision="todo_active_agent_ask"');
    } finally {
      fake.interactions = [];
      fake.todos = [];
    }
  });
  it("shows a for_briefing owner decision and its count immediately without an interaction", async () => {
    await loadPages();
    fake.interactions=[];
    fake.todos=[{id:"held-owner-decision",title:"Pick the release window",origin:"release",created_at:at,updated_at:at,supervision:{supervisor:"release",state:"needs_user"},ask:{outcome:"decide",asked_at:at,verdict:"Pick a window",for_briefing:true},view:{phase:"needs_you",section:"needs_you",reason:"can_wait",can_wait:true,rank:0}}];
    try {
      const html=renderToStaticMarkup(<Home onToggleSidebar={()=>{}} />);
      expect(html).toContain(t("overview-morning.needs",{count:1}));
      expect(html).toContain('data-overview-decision="held-owner-decision"');
    } finally {fake.todos=[];fake.interactions=[];}
  });

  it("keeps the headline follow-up count amber while Needs-you keeps the system blue", async () => {
    await loadPages();
    fake.interactions = [];
    fake.todos = [
      {
        id: "todo_dir_decision",
        title: "Approve canary rollout",
        origin: "dir-release",
        effective_direction_id: "dir-release",
        effective_direction_name: "Release Pipeline",
        created_at: at,
        updated_at: at,
        supervision: { supervisor: "dir-release", state: "needs_user", reviews: [{ at, verdict: "needs_user", reason: "Choose traffic split" }] },
        ask: { outcome: "decide", asked_at: at, verdict: "Choose traffic split", recommend: "50%", options: [{ label: "50%", leads_to: "" }, { label: "10%", leads_to: "" }] },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      },
      // overdue, so followRows puts it in the morning headline's follow-up count
      { id: "todo_follow", title: "Send the invoice", created_at: at, updated_at: at, due_at: new Date(Date.now() - 2 * 86_400_000).toISOString() },
    ];
    try {
      const html = renderToStaticMarkup(<Home onToggleSidebar={() => {}} />);
      const headline = html.match(/<h1[^>]*>([\s\S]*?)<\/h1>/)?.[1] ?? "";
      // the follow-up number stays amber, matching the FollowUps section heading below
      expect(headline).toContain('class="text-attention"');
      expect(headline).not.toContain("text-status-needs-ink");
      // the main-chat Needs-you dot and the Needs-you section count keep the system blue
      expect(html).toContain('class="size-1.5 rounded-full bg-status-needs"');
      expect(html).toContain("text-status-needs-ink");
      expect(html).not.toContain('class="size-1.5 rounded-full bg-attention"');
    } finally {
      fake.todos = [];
    }
  });
});
