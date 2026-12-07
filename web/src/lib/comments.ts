// Comments on content (#2437, Moshi's "Comment"): the words picked in the transcript, or lines of a file or a diff,
// each with a note of the reader's. A comment is one more entry in the composer's quote list (lib/drafts.ts DraftQuote
// with `comment`), not a second mechanism: it waits as a card above the input and goes out in the same `> ` block in
// front of the message, so the agent gets the location, the code and the note in one message. The pure parts live
// here: the caps, line ranges, the block as written into the message and read back (an edit, a sent bubble).
import type { DraftQuote } from "./drafts";
import type { DiffLine } from "./files";
import type { Panel } from "./panel";

/** A comment's note is cut at this many characters. */
export const MAX_COMMENT_CHARS = 4000;
/** At most this many lines of code go with a code comment; the rest is counted, not sent. */
export const MAX_CODE_LINES = 60;

/** What a diff shows: the staged changes, the unstaged ones, or one commit; or what a review of the session's changes
 *  compares the files on disk with (lib/session-review.ts, #151): HEAD, where the branch left the default branch, a
 *  commit (`base`: its first 8 hex digits); a turn's last completed checkpoint. */
export type DiffScope =
  | { kind: "staged" }
  | { kind: "unstaged" }
  | { kind: "commit"; sha: string }
  | { kind: "review"; scope: "uncommitted" }
  | {
      kind: "review";
      scope: "branch" | "commit" | "turn" | "session";
      base: string;
      /** The full base hash, when the card still has it (the display `base` is short). */
      baseHash?: string;
      /** The branch ref a branch review was against. */
      ref?: string;
      /** A turn's end checkpoint. */
      target?: string;
      /** The turn was live when the comment was made; reopen the working-tree side. */
      live?: boolean;
      /** The first turn in an unborn repository: its base is the empty tree. */
      emptyBase?: boolean;
    };

/** Where picked words sit in the transcript: the message (its `data-items` id) and the offsets in its text. */
export interface TextAnchor {
  item: string;
  /** While the reply streams, item identifies the user message that owns the turn. */
  turn?: true;
  /** Original text or the target language of the translation selected by the user. Legacy drafts omit it. */
  version?: string;
  start: number;
  end: number;
  /** The words at those offsets; they are looked for again when the text moved. */
  exact: string;
  /** What stood just before them, to tell the same words apart when they are looked for again. */
  before?: string;
}

/** The lines a code comment is about, and how to open them again. */
export interface CodeSpot {
  /** The path the agent reads: relative to the session's folder when inside it, else as it is. */
  file: string;
  /** The path to open it by: the file viewer's path, or a diff's repository-relative one. */
  path: string;
  from: number;
  to: number;
  /** The numbers are the old file's (a diff of removed lines). */
  old?: boolean;
  diff?: DiffScope;
  /** The fence's language: a file's extension, `diff` for a diff's lines. */
  lang?: string;
  /** The machine and session the panel was opened for, to open it again. */
  mid?: string;
  sid?: string;
  cwd?: string;
  /** The lines carried (at most MAX_CODE_LINES) and how many more there were. */
  omitted: number;
}

/** Where an element comment points: the page, the element, and the preview to open again. */
export interface ElementSpot {
  url: string;
  selector: string;
  /** The component that drew it and where its code is, when the dev build said. */
  component?: string;
  source?: string;
  /** Its visible text, cut short. */
  text?: string;
  omitted: number;
  mid?: string;
  sid?: string;
  cwd?: string;
  port?: number;
}

/** The rendered file, its snapshot, a block path, and the original text in its immediate context. */
export interface MarkdownAnchor {
  v: 1;
  mid: string;
  path: string;
  revision: string | null;
  block: number[];
  offset: number;
  exact: string;
  prefix: string;
  suffix: string;
}

export interface QuoteComment {
  /** The reader's note (at most MAX_COMMENT_CHARS). */
  body: string;
  anchor?: TextAnchor;
  /** A whole reply image: the transcript item and its original Markdown reference. */
  image?: { item: string; src: string };
  spot?: CodeSpot;
  /** The displayed file location and, for a draft, the file panel it came from. */
  file?: { location: string; panel?: Extract<Panel, { kind: "file" }>; markdown?: MarkdownAnchor };
  /** An element picked in a dev server preview (lib/preview.ts, #150); its HTML is the quote's text. */
  element?: ElementSpot;
}

/** Rows `a`..`b` (either order) of a parsed diff as a code comment's lines: the first and last line numbers (the new file's,
 *  the old file's when only removed lines are picked), and the rows with their `+` / `-` / space marks. Hunk headers and
 *  notes in between are left out; null when no code row is in the range. */
export function diffPick(rows: readonly DiffLine[], a: number, b: number): { from: number; to: number; old: boolean; lines: string[] } | null {
  const { from: lo, to: hi } = lineRange(a, b);
  const code = rows.slice(Math.max(0, lo), hi + 1).filter((r) => r.kind === "add" || r.kind === "del" || r.kind === "context");
  if (!code.length) return null;
  const old = code.every((r) => r.kind === "del");
  const num = (r: DiffLine) => (old ? r.old : (r.new ?? r.old)) ?? 0;
  const nums = code.map(num).filter((n) => n > 0);
  if (!nums.length) return null;
  const mark = (r: DiffLine) => (r.kind === "add" ? "+" : r.kind === "del" ? "-" : " ");
  return { from: Math.min(...nums), to: Math.max(...nums), old, lines: code.map((r) => mark(r) + r.text) };
}

/** The note cut to its cap, never in the middle of a surrogate pair. */
export function clampComment(s: string): string {
  if (s.length <= MAX_COMMENT_CHARS) return s;
  const cut = s.slice(0, MAX_COMMENT_CHARS);
  const last = cut.charCodeAt(cut.length - 1);
  return last >= 0xd800 && last <= 0xdbff ? cut.slice(0, -1) : cut;
}

/** Two clicked lines as a range, whichever came first. */
export function lineRange(a: number, b: number): { from: number; to: number } {
  return a <= b ? { from: a, to: b } : { from: b, to: a };
}

/** `12` or `12-14`. */
export function rangeLabel(from: number, to: number): string {
  return from === to ? String(from) : `${from}-${to}`;
}

/** The first MAX_CODE_LINES lines and how many were left out. */
export function truncateLines(lines: readonly string[], max = MAX_CODE_LINES): { lines: string[]; omitted: number } {
  if (lines.length <= max) return { lines: [...lines], omitted: 0 };
  return { lines: lines.slice(0, max), omitted: lines.length - max };
}

/** `staged`, `unstaged` or `commit <first 8 of the hash>`; a review's `uncommitted`, `branch since <hash>`,
 *  `since <hash>`, `turn <hash>`. */
export function diffLabel(d: DiffScope): string {
  if (d.kind === "review") {
    if (d.scope === "uncommitted") return "uncommitted";
    if (d.scope === "branch") return `branch since ${d.base}`;
    if (d.scope === "turn" || d.scope === "session") {
      const base = d.baseHash ?? d.base;
      if (d.emptyBase) {
        if (d.target) return `${d.scope} ..${d.target}`;
        return d.live ? `${d.scope} ..live` : d.scope;
      }
      if (d.live && !d.target) return `${d.scope} ${base}..live`;
      return d.target ? `${d.scope} ${base}..${d.target}` : `${d.scope} ${base}`;
    }
    return `since ${d.baseHash ?? d.base}`;
  }
  return d.kind === "commit" ? `commit ${d.sha.slice(0, 8)}` : d.kind;
}

/** A `Diff:` line's value read back (diffLabel's). */
export function parseDiffLabel(v: string): DiffScope | null {
  const value = v.trim();
  if (value === "staged" || value === "unstaged") return { kind: value };
  if (value === "uncommitted") return { kind: "review", scope: "uncommitted" };
  const commit = /^commit ([0-9a-f]+)$/.exec(value);
  if (commit) return { kind: "commit", sha: commit[1] };
  const since = /^(branch since|since) ([0-9a-f]+)$/.exec(value);
  if (since) {
    const scope = since[1] === "since" ? "commit" : "branch";
    return { kind: "review", scope, base: since[2], ...(scope === "commit" ? { baseHash: since[2] } : {}) };
  }
  const liveCheckpoint = /^(turn|session) ([0-9a-f]+)\.\.live$/.exec(value);
  if (liveCheckpoint) {
    const scope = liveCheckpoint[1] as "turn" | "session";
    return { kind: "review", scope, base: liveCheckpoint[2], baseHash: liveCheckpoint[2], live: true };
  }
  if (value === "turn ..live") return { kind: "review", scope: "turn", base: "", emptyBase: true, live: true };
  if (value === "session ..live") return { kind: "review", scope: "session", base: "", emptyBase: true, live: true };
  const checkpoint = /^(turn|session) (?:([0-9a-f]*)\.\.)?([0-9a-f]+)$/.exec(value);
  if (checkpoint) {
    const scope = checkpoint[1] as "turn" | "session";
    if (checkpoint[2] !== undefined) {
      const base = checkpoint[2];
      return { kind: "review", scope, base: base || checkpoint[3], ...(base ? { baseHash: base } : { emptyBase: true }), target: checkpoint[3] };
    }
    return { kind: "review", scope, base: checkpoint[3], baseHash: checkpoint[3] };
  }
  return null;
}

/** The first `max` lines of some code for a card, with the indentation they all share taken off. */
export function codePreview(code: string, max = 2): string[] {
  const rows = code.split("\n").filter((l) => l.trim() !== "");
  const indent = rows.reduce((m, l) => Math.min(m, /^\s*/.exec(l)![0].length), Infinity);
  return rows.slice(0, max).map((l) => l.slice(Number.isFinite(indent) ? indent : 0));
}

/** A fence that the code itself cannot close: longer than any run of backticks in it. */
export function fenceFor(code: string): string {
  let run = 0;
  for (const m of code.matchAll(/`+/g)) run = Math.max(run, m[0].length);
  return "`".repeat(Math.max(3, run + 1));
}

/** The path as the agent reads it: relative to the session's folder when it is inside, else unchanged. */
export function relativeTo(cwd: string | undefined, path: string): string {
  if (!cwd) return path;
  const root = cwd.replace(/\/+$/, "");
  return root && path.startsWith(root + "/") ? path.slice(root.length + 1) : path;
}

/** A code comment's quote: the lines (`lines` is everything in the range), cut to MAX_CODE_LINES. */
export function codeQuote(a: { file: string; path: string; from: number; to: number; lines: readonly string[]; old?: boolean; diff?: DiffScope; lang?: string; mid?: string; sid?: string; cwd?: string }): DraftQuote {
  const cut = truncateLines(a.lines);
  const spot: CodeSpot = { file: a.file, path: a.path, from: a.from, to: a.to, omitted: cut.omitted };
  if (a.old) spot.old = true;
  if (a.diff) spot.diff = a.diff;
  if (a.lang) spot.lang = a.lang;
  if (a.mid) spot.mid = a.mid;
  if (a.sid !== undefined) spot.sid = a.sid;
  if (a.cwd) spot.cwd = a.cwd;
  return { text: cut.lines.join("\n"), comment: { body: "", spot } };
}

/** The words picked in the transcript as a quote (untrimmed to match anchorOf's exact slice). */
export function textQuote(words: string, anchor: TextAnchor | undefined, from?: string, ts?: string): DraftQuote {
  return { text: words, from, ts, comment: { body: "", ...(anchor ? { anchor } : {}) } };
}

// i18n-ignore: the block below is written into the message for the agent and read back by parseCommentBlock
const HEAD = /^(Code comment|Element comment|Comment) (\d+)$/;
const MARKDOWN_ANCHOR = "Markdown anchor: ";
export const COMMENT_IMAGE_POSITIONS = /^Attached images for this comment \(positions in this message\): (\d+(?:, \d+)*)$/;

function parseMarkdownAnchor(line: string, location: string): MarkdownAnchor | undefined {
  try {
    const a: Partial<MarkdownAnchor> | null = JSON.parse(line.slice(MARKDOWN_ANCHOR.length));
    if (a?.v === 1 && typeof a.mid === "string" && a.mid && typeof a.path === "string" && a.path &&
        a.path.replaceAll("\r", "\\r").replaceAll("\n", "\\n") === location &&
        (a.revision === null || typeof a.revision === "string") && Array.isArray(a.block) &&
        a.block.every((i) => Number.isSafeInteger(i) && i >= 0) && typeof a.offset === "number" &&
        Number.isSafeInteger(a.offset) && a.offset >= 0 && typeof a.exact === "string" && a.exact.trim() &&
        typeof a.prefix === "string" && typeof a.suffix === "string") return a as MarkdownAnchor;
  } catch { /* A future or damaged anchor must not hide the original quote. */ }
  return undefined;
}

/** The first line of a comment block (`Comment 2`, `Code comment 1`, `Element comment 3`). */
export function isCommentHead(line: string): boolean {
  return HEAD.test(line.trim());
}

/** The comment as the block the agent reads (before the `> ` marks): its number, where, the words or code, the note. */
export function commentBlock(q: DraftQuote, n: number, images?: readonly number[]): string {
  const c = q.comment;
  if (!c) return q.text;
  const note = clampComment(c.body).trim();
  const out: string[] = [];
  if (c.element) {
    const e = c.element;
    out.push(`Element comment ${n}`, `Page: ${e.url}`, `Element: ${e.selector}`);
    if (e.component) out.push(`Component: ${e.component}${e.source ? ` (${e.source})` : ""}`);
    else if (e.source) out.push(`Source: ${e.source}`);
    if (e.text) out.push(`Text: ${e.text.replace(/\s+/g, " ")}`);
    const shown = q.text.split("\n").length;
    if (e.omitted > 0) out.push(`Truncated: the first ${shown} of ${shown + e.omitted} lines`);
    const fence = fenceFor(q.text);
    out.push(fence + "html", q.text, fence);
  } else if (c.spot) {
    const s = c.spot;
    out.push(`Code comment ${n}`, `File: ${s.file}:${rangeLabel(s.from, s.to)}`);
    if (s.old) out.push("Side: old");
    if (s.diff) out.push(`Diff: ${diffLabel(s.diff)}`);
    const shown = q.text.split("\n").length;
    if (s.omitted > 0) out.push(`Truncated: the first ${shown} of ${shown + s.omitted} lines`);
    const fence = fenceFor(q.text);
    out.push(fence + (s.lang ?? ""), q.text, fence);
  } else {
    out.push(`Comment ${n}`);
    if (images?.length) out.push(`Attached images for this comment (positions in this message): ${images.join(", ")}`);
    if (c.image) {
      out.push(`Source reply: ${c.image.item}`, `Image: ${c.image.src}`);
    } else {
      out.push("Selected text:", ...q.text.split("\n").map((l) => `> ${l}`));
      // Old clients still read the selection. They show these lines at the start of the note.
      if (c.file) out.push(`File: ${c.file.location}`);
      if (c.file?.markdown) out.push(MARKDOWN_ANCHOR + JSON.stringify(c.file.markdown));
    }
  }
  if (note) out.push("", note);
  return out.join("\n");
}

/** A comment block read back (an edited message, a sent bubble); null when it is not one. */
export function parseCommentBlock(block: string): DraftQuote | null {
  const lines = block.split("\n");
  const head = HEAD.exec(lines[0]?.trim() ?? "");
  if (!head) return null;
  let i = 1;
  if (head[1] === "Comment") {
    if (COMMENT_IMAGE_POSITIONS.test(lines[i] ?? "")) i++;
    const item = /^Source reply: (.+)$/.exec(lines[i] ?? "")?.[1];
    const src = /^Image: (.+)$/.exec(lines[i + 1] ?? "")?.[1];
    if (item && src) return { text: src, comment: { body: lines.slice(i + 2).join("\n").trim(), image: { item, src } } };
    if (lines[i]?.trim() === "Selected text:") i++;
    const words: string[] = [];
    while (i < lines.length && /^ {0,3}>/.test(lines[i])) words.push(lines[i++].replace(/^ {0,3}> ?/, ""));
    const location = /^File: (.+)$/.exec(lines[i] ?? "")?.[1];
    if (location) i++;
    const markdown = location && lines[i]?.startsWith(MARKDOWN_ANCHOR) ? parseMarkdownAnchor(lines[i++], location) : undefined;
    const body = lines.slice(i).join("\n").trim();
    const text = words.join("\n");
    return { text: location ? text : text.trim(), comment: location ? { body, file: { location, ...(markdown ? { markdown } : {}) } } : { body } };
  }
  if (head[1] === "Element comment") return parseElementBlock(lines.slice(1));
  const spot: Partial<CodeSpot> = { omitted: 0 };
  for (; i < lines.length && !/^`{3,}/.test(lines[i]); i++) {
    const m = /^(File|Side|Diff|Truncated): ?(.*)$/.exec(lines[i]);
    if (!m) continue;
    if (m[1] === "File") {
      const at = /^(.*):(\d+)(?:-(\d+))?$/.exec(m[2]);
      if (at) Object.assign(spot, { file: at[1], path: at[1], from: Number(at[2]), to: Number(at[3] ?? at[2]) });
    } else if (m[1] === "Side") spot.old = m[2] === "old";
    else if (m[1] === "Diff") {
      const d = parseDiffLabel(m[2]);
      if (d) spot.diff = d;
    } else {
      const t = /^the first (\d+) of (\d+) lines$/.exec(m[2]);
      if (t) spot.omitted = Number(t[2]) - Number(t[1]);
    }
  }
  const open = /^(`{3,})(.*)$/.exec(lines[i] ?? "");
  const code: string[] = [];
  if (open) {
    if (open[2]) spot.lang = open[2];
    for (i++; i < lines.length && lines[i] !== open[1]; i++) code.push(lines[i]);
    i++;
  }
  if (spot.file === undefined) return null;
  return { text: code.join("\n"), comment: { body: lines.slice(i).join("\n").trim(), spot: spot as CodeSpot } };
}

/** The rest of an `Element comment N` block (after its head). */
function parseElementBlock(lines: string[]): DraftQuote | null {
  const el: Partial<ElementSpot> = { omitted: 0 };
  let i = 0;
  for (; i < lines.length && !/^`{3,}/.test(lines[i]); i++) {
    const m = /^(Page|Element|Component|Source|Text|Truncated): ?(.*)$/.exec(lines[i]);
    if (!m) continue;
    if (m[1] === "Page") el.url = m[2];
    else if (m[1] === "Element") el.selector = m[2];
    else if (m[1] === "Component") {
      const c = /^(.*?)(?: \((.*)\))?$/.exec(m[2])!;
      el.component = c[1];
      if (c[2]) el.source = c[2];
    } else if (m[1] === "Source") el.source = m[2];
    else if (m[1] === "Text") el.text = m[2];
    else {
      const t = /^the first (\d+) of (\d+) lines$/.exec(m[2]);
      if (t) el.omitted = Number(t[2]) - Number(t[1]);
    }
  }
  const open = /^(`{3,})(.*)$/.exec(lines[i] ?? "");
  const code: string[] = [];
  if (open) {
    for (i++; i < lines.length && lines[i] !== open[1]; i++) code.push(lines[i]);
    i++;
  }
  if (el.url === undefined || el.selector === undefined) return null;
  return { text: code.join("\n"), comment: { body: lines.slice(i).join("\n").trim(), element: el as ElementSpot } };
}
