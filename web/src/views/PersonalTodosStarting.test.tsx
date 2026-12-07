// @vitest-environment jsdom
// Personal To-dos' page while its module is not up (#24893): the step left in plain words, a spinner while the
// assistant restarts, why when it does not come up; never To-dos.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.mock("./settings/assistant-modules", async (original) => ({
  ...(await original<typeof import("./settings/assistant-modules")>()),
  getAssistantModules: vi.fn(),
  setAssistantModuleState: vi.fn(),
  restartManager: vi.fn(),
}));
vi.mock("../lib/store", async (original) => ({
  ...(await original<typeof import("../lib/store")>()),
  isOpen: () => true,
  reconnectNow: vi.fn(),
  refreshAssistant: vi.fn(async () => {}),
}));
import { t } from "../i18n";
import { forgetModuleSwitches, moduleSwitchedOff } from "../core/module-switch";
import { setModuleSwitchedOff } from "../core/module-switch-write";
import { ApiError } from "../lib/api";
import { reconnectNow } from "../lib/store";
import { PersonalTodosStarting } from "./PersonalTodosStarting";
import { getAssistantModules, restartManager, setAssistantModuleState, type AssistantModulesView } from "./settings/assistant-modules";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement, root: Root;
const flush = async () => { for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); }); };
const view = (over: Partial<AssistantModulesView>): AssistantModulesView => ({ enabled: [], disabled: [], opt_in: ["personal-todos"], loaded: [], restart_required: false, ...over });
const modules = vi.mocked(getAssistantModules);
const phase = () => host.querySelector("[data-personal-todos-starting]")?.getAttribute("data-personal-todos-starting");
const click = (text: string) => act(() => [...host.querySelectorAll("button")].find((b) => b.textContent === text)!.click());

beforeEach(() => {
  localStorage.clear();
  forgetModuleSwitches();
  vi.useFakeTimers();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  forgetModuleSwitches();
  localStorage.clear();
  vi.useRealTimers();
  vi.resetAllMocks();
});

describe("PersonalTodosStarting", () => {
  it("turns Personal To-dos on in one step: saved, the assistant restarted, then the page asked for", async () => {
    modules.mockResolvedValueOnce(view({}));
    act(() => root.render(<PersonalTodosStarting />));
    await flush();
    expect(phase()).toBe("off");
    expect(host.textContent).toContain(t("todos-split.off_title"));
    vi.mocked(setAssistantModuleState).mockResolvedValueOnce(view({ enabled: ["personal-todos"], restart_required: true }));
    vi.mocked(restartManager).mockResolvedValueOnce({ ok: true, manager: "assistant" });
    // offline while it restarts, then up with the module
    modules.mockRejectedValueOnce(new ApiError(503, "offline", { code: "assistant_offline" })).mockResolvedValueOnce(view({ enabled: ["personal-todos"], loaded: ["personal-todos"] }));
    click(t("todos-split.turn_on"));
    await flush();
    expect(setAssistantModuleState).toHaveBeenCalledWith(expect.any(String), "personal-todos", "enabled");
    expect(restartManager).toHaveBeenCalled();
    expect(phase()).toBe("starting");
    expect(host.textContent).toContain(t("todos-split.starting"));
    await act(() => vi.advanceTimersByTimeAsync(4_000));
    await flush();
    expect(reconnectNow).toHaveBeenCalled();
  });

  it("says plainly when the restarted assistant still has no Personal To-dos, with Try again", async () => {
    modules.mockResolvedValue(view({ enabled: ["personal-todos"], restart_required: true }));
    act(() => root.render(<PersonalTodosStarting />));
    await flush();
    expect(phase()).toBe("restart");
    vi.mocked(restartManager).mockResolvedValueOnce({ ok: true, manager: "assistant" });
    click(t("todos-split.restart"));
    await flush();
    await act(() => vi.advanceTimersByTimeAsync(92_000));
    await flush();
    expect(phase()).toBe("failed");
    expect(host.textContent).toContain(t("todos-split.start_timeout"));
    expect(host.textContent).toContain(t("todos-split.retry"));
  });

  it("says why a refused restart did not happen", async () => {
    modules.mockResolvedValueOnce(view({ enabled: ["personal-todos"], restart_required: true }));
    act(() => root.render(<PersonalTodosStarting />));
    await flush();
    vi.mocked(restartManager).mockRejectedValueOnce(new ApiError(409, "quiesced", { code: "manager_quiesced" }));
    click(t("todos-split.restart"));
    await flush();
    expect(phase()).toBe("failed");
    expect(host.textContent).toContain(t("settings-labs.manager_restart_err_quiesced"));
  });

  it("offers a retry if the assistant loads the module but discovery never shows it", async () => {
    modules.mockResolvedValueOnce(view({ enabled: ["personal-todos"], loaded: ["personal-todos"] }));
    act(() => root.render(<PersonalTodosStarting />));
    await flush();
    expect(phase()).toBe("starting");
    await act(() => vi.advanceTimersByTimeAsync(90_000));
    expect(phase()).toBe("failed");
    expect(host.textContent).toContain(t("todos-split.retry"));
  });

  it("tells an assistant too old for it to update", async () => {
    modules.mockRejectedValueOnce(new ApiError(404, "not found", {}));
    act(() => root.render(<PersonalTodosStarting />));
    await flush();
    expect(phase()).toBe("unsupported");
    expect(host.textContent).toContain(t("todos-split.unsupported"));
  });

  it("shows a recoverable browser-hidden notice instead of spinning/reconnecting when loaded on server but hidden here", async () => {
    setModuleSwitchedOff("personal-todos", true);
    modules.mockResolvedValueOnce(view({ enabled: ["personal-todos"], loaded: ["personal-todos"] }));
    act(() => root.render(<PersonalTodosStarting />));
    await flush();

    expect(phase()).toBe("hidden");
    expect(host.textContent).toContain(t("todos-split.hidden_title"));
    expect(host.textContent).toContain(t("todos-split.hidden_detail"));
    expect(reconnectNow).not.toHaveBeenCalled();

    click(t("todos-split.show_here"));
    await flush();
    expect(moduleSwitchedOff("personal-todos")).toBe(false);
    expect(reconnectNow).not.toHaveBeenCalled();
    expect(restartManager).not.toHaveBeenCalled();
  });

  it("offers Turn On for an explicitly disabled module and clears the browser hide on enable", async () => {
    setModuleSwitchedOff("personal-todos", true);
    modules.mockResolvedValueOnce(view({ disabled: ["personal-todos"], loaded: [] }));
    act(() => root.render(<PersonalTodosStarting />));
    await flush();

    expect(phase()).toBe("off");

    vi.mocked(setAssistantModuleState).mockResolvedValueOnce(view({ enabled: ["personal-todos"], restart_required: true }));
    vi.mocked(restartManager).mockResolvedValueOnce({ ok: true, manager: "assistant" });
    modules.mockResolvedValueOnce(view({ enabled: ["personal-todos"], loaded: ["personal-todos"] }));

    click(t("todos-split.turn_on"));
    await flush();
    expect(moduleSwitchedOff("personal-todos")).toBe(false);
    expect(restartManager).toHaveBeenCalled();
  });

  it("clears browser-local hide on restart when module is saved on but not yet loaded", async () => {
    setModuleSwitchedOff("personal-todos", true);
    modules.mockResolvedValueOnce(view({ enabled: ["personal-todos"], restart_required: true }));
    act(() => root.render(<PersonalTodosStarting />));
    await flush();

    expect(phase()).toBe("restart");
    vi.mocked(restartManager).mockResolvedValueOnce({ ok: true, manager: "assistant" });
    modules.mockResolvedValueOnce(view({ enabled: ["personal-todos"], loaded: ["personal-todos"] }));

    click(t("todos-split.restart"));
    await flush();
    expect(moduleSwitchedOff("personal-todos")).toBe(false);
    expect(restartManager).toHaveBeenCalled();
  });
});
