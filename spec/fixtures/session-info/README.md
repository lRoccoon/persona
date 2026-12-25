# session-info

Shared protocol cases for `GET /api/v1/sessions/{machine_id}/{session_id}/info` server resolution, detail decoding, and HTTP error classification when an exact session lookup misses the active list.

All identifiers and paths are synthetic (`box-1`, `abcd1234`, `/work`).

## Contract

1. **Identity before tombstone and read-only detail (`detail` & `server`)**:
   - A conflicting `machine_id` (present, non-empty, and `!= requested`) or `session_id` (present and `!= requested`) is rejected **before** inspecting deletion markers, archive overlays, or unlisted history fields: the hub returns HTTP 502 (`invalid_session_info`) and never treats another session's `deleted: true` / `status: "deleted"` as deleting the requested session; Web rejects mismatched payloads as non-detail without clearing local outboxes.
   - An archived Agent snapshot (`archived: true`, `assistant` false/absent, not deleted) requires matching `session_id` and matching or absent/empty `machine_id` (filling the requested `machine_id` when omitted by legacy hubs). Archived payloads with `assistant: true` or a conflicting `machine_id` are rejected.
   - An unlisted non-archived history reply (`archived: false`, `status: "offline"`) requires `sessions_lookup` (`lookup: true`), exact `machine_id` and `session_id`, explicit `capabilities.read === true` and `capabilities.send === false`, and no conflicting write or terminal capabilities (`terminal`, `interrupt`, `approve`, `attach`, `modes`, `model`, `close`, `rename`, `queue_edit`, `queue_send_now`, `rewind`, `rewind_code`, `edit_in_place`, `answer_questions`, `permission_modes`, `takeover`, `claude_takeover`).
   - Accepted unlisted history replies are normalized to strict read-only capabilities and marked `unlisted: true` so list-member actions (archive, close, delete) and Assistant mode/model selectors stay disabled while listed rows keep their normal controls.
   - Permanent deletion markers (`deleted: true` or `status: "deleted"`) with non-conflicting identity never return a session row and never allow short-prefix archive matching (the hub returns HTTP 410 `conversation_deleted`; Web rejects HTTP 200 tombstones as non-detail and marks permanently deleted only on non-conflicting readable JSON HTTP 404/410 `conversation_deleted`).

2. **Error classification and short-prefix archive gating (`errors`)**:
   - `not_found`: HTTP 404 with a readable JSON object whose `"code"` key is absent or strictly `"not_found"`, `reason` is not `"no_transcript"`, and `confirmed_missing` is not `false`. Only this outcome confirms an exact miss and allows short-prefix archive lookup.
   - `non_detail`: HTTP 405/501 (older hub without `/info`), HTTP 404 with `code: "session_hidden"` (recoverable Agent list hiding), or HTTP 404 with `reason: "no_transcript"` or `confirmed_missing: false`. Forbids short-prefix archive matching, never marks a conversation permanently deleted, preserves local outbox entries, and allows recovery on newer activity.
   - `deleted`: HTTP 404 or 410 with a readable JSON body and `code: "conversation_deleted"` (even when `error` is omitted). Preserves the `conversation_deleted` code and forbids short-prefix archive matching.
   - `error`: HTTP 404 with explicit empty/null/non-string `code` (`{"code":""}`, `{"code":null}`), empty body, unreadable or non-JSON/corrupted body, non-404/410 responses (even if the body carries `code: "conversation_deleted"`), HTTP 403, or HTTP 5xx (including 502 `invalid_session_info`). Forbids short-prefix archive matching, never marks a conversation permanently deleted, and preserves the original error.

## Who reads it

| Consumer | File |
| --- | --- |
| Web (TypeScript) | `web/src/lib/runtime-session.test.ts` |
| Server (Go) | `server/internal/hub/sessioncache/archive_rapid_test.go` |
