// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { createPrng } from "../../test/mbt-engine";
import type { NavPage } from "../SidebarParts";

interface DeferredPatch {
  kind: "enabled" | "omit" | "put";
  op: string;
  key: string;
  scopeAtStart: string;
  ownerAtStart: string;
  instanceId: number;
  scopeEpochAtStart: number;
  isUndo: boolean;
  resolve: (result: "saved" | "failed") => void;
  reject: (err: unknown) => void;
}

const harness = vi.hoisted(() => ({
  currentOwner: "owner-a",
  currentFeedScope: "hub-a|owner-a",
  ownerListeners: new Set<() => void>(),
  writes: [] as DeferredPatch[],
  shownCalls: [] as { key: string; shown: boolean; ownerAtCall: string; scopeAtCall: string }[],
  resetPrefsCalls: 0,
  undoResetCalls: 0,
  toasts: [] as { text: string; tone?: string; action?: { label: string; run: () => void } }[],
  enabledBuiltIns: new Set<string>(["inbox"]),
  hiddenNavPages: new Set<string>(["inbox", "p:demo/board"]),
  prefs: { order: ["inbox", "kb", "p:demo/board"], shown: ["inbox"], hidden: [] as string[] },
  tagInstanceId: 1,
  tagScopeEpoch: 0,
  tagIsUndo: false,
}));

const setOwnerAndScope = (owner: string, scope = `hub-a|${owner}`) => {
  harness.currentOwner = owner;
  harness.currentFeedScope = scope;
  harness.ownerListeners.forEach((fn) => fn());
};

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  credentialOwner: () => harness.currentOwner,
  subscribeCredentialOwner: (listener: () => void) => {
    harness.ownerListeners.add(listener);
    return () => harness.ownerListeners.delete(listener);
  },
}));

vi.mock("../../lib/feed-cache", () => ({
  feedCacheScope: () => harness.currentFeedScope,
}));

vi.mock("../../lib/start-page-choice", () => ({
  useStartPageSynced: () => true,
}));

vi.mock("../../lib/sidebar-visibility-write", () => ({
  patchSidebarEnabled: (op: string, key: string) =>
    new Promise<"saved" | "failed">((resolve, reject) => {
      harness.writes.push({
        kind: "enabled",
        op,
        key,
        scopeAtStart: harness.currentFeedScope,
        ownerAtStart: harness.currentOwner,
        instanceId: harness.tagInstanceId,
        scopeEpochAtStart: harness.tagScopeEpoch,
        isUndo: harness.tagIsUndo,
        resolve,
        reject,
      });
    }),
  patchSidebarVisibility: (op: string, key: string) =>
    new Promise<"saved" | "failed">((resolve, reject) => {
      harness.writes.push({
        kind: "omit",
        op,
        key,
        scopeAtStart: harness.currentFeedScope,
        ownerAtStart: harness.currentOwner,
        instanceId: harness.tagInstanceId,
        scopeEpochAtStart: harness.tagScopeEpoch,
        isUndo: harness.tagIsUndo,
        resolve,
        reject,
      });
    }),
  putSidebarVisibility: (body: Record<string, unknown>) =>
    new Promise<"saved" | "failed">((resolve, reject) => {
      harness.writes.push({
        kind: "put",
        op: "put",
        key: JSON.stringify(body),
        scopeAtStart: harness.currentFeedScope,
        ownerAtStart: harness.currentOwner,
        instanceId: harness.tagInstanceId,
        scopeEpochAtStart: harness.tagScopeEpoch,
        isUndo: harness.tagIsUndo,
        resolve,
        reject,
      });
    }),
}));

vi.mock("../../lib/sidebar-pages", async (orig) => ({
  ...(await orig<typeof import("../../lib/sidebar-pages")>()),
  useSidebarPrefs: () => harness.prefs,
  getSidebarPrefs: () => harness.prefs,
  setPageShown: (key: string, shown: boolean) => {
    harness.shownCalls.push({
      key,
      shown,
      ownerAtCall: harness.currentOwner,
      scopeAtCall: harness.currentFeedScope,
    });
  },
  resetSidebarPrefs: () => {
    harness.resetPrefsCalls += 1;
  },
}));

vi.mock("../../lib/sidebar-page-more", async (orig) => ({
  ...(await orig<typeof import("../../lib/sidebar-page-more")>()),
  undoSidebarPrefsReset: () => {
    harness.undoResetCalls += 1;
    return true;
  },
}));

const demoPages: NavPage[] = [
  { k: "inbox", label: "Inbox", icon: "inbox" } as NavPage,
  { k: "kb", label: "Knowledge", icon: "book" } as NavPage,
  { k: "p:demo/board", label: "Board", title: "Board · Demo", icon: "star" } as NavPage,
];

vi.mock("../SidebarParts", () => ({
  useNavPages: () => ({
    all: demoPages,
    hiddenNavPages: harness.hiddenNavPages,
    enabledBuiltInPages: harness.enabledBuiltIns,
    syncedVisibility: true,
    syncedVisibilityV2: true,
  }),
}));

vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: (text: string, tone?: string, action?: { label: string; run: () => void }) => {
    harness.toasts.push({ text, tone, action });
  },
}));

const { SidebarPagesGroup } = await import("./AppearancePagesCard");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
  });
};

const optionBtn = (key: string, opt: "sidebar" | "more" | "hidden") =>
  host.querySelector<HTMLButtonElement>(`[data-page="${key}"] button[data-placement-option="${opt}"]`);

const resetBtn = () =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find(
    (b) => b.textContent?.trim() === t("settings.sidebar_pages_reset"),
  );

beforeEach(async () => {
  await initI18n("en");
  harness.currentOwner = "owner-a";
  harness.currentFeedScope = "hub-a|owner-a";
  harness.ownerListeners.clear();
  harness.writes.length = 0;
  harness.shownCalls.length = 0;
  harness.resetPrefsCalls = 0;
  harness.undoResetCalls = 0;
  harness.toasts.length = 0;
  harness.enabledBuiltIns = new Set(["inbox"]);
  harness.hiddenNavPages = new Set(["inbox", "p:demo/board"]);
  harness.prefs = { order: ["inbox", "kb", "p:demo/board"], shown: ["inbox"], hidden: [] };
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("AppearancePagesCard SidebarPagesGroup concurrency and scope fencing", () => {
  it("blocks duplicate synchronous placement writes and holds the pending lock across two-step promote writes", async () => {
    // Make `kb` both disabled AND omitted so Hidden -> Sidebar performs enable_page followed by restore_page.
    harness.enabledBuiltIns = new Set();
    harness.hiddenNavPages = new Set(["kb", "p:demo/board"]);

    act(() => root.render(<SidebarPagesGroup />));
    await flush();

    const kbSidebar = optionBtn("kb", "sidebar")!;
    const boardSidebar = optionBtn("p:demo/board", "sidebar")!;
    act(() => {
      kbSidebar.click();
      kbSidebar.click();
      boardSidebar.click();
    });
    expect(harness.writes).toHaveLength(1);
    expect(harness.writes[0]).toMatchObject({ kind: "enabled", op: "enable_page", key: "kb" });

    // Resolve step 1 (enable_page): step 2 (restore_page) starts immediately and pending must stay locked throughout.
    harness.writes.shift()!.resolve("saved");
    await flush();
    expect(harness.writes).toHaveLength(1);
    expect(harness.writes[0]).toMatchObject({ kind: "omit", op: "restore_page", key: "kb" });
    expect(boardSidebar.disabled).toBe(true);

    // Resolve step 2: placement commits once and controls unlock.
    harness.writes.shift()!.resolve("saved");
    await flush();
    expect(harness.shownCalls).toHaveLength(1);
    expect(harness.shownCalls[0]).toMatchObject({ key: "kb", shown: true });
    expect(boardSidebar.disabled).toBe(false);
  });

  it("blocks duplicate Undo clicks and prevents Undo from mutating preferences after a scope/owner switch", async () => {
    act(() => root.render(<SidebarPagesGroup />));
    await flush();

    // Rapid double-click on Reset -> only one PUT must fire.
    const rBtn = resetBtn()!;
    act(() => {
      rBtn.click();
      rBtn.click();
    });
    expect(harness.writes).toHaveLength(1);
    expect(harness.writes[0]!.kind).toBe("put");

    harness.writes.shift()!.resolve("saved");
    await flush();
    expect(harness.resetPrefsCalls).toBe(1);
    expect(harness.toasts).toHaveLength(1);
    const undoAction = harness.toasts[0]!.action!;
    expect(undoAction).toBeDefined();

    // Switch scope/owner BEFORE clicking Undo: Undo must NOT fire PUT or mutate new owner's sidebar prefs.
    await act(async () => setOwnerAndScope("owner-b"));
    await flush();
    act(() => undoAction.run());
    await flush();
    expect(harness.writes).toHaveLength(0);
    expect(harness.undoResetCalls).toBe(0);

    // Repeat reset on owner-b and double-click Undo synchronously: only one Undo PUT + undoSidebarPrefsReset.
    act(() => resetBtn()!.click());
    expect(harness.writes).toHaveLength(1);
    harness.writes.shift()!.resolve("saved");
    await flush();
    const undoActionB = harness.toasts[1]!.action!;
    act(() => {
      undoActionB.run();
      undoActionB.run();
    });
    expect(harness.writes).toHaveLength(1);
    expect(harness.undoResetCalls).toBe(1);
  });

  it("reconciles same-scope placement after local unmount without toasts while blocking cross-owner writes", async () => {
    harness.enabledBuiltIns = new Set();
    harness.hiddenNavPages = new Set();

    act(() => root.render(<SidebarPagesGroup />));
    await flush();

    // Start Hidden -> Sidebar on extension page, unmount locally (same scope), then resolve "saved".
    act(() => optionBtn("p:demo/board", "sidebar")!.click());
    expect(harness.writes).toHaveLength(1);
    const op1 = harness.writes.shift()!;

    act(() => root.unmount());
    op1.resolve("saved");
    await flush();
    expect(harness.shownCalls).toHaveLength(1);
    expect(harness.toasts).toHaveLength(0);

    // Remount, start another write, unmount, switch owner -> must drop both setPageShown and error toasts.
    root = createRoot(host);
    act(() => root.render(<SidebarPagesGroup />));
    await flush();
    act(() => optionBtn("p:demo/board", "sidebar")!.click());
    const op2 = harness.writes.shift()!;
    act(() => root.unmount());
    await act(async () => setOwnerAndScope("owner-b"));
    op2.resolve("saved");
    await flush();
    expect(harness.shownCalls).toHaveLength(1);
    expect(harness.toasts).toHaveLength(0);
  });

  it("satisfies single-flight, unmount reconciliation, and scope isolation invariants across bounded interleavings (16 seeds)", async () => {
    const hits = {
      dupWriteBlocked: 0,
      liveCommit: 0,
      sameScopeUnmountCommit: 0,
      crossScopeDropped: 0,
      unmountErrorSilent: 0,
      ownerSwitch: 0,
      undoBlockedCrossScope: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 5413);
      harness.currentOwner = "owner-a";
      harness.currentFeedScope = "hub-a|owner-a";
      harness.writes.length = 0;
      harness.shownCalls.length = 0;
      harness.resetPrefsCalls = 0;
      harness.undoResetCalls = 0;
      harness.toasts.length = 0;
      harness.enabledBuiltIns = new Set(["inbox"]);
      harness.hiddenNavPages = new Set();

      let mounted = true;
      let nextInstanceId = 1;
      harness.tagInstanceId = 1;
      harness.tagScopeEpoch = 0;
      harness.tagIsUndo = false;
      const instScopeEpoch = new Map<number, number>([[1, 0]]);
      const pendingUndos: { scope: string; owner: string; run: () => void; used: boolean }[] = [];

      const renderCur = () => {
        act(() => root.render(<SidebarPagesGroup />));
      };

      renderCur();
      await flush();

      for (let step = 0; step < 34; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (roll < 20) {
            const nextOwner = harness.currentOwner === "owner-a" ? "owner-b" : "owner-a";
            await act(async () => setOwnerAndScope(nextOwner));
            hits.ownerSwitch += 1;
            await flush();
          } else if (harness.writes.length > 0 && rng.bool(0.75)) {
            const [w] = harness.writes.splice(rng.int(harness.writes.length), 1);
            const sameScope =
              (instScopeEpoch.get(w!.instanceId) ?? -1) === w!.scopeEpochAtStart &&
              w!.scopeAtStart === harness.currentFeedScope &&
              w!.ownerAtStart === harness.currentOwner;
            const shownBefore = harness.shownCalls.length;
            const resetBefore = harness.resetPrefsCalls;
            const toastsBefore = harness.toasts.length;
            const fail = rng.bool(0.35);

            if (fail) w!.resolve("failed");
            else w!.resolve("saved");
            await flush();

            if (!w!.isUndo) {
              // Never emit post-unmount toasts for component-initiated writes.
              expect(harness.toasts.length).toBe(toastsBefore);
            }
            if (fail) {
              expect(harness.shownCalls.length).toBe(shownBefore);
              expect(harness.resetPrefsCalls).toBe(resetBefore);
              hits.unmountErrorSilent += 1;
            } else if (sameScope && !w!.isUndo) {
              if (w!.kind === "put") expect(harness.resetPrefsCalls).toBe(resetBefore + 1);
              else expect(harness.shownCalls.length).toBe(shownBefore + 1);
              hits.sameScopeUnmountCommit += 1;
            } else if (!w!.isUndo) {
              expect(harness.shownCalls.length).toBe(shownBefore);
              expect(harness.resetPrefsCalls).toBe(resetBefore);
              hits.crossScopeDropped += 1;
            }
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            nextInstanceId += 1;
            harness.tagInstanceId = nextInstanceId;
            harness.tagScopeEpoch = 0;
            instScopeEpoch.set(nextInstanceId, 0);
            renderCur();
            await flush();
          }
          continue;
        }

        if (roll < 18) {
          const nextOwner = harness.currentOwner === "owner-a" ? "owner-b" : "owner-a";
          harness.tagScopeEpoch += 1;
          instScopeEpoch.set(harness.tagInstanceId, harness.tagScopeEpoch);
          await act(async () => setOwnerAndScope(nextOwner));
          hits.ownerSwitch += 1;
          await flush();
        } else if (roll < 30) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
        } else if (roll < 40 && pendingUndos.length > 0) {
          const idx = rng.int(pendingUndos.length);
          const u = pendingUndos[idx]!;
          const sameScope = u.scope === harness.currentFeedScope && u.owner === harness.currentOwner;
          const undoBefore = harness.undoResetCalls;
          const writesBefore = harness.writes.length;
          harness.tagIsUndo = true;
          act(() => u.run());
          harness.tagIsUndo = false;
          await flush();
          if (!sameScope || u.used) {
            expect(harness.undoResetCalls).toBe(undoBefore);
            expect(harness.writes.length).toBe(writesBefore);
            if (!sameScope) hits.undoBlockedCrossScope += 1;
          } else if (harness.undoResetCalls > undoBefore) {
            u.used = true;
          }
        } else if (roll < 68) {
          const btn = rng.bool(0.5) ? optionBtn("p:demo/board", "sidebar") : resetBtn();
          if (btn && !btn.disabled) {
            const before = harness.writes.length;
            act(() => {
              btn.click();
              btn.click();
            });
            expect(harness.writes.length - before).toBeLessThanOrEqual(1);
            if (harness.writes.length - before === 1) hits.dupWriteBlocked += 1;
            await flush();
          }
        } else if (harness.writes.length > 0) {
          const [w] = harness.writes.splice(rng.int(harness.writes.length), 1);
          const sameScope =
            (instScopeEpoch.get(w!.instanceId) ?? -1) === w!.scopeEpochAtStart &&
            w!.scopeAtStart === harness.currentFeedScope &&
            w!.ownerAtStart === harness.currentOwner;
          const shownBefore = harness.shownCalls.length;
          const resetBefore = harness.resetPrefsCalls;
          const toastsBefore = harness.toasts.length;
          const fail = rng.bool(0.25);

          if (fail) w!.resolve("failed");
          else w!.resolve("saved");
          await flush();

          if (!sameScope && !w!.isUndo) {
            expect(harness.shownCalls.length).toBe(shownBefore);
            expect(harness.resetPrefsCalls).toBe(resetBefore);
            expect(harness.toasts.length).toBe(toastsBefore);
            hits.crossScopeDropped += 1;
          } else if (!fail && !w!.isUndo) {
            if (w!.kind === "put" && harness.toasts.length > toastsBefore) {
              const latestToast = harness.toasts[harness.toasts.length - 1]!;
              if (latestToast.action) {
                pendingUndos.push({
                  scope: w!.scopeAtStart,
                  owner: w!.ownerAtStart,
                  run: latestToast.action.run,
                  used: false,
                });
              }
            }
            hits.liveCommit += 1;
          }
        }
      }

      if (mounted) {
        act(() => root.unmount());
        host.remove();
      }
      host = document.createElement("div");
      document.body.append(host);
      root = createRoot(host);
    }

    expect(hits.dupWriteBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.liveCommit).toBeGreaterThanOrEqual(4);
    expect(hits.sameScopeUnmountCommit).toBeGreaterThanOrEqual(2);
    expect(hits.crossScopeDropped).toBeGreaterThanOrEqual(3);
    expect(hits.unmountErrorSilent).toBeGreaterThanOrEqual(1);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(4);
  });
});
