// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { createPrng } from "../../test/mbt-engine";

interface DeferredWrite {
  kind: "omit" | "enabled" | "put";
  arg: unknown;
  scopeAtStart: string;
  resolve: (value: "saved" | "failed") => void;
  reject: (reason?: unknown) => void;
}

interface ToastCall {
  text: string;
  tone?: string;
  action?: { label: string; run: () => void };
}

let currentScope = "hub-a/mgr-1";
const writes: DeferredWrite[] = [];
const toasts: ToastCall[] = [];
const localOps: { op: string; scope: string; args: unknown[] }[] = [];

const navPagesState = {
  all: [
    { k: "tasks", label: "Tasks", icon: "check" },
    { k: "ext:notes", label: "Notes", icon: "doc" },
  ],
  hiddenNavPages: new Set<string>(["ext:notes"]),
  enabledBuiltInPages: new Set<string>(["tasks"]),
  syncedVisibility: true,
  syncedVisibilityV2: true,
};

vi.mock("../../lib/feed-cache", async (orig) => ({
  ...(await orig<typeof import("../../lib/feed-cache")>()),
  feedCacheScope: () => currentScope,
}));

vi.mock("../../lib/sidebar-display", async (orig) => ({
  ...(await orig<typeof import("../../lib/sidebar-display")>()),
  isProtectedNavPage: () => false,
  resetHiddenNavPages: () => {
    localOps.push({ op: "resetHidden", scope: currentScope, args: [] });
    return [...navPagesState.hiddenNavPages];
  },
  resetLocalEnabledNavPages: () => {
    localOps.push({ op: "resetLocalEnabled", scope: currentScope, args: [] });
  },
  restoreHiddenNavPages: (hidden: string[], enabled?: string[]) => {
    localOps.push({ op: "restoreHidden", scope: currentScope, args: [hidden, enabled] });
  },
  restoreLocalEnabledNavPages: (enabled: string[]) => {
    localOps.push({ op: "restoreLocalEnabled", scope: currentScope, args: [enabled] });
  },
  setLocalEnabledNavPage: (k: string, on: boolean) => {
    localOps.push({ op: "setLocalEnabled", scope: currentScope, args: [k, on] });
  },
  toggleNavPageHidden: (k: string, show: boolean) => {
    localOps.push({ op: "toggleHidden", scope: currentScope, args: [k, show] });
  },
}));

vi.mock("../../lib/sidebar-pages", async (orig) => ({
  ...(await orig<typeof import("../../lib/sidebar-pages")>()),
  isBuiltInSidebarPage: (k: string) => !k.startsWith("ext:"),
  isSidebarPageVisible: (k: string, enabled: Set<string>, hidden: Set<string>) =>
    !hidden.has(k) && enabled.has(k),
  sidebarPageEnabled: () => true,
  setPageShown: (k: string, on: boolean) => {
    localOps.push({ op: "setPageShown", scope: currentScope, args: [k, on] });
  },
  useSidebarPrefs: () => ({ shown: [], hidden: [], assign: {} }),
}));

vi.mock("../../lib/sidebar-visibility-write", () => ({
  patchSidebarVisibility: (op: string, key: string) =>
    new Promise<"saved" | "failed">((resolve, reject) => {
      writes.push({ kind: "omit", arg: { op, key }, scopeAtStart: currentScope, resolve, reject });
    }),
  patchSidebarEnabled: (op: string, key: string) =>
    new Promise<"saved" | "failed">((resolve, reject) => {
      writes.push({ kind: "enabled", arg: { op, key }, scopeAtStart: currentScope, resolve, reject });
    }),
  putSidebarVisibility: (body: unknown) =>
    new Promise<"saved" | "failed">((resolve, reject) => {
      writes.push({ kind: "put", arg: body, scopeAtStart: currentScope, resolve, reject });
    }),
}));

vi.mock("../SidebarParts", () => ({
  useNavPages: () => navPagesState,
}));

vi.mock("../extensions/NavPageIcon", () => ({
  NavPageIcon: () => null,
}));

vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: (text: string, tone?: string, action?: { label: string; run: () => void }) => {
    toasts.push({ text, tone, action });
  },
}));

const { SidebarNavVisibilityGroup } = await import("./SidebarNavVisibility");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
};

const pageCheckbox = (k: string) => host.querySelector<HTMLButtonElement>(`[data-nav-visibility="${k}"]`);
const resetButton = () => [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === t("sidebar-display.reset"));

beforeEach(async () => {
  await initI18n("en");
  currentScope = "hub-a/mgr-1";
  writes.length = 0;
  toasts.length = 0;
  localOps.length = 0;
  navPagesState.hiddenNavPages = new Set(["ext:notes"]);
  navPagesState.enabledBuiltInPages = new Set(["tasks"]);
  navPagesState.syncedVisibility = true;
  navPagesState.syncedVisibilityV2 = true;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("SidebarNavVisibilityGroup concurrency and scope fencing", () => {
  it("blocks synchronous duplicate toggle and reset submissions", async () => {
    act(() => root.render(<SidebarNavVisibilityGroup />));
    await flush();

    const tasksBox = pageCheckbox("tasks")!;
    act(() => {
      tasksBox.click();
      tasksBox.click();
    });
    expect(writes).toHaveLength(1);
    writes.shift()!.resolve("saved");
    await flush();

    const rst = resetButton()!;
    act(() => {
      rst.click();
      rst.click();
    });
    expect(writes).toHaveLength(1);
  });

  it("drops stale scope writes silently without false save_failed toasts and fences Undo across scope switches", async () => {
    navPagesState.syncedVisibility = true;
    navPagesState.syncedVisibilityV2 = false;
    act(() => root.render(<SidebarNavVisibilityGroup />));
    await flush();

    // Start Reset under hub-a/mgr-1.
    act(() => resetButton()!.click());
    expect(writes).toHaveLength(1);
    const resetWrite = writes.shift()!;

    // Switch scope while reset write is in flight, then settle it -> must NOT mutate local storage or toast on new scope.
    currentScope = "hub-a/mgr-2";
    resetWrite.resolve("saved");
    await flush();
    expect(localOps).toHaveLength(0);
    expect(toasts).toHaveLength(0);

    // Re-render under hub-a/mgr-2, complete a Reset cleanly to get an Undo toast, then switch to hub-a/mgr-3.
    act(() => root.render(<SidebarNavVisibilityGroup />));
    await flush();
    act(() => resetButton()!.click());
    writes.shift()!.resolve("saved");
    await flush();
    expect(toasts).toHaveLength(1);
    const undoAction = toasts[0]!.action!;
    expect(undoAction).toBeTruthy();

    localOps.length = 0;
    toasts.length = 0;
    currentScope = "hub-a/mgr-3";
    act(() => undoAction.run());
    await flush();

    // Cross-scope Undo MUST NOT restore local storage, fire writes, or emit a bogus save_failed toast!
    expect(localOps).toHaveLength(0);
    expect(writes).toHaveLength(0);
    expect(toasts).toHaveLength(0);
  });

  it("executes same-scope Undo once even after local unmount while suppressing duplicate Undo clicks", async () => {
    act(() => root.render(<SidebarNavVisibilityGroup />));
    await flush();

    act(() => resetButton()!.click());
    writes.shift()!.resolve("saved");
    await flush();
    const undoAction = toasts[0]!.action!;

    // Local unmount within the SAME scope (e.g., user navigated to another Settings section).
    act(() => root.unmount());

    // Double-clicking the Undo toast runs at most one restore write in the same scope.
    act(() => {
      undoAction.run();
      undoAction.run();
    });
    expect(writes).toHaveLength(1);
    expect(writes[0]!.kind).toBe("put");
  });

  it("holds lock and scope invariants across seeded random interleavings (MBT)", async () => {
    const hits = {
      toggleDupBlocked: 0,
      resetDupBlocked: 0,
      crossScopeUndoBlocked: 0,
      sameScopeUnmountUndoRan: 0,
      staleWriteSilenced: 0,
      scopeSwitch: 0,
    };

    const scopes = ["hub-a/mgr-1", "hub-a/mgr-2", "hub-b/mgr-1"];

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 5381);
      writes.length = 0;
      toasts.length = 0;
      localOps.length = 0;
      currentScope = scopes[0]!;
      let mounted = true;
      const undoQueue: { scope: string; run: () => void; used: boolean }[] = [];

      const renderComp = () => {
        act(() => root.render(<SidebarNavVisibilityGroup />));
      };

      navPagesState.syncedVisibility = true;
      navPagesState.syncedVisibilityV2 = seed % 2 === 1;
      renderComp();
      await flush();

      for (let step = 0; step < 32; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          const sameUndo = undoQueue.find((u) => !u.used && u.scope === currentScope);
          if (sameUndo && rng.bool(0.55)) {
            sameUndo.used = true;
            const before = writes.length;
            act(() => {
              sameUndo.run();
              sameUndo.run();
            });
            expect(writes.length - before).toBeLessThanOrEqual(1);
            if (writes.length - before === 1) hits.sameScopeUnmountUndoRan += 1;
            await flush();
          } else if (writes.length > 0 && rng.bool(0.6)) {
            const [w] = writes.splice(rng.int(writes.length), 1);
            const toastsBefore = toasts.length;
            if (rng.bool(0.4)) w!.reject(new Error("unmounted-err"));
            else w!.resolve("saved");
            await flush();
            if (w!.scopeAtStart !== currentScope) {
              expect(toasts.length).toBe(toastsBefore);
              hits.staleWriteSilenced += 1;
            }
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            renderComp();
            await flush();
          }
          continue;
        }

        if (roll < 16) {
          currentScope = rng.pick(scopes.filter((s) => s !== currentScope));
          hits.scopeSwitch += 1;
          renderComp();
          await flush();
        } else if (roll < 24) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
        } else if (roll < 46) {
          const box = rng.bool(0.5) ? pageCheckbox("tasks") : pageCheckbox("ext:notes");
          if (box && !box.disabled) {
            const before = writes.length;
            act(() => {
              box.click();
              box.click();
            });
            expect(writes.length - before).toBeLessThanOrEqual(1);
            if (writes.length - before === 1) hits.toggleDupBlocked += 1;
            await flush();
          }
        } else if (roll < 66) {
          const rst = resetButton();
          if (rst && !rst.disabled) {
            const before = writes.length;
            act(() => {
              rst.click();
              rst.click();
            });
            expect(writes.length - before).toBeLessThanOrEqual(1);
            if (writes.length - before === 1) hits.resetDupBlocked += 1;
            await flush();
          }
        } else if (roll < 78 && undoQueue.some((u) => !u.used && u.scope !== currentScope)) {
          const staleUndo = undoQueue.find((u) => !u.used && u.scope !== currentScope)!;
          staleUndo.used = true;
          const writesBefore = writes.length;
          const localBefore = localOps.length;
          const toastsBefore = toasts.length;
          act(() => staleUndo.run());
          await flush();
          expect(writes.length).toBe(writesBefore);
          expect(localOps.length).toBe(localBefore);
          expect(toasts.length).toBe(toastsBefore);
          hits.crossScopeUndoBlocked += 1;
        } else if (writes.length > 0) {
          const staleIdx = writes.findIndex((w) => w.scopeAtStart !== currentScope);
          const idx = staleIdx >= 0 && rng.bool(0.6) ? staleIdx : rng.int(writes.length);
          const [w] = writes.splice(idx, 1);
          const isStale = w!.scopeAtStart !== currentScope;
          const toastsBefore = toasts.length;
          const localBefore = localOps.length;
          const fail = rng.bool(0.3);
          if (fail) w!.reject(new Error("net-err"));
          else w!.resolve("saved");
          await flush();

          if (isStale) {
            expect(toasts.length).toBe(toastsBefore);
            expect(localOps.length).toBe(localBefore);
            hits.staleWriteSilenced += 1;
          } else {
            for (const item of toasts.slice(toastsBefore)) {
              if (item.action) undoQueue.push({ scope: currentScope, run: item.action.run, used: false });
            }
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

    expect(hits.toggleDupBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.resetDupBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.crossScopeUndoBlocked).toBeGreaterThanOrEqual(3);
    expect(hits.sameScopeUnmountUndoRan).toBeGreaterThanOrEqual(2);
    expect(hits.staleWriteSilenced).toBeGreaterThanOrEqual(3);
    expect(hits.scopeSwitch).toBeGreaterThanOrEqual(4);
  });
});
