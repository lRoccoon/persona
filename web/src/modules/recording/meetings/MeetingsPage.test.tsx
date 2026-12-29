// @vitest-environment jsdom
// MeetingsPage UI tests: verifies browser/Chrome-shell hub gating stays unchanged when no desktop meeting bridge
// exists, and verifies the Mac on-device transcription selector, mic-only constraint, hub-unready bypass, and live view.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DesktopBridge, DesktopMeetingTranscriptionEvent } from "../../../lib/desktop-types";

const apiMock = vi.hoisted(() => ({
  ready: false as boolean | undefined,
  explainerSupported: true,
  privateAskEnabled: true,
  justMeFeature: false,
  uploads: [] as Array<{ path: string; body: Record<string, unknown> }>,
  livePosts: [] as Array<{ path: string; body: Record<string, unknown> }>,
  /** Every API path the page asked for, so tests can pin what it no longer fetches. */
  paths: [] as string[],
}));

vi.mock("../../../lib/store", async (orig) => {
  const actual = await orig<typeof import("../../../lib/store")>();
  return {
    ...actual,
    useStore: <T,>(select: (s: ReturnType<typeof actual.getState>) => T): T =>
      actual.useStore((s) =>
        select(apiMock.justMeFeature ? { ...s, features: [...new Set([...s.features, "meeting_conversation"])] } : s),
      ),
  };
});

vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: vi.fn(async (path: string, init?: { method?: string; json?: Record<string, unknown> }) => {
    apiMock.paths.push(path);
    if (path === "/assistant") {
      return {
        meeting_transcription_ready: apiMock.ready,
        ...(apiMock.explainerSupported ? { meeting_live_explainer: false } : {}),
        meeting_private_ask_enabled: apiMock.privateAskEnabled,
        meeting_private_ask_mode: "direct",
      };
    }
    if (path === "/kb/recordings") return { items: [] };
    if (path === "/recordings") return { now: [] };
    if (path.startsWith("/recordings/") && path.endsWith("/live") && init?.method !== "POST") {
      return {
        next: 0,
        fed: 0,
        attendance: "off",
        ...(apiMock.explainerSupported ? { explainer: { enabled: true, context: "" } } : {}),
        explanations: [],
        private_asks: [],
        private_ask_enabled: apiMock.privateAskEnabled,
        private_ask_mode: "direct",
        revs: { explainer: 1, explanations: 1, private_asks: 1 },
      };
    }
    if (path.startsWith("/recordings/") && path.endsWith("/live") && init?.method === "POST") {
      apiMock.livePosts.push({ path, body: init.json ?? {} });
      const segs = Array.isArray(init.json?.segments) ? init.json.segments : [];
      const from = typeof init.json?.from === "number" ? init.json.from : 0;
      return { next: from + segs.length, attendance: "notes", fed: 0 };
    }
    if (path.startsWith("/recordings/") && init?.method === "PUT") {
      apiMock.uploads.push({ path, body: init.json ?? {} });
      return { transcription: init.json?.transcription ?? "device" };
    }
    return {};
  }),
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

function stubDesktopBridge(supported: boolean) {
  let listener: ((event: DesktopMeetingTranscriptionEvent) => void) | null = null;
  const startFn = vi.fn(async () => ({ ok: true as const }));
  const cancelFn = vi.fn();
  const bridge: Partial<DesktopBridge> = {
    version: 1,
    platform: "darwin",
    deviceName: "Persona desktop",
    meetingTranscribeSupported: () => supported,
    startMeetingTranscription: startFn,
    pauseMeetingTranscription: vi.fn(),
    stopMeetingTranscription: vi.fn(),
    cancelMeetingTranscription: cancelFn,
    onMeetingTranscriptionEvent: vi.fn((cb: (event: DesktopMeetingTranscriptionEvent) => void) => {
      listener = cb;
      return () => {
        if (listener === cb) listener = null;
      };
    }),
    setLive: vi.fn(),
    onLiveAction: vi.fn(() => () => {}),
  };
  Object.defineProperty(window, "personaDesktop", { value: bridge, configurable: true, writable: true });
  return {
    startFn,
    cancelFn,
    emit: (event: DesktopMeetingTranscriptionEvent) => listener?.(event),
  };
}

beforeEach(() => {
  vi.resetModules();
  localStorage.clear();
  apiMock.ready = false;
  apiMock.explainerSupported = true;
  apiMock.privateAskEnabled = true;
  apiMock.justMeFeature = false;
  apiMock.uploads = [];
  apiMock.livePosts = [];
  apiMock.paths = [];
  delete (window as { personaDesktop?: unknown }).personaDesktop;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  delete (window as { personaDesktop?: unknown }).personaDesktop;
});

describe("MeetingsPage on-device transcription gating and UI", () => {
  it("keeps hub-only gating unchanged when no desktop bridge is present (browser / Chrome app)", async () => {
    apiMock.ready = false;
    const { MeetingsPage } = await import("./MeetingsPage");
    await act(async () => root.render(<MeetingsPage />));
    await act(async () => {});

    expect(host.querySelector('[data-testid="meeting-transcribe-mode"]')).toBeNull();
    const startBtn = host.querySelector('[data-testid="meeting-start"]') as HTMLButtonElement;
    expect(startBtn).not.toBeNull();
    expect(startBtn.disabled).toBe(true);
    expect(host.textContent).toContain("hub");
  });

  it("offers Mac on-device mode when desktop bridge is available, allows starting even when hub is not ready, and shows live lines", async () => {
    apiMock.ready = false;
    localStorage.setItem("persona.meetings.consented.device", "1");
    const bridge = stubDesktopBridge(true);
    const { MeetingsPage } = await import("./MeetingsPage");
    const { clearRecording } = await import("./recorder");

    await act(async () => root.render(<MeetingsPage />));
    await act(async () => {});

    const modeBtn = host.querySelector('[data-testid="meeting-transcribe-mode"]') as HTMLButtonElement;
    expect(modeBtn).not.toBeNull();
    const startBtn = host.querySelector('[data-testid="meeting-start"]') as HTMLButtonElement;
    expect(startBtn.disabled).toBe(false);

    // Start meeting in device mode
    await act(async () => {
      startBtn.click();
    });
    await act(async () => {});

    expect(apiMock.uploads).toHaveLength(1);
    expect(apiMock.uploads[0].body).toMatchObject({
      device: "computer",
      kind: "meeting",
      transcription: "device",
      room: { attendance: "notes" },
      complete: false,
    });
    expect(bridge.startFn).toHaveBeenCalledOnce();

    // Helper emits ready, interim, and finalized line -> rendered in LiveMeeting and posted to /live
    await act(async () => {
      bridge.emit({ type: "ready" });
      bridge.emit({ type: "interim", start: 0.5, end: 1.2, text: "正在识别" });
    });
    expect(host.querySelector('[data-testid="meeting-live"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="meeting-captions"]')?.textContent).toContain("正在识别");

    await act(async () => {
      bridge.emit({ type: "line", start: 0.5, end: 2.3, text: "这是本机端上转写测试。" });
    });
    await act(async () => {});
    expect(host.querySelector('[data-testid="meeting-captions"]')?.textContent).toContain("这是本机端上转写测试。");
    expect(apiMock.livePosts).toHaveLength(1);
    expect(apiMock.livePosts[0].body).toEqual({
      from: 0,
      segments: [{ start: 0.5, end: 2.3, text: "这是本机端上转写测试。" }],
    });

    // Clean up active session
    await act(async () => {
      bridge.emit({ type: "error", code: "failed" });
    });
    clearRecording();
  });

  it("disables Start when user switches back to hub mode while hub is not ready", async () => {
    apiMock.ready = false;
    localStorage.setItem("persona.meetings.transcribe", "hub");
    stubDesktopBridge(true);
    const { MeetingsPage } = await import("./MeetingsPage");

    await act(async () => root.render(<MeetingsPage />));
    await act(async () => {});

    const startBtn = host.querySelector('[data-testid="meeting-start"]') as HTMLButtonElement;
    expect(startBtn.disabled).toBe(true);
  });

  it("asks for the on-device consent when only the legacy hub consent key exists, then remembers the device key", async () => {
    apiMock.ready = false;
    // A returning user consented to the old hub/cloud copy; the new device privacy copy needs its own agreement.
    localStorage.setItem("persona.meetings.consented", "1");
    const bridge = stubDesktopBridge(true);
    const { MeetingsPage } = await import("./MeetingsPage");

    await act(async () => root.render(<MeetingsPage />));
    await act(async () => {});

    const startBtn = host.querySelector('[data-testid="meeting-start"]') as HTMLButtonElement;
    await act(async () => {
      startBtn.click();
    });
    await act(async () => {});

    // The consent dialog is portaled to document.body; nothing must have started yet.
    const consentOk = document.body.querySelector('[data-testid="meeting-consent-ok"]') as HTMLButtonElement | null;
    expect(consentOk).not.toBeNull();
    expect(apiMock.uploads).toHaveLength(0);
    expect(bridge.startFn).not.toHaveBeenCalled();

    await act(async () => {
      consentOk!.click();
    });
    await act(async () => {});

    expect(localStorage.getItem("persona.meetings.consented.device")).toBe("1");
    expect(apiMock.uploads).toHaveLength(1);
    expect(bridge.startFn).toHaveBeenCalledOnce();
  });

  it("offers a Cancel action while the device helper is starting and returns to Quick Start", async () => {
    apiMock.ready = false;
    localStorage.setItem("persona.meetings.consented.device", "1");
    const bridge = stubDesktopBridge(true);
    const { MeetingsPage } = await import("./MeetingsPage");

    await act(async () => root.render(<MeetingsPage />));
    await act(async () => {});

    const startBtn = host.querySelector('[data-testid="meeting-start"]') as HTMLButtonElement;
    await act(async () => {
      startBtn.click();
    });
    await act(async () => {});

    expect(host.querySelector('[data-testid="meeting-live"]')).not.toBeNull();
    const cancelStart = host.querySelector('[data-testid="meeting-cancel-start"]') as HTMLButtonElement | null;
    expect(cancelStart).not.toBeNull();
    // During device starting the blocked Stop button is replaced by the explicit Cancel action.
    expect(host.querySelector('[data-testid="meeting-stop"]')).toBeNull();

    await act(async () => {
      cancelStart!.click();
    });
    await act(async () => {});

    expect(bridge.cancelFn).toHaveBeenCalledOnce();
    expect(host.querySelector('[data-testid="meeting-quick-start"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="meeting-live"]')).toBeNull();
  });
});

describe("MeetingsPage hub readiness without Core speech guidance", () => {
  it("reads readiness from /assistant only and never fetches or renders a speech setup offer (#41174)", async () => {
    apiMock.ready = false;
    const { MeetingsPage } = await import("./MeetingsPage");
    await act(async () => root.render(<MeetingsPage />));
    await act(async () => {});

    expect(apiMock.paths).not.toContain("/extensions/-/speech-setup");
    expect(apiMock.paths.filter((p) => p.startsWith("/extensions/-/speech-setup"))).toHaveLength(0);
    expect(host.querySelector('[data-testid="speech-setup-offer"]')).toBeNull();
    expect(host.querySelector('[data-testid="speech-setup-other-service"]')).toBeNull();
    const startBtn = host.querySelector('[data-testid="meeting-start"]') as HTMLButtonElement;
    expect(startBtn.disabled).toBe(true);
  });
});

describe("MeetingsPage hub recorder failure rollback and unmount completion", () => {
  it("exits live view with an error alert when audio.start fails, then starts normally on retry", async () => {
    apiMock.ready = true;
    localStorage.setItem("persona.meetings.consented.hub", "1");

    const { MeetingsPage } = await import("./MeetingsPage");
    const recorder = await import("./recorder");

    let failStart = true;
    const closeSpy = vi.fn();
    const sock = {
      binaryType: "",
      readyState: 1,
      onopen: null as ((e: unknown) => void) | null,
      onmessage: null as ((e: { data: unknown }) => void) | null,
      onclose: null as ((e: unknown) => void) | null,
      send: vi.fn(),
      close: vi.fn(),
    };
    const emptyKept = {
      save: async () => {},
      add: async () => {},
      read: async () => [],
      bounds: async () => null,
      drop: async () => {},
      remove: async () => {},
      forget: async () => {},
      meetings: async () => [],
    };
    recorder.setRecorderDeps({
      openAudio: async () => ({
        shared: false,
        start: async () => {
          if (failStart) throw new Error("audio_worklet_failed");
        },
        pause: () => {},
        onShareEnded: () => {},
        close: closeSpy,
      }),
      openSocket: () => sock,
      upload: async () => ({ transcription: "hub" }),
      kept: emptyKept,
      locks: null,
      setTimer: () => 0,
      clearTimer: () => {},
    });

    await act(async () => root.render(<MeetingsPage />));
    await act(async () => {});

    // Attempt 1: audio.start rejects -> must return to QuickStart with alert, never stay in fake live view.
    await act(async () => {
      (host.querySelector('[data-testid="meeting-start"]') as HTMLButtonElement).click();
    });
    await act(async () => {});

    expect(closeSpy).toHaveBeenCalledTimes(1);
    expect(host.querySelector('[data-testid="meeting-live"]')).toBeNull();
    expect(host.querySelector('[data-testid="meeting-quick-start"]')).not.toBeNull();
    const alert = host.querySelector('[data-testid="meeting-failed"]');
    expect(alert).not.toBeNull();
    expect(alert?.textContent?.trim().length).toBeGreaterThan(0);

    // Attempt 2: audio.start succeeds -> transitions cleanly to LiveMeeting in recording phase.
    failStart = false;
    await act(async () => {
      (host.querySelector('[data-testid="meeting-start"]') as HTMLButtonElement).click();
    });
    await act(async () => {});

    const live = host.querySelector('[data-testid="meeting-live"]');
    expect(live).not.toBeNull();
    expect(live?.getAttribute("data-phase")).toBe("recording");
    expect(host.querySelector('[data-testid="meeting-failed"]')).toBeNull();

    await act(async () => {
      await recorder.stopRecording();
      recorder.clearRecording();
    });
    await act(async () => {});
  });

  it("keeps finishing state intact when MeetingsPage unmounts while a complete upload is in flight", async () => {
    apiMock.ready = true;
    localStorage.setItem("persona.meetings.consented.hub", "1");

    const { MeetingsPage } = await import("./MeetingsPage");
    const recorder = await import("./recorder");

    const rows = new Map<string, unknown>();
    const forgetSpy = vi.fn(async (id: string) => void rows.delete(id));
    let resolveComplete!: (v: { transcription: string }) => void;
    let completeStarted = false;
    const sock = {
      binaryType: "",
      readyState: 1,
      onopen: null as ((e: unknown) => void) | null,
      onmessage: null as ((e: { data: unknown }) => void) | null,
      onclose: null as ((e: unknown) => void) | null,
      send: vi.fn(),
      close: vi.fn(),
    };
    recorder.setRecorderDeps({
      openAudio: async () => ({
        shared: false,
        start: async () => {},
        pause: () => {},
        onShareEnded: () => {},
        close: () => {},
      }),
      openSocket: () => sock,
      upload: async (_id, body) => {
        if (body.complete) {
          completeStarted = true;
          return await new Promise((res) => (resolveComplete = res));
        }
        return { transcription: "hub" };
      },
      uploadAudio: async () => ({ gaps: [] }),
      kept: {
        save: async (m) => void rows.set(m.id, m),
        add: async () => {},
        read: async () => [],
        bounds: async () => null,
        drop: async () => {},
        remove: async () => {},
        forget: forgetSpy,
        meetings: async () => [...rows.values()] as never,
      },
      locks: null,
      setTimer: () => 0,
      clearTimer: () => {},
    });

    await act(async () => root.render(<MeetingsPage />));
    await act(async () => {});
    await act(async () => {
      (host.querySelector('[data-testid="meeting-start"]') as HTMLButtonElement).click();
    });
    await act(async () => {});
    expect(recorder.recording()?.phase).toBe("recording");

    let stopping!: Promise<void>;
    await act(async () => {
      stopping = recorder.stopRecording();
    });
    expect(completeStarted).toBe(true);
    expect(forgetSpy).not.toHaveBeenCalled();

    // Switching pages unmounts MeetingsPage while complete upload is still pending.
    act(() => root.unmount());
    root = createRoot(host);
    expect(forgetSpy).not.toHaveBeenCalled();
    expect(rows.size).toBe(1);

    resolveComplete({ transcription: "hub" });
    await stopping;
    expect(forgetSpy).toHaveBeenCalledTimes(1);
    expect(rows.size).toBe(0);
    expect(recorder.recording()?.phase).toBe("ended");
    recorder.clearRecording();
  });

  it("defaults pre-recording explainer to off, remembers optional context in localStorage, and sends initial explainer config", async () => {
    stubDesktopBridge(true);
    localStorage.setItem("persona.meetings.consented.device", "1");
    const { MeetingsPage } = await import("./MeetingsPage");
    await act(async () => root.render(<MeetingsPage />));
    await act(async () => {});

    const toggle = host.querySelector('[data-testid="meeting-quickstart-explainer-toggle"]') as HTMLButtonElement;
    const ctxInput = host.querySelector('[data-testid="meeting-quickstart-explainer-context"]') as HTMLInputElement;
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    expect(ctxInput.value).toBe("");

    await act(async () => {
      toggle.click();
    });
    expect(toggle.getAttribute("aria-checked")).toBe("true");

    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
      setter?.call(ctxInput, "Distributed consensus & inference");
      ctxInput.dispatchEvent(new Event("input", { bubbles: true }));
      ctxInput.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(localStorage.getItem("persona.meetings.explainer_context")).toBe("Distributed consensus & inference");

    await act(async () => {
      (host.querySelector('[data-testid="meeting-start"]') as HTMLButtonElement).click();
    });
    await act(async () => {});

    expect(apiMock.uploads).toHaveLength(1);
    expect(apiMock.uploads[0].body).toMatchObject({
      explainer: { enabled: true, context: "Distributed consensus & inference" },
    });
  });

  it("hides pre-recording explainer controls and omits explainer payload on older managers", async () => {
    apiMock.explainerSupported = false;
    stubDesktopBridge(true);
    localStorage.setItem("persona.meetings.consented.device", "1");
    const { MeetingsPage } = await import("./MeetingsPage");
    await act(async () => root.render(<MeetingsPage />));
    await act(async () => {});

    expect(host.querySelector('[data-testid="meeting-quickstart-explainer-toggle"]')).toBeNull();
    expect(host.querySelector('[data-testid="meeting-quickstart-explainer-context"]')).toBeNull();

    await act(async () => {
      (host.querySelector('[data-testid="meeting-start"]') as HTMLButtonElement).click();
    });
    await act(async () => {});

    expect(apiMock.uploads).toHaveLength(1);
    expect(apiMock.uploads[0].body).not.toHaveProperty("explainer");
  });
});

function mockScrollMetrics(el: HTMLElement, initial: { scrollHeight: number; clientHeight: number; scrollTop: number }) {
  const metrics = { ...initial };
  Object.defineProperty(el, "scrollHeight", { get: () => metrics.scrollHeight, configurable: true });
  Object.defineProperty(el, "clientHeight", { get: () => metrics.clientHeight, configurable: true });
  Object.defineProperty(el, "scrollTop", {
    get: () => metrics.scrollTop,
    set: (v: number) => {
      metrics.scrollTop = v;
    },
    configurable: true,
  });
  return metrics;
}

describe("MeetingsPage wide live workbench, full captions, side chat, and smart auto-scroll", () => {
  it("renders a wide 3-column live workbench with LiveAsk as an independent right side chat sibling", async () => {
    apiMock.justMeFeature = true;
    apiMock.privateAskEnabled = true;
    apiMock.explainerSupported = true;
    localStorage.setItem("persona.meetings.consented.device", "1");
    const bridge = stubDesktopBridge(true);
    const { MeetingsPage } = await import("./MeetingsPage");
    const { clearRecording } = await import("./recorder");

    await act(async () => root.render(<MeetingsPage />));
    await act(async () => {});
    await act(async () => {
      (host.querySelector('[data-testid="meeting-start"]') as HTMLButtonElement).click();
    });
    await act(async () => {
      bridge.emit({ type: "ready" });
    });
    await act(async () => {});

    const stage = host.querySelector('[data-testid="meeting-live-stage"]');
    const workbench = host.querySelector('[data-testid="meeting-live-workbench"]');
    const readingArea = host.querySelector('[data-testid="meeting-reading-area"]');
    const captionsPanel = host.querySelector('[data-testid="meeting-captions-panel"]');
    const explainerPanel = host.querySelector('[data-testid="meeting-explainer-panel"]');
    const askPanel = host.querySelector('[data-testid="meeting-ask-panel"]');

    expect(stage).not.toBeNull();
    expect(workbench?.getAttribute("data-side-chat")).toBe("open");
    expect(workbench?.getAttribute("data-explainer")).toBe("open");
    expect(readingArea?.contains(captionsPanel)).toBe(true);
    expect(readingArea?.contains(explainerPanel)).toBe(true);
    expect(readingArea?.contains(askPanel)).toBe(false);
    expect(askPanel?.parentElement).toBe(workbench);
    expect(askPanel?.getAttribute("data-layout")).toBe("side-chat");

    await act(async () => {
      bridge.emit({ type: "error", code: "failed" });
    });
    clearRecording();
  });

  it("hides the side chat and lets captions + explainer fill the workbench when private ask is disabled", async () => {
    apiMock.justMeFeature = true;
    apiMock.privateAskEnabled = false;
    apiMock.explainerSupported = true;
    localStorage.setItem("persona.meetings.consented.device", "1");
    const bridge = stubDesktopBridge(true);
    const { MeetingsPage } = await import("./MeetingsPage");
    const { clearRecording } = await import("./recorder");

    await act(async () => root.render(<MeetingsPage />));
    await act(async () => {});
    await act(async () => {
      (host.querySelector('[data-testid="meeting-start"]') as HTMLButtonElement).click();
    });
    await act(async () => {
      bridge.emit({ type: "ready" });
    });
    await act(async () => {});

    const workbench = host.querySelector('[data-testid="meeting-live-workbench"]');
    expect(workbench?.getAttribute("data-side-chat")).toBe("hidden");
    expect(workbench?.getAttribute("data-explainer")).toBe("open");
    expect(host.querySelector('[data-testid="meeting-ask-panel"]')).toBeNull();
    expect(host.querySelector('[data-testid="meeting-captions-panel"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="meeting-explainer-panel"]')).not.toBeNull();

    await act(async () => {
      bridge.emit({ type: "error", code: "failed" });
    });
    clearRecording();
  });

  it("renders all retained captions beyond 16 lines plus interim without hard truncation", async () => {
    localStorage.setItem("persona.meetings.consented.device", "1");
    const bridge = stubDesktopBridge(true);
    const { MeetingsPage } = await import("./MeetingsPage");
    const { clearRecording } = await import("./recorder");

    await act(async () => root.render(<MeetingsPage />));
    await act(async () => {});
    await act(async () => {
      (host.querySelector('[data-testid="meeting-start"]') as HTMLButtonElement).click();
    });
    await act(async () => {
      bridge.emit({ type: "ready" });
      for (let i = 1; i <= 25; i++) {
        bridge.emit({ type: "line", start: i * 2, end: i * 2 + 1.5, text: `Caption line ${i}` });
      }
      bridge.emit({ type: "interim", start: 52, end: 53, text: "Speaking live now" });
    });
    await act(async () => {});

    const captions = host.querySelector('[data-testid="meeting-captions"]')!;
    expect(captions.textContent).toContain("Caption line 1");
    expect(captions.textContent).toContain("Caption line 16");
    expect(captions.textContent).toContain("Caption line 25");
    expect(captions.textContent).toContain("Speaking live now");
    expect(captions.querySelectorAll("p")).toHaveLength(26);

    await act(async () => {
      bridge.emit({ type: "error", code: "failed" });
    });
    clearRecording();
  });

  it("auto-scrolls captions when following, pauses on manual scroll up, and resumes on jump click or scrolling near bottom", async () => {
    localStorage.setItem("persona.meetings.consented.device", "1");
    const bridge = stubDesktopBridge(true);
    const { MeetingsPage } = await import("./MeetingsPage");
    const { clearRecording } = await import("./recorder");

    await act(async () => root.render(<MeetingsPage />));
    await act(async () => {});
    await act(async () => {
      (host.querySelector('[data-testid="meeting-start"]') as HTMLButtonElement).click();
    });
    await act(async () => {
      bridge.emit({ type: "ready" });
      bridge.emit({ type: "line", start: 1, end: 2, text: "First line" });
    });
    await act(async () => {});

    const captions = host.querySelector('[data-testid="meeting-captions"]') as HTMLDivElement;
    const metrics = mockScrollMetrics(captions, { scrollHeight: 1000, clientHeight: 300, scrollTop: 700 });

    // New line while following -> scrolls to bottom.
    metrics.scrollHeight = 1100;
    await act(async () => {
      bridge.emit({ type: "line", start: 3, end: 4, text: "Second line" });
    });
    expect(metrics.scrollTop).toBe(1100);
    expect(host.querySelector('[data-testid="meeting-captions-jump-latest"]')).toBeNull();

    // User scrolls up to review history -> pauses following and shows Jump button.
    metrics.scrollTop = 0;
    await act(async () => {
      captions.dispatchEvent(new Event("scroll"));
    });
    const jumpBtn = host.querySelector('[data-testid="meeting-captions-jump-latest"]') as HTMLButtonElement | null;
    expect(jumpBtn).not.toBeNull();
    expect(jumpBtn?.getAttribute("data-has-new")).toBeNull();

    // New interim arrives while paused -> does NOT steal scrollTop, marks new updates.
    metrics.scrollHeight = 1200;
    await act(async () => {
      bridge.emit({ type: "interim", start: 5, end: 6, text: "Third interim" });
    });
    expect(metrics.scrollTop).toBe(0);
    expect(host.querySelector('[data-testid="meeting-captions-jump-latest"]')?.getAttribute("data-has-new")).toBe("true");

    // Click Jump button -> jumps to bottom, hides button, resumes following.
    await act(async () => {
      (host.querySelector('[data-testid="meeting-captions-jump-latest"]') as HTMLButtonElement).click();
    });
    expect(metrics.scrollTop).toBe(1200);
    expect(host.querySelector('[data-testid="meeting-captions-jump-latest"]')).toBeNull();

    metrics.scrollHeight = 1300;
    await act(async () => {
      bridge.emit({ type: "line", start: 7, end: 8, text: "Fourth line" });
    });
    expect(metrics.scrollTop).toBe(1300);

    // Scroll up again, then manually scroll back near bottom (within 40px threshold) -> resumes automatically.
    metrics.scrollTop = 100;
    await act(async () => {
      captions.dispatchEvent(new Event("scroll"));
    });
    expect(host.querySelector('[data-testid="meeting-captions-jump-latest"]')).not.toBeNull();

    metrics.scrollTop = 980; // 1300 - 980 - 300 = 20 <= 40
    await act(async () => {
      captions.dispatchEvent(new Event("scroll"));
    });
    expect(host.querySelector('[data-testid="meeting-captions-jump-latest"]')).toBeNull();

    metrics.scrollHeight = 1400;
    await act(async () => {
      bridge.emit({ type: "line", start: 9, end: 10, text: "Fifth line" });
    });
    expect(metrics.scrollTop).toBe(1400);

    await act(async () => {
      bridge.emit({ type: "error", code: "failed" });
    });
    clearRecording();
  });
});
