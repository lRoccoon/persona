// @vitest-environment jsdom
// Tests for the dedicated integrations_v2 Data Flow view (IntegrationsFlow.tsx),
// reusable PolicySummaryRow + immediate ChannelDefaultsDialog refresh,
// semantic-token SourcesGraph filters + explicit assistant scoping (#18065),
// independent done_only finished-work section (#18047), and legacy SourcesUI compatibility.
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  features: ["connectors", "lark", "source_subscriptions", "inbox_sources", "inbox_sources_graph"] as string[],
  askCalls: [] as { text: string; assistantId: string }[],
}));

vi.mock("../../../lib/store", async (original) => {
  const real = await original<typeof import("../../../lib/store")>();
  const { useRef } = await import("react");
  return {
    ...real,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T): T => {
      // Register a real React hook slot so conditional useStore / feature-hook calls violate Rules of Hooks in tests.
      useRef(null);
      return select({
        ...real.getState(),
        features: state.features,
        todos: [],
        assistant: { manager: "assistant", machine_id: "", conversations: [], integrations_v2: true },
      });
    },
    useLarkOn: () => {
      useRef(null);
      return state.features.includes("lark");
    },
    onHubEvent: () => () => {},
  };
});

vi.mock("../../../lib/mail", () => ({
  useMailboxEnabled: () => state.features.includes("module.mail"),
}));

vi.mock("../ExtensionView", async (original) => {
  const real = await original<typeof import("../ExtensionView")>();
  return {
    ...real,
    ExtensionUI: ({ extension, ui, state: uiState, manager }: { extension: string; ui: string; state?: string; manager?: string }) => (
      <div
        data-mock-sources-list
        data-extension={extension}
        data-ui={ui}
        data-state={uiState ?? ""}
        data-manager={manager ?? ""}
      >
        Declarative Subscription List
      </div>
    ),
    askAssistant: (text: string, assistantId: string) => {
      state.askCalls.push({ text, assistantId });
    },
  };
});

import { initI18n, t } from "../../../i18n";
import { resetManagerChoice, setRosterDefault } from "../../../lib/manager-choice";
import { loadRoster, resetRoster } from "../../../lib/managers";
import { filterSourcesGraph, type SourcesGraph } from "../../../lib/sources-graph";
import {
  readExternalPoliciesBatch,
  resetExternalPolicyBatchSupport,
  type BindingMatch,
  type ExternalPolicy,
  type ExternalRef,
} from "../../../features/external-sources/api";
import { refKey } from "../../../features/external-sources/draft";
import { formatPolicySummary, PolicySummaryGroup, PolicySummaryRow } from "../../../features/external-sources/PolicySummaryRow";
import { SourcesUI } from "../../subscriptions/SourcesUI";
import { IntegrationsFlow } from "./IntegrationsFlow";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const SAMPLE_GRAPH: SourcesGraph = {
  extensions: [
    { id: "github", name: "GitHub", line: "1 source" },
    { id: "larkx", name: "LarkX", line: "1 source" },
  ],
  reads: [
    { id: "r_gh", extension: "github", title: "GitHub API", direct: true },
    { id: "r_lark", extension: "larkx", title: "Lark Bot" },
  ],
  sources: [
    {
      id: "s.gh_pr",
      read: "r_gh",
      kind: "subscription",
      name: "PR Reviews",
      icon: "bell",
      color: "blue",
      line: "Reading pull requests every 10 minutes.",
      reading: true,
      to: ["inbox", "kb"],
      state: JSON.stringify({ p: "source", id: "sub_gh_pr" }),
      ask: "persona://ask?text=Help+me+configure+GitHub+PR+Reviews",
    },
    {
      id: "s.lark_wiki",
      read: "r_lark",
      kind: "subscription",
      name: "Team Wiki Updates",
      icon: "book",
      color: "orange",
      line: "Paused due to rate limit.",
      badge: { text: "Rate limited", tone: "orange" },
      reading: false,
      to: ["kb"],
      state: JSON.stringify({ p: "source", id: "sub_lark_wiki" }),
      ask: "persona://ask?text=Fix+Team+Wiki+Updates",
    },
  ],
  destinations: [
    { id: "inbox", name: "Inbox", line: "1 source", sources: 1, reading: 1 },
    { id: "kb", name: "Knowledge", line: "2 sources", sources: 2, reading: 1 },
  ],
};

const ok = (data: unknown, status = 200) => Response.json(data, { status });

let host: HTMLDivElement;
let root: Root;
let origClientWidth: PropertyDescriptor | undefined;

const render = (node: ReactNode) => act(async () => root.render(node));
const wait = (check: () => void) => vi.waitFor(async () => { await act(async () => {}); check(); });
const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');
const findButton = (label: string, scope: ParentNode = document) =>
  [...scope.querySelectorAll<HTMLButtonElement>("button")].find(
    (b) => b.getAttribute("aria-label") === label || b.textContent?.trim() === label,
  );
const clickButton = async (label: string, scope: ParentNode = document) => {
  await wait(() => expect(findButton(label, scope)).toBeTruthy());
  await act(async () => findButton(label, scope)!.click());
};
function dialogField<T extends HTMLInputElement | HTMLSelectElement>(label: string): T {
  return [...dialog()!.querySelectorAll("label")].find((l) => l.textContent === label)!.control as T;
}
const fillDialog = async (label: string, value: string) => act(async () => {
  const control = dialogField(label);
  Object.getOwnPropertyDescriptor(Object.getPrototypeOf(control), "value")!.set!.call(control, value);
  control.dispatchEvent(new Event(control instanceof HTMLSelectElement ? "change" : "input", { bubbles: true }));
});

beforeEach(async () => {
  await initI18n("en");
  resetManagerChoice();
  resetRoster();
  resetExternalPolicyBatchSupport();
  setRosterDefault("assistant");
  state.features = ["connectors", "lark", "module.mail", "source_subscriptions", "inbox_sources", "inbox_sources_graph"];
  state.askCalls = [];
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: false,
    media: query,
    addListener() {},
    removeListener() {},
    addEventListener() {},
    removeEventListener() {},
  }));
  origClientWidth = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");
  Object.defineProperty(HTMLElement.prototype, "clientWidth", { configurable: true, get: () => 1040 });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  if (origClientWidth) Object.defineProperty(HTMLElement.prototype, "clientWidth", origClientWidth);
  else delete (HTMLElement.prototype as { clientWidth?: number }).clientWidth;
  vi.unstubAllGlobals();
  resetManagerChoice();
  resetRoster();
  resetExternalPolicyBatchSupport();
  await initI18n("zh-Hans");
});

describe("formatPolicySummary & filterSourcesGraph helpers", () => {
  it("formats empty, digest-interval, realtime/owner, and custom-filter policies cleanly", () => {
    expect(formatPolicySummary(undefined)).toBe("Follows Persona default");
    expect(formatPolicySummary({})).toBe("Follows Persona default");
    expect(formatPolicySummary({ mode: "digest", digest_interval_minutes: 60, action_role: "fyi" }))
      .toBe("Send a digest (every 60 min) · For information only");
    expect(formatPolicySummary({ mode: "realtime", action_role: "owner", new_item_policy: "auto_todo" }))
      .toBe("Send immediately · Handle updates · Create a to-do automatically");
    expect(formatPolicySummary({ pre_filter: { keywords: ["urgent"] } })).toBe("Custom filters");
    expect(formatPolicySummary({ pre_filter: {} })).toBe("No filter");
  });

  it("projects SourcesGraph cleanly by filter without orphan reads or extensions", () => {
    const issues = filterSourcesGraph(SAMPLE_GRAPH, "idle");
    expect(issues.sources.map((s) => s.id)).toEqual(["s.lark_wiki"]);
    expect(issues.extensions.map((e) => e.id)).toEqual(["larkx"]);
    expect(issues.reads.map((r) => r.id)).toEqual(["r_lark"]);
    expect(issues.destinations.map((d) => d.id)).toEqual(["kb"]);

    const inboxOnly = filterSourcesGraph(SAMPLE_GRAPH, "inbox");
    expect(inboxOnly.sources.map((s) => s.id)).toEqual(["s.gh_pr"]);
    expect(inboxOnly.extensions.map((e) => e.id)).toEqual(["github"]);
  });
});

describe("PolicySummaryRow + ChannelDefaultsDialog immediate refresh", () => {
  it("loads the current policy summary and updates immediately when saved in ChannelDefaultsDialog", async () => {
    const policies = new Map<string, ExternalPolicy>([
      [refKey({ provider: "github" }), { mode: "digest", digest_interval_minutes: 30, action_role: "fyi" }],
    ]);
    const calls: { method: string; manager: string | null; ref: ExternalRef | null }[] = [];

    vi.stubGlobal("fetch", vi.fn(async (address: string, options: RequestInit = {}) => {
      const url = new URL(address, "https://app.example.test");
      const path = url.pathname.replace(/^\/api\/v1/, "");
      const method = options.method ?? "GET";
      const manager = new Headers(options.headers).get("X-Persona-Manager");
      const externalRef = JSON.parse(url.searchParams.get("external_ref") ?? "null") as ExternalRef | null;
      if (path === "/managers") return ok({ default: "assistant", managers: [
        { id: "assistant", name: "Home", online: true }, { id: "work-assistant", name: "Work", online: true },
      ] });
      if (path === "/assistant/external-source-policies" && externalRef) {
        calls.push({ method, manager, ref: externalRef });
        const key = refKey(externalRef);
        if (method === "PUT") {
          const next = JSON.parse(String(options.body ?? "{}")) as ExternalPolicy;
          policies.set(key, next);
          return ok({ external_ref: externalRef, policy: next });
        }
        return ok({ external_ref: externalRef, policy: policies.get(key) ?? {} });
      }
      return ok({});
    }));

    const onSaved = vi.fn();
    await render(
      <PolicySummaryRow
        manager="work-assistant"
        externalRef={{ provider: "github" }}
        label="GitHub"
        onSaved={onSaved}
      />,
    );

    await wait(() => {
      expect(host.querySelector("[data-policy-summary]")?.textContent).toBe("Send a digest (every 30 min) · For information only");
    });

    // Click row to open ChannelDefaultsDialog
    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-policy-summary-row] button")!.click();
    });
    await wait(() => expect(dialog()?.textContent).toContain("Channel defaults"));

    // Update forwarding mode & responsibility and save
    await fillDialog("Forwarding", "realtime");
    await fillDialog("Responsibility", "owner");
    await clickButton("Save", dialog()!);

    // Dialog closes and summary text immediately reflects saved policy without waiting for reload
    await wait(() => {
      expect(dialog()).toBeNull();
      expect(host.querySelector("[data-policy-summary]")?.textContent).toBe("Send immediately · Handle updates");
    });
    expect(onSaved).toHaveBeenCalledWith({ provider: "github" }, { mode: "realtime", action_role: "owner" });
    expect(calls.some((c) => c.method === "PUT" && c.manager === "work-assistant")).toBe(true);
  });
});

describe("IntegrationsFlow secondary tabs, graph filters, explicit assistant scope, and connected work", () => {
  it("renders underline tabs (no stacked Segmented), filters graph, keeps explicit assistant scope on askAssistant, refreshes PolicySummaryRow, shows independent done_only finished work, and preserves legacy SourcesUI", async () => {
    const policies = new Map<string, ExternalPolicy>([
      [refKey({ provider: "github" }), { mode: "realtime", action_role: "owner" }],
      [refKey({ provider: "lark" }), {}],
      [refKey({ provider: "mail", channel: "acct-1" }), { mode: "digest", digest_interval_minutes: 60, action_role: "fyi" }],
    ]);
    let inboxTodoForward = false;
    const summaryRequests: { manager: string | null; doneOnly: string | null }[] = [];
    let releaseFinished: ((res: Response) => void) | null = null;
    let failFirstFinished = true;

    const activeBindings: BindingMatch[] = Array.from({ length: 6 }, (_, i) => ({
      external_ref: { provider: "github", container: { kind: "repository", id: "example/web" }, item: { kind: "pull_request", id: String(10 + i) } },
      target_kind: "todo",
      target_id: `open-${i + 1}`,
      target_title: `Active PR Task ${i + 1}`,
      source: "repository_link",
      repository_role: "delivery",
    }));
    const finishedBindings: BindingMatch[] = [
      {
        external_ref: { provider: "github", container: { kind: "repository", id: "example/web" }, item: { kind: "issue", id: "99" } },
        target_kind: "todo",
        target_id: "done-1",
        target_title: "Shipped Flow Redesign",
        target_status: "completed",
        source: "repository_link",
        repository_role: "delivery",
      },
      {
        external_ref: { provider: "lark", container: { kind: "chat", id: "chat/Old" } },
        target_kind: "todo",
        target_id: "cancelled-1",
        target_title: "Cancelled Migration Draft",
        target_status: "cancelled",
        target_done: true,
        source: "explicit",
        binding_id: "bind-cancelled-1",
      },
    ];

    vi.stubGlobal("fetch", vi.fn(async (address: string, options: RequestInit = {}) => {
      const url = new URL(address, "https://app.example.test");
      const path = url.pathname.replace(/^\/api\/v1/, "");
      const method = options.method ?? "GET";
      const manager = new Headers(options.headers).get("X-Persona-Manager");

      if (path === "/managers") {
        return ok({
          managers: [
            { id: "assistant", name: "Main Persona", default: true, state: "online" },
            { id: "work-assistant", name: "Work Assistant", default: false, state: "online" },
          ],
        });
      }
      if (path === "/subscriptions/-/graph") return ok(SAMPLE_GRAPH);
      if (path === "/mail/accounts") return ok({ accounts: [{ id: "acct-1", email: "alice@example.com", name: "Work Mail" }] });
      if (path === "/assistant") {
        if (method === "PUT") {
          const body = JSON.parse(String(options.body ?? "{}")) as { inbox_todo_forward?: boolean };
          if (typeof body.inbox_todo_forward === "boolean") inboxTodoForward = body.inbox_todo_forward;
        }
        return ok({ inbox_todo_forward: inboxTodoForward });
      }
      if (path === "/assistant/external-source-bindings/summary") {
        summaryRequests.push({ manager, doneOnly: url.searchParams.get("done_only") });
        if (url.searchParams.get("done_only") === "true") {
          if (failFirstFinished) {
            failFirstFinished = false;
            return new Promise<Response>((resolve) => { releaseFinished = resolve; });
          }
          return ok({ bindings: finishedBindings, total_count: finishedBindings.length, done_only_supported: true });
        }
        return ok({
          bindings: activeBindings,
          total_count: activeBindings.length,
          omitted_done_count: finishedBindings.length,
          done_only_supported: true,
        });
      }
      if (path === "/assistant/external-source-policies") {
        const externalRef = JSON.parse(url.searchParams.get("external_ref") ?? "null") as ExternalRef;
        const key = refKey(externalRef);
        if (method === "PUT") {
          const next = JSON.parse(String(options.body ?? "{}")) as ExternalPolicy;
          policies.set(key, next);
          return ok({ external_ref: externalRef, policy: next });
        }
        return ok({ external_ref: externalRef, policy: policies.get(key) ?? {} });
      }
      return ok({});
    }));

    await loadRoster();

    const onOpenSource = vi.fn();
    const onOpenSent = vi.fn();
    await render(
      <IntegrationsFlow
        manager="work-assistant"
        reloadKey={0}
        onOpenSource={onOpenSource}
        onOpenSent={onOpenSent}
      />,
    );

    // 1. Default tab is Flow overview, with underline tablist and zero inner Segmented
    await wait(() => expect(host.querySelector('[data-flow-panel="overview"]')).not.toBeNull());
    expect(host.querySelectorAll('[role="tab"]')).toHaveLength(3);
    expect(host.querySelector('[data-flow-tabs] [data-tab="overview"]')?.getAttribute("aria-selected")).toBe("true");
    expect(host.querySelector('[data-tab="rules"] [data-count-badge]')?.textContent).toBe("6");
    // No stacked Segmented inside IntegrationsFlow
    expect(host.querySelector('.seg-thumb')).toBeNull();
    // Legend & quick filter chips rendered in wide view
    await wait(() => expect(host.textContent).toContain("PR Reviews"));
    expect(host.querySelector("[data-sources-graph-legend]")).not.toBeNull();
    expect(host.querySelector("[data-sources-graph-legend]")?.textContent).toContain("Paused or failing");
    expect(host.querySelector('[data-graph-filter="idle"]')?.textContent).toContain("Paused or failing 1");

    // Quick filter switches graph to issues only, then back to all
    await act(async () => host.querySelector<HTMLButtonElement>('[data-graph-filter="idle"]')!.click());
    await wait(() => {
      expect(host.textContent).toContain("Team Wiki Updates");
      expect(host.textContent).not.toContain("PR Reviews");
    });

    // Picking a source opens detail bar with "Open Settings" & "Set Up with Work Assistant" (explicit target assistant scope!)
    const wikiNode = [...host.querySelectorAll<HTMLButtonElement>("[data-sources-graph-canvas] button")]
      .find((b) => b.textContent?.includes("Team Wiki Updates"))!;
    await act(async () => wikiNode.click());
    await wait(() => expect(host.querySelector("[data-sources-graph-details]")).not.toBeNull());
    await clickButton("Open Settings", host.querySelector("[data-sources-graph-details]")!);
    expect(onOpenSource).toHaveBeenCalledWith(JSON.stringify({ p: "source", id: "sub_lark_wiki" }));
    await clickButton("Set Up with Work Assistant", host.querySelector("[data-sources-graph-details]")!);
    expect(state.askCalls).toEqual([{ text: "Fix Team Wiki Updates", assistantId: "work-assistant" }]);

    // 2. Keyboard arrow right switches to Tab 2 ("Rules & connected work")
    const overviewTab = host.querySelector<HTMLButtonElement>('[data-flow-tabs] [data-tab="overview"]')!;
    await act(async () => {
      overviewTab.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }));
    });
    await wait(() => expect(host.querySelector('[data-flow-panel="rules"]')).not.toBeNull());
    expect(host.querySelector('[data-flow-tabs] [data-tab="rules"]')?.getAttribute("aria-selected")).toBe("true");

    // Global PR/Issue forwarding switch works
    const forwardSelector = `[role="switch"][aria-label="${t("settings-assistantsettings.inbox_todo_forward")}"]`;
    await wait(() => expect(host.querySelector(forwardSelector)).not.toBeNull());
    const forwardSwitch = host.querySelector<HTMLButtonElement>(forwardSelector)!;
    expect(forwardSwitch.getAttribute("aria-checked")).toBe("false");
    await act(async () => forwardSwitch.click());
    await wait(() => expect(forwardSwitch.getAttribute("aria-checked")).toBe("true"));

    // PolicySummaryRows show active channel summaries (GitHub, Lark, connected Mail account)
    await wait(() => {
      expect(host.querySelector(`[data-policy-summary='${refKey({ provider: "github" })}']`)?.textContent)
        .toBe("Send immediately · Handle updates");
      expect(host.querySelector(`[data-policy-summary='${refKey({ provider: "lark" })}']`)?.textContent)
        .toBe("Follows Persona default");
      expect(host.querySelector(`[data-policy-summary='${refKey({ provider: "mail", channel: "acct-1" })}']`)?.textContent)
        .toBe("Send a digest (every 60 min) · For information only");
    });

    // Editing Lark default policy refreshes its summary immediately
    await act(async () => {
      host.querySelector<HTMLButtonElement>(`[data-policy-summary-row='${refKey({ provider: "lark" })}'] button`)!.click();
    });
    await wait(() => expect(dialog()?.textContent).toContain("Channel defaults"));
    await fillDialog("Forwarding", "digest");
    await fillDialog("Digest interval (minutes)", "15");
    await clickButton("Save", dialog()!);
    await wait(() => {
      expect(dialog()).toBeNull();
      expect(host.querySelector(`[data-policy-summary='${refKey({ provider: "lark" })}']`)?.textContent)
        .toBe("Send a digest (every 15 min)");
    });

    // Connected work shows 5 active rows initially, expands to 6, and opens independent done_only=true finished section
    expect(host.querySelectorAll('[data-flow-section="connected-work"] ul li')).toHaveLength(5);
    await clickButton("Show 1 more", host);
    expect(host.querySelectorAll('[data-flow-section="connected-work"] ul li')).toHaveLength(6);

    await clickButton("Show finished work (2)", host);
    // While done_only=true is pending, active rows stay steady without flickering
    expect(host.querySelectorAll('[data-flow-section="connected-work"] ul li')).toHaveLength(6);
    expect(host.querySelector("[data-connected-work-finished]")).not.toBeNull();
    expect(summaryRequests.at(-1)).toEqual({ manager: "work-assistant", doneOnly: "true" });

    // Simulate 503 failure on finished fetch: open rows remain intact, Retry succeeds with completed + cancelled badges
    await act(async () => releaseFinished?.(Response.json({ code: "unavailable" }, { status: 503 })));
    await wait(() => expect(findButton("Retry", host.querySelector("[data-connected-work-finished]")!)).toBeTruthy());
    expect(host.querySelectorAll('[data-flow-section="connected-work"] > section ul li')).toHaveLength(6);

    await clickButton("Retry", host.querySelector("[data-connected-work-finished]")!);
    await wait(() => expect(host.textContent).toContain("Cancelled Migration Draft"));
    const finishedSection = host.querySelector("[data-connected-work-finished]")!;
    expect(finishedSection.querySelector('[data-target-status="completed"]')?.textContent).toContain("Completed");
    expect(finishedSection.querySelector('[data-target-status="cancelled"]')?.textContent).toContain("Cancelled");
    expect(finishedSection.querySelector('[data-target-status="cancelled"]')?.textContent).not.toContain("Completed");

    // Audit & records row triggers onOpenSent
    const sentRow = host.querySelector<HTMLButtonElement>('[data-settings-row="flow-sent-entry"]')!;
    expect(sentRow.textContent).toContain(t("settings-sent.entry_label"));
    await act(async () => sentRow.click());
    expect(onOpenSent).toHaveBeenCalledTimes(1);

    // 3. Switching to Tab 3 ("All subscription sources") embeds declarative list with zero inner Segmented
    await act(async () => host.querySelector<HTMLButtonElement>('[data-flow-tabs] [data-tab="sources"]')!.click());
    await wait(() => expect(host.querySelector('[data-flow-panel="sources"] [data-mock-sources-list]')).not.toBeNull());
    expect(host.querySelector('[data-flow-panel="sources"] [role="radiogroup"]')).toBeNull();
    expect(host.querySelector('[data-flow-panel="sources"] [data-external-source-settings]')).toBeNull();

    // 4. Legacy SourcesUI (without listOnly) remains 100% compatible with inner List | Relationships Segmented
    await render(<SourcesUI title="Inbox Sources" manager="work-assistant" />);
    await wait(() => {
      const legacyRadios = [...host.querySelectorAll<HTMLButtonElement>('[role="radiogroup"] [role="radio"]')];
      expect(legacyRadios.map((r) => r.textContent?.trim())).toEqual(["List", "Relationships"]);
    });
  });

  it("re-renders cleanly when SourcesUI toggles listOnly on the same mounted instance", async () => {
    vi.stubGlobal("fetch", async () => ok({}));
    const consoleError = vi.spyOn(console, "error").mockImplementation(() => {});
    try {
      // Mount with listOnly=false: inner List | Relationships Segmented is rendered.
      await render(<SourcesUI title="Inbox Sources" manager="work-assistant" listOnly={false} />);
      await wait(() => {
        const legacyRadios = [...host.querySelectorAll<HTMLButtonElement>('[role="radiogroup"] [role="radio"]')];
        expect(legacyRadios.map((r) => r.textContent?.trim())).toEqual(["List", "Relationships"]);
      });

      // Toggle listOnly -> true on the same mounted instance: no Rules of Hooks error, inner Segmented hidden.
      await render(<SourcesUI title="Inbox Sources" manager="work-assistant" listOnly />);
      await wait(() => {
        expect(host.querySelector('[data-mock-sources-list]')).not.toBeNull();
        expect(host.querySelector('[role="radiogroup"]')).toBeNull();
      });

      // Toggle listOnly -> false on the same mounted instance: inner Segmented returns cleanly.
      await render(<SourcesUI title="Inbox Sources" manager="work-assistant" listOnly={false} />);
      await wait(() => {
        const legacyRadios = [...host.querySelectorAll<HTMLButtonElement>('[role="radiogroup"] [role="radio"]')];
        expect(legacyRadios.map((r) => r.textContent?.trim())).toEqual(["List", "Relationships"]);
      });

      const hookErrors = consoleError.mock.calls.filter((args) =>
        args.some((arg) => typeof arg === "string" && /hook/i.test(arg)),
      );
      expect(hookErrors).toEqual([]);
    } finally {
      consoleError.mockRestore();
    }
  });

  it("self-hides PolicySummaryGroup on 404 without leaving a 0px ghost card, supports controlled flow tab, and hides 0-count idle filter chip", async () => {
    const allReadingGraph: SourcesGraph = {
      ...SAMPLE_GRAPH,
      sources: [SAMPLE_GRAPH.sources[0]],
    };
    vi.stubGlobal("fetch", vi.fn(async (address: string) => {
      const path = new URL(address, "https://app.example.test").pathname.replace(/^\/api\/v1/, "");
      if (path === "/managers") return ok({ default: "assistant", managers: [{ id: "assistant", name: "Home", online: true }] });
      if (path === "/subscriptions/-/graph") return ok(allReadingGraph);
      if (path === "/mail/accounts") return ok({ accounts: [] });
      if (path === "/assistant") return ok({ inbox_todo_forward: false });
      if (path === "/assistant/external-source-bindings/summary") {
        return ok({ bindings: [], total_count: 0, omitted_done_count: 0, done_only_supported: true });
      }
      if (path === "/assistant/external-source-policies") return ok({ error: "not found" }, 404);
      return ok({});
    }));

    // Standalone PolicySummaryGroup hides its entire <Group> when every policy endpoint returns 404.
    await render(
      <PolicySummaryGroup
        anchor="ghost-check"
        title="Default policy"
        manager="assistant"
        items={[{ externalRef: { provider: "github" }, label: "GitHub" }]}
      />,
    );
    await wait(() => expect(host.querySelector('[data-settings-group="ghost-check"]')).toBeNull());

    // When hasOtherRows is true, the card stays mounted even if the policy endpoint returns 404.
    await render(
      <PolicySummaryGroup
        anchor="keep-other-rows"
        title="Policy and subscriptions"
        manager="assistant"
        items={[{ externalRef: { provider: "github" }, label: "GitHub" }]}
        hasOtherRows
        extraRows={<div data-extra-row>Active subscription</div>}
      />,
    );
    await wait(() => {
      expect(host.querySelector('[data-settings-group="keep-other-rows"]')).not.toBeNull();
      expect(host.querySelector("[data-extra-row]")).not.toBeNull();
      expect(host.querySelector("[data-policy-summary-row]")).toBeNull();
    });

    // Controlled IntegrationsFlow honors tab="rules", hides 404 channel-defaults group completely, and notifies onTabChange.
    const onTabChange = vi.fn();
    await render(
      <IntegrationsFlow
        manager="assistant"
        reloadKey={0}
        tab="rules"
        onTabChange={onTabChange}
        onOpenSource={vi.fn()}
      />,
    );
    await wait(() => {
      expect(host.querySelector('[data-flow-panel="rules"]')).not.toBeNull();
      expect(host.querySelector('[data-flow-tabs] [data-tab="rules"]')?.getAttribute("aria-selected")).toBe("true");
      expect(host.querySelector('[data-settings-group="channel-defaults"]')).toBeNull();
    });

    // Clicking Overview notifies parent onTabChange("overview"); when rendered on overview with 0 paused sources, idle filter chip is hidden.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-flow-tabs] [data-tab="overview"]')!.click());
    expect(onTabChange).toHaveBeenCalledWith("overview");

    await render(
      <IntegrationsFlow
        manager="assistant"
        reloadKey={0}
        tab="overview"
        onTabChange={onTabChange}
        onOpenSource={vi.fn()}
      />,
    );
    await wait(() => expect(host.querySelector('[data-sources-graph-legend]')).not.toBeNull());
    expect(host.querySelector('[data-graph-filter="idle"]')).toBeNull();
  });
});

describe("batched external-source policy reads and old-hub fallback", () => {
  it("chunks >100 refs into 100-item POST /assistant/external-source-policies/batch calls with explicit manager header", async () => {
    const batchChunks: { manager: string | null; count: number }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (address: string, options: RequestInit = {}) => {
      const url = new URL(address, "https://app.example.test");
      const path = url.pathname.replace(/^\/api\/v1/, "");
      const manager = new Headers(options.headers).get("X-Persona-Manager");
      if (path === "/managers") {
        return ok({
          default: "assistant",
          managers: [
            { id: "assistant", name: "Home", online: true },
            { id: "work-assistant", name: "Work", online: true },
          ],
        });
      }
      if (path === "/assistant/external-source-policies/batch" && options.method === "POST") {
        const body = JSON.parse(String(options.body ?? "{}")) as { external_refs: ExternalRef[] };
        batchChunks.push({ manager, count: body.external_refs.length });
        return ok({
          policies: body.external_refs.map((ref) => ({
            external_ref: ref,
            policy: ref.channel === "acct-0" ? { mode: "realtime" } : {},
          })),
        });
      }
      return ok({});
    }));

    await loadRoster();
    const refs: ExternalRef[] = [
      ...Array.from({ length: 105 }, (_, i) => ({ provider: "mail", channel: `acct-${i}` })),
      { provider: "mail", channel: "acct-0" }, // duplicate should be deduplicated
    ];
    const result = await readExternalPoliciesBatch("work-assistant", refs);

    expect(batchChunks).toEqual([
      { manager: "work-assistant", count: 100 },
      { manager: "work-assistant", count: 5 },
    ]);
    expect(result.policies).toHaveLength(105);
    expect(result.policies[0]?.policy).toEqual({ mode: "realtime" });
  });

  it.each([404, 405, 501])("silently falls back to per-ref GET on HTTP %i and remembers degradation for the session", async (status) => {
    let batchCalls = 0;
    let singleCalls = 0;
    vi.stubGlobal("fetch", vi.fn(async (address: string) => {
      const url = new URL(address, "https://app.example.test");
      const path = url.pathname.replace(/^\/api\/v1/, "");
      if (path === "/managers") {
        return ok({ default: "assistant", managers: [{ id: "assistant", name: "Home", online: true }] });
      }
      if (path === "/assistant/external-source-policies/batch") {
        batchCalls += 1;
        return new Response(status === 404 ? "404 page not found" : "", { status });
      }
      if (path === "/assistant/external-source-policies") {
        singleCalls += 1;
        const ref = JSON.parse(url.searchParams.get("external_ref") ?? "null") as ExternalRef;
        return ok({ external_ref: ref, policy: ref.provider === "github" ? { mode: "realtime" } : {} });
      }
      return ok({});
    }));

    await loadRoster();
    const refs: ExternalRef[] = [{ provider: "github" }, { provider: "lark" }];
    const first = await readExternalPoliciesBatch("assistant", refs);
    expect(batchCalls).toBe(1);
    expect(singleCalls).toBe(2);
    expect(first.policies.map((p) => p.policy.mode)).toEqual(["realtime", undefined]);

    // Second call skips /batch completely because degradation is remembered for this session.
    const second = await readExternalPoliciesBatch("assistant", refs);
    expect(batchCalls).toBe(1);
    expect(singleCalls).toBe(4);
    expect(second.policies).toHaveLength(2);
  });

  it("eliminates N+1 policy GET requests in IntegrationsFlow Rules tab via a single batch POST", async () => {
    let batchCalls = 0;
    let singleGetCalls = 0;
    const batchManagers: (string | null)[] = [];
    const policies = new Map<string, ExternalPolicy>([
      [refKey({ provider: "github" }), { mode: "realtime", action_role: "owner" }],
      [refKey({ provider: "lark" }), { mode: "digest", digest_interval_minutes: 30 }],
      [refKey({ provider: "subscription" }), {}],
    ]);

    vi.stubGlobal("fetch", vi.fn(async (address: string, options: RequestInit = {}) => {
      const url = new URL(address, "https://app.example.test");
      const path = url.pathname.replace(/^\/api\/v1/, "");
      const manager = new Headers(options.headers).get("X-Persona-Manager");
      if (path === "/managers") {
        return ok({
          default: "assistant",
          managers: [
            { id: "assistant", name: "Home", online: true },
            { id: "work-assistant", name: "Work", online: true },
          ],
        });
      }
      if (path === "/mail/accounts") return ok({ accounts: [] });
      if (path === "/assistant") return ok({ inbox_todo_forward: false });
      if (path === "/assistant/external-source-bindings/summary") {
        return ok({ bindings: [], total_count: 0, omitted_done_count: 0, done_only_supported: true });
      }
      if (path === "/assistant/external-source-policies/batch" && options.method === "POST") {
        batchCalls += 1;
        batchManagers.push(manager);
        const body = JSON.parse(String(options.body ?? "{}")) as { external_refs: ExternalRef[] };
        return ok({
          policies: body.external_refs.map((ref) => ({
            external_ref: ref,
            policy: policies.get(refKey(ref)) ?? {},
          })),
        });
      }
      if (path === "/assistant/external-source-policies" && (options.method ?? "GET") === "GET") {
        singleGetCalls += 1;
        const ref = JSON.parse(url.searchParams.get("external_ref") ?? "null") as ExternalRef;
        return ok({ external_ref: ref, policy: policies.get(refKey(ref)) ?? {} });
      }
      return ok({});
    }));

    await loadRoster();
    await render(<IntegrationsFlow manager="work-assistant" reloadKey={0} tab="rules" />);

    await wait(() => {
      expect(host.querySelector(`[data-policy-summary='${refKey({ provider: "github" })}']`)?.textContent)
        .toBe("Send immediately · Handle updates");
      expect(host.querySelector(`[data-policy-summary='${refKey({ provider: "lark" })}']`)?.textContent)
        .toBe("Send a digest (every 30 min)");
      expect(host.querySelector(`[data-policy-summary='${refKey({ provider: "subscription" })}']`)?.textContent)
        .toBe("Follows Persona default");
    });

    expect(batchCalls).toBe(1);
    expect(singleGetCalls).toBe(0);
    expect(batchManagers).toEqual(["work-assistant"]);
  });
});

describe("server-paginated connected work summary and old-hub fallback", () => {
  it("fetches initial page with limit/offset, loads next page with dedupe and error retry, supports collapse/re-expand without refetching, and isolates assistant scopes", async () => {
    const allWork: BindingMatch[] = Array.from({ length: 12 }, (_, i) => ({
      external_ref: { provider: "github", container: { kind: "repository", id: "example/web" }, item: { kind: "pull_request", id: String(100 + i) } },
      target_kind: "todo",
      target_id: `work-${i + 1}`,
      target_title: `Paginated Task ${i + 1}`,
      source: "explicit",
      binding_id: `bind-${i + 1}`,
    }));
    const pageRequests: { manager: string | null; limit: string | null; offset: string | null; doneOnly: string | null }[] = [];
    let failSecondPage = true;

    vi.stubGlobal("fetch", vi.fn(async (address: string, options: RequestInit = {}) => {
      const url = new URL(address, "https://app.example.test");
      const path = url.pathname.replace(/^\/api\/v1/, "");
      const manager = new Headers(options.headers).get("X-Persona-Manager");
      if (path === "/managers") {
        return ok({
          default: "assistant",
          managers: [
            { id: "assistant", name: "Home", online: true },
            { id: "work-assistant", name: "Work", online: true },
          ],
        });
      }
      if (path === "/mail/accounts") return ok({ accounts: [] });
      if (path === "/assistant") return ok({ inbox_todo_forward: false });
      if (path === "/assistant/external-source-policies/batch") {
        const body = JSON.parse(String(options.body ?? "{}")) as { external_refs: ExternalRef[] };
        return ok({ policies: body.external_refs.map((ref) => ({ external_ref: ref, policy: {} })) });
      }
      if (path === "/assistant/external-source-bindings/summary") {
        const limitParam = url.searchParams.get("limit");
        const offsetParam = url.searchParams.get("offset");
        const doneOnly = url.searchParams.get("done_only");
        pageRequests.push({ manager, limit: limitParam, offset: offsetParam, doneOnly });
        if (manager === "assistant") {
          return ok({
            bindings: [
              {
                external_ref: { provider: "lark", container: { kind: "chat", id: "chat/Home" } },
                target_kind: "todo",
                target_id: "home-1",
                target_title: "Home Only Task",
                source: "explicit",
                binding_id: "home-bind-1",
              },
            ],
            total_count: 1,
            page: { limit: 5, offset: 0, total: 1, has_more: false },
          });
        }
        const limit = Number(limitParam ?? 50);
        const offset = Number(offsetParam ?? 0);
        if (offset > 0 && failSecondPage) {
          failSecondPage = false;
          return ok({ code: "unavailable", error: "Temporarily unavailable" }, 503);
        }
        const slice = allWork.slice(offset, offset + limit);
        // Include an overlapping item from page 1 on page 2 to verify cross-page deduplication.
        const withOverlap = offset > 0 ? [allWork[offset - 1]!, ...slice] : slice;
        return ok({
          bindings: withOverlap,
          total_count: withOverlap.length,
          omitted_done_count: 0,
          done_only_supported: true,
          page: {
            limit,
            offset,
            total: allWork.length,
            has_more: offset + slice.length < allWork.length,
          },
        });
      }
      return ok({});
    }));

    await loadRoster();
    await render(<IntegrationsFlow manager="work-assistant" reloadKey={0} tab="rules" />);

    // Initial request asks for first page (limit=5, offset=0); active badge & header count reflect true page.total (12).
    await wait(() => {
      expect(host.querySelectorAll('[data-flow-section="connected-work"] ul li')).toHaveLength(5);
      expect(host.querySelector('[data-tab="rules"] [data-count-badge]')?.textContent).toBe("12");
      expect(host.querySelector("[data-connected-work-count]")?.textContent).toContain("12");
    });
    expect(pageRequests).toEqual([{ manager: "work-assistant", limit: "5", offset: "0", doneOnly: null }]);

    // First click on "Show 7 more" hits simulated 503; existing 5 rows remain visible and Retry recovers.
    await clickButton("Show 7 more", host);
    await wait(() => expect(findButton("Retry", host.querySelector('[data-flow-section="connected-work"]')!)).toBeTruthy());
    expect(host.querySelectorAll('[data-flow-section="connected-work"] ul li')).toHaveLength(5);

    await clickButton("Retry", host.querySelector('[data-flow-section="connected-work"]')!);
    await wait(() => {
      expect(host.querySelectorAll('[data-flow-section="connected-work"] ul li')).toHaveLength(12);
    });
    expect(pageRequests.at(-1)).toEqual({ manager: "work-assistant", limit: "10", offset: "5", doneOnly: null });
    expect(findButton("Show 7 more", host)).toBeUndefined();

    // Collapse back to 5 rows, then expand again using cached pages without extra server requests.
    const callsBeforeCollapse = pageRequests.length;
    await clickButton("Show fewer", host);
    expect(host.querySelectorAll('[data-flow-section="connected-work"] ul li')).toHaveLength(5);
    await clickButton("Show 7 more", host);
    expect(host.querySelectorAll('[data-flow-section="connected-work"] ul li')).toHaveLength(12);
    expect(pageRequests).toHaveLength(callsBeforeCollapse);

    // Switching to another assistant drops work-assistant's extra pages cleanly with zero cross-assistant leak.
    await render(<IntegrationsFlow manager="assistant" reloadKey={0} tab="rules" />);
    await wait(() => {
      expect(host.textContent).toContain("Home Only Task");
      expect(host.textContent).not.toContain("Paginated Task 12");
      expect(host.querySelectorAll('[data-flow-section="connected-work"] ul li')).toHaveLength(1);
    });
  });
});
