# larkx changelog

## 0.15.0 - 2026-12-29

- Persona Messages attachments can quote a message or reply inside its thread: image and file uploads accept `reply_to` with the same checks as text replies and `thread=true` to continue that message's thread. The manifest now declares `attachment_replies`. Uploads without `reply_to` are sent as before.

## 0.14.2 - 2026-12-29

- Offer the signed-in account for ordinary Lark CLI Inbox replies when Feishu confirms the exact conversation. The sender hint explains that the reply posts as a new message. Threads and unverified destinations stay unavailable.

## 0.14.1 - 2026-12-29

- Mark whom each group message in an inbox item's context mentions, right after its sender: the signed-in user, everyone, or other people by name. The marks for the user and for everyone are the ones the hub's tier criteria already read. Before, a topic or opted-in group listed every mention on one neutral line, so a request to somebody else could be sorted as needing you.
- Add the same marks to a group's main chat, where a message that mentions you carried none. Direct chats and a bot chat's main view are unchanged.
- Tell the user from other people by account id, not by display name, so somebody with the same name is not taken for the user.
- Keep a name in these lines, a sender's or a mentioned person's, from breaking the line or posing as a mark: colons and line breaks become spaces, full-width brackets become plain ones, and an `@` that would spell a mark is dropped. The names themselves are unchanged everywhere else.
- Do not mark the user when Feishu flags a message as one that mentions you but its own mentions name everyone and not you. Such a message carries only the mark for everyone.

## 0.14.0 - 2026-12-29

- Add opt-in Owner Perspective guidance (`perspective_enabled`, default `false`) to `larkx` advanced settings so owners can model Decision-before-Style replies across four layers (`Persona`, `Perspective`, `Relationship`, `Style`) with zero behavior change when disabled.
- Add `perspective_mode` (`draft_confirm` default / `direct`), `perspective_profile_file` (bounded safe relative Markdown file loader under the extension data directory with traversal, symlink, permission, and secret-file rejection, capped at 8,000 characters), `perspective_inline_notes` (bounded inline notes up to 4,000 characters), and `perspective_use_memory_hints` (default `true` when enabled, coordinating cleanly with available `enkeep-memory` and `outbound-style` capabilities without cross-extension imports).
- Inject the Owner Perspective advisory block strictly after immutable security, context, and trusted-requester notices on `/agent` turns while preserving guest-DM wire airlock invariants, `guest_dm_review` / confirmation gates, and configured AI disclosure suffixes.
- Add `en`, `zh-Hans`, and `ja` localization entries, `assistant/perspective-guide.md`, and `README.md` documentation for the 4-layer Perspective format, history distillation, blind testing, and draft-edit calibration.

## 0.13.3 - 2026-12-29

- Treat the `"0"` root sentinel as no root when routing live topic-group messages, so topic-group roots still query `is_thread_chat` and keep their topic scope; clean `rootId`, `parentId` and `threadId` sentinels in decoded messages.
- Recognize JSON control frames by `Frame.payloadType` (`"json"`) as well as `payloadEncoding`, skipping them without an ACK or a bad-frame warning.
- Propagate heartbeat failures and `AuthExpired` from the WebSocket heartbeat task, cancel both receive and heartbeat tasks on every exit path, and add a deterministic seeded state-machine model test for the long-connection lifecycle.

## 0.13.2 - 2026-12-28

- Declare `image` and `file` in `local_file_args` so a sandboxed hub relays one approved host file into the extension data directory; the card still shows the original host path. Requires the hub build that supports `local_file_args`.

## 0.13.1 - 2026-12-28

- Decode long-connection WebSocket frames reliably: decompress gzip payloads (including unlabeled gzip magic headers), deflate/zlib payloads, skip JSON control frames without acknowledging them, pass identity/pb frames through, reject unknown encodings, and bound decompressed size against compression bombs.
- Dispatch push commands beyond cmd=6: pull compacted sid packets (cmd=6000) via `PullPacketsBySidsRequest`, hydrate batch-copied messages (cmd=134) via `PullMessagesByIdsRequest` with per-message chat/channel decoding, deduplicate ids, and deliver by position while keeping one bad frame from stopping the connection.
- Replace silent frame drops with rate-limited, metadata-only stderr warnings (stage, exception class, counts; never frame bytes, message text, user/chat ids, or links), and cancel the heartbeat cleanly on stop or session expiry.

## 0.13.0 - 2026-12-26

- Support the exact single-character wildcard `sender_id: "*"` in `agent_trusted_rules` so any non-owner human sender can invoke the full `/agent` assistant with explicit mention + prefix guardrails (e.g. `@owner /agent <task>`).
- Enforce fail-closed validation and runtime guards for wildcard rules: only exact `"*"` is accepted in addition to exact sender IDs (patterns such as `ou_*`, `*123`, `**`, or whitespace remain rejected); `"*"` rules must set `require_mention: true`, cannot enable `allow_mention: true` or `allow_bot: true`, and never match bot/agent/system/official senders or 1:1 bot chats.
- Evaluate exact and wildcard rules by union while giving exact `sender_id` rules precedence over `"*"` when prefixes tie in length; non-matching non-owner DMs continue falling back to `guest_dm_*` unchanged.
- Update `persona-extension.json` (`sender_id` pattern `^(\*|[A-Za-z0-9_.:-]+)$`), `l10n/{zh-Hans,en,ja}.json`, and `README.md`.

## 0.12.0 - 2026-12-26

- Add optional `allow_bot` boolean (default `false`) to `agent_trusted_rules` so an explicitly opted-in rule can authorize a specific bot/agent sender (`sender_type` `"bot"`/`"agent"` or a group member marked as `bot`)—including in a 1:1 bot chat—to trigger the full `/agent` assistant.
- Keep `allow_bot` fail-closed by default: non-opt-in rules continue rejecting bot/agent senders and bot chats, unknown non-`user` sender types and `official`/`system` chats stay blocked, mixed rules for the same `sender_id` match bot senders against `allow_bot: true` rules only, and all anti-loop guards (AI reply suffixes, recalled/deleted/system/old/hook/outgoing messages, chat filters, `scope`, `chat_id`, `prefixes`, `allow_mention`, and `require_mention`) remain strictly enforced.
- Add `en`, `zh-Hans`, and `ja` localization entries for `agent_trusted_rules.allow_bot`.

## 0.11.0 - 2026-12-25

- Set guest triggers, topics and replies per visitor and restrict them by group. Update the hub before adding rules. Both lists start empty.

## 0.10.3 - 2026-12-25

- Retry a visitor request whose first receipt was lost with idempotent success, so the answer target is still registered without starting a second turn.
- Declare the `plain` guest trigger and `topic_root` field in the public channel contract.

## 0.10.2 - 2026-12-25

- Catch up on what came in while disconnected instead of only the newest message of each chat (#41600). The feed sync kept the newest message of every chat before it looked for gaps, and the newest kept position is what tells a gap, so only that one message came in and the ones before it were lost for good, also in chats heard from before. Gaps are now closed first, and a chat whose gap could not be fetched keeps it for the next connection.
- Close the gap of every chat the feed shows behind, up to 100 per connection with direct chats first, instead of the 30 newest unread ones. Muted groups heard from before are included, so a mention there is not missed.

## 0.10.1 - 2026-12-25

- Include the indexed topic lookup and guarded inbox settlement from 0.9.8 in the visitor release.

## 0.10.0 - 2026-12-25

- Add optional plain direct messages, scoped group mentions and silent topic filtering for allowlisted guests. Update the hub before enabling the new triggers.
- Require an explicit prefix or a real mention and a verified same-chat chain for direct-message quotes, even when ordinary direct messages are enabled. Keep replies under the visitor's message and suppress them if the owner has already replied in the same chain.

## 0.9.8 - 2026-12-25

- Optimize `Store.topic_messages` to use the existing `messages_topic (chat, root)` and `messages(id)` indexes instead of scanning every message in a chat via `messages_chat`, eliminating multi-minute `connector.inbox.settle` timeouts and sustained worker-thread CPU/read-syscall storms on large chats with many topics.
- Batch feed/read-state chat upserts (`Store.upsert_feed_chats`) into a single SQLite transaction, deduplicate threads and cache per-chat lookups inside `inbox_settle`, and guard `inbox_settle` against concurrent pile-up across the RPC worker pool when an earlier settle call is still in flight.

## 0.9.7 - 2026-12-25

- Deduplicate trailing standalone reply suffix lines in `channel.send`, push messages, guest DM replies and guest refusal notices so replies that already end with `agent_reply_suffix` (or `guest_dm_reply_suffix` / route `suffix`) are not emitted with a doubled footer.

## 0.9.6 - 2026-12-24

- Add an optional per-command `"reply_in_thread": true|false` field to structured `agent_command_threads` rules. When set, it overrides the global `agent_reply_in_thread` switch for that command's acknowledgement (`ack_text`) and final answer, including the `agent_quoted_reply_target` root choice; when omitted, the global setting applies. The value must be a native JSON boolean (strings, numbers and `null` are rejected at startup). A request already written inside a topic always answers in that same topic regardless of the command value, preserving the existing invariant. Plain `/command` entries and rules without the field are unchanged. Add `en`, `zh-Hans` and `ja` localization for the setting.

## 0.9.5 - 2026-12-24

- Surface the signed-in user's own emoji reactions (`my_reactions=...`) in the leading metadata header of `larkx_messages` and `larkx_context` lines while leaving messages without reactions unchanged and exposing no other participant identities.
- Reuse the local SQLite `reactions` cache and refresh stale or missing entries when signed in under the existing `REACTION_LOOKUP_MOST` cap, freshness intervals, error classification, backoff/cooldown, and log coalescing, degrading gracefully when offline or when upstream lookups fail.
- Update `larkx_messages`/`larkx_context` tool descriptions and `assistant/instructions.md` to document owner reaction display and `larkx_message_emotions` for aggregate counts or older messages.

## 0.9.4 - 2026-12-24

- Add `fail_closed` (default `false`) and an optional one-line `fail_closed_text` to a route's `outbound_hook`. With `fail_closed`, a hook that times out, exits nonzero, writes more than 64 KiB, answers invalid or empty output, fails the trust checks, was loaded from a `routes.json` that could not be reloaded, is no longer private, or changed while sending, or meets an unknown chat kind no longer lets the original reply out: the reply becomes `fail_closed_text` (plain, without the suffix) or is suppressed. An unsendable native post or image takes the same path unless `fallback_to_inner` applies. Without the option nothing changes.
- Let a `command_hook_targets` entry with `"reply": true` list `forward_from` chat ids. Its answer `{"forward": {"message_id": "…"}}` then forwards that known message natively (Feishu's single-message forward) into the command's own chat or topic, once per command. Only messages of the listed chats qualify, never system, recalled or deleted ones, and the destination cannot be chosen.

## 0.9.3 - 2026-12-24

- Reload `routes.json` when it changes, without restarting the extension. Only a private regular file (owned by you or root, no group or world write) is reloaded. A file that fails to load or is no longer private is logged once and the last loaded routes stay; a reply on a route whose `outbound_hook` came from the older file then fails and can be retried, instead of going out as unrendered text. A pending reply whose route was reloaded uses the reloaded hook.
- Add the route option `bypass_chat_filters` (default `false`) so an owner's own command can pass `group_chat_filters` / `dm_chat_filters`. `agent_trusted_rules` triggers never inherit it and always honor the filters.
- Add the group's verified `open_chat_id` (`oc_…`) to the assistant's conversation context when Feishu reports it.

## 0.9.2 - 2026-12-24

- Tell a visitor in their private chat why their conversation was not started when the hub refuses it (`guest_start_refused`): the hub's reason goes under their request once the retries are spent, with the guest DM reply suffix. Other failures are still only logged.

## 0.9.1 - 2026-12-23

- Merge `persona-extensions` `0.7.3`–`0.9.0` increments (reaction lookup error classification/backoff/log coalescing, `agent_trusted_rules`, and `require_mention`) into the monorepo while preserving monorepo `0.7.3` `PERSONA_EXTENSION_SANDBOXED` loopback routing (`#38826`) and `0.7.4` `guest_dm_reply_suffix` (`#39779`), ensuring both reply suffixes block trusted-sender triggers as well.

## 0.9.0 - 2026-12-23

- Add optional `require_mention` boolean (default `false`) to `agent_trusted_rules` so a trusted-sender rule can require both a structured `@me` mention (real Feishu AT element for the signed-in account; `@all` and plain text never count) and an allowed trigger prefix (such as `@owner /agent task`) to invoke the full `/agent` assistant. Plain prefix-only messages without `@me` do not trigger (and skip on-demand `chat_info` lookups for `dm`/`group` rules), while plain `@me` messages without an allowed prefix continue falling back to `guest_dm_*` when enabled.
- Enforce mutual exclusion between `allow_mention: true` and `require_mention: true` during configuration validation and deduplication, keep `require_mention` active regardless of the global `agent_mention` mention-only toggle, and add `zh-Hans`, `en`, and `ja` localization entries.

## 0.8.0 - 2026-12-23

- Add structured `agent_trusted_rules` (Persona ObjectList schema, up to 64 rules, default empty) so trusted non-owner senders can trigger the full `/agent` assistant with:
  - Configurable `scope`: `chat` (exact `chat_id`), `dm` (all 1:1 direct chats), `group` (all group and topic chats), or `all` (both direct and group chats), with fail-closed conversation type verification.
  - Per-rule `prefixes` (optional delimited string; empty defaults to `/agent`; supports one or more prefixes separated by commas, semicolons, spaces, or newlines with strict validation forbidding whitespace, control characters, colons, leading `@`, reserved commands such as `/stop`, `/help`, `/new`, `/main`, `/status`, and AI reply-suffix conflicts).
  - Opt-in `allow_mention` boolean (default `false` so routine `@me` mentions in group or global scopes do not trigger the full assistant; messages combining a structured `@me` with an allowed prefix such as `@me /agent ...` still trigger by prefix).
- Evaluate multiple rules matching the same `(sender_id, chat_id)` by union (longest matching prefix wins, then route match, then most specific scope), strictly filter system, bot, recalled, deleted, old, historical, hook, and reply-suffix messages, and inject an actual-requester notice (sender name, `sender_id`, matched trust scope, original text, and structured mentions) into the assistant's context.
- Preserve existing owner `/agent`, self-mention, `agent_command_threads`, `routes.json`, `command_hooks`, and `guest_dm_*` behavior: matching trusted requests take the full `/agent` path (and never fire owner command hooks), while non-matching DMs (including `@me` when `allow_mention` is `false`) fall back cleanly to `guest_dm_*`.
- Persist triggered trusted request records in `larkx.db` (`trusted_requests`) so `channel.send` authorizes answers to triggered trusted requests (including across restarts) while rejecting untriggered or recalled non-owner messages, and use the signed-in owner account for command acknowledgements.
- Add `en`, `zh-Hans`, and `ja` localization entries for `agent_trusted_rules`.
