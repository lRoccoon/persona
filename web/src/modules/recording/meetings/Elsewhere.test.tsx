// @vitest-environment jsdom
// Meetings recorded on another device (docs/web/web.md "Meetings", Recorded elsewhere): the page asks the hub with
// `now=1` and shows each meeting but its own recording, with its device, name and Open; an older hub's answer without
// `now` shows nothing; and the confirm says which device records what before recording here too.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../../../lib/api";
import { deviceName, ElsewhereConfirm, ElsewhereRows, useRecordingsElsewhere, type RecordingNow } from "./Elsewhere";
import { MEETINGS_CHANNEL } from "./meeting-parts";

const hub = vi.hoisted(() => ({ answer: {} as unknown, asked: [] as unknown[] }));
const toasts = vi.hoisted(() => [] as string[]);
const nav = vi.hoisted(() => ({ to: [] as unknown[] }));
vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: vi.fn(async (path: string, init: unknown) => {
    hub.asked.push([path, init]);
    const answer = typeof hub.answer === "function" ? (hub.answer as (p: string) => unknown)(path) : hub.answer;
    if (answer instanceof Error) throw answer;
    return answer;
  }),
}));
vi.mock("../../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../../ui/atoms")>()), toast: (text: string) => void toasts.push(text) }));
vi.mock("../../../lib/router", async (orig) => ({ ...(await orig<typeof import("../../../lib/router")>()), navigate: (r: unknown) => void nav.to.push(r) }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const phone: RecordingNow = { id: "rec-phone", name: "Weekly product sync", device: "phone", started_at: new Date(Date.now() - 125_000).toISOString() };
const mine: RecordingNow = { id: "rec-here", name: "Meeting", device: "computer", started_at: new Date().toISOString() };

function Page({ own }: { own?: string }) {
  return <ElsewhereRows list={useRecordingsElsewhere(own)} />;
}

async function draw(own?: string) {
  await act(async () => root.render(<Page own={own} />));
  await act(async () => {});
  return host;
}

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  hub.asked = [];
  nav.to = [];
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  toasts.length = 0;
});

const click = (sel: string) => (document.querySelector(sel) as HTMLElement).click();

// #22594: End on each, through the hub (#22551), asked as the page's own End asks; this browser's other tab says so.
describe("ending one from here", () => {
  it("asks, then ends it through the hub, and the row goes once the hub says it is over", async () => {
    hub.answer = (path: string) => (path.endsWith("/stop") ? { state: "ended" } : { now: [phone] });
    const el = await draw();
    act(() => click('[data-testid="meeting-elsewhere-end"]'));
    expect(hub.asked.some((a) => (a as string[])[0].endsWith("/stop"))).toBe(false);
    await act(async () => click('[data-testid="meeting-elsewhere-end-confirm"]'));
    await act(async () => {});
    expect(hub.asked).toContainEqual(["/recordings/rec-phone/stop", { method: "POST" }]);
    expect(el.querySelector('[data-testid="meeting-elsewhere"]')).toBeNull();
  });

  it("says Ending while its recorder ends it, and the End is back when the hub refused", async () => {
    hub.answer = (path: string) => (path.endsWith("/stop") ? { state: "stopping" } : { now: [phone] });
    const el = await draw();
    act(() => click('[data-testid="meeting-elsewhere-end"]'));
    await act(async () => click('[data-testid="meeting-elsewhere-end-confirm"]'));
    expect(el.querySelector('[role="status"]')?.textContent).toBeTruthy();
    expect(el.querySelector('[data-testid="meeting-elsewhere-end"]')).toBeNull();
    act(() => root.unmount());
    root = createRoot(host);
    hub.answer = (path: string) => (path.endsWith("/stop") ? new Error("refused") : { now: [phone] });
    await draw();
    act(() => click('[data-testid="meeting-elsewhere-end"]'));
    await act(async () => click('[data-testid="meeting-elsewhere-end-confirm"]'));
    await act(async () => {});
    expect(toasts).toHaveLength(1);
    expect(host.querySelector('[data-testid="meeting-elsewhere-end"]')).not.toBeNull();
  });

  it("says plainly when the hub is too old to end it: end it on the device that records", async () => {
    hub.answer = (path: string) => (path.endsWith("/stop") ? new ApiError(404, "Not Found", { code: "not_found" }) : { now: [phone] });
    await draw();
    act(() => click('[data-testid="meeting-elsewhere-end"]'));
    await act(async () => click('[data-testid="meeting-elsewhere-end-confirm"]'));
    await act(async () => {});
    expect(toasts).toEqual(["hub 还没更新，这里结束不了。请到正在录音的那台设备上结束。"]);
    expect(host.querySelector('[data-testid="meeting-elsewhere-end"]')).not.toBeNull();
  });

  it("asks this browser's recording tab to end it at once, so even a hub too old to end it is no dead end", async () => {
    vi.stubGlobal("navigator", { ...navigator, locks: { query: async () => ({ held: [{ name: "persona-meeting-rec-here" }] }) } });
    const heard: unknown[] = [];
    const tab = new BroadcastChannel(MEETINGS_CHANNEL);
    tab.onmessage = (e) => void heard.push(e.data);
    hub.answer = (path: string) => (path.endsWith("/stop") ? new ApiError(405, "Method Not Allowed", { code: "method_not_allowed" }) : { now: [mine] });
    const el = await draw();
    act(() => click('[data-testid="meeting-elsewhere-end"]'));
    await act(async () => click('[data-testid="meeting-elsewhere-end-confirm"]'));
    await act(async () => {});
    await act(async () => new Promise((r) => setTimeout(r, 20)));
    tab.close();
    expect(heard).toEqual([{ type: "end", id: "rec-here" }]);
    expect(toasts).toEqual([]);
    expect(el.querySelector('[role="status"]')).not.toBeNull();
  });

  it("says this computer records the one another tab of this browser holds", async () => {
    vi.stubGlobal("navigator", { ...navigator, locks: { query: async () => ({ held: [{ name: "persona-meeting-rec-here" }] }) } });
    hub.answer = { now: [mine, { ...phone, device: "computer" }] };
    const el = await draw();
    const rows = [...el.querySelectorAll('[data-testid="meeting-elsewhere"] > div')];
    expect(rows.map((r) => r.getAttribute("data-here"))).toEqual(["true", null]);
  });
});

describe("meetings recorded on another device", () => {
  it("shows each one but this page's own, with its device, name and Open", async () => {
    hub.answer = { now: [phone, mine] };
    const el = await draw("rec-here");
    expect(hub.asked[0]).toEqual(["/recordings", { query: { now: "1" } }]);
    const rows = el.querySelectorAll('[data-testid="meeting-elsewhere"] > div');
    expect(rows).toHaveLength(1);
    expect(rows[0].textContent).toContain("Weekly product sync");
    expect(rows[0].textContent).toContain("02:05");
    act(() => (el.querySelector('[data-testid="meeting-elsewhere-open"]') as HTMLElement).click());
    expect(nav.to).toEqual(["/kb/recordings/rec-phone"]);
  });

  it("shows nothing for an older hub's answer", async () => {
    hub.answer = { days: 14, recordings: [] };
    const el = await draw();
    expect(el.querySelector('[data-testid="meeting-elsewhere"]')).toBeNull();
  });

  it("asks before recording here, naming the device and the meeting", async () => {
    const start = vi.fn();
    await act(async () => root.render(<ElsewhereConfirm other={phone} onClose={() => {}} onStart={start} />));
    const dialog = document.body.textContent ?? "";
    expect(dialog).toContain("Weekly product sync");
    act(() => (document.querySelector('[data-testid="meeting-elsewhere-start"]') as HTMLElement).click());
    expect(start).toHaveBeenCalledOnce();
  });

  it("renders lark as Feishu meeting bot and unknown devices like computer in elsewhere rows", async () => {
    const computer = deviceName("computer");
    const lark = deviceName("lark");
    expect(lark).not.toBe(computer);
    expect(lark).not.toBe(deviceName("phone"));
    expect(lark).not.toBe(deviceName("watch"));
    expect(deviceName("unknown-device")).toBe(computer);
    expect(deviceName("phone")).not.toBe(computer);
    expect(deviceName("watch")).not.toBe(computer);

    const larkRow: RecordingNow = { id: "rec-lark", name: "Team standup", device: "lark", started_at: new Date(Date.now() - 60_000).toISOString() };
    hub.answer = { now: [larkRow] };
    const el = await draw();
    const rowText = el.querySelector('[data-testid="meeting-elsewhere"]')?.textContent ?? "";
    expect(rowText).toContain(lark);
    expect(rowText).toContain("Team standup");
  });
});
