// "Published pages": tokenless hub-admin overview, global kill switch (pause/resume),
// and audited force-offline controls for published static sites (docs/server/web-publishing.md).
// Hub administrators intentionally never see published URLs, raw tokens, or token hashes.
import { useMemo, useState } from "react";
import { t } from "../../i18n";
import { Button, Dialog, cx, toast } from "../../ui/atoms";
import { SearchField } from "../../ui/SearchField";
import { onSegmentKey } from "../../ui/Segmented";
import {
  AdminError,
  errorText,
  getAdminArtifacts,
  permanentDeleteAdminArtifact,
  revokeAdminArtifact,
  setAdminArtifactsPause,
} from "../api";
import { centerName, dateTime } from "../logic";
import { Card, Dot, EmptyState, ErrorBox, Field, Line, Loader, Notice, PageHeader, Tag, useLoad } from "../parts";
import { useShared } from "../store";
import type { AdminArtifactItem } from "../types";

type StatusFilter = "all" | "active" | "expired" | "revoked";

function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return "0 B";
  if (bytes < 1024) return `${Math.round(bytes)} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(bytes < 10 * 1024 ? 1 : 0)} KB`;
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GB`;
}

function effectiveStatus(item: AdminArtifactItem): "active" | "expired" | "revoked" {
  if (item.status === "revoked") return "revoked";
  if (item.expired) return "expired";
  return "active";
}

function networkLabel(level: string): string {
  if (level === "offline") return t("admin-pages-published.net_offline");
  if (level === "open") return t("admin-pages-published.net_open");
  return t("admin-pages-published.net_standard");
}

function modeLabel(mode: string): string {
  if (mode === "subdomain") return t("admin-pages-published.mode_subdomain");
  return t("admin-pages-published.mode_path");
}

export function PublishedPages() {
  const { mesh } = useShared();
  const load = useLoad(getAdminArtifacts);
  const [statusFilter, setStatusFilter] = useState<StatusFilter>("all");
  const [query, setQuery] = useState("");
  const [pauseOpen, setPauseOpen] = useState(false);
  const [pauseReason, setPauseReason] = useState("");
  const [pauseBusy, setPauseBusy] = useState(false);
  const [pauseError, setPauseError] = useState("");

  const [revoking, setRevoking] = useState<AdminArtifactItem | null>(null);
  const [revokeReason, setRevokeReason] = useState("");
  const [revokeBusy, setRevokeBusy] = useState(false);
  const [revokeError, setRevokeError] = useState("");

  const [deleting, setDeleting] = useState<AdminArtifactItem | null>(null);
  const [deleteReason, setDeleteReason] = useState("");
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState("");

  const refused = load.error instanceof AdminError && load.error.code === "member_hub";
  const member = refused || mesh?.role === "member";
  const data = load.data;
  const items = useMemo(() => data?.artifacts ?? [], [data]);

  const counts = useMemo(() => {
    let active = 0;
    let expired = 0;
    let revoked = 0;
    for (const item of items) {
      const st = effectiveStatus(item);
      if (st === "active") active++;
      else if (st === "expired") expired++;
      else revoked++;
    }
    return { all: items.length, active, expired, revoked };
  }, [items]);

  const filtered = useMemo(() => {
    const q = query.trim().toLocaleLowerCase();
    return items.filter((item) => {
      const st = effectiveStatus(item);
      if (statusFilter !== "all" && st !== statusFilter) return false;
      if (!q) return true;
      const hay = `${item.title}\n${item.owner_label ?? ""}\n${item.owner_subject}\n${item.artifact_id}`.toLocaleLowerCase();
      return hay.includes(q);
    });
  }, [items, statusFilter, query]);

  const handleConfirmPause = async () => {
    setPauseBusy(true);
    setPauseError("");
    try {
      const res = await setAdminArtifactsPause(true, pauseReason.trim());
      load.set((cur) => (cur ? { ...cur, paused: res.paused, pause_reason: res.pause_reason, pause_updated_at: res.pause_updated_at } : cur));
      setPauseOpen(false);
      setPauseReason("");
      toast(t("admin-pages-published.paused_toast"), "ok");
    } catch (e) {
      setPauseError(errorText(e));
    } finally {
      setPauseBusy(false);
    }
  };

  const handleResume = async () => {
    setPauseBusy(true);
    try {
      const res = await setAdminArtifactsPause(false, "");
      load.set((cur) => (cur ? { ...cur, paused: res.paused, pause_reason: res.pause_reason, pause_updated_at: res.pause_updated_at } : cur));
      toast(t("admin-pages-published.resumed_toast"), "ok");
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setPauseBusy(false);
    }
  };

  const handleConfirmRevoke = async () => {
    if (!revoking || !revokeReason.trim()) return;
    setRevokeBusy(true);
    setRevokeError("");
    try {
      const res = await revokeAdminArtifact(revoking.artifact_id, revokeReason.trim());
      const now = new Date().toISOString();
      load.set((cur) => {
        if (!cur) return cur;
        return {
          ...cur,
          artifacts: cur.artifacts.map((a) =>
            a.artifact_id === revoking.artifact_id
              ? {
                ...a,
                status: "revoked",
                revision: res.revision ?? a.revision + 1,
                auto_update_enabled: false,
                revoked_by_kind: "admin",
                revoked_reason: res.reason,
                revoked_at: now,
              }
              : a,
          ),
        };
      });
      setRevoking(null);
      setRevokeReason("");
      toast(t("admin-pages-published.revoked_toast"), "ok");
    } catch (e) {
      setRevokeError(errorText(e));
    } finally {
      setRevokeBusy(false);
    }
  };

  const handleConfirmPermanentDelete = async () => {
    const trimmed = deleteReason.trim();
    if (!deleting || !trimmed || deleteBusy) return;
    setDeleteBusy(true);
    setDeleteError("");
    try {
      await permanentDeleteAdminArtifact(deleting.artifact_id, deleting.revision, trimmed);
      const deletedId = deleting.artifact_id;
      load.set((cur) => {
        if (!cur) return cur;
        return {
          ...cur,
          artifacts: cur.artifacts.filter((a) => a.artifact_id !== deletedId),
        };
      });
      setDeleting(null);
      setDeleteReason("");
      toast(t("admin-pages-published.permanent_deleted_toast"), "ok");
    } catch (e) {
      const msg = e instanceof AdminError && e.code === "revision_conflict" ? e.message : errorText(e);
      setDeleteError(msg);
      toast(msg, "error");
      if (e instanceof AdminError && (e.status === 409 || e.status === 404)) {
        setDeleting(null);
        void load.reload();
      }
    } finally {
      setDeleteBusy(false);
    }
  };

  return (
    <>
      <PageHeader
        title={t("admin-nav.published")}
        subtitle={t("admin-pages-published.subtitle")}
        right={
          !member && (
            <Button tone="secondary" icon="retry" disabled={load.loading} onClick={() => void load.reload()}>
              {t("admin-pages-published.refresh")}
            </Button>
          )
        }
      />

      {member ? (
        <Card>
          <EmptyState
            icon="mesh"
            title={
              mesh?.role === "member"
                ? t("admin-pages-published.managed_by_named", { name: centerName(mesh) })
                : t("admin-pages-published.managed_by_primary")
            }
          >
            {t("admin-pages-published.member_detail")}
          </EmptyState>
        </Card>
      ) : load.loading && !data ? (
        <Loader />
      ) : load.error && !data ? (
        <ErrorBox error={load.error} onRetry={load.reload} />
      ) : data && !data.enabled ? (
        <Card>
          <EmptyState icon="web" title={t("admin-pages-published.disabled_title")}>
            {t("admin-pages-published.disabled_detail")}
          </EmptyState>
        </Card>
      ) : data ? (
        <>
          <Card title={t("admin-pages-published.kill_switch_title")}>
            <Line
              label={
                <span className="inline-flex items-center gap-2 font-medium">
                  <Dot tone={data.paused ? "orange" : "green"} pulse={!data.paused} />
                  {data.paused ? t("admin-pages-published.state_paused") : t("admin-pages-published.state_serving")}
                </span>
              }
              hint={
                data.paused
                  ? (
                    <>
                      {t("admin-pages-published.state_paused_hint")}
                      {data.pause_reason && <span className="mt-1 block text-ink-2">{t("admin-pages-published.pause_reason_line", { reason: data.pause_reason })}</span>}
                      {data.pause_updated_at && <span className="mt-0.5 block">{t("admin-pages-published.pause_updated_at", { time: dateTime(data.pause_updated_at) })}</span>}
                    </>
                  )
                  : t("admin-pages-published.state_serving_hint")
              }
            >
              {data.paused ? (
                <Button
                  tone="primary"
                  data-action="resume-publishing"
                  busy={pauseBusy}
                  disabled={pauseBusy}
                  onClick={() => void handleResume()}
                >
                  {t("admin-pages-published.resume_action")}
                </Button>
              ) : (
                <Button
                  tone="danger"
                  data-action="open-pause"
                  disabled={pauseBusy}
                  onClick={() => {
                    setPauseReason("");
                    setPauseError("");
                    setPauseOpen(true);
                  }}
                >
                  {t("admin-pages-published.pause_action")}
                </Button>
              )}
            </Line>
          </Card>

          <Card title={t("admin-pages-published.overview_title")} footer={t("admin-pages-published.no_links_note")}>
            <Line label={t("admin-pages-published.origin_label")} mono>
              <span>{data.public_origin}</span>
              <Tag tone="gray">{modeLabel(data.mode)}</Tag>
            </Line>
            <Line label={t("admin-pages-published.default_network_label")}>
              <Tag tone={data.default_network === "open" ? "orange" : data.default_network === "offline" ? "gray" : "green"}>
                {networkLabel(data.default_network)}
              </Tag>
            </Line>
            <Line label={t("admin-pages-published.storage_label")} hint={t("admin-pages-published.blobs_count", { count: data.blob_count })}>
              <span className="font-mono">
                {formatBytes(data.storage_bytes)} / {formatBytes(data.limits.max_total_hub_bytes)}
              </span>
            </Line>
            <Line label={t("admin-pages-published.inventory_summary_label")}>
              <span>
                {t("admin-pages-published.inventory_summary", {
                  active: counts.active,
                  total: counts.all,
                })}
              </span>
            </Line>
          </Card>

          <Card
            title={t("admin-pages-published.inventory_title")}
            right={
              <div className="flex flex-wrap items-center gap-1" role="radiogroup" aria-label={t("admin-pages-published.filter_label")}>
                {(["all", "active", "expired", "revoked"] as const).map((st, i, all) => {
                  const selected = statusFilter === st;
                  const label = st === "all"
                    ? t("admin-pages-published.filter_all")
                    : st === "active"
                      ? t("admin-pages-published.status_active")
                      : st === "expired"
                        ? t("admin-pages-published.status_expired")
                        : t("admin-pages-published.status_revoked");
                  return (
                    <button
                      key={st}
                      type="button"
                      role="radio"
                      aria-checked={selected}
                      tabIndex={selected ? 0 : -1}
                      onClick={() => setStatusFilter(st)}
                      onKeyDown={(e) => onSegmentKey(e, i, all.length, (j) => setStatusFilter(all[j]!))}
                      className={cx(
                        "rounded-control px-2 py-1 text-xs font-medium transition-colors",
                        selected ? "bg-ink text-surface" : "bg-surface text-ink-2 shadow-hairline hover:bg-hover hover:text-ink",
                      )}
                    >
                      {label} ({counts[st]})
                    </button>
                  );
                })}
              </div>
            }
          >
            <div className="px-4 py-2.5">
              <SearchField tone="inset" value={query} onChange={setQuery} placeholder={t("admin-pages-published.search_placeholder")} />
            </div>

            {!filtered.length ? (
              <EmptyState icon="web" title={query.trim() || statusFilter !== "all" ? t("admin-pages-published.empty_filtered") : t("admin-pages-published.empty_title")}>
                {!query.trim() && statusFilter === "all" ? t("admin-pages-published.empty_detail") : undefined}
              </EmptyState>
            ) : (
              filtered.map((item) => {
                const st = effectiveStatus(item);
                const statusTone = st === "active" ? "green" : st === "expired" ? "orange" : "red";
                const statusLabel = st === "active"
                  ? t("admin-pages-published.status_active")
                  : st === "expired"
                    ? t("admin-pages-published.status_expired")
                    : item.revoked_by_kind === "admin"
                      ? t("admin-pages-published.status_forced_offline")
                      : item.revoked_by_kind === "assistant"
                        ? t("admin-pages-published.status_revoked_assistant")
                        : t("admin-pages-published.status_revoked");
                const ownerDisplay = item.owner_label?.trim() || item.owner_subject;
                return (
                  <div key={item.artifact_id} className="flex flex-wrap items-start justify-between gap-3 px-4 py-3">
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="truncate text-sm font-medium text-ink">{item.title}</span>
                        <Tag tone={statusTone}>{statusLabel}</Tag>
                        <Tag tone="gray">v{item.current_version}</Tag>
                        <Tag tone={item.network_level === "open" ? "orange" : item.network_level === "offline" ? "gray" : "green"}>
                          {networkLabel(item.network_level)}
                        </Tag>
                        {item.allow_downloads && <Tag tone="gray">{t("admin-pages-published.downloads_on")}</Tag>}
                        {item.auto_update_enabled && st === "active" && <Tag tone="accent">{t("admin-pages-published.auto_update_on")}</Tag>}
                      </div>
                      <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-ink-3">
                        <span>{t("admin-pages-published.owner_line", { owner: ownerDisplay })}</span>
                        <span>{t("admin-pages-published.files_and_size", { count: item.file_count, size: formatBytes(item.total_bytes) })}</span>
                        <span>{t("admin-pages-published.views_count", { count: item.view_count })}</span>
                        <span>
                          {item.expires_at
                            ? t("admin-pages-published.expires_at", { date: dateTime(item.expires_at) })
                            : t("admin-pages-published.expiry_long_term")}
                        </span>
                      </div>
                      {item.status === "revoked" && item.revoked_reason && (
                        <p className="mt-1 text-xs text-red">
                          {t(
                            item.revoked_by_kind === "assistant"
                              ? "admin-pages-published.assistant_revoked_reason_line"
                              : "admin-pages-published.revoked_reason_line",
                            { reason: item.revoked_reason },
                          )}
                        </p>
                      )}
                    </div>

                    {item.status !== "revoked" ? (
                      <Button
                        size="sm"
                        tone="danger"
                        data-action="force-offline"
                        data-artifact-id={item.artifact_id}
                        onClick={() => {
                          setRevoking(item);
                          setRevokeReason("");
                          setRevokeError("");
                        }}
                      >
                        {t("admin-pages-published.force_offline_action")}
                      </Button>
                    ) : (
                      <Button
                        size="sm"
                        tone="danger"
                        data-action="permanent-delete"
                        data-artifact-id={item.artifact_id}
                        onClick={() => {
                          setDeleting(item);
                          setDeleteReason("");
                          setDeleteError("");
                        }}
                      >
                        {t("admin-pages-published.permanent_delete_action")}
                      </Button>
                    )}
                  </div>
                );
              })
            )}
          </Card>

          <Notice tone="gray" icon="shield" title={t("admin-pages-published.audit_note")} />
        </>
      ) : null}

      <Dialog
        open={pauseOpen}
        title={t("admin-pages-published.pause_dialog_title")}
        width={480}
        onClose={() => !pauseBusy && setPauseOpen(false)}
        footer={
          <>
            <Button tone="quiet" disabled={pauseBusy} onClick={() => setPauseOpen(false)}>
              {t("common.cancel")}
            </Button>
            <Button
              tone="danger"
              data-action="confirm-pause"
              busy={pauseBusy}
              disabled={pauseBusy}
              onClick={() => void handleConfirmPause()}
            >
              {t("admin-pages-published.pause_confirm_action")}
            </Button>
          </>
        }
      >
        <div className="flex flex-col gap-3">
          <p className="text-xs leading-relaxed text-ink-2">{t("admin-pages-published.pause_dialog_body")}</p>
          <Field
            label={t("admin-pages-published.pause_reason_label")}
            value={pauseReason}
            onChange={setPauseReason}
            placeholder={t("admin-pages-published.pause_reason_placeholder")}
            maxLength={500}
            autoFocus
            error={pauseError || undefined}
          />
        </div>
      </Dialog>

      <Dialog
        open={revoking !== null}
        title={t("admin-pages-published.revoke_dialog_title")}
        width={480}
        onClose={() => !revokeBusy && setRevoking(null)}
        footer={
          <>
            <Button tone="quiet" disabled={revokeBusy} onClick={() => setRevoking(null)}>
              {t("common.cancel")}
            </Button>
            <Button
              tone="danger"
              data-action="confirm-force-offline"
              busy={revokeBusy}
              disabled={revokeBusy || !revokeReason.trim()}
              onClick={() => void handleConfirmRevoke()}
            >
              {t("admin-pages-published.force_offline_confirm")}
            </Button>
          </>
        }
      >
        <div className="flex flex-col gap-3">
          {revoking && (
            <p className="text-xs leading-relaxed text-ink-2">
              {t("admin-pages-published.revoke_dialog_body", { title: revoking.title })}
            </p>
          )}
          <Field
            label={t("admin-pages-published.revoke_reason_label")}
            hint={t("admin-pages-published.revoke_reason_hint")}
            value={revokeReason}
            onChange={setRevokeReason}
            placeholder={t("admin-pages-published.revoke_reason_placeholder")}
            maxLength={500}
            autoFocus
            error={revokeError || undefined}
          />
        </div>
      </Dialog>

      <Dialog
        open={deleting !== null}
        title={t("admin-pages-published.permanent_delete_dialog_title")}
        width={480}
        onClose={() => !deleteBusy && setDeleting(null)}
        footer={
          <>
            <Button tone="quiet" disabled={deleteBusy} onClick={() => setDeleting(null)}>
              {t("common.cancel")}
            </Button>
            <Button
              tone="danger"
              data-action="confirm-permanent-delete"
              busy={deleteBusy}
              disabled={deleteBusy || !deleteReason.trim()}
              onClick={() => void handleConfirmPermanentDelete()}
            >
              {t("admin-pages-published.permanent_delete_confirm")}
            </Button>
          </>
        }
      >
        <form
          className="flex flex-col gap-3"
          onSubmit={(e) => {
            e.preventDefault();
            void handleConfirmPermanentDelete();
          }}
        >
          {deleting && (
            <p className="text-xs leading-relaxed text-ink-2">
              {t("admin-pages-published.permanent_delete_dialog_body", {
                title: deleting.title,
                owner: deleting.owner_label?.trim() || deleting.owner_subject,
              })}
            </p>
          )}
          <Field
            label={t("admin-pages-published.permanent_delete_reason_label")}
            hint={t("admin-pages-published.permanent_delete_reason_hint")}
            value={deleteReason}
            onChange={setDeleteReason}
            placeholder={t("admin-pages-published.permanent_delete_reason_placeholder")}
            multiline
            maxLength={500}
            disabled={deleteBusy}
            autoFocus
            error={deleteError || undefined}
          />
        </form>
      </Dialog>
    </>
  );
}
