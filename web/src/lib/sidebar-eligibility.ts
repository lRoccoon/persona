import type { SidebarPrefs } from "./sidebar-pages";

export const isExtensionPage = (k: string) => k.startsWith("p:");

/** Built-in (non-extension) sidebar pages (kept for grouping in Settings; all sidebar pages default to hidden under v2). */
export const isBuiltInSidebarPage = (k: string) => !isExtensionPage(k);

// Freeze existing Core destinations independently of NAV_PAGES. A new catalog entry, top flag or
// order written by a reorder is not consent. Module and extension owners supply their own candidates.
const existingPages = new Set(["settings", "home", "inbox", "messages", "starred", "workspace-board", "todos", "review-center", "tasks", "routines", "kb", "machines", "published"]);

export function sidebarPageEnabled({ k, modulePage }: { k: string; modulePage?: boolean }, prefs?: SidebarPrefs): boolean {
  // The hub also uses the extension slot for its reserved owners. Only existing Dashboards qualify there.
  if (isExtensionPage(k) && (!k.startsWith("p:-") || /^p:-pages\/(index|pg_[0-9a-f]{16})$/.test(k))) return true;
  if (existingPages.has(k) || modulePage) return true;
  return !!prefs && (prefs.shown.includes(k) || prefs.hidden.includes(k) || Object.hasOwn(prefs.assign ?? {}, k));
}

/** Whether a catalog page is visible in the sidebar / More list given `sidebar_enabled` (explicitly opted-in pages)
 *  and `sidebar_omitted` (v1/explicitly omitted pages). All sidebar pages (built-in and extension) stay hidden by
 *  default on both fresh and upgraded accounts unless explicitly listed in `enabled` (and not omitted). */
export function isSidebarPageVisible(
  k: string,
  enabled?: ReadonlySet<string>,
  omitted?: ReadonlySet<string>,
): boolean {
  if (omitted?.has(k)) return false;
  return Boolean(enabled?.has(k));
}
