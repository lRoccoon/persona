// Interaction tests for the four space entries (#24958): the cards open the right panels, each panel talks to the
// right contract with the space scope, and the space filters keep only this track's rows. Synthetic fixtures only.
// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const fixtures = vi.hoisted(() => ({
  captures: [
    { id: "cap-1", client_id: "c1", created_at: "2026-12-05T10:00:00Z", source: "web", kind: "text", text: "Remember the tax deadline", status: "new", categories: [], tagged: true },
    { id: "cap-2", client_id: "c2", created_at: "2026-12-04T09:00:00Z", source: "web", kind: "url", url: "https://example.com/a", text: "", status: "filed", filed_to: { kind: "space_file", track: "money", ref: "inbox/link.md" }, categories: [], tagged: true },
  ],
  attention: { attention: { mode: "normal" }, modes: ["normal", "fragment", "immersive", "quiet"], can_write: true, max_minutes: 1440 },
  tasks: [
    { id: "task-1", title: "Weekly budget review", prompt: "Review the week", repeat: "daily", time: "09:00", weekdays: [], enabled: true, space: "money", fresh_each_run: false, next_run: "2026-12-08T09:00:00Z" },
    { id: "task-2", title: "Paused reminder", prompt: "Remind", repeat: "interval", every_minutes: 60, enabled: false, space: "money", fresh_each_run: true },
    { id: "task-3", title: "Health check", prompt: "Check", repeat: "daily", time: "08:00", enabled: true, space: "health" },
  ],
  recordings: [
    { id: "rec-1", started_at: "2026-12-05T11:00:00Z", name: "Budget meeting", kind: "meeting", space: "money", recap_state: "ready" },
    { id: "rec-2", started_at: "2026-12-03T14:00:00Z", kind: "note", space: "money", recap_state: "pending" },
    { id: "rec-3", started_at: "2026-12-02T10:00:00Z", name: "Health call", kind: "meeting", space: "health" },
  ],
}));

vi.mock("../../../lib/router", () => ({ navigate: vi.fn(), href: (r: unknown) => "#" + JSON.stringify(r), onLinkClick: vi.fn() }));

vi.mock("../../../lib/space-entries", async (orig) => {
  const actual = await orig<typeof import("../../../lib/space-entries")>();
  return {
    ...actual,
    listCaptures: vi.fn(async () => fixtures.captures),
    getAttention: vi.fn(async () => fixtures.attention),
    listAssistantTasks: vi.fn(async () => fixtures.tasks),
    listRecordings: vi.fn(async () => fixtures.recordings),
    createCapture: vi.fn(async () => ({ id: "cap-new", status: "new" })),
    setAttention: vi.fn(async (input: { mode: string; until?: string; focus?: unknown }) => ({
      attention: { mode: input.mode, until: input.mode === "normal" ? undefined : new Date(Date.now() + 3_600_000).toISOString(), focus: input.focus ?? null },
      modes: ["normal", "fragment", "immersive", "quiet"],
      can_write: true,
      max_minutes: 1440,
    })),
    createSpaceTask: vi.fn(async (input: { title: string }) => ({ id: "task-new", title: input.title, enabled: true, space: "money" })),
    setSpaceTaskEnabled: vi.fn(async (task: { id: string }, enabled: boolean) => ({ ...task, enabled })),
    deleteAssistantTask: vi.fn(async () => undefined),
  };
});

import { navigate } from "../../../lib/router";
import * as entries from "../../../lib/space-entries";
import { t } from "../../../i18n";
import { SpaceEntriesSection } from "./SpaceEntriesSection";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 10; i++) await act(async () => { await Promise.resolve(); });
};

async function waitForTestId(testId: string, timeoutMs = 5000): Promise<HTMLElement> {
  const start = Date.now();
  while (Date.now() - start < timeoutMs) {
    const el = document.querySelector<HTMLElement>(`[data-testid="${testId}"]`);
    if (el) return el;
    await act(async () => { await new Promise((r) => setTimeout(r, 10)); });
  }
  throw new Error(`timed out waiting for ${testId}`);
}

const typeInto = (node: HTMLInputElement | HTMLTextAreaElement, value: string) =>
  act(async () => {
    const proto = node instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(node, value);
    node.dispatchEvent(new Event("input", { bubbles: true }));
  });

const click = async (el: Element | null) => {
  if (!el) throw new Error("click target missing");
  await act(async () => { (el as HTMLElement).click(); });
  await flush();
};

beforeEach(() => {
  vi.clearAllMocks();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("SpaceEntriesSection", () => {
  it("renders the four entry cards with space-scoped counts", async () => {
    act(() => root.render(<SpaceEntriesSection slug="money" spaceTitle="Money" />));
    await flush();
    for (const id of ["space-entry-card-captures", "space-entry-card-attention", "space-entry-card-tasks", "space-entry-card-recordings"]) {
      expect(document.querySelector(`[data-testid="${id}"]`)).not.toBeNull();
    }
    const capturesCard = document.querySelector('[data-testid="space-entry-card-captures"]')!;
    expect(capturesCard.getAttribute("aria-label") ?? capturesCard.textContent).toContain(t("space-entries.card_captures_title"));
    expect(capturesCard.querySelector(`[aria-label="${t("space-entries.aria_captures_count", { count: "1" })}"]`)).not.toBeNull();
    const tasksCard = document.querySelector('[data-testid="space-entry-card-tasks"]')!;
    expect(tasksCard.querySelector(`[aria-label="${t("space-entries.aria_tasks_count", { count: "1" })}"]`)).not.toBeNull();
    const recordingsCard = document.querySelector('[data-testid="space-entry-card-recordings"]')!;
    expect(recordingsCard.querySelector(`[aria-label="${t("space-entries.aria_recordings_count", { count: "2" })}"]`)).not.toBeNull();
  });

  it("creates a capture with source web and the space hint when the space takes captures", async () => {
    act(() => root.render(<SpaceEntriesSection slug="money" spaceTitle="Money" captureTarget />));
    await flush();
    await click(document.querySelector('[data-testid="space-entry-card-captures"]'));
    await waitForTestId("space-entry-panel-captures");
    await flush();

    await typeInto(document.querySelector<HTMLTextAreaElement>('[data-testid="space-capture-text"]')!, "Buy office chairs");
    await click(document.querySelector('[data-testid="space-capture-submit"]'));

    expect(entries.createCapture).toHaveBeenCalledTimes(1);
    // The panel owns the space scope and kind; the client module adds source:"web" and the client id.
    const call = vi.mocked(entries.createCapture).mock.calls[0]?.[0];
    expect(call).toMatchObject({ text: "Buy office chairs", kind: "text", spaceHint: "money" });
    expect(document.querySelector('[data-testid="space-capture-submit"]')?.textContent).toContain(t("space-entries.capture_add"));
  });

  it("omits space_hint and uses generic copy when the space is not a capture target", async () => {
    act(() => root.render(<SpaceEntriesSection slug="health" spaceTitle="Health" captureTarget={false} />));
    await flush();
    await click(document.querySelector('[data-testid="space-entry-card-captures"]'));
    await waitForTestId("space-entry-panel-captures");
    await flush();

    await typeInto(document.querySelector<HTMLTextAreaElement>('[data-testid="space-capture-text"]')!, "A note for the hub to sort");
    await click(document.querySelector('[data-testid="space-capture-submit"]'));

    expect(entries.createCapture).toHaveBeenCalledTimes(1);
    const call = vi.mocked(entries.createCapture).mock.calls[0]?.[0];
    expect(call).toMatchObject({ text: "A note for the hub to sort", kind: "text" });
    // No space_hint: the server rejects hints for health/archived/capture_target=false tracks with 400.
    expect(call?.spaceHint).toBeUndefined();
    expect(document.querySelector('[data-testid="space-capture-submit"]')?.textContent).toContain(t("space-entries.capture_add_generic"));
    expect(document.querySelector<HTMLTextAreaElement>('[data-testid="space-capture-text"]')?.placeholder).toBe(t("space-entries.capture_note_placeholder_generic"));
  });

  it("labels captures from every real source instead of hard-coding Web", async () => {
    const nonWeb = [
      { id: "cw", client_id: "w1", created_at: "2026-12-05T10:00:00Z", source: "watch", kind: "text", text: "Watch note", status: "new", categories: [], tagged: true },
      { id: "cs", client_id: "s1", created_at: "2026-12-05T11:00:00Z", source: "shortcut", kind: "text", text: "Shortcut note", status: "sorted", categories: [], tagged: true },
      { id: "cx", client_id: "x1", created_at: "2026-12-05T12:00:00Z", source: "future-source", kind: "text", text: "Newer source", status: "new", categories: [], tagged: true },
    ];
    const impl = vi.mocked(entries.listCaptures).getMockImplementation();
    vi.mocked(entries.listCaptures).mockImplementation(async () => nonWeb as never);
    try {
      act(() => root.render(<SpaceEntriesSection slug="money" spaceTitle="Money" />));
      await flush();
      await click(document.querySelector('[data-testid="space-entry-card-captures"]'));
      await waitForTestId("space-capture-list");
      await flush();

      const sourceSpans = document.querySelectorAll('[data-testid="space-capture-source"]');
      expect(sourceSpans.length).toBe(3);
      expect(document.body.textContent).toContain(t("space-entries.capture_source_watch"));
      expect(document.body.textContent).toContain(t("space-entries.capture_source_shortcut"));
      // Unknown newer sources fall back to the raw wire string.
      expect(document.body.textContent).toContain("future-source");
      // The old hard-coded Web label must not be attached to these rows.
      expect([...sourceSpans].every((s) => s.textContent !== t("space-entries.capture_source_web"))).toBe(true);
    } finally {
      vi.mocked(entries.listCaptures).mockImplementation(impl!);
    }
  });

  it("turns an active attention mode back to normal from the banner button", async () => {
    const active = {
      attention: { mode: "immersive", until: new Date(Date.now() + 3_600_000).toISOString(), focus: { track: "money" } },
      modes: ["normal", "fragment", "immersive", "quiet"], can_write: true, max_minutes: 1440,
    };
    const impl = vi.mocked(entries.getAttention).getMockImplementation();
    vi.mocked(entries.getAttention).mockImplementation(async () => active as never);
    try {
      act(() => root.render(<SpaceEntriesSection slug="money" spaceTitle="Money" />));
      await flush();
      await click(document.querySelector('[data-testid="space-entry-card-attention"]'));
      await waitForTestId("space-entry-panel-attention");
      await waitForTestId("space-attention-off");
      await flush();

      await click(document.querySelector('[data-testid="space-attention-off"]'));
      expect(entries.setAttention).toHaveBeenCalledWith(expect.objectContaining({ mode: "normal" }));
    } finally {
      vi.mocked(entries.getAttention).mockImplementation(impl!);
    }
  });

  it("sets immersive attention focused on this space", async () => {
    act(() => root.render(<SpaceEntriesSection slug="money" spaceTitle="Money" />));
    await flush();
    await click(document.querySelector('[data-testid="space-entry-card-attention"]'));
    await waitForTestId("space-entry-panel-attention");
    await flush();

    await click(document.querySelector('[data-testid="space-attention-mode-immersive"]'));
    await click(document.querySelector('[data-testid="space-attention-duration-120"]'));
    await click(document.querySelector('[data-testid="space-attention-apply"]'));

    expect(entries.setAttention).toHaveBeenCalledWith({ mode: "immersive", minutes: 120, focus: { track: "money" } });
  });

  it("creates a weekday task with topic policy new, toggles it and deletes it", async () => {
    act(() => root.render(<SpaceEntriesSection slug="money" spaceTitle="Money" />));
    await flush();
    await click(document.querySelector('[data-testid="space-entry-card-tasks"]'));
    await waitForTestId("space-entry-panel-tasks");
    await flush();

    await typeInto(document.querySelector<HTMLInputElement>('[data-testid="space-task-name"]')!, "Daily standup digest");
    await typeInto(document.querySelector<HTMLTextAreaElement>('[data-testid="space-task-prompt"]')!, "Collect yesterday's standups");
    await click(document.querySelector('[data-testid="space-task-schedule-weekdays"]'));
    await click(document.querySelector('[data-testid="space-task-topic-new"]'));
    await click(document.querySelector('[data-testid="space-task-create"]'));

    expect(entries.createSpaceTask).toHaveBeenCalledWith(
      expect.objectContaining({ space: "money", title: "Daily standup digest", schedule: "weekdays", topicPolicy: "new", time: "09:00" }),
    );

    // The first money task is enabled; its switch is the row's role="switch".
    const switches = document.querySelectorAll<HTMLButtonElement>('[data-testid="space-task-list"] [role="switch"]');
    expect(switches.length).toBe(2); // task-1 on, task-2 off (both money rows)
    await click(switches[0]);
    expect(entries.setSpaceTaskEnabled).toHaveBeenCalledWith(expect.objectContaining({ id: "task-1" }), false);

    await click(document.querySelector('[data-testid="space-task-delete"]'));
    await waitForTestId("space-task-delete-confirm");
    await click(document.querySelector('[data-testid="space-task-delete-confirm"]'));
    expect(entries.deleteAssistantTask).toHaveBeenCalledWith("task-1");
  });

  it("lists only this space's recordings and opens the detail route", async () => {
    act(() => root.render(<SpaceEntriesSection slug="money" spaceTitle="Money" />));
    await flush();
    await click(document.querySelector('[data-testid="space-entry-card-recordings"]'));
    await waitForTestId("space-entry-panel-recordings");
    await flush();

    const rows = document.querySelectorAll('[data-testid="space-recording-row"]');
    expect(rows.length).toBe(2);
    expect(document.body.textContent).toContain("Budget meeting");
    expect(document.body.textContent).not.toContain("Health call");

    await click(document.querySelector('[data-testid="space-recording-open"]'));
    expect(navigate).toHaveBeenCalledWith({ name: "kb", kind: "recordings", id: "rec-1" });
  });
});
