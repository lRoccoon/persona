// Where the Terminal page (`/shell`, docs/web/web.md "Terminal") is offered: the sidebar's Terminal row beside History,
// Agents + (the phone has it in the Agents page's header, views/agents/AgentsAdd.tsx), ⌘K and its shortcut. Only a hub
// that opens home-space shells (hello feature `pane_home_space`) gets the entries; Settings › Agents › "Add a Terminal
// shortcut to the sidebar" controls the row (off by default on fresh browsers so new accounts stay chat-first; kept by
// this browser, like lib/sidebar-terminals.ts).
import { useSyncExternalStore } from "react";
import { useStore } from "./store";

/** The hub's hello feature: it opens and reuses home-space shells (`POST /machines/{mid}/panes {home}`). */
export const HOME_FEATURE = "pane_home_space";

const KEY = "sidebar.shell";
const listeners = new Set<() => void>();

export function getShellEntry(): boolean {
  try {
    return localStorage.getItem(KEY) === "1";
  } catch {
    return false;
  }
}

export function setShellEntry(on: boolean): void {
  try {
    if (on) localStorage.setItem(KEY, "1");
    else localStorage.removeItem(KEY);
  } catch {
    // storage unavailable: nothing is kept, the default (off) stays
  }
  listeners.forEach((l) => l());
}

const subscribe = (l: () => void) => {
  listeners.add(l);
  if (typeof window !== "undefined") window.addEventListener("storage", l);
  return () => {
    listeners.delete(l);
    if (typeof window !== "undefined") window.removeEventListener("storage", l);
  };
};

/** The switch alone (Settings shows it). */
export function useShellEntrySetting(): boolean {
  return useSyncExternalStore(subscribe, getShellEntry, () => false);
}

/** The hub opens home-space shells: the page works, ⌘K and the shortcut offer it. */
export function useHomeShells(): boolean {
  return useStore((s) => s.features.includes(HOME_FEATURE));
}

/** The sidebar row: the hub opens home-space shells and the switch is on. */
export function useShellEntry(): boolean {
  const setting = useShellEntrySetting();
  return useHomeShells() && setting;
}
