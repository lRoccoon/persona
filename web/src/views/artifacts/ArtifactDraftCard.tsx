import { useEffect, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import {
  declineArtifactDraft,
  EXPIRY_CHOICES,
  formatArtifactBytes,
  getArtifactDraft,
  isArtifactErrorCode,
  normalizeExpiryDays,
  parseArtifactConfirmPayload,
  publishArtifactDraft,
  type ArtifactConfirmCardPayload,
  type ArtifactDTO,
  type ArtifactExpiryDays,
} from "../../lib/artifacts";
import { navigate } from "../../lib/router";
import type { Interaction } from "../../lib/types";
import { Button, copyText, cx, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Card } from "../chat/Interactions";
import { ArtifactPreviewFrame } from "./ArtifactPreviewFrame";
import { ArtifactOriginLine, DraftWarningsBox, expiryChoiceLabel, fallbackReasonLabel, NetworkBadge } from "./artifact-labels";

export function ArtifactDraftCard({ ix, fallback }: { ix: Interaction; fallback: ReactNode }) {
  const initial = parseArtifactConfirmPayload(ix.tool_input);
  const [draft, setDraft] = useState<ArtifactConfirmCardPayload | null>(initial);
  const [expiryDays, setExpiryDays] = useState<ArtifactExpiryDays>(() => initial?.suggested_expiry_days ?? 7);
  const [autoUpdate, setAutoUpdate] = useState(false);
  const [busy, setBusy] = useState<"publish" | "decline" | "refresh" | null>(null);
  const [error, setError] = useState("");
  const [changedNotice, setChangedNotice] = useState(false);
  const [published, setPublished] = useState<ArtifactDTO | null>(null);
  const [declined, setDeclined] = useState(false);

  useEffect(() => {
    const parsed = parseArtifactConfirmPayload(ix.tool_input);
    setDraft(parsed);
    setExpiryDays(parsed?.suggested_expiry_days ?? 7);
    setAutoUpdate(false);
    setError("");
    setChangedNotice(false);
    setPublished(null);
    setDeclined(false);
  }, [ix.id, ix.tool_input]);

  if (!draft) return <>{fallback}</>;

  const reloadDraft = async () => {
    setBusy("refresh");
    try {
      const latest = await getArtifactDraft(draft.draft_id);
      setDraft({
        draft_id: latest.draft.draft_id,
        revision: latest.draft.revision,
        content_sha256: latest.draft.content_sha256,
        preview_url: latest.preview_url,
        title: latest.draft.title,
        summary: latest.draft.summary,
        target_artifact_id: latest.draft.target_artifact_id,
        network_level: latest.draft.network_level,
        allow_downloads: latest.draft.allow_downloads,
        suggested_expiry_days: normalizeExpiryDays(latest.draft.suggested_expiry_days),
        allow_auto_update_opt_in: latest.draft.allow_auto_update_opt_in,
        file_count: latest.draft.file_count,
        total_bytes: latest.draft.total_bytes,
        fallback_reason: latest.draft.fallback_reason,
        warnings: latest.draft.warnings,
        source_kind: latest.draft.source_kind,
        source_machine_id: latest.draft.source_machine_id,
        source_machine_name: latest.draft.source_machine_name,
        source_session_id: latest.draft.source_session_id,
        source_session_title: latest.draft.source_session_title,
        source_todo_id: latest.draft.source_todo_id,
        source_todo_title: latest.draft.source_todo_title,
      });
      if (!latest.draft.allow_auto_update_opt_in) setAutoUpdate(false);
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy(null);
    }
  };

  const handlePublish = async () => {
    setBusy("publish");
    setError("");
    setChangedNotice(false);
    try {
      const res = await publishArtifactDraft(draft.draft_id, {
        expected_revision: draft.revision,
        content_sha256: draft.content_sha256,
        confirmed: true,
        expires_in_days: expiryDays,
        auto_update: draft.allow_auto_update_opt_in ? autoUpdate : false,
      });
      setPublished(res.artifact);
      toast(t("artifacts.published_toast"), "ok");
    } catch (e) {
      if (isArtifactErrorCode(e, "draft_changed") || isArtifactErrorCode(e, "revision_conflict")) {
        setChangedNotice(true);
        await reloadDraft();
        return;
      }
      setError(errorText(e));
    } finally {
      setBusy(null);
    }
  };

  const handleDecline = async () => {
    setBusy("decline");
    setError("");
    try {
      await declineArtifactDraft(draft.draft_id, draft.revision);
      setDeclined(true);
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy(null);
    }
  };

  if (published) {
    return (
      <Card
        kicker={t("artifacts.card_kicker")}
        title={published.title}
        kind={{ icon: "web", word: t("artifacts.status_active"), tone: "green" }}
        footer={
          <div className="flex w-full flex-wrap items-center justify-end gap-2">
            <Button tone="quiet" size="sm" onClick={() => navigate({ name: "published" })}>
              {t("artifacts.manage_pages")}
            </Button>
            {published.url && (
              <>
                <Button tone="secondary" size="sm" icon="copy" onClick={() => void copyText(published.url!)}>
                  {t("artifacts.copy_link")}
                </Button>
                <Button tone="primary" size="sm" icon="external" href={published.url}>
                  {t("artifacts.open_page")}
                </Button>
              </>
            )}
          </div>
        }
      >
        <div className="flex flex-col gap-2 text-xs text-ink-2">
          <p className="font-medium text-green">{t("artifacts.published_success")}</p>
          <ArtifactOriginLine origin={published} variant="published" />
          {published.url && (
            <code className="block truncate rounded-control border border-line bg-inset px-2.5 py-1.5 font-mono text-label text-ink">
              {published.url}
            </code>
          )}
        </div>
      </Card>
    );
  }

  if (declined) {
    return (
      <Card
        kicker={t("artifacts.card_kicker")}
        title={draft.title}
        kind={{ icon: "web", word: t("artifacts.draft_declined_badge"), tone: "quiet" }}
        footer={null}
      >
        <p className="text-xs text-ink-2">{t("artifacts.draft_declined")}</p>
      </Card>
    );
  }

  return (
    <Card
      kicker={t("artifacts.card_kicker")}
      title={draft.title}
      kind={{ icon: "web", word: draft.target_artifact_id ? t("artifacts.card_update_kicker") : t("artifacts.card_kicker"), tone: "needs" }}
      busy={busy !== null}
      footer={
        <div className="flex w-full flex-wrap items-center justify-end gap-2">
          <Button
            tone="quiet"
            data-action="decline-draft"
            disabled={busy !== null}
            busy={busy === "decline"}
            onClick={() => void handleDecline()}
          >
            {t("artifacts.decline_action")}
          </Button>
          <Button
            tone="primary"
            icon="web"
            data-action="confirm-draft-publish"
            disabled={busy !== null}
            busy={busy === "publish"}
            onClick={() => void handlePublish()}
          >
            {t("artifacts.publish_action")}
          </Button>
        </div>
      }
    >
      <div className="flex flex-col gap-3">
        <ArtifactOriginLine origin={draft} variant="draft" className="rounded-control border border-line bg-inset px-2.5 py-1.5" />
        {draft.summary && <p className="text-xs leading-snug text-ink-2">{draft.summary}</p>}
        <div className="flex flex-wrap items-center gap-1.5 text-label text-ink-2">
          <NetworkBadge level={draft.network_level} />
          <span className="rounded-full bg-field px-2 py-0.5 font-medium text-ink-2">
            {t("artifacts.files_and_size", { count: draft.file_count, size: formatArtifactBytes(draft.total_bytes) })}
          </span>
          <span className="rounded-full bg-field px-2 py-0.5 font-medium text-ink-2">
            {draft.allow_downloads ? t("artifacts.downloads_on") : t("artifacts.downloads_off")}
          </span>
        </div>

        {draft.fallback_reason && (
          <div role="status" className="flex items-start gap-2 rounded-control border border-line bg-inset px-3 py-2 text-xs text-ink-2">
            <Icon name="info" size={14} className="mt-0.5 shrink-0 text-ink-3" />
            <span>{fallbackReasonLabel(draft.fallback_reason)}</span>
          </div>
        )}

        {changedNotice && (
          <div role="alert" className="flex items-start gap-2 rounded-control border border-orange/40 bg-orange-tint/40 px-3 py-2 text-xs text-ink">
            <Icon name="shieldAlert" size={14} className="mt-0.5 shrink-0 text-orange" />
            <span>{t("artifacts.draft_changed")}</span>
          </div>
        )}

        {draft.warnings && draft.warnings.length > 0 && <DraftWarningsBox warnings={draft.warnings} />}

        <ArtifactPreviewFrame
          previewUrl={draft.preview_url}
          title={draft.title}
          allowDownloads={draft.allow_downloads}
          heightClass="h-64"
        />

        <div className="flex flex-col gap-2 rounded-control border border-line bg-inset px-3 py-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-xs font-medium text-ink">{t("artifacts.lifetime_label")}</span>
            <div className="flex flex-wrap items-center gap-1" role="group" aria-label={t("artifacts.lifetime_label")}>
              {EXPIRY_CHOICES.map((days) => {
                const selected = expiryDays === days;
                return (
                  <button
                    key={days}
                    type="button"
                    data-draft-expiry={String(days)}
                    aria-pressed={selected}
                    disabled={busy !== null}
                    onClick={() => setExpiryDays(days)}
                    className={cx(
                      "rounded-control px-2 py-1 text-label font-medium transition-colors",
                      selected ? "bg-ink text-surface" : "bg-surface text-ink-2 shadow-hairline hover:bg-hover hover:text-ink",
                    )}
                  >
                    {expiryChoiceLabel(days)}
                  </button>
                );
              })}
            </div>
          </div>

          {draft.allow_auto_update_opt_in && (
            <label className="flex cursor-pointer items-start gap-2 pt-1 text-xs text-ink">
              <input
                type="checkbox"
                data-draft-auto-update=""
                checked={autoUpdate}
                disabled={busy !== null}
                onChange={(e) => setAutoUpdate(e.target.checked)}
                className="mt-0.5 size-3.5 rounded accent-accent-ink"
              />
              <span className="min-w-0 leading-snug">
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

        {error && (
          <p role="alert" className="text-xs text-red">
            {error}
          </p>
        )}
      </div>
    </Card>
  );
}
