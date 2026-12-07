// @vitest-environment jsdom
// Shared online-meeting artifacts on a recording detail: lists magic-share docs and chat images/files/links,
// opens external doc links safely, views downloaded chat images in the lightbox, shows unreadable reasons when
// permissions are missing, renders inline artifact citations and Referenced material in minutes, and refreshes
// on meeting_live "artifacts" events.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import type { KBDetailResponse, RecordingArtifact } from "../../lib/kb";
import { setRosterDefault } from "../../lib/manager-choice";
import { getState } from "../../lib/store";
import { EntryDetail } from "../../views/knowledge/KBDetail";
import { recording } from "./module";
import "./test-register";

const hub = vi.hoisted(() => ({ listeners: new Map<string, Set<(msg: Record<string, unknown>) => void>>() }));
vi.mock("../../lib/store", async (original) => ({
  ...await original<typeof import("../../lib/store")>(),
  onHubEvent: (type: string, l: (msg: Record<string, unknown>) => void) => {
    if (!hub.listeners.has(type)) hub.listeners.set(type, new Set());
    hub.listeners.get(type)!.add(l);
    return () => { hub.listeners.get(type)?.delete(l); };
  },
}));
vi.mock("../../ui/atoms", async (original) => ({ ...await original<typeof import("../../ui/atoms")>(), toast: vi.fn() }));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Req = { url: string; init: RequestInit; resolve: (value: Response) => void };
const id = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";
const detailPath = `/api/v1/kb/recordings/${id}`;
const livePath = `/api/v1/recordings/${id}/live`;
const photosPath = `/api/v1/recordings/${id}/photos`;
const artifactsPath = `/api/v1/recordings/${id}/artifacts`;
const artifactImagePath = (n: number) => `${artifactsPath}/${n}`;
const started = new Date(2026, 10, 10, 14).toISOString();

let requests: Req[];
let host: HTMLDivElement;
let root: Root;
let urls: number;
const created = vi.fn((blob: Blob) => { void blob; return `blob:artifact-${++urls}`; });
const revoked = vi.fn();
const initial = { features: getState().features };

const pending = (path: string) => requests.filter((r) => r.url === path);
const reply = async (req: Req | undefined, body: unknown, status = 200) => act(async () => {
  expect(req, "expected request").toBeDefined();
  req!.resolve(new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } }));
});
const replyImage = async (req: Req | undefined) => act(async () => {
  expect(req, "expected image request").toBeDefined();
  req!.resolve(new Response(new Uint8Array([0x89, 0x50, 0x4e, 0x47]), { status: 200, headers: { "Content-Type": "image/png" } }));
});
const fire = (msg: Record<string, unknown>) => act(() => {
  hub.listeners.get(String(msg.type))?.forEach((l) => l(msg));
});

const sampleArtifacts = (): RecordingArtifact[] => [
  {
    n: 1,
    id: "share:sh_perf",
    kind: "doc",
    source: "magic_share",
    at: 12,
    sharer: "Alice",
    title: "Q3 Performance Report",
    url: "https://docs.example.com/docx/perf",
    content: "P99 latency improved from 420ms to 190ms after cache rollout.",
    has_image: false,
    cited: true,
    added_at: "2026-11-10T06:00:12Z",
  },
  {
    n: 2,
    id: "share:sh_budget",
    kind: "doc",
    source: "magic_share",
    at: 20,
    sharer: "Bob",
    title: "Restricted Budget",
    url: "https://docs.example.com/sheets/budget",
    unreadable_reason: "missing Feishu app permission (sheets:spreadsheet:readonly)",
    has_image: false,
    cited: true,
    added_at: "2026-11-10T06:00:20Z",
  },
  {
    n: 3,
    id: "chat_img:om1:img1",
    kind: "image",
    source: "chat",
    at: 35,
    sharer: "Carol",
    title: "CPU Chart",
    caption: "CPU drop after deploy",
    has_image: true,
    mime: "image/png",
    width: 16,
    height: 12,
    cited: true,
    added_at: "2026-11-10T06:00:35Z",
  },
];

const detailFixture = (minutes?: KBDetailResponse["detail"]["minutes"]): KBDetailResponse => ({
  detail: {
    kind: "recordings",
    id,
    path: `recordings/${id}`,
    meta: {
      title: "Q3 Performance Review",
      started_at: started,
      duration: 60,
      device: "lark",
      complete: true,
      kind: "meeting",
      revision: 3,
      minutes_state: minutes ? "ready" : "pending",
      updated: new Date(Date.now() - 60_000).toISOString(),
    },
    segments: [
      { start: 0, end: 8, text: "Alice: Let's review the Q3 performance report." },
      { start: 10, end: 18, text: "Bob: Keep the cache enabled and check Q4 budget." },
    ],
    ...(minutes ? { minutes } : {}),
  },
});

beforeEach(async () => {
  await initI18n("en", recording.locales!);
  localStorage.clear();
  setToken("synthetic-owner-a");
  setRosterDefault("assistant");
  history.replaceState(null, "", `/kb/recordings/${id}`);
  requests = [];
  urls = 0;
  vi.clearAllMocks();
  vi.stubGlobal("fetch", vi.fn((url: string, init: RequestInit) => new Promise<Response>((resolve) => requests.push({ url, init, resolve }))));
  Object.defineProperty(URL, "createObjectURL", { value: created, configurable: true });
  Object.defineProperty(URL, "revokeObjectURL", { value: revoked, configurable: true });
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} unobserve() {} });
  Object.defineProperty(HTMLElement.prototype, "scrollTo", { value: vi.fn(), configurable: true });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  Object.assign(getState(), { features: ["meeting_attendance", "meeting_conversation", "meeting_photos"] });
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  hub.listeners.clear();
  Object.assign(getState(), initial);
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("RecordingArtifacts", () => {
  it("lists shared docs and chat images, opens image lightbox, shows Feishu device label, inline citations, and Referenced material", async () => {
    const minutes: KBDetailResponse["detail"]["minutes"] = {
      version: 1,
      revision: 3,
      generated_at: "2026-11-10T14:05:00Z",
      title: "Q3 Performance Review",
      when: "2026-11-10 14:00",
      markdown: "# Q3 Performance Review\n\n## Referenced material\n- [M1] [Q3 Performance Report](https://docs.example.com/docx/perf)",
      overview: {
        headline: "Caching cut P99 latency by 55%.",
        conclusions: [
          { text: "P99 latency fell to 190ms per the performance report.", at: 12, artifact: 1 },
        ],
        groups: [{
          topics: [{
            title: "Performance",
            icon: "performance",
            bullets: [
              { text: "CPU dropped right after rollout.", at: 35, artifact: 3, who: "Carol" },
            ],
          }],
        }],
      },
      points: [{ text: "CPU dropped right after rollout.", at: 35, artifact: 3, who: "Carol" }],
      decisions: [{ text: "Keep cache enabled.", at: 12, artifact: 1 }],
      actions: [{ id: "a1", who: "Alice", what: "Share Q4 budget access", at: 20, artifact: 2 }],
      open: [{ text: "Confirm Q4 budget cluster count", at: 20, artifact: 2 }],
      references: [
        { n: 1, kind: "doc", title: "Q3 Performance Report", url: "https://docs.example.com/docx/perf", sharer: "Alice", at: 12, cited: true },
        { n: 2, kind: "doc", title: "Restricted Budget", url: "https://docs.example.com/sheets/budget", sharer: "Bob", at: 20, cited: true, unreadable_reason: "missing Feishu app permission (sheets:spreadsheet:readonly)" },
        { n: 3, kind: "image", title: "CPU Chart", sharer: "Carol", at: 35, cited: true, has_image: true },
      ],
    };

    act(() => {
      root.render(<EntryDetail kind="recordings" id={id} reloadKey={0} onToggleSidebar={() => {}} onBack={() => {}} onOpen={() => {}} onSaved={() => {}} />);
    });

    await reply(pending(detailPath).at(-1), detailFixture(minutes));
    await reply(pending(artifactsPath).at(-1), { artifacts: sampleArtifacts() });
    if (pending(livePath).length) await reply(pending(livePath).at(-1), { next: 2, fed: 2, revs: { artifacts: 3 } });
    if (pending(photosPath).length) await reply(pending(photosPath).at(-1), { photos: [] });

    // Device label says Feishu meeting bot, not phone or computer.
    expect(host.textContent).toContain(t("recording.device_lark"));

    // Shared material section renders all 3 artifacts.
    const section = host.querySelector<HTMLElement>("[data-recording-artifacts]");
    expect(section).not.toBeNull();
    const docLink = section!.querySelector<HTMLAnchorElement>('a[href="https://docs.example.com/docx/perf"]');
    expect(docLink).not.toBeNull();
    expect(docLink!.textContent).toContain("Q3 Performance Report");
    expect(docLink!.target).toBe("_blank");
    expect(docLink!.rel).toContain("noopener");

    // Unreadable document shows reason clearly.
    expect(section!.querySelector("[data-artifact-unreadable]")?.textContent).toContain("sheets:spreadsheet:readonly");

    // Collapsible document excerpt expands to show extracted content.
    const excerptBtn = [...section!.querySelectorAll("button")].find((b) => b.textContent?.includes(t("recording.artifact_content")));
    expect(excerptBtn).toBeDefined();
    act(() => excerptBtn!.click());
    expect(section!.textContent).toContain("420ms to 190ms");

    // Downloaded chat image fetches /artifacts/3 and opens ImageViewer lightbox on click.
    await replyImage(pending(artifactImagePath(3)).at(-1));
    const imgBtn = section!.querySelector<HTMLButtonElement>(`button[aria-label="${t("recording.artifact_open_image", { n: 3 })}"]`);
    expect(imgBtn).not.toBeNull();
    expect(imgBtn!.disabled).toBe(false);
    expect(imgBtn!.querySelector("img")?.src).toBe("blob:artifact-1");
    act(() => imgBtn!.click());
    expect(document.body.querySelector('img[src="blob:artifact-1"]')).not.toBeNull();

    // Minutes show inline artifact citations and Referenced material section with links.
    const minutesEl = host.querySelector<HTMLElement>("[data-recording-minutes]");
    expect(minutesEl).not.toBeNull();
    expect(minutesEl!.querySelector('[data-minutes-artifact="1"]')?.textContent).toContain("Q3 Performance Report");
    expect(minutesEl!.querySelector('[data-minutes-artifact="3"]')?.textContent).toContain("CPU Chart");
    const refsEl = minutesEl!.querySelector<HTMLElement>("[data-minutes-references]");
    expect(refsEl).not.toBeNull();
    expect(refsEl!.textContent).toContain(t("recording.minutes_references"));
    expect(refsEl!.querySelector('a[href="https://docs.example.com/docx/perf"]')?.textContent).toContain("Q3 Performance Report");
    expect(refsEl!.querySelector('a[href="https://docs.example.com/sheets/budget"]')?.textContent).toContain("Restricted Budget");
    expect(refsEl!.textContent).toContain("sheets:spreadsheet:readonly");

    // Live meeting_live event with changed: ["artifacts"] triggers a refresh.
    const before = pending(artifactsPath).length;
    fire({ type: "meeting_live", recording_id: id, manager: "assistant", changed: ["artifacts"] });
    expect(pending(artifactsPath).length).toBe(before + 1);
  });
});
