// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { expect, it, vi } from "vitest";
import { machineID } from "../../lib/ids-wire";
import type { Todo } from "../../lib/todos";
import { AcceptanceEvidence } from "./AcceptanceEvidence";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.mock("../../lib/store", async () => {
  const actual = await vi.importActual<typeof import("../../lib/store")>("../../lib/store");
  return {
    ...actual,
    useStore: <T,>(selector: (state: ReturnType<typeof actual.getState>) => T) =>
      selector({ ...actual.getState(), features: ["todo_criterion_review"] }),
  };
});

const todo: Todo = { id: "demo", title: "Review export", created_at: "", updated_at: "" };
const url = "https://github.com/example/demo/pull/12";

it("keeps an old provider read as text without a manual refresh action", () => {
  const html = renderToStaticMarkup(<AcceptanceEvidence todo={{ ...todo, pr_status: {
    url, state: "open", draft: false, review: "required", checks: "pending", conflicts: false, checked_at: "2000-01-01T00:00:00Z",
  } }} entry={{ criterion: "Delivery", mark: "met", evidence: url }} />);
  expect(html).toContain("尚无近期成功");
  expect(html).not.toContain("<button");
  expect(html).not.toContain("重试状态");
  expect(html).not.toContain("刷新证据");
});

it("shows the observation time for a fresh PR without a refresh action", () => {
  const checkedAt = new Date(Date.now() - 60_000).toISOString();
  const html = renderToStaticMarkup(<AcceptanceEvidence todo={{ ...todo, pr_status: {
    url, state: "open", draft: false, review: "required", checks: "pending", conflicts: false, checked_at: checkedAt,
  } }} entry={{ criterion: "Delivery", mark: "met", evidence: url }} />);
  expect(html).toContain(`dateTime="${checkedAt}"`);
  expect(html).not.toContain("<button");
  expect(html).not.toContain("刷新证据");
});

it("falls back from a failed screenshot to one caption and keeps the file action", async () => {
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    await act(async () => root.render(<AcceptanceEvidence
      todo={{ ...todo, agents: [{ machine_id: machineID("box"), session_id: "worker", linked_at: "" }] }}
      entry={{ criterion: "Preview", mark: "open", artifacts: [{ kind: "image", machine_id: machineID("box"), path: "/tmp/example.png", label: "Screenshot" }] }}
    />));
    await act(async () => host.querySelector("img")!.dispatchEvent(new Event("error")));
    expect(host.querySelector("img")).toBeNull();
    expect(host.textContent).toBe("Screenshot");
    expect(host.querySelector("button")).not.toBeNull();
  } finally {
    await act(async () => root.unmount());
    host.remove();
  }
});
