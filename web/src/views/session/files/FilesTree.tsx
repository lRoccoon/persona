// The Files panel's tree view (#2439, Moshi's form): folders open in place under their parent, folders first, what Git
// ignores dimmed. Listings are fetched folder by folder when one opens, kept in a small cache (lib/files-tree.ts) and
// kept fresh while the panel shows them (lib/fs-live.ts). The open folders are remembered per session. Pictures,
// PDFs, videos and documents show the machine's thumbnail instead of their glyph (#2907, lib/file-thumbs.ts).
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api, ApiError, enc, errorText, isAbort } from "../../../lib/api";
import { t } from "../../../i18n";
import { entryPayload, ENTRY_DRAG_TYPE } from "../../../lib/entry-drag";
import { FILE_THUMB_FEATURE, markThumbFailed, thumbFailed, thumbSlots, thumbSrc } from "../../../lib/file-thumbs";
import { thumbable, type FsEntry, type FsListing, type GitStatus } from "../../../lib/files";
import { markFor } from "../../../lib/git-marks";
import { listingCache, sameTreePath, toggleExpanded, treePathKey, treeRows, visibleDirs, withExpanded, type Listed, type TreeRow } from "../../../lib/files-tree";
import { keepOpen, keptOpen } from "../../../lib/panel-memory";
import { hubHas, useStore } from "../../../lib/store";
import { useFsLive } from "../../../lib/use-fs-live";
import { Button, cx, Loading, Spinner } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { scrollBehavior } from "../../../ui/stream/motion";
import { RowCheck, rowClick, RowEnd, rowFrameProps, type OpTarget, type RowOps } from "./FileOps";
import { Empty, FileGlyph, GitBadge, GitDot } from "./parts";

export function FilesTree({
  mid,
  sid,
  cwd,
  root,
  reveal,
  activePath,
  showHidden,
  git,
  reloads,
  onOpenFile,
  onShowHidden,
  onRootGone,
  rowOps,
}: {
  mid: string;
  sid: string;
  cwd: string;
  /** The tree's top folder. */
  root: string;
  /** Folders to open so a path shows (the panel was opened at a path inside the root). */
  reveal: string[];
  /** Currently viewed file path, highlighted in the tree. */
  activePath?: string;
  showHidden: boolean;
  git: GitStatus | null;
  /** The panel's refresh button: every folder shown is listed again. */
  reloads: number;
  onOpenFile: (path: string) => void;
  onShowHidden: () => void;
  /** The top folder is not on the computer (404 not_found): the panel goes elsewhere instead of saying so. */
  onRootGone?: () => void;
  /** Selecting, a row's menu, where dropped files go (files/FileOps.tsx). */
  rowOps?: RowOps;
}) {
  const cache = useMemo(() => listingCache(mid, cwd), [mid, cwd]);
  const thumbs = useStore((s) => hubHas(s.features, FILE_THUMB_FEATURE));
  // the open folders are the session's, kept in this browser (lib/panel-memory.ts)
  const [open, setOpen] = useState<string[]>(() => withExpanded(keptOpen(mid, sid), reveal));
  useEffect(() => void keepOpen(mid, sid, open), [mid, sid, open]);
  useEffect(() => setOpen((o) => withExpanded(o, reveal)), [reveal]);

  // What was listed before shows at once; each folder is listed again once per mount (stale while revalidating).
  const [lists, setLists] = useState<Record<string, Listed>>(() => {
    const seed: Record<string, Listed> = {};
    for (const d of [root, ...open]) {
      const l = cache.get(d);
      if (l) seed[d] = { listing: l };
    }
    return seed;
  });
  const asked = useRef(new Set<string>());
  const rootGone = useRef({ root, onRootGone });
  useEffect(() => {
    rootGone.current = { root, onRootGone };
  });
  const aborts = useRef(new Set<AbortController>());
  const generation = useRef(new Map<string, number>());
  useEffect(() => {
    const live = aborts.current;
    return () => live.forEach((a) => a.abort());
  }, []);

  const fetchDir = useCallback(
    (dir: string) => {
      asked.current.add(dir);
      const n = (generation.current.get(dir) ?? 0) + 1;
      generation.current.set(dir, n);
      const ac = new AbortController();
      aborts.current.add(ac);
      api<FsListing>(`/machines/${enc(mid)}/fs?path=${enc(dir)}&cwd=${enc(cwd)}`, { signal: ac.signal })
        .then((l) => {
          if (generation.current.get(dir) !== n) return;
          cache.set(dir, l);
          setLists((m) => ({ ...m, [dir]: { listing: l } }));
        })
        .catch((e) => {
          if (isAbort(e) || generation.current.get(dir) !== n) return;
          const top = rootGone.current;
          if (top.onRootGone && dir === top.root && e instanceof ApiError && e.status === 404 && e.code === "not_found") top.onRootGone();
          else setLists((m) => ({ ...m, [dir]: { listing: m[dir]?.listing, error: errorText(e) } }));
        })
        .finally(() => aborts.current.delete(ac));
    },
    [mid, cwd, cache],
  );

  const openSet = useMemo(() => new Set(open), [open]);
  const at = useCallback((d: string) => lists[d], [lists]);
  const visible = useMemo(() => visibleDirs(root, openSet, at), [root, openSet, at]);
  const rows = useMemo(() => treeRows(root, openSet, at, showHidden), [root, openSet, at, showHidden]);

  // A folder that shows and was not listed in this mount is listed.
  useEffect(() => {
    for (const d of visible) if (!asked.current.has(d)) fetchDir(d);
  }, [visible, fetchDir]);

  const reloadAll = useCallback(() => visible.forEach(fetchDir), [visible, fetchDir]);
  const first = useRef(true);
  useEffect(() => {
    if (first.current) first.current = false;
    else reloadAll();
    // only the refresh button: `reloadAll` changes whenever a folder opens
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [reloads]);

  // The folders shown are watched; the ones that change are listed again (a folder closed meanwhile is not). The Git
  // half is the panel's (it holds the status the marks come from).
  useFsLive(mid, cwd, visible, false, (c) => {
    for (const d of c.dirs) if (visible.includes(d)) fetchDir(d);
  });

  const toggle = (dir: string) => setOpen((o) => toggleExpanded(o, dir));
  const treeRef = useRef<HTMLDivElement>(null);
  const lastScrolledPath = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (!activePath) {
      lastScrolledPath.current = undefined;
      return;
    }
    const key = treePathKey(activePath);
    if (lastScrolledPath.current === key) return;
    const el = treeRef.current?.querySelector<HTMLElement>('[data-active="true"]');
    if (!el) return;
    lastScrolledPath.current = key;
    el.scrollIntoView?.({ block: "nearest", behavior: scrollBehavior() });
  }, [activePath, rows]);

  const top = rows[0];
  if (top?.depth === 0 && top.kind === "loading") {
    return (
      <div className="flex h-40 items-center justify-center">
        <Loading label={t("files-tree.loading")} />
      </div>
    );
  }
  if (top?.depth === 0 && top.kind === "error") {
    return <Empty icon="folder" title={t("files-tree.openFailed")} detail={top.error} action={<Button icon="retry" onClick={() => fetchDir(root)}>{t("files-tree.retry")}</Button>} />;
  }
  if (top?.depth === 0 && top.kind === "empty") {
    const hiddenOnly = (lists[root]?.listing?.entries?.length ?? 0) > 0;
    return <Empty icon="folder" title={hiddenOnly ? t("files-tree.hiddenOnly") : t("files-tree.emptyFolder")} action={hiddenOnly ? <Button onClick={onShowHidden}>{t("files-tree.showHidden")}</Button> : undefined} />;
  }

  return (
    <div ref={treeRef} role="tree" aria-label={t("files-tree.tree")} className="px-1.5 py-1" style={{ animation: "fade-in 160ms ease-out both" }}>
      {rows.map((r) => (
        <Row key={r.key} r={r} mid={mid} cwd={cwd} thumbs={thumbs} git={git} active={r.kind === "entry" && !r.entry.dir && sameTreePath(activePath, r.path)} onToggle={toggle} onOpenFile={onOpenFile} onRetry={fetchDir} ops={rowOps} />
      ))}
    </div>
  );
}

/** Where a row's content starts: 8px inset plus 12px per depth level (shared with ChangesPanel). */
const indent = (depth: number, extra = 0) => ({ paddingLeft: `${8 + depth * 12 + extra}px` });

function Row({
  r,
  mid,
  cwd,
  thumbs,
  git,
  active,
  onToggle,
  onOpenFile,
  onRetry,
  ops,
}: {
  r: TreeRow;
  mid: string;
  cwd: string;
  /** The hub can ask the machine for thumbnails (`file_thumb`). */
  thumbs: boolean;
  git: GitStatus | null;
  active: boolean;
  onToggle: (dir: string) => void;
  onOpenFile: (path: string) => void;
  onRetry: (dir: string) => void;
  ops?: RowOps;
}) {
  if (r.kind === "loading") {
    return (
      <div role="none" style={indent(r.depth, 28)} className="flex h-7 items-center gap-2 text-[12px] text-ink-3">
        <Spinner />
        {t("files-tree.loading")}
      </div>
    );
  }
  if (r.kind === "empty") {
    return (
      <div role="none" style={indent(r.depth, 28)} className="flex h-7 items-center text-[12px] text-ink-3">
        {t("files-tree.emptyFolder")}
      </div>
    );
  }
  if (r.kind === "more") {
    return (
      <div role="none" style={indent(r.depth, 28)} className="py-1.5 text-[11.5px] text-ink-3">
        {t("files-tree.tooMany")}
      </div>
    );
  }
  if (r.kind === "error") {
    return (
      <div role="none" style={indent(r.depth, 28)} className="flex min-h-7 items-center gap-2 pr-3 text-[12px] text-ink-3">
        <span className="min-w-0 flex-1 truncate" title={r.error}>
          {t("files-tree.openFailedInline", { error: r.error })}
        </span>
        <Button onClick={() => onRetry(r.path)}>{t("files-tree.retry")}</Button>
      </div>
    );
  }
  const e = r.entry;
  // a lookup in the status's index, not a scan of every changed file per row (lib/git-marks.ts)
  const mark = markFor(git, r.path, e.dir);
  const hidden = e.name.startsWith(".");
  const x: OpTarget = { path: r.path, name: e.name, dir: e.dir };
  const open = () => (e.dir ? onToggle(r.path) : onOpenFile(r.path));
  const picked = ops?.selecting && ops.isSelected(r.path);
  return (
    <div
      {...rowFrameProps(ops, x, open)}
      role="treeitem"
      aria-level={r.depth + 1}
      aria-expanded={e.dir ? r.expanded : undefined}
      aria-selected={ops?.selecting ? ops.isSelected(r.path) : active || undefined}
      data-active={active ? "true" : undefined}
      className={cx(
        "group/row relative flex h-7 items-center rounded-md transition-colors hover:bg-hover [@media(pointer:coarse)]:min-h-11",
        (active || picked) && "bg-hover-2 font-medium text-ink",
      )}
      // dragged into a terminal or the chat box it becomes `@path ` (lib/entry-drag.ts)
      draggable
      onDragStart={(ev) => {
        ev.dataTransfer.setData(ENTRY_DRAG_TYPE, entryPayload({ mid, path: r.path, dir: e.dir }));
        ev.dataTransfer.effectAllowed = "copy";
      }}
    >
      <RowCheck ops={ops} x={x} />
      <button
        type="button"
        onClick={rowClick(ops, x, open)}
        style={indent(r.depth)}
        className="flex h-full min-w-0 flex-1 items-center gap-1.5 pr-2 text-left text-tree-row"
        title={e.ignored ? t("files-tree.gitIgnored", { path: r.path }) : r.path}
      >
        {e.dir ? <Icon name={r.expanded ? "chevron" : "chevronRight"} size={12} stroke={2.2} className="shrink-0 text-ink-3" /> : <span aria-hidden className="size-3 shrink-0" />}
        <span className={cx("flex shrink-0", e.ignored && "opacity-50")}>
          {thumbs && !e.dir && thumbable(e.name, e.size) ? <ThumbGlyph mid={mid} cwd={cwd} path={r.path} entry={e} /> : <FileGlyph name={e.name} dir={e.dir} size={14} />}
        </span>
        <span className={cx("truncate", active || picked ? "font-medium text-ink" : e.ignored ? "text-ink-3" : hidden ? "text-ink-2" : "text-ink")}>{e.name}</span>
        {e.symlink && <Icon name="link" size={11} className="shrink-0 text-ink-3" />}
        <span className="flex-1" />
        {mark && (e.dir ? <GitDot letter={mark} /> : <GitBadge letter={mark} />)}
      </button>
      <RowEnd ops={ops} x={x} open={open} />
    </div>
  );
}

/** A row's thumbnail: 64px from the machine (sharp at 3x), drawn a little larger than the glyph without moving the
 *  name. The glyph shows until the picture has loaded, and stays when the machine cannot draw one. */
const THUMB_PX = 64;

function ThumbGlyph({ mid, cwd, path, entry }: { mid: string; cwd: string; path: string; entry: FsEntry }) {
  const src = thumbSrc(mid, path, cwd, THUMB_PX, entry.size, entry.mtime);
  const box = useRef<HTMLSpanElement>(null);
  const [asked, setAsked] = useState(false);
  const [loaded, setLoaded] = useState(false);
  const [failed, setFailed] = useState(() => thumbFailed(src));
  const give = useRef<(() => void) | null>(null);
  useEffect(() => {
    setAsked(false);
    setLoaded(false);
    setFailed(thumbFailed(src));
    if (thumbFailed(src)) return;
    // asked once the row is near the panel's visible part, then in turn with the other rows
    const ask = () => {
      give.current = thumbSlots.take(() => setAsked(true));
    };
    const el = box.current;
    let io: IntersectionObserver | undefined;
    if (!el || typeof IntersectionObserver === "undefined") ask();
    else {
      io = new IntersectionObserver(
        (es) => {
          if (!es.some((x) => x.isIntersecting)) return;
          io?.disconnect();
          ask();
        },
        { rootMargin: "200px 0px" },
      );
      io.observe(el);
    }
    return () => {
      io?.disconnect();
      give.current?.();
      give.current = null;
    };
  }, [src]);
  const finish = (ok: boolean) => {
    give.current?.();
    give.current = null;
    if (ok) setLoaded(true);
    else {
      markThumbFailed(src);
      setFailed(true);
    }
  };
  return (
    <span ref={box} className="relative flex size-4 shrink-0 items-center justify-center" data-file-thumb={loaded ? "shown" : failed ? "failed" : "waiting"}>
      <span className={cx("flex transition-opacity duration-150", loaded && "opacity-0")}>
        <FileGlyph name={entry.name} />
      </span>
      {asked && !failed && (
        <img
          src={src}
          alt=""
          decoding="async"
          draggable={false}
          onLoad={() => finish(true)}
          onError={() => finish(false)}
          className={cx("absolute -inset-0.5 size-5 max-w-none rounded-[5px] bg-field object-cover shadow-hairline transition-opacity duration-150", loaded ? "opacity-100" : "opacity-0")}
        />
      )}
    </span>
  );
}
