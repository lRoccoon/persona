// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { SidebarDirectionEntry } from "./direction-conversations";
import type { LeaderCounts } from "./direction-names";
import {
  activeDirectionId,
  directionActivityTimeMs,
  directionFoldedCounts,
  directionRowKey,
  indexSessionActivityMs,
  partitionVisibleDirections,
} from "./sidebar-directions";
import type { Session } from "./types";

const conv = (session_id: string, extra: Partial<Session> = {}): Session => ({
  machine_id: "hub",
  session_id,
  title: session_id,
  cwd: "/persona",
  status: "idle",
  state: "idle",
  assistant: true,
  origin: "user",
  updated_at: "2026-12-10T10:00:00Z",
  ...extra,
});

beforeEach(() => {
  localStorage.clear();
});

afterEach(() => {
  localStorage.clear();
});

describe("partitionVisibleDirections", () => {
  const items = ["d1", "d2", "d3", "d4", "d5"].map((id) => ({ id }));

  it("returns every item with no overflow when maxVisible is 0 or >= length", () => {
    expect(partitionVisibleDirections(items, 0, false)).toEqual({
      visible: items,
      hidden: [],
      hasOverflow: false,
    });
    expect(partitionVisibleDirections(items, 5, false)).toEqual({
      visible: items,
      hidden: [],
      hasOverflow: false,
    });
    expect(partitionVisibleDirections(items, 8, false)).toEqual({
      visible: items,
      hidden: [],
      hasOverflow: false,
    });
  });

  it("slices head and tail when folded, and expands all when open", () => {
    const folded = partitionVisibleDirections(items, 3, false);
    expect(folded.visible.map((d) => d.id)).toEqual(["d1", "d2", "d3"]);
    expect(folded.hidden.map((d) => d.id)).toEqual(["d4", "d5"]);
    expect(folded.hasOverflow).toBe(true);

    const open = partitionVisibleDirections(items, 3, true);
    expect(open.visible.map((d) => d.id)).toEqual(["d1", "d2", "d3", "d4", "d5"]);
    expect(open.hidden).toEqual([]);
    expect(open.hasOverflow).toBe(true);
  });

  it("keeps an active overflow direction visible without showing an empty overflow toggle", () => {
    const activeMid = partitionVisibleDirections(items, 2, false, "d4");
    expect(activeMid.visible.map((d) => d.id)).toEqual(["d1", "d2", "d4"]);
    expect(activeMid.hidden.map((d) => d.id)).toEqual(["d3", "d5"]);
    expect(activeMid.hasOverflow).toBe(true);

    // When the only overflow item is active, nothing remains hidden.
    const onlyOverflowActive = partitionVisibleDirections(items.slice(0, 3), 2, false, "d3");
    expect(onlyOverflowActive.visible.map((d) => d.id)).toEqual(["d1", "d2", "d3"]);
    expect(onlyOverflowActive.hidden).toEqual([]);
    expect(onlyOverflowActive.hasOverflow).toBe(false);
  });
});

describe("directionRowKey, activeDirectionId, and directionFoldedCounts", () => {
  it("resolves active direction ids for both conversation-backed and external directions", () => {
    const entries: SidebarDirectionEntry[] = [
      { id: "lead-1", conversation: conv("lead-1") },
      { id: "ext-dir", external: { external: true, machine_id: "mac", session_id: "s-9" } },
      { id: "ext-bare", external: { external: true } },
    ];
    expect(directionRowKey(entries[0])).toBe("j:lead-1");
    expect(directionRowKey(entries[1])).toBe("s:mac/s-9");
    expect(directionRowKey(entries[2])).toBe("j:ext-bare");
    expect(activeDirectionId(entries, "j:lead-1")).toBe("lead-1");
    expect(activeDirectionId(entries, "s:mac/s-9")).toBe("ext-dir");
    expect(activeDirectionId(entries, "j:other")).toBeUndefined();
    expect(activeDirectionId(entries, undefined)).toBeUndefined();
  });

  it("summarizes needs-you, working (including subtree running), and unread counts by priority", () => {
    const entries: SidebarDirectionEntry[] = [
      { id: "d-needs-task", conversation: conv("d-needs-task") },
      { id: "d-needs-conv", conversation: conv("d-needs-conv", { state: "needs_you", status: "needs_you" }) },
      { id: "d-running-sub", conversation: conv("d-running-sub") },
      { id: "d-unread", conversation: conv("d-unread", { state: "unread", status: "done" }) },
      { id: "d-idle", conversation: conv("d-idle") },
      { id: "d-ext-run", external: { external: true, machine_id: "mac", session_id: "s-1" } },
    ];
    const counts = new Map<string, LeaderCounts>([
      ["d-needs-task", { running: true, needs_you: 2 }],
      ["d-running-sub", { running: true, needs_you: 0 }],
      ["d-ext-run", { running: true, needs_you: 0 }],
    ]);
    expect(directionFoldedCounts(entries, counts, (s) => s.state === "unread")).toEqual({
      needs_you: 2,
      working: 2,
      bg_waiting: 0,
      unread: 1,
    });
  });

  it("includes active work under conversation homes when computing pinned activity time", () => {
    const pinnedChat: SidebarDirectionEntry = {
      id: "chat-pinned",
      conversation: conv("chat-pinned", { updated_at: "2026-12-10T08:00:00Z" }),
    };
    const pinnedDir: SidebarDirectionEntry = {
      id: "dir-pinned",
      conversation: conv("dir-pinned", { updated_at: "2026-12-10T09:00:00Z" }),
    };
    const sessions = indexSessionActivityMs([
      conv("agent-under-chat", { machine_id: "mac", updated_at: "2026-12-10T12:30:00Z", assistant: undefined }),
    ]);
    const tree = {
      directions: [
        { id: "dir-pinned", name: "Dir", running: false, counts: { working: 0, needs_you: 0, stuck: 0, review: 0 } },
      ],
      conversations: [
        {
          id: "chat-pinned",
          name: "Chat",
          running: true,
          counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
          tasks: [
            {
              id: "todo-1",
              title: "Work",
              state: "working" as const,
              agents: [{ machine_id: "mac", session_id: "agent-under-chat", title: "Worker", state: "working" }],
            },
          ],
        },
      ],
    };
    expect(directionActivityTimeMs(pinnedChat, tree, sessions)).toBe(Date.parse("2026-12-10T12:30:00Z"));
    expect(directionActivityTimeMs(pinnedDir, tree, sessions)).toBe(Date.parse("2026-12-10T09:00:00Z"));
  });
});
