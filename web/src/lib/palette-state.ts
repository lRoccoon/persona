// The shell and shortcuts open the palette before its commands and search code load.
// Keep this store shared with the lazy overlay so the first keystroke reaches it.
import { useSyncExternalStore } from "react";

export type PaletteMode = "jump" | "command";

export interface PaletteState {
  open: boolean;
  query: string;
}

/** `>` first (spaces before it allowed) is command mode; the rest is what is searched for. */
export function parseQuery(query: string): { mode: PaletteMode; text: string } {
  const q = query.trimStart();
  return q.startsWith(">") ? { mode: "command", text: q.slice(1).trim() } : { mode: "jump", text: query.trim() };
}

let state: PaletteState = { open: false, query: "" };
const subscribers = new Set<() => void>();

function set(next: PaletteState) {
  if (next.open === state.open && next.query === state.query) return;
  state = next;
  subscribers.forEach((f) => f());
}

export const getPalette = () => state;
export const openPalette = (mode: PaletteMode = "jump") => set({ open: true, query: mode === "command" ? ">" : "" });
export const closePalette = () => set({ open: false, query: "" });
/** Opens on `query` to change it: the Agents list's query chip (#6589). */
export const openPaletteWith = (query: string) => set({ open: true, query });
export const setPaletteQuery = (query: string) => set({ open: state.open, query });

/** The key of a mode: opens that mode; pressed again in it, closes (⌘K ⌘K, ⌘⇧P ⌘⇧P); the other mode's key switches. */
export function togglePalette(mode: PaletteMode) {
  if (state.open && parseQuery(state.query).mode === mode) closePalette();
  else openPalette(mode);
}

export function usePalette(): PaletteState {
  return useSyncExternalStore(
    (f) => {
      subscribers.add(f);
      return () => void subscribers.delete(f);
    },
    getPalette,
    getPalette,
  );
}
