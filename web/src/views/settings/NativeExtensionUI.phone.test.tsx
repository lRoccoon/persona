// @vitest-environment jsdom
// The actual native page and stream adapter with an injected transport: what a page's link to the phone's own settings
// does on the web. Not live-backend evidence.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { UIStreamRequest, UIStreamSnapshot, View } from "../../lib/extension-wire";
import type { AppUIStreamPage } from "../../lib/extension-ui-app-stream";
const seam = vi.hoisted(() => ({
  entries: [] as Array<{ adapter: AppUIStreamPage; sent: UIStreamRequest[]; frame: (body: object) => void }>,
  toast: vi.fn(), open: vi.fn(), compose: vi.fn(),
}));
vi.mock("../../lib/managers", () => ({ listManagers: async () => ({ default: "manager" }) }));
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: seam.toast }));
vi.mock("../../lib/links", async (original) => ({ ...(await original<typeof import("../../lib/links")>()), openLink: seam.open }));
vi.mock("./ExtensionView", async (original) => ({ ...(await original<typeof import("./ExtensionView")>()), composeAssistant: seam.compose }));
vi.mock("../../lib/extension-ui-app-stream", async (original) => {
  const mod = await original<typeof import("../../lib/extension-ui-app-stream")>();
  return { ...mod, appUIStreamPage: (options: Parameters<typeof mod.appUIStreamPage>[0], manager: string, effect: Parameters<typeof mod.appUIStreamPage>[2], failed: Parameters<typeof mod.appUIStreamPage>[3]) => {
    let receive: (raw: string) => void = () => {};
    const sent: UIStreamRequest[] = [];
    const adapter = new mod.AppUIStreamPage(options, manager, {
      connected: () => true, send: (r) => { sent.push(r); }, frames: (fn) => { receive = fn; return () => {}; }, connection: () => () => {},
    }, effect, failed);
    seam.entries.push({ adapter, sent, frame: (body) => receive(JSON.stringify({ type: "extension_ui_stream", manager, ...body })) });
    return adapter;
  } };
});
import { initI18n } from "../../i18n";
import { NativeExtensionUI } from "./NativeExtensionUI";
import { LegacyExtensionUI } from "./ExtensionView";

let root: Root, host: HTMLDivElement;
beforeEach(() => {
  Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true, matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }) });
  seam.entries = []; seam.toast.mockClear(); seam.open.mockClear(); seam.compose.mockClear();
  history.replaceState({}, "", "/extension/example-phone/main");
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  seam.entries.forEach((e) => e.adapter.dispose());
  host.remove(); vi.restoreAllMocks();
  await initI18n("zh-Hans");
});

const view: View = { sections: [{ key: "section", items: [{ type: "button", key: "phone", title: "Phone settings", action: { id: "phone" } }] }] };

/** Mounts the page, presses its one button and answers with result: what the stream receipt carries. */
async function pressAndAnswer(result: { open_url?: string; toast?: string }) {
  await act(async () => root.render(<NativeExtensionUI extension="example-phone" ui="main" legacy={(props) => <LegacyExtensionUI {...props} />} />));
  const entry = seam.entries[0]!;
  await act(async () => {
    const open = entry.sent.find((r) => r.request === "open")!;
    const snapshot: UIStreamSnapshot = { protocol: 1, session: "session-0", epoch: "epoch-0", version: 1, root_key: "root", view };
    entry.frame({ kind: "snapshot", request_id: open.request_id, snapshot });
  });
  const button = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === "Phone settings")!;
  expect(button).toBeDefined();
  await act(async () => button.click());
  const request = entry.sent.find((r) => r.request === "event")!;
  if (request.request !== "event") throw Error("event expected");
  await act(async () => {
    entry.frame({ kind: "delta", delta: { protocol: 1, session: "session-0", epoch: "epoch-0", base_version: 1, version: 2, operations: [] } });
    entry.frame({ kind: "receipt", request_id: request.request_id, receipt: { session: "session-0", epoch: "epoch-0", event_id: request.interaction.event_id, version: 2, status: "accepted", result } });
    for (let i = 0; i < 12; i++) await Promise.resolve();
  });
}

describe("a native page's link to the phone's own settings", () => {
  it.each([
    ["en", "Open this on your Android phone to change what Persona can do there"],
    ["ja", "Persona がスマートフォンでできることを変えるには、Android のスマートフォンで開いてください"],
    ["zh-Hans", "请在安卓手机上打开，管理 Persona 在手机上能做什么"],
  ] as const)("says in %s where the page is, in place of the page's toast, and opens nothing", async (lang, note) => {
    await initI18n(lang);
    await pressAndAnswer({ open_url: "persona://settings/connectors/phone", toast: "Opening phone settings" });
    expect(seam.toast).toHaveBeenCalledTimes(1);
    expect(seam.toast).toHaveBeenCalledWith(note, "ok");
    expect(seam.open).not.toHaveBeenCalled();
    expect(seam.compose).not.toHaveBeenCalled();
  }, 15_000);

  it("still opens an ordinary https link with the page's own toast", async () => {
    await pressAndAnswer({ open_url: "https://example.com/help", toast: "Opening help" });
    expect(seam.toast).toHaveBeenCalledWith("Opening help", "ok");
    expect(seam.open).toHaveBeenCalledWith("https://example.com/help");
  });
});
