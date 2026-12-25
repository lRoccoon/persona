// @vitest-environment jsdom
// Session info leaves out counts nobody gives (#8261): a runtime's session with no transcript on its computer says so
// (`usage_unknown`, its zeros only standing in for older apps), and shows no "0 tokens" or "0" turns. A session that
// lists its own permission modes runs in one of them: no mode reported is "Launcher default". The chat's header draws
// it from SessionDialogs, which loads it on its first open (its own chunk, off the first screen).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import { listedModeOption, modeTitle } from "../../lib/session-actions";
import type { Session } from "../../lib/types";
import { SessionInfoDialog as LazySessionInfo } from "./SessionDialogs";
import { SessionInfoDialog } from "./SessionInfoDialog";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let info: Record<string, unknown>;
let host: HTMLDivElement;
let root: Root;
const grok = { machine_id: "m", session_id: "paseo-g1", title: "Fix the build", agent: "paseo", agent_label: "Grok", source_kind: "runtime", status: "idle",
  capabilities: { read: true, send: true, modes: false, permission_modes: ["default", "bypassPermissions"] } } as unknown as Session;
const claude = { machine_id: "m", session_id: "c1", title: "Fix the build", agent: "claude", status: "idle" } as unknown as Session;

const rowsOf = () => Object.fromEntries([...document.querySelectorAll<HTMLElement>("[role=dialog] section div > div")].map((r) => {
  const [k, v] = r.querySelectorAll("span");
  return [k?.textContent ?? "", v?.textContent ?? ""];
}));

async function show(session: Session) {
  await act(async () => root.render(<SessionInfoDialog session={session} machineName="Mac" open onClose={() => {}} />));
  await act(async () => {});
}

beforeEach(async () => {
  await initI18n("en");
  setToken("synthetic-owner-a");
  vi.stubGlobal("matchMedia", (q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(info), { status: 200, headers: { "Content-Type": "application/json" } })));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("Session info", () => {
  it("leaves out counts nobody gives, and names a listed session's own approval", async () => {
    info = { session_id: "paseo-g1", model: "grok-5", context_tokens: 0, output_tokens: 0, compactions: 0, turns: 0, usage_unknown: true, last_activity: new Date().toISOString() };
    await show(grok);
    const rows = rowsOf();
    expect(rows["Answered by"]).toBe("grok-5");
    expect(rows["Permission mode"]).toBe(listedModeOption("default").title);
    expect(Object.keys(rows)).not.toContain("Context");
    expect(Object.keys(rows)).not.toContain("Turns");
    expect(Object.keys(rows)).not.toContain("Output");
    expect(document.querySelector("[role=dialog]")!.textContent).not.toContain("0 tokens");
  });

  it("shows the counts a transcript gives, zeros too", async () => {
    info = { session_id: "c1", model: "claude-opus-5-5", permission_mode: "plan", context_tokens: 1200, output_tokens: 0, compactions: 0, turns: 0 };
    await show(claude);
    const rows = rowsOf();
    expect(rows.Context).toBe("1.2K tokens");
    expect(rows.Output).toBe("0 tokens");
    expect(rows.Turns).toBe("0");
    expect(rows["Permission mode"]).toBe(modeTitle("plan"));
  });

  // Millions read as millions, not "1235K" (#9205); a context of 0 (no reply yet, or just compacted: #9207) is not known.
  it("writes big counts in millions and leaves an unknown context out", async () => {
    info = { session_id: "c1", model: "claude-opus-5-5", context_tokens: 0, output_tokens: 1_234_567, compactions: 1, turns: 3 };
    await show(claude);
    const rows = rowsOf();
    expect(rows.Output).toBe("1.23M tokens");
    expect(Object.keys(rows)).not.toContain("Context");
  });

  it("is nothing until its first open, then the same dialog from its own chunk", async () => {
    info = { session_id: "c1", model: "claude-opus-5-5", context_tokens: 1200 };
    await act(async () => root.render(<LazySessionInfo session={claude} machineName="Mac" open={false} onClose={() => {}} />));
    expect(document.querySelector("[role=dialog]")).toBeNull();
    expect(fetch).not.toHaveBeenCalled();
    await act(async () => root.render(<LazySessionInfo session={claude} machineName="Mac" open onClose={() => {}} />));
    for (let i = 0; i < 20 && !rowsOf().Context; i++) await act(async () => new Promise((r) => setTimeout(r, 10)));
    expect(rowsOf().Context).toBe("1.2K tokens");
  });

  it("hides resume command and write/scope sections for unlisted or non-terminal sessions", async () => {
    info = { session_id: "c1", model: "claude-opus-5-5" };
    const urls: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      urls.push(String(url));
      return new Response(JSON.stringify(info), { status: 200, headers: { "Content-Type": "application/json" } });
    }));
    const renderDelegated = vi.fn(() => <div data-delegated-spy />);
    const renderPermissions = vi.fn(() => <div data-permissions-spy />);

    // Positive control: listed terminal-capable Agent keeps Copy resume command and DelegatedHistory.
    await act(async () => root.render(
      <SessionInfoDialog session={claude} machineName="Mac" open onClose={() => {}} renderDelegated={renderDelegated} />,
    ));
    await act(async () => {});
    expect(rowsOf()["Answered by"]).toBe("claude-opus-5-5");
    expect(document.querySelector("[role=dialog]")!.textContent).toContain("Copy resume command");
    expect(renderDelegated).toHaveBeenCalled();

    // Positive control: listed Assistant renders AlwaysPermissions and hides Copy resume command.
    renderPermissions.mockClear();
    const listedAssistant = { ...claude, session_id: "la1", assistant: true } as Session;
    await act(async () => root.render(
      <SessionInfoDialog session={listedAssistant} machineName="Mac" open onClose={() => {}} renderPermissions={renderPermissions} />,
    ));
    await act(async () => {});
    expect(rowsOf()["Answered by"]).toBe("claude-opus-5-5");
    expect(document.querySelector("[role=dialog]")!.textContent).not.toContain("Copy resume command");
    expect(renderPermissions).toHaveBeenCalled();

    urls.length = 0;
    renderDelegated.mockClear();
    const unlistedAgent = { ...claude, session_id: "u1", unlisted: true, capabilities: { read: true } } as Session;
    await act(async () => root.render(
      <SessionInfoDialog session={unlistedAgent} machineName="Mac" open onClose={() => {}} renderDelegated={renderDelegated} />,
    ));
    await act(async () => {});
    const agentDialog = document.querySelector("[role=dialog]")!;
    expect(rowsOf()["Answered by"]).toBe("claude-opus-5-5");
    expect(agentDialog.textContent).toContain("Copy session ID");
    expect(agentDialog.textContent).not.toContain("Copy resume command");
    expect(renderDelegated).not.toHaveBeenCalled();
    expect(agentDialog.querySelector("[data-agent-communication-scopes]")).toBeNull();
    expect(urls.some((u) => /\/always|\/interactions\/history|\/reanswer|\/standing-authorizations|\/unarchive/.test(u))).toBe(false);

    urls.length = 0;
    renderPermissions.mockClear();
    const unlistedAssistant = { ...claude, session_id: "a1", assistant: true, unlisted: true, capabilities: { read: true } } as Session;
    await act(async () => root.render(
      <SessionInfoDialog session={unlistedAssistant} machineName="Mac" open onClose={() => {}} renderPermissions={renderPermissions} />,
    ));
    await act(async () => {});
    const asstDialog = document.querySelector("[role=dialog]")!;
    expect(rowsOf()["Answered by"]).toBe("claude-opus-5-5");
    expect(asstDialog.textContent).toContain("Copy session ID");
    expect(asstDialog.textContent).not.toContain("Copy resume command");
    expect(renderPermissions).not.toHaveBeenCalled();
    expect(asstDialog.querySelector("[data-agent-communication-scopes]")).toBeNull();
    expect(urls.some((u) => /\/always|\/interactions\/history|\/reanswer|\/standing-authorizations|\/unarchive/.test(u))).toBe(false);

    // A listed session without terminal capability must not offer a resume command either.
    const readOnlyListed = { ...claude, session_id: "ro1", capabilities: { read: true } } as Session;
    await show(readOnlyListed);
    expect(rowsOf()["Answered by"]).toBe("claude-opus-5-5");
    expect(document.querySelector("[role=dialog]")!.textContent).not.toContain("Copy resume command");
  });

  it("drops stale loaded info when the same open session transitions to unlisted", async () => {
    let missing = false;
    vi.stubGlobal("fetch", vi.fn(async () => {
      if (missing) {
        return new Response(JSON.stringify({ error: "session hidden", code: "session_hidden" }), {
          status: 404,
          headers: { "Content-Type": "application/json" },
        });
      }
      return new Response(JSON.stringify({ session_id: "t1", model: "claude-opus-5-5", archived: true, read_only_reason: "archived" }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    }));

    const listedArchived = { ...claude, session_id: "t1", archived: true } as Session;
    await show(listedArchived);
    expect(rowsOf()["Answered by"]).toBe("claude-opus-5-5");
    expect(rowsOf().Status).toBe("Archived");

    missing = true;
    const unlistedMissing = { ...claude, session_id: "t1", unlisted: true, capabilities: { read: true } } as Session;
    await show(unlistedMissing);
    expect(rowsOf()["Answered by"]).toBeUndefined();
    expect(rowsOf().Status).toBeUndefined();
    expect(document.querySelector("[role=dialog]")!.textContent).toContain("session hidden");
  });
});
