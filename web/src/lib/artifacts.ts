// Typed client and domain helpers for Web Publishing (/api/v1/artifacts* and /api/v1/artifact-drafts*).
// Imported only by lazy PublishedPages, ArtifactDraftCard, and on-demand HtmlPreview publish action.
import { api, ApiError, enc } from "./api";

export type ArtifactNetworkLevel = "offline" | "standard" | "open";
export type ArtifactExpiryDays = 0 | 1 | 7 | 30;
export type ArtifactStatus = "active" | "revoked";
export type ArtifactDraftStatus = "pending" | "published" | "declined" | "withdrawn" | "expired";
export type ArtifactSourceKind = "owner_upload" | "assistant_tool" | "agent_session";

export interface ArtifactWarning {
  kind: "secret_suspected" | "absolute_asset_path" | string;
  rule?: string;
  file?: string;
  line?: number;
  snippet?: string;
  message?: string;
}

export interface ArtifactFileEntry {
  path: string;
  sha256: string;
  size_bytes: number;
  mime: string;
}

export interface ArtifactLimits {
  max_site_bytes: number;
  max_file_bytes: number;
  max_files_per_site: number;
  max_active_per_owner: number;
  max_versions_per_site: number;
  max_pending_drafts_per_owner: number;
  max_total_hub_bytes: number;
}

export interface ArtifactConfigResponse {
  enabled: boolean;
  public_origin: string;
  mode: string;
  default_network: ArtifactNetworkLevel;
  default_allow_downloads: boolean;
  default_expiry_days: ArtifactExpiryDays;
  globally_paused: boolean;
  limits: ArtifactLimits;
}

export interface ArtifactDTO {
  artifact_id: string;
  title: string;
  summary?: string;
  status: ArtifactStatus;
  expired: boolean;
  current_version: number;
  revision: number;
  network_level: ArtifactNetworkLevel;
  allow_downloads: boolean;
  entry_path: string;
  content_sha256: string;
  total_bytes: number;
  file_count: number;
  auto_update_enabled: boolean;
  auto_update_source_kind?: ArtifactSourceKind | string;
  auto_update_machine_id?: string;
  auto_update_conversation?: string;
  can_toggle_auto_update: boolean;
  source_kind?: ArtifactSourceKind | string;
  source_machine_id?: string;
  source_machine_name?: string;
  source_session_id?: string;
  source_session_title?: string;
  source_todo_id?: string;
  source_todo_title?: string;
  expires_at?: string;
  expiry_reminder_muted?: boolean;
  view_count: number;
  last_viewed_at?: string;
  revoked_at?: string;
  revoked_by_kind?: string;
  revoked_reason?: string;
  url?: string;
  link_unavailable?: boolean;
  files?: ArtifactFileEntry[];
  created_at: string;
  updated_at: string;
}

export interface ArtifactDraftDTO {
  draft_id: string;
  source_kind: ArtifactSourceKind | string;
  source_conversation?: string;
  source_machine_id?: string;
  source_machine_name?: string;
  source_session_id?: string;
  source_session_title?: string;
  source_todo_id?: string;
  source_todo_title?: string;
  allow_auto_update_opt_in: boolean;
  target_artifact_id?: string;
  status: ArtifactDraftStatus;
  title: string;
  summary?: string;
  network_level: ArtifactNetworkLevel;
  allow_downloads: boolean;
  entry_path: string;
  content_sha256: string;
  total_bytes: number;
  file_count: number;
  warnings: ArtifactWarning[];
  suggested_expiry_days: ArtifactExpiryDays;
  fallback_reason?: string;
  revision: number;
  published_artifact_id?: string;
  published_version?: number;
  interaction_id?: string;
  files?: ArtifactFileEntry[];
  expires_at: string;
  created_at: string;
  updated_at: string;
}

export interface ArtifactVersionDTO {
  version: number;
  title: string;
  network_level: ArtifactNetworkLevel;
  allow_downloads: boolean;
  content_sha256: string;
  total_bytes: number;
  file_count: number;
  by_kind: string;
  by_actor?: string;
  note?: string;
  created_at: string;
}

export interface ArtifactConfirmCardPayload {
  draft_id: string;
  revision: number;
  content_sha256: string;
  preview_url: string;
  title: string;
  summary?: string;
  target_artifact_id?: string;
  network_level: ArtifactNetworkLevel;
  allow_downloads: boolean;
  suggested_expiry_days: ArtifactExpiryDays;
  allow_auto_update_opt_in: boolean;
  file_count: number;
  total_bytes: number;
  fallback_reason?: string;
  warnings?: ArtifactWarning[];
  source_kind?: ArtifactSourceKind | string;
  source_machine_id?: string;
  source_machine_name?: string;
  source_session_id?: string;
  source_session_title?: string;
  source_todo_id?: string;
  source_todo_title?: string;
}

export const EXPIRY_CHOICES: readonly ArtifactExpiryDays[] = [1, 7, 30, 0];
export const NETWORK_CHOICES: readonly ArtifactNetworkLevel[] = ["offline", "standard", "open"];

export function normalizeExpiryDays(days: unknown): ArtifactExpiryDays {
  return days === 0 || days === 1 || days === 7 || days === 30 ? days : 7;
}

export function normalizeNetworkLevel(level: unknown): ArtifactNetworkLevel {
  return level === "offline" || level === "open" ? level : "standard";
}

export function parseArtifactConfirmPayload(raw: unknown): ArtifactConfirmCardPayload | null {
  if (!raw || typeof raw !== "object") return null;
  const o = raw as Record<string, unknown>;
  if (
    typeof o.draft_id !== "string" || !o.draft_id
    || typeof o.revision !== "number" || !Number.isFinite(o.revision) || o.revision <= 0
    || typeof o.content_sha256 !== "string" || !o.content_sha256
    || typeof o.title !== "string"
  ) {
    return null;
  }
  const warnings = Array.isArray(o.warnings)
    ? o.warnings.filter((w): w is ArtifactWarning => Boolean(w && typeof w === "object" && typeof (w as ArtifactWarning).kind === "string"))
    : undefined;
  return {
    draft_id: o.draft_id,
    revision: o.revision,
    content_sha256: o.content_sha256,
    preview_url: typeof o.preview_url === "string" ? o.preview_url : "",
    title: o.title,
    summary: typeof o.summary === "string" ? o.summary : undefined,
    target_artifact_id: typeof o.target_artifact_id === "string" ? o.target_artifact_id : undefined,
    network_level: normalizeNetworkLevel(o.network_level),
    allow_downloads: o.allow_downloads === true,
    suggested_expiry_days: normalizeExpiryDays(o.suggested_expiry_days),
    allow_auto_update_opt_in: o.allow_auto_update_opt_in === true,
    file_count: typeof o.file_count === "number" && Number.isFinite(o.file_count) ? o.file_count : 1,
    total_bytes: typeof o.total_bytes === "number" && Number.isFinite(o.total_bytes) ? o.total_bytes : 0,
    fallback_reason: typeof o.fallback_reason === "string" ? o.fallback_reason : undefined,
    warnings,
    source_kind: typeof o.source_kind === "string" && o.source_kind ? o.source_kind : undefined,
    source_machine_id: typeof o.source_machine_id === "string" && o.source_machine_id ? o.source_machine_id : undefined,
    source_machine_name: typeof o.source_machine_name === "string" && o.source_machine_name ? o.source_machine_name : undefined,
    source_session_id: typeof o.source_session_id === "string" && o.source_session_id ? o.source_session_id : undefined,
    source_session_title: typeof o.source_session_title === "string" && o.source_session_title ? o.source_session_title : undefined,
    source_todo_id: typeof o.source_todo_id === "string" && o.source_todo_id ? o.source_todo_id : undefined,
    source_todo_title: typeof o.source_todo_title === "string" && o.source_todo_title ? o.source_todo_title : undefined,
  };
}

/**
 * Verifies that a preview URL is an http(s) URL on a separate publishing origin
 * (never same-origin with the App, never javascript:/data:/blob:).
 */
export function isSafePreviewUrl(rawUrl: string, appOrigin = typeof window !== "undefined" ? window.location.origin : ""): boolean {
  const trimmed = rawUrl.trim();
  if (!trimmed) return false;
  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    return false;
  }
  if (parsed.protocol !== "https:" && parsed.protocol !== "http:") return false;
  if (appOrigin && parsed.origin.toLowerCase() === appOrigin.toLowerCase()) return false;
  return parsed.pathname.startsWith("/p/") || parsed.pathname.startsWith("/s/");
}

/**
 * Sandbox tokens for preview iframes on the publishing origin.
 * Intentionally omits `allow-same-origin` and `allow-top-navigation`.
 */
export function previewSandbox(allowDownloads: boolean): string {
  return allowDownloads
    ? "allow-scripts allow-forms allow-modals allow-downloads"
    : "allow-scripts allow-forms allow-modals";
}

export function formatArtifactBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return "0 B";
  if (bytes < 1024) return `${Math.round(bytes)} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(bytes < 10 * 1024 ? 1 : 0)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

export function isArtifactErrorCode(err: unknown, code: string): boolean {
  return err instanceof ApiError && err.code === code;
}

export function getArtifactsConfig(): Promise<ArtifactConfigResponse> {
  return api<ArtifactConfigResponse>("/artifacts/config", { dedupe: false });
}

export function listArtifacts(): Promise<{ artifacts: ArtifactDTO[]; globally_paused: boolean }> {
  return api<{ artifacts: ArtifactDTO[]; globally_paused: boolean }>("/artifacts", { dedupe: false });
}

export function getArtifactLink(id: string): Promise<{ url: string }> {
  return api<{ url: string }>(`/artifacts/${enc(id)}/link`, { dedupe: false });
}

export function listArtifactVersions(id: string): Promise<{ versions: ArtifactVersionDTO[] }> {
  return api<{ versions: ArtifactVersionDTO[] }>(`/artifacts/${enc(id)}/versions`, { dedupe: false });
}

export function restoreArtifactVersion(id: string, version: number, expectedRevision: number): Promise<{ artifact: ArtifactDTO }> {
  return api<{ artifact: ArtifactDTO }>(`/artifacts/${enc(id)}/restore`, {
    method: "POST",
    json: { version, expected_revision: expectedRevision },
  });
}

export function updateArtifact(
  id: string,
  patch: {
    expected_revision: number;
    title?: string;
    expires_in_days?: ArtifactExpiryDays;
    auto_update_enabled?: boolean;
    network_level?: ArtifactNetworkLevel;
    allow_downloads?: boolean;
    expiry_reminder_muted?: boolean;
  },
): Promise<{ artifact: ArtifactDTO }> {
  return api<{ artifact: ArtifactDTO }>(`/artifacts/${enc(id)}`, {
    method: "PATCH",
    json: patch,
  });
}

export function revokeArtifact(id: string, expectedRevision: number): Promise<{ artifact: ArtifactDTO }> {
  return api<{ artifact: ArtifactDTO }>(`/artifacts/${enc(id)}`, {
    method: "DELETE",
    query: { expected_revision: String(expectedRevision) },
    json: { expected_revision: expectedRevision },
  });
}

export interface ArtifactPermanentDeleteResponse {
  artifact_id: string;
  deleted: boolean;
  audit_id: string;
}

export function permanentDeleteArtifact(
  id: string,
  expectedRevision: number,
): Promise<ArtifactPermanentDeleteResponse> {
  return api<ArtifactPermanentDeleteResponse>(`/artifacts/${enc(id)}/permanent-delete`, {
    method: "POST",
    json: { expected_revision: expectedRevision },
  });
}

export function republishArtifact(
  id: string,
  expectedRevision: number,
  expiresInDays: ArtifactExpiryDays = 7,
): Promise<{ artifact: ArtifactDTO }> {
  return api<{ artifact: ArtifactDTO }>(`/artifacts/${enc(id)}/republish`, {
    method: "POST",
    json: { expected_revision: expectedRevision, expires_in_days: expiresInDays },
  });
}

export function mintArtifactPreviewToken(id: string): Promise<{ preview_url: string; expires_at: string }> {
  return api<{ preview_url: string; expires_at: string }>(`/artifacts/${enc(id)}/preview-token`, {
    method: "POST",
  });
}

export function listArtifactDrafts(): Promise<{ drafts: ArtifactDraftDTO[] }> {
  return api<{ drafts: ArtifactDraftDTO[] }>("/artifact-drafts", { dedupe: false });
}

export function getArtifactDraft(draftId: string): Promise<{ draft: ArtifactDraftDTO; preview_url: string }> {
  return api<{ draft: ArtifactDraftDTO; preview_url: string }>(`/artifact-drafts/${enc(draftId)}`, { dedupe: false });
}

export function createArtifactDraftJSON(payload: {
  title: string;
  summary?: string;
  network_level?: ArtifactNetworkLevel;
  allow_downloads?: boolean;
  target_artifact_id?: string;
  suggested_expiry_days?: ArtifactExpiryDays;
  html: string;
}): Promise<{ draft: ArtifactDraftDTO; preview_url: string }> {
  return api<{ draft: ArtifactDraftDTO; preview_url: string }>("/artifact-drafts", {
    method: "POST",
    json: payload,
  });
}

export function createArtifactDraftUpload(
  file: Blob,
  contentType: "application/zip" | "text/html",
  params: {
    title: string;
    summary?: string;
    network_level?: ArtifactNetworkLevel;
    allow_downloads?: boolean;
    expires_in_days?: ArtifactExpiryDays;
  },
): Promise<{ draft: ArtifactDraftDTO; preview_url: string }> {
  const query: Record<string, string> = { title: params.title };
  if (params.summary) query.summary = params.summary;
  if (params.network_level) query.network = params.network_level;
  if (params.allow_downloads !== undefined) query.allow_downloads = String(params.allow_downloads);
  if (params.expires_in_days !== undefined) query.expires_in_days = String(params.expires_in_days);
  return api<{ draft: ArtifactDraftDTO; preview_url: string }>("/artifact-drafts", {
    method: "POST",
    query,
    headers: { "Content-Type": contentType },
    body: file,
  });
}

export function publishArtifactDraft(
  draftId: string,
  body: {
    expected_revision: number;
    content_sha256: string;
    confirmed: true;
    expires_in_days?: ArtifactExpiryDays;
    auto_update: boolean;
  },
): Promise<{ artifact: ArtifactDTO }> {
  return api<{ artifact: ArtifactDTO }>(`/artifact-drafts/${enc(draftId)}/publish`, {
    method: "POST",
    json: body,
  });
}

export function declineArtifactDraft(draftId: string, expectedRevision: number): Promise<{ draft: ArtifactDraftDTO }> {
  return api<{ draft: ArtifactDraftDTO }>(`/artifact-drafts/${enc(draftId)}/decline`, {
    method: "POST",
    json: { expected_revision: expectedRevision },
  });
}
