// Lazy-loaded read-only backup content explorer for Settings › Hub › Development backup.
// Displays the live declared backup scope (hubUpdateBackupScope) and saved snapshot contents
// (hubUpdateBackupEntries) using a machine-file-browser-style hierarchical navigation experience.
import { useEffect, useMemo, useRef, useState } from "react";
import { hasKey, t } from "../../i18n";
import { errorText, isAbort } from "../../lib/api";
import { bytes } from "../../lib/format";
import type {
  HubBackupBrowseEntry,
  HubBackupEntriesResponse,
  HubBackupScopeResponse,
  HubUpdateBackup,
} from "../../lib/hub-update";
import { hubUpdateBackupEntries, hubUpdateBackupScope } from "../../lib/hub-update-settings";
import { Button, cx, IconButton, Loading, Pill } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { Tabs } from "../../ui/Tabs";

const snapshotSelectClass =
  "h-8 w-full rounded-control bg-field px-2.5 text-label text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

export type HubBackupExplorerMode = "scope" | "snapshot";
type ScopeFilter = "all" | "included" | "excluded";

export interface HubBackupExplorerRequest {
  mode: HubBackupExplorerMode;
  snapshotId?: string;
  nonce: number;
}

export interface HubBackupExplorerProps {
  backups: HubUpdateBackup[];
  request?: HubBackupExplorerRequest | null;
  backupDirectory?: string;
  latestBackupId?: string;
}

const twoDigits = (value: number) => String(value).padStart(2, "0");

function formatSnapshotDate(value?: string): string {
  const iso = typeof value === "string" ? value : "";
  const stamp = iso.match(/^(\d{4}-\d{2}-(\d{2}))T\d{2}:\d{2}:\d{2}/i);
  const date = new Date(iso);
  if (!stamp || Number.isNaN(date.getTime()) || new Date(`${stamp[1]}T00:00:00Z`).getUTCDate() !== Number(stamp[2])) {
    return t("settings-hubsettings.unknown");
  }
  const day = `${String(date.getFullYear()).padStart(4, "0")}-${twoDigits(date.getMonth() + 1)}-${twoDigits(date.getDate())}`;
  const time = `${twoDigits(date.getHours())}:${twoDigits(date.getMinutes())}:${twoDigits(date.getSeconds())}`;
  return `${day} ${time}`;
}

function snapshotOptionLabel(backup: HubUpdateBackup): string {
  const commit = backup.commit ? `${formatSnapshotDate(backup.updated_at)} · ${backup.commit.slice(0, 12)}` : t("settings-hubsettings.unknown");
  return `${t("settings-hubsettings.backup_version")} · ${commit}`;
}

const SAFE_PURPOSE_KEY = /^[a-z0-9_]+$/;

/** Resolve the localized plain-language purpose for a backup entry, falling back to the hub's English text for unknown keys. */
export function backupEntryPurpose(entry: Pick<HubBackupBrowseEntry, "purpose_key" | "purpose" | "included">): string {
  if (entry.purpose_key === "undeclared" && entry.included) {
    return t("settings-hubbackup.purpose_undeclared_saved");
  }
  if (SAFE_PURPOSE_KEY.test(entry.purpose_key)) {
    const key = `settings-hubbackup.purpose_${entry.purpose_key}`;
    if (hasKey(key)) return t(key);
  }
  return entry.purpose;
}

function entryIcon(kind: HubBackupBrowseEntry["kind"]): IconName {
  switch (kind) {
    case "dir":
      return "folder";
    case "symlink":
      return "link";
    case "program":
      return "archive";
    case "database":
      return "layers";
    default:
      return "file";
  }
}

function entryKindLabel(kind: HubBackupBrowseEntry["kind"]): string {
  switch (kind) {
    case "dir":
      return t("settings-hubbackup.kind_dir");
    case "symlink":
      return t("settings-hubbackup.kind_symlink");
    case "program":
      return t("settings-hubbackup.kind_program");
    case "database":
      return t("settings-hubbackup.kind_database");
    default:
      return t("settings-hubbackup.kind_file");
  }
}

function entryMetric(entry: HubBackupBrowseEntry): string {
  const parts: string[] = [];
  if (typeof entry.file_count === "number") {
    parts.push(t("settings-hubbackup.file_count", { count: entry.file_count }));
  }
  if (typeof entry.size === "number") {
    parts.push(bytes(entry.size));
  }
  return parts.join(" · ");
}

export function HubBackupExplorer({
  backups,
  request,
  backupDirectory,
  latestBackupId,
}: HubBackupExplorerProps) {
  const [mode, setMode] = useState<HubBackupExplorerMode>(() => request?.mode ?? "scope");
  const [selectedSnapshotId, setSelectedSnapshotId] = useState<string>(
    () => request?.snapshotId || backups[0]?.id || "",
  );
  const [path, setPath] = useState("");
  const [filter, setFilter] = useState<ScopeFilter>("all");
  const [reloadTick, setReloadTick] = useState(0);
  const [scopeData, setScopeData] = useState<HubBackupScopeResponse | null>(null);
  const [snapshotData, setSnapshotData] = useState<HubBackupEntriesResponse | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");

  const appliedNonce = useRef<number | undefined>(request?.nonce);
  const seqRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);

  // Honor explicit external open requests (e.g. "Inspect backup contents" from UpdateVersionRow).
  useEffect(() => {
    if (!request || request.nonce === appliedNonce.current) return;
    appliedNonce.current = request.nonce;
    setMode(request.mode);
    if (request.snapshotId !== undefined) {
      setSelectedSnapshotId(request.snapshotId);
    }
    setPath("");
    setFilter("all");
    setError("");
  }, [request]);

  // Keep snapshot selection aligned with available backups.
  useEffect(() => {
    if (backups.length === 0) {
      if (selectedSnapshotId !== "") {
        setSelectedSnapshotId("");
        if (mode === "snapshot") {
          setPath("");
          setSnapshotData(null);
        }
      }
      return;
    }
    if (!backups.some((backup) => backup.id === selectedSnapshotId)) {
      setSelectedSnapshotId(backups[0].id);
      if (mode === "snapshot") {
        setPath("");
        setSnapshotData(null);
      }
    }
  }, [backups, selectedSnapshotId, mode]);

  // Reset to root when the effective backup directory changes so stale paths are never requested.
  const prevDirectory = useRef(backupDirectory);
  useEffect(() => {
    if (prevDirectory.current === backupDirectory) return;
    prevDirectory.current = backupDirectory;
    setPath("");
    setScopeData(null);
    setSnapshotData(null);
    setError("");
  }, [backupDirectory]);

  const effectiveSnapshotId = useMemo(() => {
    if (!selectedSnapshotId) return backups[0]?.id ?? "";
    if (backups.length === 0) return "";
    return backups.some((backup) => backup.id === selectedSnapshotId) ? selectedSnapshotId : backups[0].id;
  }, [backups, selectedSnapshotId]);

  useEffect(() => {
    const seq = ++seqRef.current;
    abortRef.current?.abort();
    const ctrl = new AbortController();
    abortRef.current = ctrl;

    if (mode === "snapshot" && !effectiveSnapshotId) {
      setSnapshotData(null);
      setError("");
      setLoading(false);
      return () => {
        ctrl.abort();
      };
    }

    setLoading(true);
    setError("");

    const targetPath = path || undefined;
    const req = mode === "scope"
      ? hubUpdateBackupScope(targetPath, ctrl.signal).then((res) => {
          if (ctrl.signal.aborted || seqRef.current !== seq) return;
          setScopeData(res);
          setError("");
        })
      : hubUpdateBackupEntries(effectiveSnapshotId, targetPath, ctrl.signal).then((res) => {
          if (ctrl.signal.aborted || seqRef.current !== seq) return;
          setSnapshotData(res);
          setError("");
        });

    req.catch((err) => {
      if (ctrl.signal.aborted || isAbort(err) || seqRef.current !== seq) return;
      setError(errorText(err));
    }).finally(() => {
      if (!ctrl.signal.aborted && seqRef.current === seq) {
        setLoading(false);
      }
    });

    return () => {
      ctrl.abort();
      if (seqRef.current === seq) seqRef.current++;
    };
  }, [mode, effectiveSnapshotId, path, reloadTick, backupDirectory, latestBackupId]);

  const activeTree = mode === "scope" ? scopeData : snapshotData;
  const entries = useMemo(() => activeTree?.entries ?? [], [activeTree]);
  const counts = useMemo(() => {
    let included = 0;
    let excluded = 0;
    for (const entry of entries) {
      if (entry.included) included++;
      else excluded++;
    }
    return { all: entries.length, included, excluded };
  }, [entries]);

  const visibleEntries = useMemo(() => {
    if (mode !== "scope" || filter === "all") return entries;
    return entries.filter((entry) => (filter === "included" ? entry.included : !entry.included));
  }, [entries, mode, filter]);

  const switchMode = (nextMode: HubBackupExplorerMode) => {
    if (nextMode === mode) return;
    setMode(nextMode);
    setPath("");
    setFilter("all");
    setError("");
  };

  const navigatePath = (nextPath: string) => {
    setPath(nextPath);
    setFilter("all");
    setError("");
  };

  const selectSnapshot = (id: string) => {
    setSelectedSnapshotId(id);
    setPath("");
    setError("");
  };

  const refresh = () => setReloadTick((n) => n + 1);

  const snapshotMeta = mode === "snapshot" ? snapshotData?.backup : undefined;
  const isLegacySnapshot = Boolean(snapshotMeta && snapshotMeta.policy_version == null);
  const canGoUp = Boolean(activeTree && activeTree.path !== "");
  const showEmptySnapshots = mode === "snapshot" && backups.length === 0;

  return (
    <section
      aria-label={t("settings-hubbackup.explorer_label")}
      data-testid="hub-backup-explorer"
      className="min-w-0"
    >
      {/* Next update | Saved snapshot (the shared tab bar, #24539), the policy version and Refresh at the row's end */}
      <div className="px-3 py-2.5 sm:px-4">
        <Tabs
          label={t("settings-hubbackup.mode_label")}
          value={mode}
          onChange={switchMode}
          items={[
            { id: "scope", label: t("settings-hubbackup.mode_scope") },
            { id: "snapshot", label: t("settings-hubbackup.mode_snapshot") },
          ]}
          end={
            <div className="flex items-center gap-1.5">
              {mode === "scope" && scopeData?.policy_version != null && (
                <Pill size="sm">{t("settings-hubbackup.policy_version", { version: scopeData.policy_version })}</Pill>
              )}
              <IconButton
                icon="retry"
                label={t("settings-hubbackup.refresh")}
                disabled={loading || showEmptySnapshots}
                onClick={refresh}
              />
            </div>
          }
        />
      </div>

      {/* Saved snapshot selector and policy meta */}
      {mode === "snapshot" && backups.length > 0 && (
        <div className="space-y-1.5 border-t border-line px-3 py-2.5 sm:px-4">
          <select
            aria-label={t("settings-hubbackup.select_snapshot")}
            className={cx(snapshotSelectClass, "min-w-0 max-w-full tabular-nums pointer-coarse:min-h-11")}
            value={effectiveSnapshotId}
            onChange={(e) => selectSnapshot(e.target.value)}
          >
            {backups.map((backup) => (
              <option key={backup.id} value={backup.id}>
                {snapshotOptionLabel(backup)}
              </option>
            ))}
          </select>
          {snapshotMeta && (
            <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-submeta text-ink-3">
              {snapshotMeta.policy_version != null ? (
                <Pill size="sm">{t("settings-hubbackup.policy_version", { version: snapshotMeta.policy_version })}</Pill>
              ) : (
                <Pill tone="orange" size="sm">{t("settings-hubbackup.legacy_snapshot")}</Pill>
              )}
              <span className="tabular-nums">
                {t("settings-hubbackup.snapshot_created_at", { time: formatSnapshotDate(snapshotMeta.created_at) })}
              </span>
              {isLegacySnapshot && (
                <span className="break-words">{t("settings-hubbackup.legacy_snapshot_hint")}</span>
              )}
            </div>
          )}
        </div>
      )}

      {/* Next-update inclusion filter bar */}
      {mode === "scope" && (
        <div
          role="group"
          aria-label={t("settings-hubbackup.filter_label")}
          className="flex flex-wrap items-center gap-1.5 border-t border-line px-3 py-2 sm:px-4"
        >
          {(
            [
              ["all", t("settings-hubbackup.filter_all", { count: counts.all })],
              ["included", t("settings-hubbackup.filter_included", { count: counts.included })],
              ["excluded", t("settings-hubbackup.filter_excluded", { count: counts.excluded })],
            ] as const
          ).map(([value, label]) => (
            <button
              key={value}
              type="button"
              aria-pressed={filter === value}
              onClick={() => setFilter(value)}
              className={cx(
                "inline-flex h-7 items-center whitespace-nowrap rounded-full px-2.5 text-submeta tabular-nums transition-colors pointer-coarse:min-h-9",
                filter === value
                  ? "bg-ink font-medium text-surface"
                  : "bg-inset text-ink-2 shadow-hairline hover:bg-hover hover:text-ink",
              )}
            >
              {label}
            </button>
          ))}
        </div>
      )}

      {/* Breadcrumbs & Up navigation */}
      {!showEmptySnapshots && (
        <div className="flex items-center gap-2 border-t border-line bg-field/40 px-3 py-2 sm:px-4">
          <Button
            tone="secondary"
            size="sm"
            icon="up"
            disabled={!canGoUp}
            onClick={() => navigatePath(activeTree?.parent ?? "")}
            className="pointer-coarse:min-h-9"
          >
            {t("settings-hubbackup.up")}
          </Button>
          <nav
            aria-label={t("settings-hubbackup.breadcrumbs")}
            data-testid="backup-breadcrumbs"
            className="flex min-w-0 flex-1 items-center gap-1 overflow-x-auto whitespace-nowrap text-label"
          >
            <button
              type="button"
              data-backup-crumb=""
              aria-current={path === "" ? "location" : undefined}
              onClick={() => navigatePath("")}
              className={cx(
                "shrink-0 rounded-[4px] px-1.5 py-0.5 transition-colors hover:bg-hover hover:text-ink",
                path === "" ? "font-medium text-ink" : "text-ink-2",
              )}
            >
              {t("settings-hubbackup.root")}
            </button>
            {(activeTree?.breadcrumbs ?? []).map((crumb, index, all) => {
              const current = index === all.length - 1;
              return (
                <span key={crumb.path} className="flex shrink-0 items-center gap-1">
                  <span aria-hidden className="text-ink-3">›</span>
                  <button
                    type="button"
                    data-backup-crumb={crumb.path}
                    aria-current={current ? "location" : undefined}
                    title={crumb.path}
                    onClick={() => navigatePath(crumb.path)}
                    className={cx(
                      "max-w-44 truncate rounded-[4px] px-1.5 py-0.5 font-mono transition-colors hover:bg-hover hover:text-ink",
                      current ? "font-medium text-ink" : "text-ink-2",
                    )}
                  >
                    {crumb.name}
                  </button>
                </span>
              );
            })}
          </nav>
        </div>
      )}

      {/* Error banner */}
      {error && (
        <div role="alert" className="flex items-center gap-3 border-t border-line bg-red-tint px-3 py-2.5 sm:px-4">
          <p className="min-w-0 flex-1 text-label break-words text-red">
            {t("settings-hubbackup.load_error", { error })}
          </p>
          <Button tone="secondary" size="sm" icon="retry" disabled={loading} onClick={refresh}>
            {t("settings-hubbackup.retry")}
          </Button>
        </div>
      )}

      {/* Body: empty snapshots / loading / entries */}
      {showEmptySnapshots ? (
        <p className="border-t border-line px-4 py-8 text-center text-label text-ink-3">
          {t("settings-hubbackup.no_snapshots")}
        </p>
      ) : loading && !activeTree ? (
        <div className="flex items-center justify-center border-t border-line px-4 py-8">
          <Loading />
        </div>
      ) : !activeTree ? null : entries.length === 0 ? (
        <p className="border-t border-line px-4 py-8 text-center text-label text-ink-3">
          {t("settings-hubbackup.empty_dir")}
        </p>
      ) : visibleEntries.length === 0 ? (
        <div className="flex flex-col items-center gap-2 border-t border-line px-4 py-8 text-center">
          <p className="text-label text-ink-3">{t("settings-hubbackup.filter_empty")}</p>
          <Button tone="quiet" size="sm" onClick={() => setFilter("all")}>
            {t("settings-hubbackup.filter_show_all")}
          </Button>
        </div>
      ) : (
        <div
          role="list"
          aria-label={t("settings-hubbackup.entries_label")}
          aria-busy={loading || undefined}
          className={cx(
            "max-h-[28rem] divide-y divide-line overflow-y-auto border-t border-line transition-opacity",
            loading && "opacity-60",
          )}
        >
          {visibleEntries.map((entry) => {
            const navigable = entry.kind === "dir" || entry.has_children;
            const metric = entryMetric(entry);
            const purpose = backupEntryPurpose(entry);
            const monoName = entry.kind === "dir" || entry.kind === "file" || entry.kind === "symlink";
            const rowContent = (
              <>
                <Icon
                  name={entryIcon(entry.kind)}
                  size={15}
                  className={cx(
                    "mt-0.5 shrink-0",
                    entry.kind === "dir" && entry.included ? "text-accent-ink" : entry.included ? "text-ink-2" : "text-ink-3",
                  )}
                />
                <span className="min-w-0 flex-1">
                  <span className="flex items-start justify-between gap-2">
                    <span className="flex min-w-0 flex-wrap items-center gap-1.5">
                      <span
                        className={cx(
                          "min-w-0 break-all text-label font-medium text-ink",
                          monoName && "font-mono",
                        )}
                        title={`${entryKindLabel(entry.kind)}: ${entry.path}`}
                      >
                        {entry.name}
                      </span>
                      {mode === "scope" ? (
                        entry.included ? (
                          <>
                            <Pill tone="green" size="sm">{t("settings-hubbackup.status_included")}</Pill>
                            {entry.has_nested_exclusions && (
                              <Pill size="sm">{t("settings-hubbackup.status_nested_exclusions")}</Pill>
                            )}
                          </>
                        ) : (
                          <>
                            <Pill size="sm">{t("settings-hubbackup.status_excluded")}</Pill>
                            {entry.purpose_key === "undeclared" && (
                              <Pill size="sm">{t("settings-hubbackup.status_undeclared")}</Pill>
                            )}
                          </>
                        )
                      ) : (
                        <>
                          <Pill tone="green" size="sm">{t("settings-hubbackup.status_saved")}</Pill>
                          {entry.purpose_key === "undeclared" && (
                            <Pill size="sm">{t("settings-hubbackup.status_undeclared")}</Pill>
                          )}
                        </>
                      )}
                    </span>
                    {(metric || navigable) && (
                      <span className="flex shrink-0 items-center gap-1.5 pt-0.5">
                        {metric && (
                          <span
                            data-testid="backup-entry-metric"
                            className="whitespace-nowrap text-submeta text-ink-3 tabular-nums"
                          >
                            {metric}
                          </span>
                        )}
                        {navigable && (
                          <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />
                        )}
                      </span>
                    )}
                  </span>
                  <span className="mt-0.5 block text-submeta leading-snug break-words text-ink-3">
                    {purpose}
                    {mode === "scope" && (
                      <>
                        {" · "}
                        <span data-version-coupling={entry.hub_version_coupled ? "coupled" : "independent"}>
                          {t(
                            entry.hub_version_coupled
                              ? "settings-hubbackup.version_coupled"
                              : "settings-hubbackup.version_independent",
                          )}
                        </span>
                      </>
                    )}
                  </span>
                </span>
              </>
            );

            return (
              <div key={entry.path} role="listitem" data-backup-entry={entry.path}>
                {navigable ? (
                  <button
                    type="button"
                    onClick={() => navigatePath(entry.path)}
                    className="flex w-full items-start gap-2.5 px-3 py-2.5 text-left transition-colors hover:bg-hover pointer-coarse:min-h-11 sm:px-4"
                  >
                    {rowContent}
                  </button>
                ) : (
                  <div className="flex w-full items-start gap-2.5 px-3 py-2.5 sm:px-4">
                    {rowContent}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}
    </section>
  );
}

export default HubBackupExplorer;
