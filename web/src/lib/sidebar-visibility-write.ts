// Hub writes for sidebar page visibility (sidebar_omitted / sidebar_enabled): loaded only with Settings / Workbench,
// off the first screen (matching lib/start-page-choice.ts and lib/sidebar-page-more.ts).
import { api } from "./api";
import { feedCacheScope } from "./feed-cache";
import { getHiddenNavPages, hasSidebarVisibility, hasSidebarVisibilityV2, isProtectedNavPage, setLocalEnabledNavPage, setNavPageHidden } from "./sidebar-display";
import { adoptSidebarEnabled, adoptSidebarOmitted, pageKey, readSidebarEnabled, readSidebarOmitted } from "./sidebar-pages";
import { HEALTH_EXTENSION_START_KEY, LEGACY_HEALTH_START_KEY, sidebarVisibilitySync } from "./start-page";
import { getState } from "./store";

export async function patchSidebarVisibility(op: "omit_page" | "restore_page", key: string): Promise<"unsupported" | "saved"> {
  const scope = feedCacheScope();
  if (!sidebarVisibilitySync.ready(scope) || !hasSidebarVisibility(getState().features)) return "unsupported";
  const page = pageKey(key);
  if (!page || isProtectedNavPage(page)) throw new RangeError("Invalid sidebar page");
  const version = sidebarVisibilitySync.nextOmission();
  const hello = sidebarVisibilitySync.hello();
  const result = await api<{ sidebar_omitted?: unknown }>("/navigation", { method: "PATCH", json: { op, page } });
  if (!Array.isArray(result.sidebar_omitted)) throw new Error("Missing sidebar_omitted");
  let latestOmitted = result.sidebar_omitted;
  // Restoring standalone Health also clears a legacy "health" omission so the read-time fallback never re-hides it.
  if (op === "restore_page" && page === HEALTH_EXTENSION_START_KEY && readSidebarOmitted(latestOmitted).has(LEGACY_HEALTH_START_KEY)) {
    const cleaned = await api<{ sidebar_omitted?: unknown }>("/navigation", { method: "PATCH", json: { op: "restore_page", page: LEGACY_HEALTH_START_KEY } });
    if (Array.isArray(cleaned.sidebar_omitted)) latestOmitted = cleaned.sidebar_omitted;
  }
  if (hello === sidebarVisibilitySync.hello() && scope === feedCacheScope()) {
    for (const k of getHiddenNavPages()) {
      const ck = pageKey(k);
      if (ck === page || (op === "restore_page" && page === HEALTH_EXTENSION_START_KEY && ck === LEGACY_HEALTH_START_KEY)) {
        setNavPageHidden(k, false);
      }
    }
    if (version === sidebarVisibilitySync.omission()) adoptSidebarOmitted(latestOmitted);
  }
  return "saved";
}

export async function patchSidebarEnabled(op: "enable_page" | "disable_page", key: string): Promise<"unsupported" | "saved"> {
  const scope = feedCacheScope();
  if (!sidebarVisibilitySync.ready(scope) || !hasSidebarVisibilityV2(getState().features)) return "unsupported";
  const page = pageKey(key);
  if (!page) throw new RangeError("Invalid sidebar page");
  const version = sidebarVisibilitySync.nextEnabled();
  const hello = sidebarVisibilitySync.hello();
  const result = await api<{ sidebar_enabled?: unknown }>("/navigation", { method: "PATCH", json: { op, page } });
  if (!Array.isArray(result.sidebar_enabled)) throw new Error("Missing sidebar_enabled");
  let latestEnabled = result.sidebar_enabled;
  // Disabling standalone Health also clears a legacy "health" opt-in so the read-time fallback never re-enables it.
  if (op === "disable_page" && page === HEALTH_EXTENSION_START_KEY && readSidebarEnabled(latestEnabled).has(LEGACY_HEALTH_START_KEY)) {
    const cleaned = await api<{ sidebar_enabled?: unknown }>("/navigation", { method: "PATCH", json: { op: "disable_page", page: LEGACY_HEALTH_START_KEY } });
    if (Array.isArray(cleaned.sidebar_enabled)) latestEnabled = cleaned.sidebar_enabled;
  }
  if (hello === sidebarVisibilitySync.hello() && scope === feedCacheScope()) {
    setLocalEnabledNavPage(page, false);
    if (version === sidebarVisibilitySync.enabled()) adoptSidebarEnabled(latestEnabled);
  }
  return "saved";
}

export async function putSidebarVisibility(change: { sidebar_omitted?: readonly string[]; sidebar_enabled?: readonly string[] }): Promise<"unsupported" | "saved"> {
  const scope = feedCacheScope();
  const features = getState().features;
  if (!sidebarVisibilitySync.ready(scope)) return "unsupported";
  if (change.sidebar_omitted !== undefined && !hasSidebarVisibility(features)) return "unsupported";
  if (change.sidebar_enabled !== undefined && !hasSidebarVisibilityV2(features)) return "unsupported";
  const body: Record<string, string[]> = {};
  if (change.sidebar_omitted !== undefined) body.sidebar_omitted = [...new Set(change.sidebar_omitted.map(pageKey).filter(Boolean))];
  if (change.sidebar_enabled !== undefined) body.sidebar_enabled = [...new Set(change.sidebar_enabled.map(pageKey).filter(Boolean))];
  const oVer = change.sidebar_omitted !== undefined ? sidebarVisibilitySync.nextOmission() : sidebarVisibilitySync.omission();
  const eVer = change.sidebar_enabled !== undefined ? sidebarVisibilitySync.nextEnabled() : sidebarVisibilitySync.enabled();
  const hello = sidebarVisibilitySync.hello();
  const result = await api<{ sidebar_omitted?: unknown; sidebar_enabled?: unknown }>("/navigation", { method: "PUT", json: body });
  if (hello === sidebarVisibilitySync.hello() && scope === feedCacheScope()) {
    if (change.sidebar_omitted !== undefined && Array.isArray(result.sidebar_omitted) && oVer === sidebarVisibilitySync.omission()) {
      adoptSidebarOmitted(result.sidebar_omitted);
    }
    if (change.sidebar_enabled !== undefined && Array.isArray(result.sidebar_enabled) && eVer === sidebarVisibilitySync.enabled()) {
      adoptSidebarEnabled(result.sidebar_enabled);
    }
  }
  return "saved";
}
