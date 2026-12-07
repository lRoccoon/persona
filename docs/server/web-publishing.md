# Web Publishing

Web publishing lets an owner, the built-in assistant, or an eligible coding Agent session on the owner's computers publish static HTML pages and multi-file static sites (including bundled single-page applications) to a dedicated, configurable public origin (`artifacts.public_origin`). Published pages are served directly by the center Hub from content-addressed local storage, independent of any computer or Manager staying online.

When `artifacts.public_origin` is unset, web publishing is completely disabled.

## Configuration (`hub.json`)

All publishing settings live under the optional `artifacts` object in `hub.json` (never hard-coded in the server or clients):

```json
{
  "artifacts": {
    "public_origin": "https://pages.example.com",
    "alias_origins": [],
    "mode": "path",
    "default_network": "standard",
    "standard_cdn_hosts": [
      "https://cdnjs.cloudflare.com",
      "https://cdn.jsdelivr.net",
      "https://unpkg.com",
      "https://cdn.tailwindcss.com",
      "https://code.jquery.com"
    ],
    "default_allow_downloads": false,
    "banner": false,
    "secret_scan": true,
    "allow_indexing": false,
    "limits": {
      "max_site_bytes": 52428800,
      "max_file_bytes": 10485760,
      "max_files_per_site": 1000,
      "max_total_hub_bytes": 5368709120,
      "max_active_per_owner": 100,
      "max_pending_drafts_per_owner": 20,
      "max_versions_per_site": 20,
      "rate_limit_ip_per_min": 120,
      "rate_limit_token_per_min": 240
    }
  }
}
```

### Keys and defaults

| Key | Default | Description |
| --- | --- | --- |
| `artifacts.public_origin` | `""` (disabled) | Canonical `https://host[:port]` origin (`http://` allowed only for loopback hosts such as `http://pages.localhost:18660` in local development). No path, query, fragment, or userinfo. |
| `artifacts.alias_origins` | `[]` | Optional extra origins that also dispatch to published sites; each must pass the same host isolation check. |
| `artifacts.mode` | `"path"` | URL layout. Phase 1 supports `"path"` (`https://<origin>/s/<token>/`). Subdomain mode is reserved for a later phase. |
| `artifacts.default_network` | `"standard"` | Default network policy for new drafts (`"offline"`, `"standard"`, or `"open"`). |
| `artifacts.standard_cdn_hosts` | Five common HTTPS CDNs | HTTPS origins permitted for scripts, styles, and fonts at network level `"standard"`. |
| `artifacts.default_allow_downloads` | `false` | Whether `allow-downloads` is enabled by default on new publishes. |
| `artifacts.banner` | `false` | Injects a small static attribution footer into served entry HTML when enabled. |
| `artifacts.secret_scan` | `true` | Scans text files for secret-looking patterns (warn-only on first publish; forces confirmation fallback on auto-update). |
| `artifacts.allow_indexing` | `false` | When `false`, serves `X-Robots-Tag: noindex, noarchive, nofollow` and `robots.txt` `Disallow: /`. |
| `artifacts.cert_file` / `artifacts.key_file` | `""` | Optional TLS certificate and private key for `artifacts.public_origin`, served by `public.tls_listen` via SNI and reloaded automatically. Requires `public.tls_listen`. |
| `artifacts.limits.*` | See example above | Per-site, per-file, file-count, hub-wide deduplicated storage, per-owner active/draft quotas, version retention, and HTML page-open rate limits. |

### Startup origin isolation check

At Hub startup (`checkArtifacts()` and `checkPrivateNetworkOnly()`):

- `artifacts.public_origin` is refused whenever `security.private_network_only` is enabled.
- `artifacts.public_origin` and every `artifacts.alias_origins` entry are compared against `public_url`, `public.advertise`, `public.link_advertise`, `sharing.public_origin`, `preview.domain`, `preview.allowed_ancestors`, and `sandbox_origin`.
- Comparison normalizes hostnames by lowercasing, removing brackets and ports, and stripping trailing dots.
- **Refused**: the same host, a parent domain, or a child domain of any protected Hub origin (for example, `example.com` or `sub.app.example.com` when `public_url` is `https://app.example.com`).
- **Allowed**: sibling subdomains (for example, `pages.example.com` alongside `app.example.com`, `share.example.com`, and `preview.example.com`), independent domains, and `pages.localhost` alongside bare `localhost` (RFC 6761 single-label loopback TLD) for local development.

## Storage Layout

- Immutable file blobs are stored on the center Hub under `<hub_dir>/artifacts/blobs/<sha256[0:2]>/<sha256>` (`0700` directories, `0600` files), staged via atomic rename from `<hub_dir>/artifacts/tmp/`.
- Identical files across versions and sites share a single blob; Postgres (`published_artifact_blobs`, `published_artifacts`, `published_artifact_versions`, `published_artifact_drafts`, `published_artifact_previews`, `published_artifact_audit`) stores manifests and metadata only.
- Unreferenced blobs older than one hour are swept by a background garbage collector (`SweepArtifactGarbage`) after expired previews and drafts are cleaned up. Soft revocation (`DELETE /api/v1/artifacts/{id}` or `POST /api/v1/admin/artifacts/{id}/revoke`) preserves version rows so the owner can still republish; permanent deletion removes the artifact and all of its version manifests, enabling the next garbage-collection sweep past the grace period to reclaim exclusive blobs while retaining blobs shared with other sites or active pending drafts.
- Capability links are 256-bit random tokens (`43`-character unpadded base64url). Postgres stores:
  - `token_hash`: SHA-256 hex digest used for O(1) public serving lookups.
  - `token_sealed`: AES-256-GCM ciphertext encrypted with a dedicated 32-byte key derived from the Hub's `secret.key` via HKDF-SHA256 with purpose label `persona/artifacts/link-seal/v1` (never the raw `secret.key`).
- If `secret.key` is missing or replaced, published pages continue serving normally via `token_hash`; only re-copying the saved link fails cleanly (`409 link_key_unavailable`) without silently recreating a missing key file. Hub administrators never see links, hashes, or sealed tokens.

## Public Serving, Previews, and Exact CSP Headers

- Published pages are served at `https://<public_origin>/s/<token>/` and pre-publish previews are served on the **same publishing origin** under `https://<public_origin>/p/<preview_token>/`.
- Untrusted site or preview content is **never** served on the App, share, preview, or admin origins. Requests to `/api/public/artifacts/site/*` or `/api/public/artifacts/preview/*` on any non-artifact host always return uniform `404`.
- Requests to `/s/<token>` (no trailing slash) return `307 Temporary Redirect` to `/s/<token>/` with `Cache-Control: no-store` before any database lookup so relative URLs resolve without leaking token existence.
- Member hubs forward matched publishing-origin requests over the authenticated mesh tunnel to the center Hub with zero member-hub caching.
- Every response (HTML and every static asset) includes:
  - `Cache-Control: no-store` (revocation, expiration, and global pause take effect immediately)
  - `X-Content-Type-Options: nosniff`
  - `Referrer-Policy: no-referrer`
  - `Cross-Origin-Opener-Policy: same-origin`
  - `Access-Control-Allow-Origin: *` (never `Access-Control-Allow-Credentials`, never `Set-Cookie`) and `Cross-Origin-Resource-Policy: cross-origin` so ES modules, stylesheets, fonts, and `fetch('./data.json')` work inside an opaque-origin CSP sandbox
  - `X-Frame-Options: DENY` on `/s/` responses (omitted on `/p/` previews, which are governed by exact `frame-ancestors`)
  - `X-Robots-Tag: noindex, noarchive, nofollow` unless `allow_indexing` is `true` (always set on `/p/` previews)
- Non-existent tokens, malformed tokens, expired sites, owner-revoked sites, admin-revoked sites, missing files, and a globally paused Hub all return an identical uniform `404 Not Found`.

### Exact `Content-Security-Policy` headers by network level

Let `<sitePrefix>` be `https://<public_origin>/s/<token>/` (for example `https://pages.example.com/s/<token>/`). All levels enforce `sandbox` **without** `allow-same-origin` and **without** `allow-top-navigation`. When downloads are explicitly enabled on a published page, ` allow-downloads` is appended to the `sandbox` directive.

#### `offline`

```text
default-src 'none'; script-src <sitePrefix> 'unsafe-inline'; style-src <sitePrefix> 'unsafe-inline'; img-src <sitePrefix> data: blob:; font-src <sitePrefix> data:; media-src <sitePrefix> data: blob:; connect-src <sitePrefix>; form-action <sitePrefix>; frame-src 'none'; object-src 'none'; base-uri <sitePrefix>; frame-ancestors 'none'; sandbox allow-scripts allow-forms allow-popups allow-popups-to-escape-sandbox allow-modals
```

#### `standard` (default)

With the default `standard_cdn_hosts` (`https://cdnjs.cloudflare.com https://cdn.jsdelivr.net https://unpkg.com https://cdn.tailwindcss.com https://code.jquery.com`), `connect-src` and `form-action` stay strictly inside `<sitePrefix>`:

```text
default-src 'none'; script-src <sitePrefix> 'unsafe-inline' https://cdnjs.cloudflare.com https://cdn.jsdelivr.net https://unpkg.com https://cdn.tailwindcss.com https://code.jquery.com; style-src <sitePrefix> 'unsafe-inline' https://fonts.googleapis.com https://cdnjs.cloudflare.com https://cdn.jsdelivr.net https://unpkg.com https://cdn.tailwindcss.com https://code.jquery.com; img-src <sitePrefix> data: blob: https:; font-src <sitePrefix> data: https://fonts.gstatic.com https://cdnjs.cloudflare.com https://cdn.jsdelivr.net https://unpkg.com https://cdn.tailwindcss.com https://code.jquery.com; media-src <sitePrefix> data: blob: https:; connect-src <sitePrefix>; form-action <sitePrefix>; frame-src 'none'; object-src 'none'; base-uri <sitePrefix>; frame-ancestors 'none'; sandbox allow-scripts allow-forms allow-popups allow-popups-to-escape-sandbox allow-modals
```

#### `open`

```text
default-src <sitePrefix> https: data: blob:; script-src <sitePrefix> 'unsafe-inline' 'unsafe-eval' https: data: blob:; style-src <sitePrefix> 'unsafe-inline' https: data:; img-src <sitePrefix> https: data: blob:; font-src <sitePrefix> https: data:; media-src <sitePrefix> https: data: blob:; connect-src <sitePrefix> https: wss:; form-action <sitePrefix> https:; frame-src https:; object-src 'none'; base-uri <sitePrefix>; frame-ancestors 'none'; sandbox allow-scripts allow-forms allow-popups allow-popups-to-escape-sandbox allow-modals
```

#### Pre-publish previews (`/p/<preview_token>/`)

Previews use `<previewPrefix> = https://<public_origin>/p/<preview_token>/`, replace `frame-ancestors 'none'` with `frame-ancestors <exact configured App origins>` (derived from `public_url` and `public.advertise`), and restrict the sandbox directive to `sandbox allow-scripts allow-forms allow-modals` (no `allow-popups`, no `allow-downloads`, no `allow-same-origin`).

## Callers: Assistant Conversations and Agent Sessions

Both built-in assistant conversations (`source_kind: "assistant_tool"`) and eligible coding Agent sessions on the owner's trusted computers (`source_kind: "agent_session"`) can draft pages with the `web_publish` MCP tool.

### Caller identity and `source_path` defaults

- Agent sessions (Claude Code, Codex, Antigravity CLI, and Antigravity Desktop) reach `web_publish` through Persona's local MCP server and node socket (`mcp.call` / `cli.call`).
- Caller identity `(machine, session)` is derived strictly from OS process lineage or runtime ownership attested by the node (`a2aCaller` / `runtimeAgentCaller`) and never accepted from tool arguments or forged request fields.
- When `source_path` is provided without an explicit `machine`, it reads from the caller's own computer (and resolves relative paths against the session's working directory on that computer). `from_view` remains limited to assistant conversations.
- Drafts, published pages, and confirmation cards record origin provenance: `source_kind` (`owner_upload`, `assistant_tool`, or `agent_session`), `source_machine_id`, `source_machine_name`, `source_session_id`, `source_session_title`, and (when the session works on a task) `source_todo_id` and `source_todo_title`. The Hub HTTP API exposes these fields on `/api/v1/artifacts` and `/api/v1/artifact-drafts` (enriching live computer and session titles with stored snapshots as fallback), and the confirmation card renders a clear `"Drafted by Agent session <title> on <computer>"` provenance line.

### Mandatory owner gate and strict auto-update isolation

- Every first publish of an Agent-drafted page requires an isolated preview and explicit owner confirmation on an interactive owner device (phone or web app) before any public URL is created.
- `web_publish` confirmation cards are marked `OutwardWrite` and hard-blocked from `agent.delegate` auto-answering so no model can approve publication on the owner's behalf.
- Same-session auto-update applies only when the owner explicitly enabled it for that exact `(owner, manager, source_kind, machine, session)`. Auto-update is never inherited from an assistant conversation to an Agent session, from an Agent session to an assistant conversation, or across different Agent sessions or computers.
- Agents can never turn auto-update on, widen `network_level`, enable `allow_downloads`, publish drafts, restore versions, or republish revoked pages; all of those remain strictly human-only.
- Scheduled routines, background supervision, and Agent sessions working on routine-origin tasks are draft-only (`allow_auto_update_opt_in: false`, no auto-update).

### External-origin exclusions (fail closed)

Sessions driven by external content never receive `web_publish` in per-session tool discovery and are refused fail-closed on invocation (`server/internal/assistant/webpublishadapt/origin.go`):

- **Session & caller verification**: non-built-in managers, missing or unrecognized sessions, untrusted computers, archived/deleted/directory-hidden sessions, and web-bundle review sessions are refused.
- **Direct external markers**: guest/visitor/meeting/bot-group/bot-handoff sessions (`GuestOf`), extension-opened sessions (`OpenedBy != ""` or `ConversationOrigin.Ext != ""`), task-reporting conversations (`IsReporter`, e.g., Lark `/agent` `report_tasks`), dashboard page routines (`PageRoutineOf`), outward assistant conversations (`OutwardReader`), and any non-empty session or node-attested origin outside the explicit owner allowlist (`user`, `channel`, `task`, `spawned`, `weekly_review`) are refused.
- **Inbox-driven sessions**: any session referenced by an Inbox item (`Agent`, `Handling`, `Chain` `agent`/`agent_stopped` links, or Agent `Handoffs`) is refused.
- **Hub-recorded non-owner Agent starts**: any Agent session started through `POST /api/v1/sessions` with an extension or scoped token is recorded via `agents.external_origin` and refused.
- **Task (to-do) origin propagation**: for any Agent linked to one or more to-dos (including dedicated task workspaces), if a to-do was created from an Inbox item (`InboxItem != ""`) or its `Origin`, `ConversationID`, `Supervision.Supervisor`, or `TaskPlan.Conversation` fails any external-origin check above, the Agent is refused.
- **Transitive subagent / custody ancestry**: for any session with a recorded parent (in `assistant_custody`, A2A launches, dispatch, `task_spawn`, or runtime hierarchy fields `ParentSessionID`, `RootSessionID`, `FoldedUnder`), the gate walks ancestors up to depth 16 and refuses if any ancestor is external, if a subagent has no verifiable parent, or if depth exceeds 16.
- **Fail-closed on unreadable state**: if any backing store (guests, origins, external agent origins, Inbox, reporters, to-dos, task plans, custody, A2A launches, or schedule) cannot be read, the call is refused.

## Threat Model and Security Boundaries

| Threat | Mitigation |
| --- | --- |
| Same-origin credential theft (`localStorage`, cookies, Hub APIs) | Published sites and pre-publish previews are served exclusively on `artifacts.public_origin`, checked at startup to reject same-host and parent/child overlaps with all protected Hub origins. Admin and web-shell cookies use `__Host-` host-only semantics. |
| Cross-page interference in path mode | Every site response enforces `CSP: sandbox` without `allow-same-origin`, assigning each page an opaque `null` origin and scoping all CSP fetch/script/connect/form directives to `<public_origin>/s/<token>/`. |
| Unattended or prompt-injected publication / privilege escalation (assistant or Agent sessions) | Agent sessions run arbitrary tools and read untrusted repositories/web pages, so prompt injection is assumed. Defenses: (1) mandatory owner preview and confirmation card clearly identifying `"Drafted by Agent session X on computer Y"`, hard-blocked from `agent.delegate`; (2) publishing a draft, restoring a version, republishing, turning auto-update on, widening the network level, and enabling downloads are strictly **human-only** (accepted only from a live interactive owner device credential or direct owner answer to a Hub-tracked confirmation card, with no bus RPC); (3) secret scanning and conservative network/download defaults; (4) fail-closed external-origin exclusions blocking Inbox, Lark `/agent`, guest, and extension-initiated sessions and their subagents. Taking down an active page (`artifacts.unpublish`, `web_publish` `action: "unpublish"`) only reduces public exposure and is permitted only for interactive owner assistant conversations that most recently published that exact page (`source_kind = "assistant_tool"`, matching owner, manager, machine, and conversation); it records `revoked_by_kind = "assistant"` and an `assistant_revoke` audit row, and the owner can republish at any time. |
| TOCTOU tampering between preview and confirmation | Confirmation binds `expected_revision` and `content_sha256` (covering sorted manifest, `network_level`, and `allow_downloads`). Any change fails closed with `409 draft_changed` and invalidates old preview tokens. |
| Unintended auto-update escalation or secret leaks | Auto-update commits only when enabled by the owner, active and unexpired, invoked interactively from the exact originating `(manager, source_kind, machine, session)`, without widening `network_level` or enabling `allow_downloads`, and with zero secret-scan findings. Any violation falls back to owner confirmation; every auto-update records a version, and rollback disables auto-update. |
| Cross-owner access & admin link exposure | Single-user hubs (no `owner_subjects`) require no owner enrollment while still rejecting machine/manager credentials; registered hubs isolate sites and drafts per `owner_subject` and bind assistant drafts via `manager_owner_bindings` (automatically binding the built-in `assistant` manager on single-owner hubs with only the built-in manager unless explicitly unbound by an administrator). Hub Admin sees only tokenless inventory and has global pause, audited force-offline, and audited permanent-deletion controls. |
| Stale cache, existence oracle, and token logging | Uniform `404` across unknown, malformed, expired, revoked, permanently deleted, and globally paused states; `Cache-Control: no-store` on all responses; 256-bit tokens masked as `<capability>` in request logs and panic recovery. |
| Archive traversal, zip bombs, and quota exhaustion | Strict relative-path validation, symlink/special-file rejection, extension-to-MIME allowlist, credential filename filtering, bounded streaming zip extraction, per-owner/hub quotas, and IPv6 `/64` + token rate limiting on HTML opens (excluding subresources from the page-open bucket). |

## Permanent Deletion API

Revoking a published page (`DELETE /api/v1/artifacts/{id}` for owners, `POST /api/v1/admin/artifacts/{id}/revoke` for Hub Admin) takes the page offline (`status = "revoked"`) while keeping its metadata and version history so the owner can republish it with a fresh link. Permanent deletion is a separate, explicit, irreversible action available **only for pages that are already in `revoked` status**.

### Owner permanent delete

- **Endpoint**: `POST /api/v1/artifacts/{id}/permanent-delete`
- **Auth**: Live interactive human owner device bearer token (`Authorization: Bearer <device-token>`, center Hub only). Refuses master, node/link, manager, assistant, extension, watch, scoped, read-only, and pair credentials (`403 human_owner_required`). No bus RPC exists.
- **Request body** (`Content-Type: application/json`):
  ```json
  {
    "expected_revision": 4
  }
  ```
  - `expected_revision` (integer, required, `>= 1`): must match the artifact's current `revision`.
- **Success response** (`200 OK`, `Cache-Control: no-store`):
  ```json
  {
    "artifact_id": "art_0123456789abcdef",
    "deleted": true,
    "audit_id": "42"
  }
  ```

### Hub Admin permanent delete

- **Endpoint**: `POST /api/v1/admin/artifacts/{id}/permanent-delete`
- **Auth**: Hub Admin session cookie (`__Host-persona_admin`) + `X-Persona-CSRF` header + same-origin checks (center Hub only; member hubs return `409 member_hub`).
- **Request body** (`Content-Type: application/json`):
  ```json
  {
    "expected_revision": 4,
    "reason": "Retention cleanup after takedown"
  }
  ```
  - `expected_revision` (integer, required, `>= 1`): must match the artifact's current `revision`. (`POST /api/v1/admin/artifacts/{id}/revoke` also returns the post-revoke `revision` in its JSON response so administrators can chain force-offline and permanent deletion cleanly.)
  - `reason` (string, required, trimmed length 1–500): recorded in `published_artifact_audit` and sent to the page's owner.
- **Success response** (`200 OK`, `Cache-Control: no-store`):
  ```json
  {
    "artifact_id": "art_0123456789abcdef",
    "deleted": true,
    "reason": "Retention cleanup after takedown",
    "audit_id": "43",
    "notified_credentials": 2
  }
  ```
- **Owner notification**: following the Hub Admin share-revocation pattern (`notifyShareRevokedByAdmin` in `server/internal/hub/sharing_admin_assistant.go`), the center Hub sends a high-priority (`P0` alert) push and WebSocket/Web Push notification (`kind: "artifact_deleted_by_admin"`, `artifact_id`) exclusively to active credentials belonging to the page's owner (`OwnerSubjectActiveCredentials` on registered hubs; active interactive human device credentials on single-user hubs).

### Atomicity, uniform 404, GC, and audit guarantees

- **Single atomic transaction**: locks pending drafts targeting `{id}` and the `published_artifacts` row, verifies existence, `revision == expected_revision`, and `status == "revoked"`, transitions any pending drafts with `target_artifact_id = {id}` to `withdrawn` (emitting `EventArtifactDraftSettled` to their manager after commit), deletes all `published_artifact_previews` for the artifact and those withdrawn drafts, deletes all rows in `published_artifact_versions` for `{id}`, deletes the `published_artifacts` row, and writes one minimal row to `published_artifact_audit`.
- **No republish or re-target**: after commit, `POST /api/v1/artifacts/{id}/republish`, `POST /api/v1/artifact-drafts` with `target_artifact_id = {id}`, and any previously pending draft targeting `{id}` cannot recreate or republish `{id}`.
- **Uniform 404 (no existence oracle)**: every access path after permanent deletion — public share URLs (`/s/<token>/...`), preview URLs (`/p/<preview_token>/...` for both the artifact and revoked drafts), owner endpoints (`GET /api/v1/artifacts/{id}`, `/link`, `/versions`, `POST /preview-token`, `PATCH`, `DELETE`, `POST /republish`, `POST /restore`, `POST /permanent-delete`, `POST /api/v1/artifact-drafts` targeting `{id}`), and admin endpoints (`POST /api/v1/admin/artifacts/{id}/revoke`, `POST /api/v1/admin/artifacts/{id}/permanent-delete`) — returns the same `404` status, headers, body, and database lookup path as an ID or token that never existed. Both owner (`GET /api/v1/artifacts`) and admin (`GET /api/v1/admin/artifacts`) listings omit deleted artifacts completely.
- **Garbage collection**: deleting the artifact and its version manifests drops all blob references held exclusively by that artifact (and by its withdrawn pending drafts), allowing `SweepArtifactGarbage` to remove unreferenced rows from `published_artifact_blobs` and their files from disk past the grace window while preserving blobs still shared by other sites or active pending drafts.
- **Minimal audit trail**: `published_artifact_audit` stores only `issuer`, `artifact_id`, `action` (`"owner_permanent_delete"` or `"admin_permanent_delete"`), actor (`"owner:<owner_subject>[/<credential_id>]"` or admin session ID hash), `reason` (`""` for owner deletions; mandatory trimmed reason for admin deletions), and `created_at`. No page title, HTML/body content, file names, or URLs are recorded.

### Error codes

Every error response includes `Cache-Control: no-store` and JSON `{"error": "<localized message>", "code": "<code>"}`:

| HTTP status | `code` | Scope | Meaning |
| --- | --- | --- | --- |
| `400` | `invalid_request` | Owner & Admin | Malformed JSON body or missing/`<= 0` `expected_revision` |
| `400` | `reason_required` | Admin | Blank `reason` or `reason` longer than 500 characters |
| `401` | `login_required` | Admin | Missing or expired Hub Admin session |
| `403` | `human_owner_required` | Owner | Non-human, non-interactive, unenrolled, or revoked credential, or member hub |
| `403` | `csrf` | Admin | Missing or invalid CSRF header or cross-origin write |
| `404` | `not_found` | Owner & Admin | Artifact does not exist, belongs to another owner, or was already permanently deleted |
| `409` | `member_hub` | Admin | Request sent to a member hub rather than the center Hub |
| `409` | `revision_conflict` | Owner & Admin | Stale `expected_revision` (including concurrent edits or republishing) |
| `409` | `not_revoked` | Owner & Admin | Artifact is not currently in `revoked` status (take it offline first) |
| `500` / `503` | `unavailable` | Owner & Admin | Store unavailable or internal error |
