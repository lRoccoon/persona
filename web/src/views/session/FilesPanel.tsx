import { storedValue, storeValue } from "../../lib/compatibility";
// A folder of a computer (docs/apple/ios.md "Information architecture", iOS FilesPane): it starts at the session's folder
// (or `path`; the computer page: the home) and goes anywhere (#5827): Back, Forward, Up and the home beside a path bar that
// names every folder from the home or "/", Find for names under the folder shown, Info for an item's details and a
// symlink's target. Folders first with size, time and Git marks; hidden files off unless asked for. A file opens in the
// viewer inside the panel (back returns to the list where it was). On a wide screen the folder opens in place as a tree
// instead (files/FilesTree.tsx, Moshi's form; the menu switches back); either view refreshes itself while shown
// (lib/fs-live.ts). Both views change files too (files/FileOps.tsx, #4883): files dropped or chosen upload into the
// folder, and a row's menu (right click, its ⋯) downloads, renames, moves or moves it to the trash; "Select" picks several
// for one of those. Folders outside the home are read-only.
import { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import { api, ApiError, enc, errorText, isAbort } from "../../lib/api";
import { t } from "../../i18n";
import type { MarkdownAnchor } from "../../lib/comments";
import { FILES_TREE_WIDTH_KEY, TREE_PANE_DEFAULT, TREE_PANE_MAX, TREE_PANE_MIN, TREE_PANE_VIEWER_MIN } from "../../lib/layout";
import { entryPayload, ENTRY_DRAG_TYPE } from "../../lib/entry-drag";
import { aheadBehind, dirName, fileName, gitMark, isImagePath, joinPath, type FsEntry, type FsListing, type GitStatus } from "../../lib/files";
import { revealDirs } from "../../lib/files-tree";
import { historyBack, historyForward, historyGo, parentPath, pathSegments, writableHere, type FilesHistory } from "../../lib/files-nav";
import { hitFolder, hitName, nameEntries, searchNames, type NameHit } from "../../lib/files-find-name";
import { bytes, shortPath } from "../../lib/format";
import { When } from "../../ui/When";
import { openPanel, useSidePanelBack } from "../../lib/panel";
import { navigate } from "../../lib/router";
import { notePlace } from "../../lib/panel-memory";
import { FILE_MKDIR_FEATURE, FILE_WRITE_FEATURE } from "../../lib/file-ops";

/** New terminals take a folder (#5832). */
const PANE_CWD_FEATURE = "pane_cwd";
/** Whether the tree shows beside an open file on a wide panel ("1" / "0"; none: shown). */
export const WORKBENCH_TREE_KEY = "persona.files.workbenchTree";
/** A folder or file the computer says is not there (404 not_found, #18227). */
const gone = (e: unknown) => e instanceof ApiError && e.status === 404 && e.code === "not_found";
import { hubHas, useStore } from "../../lib/store";
import { useFsLive } from "../../lib/use-fs-live";
import { NARROW, useMedia } from "../../lib/viewport";
import { Button, copyText, cx, IconButton, Loading, Menu, toast, useMenu } from "../../ui/atoms";
import type { MenuAt, MenuItem } from "../../ui/menu-model";
import { Icon } from "../../ui/icons";
import { SearchField } from "../../ui/SearchField";
import { scrollBehavior } from "../../ui/stream/motion";
import { PanelHeader } from "../../ui/PanelHeader";
import { TreePaneSplitter, useResizableTreeWidth } from "../../ui/TreePaneSplitter";
import { HeaderActions, type HeaderAction } from "../../ui/HeaderActions";
import { FileInfoDialog } from "./files/FileInfo";
import { FILE_CHMOD_FEATURE, PermissionsDialog } from "./files/Permissions";
import { NewItemDialog, type NewKind } from "./files/NewItem";
import { FileView } from "./files/FileView";
import { DropHint, dragHasFiles, RowCheck, rowClick, RowEnd, rowFrameProps, SelectionBar, useFileOps, type OpTarget, type RowOps } from "./files/FileOps";
import { FilesTree } from "./files/FilesTree";
import { Empty, FileGlyph, GitDot, GitBadge, useStoredFlag } from "./files/parts";

type Listed = { at: string; listing?: FsListing; error?: string };
type OpenFile = { path: string; line?: number; to?: number; markdown?: MarkdownAnchor };

const NON_TEXT_INPUT = new Set(["checkbox", "radio", "button", "submit", "reset", "range", "file", "image", "color"]);

function isTextField(target: EventTarget | null): boolean {
  if (!(target instanceof Element)) return false;
  if (target instanceof HTMLInputElement) return !NON_TEXT_INPUT.has(target.type);
  if (target.closest("textarea, select")) return true;
  const ce = target.closest("[contenteditable]");
  return ce ? ce.getAttribute("contenteditable") !== "false" : Boolean((target as HTMLElement).isContentEditable);
}

export function FilesPanel({
  mid,
  sid,
  cwd,
  path,
  file,
  line,
  to,
  markdown,
  readOnly,
  highlight: marked,
  kept,
  onShowInFolder,
  onBrowse,
  onClose,
}: {
  mid: string;
  sid: string;
  cwd: string;
  path?: string;
  file?: string;
  line?: number;
  to?: number;
  markdown?: MarkdownAnchor;
  readOnly?: boolean;
  highlight?: string;
  /** `path` and `file` came back with the panel (lib/panel-memory.ts): one gone since falls back quietly, the file to
   *  its folder and the folder to the session's (#25359). */
  kept?: boolean;
  onShowInFolder?: (path: string) => void;
  onBrowse?: (path: string) => void;
  onClose: () => void;
}) {
  const backToPanel = useSidePanelBack();
  // Where it starts: `path` (a folder to open at) or the session's folder; Back / Forward walk what was shown since.
  const startDir = path || cwd;
  const [history, setHistory] = useState<FilesHistory>({ current: startDir, back: [], forward: [] });
  useEffect(() => setHistory({ current: startDir, back: [], forward: [] }), [startDir]);
  const dir = history.current;
  const go = useCallback((p: string) => onBrowse ? onBrowse(p) : setHistory((h) => historyGo(h, p)), [onBrowse]);
  const machine = useStore((s) => s.machines.find((m) => m.id === mid));
  const home = machine?.home;
  const [highlight, setHighlight] = useState(marked);
  useEffect(() => setHighlight(marked), [marked]); // the same panel asked to mark another file (Show in Files again)
  useEffect(() => {
    if (!highlight) return;
    const tm = setTimeout(() => setHighlight(undefined), 2500);
    return () => clearTimeout(tm);
  }, [highlight]);

  const [showHidden, setShowHidden] = useStoredFlag("persona.files.showHidden", false);
  // The tree is the wide screens' view, the drill-in the narrow ones'; the menu's choice wins over both.
  const narrow = useMedia(NARROW);
  const [viewPref, setViewPref] = useState<"tree" | "drill" | null>(() => {
    const v = storedValue("persona.files.view");
    return v === "tree" || v === "drill" ? v : null;
  });
  const tree = (viewPref ?? (narrow ? "drill" : "tree")) === "tree";
  const chooseView = (v: "tree" | "drill") => {
    storeValue("persona.files.view", v);
    setViewPref(v);
  };
  const [listed, setListed] = useState<Record<string, Listed>>({});
  const [reloads, setReloads] = useState(0);
  const [dirTick, setDirTick] = useState(0); // the folder shown changed on the computer (drill-in view)
  const [gitTick, setGitTick] = useState(0); // the folder's Git status did
  const [git, setGit] = useState<GitStatus | null>(null);
  const [open, setOpen] = useState<OpenFile[]>(file ? [{ path: file, line, to, markdown }] : []); // files opened in the workbench, newest last
  const [treePref, setTreePref] = useState<boolean | null>(null);
  // whether the tree shows beside a file on a wide panel, as last chosen there (kept in this browser, #25359); a narrow
  // panel's tree covers the file, so it starts hidden there whatever was chosen
  const [treeKept, setTreeKept] = useState<boolean | null>(() => {
    const v = storedValue(WORKBENCH_TREE_KEY);
    return v === "1" ? true : v === "0" ? false : null;
  });
  // Opening a picture starts with the tree hidden. Expanding it for that picture leaves the regular file preference intact.
  const [imageWithTree, setImageWithTree] = useState<OpenFile | null>(null);
  const splitContainerRef = useRef<HTMLDivElement>(null);
  const [panelWidth, setPanelWidth] = useState<number | null>(null);
  useLayoutEffect(() => {
    const el = splitContainerRef.current;
    if (!el) return;
    const measure = () => {
      const w = el.getBoundingClientRect().width;
      if (w > 0) setPanelWidth(w);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);
  const compact = narrow || (panelWidth !== null && panelWidth < TREE_PANE_DEFAULT + TREE_PANE_VIEWER_MIN);
  // where it is, kept when the page leaves the session so coming back opens it here again (#5150)
  useEffect(() => notePlace({ mid, sid, cwd }, { path: dir === cwd ? undefined : dir, file: open.at(-1)?.path }), [mid, sid, cwd, dir, open]);
  const newMenu = useMenu();
  const features = useStore((s) => s.features);
  const [newKind, setNewKind] = useState<NewKind | null>(null);
  const [info, setInfo] = useState<{ path: string; entry?: FsEntry } | null>(null);
  const [perm, setPerm] = useState<{ path: string; mode?: number } | null>(null);
  const [query, setQuery] = useState("");
  useEffect(() => setQuery(""), [dir]);

  const [selection, setSelection] = useState<{ scope: object; items: Map<string, OpTarget> } | null>(null);
  const [rowMenu, setRowMenu] = useState<{ scope: object; x: OpTarget; at: MenuAt; open: () => void } | null>(null);
  const [dropDir, setDropDir] = useState<string | null>(null);
  const endSelect = useCallback(() => setSelection(null), []);
  useEffect(() => endSelect(), [dir, tree, endSelect]); // a selection is of the folder shown
  // Changing files: what changed is listed again (the live watch would too, a moment later), and a selection is done.
  const ops = useFileOps({
    mid,
    cwd,
    path: dir,
    workspace: JSON.stringify([startDir, path]),
    onChanged: () => {
      setReloads((n) => n + 1);
      endSelect();
    },
  });
  const selecting = selection?.scope === ops.scope;
  const selected = selecting ? selection.items : new Map<string, OpTarget>();
  const rowOps: RowOps = {
    selecting,
    isSelected: (p) => selected.has(p),
    toggle: (x) => {
      setSelection((before) => {
        const n = new Map(before?.scope === ops.scope ? before.items : []);
        if (n.has(x.path)) n.delete(x.path);
        else n.set(x.path, x);
        return { scope: ops.scope, items: n };
      });
    },
    menu: (x, at, open) => setRowMenu({ scope: ops.scope, x, at, open }),
  };
  const onSelectEscape = useCallback((e: { key: string; defaultPrevented: boolean; isComposing?: boolean; keyCode?: number; target: EventTarget | null; preventDefault(): void; stopPropagation(): void }) => {
    if (!selecting || e.key !== "Escape" || e.defaultPrevented || e.isComposing || e.keyCode === 229) return;
    const panel = splitContainerRef.current?.closest("[data-side-panel]");
    if (panel && getComputedStyle(panel).display === "none") return;
    if ([...document.querySelectorAll("[role=dialog],[role=menu],[role=alertdialog]")].some((el) => !el.closest("[data-closing],[inert]"))) return;
    if (isTextField(e.target)) return;
    e.preventDefault();
    e.stopPropagation();
    endSelect();
  }, [selecting, endSelect]);
  useEffect(() => {
    if (!selecting) return;
    addEventListener("keydown", onSelectEscape);
    return () => removeEventListener("keydown", onSelectEscape);
  }, [selecting, onSelectEscape]);

  const viewing = open[open.length - 1];
  const viewingImage = Boolean(viewing && isImagePath(viewing.path));
  const workbenchTreePref = viewingImage ? imageWithTree === viewing : (treePref ?? (compact ? null : treeKept));
  const setWorkbenchTree = (expanded: boolean) => {
    if (viewingImage) setImageWithTree(expanded ? viewing : null);
    else {
      setTreePref(expanded);
      if (!compact) {
        setTreeKept(expanded);
        try {
          storeValue(WORKBENCH_TREE_KEY, expanded ? "1" : "0");
        } catch {
          // storage refused: chosen for this panel only
        }
      }
    }
  };
  // a kept folder gone since: the session's folder instead
  const keptStart = kept && path && path !== cwd ? path : undefined;
  const startGone = useCallback(() => {
    if (keptStart) setHistory((h) => (h.current === keptStart ? { current: cwd, back: [], forward: [] } : h));
  }, [keptStart, cwd]);
  const treeRoot = dir === "~" && home ? home : dir.startsWith("~/") && home ? home + dir.slice(1) : dir;
  const reveal = useMemo(() => revealDirs(treeRoot, viewing?.path), [treeRoot, viewing?.path]);

  useEffect(() => {
    if (readOnly || !dir || tree) return;
    const ac = new AbortController();
    api<FsListing>(`/machines/${enc(mid)}/fs?path=${enc(dir)}&cwd=${enc(cwd)}`, { signal: ac.signal })
      .then((l) => setListed((m) => ({ ...m, [dir]: { at: dir, listing: l } })))
      .catch((e) => {
        if (isAbort(e)) return;
        if (gone(e) && dir === keptStart) startGone();
        else setListed((m) => ({ ...m, [dir]: { at: dir, listing: m[dir]?.listing, error: errorText(e) } }));
      });
    return () => ac.abort();
  }, [mid, cwd, dir, reloads, dirTick, tree, readOnly, keptStart, startGone]);

  useEffect(() => {
    if (readOnly || !cwd) return;
    const ac = new AbortController();
    api<GitStatus>(`/machines/${enc(mid)}/git/status?cwd=${enc(cwd)}`, { signal: ac.signal })
      .then(setGit)
      .catch(() => {}); // marks are extra: without Git the list is the same
    return () => ac.abort();
  }, [mid, cwd, reloads, gitTick, readOnly]);

  // The drill-in view watches the folder it shows (kept live even while a file is open); the tree watches the ones it has open (FilesTree). Both want Git.
  useFsLive(mid, cwd, readOnly || tree || !dir ? [] : [dir], !readOnly, (c) => {
    if (c.git) setGitTick((n) => n + 1);
    if (!readOnly && !tree && dir && c.dirs.includes(dir)) setDirTick((n) => n + 1);
  });

  const here = listed[dir];
  // The folder as the computer names it (absolute) once listed; the home for "~" before that.
  const shown = here?.listing?.path ?? treeRoot;
  const sessionFolder = cwd.startsWith("/") ? cwd.replace(/\/+$/, "") || "/" : null;
  const writable = !readOnly && writableHere(shown, home);
  // permissions (#5831): where the computer takes changes, not on Windows
  const canChmod = writable && hubHas(features, FILE_CHMOD_FEATURE) && machine?.os?.toLowerCase() !== "windows";
  // Open Terminal Here (#5832): a new tab on the computer in that folder, in the session's workspace when it has one
  const canTerminal = hubHas(features, PANE_CWD_FEATURE);
  // A runtime engine's session (Paseo's) names a workspace of its own, with no terminal. It goes all the same, as iOS
  // sends it: the node then opens the tab in the terminal engine's workspace that holds the folder, where without it the
  // computer's first workspace took the tab (#8135, docs/integrations/paseo.md).
  const workspace = useStore((s) => s.sessions[mid]?.find((y) => y.session_id === sid)?.workspace_id || undefined);
  const openTerminal = async (folder: string) => {
    try {
      const r = await api<{ terminal: string }>(`/machines/${enc(mid)}/panes`, { method: "POST", json: { cwd: folder, ...(workspace ? { workspace_id: workspace } : {}) } });
      navigate({ name: "terminal", mid, id: r.terminal, view: "terminals" });
    } catch (e) {
      toast(t("files-nav.terminal_failed", { error: errorText(e) }), "error");
    }
  };
  // A broken link says what it says (Info); a folder opens; a file opens in the viewer.
  const enter = (e: FsEntry) => (e.link_broken ? setInfo({ path: joinPath(shown, e.name), entry: e }) : e.dir ? go(joinPath(shown, e.name)) : setOpen([{ path: joinPath(shown, e.name) }]));
  // Switching files from the workbench tree updates the viewer in place; on compact panels, collapse the overlay tree.
  const selectFile = useCallback(
    (p: string) => {
      setOpen([{ path: p }]);
      if (compact && !isImagePath(p)) setTreePref(false);
    },
    [compact],
  );

  // A path the viewer links to: a folder already listed opens in the list, anything else in the viewer.
  const openPath = (p: string) => {
    if (listed[p]?.listing) {
      setOpen([]);
      go(p);
    } else setOpen((o) => [...o, { path: p }]);
  };
  // The viewer's Show in Files: back to the list, at the file's folder, the file marked.
  const showInFolder = (p: string) => {
    setOpen([]);
    go(dirName(p) || "/");
    setHighlight(fileName(p));
  };
  const goTo = (p: string, isDir: boolean) => (isDir ? go(p) : showInFolder(p));

  const entries = (here?.listing?.entries ?? []).filter((e) => showHidden || !e.name.startsWith("."));
  const changes = git?.is_repo ? git.files.length : 0;
  const sync = aheadBehind(git);
  // a file the panel came back with is one opened from the list: Back returns to it
  const canGoBackInViewer = open.length > 1 || ((!file || kept) && open.length > 0);
  const canShowTree = Boolean(dir && !readOnly);
  const showWorkbenchTree = Boolean(viewing && canShowTree && (workbenchTreePref ?? !compact) && (tree || compact || workbenchTreePref === true));
  const splitWorkbench = Boolean(showWorkbenchTree && !compact);
  const overlayTree = Boolean(showWorkbenchTree && compact);
  const showBrowserPane = !viewing || showWorkbenchTree;
  const treePaneId = useId();
  const treePane = useResizableTreeWidth({
    storageKey: FILES_TREE_WIDTH_KEY,
    defaultWidth: TREE_PANE_DEFAULT,
    minWidth: TREE_PANE_MIN,
    maxWidth: TREE_PANE_MAX,
    minViewerWidth: TREE_PANE_VIEWER_MIN,
    containerRef: splitContainerRef,
    observeKey: splitWorkbench,
  });
  // where an upload goes when no folder row is meant: the folder shown (the tree's root)
  const here_dir = writable ? dir : "";
  const finding = query.trim() !== "";
  const newItems: MenuItem[] = here_dir ? [
    ...(hubHas(features, FILE_MKDIR_FEATURE) ? [{ key: "folder", label: t("files-new.new_folder"), icon: "folder" as const, onSelect: () => setNewKind("folder") }] : []),
    ...(hubHas(features, FILE_WRITE_FEATURE) ? [{ key: "text", label: t("files-new.new_text"), icon: "file" as const, onSelect: () => setNewKind("text") }] : []),
  ] : [];
  const uploadItem: MenuItem | undefined = ops.canUpload && here_dir
    ? { key: "upload", label: t("files-ops.upload"), icon: "upload", onSelect: () => ops.choose(here_dir) }
    : undefined;
  const fileActions = [...(showWorkbenchTree ? newItems : []), ...(uploadItem ? [uploadItem] : [])];
  const gitLabel = (changes ? t("session-filespanel.git_changes", { count: changes }) : "Git") + (sync ? ` ${sync}` : "");
  const gitDetails = showWorkbenchTree && "hidden @3xs/file-tree:inline-block";
  const openGit = () => openPanel({ kind: "git", mid, sid, cwd });
  // the header's buttons fold into ⋯ from the end when the panel or the tree is too narrow (ui/HeaderActions.tsx)
  const gitAction: HeaderAction = {
    key: "git",
    node: (
      <button
        type="button"
        title={showWorkbenchTree ? gitLabel : "Git"}
        aria-label={gitLabel}
        onClick={openGit}
        className="flex h-7 shrink-0 items-center gap-1.5 rounded-[8px] px-2 text-xs font-medium whitespace-nowrap text-ink-2 transition-colors hover:bg-hover hover:text-ink"
      >
        <Icon name="git" size={14} className="shrink-0" />
        <span className="shrink-0">Git</span>
        {sync && <span className={cx("text-xs text-ink-3 tabular-nums", gitDetails)}>{sync}</span>}
        {changes > 0 && <span className={cx("rounded-full bg-field px-1.5 text-xs text-ink-2 tabular-nums", gitDetails)}>{changes}</span>}
      </button>
    ),
    menu: [{ key: "git", label: "Git", icon: "git", hint: [sync, changes > 0 ? String(changes) : ""].filter(Boolean).join(" ") || undefined, onSelect: openGit }],
  };
  const moreItems: MenuItem[] = [
    ...(showWorkbenchTree && canGoBackInViewer && backToPanel ? [{ key: "back", label: t("sidepanel.back"), icon: "arrowLeft" as const, onSelect: backToPanel }] : []),
    { key: "tree", label: t("files-tree.treeView"), checked: tree, onSelect: () => chooseView(tree ? "drill" : "tree") },
    { key: "hidden", label: t("session-filespanel.show_hidden"), checked: showHidden, onSelect: () => setShowHidden(!showHidden) },
    ...(canTerminal ? [{ key: "terminal", label: t("files-nav.open_terminal"), icon: "terminal" as const, onSelect: () => void openTerminal(shown) }] : []),
    { key: "info", label: t("files-info.info"), icon: "info", onSelect: () => setInfo({ path: shown }) },
    { key: "copy", label: t("session-filespanel.copy_path"), icon: "copy", onSelect: () => copyText(shown) },
    ...(sessionFolder && shown !== sessionFolder ? [{ key: "session", label: t("files-nav.session_folder"), icon: "folder" as const, onSelect: () => go(sessionFolder) }] : []),
    { key: "reload", label: t("session-filespanel.reload"), icon: "retry", onSelect: () => setReloads((n) => n + 1) },
    ...fileActions.map((item, index) => ({ ...item, divider: index === 0 })),
    { key: "select", label: t("files-ops.select"), checked: selecting, divider: fileActions.length === 0, onSelect: () => (selecting ? endSelect() : setSelection({ scope: ops.scope, items: new Map() })) },
  ];

  return (
    <div
      ref={splitContainerRef}
      data-files-panel
      data-testid={viewing ? "file-workbench" : undefined}
      onKeyDown={(e) => onSelectEscape({
        key: e.key,
        defaultPrevented: e.defaultPrevented,
        isComposing: e.nativeEvent.isComposing,
        keyCode: e.nativeEvent.keyCode,
        target: e.target,
        preventDefault: () => e.preventDefault(),
        stopPropagation: () => e.stopPropagation(),
      })}
      className={cx("relative flex min-h-0 flex-1 overflow-hidden", splitWorkbench ? "flex-row" : "flex-col")}
    >
      {overlayTree && <div className="absolute inset-0 z-10 bg-black/20" onClick={() => setWorkbenchTree(false)} />}
      {showBrowserPane && (
      <div
        id={treePaneId}
        data-testid={showWorkbenchTree ? "file-workbench-tree" : undefined}
        className={cx(
          "flex min-h-0 flex-col",
          showWorkbenchTree && "@container/file-tree",
          splitWorkbench
            ? "shrink-0 w-(--files-tree-w)"
            : overlayTree
              ? "absolute inset-y-0 left-0 z-20 w-[236px] shrink-0 border-r border-line bg-page shadow-overlay"
              : "flex-1",
        )}
        style={splitWorkbench ? ({ "--files-tree-w": `${treePane.width}px` } as React.CSSProperties) : undefined}
      >
        {showWorkbenchTree ? (
          <header className="flex h-14 shrink-0 items-center gap-1 border-b border-line px-3">
            <span className="min-w-0 flex-1 truncate text-label font-semibold text-ink" data-header-title>{t("session-filespanel.title")}</span>
            <HeaderActions items={[gitAction]} menu={moreItems} label={t("session-filespanel.more")} />
            {overlayTree && <IconButton icon="x" label={t("files-tree.hideTree")} onClick={() => setWorkbenchTree(false)} />}
          </header>
        ) : (
          <PanelHeader
            icon="folder"
            title={t("session-filespanel.title")}
            subtitle={shortPath(shown)}
            onClose={onClose}
            actions={
              <HeaderActions
                items={[
                  gitAction,
                  ...(newItems.length > 0 ? [{ key: "new", node: <IconButton icon="plus" label={t("files-new.new")} onClick={newMenu.open} active={Boolean(newMenu.anchor)} />, menu: newItems }] : []),
                  ...(uploadItem ? [{ key: "upload", node: <IconButton icon="upload" label={uploadItem.label} onClick={() => ops.choose(here_dir)} />, menu: [uploadItem] }] : []),
                ]}
                menu={moreItems}
                label={t("session-filespanel.more")}
              />
            }
          />
        )}
        {newMenu.anchor && (
          <Menu
            anchor={newMenu.anchor}
            onClose={newMenu.close}
            align="right"
            items={[
              ...newItems,
              ...(uploadItem ? [{ ...uploadItem, divider: true }] : []),
            ]}
          />
        )}
        {selecting && <SelectionBar ops={ops} selected={[...selected.values()]} onClear={endSelect} />}
        <PathBar
          shown={shown}
          home={home}
          session={sessionFolder}
          writable={writable || !here?.listing}
          stacked={showWorkbenchTree}
          history={history}
          onBack={() => setHistory(historyBack)}
          onForward={() => setHistory(historyForward)}
          go={go}
        />
        <FindField folder={fileName(shown) || shown} value={query} onChange={setQuery} />
        <div
          className="relative flex min-h-0 flex-1 flex-col"
          // files from the computer upload into the folder under the pointer (a folder row, else the one shown)
          onDragOver={(e) => {
            if (!ops.canUpload || !here_dir || !dragHasFiles(e)) return;
            e.preventDefault();
            e.dataTransfer.dropEffect = "copy";
            const over = (e.target as HTMLElement).closest<HTMLElement>("[data-drop-dir]")?.dataset.dropDir;
            setDropDir(over ?? here_dir);
          }}
          onDragLeave={(e) => !e.currentTarget.contains(e.relatedTarget as Node | null) && setDropDir(null)}
          onDrop={(e) => {
            if (!dropDir) return;
            e.preventDefault();
            ops.upload(Array.from(e.dataTransfer.files), dropDir);
            setDropDir(null);
          }}
        >
        {dropDir && <DropHint dir={dropDir} />}
        <div className="scrollbar-thin flex min-h-0 flex-1 flex-col overflow-y-auto" key={finding ? "find" : tree || showWorkbenchTree ? `tree:${treeRoot}` : dir}>
          {finding ? (
            <FindResults mid={mid} dir={shown} query={query} onOpen={(hit) => (hit.dir ? go(joinPath(shown, hit.path)) : setOpen([{ path: joinPath(shown, hit.path) }]))} />
          ) : tree || showWorkbenchTree ? (
            treeRoot ? (
              <FilesTree
                mid={mid}
                sid={sid}
                cwd={cwd}
                root={treeRoot}
                reveal={reveal}
                activePath={viewing?.path}
                showHidden={showHidden}
                git={git}
                reloads={reloads}
                onOpenFile={selectFile}
                onShowHidden={() => setShowHidden(true)}
                onRootGone={keptStart && dir === keptStart ? startGone : undefined}
                rowOps={readOnly ? undefined : rowOps}
              />
            ) : (
              <Empty icon="folder" title={t("session-filespanel.no_dir")} />
            )
          ) : here?.listing ? (
            <div className="py-1" style={{ animation: "fade-in 160ms ease-out both" }}>
              {entries.length === 0 && (
                <Empty
                  icon="folder"
                  title={here.listing.entries.length ? t("session-filespanel.only_hidden") : t("session-filespanel.empty_folder")}
                  action={here.listing.entries.length ? <Button onClick={() => setShowHidden(true)}>{t("session-filespanel.show_hidden")}</Button> : undefined}
                />
              )}
              {entries.map((e) => (
                <EntryRow key={e.name} mid={mid} e={e} full={joinPath(shown, e.name)} mark={gitMark(git, joinPath(shown, e.name), e.dir)} marked={highlight === e.name} onOpen={() => enter(e)} ops={rowOps} />
              ))}
              {here.listing.truncated && <p className="px-4 py-2 text-[11.5px] text-ink-3">{t("session-filespanel.truncated")}</p>}
            </div>
          ) : here?.error ? (
            <Empty icon="folder" title={t("session-filespanel.open_failed")} detail={here.error} action={<Button icon="retry" onClick={() => setReloads((n) => n + 1)}>{t("session-filespanel.retry")}</Button>} />
          ) : !dir ? (
            <Empty icon="folder" title={t("session-filespanel.no_dir")} />
          ) : (
            <div className="flex h-40 items-center justify-center">
              <Loading label={t("session-filespanel.reading")} />
            </div>
          )}
        </div>
        </div>
      </div>
      )}
      {rowMenu?.scope === ops.scope && (
        <Menu
          items={beforeTrash(ops.rowItems(rowMenu.x, rowMenu.open), [
            { key: "info", label: t("files-info.info"), icon: "info", divider: true, onSelect: () => setInfo({ path: rowMenu.x.path }) },
            ...(canChmod ? [{ key: "perm", label: t("files-perm.menu"), icon: "shield" as const, onSelect: () => setPerm({ path: rowMenu.x.path }) }] : []),
            ...(canTerminal && rowMenu.x.dir ? [{ key: "terminal", label: t("files-nav.open_terminal"), icon: "terminal" as const, onSelect: () => void openTerminal(rowMenu.x.path) }] : []),
          ])}
          anchor={rowMenu.at.anchor ?? null}
          point={rowMenu.at.point}
          onClose={() => setRowMenu((current) => current === rowMenu ? null : current)}
          align="right"
        />
      )}
      {ops.ui}
      {newKind && (
        <NewItemDialog
          mid={mid}
          cwd={cwd}
          dir={shown}
          folderName={fileName(shown) || shown}
          kind={newKind}
          onClose={() => setNewKind(null)}
          onMade={(p, kind) => {
            setReloads((n) => n + 1);
            setHighlight(fileName(p));
            if (kind === "text") setOpen([{ path: p }]);
          }}
        />
      )}
      {info && (
        <FileInfoDialog
          mid={mid}
          cwd={cwd}
          path={info.path}
          entry={info.entry}
          onClose={() => setInfo(null)}
          onGoTo={goTo}
          onChangeMode={canChmod && info.path !== shown ? (mode) => { setPerm({ path: info.path, mode }); setInfo(null); } : undefined}
        />
      )}
      {perm && <PermissionsDialog mid={mid} cwd={cwd} path={perm.path} mode={perm.mode} onClose={() => setPerm(null)} onChanged={() => setReloads((n) => n + 1)} />}
      {splitWorkbench && (
        <TreePaneSplitter
          value={treePane.width}
          min={treePane.min}
          max={treePane.max}
          onResize={treePane.setWidth}
          onCommit={treePane.commitWidth}
          onReset={treePane.resetWidth}
          label={t("session-filespanel.resize_label")}
          title={t("session-filespanel.resize_title")}
          controls={treePaneId}
        />
      )}
      {viewing && (
        <div className="flex min-h-0 min-w-0 flex-1 flex-col">
          <FileView
            key={viewing.path}
            mid={mid}
            sid={sid || undefined}
            path={viewing.path}
            cwd={cwd}
            line={viewing.line}
            lineTo={viewing.to}
            markdown={viewing.markdown}
            readOnly={readOnly}
            leading={
              canShowTree ? (
                <IconButton
                  icon="sidebar"
                  label={showWorkbenchTree ? t("files-tree.hideTree") : t("files-tree.showTree")}
                  onClick={() => setWorkbenchTree(!showWorkbenchTree)}
                  pressed={showWorkbenchTree}
                />
              ) : undefined
            }
            onBack={canGoBackInViewer ? () => setOpen((o) => o.slice(0, -1)) : undefined}
            // the file the panel came back with, gone since: its folder instead of a page saying so
            onMissing={kept && viewing.path === file ? () => setOpen((o) => o.filter((x) => x.path !== file)) : undefined}
            onClose={onClose}
            onOpenPath={openPath}
            onShowInFolder={readOnly ? undefined : (onShowInFolder ?? showInFolder)}
          />
        </div>
      )}
    </div>
  );
}

/** The row menu with the panel's own items (Info…) before Move to Trash, which stays last (destructive last). */
function beforeTrash(items: MenuItem[], extra: MenuItem[]): MenuItem[] {
  const i = items.findIndex((x) => x.key === "trash");
  return i < 0 ? [...items, ...extra] : [...items.slice(0, i), ...extra, ...items.slice(i)];
}

/** Back, Forward, Up and the path from the home (a house) or "/", every folder a button; the session's folder marked. */
function PathBar({ shown, home, session, writable, stacked, history, onBack, onForward, go }: {
  shown: string;
  home?: string;
  session: string | null;
  writable: boolean;
  stacked: boolean;
  history: FilesHistory;
  onBack: () => void;
  onForward: () => void;
  go: (p: string) => void;
}) {
  const bar = useRef<HTMLDivElement>(null);
  const segments = pathSegments(shown, home);
  const up = parentPath(shown);
  useLayoutEffect(() => {
    const viewport = bar.current;
    if (!viewport) return;
    if (!stacked) {
      viewport.scrollTo?.({ left: viewport.scrollWidth, behavior: scrollBehavior() });
      return;
    }
    const revealCurrent = () => { viewport.scrollLeft = viewport.scrollWidth; };
    revealCurrent();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(revealCurrent);
    observer.observe(viewport);
    return () => observer.disconnect();
  }, [shown, home, session, stacked, writable]);
  const readOnlyChip = !writable && (
    <span className="ml-1 flex shrink-0 items-center gap-1 whitespace-nowrap rounded-full bg-field px-2 py-0.5 text-xs text-ink-2">
      <Icon name="lock" size={11} />
      {t("files-nav.read_only")}
    </span>
  );
  return (
    <div className={cx("flex shrink-0 border-b border-line px-2", stacked ? "flex-col pb-2" : "h-10 items-center gap-1.5")}>
      <div className={cx("flex shrink-0 items-center gap-0.5", stacked && "min-h-9 flex-wrap")}>
        <IconButton icon="chevronLeft" label={t("files-nav.back")} onClick={onBack} disabled={!history.back.length} iconSize={16} />
        <IconButton icon="chevronRight" label={t("files-nav.forward")} onClick={onForward} disabled={!history.forward.length} iconSize={16} />
        <IconButton icon="up" label={t("session-filespanel.up")} onClick={() => up && go(up)} disabled={!up} iconSize={16} />
        {stacked && readOnlyChip}
      </div>
      <div ref={bar} className="flex min-w-0 flex-1 items-center gap-0.5 overflow-x-auto scrollbar-none" aria-label={t("session-filespanel.location")}>
        {segments.map((s, i) => {
          const current = i === segments.length - 1;
          return (
            <span key={s.path} className={cx("flex shrink-0 items-center gap-0.5", stacked && current && "max-w-full")}>
              {i > 0 && <Icon name="chevronRight" size={11} stroke={2.2} className="shrink-0 text-ink-3" />}
              <button
                type="button"
                onClick={() => !current && go(s.path)}
                aria-current={current ? "location" : undefined}
                aria-label={s.home ? t("files-nav.home") : undefined}
                title={s.path}
                className={cx(
                  "flex h-6 min-w-0 items-center gap-1 rounded-full px-2 text-xs whitespace-nowrap transition-colors",
                  current ? "bg-field font-semibold text-ink" : "text-ink-2 hover:bg-hover hover:text-ink",
                )}
              >
                {s.home ? <Icon name="home" size={13} /> : <span className="truncate">{s.title}</span>}
                {session === s.path && <span className="shrink-0 rounded-full bg-accent/15 px-1.5 text-xs font-medium text-accent">{t("files-nav.session")}</span>}
              </button>
            </span>
          );
        })}
        {!stacked && readOnlyChip}
      </div>
    </div>
  );
}

/** Finds names under the folder shown (⌘F / Ctrl+F while the panel has the focus). */
function FindField({ folder, value, onChange }: { folder: string; value: string; onChange: (v: string) => void }) {
  const box = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      if (e.key.toLowerCase() !== "f" || !(e.metaKey || e.ctrlKey) || e.shiftKey || e.altKey) return;
      const panel = box.current?.closest("aside");
      if (!panel || !panel.contains(document.activeElement)) return;
      e.preventDefault();
      box.current?.querySelector("input")?.focus();
    };
    addEventListener("keydown", key);
    return () => removeEventListener("keydown", key);
  }, []);
  return (
    <div ref={box} className="shrink-0 border-b border-line px-2 py-1.5">
      <SearchField value={value} onChange={onChange} placeholder={t("files-nav.find_in", { name: folder })} />
    </div>
  );
}

/** The folder's files are read once a minute at most (fs/find), the folders they are in added, matched as typed. */
const findLists = new Map<string, { at: number; hits: NameHit[]; truncated: boolean }>();

function FindResults({ mid, dir, query, onOpen }: { mid: string; dir: string; query: string; onOpen: (hit: NameHit) => void }) {
  const key = `${mid}\u0000${dir}`;
  const [list, setList] = useState(() => findLists.get(key));
  const [error, setError] = useState("");
  useEffect(() => {
    const cached = findLists.get(key);
    if (cached && Date.now() - cached.at < 60_000) {
      setList(cached);
      return;
    }
    const ac = new AbortController();
    setError("");
    api<{ files?: string[]; truncated?: boolean }>(`/machines/${enc(mid)}/fs/find?cwd=${enc(dir)}`, { signal: ac.signal })
      .then((r) => {
        const next = { at: Date.now(), hits: nameEntries(r.files ?? []), truncated: Boolean(r.truncated) };
        findLists.set(key, next);
        setList(next);
      })
      .catch((e) => !isAbort(e) && setError(errorText(e)));
    return () => ac.abort();
  }, [mid, dir, key]);
  const hits = useMemo(() => (list ? searchNames(list.hits, query) : []), [list, query]);
  if (error) return <Empty icon="search" title={t("files-nav.find_failed")} detail={error} />;
  if (!list) return <div className="flex h-40 items-center justify-center"><Loading label={t("files-nav.finding")} /></div>;
  return (
    <div className="py-1" data-testid="files-find">
      <p className="px-4 py-1.5 text-[11.5px] text-ink-3">{t("files-nav.found", { name: fileName(dir) || dir, count: hits.length })}</p>
      {hits.map((h) => (
        <button key={h.path} type="button" onClick={() => onOpen(h)} title={h.path} className="flex w-full items-center gap-3 px-4 py-2 text-left transition-colors hover:bg-hover">
          <FileGlyph name={hitName(h)} dir={h.dir} />
          <span className="min-w-0 flex-1">
            <span className="block truncate text-xs text-ink">{hitName(h)}</span>
            <span className="block truncate font-mono text-xs text-ink-3">{(hitFolder(h) || ".") + "/"}</span>
          </span>
          {h.dir && <Icon name="chevronRight" size={13} stroke={2.2} className="shrink-0 text-ink-3" />}
        </button>
      ))}
      {list.truncated && <p className="px-4 py-2 text-xs text-ink-3">{t("files-nav.find_truncated")}</p>}
    </div>
  );
}

function EntryRow({ mid, e, full, mark, marked, onOpen, ops }: { mid: string; e: FsEntry; full: string; mark: string | null; marked?: boolean; onOpen: () => void; ops?: RowOps }) {
  const hidden = e.name.startsWith(".");
  const x: OpTarget = { path: full, name: e.name, dir: e.dir };
  const picked = ops?.selecting && ops.isSelected(full);
  const row = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (marked) row.current?.scrollIntoView?.({ block: "center", behavior: scrollBehavior() });
  }, [marked]);
  return (
    <div
      ref={row}
      {...rowFrameProps(ops, x, onOpen)}
      className={cx("group/row relative flex items-center transition-colors hover:bg-hover", picked && "bg-hover", marked && "bg-accent/12")}
      // dragged into a terminal or the chat box it becomes `@path ` (lib/entry-drag.ts)
      draggable
      onDragStart={(ev) => {
        ev.dataTransfer.setData(ENTRY_DRAG_TYPE, entryPayload({ mid, path: full, dir: e.dir }));
        ev.dataTransfer.effectAllowed = "copy";
      }}
    >
      <RowCheck ops={ops} x={x} />
      <button type="button" onClick={rowClick(ops, x, onOpen)} className={cx("flex min-w-0 flex-1 items-center gap-3 py-2 pr-2 text-left", ops?.selecting ? "pl-3" : "pl-4")} title={full}>
        <FileGlyph name={e.name} dir={e.dir} />
        <span className="min-w-0 flex-1">
          <span className="flex items-center gap-1">
            <span className={cx("truncate text-xs", e.ignored ? "text-ink-3" : hidden ? "text-ink-2" : "text-ink")}>{e.name}</span>
            {e.symlink && (
              <span role="img" aria-label={e.link_broken ? t("files-nav.broken_link") : t("files-nav.link")} className="flex shrink-0">
                <Icon name={e.link_broken ? "alertCircle" : "link"} size={11} className={e.link_broken ? "text-red" : "text-ink-3"} />
              </span>
            )}
          </span>
          {e.link_broken ? (
            <span className="block truncate text-xs text-red">{t("files-nav.link_broken", { target: e.link_target ?? "" })}</span>
          ) : e.symlink && e.link_target ? (
            <span className="block truncate text-xs text-ink-3">{t("files-nav.link_to", { target: e.link_target })}</span>
          ) : (
            <span className="flex gap-2 text-xs whitespace-nowrap text-ink-3 tabular-nums">
              {!e.dir && <span>{bytes(e.size)}</span>}
              <When at={e.mtime} />
            </span>
          )}
        </span>
        {mark && (e.dir ? <GitDot letter={mark} /> : <GitBadge letter={mark} />)}
        {e.dir && <Icon name="chevronRight" size={13} stroke={2.2} className="shrink-0 text-ink-3" />}
      </button>
      <RowEnd ops={ops} x={x} open={onOpen} />
    </div>
  );
}
