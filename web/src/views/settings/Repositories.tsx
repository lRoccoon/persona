// Assistant-owned references, not checkout locations or task authorization.
import { useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { whenExact } from "../../lib/format";
import { api, credentialOwner, errorText, getToken, HubTimeoutError, pastHub } from "../../lib/api";
import { sendDraft } from "../../lib/drafts";
import { parseRepository, remoteHost, type RepositoryIdentity as Identity } from "../../lib/repository-identity";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { navigate } from "../../lib/router";
import { useStore } from "../../lib/store";
import {
  InvalidRepositoryReply, isCustomProvider, isNodeAdapterProvider, loadRepositoryCatalog, loadRepositoryProviders,
  previewRepository, repositoryProviderName, repositorySource, repositoryVerificationFailed, saveRepository,
  validRepositoryBinding, type RepositoryBinding as Binding, type RepositoryPreview, type RepositoryProvider,
  type RepositorySaveInput, type RepositoryTaskWorkflow,
} from "../../lib/task-repositories";
import { Button, Dialog, Loading, toast } from "../../ui/atoms";
import { RepositoryMark } from "../../ui/RepositoryMark";
import { ChoiceRows, Disclosure } from "./ProviderFields";
import { repositoryAssistantPrompt } from "./repository-assistant-prompt";
import { Group, Pill, Row, settingsInputClass } from "./SettingsParts";

type Draft = { id?: string; url: string; provider: string; name: string; aliases: string; purpose: string; task_workflow: "" | RepositoryTaskWorkflow };
type Reply = { manager: string; repository?: Binding; receipt?: string };
/** A custom source's reading of an address (`key`: its source and the address), or why it could not read it. */
type Preview = { key: string; identity?: Identity; name?: string; error?: string; checkFailed?: boolean };
const blank = (): Draft => ({ url: "", provider: "", name: "", aliases: "", purpose: "", task_workflow: "" });
const publicHosts = ["github.com", "www.github.com", "api.github.com", "ssh.github.com", "gitlab.com", "altssh.gitlab.com"];
/** How long typing pauses before a custom source is asked to read the address. */
const PREVIEW_PAUSE_MS = 400;
const isNodeSource = (provider: string, info?: RepositoryProvider): boolean =>
  info?.source_kind === "node_adapter" || isNodeAdapterProvider(provider);

export function Repositories({ manager, owner, defaultExpanded = false }: {
  manager: string;
  owner: string;
  defaultExpanded?: boolean;
}) {
  const [token] = useState(getToken);
  const alive = useRef(true);
  const locked = useRef(false);
  const [expanded, setExpanded] = useState(defaultExpanded);
  const [rows, setRows] = useState<Binding[] | null>(null);
  const [supportsReferences, setSupportsReferences] = useState(false);
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [draft, setDraft] = useState<Draft | null>(null);
  const [checkFailed, setCheckFailed] = useState(false);
  const [reference, setReference] = useState<{ preview: RepositoryPreview; input: RepositorySaveInput }>();
  const [workflowOpen, setWorkflowOpen] = useState(false);
  const [removing, setRemoving] = useState<Binding | null>(null);
  const machines = useStore((s) => s.machines);
  const formatMachines = (ids?: readonly string[]) =>
    ids?.length ? ids.map((id) => machines.find((m) => m.id === id)?.name || id).join(", ") : undefined;
  // The sources of repositories, built-ins first; undefined until read (or when it could not be read): only the
  // built-ins are offered then, and no saved row is said to be unavailable.
  const [providers, setProviders] = useState<readonly RepositoryProvider[]>();
  const [preview, setPreview] = useState<Preview>();
  // Bumped by Try again: the same address read once more after its source failed.
  const [retries, setRetries] = useState(0);
  const sources = providers?.filter((value) => !value.builtin);
  const original = rows?.find((value) => value.id === draft?.id);
  const host = remoteHost(draft?.url ?? "");
  const publicHost = !!host && publicHosts.includes(host);
  const editingReference = draft?.provider === "reference";
  // The edited repository's source as listed now, followed through extension renames (the hub keeps the id it was
  // saved with); undefined when it is offline, not installed, or the sources are not read.
  const savedSource = original && isCustomProvider(original.provider) ? repositorySource(original, providers) : undefined;
  // A custom source's address goes to its source: the one picked, or the one that declares the address's host. GitHub
  // and GitLab, picked or detected, keep the local parse.
  const customId = !draft ? undefined : isCustomProvider(draft.provider) ? draft.provider
    : draft.provider === "" ? sources?.find((value) => value.hosts.includes(host ?? ""))?.id : undefined;
  const ownSource = !!customId && !!original && (original.provider === customId || savedSource?.id === customId);
  const source = ownSource ? savedSource : sources?.find((value) => value.id === customId);
  const customIsNode = !!customId && isNodeSource(customId, source);
  const sourceName = (value: Pick<Binding, "provider" | "instance_url" | "provider_name">) =>
    repositorySource(value, providers)?.name || repositoryProviderName(value.provider, undefined, value.provider_name) || t("settings-repositories.another_source");
  const customName = !customId ? "" : ownSource ? sourceName(original!) : source?.name || t("settings-repositories.another_source");
  // A saved custom repository sent back with its own address keeps its identity: no source is asked (it may be off).
  const keep = ownSource && original!.canonical_url === draft?.url;
  const onHost = !!source && source.hosts.includes(host ?? "");
  // Until the sources are read (or when they could not be), a custom source picked for a saved repository is asked
  // anyway: the hub says whether its source can read the address, rather than this page calling it unavailable.
  const previewKey = customId && !keep && (!providers || source?.state === "available" && onHost) ? `${customId}\n${draft!.url}` : "";
  const previewed = previewKey && preview?.key === previewKey ? preview : undefined;
  const identity: Identity | undefined = !draft ? undefined
    : editingReference ? (original?.canonical_url === draft.url ? original : undefined)
    : !customId ? parseRepository(draft.url, draft.provider) : keep ? original : previewed?.identity;
  const needsCheck = !original || original.canonical_url !== identity?.canonical_url || original.provider !== identity?.provider;
  const hasAddress = !!draft?.url.trim();
  const invalidAddress = hasAddress && !identity && !customId;
  const sourceUnavailable = !!customId && !!providers && source?.state !== "available";
  const sourceProblem = sourceUnavailable || (!!source && !onHost && !identity) || !!previewed?.error;
  const referenceAddress = /^(https:\/\/|ssh:\/\/git@|git@)/i.test(draft?.url ?? "");
  const unknownHost = invalidAddress && !publicHost && (!!host || /^(https:\/\/|ssh:\/\/git@|git@)\[/i.test(draft?.url ?? ""));
  const offerReference = supportsReferences && referenceAddress && (
    unknownHost || checkFailed || (sourceUnavailable && !keep) || previewed?.checkFailed || (editingReference && !identity)
  );
  useEffect(() => { alive.current = true; return () => { alive.current = false; }; }, []);
  const managerNow = useRef(manager);
  managerNow.current = manager;
  const current = () => alive.current && owner === credentialOwner() && managerNow.current === manager;
  const context = { manager, owner, token, isCurrent: current };
  async function request(path: string, method: string, json?: unknown) {
    const result = await api<Reply>(`/assistant/repositories${path}`, {
      method, json, token, tokenOwner: owner, isAuthContextCurrent: current, headers: { [MANAGER_HEADER]: manager },
      timeout: pastHub(8_000),
    });
    if (result.manager !== manager) throw new Error(t("settings-repositories.load_failed"));
    return result;
  }
  // Read beside the list, never in its way: a failure (an older manager's 404 included) leaves only the built-ins.
  const providersRead = useRef(0);
  const loadProviders = () => {
    const read = ++providersRead.current;
    const isCurrent = () => current() && read === providersRead.current && managerNow.current === manager;
    loadRepositoryProviders({ manager, owner, token, isCurrent }).then((list) => { if (isCurrent()) setProviders(list); }, () => {});
  };
  // The source reads an extension's address once typing pauses; a newer address or a closed dialog retires the read.
  const previewRead = useRef(0);
  useEffect(() => {
    if (!previewKey) return;
    const read = ++previewRead.current;
    const controller = new AbortController();
    const split = previewKey.indexOf("\n");
    const [provider, url] = [previewKey.slice(0, split), previewKey.slice(split + 1)];
    const settle = (value: Omit<Preview, "key">) => { if (read === previewRead.current && current()) setPreview({ key: previewKey, ...value }); };
    const timer = setTimeout(() => {
      previewRepository(context, { url, provider }, controller.signal).then((result) => {
        if (!isCustomProvider(result.identity.provider)) throw new InvalidRepositoryReply();
        settle({ identity: result.identity, name: result.provider_name });
      }).catch((e) => {
        if (!controller.signal.aborted) settle({
          error: e instanceof InvalidRepositoryReply ? t("settings-repositories.load_failed") : errorText(e),
          checkFailed: repositoryVerificationFailed(e),
        });
      });
    }, PREVIEW_PAUSE_MS);
    return () => { clearTimeout(timer); controller.abort(); };
    // The preview captures this render's manager and credentials, which a new key reads again.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [previewKey, retries]);
  // A source's failure is never final: Try again asks once more, and a changed address or source asks afresh (an
  // address typed back to one that failed reads again, rather than showing the old failure).
  const retryPreview = () => { setPreview(undefined); setRetries((n) => n + 1); };
  const dropFailedPreview = () => setPreview((value) => value?.error ? undefined : value);
  async function run(kind: string, action: () => Promise<void>) {
    if (locked.current || !current()) return;
    locked.current = true; setBusy(kind); setError("");
    try { await action(); }
    catch (e) {
      if (current()) {
        const reading = kind === "load" || kind === "preview-reference";
        setError(e instanceof InvalidRepositoryReply ? t(reading ? "settings-repositories.load_failed" : "settings-repositories.save_unconfirmed")
          : e instanceof HubTimeoutError && !reading ? t("settings-repositories.save_unconfirmed") : errorText(e));
      }
    }
    finally { locked.current = false; if (current()) setBusy(""); }
  }
  const load = () => run("load", async () => {
    const result = await loadRepositoryCatalog(context, true);
    setRows(result.repositories);
    setSupportsReferences(result.supports_repository_references === true);
  });
  const details = () => ({
    name: draft!.name,
    aliases: draft!.aliases.split(",").map((v) => v.trim()).filter(Boolean), purpose: draft!.purpose,
    ...(draft!.task_workflow === "shared_branch" ? { task_workflow: "shared_branch" as const } : {}),
  });
  const commit = async (input: RepositorySaveInput, expected: Identity) => {
    const saved = await saveRepository(context, input, draft!.id);
    if (saved.provider !== expected.provider || saved.canonical_url !== expected.canonical_url) {
      throw new InvalidRepositoryReply();
    }
    setRows((values) => [...(values ?? []).filter((v) => v.id !== saved.id), saved]);
    setReference(undefined); setDraft(null); toast(t("settings-repositories.saved"), "ok");
  };
  const save = () => run("save", async () => {
    try {
      await commit({
        ...details(), url: identity!.canonical_url, provider: identity!.provider,
        ...(editingReference ? { save_mode: "reference" } : {}),
      }, identity!);
    } catch (e) {
      if (current() && repositoryVerificationFailed(e)) setCheckFailed(true);
      throw e;
    }
  });
  const prepareReference = () => run("preview-reference", async () => {
    // A checked public or custom-source page already has a root. Keep the entered transport for custom roots.
    const url = ((publicHost || customId) && identity?.canonical_url) || draft!.url;
    const input: RepositorySaveInput = { ...details(), url, save_mode: "reference" };
    const preview = await previewRepository(context, input);
    setReference({ preview, input });
  });
  const unbind = () => run("unbind", async () => {
    const target = removing!;
    const result = await request(`/${encodeURIComponent(target.id)}`, "DELETE");
    if (!result.receipt) throw new Error(t("settings-repositories.save_unconfirmed"));
    if (!current()) return;
    setRows((values) => values!.filter((v) => v.id !== target.id)); setRemoving(null);
    toast(t("settings-repositories.unbound"), "info", { label: t("settings-repositories.undo"), run: () => {
      void run("restore", async () => {
        const restored = await request(`/${encodeURIComponent(target.id)}/restore`, "POST", { receipt: result.receipt });
        if (!validRepositoryBinding(restored.repository, supportsReferences)) throw new InvalidRepositoryReply();
        if (current()) setRows((values) => [...(values ?? []).filter((v) => v.id !== target.id), restored.repository!]);
      });
    } });
  });
  const edit = (value: Binding) => {
    setError(""); setPreview(undefined); setCheckFailed(false); setWorkflowOpen(false);
    setDraft({
      id: value.id, url: value.canonical_url, provider: value.provider, name: value.name ?? "",
      aliases: value.aliases?.join(", ") ?? "", purpose: value.purpose ?? "",
      task_workflow: value.task_workflow ?? "",
    });
  };
  // The list first, the sources beside it: the list never waits on them.
  const refresh = () => { void load(); loadProviders(); };
  const autoLoad = useRef(defaultExpanded);
  useEffect(() => {
    if (!autoLoad.current) return;
    autoLoad.current = false;
    refresh();
  });
  const showSources = !!providers && (!!sources?.length || !!rows?.some((value) => isCustomProvider(value.provider)));
  const askAssistant = (details?: Draft) => {
    setDraft(null); setError("");
    sendDraft("persona-new", { type: "replace", text: repositoryAssistantPrompt(details) });
    navigate("/persona/new");
  };
  const connectAction = draft && <Button className="touch-hit" disabled={!!busy} onClick={() => askAssistant(draft)}>
    {t("settings-repositories.ask_assistant")}
  </Button>;
  const field = (key: "url" | "name" | "aliases" | "purpose", label: string, max: number) => (
    <label className="block text-xs text-ink-2">{label}
      <input className={`${settingsInputClass} mt-1`} value={draft![key]} maxLength={max} disabled={!!busy} autoComplete="off" spellCheck={false}
        onChange={(e) => { setDraft({ ...draft!, [key]: e.target.value }); if (key === "url") { setError(""); setCheckFailed(false); dropFailedPreview(); } }} />
    </label>
  );
  return <Group anchor="repositories" title={t("settings-repositories.title")} footer={t("settings-repositories.hint")}>
    <Row label={t("settings-repositories.title")} hint={t("settings-repositories.scope")}>
      <Button expanded={expanded} onClick={() => { setExpanded(!expanded); if (!expanded && rows === null) refresh(); }}>{t("settings-repositories.manage")}</Button>
    </Row>
    {expanded && <div className="space-y-3 px-4 py-3">
      <div className="flex flex-wrap gap-2">
        <Button disabled={!!busy || rows === null} onClick={() => { setError(""); setPreview(undefined); setCheckFailed(false); setWorkflowOpen(false); setDraft(blank()); }}>{t("settings-repositories.bind")}</Button>
        <Button tone="quiet" disabled={!!busy} onClick={refresh}>{t("settings-repositories.refresh")}</Button>
      </div>
      {!!busy && <Loading label={t(busy === "save" ? needsCheck ? "settings-repositories.checking" : "settings-repositories.saving" : "common.loading")} />}
      {error && !draft && !removing && <p role="alert" className="text-xs text-red">{error}</p>}
      {rows?.length === 0 && <p className="text-meta text-ink-3">{t("settings-repositories.empty")}</p>}
      {rows?.map((value) => <div key={value.id} className="space-y-1 border-t border-line pt-3" data-repository={value.id}>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="min-w-0 break-words text-meta font-medium text-ink">{value.name || value.path}</span>
          <div className="flex gap-1">
            <Button tone="quiet" disabled={!!busy} onClick={() => edit(value)}>{t("settings-repositories.edit")}<span className="sr-only"> {value.name || value.path}</span></Button>
            <Button tone="quiet" disabled={!!busy} onClick={() => { setError(""); setRemoving(value); }}>{t("settings-repositories.unbind")}<span className="sr-only"> {value.name || value.path}</span></Button>
          </div>
        </div>
        <p className="break-all font-mono text-xs text-ink-2">{value.canonical_url}</p>
        {isCustomProvider(value.provider) && (() => {
          const liveSource = repositorySource(value, providers);
          return <SavedSource
            provider={value.provider}
            name={sourceName(value)}
            state={providers && (liveSource?.state ?? "missing")}
            node={isNodeSource(value.provider, liveSource)}
            machines={liveSource?.state === "available" ? formatMachines(liveSource.machines) : undefined}
          />;
        })()}
        {value.aliases?.length ? <p className="text-label text-ink-2">{t("settings-repositories.aliases")}: {value.aliases.join(", ")}</p> : null}
        {value.purpose && <p className="break-words text-xs text-ink-2">{value.purpose}</p>}
        {value.task_workflow === "shared_branch" && <p data-repository-workflow className="text-xs text-ink-2">{t("settings-repositories.task_workflow_row", { value: t("settings-repositories.task_workflow_shared_branch") })}</p>}
        {value.verification_status === "unverified" ? <Pill>{t("settings-repositories.unverified")}</Pill>
          : value.verified_at && <p className="text-xs text-ink-3">{t("settings-repositories.verified", { time: whenExact(value.verified_at) })}</p>}
        {value.agent_check_url && <p><a className="touch-hit text-xs text-accent-ink underline" href={value.agent_check_url} target="_blank" rel="noreferrer">{t("settings-repositories.agent_checked")}</a></p>}
      </div>)}
      <div className="space-y-2 border-t border-line pt-3" data-repository-sources={showSources ? "" : undefined}>
        {showSources && <>
          <h3 className="text-meta font-medium text-ink">{t("settings-repositories.sources")}</h3>
          <p className="text-xs leading-relaxed text-ink-3">{t("settings-repositories.sources_hint")}</p>
          <ul className="space-y-1.5">
            {providers!.map((value) => {
              const onlineMachines = isNodeSource(value.id, value) && value.state === "available" ? formatMachines(value.machines) : undefined;
              return <li key={value.id} data-repository-source={value.id} className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
                <RepositoryMark provider={value.id} />
                <span className="text-meta text-ink">{value.name}</span>
                {value.builtin ? <span className="text-xs text-ink-3">{t("settings-repositories.builtin")}</span>
                  : <span className="min-w-0 break-all font-mono text-xs text-ink-3">{value.hosts.join(", ")}</span>}
                {onlineMachines && <span data-repository-source-machines className="text-xs text-ink-3">{t("settings-repositories.online_machines", { machines: onlineMachines })}</span>}
                {value.state === "off" && <Pill>{t("settings-repositories.unavailable")}</Pill>}
              </li>;
            })}
          </ul>
        </>}
        <Button tone="quiet" className="touch-hit" disabled={!!busy} onClick={() => askAssistant()}>{t("settings-repositories.ask_add_source")}</Button>
      </div>
    </div>}
    <Dialog open={!!draft && !reference} onClose={() => { if (!busy) { setDraft(null); setError(""); } }} title={t(draft?.id ? "settings-repositories.edit_title" : "settings-repositories.bind")}
      footer={<div className="w-full space-y-2">
        {draft && error && <div className="space-y-2">
          <p role="alert" className="text-xs text-red">{error}</p>
          {!offerReference && connectAction}
        </div>}
        <div className="flex flex-wrap justify-end gap-2">
          <Button disabled={!!busy} onClick={() => { setDraft(null); setError(""); }}>{t("common.cancel")}</Button>
          {offerReference && <Button tone={identity ? "quiet" : "primary"} busy={busy === "preview-reference"} disabled={!!busy}
            onClick={() => void prepareReference()}>{t("settings-repositories.save_reference")}</Button>}
          {(!offerReference || identity) && <Button tone="primary" busy={busy === "save"} disabled={!!busy || !identity}
            onClick={() => void save()}>{t(draft?.id ? "settings-repositories.save" : "settings-repositories.check_save")}</Button>}
        </div>
      </div>}>
      {draft && <div className="space-y-3">
        {field("url", t("settings-repositories.url"), 2048)}
        <label className="block text-xs text-ink-2">{t("settings-repositories.provider")}
          <select className={`${settingsInputClass} mt-1`} value={draft.provider} disabled={!!busy} onChange={(e) => { setDraft({ ...draft, provider: e.target.value }); setError(""); setCheckFailed(false); dropFailedPreview(); }}>
            <option value="">{t("settings-repositories.detect")}</option><option value="github">GitHub / GitHub Enterprise</option><option value="gitlab">GitLab</option>
            {original?.provider === "reference" && <option value="reference">{t("settings-repositories.unverified")}</option>}
            {/* A custom source by its name; one that is off can't read a new address, but stays shown for the
                repository saved from it, under the id that repository keeps (extension renames included). */}
            {sources?.map((value) => {
              const own = !!savedSource && value.id === savedSource.id;
              return <option key={value.id} value={own ? original!.provider : value.id} disabled={value.state !== "available" && !own}>
                {value.state === "available" ? value.name : t("settings-repositories.option_unavailable", { provider: value.name })}
              </option>;
            })}
            {original && isCustomProvider(original.provider) && !savedSource && <option value={original.provider}>
              {providers ? t("settings-repositories.option_unavailable", { provider: sourceName(original) }) : sourceName(original)}
            </option>}
          </select>
        </label>
        {identity && !editingReference && <div data-repository-preview role="status" aria-live="polite" className="rounded-control bg-field p-3 text-label text-ink-2">
          <p>
            {customId ? previewed?.name || customName : identity.provider} · {identity.instance_url}
            {customIsNode && source?.state === "available" && source.machines?.length ? ` · ${t("settings-repositories.online_machines", { machines: formatMachines(source.machines)! })}` : ""}
          </p>
          <p className="break-all font-mono">{identity.path}</p>
          <p className="break-all font-mono">{identity.canonical_url}</p>
          <p>{!needsCheck ? t("settings-repositories.edit_check") : customId ? t("settings-repositories.unchecked_extension", { provider: previewed?.name || customName })
            : t("settings-repositories.unchecked")}</p>
        </div>}
        {invalidAddress && !offerReference && <p role="status" className="text-label text-ink-2">{t(sources?.length ? "settings-repositories.invalid_url_sources" : "settings-repositories.invalid_url")}</p>}
        {hasAddress && customId && (!identity || sourceUnavailable) && <CustomSourceStatus name={customName} source={source} node={customIsNode} known={!!providers} onHost={onHost}
          waiting={!!previewKey && !previewed} error={previewed?.error} />}
        {!error && hasAddress && (invalidAddress || sourceProblem) && (!offerReference || previewed?.error) && <div className="flex flex-wrap items-center gap-2">
          {previewed?.error && <Button tone="quiet" className="touch-hit" onClick={retryPreview}>{t("settings-repositories.retry")}</Button>}
          {!offerReference && connectAction}
        </div>}
        {field("name", t("settings-repositories.name"), 80)}
        {field("aliases", t("settings-repositories.aliases"), 809)}
        {field("purpose", t("settings-repositories.purpose"), 500)}
        <Disclosure
          title={t("settings-repositories.task_workflow")}
          badge={draft.task_workflow === "shared_branch" ? t("settings-repositories.task_workflow_shared_branch") : undefined}
          open={workflowOpen}
          onToggle={() => setWorkflowOpen((open) => !open)}
        >
          <ChoiceRows
            label={t("settings-repositories.task_workflow")}
            at={draft.task_workflow === "shared_branch" ? 1 : 0}
            onPick={(i) => { if (!busy) setDraft({ ...draft, task_workflow: i === 1 ? "shared_branch" : "isolated" }); }}
            options={[
              { label: t("settings-repositories.task_workflow_isolated"), hint: t("settings-repositories.task_workflow_isolated_hint") },
              { label: t("settings-repositories.task_workflow_shared_branch"), hint: t("settings-repositories.task_workflow_shared_branch_hint") },
            ]}
          />
        </Disclosure>
        {!editingReference && !offerReference && <p className="text-xs leading-relaxed text-ink-3">
          {customId ? t(customIsNode ? "settings-repositories.check_hint_node" : "settings-repositories.check_hint_extension", { provider: customName }) : t("settings-repositories.check_hint")}
        </p>}
        {busy === "save" && <Loading label={t(needsCheck ? "settings-repositories.checking" : "settings-repositories.saving")} />}
      </div>}
    </Dialog>
    <Dialog open={!!reference} onClose={() => { if (!busy) { setReference(undefined); setError(""); } }} title={t("settings-repositories.save_reference")}
      footer={<>
        <Button disabled={!!busy} onClick={() => { setReference(undefined); setError(""); }}>{t("common.cancel")}</Button>
        <Button tone="primary" busy={busy === "save-reference"} disabled={!!busy} onClick={() => void run("save-reference", () =>
          commit({ ...reference!.input, name: reference!.preview.name }, reference!.preview.identity))}>{t("settings-repositories.save_reference")}</Button>
      </>}>
      <p className="break-words text-meta font-medium text-ink">{reference?.preview.name}</p>
      <p className="break-all font-mono text-xs text-ink-2">{reference?.preview.identity.canonical_url}</p>
      <Pill>{t("settings-repositories.unverified")}</Pill>
      {error && <p role="alert" className="mt-3 text-xs text-red">{error}</p>}
    </Dialog>
    <Dialog open={!!removing} onClose={() => { if (!busy) { setRemoving(null); setError(""); } }} title={t("settings-repositories.unbind_title")}
      footer={<><Button disabled={!!busy} onClick={() => { setRemoving(null); setError(""); }}>{t("common.cancel")}</Button><Button tone="danger" busy={busy === "unbind"} disabled={!!busy} onClick={() => void unbind()}>{t("settings-repositories.unbind_title")}</Button></>}>
      <p className="break-all font-mono text-label text-ink">{removing?.canonical_url}</p>
      <p className="mt-3 text-meta leading-relaxed text-ink-2">{t("settings-repositories.unbind_hint")}</p>
      {error && <p role="alert" className="mt-3 text-xs text-red">{error}</p>}
    </Dialog>
  </Group>;
}

/**
 * A saved custom repository's source by name, its online computers when provided by a node adapter, and whether it can
 * still check the repository. `state` is unknown while the sources are not read: nothing is claimed then.
 */
function SavedSource({ provider, name, state, node, machines }: {
  provider: string; name: string; state?: RepositoryProvider["state"] | "missing"; node?: boolean; machines?: string;
}) {
  const unavailable = state === "off" || state === "missing";
  return <>
    <p className="flex flex-wrap items-center gap-1.5 text-xs text-ink-2" data-repository-source-name>
      <RepositoryMark provider={provider} size={12} />{name}
      {node && !unavailable && machines && <span data-repository-source-machines className="text-ink-3">· {t("settings-repositories.online_machines", { machines })}</span>}
      {unavailable && <Pill>{t("settings-repositories.unavailable")}</Pill>}
    </p>
    {unavailable && <p data-repository-note className="text-xs leading-relaxed text-ink-3">
      {t(node ? "settings-repositories.node_unavailable_hint" : "settings-repositories.unavailable_hint", { provider: name })}
    </p>}
  </>;
}

/**
 * Where a custom source's address stands before its source answers: reading it, why it can't, or the source's refusal.
 * `known`: the sources were read; until then only the hub's answer says the source is unavailable.
 */
function CustomSourceStatus({ name, source, node, known, onHost, waiting, error }: {
  name: string; source?: RepositoryProvider; node: boolean; known: boolean; onHost: boolean; waiting: boolean; error?: string;
}) {
  if (known && (!source || source.state !== "available")) {
    return <p role="status" className="text-label text-ink-2">
      {t(node ? "settings-repositories.node_source_unavailable" : "settings-repositories.source_unavailable", { provider: name })}
    </p>;
  }
  if (known && source && !onHost) return <p role="status" className="text-label text-ink-2">{t("settings-repositories.host_mismatch", { provider: name, hosts: source.hosts.join(", ") })}</p>;
  if (waiting) return <Loading label={t("settings-repositories.previewing", { provider: name })} />;
  return error ? <p role="status" className="text-label text-ink-2">{error}</p> : null;
}
