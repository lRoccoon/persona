// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { earlyEntryIds, holdLazyImports } from "../../hold-lazy-imports";
import type { CatalogModule } from "./index";

function controlledCatalog(entries: Record<string, string>) {
  let release!: (module: CatalogModule) => void;
  const loaded = new Promise<CatalogModule>((resolve) => { release = resolve; });
  return { load: vi.fn(() => loaded), resolve: () => release({ default: entries, fallbacks: {} }) };
}

const earlyKey = "notify.needs_title";
const restKey = "chat-chatsearch.title";
let early: ReturnType<typeof controlledCatalog>;
let rest: ReturnType<typeof controlledCatalog>;

beforeEach(() => {
  history.replaceState(null, "", "/");
  vi.resetModules();
  early = controlledCatalog({ [earlyKey]: "Early English" });
  rest = controlledCatalog({ [restKey]: "Rest English" });
  vi.doMock("./locales/en/_meta.json?catalog=client-early", early.load);
  vi.doMock("./locales/en/_meta.json?catalog=client-rest", rest.load);
});

afterEach(() => {
  vi.doUnmock("./locales/en/_meta.json?catalog=client-early");
  vi.doUnmock("./locales/en/_meta.json?catalog=client-rest");
});

// Execute the import as hold-lazy-imports renders it into App's chunk (renderChunk, the build's last step before
// minifying), replacing the native import with a probe for when module evaluation can begin.
function lazyImport(targetModuleId: string, load: () => string): Promise<string> {
  const code = 'import("./Target-!~{001}~.js")';
  const app = { fileName: "assets/App-!~{000}~.js", facadeModuleId: "/web/src/App.tsx", moduleIds: ["/web/src/App.tsx"], modules: { "/web/src/App.tsx": { code } } };
  const target = { fileName: "assets/Target-!~{001}~.js", facadeModuleId: targetModuleId, moduleIds: [targetModuleId], modules: {} };
  const meta = { chunks: { [app.fileName]: app, [target.fileName]: target } };
  const context = { error: (message: string): never => { throw new Error(message); } };
  const render = holdLazyImports.renderChunk as unknown as (this: typeof context, ...args: unknown[]) => string | null;
  const rendered = render.call(context, code, app, {}, meta);
  const expression = (rendered ?? code).replace('import("./Target-!~{001}~.js")', "load()");
  return new Function("globalThis", "load", `return ${expression}`)(globalThis, load);
}

it("runs an early entry with its strings while an ordinary lazy entry still waits for rest", async () => {
  const { i18nEarly, startI18n, t } = await import("./index");
  const { deferMainRestCatalog, openFirstScreenGate } = await import("../lib/first-screen-gate");
  await startI18n("en", deferMainRestCatalog);
  const notifyEntry = [...earlyEntryIds].find((id) => id.endsWith("/attention-signals-runtime.ts"))!;
  expect(notifyEntry).toBeDefined();
  const drawEarly = vi.fn(() => t(earlyKey));
  const drawRest = vi.fn(() => t(restKey));
  const earlyImport = lazyImport(notifyEntry, drawEarly);
  const restImport = lazyImport("/src/views/chat/ChatSearch.tsx", drawRest);
  // Attach rejection handlers before checking the probes so a broken wrapper cannot cause an unhandled rejection.
  void earlyImport.catch(() => {});
  void restImport.catch(() => {});
  await vi.waitFor(() => expect(early.load).toHaveBeenCalledOnce());
  expect(rest.load).not.toHaveBeenCalled();
  expect(drawEarly).not.toHaveBeenCalled();
  expect(drawRest).not.toHaveBeenCalled();
  early.resolve();
  await i18nEarly();
  await vi.waitFor(() => expect(drawEarly).toHaveReturnedWith("Early English"));
  expect(drawRest).not.toHaveBeenCalled();
  expect(() => t(restKey)).toThrow();
  openFirstScreenGate();
  await vi.waitFor(() => expect(rest.load).toHaveBeenCalledOnce());
  expect(drawRest).not.toHaveBeenCalled();
  rest.resolve();
  await expect(restImport).resolves.toBe("Rest English");
  await expect(earlyImport).resolves.toBe("Early English");
});

it.each(["/settings", "/agents", "/persona/linked-chat?at=message", "/screen/computer", "/#/authorize-browser?request=demo"])(
  "starts both catalogs in parallel on %s and merges early first",
  async (path) => {
    history.replaceState(null, "", path);
    const { deferMainRestCatalog } = await import("../lib/first-screen-gate");
    const { i18nEarly, i18nRest, startI18n, t } = await import("./index");
    await startI18n("en", deferMainRestCatalog);
    await vi.waitFor(() => {
      expect(early.load).toHaveBeenCalledOnce();
      expect(rest.load).toHaveBeenCalledOnce();
    });
    const ready = vi.fn();
    void i18nEarly()?.then(ready);
    rest.resolve();
    await vi.importMock("./locales/en/_meta.json?catalog=client-rest");
    expect(ready).not.toHaveBeenCalled();
    expect(() => t(restKey)).toThrow();
    early.resolve();
    await i18nRest();
    expect(ready).toHaveBeenCalledOnce();
    expect(t(earlyKey)).toBe("Early English");
    expect(t(restKey)).toBe("Rest English");
  },
);

it("rejects late early and rest strings from the old language", async () => {
  const { currentLanguage, i18nRest, initI18n, startI18n, t } = await import("./index");
  await initI18n("ja");
  const japanese = [t(earlyKey), t(restKey)];
  await startI18n("en");
  const oldLoad = i18nRest();
  await vi.waitFor(() => {
    expect(early.load).toHaveBeenCalledOnce();
    expect(rest.load).toHaveBeenCalledOnce();
  });
  await initI18n("ja");
  early.resolve();
  rest.resolve();
  await oldLoad;
  expect(currentLanguage()).toBe("ja");
  expect([t(earlyKey), t(restKey)]).toEqual(japanese);
});

it("does not fetch the old language's rest when its gate opens after an init", async () => {
  const { i18nRest, initI18n, startI18n } = await import("./index");
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  await startI18n("en", () => gate);
  const oldLoad = i18nRest();
  early.resolve();
  await initI18n("ja");
  // Resolving the mocked rest makes this test fail by assertion, rather than time out, if it gets fetched.
  rest.resolve();
  release();
  await oldLoad;
  expect(rest.load).not.toHaveBeenCalled();
});
