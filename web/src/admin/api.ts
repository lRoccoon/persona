import { MANAGER_HEADER } from "../lib/manager-choice";
import { CSRF_HEADERS } from "../lib/compatibility";
import { HubUnreachableError, isNetworkFailure } from "../lib/network-failure";
// The admin API client (docs/operations/admin.md "API"): a session cookie, not the web client's bearer token. Writes carry the
// session's CSRF token, which lives in memory only (GET state hands it out again after a reload).
import { currentLanguage, t } from "../i18n";
import { previewConsent } from "../lib/extension-model";
import { catalogOf, catalogQuery, marketView, type Catalog, type Market, type ExtensionRemovalResult } from "../lib/extension-market";
import type { AddedMachine, AdminArtifactPermanentDeleteResponse, AdminArtifactRevokeResponse, AdminArtifactsListResponse, AdminArtifactsPauseResponse, AdminExtension, AdminExtensions, AdminOwnerOverviewResponse, AdminSessionsResponse, AdminShareRevokeResult, ConnectorRepair, DeviceOwnerBinding, ExtensionMetrics, ExtensionPreview, LinkPair, LogLine, LogsPage, ManagerOwnerBinding, MeshView, MetricsOverview, MetricsWindow, OwnerSubject, OwnershipInspection, SessionAttributionResult, UsageSource, UsageSourceInput, UsageSources, UsageSourceType, UsageTestResult } from "./types";

export class AdminError extends Error {
  status: number;
  code: string;
  retryAfter: number;
  body: Record<string, unknown>;
  constructor(status: number, message: string, body: Record<string, unknown>, retryAfter = 0) {
    super(message);
    this.status = status;
    this.code = typeof body.code === "string" ? body.code : "";
    this.retryAfter = retryAfter;
    this.body = body;
  }
}

export type Transport = (url: string, init: RequestInit) => Promise<Response>;

// fetch's own rejection is the one TypeError that means the hub was not reached (lib/network-failure.ts)
let transport: Transport = (url, init) => fetch(url, init).catch((e: unknown) => { throw e instanceof TypeError ? new HubUnreachableError(e) : e; });
let csrf = "";
let onLoginRequired: () => void = () => {};

export function setTransport(t: Transport) {
  transport = t;
}

export function setCsrf(token: string | undefined) {
  if ((token ?? "") !== csrf) extensionRouting = undefined;
  csrf = token ?? "";
}

export function handleLoginRequired(fn: () => void) {
  onLoginRequired = fn;
}

type Method = "GET" | "POST" | "PUT" | "DELETE";

export async function adminApi<T>(path: string, method: Method = "GET", json?: unknown, assistantId?: string, signal?: AbortSignal): Promise<T> {
  // the hub writes its error text in this language (docs/protocol/i18n.md "Protocol")
  const headers: Record<string, string> = { "Accept-Language": currentLanguage() };
  if (assistantId !== undefined) headers[MANAGER_HEADER] = assistantId;
  let body: string | undefined;
  if (method !== "GET") {
    headers["Content-Type"] = "application/json";
    body = JSON.stringify(json ?? {});
    if (csrf) CSRF_HEADERS.forEach(name => headers[name] = csrf);
  }
  return answer<T>(await transport(`/api/v1/admin${path}`, { method, headers, body, credentials: "same-origin", cache: "no-store", ...(signal && { signal }) }));
}

// adminUpload posts a file as it is (application/octet-stream): the one admin write whose body is not JSON (an extension
// package, docs/operations/admin.md "Extensions"). query carries what the body cannot.
export async function adminUpload<T>(path: string, file: Blob, query: Record<string, string>, assistantId?: string): Promise<T> {
  const headers: Record<string, string> = { "Content-Type": "application/octet-stream", "Accept-Language": currentLanguage() };
  if (csrf) CSRF_HEADERS.forEach(name => headers[name] = csrf);
  if (assistantId !== undefined) headers[MANAGER_HEADER] = assistantId;
  const q = new URLSearchParams(Object.entries(query).filter(([, v]) => v)).toString();
  return answer<T>(await transport(`/api/v1/admin${path}?${q}`, { method: "POST", headers, body: file, credentials: "same-origin", cache: "no-store" }));
}

async function answer<T>(res: Response): Promise<T> {
  const text = await res.text();
  let data: Record<string, unknown> = {};
  try {
    data = text ? JSON.parse(text) : {};
  } catch {
    data = { error: text };
  }
  if (!res.ok) {
    const fromBody = Number(data.retry_after);
    const fromHeader = Number(res.headers.get("Retry-After"));
    const retry = Number.isFinite(fromBody) && fromBody > 0 ? fromBody : Number.isFinite(fromHeader) && fromHeader > 0 ? fromHeader : 0;
    const err = new AdminError(res.status, typeof data.error === "string" && data.error ? data.error : `HTTP ${res.status}`, data, retry);
    if (res.status === 401 && err.code === "login_required") {
      setCsrf("");
      onLoginRequired();
    }
    throw err;
  }
  return data as T;
}

const MESSAGE_KEYS: Record<string, string> = {
  bad_password: "admin-api.err_bad_password",
  weak_password: "admin-api.err_weak_password",
  already_set: "admin-api.err_already_set",
  setup_local_only: "admin-api.err_setup_local_only",
  setup_code_required: "admin-api.err_setup_code_required",
  bad_setup_code: "admin-api.err_bad_setup_code",
  login_required: "admin-api.err_login_required",
  csrf: "admin-api.err_csrf",
  tls_required: "admin-api.err_tls_required",
  widen_cli_only: "admin-api.err_widen_cli_only",
  from_env: "admin-api.err_from_env",
  would_lock_you_out: "admin-api.err_would_lock_you_out",
  invalid_cidr: "admin-api.err_invalid_cidr",
  invalid_id: "admin-api.err_invalid_id",
  invalid_ssh_host: "admin-api.err_invalid_ssh_host",
  invalid_name: "admin-api.err_invalid_name",
  invalid_proxy: "admin-api.err_invalid_proxy",
  invalid_kind: "admin-api.err_invalid_kind",
  ssh_unsupported: "admin-api.err_ssh_unsupported",
  not_service: "admin-api.err_not_service",
  exists: "admin-api.err_exists",
  not_active: "admin-api.err_not_active",
  not_link: "admin-api.err_not_link",
  not_in_group: "admin-api.err_not_in_group",
  not_supervised: "admin-api.err_not_supervised",
  not_implemented: "admin-api.err_not_implemented",
  invalid_address: "admin-api.err_invalid_address",
  unreachable: "admin-api.err_unreachable",
  invalid_code: "admin-api.err_invalid_code",
  no_plugins: "admin-api.err_no_plugins",
  busy: "admin-api.err_busy",
  too_large: "admin-api.err_too_large",
  confirm_required: "admin-api.err_confirm_required",
  no_markets: "admin-api.err_no_markets",
  enrollment_conflict: "admin-api.err_enrollment_conflict",
  inspection_changed: "admin-api.err_inspection_changed",
  source_changed: "admin-api.err_inspection_changed",
  ownership_conflict: "admin-api.err_ownership_conflict",
  source_incomplete: "admin-api.err_source_incomplete",
  source_unsupported: "admin-api.err_source_unsupported",
  source_limit: "admin-api.err_source_limit",
  node_outdated: "admin-api.err_node_outdated",
  machine_offline: "admin-api.err_machine_offline",
  mesh_machine_unsupported: "admin-api.err_mesh_machine_unsupported",
  authority_unavailable: "admin-api.err_authority_unavailable",
  manager_unsupported: "admin-api.err_manager_unsupported",
  revision_conflict: "admin-api.err_revision_conflict",
  share_changed: "admin-api.err_revision_conflict",
  manager_owner_unbound: "admin-api.err_manager_owner_unbound",
};

// errorText is what a person reads for a failed call. Codes not listed here (pair_failed, member_hub,
// center_unreachable…) carry a message the hub wrote for people: shown as it is.
export function errorText(e: unknown): string {
  if (e instanceof AdminError) {
    if (e.code === "rate_limited") return e.retryAfter ? t("admin-api.rate_limited_seconds", { count: e.retryAfter }) : t("admin-api.rate_limited");
    const key = MESSAGE_KEYS[e.code];
    return key ? t(key) : e.message;
  }
  if (isNetworkFailure(e)) return t("admin-api.hub_unreachable");
  return e instanceof Error ? e.message : String(e);
}

// ── the center and connectors (docs/archive/operations/plan-hub-center.md 6) ──

const enc = encodeURIComponent;

export const getMesh = () => adminApi<MeshView>("/mesh");

// setCenter makes hubId (this hub's own id too) the group's center. confirm: go ahead although the center now in place
// cannot be reached (409 confirm_required without it; that hub becomes a member when it comes back).
export const setCenter = (hubId: string, confirm = false) => adminApi<MeshView>(`/peers/${enc(hubId)}/center`, "POST", { confirm });

// addLinkMachine: the computer dials the hub (its persona-link, paired with linkPair next). Live at once.
export const addLinkMachine = (m: { id: string; name: string; icon: string }) => adminApi<AddedMachine>("/machines", "POST", { kind: "link", ...m });

// addServiceMachine: the hub dials the computer's connector. The hub pairs with the pasted link first and only then
// writes hub.json; 502 pair_failed says why in words.
export const addServiceMachine = (m: { id: string; name: string; icon: string; pair_link: string; address?: string; proxy?: string }) =>
  adminApi<AddedMachine>("/machines", "POST", { kind: "service", ...m });

export const linkPair = (id: string) => adminApi<LinkPair>(`/machines/${enc(id)}/link-pair`, "POST");

export const repairConnector = (id: string, pairLink: string, address?: string) =>
  adminApi<ConnectorRepair>(`/machines/${enc(id)}/connector`, "POST", { pair_link: pairLink, address: address || undefined });

// ── extensions (docs/operations/admin.md "Extensions"): install, upgrade, roll back, uninstall, switch ──

// The routes' root: /extensions, or /plugins on a hub from before #1844 (docs/extensions/extensions.md "Naming and compatibility"). Found out once,
// by the list: a 404 there means the older hub, and every call after uses its routes.
type Root = "/extensions" | "/plugins";
type ListAnswer = AdminExtensions & { plugins?: AdminExtension[] };
let rootFound: Promise<{ root: Root; list?: ListAnswer }> | null = null;

function findRoot(): Promise<{ root: Root; list?: ListAnswer }> {
  rootFound ??= adminApi<ListAnswer>("/extensions").then(
    (list) => ({ root: "/extensions" as Root, list }),
    (e) => {
      if (e instanceof AdminError && e.status === 404) return { root: "/plugins" as Root };
      rootFound = null; // not an answer about the routes (logged out, offline): ask again next time
      throw e;
    },
  );
  return rootFound;
}

/** The routes' root, for the calls below. */
const extRoot = async (assistantId?: string): Promise<Root> => {
  if (assistantId === undefined) return (await findRoot()).root;
  await verifyExtensionRouting();
  return "/extensions";
};

let extensionRouting: Promise<void> | undefined;
function verifyExtensionRouting() {
  // Hubs with Admin extension routing reject a malformed selector before forwarding.
  // Probe with a read before exposing controls for a specific assistant.
  return extensionRouting ??= adminApi("/extensions", "GET", undefined, "!").then(
    () => { throw new Error(t("admin-pages-extensions.unsupported_title")); },
    (error: unknown) => {
      if (error instanceof AdminError && error.status === 400 && error.code === "invalid_manager") return;
      throw error;
    },
  ).catch((error) => {
    extensionRouting = undefined;
    throw error;
  });
}

/** Only for tests: forget which routes the hub has. */
export function resetExtensionRoot() {
  rootFound = null;
  extensionRouting = undefined;
}

export async function getExtensions(assistantId?: string): Promise<AdminExtensions> {
  const read = (r: ListAnswer): AdminExtensions => ({ ...r, extensions: r.extensions ?? r.plugins ?? [] });
  if (assistantId !== undefined) return read(await adminApi<ListAnswer>(await extRoot(assistantId), "GET", undefined, assistantId));
  const found = await findRoot();
  // the probe's own answer serves the first call; later ones (after a change) ask again
  if (found.list) {
    const list = found.list;
    rootFound = Promise.resolve({ root: found.root });
    return read(list);
  }
  return read(await adminApi<ListAnswer>(found.root));
}

// previewExtension stages source (dir: / file: / https://…#sha256= / remote:) on the hub: what it may do, before anything
// installs. upgrade: the installed extension's id when this is its new version.
export const previewExtension = async (source: string, upgrade?: string, assistantId?: string) =>
  adminApi<ExtensionPreview>(`${await extRoot(assistantId)}/preview`, "POST", { source, upgrade: upgrade || undefined }, assistantId);

export const uploadExtension = async (file: File, upgrade?: string, assistantId?: string) =>
  adminUpload<ExtensionPreview>(`${await extRoot(assistantId)}/upload`, file, { name: file.name, upgrade: upgrade ?? "" }, assistantId);

export const installExtension = async (pv: ExtensionPreview, assistantId?: string) =>
  adminApi<AdminExtension>(`${await extRoot(assistantId)}/install`, "POST", previewConsent(pv), assistantId);

export const upgradeExtension = async (id: string, pv: ExtensionPreview, assistantId?: string) =>
  adminApi<AdminExtension>(`${await extRoot(assistantId)}/${enc(pv.rename_from || id)}/upgrade`, "POST", previewConsent(pv), assistantId);

export const rollbackExtension = async (id: string, assistantId?: string) => adminApi<AdminExtension>(`${await extRoot(assistantId)}/${enc(id)}/rollback`, "POST", undefined, assistantId);

export const setExtensionEnabled = async (id: string, enabled: boolean, assistantId?: string) => adminApi<AdminExtension>(`${await extRoot(assistantId)}/${enc(id)}/enabled`, "PUT", { enabled }, assistantId);
/** On, off, or null back to the default for its source (docs/extensions/extensions.md "Sandbox"); the answer is the extension. */
export const setExtensionSandbox = async (id: string, enabled: boolean | null, assistantId?: string) => adminApi<AdminExtension>(`${await extRoot(assistantId)}/${enc(id)}/sandbox`, "PUT", { enabled }, assistantId);
/** Let a sandboxed extension reach one more host (#5697): host, host:port or an http(s) URL; the answer is the extension. */
export const allowExtensionHost = async (id: string, host: string, assistantId?: string) => adminApi<AdminExtension>(`${await extRoot(assistantId)}/${enc(id)}/egress/allow`, "POST", { host }, assistantId);
export const revokeExtensionHost = async (id: string, host: string, assistantId?: string) => adminApi<AdminExtension>(`${await extRoot(assistantId)}/${enc(id)}/egress/allow?host=${enc(host)}`, "DELETE", undefined, assistantId);

export const uninstallExtension = async (id: string, keepData: boolean, assistantId?: string) =>
  adminApi<ExtensionRemovalResult>(`${await extRoot(assistantId)}/${enc(id)}`, "DELETE", { keep_data: keepData }, assistantId);

// ── extension markets (docs/extensions/extensions.md "Extension marketplace"): the apps' routes under /extensions/-/, behind the admin session. Installing
// and upgrading from a market's preview go through installExtension / upgradeExtension above (the preview's id and digest).

const markets = async (assistantId?: string) => `${await extRoot(assistantId)}/-/markets`;
export const getMarkets = async (assistantId?: string) => adminApi<{ markets?: Market[] }>(await markets(assistantId), "GET", undefined, assistantId).then((r) => (r.markets ?? []).map(marketView));
export const addMarket = async (spec: string, token?: string, keys?: string[], assistantId?: string) =>
  adminApi<Market>(await markets(assistantId), "POST", { spec, ...(token ? { token } : {}), ...(keys?.length ? { keys } : {}) }, assistantId).then(marketView);
/** A private market's trusted keys (docs/extensions/extensions.md "Private market keys"): add one, remove one by key id. */
export const addMarketKey = async (id: string, key: string, assistantId?: string) => adminApi<Market>(`${await markets(assistantId)}/${enc(id)}/keys`, "POST", { key }, assistantId).then(marketView);
export const removeMarketKey = async (id: string, keyID: string, assistantId?: string) => adminApi<Market>(`${await markets(assistantId)}/${enc(id)}/keys/${enc(keyID)}`, "DELETE", undefined, assistantId).then(marketView);
export const removeMarket = async (id: string, assistantId?: string) => adminApi<{ ok: boolean }>(`${await markets(assistantId)}/${enc(id)}`, "DELETE", undefined, assistantId);
export const refreshMarket = async (id: string, assistantId?: string) => adminApi<Market>(`${await markets(assistantId)}/${enc(id)}/refresh`, "POST", undefined, assistantId).then(marketView);
export const setMarketToken = async (id: string, token: string, assistantId?: string) => adminApi<Market>(`${await markets(assistantId)}/${enc(id)}/token`, "PUT", { token }, assistantId).then(marketView);
export const getCatalog = async (q?: string, market?: string, refresh?: boolean, assistantId?: string) =>
  adminApi<Catalog>(`${await extRoot(assistantId)}/-/catalog${catalogQuery(q, market, refresh)}`, "GET", undefined, assistantId).then(catalogOf);
/** Both keys: a hub from before #1844 reads `plugin`, a newer one `extension` (or `plugin`). */
export const previewFromMarket = async (market: string, extension: string, assistantId?: string) =>
  adminApi<ExtensionPreview>(`${await extRoot(assistantId)}/-/catalog/preview`, "POST", { market, extension, plugin: extension }, assistantId);

// ── how the extensions run (docs/extensions/extensions.md "Runtime status"): counts and logs, on a hub from #1857 on (older ones 404) ──

async function extensionMetrics<T>(path: string, assistantId?: string): Promise<T> {
  const root = assistantId === undefined ? "/extensions" : await extRoot(assistantId);
  return adminApi<T>(root + path, "GET", undefined, assistantId);
}

export const getMetricsOverview = async (window: MetricsWindow = "24h", assistantId?: string) => extensionMetrics<MetricsOverview>(`/-/metrics?window=${window}`, assistantId);

export const getExtensionMetrics = async (id: string, window: MetricsWindow, assistantId?: string) => extensionMetrics<ExtensionMetrics>(`/${enc(id)}/metrics?window=${window}`, assistantId);

export const getExtensionLogs = (id: string, q = "", since?: number, assistantId?: string) => {
  const p = new URLSearchParams();
  if (q) p.set("q", q);
  if (since !== undefined) p.set("since", String(since));
  const qs = p.toString();
  return extensionMetrics<LogsPage>(`/${enc(id)}/logs${qs ? `?${qs}` : ""}`, assistantId);
};

/** Hands each new line of an extension's log (after since) to onLine until the returned stop; onError when it breaks. */
export type LogFollower = (id: string, since: number, onLine: (l: LogLine) => void, onError: () => void, assistantId?: string) => () => void;

// The real one is the server-sent events stream (the browser reconnects with Last-Event-ID); the mock hub sets its own.
let follower: LogFollower = (id, since, onLine, onError, assistantId) => {
  const q = new URLSearchParams({ since: String(since) });
  if (assistantId !== undefined) q.set("manager", assistantId);
  const es = new EventSource(`/api/v1/admin/extensions/${enc(id)}/logs/stream?${q}`, { withCredentials: true });
  es.onmessage = (ev) => {
    try {
      onLine(JSON.parse(ev.data) as LogLine);
    } catch {
      // a line that is not one: skipped
    }
  };
  es.onerror = () => {
    if (es.readyState === EventSource.CLOSED) onError();
  };
  return () => es.close();
};

export function setLogFollower(f: LogFollower) {
  follower = f;
}

export const followExtensionLogs: LogFollower = (...args) => follower(...args);

// ── usage sources (docs/server/usage-windows.md "Account-pool gateways"): the gateways whose usage windows join the sidebar's ──

export const getUsageSources = () => adminApi<UsageSources>("/usage-sources");
export const saveUsageSettings = (s: { enabled?: boolean; poll_minutes?: number; hidden_providers?: string[] }) => adminApi<UsageSources>("/usage-sources", "PUT", s);
export const addUsageSource = (s: UsageSourceInput) => adminApi<{ source: UsageSource }>("/usage-sources", "POST", s);
export const editUsageSource = (id: string, s: UsageSourceInput) => adminApi<{ source: UsageSource }>(`/usage-sources/${enc(id)}`, "PUT", s);
export const removeUsageSource = (id: string) => adminApi<{ ok: boolean }>(`/usage-sources/${enc(id)}`, "DELETE");
// testUsageSource reads once, read-only, and saves nothing. With id the saved key is used at the saved address unless clear_key is set.
export const testUsageSource = (s: { id?: string; type: UsageSourceType; url: string; key?: string; clear_key?: boolean }) => adminApi<UsageTestResult>("/usage-sources/test", "POST", s);

// ── trusted sharing ownership (docs/server/agent-sharing.md "Trusted ownership") ──

export const getOwnerSubjects = () => adminApi<{ subjects?: OwnerSubject[] }>("/owner-subjects").then((r) => r.subjects ?? []);
export const getOwnerSubjectsOverview = () => adminApi<AdminOwnerOverviewResponse>("/owner-subjects/overview");
export const createOwnerSubject = (label: string, reason: string) => adminApi<OwnerSubject>("/owner-subjects", "POST", { label, reason });
export const renameOwnerSubject = (subject: string, label: string, expectedRevision: number, reason: string) =>
  adminApi<OwnerSubject>(`/owner-subjects/${enc(subject)}`, "PUT", { label, expected_revision: expectedRevision, reason });
export const getDeviceOwner = (credentialId: string) => adminApi<DeviceOwnerBinding>(`/devices/${enc(credentialId)}/owner`);
export const enrollDeviceOwner = (credentialId: string, ownerSubject: string, expectedRevision: number, reason: string) =>
  adminApi<DeviceOwnerBinding>(`/devices/${enc(credentialId)}/owner`, "PUT", { owner_subject: ownerSubject, expected_revision: expectedRevision, reason });
export const withdrawDeviceOwner = (credentialId: string, expectedRevision: number, reason: string) =>
  adminApi<DeviceOwnerBinding>(`/devices/${enc(credentialId)}/owner`, "DELETE", { expected_revision: expectedRevision, reason });
export const getAdminSessions = (machineId: string, q?: string) => {
  const params = new URLSearchParams({ machine_id: machineId });
  if (q && q.trim()) params.set("q", q.trim());
  return adminApi<AdminSessionsResponse>(`/sessions?${params.toString()}`);
};
export const inspectSessionOwnership = (machineId: string, sessionId: string) =>
  adminApi<OwnershipInspection>(`/sessions/${enc(machineId)}/${enc(sessionId)}/ownership-inspection`);
export const attributeSessionOwner = (
  machineId: string,
  sessionId: string,
  payload: { verification_id: string; verification_version: string; owner_subject: string; expected_owner_revision: 0; confirmed: true; reason: string },
) => adminApi<SessionAttributionResult>(`/sessions/${enc(machineId)}/${enc(sessionId)}/owner`, "POST", payload);
export const getManagerOwner = (managerId: string) =>
  adminApi<ManagerOwnerBinding>(`/managers/${enc(managerId)}/owner`);
export const bindManagerOwner = (managerId: string, ownerSubject: string, expectedRevision: number, reason: string) =>
  adminApi<ManagerOwnerBinding>(`/managers/${enc(managerId)}/owner`, "PUT", { owner_subject: ownerSubject, expected_revision: expectedRevision, reason });
export const unbindManagerOwner = (managerId: string, expectedRevision: number, reason: string) =>
  adminApi<ManagerOwnerBinding>(`/managers/${enc(managerId)}/owner`, "DELETE", { expected_revision: expectedRevision, reason });
export const revokeAdminShare = (shareId: string, payload: { manager_id?: string; expected_revision: number; reason: string }) =>
  adminApi<AdminShareRevokeResult>(`/shares/${enc(shareId)}`, "DELETE", payload);

// ── web publishing (docs/server/web-publishing.md): tokenless inventory, global pause, force offline ──

export const getAdminArtifacts = () => adminApi<AdminArtifactsListResponse>("/artifacts");
export const setAdminArtifactsPause = (paused: boolean, reason: string) =>
  adminApi<AdminArtifactsPauseResponse>("/artifacts/pause", "PUT", { paused, reason });
export const revokeAdminArtifact = (artifactId: string, reason: string) =>
  adminApi<AdminArtifactRevokeResponse>(`/artifacts/${enc(artifactId)}/revoke`, "POST", { reason });
export const permanentDeleteAdminArtifact = (artifactId: string, expectedRevision: number, reason: string) =>
  adminApi<AdminArtifactPermanentDeleteResponse>(`/artifacts/${enc(artifactId)}/permanent-delete`, "POST", {
    expected_revision: expectedRevision,
    reason,
  });
