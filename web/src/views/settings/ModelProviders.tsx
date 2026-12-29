import { managedProvider } from "../../lib/compatibility";
import { formatTokens } from "../../lib/tokens";
import { Suspense, useEffect, useMemo, useRef, useState } from "react";
import { api, ApiError, enc, errorText } from "../../lib/api";
import { plainErrorText } from "../settings-v2/plain-error-text";
import { agentName, isTraeCli } from "../../lib/agent-kind";
import { agentApprovalModeTitle, codingAgentPermissionHref } from "../../lib/agent-permission-copy";
import { modeTitle } from "../../lib/session-actions";
import { hubHas, useStore } from "../../lib/store";
import { Button, cx, Dialog, EASE, IconButton, Loading, Menu, Spinner, toast, useMenu } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Group, Pill } from "./SettingsParts";
import { MODELS_VIEW_PARAM } from "./models-pages";
import { ChannelAliasNote, ChannelAliasPill, editInChannels, launcherWriteFailed } from "./ChannelAliasNote";
import { LauncherQuota } from "./LauncherQuota";
import { hubHasExt } from "../../lib/extension-api";
import { LAUNCHER_SCOPE_FEATURE } from "../../lib/provider-scope";
import { hostOf, type ProviderView } from "../../lib/providers";
import { referenceState } from "../../lib/secret-reference";
import { forgetProviderNames, providerIdNote, providerTitle } from "../../lib/provider-names";
import { harnessGroups, harnessLabel, scopeSummary } from "../../lib/provider-scope";
import { foundAliases, type EditDraft, type FoundAlias } from "../../lib/provider-paste";
import { localMachines, registrable, type RegisterFrom } from "../../lib/local-launcher";
import { dropImportLink, importLinkHeld, onImportLink } from "../../lib/import-link";
import { linkable } from "../../lib/provider-link";
import { ProviderLinkCopy } from "./ProviderLinkCopy";
import { builtinRows, loadLaunchers, rcFilesOf, rcGroups, syncStateText, type LauncherSync } from "../../lib/launcher-list";
import { lazyDialog, lazyOverlay, useOpened } from "../LazyOverlay";
import { lazyPage } from "../../lib/lazy-page";
import { AgyProfilesSection } from "../machines/AgyProfilesSection";
import { isAgyAccount } from "../../lib/agy-account-group";
import { href, navigate, routePath } from "../../lib/router";
import { formatDate, formatList, t } from "../../i18n";

// ── types (docs/integrations/launchers.md) ───────────────────────────

interface LauncherDetail {
  agent?: string;
  base_url?: string;
  auth?: string;
  models?: { role: string; env: string; model: string }[];
  context_window?: number;
  compact_window?: number;
  effort?: string;
  timeout_ms?: number;
  args?: string[];
  env?: { key: string; value: string }[];
  error?: string;
}

/** GET /api/v1/launchers' entry: a managed provider's fields (lib/providers.ts) plus the ~/.zshrc ones'. */
interface LauncherView extends ProviderView {
  /** zshrc: an rc file's (~/.zshrc, ~/.bashrc); path: a wrapper script on the computer's PATH (#5954); builtin: plain claude (no edit, can't be hidden). */
  source: "zshrc" | "path" | "persona" | "agy" | "builtin" | string;
  agent?: "claude" | "codex" | "agy" | string;
  /** Managed: pi can use it too on the computers in its scope (docs/integrations/pi.md "Persona's model providers"). */
  pi?: boolean;
  /** A managed channel's read-only alias (docs/assistant/execution-spec.md): edited on the Channels card. */
  channel?: string;
  machines?: string[];
  hidden?: boolean;
  /** zshrc: the rc files it was found in; absent from older hubs (all ~/.zshrc). */
  rc_files?: string[];
  /** Machines of `machines` that did not answer this time: their entry is from their last list. */
  stale?: string[];
  /** builtin: Claude Code's version per machine. */
  versions?: Record<string, string>;
  /** Cursor launcher: default permission mode for new sessions (default: bypassPermissions). */
  default_permission_mode?: string;
  definitions?: Record<string, string>;
  details?: Record<string, LauncherDetail>;
}

interface LauncherCheck {
  ok: boolean;
  agent?: string;
  model?: string;
  answer?: string;
  millis: number;
  error?: string;
  /** A registered CLI on a computer whose Persona is too old for it (`node_outdated`): update Persona there. */
  outdated?: boolean;
}

const enLauncher = (n: string) => `/launchers/${enc(n)}`;
const machinePage = (mid: string) => ({ name: "machine", mid, subview: "management" }) as const;
const host = hostOf;

const LauncherExtensionSections = lazyPage(() => import("./ExtensionView").then((m) => m.LauncherExtensionSections));

// The provider wizard and the import open on a click, so their chunks (with ProviderPaste and ProviderScope, which
// only they use) load on the first open, not with every Settings page: about 110 KB of the Settings chunk (#8840).
// The wizard stays mounted once opened, as before: it keeps what each opening started (ProviderWizard.tsx).
const ProviderWizard = lazyOverlay(() => import("./ProviderWizard").then((m) => m.ProviderWizard));
const ProviderImport = lazyDialog(() => import("./ProviderImport").then((m) => m.ProviderImport));

/** Forgets `add` / `launcher` once what they opened is closed, so going back or reloading does not open it again. */
function dropLinkParams() {
  const q = new URLSearchParams(location.search);
  if (!q.has("add") && !q.has("launcher")) return;
  q.delete("add");
  q.delete("launcher");
  q.set(MODELS_VIEW_PARAM, "connections"); // the providers' page, which those two opened (settings/models-pages.ts)
  history.replaceState(history.state, "", `${location.pathname}?${q.toString()}`);
}

export function Models() {
  const machines = useStore((s) => s.machines);
  const [list, setList] = useState<LauncherView[] | null>(null);
  const [sync, setSync] = useState<LauncherSync[]>([]);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [query, setQuery] = useState("");
  // an import link this page was opened with (#5420, lib/import-link.ts): Add opens on it. Read without taking it
  // (StrictMode runs this twice), then forgotten there once mounted; closing the wizard forgets it here too.
  const [link, setLink] = useState(importLinkHeld);
  // `?add=1` opens the wizard, `?launcher=<name>` one provider: where "Connect a model" / "Change the key" lead (lib/readiness.ts)
  const [open, setOpen] = useState<string | null>(() => (link ? null : new URLSearchParams(location.search).get("launcher")?.trim() || null));
  // set for a computer's own launcher whose name is also registered for other computers: which computer's to read
  const [openOn, setOpenOn] = useState<string | null>(null);
  // the launcher found on a computer that is being registered as its own CLI
  const [register, setRegister] = useState<RegisterFrom | null>(null);
  const [editing, setEditing] = useState<LauncherView | "new" | null>(() => (link || new URLSearchParams(location.search).get("add") === "1" ? "new" : null));
  // the provider whose import link is being copied (#5420)
  const [copying, setCopying] = useState<LauncherView | null>(null);
  const [importing, setImporting] = useState(false);
  // the import opened for one alias the wizard found (#5193); null: the computer's whole list
  const [importAlias, setImportAlias] = useState<FoundAlias | null>(null);
  // what a stored provider opens with when a paste goes on with it
  const [editDraft, setEditDraft] = useState<EditDraft | null>(null);
  // One opened while the page is up (pasted over it) opens Add in place of a provider's details, but never over a
  // dialog with something typed in it (the wizard, the copy dialog, the alias import): it waits, held, until that closes.
  const busy = editing !== null || copying !== null || importing;
  const wizardOpened = useOpened(editing !== null);
  const busyNow = useRef(busy);
  busyNow.current = busy;
  const takeLink = (l: string) => {
    dropImportLink();
    setOpen(null);
    setRegister(null);
    setImportAlias(null);
    setEditDraft(null);
    setLink(l);
    setEditing("new");
  };
  useEffect(() => {
    dropImportLink();
    return onImportLink((l) => (busyNow.current ? toast(t("settings-providerlink.link_waits"), "info") : takeLink(l)));
  }, []);
  useEffect(() => {
    const l = importLinkHeld();
    if (!busy && l) takeLink(l);
  }, [busy]);

  // the list read again; rejects when it couldn't be
  const refresh = () => loadLaunchers<LauncherView>(undefined, true).then((r) => (setList(r.launchers), setSync(r.sync ?? []), r.launchers));
  const load = () => {
    setLoading(true);
    setError("");
    return refresh()
      .catch((e) => setError(errorText(e)))
      .finally(() => setLoading(false));
  };
  useEffect(() => void load(), []);
  const found = useMemo(() => foundAliases(list ?? [], machines), [list, machines]);
  const closeWizard = () => (setEditing(null), setEditDraft(null), setLink(null), setRegister(null), dropLinkParams());
  // The wizard swaps to a stored provider the paste matched; one added since this list loaded is in a fresh one.
  const editWith = async (name: string, draft: EditDraft) => {
    const find = (ls?: LauncherView[] | null) => ls?.find((l) => managedProvider(l.source) && l.name === name);
    let l = find(list);
    if (!l) {
      try {
        l = find(await refresh());
      } catch (e) {
        return toast(t("settings.launchers_failed", { error: errorText(e) }), "error");
      }
    }
    if (!l) return toast(t("settings-providerpaste.provider_missing", { name }), "error");
    setLink(null);
    // a channel's alias is edited on its channel: the wizard would only be refused (err_alias_read_only)
    if (l.channel) return (closeWizard(), editInChannels(l.channel));
    setEditDraft(draft);
    setEditing(l);
  };

  const name = (id: string) => sync.find((s) => s.machine === id)?.name || machines.find((m) => m.id === id)?.name || id;
  const shown = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!list || !q) return list ?? [];
    return list.filter((l) => [l.name, l.display_name, providerTitle(l), isTraeCli(l.name) ? "traecli" : undefined, l.model, l.small_model, l.base_url,
      ...(l.machines ?? []).map(name)].some((v) => v?.toLowerCase().includes(q)));
  }, [list, query, machines, sync]);
  const managed = shown.filter((l) => managedProvider(l.source));
  const builtin = builtinRows(shown);
  const rc = rcGroups(shown);
  // a wrapper script on PATH or a runtime's launcher (agy, omp): a computer's, but not from an rc file
  const onPath = shown.filter((l) => !managedProvider(l.source) && l.source !== "builtin" && l.source !== "zshrc" && !l.hidden);
  const hidden = shown.filter((l) => !managedProvider(l.source) && l.hidden);
  // the machines that did not answer this time, named on the entries they gave before
  const staleMark = (ids?: string[]) =>
    ids?.length ? <Pill tone="orange">{t("settings.stale", { machines: formatList(ids.map(name), { type: "conjunction", style: "narrow" }) })}</Pill> : null;

  // a name registered as a computer's own CLI may be listed twice: the registration, and the other computers' own
  const registered = useMemo(() => new Set((list ?? []).filter((l) => managedProvider(l.source)).map((l) => l.name)), [list]);
  const openRow = (l: LauncherView) => {
    const own = !managedProvider(l.source) && registered.has(l.name);
    setOpenOn(own ? l.machines?.find((id) => machines.some((m) => m.id === id && m.online)) ?? l.machines?.[0] ?? null : null);
    setOpen(l.name);
  };
  const onComputers = (l: LauncherView) => (l.local && l.share === "selected" ? l.scope_machines : l.machines);
  const computerNames = (l: LauncherView) => formatList((onComputers(l) ?? []).map(name), { type: "conjunction", style: "narrow" });
  // a registration and the computers' own of its name look alike: only the computer tells them apart
  const sameNamed = (l: LauncherView) => !!onComputers(l)?.length && (l.local || (!managedProvider(l.source) && registered.has(l.name)));

  const row = (l: LauncherView) => (
    <button key={`${managedProvider(l.source) ? "persona" : "computer"}/${l.name}`} type="button" onClick={() => openRow(l)} className="flex w-full items-center gap-3 px-4 py-2.5 text-left transition-colors hover:bg-hover">
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-2">
          <span className={cx("truncate text-[13px] font-medium text-ink", !l.display_name && providerTitle(l) === l.name && "font-mono")}>{providerTitle(l)}</span>
          {managedProvider(l.source) && <Pill tone="accent">Persona</Pill>}
          {l.local && <Pill>{t("settings-providerlocal.title")}</Pill>}
          {l.channel && <ChannelAliasPill channel={l.channel} />}
          {managedProvider(l.source) && l.pi && <span title={t("settings.pi_too_title")}><Pill>{t("settings.pi_too")}</Pill></span>}
          {l.source === "agy" && <Pill>Antigravity Runtime</Pill>}
          {l.kind === "api" && <Pill>{t("settings.direct_api")}</Pill>}
          {staleMark(l.stale)}
        </div>
        <div className="mt-0.5 flex min-w-0 items-center gap-2 text-[11.5px] text-ink-3">
          {l.display_name && l.name !== "traex" && <span className="shrink-0 font-mono">{l.name}</span>}
          {l.local && <span className="truncate font-mono">{l.program || "claude"}</span>}
          {l.model && <span className="truncate font-mono text-ink-2">{l.model}</span>}
          {host(l.base_url) && <span className="truncate">{host(l.base_url)}</span>}
          {sameNamed(l) && <span data-testid="launcher-computers" className="max-w-[60%] shrink-0 truncate sm:hidden">{computerNames(l)}</span>}
        </div>
      </div>
      {!!onComputers(l)?.length && <span className="hidden max-w-[200px] shrink-0 truncate text-[11.5px] text-ink-3 sm:block">{computerNames(l)}</span>}
      <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />
    </button>
  );

  return (
    <>
      <div className="mb-8">
        <h2 className="mb-1 px-1 text-[15px] font-semibold text-ink">{t("settings-nav.tab_providers")}</h2>
        <div className="mb-4 flex items-center gap-2">
        <label className="flex h-9 min-w-0 flex-1 items-center gap-2 rounded-control bg-surface px-3 shadow-btn focus-within:shadow-[inset_0_0_0_1px_var(--accent)]">
          <Icon name="search" size={13} stroke={2} className="text-ink-3" />
          <input value={query} onChange={(e) => setQuery(e.target.value)} placeholder={t("settings.search_placeholder")} className="min-w-0 flex-1 bg-transparent text-[13px] text-ink outline-none placeholder:text-ink-3" aria-label={t("settings.search_providers")} />
          {query && <IconButton icon="x" label={t("settings.clear")} size={22} iconSize={12} onClick={() => setQuery("")} />}
        </label>
        {list && (
          // for people who already run claude from aliases on a computer: turns them into providers (the dialog explains when there is no computer)
          <Button tone="secondary" icon="download" title={t("settings-providerimport.title")} onClick={() => (setImportAlias(null), setImporting(true))}>
            <span className="max-sm:sr-only">{t("settings-providerimport.import")}</span>
          </Button>
        )}
        <Button tone="accent" icon="plus" onClick={() => setEditing("new")}>
          <span className="max-sm:hidden">{t("settings.add_provider")}</span>
          <span className="sm:hidden">{t("settings.add_provider_short")}</span>
        </Button>
      </div>
      {!list && !error && <Loading />}
      {error && <div className="mb-4 flex items-center gap-3">
        <p role="alert" className="min-w-0 flex-1 text-[13px] break-words text-red">{t("settings.launchers_failed", { error })}</p>
        <Button icon="retry" onClick={() => void load()} busy={loading}>{t("settings.retry")}</Button>
      </div>}
      {list && query && shown.length === 0 && <p className="py-10 text-center text-[13px] text-ink-3">{t("settings.no_matching_providers", { query })}</p>}
      {list && (!query || managed.length > 0) && (
        <Group title={t("settings.managed_title")} footer={managed.length ? t("settings.managed_footer") : undefined}>
          {managed.length ? <ManagedRows list={managed} row={row} /> : <p className="px-4 py-3 text-[12.5px] text-ink-3">{t("settings.managed_empty")}</p>}
        </Group>
      )}
      {builtin.length > 0 && (
        <Group title={t("settings.builtin_title")} footer={t("settings.builtin_footer")}>
          {builtin.map((b) => (
            // its page tests it and hides it in Persona (#4384), as an rc-file launcher's does
            <button key={`${b.name}/${b.machine}`} type="button" onClick={() => (setOpenOn(null), setOpen(b.name))} className="flex w-full items-center gap-3 px-4 py-2.5 text-left transition-colors hover:bg-hover">
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2">
                  <span className="truncate text-[13px] font-medium text-ink">{t("settings.builtin_row", { name: b.name, machine: name(b.machine) })}</span>
                  {b.stale && <Pill tone="orange">{t("settings.stale_mark")}</Pill>}
                </div>
                <div className="mt-0.5 truncate font-mono text-[11.5px] text-ink-3">{b.version ? `Claude Code ${b.version}` : "Claude Code"}</div>
              </div>
              <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />
            </button>
          ))}
        </Group>
      )}
      {rc.map((g, i) => (
        <Group key={g.files} title={t("settings.zshrc_title", { file: g.files })} footer={i === rc.length - 1 ? t("settings.zshrc_footer") : undefined}>
          {g.launchers.map(row)}
        </Group>
      ))}
      {onPath.length > 0 && (
        <Group title={t("settings.path_title")} footer={t("settings.path_footer")}>
          {onPath.map(row)}
        </Group>
      )}
      {hidden.length > 0 && (
        <Group title={t("settings.hidden_title")} footer={t("settings.hidden_footer")}>
          {hidden.map(row)}
        </Group>
      )}
      {list && !query && sync.length > 0 && (
        <Group title={t("settings.sync_title")} footer={t("settings.sync_footer")}>
          {sync.map((s) => {
            const st = syncStateText(s);
            return (
              <div key={s.machine} className="flex items-center gap-3 px-4 py-2.5">
                <div className="min-w-0 flex-1">
                  <div className="truncate text-[13px] text-ink">{name(s.machine)}</div>
                  {st.detail && <div className={cx("mt-0.5 truncate text-[11.5px]", s.state === "error" ? "text-red" : "text-ink-3", s.state === "ok" && "font-mono")} title={st.detail}>{st.detail}</div>}
                </div>
                <Pill tone={st.tone}>{st.label}</Pill>
              </div>
            );
          })}
        </Group>
      )}
      <LauncherDetailDialog
        name={open}
        machine={open === null ? null : openOn}
        onClose={() => (setOpen(null), dropLinkParams())}
        onAddProvider={() => {
          setOpen(null);
          dropLinkParams();
          setEditing("new");
        }}
        onRegister={(l) => {
          setOpen(null);
          setRegister({ name: l.name, machines: l.machines ?? [], shell: l.source === "zshrc" });
          setEditing("new");
        }}
        onChanged={() => void load()}
        onEdit={(l) => {
          setOpen(null);
          if (l.channel) editInChannels(l.channel);
          else setEditing(l);
        }}
        onCopyLink={(l) => {
          setOpen(null);
          setCopying(l);
        }}
      />
      {wizardOpened && <ProviderWizard open={editing !== null} existing={editing} draft={editDraft} link={link} found={found} register={register} onClose={closeWizard} onSaved={() => void load()}
        onImportAlias={(a) => (closeWizard(), setImportAlias(a), setImporting(true))} onEditWith={(name, draft) => void editWith(name, draft)} />}
      <ProviderImport open={importing} machine={importAlias?.machine} alias={importAlias?.name} onClose={() => setImporting(false)} onImported={() => void load()} />
      <ProviderLinkCopy provider={copying} onClose={() => (setCopying(null), dropLinkParams())} />
      </div>
    </>
  );
}

export function LauncherDetailDialog({ name, machine = null, onClose, onChanged, onEdit, onAddProvider, onCopyLink, onRegister }: {
  name: string | null;
  /** Read that computer's own launcher of the name, not the registration of it for other computers. */
  machine?: string | null;
  onClose: () => void;
  onChanged: () => void;
  onEdit: (l: LauncherView) => void;
  /** Fallback when `?launcher=<name>` returns 404: close the dead-end detail dialog and open the Add Provider wizard. */
  onAddProvider?: () => void;
  /** "Copy import link" in its ⋯ (#5420): this dialog closes and the copy dialog opens for the provider. */
  onCopyLink?: (l: LauncherView) => void;
  /** "Register as local launcher" on a launcher found on a computer. */
  onRegister?: (l: LauncherView) => void;
}) {
  const machines = useStore((s) => s.machines);
  const assistantTier = useStore((s) => s.assistant?.permission_tier);
  const assistantTierExplicit = useStore((s) => s.assistant?.permission_tier_explicit);
  const unifiedManager = useStore((s) => s.assistant?.manager);
  const [persistedModelTier, setPersistedModelTier] = useState<string | undefined>(undefined);
  const more = useMenu();
  const [l, setL] = useState<LauncherView | null>(null);
  const [error, setError] = useState("");
  const [notFound, setNotFound] = useState(false);
  const [checks, setChecks] = useState<Record<string, LauncherCheck | null>>({});
  const [confirm, setConfirm] = useState(false);
  // what still names an rc-file launcher, asked when its Hide is confirmed: they keep running on it (#4661)
  const [uses, setUses] = useState<string[] | null>(null);
  const [showDef, setShowDef] = useState(false);
  const [refreshingModels, setRefreshingModels] = useState(false);
  const [modelRefreshFailed, setModelRefreshFailed] = useState(false);
  const [savingDefaultMode, setSavingDefaultMode] = useState(false);
  const [busyEntries, setBusyEntries] = useState<ReadonlySet<string>>(() => new Set());
  const actionInflight = useRef(new Map<string, Promise<void>>());
  const alive = useRef(true);
  const openSeq = useRef(0);
  const openToken = useRef(0);
  const modelRefresh = useRef<AbortController | null>(null);
  const mname = (id: string) => machines.find((m) => m.id === id)?.name ?? id;
  // extensions draw a section here (docs/extensions/extensions.md "Declarative UI" launcher_section)
  const hasExtensions = useStore((s) => hubHasExt(s.features, "manager"));
  // a registration needs a device scope (lib/provider-scope.ts)
  const scoped = useStore((s) => hubHas(s.features, LAUNCHER_SCOPE_FEATURE));

  // The dialog stays mounted from one launcher to the next: an answer or a test result for a name it no longer shows
  // is dropped, or the body (and Delete) would be another launcher's under this one's title (#5374).
  const entry = machine ? `${name}?machine=${enc(machine)}` : name;
  const actionBusy = entry !== null && busyEntries.has(entry);
  const shown = useRef(entry);
  shown.current = entry;
  useEffect(() => {
    alive.current = true;
    return () => { alive.current = false; };
  }, []);
  useEffect(() => {
    openToken.current = entry === null ? 0 : ++openSeq.current;
  }, [entry]);
  useEffect(() => {
    setL(null);
    setError("");
    setNotFound(false);
    setChecks({});
    setConfirm(false);
    setUses(null);
    setShowDef(false);
    setRefreshingModels(false);
    setModelRefreshFailed(false);
    setSavingDefaultMode(false);
    setPersistedModelTier(undefined);
    more.close();
    if (!name) return;
    let live = true;
    api<{ launcher: LauncherView }>(`${enLauncher(name)}${machine ? `?machine=${enc(machine)}` : ""}`)
      .then((r) => {
        if (!live) return;
        setL(r.launcher);
        if (r.launcher.agent === "cursor" && !assistantTierExplicit && assistantTier) {
          // Older 3-tier managers omit permission_tier_explicit on /assistant; /model-config only projects
          // permission_tier when explicitly persisted, distinguishing configured vs unconfigured managers.
          api<{ permission_tier?: string }>("/model-config")
            .then((mc) => {
              if (live && typeof mc.permission_tier === "string" && mc.permission_tier !== "") {
                setPersistedModelTier(mc.permission_tier);
              }
            })
            .catch(() => {});
        }
      })
      .catch((e) => {
        if (!live) return;
        if (e instanceof ApiError && e.status === 404) {
          setNotFound(true);
          dropLinkParams();
          return;
        }
        setError(errorText(e));
      });
    return () => {
      live = false;
      modelRefresh.current?.abort();
      modelRefresh.current = null;
    };
  }, [name, machine, assistantTier, assistantTierExplicit]);

  const unifiedTier = assistantTierExplicit ? assistantTier : persistedModelTier;

  const refreshModels = async () => {
    if (!l?.model_sync || modelRefresh.current) return;
    const controller = new AbortController();
    modelRefresh.current = controller;
    const current = () => modelRefresh.current === controller && shown.current === entry;
    setRefreshingModels(true);
    setModelRefreshFailed(false);
    try {
      const { launcher } = await api<{ launcher: LauncherView }>(`${enLauncher(l.name)}/refresh-models`, { method: "POST", signal: controller.signal });
      if (!current()) return;
      if (launcher.model_sync) setL(launcher);
      if (launcher.model_sync?.state === "ready") onChanged();
      else setModelRefreshFailed(true);
    } catch {
      if (current()) setModelRefreshFailed(true);
    } finally {
      if (current()) {
        modelRefresh.current = null;
        setRefreshingModels(false);
      }
    }
  };

  const saveCursorDefaultMode = async (next: string) => {
    if (!l || savingDefaultMode) return;
    const asked = entry;
    setSavingDefaultMode(true);
    setError("");
    try {
      const { launcher } = await api<{ launcher: LauncherView }>(enLauncher(l.name), {
        method: "PUT",
        json: { default_permission_mode: next },
      });
      if (shown.current !== asked) return;
      setL((prev) => (prev ? { ...prev, ...launcher, default_permission_mode: launcher.default_permission_mode ?? next } : launcher));
      toast(t("settings.cursor_default_permission_mode_saved"));
      onChanged();
    } catch (e) {
      if (shown.current === asked) setError(errorText(e));
    } finally {
      if (shown.current === asked) setSavingDefaultMode(false);
    }
  };

  // machines whose launcher sets the same, once
  const groups = useMemo(() => {
    const out: { ids: string[]; d: LauncherDetail }[] = [];
    for (const [id, d] of Object.entries(l?.details ?? {}).sort()) {
      const g = out.find((x) => JSON.stringify(x.d) === JSON.stringify(d));
      if (g) g.ids.push(id);
      else out.push({ ids: [id], d });
    }
    return out;
  }, [l]);

  // a registration is tested on the computers it is registered for: elsewhere the name is the computer's own launcher
  const testOn = l?.local ? localMachines(l, machines) : managedProvider(l?.source) ? [""] : (l?.machines ?? []).filter((id) => machines.find((m) => m.id === id)?.online !== false);
  // found on a computer, under a name registered for others: by name, a delete or a quota would reach the registration
  const twin = !!l && !!machine && !managedProvider(l.source);
  const running = Object.values(checks).some((c) => c === null);
  const check = async () => {
    if (!l) return;
    const asked = entry;
    setChecks(Object.fromEntries(testOn.map((id) => [id, null])));
    await Promise.all(
      testOn.map(async (id) => {
        let c: LauncherCheck;
        try {
          c = (await api<{ check: LauncherCheck }>(`${enLauncher(l.name)}/check${id ? `?machine=${enc(id)}` : ""}`, { method: "POST" })).check;
        } catch (e) {
          c = { ok: false, millis: 0, error: errorText(e), outdated: l.local && e instanceof ApiError && e.code === "node_outdated" };
        }
        if (shown.current === asked) setChecks((x) => ({ ...x, [id]: c }));
      }),
    );
  };

  const askRemove = () => {
    if (actionBusy) return;
    setConfirm((c) => !c);
    if (!l || !name || managedProvider(l.source) || uses !== null) return;
    const asked = entry;
    api<{ uses?: string[] }>(`${enLauncher(name)}/uses`)
      .then((r) => shown.current === asked && setUses(r.uses ?? []))
      .catch(() => {}); // an older hub: the plain confirmation, as before
  };

  const runAction = (target: string, action: (token: number) => Promise<void>): Promise<void> => {
    const existing = actionInflight.current.get(target);
    if (existing) return existing;
    const token = openToken.current;
    const mark = (busy: boolean) => {
      if (!alive.current) return;
      setBusyEntries((prev) => {
        if (prev.has(target) === busy) return prev;
        const next = new Set(prev);
        if (busy) next.add(target);
        else next.delete(target);
        return next;
      });
    };
    mark(true);
    let task: Promise<void>;
    task = action(token).finally(() => {
      if (actionInflight.current.get(target) === task) {
        actionInflight.current.delete(target);
        mark(false);
      }
    });
    actionInflight.current.set(target, task);
    return task;
  };
  const remove = () => {
    if (!l || !entry) return Promise.resolve();
    const target = entry;
    const existing = actionInflight.current.get(target);
    if (existing) return existing;
    return runAction(target, async (token) => {
      try {
        await api(enLauncher(l.name), { method: "DELETE" });
        forgetProviderNames();
        onChanged();
        if (shown.current !== target || openToken.current !== token) return;
        toast(managedProvider(l.source) ? t("settings.deleted", { name: providerTitle(l) }) : t("settings.hid", { name: providerTitle(l) }), "ok");
        onClose();
      } catch (e) {
        launcherWriteFailed(e, l.channel);
      }
    });
  };
  const restore = () => {
    if (!l || !entry) return Promise.resolve();
    const target = entry;
    const existing = actionInflight.current.get(target);
    if (existing) return existing;
    return runAction(target, async (token) => {
      try {
        await api(`${enLauncher(l.name)}/restore`, { method: "POST" });
        forgetProviderNames();
        onChanged();
        if (shown.current !== target || openToken.current !== token) return;
        toast(t("settings.restored", { name: providerTitle(l) }), "ok");
        onClose();
      } catch (e) {
        toast(plainErrorText(e), "error");
      }
    });
  };

  return (
    <Dialog
      open={name !== null}
      onClose={onClose}
      width={620}
      // a provider's display name with its startup ID after it (#5029); an rc alias, or one not read yet, by its ID
      title={l && providerIdNote(l) ? <>{providerTitle(l)} <span className="font-mono text-[11.5px] font-normal text-ink-3">{providerIdNote(l)}</span></> : <span className="font-mono">{name ? providerTitle(l ?? { name }) : name}</span>}
      footer={
        l ? (
          <>
            {l.channel || (twin && !l.hidden) ? null : l.hidden ? (
              <Button tone="secondary" busy={actionBusy} disabled={actionBusy} onClick={() => void restore()}>
                {t("settings.restore")}
              </Button>
            ) : (
              <span className="relative">
                <Button tone="quiet" icon={managedProvider(l.source) ? "x" : undefined} disabled={actionBusy} onClick={askRemove} className="text-red enabled:hover:text-red">
                  {managedProvider(l.source) ? t("settings.delete_provider") : t("settings.hide_in_persona")}
                </Button>
                {/* the confirmation comes up right at the button (like the app), not as another dialog */}
                {confirm && (
                  <span className="absolute bottom-full left-0 mb-1.5 flex flex-col items-start gap-1 rounded-[12px] bg-surface p-1 shadow-overlay" style={{ animation: `pop-in 160ms ${EASE} both` }}>
                    {!managedProvider(l.source) && !!uses?.length && <span className="w-72 px-1 text-[12px] text-ink-2">{t("settings.hide_uses", { uses: uses.join(", ") })}</span>}
                    <Button tone="danger" busy={actionBusy} disabled={actionBusy} onClick={() => void remove()}>
                      {managedProvider(l.source) ? t("settings.confirm_delete") : t("settings.confirm_hide")}
                    </Button>
                  </span>
                )}
              </span>
            )}
            <span className="flex-1" />
            {onCopyLink && linkable(l) && (
              <>
                <IconButton icon="more" label={t("settings-providerlink.more")} size={32} onClick={more.open} active={!!more.anchor} />
                {more.anchor && (
                  <Menu anchor={more.anchor} onClose={more.close} side="top" align="right" width={220}
                    items={[{ key: "copy-link", label: t("settings-providerlink.copy_link"), icon: "link", onSelect: () => onCopyLink(l) }]} />
                )}
              </>
            )}
            {managedProvider(l.source) && !l.channel && (
              <Button tone="secondary" disabled={actionBusy} onClick={() => onEdit(l)}>
                {t("settings.edit")}
              </Button>
            )}
            <Button tone="primary" icon={running ? undefined : "run"} busy={running} disabled={testOn.length === 0 || actionBusy} onClick={() => void check()}>
              {Object.keys(checks).length ? t("settings.test_again") : t("settings.test")}
            </Button>
          </>
        ) : notFound ? (
          <>
            <span className="flex-1" />
            <Button tone="quiet" onClick={onClose}>
              {t("ui-atoms.close")}
            </Button>
            {onAddProvider && (
              <Button tone="primary" icon="plus" onClick={onAddProvider}>
                {t("settings.add_provider")}
              </Button>
            )}
          </>
        ) : null
      }
    >
      {!l && !error && !notFound && <Loading />}
      {notFound && name && (
        <p className="text-meta leading-relaxed text-ink-2" data-testid="launcher-not-found">
          {name.trim().toLowerCase() === "claude"
            ? t("settings.launcher_claude_not_found")
            : t("settings.launcher_not_found", { name })}
        </p>
      )}
      {error && <p className="text-meta text-red">{error}</p>}
      {l && (
        <div className="flex max-h-[62vh] flex-col gap-4 overflow-y-auto pr-1">
          {l.channel && <ChannelAliasNote channel={l.channel} onLeave={onClose} />}
          {twin && <p className="rounded-card bg-inset p-3 text-submeta leading-relaxed text-ink-2 shadow-hairline">{t("settings-providerlocal.twin_note", { name: l.name, machine: formatList((l.machines ?? []).map(mname), { type: "conjunction", style: "narrow" }) })}</p>}
          <div className="flex flex-wrap items-center gap-1.5">
            <Pill tone={managedProvider(l.source) ? "accent" : undefined}>
              {managedProvider(l.source) ? t("settings.managed")
                : l.source === "agy" ? "Antigravity Runtime (agy acp)"
                : l.source === "path" ? t("settings.path_script")
                : l.source === "builtin" ? t("settings.builtin_launcher")
                : l.source === "zshrc" ? t("settings.zshrc_function", { file: rcFilesOf(l).join(" / ") })
                : t("settings.unknown_launcher_source")}
            </Pill>
            {(l.machines ?? []).map((id) => (
              <Pill key={id} tone={l.stale?.includes(id) ? "orange" : undefined}>{l.stale?.includes(id) ? `${mname(id)} · ${t("settings.stale_mark")}` : mname(id)}</Pill>
            ))}
            {l.hidden && <Pill>{t("settings.hidden")}</Pill>}
          </div>

          {onRegister && scoped && !twin && registrable(l) && (
            <div className="flex flex-wrap items-center gap-2 rounded-card bg-inset p-3 shadow-hairline">
              <p className="min-w-0 flex-1 basis-52 text-submeta leading-relaxed text-ink-2">{t("settings-providerlocal.register_hint")}</p>
              <Button tone="secondary" className="whitespace-nowrap" disabled={actionBusy} onClick={() => onRegister(l)}>
                {t("settings-providerlocal.register")}
              </Button>
            </div>
          )}

          {l.agent === "cursor" && (
            <KV title={t("settings.cursor_default_permission_mode_title")}>
              {unifiedTier ? (
                <>
                  <div className="flex flex-wrap items-center justify-between gap-2 py-1.5">
                    <span className="text-submeta text-ink-2">
                      {t("settings.cursor_default_permission_mode_label")}
                    </span>
                    <span className="text-submeta font-medium text-ink">
                      {agentApprovalModeTitle(l.default_permission_mode ?? unifiedTier)}
                    </span>
                  </div>
                  <p className="pb-1.5 text-submeta leading-relaxed text-ink-3">
                    {t("settings-agent-permissions.unified_cursor_hint")}{" "}
                    <button
                      type="button"
                      className="text-accent-ink underline hover:opacity-80"
                      onClick={() => { onClose(); navigate(codingAgentPermissionHref(unifiedManager)); }}
                    >
                      {t("settings-agent-permissions.open_settings")}
                    </button>
                  </p>
                </>
              ) : (
                <>
                  <div className="flex flex-wrap items-center justify-between gap-2 py-1.5">
                    <label htmlFor="cursor-default-permission-mode" className="text-submeta text-ink-2">
                      {t("settings.cursor_default_permission_mode_label")}
                    </label>
                    <select
                      id="cursor-default-permission-mode"
                      value={l.default_permission_mode ?? "bypassPermissions"}
                      disabled={savingDefaultMode}
                      onChange={(e) => void saveCursorDefaultMode(e.target.value)}
                      className="rounded-control border border-hairline bg-surface px-2.5 py-1.5 text-submeta text-ink"
                    >
                      {(["bypassPermissions", "acceptEdits", "plan", "default"] as const).map((m) => (
                        <option key={m} value={m}>{modeTitle(m)}</option>
                      ))}
                    </select>
                  </div>
                  <p className="pb-1.5 text-submeta leading-relaxed text-ink-3">
                    {t("settings.cursor_default_permission_mode_hint")}
                  </p>
                </>
              )}
            </KV>
          )}

          {l.model_sync && (
            <KV title={t("settings.model_list")}>
              <div className="flex flex-wrap items-center justify-between gap-2 py-1.5">
                <div role="status" className="text-submeta text-ink-2">
                  {l.model_sync.synced_at ? (
                    <>
                      <div>{t("settings.model_sync_last")}</div>
                      <time dateTime={l.model_sync.synced_at}>{formatDate(l.model_sync.synced_at, { dateStyle: "medium", timeStyle: "short" })}</time>
                    </>
                  ) : t("settings.model_sync_never")}
                </div>
                <Button tone="secondary" icon={refreshingModels ? undefined : "retry"} busy={refreshingModels} className="min-h-11" onClick={() => void refreshModels()}>
                  {refreshingModels ? t("settings.model_sync_refreshing") : t("settings.model_sync_refresh")}
                </Button>
              </div>
              {!refreshingModels && (modelRefreshFailed || l.model_sync.state === "failed") && (
                <p role="alert" className="py-2 text-submeta text-red">{t("settings.model_sync_failed")}</p>
              )}
              {!!l.model_sync.unlisted_models?.length && (
                <div className="py-2">
                  <p className="text-submeta text-ink-2">{t("settings.model_sync_unlisted_note")}</p>
                  <ul>
                    {l.model_sync.unlisted_models.map((id) => (
                      <li key={id} className="flex flex-wrap items-center gap-2 py-1.5">
                        <code className="min-w-0 break-all text-submeta text-ink">{id}</code>
                        <Pill tone="orange" wrap>{t("settings.model_sync_unlisted")}</Pill>
                      </li>
                    ))}
                  </ul>
                </div>
              )}
            </KV>
          )}

          {/* how much is left comes before trying it, as in the app */}
          {l.kind !== "api" && !l.local && !twin && (managedProvider(l.source) || l.source === "zshrc" || l.source === "path") && <LauncherQuota name={l.name} />}

          {Object.keys(checks).length > 0 && (
            <KV title={t("settings.availability")}>
              {Object.entries(checks).map(([id, c]) => (
                <div key={id} className="flex items-start gap-2.5 py-1.5">
                  <span className="mt-0.5 flex size-4 shrink-0 items-center justify-center">{c === null ? <Spinner /> : <Icon name={c.ok ? "check" : "x"} size={13} stroke={2.6} className={c.ok ? "text-green" : "text-red"} />}</span>
                  <div className="min-w-0 flex-1">
                    <div className="flex items-baseline gap-2 text-meta">
                      <span className="font-medium text-ink">{id ? mname(id) : t("settings.hub_machine_title")}</span>
                      {c && <span className="text-ink-3 tabular-nums">{t("settings.elapsed_seconds", { seconds: (c.millis / 1000).toFixed(c.millis >= 10_000 ? 0 : 1) })}</span>}
                    </div>
                    {c === null ? (
                      <div className="text-submeta text-ink-3">{t("settings.requesting")}</div>
                    ) : c.ok ? (
                      <div className="truncate text-submeta text-ink-3">{[c.model, c.answer && t("settings.answered", { answer: c.answer })].filter(Boolean).join(" · ")}</div>
                    ) : c.outdated ? (
                      <div className="text-submeta leading-relaxed text-red">
                        <p>{t("settings-providerlocal.node_outdated", { machine: mname(id) })}</p>
                        <a href={href(machinePage(id))} className="touch-hit inline-block text-accent-ink hover:underline"
                          onClick={(e) => (e.preventDefault(), onClose(), navigate(routePath(machinePage(id))))}>
                          {t("settings-providerlocal.open_computer", { machine: mname(id) })}
                        </a>
                      </div>
                    ) : (
                      <pre className="mt-0.5 whitespace-pre-wrap break-all font-mono text-[11px] text-red">{c.error}</pre>
                    )}
                  </div>
                </div>
              ))}
            </KV>
          )}

          {l.local && (
            <KV title={t("settings.config")}>
              <KVRow k={t("settings.access")} v={t("settings-providerlocal.title")} />
              <KVRow k={t("settings-providerlocal.program")} v={l.program || "claude"} mono />
              <KVRow k={t("settings.model")} v={l.model} mono />
              {l.args?.length ? <KVRow k={t("settings-providerlocal.args")} v={l.args.join(" ")} mono /> : null}
              {l.has_env && <KVRow k={t("settings.env")} v={t("settings.key_set_hidden")} />}
              {l.share && <KVRow k={t("settings.devices")} v={l.share === "selected" ? formatList((l.scope_machines ?? []).map(mname), { type: "conjunction", style: "narrow" }) : l.share === "none" ? t("lib-provider-scope.summary_none") : t("lib-provider-scope.summary_all")} />}
            </KV>
          )}

          {managedProvider(l.source) && !l.local && (
            <KV title={t("settings.config")}>
              <KVRow k={t("settings.access")} v={l.kind === "api" ? t("settings.direct_api") : l.agent === "codex" ? "Codex" : l.agent === "agy" ? "Antigravity (agy)" : t("settings.launcher")} />
              {l.kind === "api" && <KVRow k={t("settings.protocol")} v={l.api === "chat" ? t("settings-providerwizard.protocol_chat") : l.api === "responses" ? "Responses" : "Messages"} />}
              {l.base_url && <KVRow k="Base URL" v={l.base_url} mono />}
              {l.remote_base_url && <KVRow k={t("settings.remote_base_url")} v={l.remote_base_url} mono />}
              {l.machine_base_urls && Object.keys(l.machine_base_urls).length > 0 && (
                <KVRow
                  k={t("settings.machine_base_urls")}
                  v={
                    <div className="flex flex-col gap-0.5">
                      {Object.entries(l.machine_base_urls)
                        .sort(([a], [b]) => a.localeCompare(b))
                        .map(([id, url]) => (
                          <div key={id} className="break-all">
                            <span className="font-sans text-ink-2">{mname(id)}</span>: {url}
                          </div>
                        ))}
                    </div>
                  }
                  mono
                />
              )}
              <KVRow k={t("settings.model")} v={l.model} mono />
              {l.kind !== "api" && (!l.agent || l.agent === "claude") && l.small_model && <KVRow k={t("settings.small_model")} v={l.small_model} mono />}
              {l.kind !== "api" && (!l.agent || l.agent === "claude") && l.subagent_model && <KVRow k={t("settings.subagent_model")} v={l.subagent_model} mono />}
              {l.kind !== "api" && (!l.agent || l.agent === "claude") && l.custom_model && <KVRow k={t("settings.custom_model")} v={l.custom_model} mono />}
              {l.kind !== "api" && (!l.agent || l.agent === "claude") && l.custom_model_name && <KVRow k={t("settings.custom_model_name")} v={l.custom_model_name} />}
              <KVRow k="API Key" v={l.key_reference ? referenceState(l.key_reference) : l.has_key ? t("settings.key_set_hidden") : t("settings.not_set")} />
              {l.share && <KVRow k={t("settings.devices")} v={scopeSummary(l, mname)} />}
              {l.share && l.key_machines?.length ? <KVRow k={t("settings.machine_keys")} v={formatList(l.key_machines.map(mname), { type: "conjunction", style: "narrow" })} /> : null}
              {l.api !== "responses" && l.api !== "chat" && (!l.agent || l.agent === "claude") && <KVRow k={t("settings.auth")} v={l.auth === "bearer" ? "Bearer" : "x-api-key"} />}
              {l.kind !== "api" && l.args?.length ? <KVRow k={t("settings.extra_args")} v={l.args.join(" ")} mono /> : null}
              {l.models?.length ? <KVRow k={t("settings.model_list")} v={formatList(l.models.map((m) => m.id), { type: "conjunction", style: "narrow" })} mono sub={t("settings.model_count", { count: l.models.length })} /> : null}
              {([["opus_model", "Opus"], ["sonnet_model", "Sonnet"], ["haiku_model", "Haiku"], ["fable_model", "Fable"]] as const).map(([k, tier]) => l[k] && <KVRow key={k} k={t("settings.tier_model", { tier })} v={l[k]} mono />)}
              {l.subagent_force && <KVRow k={t("settings.subagent")} v={t("settings.subagent_force")} />}
              {l.has_headers && <KVRow k={t("settings.headers")} v={t("settings.key_set_hidden")} />}
              {l.has_env && <KVRow k={t("settings.env")} v={t("settings.key_set_hidden")} />}
              {l.proxy && <KVRow k={t("settings.proxy")} v={l.proxy} mono />}
              {l.no_proxy && <KVRow k="NO_PROXY" v={l.no_proxy} mono />}
              {l.timeout_ms ? <KVRow k={t("settings.timeout")} v={`${l.timeout_ms} ms`} mono /> : null}
              {l.compact_window ? <KVRow k={t("settings.compact_window")} v={formatTokens(l.compact_window)} /> : null}
              {l.max_context ? <KVRow k={t("settings.max_context")} v={formatTokens(l.max_context)} /> : null}
              {l.effort && <KVRow k={t("settings.default_effort")} v={l.effort} />}
              {l.origin?.startsWith("zshrc:") && <KVRow k={t("settings.source")} v={l.origin.slice("zshrc:".length)} mono sub={t("settings.from_zshrc")} />}
            </KV>
          )}

          {hasExtensions && (
            <Suspense fallback={null}>
              <LauncherExtensionSections launcher={l.name} machine={managedProvider(l.source) ? undefined : testOn[0] || undefined} />
            </Suspense>
          )}

          {groups.map((g) => (
            <DetailBlock key={g.ids.join()} d={g.d} place={groups.length > 1 ? formatList(g.ids.map(mname), { type: "conjunction", style: "narrow" }) : undefined} />
          ))}

          {l.definitions && Object.keys(l.definitions).length > 0 && (
            <div>
              <button type="button" onClick={() => setShowDef((x) => !x)} className="flex items-center gap-1.5 text-label font-medium text-ink-2 hover:text-ink">
                <Icon name="chevron" size={10} stroke={2.4} style={{ transform: showDef ? "none" : "rotate(-90deg)", transition: "transform 150ms" }} />
                {l.source === "path" ? t("settings.script_source") : t("settings.function_source")}
                <span className="font-normal text-ink-3">{t("settings.function_source_note")}</span>
              </button>
              {showDef &&
                Object.entries(l.definitions).map(([id, def]) => (
                  <div key={id} className="mt-2">
                    {Object.keys(l.definitions!).length > 1 && <div className="mb-1 text-submeta text-ink-3">{mname(id)}</div>}
                    <pre className="overflow-x-auto rounded-control bg-inset p-3 font-mono text-[11px] leading-relaxed text-ink-2 shadow-hairline">{def}</pre>
                  </div>
                ))}
            </div>
          )}
          {isAgyAccount(l.name) && !managedProvider(l.source) && Boolean(l.machines?.length) && (
            <AgyProfilesOnMachine machines={l.machines!} machineName={mname} onClose={onClose} />
          )}
        </div>
      )}
    </Dialog>
  );
}

function AgyProfilesOnMachine({ machines, machineName, onClose }: { machines: string[]; machineName: (id: string) => string; onClose: () => void }) {
  const [selected, setSelected] = useState("");
  const machine = machines.includes(selected) ? selected : machines[0];
  const online = useStore(state => state.machines.find(item => item.id === machine)?.online);
  const management = { name: "machine", mid: machine, subview: "management" } as const;
  return (
    <div>
      {machines.length > 1 && (
        <label className="flex items-center justify-between gap-2 px-1 py-2 text-submeta text-ink-2">
          {t("machines.computer_label")}
          <select value={machine} onChange={(event) => setSelected(event.target.value)} className="rounded-control bg-inset px-2 py-1">
            {machines.map((id) => <option value={id} key={id}>{machineName(id)}</option>)}
          </select>
        </label>
      )}
      <AgyProfilesSection key={machine} mid={machine} online={online} machineName={machineName(machine)} heading={
        <h3 id="agy-profiles-heading" className="mb-2 text-meta font-medium text-ink">{t("machines-machinedetail.agy_profiles")}</h3>
      } />
      <a href={`${href(management)}#agy-accounts`} className="mt-3 inline-block text-meta text-accent-ink hover:underline"
        onClick={event => { event.preventDefault(); onClose(); navigate(`${routePath(management)}#agy-accounts`); }}>
        {t("agy-profiles.on_machine", { machine: machineName(machine) })}
      </a>
    </div>
  );
}

/** Persona's providers by harness (Claude Code, Codex, …, direct API), each under a small header; one harness alone
 *  needs none, so the list stays as it was. */
function ManagedRows({ list, row }: { list: LauncherView[]; row: (l: LauncherView) => React.ReactNode }) {
  const groups = harnessGroups(list);
  if (groups.length < 2) return <>{list.map(row)}</>;
  return (
    <>
      {groups.map((g) => (
        <div key={g.harness} role="group" aria-label={harnessLabel(g.harness)} className="divide-y divide-line">
          <div className="bg-inset px-4 py-1.5 text-submeta font-medium text-ink-3">{harnessLabel(g.harness)}</div>
          {g.items.map(row)}
        </div>
      ))}
    </>
  );
}

function KV({ title, children }: { title: React.ReactNode; children: React.ReactNode }) {
  return (
    <div>
      <div className="mb-1 text-submeta font-medium text-ink-3">{title}</div>
      <div className="divide-y divide-line rounded-control bg-inset px-3 shadow-hairline">{children}</div>
    </div>
  );
}

function KVRow({ k, v, mono, sub }: { k: React.ReactNode; v?: React.ReactNode; mono?: boolean; sub?: string }) {
  return (
    <div className="flex items-baseline gap-3 py-1.5">
      <div className={cx("shrink-0", sub ? "w-[220px]" : "w-[104px]")}>
        <div className="text-label text-ink-2">{k}</div>
        {sub && <div className="font-mono text-submeta break-all text-ink-3">{sub}</div>}
      </div>
      <div className={cx("min-w-0 flex-1 break-all text-meta text-ink", mono && "font-mono")}>{v || "—"}</div>
    </div>
  );
}

function DetailBlock({ d, place }: { d: LauncherDetail; place?: string }) {
  const titled = (s: string) => (place ? `${s} · ${place}` : s);
  if (d.error) return <KV title={titled(t("settings.run"))}><p className="py-2 text-meta text-ink-3">{d.error}</p></KV>;
  const agent = d.agent === "codex" || isTraeCli(d.agent) ? agentName(d.agent) : d.agent === "agy" ? "Antigravity" : "Claude Code";
  return (
    <>
      <KV title={titled(t("settings.run"))}>
        <KVRow k="Agent" v={agent} />
        {d.base_url && <KVRow k={t("settings.gateway")} v={d.base_url} mono />}
        {d.auth && <KVRow k="Key" v={t("settings.key_set", { auth: d.auth })} mono />}
      </KV>
      {d.models?.length ? (
        <KV title={titled(t("settings.model"))}>
          {d.models.map((m) => (
            <KVRow key={m.role + m.env} k={m.role} sub={m.env} v={m.model} mono />
          ))}
        </KV>
      ) : null}
      {(d.context_window || d.compact_window || d.effort || d.timeout_ms) && (
        <KV title={titled(t("settings.context"))}>
          {d.context_window ? <KVRow k={t("settings.context_window")} v={formatTokens(d.context_window)} /> : null}
          {d.compact_window ? <KVRow k={t("settings.compact_window")} v={formatTokens(d.compact_window)} /> : null}
          {d.effort ? <KVRow k={t("settings.effort")} v={d.effort} /> : null}
          {d.timeout_ms ? <KVRow k={t("settings.request_timeout")} v={d.timeout_ms >= 60_000 ? t("settings.minutes", { count: Math.round(d.timeout_ms / 60_000) }) : t("settings.seconds", { count: Math.round(d.timeout_ms / 1000) })} /> : null}
        </KV>
      )}
      {d.args?.length ? (
        <KV title={titled(t("settings.launch_args"))}>
          <p className="py-2 font-mono text-[11.5px] break-all text-ink">{d.args.join(" ")}</p>
        </KV>
      ) : null}
      {d.env?.length ? (
        <KV title={titled(t("settings.other_settings", { count: d.env.length }))}>
          {d.env.map((e) => (
            <KVRow key={e.key} k={<span className="font-mono text-submeta">{e.key}</span>} v={e.value} mono />
          ))}
        </KV>
      ) : null}
    </>
  );
}
