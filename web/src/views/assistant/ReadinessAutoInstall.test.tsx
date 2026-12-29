// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { resetReadiness, type Readiness, type ReadinessStep } from "../../lib/readiness";
import { getState, reset } from "../../lib/store";
import { ReadinessCard } from "./ReadinessCards";
import { HelpDialog } from "./ReadinessHelp";
import type { ReadinessGate } from "./Readiness";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const json = (v: unknown, status = 200) =>
  new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });

const claudeMissingStep: ReadinessStep = {
  id: "claude",
  state: "problem",
  code: "claude_missing",
  machine: "m1",
  launcher: "claude",
  title: "Claude Code is not installed",
  detail: "Install Claude Code on Dev Mac, or use an API key.",
  action: { id: "install_claude" },
  alt_actions: [{ id: "connect_model" }],
};

const setupReadiness: Readiness = {
  version: 1,
  mode: "setup",
  ready: false,
  next: "claude",
  machine: { id: "m1", name: "Dev Mac" },
  launcher: "claude",
  steps: [
    { id: "computer", state: "ok", machine: "m1" },
    claudeMissingStep,
    { id: "model", state: "unknown" },
    { id: "first_message", state: "unknown" },
  ],
  dismissed: false,
  checked_at: "2026-12-29T08:00:00Z",
};

function makeGate(help = vi.fn()): ReadinessGate {
  return {
    readiness: setupReadiness,
    step: claudeMissingStep,
    nudged: 0,
    help,
    confirm: vi.fn(),
    probing: false,
    probeError: "",
    dialog: null,
  };
}

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

beforeEach(async () => {
  await initI18n("en");
  Object.assign(getState(), { features: ["assistant_readiness"] });
  resetReadiness(setupReadiness);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  vi.useRealTimers();
  act(() => root.unmount());
  host.remove();
  reset();
  resetReadiness();
  vi.unstubAllGlobals();
});

describe("ReadinessCard and HelpDialog one-click Claude Code install", () => {
  it("triggers one-click install from ReadinessCard, polls status, and refreshes readiness", async () => {
    vi.useFakeTimers();
    const calls: string[] = [];
    let pollCount = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        calls.push(`${init?.method ?? "GET"} ${url}`);
        if (url === "/api/v1/machines/m1/agent-clis/claude/install") {
          return Promise.resolve(json({ cli: "claude", state: "installing", step: "downloading installer" }));
        }
        if (url.startsWith("/api/v1/machines/m1/agent-clis/install")) {
          pollCount++;
          return Promise.resolve(
            json({
              supported: ["claude", "codex"],
              clis: [{ cli: "claude", state: "installed", version: "2.1.500", path: "/home/dev/.local/bin/claude" }],
            }),
          );
        }
        if (url === "/api/v1/assistant/readiness") {
          return Promise.resolve(
            json({
              ...setupReadiness,
              mode: "full",
              ready: true,
              next: null,
              steps: setupReadiness.steps.map((s) => ({ id: s.id, state: "ok" })),
            }),
          );
        }
        return Promise.resolve(json({ error: "not found" }, 404));
      }),
    );

    act(() => root.render(<ReadinessCard gate={makeGate()} />));
    const installBtn = host.querySelector<HTMLButtonElement>('[data-testid="readiness-auto-install-claude"]');
    expect(installBtn?.textContent).toContain("Auto-install");

    await act(async () => {
      installBtn!.click();
    });
    await flush();
    expect(host.querySelector('[data-testid="readiness-claude-installing"]')?.textContent).toContain("downloading installer");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_100);
    });
    await flush();

    expect(pollCount).toBe(1);
    expect(host.querySelector('[data-testid="readiness-claude-installed"]')?.textContent).toContain("v2.1.500");
    expect(calls).toContain("POST /api/v1/machines/m1/agent-clis/claude/install");
    expect(calls).toContain("GET /api/v1/assistant/readiness");
  });

  it("falls back to manual help dialog when older node returns node_outdated", async () => {
    const help = vi.fn();
    vi.stubGlobal(
      "fetch",
      vi.fn(() => Promise.resolve(json({ error: "outdated", code: "node_outdated" }, 409))),
    );

    act(() => root.render(<ReadinessCard gate={makeGate(help)} />));
    const installBtn = host.querySelector<HTMLButtonElement>('[data-testid="readiness-auto-install-claude"]');
    await act(async () => {
      installBtn!.click();
    });
    await flush();

    expect(help).toHaveBeenCalledWith("install_claude");
  });

  it("shows one-click install button and collapsible manual command inside HelpDialog", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(() => Promise.resolve(json({ cli: "claude", state: "failed", error: "network unreachable" }))),
    );
    act(() =>
      root.render(
        <HelpDialog
          topic="install_claude"
          machine="Dev Mac"
          machineId="m1"
          step={claudeMissingStep}
          onClose={() => {}}
          onAction={() => {}}
        />,
      ),
    );
    const btn = document.body.querySelector<HTMLButtonElement>('[data-testid="help-auto-install-claude"]');
    expect(btn?.textContent).toContain("Auto-install");
    expect(document.body.textContent).not.toContain("https://claude.ai/install.sh");

    await act(async () => {
      btn!.click();
    });
    await flush();

    expect(document.body.textContent).toContain("network unreachable");
    // Failure automatically reveals the manual command fallback.
    expect(document.body.textContent).toContain("curl -fsSL https://claude.ai/install.sh | bash");
  });
});
