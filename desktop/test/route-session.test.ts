import assert from "node:assert/strict";
import { EventEmitter, once } from "node:events";
import { registerHooks } from "node:module";
import test from "node:test";
import type { BrowserWindowConstructorOptions } from "electron";
import { hubPartition } from "../src/sessions.js";
import { parseHubAddress } from "../src/urls.js";

interface RequestDetails { method: string; url: string }
interface ResponseDetails {
  webContentsId: number;
  frame: object;
  initiatorOrigin: string;
  resourceType: string;
  url: string;
  statusCode: number;
}
type WebRequestHandler<Details> = (details: Details, callback: (response: { cancel?: boolean }) => void) => void;

let fixtureNumber = 0;

async function routeSessionFixture(t: test.TestContext) {
  const events = new EventEmitter();
  const windows: MockWindow[] = [];
  let request: WebRequestHandler<RequestDetails> | null = null;
  let response: WebRequestHandler<ResponseDetails> | null = null;
  let requestPermission: ((_contents: unknown, permission: string, callback: (granted: boolean) => void) => void) | null = null;
  let checkPermission: (() => boolean) | null = null;
  const session = {
    get cookies(): never { return assert.fail("confirmation must not read session credentials"); },
    webRequest: {
      onBeforeSendHeaders(handler: typeof request) { request = handler; },
      onHeadersReceived(handler: typeof response) { response = handler; },
    },
    setPermissionRequestHandler(handler: typeof requestPermission) { requestPermission = handler; },
    setPermissionCheckHandler(handler: typeof checkPermission) { checkPermission = handler; },
  };
  class MockWindow {
    readonly webContents = Object.assign(new EventEmitter(), {
      id: 41,
      mainFrame: {},
      session,
      openWindow: undefined as (() => { action: string }) | undefined,
      setWindowOpenHandler(handler: () => { action: string }) { this.openWindow = handler; },
    });
    destroyed = false;
    loadedURL: string | undefined;
    constructor(readonly options: BrowserWindowConstructorOptions) { windows.push(this); }
    async loadURL(url: string) {
      this.loadedURL = url;
      events.emit("load", url);
    }
    isDestroyed() { return this.destroyed; }
    destroy() { this.destroyed = true; }
  }
  const id = ++fixtureNumber;
  const stubKey = `__personaRouteSession${id}`;
  const electronUrl = `virtual:electron-route-session?case=${id}`;
  Reflect.set(globalThis, stubKey, MockWindow);
  const hooks = registerHooks({
    resolve(specifier, context, nextResolve) {
      return specifier === "electron" ? { url: electronUrl, shortCircuit: true } : nextResolve(specifier, context);
    },
    load(url, context, nextLoad) {
      if (url !== electronUrl) return nextLoad(url, context);
      return { format: "module", shortCircuit: true, source: `export const BrowserWindow = globalThis[${JSON.stringify(stubKey)}];` };
    },
  });
  t.after(() => {
    hooks.deregister();
    Reflect.deleteProperty(globalThis, stubKey);
  });
  const { confirmRouteSession } = await import(`../src/route-session.js?case=${id}`) as typeof import("../src/route-session.js");
  return {
    confirmRouteSession,
    windows,
    loaded: () => once(events, "load"),
    blocksRequest(details: RequestDetails) {
      assert.ok(request);
      let cancel: boolean | undefined;
      request(details, result => { cancel = result.cancel; });
      return cancel;
    },
    blocksResponse(details: ResponseDetails) {
      assert.ok(response);
      let cancel: boolean | undefined;
      response(details, result => { cancel = result.cancel; });
      return cancel;
    },
    assertNoPermissions() {
      assert.equal(checkPermission?.(), false);
      assert.ok(requestPermission);
      requestPermission(null, "notifications", granted => assert.equal(granted, false));
    },
    assertCleaned() {
      assert.ok(windows.every(window => window.destroyed));
      assert.equal(request, null);
      assert.equal(response, null);
    },
  };
}

const target = parseHubAddress("https://candidate.example/persona/");
const websocketURL = "wss://candidate.example/persona/api/v1/ws?client=desktop";

test("only the authenticated upgrade from the candidate's top frame confirms its session", async t => {
  const fixture = await routeSessionFixture(t);
  const signal = new AbortController().signal;
  const loaded = fixture.loaded();
  const result = fixture.confirmRouteSession(target, signal, async (window, address) => {
    assert.equal(window, fixture.windows[0]);
    assert.equal(address, target);
  });
  assert.deepEqual(await loaded, [target.url.href]);
  const window = fixture.windows[0]!;
  assert.equal(window.options.show, false);
  assert.deepEqual(window.options.webPreferences, {
    partition: hubPartition(target), sandbox: true, contextIsolation: true, nodeIntegration: false,
  });
  fixture.assertNoPermissions();
  assert.deepEqual(window.webContents.openWindow?.(), { action: "deny" });
  for (const event of ["will-navigate", "will-redirect"]) {
    let prevented = false;
    window.webContents.emit(event, { preventDefault: () => { prevented = true; } });
    assert.equal(prevented, true);
  }

  const upgrade = {
    webContentsId: window.webContents.id,
    frame: window.webContents.mainFrame,
    initiatorOrigin: target.url.origin,
    resourceType: "webSocket",
    url: websocketURL,
    statusCode: 101,
  };
  for (const invalid of [
    { webContentsId: 42 }, { frame: {} }, { initiatorOrigin: "https://other.example" },
    { resourceType: "xhr" }, { url: "wss://other.example/persona/api/v1/ws" },
    { url: "wss://candidate.example/api/v1/ws" }, { statusCode: 401 }, { statusCode: 200 },
  ]) {
    assert.equal(fixture.blocksResponse({ ...upgrade, ...invalid }), false);
    assert.equal(window.destroyed, false);
  }
  assert.equal(fixture.blocksResponse(upgrade), true);
  assert.equal(await result, true);
  fixture.assertCleaned();
});

test("session confirmation blocks writes and unrelated requests and tears down on abort", async t => {
  const fixture = await routeSessionFixture(t);
  const abort = new AbortController();
  const loaded = fixture.loaded();
  const result = fixture.confirmRouteSession(target, abort.signal, async () => {});
  await loaded;
  assert.equal(fixture.blocksRequest({ method: "GET", url: websocketURL }), false);
  assert.equal(fixture.blocksRequest({ method: "GET", url: target.url.href }), false);
  assert.equal(fixture.blocksRequest({ method: "HEAD", url: target.url.href }), false);
  assert.equal(fixture.blocksRequest({ method: "POST", url: target.url.href }), true);
  assert.equal(fixture.blocksRequest({ method: "GET", url: "https://other.example/persona/" }), true);
  assert.equal(fixture.blocksRequest({ method: "GET", url: "https://candidate.example/outside/" }), true);
  abort.abort();
  assert.equal(await result, false);
  fixture.assertCleaned();
});

test("abort before session confirmation or during pin setup prevents a page load", async t => {
  const fixture = await routeSessionFixture(t);
  assert.equal(await fixture.confirmRouteSession(target, AbortSignal.abort(), async () => {
    assert.fail("an aborted confirmation must not begin pin setup");
  }), false);
  assert.equal(fixture.windows.length, 0);
  const abort = new AbortController();
  let finishPinSetup!: () => void;
  const pinSetup = new Promise<void>(resolve => { finishPinSetup = resolve; });
  const result = fixture.confirmRouteSession(target, abort.signal, () => pinSetup);
  assert.equal(fixture.windows.length, 1);
  abort.abort();
  assert.equal(await result, false);
  fixture.assertCleaned();
  finishPinSetup();
  await pinSetup;
  assert.equal(fixture.windows[0]?.loadedURL, undefined);
  fixture.assertCleaned();
});
