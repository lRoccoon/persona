# Assistant conversation sharing

Persona assistant conversations can be published as public, read-only links while reusing
the independent public viewer (`web/public-share`), sharing origin, capability token
format, preview-then-confirm flow, expiry rules, and revocation pipeline defined in
[agent-sharing.md](agent-sharing.md).

Agent-session routes (`/api/v1/sessions/{mid}/{sid}/share-*` and `/api/v1/agent-shares*`)
continue to refuse assistant conversations with `source_unsupported`. Assistant
conversation sharing uses dedicated routes under `/api/v1/assistant-shares`.

## Conversation eligibility

Assistant conversation sharing does not refuse conversations by conversation role or
origin. Main, direction, ordinary, aside, derived (`spawned`), scheduled-task (`task`,
`weekly_review`), inbox, Lark `/agent`, extension, guest/meeting, and background
supervisor conversations all flow through the same catalog, preview, create, edit, and
revoke pipeline.

Two hard gates apply:

1. **Health space (`space == "health"`)**: refused in phase 1 with `409 source_unsupported`
   ("This kind of conversation can't be shared.").
2. **Content filter**: structural filtering determines what is publishable. If nothing
   publishable remains after filtering, catalog and preview return `empty_after_filter`
   with the list and counts of hidden categories, and link creation is refused. Empty
   links are never created.

## Structural filtering and preview parity

The projection engine (`server/internal/assistantshare/projection.go`) reads active
post-clear segments from the Manager conversation ledger and builds a single sanitized
projection used for both preview and publication so the preview is byte-identical to
the published content.

Only two classes of content can be published:

- **Owner-typed text**: captured before context injection into `assistant_share_receipts`
  (`server/internal/assistant/sharedelegation/assistant_receipt.go`) when the owner sends
  a message directly from an authenticated client.
- **Final assistant reply per completed turn**: intermediate work, thinking, and tool
  narration are omitted; there is no `show_tools` toggle for assistant shares (`show_tools`
  is always `false`).

Categories dropped structurally by record type and envelope markers (never by keyword
guessing) are reported in `omissions` and `omission_counts`:

| Omission code | Hidden category |
| --- | --- |
| `context_snapshot` | Injected context snapshots and system context |
| `forwarded_content` | Forwarded originals and `<persona-context>` attachments |
| `relayed_turn` | Relayed turns (external/guest/peer inputs) and the assistant's reply to them |
| `tool_output` | Tool calls, results, thinking, and intermediate narration |
| `unattended_turn` | Unattended turns (supervision wakes, patrols, follow-ups, scheduled runs) in mixed conversations |
| `compaction_summary` | Context compaction summaries |
| `card_or_approval` | Approval, live, plan, review, and question cards |
| `delegation_brief` | Internal delegation brief at the start of a derived conversation |
| `incomplete_or_unclosed` | Truncated long messages (`complete == false`) or unclosed structural tags/card fences |
| `unfinished_turn` | Trailing turns whose assistant reply has not completed |

Standalone scheduled-task conversations (`task`, `weekly_review`) keep the assistant's
completed report turns and set `automated_summary_warning: true` so the preview warns
the owner that an automated summary may contain private workspace facts.

## Ownership and lifecycle

Assistant ownership binds a manager (assistant) to a verified sharing owner subject rather
than requiring per-conversation claims:

- **Single-owner automatic binding**: When the hub's authority has exactly one sharing owner
  subject and only the built-in `assistant` manager is registered (with no existing binding
  and no prior explicit administrator `unbound` audit entry), the hub automatically binds
  `assistant` to that owner on the first assistant-sharing or `web_publish` resolution
  (`EnsureSingleOwnerBuiltinManagerBinding` in `server/internal/db/manager_owner_bindings.go`).
  The binding is serialized under `SHARE` locks on `owner_subjects` and `bus_identities` plus
  an issuer advisory lock, writes an append-only `manager_owner_binding_audit` entry with
  `administrator: "system:auto"`, and is surfaced in Hub Admin as automatic (`auto_bound`).
  Existing bindings are never modified, and if an administrator explicitly unbinds the
  manager (`action: "unbound"`), automatic binding is permanently disabled until an
  administrator binds it again.
- **Multi-owner or multi-manager hubs**: Unchanged; an administrator must bind each manager
  explicitly under **Hub Admin › Sharing › Sharing owners › Assistants**.
- **Related single-owner ergonomics**: Single-owner hubs also automatically enroll
  QR-approved browser credentials to the sole owner and let the sole owner self-claim
  unattributed Agent sessions after sanitized preview confirmation (see
  [agent-sharing.md](agent-sharing.md), "Single-owner QR browser auto-enrollment" and
  "Single-owner self-claim of unattributed sessions").

| Administrative request | Behavior |
| --- | --- |
| `GET /api/v1/admin/managers/{id}/owner` | Returns `{manager_id,owner_subject,binding_revision,bound_by,...}` |
| `PUT /api/v1/admin/managers/{id}/owner` | `{owner_subject,expected_revision,reason}` binds or rebinds the manager and writes `manager_owner_binding_audit` |
| `DELETE /api/v1/admin/managers/{id}/owner` | `{expected_revision,reason}` unbinds the manager and writes `manager_owner_binding_audit` |

Every assistant management request and every public read verifies the live manager-owner
binding on the primary hub (`server/internal/hub/sharing_admin_assistant.go`):

- Unbound managers return `manager_owner_unbound` (pointing to **Hub Admin › Sharing › Sharing owners › Assistants**).
- Enrolled devices belonging to a different owner subject receive uniform `404 not_found`
  with no existence leak.
- Managers without attached computers still receive a manager-scoped sharing routing
  handle (`EnsureManagerShareHandle` in `server/internal/db/assistant_sharing.go`) so
  assistant shares work on zero-machine deployments.

Lifecycle semantics (`server/internal/devices/sharing_assistant.go`):

- **`include_future`**: tracks per-segment ledger frontiers across segment switches,
  machine switches, and engine switches.
- **Pause triggers**: `/clear` pauses with `conversation_cleared`; conversation edits or
  rewinds pause with `source_changed`; archiving pauses with `conversation_archived`.
  Sealed history stays readable until revoked or expired; resuming requires a fresh
  preview.
- **Fail-closed guards**: truncated long messages, lagging ledger coverage, and
  unfinished trailing turns are never published.
- **Deletion**: deleting a conversation atomically revokes its active share links in
  Postgres (`revokeConversationSharesTx`), causing public reads to return uniform 404.

## Management API

Assistant sharing routes use the same enrolled device bearer header, explicit
`X-Persona-Manager`, JSON write checks, and one-time capability semantics as Agent
session sharing:

| Request | Response |
| --- | --- |
| `GET /api/v1/assistant-shares/conversations/{mid}/{sid}/share-catalog?limit=100` | Catalog with `omissions`, `omission_counts`, `automated_summary_warning`, and `reason:"empty_after_filter"` when nothing publishable remains |
| `POST /api/v1/assistant-shares/conversations/{mid}/{sid}/share-preview` | Byte-identical preview with `can_create`, `omissions`, `omission_counts`, `automated_summary_warning` (`show_tools` must be `false`) |
| `GET /api/v1/assistant-shares/conversations/{mid}/{sid}/share-preview/{preview_id}` | Paginated preview |
| `POST /api/v1/assistant-shares` | 201 `{share,public_url}`; refuses empty previews and `show_tools:true` |
| `GET /api/v1/assistant-shares?machine=&session_id=` | Tokenless share metadata for the conversation |
| `GET /api/v1/assistant-shares/{share_id}` | `{share,can_widen,reason}` |
| `GET /api/v1/assistant-shares/{share_id}/messages` | Sealed messages for offline narrowing |
| `PATCH /api/v1/assistant-shares/{share_id}` | Narrowing, expiry, replacement, or `include_future` update (`show_tools:true` refused) |
| `DELETE /api/v1/assistant-shares/{share_id}` | Owner revocation with `{expected_revision}` |

Public reads continue to use `GET /api/public/agent-shares/{token}` on the configured
independent sharing origin (`sharing.public_origin`).

## Audited admin revoke

Hub administrators can revoke any active share link—both assistant conversation shares
and Agent-session shares—via `DELETE /api/v1/admin/shares/{share_id}`:

- Request body: `{manager_id?,expected_revision,reason}` with a mandatory non-empty
  `reason` (1–1000 characters) and CSRF protection.
- The manager atomically revokes the share and writes an append-only row to
  `share_revocation_audit`.
- The primary hub sends a targeted high-priority notification only to active enrolled
  devices of the link's owner subject.
- The overview (`GET /api/v1/admin/owner-subjects/overview`) and revoke response return
  metadata only (`share_id`, `target_kind`, `revision`, `status`, `audit_id`,
  `notified_credentials`). Administrators never see shared conversation bodies or link
  secrets and cannot create, preview, or extend shares.

## Client surfaces

- **Web chat** (`web/src/views/chat/ChatView.tsx`, `web/src/sharing/SharingDialog.tsx`):
  every assistant conversation exposes **Share…** in its header menu (`⋯`, or the main
  chat title menu), routes to `/api/v1/assistant-shares`, hides the work-details toggle,
  shows hidden-category breakdowns and automated-summary warnings, and blocks empty links.
- **Hub Admin** (`web/src/admin/pages/Sharing.tsx`): adds the **Assistants** binding card
  (bind, change owner, unbind), displays both assistant and Agent share metadata, and
  provides **Revoke…** with a required reason dialog.
