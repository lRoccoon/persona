import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { formatDate, t } from "../../i18n";
import { errorText } from "../../lib/api";
import {
  createArtifactDraftJSON,
  createArtifactDraftUpload,
  declineArtifactDraft,
  EXPIRY_CHOICES,
  formatArtifactBytes,
  getArtifactDraft,
  getArtifactLink,
  getArtifactsConfig,
  isArtifactErrorCode,
  listArtifactDrafts,
  listArtifacts,
  listArtifactVersions,
  mintArtifactPreviewToken,
  NETWORK_CHOICES,
  normalizeExpiryDays,
  permanentDeleteArtifact,
  publishArtifactDraft,
  republishArtifact,
  restoreArtifactVersion,
  revokeArtifact,
  updateArtifact,
  type ArtifactConfigResponse,
  type ArtifactDraftDTO,
  type ArtifactDTO,
  type ArtifactExpiryDays,
  type ArtifactNetworkLevel,
  type ArtifactVersionDTO,
} from "../../lib/artifacts";
import { shortTime } from "../../lib/format";
import { Button, copyText, cx, Dialog, IconButton, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { SearchField } from "../../ui/SearchField";
import { onSegmentKey } from "../../ui/Segmented";
import { ArtifactPreviewFrame } from "./ArtifactPreviewFrame";
import { ArtifactOriginLine, DraftWarningsBox, expiryChoiceLabel, networkHint, networkLabel, NetworkBadge, versionKindLabel } from "./artifact-labels";

type StatusFilter = "all" | "active" | "expired" | "revoked";

function effectiveStatus(art: ArtifactDTO): "active" | "expired" | "revoked" {
  if (art.status === "revoked") return "revoked";
  if (art.expired) return "expired";
  return "active";
}

function searchNorm(s: string): string {
  return s.normalize("NFKC").toLocaleLowerCase();
}

export function PublishedPages({
  onToggleSidebar,
  initialDraftId,
}: {
  onToggleSidebar?: () => void;
  initialDraftId?: string;
}) {
  const [config, setConfig] = useState<ArtifactConfigResponse | null>(null);
  const [artifacts, setArtifacts] = useState<ArtifactDTO[]>([]);
  const [drafts, setDrafts] = useState<ArtifactDraftDTO[]>([]);
  const [globallyPaused, setGloballyPaused] = useState(false);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState("");
  const [query, setQuery] = useState("");
  const [statusFilter, setStatusFilter] = useState<StatusFilter>("all");

  // Preview modal state
  const [previewModal, setPreviewModal] = useState<{ title: string; url: string; allowDownloads: boolean } | null>(null);
  // Upload & publish modal
  const [uploadOpen, setUploadOpen] = useState(false);
  // Pending draft review modal
  const [reviewDraft, setReviewDraft] = useState<{ draft: ArtifactDraftDTO; previewUrl: string } | null>(null);
  // Permanent delete confirmation modal (revoked pages only)
  const [deletingArtifact, setDeletingArtifact] = useState<ArtifactDTO | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState("");

  const loadAll = useCallback(async (isRefresh = false) => {
    if (isRefresh) setRefreshing(true);
    else setLoading(true);
    setError("");
    try {
      const cfg = await getArtifactsConfig();
      setConfig(cfg);
      setGloballyPaused(cfg.globally_paused);
      if (!cfg.enabled) {
        setArtifacts([]);
        setDrafts([]);
        return;
      }
      const [listRes, draftsRes] = await Promise.all([listArtifacts(), listArtifactDrafts()]);
      setArtifacts(listRes.artifacts ?? []);
      setGloballyPaused(listRes.globally_paused || cfg.globally_paused);
      setDrafts((draftsRes.drafts ?? []).filter((d) => d.status === "pending"));
    } catch (e) {
      setError(errorText(e));
    } finally {
      setLoading(false);
      setRefreshing(false);
    }
  }, []);

  useEffect(() => {
    void loadAll(false);
  }, [loadAll]);

  // Auto-open a specific pending draft when navigated from HtmlPreview (/published?draft=<id>).
  const openedDraftRef = useRef<string>("");
  useEffect(() => {
    if (!initialDraftId || !config?.enabled || openedDraftRef.current === initialDraftId) return;
    openedDraftRef.current = initialDraftId;
    void getArtifactDraft(initialDraftId)
      .then((res) => {
        if (res.draft.status === "pending") {
          setReviewDraft({ draft: res.draft, previewUrl: res.preview_url });
        }
      })
      .catch((e) => {
        toast(errorText(e), "error");
      });
  }, [initialDraftId, config?.enabled]);

  const replaceArtifact = useCallback((updated: ArtifactDTO) => {
    setArtifacts((prev) => {
      const exists = prev.some((a) => a.artifact_id === updated.artifact_id);
      return exists
        ? prev.map((a) => (a.artifact_id === updated.artifact_id ? updated : a))
        : [updated, ...prev];
    });
  }, []);

  const filtered = useMemo(() => {
    const terms = searchNorm(query.trim()).split(/\s+/).filter(Boolean);
    return artifacts.filter((a) => {
      const st = effectiveStatus(a);
      if (statusFilter !== "all" && st !== statusFilter) return false;
      if (!terms.length) return true;
      const hay = searchNorm(`${a.title}\n${a.summary ?? ""}\n${a.source_session_title ?? ""}\n${a.source_machine_name ?? ""}\n${a.source_todo_title ?? ""}\n${a.artifact_id}`);
      return terms.every((term) => hay.includes(term));
    });
  }, [artifacts, query, statusFilter]);

  const counts = useMemo(() => {
    let active = 0;
    let expired = 0;
    let revoked = 0;
    for (const a of artifacts) {
      const st = effectiveStatus(a);
      if (st === "active") active++;
      else if (st === "expired") expired++;
      else revoked++;
    }
    return { all: artifacts.length, active, expired, revoked };
  }, [artifacts]);

  const openPreview = async (art: ArtifactDTO) => {
    try {
      const res = await mintArtifactPreviewToken(art.artifact_id);
      setPreviewModal({ title: art.title, url: res.preview_url, allowDownloads: art.allow_downloads });
    } catch (e) {
      toast(errorText(e), "error");
    }
  };

  const openDraftReview = async (draftId: string) => {
    try {
      const res = await getArtifactDraft(draftId);
      setReviewDraft({ draft: res.draft, previewUrl: res.preview_url });
    } catch (e) {
      toast(errorText(e), "error");
    }
  };

  const declinePendingDraft = async (draft: ArtifactDraftDTO) => {
    try {
      await declineArtifactDraft(draft.draft_id, draft.revision);
      setDrafts((prev) => prev.filter((d) => d.draft_id !== draft.draft_id));
      toast(t("artifacts.draft_declined"), "info");
    } catch (e) {
      toast(errorText(e), "error");
    }
  };

  const handleConfirmPermanentDelete = async () => {
    if (!deletingArtifact || deleteBusy) return;
    setDeleteBusy(true);
    setDeleteError("");
    try {
      await permanentDeleteArtifact(deletingArtifact.artifact_id, deletingArtifact.revision);
      const deletedId = deletingArtifact.artifact_id;
      setArtifacts((prev) => prev.filter((a) => a.artifact_id !== deletedId));
      setDrafts((prev) => prev.filter((d) => d.target_artifact_id !== deletedId));
      setDeletingArtifact(null);
      toast(t("artifacts.permanent_deleted_toast"), "ok");
    } catch (e) {
      setDeleteError(errorText(e));
      if (isArtifactErrorCode(e, "revision_conflict") || isArtifactErrorCode(e, "not_revoked") || isArtifactErrorCode(e, "not_found")) {
        void loadAll(true);
      }
    } finally {
      setDeleteBusy(false);
    }
  };

  return (
    <div className="flex h-full min-h-0 flex-col bg-page">
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line bg-surface px-3 sm:px-4">
        {onToggleSidebar && <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />}
        <div className="flex min-w-0 flex-1 items-center gap-2">
          <h1 className="truncate text-base font-semibold text-ink">{t("artifacts.page_title")}</h1>
          {config?.enabled && config.public_origin && (
            <span className="hidden truncate rounded-full bg-field px-2.5 py-0.5 font-mono text-submeta text-ink-2 sm:inline-block">
              {config.public_origin}
            </span>
          )}
        </div>
        {config?.enabled && (
          <Button tone="primary" icon="plus" data-action="open-upload" onClick={() => setUploadOpen(true)}>
            {t("artifacts.upload_action")}
          </Button>
        )}
        <IconButton icon="retry" label={t("artifacts.refresh")} disabled={loading || refreshing} onClick={() => void loadAll(true)} />
      </header>

      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto flex max-w-4xl flex-col gap-4 px-4 py-5 sm:px-6">
          {loading && !error && (
            <div className="flex justify-center py-12">
              <Loading />
            </div>
          )}

          {error && (
            <div role="alert" className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-line bg-surface px-4 py-3">
              <p className="min-w-0 break-words text-sm text-ink-2">{error}</p>
              <Button icon="retry" onClick={() => void loadAll(true)} busy={refreshing}>
                {t("artifacts.retry")}
              </Button>
            </div>
          )}

          {!loading && config && !config.enabled && (
            <div className="flex flex-col items-center gap-2 rounded-card border border-line bg-surface px-6 py-12 text-center">
              <Icon name="web" size={30} className="text-ink-3" />
              <h2 className="text-base font-semibold text-ink">{t("artifacts.disabled_title")}</h2>
              <p className="max-w-md text-sm text-ink-2">{t("artifacts.disabled_detail")}</p>
            </div>
          )}

          {!loading && config?.enabled && (
            <>
              {globallyPaused && (
                <div role="status" className="flex items-start gap-2.5 rounded-card border border-orange/40 bg-orange-tint/40 px-4 py-3 text-sm text-ink">
                  <Icon name="shieldAlert" size={18} className="mt-0.5 shrink-0 text-orange" />
                  <p className="min-w-0 leading-snug">{t("artifacts.paused_banner")}</p>
                </div>
              )}

              {drafts.length > 0 && (
                <section aria-label={t("artifacts.pending_drafts_heading")} className="flex flex-col gap-2">
                  <h2 className="text-xs font-semibold uppercase tracking-wide text-ink-3">
                    {t("artifacts.pending_drafts_heading")}
                  </h2>
                  <ul className="flex flex-col gap-2">
                    {drafts.map((d) => (
                      <li key={d.draft_id} className="flex flex-wrap items-center justify-between gap-3 rounded-card border border-line bg-surface px-4 py-3">
                        <div className="min-w-0 flex-1">
                          <div className="flex flex-wrap items-center gap-2">
                            <span className="truncate text-sm font-semibold text-ink">{d.title}</span>
                            <NetworkBadge level={d.network_level} />
                            <span className="text-xs text-ink-2">
                              {t("artifacts.files_and_size", { count: d.file_count, size: formatArtifactBytes(d.total_bytes) })}
                            </span>
                          </div>
                          {d.summary && <p className="mt-0.5 truncate text-xs text-ink-2">{d.summary}</p>}
                          <ArtifactOriginLine origin={d} variant="draft" className="mt-1" />
                        </div>
                        <div className="flex shrink-0 items-center gap-1.5">
                          <Button size="sm" tone="quiet" onClick={() => void declinePendingDraft(d)}>
                            {t("artifacts.decline_action")}
                          </Button>
                          <Button size="sm" tone="primary" onClick={() => void openDraftReview(d.draft_id)}>
                            {t("artifacts.review_draft")}
                          </Button>
                        </div>
                      </li>
                    ))}
                  </ul>
                </section>
              )}

              <div className="flex flex-wrap items-center gap-3">
                <div className="min-w-48 flex-1">
                  <SearchField size="md" value={query} onChange={setQuery} placeholder={t("artifacts.search_placeholder")} />
                </div>
                <div className="flex flex-wrap items-center gap-1" role="radiogroup" aria-label={t("artifacts.filter_label")}>
                  {(["all", "active", "expired", "revoked"] as const).map((st, i, all) => {
                    const active = statusFilter === st;
                    const label = st === "all"
                      ? t("artifacts.filter_all")
                      : st === "active"
                        ? t("artifacts.status_active")
                        : st === "expired"
                          ? t("artifacts.status_expired")
                          : t("artifacts.status_revoked");
                    return (
                      <button
                        key={st}
                        type="button"
                        role="radio"
                        aria-checked={active}
                        tabIndex={active ? 0 : -1}
                        data-filter-status={st}
                        onClick={() => setStatusFilter(st)}
                        onKeyDown={(e) => onSegmentKey(e, i, all.length, (j) => setStatusFilter(all[j]!))}
                        className={cx(
                          "rounded-control px-2.5 py-1.5 text-xs font-medium transition-colors",
                          active ? "bg-ink text-surface" : "bg-surface text-ink-2 shadow-hairline hover:bg-hover hover:text-ink",
                        )}
                      >
                        {label} ({counts[st]})
                      </button>
                    );
                  })}
                </div>
              </div>

              {!filtered.length ? (
                <div className="flex flex-col items-center gap-2 rounded-card border border-line bg-surface px-6 py-12 text-center">
                  <Icon name={query.trim() || statusFilter !== "all" ? "search" : "web"} size={28} className="text-ink-3" />
                  <h2 className="text-base font-semibold text-ink">
                    {query.trim() || statusFilter !== "all" ? t("artifacts.empty_filtered") : t("artifacts.empty_title")}
                  </h2>
                  {!query.trim() && statusFilter === "all" && (
                    <p className="max-w-sm text-sm text-ink-2">{t("artifacts.empty_detail")}</p>
                  )}
                </div>
              ) : (
                <ol aria-label={t("artifacts.page_title")} className="flex min-w-0 flex-col gap-3">
                  {filtered.map((art) => (
                    <ArtifactCard
                      key={art.artifact_id}
                      artifact={art}
                      onUpdated={replaceArtifact}
                      onPreview={() => void openPreview(art)}
                      onRequestPermanentDelete={() => {
                        setDeletingArtifact(art);
                        setDeleteError("");
                      }}
                    />
                  ))}
                </ol>
              )}
            </>
          )}
        </div>
      </div>

      {previewModal && (
        <Dialog
          open
          title={previewModal.title}
          width={860}
          onClose={() => setPreviewModal(null)}
          footer={
            <Button tone="secondary" onClick={() => setPreviewModal(null)}>
              {t("artifacts.close")}
            </Button>
          }
        >
          <ArtifactPreviewFrame
            previewUrl={previewModal.url}
            title={previewModal.title}
            allowDownloads={previewModal.allowDownloads}
            heightClass="h-[62vh]"
          />
        </Dialog>
      )}

      {uploadOpen && config && (
        <UploadDraftDialog
          config={config}
          onClose={() => setUploadOpen(false)}
          onPublished={(art) => {
            replaceArtifact(art);
          }}
        />
      )}

      {reviewDraft && (
        <ReviewDraftDialog
          initialDraft={reviewDraft.draft}
          initialPreviewUrl={reviewDraft.previewUrl}
          onClose={() => setReviewDraft(null)}
          onPublished={(art) => {
            replaceArtifact(art);
            setDrafts((prev) => prev.filter((d) => d.draft_id !== reviewDraft.draft.draft_id));
          }}
          onDeclined={(draftId) => {
            setDrafts((prev) => prev.filter((d) => d.draft_id !== draftId));
            setReviewDraft(null);
          }}
        />
      )}

      {deletingArtifact && (
        <Dialog
          open
          title={t("artifacts.permanent_delete_dialog_title")}
          width={440}
          onClose={() => !deleteBusy && setDeletingArtifact(null)}
          footer={
            <>
              <Button tone="quiet" disabled={deleteBusy} onClick={() => setDeletingArtifact(null)}>
                {t("common.cancel")}
              </Button>
              <Button
                tone="danger"
                data-action="confirm-permanent-delete"
                busy={deleteBusy}
                disabled={deleteBusy}
                onClick={() => void handleConfirmPermanentDelete()}
              >
                {t("artifacts.permanent_delete_confirm")}
              </Button>
            </>
          }
        >
          <div className="flex flex-col gap-3">
            <p className="text-sm leading-relaxed text-ink-2">
              {t("artifacts.permanent_delete_dialog_body", { title: deletingArtifact.title })}
            </p>
            {deleteError && (
              <p role="alert" className="text-xs text-red">
                {deleteError}
              </p>
            )}
          </div>
        </Dialog>
      )}
    </div>
  );
}

function ArtifactCard({
  artifact,
  onUpdated,
  onPreview,
  onRequestPermanentDelete,
}: {
  artifact: ArtifactDTO;
  onUpdated: (updated: ArtifactDTO) => void;
  onPreview: () => void;
  onRequestPermanentDelete: () => void;
}) {
  const status = effectiveStatus(artifact);
  const [busy, setBusy] = useState<string | null>(null);
  const [actionError, setActionError] = useState("");
  const [republishedUrl, setRepublishedUrl] = useState("");
  const [confirmingRevoke, setConfirmingRevoke] = useState(false);
  const [versionsOpen, setVersionsOpen] = useState(false);
  const [versions, setVersions] = useState<ArtifactVersionDTO[] | null>(null);
  const [versionsLoading, setVersionsLoading] = useState(false);

  const handleCopyLink = async () => {
    setBusy("copy");
    setActionError("");
    try {
      const res = await getArtifactLink(artifact.artifact_id);
      await copyText(res.url, { done: t("artifacts.link_copied") });
    } catch (e) {
      if (isArtifactErrorCode(e, "link_key_unavailable")) {
        setActionError(t("artifacts.link_key_unavailable"));
      } else {
        setActionError(errorText(e));
      }
    } finally {
      setBusy(null);
    }
  };

  const handleExtend = async (days: ArtifactExpiryDays) => {
    setBusy(`extend-${days}`);
    setActionError("");
    try {
      const res = await updateArtifact(artifact.artifact_id, {
        expected_revision: artifact.revision,
        expires_in_days: days,
      });
      onUpdated(res.artifact);
      toast(t("artifacts.expiry_updated"), "ok");
    } catch (e) {
      setActionError(errorText(e));
    } finally {
      setBusy(null);
    }
  };

  const handleDisableAutoUpdate = async () => {
    setBusy("auto-off");
    setActionError("");
    try {
      const res = await updateArtifact(artifact.artifact_id, {
        expected_revision: artifact.revision,
        auto_update_enabled: false,
      });
      onUpdated(res.artifact);
      toast(t("artifacts.auto_update_disabled_toast"), "ok");
    } catch (e) {
      setActionError(errorText(e));
    } finally {
      setBusy(null);
    }
  };

  const handleRevoke = async () => {
    setBusy("revoke");
    setActionError("");
    try {
      const res = await revokeArtifact(artifact.artifact_id, artifact.revision);
      onUpdated(res.artifact);
      setConfirmingRevoke(false);
      setRepublishedUrl("");
      toast(t("artifacts.revoked_toast"), "ok");
    } catch (e) {
      setActionError(errorText(e));
    } finally {
      setBusy(null);
    }
  };

  const handleRepublish = async () => {
    setBusy("republish");
    setActionError("");
    try {
      const res = await republishArtifact(artifact.artifact_id, artifact.revision, 7);
      onUpdated(res.artifact);
      if (res.artifact.url) setRepublishedUrl(res.artifact.url);
      toast(t("artifacts.republished_toast"), "ok");
    } catch (e) {
      setActionError(errorText(e));
    } finally {
      setBusy(null);
    }
  };

  const loadVersions = async () => {
    setVersionsLoading(true);
    setActionError("");
    try {
      const res = await listArtifactVersions(artifact.artifact_id);
      setVersions(res.versions ?? []);
    } catch (e) {
      setActionError(errorText(e));
    } finally {
      setVersionsLoading(false);
    }
  };

  const toggleVersions = () => {
    const next = !versionsOpen;
    setVersionsOpen(next);
    if (next && versions === null) void loadVersions();
  };

  const handleRestore = async (version: number) => {
    setBusy(`restore-${version}`);
    setActionError("");
    try {
      const res = await restoreArtifactVersion(artifact.artifact_id, version, artifact.revision);
      onUpdated(res.artifact);
      toast(t("artifacts.restored_toast", { version }), "ok");
      void loadVersions();
    } catch (e) {
      setActionError(errorText(e));
    } finally {
      setBusy(null);
    }
  };

  const statusPillClass = status === "active"
    ? "bg-green-tint text-green"
    : status === "expired"
      ? "bg-orange-tint text-orange"
      : "bg-danger-wash text-red";
  const statusText = status === "active"
    ? t("artifacts.status_active")
    : status === "expired"
      ? t("artifacts.status_expired")
      : artifact.revoked_by_kind === "admin"
        ? t("artifacts.status_forced_offline")
        : artifact.revoked_by_kind === "assistant"
          ? t("artifacts.status_revoked_assistant")
          : t("artifacts.status_revoked");

  return (
    <li className="min-w-0 rounded-card border border-line bg-surface">
      <article className="flex min-w-0 flex-col gap-3 px-4 py-3.5">
        <header className="flex flex-wrap items-start justify-between gap-2">
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-2">
              <h2 className="truncate text-sm font-semibold text-ink" title={artifact.title}>
                {artifact.title}
              </h2>
              <span className={cx("inline-flex items-center rounded-full px-2 py-0.5 text-submeta font-medium", statusPillClass)}>
                {statusText}
              </span>
              <span className="rounded-full bg-field px-2 py-0.5 font-mono text-submeta text-ink-2">
                v{artifact.current_version}
              </span>
              <NetworkBadge level={artifact.network_level} />
              {artifact.allow_downloads && (
                <span className="rounded-full bg-field px-2 py-0.5 text-submeta font-medium text-ink-2">
                  {t("artifacts.downloads_on")}
                </span>
              )}
              {artifact.auto_update_enabled && status === "active" && (
                <span className="rounded-full bg-ai-tint px-2 py-0.5 text-submeta font-medium text-accent-ink">
                  {t("artifacts.auto_update_on_badge")}
                </span>
              )}
            </div>
            {artifact.summary && <p className="mt-1 text-xs text-ink-2">{artifact.summary}</p>}
            <ArtifactOriginLine origin={artifact} variant="published" className="mt-1.5" />
            <p className="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-ink-3">
              <span>{t("artifacts.files_and_size", { count: artifact.file_count, size: formatArtifactBytes(artifact.total_bytes) })}</span>
              <span>{t("artifacts.views_count", { count: artifact.view_count })}</span>
              <span>
                {artifact.expires_at
                  ? t("artifacts.expires_at", { date: formatDate(artifact.expires_at, { dateStyle: "medium", timeStyle: "short" }) })
                  : t("artifacts.expiry_long_term")}
              </span>
              <span>{t("artifacts.updated_at", { time: shortTime(artifact.updated_at) })}</span>
            </p>
          </div>
        </header>

        {artifact.revoked_by_kind === "admin" && artifact.revoked_reason && (
          <div role="status" className="flex items-start gap-2 rounded-control border border-red/30 bg-danger-wash/60 px-3 py-2 text-xs text-ink">
            <Icon name="shieldAlert" size={14} className="mt-0.5 shrink-0 text-red" />
            <span>{t("artifacts.admin_revoke_reason", { reason: artifact.revoked_reason })}</span>
          </div>
        )}

        {republishedUrl && status === "active" && (
          <div role="status" className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-line bg-inset px-3 py-2 text-xs">
            <div className="min-w-0 flex-1">
              <p className="font-medium text-green">{t("artifacts.republished_new_link")}</p>
              <code className="mt-0.5 block truncate font-mono text-label text-ink">{republishedUrl}</code>
            </div>
            <div className="flex shrink-0 items-center gap-1.5">
              <Button size="sm" tone="secondary" icon="copy" onClick={() => void copyText(republishedUrl, { done: t("artifacts.link_copied") })}>
                {t("artifacts.copy_link")}
              </Button>
              <Button size="sm" tone="primary" icon="external" href={republishedUrl}>
                {t("artifacts.open_page")}
              </Button>
            </div>
          </div>
        )}

        <div className="flex flex-wrap items-center gap-1.5">
          {status === "active" && (
            <Button
              size="sm"
              tone="secondary"
              icon="copy"
              data-action="copy-link"
              data-artifact-id={artifact.artifact_id}
              busy={busy === "copy"}
              disabled={busy !== null}
              onClick={() => void handleCopyLink()}
            >
              {t("artifacts.copy_link")}
            </Button>
          )}

          <Button
            size="sm"
            tone="secondary"
            icon="eye"
            data-action="preview"
            data-artifact-id={artifact.artifact_id}
            disabled={busy !== null}
            onClick={onPreview}
          >
            {t("artifacts.preview_action")}
          </Button>

          {status === "active" && (
            <div className="inline-flex flex-wrap items-center gap-1 rounded-control bg-inset px-1.5 py-0.5">
              <span className="px-1 text-submeta font-medium text-ink-3">{t("artifacts.extend_label")}</span>
              {EXPIRY_CHOICES.map((days) => (
                <button
                  key={days}
                  type="button"
                  data-action={`extend-${days}`}
                  data-artifact-id={artifact.artifact_id}
                  disabled={busy !== null}
                  onClick={() => void handleExtend(days)}
                  className="rounded px-1.5 py-0.5 text-label font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink disabled:opacity-40"
                >
                  {expiryChoiceLabel(days)}
                </button>
              ))}
            </div>
          )}

          {status === "active" && artifact.auto_update_enabled && (
            <Button
              size="sm"
              tone="quiet"
              data-action="disable-auto-update"
              data-artifact-id={artifact.artifact_id}
              busy={busy === "auto-off"}
              disabled={busy !== null}
              onClick={() => void handleDisableAutoUpdate()}
            >
              {t("artifacts.disable_auto_update")}
            </Button>
          )}

          <Button
            size="sm"
            tone="quiet"
            icon="clock"
            expanded={versionsOpen}
            data-action="versions"
            data-artifact-id={artifact.artifact_id}
            onClick={toggleVersions}
          >
            {t("artifacts.versions_action")}
          </Button>

          {status !== "active" && (
            <Button
              size="sm"
              tone="primary"
              icon="retry"
              data-action="republish"
              data-artifact-id={artifact.artifact_id}
              busy={busy === "republish"}
              disabled={busy !== null}
              onClick={() => void handleRepublish()}
            >
              {t("artifacts.republish_action")}
            </Button>
          )}

          {artifact.status !== "revoked" ? (
            confirmingRevoke ? (
              <div className="inline-flex items-center gap-1.5">
                <Button
                  size="sm"
                  tone="danger"
                  data-action="confirm-revoke"
                  data-artifact-id={artifact.artifact_id}
                  busy={busy === "revoke"}
                  disabled={busy !== null}
                  onClick={() => void handleRevoke()}
                >
                  {t("artifacts.confirm_revoke")}
                </Button>
                <Button size="sm" tone="quiet" disabled={busy !== null} onClick={() => setConfirmingRevoke(false)}>
                  {t("common.cancel")}
                </Button>
              </div>
            ) : (
              <Button
                size="sm"
                tone="quiet"
                icon="trash"
                data-action="revoke"
                data-artifact-id={artifact.artifact_id}
                disabled={busy !== null}
                onClick={() => setConfirmingRevoke(true)}
                className="text-red hover:bg-danger-wash hover:text-red"
              >
                {t("artifacts.revoke_action")}
              </Button>
            )
          ) : (
            <Button
              size="sm"
              tone="quiet"
              icon="trash"
              data-action="permanent-delete"
              data-artifact-id={artifact.artifact_id}
              disabled={busy !== null}
              onClick={onRequestPermanentDelete}
              className="text-red hover:bg-danger-wash hover:text-red"
            >
              {t("artifacts.permanent_delete_action")}
            </Button>
          )}
        </div>

        {actionError && (
          <p role="alert" className="text-xs text-red">
            {actionError}
          </p>
        )}

        {versionsOpen && (
          <div className="rounded-control border border-line bg-inset px-3 py-2.5">
            <div className="mb-2 flex items-center justify-between gap-2">
              <h3 className="text-xs font-semibold text-ink">{t("artifacts.versions_heading")}</h3>
              <span className="text-submeta text-ink-3">{t("artifacts.restore_hint")}</span>
            </div>
            {versionsLoading ? (
              <Loading />
            ) : !versions?.length ? (
              <p className="text-xs text-ink-3">{t("artifacts.versions_empty")}</p>
            ) : (
              <ul className="flex flex-col divide-y divide-line">
                {versions.map((v) => {
                  const isCurrent = v.version === artifact.current_version;
                  return (
                    <li key={v.version} className="flex flex-wrap items-center justify-between gap-2 py-2 first:pt-0 last:pb-0">
                      <div className="min-w-0 flex-1 text-xs">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="font-mono font-semibold text-ink">v{v.version}</span>
                          <span className="rounded bg-surface px-1.5 py-0.5 text-submeta text-ink-2">
                            {versionKindLabel(v.by_kind)}
                          </span>
                          <span className="text-ink-3">{shortTime(v.created_at)}</span>
                          <span className="text-ink-3">
                            {t("artifacts.files_and_size", { count: v.file_count, size: formatArtifactBytes(v.total_bytes) })}
                          </span>
                        </div>
                        {v.note && <p className="mt-0.5 text-label text-ink-2">{v.note}</p>}
                      </div>
                      {isCurrent ? (
                        <span className="rounded-full bg-green-tint px-2 py-0.5 text-submeta font-medium text-green">
                          {t("artifacts.current_version")}
                        </span>
                      ) : (
                        <Button
                          size="sm"
                          tone="secondary"
                          icon="undo"
                          data-action="restore-version"
                          data-version={String(v.version)}
                          busy={busy === `restore-${v.version}`}
                          disabled={busy !== null}
                          onClick={() => void handleRestore(v.version)}
                        >
                          {t("artifacts.restore_action")}
                        </Button>
                      )}
                    </li>
                  );
                })}
              </ul>
            )}
          </div>
        )}
      </article>
    </li>
  );
}

function UploadDraftDialog({
  config,
  onClose,
  onPublished,
}: {
  config: ArtifactConfigResponse;
  onClose: () => void;
  onPublished: (artifact: ArtifactDTO) => void;
}) {
  const [title, setTitle] = useState("");
  const [summary, setSummary] = useState("");
  const [network, setNetwork] = useState<ArtifactNetworkLevel>(config.default_network);
  const [allowDownloads, setAllowDownloads] = useState(config.default_allow_downloads);
  const [expiryDays, setExpiryDays] = useState<ArtifactExpiryDays>(normalizeExpiryDays(config.default_expiry_days));
  const [file, setFile] = useState<File | null>(null);
  const [htmlText, setHtmlText] = useState("");
  const [draft, setDraft] = useState<ArtifactDraftDTO | null>(null);
  const [previewUrl, setPreviewUrl] = useState("");
  const [published, setPublished] = useState<ArtifactDTO | null>(null);
  const [busy, setBusy] = useState<"draft" | "publish" | null>(null);
  const [error, setError] = useState("");

  const handleCreateDraft = async () => {
    setBusy("draft");
    setError("");
    try {
      const effectiveTitle = title.trim() || file?.name.replace(/\.(html?|zip)$/i, "") || t("artifacts.untitled_page");
      let res: { draft: ArtifactDraftDTO; preview_url: string };
      if (file) {
        const isZip = file.name.toLowerCase().endsWith(".zip") || file.type === "application/zip" || file.type === "application/x-zip-compressed";
        res = await createArtifactDraftUpload(file, isZip ? "application/zip" : "text/html", {
          title: effectiveTitle,
          summary: summary.trim() || undefined,
          network_level: network,
          allow_downloads: allowDownloads,
          expires_in_days: expiryDays,
        });
      } else {
        res = await createArtifactDraftJSON({
          title: effectiveTitle,
          summary: summary.trim() || undefined,
          network_level: network,
          allow_downloads: allowDownloads,
          suggested_expiry_days: expiryDays,
          html: htmlText,
        });
      }
      setDraft(res.draft);
      setPreviewUrl(res.preview_url);
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy(null);
    }
  };

  const handleConfirmPublish = async () => {
    if (!draft) return;
    setBusy("publish");
    setError("");
    try {
      const res = await publishArtifactDraft(draft.draft_id, {
        expected_revision: draft.revision,
        content_sha256: draft.content_sha256,
        confirmed: true,
        expires_in_days: expiryDays,
        auto_update: false,
      });
      setPublished(res.artifact);
      onPublished(res.artifact);
      toast(t("artifacts.published_toast"), "ok");
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy(null);
    }
  };

  const canCreate = Boolean(file || htmlText.trim());

  return (
    <Dialog
      open
      title={t("artifacts.upload_dialog_title")}
      width={720}
      onClose={onClose}
      footer={
        published ? (
          <Button tone="primary" onClick={onClose}>
            {t("artifacts.done")}
          </Button>
        ) : draft ? (
          <>
            <Button tone="quiet" disabled={busy !== null} onClick={() => { setDraft(null); setPreviewUrl(""); }}>
              {t("artifacts.back")}
            </Button>
            <Button
              tone="primary"
              icon="web"
              data-action="confirm-draft-publish"
              busy={busy === "publish"}
              disabled={busy !== null}
              onClick={() => void handleConfirmPublish()}
            >
              {t("artifacts.publish_action")}
            </Button>
          </>
        ) : (
          <>
            <Button tone="quiet" disabled={busy !== null} onClick={onClose}>
              {t("common.cancel")}
            </Button>
            <Button
              tone="primary"
              data-action="create-draft"
              busy={busy === "draft"}
              disabled={!canCreate || busy !== null}
              onClick={() => void handleCreateDraft()}
            >
              {t("artifacts.create_preview_action")}
            </Button>
          </>
        )
      }
    >
      {published ? (
        <div className="flex flex-col gap-3">
          <p className="text-sm font-medium text-green">{t("artifacts.published_success")}</p>
          {published.url && (
            <>
              <code className="block truncate rounded-control border border-line bg-inset px-3 py-2 font-mono text-xs text-ink">
                {published.url}
              </code>
              <div className="flex flex-wrap items-center gap-2">
                <Button tone="secondary" icon="copy" onClick={() => void copyText(published.url!, { done: t("artifacts.link_copied") })}>
                  {t("artifacts.copy_link")}
                </Button>
                <Button tone="primary" icon="external" href={published.url}>
                  {t("artifacts.open_page")}
                </Button>
              </div>
            </>
          )}
        </div>
      ) : draft ? (
        <div className="flex flex-col gap-3">
          <ArtifactOriginLine origin={draft} variant="draft" className="rounded-control border border-line bg-inset px-2.5 py-1.5" />
          <div className="flex flex-wrap items-center gap-2 text-xs text-ink-2">
            <span className="font-semibold text-ink">{draft.title}</span>
            <NetworkBadge level={draft.network_level} />
            <span>{t("artifacts.files_and_size", { count: draft.file_count, size: formatArtifactBytes(draft.total_bytes) })}</span>
          </div>
          {draft.warnings.length > 0 && <DraftWarningsBox warnings={draft.warnings} />}
          <ArtifactPreviewFrame
            previewUrl={previewUrl}
            title={draft.title}
            allowDownloads={draft.allow_downloads}
            heightClass="h-72"
          />
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-line bg-inset px-3 py-2">
            <span className="text-xs font-medium text-ink">{t("artifacts.lifetime_label")}</span>
            <div className="flex flex-wrap items-center gap-1">
              {EXPIRY_CHOICES.map((days) => (
                <button
                  key={days}
                  type="button"
                  aria-pressed={expiryDays === days}
                  onClick={() => setExpiryDays(days)}
                  className={cx(
                    "rounded-control px-2 py-1 text-xs font-medium",
                    expiryDays === days ? "bg-ink text-surface" : "bg-surface text-ink-2 shadow-hairline hover:bg-hover",
                  )}
                >
                  {expiryChoiceLabel(days)}
                </button>
              ))}
            </div>
          </div>
          {error && <p role="alert" className="text-xs text-red">{error}</p>}
        </div>
      ) : (
        <div className="flex flex-col gap-3">
          <label className="flex flex-col gap-1 text-xs">
            <span className="font-medium text-ink">{t("artifacts.field_title")}</span>
            <input
              type="text"
              data-upload-title=""
              value={title}
              onChange={(e) => setTitle(e.target.value)}
              placeholder={t("artifacts.field_title_placeholder")}
              className="h-9 rounded-control border border-line bg-surface px-3 text-sm text-ink outline-none focus:border-accent-ink"
            />
          </label>

          <label className="flex flex-col gap-1 text-xs">
            <span className="font-medium text-ink">{t("artifacts.field_summary")}</span>
            <input
              type="text"
              value={summary}
              onChange={(e) => setSummary(e.target.value)}
              placeholder={t("artifacts.field_summary_placeholder")}
              className="h-9 rounded-control border border-line bg-surface px-3 text-sm text-ink outline-none focus:border-accent-ink"
            />
          </label>

          <label className="flex flex-col gap-1 text-xs">
            <span className="font-medium text-ink">{t("artifacts.field_file")}</span>
            <input
              type="file"
              accept=".html,.htm,.zip,text/html,application/zip"
              onChange={(e) => setFile(e.target.files?.[0] ?? null)}
              className="rounded-control border border-line bg-inset px-2.5 py-2 text-xs text-ink"
            />
            <span className="text-submeta text-ink-3">{t("artifacts.field_file_hint")}</span>
          </label>

          {!file && (
            <label className="flex flex-col gap-1 text-xs">
              <span className="font-medium text-ink">{t("artifacts.field_html")}</span>
              <textarea
                data-upload-html=""
                rows={5}
                value={htmlText}
                onChange={(e) => setHtmlText(e.target.value)}
                placeholder={t("artifacts.field_html_placeholder")}
                className="rounded-control border border-line bg-surface p-2.5 font-mono text-xs text-ink outline-none focus:border-accent-ink"
              />
            </label>
          )}

          <div className="flex flex-col gap-1.5 text-xs">
            <span className="font-medium text-ink">{t("artifacts.network_label")}</span>
            <div className="grid grid-cols-3 gap-1.5">
              {NETWORK_CHOICES.map((lvl) => (
                <button
                  key={lvl}
                  type="button"
                  aria-pressed={network === lvl}
                  onClick={() => setNetwork(lvl)}
                  className={cx(
                    "flex flex-col items-start rounded-control border px-2.5 py-2 text-left transition-colors",
                    network === lvl ? "border-ink bg-ink text-surface" : "border-line bg-surface text-ink hover:bg-hover",
                  )}
                >
                  <span className="font-medium">{networkLabel(lvl)}</span>
                  <span className={cx("mt-0.5 text-submeta", network === lvl ? "text-surface/80" : "text-ink-3")}>
                    {networkHint(lvl)}
                  </span>
                </button>
              ))}
            </div>
          </div>

          <label className="flex cursor-pointer items-center gap-2 text-xs text-ink">
            <input
              type="checkbox"
              checked={allowDownloads}
              onChange={(e) => setAllowDownloads(e.target.checked)}
              className="size-3.5 rounded accent-accent-ink"
            />
            <span>{t("artifacts.allow_downloads_label")}</span>
          </label>

          {error && <p role="alert" className="text-xs text-red">{error}</p>}
        </div>
      )}
    </Dialog>
  );
}

function ReviewDraftDialog({
  initialDraft,
  initialPreviewUrl,
  onClose,
  onPublished,
  onDeclined,
}: {
  initialDraft: ArtifactDraftDTO;
  initialPreviewUrl: string;
  onClose: () => void;
  onPublished: (artifact: ArtifactDTO) => void;
  onDeclined: (draftId: string) => void;
}) {
  const [draft, setDraft] = useState(initialDraft);
  const [previewUrl, setPreviewUrl] = useState(initialPreviewUrl);
  const [expiryDays, setExpiryDays] = useState<ArtifactExpiryDays>(() => normalizeExpiryDays(initialDraft.suggested_expiry_days));
  const [autoUpdate, setAutoUpdate] = useState(false);
  const [published, setPublished] = useState<ArtifactDTO | null>(null);
  const [busy, setBusy] = useState<"publish" | "decline" | null>(null);
  const [error, setError] = useState("");

  const handlePublish = async () => {
    setBusy("publish");
    setError("");
    try {
      const res = await publishArtifactDraft(draft.draft_id, {
        expected_revision: draft.revision,
        content_sha256: draft.content_sha256,
        confirmed: true,
        expires_in_days: expiryDays,
        auto_update: draft.allow_auto_update_opt_in ? autoUpdate : false,
      });
      setPublished(res.artifact);
      onPublished(res.artifact);
      toast(t("artifacts.published_toast"), "ok");
    } catch (e) {
      if (isArtifactErrorCode(e, "draft_changed") || isArtifactErrorCode(e, "revision_conflict")) {
        setError(t("artifacts.draft_changed"));
        const latest = await getArtifactDraft(draft.draft_id).catch(() => null);
        if (latest) {
          setDraft(latest.draft);
          setPreviewUrl(latest.preview_url);
        }
      } else {
        setError(errorText(e));
      }
    } finally {
      setBusy(null);
    }
  };

  const handleDecline = async () => {
    setBusy("decline");
    setError("");
    try {
      await declineArtifactDraft(draft.draft_id, draft.revision);
      onDeclined(draft.draft_id);
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy(null);
    }
  };

  return (
    <Dialog
      open
      title={draft.title}
      width={800}
      onClose={onClose}
      footer={
        published ? (
          <Button tone="primary" onClick={onClose}>
            {t("artifacts.done")}
          </Button>
        ) : (
          <>
            <Button tone="quiet" busy={busy === "decline"} disabled={busy !== null} onClick={() => void handleDecline()}>
              {t("artifacts.decline_action")}
            </Button>
            <Button tone="primary" icon="web" busy={busy === "publish"} disabled={busy !== null} onClick={() => void handlePublish()}>
              {t("artifacts.publish_action")}
            </Button>
          </>
        )
      }
    >
      {published ? (
        <div className="flex flex-col gap-3">
          <p className="text-sm font-medium text-green">{t("artifacts.published_success")}</p>
          {published.url && (
            <>
              <code className="block truncate rounded-control border border-line bg-inset px-3 py-2 font-mono text-xs text-ink">
                {published.url}
              </code>
              <div className="flex flex-wrap items-center gap-2">
                <Button tone="secondary" icon="copy" onClick={() => void copyText(published.url!, { done: t("artifacts.link_copied") })}>
                  {t("artifacts.copy_link")}
                </Button>
                <Button tone="primary" icon="external" href={published.url}>
                  {t("artifacts.open_page")}
                </Button>
              </div>
            </>
          )}
        </div>
      ) : (
        <div className="flex flex-col gap-3">
          <ArtifactOriginLine origin={draft} variant="draft" className="rounded-control border border-line bg-inset px-2.5 py-1.5" />
          <div className="flex flex-wrap items-center gap-2 text-xs text-ink-2">
            <NetworkBadge level={draft.network_level} />
            <span>{t("artifacts.files_and_size", { count: draft.file_count, size: formatArtifactBytes(draft.total_bytes) })}</span>
            <span>{draft.allow_downloads ? t("artifacts.downloads_on") : t("artifacts.downloads_off")}</span>
          </div>
          {draft.warnings.length > 0 && <DraftWarningsBox warnings={draft.warnings} />}
          <ArtifactPreviewFrame
            previewUrl={previewUrl}
            title={draft.title}
            allowDownloads={draft.allow_downloads}
            heightClass="h-60"
          />
          <div className="flex flex-col gap-2 rounded-control border border-line bg-inset px-3 py-2.5">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className="text-xs font-medium text-ink">{t("artifacts.lifetime_label")}</span>
              <div className="flex flex-wrap items-center gap-1">
                {EXPIRY_CHOICES.map((days) => (
                  <button
                    key={days}
                    type="button"
                    aria-pressed={expiryDays === days}
                    onClick={() => setExpiryDays(days)}
                    className={cx(
                      "rounded-control px-2 py-1 text-xs font-medium",
                      expiryDays === days ? "bg-ink text-surface" : "bg-surface text-ink-2 shadow-hairline hover:bg-hover",
                    )}
                  >
                    {expiryChoiceLabel(days)}
                  </button>
                ))}
              </div>
            </div>
            {draft.allow_auto_update_opt_in && (
              <label className="flex cursor-pointer items-start gap-2 pt-1 text-xs text-ink">
                <input
                  type="checkbox"
                  checked={autoUpdate}
                  onChange={(e) => setAutoUpdate(e.target.checked)}
                  className="mt-0.5 size-3.5 rounded accent-accent-ink"
                />
                <span>
                  <span className="font-medium text-ink">
                    {draft.source_kind === "agent_session"
                      ? t("artifacts.auto_update_opt_in_agent")
                      : t("artifacts.auto_update_opt_in")}
                  </span>
                  <span className="mt-0.5 block text-label text-ink-2">
                    {draft.source_kind === "agent_session"
                      ? t("artifacts.auto_update_opt_in_agent_hint")
                      : t("artifacts.auto_update_opt_in_hint")}
                  </span>
                </span>
              </label>
            )}
          </div>
          {error && <p role="alert" className="text-xs text-red">{error}</p>}
        </div>
      )}
    </Dialog>
  );
}
