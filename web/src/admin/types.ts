// Shapes of the hub's admin API (docs/operations/admin.md "API", docs/archive/operations/plan-hub-mesh.md 2.7 for peers).
import type { MachineLinkSwitch } from "../lib/types";

export type Access = "loopback" | "lan" | "cidrs" | "any";

export interface AdminState {
  password_set: boolean;
  logged_in: boolean;
  can_setup: boolean;
  // No password yet and the request came over loopback (maybe a reverse proxy on the hub machine relaying the
  // internet): setup also needs the one-time code the hub logs / `personad hub admin setup-code` prints.
  setup_code_required?: boolean;
  csrf?: string;
  hub_name: string;
  version: string;
  session_expires_at?: string;
}

export interface Restart {
  required: boolean;
  reasons: string[];
}

export interface Endpoint {
  url: string;
  kind: string; // ipv6 | name | lan | ipv4
  port: number;
  scheme: string;
  seen_at?: string;
}

export interface TLSInfo {
  listen: string;
  port: number;
  fp: string;
}

export interface Overview {
  hub: {
    hub_id: string;
    name: string;
    name_set: boolean;
    default_name: string;
    version: string;
    started_at: string;
    os: string;
    arch: string;
    container: boolean;
    can_restart: boolean;
  };
  listen: string;
  public_url: string;
  tls: TLSInfo | null;
  endpoints: Endpoint[];
  machines: { total: number; online: number };
  devices: number;
  restart: Restart;
}

export interface DoctorItem {
  level: "ok" | "problem" | "info";
  item: string;
  detail: string;
}

export interface DoctorReport {
  items: DoctorItem[];
  next: string[];
  ran_at: string;
}

export type MachineState = "active" | "pending_add" | "pending_remove";

// How a hub reaches a computer (docs/archive/operations/plan-hub-center.md 4, 5). service: the hub dials the computer's connector; link:
// the computer's persona-link dials the hub; hub: through a member hub of the group (configured on that member only).
export type Via = "local" | "service" | "link" | "ssh" | "tailcat" | "hub";

// One way to a computer (plan 5 "paths"): which hub it goes through, the hub.json entry there, whether it works now.
export interface MachinePath {
  via: Via | string;
  hub_id: string;
  id?: string;
  ok: boolean;
  rtt_ms?: number;
  active?: boolean;
  error?: string;
}

export interface AdminMachine {
  id: string;
  name: string;
  kind: string; // local | service | link | ssh | tailcat | hub
  icon?: string;
  ssh_host?: string;
  online: boolean;
  error?: string;
  transport?: string;
  node_version?: string;
  node_mismatch?: boolean;
  os?: string;
  last_seen?: string;
  link?: { version?: string; address?: string; since?: string } | null;
  state: MachineState;
  tailcat?: boolean;
  address?: string; // service: the connector's host:port
  proxy?: string; // service: socks5://… it is dialed through (no password)
  hub_id?: string; // the hub it is reached through now
  paths?: MachinePath[];
  link_switch?: MachineLinkSwitch; // switching this ssh computer to Persona Link (#10662); absent from older hubs
}

export interface AddedMachine {
  machine: AdminMachine;
  restart: Restart;
}

// What DELETE /admin/machines/{id} answers. member_restart: the member hubs that had the computer in their hub.json
// and run it until they restart.
export interface RemovedMachine {
  restart?: Restart;
  member_restart?: string[];
}

// POST machines/{id}/connector: a service computer's connector paired again.
export interface ConnectorRepair {
  ok: boolean;
  address: string;
  version: string;
  restart_required: boolean;
}

export interface MachinesView {
  machines: AdminMachine[];
  tls: boolean;
  ssh_setup?: boolean;
  restart: Restart;
}

export interface LinkPair {
  pair_url: string;
  expires_at: string;
  command: string;
}

export type DeviceSharingIneligibleReason =
  | "answer_only_credential"
  | "link_credential"
  | "peer_credential"
  | "extension_credential"
  | "pair_credential"
  | "master_credential"
  | "restricted_credential"
  | "other_authority"
  | "revoked"
  | string;

export interface DeviceSharingOwner {
  owner_subject: string | null;
  binding_revision: number;
  revoked: boolean;
  enrollable: boolean;
  ineligible_reason?: DeviceSharingIneligibleReason;
  auto_enrolled?: boolean;
  approved_by_device_name?: string;
}

export interface OwnerSubject {
  owner_subject: string;
  label: string;
  revision: number;
}

export interface DeviceOwnerBinding {
  credential_id: string;
  owner_subject: string | null;
  binding_revision: number;
  revoked: boolean;
}

export interface AdminOwnerDevice {
  credential_id: string;
  name: string;
  kind: string;
  role: string;
  status: "active" | "revoked" | string;
  binding_revision: number;
  last_seen?: string;
  revoked_at?: string;
  auto_enrolled?: boolean;
  approved_by_device_name?: string;
}

export interface AdminOwnerSession {
  machine_id: string;
  machine_name: string;
  session_id: string;
  title: string;
  updated_at?: string;
  owner_revision: number;
  attributed_at?: string;
  attribution_actor_kind?: "admin" | "candidate_device" | "owner_self_claim" | string;
  attribution_device_name?: string;
}

export interface AdminOwnerShare {
  share_id: string;
  manager_id?: string;
  target_kind?: "agent" | "assistant" | string;
  revision?: number;
  conversation_role?: string;
  machine_id: string;
  machine_name: string;
  session_id: string;
  session_title: string;
  status: "active" | "revoked" | "expired" | string;
  publication_status: "frozen" | "live" | "paused" | string;
  selection_count: number;
  include_future: boolean;
  show_tools: boolean;
  created_at: string;
  expires_at: string;
}

export interface AdminOwnerManager {
  id: string;
  name: string;
  online: boolean;
  sharing_capable: boolean;
  owner_subject: string | null;
  owner_label?: string;
  binding_revision: number;
  bound_at?: string;
  auto_bound?: boolean;
}

export interface ManagerOwnerBinding {
  manager_id: string;
  owner_subject: string | null;
  binding_revision: number;
  bound_by?: string;
  bound_at?: string;
  updated_at?: string;
}

export interface AdminShareRevokeResult {
  share_id: string;
  revision: number;
  status: "revoked" | string;
  target_kind: "agent" | "assistant" | string;
  owner_subject: string;
  manager_id: string;
  audit_id: string;
  notified_credentials: number;
}

export interface AdminOwnerSubjectDetail {
  owner_subject: string;
  label: string;
  revision: number;
  devices: AdminOwnerDevice[];
  sessions: AdminOwnerSession[];
  shares: AdminOwnerShare[];
}

export interface AdminOwnerEnrollmentAudit {
  audit_id: string;
  owner_subject: string;
  owner_label?: string;
  credential_id?: string;
  device_name?: string;
  approving_credential_id?: string;
  approving_device_name?: string;
  revision: number;
  action: "subject_created" | "subject_renamed" | "enrolled" | "auto_enrolled" | "enrollment_confirmed" | "credential_revoked" | string;
  actor_kind: "auto" | "system" | "admin" | string;
  reason: string;
  created_at: string;
}

export interface AdminSessionAttributionAudit {
  audit_id: string;
  machine_id: string;
  machine_name: string;
  session_id: string;
  session_title?: string;
  owner_subject: string;
  owner_label?: string;
  actor_kind: "owner_self_claim" | "candidate_device" | "admin" | string;
  credential_id?: string;
  device_name?: string;
  binding_revision?: number;
  reason: string;
  created_at: string;
}

export interface AdminOwnerOverviewResponse {
  subjects: AdminOwnerSubjectDetail[];
  managers?: AdminOwnerManager[];
  enrollment_audits?: AdminOwnerEnrollmentAudit[];
  attribution_audits?: AdminSessionAttributionAudit[];
  inventory_partial?: boolean;
}

export interface AdminSessionMachine {
  id: string;
  name: string;
  online: boolean;
}

export interface AdminSessionRow {
  machine_id: string;
  machine_name: string;
  session_id: string;
  title: string;
  agent?: string;
  agent_label?: string;
  status?: string;
  cwd?: string;
  updated_at?: string;
  owner_subject: string | null;
  owner_label?: string;
  owner_revision: number;
  attributed_at?: string;
  attribution_actor_kind?: "admin" | "candidate_device" | "owner_self_claim" | string;
  attribution_device_name?: string;
  claim_candidate_subject?: string;
  claim_candidate_label?: string;
  claim_recorded_at?: string;
}

export interface AdminSessionsResponse {
  machine?: AdminSessionMachine;
  sessions: AdminSessionRow[];
  total: number;
  inventory_partial?: boolean;
}

export interface OwnershipInspectionMessage {
  message_id: string;
  role: "user" | "assistant" | string;
  text: string;
}

export interface OwnershipInspection {
  verification_id: string;
  verification_version: string;
  incarnation: string;
  owner_subject: string | null;
  owner_revision: number;
  source_kind: string;
  complete: boolean;
  message_count: number;
  preview: OwnershipInspectionMessage[];
  expires_at: string;
}

export interface SessionAttributionResult {
  owner_subject: string;
  owner_revision: number;
  incarnation: string;
  audit_id: string;
}

export interface Device {
  id: string;
  name: string;
  kind: string;
  role: string;
  created_at?: string;
  last_seen?: string;
  revoked_at?: string;
  machine_id?: string;
  sharing_owner?: DeviceSharingOwner;
}

export interface PhonePair {
  pair_url: string;
  url: string;
  expires_at: string;
  fp?: string;
  qr: { size: number; rows: string[] };
}

export interface NetworkView {
  listen: string;
  public_url: string;
  public_url_from_env?: boolean; // PERSONA_PUBLIC_URL sets it (Docker's .env): shown, not editable here
  tls: TLSInfo | null;
  advertise: string[];
  advertise_ipv6: boolean;
  advertise_lan: boolean;
  endpoints: Endpoint[];
  security: { trusted_cidrs: string[]; allow_public_plaintext: boolean };
  admin: { access: Access; cidrs: string[]; session_hours: number; from_env: boolean; container: boolean };
  you: { address: string; tls: boolean; allowed: Record<Access, boolean> };
  restart: Restart;
}

// refused: the other hub no longer accepts our credential (most likely it disconnected us on its side).
export type PeerState = "connected" | "connecting" | "offline" | "refused";

export interface Peer {
  hub_id: string;
  name: string;
  state: PeerState;
  address?: string;
  rtt_ms?: number;
  since?: string;
  error?: string;
  machines: number; // machines the peer reaches directly and owns
  role?: Role;
}

// The group of hubs (docs/archive/operations/plan-hub-center.md 2, 6): exactly one center serves every client and keeps all state;
// members pass requests and their computers on to it. A lone hub is its own center.
export type Role = "center" | "member";

export interface MeshHub {
  hub_id: string;
  name: string;
  role: Role;
  online: boolean;
  self?: boolean;
  paired?: boolean; // paired with this hub directly
}

export interface MeshView {
  role: Role;
  center: { hub_id: string; name: string; online: boolean };
  term: number;
  hubs: MeshHub[];
}

export interface DiscoveredHub {
  hub_id: string;
  name: string;
  addresses: string[];
  fp: string;
  version?: string;
}

export interface PeersView {
  peers: Peer[];
  discovered: DiscoveredHub[];
}

export interface PeerCode {
  code: string;
  expires_at: string;
}

// POST peers/probe: who answers at an address, to check against what the other hub's admin page shows before
// pasting its peer code. tls_port 0 and an empty fp: that hub has no TLS, so it cannot link.
export interface PeerProbe {
  hub_id: string;
  name: string;
  tls_port: number;
  fp: string;
  version?: string;
}

// ── assistants (docs/operations/admin.md "API": GET /api/v1/admin/managers) ──

export interface AdminManager {
  id: string;
  name: string;
  online: boolean;
  default?: boolean;
  builtin?: boolean;
  host?: string;
  version?: string;
  last_seen?: string;
}

export interface AdminManagersView {
  managers: AdminManager[];
  default: string;
}

// ── extensions (docs/extensions/extensions.md "The hub's API", docs/operations/admin.md "Extensions") ──

export interface PermissionLine {
  key: string; // runs_code | network | hub_api | launcher_keys | secrets
  title: string;
  detail?: string;
}

/**
 * Server-computed rollback affordance on an extension detail (the `rollback` object). The hub
 * decides whether POST …/rollback accepts the current state and which version it restores, so the
 * admin UI follows this instead of inferring the action from `previous_version` (which is empty in
 * the anchor-less built-in predecessor state even though rollback to the built-in works, #21926).
 * Older hubs omit the object; callers fall back to the `previous_version` proxy.
 */
export interface ExtensionRollbackAffordance {
  available: boolean;
  /** The version rollback restores: the previous package version, or the built-in's version. */
  version?: string;
  /** `previous`: the prior package version; `builtin`: the compiled-in predecessor. */
  target?: "previous" | "builtin" | string;
}

export interface AdminExtension {
  id: string;
  name: string;
  kind: string;
  status: string; // running | stopped | starting | needs_setup | disabled | incompatible | error
  error?: string;
  version?: string;
  source?: string; // builtin | hub.json | installed
  enabled: boolean;
  description?: string;
  contributes?: Record<string, string[]>;
  needs_setup?: string[];
  warnings?: string[];
  publisher?: string;
  homepage?: string;
  origin?: string;
  previous_version?: string;
  /** Server-computed rollback affordance (newer hubs); absent on older hubs and fixtures. */
  rollback?: ExtensionRollbackAffordance;
  read_only?: boolean;
  secrets?: { name: string; title: string; required?: boolean; set: boolean }[];
  permissions: PermissionLine[];
  /** An extension running on its own that the hub reaches on its sockets (a `remote:` install): how it is connected. */
  attached?: import("../lib/extensions").ExtensionAttached;
  /** Installed packages the hub runs: the sandbox and what went through the egress proxy (#5696). */
  sandbox?: import("../lib/extensions").ExtensionSandbox;
  /** An extension whose program runs on computers: the hub's aggregate across its machines. */
  node_status?: import("../lib/extensions").NodeStatusSummary;
  /** An extension installed from a market: how its package was verified (docs/extensions/extensions.md "Private market keys"). */
  market_signature?: import("../lib/extension-market").ExtensionSignature;
}

export interface AdminExtensions {
  extensions: AdminExtension[];
  can_install: boolean;
  upload_most: number;
}

export interface ExtensionPreview {
  bundle?: ExtensionPreview[];
  unresolved?: string[];
  depends?: import("../lib/extension-model").DependencyState[];
  preview_id: string;
  manifest: { id: string; name: string; version: string; description?: string; publisher?: string; homepage?: string; contributes?: Record<string, unknown[]> };
  permissions: PermissionLine[];
  permissions_digest: string;
  warnings?: string[];
  expires_at: string;
  upgrade?: boolean;
  rename_from?: string;
  from?: string;
  more_permissions?: boolean;
  added_permissions?: PermissionLine[];
  /** The market it comes from, when previewed from one (docs/extensions/extensions.md "Extension marketplace"). */
  market?: string;
}

// ── how the extensions run (docs/extensions/extensions.md "Runtime status") ──

export type MetricsWindow = "1h" | "24h" | "7d";

export interface MetricsSummary {
  calls: number;
  errors: number;
  error_rate: number;
  /** null without a timed call */
  p50_ms: number | null;
  p95_ms: number | null;
  p99_ms: number | null;
  codes?: Record<string, number>;
}

export interface ExitNote {
  at: string;
  reason: string;
}

export interface ExtensionMetrics {
  extension: string;
  window: MetricsWindow;
  from: string;
  to: string;
  step_seconds: number;
  total: MetricsSummary;
  methods: (MetricsSummary & { method: string })[];
  series: { at: string; calls: number; errors: number; p95_ms: number | null }[];
  starts: number;
  stops: number;
  exits: number;
  exit_reasons?: Record<string, number>;
  recent_exits: ExitNote[];
  counters?: Record<string, number>;
}

export interface ExtensionOverview {
  id: string;
  calls: number;
  errors: number;
  error_rate: number;
  p95_ms: number | null;
  starts: number;
  exits: number;
  last_exit?: ExitNote;
}

export interface MetricsOverview {
  window: MetricsWindow;
  from: string;
  to: string;
  extensions: ExtensionOverview[];
  /** The old paths' calls (/api/v1/plugins…, #1924): the compatibility layer goes once they stop. */
  legacy_calls: { route: string; calls: number; since_start: number }[];
}

export interface LogLine {
  seq: number;
  at: string;
  /** program: its own stderr; hub: the hub's lines about it */
  source: "program" | "hub" | string;
  text: string;
}

export interface LogsPage {
  lines: LogLine[];
  next: number;
  kept: number;
}

// ── usage sources (docs/server/usage-windows.md "Account-pool gateways", docs/operations/admin.md): account-pool gateways feeding the sidebar's usage bars ──

/** relay: a relay's management API (management key); relay_key: the same relay's key self-service usage, read with
 *  an ordinary API key (#12311); generic: Persona's own JSON shape. */
export type UsageSourceType = "relay" | "relay_key" | "generic";

export interface UsageSeen {
  accounts: number;
  windows: number;
  /** accounts with a drawable window, by provider */
  providers: Record<string, number>;
  /** accounts the gateway listed at all */
  listed: number;
  /** relay_key: the relay answered but shares no account quota with this key */
  quota_hidden?: boolean;
}

export interface UsageSourceStatus {
  ok_at?: string;
  tried_at?: string;
  /** the code of the last failed read (unauthorized, unreachable…); empty when it worked */
  error?: string;
  seen?: UsageSeen;
}

export interface UsageSource {
  id: string;
  name: string;
  type: UsageSourceType;
  url: string;
  /** whether a key is saved: the key itself is never sent back */
  has_key: boolean;
  enabled: boolean;
  status: UsageSourceStatus;
}

export interface UsageSources {
  enabled: boolean;
  poll_minutes: number;
  sources: UsageSource[];
  limit: number;
  /** Providers the usage bars leave out (display only), and the ones to choose from (#11753). Absent on an older manager. */
  hidden_providers?: string[];
  providers?: string[];
}

export interface UsageSourceInput {
  name?: string;
  type?: UsageSourceType;
  url?: string;
  /** a new key; left out or empty keeps the saved one */
  key?: string;
  clear_key?: boolean;
  enabled?: boolean;
}

export type UsageTestResult = ({ ok: true } & Pick<UsageSeen, "accounts" | "windows" | "providers" | "listed" | "quota_hidden">) | { ok: false; code: string };

// ── web publishing (docs/server/web-publishing.md): tokenless admin inventory & emergency controls ──

export interface AdminArtifactsLimits {
  max_site_bytes: number;
  max_file_bytes: number;
  max_files_per_site: number;
  max_active_per_owner: number;
  max_versions_per_site: number;
  max_pending_drafts_per_owner: number;
  max_total_hub_bytes: number;
  max_state_value_bytes?: number;
  max_state_bytes_per_page?: number;
  max_state_keys_per_page?: number;
  max_state_bytes_per_owner?: number;
  max_state_total_hub_bytes?: number;
  max_preview_state_bytes?: number;
  max_preview_state_keys?: number;
}

export interface AdminArtifactItem {
  artifact_id: string;
  owner_subject: string;
  owner_label?: string;
  title: string;
  status: "active" | "revoked";
  expired: boolean;
  current_version: number;
  revision: number;
  network_level: "offline" | "standard" | "open";
  allow_downloads: boolean;
  total_bytes: number;
  file_count: number;
  auto_update_enabled: boolean;
  view_count: number;
  last_viewed_at?: string | null;
  expires_at?: string | null;
  revoked_at?: string | null;
  revoked_by_kind?: string;
  revoked_reason?: string;
  created_at: string;
  updated_at: string;
  state_bytes?: number;
  state_key_count?: number;
}

export interface AdminArtifactsListResponse {
  enabled: boolean;
  public_origin: string;
  mode: string;
  default_network: string;
  paused: boolean;
  pause_reason: string;
  pause_updated_at?: string | null;
  storage_bytes: number;
  blob_count: number;
  state_bytes?: number;
  state_key_count?: number;
  limits: AdminArtifactsLimits;
  artifacts: AdminArtifactItem[];
}

export interface AdminArtifactsPauseResponse {
  paused: boolean;
  pause_reason: string;
  pause_updated_at: string;
}

export interface AdminArtifactRevokeResponse {
  artifact_id: string;
  status: string;
  revision?: number;
  reason: string;
}

export interface AdminArtifactPermanentDeleteResponse {
  artifact_id: string;
  deleted: boolean;
  reason: string;
  audit_id: string;
  notified_credentials: number;
}
