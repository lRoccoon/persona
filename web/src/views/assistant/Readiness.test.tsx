// @vitest-environment jsdom
// The main conversation's first screen against the hub's readiness (docs/assistant/onboarding.md 4.4): in `setup` a card with the
// first missing step, the send button saying what to do first and sending nothing (the draft stays), the hub's example
// questions with the local ones opening help; a refused start becomes a card with the original under "Original"; an older
// hub (no `assistant_readiness`) keeps the page as it was.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { loadPages } from "../../lib/lazy-page";
import type { AssistantInfo, Machine } from "../../lib/types";
import type { Readiness } from "../../lib/readiness";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  // a mouse (Enter sends, as on a desktop); nothing else matches
  g.matchMedia = (q: string) => ({ matches: /pointer:\s*fine/.test(q), addEventListener() {}, removeEventListener() {} });
});

const fake = vi.hoisted(() => ({ machines: [] as Machine[], features: [] as string[], assistant: null as AssistantInfo | null }));
vi.mock("../../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T) => select({ ...real.getState(), loaded: true, machines: fake.machines, features: fake.features, assistant: fake.assistant }),
  };
});

const { PersonaAssistant } = await import("../shell/overlays/PersonaAssistant");
const { resetReadiness, actionLabel } = await import("../../lib/readiness");
const { getState } = await import("../../lib/store");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
beforeAll(() => loadPages(), 60_000);

const setup: Readiness = {
  version: 1,
  mode: "setup",
  ready: false,
  next: "computer",
  machine: null,
  launcher: "claude",
  steps: [
    { id: "computer", state: "todo", code: "no_machine", title: "添加你的电脑", detail: "Persona 要在你的一台电脑上干活，现在还没接上电脑。", action: { id: "add_computer" } },
    { id: "claude", state: "unknown" },
    { id: "model", state: "unknown" },
    { id: "first_message", state: "unknown" },
  ],
  suggestions: [
    { id: "what_can_you_do", title: "你能帮我做什么？", local: true },
    { id: "how_to_connect_model", title: "怎么接模型？", local: true },
  ],
  dismissed: false,
  checked_at: "2026-11-06T09:00:00Z",
};

const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
let readiness: Readiness | null = setup;
let startReply: () => Response = () => json({ session: { machine_id: "m", session_id: "s" } });
const calls: string[] = [];
function hub(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const path = String(input).split("?")[0]!;
  calls.push(`${init?.method ?? "GET"} ${path}`);
  if (path === "/api/v1/assistant/readiness") return Promise.resolve(readiness ? json(readiness) : json({ error: "not found", code: "not_found" }, 404));
  if (path === "/api/v1/assistant/conversations") return Promise.resolve(startReply());
  if (path === "/api/v1/machines/m1/confirm") return Promise.resolve(json({ ok: true }));
  return Promise.resolve(json({ error: "not found", code: "not_found" }, 404));
}

let host: HTMLDivElement;
let root: Root;
/** Waits until `find` gives what the page draws once the hub has answered (and its lazy parts are in), and returns it. A fixed
 *  number of ticks was not enough on a busy machine: the hub's answer and the drawing after it can take longer. The whole
 *  wait is one act, so the hub's answers still land inside act. */
const until = async <T,>(find: () => T): Promise<NonNullable<T>> => {
  let found: NonNullable<T> | undefined;
  await act(async () => {
    found = await vi.waitFor(() => {
      const drawn = find();
      if (!drawn) throw new Error("not drawn yet");
      return drawn as NonNullable<T>;
    }, { timeout: 5_000, interval: 1 });
  });
  return found!;
};
const render = async () => {
  act(() => root.render(<PersonaAssistant onToggleSidebar={() => {}} />));
};
const blockedButton = () => host.querySelector<HTMLButtonElement>('[data-testid="composer-blocked"]');
const nudge = () => host.querySelector('[data-testid="composer-nudge"]');
const modelQuestion = () => [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("怎么接模型？"));
const textarea = () => host.querySelector("textarea")!;
const type = (text: string) =>
  act(() => {
    const set = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    set.call(textarea(), text);
    textarea().dispatchEvent(new Event("input", { bubbles: true }));
  });

beforeEach(() => {
  localStorage.clear();
  resetReadiness();
  readiness = setup;
  fake.features = ["assistant_readiness"];
  fake.machines = [];
  fake.assistant = null;
  calls.length = 0;
  startReply = () => json({ session: { machine_id: "m", session_id: "s" } });
  vi.stubGlobal("fetch", vi.fn(hub));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  Object.assign(getState(), { features: [], machines: [] });
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("the main conversation's readiness", () => {
  it("shows the first missing step and turns the send button, sending nothing", async () => {
    await render();
    const card = await until(() => host.querySelector('[data-testid="readiness-card"]'));
    expect(card?.textContent).toContain("添加你的电脑");
    expect(card?.textContent).toContain("还没接上电脑");
    const blocked = await until(blockedButton);
    expect(blocked?.textContent).toBe("先添加电脑");
    expect(host.querySelector('[aria-label="发送"]')).toBeNull();

    type("帮我看看日程");
    act(() => textarea().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    await until(nudge);
    expect(calls).not.toContain("POST /api/v1/assistant/conversations");
    expect(textarea().value).toBe("帮我看看日程");
    // not nothing (#4480): a line says why, and the card is nudged
    expect(host.querySelector('[data-testid="composer-nudge"]')?.textContent).toContain("暂未发送：先添加电脑");
    expect(host.querySelector('[data-testid="readiness-card"]')?.getAttribute("data-nudged")).toBe("1");

    // the button opens the step (add a computer: how, in place); the nudge drew it anew, so it is looked up again
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="composer-blocked"]')!.click());
    expect(document.body.textContent).toContain("Persona Link");
  });

  it("answers Enter on an empty box too while blocked", async () => {
    await render();
    await until(blockedButton);
    act(() => textarea().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    await until(nudge);
    expect(calls).not.toContain("POST /api/v1/assistant/conversations");
    expect(host.querySelector('[data-testid="composer-nudge"]')?.textContent).toContain("先添加电脑");
  });

  it("draws the hub's local questions as help, not messages", async () => {
    await render();
    const q = await until(modelQuestion);
    expect(q).toBeTruthy();
    act(() => q!.click());
    expect(document.body.textContent).toContain("设置 › 模型供应商");
    // a key alone is not enough today: the computer comes first (#4480)
    const note = document.body.querySelector('[data-testid="help-model-computer"]')?.textContent ?? "";
    expect(note).toContain("仅粘贴 API Key 而未连接电脑时，暂时无法开始使用");
    expect(note).toContain("先添加一台");
    expect(textarea().value).toBe("");
    expect(host.textContent).not.toContain("整理今天的会议");
  });

  it("opens the Add Provider wizard instead of ?launcher=claude when clicking connect_model on claude_missing (#48913)", async () => {
    history.replaceState(null, "", "/");
    readiness = {
      ...setup,
      next: "claude",
      machine: { id: "m1", name: "小林的 MacBook" },
      steps: [
        { id: "computer", state: "ok", machine: "m1" },
        {
          id: "claude", state: "problem", code: "claude_missing", machine: "m1", launcher: "claude",
          title: "还没装 Claude Code", detail: "先安装 Claude Code，或改用 API Key。",
          action: { id: "install_claude" }, alt_actions: [{ id: "connect_model" }],
        },
        { id: "model", state: "unknown", launcher: "claude" },
        { id: "first_message", state: "todo" },
      ],
    };
    try {
      await render();
      await until(() => host.querySelector('[data-testid="readiness-card"]'));
      // 1. Clicking "Connect a model" directly on the readiness card opens ?add=1.
      const connectBtn = [...host.querySelectorAll("button")].find((b) => b.textContent === actionLabel("connect_model"))!;
      expect(connectBtn).toBeTruthy();
      act(() => connectBtn.click());
      expect(location.pathname + location.search).toBe("/settings?tab=models&add=1");

      // 2. Clicking "Use an API key instead" inside the install_claude help dialog also opens ?add=1.
      history.replaceState(null, "", "/");
      const installBtn = [...host.querySelectorAll("button")].find((b) => b.textContent === actionLabel("install_claude"))!;
      act(() => installBtn.click());
      const useKeyBtn = await until(() => [...document.body.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find((b) => b.textContent?.includes("API Key")));
      act(() => useKeyBtn.click());
      expect(location.pathname + location.search).toBe("/settings?tab=models&add=1");
    } finally {
      history.replaceState(null, "", "/");
    }
  });

  it("shows how to sign in the CLI, not the desktop app, for a signed-out Claude Code (#9366)", async () => {
    history.replaceState(null, "", "/");
    readiness = {
      ...setup,
      next: "model",
      machine: { id: "m1", name: "小林的 MacBook" },
      steps: [
        { id: "computer", state: "ok", machine: "m1" },
        { id: "claude", state: "ok" },
        { id: "model", state: "problem", code: "not_logged_in", machine: "m1", launcher: "claude", title: "Claude Code 命令行还没登录",
          detail: "主对话用的是 Claude Code 命令行，Claude 桌面版登录了也不算。", action: { id: "connect_model" }, alt_actions: [{ id: "login_claude" }] },
        { id: "first_message", state: "problem", code: "not_logged_in" },
      ],
    };
    try {
      await render();
      await until(() => host.querySelector('[data-testid="readiness-card"]'));
      expect(host.querySelector('[data-testid="readiness-card"]')?.textContent).toContain("Claude 桌面版登录了也不算");
      const connectBtn = [...host.querySelectorAll("button")].find((b) => b.textContent === actionLabel("connect_model"))!;
      act(() => connectBtn.click());
      expect(location.pathname + location.search).toBe("/settings?tab=models&add=1");
      history.replaceState(null, "", "/");
      const how = [...host.querySelectorAll("button")].find((b) => b.textContent === actionLabel("login_claude"));
      expect(how).toBeTruthy();
      act(() => how!.click());
      const dialog = document.body.querySelector('[role="dialog"]')?.textContent ?? "";
      expect(dialog).toContain("Persona 使用的是 小林的 MacBook 上的 Claude Code 命令行工具，Claude 桌面版的登录状态并不通用");
      expect(dialog).toContain("claude auth login");
    } finally {
      history.replaceState(null, "", "/");
    }
  });

  it("points the model help at a waiting computer, not at adding another", async () => {
    readiness = {
      ...setup,
      steps: [
        { id: "computer", state: "problem", code: "machine_pending", machine: "m1", title: "确认小林的 MacBook", action: { id: "confirm_computer" } },
        ...setup.steps.slice(1),
      ],
    };
    await render();
    const q = await until(modelQuestion);
    act(() => q!.click());
    const note = document.body.querySelector('[data-testid="help-model-computer"]')?.textContent ?? "";
    expect(note).not.toContain("先添加一台");
    expect(note).toContain("确认小林的 MacBook");
    const buttons = [...document.body.querySelectorAll("button")].map((b) => b.textContent ?? "");
    expect(buttons).not.toContain("添加电脑");
    expect(buttons).toContain(actionLabel("confirm_computer"));
  });

  it("is the page as before on an older hub", async () => {
    fake.features = [];
    readiness = null;
    await render();
    await until(() => host.textContent?.includes("整理今天的会议"));
    expect(host.querySelector('[data-testid="readiness-card"]')).toBeNull();
    expect(host.querySelector('[data-testid="composer-blocked"]')).toBeNull();
    expect(host.textContent).toContain("整理今天的会议");
    expect(calls).not.toContain("GET /api/v1/assistant/readiness");
  });

  it("puts a refused start in a card with the original under 原文", async () => {
    readiness = { ...setup, mode: "full", ready: true, next: null, steps: setup.steps.map((s) => ({ id: s.id, state: "ok" })) };
    startReply = () =>
      json({ error: "小林的 MacBook 上还没装 Claude Code。", code: "claude_missing", detail: "claude not found in PATH", action: "install_claude", machine_name: "小林的 MacBook" }, 409);
    await render();
    type("你好");
    const send = await until(() => host.querySelector<HTMLButtonElement>('[aria-label="发送"]'));
    await act(async () => send.click());
    const card = await until(() => host.querySelector('[data-testid="readiness-failure"]'));
    expect(card?.getAttribute("data-code")).toBe("claude_missing");
    expect(card?.textContent).toContain("还没装 Claude Code");
    expect(card?.textContent).toContain("如何安装");
    // its details are nothing but the original, so the one fold is named Original (ErrorNotice detailsKind="raw", #23291)
    expect(card?.textContent).toContain("原文");
    // the draft is back in the box, not lost
    expect(textarea().value).toBe("你好");
    // the same neutral error notice as a model error over the composer (#5313), and its ✕ puts it away
    expect(card?.hasAttribute("data-error-notice")).toBe(true);
    expect(card?.className).not.toContain("bg-red-tint");
    act(() => card!.querySelector<HTMLButtonElement>('[aria-label="关闭错误提示"]')!.click());
    expect(host.querySelector('[data-testid="readiness-failure"]')).toBeNull();
  });

  it("adds a computer in place where the hub lets this device add one", async () => {
    fake.features = ["assistant_readiness", "machine_trust", "machines_add"];
    await render();
    const blocked = await until(blockedButton);
    act(() => blocked.click());
    await until(() => document.body.textContent?.includes("操作系统"));
    // the machines page's own flow, not the how-to pointing at the admin page
    expect(document.body.textContent).toContain("操作系统");
    expect(document.body.textContent).not.toContain("打开管理界面");
  });

  it("asks about the computer waiting to be confirmed in place, then asks for the readiness again", async () => {
    fake.features = ["assistant_readiness", "machine_trust", "machines_add"];
    fake.machines = [{ id: "m1", name: "小林的 MacBook", online: true, trust: "pending" }];
    // what readinessChanged and the confirm button read outside React
    Object.assign(getState(), { features: fake.features, machines: fake.machines });
    readiness = {
      ...setup,
      steps: [{ id: "computer", state: "problem", code: "machine_pending", machine: "m1", title: "确认这台电脑是你的", action: { id: "confirm_computer" } }, ...setup.steps.slice(1)],
    };
    await render();
    const blocked = await until(blockedButton);
    expect(blocked.textContent).toBe("先确认电脑");
    act(() => blocked.click());
    await until(() => document.body.textContent?.includes("一台电脑请求加入：小林的 MacBook"));
    expect(document.body.textContent).toContain("一台电脑请求加入：小林的 MacBook");
    const before = calls.filter((c) => c === "GET /api/v1/assistant/readiness").length;
    const yes = [...document.body.querySelectorAll("button")].find((b) => b.textContent === "是我的电脑")!;
    await act(async () => yes.click());
    // "added" is drawn, and the readiness asked for again (readinessChanged)
    await until(() => document.body.textContent?.includes("已添加：小林的 MacBook") && calls.filter((c) => c === "GET /api/v1/assistant/readiness").length > before);
    expect(calls).toContain("POST /api/v1/machines/m1/confirm");
    expect(document.body.textContent).toContain("已添加：小林的 MacBook");
    expect(calls.filter((c) => c === "GET /api/v1/assistant/readiness").length).toBeGreaterThan(before);
  });

  it("shows an explicit Retry on a reconnecting card and invokes onRetry", async () => {
    const { FailureCard } = await import("./Readiness");
    const onRetry = vi.fn();
    const cardHost = document.createElement("div");
    document.body.append(cardHost);
    const cardRoot = createRoot(cardHost);
    await act(async () => {
      cardRoot.render(
        <FailureCard
          failure={{ code: "node_reconnecting", error: "与电脑的连接正在重连", retryable: true }}
          onClose={() => {}}
          onHelp={() => {}}
          onRetry={onRetry}
        />,
      );
    });
    const card = cardHost.querySelector('[data-testid="readiness-failure"]');
    expect(card?.getAttribute("data-code")).toBe("node_reconnecting");
    const retryBtn = [...cardHost.querySelectorAll("button")].find((b) => b.textContent?.includes("重试"));
    expect(retryBtn).toBeDefined();
    await act(async () => retryBtn!.click());
    expect(onRetry).toHaveBeenCalledTimes(1);
    act(() => cardRoot.unmount());
    cardHost.remove();
  });

  it("keeps Retry busy while what it started runs, and takes no second press meanwhile", async () => {
    const { FailureCard } = await import("./Readiness");
    let done!: () => void;
    const onRetry = vi.fn(() => new Promise<void>((r) => (done = r)));
    const cardHost = document.createElement("div");
    document.body.append(cardHost);
    const cardRoot = createRoot(cardHost);
    await act(async () => {
      cardRoot.render(<FailureCard failure={{ code: "node_reconnecting", error: "与电脑的连接正在重连", retryable: true }} onClose={() => {}} onHelp={() => {}} onRetry={onRetry} />);
    });
    const retryBtn = () => [...cardHost.querySelectorAll("button")].find((b) => b.textContent?.includes("重试"))!;
    await act(async () => retryBtn().click());
    expect(retryBtn().getAttribute("aria-busy")).toBe("true");
    expect(retryBtn().disabled).toBe(true);
    await act(async () => retryBtn().click());
    expect(onRetry).toHaveBeenCalledTimes(1);
    await act(async () => done());
    expect(retryBtn().getAttribute("aria-busy")).toBeNull();
    expect(retryBtn().disabled).toBe(false);
    act(() => cardRoot.unmount());
    cardHost.remove();
  });

  it("does not show the manual Retry for a card without a retryable code", async () => {
    const { FailureCard } = await import("./Readiness");
    const cardHost = document.createElement("div");
    document.body.append(cardHost);
    const cardRoot = createRoot(cardHost);
    await act(async () => {
      cardRoot.render(
        <FailureCard
          failure={{ code: "claude_missing", error: "还没装 Claude Code", action: "install_claude" }}
          onClose={() => {}}
          onHelp={() => {}}
          onRetry={vi.fn()}
        />,
      );
    });
    const buttons = [...cardHost.querySelectorAll("button")].map((b) => b.textContent ?? "");
    expect(buttons.some((t) => t.includes("重试"))).toBe(false);
    expect(buttons.some((t) => t.includes("如何安装"))).toBe(true);
    act(() => cardRoot.unmount());
    cardHost.remove();
  });

  it("hides the failed model pill and skips probing claude models while cold-start setup is blocked without usable launchers", async () => {
    const { setRosterDefault, BUILTIN_MANAGER, resetManagerChoice } = await import("../../lib/manager-choice");
    setRosterDefault(BUILTIN_MANAGER);
    fake.assistant = { machine_id: "m-setup", launcher: "claude", main: "", conversations: [] };
    readiness = {
      ...setup,
      next: "claude",
      machine: { id: "m-setup", name: "Studio" },
      steps: [
        { id: "computer", state: "ok", machine: "m-setup" },
        {
          id: "claude", state: "problem", code: "claude_missing", machine: "m-setup", launcher: "claude",
          title: "还没装 Claude Code", detail: "先安装 Claude Code，或改用 API Key。",
          action: { id: "install_claude" }, alt_actions: [{ id: "connect_model" }],
        },
        { id: "model", state: "unknown", launcher: "claude" },
        { id: "first_message", state: "todo" },
      ],
    };
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const path = url.split("?")[0]!;
      calls.push(`${init?.method ?? "GET"} ${path}`);
      if (path === "/api/v1/assistant/readiness") return Promise.resolve(json(readiness));
      if (path === "/api/v1/machines/m-setup/launchers") return Promise.resolve(json({ launchers: [], default: { provider: "claude" }, unavailable: [] }));
      return Promise.resolve(json({ error: "not found", code: "not_found" }, 404));
    }));
    try {
      await render();
      await until(blockedButton);
      await act(async () => { for (let i = 0; i < 6; i++) await Promise.resolve(); });
      expect(host.querySelector("[data-model-pill]")).toBeNull();
      expect(calls).not.toContain("GET /api/v1/machines/m-setup/launchers/claude/models");
    } finally {
      resetManagerChoice();
    }
  });
});
