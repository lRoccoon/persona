// Settings › Appearance › "Show in sidebar & More": which pages the sidebar and its More list show at all (#27527, #44362).
// All sidebar pages (built-in including the sidebar Settings row, and extension pages) start unchecked (hidden by default)
// until explicitly opted in; Settings remains reachable via the assistant switcher menu, ⌘,/⌘K, and the mobile tab bar.
// Reset to defaults restores all sidebar pages hidden, with Undo.
// A hidden page stays reachable from search and its link. Where shown pages sit (list or More, order, groups) is
// "Sidebar pages", just above.
import { useLayoutEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { feedCacheScope } from "../../lib/feed-cache";
import {
  isProtectedNavPage,
  resetHiddenNavPages,
  resetLocalEnabledNavPages,
  restoreHiddenNavPages,
  restoreLocalEnabledNavPages,
  setLocalEnabledNavPage,
  toggleNavPageHidden,
} from "../../lib/sidebar-display";
import { isBuiltInSidebarPage, isSidebarPageVisible, setPageShown, sidebarPageEnabled, useSidebarPrefs } from "../../lib/sidebar-pages";
import { patchSidebarEnabled, patchSidebarVisibility, putSidebarVisibility } from "../../lib/sidebar-visibility-write";
import { Button, cx, toast } from "../../ui/atoms";
import { CheckMark } from "../../ui/CheckMark";
import { useNavPages, type NavPage } from "../SidebarParts";
import { NavPageIcon } from "../extensions/NavPageIcon";
import { Group } from "./SettingsParts";

function PageCheck({ page, shown, pending, onToggle }: { page: NavPage; shown: boolean; pending: boolean; onToggle: () => void }) {
  const required = isProtectedNavPage(page.k);
  return (
    <button
      type="button"
      role="checkbox"
      aria-checked={shown}
      disabled={required || pending}
      data-nav-visibility={page.k}
      onClick={onToggle}
      className={cx(
        "flex min-h-11 w-full items-center gap-3 px-3 py-2 text-left transition-colors",
        required ? "cursor-default" : "hover:bg-hover",
      )}
    >
      <CheckMark on={shown} className={required ? "opacity-60" : undefined} />
      <span aria-hidden className="flex size-7 shrink-0 items-center justify-center rounded-control bg-inset text-ink-2 shadow-hairline">
        <NavPageIcon icon={page.icon} navIconUrl={page.navIconUrl} manager={page.manager} size={14} templateSize={15} />
      </span>
      <span className="min-w-0 flex-1 break-words text-meta text-ink">{page.label}</span>
      {required && <span className="shrink-0 text-submeta text-ink-3">{t("sidebar-display.required")}</span>}
    </button>
  );
}

export function SidebarNavVisibilityGroup() {
  const {
    all,
    hiddenNavPages: rawHidden,
    enabledBuiltInPages: enabledBuiltIns,
    rawHiddenNavPages,
    rawEnabledPages,
    syncedVisibility,
    syncedVisibilityV2,
  } = useNavPages();
  const storedHidden = rawHiddenNavPages ?? rawHidden;
  const storedEnabled = rawEnabledPages ?? enabledBuiltIns;
  const scope = feedCacheScope();
  const [renderedScope, setRenderedScope] = useState(scope);
  const [pending, setPending] = useState(false);
  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const activeScopeRef = useRef(scope);
  const busyRef = useRef(false);

  if (renderedScope !== scope) {
    setRenderedScope(scope);
    setPending(false);
  }

  useLayoutEffect(() => {
    if (activeScopeRef.current !== scope) {
      activeScopeRef.current = scope;
      scopeEpochRef.current += 1;
      busyRef.current = false;
    }
  }, [scope]);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      busyRef.current = false;
    };
  }, []);

  const prefs = useSidebarPrefs();
  const builtIn = all.filter((p) => isBuiltInSidebarPage(p.k));
  const extensions = all.filter((p) => !isBuiltInSidebarPage(p.k));
  const extensionOmitted = [...rawHidden].filter((k) => !isBuiltInSidebarPage(k));
  const builtInOmitted = [...rawHidden].filter((k) => isBuiltInSidebarPage(k));
  const hidden = new Set([...enabledBuiltIns, ...extensionOmitted, ...builtInOmitted]);

  const saveOmitKeys = async (keys: string[], hide: boolean, targetScope: string | null, shouldToast: () => boolean) => {
    try {
      for (const key of keys) {
        if (feedCacheScope() !== targetScope) return false;
        const result = await patchSidebarVisibility(hide ? "omit_page" : "restore_page", key);
        if (feedCacheScope() !== targetScope) return false;
        if (result !== "saved") {
          if (shouldToast()) toast(t("sidebar-display.save_failed"), "error");
          return false;
        }
      }
      return true;
    } catch {
      if (feedCacheScope() === targetScope && shouldToast()) toast(t("sidebar-display.save_failed"), "error");
      return false;
    }
  };

  const saveEnabledKeys = async (keys: string[], enable: boolean, targetScope: string | null, shouldToast: () => boolean) => {
    try {
      for (const key of keys) {
        if (feedCacheScope() !== targetScope) return false;
        const result = await patchSidebarEnabled(enable ? "enable_page" : "disable_page", key);
        if (feedCacheScope() !== targetScope) return false;
        if (result !== "saved") {
          if (shouldToast()) toast(t("sidebar-display.save_failed"), "error");
          return false;
        }
      }
      return true;
    } catch {
      if (feedCacheScope() === targetScope && shouldToast()) toast(t("sidebar-display.save_failed"), "error");
      return false;
    }
  };

  const renderPage = (page: NavPage) => {
    const eligible = sidebarPageEnabled(page, prefs);
    const shown = eligible && isSidebarPageVisible(page.k, enabledBuiltIns, rawHidden);
    const toggle = async () => {
      if (!mountedRef.current || busyRef.current) return;
      const targetScope = feedCacheScope();
      const epoch = scopeEpochRef.current;
      const isLive = () => mountedRef.current && scopeEpochRef.current === epoch && feedCacheScope() === targetScope;
      const nextShown = !shown;
      const needsEnable = nextShown && !enabledBuiltIns.has(page.k);
      const needsDisable = !nextShown;
      const needsUnomit = nextShown && rawHidden.has(page.k);
      const needsMirrorOmit = needsDisable && syncedVisibility && !isBuiltInSidebarPage(page.k) && !storedHidden.has(page.k);
      const needsV1Omit = needsDisable && !syncedVisibilityV2 && syncedVisibility && !isBuiltInSidebarPage(page.k);
      const needsAsync = ((needsEnable || needsDisable) && syncedVisibilityV2) || ((needsUnomit || needsV1Omit || needsMirrorOmit) && syncedVisibility);
      if (needsAsync) {
        busyRef.current = true;
        setPending(true);
      }
      try {
        if (syncedVisibilityV2) {
          if (needsEnable || needsDisable) {
            if (!await saveEnabledKeys([page.k], nextShown, targetScope, isLive) || feedCacheScope() !== targetScope) return;
          }
          if (needsUnomit && syncedVisibility) {
            if (!await saveOmitKeys([page.k], false, targetScope, isLive) || feedCacheScope() !== targetScope) return;
          }
          if (needsMirrorOmit) {
            if (!await saveOmitKeys([page.k], true, targetScope, isLive) || feedCacheScope() !== targetScope) return;
          }
        } else {
          if (needsUnomit) {
            if (syncedVisibility) {
              if (!await saveOmitKeys([page.k], false, targetScope, isLive) || feedCacheScope() !== targetScope) return;
            } else {
              toggleNavPageHidden(page.k, true);
            }
          } else if (needsV1Omit) {
            if (!await saveOmitKeys([page.k], true, targetScope, isLive) || feedCacheScope() !== targetScope) return;
          }
          setLocalEnabledNavPage(page.k, nextShown);
        }
        // When explicitly enabling a page that has no placement choice yet, show it directly in the sidebar list.
        if (
          feedCacheScope() === targetScope &&
          nextShown &&
          (!eligible || (!prefs.shown.includes(page.k) && !prefs.hidden.includes(page.k) && prefs.assign?.[page.k] === undefined))
        ) {
          setPageShown(page.k, true);
        }
      } finally {
        if (needsAsync && mountedRef.current && scopeEpochRef.current === epoch && feedCacheScope() === targetScope) {
          busyRef.current = false;
          setPending(false);
        }
      }
    };
    return <PageCheck key={page.k} page={page} shown={shown} pending={pending} onToggle={toggle} />;
  };

  const reset = async () => {
    if (!mountedRef.current || busyRef.current) return;
    const targetScope = feedCacheScope();
    const epoch = scopeEpochRef.current;
    const isLive = () => mountedRef.current && scopeEpochRef.current === epoch && feedCacheScope() === targetScope;
    const beforeEnabled = [...storedEnabled];
    const before = syncedVisibility ? [...storedHidden] : resetHiddenNavPages();

    const writeReset = async (keys: string[], restore: boolean, shouldToast: () => boolean) => {
      if (feedCacheScope() !== targetScope) return false;
      if (syncedVisibilityV2 && beforeEnabled.length > 0) {
        try {
          const result = await putSidebarVisibility({
            sidebar_enabled: restore ? beforeEnabled : [],
            ...(keys.length > 0 ? { sidebar_omitted: restore ? keys : [] } : {}),
          });
          if (feedCacheScope() !== targetScope) return false;
          if (result !== "saved") {
            if (shouldToast()) toast(t("sidebar-display.save_failed"), "error");
            return false;
          }
          return true;
        } catch {
          if (feedCacheScope() === targetScope && shouldToast()) toast(t("sidebar-display.save_failed"), "error");
          return false;
        }
      }
      const ok = await saveOmitKeys(keys, restore, targetScope, shouldToast);
      if (ok && restore && !syncedVisibilityV2 && feedCacheScope() === targetScope) {
        restoreLocalEnabledNavPages(beforeEnabled);
      }
      return ok;
    };

    if (syncedVisibility) {
      busyRef.current = true;
      setPending(true);
    }
    try {
      if (syncedVisibility && !await writeReset(before, false, isLive)) return;
      if (feedCacheScope() !== targetScope) return;
      if (!syncedVisibilityV2) resetLocalEnabledNavPages();
      if (!isLive()) return;
      let undoConsumed = false;
      toast(t("sidebar-display.nav_reset_done"), "info", {
        label: t("sidebar-display.undo"),
        run: () => {
          if (undoConsumed || feedCacheScope() !== targetScope) return;
          const liveNow = isLive();
          if (liveNow && busyRef.current) return;
          undoConsumed = true;
          if (!syncedVisibility) {
            restoreHiddenNavPages(before, beforeEnabled);
            return;
          }
          if (liveNow) {
            busyRef.current = true;
            setPending(true);
          }
          void (async () => {
            try {
              await writeReset(before, true, () => feedCacheScope() === targetScope);
            } finally {
              if (mountedRef.current && scopeEpochRef.current === epoch && feedCacheScope() === targetScope) {
                busyRef.current = false;
                setPending(false);
              }
            }
          })();
        },
      });
    } finally {
      if (syncedVisibility && mountedRef.current && scopeEpochRef.current === epoch && feedCacheScope() === targetScope) {
        busyRef.current = false;
        setPending(false);
      }
    }
  };

  return (
    <Group
      anchor="sidebar-visibility"
      title={t("sidebar-display.nav_header")}
      right={hidden.size > 0 ? <Button tone="quiet" disabled={pending} onClick={reset} className="-mb-1 h-6 px-2 text-submeta">{t("sidebar-display.reset")}</Button> : undefined}
    >
      {builtIn.map(renderPage)}
      {extensions.length > 0 && (
        <div className="flex min-h-11 items-center bg-inset px-3 py-1.5">
          <h3 className="min-w-0 flex-1 break-words text-meta font-medium text-ink-2">{t("sidebar-display.extensions_group")}</h3>
        </div>
      )}
      {extensions.map(renderPage)}
    </Group>
  );
}
