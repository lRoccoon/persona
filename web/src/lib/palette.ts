// The palette's commands, providers and filters load with the overlay (views/shell/overlays/Palette.tsx).
// The shell imports palette-state directly to keep these helpers and their labels off the first screen.
import { t } from "../i18n";
import { chordParts, DIGITS, type Bindings, type LabeledShortcutDef, type Platform, type ShortcutScope } from "./shortcuts";
import type { Route } from "./router";
import { sidebarPageEnabled } from "./sidebar-eligibility";
import type { SidebarPrefs } from "./sidebar-pages";
import type { IconName } from "../ui/icons";

export {
  closePalette, getPalette, openPalette, openPaletteWith, parseQuery, setPaletteQuery, togglePalette, usePalette,
  type PaletteMode, type PaletteState,
} from "./palette-state";

/** What a command needs to know about where the user is. */
export interface PaletteContext {
  route: Route;
  /** The conversation on the page (a session's, or the pane a tab opens on). */
  pane?: { mid: string; sid: string };
}

export interface PaletteCommand extends PaletteEligibility {
  /** Unique among commands; a provider's own ids are prefixed by the provider. */
  id: string;
  title: string;
  /** Drawn quieter after the title: what it acts on ("Go back to the previous conversation": that conversation's title). */
  detail?: string;
  /** The group it is listed under: a heading in the list, also searched. */
  section?: string;
  /** The section holds a name (the pane's, the space's): its heading is drawn as written, not in a label's capitals. */
  sectionAsWritten?: boolean;
  icon?: IconName;
  /** Its shortcut, in the chord spelling (shortcuts.ts); drawn as keycaps on its row. */
  chord?: string;
  /** More words that find it. */
  keywords?: string;
  /** A destructive one is drawn in the danger colour. */
  danger?: boolean;
  run: () => void;
}

/**
 * Other modules add commands to the palette's command mode (`>`, ⌘⇧P) here — for example the actions of the node the
 * user is on. A provider is called each time the palette lists commands, with where the user is, and returns that
 * moment's commands (none is fine); one that throws is skipped. Returns the way to take the provider back:
 *
 *   useEffect(() => registerContextCommands((ctx) => ctx.pane ? [{ id: "agent:rename", section: "Agent", title: "Rename…", run: … }] : []), []);
 */
export type ContextCommandProvider = (ctx: PaletteContext) => PaletteCommand[];

const providers = new Set<ContextCommandProvider>();

export function registerContextCommands(provider: ContextCommandProvider): () => void {
  providers.add(provider);
  return () => void providers.delete(provider);
}

/** The commands the providers offer for this context, in the order the providers registered; the first of a repeated id wins. */
export function contextCommands(ctx: PaletteContext): PaletteCommand[] {
  const seen = new Set<string>();
  const out: PaletteCommand[] = [];
  for (const provider of providers) {
    let list: PaletteCommand[] = [];
    try {
      list = provider(ctx) ?? [];
    } catch {
      continue;
    }
    for (const c of list) {
      if (seen.has(c.id)) continue;
      seen.add(c.id);
      out.push(c);
    }
  }
  return out;
}

// Eligibility comes from the owning feature. A handler or default shortcut alone must not
// advertise a new command. Keep shipped commands searchable under their existing conditions.
type PaletteEligibility = { paletteEnabled?: boolean };

const existingShortcuts = [
  "jump", "commands", "help", "settings", "persona", "open-terminal", "machine", "left-sidebar", "maximize",
  "terminal-chat", "terminal-mode", "right-panel", "focus-input", "focus-card", "prev-tab", "next-tab",
  "sidebar-grouping", "locate-in-sidebar", "prev-row", "next-row", "collapse-tree", "expand-tree",
];
const existingCommands = ["app:previous-chat", "app:new-agent", "app:new-conversation", "app:open-split-stage"];

export interface AppCommandInput {
  bindings: Bindings;
  /** Which commands have a handler here (shortcuts.ts handlerOf). */
  available: (id: string) => boolean;
  run: (id: string, digit?: number) => void;
  /** The machines, in the order ⌘1–9 counts them. */
  machines: { id: string; name: string }[];
  /** Localized commands and scope headings, supplied by the lazy palette's shortcut-labels.ts. */
  shortcuts: readonly (LabeledShortcutDef & PaletteEligibility)[];
  scopeLabels: Readonly<Record<ShortcutScope, string>>;
  /** Commands that have no shortcut ("New agent…"). */
  extra?: PaletteCommand[];
  platform?: Platform;
}

/** The registered commands with their chords, grouped by where they work; the machine command becomes one per machine. */
export function appCommands(input: AppCommandInput): PaletteCommand[] {
  const out: PaletteCommand[] = [];
  for (const def of input.shortcuts) {
    if (!(def.paletteEnabled ?? existingShortcuts.includes(def.id)) || !input.available(def.id)) continue;
    const chord = input.bindings[def.id] ?? def.chord;
    const section = input.scopeLabels[def.scope];
    // one per machine whether or not it has a key (a browser tab gives it none by default, shortcuts.ts machineChord)
    if (def.digits) {
      const digits = chord.endsWith(`+${DIGITS}`);
      input.machines.slice(0, 9).forEach((m, i) => {
        out.push({ id: `app:${def.id}:${i + 1}`, title: t("lib-palette.switch_machine", { name: m.name }), section, icon: def.icon, chord: digits ? chord.replace(DIGITS, String(i + 1)) : undefined, keywords: t("lib-palette.machine_keywords"), run: () => input.run(def.id, i + 1) });
      });
      continue;
    }
    out.push({ id: `app:${def.id}`, title: def.label, section, icon: def.icon, chord, run: () => input.run(def.id) });
  }
  for (const command of input.extra ?? []) {
    if (command.paletteEnabled ?? existingCommands.includes(command.id)) out.push(command);
  }
  return out;
}

/** The keycaps of a command's chord ([] without one). */
export const commandKeys = (c: Pick<PaletteCommand, "chord">, platform?: Platform): string[] => (c.chord ? chordParts(c.chord, platform) : []);

/** Shared name/metadata matching for commands and immediate chat previews. Query is already lowercased. */
export function matchPaletteWords(title: string, query: string, context: string): number {
  if (!query) return 1;
  const name = title.toLowerCase();
  if (name.startsWith(query)) return 100;
  if (name.includes(query)) return 80;
  const hay = context.toLowerCase();
  return query.split(/\s+/).every((word) => name.includes(word) || hay.includes(word)) ? 40 : 0;
}

/** The commands that match what is typed after `>`, the best first (the order they came in otherwise); all of them when nothing is typed. */
export function filterCommands(commands: readonly PaletteCommand[], text: string): PaletteCommand[] {
  const query = text.trim().toLowerCase().replace(/\s+/g, " ");
  if (!query) return [...commands];
  return commands
    .map((c, i) => ({ c, i, s: matchPaletteWords(c.title, query, [c.section, c.keywords, c.id].join(" ")) }))
    .filter((x) => x.s > 0)
    .sort((a, b) => b.s - a.s || a.i - b.i)
    .map((x) => x.c);
}

/** A page ⌘K goes to: the sidebar's entries (NavPage), with the other words it answers to. */
export interface PlaceInput extends PaletteEligibility {
  key: string;
  title: string;
  icon: IconName;
  navIconUrl?: string;
  to: Route;
  /** Done instead of going to `to`: an extension's side panel page opens beside the page (`to` is its full page). */
  run?: () => void;
  /** More words that find it, space-separated (inbox mail lark…). */
  words?: string;
}

export type PaletteNavPage = Pick<PlaceInput, "icon" | "navIconUrl" | "to"> & { k: string; label: string; modulePage?: true };

/** Use the catalog before sidebar omissions. Only project fields that affect navigation or search. */
export function palettePages(candidates: readonly PaletteNavPage[], prefs?: SidebarPrefs): PlaceInput[] {
  return candidates.filter((p) => sidebarPageEnabled(p, prefs)).map((p) => ({
    key: p.k, title: p.label, icon: p.icon, navIconUrl: p.navIconUrl, to: p.to, paletteEnabled: true,
  }));
}

/** Fixed destinations are opt-in. Navigation and extension providers supply their own eligibility. */
const existingPlaces = ["persona", "history", "inbox-history", "shell", "terminals"];

export function palettePlaces(candidates: readonly PlaceInput[], placeWords?: (key: string) => string): PlaceInput[] {
  return candidates
    .filter((p) => p.paletteEnabled ?? existingPlaces.includes(p.key))
    .map((p) => ({ ...p, words: [p.words, placeWords?.(p.key)].filter(Boolean).join(" ") }));
}
