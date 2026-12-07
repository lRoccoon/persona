// Paths in messages as links (docs/web/web.md "File paths in messages"): images open full screen, and other paths open in
// the file panel at their line. Plain text (a user's message) through PathText; Markdown (an answer) through
// rehypePathLinks, which also links a code span that is a whole path (`src/a.ts:12`).
import { Children, cloneElement, isValidElement, memo, useMemo, useState, type ReactElement, type ReactNode } from "react";
import { fileDownloadURL } from "../lib/api";
import { isImagePath, isMachineRef, resolveRef } from "../lib/files";
import { openPanel, useReadOnlyFile, type Panel } from "../lib/panel";
import { codePathRef, findPathRefs, splitAtRefs, uniquePaths, type PathRef } from "../lib/path-refs";
import { pathStat, usePathLinks } from "../lib/path-presence";
import { FileImagePreview } from "../views/chat/FileImagePreview";
import { FileGlyph } from "../views/session/files/file-glyph";

type FilePanel = Extract<Panel, { kind: "file" }>;

const graphemes = typeof Intl.Segmenter === "function" ? new Intl.Segmenter(undefined, { granularity: "grapheme" }) : undefined;

/** Keep the glyph with the first letter across line breaks, including in formatted Markdown labels. */
function prefixGlyph(children: ReactNode, glyph: ReactNode): ReactNode {
  let placed = false;
  function prefix(nodes: ReactNode): ReactNode {
    return Children.map(nodes, (node) => {
      if (placed) return node;
      if (typeof node === "string") {
        const text = node.trimStart();
        if (!text) return node;
        const first = graphemes?.segment(text)[Symbol.iterator]().next().value?.segment ?? String.fromCodePoint(text.codePointAt(0)!);
        const end = node.length - text.length + first.length;
        placed = true;
        return <><span className="path-link-start">{glyph}{node.slice(0, end)}</span>{node.slice(end)}</>;
      }
      if (isValidElement<{ children?: ReactNode }>(node) && node.props.children) {
        return cloneElement(node, undefined, prefix(node.props.children));
      }
      return node;
    });
  }
  const label = prefix(children);
  return placed ? label : <>{glyph}{children}</>;
}

/** Activates the app's preview; ⌘ / Ctrl / middle click is the browser's (the raw file). */
export function openPathRef(e: React.MouseEvent, mid: string, cwd: string | undefined, path: string, line?: number, readOnly?: boolean, open: (file: FilePanel) => void = openPanel) {
  if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
  e.preventDefault();
  open({ kind: "file", mid, path: resolveRef(cwd ?? "", path) || path, cwd, line, ...(readOnly ? { readOnly: true } : {}) });
}

export function MachinePathLink({ mid, cwd, path, line, readOnly, title, detected, children }: {
  mid: string;
  cwd?: string;
  path: string;
  line?: number;
  readOnly?: boolean;
  title?: string;
  detected?: boolean;
  children: ReactNode;
}) {
  const [preview, setPreview] = useState<FilePanel | null>(null);
  const resolved = resolveRef(cwd ?? "", path) || path;
  // Authored Markdown links keep their label and can use the same stat answer as a path named in the text.
  const statPath = detected ? path : path.split(/[?#]/, 1)[0];
  const kind = pathStat(mid, cwd ?? "", statPath)?.kind;
  const showGlyph = detected || kind === "file" || kind === "dir";
  return (
    <>
      <a
        href={fileDownloadURL(mid, resolved, cwd, { inline: true })}
        title={title ?? (showGlyph ? path : undefined)}
        target="_blank"
        rel="noreferrer noopener"
        aria-label={detected ? title : undefined}
        className={showGlyph ? "path-link" : undefined}
        onClick={(e) => openPathRef(e, mid, cwd, path, line, readOnly, (file) => {
          const kind = pathStat(mid, cwd ?? "", statPath)?.kind;
          if (isImagePath(file.path) && (!kind || kind === "file")) setPreview(file);
          else openPanel(file);
        })}
      >
        {showGlyph ? prefixGlyph(children, <FileGlyph name={kind === "denied" ? "" : resolved} dir={kind === "dir"} inline />) : children}
      </a>
      {preview && preview.path === resolved && (
        <FileImagePreview mid={preview.mid} cwd={preview.cwd} path={preview.path} onClose={() => setPreview(null)} onOpenFile={() => openPanel(preview)} />
      )}
    </>
  );
}

/** The paths to ask about for a text (a message, as written: Markdown's code spans are its backticks). */
export function textPaths(text: string): string[] {
  return uniquePaths(findPathRefs(text));
}

/** A streaming text without its last word, which may be a path still being written (/tmp/jar…). */
export function writtenText(text: string): string {
  return text.slice(0, Math.max(0, text.search(/\s\S*$/)));
}

export type PathTextProps = { text: string | (string | ReactElement)[]; mid?: string; cwd?: string; readOnly?: boolean };

/** Plain text with verified paths linked, including the text on both sides of inline references. */
export const PathText = memo(function PathText({ text, mid, cwd, readOnly }: PathTextProps) {
  const inheritedReadOnly = useReadOnlyFile();
  const ro = Boolean(readOnly || inheritedReadOnly);
  const entries = useMemo(() => (typeof text === "string" ? [text] : text).map((part) =>
    typeof part === "string" ? { part, refs: mid ? findPathRefs(part) : [] } : part), [text, mid]);
  const paths = useMemo(() => uniquePaths(entries.flatMap((entry) => "refs" in entry ? entry.refs : [])), [entries]);
  const { linkable, key, stat } = usePathLinks(mid, cwd, paths);
  if (!mid || !key) return <>{text}</>;
  const parts = entries.flatMap<string | ReactElement | { ref: PathRef; source: string; shorten: boolean }>((entry) => "refs" in entry ? splitAtRefs(entry.part, entry.refs, linkable).map((p) =>
    typeof p === "string" ? p : { ref: p, source: entry.part, shorten: stat(p.path)?.kind === "file" && !optionValue(entry.part.slice(0, p.start)) }) : [entry]);
  const names = pathNames(parts.flatMap((p) => typeof p !== "string" && "source" in p && p.shorten ? [p.ref.path] : []));
  return (
    <>
      {parts.map((p, i) => {
        if (typeof p === "string" || !("source" in p)) return p;
        const { ref, source } = p;
        return (
          <MachinePathLink
            key={i}
            mid={mid}
            cwd={cwd}
            path={ref.path}
            line={ref.line}
            readOnly={ro || undefined}
            title={source.slice(ref.start, ref.end)}
            detected
          >
            {pathLabel(source, ref, p.shorten ? names.get(ref.path) : undefined)}
          </MachinePathLink>
        );
      })}
    </>
  );
});

// A command option's value is meaningful as written, even when it links to a file.
function optionValue(text: string) {
  return /(?:^|\s)-{1,2}[a-zA-Z][\w-]*(?:=|\s+)["'`]?$/.test(text);
}

// Compare suffixes on directory boundaries. Keep the original separators in the label, including Windows backslashes.
function pathNames(paths: string[]) {
  const all = [...new Set(paths)].map((path) => [path, path.replaceAll("\\", "/")] as const);
  return new Map(all.map(([path, normalized]) => {
    let at = normalized.lastIndexOf("/") + 1;
    while (at > 0 && all.some(([other, candidate]) => other !== path && `/${candidate}`.endsWith(`/${normalized.slice(at)}`))) {
      at = at > 1 ? normalized.lastIndexOf("/", at - 2) + 1 : 0;
    }
    return [path, path.slice(at)];
  }));
}

function pathLabel(text: string, ref: PathRef, name?: string) {
  return name ? name + text.slice(ref.start + ref.path.length, ref.end) : text.slice(ref.start, ref.end);
}

// ── Markdown ──────────────────────────────────────────────

// The little of hast this needs.
type HNode = { type: string; tagName?: string; value?: string; properties?: Record<string, unknown>; children?: HNode[] };

/**
 * A rehype plugin: text naming a path `linkable` says yes to becomes a link (href the path, data-line its line), and
 * so does a code span that is one. Links, code blocks and formulas are left alone.
 */
export function rehypePathLinks(linkable: (path: string) => boolean, file: (path: string) => boolean) {
  return () => (tree: HNode) => {
    const links: { path: string; text: HNode; start: number }[] = [];
    walk(tree, linkable, (ref, text, code, keepLabel) => {
      const title = text.slice(ref.start, ref.end);
      const child = code?.children?.[0] ?? { type: "text", value: title };
      if (!keepLabel && isMachineRef(ref.path) && file(ref.path)) links.push({ path: ref.path, text: child, start: code ? ref.start : 0 });
      return { type: "element", tagName: "a", properties: { href: ref.path, dataLine: ref.line, title, dataPathLink: true }, children: [code ?? child] };
    });
    const names = pathNames(links.map((link) => link.path));
    for (const { path, text, start } of links) {
      text.value = text.value!.slice(0, start) + names.get(path) + text.value!.slice(start + path.length);
    }
  };
}

function walk(node: HNode, linkable: (path: string) => boolean, anchor: (ref: PathRef, text: string, code?: HNode, keepLabel?: boolean) => HNode) {
  if (!node.children) return;
  const out: HNode[] = [];
  for (const [i, c] of node.children.entries()) {
    if (c.type === "text" && c.value) {
      const parts = splitAtRefs(c.value, findPathRefs(c.value), linkable);
      if (parts.length === 1) out.push(c);
      else for (const p of parts) if (typeof p === "string") p && out.push({ type: "text", value: p });
      else out.push(anchor(p, c.value, undefined, optionValue(c.value.slice(0, p.start))));
      continue;
    }
    if (c.type !== "element" || c.tagName === "a" || c.tagName === "pre" || isMath(c)) {
      out.push(c);
      continue;
    }
    if (c.tagName === "code") {
      const text = c.children?.[0]?.value ?? "";
      const ref = codePathRef(text);
      out.push(ref && linkable(ref.path) ? anchor(ref, text, c, optionValue(node.children[i - 1]?.value ?? "")) : c);
      continue;
    }
    walk(c, linkable, anchor);
    out.push(c);
  }
  node.children = out;
}

function isMath(n: HNode) {
  const cls = n.properties?.className;
  return Array.isArray(cls) && cls.some((c) => typeof c === "string" && /katex|math/.test(c));
}
