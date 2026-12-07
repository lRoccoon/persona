// @vitest-environment jsdom
// The two marks the sidebar row carries and All Persona chats did not (#25035): Pinned (the sidebar says it by the group
// a chat sits in, which a flat page has no room for) and the to-do a chat works on.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { Session } from "../../lib/types";

const hub = vi.hoisted(() => ({
  fetched: [] as Session[],
  state: { assistant: null as unknown, sessions: {} as Record<string, unknown[]> },
  listeners: new Set<() => void>(),
}));
vi.mock("../../lib/api", async (original) => {
  const real = await original<typeof import("../../lib/api")>();
  return {
    ...real,
    api: vi.fn(async (path: string) => {
      if (path === "/assistant?archived=1") return { conversations: hub.fetched };
      throw new real.ApiError(404, "not found", {});
    }),
  };
});
vi.mock("../../lib/store", async (original) => {
  const real = await original<typeof import("../../lib/store")>();
  const { useSyncExternalStore } = await import("react");
  return {
    ...real,
    refreshAssistant: async () => {},
    onHubEvent: () => () => {},
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T): T =>
      useSyncExternalStore(
        (l) => (hub.listeners.add(l), () => void hub.listeners.delete(l)),
        () => select({ ...real.getState(), ...hub.state } as ReturnType<typeof real.getState>),
      ),
  };
});
import { History } from "./History";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.IS_REACT_ACT_ENVIRONMENT = true;
  g.matchMedia = (q: string) => ({ matches: q.includes("min-width"), addEventListener() {}, removeEventListener() {} });
});

const conv = (sid: string, p: Partial<Session> = {}): Session => ({
  machine_id: "server",
  session_id: sid,
  title: `对话 ${sid}`,
  status: "idle",
  assistant: true,
  updated_at: "2026-11-01T09:00:00Z",
  ...p,
} as Session);

let host: HTMLDivElement;
let root: Root;
const mount = async () => {
  root = createRoot(host);
  act(() => root.render(<History onToggleSidebar={() => {}} />));
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};
const row = (sid: string) => [...host.querySelectorAll("a")].find((a) => a.getAttribute("href")?.includes(`/persona/${sid}`));
const mark = (sid: string, name: string) => row(sid)?.querySelector(`[data-testid='${name}']`) as HTMLElement | null;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("All Persona chats rows", () => {
  it("marks a pinned chat and the chat a to-do is being worked on, and nothing on the others", async () => {
    hub.fetched = [conv("main"), conv("lead"), conv("with-todo", { todo: { id: "t1", title: "给物业的报修邮件" } }), conv("plain")];
    hub.state = {
      assistant: { machine_id: "server", main: "main", conversations: hub.fetched, leaders: ["lead"] },
      sessions: { server: hub.fetched },
    };
    await mount();

    expect(mark("lead", "row-pinned")).not.toBeNull();
    expect(mark("lead", "row-pinned")?.getAttribute("title")).toBe(t("sidebar.pinned"));
    expect(mark("plain", "row-pinned")).toBeNull();
    expect(mark("with-todo", "row-pinned")).toBeNull();

    // the to-do's title is what the mark says, as the sidebar row says it
    expect(mark("with-todo", "row-todo")?.getAttribute("aria-label")).toBe(t("sidebar.todo_tag", { title: "给物业的报修邮件" }));
    expect(mark("plain", "row-todo")).toBeNull();
    expect(mark("lead", "row-todo")).toBeNull();
  });
});
