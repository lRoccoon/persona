// Pure contract tests for the four space entries' client module (#24958): request bodies must match the server's
// validated wire contracts (server/internal/assistant/schedule/schedule_space.go, assistantwire/captures.go,
// assistantwire/attention.go, recordingwire/recordings.go), and the space filters must keep only one track's rows.
// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import type { Task } from "./routines";
import {
  attentionActive,
  attentionRemainingMs,
  enabledTaskCount,
  newCaptureClientId,
  normalizeCaptureUrl,
  pendingCaptureCount,
  recordingsForSpace,
  spaceTaskBody,
  tasksForSpace,
  type AttentionState,
  type Capture,
  type SpaceRecordingRow,
} from "./space-entries";

const task = (over: Partial<Task> = {}): Task => ({
  id: "t1",
  title: "Weekly review",
  prompt: "Review the week",
  repeat: "daily",
  enabled: true,
  ...over,
});

describe("capture helpers", () => {
  it("mints a unique client id per capture", () => {
    const a = newCaptureClientId();
    const b = newCaptureClientId();
    expect(a).toBeTruthy();
    expect(a).not.toBe(b);
  });

  it("normalizes pasted links with and without a scheme and rejects junk", () => {
    expect(normalizeCaptureUrl("example.com/article")).toBe("https://example.com/article");
    expect(normalizeCaptureUrl("https://example.com/a?b=1")).toBe("https://example.com/a?b=1");
    expect(normalizeCaptureUrl("http://localhost:8080/x")).toBe("http://localhost:8080/x");
    expect(normalizeCaptureUrl("not a link")).toBeNull();
    expect(normalizeCaptureUrl("ftp://example.com")).toBeNull();
    expect(normalizeCaptureUrl("   ")).toBeNull();
  });

  it("counts only captures still waiting for the sorter", () => {
    const captures = [
      { id: "1", status: "new" },
      { id: "2", status: "failed" },
      { id: "3", status: "sorted" },
      { id: "4", status: "filed" },
    ] as Capture[];
    expect(pendingCaptureCount(captures)).toBe(2);
    expect(pendingCaptureCount([])).toBe(0);
  });
});

describe("attention state", () => {
  const future = new Date(Date.now() + 3600_000).toISOString();
  const past = new Date(Date.now() - 60_000).toISOString();

  it("is active only for a known timed mode whose until is still future", () => {
    expect(attentionActive({ mode: "immersive", until: future })).toBe(true);
    expect(attentionActive({ mode: "fragment", until: past })).toBe(false);
    expect(attentionActive({ mode: "quiet" })).toBe(false);
    expect(attentionActive({ mode: "normal", until: future })).toBe(false);
    expect(attentionActive(null)).toBe(false);
    expect(attentionActive({ mode: "weird", until: future } as AttentionState)).toBe(false);
  });

  it("reports the remaining milliseconds and floors at zero", () => {
    expect(attentionRemainingMs({ until: future })).toBeGreaterThan(3_500_000);
    expect(attentionRemainingMs({ until: past })).toBe(0);
    expect(attentionRemainingMs(null)).toBe(0);
  });
});

describe("space task request body", () => {
  it("builds a daily body with the chosen clock time and the space/topic fields", () => {
    expect(
      spaceTaskBody({ space: "money", title: "Budget review", prompt: "Summarize", schedule: "daily", time: "08:30", topicPolicy: "continue" }),
    ).toEqual({
      title: "Budget review",
      prompt: "Summarize",
      enabled: true,
      space: "money",
      topic_policy: "continue",
      repeat: "daily",
      time: "08:30",
      weekdays: [],
      every_minutes: 0,
    });
  });

  it("sends Monday–Friday weekdays for the weekdays preset", () => {
    const body = spaceTaskBody({ space: "work", title: "Standup notes", prompt: "Collect", schedule: "weekdays", time: "09:00", topicPolicy: "new" });
    expect(body.weekdays).toEqual([1, 2, 3, 4, 5]);
    expect(body.topic_policy).toBe("new");
  });

  it("builds an interval body within the server's 5..10080 minute bounds", () => {
    const body = spaceTaskBody({ space: "home", title: "Water plants", prompt: "Remind", schedule: "interval", everyMinutes: 360, topicPolicy: "continue" });
    expect(body).toMatchObject({ repeat: "interval", every_minutes: 360, time: "", weekdays: [] });
    expect(body.every_minutes).toBeGreaterThanOrEqual(5);
    expect(body.every_minutes).toBeLessThanOrEqual(7 * 24 * 60);
  });

  it("trims title and prompt", () => {
    const body = spaceTaskBody({ space: "s", title: "  T  ", prompt: "  P  ", schedule: "daily", time: "09:00", topicPolicy: "continue" });
    expect(body.title).toBe("T");
    expect(body.prompt).toBe("P");
  });
});

describe("space filters and counts", () => {
  const tasks = [
    task({ id: "a", space: "money", enabled: true }),
    task({ id: "b", space: "money", enabled: false }),
    task({ id: "c", space: "health", enabled: true }),
    task({ id: "d", enabled: true }), // the assistant's own space: no `space` field
  ];

  it("keeps only the named track's tasks", () => {
    expect(tasksForSpace(tasks, "money").map((t) => t.id)).toEqual(["a", "b"]);
    expect(tasksForSpace(tasks, "health").map((t) => t.id)).toEqual(["c"]);
    expect(tasksForSpace(tasks, "other")).toEqual([]);
  });

  it("counts enabled tasks in a list", () => {
    expect(enabledTaskCount(tasksForSpace(tasks, "money"))).toBe(1);
    expect(enabledTaskCount(tasks)).toBe(3);
  });

  it("filters recordings by the row's space slug", () => {
    const recordings = [
      { id: "r1", space: "money" },
      { id: "r2", space: "money" },
      { id: "r3", space: "health" },
      { id: "r4" },
    ] as SpaceRecordingRow[];
    expect(recordingsForSpace(recordings, "money").map((r) => r.id)).toEqual(["r1", "r2"]);
    expect(recordingsForSpace(recordings, "health").map((r) => r.id)).toEqual(["r3"]);
    expect(recordingsForSpace(recordings, "none")).toEqual([]);
  });
});
