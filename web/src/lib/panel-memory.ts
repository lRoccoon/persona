// What the side panel was left at comes back (#5150, #25359; docs/web/web.md "Side panels"). Moving to another page closes
// a session's Files / Git / file / Background tasks panel (App); coming back to that session (the sidebar, the browser's
// Back, a reload, the browser opened again) opens it again where it was: the same kind, the Files panel's folder and the
// file open in it (the Background tasks panel at its list). What is kept is the panel open while the page shows the
// session, written as it changes, so one the user closed (×, Esc, ⌘B, its button) is not brought back. A Persona chat
// keeps its panel the same way, and it is any panel but a link (a task's or an agent's chat, a file): opened from that
// chat, it goes and comes back with it (#6199).
//
// The same store keeps the rest of a panel's view that belongs to this browser, never the hub: per session the Files
// tree's open folders and the dev server preview's server and size; per file Preview or Source and where it was
// scrolled. It lives in localStorage, bounded: the last KEPT sessions and KEPT_FILES files, none older than KEPT_DAYS.
import { useEffect, useRef } from "react";
import { agentOpenMode } from "./agent-open";
import { BASE } from "./base";
import { clearPanelHistory, closePanel, directoryPanelKey, getPanel, openPanel, subscribePanel, type Panel } from "./panel";

/** The panels that belong to the session the page shows (the ones App closes when the page moves on). */
export type SessionPanel = Extract<Panel, { kind: "files" | "git" | "review" | "changes" | "file" | "preview" | "background" }>;

/** Where a Files panel is: the folder it shows and the file open in it (FilesPanel tells, `notePlace`). */
export interface Place {
  path?: string;
  file?: string;
}

/** The dev server preview a session showed last (views/session/PreviewPanel.tsx). */
export interface KeptPreview {
  port: number;
  path: string;
  /** Drawn at the phone's size. */
  phone?: boolean;
}

/** Where a view of a file was scrolled: code by its first line on screen, rendered Markdown by the block at the top and
 *  how far into it. */
export interface Spot {
  line?: number;
  block?: number;
  offset?: number;
}

/** What is kept of a session (or a Persona chat). */
export interface KeptSession {
  /** When it last changed: the oldest go first. */
  at: number;
  panel?: Panel;
  /** The Files tree's open folders (views/session/files/FilesTree.tsx). */
  open?: string[];
  preview?: KeptPreview;
}

/** What is kept of a file's view (views/session/files/FileView.tsx). */
export interface KeptFile {
  at: number;
  /** Source rather than the rendered view (Markdown, HTML, JSON, a notebook, a sheet, an SVG). */
  source?: boolean;
  /** Where each view was scrolled. */
  spots?: { rendered?: Spot; source?: Spot };
}

interface Store {
  s: Record<string, KeptSession>;
  f: Record<string, KeptFile>;
}

/** How many sessions are kept, how many files, and for how long. */
export const KEPT = 50;
export const KEPT_FILES = 200;
export const KEPT_DAYS = 30;
const DAY = 86_400_000;

/** One per hub sub-path of this origin. */
export const STORE = BASE ? `persona.panels.${BASE}` : "persona.panels";
/** Where #5150 kept the panels, per tab (moved into STORE once). */
const OLD_STORE = "persona.panel.back";

/** The session a pane is, as the memory keys it. */
export function sessionKey(pane: { mid: string; sid: string }): string {
  return `${pane.mid}/${pane.sid}`;
}

/** A Persona chat, as the memory keys it (its sid; "" for /persona with none). */
export function chatKey(sid: string): string {
  return `persona:${sid}`;
}

const fileKey = (mid: string, path: string) => `${mid}\u0000${path}`;

/** The newest `max` entries, none older than KEPT_DAYS. */
export function bounded<T extends { at: number }>(m: Record<string, T>, max: number, now: number): Record<string, T> {
  const live = Object.entries(m).filter(([, e]) => e && typeof e === "object" && typeof e.at === "number" && now - e.at < KEPT_DAYS * DAY);
  live.sort((a, b) => b[1].at - a[1].at);
  return Object.fromEntries(live.slice(0, max));
}

const record = (v: unknown) => (v && typeof v === "object" && !Array.isArray(v) ? (v as Record<string, never>) : {});

// What was last read or written, by its text: another tab writing (or a test clearing the storage) is read again.
let text: string | null | undefined;
let store: Store = { s: {}, f: {} };

function read(): Store {
  let now: string | null;
  try {
    now = localStorage.getItem(STORE);
  } catch {
    return store; // no storage: what this page kept
  }
  if (now === text) return store;
  text = now;
  try {
    const v = record(JSON.parse(now ?? "null"));
    store = { s: record(v.s), f: record(v.f) };
  } catch {
    store = { s: {}, f: {} };
  }
  return store;
}

/** Writes the store, bounded; false when the browser refused (it is then kept for this page only). */
function write(next: Store): boolean {
  const now = Date.now();
  store = { s: bounded(next.s, KEPT, now), f: bounded(next.f, KEPT_FILES, now) };
  const out = Object.keys(store.s).length || Object.keys(store.f).length ? JSON.stringify(store) : null;
  try {
    if (out === null) localStorage.removeItem(STORE);
    else localStorage.setItem(STORE, out);
    text = out;
    return true;
  } catch {
    return false; // private mode / full
  }
}

const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);

/** Changes what is kept of session `key` (an entry left with nothing goes). */
function keepSession(key: string, change: (e: Omit<KeptSession, "at">) => Omit<KeptSession, "at">): boolean {
  const m = read();
  const { at: _, ...was } = m.s[key] ?? { at: 0 };
  const next = change(was);
  if (same(was, next)) return true;
  const s = { ...m.s };
  if (next.panel || next.open?.length || next.preview) s[key] = { ...next, at: Date.now() };
  else delete s[key];
  return write({ ...m, s });
}

/** Forgets everything kept (signing out: the folders and files are of computers this browser no longer reaches). */
export function forgetPanels() {
  write({ s: {}, f: {} });
}

// ── the session's panel ─────────────────────────────────────────────────────────────────────────────────────────────

/** Whether `p` is a panel of the session `pane` that the page closes on leaving it (App's rule). */
export function belongsTo(p: Panel | null, pane: { mid: string; sid: string } | null | undefined): p is SessionPanel {
  if (!p || !pane) return false;
  if (p.kind === "file") return true; // a file opened from this conversation (its links, its tool rows)
  return (p.kind === "files" || p.kind === "git" || p.kind === "review" || p.kind === "changes" || p.kind === "preview" || p.kind === "background") && p.mid === pane.mid && p.sid === pane.sid;
}

/** Panels no conversation owns: they stay across pages and are never kept with one. */
const OWNERLESS = new Set<Panel["kind"]>(["link", "usage", "inbox-chat", "screen", "card-details"]);

/** The panel open now that is the page's own: a session's panels for a session, anything but an ownerless one for a
 *  Persona chat (`pane` null). */
export function ownPanel(p: Panel | null, pane: { mid: string; sid: string } | null): Panel | null {
  return pane ? (belongsTo(p, pane) ? p : null) : p && !OWNERLESS.has(p.kind) ? p : null;
}

/** The panel as kept: a Files panel where it is now (no mark to flash again), the Background tasks panel at its list,
 *  not at the run it showed (#5421). */
export function keptPanel(panel: Panel, place?: Place): Panel {
  if (panel.kind === "files") {
    const { highlight: _, ...rest } = panel;
    return { ...rest, path: place ? place.path : panel.path, file: place ? place.file : panel.file, kept: true };
  }
  return panel.kind === "background" ? { kind: "background", mid: panel.mid, sid: panel.sid } : panel;
}

// The kinds a panel can be now: one kept by an older version of the page (the plan's before #5156) is not brought back.
// A task's and an Agent's are (#5424): opened in the side panel from a Persona chat, they go and come back with it; one
// kept while Agents opened as pages (lib/agent-open.ts) is not reopened then.
const KINDS = new Set<Panel["kind"]>(["files", "git", "review", "changes", "file", "link", "preview", "background", "task", "agent"]);

/** The panel session `key` comes back with, if any and none is open (a link, a task: they stay across pages, and are not
 *  replaced; the session's is kept for the next time). */
export function panelBack(key: string, open: Panel | null): Panel | null {
  const p = read().s[key]?.panel;
  if (!p || open || typeof p !== "object" || !KINDS.has(p.kind)) return null;
  if (agentOpenMode() === "page" && (p.kind === "task" || p.kind === "agent")) return null;
  return p;
}

/** Keeps `panel` as session `key`'s (null: forgets it). */
export function keepPanel(key: string, panel: Panel | null) {
  keepSession(key, (e) => ({ ...e, panel: panel ?? undefined }));
}

/** Where #5150 kept the panels in this tab: moved into the store once, without replacing what is there. */
function moveOld() {
  try {
    const old = record(JSON.parse(sessionStorage.getItem(OLD_STORE) ?? "null"));
    sessionStorage.removeItem(OLD_STORE);
    for (const [key, panel] of Object.entries(old)) if (panel && !read().s[key]?.panel) keepPanel(key, panel);
  } catch {
    // nothing kept, or no storage
  }
}

const places = new Map<string, Place>();

/** A Files panel says where it is now (its folder, the file open in it), so that is kept. */
export function notePlace(panel: { mid: string; sid: string; cwd: string }, place: Place) {
  places.set(directoryPanelKey(panel), place);
  keepHere();
}

// The session (or Persona chat) the page shows, while App's useSessionPanels runs, and whether it is moving the panel
// itself (leaving one, coming back to another): those changes are not the user's.
let here: { key: string; pane: { mid: string; sid: string } | null } | null = null;
let moving = false;

function kept(p: Panel): Panel {
  return keptPanel(p, p.kind === "files" ? places.get(directoryPanelKey(p)) : undefined);
}

/** Keeps the panel open now as the shown session's, or forgets it when none of its own is open. */
function keepHere() {
  if (moving || !here) return;
  const own = ownPanel(getPanel(), here.pane);
  keepPanel(here.key, own ? kept(own) : null);
}

/** On each page: leaving a session or a Persona chat closes its panel (with the other session panels App closed
 *  before), coming back to one opens what it kept; meanwhile what it shows is kept as it changes. `pane` is the session
 *  the page shows, if any; `chat` the Persona chat's sid (undefined: not a Persona chat). */
export function useSessionPanels(at: string, pane: { mid: string; sid: string } | null | undefined, chat?: string) {
  const was = useRef<{ at: string; key: string | null; pane: { mid: string; sid: string } | null } | null>(null);
  useEffect(() => {
    moveOld();
    const off = subscribePanel(keepHere);
    return () => {
      off();
      here = null;
    };
  }, []);
  useEffect(() => {
    const p = getPanel();
    const left = was.current;
    const key = pane ? sessionKey(pane) : chat !== undefined ? chatKey(chat) : null;
    const own = left && left.at !== at && left.key && left.key !== key ? ownPanel(p, left.pane) : null;
    was.current = { at, key, pane: pane ? { mid: pane.mid, sid: pane.sid } : null };
    moving = true;
    try {
      if (left && left.at !== at) {
        // Drop any back-stack entries from the previous route, even when routes share a panel-memory key or have none.
        clearPanelHistory();
        if (left.key && left.key !== key) keepPanel(left.key, own ? kept(own) : null);
      }
      // a session's terminal / files / Git belong to that conversation: moving to another page closes them (a link, a
      // task and an agent stay, unless a Persona chat being left owns them; a computer's screen stays too). An Inbox chat
      // is its item page's, which closes it on the way out and opens the next item's (views/inbox/chat-panel.ts); a card's
      // Details are the card's, which closes them when it goes (views/chat/CardDetails.tsx)
      if (p && p.kind !== "inbox-chat" && p.kind !== "card-details" && (own || (p.kind !== "link" && p.kind !== "usage" && p.kind !== "task" && p.kind !== "agent" && p.kind !== "screen" && !(p.kind !== "file" && pane && p.mid === pane.mid && p.sid === pane.sid)))) closePanel();
      if (key) {
        const back = panelBack(key, getPanel());
        if (back) openPanel(back, { push: false });
      }
    } finally {
      moving = false;
    }
    here = key ? { key, pane: was.current.pane } : null;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [at]);
}

// ── the Files tree's open folders ─────────────────────────────────────────────────────────────────────────────────────

/** Where the open folders were kept before #25359, a key per session with no bound. */
export const oldOpenKey = (mid: string, sid: string) => `persona.files.expanded.${mid}.${sid}`;

function strings(v: unknown): string[] {
  return Array.isArray(v) ? v.filter((x): x is string => typeof x === "string" && x !== "") : [];
}

/** The folders open in a session's Files tree (`sid` "": a computer's own files). Ones kept under the old key move into
 *  the store, and the old key goes only once the store holds them. */
export function keptOpen(mid: string, sid: string): string[] {
  const open = read().s[sessionKey({ mid, sid })]?.open;
  if (open) return strings(open);
  let old: string[];
  try {
    old = strings(JSON.parse(localStorage.getItem(oldOpenKey(mid, sid)) ?? "[]"));
  } catch {
    return [];
  }
  if (old.length && keepOpen(mid, sid, old)) {
    try {
      localStorage.removeItem(oldOpenKey(mid, sid));
    } catch {
      // kept in both: the store's is read first
    }
  }
  return old;
}

/** Keeps the folders open in a session's Files tree; false when the browser refused. */
export function keepOpen(mid: string, sid: string, dirs: string[]): boolean {
  return keepSession(sessionKey({ mid, sid }), (e) => ({ ...e, open: dirs.length ? dirs : undefined }));
}

// ── the dev server preview ────────────────────────────────────────────────────────────────────────────────────────────

/** The server a session's preview showed last, its path and size. */
export function keptPreview(mid: string, sid: string): KeptPreview | null {
  const v = read().s[sessionKey({ mid, sid })]?.preview;
  return v && typeof v.port === "number" ? { port: v.port, path: typeof v.path === "string" ? v.path : "/", ...(v.phone === true ? { phone: true } : {}) } : null;
}

export function keepPreview(mid: string, sid: string, change: Partial<KeptPreview> & { port: number }) {
  keepSession(sessionKey({ mid, sid }), (e) => {
    // the path is the server's; the size is the session's, whichever server it shows
    const path = change.path ?? (e.preview?.port === change.port ? e.preview.path : undefined) ?? "/";
    const phone = change.phone ?? e.preview?.phone;
    return { ...e, preview: { port: change.port, path, ...(phone ? { phone: true } : {}) } };
  });
}

// ── a file's view ─────────────────────────────────────────────────────────────────────────────────────────────────────

export function keptFile(mid: string, path: string): KeptFile | undefined {
  const v = read().f[fileKey(mid, path)];
  return v && typeof v === "object" ? v : undefined;
}

/** Changes what is kept of a file's view (an entry left with nothing goes). */
export function keepFile(mid: string, path: string, change: (e: Omit<KeptFile, "at">) => Omit<KeptFile, "at">) {
  const m = read();
  const key = fileKey(mid, path);
  const { at: _, ...was } = m.f[key] ?? { at: 0 };
  const next = change(was);
  if (same(was, next)) return;
  const f = { ...m.f };
  if (next.source || next.spots?.rendered || next.spots?.source) f[key] = { ...next, at: Date.now() };
  else delete f[key];
  write({ ...m, f });
}

/** Whether a file was last shown as its source. */
export function keptSource(mid: string, path: string): boolean {
  return keptFile(mid, path)?.source === true;
}

export function keepSource(mid: string, path: string, source: boolean) {
  keepFile(mid, path, (e) => ({ ...e, source: source || undefined }));
}

/** Where the file's `view` was scrolled. */
export function keptSpot(mid: string, path: string, view: "rendered" | "source"): Spot | undefined {
  const s = keptFile(mid, path)?.spots?.[view];
  return s && typeof s === "object" ? s : undefined;
}

/** Keeps where the file's `view` is scrolled (undefined: at the top). */
export function keepSpot(mid: string, path: string, view: "rendered" | "source", spot: Spot | undefined) {
  keepFile(mid, path, (e) => {
    const spots = { ...e.spots, [view]: spot };
    if (!spot) delete spots[view];
    return { ...e, spots: spots.rendered || spots.source ? spots : undefined };
  });
}
