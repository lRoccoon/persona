// Where the app opens (#9071, docs/web/web.md "Start page"): Persona's main chat, unless the user chose another page in
// Settings › General › Start page. It also carries the sidebar's arrangement and Overview's (#9745, #10905) to and from the hub (below). The hub keeps the choice (GET / PUT /api/v1/navigation, its default manager's): a
// hub has one owner, so every device of theirs follows. This browser keeps a copy, so an opening decides before the
// first paint without waiting for the hub, and keeps the choice itself where the hub has no such route (404). Only an
// opening at the root address goes there (a new tab, the installed app, the hub's address typed): a reload, Back /
// Forward, a link to a page and the sidebar's Persona row are left alone. A page that is not there (its extension
// removed or turned off, Messages or the workflow board switched off) opens the main chat instead; the choice stays,
// and Settings says so.
import { useEffect } from "react";
import { api, ApiError } from "./api";
import { stripBase } from "./base";
import { hasSlots, useExtensionPlacesLoaded } from "./extension-slots";
import { feedCacheScope } from "./feed-cache";
import { useChosenManager } from "./manager-choice";
import { NAV_PAGES } from "./persona-nav";
import { adoptOverview, getOverviewPrefs, isSection, keepSections, noteOverviewKept, noteSectionsLocal, onOverviewSaved, overviewChosen, overviewElsewhere, overviewKept, readOverview, sectionsLocal, type CardEntry, type SectionEntry } from "./overview-cards";
import { adoptSidebarEnabled, adoptSidebarOmitted, adoptSidebarPrefs, chosen, getSidebarEnabled, getSidebarOmitted, getSidebarPrefs, onSidebarPrefsSaved, readPrefs, type SidebarEdit } from "./sidebar-pages";
import { hasSidebarVisibility, hasSidebarVisibilityV2 } from "./sidebar-display";
import { isResumed } from "./reconnect";
import { navigate, parse, type Route } from "./router";
import { enabledNavItems } from "../core/module-host";
import { onHubEvent, useStore } from "./store";

const KEY = "persona.startPage";
export const savedStartPage = () => localStorage.getItem(KEY) ?? "";

const listeners = new Set<() => void>();
const changed = () => listeners.forEach((l) => l());
let current = "";
try {
  current = savedStartPage();
} catch {
  // storage off: the main chat
}

/** The choice as this browser has it: "" for the main chat, else a page's key as the sidebar names it (lib/persona-nav.ts,
 *  `p:<extension>/<page>` for an extension's). */
export const startPage = () => current;

/** Keeps `key` here: the hub's answer or push, or the choice itself where the hub can't keep it. */
export function keepStartPage(key: string) {
  current = key;
  try {
    if (key) localStorage.setItem(KEY, key);
    else localStorage.removeItem(KEY);
  } catch {
    // storage off: this page only
  }
  changed();
}

// Whether the hub keeps the choice: null until its answer, false for a hub (or a manager) without the route.
let synced: boolean | null = null;
export const startPageSynced = () => synced;

/** Says the hub keeps the choice (true), or answered `e` (false for a 404 / 405: it has no such route). */
export function noteStartPageSynced(e?: unknown) {
  const was = synced;
  if (!e) synced = true;
  else if (e instanceof ApiError && (e.status === 404 || e.status === 405)) synced = false;
  if (synced !== was) changed();
}

export const LEGACY_HEALTH_START_KEY = "health";
export const HEALTH_EXTENSION_START_KEY = "p:health/home";

/** The route a page's key opens; null for the main chat and for a key this version does not know. */
export function startRoute(key: string): Route | null {
  if (key.startsWith("p:")) {
    const at = key.indexOf("/");
    return at > 2 && at < key.length - 1 ? { name: "extension", extension: key.slice(2, at), ui: key.slice(at + 1) } : null;
  }
  if (key !== "settings" && (NAV_PAGES as readonly string[]).includes(key)) return { name: key } as Route;
  // a feature module's page while the module is there (core/module-host.ts)
  const page = enabledNavItems().find((m) => m.key === key);
  if (page) return parse(page.path);
  // Migrate retired built-in "health" start page choice to the standalone extensions/health nav_page (#41609).
  if (key === LEGACY_HEALTH_START_KEY) return startRoute(HEALTH_EXTENSION_START_KEY);
  return null;
}

// The start page this load opened on and its address, until it is known whether the page is there (useStartPageCheck).
let opened: { key: string; path: string } | null = null;

/** At load, before the first paint (App): an opening at the root address goes to the start page instead. */
export function openStartPage() {
  const to = startRoute(current);
  if (!to || stripBase(location.pathname) !== "/" || location.search || location.hash) return;
  const entry = performance.getEntriesByType?.("navigation")[0] as PerformanceNavigationTiming | undefined;
  if (entry && entry.type !== "navigate") return; // a reload or Back / Forward stays on the page it was on
  navigate(to, true);
  opened = { key: current, path: location.pathname };
}

/** Whether the start page `key` is gone, `listed` saying whether the sidebar lists it now: undefined while that can't be
 *  told from the extension list, workflow board setting, or Starred index. */
export function startPageGone(key: string, listed: boolean, known: { extensions: boolean; board: boolean; starred: boolean; published?: boolean }): boolean | undefined {
  if (listed) return false;
  if (key === "starred") return known.starred || undefined;
  if (key === "published") return (known.published ?? true) || undefined;
  return (key.startsWith("p:") || key === LEGACY_HEALTH_START_KEY ? known.extensions : key !== "workspace-board" || known.board) ? true : undefined;
}

export const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => void listeners.delete(l);
};

/** Whether the hub has answered extension places for `manager` (defaulting to the currently shown assistant). */
export function useExtensionPagesKnown(manager?: string): boolean {
  const picked = useChosenManager();
  return useExtensionPlacesLoaded(manager ?? picked ?? undefined);
}

/** In the sidebar's pages (useNavPages, always drawn): once it can be told whether the page this load opened on is there,
 *  one that is not opens the main chat in its place, unless the user has gone elsewhere since. */
export function useStartPageCheck(listed: (key: string) => boolean, boardKnown: boolean, starredKnown: boolean, manager?: string, publishedKnown = true) {
  const online = useStore((s) => s.conn === "online");
  const slots = useStore((s) => hasSlots(s.features));
  const extensionsLoaded = useExtensionPagesKnown(manager);
  useEffect(() => {
    if (!online || !opened) return;
    const gone = startPageGone(opened.key, listed(opened.key), { extensions: extensionsLoaded || !slots, board: boardKnown, starred: starredKnown, published: publishedKnown });
    if (gone === undefined) return;
    if (gone && location.pathname === opened.path) navigate({ name: "persona" }, true);
    opened = null;
  });
}

export { hasSidebarVisibility, hasSidebarVisibilityV2 };

let omissionVersion = 0;
let enabledVersion = 0;

/** Internal hello/version fence shared with lib/sidebar-visibility-write.ts (loaded only with Settings/Workbench). */
export const sidebarVisibilitySync = {
  ready: (scope: string | null) => helloScope === scope,
  hello: () => helloOverview,
  nextOmission: () => ++omissionVersion,
  omission: () => omissionVersion,
  nextEnabled: () => ++enabledVersion,
  enabled: () => enabledVersion,
};

// Edits update this browser immediately; while a hello read is pending, replay their intent on its hub copy before
// sending the complete arrangement. PUTs go in order, and failed edits remain for the next hello.
let sending = false;
let unsent = false;
let readingSidebar: SidebarEdit[] | null = null;
let editsSidebar = 0;
let pushedSidebar = 0;
let pendingSidebar: SidebarEdit[] = [];
let heardSidebar: unknown[] = [];
let answeredSidebar: string[] = [];
let looseSidebar = false;
let scopeSidebar = feedCacheScope();
let ownerSidebar = 0;
function ownSidebar() {
  const scope = feedCacheScope();
  if (scope !== scopeSidebar) {
    scopeSidebar = scope;
    ownerSidebar++;
    sending = unsent = false;
    readingSidebar = null;
    editsSidebar = pushedSidebar = 0;
    pendingSidebar = [];
    heardSidebar = [];
    answeredSidebar = [];
    looseSidebar = false;
    synced = null;
  }
  return ownerSidebar;
}
const mergeSidebar = (v: unknown) => pendingSidebar.reduce((p, edit) => edit(p), readPrefs(v));
function sendSidebar() {
  const owner = ownSidebar();
  if (synced === false || sending || readingSidebar) return;
  sending = true;
  const count = pendingSidebar.length;
  const edits = ++editsSidebar;
  const hello = helloOverview;
  api<{ pages?: unknown }>("/navigation", { method: "PUT", json: { pages: getSidebarPrefs() } })
    .then(
      (r) => {
        if (owner !== ownSidebar()) return;
        noteStartPageSynced();
        pendingSidebar.splice(0, count);
        unsent = pendingSidebar.length > 0;
        if (r.pages && hello === helloOverview) answeredSidebar.push(sidebarKey(r.pages));
        else if (r.pages) looseSidebar = true;
        if (edits === editsSidebar && !readingSidebar && r.pages) adoptSidebarPrefs(r.pages);
      },
      (e) => {
        if (owner !== ownSidebar()) return;
        noteStartPageSynced(e);
        unsent = synced !== false;
      },
    )
    .finally(() => {
      if (owner !== ownSidebar()) return;
      sending = false;
      settleSidebar();
      if (edits !== editsSidebar && unsent) sendSidebar();
    });
}
onSidebarPrefsSaved((_pages, edit) => {
  ownSidebar();
  editsSidebar++;
  if (synced === false) return;
  pendingSidebar.push(edit);
  readingSidebar?.push(edit);
  unsent = true;
  sendSidebar();
});

// Match answers against ordered pushes, as Overview does, including fields newer clients preserve.
const sidebarKey = (v: unknown) => JSON.stringify(readPrefs(v), (_key, value) =>
  value && typeof value === "object" && !Array.isArray(value) ? Object.fromEntries(Object.entries(value).sort(([a], [b]) => a.localeCompare(b))) : value);
function settleSidebar() {
  let next = 0;
  let last = -1;
  heardSidebar.forEach((p, i) => {
    if (next < answeredSidebar.length && sidebarKey(p) === answeredSidebar[next]) {
      next++;
      last = i;
    }
  });
  if (next < answeredSidebar.length) return;
  const latest = heardSidebar.at(-1);
  const take = last >= 0 || looseSidebar;
  heardSidebar = [];
  answeredSidebar = [];
  looseSidebar = false;
  if (take && latest) adoptSidebarPrefs(mergeSidebar(latest));
}

// Overview's cards and sections (lib/overview-cards.ts) go the same way, sent on their own. A default manager from
// before the field answers a change of only them with its own 400 (OLD_MANAGER), or takes the PUT and leaves them out
// of its answer: the arrangement then stays in this browser (Overview's editor says so) until the next hello asks
// again. One from before the sections (#9745's) refuses an arrangement that names one in its own words (NO_SECTIONS):
// the cards then go on their own at once and from then on, so they follow on every device as before, while the sections
// stay in this browser (noted per hub and sign-in, laid over the cards the hub sends, and the editor says so) until a
// hello finds the manager takes them and sends them. Any other failure
// (403, 5xx, the network, another 400) keeps the change and sends it again at the next hello. One change is on its way at a
// time: one made meanwhile goes once that one is answered, the newest as this browser has it then, so the hub takes them in
// the order they were made and the last answer says whether the newest reached it. Pushes heard meanwhile, and until the
// hub's push of the last one taken comes (its answer can come first), are settled then (settleOverview), not dropped.
const OLD_MANAGER = ["start is required", "start or pages is required"]; // #9328, #9351
const NO_SECTIONS = 'overview: "" / "" is not an extension\'s card';
let sendingOverview = false;
let againOverview = false; // a change made while one was on its way
let unsentOverview = false;
let editsOverview = 0; // bumped by each change made here and each one sent: a hello's read that one overtook is not taken
let heardOverview: unknown[] = []; // the arrangements the hub pushed meanwhile, in its order
let answeredOverview: string[] = []; // its answers to our changes, in the same order, until it pushed the last of them
let helloOverview = 0; // bumped by each hello that did not resume: the hub's pushes from before it do not come again
// a change sent before such a hello was taken: its push may have gone with the old socket, so the pushes heard since are
// settled without it, the newest taken (they come in the hub's order; its own, if it comes, is taken in turn)
let looseOverview = false;
let pushedOverview = 0; // bumped by each push of it: a hello's read begun before one is older than what it pushed
// What else changed the arrangement since a read began: a push of it, or another tab's change to this sign-in's copy
// (review of #9778, P1): a read that one overtook is not taken.
const overviewVersion = () => pushedOverview + overviewElsewhere();
// The sign-in all of this belongs to (lib/feed-cache.ts feedCacheScope: the hub, the account, the device and its
// credentials, renewed at each sign-in and sign-out, a return to the same token too; review of #9778, P1). When it
// changes, everything on its way is retired: a change sent, queued or not taken under the earlier one, its
// answers and the pushes heard with them. An older request's answer, failure or end then changes nothing, and sends
// nothing under the new one, which starts as a fresh load does, its own hello reading its own arrangement.
let scopeOverview = feedCacheScope();
let ownerOverview = 0; // bumped at each such change: a request carries the one it was sent under
let helloScope: string | null | undefined; // the sign-in of the last hello: pushes before the next one's are the old socket's
function retireOverview() {
  ownerOverview++;
  scopeOverview = feedCacheScope();
  sendingOverview = againOverview = unsentOverview = looseOverview = false;
  heardOverview = [];
  answeredOverview = [];
  noteOverviewKept(null);
}
/** The sign-in's generation, the earlier one's work retired first where it changed since. */
function ownOverview() {
  if (feedCacheScope() !== scopeOverview) retireOverview();
  return ownerOverview;
}
// The hub passes a push on as it read it (internal/hub bus_broadcast.go), a card's keys in another order than its answer's:
// an arrangement is compared card by card (and section by section).
const overviewKey = (v: unknown) =>
  JSON.stringify((Array.isArray(v) ? (v as Partial<CardEntry & SectionEntry>[]) : []).map((c) => [c?.extension, c?.id, c?.hidden ?? false, c?.span ?? "", c?.section]));
// `probe`: a hello's, sent even where the hub did not keep it, and with the sections; `ask`: only whether the manager
// takes the sections now, the cards being the hub's already.
function sendOverview(probe = false, ask = false) {
  const owner = ownOverview();
  if (synced === false || (overviewKept() === false && !probe)) return; // this browser only
  if (sendingOverview) return void (againOverview = true);
  sendingOverview = true;
  editsOverview++;
  const hello = helloOverview;
  const cardsOnly = !probe && sectionsLocal();
  const list = getOverviewPrefs();
  api<{ overview?: unknown }>("/navigation", { method: "PUT", json: { overview: cardsOnly ? list.filter((e) => !isSection(e)) : list } })
    .then(
      (r) => ({ ok: true as const, r }),
      (e: unknown) => ({ ok: false as const, e }),
    )
    .then((done) => {
      // the earlier sign-in's: its answer, failure and end change nothing here, nor is a change queued under it sent
      if (owner !== ownOverview()) return;
      try {
        if (done.ok) {
          const r = done.r;
          noteStartPageSynced();
          unsentOverview = false;
          noteOverviewKept(Array.isArray(r.overview));
          if (!cardsOnly) noteSectionsLocal(false);
          // its push is still to come, unless it went out before a hello that did not resume
          if (Array.isArray(r.overview) && hello === helloOverview) answeredOverview.push(overviewKey(r.overview));
          else if (Array.isArray(r.overview)) looseOverview = true;
        } else {
          const e = done.e;
          noteStartPageSynced(e);
          const words = e instanceof ApiError && e.status === 400 ? String(e.body?.error) : "";
          const old = OLD_MANAGER.includes(words);
          const refused = words === NO_SECTIONS;
          if (old) noteOverviewKept(false);
          if (refused) {
            noteSectionsLocal(true);
            if (!ask) againOverview = true; // the cards on their own, now
          }
          unsentOverview = !old && !refused && synced !== false;
        }
      } finally {
        sendingOverview = false;
        if (againOverview) {
          againOverview = false;
          sendOverview();
        }
        if (!sendingOverview) settleOverview();
      }
    });
}
onOverviewSaved(() => {
  editsOverview++;
  sendOverview();
});

/** Once the last change on its way is answered and the hub pushed it: the hub pushes every change, these too, in its
 *  order, to every app, so an arrangement pushed before the last of ours is older than ours and one pushed after it is
 *  newer and is taken; with none, this browser's copy (the newest change) stays, as does a change the hub did not take,
 *  which goes again at the next hello. Our answers are found among the pushes in the order they were made, each after the
 *  one before, so a later push with the value of an earlier change of ours (another device putting the cards back as they
 *  were) is not taken for ours. Until the last is found (its answer can come before its push), pushes wait with it. */
function settleOverview() {
  let last = -1;
  let next = 0;
  heardOverview.forEach((p, i) => {
    if (next < answeredOverview.length && overviewKey(p) === answeredOverview[next]) {
      next++;
      last = i;
    }
  });
  if (!unsentOverview && next < answeredOverview.length) return;
  const heard = heardOverview;
  const loose = looseOverview;
  heardOverview = [];
  answeredOverview = [];
  looseOverview = false;
  if (!unsentOverview && (last >= 0 || loose) && last < heard.length - 1) takeOverview(heard[heard.length - 1]);
}

/** Takes the hub's arrangement as this browser's: under the sections while they are this browser's alone. One naming a
 *  section says the manager keeps them now. */
function takeOverview(v: unknown) {
  const list = readOverview(v);
  if (list.some(isSection)) noteSectionsLocal(false);
  adoptOverview(sectionsLocal() ? keepSections(getOverviewPrefs(), list) : list);
}

/** The hub's arrangement, read or pushed: taken at once, or settled with the change on its way or its push to come. A
 *  change the hub did not take stays over it until the next hello sends it again. */
function hubOverview(v: unknown[]) {
  noteOverviewKept(true);
  if (!sendingOverview && !answeredOverview.length && !unsentOverview) return takeOverview(v);
  heardOverview.push(v);
  if (!sendingOverview) settleOverview();
}

// The hub's choices, read at every hello that did not resume (a resumed one gets the pushes it missed) and pushed on
// each change. A hub that never stored one is handed the one this browser kept while there was no record. A read a
// later hello or another sign-in overtook is left to that one, every field of it and any hand-over.
onHubEvent("hello", (msg) => {
  helloScope = feedCacheScope();
  ownSidebar();
  getSidebarPrefs();
  if (isResumed(msg)) return;
  // what the hub pushed before it does not come again: its read stands for it; and another sign-in's work is over
  ownOverview();
  const hello = ++helloOverview;
  const scope = feedCacheScope();
  const overtaken = () => hello !== helloOverview || scope !== feedCacheScope();
  heardOverview = [];
  answeredOverview = [];
  heardSidebar = [];
  answeredSidebar = [];
  looseSidebar = false;
  const edits = sendingOverview ? -1 : editsOverview;
  const version = overviewVersion();
  const sidebarEdits = editsSidebar;
  const sidebarSending = sending;
  const sidebarVersion = pushedSidebar;
  const omissions = getSidebarOmitted();
  const enabledPages = getSidebarEnabled();
  readingSidebar = [...pendingSidebar]; // keep replay intent even if an earlier PUT is acknowledged during this read
  api<{ start?: string; pages?: unknown; sidebar_omitted?: unknown; sidebar_enabled?: unknown; overview?: unknown }>("/navigation", { dedupe: false }).then(
    (r) => {
      if (overtaken()) return;
      noteStartPageSynced();
      if (omissions === getSidebarOmitted()) adoptSidebarOmitted(r.sidebar_omitted);
      if (enabledPages === getSidebarEnabled()) adoptSidebarEnabled(r.sidebar_enabled);
      const handover: Record<string, unknown> = {};
      if (typeof r.start === "string") keepStartPage(r.start);
      else if (current) handover.start = current;
      const replay = readingSidebar ?? [];
      readingSidebar = null;
      const freshSidebar = sidebarVersion === pushedSidebar;
      if (r.pages && freshSidebar) {
        if (pendingSidebar.length && (!sidebarSending || sidebarEdits !== editsSidebar)) {
          adoptSidebarPrefs(replay.reduce((p, edit) => edit(p), readPrefs(r.pages)));
        } else if (!sidebarSending && !unsent && sidebarEdits === editsSidebar) adoptSidebarPrefs(r.pages);
      }
      if (unsent || (!r.pages && !sidebarSending && freshSidebar && sidebarEdits === editsSidebar && chosen(getSidebarPrefs()))) sendSidebar();
      if (Object.keys(handover).length) void api("/navigation", { method: "PUT", json: handover }).catch(() => {});
      // ours, unless a change of it did not reach the hub or one was on its way or made since this read began, or the
      // hub pushed one or another tab changed it meanwhile (newer than its answer, review of #9778, P1); else handed
      // over (only while nothing newer came: the hub has one then), or asked again where it was refused
      const fresh = version === overviewVersion();
      if (Array.isArray(r.overview) && !unsentOverview && edits === editsOverview && fresh) {
        hubOverview(r.overview);
        if (sectionsLocal()) sendOverview(true, true); // an updated manager is handed the sections
      } else if (unsentOverview || overviewKept() === false || (fresh && overviewChosen())) sendOverview(true);
    },
    (e) => {
      if (overtaken()) return;
      noteStartPageSynced(e);
      if (synced === false && omissions === getSidebarOmitted()) adoptSidebarOmitted([]);
      if (synced === false && enabledPages === getSidebarEnabled()) adoptSidebarEnabled([]);
      readingSidebar = null;
      if (unsent) sendSidebar();
    },
  );
});
onHubEvent("navigation", (msg) => {
  if (typeof msg.start === "string") keepStartPage(msg.start);
  ownSidebar();
  if (Array.isArray(msg.sidebar_omitted) && helloScope === feedCacheScope()) {
    omissionVersion++;
    adoptSidebarOmitted(msg.sidebar_omitted);
  }
  if (Array.isArray(msg.sidebar_enabled) && helloScope === feedCacheScope()) {
    enabledVersion++;
    adoptSidebarEnabled(msg.sidebar_enabled);
  }
  if (msg.pages && helloScope === feedCacheScope()) {
    pushedSidebar++;
    if (!sending && !answeredSidebar.length) adoptSidebarPrefs(mergeSidebar(msg.pages));
    else {
      heardSidebar.push(msg.pages);
      if (!sending) settleSidebar();
    }
  }
  // not one the earlier sign-in's socket passed on before this one's hello
  if (Array.isArray(msg.overview) && helloScope === feedCacheScope()) {
    pushedOverview++;
    hubOverview(msg.overview);
  }
});
