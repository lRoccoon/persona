// The dev server preview panel (docs/web/preview.md, #150): a session's dev server as the headless browser on its computer
// draws it, beside the chat. Pick a server (the project's .claude/launch.json, the ports the session's agents serve,
// another port), use the page (pointer, wheel, keys, the address bar, back / forward / reload, desktop or phone size),
// take a screenshot into the message box, or pick an element and comment on it for the agent. Logic in lib/preview.ts.
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { api, ApiError, enc, errorText } from "../../lib/api";
import { readElementBounds, sameBounds, type PaneBounds } from "../../lib/comment-marks";
import { addCodeComment, commentKey } from "../../lib/comment-target";
import { sendDraft } from "../../lib/drafts";
import {
  addressOf, buttonName, canvasFit, commandLine, DIRECT_IFRAME_SANDBOX, DIRECT_LOAD_TIMEOUT_MS, directOriginURL, editCommand,
  elementQuote, frameImageMime, initialPreviewMode, keyMessage, LAUNCH_EXAMPLE, modsOf, normalizeSelectOpen, parseBinary,
  parseDirectNav, parsePreviewGrant, parseUnreachableMessage, PHONE_SIZE, PREVIEW_ORIGIN_FEATURE, previewOptions, previewPortKey,
  previewProblems, previewSocketURL, safeExternal, toPage, type PickedElement, type PreviewGrant, type PreviewMessage,
  type PreviewMode, type PreviewOption, type PreviewSelectState, type PreviewServers,
} from "../../lib/preview";
import { sessionCan } from "../../lib/format";
import { hasFinePointer } from "../../lib/viewport";
import { keepPreview, keptPreview } from "../../lib/panel-memory";
import { navigate } from "../../lib/router";
import { hubHas, useStore } from "../../lib/store";
import { Button, cx, Dialog, IconButton, Menu, Spinner, toast, useMenu } from "../../ui/atoms";
import type { MenuItem } from "../../ui/menu-model";
import { Icon } from "../../ui/icons";
import { SelectListbox } from "../../ui/SelectListbox";
import { hasKey, t } from "../../i18n";
import { PanelHeader } from "../../ui/PanelHeader";
import { Empty } from "./files/parts";
import { LineBox } from "./files/LineComment";

const MAX_DPR = 2;

/** The server last shown for a session, so the panel opens on it again (lib/panel-memory.ts, kept in this browser). */
function remembered(mid: string, sid: string): { port: number; path: string } | null {
  return keptPreview(mid, sid);
}

function remember(mid: string, sid: string, port: number, path: string) {
  keepPreview(mid, sid, { port, path });
}

type Phase =
  | { kind: "loading" }
  | { kind: "old" }
  | { kind: "failed"; error: string }
  | { kind: "choose" }
  | { kind: "starting"; option: PreviewOption; terminal?: string; since: number }
  | { kind: "live"; port: number; path: string; name: string };

export function PreviewPanel({ mid, sid, cwd, port, path, onClose }: { mid: string; sid: string; cwd: string; port?: number; path?: string; onClose: () => void }) {
  const session = useStore((s) => (s.sessions[mid] ?? []).find((x) => x.session_id === sid));
  const machine = useStore((s) => s.machines.find((m) => m.id === mid));
  const hasPreviewOrigin = useStore((s) => hubHas(s.features, PREVIEW_ORIGIN_FEATURE));
  const machineName = machine?.name || mid;
  const hostnames = useMemo(() => (machine?.hostname ? [machine.hostname] : []), [machine?.hostname]);
  const ports = session?.ports;
  // A server runs in a new tab of the session's terminal workspace; a runtime engine's session (Paseo's) names a workspace with none.
  const startable = Boolean(session?.workspace_id) && sessionCan(session, "terminal");
  const [servers, setServers] = useState<PreviewServers | null>(null);
  const [phase, setPhase] = useState<Phase>({ kind: "loading" });
  const [confirm, setConfirm] = useState<PreviewOption | null>(null);
  const [starting, setStarting] = useState(false);
  const [other, setOther] = useState(false);
  // Remembers automatic fallback and explicit mode choices per (machine, port) within this panel session.
  const [fallbackPorts, setFallbackPorts] = useState<Record<string, boolean>>({});
  const [manualModes, setManualModes] = useState<Record<string, PreviewMode>>({});
  const options = useMemo(() => previewOptions(servers, ports ?? []), [servers, ports]);
  const menu = useMenu();
  const scopeGen = useRef(0);
  const loadSeq = useRef(0);

  // `current` says whether the caller still wants the reply: one that comes back after the panel moved on changes nothing.
  const load = useCallback(async (current: () => boolean = () => true) => {
    const seq = ++loadSeq.current;
    const active = () => seq === loadSeq.current && current();
    try {
      const res = await api<PreviewServers>(`/machines/${enc(mid)}/preview/servers?cwd=${enc(cwd)}`);
      if (!active()) return null;
      setServers(res);
      return res;
    } catch (e) {
      if (!active()) return null;
      if (e instanceof ApiError && e.code === "node_outdated") setPhase({ kind: "old" });
      else setPhase({ kind: "failed", error: errorText(e) });
      return null;
    }
  }, [mid, cwd]);

  const show = useCallback(
    (o: { port: number; path: string; name: string }) => {
      remember(mid, sid, o.port, o.path);
      setPhase({ kind: "live", ...o });
    },
    [mid, sid],
  );

  // first: the servers, then the one asked for (a link), the one shown last time, or the first running one
  useEffect(() => {
    let gone = false;
    setServers(null);
    setPhase({ kind: "loading" });
    setConfirm(null);
    setStarting(false);
    void load(() => !gone).then((res) => {
      if (gone || !res) return;
      const opts = previewOptions(res, ports ?? []);
      // a server kept from before that no longer runs gives way to the first one that does (#25359); one a link asks
      // for is tried even when the list does not have it
      const want = port ? { port, path: path ?? "/" } : remembered(mid, sid);
      const pick = want ? opts.find((o) => o.port === want.port) : undefined;
      const first = opts.find((o) => o.listening);
      if (want && (pick?.listening ?? Boolean(port))) show({ port: want.port, path: want.path, name: pick?.name ?? `:${want.port}` });
      else if (first && !(port && pick)) show({ port: first.port, path: first.path, name: first.name });
      else setPhase({ kind: "choose" });
    });
    return () => {
      gone = true;
      scopeGen.current++;
      loadSeq.current++;
    };
    // the session's ports change as it runs: only the first look picks
  }, [load, mid, sid, port, path, show]);

  // waiting for a started server: its port, every 1.5 s, for 90 s. One read at a time and none while the tab is hidden;
  // a reply that comes back after Cancel (or any other phase) is dropped, so it can't open the page or fail the panel.
  useEffect(() => {
    if (phase.kind !== "starting") return;
    const o = phase.option;
    let stopped = false;
    let reading = false;
    const timer = setInterval(async () => {
      if (reading || document.visibilityState === "hidden") return;
      reading = true;
      const res = await load(() => !stopped);
      reading = false;
      // no reply: load already moved the panel to failed or old
      if (stopped || !res) return;
      const now = previewOptions(res, ports ?? []).find((x) => x.port === o.port);
      if (now?.listening) show({ port: o.port, path: o.path, name: o.name });
      else if (Date.now() - phase.since > 90_000) {
        toast(t("preview.start_slow", { name: o.name, port: o.port }), "error");
        setPhase({ kind: "choose" });
      }
    }, 1500);
    return () => {
      stopped = true;
      clearInterval(timer);
    };
  }, [phase, load, ports, show]);

  const start = async (o: PreviewOption) => {
    if (!startable || !session) return;
    const gen = scopeGen.current;
    setStarting(true);
    try {
      const res = await api<{ pane: string; terminal: string; port: number }>(`/machines/${enc(mid)}/preview/start`, {
        method: "POST",
        json: { cwd, name: o.name, workspace: session.workspace_id, kind: session.space_kind || session.host || "" },
      });
      if (scopeGen.current !== gen) return;
      setConfirm(null);
      setPhase({ kind: "starting", option: o, terminal: res.terminal, since: Date.now() });
    } catch (e) {
      if (scopeGen.current !== gen) return;
      toast(t("preview.start_failed", { name: o.name, error: errorText(e) }), "error");
    } finally {
      if (scopeGen.current === gen) setStarting(false);
    }
  };

  const items: MenuItem[] = [
    ...options.map((o) => ({
      key: o.key,
      label: o.name,
      hint: `:${o.port}`,
      detail: o.listening ? o.title && o.title !== o.name ? o.title : undefined : t("preview.not_running"),
      icon: "web" as const,
      checked: phase.kind === "live" && phase.port === o.port,
      radio: true,
      onSelect: () => (o.listening ? show({ port: o.port, path: o.path, name: o.name }) : o.command ? setConfirm(o) : undefined),
    })),
    { key: "other", label: t("preview.other_port"), icon: "plus", divider: options.length > 0, onSelect: () => setOther(true) },
  ];
  const live = phase.kind === "live" ? phase : null;
  const livePortKey = live ? previewPortKey(mid, live.port) : "";
  const liveMode: PreviewMode = live
    ? initialPreviewMode({
        hasPreviewOrigin,
        rememberedFallback: Boolean(fallbackPorts[livePortKey]),
        manualChoice: manualModes[livePortKey],
      })
    : "stream";
  const rememberFallback = useCallback((portKey: string) => {
    setFallbackPorts((prev) => (prev[portKey] ? prev : { ...prev, [portKey]: true }));
    setManualModes((prev) => {
      if (!(portKey in prev)) return prev;
      const next = { ...prev };
      delete next[portKey];
      return next;
    });
  }, []);
  const fallbackForLivePort = useCallback(() => rememberFallback(livePortKey), [livePortKey, rememberFallback]);
  const selectMode = useCallback((portKey: string, nextMode: PreviewMode) => {
    if (nextMode === "direct") {
      setFallbackPorts((prev) => {
        if (!prev[portKey]) return prev;
        const next = { ...prev };
        delete next[portKey];
        return next;
      });
    }
    setManualModes((prev) => (prev[portKey] === nextMode ? prev : { ...prev, [portKey]: nextMode }));
  }, []);
  const title = live ? live.name : t("preview.title");
  const subtitle = live ? `${machineName} · localhost:${live.port}` : machineName;

  return (
    <div className="flex min-h-0 flex-1 flex-col" data-preview-panel>
      <PanelHeader
        icon="web"
        title={title}
        subtitle={subtitle}
        onClose={onClose}
        actions={
          (options.length > 0 || live) && (
            <button
              type="button"
              onClick={menu.open}
              aria-haspopup="menu"
              className="flex h-7 shrink-0 items-center gap-1 rounded-[8px] px-2 text-[12px] font-medium whitespace-nowrap text-ink-2 transition-colors hover:bg-hover hover:text-ink"
            >
              {t("preview.servers")}
              <Icon name="chevron" size={12} />
            </button>
          )
        }
      />
      {menu.anchor && <Menu items={items} anchor={menu.anchor} onClose={menu.close} align="right" width={260} header={t("preview.servers_header")} />}
      {live ? (
        <PreviewView
          key={`${mid}:${sid}:${live.port}`}
          mid={mid}
          sid={sid}
          cwd={cwd}
          port={live.port}
          path={live.path}
          machineName={machineName}
          hostnames={hostnames}
          canDirect={hasPreviewOrigin}
          mode={liveMode}
          initialNotice={liveMode === "stream" && fallbackPorts[livePortKey] ? "direct_fallback" : null}
          onPath={(p) => remember(mid, sid, live.port, p)}
          onNavigatePort={(nextPort, nextPath) => {
            const pick = options.find((o) => o.port === nextPort);
            show({ port: nextPort, path: nextPath, name: pick?.name ?? `:${nextPort}` });
          }}
          onFallback={fallbackForLivePort}
          onSelectMode={(nextMode) => selectMode(livePortKey, nextMode)}
          onGone={() => {
            void load();
            setPhase({ kind: "choose" });
          }}
        />
      ) : phase.kind === "loading" ? (
        <div className="flex flex-1 items-center justify-center gap-2 text-[12.5px] text-ink-3">
          <Spinner />
          {t("preview.loading")}
        </div>
      ) : phase.kind === "old" ? (
        <Empty icon="info" title={t("preview.old_title")} detail={<Words>{t("preview.old_detail", { machine: machineName })}</Words>} />
      ) : phase.kind === "failed" ? (
        <Empty
          icon="info"
          title={t("preview.load_failed")}
          detail={phase.error}
          action={
            <Button
              icon="retry"
              onClick={() => {
                const gen = scopeGen.current;
                void load(() => scopeGen.current === gen).then((r) => r && scopeGen.current === gen && setPhase({ kind: "choose" }));
              }}
            >
              {t("preview.retry")}
            </Button>
          }
        />
      ) : phase.kind === "starting" ? (
        <Empty
          icon="play"
          title={t("preview.starting", { name: phase.option.name })}
          detail={<Words>{t("preview.starting_detail", { port: phase.option.port })}</Words>}
          action={
            <div className="flex items-center gap-2">
              <Spinner />
              {phase.terminal && (
                <Button tone="quiet" icon="terminal" onClick={() => navigate({ name: "terminal", mid, id: phase.terminal })}>
                  {t("preview.show_terminal")}
                </Button>
              )}
              <Button tone="quiet" onClick={() => setPhase({ kind: "choose" })}>
                {t("preview.cancel")}
              </Button>
            </div>
          }
        />
      ) : (
        <Choose servers={servers} options={options} canStart={startable} onShow={show} onStart={setConfirm} onOther={() => setOther(true)} />
      )}
      <Dialog
        open={Boolean(confirm)}
        onClose={() => setConfirm(null)}
        title={confirm ? t("preview.start_title", { name: confirm.name }) : ""}
        footer={
          <>
            <Button tone="quiet" onClick={() => setConfirm(null)}>
              {t("preview.cancel")}
            </Button>
            <Button tone="accent" icon="play" busy={starting} onClick={() => confirm && void start(confirm)}>
              {t("preview.start")}
            </Button>
          </>
        }
      >
        {confirm && (
          <div className="flex flex-col gap-3 text-[13px] leading-relaxed text-ink-2">
            <p>{t("preview.start_explain", { machine: machineName })}</p>
            <pre className="overflow-x-auto rounded-[8px] bg-inset px-3 py-2 font-mono text-[12px] whitespace-pre-wrap text-ink shadow-hairline [overflow-wrap:anywhere]" data-preview-command>
              {commandLine(confirm)}
            </pre>
            {confirm.cwd && <p className="text-[12px] text-ink-3">{t("preview.start_in", { cwd: confirm.cwd })}</p>}
          </div>
        )}
      </Dialog>
      <OtherPort open={other} onClose={() => setOther(false)} onOpen={(p) => show({ port: p, path: "/", name: `:${p}` })} />
    </div>
  );
}

/** Text in an empty state that breaks between words (the state's own breaks anywhere, for paths). */
function Words({ children }: { children: React.ReactNode }) {
  return <span className="break-normal">{children}</span>;
}

/** No server shown: the ones there are (Start for those not running), or how to add some. */
function Choose({ servers, options, canStart, onShow, onStart, onOther }: {
  servers: PreviewServers | null;
  options: PreviewOption[];
  canStart: boolean;
  onShow: (o: { port: number; path: string; name: string }) => void;
  onStart: (o: PreviewOption) => void;
  onOther: () => void;
}) {
  const problems = previewProblems(servers);
  if (!options.length) {
    return (
      <div className="flex min-h-0 flex-1 flex-col overflow-y-auto">
        <Empty
          icon="web"
          title={servers?.error ? t("preview.file_error") : t("preview.empty_title")}
          detail={servers?.error ?? <Words>{t("preview.empty_detail")}</Words>}
          action={
            <div className="flex flex-col items-center gap-3">
              {!servers?.error && (
                <pre className="max-w-80 rounded-[8px] bg-inset px-3 py-2 text-left font-mono text-[11.5px] leading-[1.5] text-ink-2 shadow-hairline">{LAUNCH_EXAMPLE}</pre>
              )}
              <div className="flex items-center gap-2">
                {!servers?.error && (
                  <Button icon="copy" onClick={() => void navigator.clipboard?.writeText(LAUNCH_EXAMPLE).then(() => toast(t("preview.copied_example"), "ok"))}>
                    {t("preview.copy_example")}
                  </Button>
                )}
                <Button tone="quiet" onClick={onOther}>
                  {t("preview.other_port")}
                </Button>
              </div>
            </div>
          }
        />
        <Problems problems={problems} />
      </div>
    );
  }
  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-y-auto px-3 pt-3 pb-6" style={{ animation: "fade-in 160ms ease-out both" }}>
      <div className="px-1 pb-2 text-[12px] font-medium text-ink-3">{t("preview.choose")}</div>
      <div className="flex flex-col overflow-hidden rounded-[12px] bg-surface shadow-hairline">
        {options.map((o, i) => (
          <div key={o.key} className={cx("flex min-w-0 items-center gap-3 px-3 py-2.5", i > 0 && "border-t border-line")} data-preview-server={o.name}>
            <span className={cx("size-2 shrink-0 rounded-full", o.listening ? "bg-green" : "bg-ink-3/40")} aria-hidden />
            <div className="min-w-0 flex-1">
              <div className="truncate text-[13px] font-medium text-ink">
                {o.name} <span className="font-normal text-ink-3">:{o.port}</span>
              </div>
              <div className="truncate font-mono text-[11.5px] text-ink-3">
                {o.listening ? o.title || t("preview.running") : o.command ? commandLine(o) : t("preview.not_running")}
              </div>
            </div>
            {o.listening ? (
              <Button onClick={() => onShow(o)}>{t("preview.open")}</Button>
            ) : o.command && canStart ? (
              <Button icon="play" onClick={() => onStart(o)}>
                {t("preview.start_short")}
              </Button>
            ) : null}
          </div>
        ))}
      </div>
      <button type="button" onClick={onOther} className="mt-2 self-start rounded-[8px] px-2 py-1.5 text-[12.5px] font-medium whitespace-nowrap text-accent-ink transition-colors hover:bg-hover">
        {t("preview.other_port")}
      </button>
      <Problems problems={problems} className="" />
    </div>
  );
}

function Problems({ problems, className = "mx-4" }: { problems: ReturnType<typeof previewProblems>; className?: string }) {
  if (!problems.length) return null;
  return (
    <div className={cx(className, "mt-3 flex flex-col gap-1 rounded-[10px] bg-inset px-3 py-2 text-[12px] text-ink-3 shadow-hairline")} data-preview-problems>
      <div className="font-medium text-ink-2">{t("preview.problems")}</div>
      {problems.map((p, i) => (
        <div key={i} className="truncate">
          {p.name || t("preview.unnamed")}: {hasKey(`preview.problem_${p.problem}`) ? t(`preview.problem_${p.problem}`) : p.problem}
        </div>
      ))}
    </div>
  );
}

/** Another port of that computer, typed in. */
function OtherPort({ open, onClose, onOpen }: { open: boolean; onClose: () => void; onOpen: (port: number) => void }) {
  const [value, setValue] = useState("");
  const n = Number(value);
  const ok = Number.isInteger(n) && n > 0 && n < 65536;
  const submit = () => {
    if (!ok) return;
    onClose();
    setValue("");
    onOpen(n);
  };
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t("preview.other_title")}
      width={360}
      footer={
        <>
          <Button tone="quiet" onClick={onClose}>
            {t("preview.cancel")}
          </Button>
          <Button tone="accent" disabled={!ok} onClick={submit}>
            {t("preview.open")}
          </Button>
        </>
      }
    >
      <label className="flex items-center gap-2 text-[13px] text-ink-2">
        <span className="font-mono text-ink-3">localhost:</span>
        <input
          autoFocus
          inputMode="numeric"
          value={value}
          onChange={(e) => setValue(e.target.value.replace(/\D/g, "").slice(0, 5))}
          onKeyDown={(e) => e.key === "Enter" && submit()}
          aria-label={t("preview.other_label")}
          placeholder="3000"
          className="h-9 w-28 rounded-[8px] bg-field px-2.5 font-mono text-[13px] text-ink outline-none placeholder:text-ink-3 focus:shadow-[0_0_0_1.5px_var(--accent)]"
        />
      </label>
    </Dialog>
  );
}

// ── the page ──────────────────────────────────────────

type ModeNoticeCode = "direct_fallback" | "switched_for_pick" | "switched_for_shot";
type PendingAction = { kind: "pick" } | { kind: "shot"; full: boolean };

type Bar =
  | { kind: "external"; url: string }
  | { kind: "failed"; url: string; error: string }
  | { kind: "crashed" }
  | { kind: "notice"; code: string }
  | { kind: "mode_notice"; code: ModeNoticeCode }
  | { kind: "dialog"; dialog: Extract<PreviewMessage, { t: "dialog" }> };

type Conn = { kind: "connecting" } | { kind: "open" } | { kind: "lost"; tries: number } | { kind: "error"; code: string; error: string } | { kind: "closed" };

/** One server shown: isolated-origin direct iframe (when available) or headless-browser stream, with toolbar and fallback. */
function PreviewView({ mid, sid, cwd, port, path, machineName, hostnames, canDirect, mode, initialNotice, onPath, onNavigatePort, onFallback, onSelectMode, onGone }: {
  mid: string;
  sid: string;
  cwd: string;
  port: number;
  path: string;
  machineName: string;
  hostnames: readonly string[];
  canDirect: boolean;
  mode: PreviewMode;
  initialNotice: ModeNoticeCode | null;
  onPath: (path: string) => void;
  onNavigatePort: (port: number, path: string) => void;
  onFallback: () => void;
  onSelectMode: (mode: PreviewMode) => void;
  onGone: () => void;
}) {
  const [temporaryAction, setTemporaryAction] = useState<PendingAction["kind"] | null>(null);
  const direct = mode === "direct" && temporaryAction === null;
  const box = useRef<HTMLDivElement>(null);
  const canvas = useRef<HTMLCanvasElement>(null);
  const iframeRef = useRef<HTMLIFrameElement>(null);
  const keys = useRef<HTMLTextAreaElement>(null);
  const addressField = useRef<HTMLInputElement>(null);
  const sock = useRef<WebSocket | null>(null);
  const [conn, setConn] = useState<Conn>({ kind: "connecting" });
  const [page, setPage] = useState({ url: "", title: "", loading: true, back: false, forward: false });
  const [address, setAddress] = useState(path);
  const [editing, setEditing] = useState(false);
  const [phone, setPhone] = useState(() => keptPreview(mid, sid)?.phone === true);
  const [picking, setPicking] = useState(false);
  const [picked, setPicked] = useState<PickedElement | null>(null);
  const [bar, setBar] = useState<Bar | null>(() => (initialNotice ? { kind: "mode_notice", code: initialNotice } : null));
  const [area, setArea] = useState<{ w: number; h: number } | null>(null);
  const [drawn, setDrawn] = useState(false);
  const [frameMetrics, setFrameMetrics] = useState<{ page: { w: number; h: number }; backing: { w: number; h: number } } | null>(null);
  const [selectOpen, setSelectOpen] = useState<PreviewSelectState | null>(null);
  const selectOpenRef = useRef<PreviewSelectState | null>(null);
  const selectPopupRef = useRef<HTMLDivElement>(null);
  const suppressedPointer = useRef<number | null>(null);
  const swallowKeyUp = useRef(new Set<string>());
  const lastDrawnSeq = useRef(0);
  const pageSize = useRef({ w: 1, h: 1 });
  const at = useRef(path);
  const shots = useRef(new Set<number>());
  const shotSeq = useRef(0);
  const [reconnect, setReconnect] = useState(0);
  const [grant, setGrant] = useState<PreviewGrant | null>(null);
  const [iframeSrc, setIframeSrc] = useState<string | null>(null);
  const [iframeKey, setIframeKey] = useState(0);
  const [iframeLoaded, setIframeLoaded] = useState(false);
  const [grantSeq, setGrantSeq] = useState(0);
  const [loadGen, setLoadGen] = useState(0);
  const authRetriesRef = useRef(0);
  const pendingActionRef = useRef<PendingAction | null>(null);
  const key = commentKey(mid, sid);
  const [previewBounds, setPreviewBounds] = useState<PaneBounds | null>(null);

  useEffect(() => {
    if (!picked || !key) return;
    const sync = () => {
      const next = readElementBounds(box.current);
      setPreviewBounds((prev) => (sameBounds(prev, next) ? prev : next));
    };
    sync();
    const el = box.current;
    const ro = el && typeof ResizeObserver !== "undefined" ? new ResizeObserver(sync) : null;
    if (ro && el) ro.observe(el);
    window.addEventListener("resize", sync);
    return () => {
      ro?.disconnect();
      window.removeEventListener("resize", sync);
    };
  }, [picked, key]);

  // A pick or screenshot borrows the stream without changing the server's preferred view.
  const returnToDirect = () => {
    if (!temporaryAction) return;
    pendingActionRef.current = null;
    shots.current.clear();
    authRetriesRef.current = 0;
    setPicking(false);
    setPicked(null);
    setBar(null);
    setTemporaryAction(null);
  };

  const triggerFallback = useCallback(() => {
    setBar({ kind: "mode_notice", code: "direct_fallback" });
    onFallback();
  }, [onFallback]);

  const send = useCallback((m: Record<string, unknown>) => {
    const s = sock.current;
    if (s?.readyState === WebSocket.OPEN) s.send(JSON.stringify(m));
  }, []);

  // The keys field is a real editable: focusing it raises a phone's keyboard, which shrinks the panel and so the page.
  // On a touch screen only a tap that lands on the page focuses it (onPointerUp); a scroll, a pick or Go does not.
  const focusKeys = useCallback(() => keys.current?.focus({ preventScroll: true }), []);

  const dismissSelect = useCallback((notify = true, restoreFocus = true) => {
    const cur = selectOpenRef.current;
    if (!cur) return;
    selectOpenRef.current = null;
    setSelectOpen(null);
    if (notify) send({ t: "select_close", id: cur.id });
    if (restoreFocus) {
      const active = document.activeElement;
      const popup = selectPopupRef.current;
      const ours = !active || active === document.body || Boolean(popup?.contains(active));
      if (ours) focusKeys();
    }
  }, [send, focusKeys]);

  const chooseSelect = useCallback((index: number) => {
    const cur = selectOpenRef.current;
    if (!cur) return;
    const opt = cur.options.find((o) => o.index === index);
    if (!opt || opt.disabled) return;
    selectOpenRef.current = null;
    setSelectOpen(null);
    send({ t: "select_choose", id: cur.id, index });
    focusKeys();
  }, [send, focusKeys]);

  // the page's size: the panel's (desktop) or a phone's, in CSS pixels
  const size = useMemo(() => {
    if (!area) return null;
    const dpr = Math.min(window.devicePixelRatio || 1, MAX_DPR);
    return phone ? { ...PHONE_SIZE, dpr, mobile: true } : { w: Math.max(200, Math.floor(area.w)), h: Math.max(200, Math.floor(area.h)), dpr, mobile: false };
  }, [area, phone]);
  const sizeNow = useRef(size);
  sizeNow.current = size;

  useLayoutEffect(() => {
    const el = box.current;
    if (!el) return;
    const ro = new ResizeObserver(([e]) => setArea({ w: e.contentRect.width, h: e.contentRect.height }));
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  // direct isolated-origin mode: open port, grant one-time redemption URL, load in sandboxed iframe
  useEffect(() => {
    if (!direct) {
      setGrant(null);
      setIframeSrc(null);
      setIframeLoaded(false);
      return;
    }
    let gone = false;
    setGrant(null);
    setIframeSrc(null);
    setIframeLoaded(false);
    const openDirect = async () => {
      await api(`/machines/${enc(mid)}/ports/${port}/open`, { method: "POST" }).catch(() => undefined);
      if (gone) return;
      try {
        const raw = await api<unknown>(`/machines/${enc(mid)}/preview/grant`, {
          method: "POST",
          json: { port, path: at.current || "/" },
        });
        if (gone) return;
        const parsed = parsePreviewGrant(raw);
        if (!parsed) {
          triggerFallback();
          return;
        }
        setGrant(parsed);
        setIframeSrc(parsed.url);
        setIframeKey((k) => k + 1);
        setLoadGen((n) => n + 1);
      } catch {
        if (gone) return;
        triggerFallback();
      }
    };
    void openDirect();
    return () => {
      gone = true;
    };
  }, [direct, mid, port, grantSeq, triggerFallback]);

  // direct load timeout: fall back to stream if the iframe does not finish loading in time
  useEffect(() => {
    if (!direct || !iframeSrc || iframeLoaded) return;
    const timer = setTimeout(() => {
      triggerFallback();
    }, DIRECT_LOAD_TIMEOUT_MS);
    return () => clearTimeout(timer);
  }, [direct, iframeSrc, iframeLoaded, loadGen, triggerFallback]);

  // direct unreachable fallback signal from the isolated preview origin
  useEffect(() => {
    if (!direct || !grant) return;
    const onWindowMessage = (ev: MessageEvent) => {
      const msg = parseUnreachableMessage(ev, grant.origin, iframeRef.current?.contentWindow);
      if (!msg) return;
      if (msg.code === "auth_failed" && authRetriesRef.current < 1) {
        authRetriesRef.current += 1;
        setGrantSeq((n) => n + 1);
        return;
      }
      triggerFallback();
    };
    window.addEventListener("message", onWindowMessage);
    return () => window.removeEventListener("message", onWindowMessage);
  }, [direct, grant, triggerFallback]);

  // the socket: opened in stream mode once the panel's size is known, opened again after it drops (1, 2, 4, 8, 15 s)
  const ready = size !== null;
  useEffect(() => {
    if (direct || !ready) return;
    let gone = false;
    let tries = 0;
    let timer: ReturnType<typeof setTimeout>;
    setConn({ kind: "connecting" });
    setDrawn(false);
    setPicking(false);
    setPicked(null);
    const open = async () => {
      // the hub lets a port be shown once the user opened it (an agent's always): this is that open
      try {
        await api(`/machines/${enc(mid)}/ports/${port}/open`, { method: "POST" });
      } catch (e) {
        if (gone) return;
        if (e instanceof ApiError && e.status === 404) {
          setConn({ kind: "error", code: "port_gone", error: errorText(e) });
          return;
        }
        if (e instanceof ApiError && e.status === 503) {
          setConn({ kind: "error", code: "offline", error: errorText(e) });
          return;
        }
      }
      if (gone) return;
      const s = new WebSocket(previewSocketURL(location, mid, port, at.current, sizeNow.current!));
      s.binaryType = "arraybuffer";
      sock.current = s;
      lastDrawnSeq.current = 0;
      let refused = false;
      s.onopen = () => {
        if (!gone && sock.current === s) setConn((c) => (c.kind === "error" ? c : { kind: "open" }));
      };
      s.onmessage = (ev) => {
        if (gone || sock.current !== s) return;
        if (typeof ev.data !== "string") {
          const b = parseBinary(ev.data as ArrayBuffer);
          if (b?.kind === "frame") {
            void draw(b.seq, b.data, b.w, b.h).finally(() => {
              if (s.readyState === WebSocket.OPEN) s.send(JSON.stringify({ t: "ack", seq: b.seq }));
            });
          } else if (b?.kind === "shot" && shots.current.delete(b.id)) {
            addShot(b.data);
            returnToDirect();
          }
          return;
        }
        let m: PreviewMessage;
        try {
          m = JSON.parse(ev.data);
        } catch {
          return;
        }
        if (m.t === "ready") {
          tries = 0;
          if (s.readyState === WebSocket.OPEN) {
            s.send(JSON.stringify({ t: "features", select: true, png: true }));
            if (pendingActionRef.current?.kind === "pick") {
              pendingActionRef.current = null;
              setPicking(true);
              s.send(JSON.stringify({ t: "pick", on: true }));
              if (hasFinePointer()) focusKeys();
            }
          }
        }
        if (m.t === "error") refused = true;
        onMessage(m);
      };
      s.onclose = () => {
        if (gone || sock.current !== s) return;
        sock.current = null;
        dismissSelect(false, false);
        if (refused) return;
        tries++;
        setConn({ kind: "lost", tries });
        timer = setTimeout(open, Math.min(15_000, 1000 * 2 ** Math.min(tries - 1, 4)));
      };
    };
    void open();
    return () => {
      gone = true;
      clearTimeout(timer);
      shots.current.clear();
      dismissSelect(false, false);
      sock.current?.close();
      sock.current = null;
    };
    // a new socket for another server, mode switch, or after "Try again"; a new size goes as a message
  }, [direct, ready, mid, port, reconnect, dismissSelect, focusKeys]);

  // Dismiss an open <select> popup when the panel itself resizes or switches Desktop <-> Phone.
  const prevArea = useRef<{ w: number; h: number } | null>(null);
  useEffect(() => {
    const prev = prevArea.current;
    prevArea.current = area;
    if (prev && area && (prev.w !== area.w || prev.h !== area.h)) dismissSelect(true, true);
  }, [area, dismissSelect]);

  // a new size (the panel resized, Desktop ⇄ Phone) goes to the page, settled first
  useEffect(() => {
    if (direct || !size) return;
    const id = setTimeout(() => send({ t: "size", ...size }), 150);
    return () => clearTimeout(id);
  }, [direct, size, send]);

  const draw = async (seq: number, data: Uint8Array, w: number, h: number) => {
    const c = canvas.current;
    if (!c) return;
    const mime = frameImageMime(data);
    if (!mime) return;
    let bmp: ImageBitmap;
    try {
      bmp = await createImageBitmap(new Blob([data as BlobPart], { type: mime }));
    } catch {
      return;
    }
    try {
      if (canvas.current !== c || seq < lastDrawnSeq.current) return;
      lastDrawnSeq.current = seq;
      if (c.width !== bmp.width || c.height !== bmp.height) {
        c.width = bmp.width;
        c.height = bmp.height;
      }
      c.getContext("2d")?.drawImage(bmp, 0, 0);
      pageSize.current = { w, h };
      setFrameMetrics((prev) =>
        prev && prev.page.w === w && prev.page.h === h && prev.backing.w === bmp.width && prev.backing.h === bmp.height
          ? prev
          : { page: { w, h }, backing: { w: bmp.width, h: bmp.height } },
      );
      setDrawn(true);
      if (pendingActionRef.current?.kind === "shot") {
        const { full } = pendingActionRef.current;
        pendingActionRef.current = null;
        shoot(full);
      }
    } finally {
      bmp.close();
    }
  };

  const addShot = (png: Uint8Array) => {
    let bin = "";
    for (let i = 0; i < png.length; i += 0x8000) bin += String.fromCharCode(...png.subarray(i, i + 0x8000));
    const name = `preview-${new Date().toISOString().slice(0, 19).replace(/[:T]/g, "-")}.png`;
    if (key && sendDraft(key, { type: "image", image: { name, mime: "image/png", data: btoa(bin) } })) {
      toast(t("preview.shot_added"), "ok");
      return;
    }
    // no message box to take it: saved instead
    const a = document.createElement("a");
    a.href = URL.createObjectURL(new Blob([png as BlobPart], { type: "image/png" }));
    a.download = name;
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 10_000);
    toast(t("preview.shot_saved"), "ok");
  };

  const onMessage = (m: PreviewMessage) => {
    switch (m.t) {
      case "page":
        setPage(m);
        if (m.url) {
          const a = addressOf(m.url, port);
          at.current = a.startsWith("/") ? a : at.current;
          if (!editingNow.current) setAddress(a);
          if (a.startsWith("/")) onPath(a);
        }
        setBar((b) => (b?.kind === "failed" || b?.kind === "crashed" ? null : b));
        if (!m.loading && pendingActionRef.current?.kind === "shot") {
          const { full } = pendingActionRef.current;
          pendingActionRef.current = null;
          shoot(full);
        }
        break;
      case "external":
        setBar({ kind: "external", url: m.url });
        break;
      case "failed":
        setBar({ kind: "failed", url: m.url, error: m.error });
        break;
      case "crashed":
        setBar({ kind: "crashed" });
        break;
      case "notice":
        setBar({ kind: "notice", code: m.code });
        break;
      case "dialog":
        setBar({ kind: "dialog", dialog: m });
        break;
      case "dialog_closed":
        setBar((b) => (b?.kind === "dialog" ? null : b));
        break;
      case "pick":
        setPicking(m.on);
        break;
      case "picked":
        setPicking(false);
        setPicked(m);
        break;
      case "pick_failed":
        setPicking(false);
        toast(t("preview.pick_failed"), "error");
        returnToDirect();
        break;
      case "shot_failed":
        if (!shots.current.delete(m.id)) break;
        toast(t("preview.shot_failed", { error: m.error }), "error");
        returnToDirect();
        break;
      case "copied":
        void navigator.clipboard?.writeText(m.text).catch(() => undefined);
        break;
      case "select_open": {
        const next = normalizeSelectOpen(m);
        if (next) {
          selectOpenRef.current = next;
          setSelectOpen(next);
        }
        break;
      }
      case "select_close":
        if (selectOpenRef.current?.id === m.id) dismissSelect(false, true);
        break;
      case "error":
        pendingActionRef.current = null;
        dismissSelect(false, false);
        setConn({ kind: "error", code: m.code, error: m.error });
        break;
      case "closed":
        pendingActionRef.current = null;
        dismissSelect(false, false);
        setConn({ kind: "closed" });
        break;
    }
  };
  const editingNow = useRef(editing);
  editingNow.current = editing;

  // ── input ──
  const pointer = useRef<{ id: number; x: number; y: number; scrolled: boolean; touch: boolean } | null>(null);
  const moved = useRef<{ x: number; y: number; buttons: number; mods: number } | null>(null);
  const frame = useRef(0);
  const where = (e: { clientX: number; clientY: number }) => toPage(e.clientX, e.clientY, canvas.current!.getBoundingClientRect(), pageSize.current);
  const flushMove = () => {
    frame.current = 0;
    const m = moved.current;
    moved.current = null;
    if (m) send({ t: "mouse", type: "move", x: m.x, y: m.y, buttons: m.buttons, mods: m.mods, button: m.buttons & 1 ? "left" : "none" });
  };

  // Click / tap outside an open <select> popup dismisses it; clicks inside the preview box are swallowed so they don't hit the page.
  useEffect(() => {
    if (!selectOpen) return;
    const onOutsideDown = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (target && selectPopupRef.current?.contains(target)) return;
      const inBox = Boolean(target && box.current?.contains(target));
      if (inBox) {
        e.preventDefault();
        e.stopPropagation();
        suppressedPointer.current = e.pointerId;
        dismissSelect(true, true);
      } else {
        dismissSelect(true, false);
      }
    };
    const onOutsideWheel = (e: WheelEvent) => {
      const target = e.target as Node | null;
      if (target && selectPopupRef.current?.contains(target)) return;
      if (target && box.current?.contains(target)) e.preventDefault();
      dismissSelect(true, true);
    };
    window.addEventListener("pointerdown", onOutsideDown, true);
    window.addEventListener("wheel", onOutsideWheel, { capture: true, passive: false });
    return () => {
      window.removeEventListener("pointerdown", onOutsideDown, true);
      window.removeEventListener("wheel", onOutsideWheel, true);
    };
  }, [selectOpen, dismissSelect]);

  useEffect(() => {
    const el = canvas.current;
    if (!el) return;
    const wheel = (e: WheelEvent) => {
      e.preventDefault();
      if (selectOpenRef.current) {
        dismissSelect(true, true);
        return;
      }
      const scale = e.deltaMode === 1 ? 16 : e.deltaMode === 2 ? el.clientHeight : 1;
      const p = where(e);
      send({ t: "wheel", ...p, dx: e.deltaX * scale, dy: e.deltaY * scale, mods: modsOf(e) });
    };
    el.addEventListener("wheel", wheel, { passive: false });
    return () => el.removeEventListener("wheel", wheel);
  });

  const onPointerDown = (e: React.PointerEvent<HTMLCanvasElement>) => {
    if (conn.kind !== "open") return;
    if (selectOpenRef.current) {
      e.preventDefault();
      suppressedPointer.current = e.pointerId;
      dismissSelect(true, true);
      return;
    }
    e.preventDefault();
    const touch = e.pointerType === "touch";
    if (!touch) focusKeys();
    e.currentTarget.setPointerCapture(e.pointerId);
    pointer.current = { id: e.pointerId, x: e.clientX, y: e.clientY, scrolled: false, touch };
    // a finger may be starting to scroll: its press is sent when it lifts without having moved
    if (!touch) send({ t: "mouse", type: "down", ...where(e), button: buttonName(e.button), buttons: e.buttons, clicks: e.detail || 1, mods: modsOf(e) });
  };
  const onPointerMove = (e: React.PointerEvent<HTMLCanvasElement>) => {
    if (conn.kind !== "open") return;
    if (suppressedPointer.current === e.pointerId || selectOpenRef.current) return;
    const p = pointer.current;
    if (p?.touch && p.id === e.pointerId) {
      const dx = p.x - e.clientX;
      const dy = p.y - e.clientY;
      if (p.scrolled || Math.hypot(dx, dy) > 8) {
        p.scrolled = true;
        p.x = e.clientX;
        p.y = e.clientY;
        const r = canvas.current!.getBoundingClientRect();
        send({ t: "wheel", ...where(e), dx: (dx * pageSize.current.w) / r.width, dy: (dy * pageSize.current.h) / r.height, mods: 0 });
      }
      return;
    }
    moved.current = { ...where(e), buttons: e.buttons, mods: modsOf(e) };
    if (!frame.current) frame.current = requestAnimationFrame(flushMove);
  };
  const onPointerUp = (e: React.PointerEvent<HTMLCanvasElement>) => {
    if (suppressedPointer.current === e.pointerId) {
      suppressedPointer.current = null;
      return;
    }
    const p = pointer.current;
    pointer.current = null;
    if (conn.kind !== "open" || selectOpenRef.current) return;
    if (frame.current) {
      cancelAnimationFrame(frame.current);
      flushMove();
    }
    const at = where(e);
    if (p?.touch) {
      if (!p.scrolled) {
        send({ t: "mouse", type: "move", ...at });
        send({ t: "mouse", type: "down", ...at, button: "left", buttons: 1, clicks: 1, mods: 0 });
        send({ t: "mouse", type: "up", ...at, button: "left", clicks: 1, mods: 0 });
        // a tap may have landed in a field of the page (a pick types nothing)
        if (!picking) focusKeys();
      }
      return;
    }
    send({ t: "mouse", type: "up", ...at, button: buttonName(e.button), buttons: e.buttons, clicks: e.detail || 1, mods: modsOf(e) });
  };

  const onKey = (e: React.KeyboardEvent<HTMLTextAreaElement>, type: "down" | "up") => {
    if (conn.kind !== "open") return;
    if (selectOpenRef.current) {
      e.preventDefault();
      e.stopPropagation();
      return;
    }
    if (type === "up" && swallowKeyUp.current.delete(e.key)) {
      e.preventDefault();
      e.stopPropagation();
      return;
    }
    if (type === "down" && e.key === "Escape" && picking) {
      e.preventDefault();
      e.stopPropagation();
      togglePick(false);
      return;
    }
    if (type === "down") {
      const cmd = editCommand(e);
      if (cmd) {
        e.preventDefault();
        send({ t: "cmd", name: cmd });
        return;
      }
      // ⌘V / Ctrl+V: the paste event brings the text
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "v") return;
    }
    const m = keyMessage(e.nativeEvent, type);
    if (!m) return;
    // the page has the keys, Esc and Tab too (not the side panel's Esc, nor the page's focus order)
    e.preventDefault();
    e.stopPropagation();
    send(m);
  };

  const togglePick = (on: boolean) => {
    if (direct) {
      pendingActionRef.current = { kind: "pick" };
      setBar(null);
      setTemporaryAction("pick");
      return;
    }
    dismissSelect(true, false);
    setPicking(on);
    send({ t: "pick", on });
    if (!on) returnToDirect();
    // for Esc; a touch screen cancels with the bar's button instead of a keyboard
    if (on && hasFinePointer()) focusKeys();
  };
  const shoot = (full: boolean) => {
    if (direct) {
      pendingActionRef.current = { kind: "shot", full };
      setBar(null);
      setTemporaryAction("shot");
      return;
    }
    const id = ++shotSeq.current;
    shots.current.add(id);
    send({ t: "shot", id, full });
  };
  const closeComment = () => {
    setPicked(null);
    returnToDirect();
  };
  const reloadDirect = () => {
    authRetriesRef.current = 0;
    const resolved = grant && iframeLoaded ? directOriginURL(grant.origin, at.current || "/") : null;
    if (resolved) {
      setIframeLoaded(false);
      setIframeSrc(resolved);
      setIframeKey((k) => k + 1);
      setLoadGen((n) => n + 1);
    } else {
      setGrantSeq((n) => n + 1);
    }
  };
  const go = (s: string) => {
    const v = s.trim();
    if (!v) return;
    if (direct) {
      setEditing(false);
      const target = parseDirectNav(v, port, hostnames);
      if (target.kind === "same_port") {
        at.current = target.path;
        setAddress(target.path);
        onPath(target.path);
        setBar((b) => (b?.kind === "external" ? null : b));
        authRetriesRef.current = 0;
        const resolved = grant && iframeLoaded ? directOriginURL(grant.origin, target.path) : null;
        if (resolved) {
          setIframeLoaded(false);
          setIframeSrc(resolved);
          setIframeKey((k) => k + 1);
          setLoadGen((n) => n + 1);
        } else {
          setGrantSeq((n) => n + 1);
        }
      } else if (target.kind === "other_port") {
        onNavigatePort(target.port, target.path);
      } else if (target.kind === "external") {
        setBar({ kind: "external", url: target.url });
        setAddress(at.current);
      } else {
        setAddress(at.current);
      }
      addressField.current?.blur();
      return;
    }
    dismissSelect(true, false);
    setEditing(false);
    send({ t: "nav", url: v });
    // a touch screen puts its keyboard away instead
    if (hasFinePointer()) focusKeys();
    else addressField.current?.blur();
  };
  const shotMenu = useMenu();
  const moreMenu = useMenu();

  const lost = !direct && conn.kind === "lost";
  const stopped = !direct && (conn.kind === "error" || conn.kind === "closed");
  // the picture, letterboxed into the panel at the page's proportions (a phone's is narrower than the panel)
  const fit = useMemo(() => {
    if (!area || !size) return null;
    const css = frameMetrics?.page ?? size;
    return canvasFit(area, css, { mobile: phone, dpr: window.devicePixelRatio || 1, backing: frameMetrics?.backing });
  }, [area, size, frameMetrics, phone]);
  const directPhoneFit = useMemo(() => {
    if (!area) return { w: PHONE_SIZE.w, h: PHONE_SIZE.h, scale: 1 };
    return canvasFit(area, PHONE_SIZE, { mobile: true, dpr: window.devicePixelRatio || 1 });
  }, [area]);

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex h-11 shrink-0 items-center gap-1 border-b border-line px-2">
        {!direct && (
          <>
            <IconButton icon="arrowLeft" label={t("preview.back")} onClick={() => { dismissSelect(true, false); send({ t: "back" }); }} disabled={!page.back || conn.kind !== "open"} />
            <IconButton icon="arrowRight" label={t("preview.forward")} onClick={() => { dismissSelect(true, false); send({ t: "forward" }); }} disabled={!page.forward || conn.kind !== "open"} />
          </>
        )}
        <IconButton
          icon="retry"
          label={t("preview.reload")}
          onClick={() => {
            if (direct) reloadDirect();
            else {
              dismissSelect(true, false);
              send({ t: "reload" });
            }
          }}
          disabled={direct ? !grant && !iframeSrc : conn.kind !== "open"}
        />
        <form
          className="min-w-0 flex-1"
          onSubmit={(e) => {
            e.preventDefault();
            go(address);
          }}
        >
          <input
            ref={addressField}
            value={address}
            onFocus={(e) => {
              dismissSelect(true, false);
              setEditing(true);
              e.currentTarget.select();
            }}
            onBlur={() => {
              setEditing(false);
              setAddress(direct ? at.current : addressOf(page.url, port) || at.current);
            }}
            onChange={(e) => setAddress(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Escape" && !e.nativeEvent.isComposing && e.nativeEvent.keyCode !== 229) {
                e.preventDefault();
                e.stopPropagation();
                e.currentTarget.blur();
              }
            }}
            aria-label={t("preview.address")}
            spellCheck={false}
            className="h-8 w-full min-w-0 rounded-[8px] bg-field px-2.5 font-mono text-[12px] text-ink outline-none placeholder:text-ink-3 focus:shadow-[0_0_0_1.5px_var(--accent)]"
            data-preview-address
          />
        </form>
        {(direct ? !iframeLoaded : page.loading && conn.kind === "open") && <Spinner />}
        <IconButton icon={phone ? "phone" : "monitor"} label={phone ? t("preview.size_phone") : t("preview.size_desktop")} active={phone} onClick={() => { dismissSelect(true, false); setPhone(!phone); keepPreview(mid, sid, { port, phone: !phone }); }} />
        <IconButton icon="target" label={t("preview.pick")} active={!direct && picking} onClick={() => togglePick(!picking)} disabled={!direct && (conn.kind !== "open" || (temporaryAction !== null && !picking))} />
        <IconButton icon="image" label={t("preview.screenshot")} onClick={shotMenu.open} disabled={temporaryAction !== null || (!direct && conn.kind !== "open")} />
        {shotMenu.anchor && (
          <Menu
            items={[
              { key: "view", label: t("preview.shot_view"), icon: "image", onSelect: () => shoot(false) },
              { key: "full", label: t("preview.shot_full"), icon: "expand", onSelect: () => shoot(true) },
            ]}
            anchor={shotMenu.anchor}
            onClose={shotMenu.close}
            align="right"
            header={key ? t("preview.shot_header") : t("preview.shot_header_save")}
          />
        )}
        {canDirect && (
          <>
            <IconButton icon="more" label={t("preview.more")} onClick={moreMenu.open} />
            {moreMenu.anchor && (
              <Menu
                items={[
                  direct
                    ? {
                        key: "mode_stream",
                        label: t("preview.mode_stream"),
                        icon: "monitor",
                        onSelect: () => {
                          pendingActionRef.current = null;
                          setBar((b) => (b?.kind === "mode_notice" ? null : b));
                          onSelectMode("stream");
                        },
                      }
                    : {
                        key: "mode_direct",
                        label: t("preview.mode_direct"),
                        icon: "web",
                        onSelect: () => {
                          if (temporaryAction) {
                            returnToDirect();
                            return;
                          }
                          pendingActionRef.current = null;
                          setPicking(false);
                          setPicked(null);
                          authRetriesRef.current = 0;
                          setBar((b) => (b?.kind === "mode_notice" ? null : b));
                          onSelectMode("direct");
                        },
                      },
                ]}
                anchor={moreMenu.anchor}
                onClose={moreMenu.close}
                align="right"
              />
            )}
          </>
        )}
      </div>
      {temporaryAction && (
        <PreviewBar
          bar={{ kind: "mode_notice", code: temporaryAction === "pick" ? "switched_for_pick" : "switched_for_shot" }}
          onClose={returnToDirect}
          send={send}
        />
      )}
      {!direct && picking && (
        <div className="flex shrink-0 items-center gap-2 border-b border-line bg-accent/[0.08] px-3 py-1.5 text-[12px] text-ink-2" data-preview-picking>
          <Icon name="target" size={13} className="shrink-0 text-accent-ink" />
          <span className="min-w-0 flex-1 truncate">{t("preview.picking")}</span>
          <button type="button" onClick={() => togglePick(false)} className="shrink-0 rounded-[6px] px-1.5 py-0.5 font-medium whitespace-nowrap text-accent-ink hover:bg-hover">
            {t("preview.cancel")}
          </button>
        </div>
      )}
      {bar && <PreviewBar bar={bar} onClose={() => setBar(null)} send={send} />}
      <div ref={box} className={cx("relative flex min-h-0 flex-1 overflow-hidden", phone ? "items-center justify-center bg-inset p-4" : "items-start justify-start bg-page")}>
        {direct ? (
          <>
            <div
              className={cx("relative overflow-hidden bg-white", phone ? "rounded-[18px] shadow-overlay" : "size-full")}
              style={phone ? { width: directPhoneFit.w, height: directPhoneFit.h } : undefined}
              data-preview-phone-frame={phone ? "" : undefined}
            >
              {iframeSrc && (
                <iframe
                  key={iframeKey}
                  ref={iframeRef}
                  src={iframeSrc}
                  sandbox={DIRECT_IFRAME_SANDBOX}
                  referrerPolicy="no-referrer"
                  title={t("preview.page_label", { title: `localhost:${port}` })}
                  onLoad={() => setIframeLoaded(true)}
                  onError={() => triggerFallback()}
                  className={cx("block border-0 bg-white transition-opacity duration-200", !phone && "size-full", !iframeLoaded && "opacity-0")}
                  style={
                    phone
                      ? {
                          width: PHONE_SIZE.w,
                          height: PHONE_SIZE.h,
                          transform: directPhoneFit.scale < 1 ? `scale(${directPhoneFit.scale})` : undefined,
                          transformOrigin: "top left",
                        }
                      : undefined
                  }
                  data-preview-iframe
                />
              )}
            </div>
            {!iframeLoaded && (
              <div className="pointer-events-none absolute inset-0 flex flex-col items-center justify-center gap-2 text-label text-ink-3">
                <Spinner />
                {t("preview.direct_connecting")}
              </div>
            )}
          </>
        ) : (
          <>
            <canvas
              ref={canvas}
              tabIndex={-1}
              aria-label={t("preview.page_label", { title: page.title || `localhost:${port}` })}
              onPointerDown={onPointerDown}
              onPointerMove={onPointerMove}
              onPointerUp={onPointerUp}
              onPointerCancel={(e) => {
                if (suppressedPointer.current === e.pointerId) suppressedPointer.current = null;
                pointer.current = null;
              }}
              onContextMenu={(e) => e.preventDefault()}
              className={cx(
                "block touch-none bg-white transition-opacity duration-200 select-none",
                phone && "rounded-[18px] shadow-overlay",
                picking ? "cursor-crosshair" : "cursor-default",
                (lost || stopped) && drawn && "opacity-40",
                !drawn && "opacity-0",
              )}
              style={fit ? { width: fit.w, height: fit.h } : undefined}
              data-preview-canvas
            />
            {selectOpen && (
              <SelectListbox
                select={selectOpen}
                pageSize={frameMetrics?.page ?? pageSize.current}
                fit={fit}
                area={area}
                boxRef={box}
                canvasRef={canvas}
                keysRef={keys}
                popupRef={selectPopupRef}
                label={t("preview.select_label")}
                emptyLabel={t("preview.select_empty")}
                onChoose={chooseSelect}
                onDismiss={() => dismissSelect(true, true)}
                onSwallowKeyUp={(k) => swallowKeyUp.current.add(k)}
              />
            )}
            {/* the keyboard's target: typed keys, an input method's text and a paste go to the page from here */}
            <textarea
              ref={keys}
              aria-label={t("preview.keyboard_label")}
              autoCapitalize="off"
              autoCorrect="off"
              spellCheck={false}
              className="pointer-events-none absolute top-0 left-0 size-px resize-none opacity-0"
              onKeyDown={(e) => onKey(e, "down")}
              onKeyUp={(e) => onKey(e, "up")}
              onPaste={(e) => {
                if (selectOpenRef.current) return;
                const text = e.clipboardData.getData("text/plain");
                e.preventDefault();
                if (text) send({ t: "text", text });
              }}
              onCompositionEnd={(e) => {
                if (selectOpenRef.current) {
                  e.currentTarget.value = "";
                  return;
                }
                if (e.data) send({ t: "text", text: e.data });
                e.currentTarget.value = "";
              }}
              onInput={(e) => {
                // a phone's keyboard types without key codes: what landed here goes as text
                const el = e.currentTarget;
                if (selectOpenRef.current) {
                  el.value = "";
                  return;
                }
                if ((e.nativeEvent as InputEvent).isComposing || !el.value) return;
                send({ t: "text", text: el.value });
                el.value = "";
              }}
            />
            {!drawn && !stopped && (
              <div className="absolute inset-0 flex flex-col items-center justify-center gap-2 text-[12.5px] text-ink-3">
                <Spinner />
                {t("preview.connecting", { machine: machineName })}
              </div>
            )}
            {lost && (
              <div className="absolute top-3 left-1/2 flex -translate-x-1/2 items-center gap-2 rounded-full bg-surface px-3 py-1.5 text-[12px] text-ink-2 shadow-overlay" data-preview-lost>
                <Spinner />
                {t("preview.reconnecting")}
              </div>
            )}
            {stopped && (
              <div className="absolute inset-0 flex bg-page/80">
                <Stopped conn={conn} port={port} machineName={machineName} onRetry={() => {
                  setConn({ kind: "connecting" });
                  setReconnect((n) => n + 1);
                }} onGone={onGone} />
              </div>
            )}
          </>
        )}
      </div>
      {picked && key && (
        <LineBox
          where={`${picked.selector} · ${addressOf(picked.url, port)}`}
          bounds={previewBounds}
          onCancel={closeComment}
          onAdd={(body) => {
            addCodeComment(key, elementQuote(picked, { mid, sid, cwd, port }), body);
            closeComment();
          }}
        />
      )}
      {picked && !key && (
        <div className="flex shrink-0 items-center gap-2 border-t border-line px-3 py-2 text-[12px] text-ink-3">
          <span className="min-w-0 flex-1 truncate">{t("preview.no_box")}</span>
          <Button tone="quiet" onClick={closeComment}>
            {t("preview.cancel")}
          </Button>
        </div>
      )}
    </div>
  );
}

/** Why the page is not shown any more, and what to do. */
function Stopped({ conn, port, machineName, onRetry, onGone }: { conn: Conn; port: number; machineName: string; onRetry: () => void; onGone: () => void }) {
  if (conn.kind === "closed") return <Empty icon="web" title={t("preview.closed")} action={<Button icon="retry" onClick={onRetry}>{t("preview.reopen")}</Button>} />;
  if (conn.kind !== "error") return null;
  switch (conn.code) {
    case "no_browser":
      return <Empty icon="web" title={t("preview.no_browser_title", { machine: machineName })} detail={<Words>{t("preview.no_browser_detail")}</Words>} action={<Button icon="retry" onClick={onRetry}>{t("preview.retry")}</Button>} />;
    case "port_gone":
      return (
        <Empty
          icon="web"
          title={t("preview.port_gone", { port })}
          detail={<Words>{t("preview.port_gone_detail")}</Words>}
          action={
            <div className="flex gap-2">
              <Button icon="retry" onClick={onRetry}>{t("preview.retry")}</Button>
              <Button tone="quiet" onClick={onGone}>{t("preview.servers")}</Button>
            </div>
          }
        />
      );
    case "offline":
      return <Empty icon="machine" title={t("preview.offline", { machine: machineName })} action={<Button icon="retry" onClick={onRetry}>{t("preview.retry")}</Button>} />;
    case "node_outdated":
      return <Empty icon="info" title={t("preview.old_title")} detail={<Words>{t("preview.old_detail", { machine: machineName })}</Words>} />;
    default:
      return <Empty icon="info" title={t("preview.open_failed")} detail={conn.error} action={<Button icon="retry" onClick={onRetry}>{t("preview.retry")}</Button>} />;
  }
}

/** A line over the page: a link it wanted to open elsewhere, a load that failed, a dialog it is waiting on. */
function PreviewBar({ bar, onClose, send }: { bar: Bar; onClose: () => void; send: (m: Record<string, unknown>) => void }) {
  const [answer, setAnswer] = useState(bar.kind === "dialog" ? (bar.dialog.default ?? "") : "");
  const row = "flex shrink-0 items-center gap-2 border-b border-line bg-surface px-3 py-2 text-[12.5px] text-ink-2";
  if (bar.kind === "external") {
    const url = safeExternal(bar.url);
    return (
      <div className={row} data-preview-bar="external">
        <Icon name="external" size={13} className="shrink-0 text-ink-3" />
        <span className="line-clamp-2 min-w-0 flex-1 [overflow-wrap:anywhere]" title={bar.url}>
          {t("preview.external", { url: bar.url })}
        </span>
        {url && (
          <a href={url} target="_blank" rel="noopener noreferrer" onClick={onClose} className="shrink-0 rounded-[6px] px-1.5 py-0.5 font-medium whitespace-nowrap text-accent-ink hover:bg-hover">
            {t("preview.open_tab")}
          </a>
        )}
        <IconButton icon="x" label={t("preview.dismiss")} size={24} iconSize={13} onClick={onClose} />
      </div>
    );
  }
  if (bar.kind === "dialog") {
    const d = bar.dialog;
    const answerIt = (accept: boolean) => {
      send({ t: "dialog", accept, text: accept ? answer : "" });
      onClose();
    };
    return (
      <div className={cx(row, "flex-wrap")} data-preview-bar="dialog">
        <Icon name="info" size={13} className="shrink-0 text-ink-3" />
        <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">{d.kind === "beforeunload" ? t("preview.leave") : d.message}</span>
        {d.kind === "prompt" && (
          <input
            autoFocus
            value={answer}
            onChange={(e) => setAnswer(e.target.value)}
            onKeyDown={(e) => {
              if (e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229) return;
              if (e.key === "Enter") {
                e.preventDefault();
                answerIt(true);
              } else if (e.key === "Escape") {
                e.preventDefault();
                e.stopPropagation();
                answerIt(false);
              }
            }}
            className="h-7 min-w-0 flex-1 rounded-[6px] bg-field px-2 text-[12.5px] text-ink outline-none"
          />
        )}
        {d.kind !== "alert" && (
          <Button tone="quiet" onClick={() => answerIt(false)}>
            {t("preview.cancel")}
          </Button>
        )}
        <Button tone="accent" onClick={() => answerIt(true)}>
          {t("preview.ok")}
        </Button>
      </div>
    );
  }
  if (bar.kind === "mode_notice") {
    const text = t(`preview.${bar.code}`);
    const fallback = bar.code === "direct_fallback";
    return (
      <div className={row} data-preview-bar="notice" data-preview-notice={bar.code}>
        <Icon name={fallback ? "warning" : "info"} size={13} className={cx("shrink-0", fallback ? "text-orange" : "text-ink-3")} />
        <span className="line-clamp-2 min-w-0 flex-1 [overflow-wrap:anywhere]" title={text}>
          {text}
        </span>
        {fallback
          ? <IconButton icon="x" label={t("preview.dismiss")} size={24} iconSize={13} onClick={onClose} />
          : <Button tone="secondary" className="touch-hit" onClick={onClose}>{t("preview.return_direct")}</Button>}
      </div>
    );
  }
  const text = bar.kind === "failed" ? t("preview.failed", { error: bar.error }) : bar.kind === "crashed" ? t("preview.crashed") : hasKey(`preview.notice_${bar.code}`) ? t(`preview.notice_${bar.code}`) : bar.code;
  return (
    <div className={row} data-preview-bar={bar.kind}>
      <Icon name="warning" size={13} className="shrink-0 text-orange" />
      <span className="min-w-0 flex-1 truncate" title={text}>
        {text}
      </span>
      {bar.kind !== "notice" && (
        <button type="button" onClick={() => send({ t: "reload" })} className="shrink-0 rounded-[6px] px-1.5 py-0.5 font-medium whitespace-nowrap text-accent-ink hover:bg-hover">
          {t("preview.reload")}
        </button>
      )}
      <IconButton icon="x" label={t("preview.dismiss")} size={24} iconSize={13} onClick={onClose} />
    </div>
  );
}
