// The palette's search (views/shell/overlays/Palette.tsx): the terminal panes, pages and inbox items ⌘K finds and the
// order of its groups. Only the palette reads it, so it loads with the palette (lib/palette-state.ts keeps what App reads).
import type { Route } from "./router";
import type { PaneState, TermSpace } from "./terminals";
import type { AgentSurface } from "./agent-kind";
import type { PlaceInput } from "./palette";
import { byTime } from "./times";

// ── terminal panes ───────────────────────────────────────

/** One machine's terminal tree (lib/terminals.ts), and the agent sessions it already lists as conversations. */
export interface MachinePanes {
  mid: string;
  machine: string;
  spaces: readonly TermSpace[];
  /** Session ids of the machine: an agent pane that is one of them is found as a conversation, not twice. */
  sessionIds: ReadonlySet<string>;
  /** A host there keeps the computer's home space (`abilities.home_space`): ⌘K offers the Terminal page on it. Unset: not said. */
  homeSpace?: boolean;
}

export interface TerminalHit {
  key: string;
  mid: string;
  /** The id the terminal opens by (an agent session's id, or "pane:<pane>"). */
  id: string;
  title: string;
  /** The place and what runs: machine › workspace › tab. */
  trail: string;
  detail: string;
  /** The agent in the pane ("" for a plain shell), and the client it runs in. */
  agent: string;
  surface?: AgentSurface;
  state: PaneState;
  to: Route;
  score: number;
}

/** How many panes a jump lists with nothing typed (a long list of shells would bury the conversations). */
export const IDLE_PANES = 8;

/** The terminal panes ⌘K finds: those whose row or surroundings hold every word typed. Nothing typed: the first few. */
export function terminalHits(machines: readonly MachinePanes[], query: string): TerminalHit[] {
  const words = query.trim().toLowerCase().split(/\s+/).filter(Boolean);
  const out: TerminalHit[] = [];
  const seen = new Set<string>();
  for (const m of machines) {
    for (const sp of m.spaces) {
      for (const tab of sp.tabs) {
        for (const p of tab.panes) {
          const key = `p:${m.mid}/${p.id}`;
          if (m.sessionIds.has(p.id) || seen.has(key)) continue;
          let s = 0.5;
          if (words.length) {
            const title = p.title.toLowerCase();
            const joined = words.join(" ");
            s = title.startsWith(joined) ? 90 : title.includes(joined) ? 70 : words.every((w) => `${p.haystack} ${m.machine.toLowerCase()}`.includes(w)) ? 35 : 0;
            if (!s) continue;
          }
          seen.add(key);
          out.push({
            key,
            mid: m.mid,
            id: p.id,
            title: p.title,
            trail: [m.machine, sp.label, tab.label === sp.label ? "" : tab.label].filter(Boolean).join(" › "),
            detail: p.detail,
            agent: p.agent,
            surface: p.surface,
            state: p.state,
            // a shell of My terminals opens on the Terminal page (/shell)
            to: sp.home ? { name: "shell", mid: m.mid, id: p.id } : { name: "terminal", mid: m.mid, id: p.id },
            score: s,
          });
        }
      }
    }
  }
  out.sort((a, b) => b.score - a.score);
  return words.length ? out : out.slice(0, IDLE_PANES);
}

// ── Inbox and "Go to" (the Mac's quick open, MacQuickOpen) ──────────

/** Mac's match: the title starting with what is typed, then holding it, then every word somewhere; 1 with nothing typed. */
export function textScore(title: string, hay: readonly (string | undefined)[], text: string): number {
  const q = text.trim().toLowerCase();
  if (!q) return 1;
  const ti = title.toLowerCase();
  if (ti.startsWith(q)) return 100;
  if (ti.includes(q)) return 80;
  const all = [...hay, title].filter(Boolean).join(" ").toLowerCase();
  const words = q.split(/\s+/).filter(Boolean);
  return words.length && words.every((w) => all.includes(w)) ? 40 : 0;
}

export interface PlaceHit {
  key: string;
  place: PlaceInput;
  score: number;
}

/** The pages whose name or words match, in the sidebar's order (all of them with nothing typed). */
export function placeHits(places: readonly PlaceInput[], text: string): PlaceHit[] {
  return places.flatMap((p) => {
    const score = textScore(p.title, (p.words ?? "").split(/\s+/), text);
    return score ? [{ key: `p:${p.key}`, place: p, score }] : [];
  });
}

/** What ⌘K reads of an inbox item (lib/inbox.ts InboxItem). */
export interface InboxLike {
  id: string;
  /** Whose inbox it is (several managers may list the same id). */
  manager?: string;
  title: string;
  sender?: string;
  preview: string;
  account_name?: string;
  updated_at?: string;
}

export interface InboxHit<T extends InboxLike = InboxLike> {
  key: string;
  item: T;
  score: number;
}

/** How many inbox items a jump lists (the Mac's otherLimit). */
export const INBOX_LIMIT = 5;

/** The open inbox items whose title, sender, preview or account match: the best first, then the newest. */
export function inboxHits<T extends InboxLike>(items: readonly T[], text: string, limit = INBOX_LIMIT): InboxHit<T>[] {
  return items
    .flatMap((item) => {
      const score = textScore(item.title, [item.sender, item.preview, item.account_name], text);
      return score ? [{ key: item.manager ? `i:${item.manager}:${item.id}` : `i:${item.id}`, item, score }] : [];
    })
    .sort((a, b) => b.score - a.score || byTime(b.item.updated_at, a.item.updated_at))
    .slice(0, limit);
}

/** The groups in their order, empty ones dropped, unless a later group has a better kind of match (typing "Settings" puts "Go to"
 *  above a conversation that merely mentions it): by the best score's tier (score / 20), ties in the order given. */
export function orderGroups<T extends { score: number }>(groups: readonly (readonly T[])[]): T[][] {
  const tier = (g: readonly T[]) => Math.floor(Math.max(...g.map((x) => x.score)) / 20);
  return groups
    .map((g, i) => ({ g, i }))
    .filter((x) => x.g.length > 0)
    .sort((a, b) => tier(b.g) - tier(a.g) || a.i - b.i)
    .map((x) => [...x.g]);
}
