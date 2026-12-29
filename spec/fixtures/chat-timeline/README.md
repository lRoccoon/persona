# Chat timeline causal ordering contract fixtures (U7)

Shared cross-client fixtures pinning the U7 chat timeline causal ordering and convergence contract
(`docs/review/ux-invariants.md`, `docs/operations/dual-track-verification.md`) for the hub, the Web,
Apple, Android and HarmonyOS clients. They are machine-verifiable data only: this change adds no
production Server or client code (Wave 5 PR 2 adds the Server side and Wave 5 PR 3-6 adopt the
contract on the four clients).

## Files

| File | Purpose |
| --- | --- |
| `schema.json` | JSON Schema (draft 2020-12 subset used by `scripts/test/test_extension_schema.py`) for `cases.json`. |
| `cases.json` | `{"version": 1, "cases": [...]}` with the 13 original required scenarios plus 7 branch-rewind defer/reconcile/truncation scenarios (20 total). |
| `time_placement.json` | `{"version": 1, "cases": [...]}`: loaded windows with cards placed by time, for the exchanges that no user message opened ("Time placement" below). |
| `replay_manifest.json` | `{"version": 1, "lanes": {...}, "server_formal_trace": {...}}`: per-client replay status for the four client lanes plus the server formal trace emitter. Covered lanes cite an existing test path whose text references `chat-timeline/cases.json` and replays all 20 cases; pending lanes cite a reason and a tracking reference. `server_formal_trace` names the existing server trace test (whose text references `ChatTimelineU7.tla`) and the existing model; it is not a replay of the 20 client cases. Coverage only goes up against the base commit. |
| `scripts/test/test_chat_timeline_fixtures.py` | Pure Python standard-library validator: schema check plus a reference replay of every event sequence and every expected field, including deferred-buffer promotion, scope-change reconciliation, fail-closed truncated retraction, non-resurrection, the bounded anchor window, the replay-manifest ratchet and tamper probes. |

## Case shape

- `name`: stable snake_case scenario id; all 13 original names plus the 7 branch-rewind names below are required.
- `anchor_window_limit` (optional positive integer): upper bound used for the stored branch-rewind anchor window and
  its companion anchor collections in this case. Production clients use the explicit constant `512`; minimized cases may
  declare a smaller bound to exercise eviction deterministically.
- `description`: what contract rule the case pins.
- `hub`: `{"causal_fields": bool, "clock_skew": "none" | "hub_behind_node" | "node_behind_hub"}`.
  `causal_fields: false` models an older hub that sends no causal fields; the client falls back to
  wall-clock ordering without fabricating anchors (U7-BACKWARD-COMPAT). This safe legacy-hub
  fallback is verified here; the L1 TLA+ `CausalAware = FALSE` mode is a deliberately buggy
  ablation (it triggers `NoUnanchoredCardFlash`), not the legacy-hub path.
- `initial`: the starting client state. All lists are ordered and deterministic:
  `transcript` (visible `Item`s), `feed` (received `FeedCard`s), `held`, `resolved`, `settled`,
  `clear_floor` (inclusive minimum kept effective causal sequence, `0` when none; see
  "Wire `clear_floor_seq` mapping" below), `optimistic` (local `OptimisticBubble`s),
  the optional `out_of_band` list of `{surface, id}` entries for Dock, Tray, Decision and fixed Plan
  surfaces and the optional `before_clear` boolean (default `false`, true while a pre-clear history view is active).
- `events`: ordered operations applied to the reference model. An event may carry a `checkpoint`
  name; `expected.held_after_<checkpoint>` is the sorted list of held feed card ids right after that
  event.
- `expected`:
  - `final_order`: the rendered inline entry ids after the last event, in causal order.
  - `forbidden_before`: non-empty pairs `[first, second]`; both ids must be in `final_order` and
    `first` must NOT appear before `second`. Every pair is checked, so none can be vacuous.
  - `held_after_<checkpoint>`: one key per event checkpoint (at least one per case); a held card is an active
    received card or a card in the deferred buffer that is neither resolved nor settled.
  - `window_after_<checkpoint>` (optional): sorted stored branch-rewind anchor window ids right after that
    checkpoint, or `[]` when no rewind context exists.
  - `deferred_after_<checkpoint>` (optional): sorted deferred-buffer card ids right after that checkpoint.

### Entry records

- `Item`: `{"id", "role": "user" | "assistant", "turn", "causal_seq"?, "turn_id"?, "at_ns", "at_ms"}`.
  `turn` is the 1-based conversation turn. `causal_seq` is optional (older hubs omit it or send null).
  `turn_id` is an optional transcript turn identity used by branch-rewind turn retirement.
- `FeedCard`: `{"id", "kind": "card", "causal_seq"?, "after_item_id"?, "turn_id"?, "at_ns", "at_ms"}`.
  `after_item_id` is the explicit causal anchor item. An unanchored or legacy card omits it or sends null.
  `turn_id` is an optional hub turn identity used by branch-rewind turn retirement.
- `OptimisticBubble`: `{"id", "echo_of", "turn", "causal_seq"?, "at_ns", "at_ms"}`. The local bubble id
  (`opt:u2`) is distinct from the authoritative echo id (`u2`) and is removed 1:1 on the echo.

### Effective causal sequence

One ordering key is used everywhere (U7-PRECISION); `clear_floor` clips by it as described here, while
`branch_rewind` follows the transcript-coordinate rules in the next section:

- An `Item` or `OptimisticBubble` uses its positive integer `causal_seq` when present, otherwise its
  `turn`.
- A resolved `FeedCard` uses its visible anchor item's effective causal sequence; if the anchor is not
  visible, its own positive integer `causal_seq`, otherwise `0`.
- A settled fallback `FeedCard` uses the highest effective causal sequence among visible user items
  (`0` when none).
- Any other received `FeedCard` uses its visible anchor item's effective causal sequence; otherwise its
  own positive integer `causal_seq`, otherwise `0`.

An anchored card therefore inherits its anchor's effective causal sequence, never the anchor's raw
`turn` when `causal_seq` differs. `clear_floor` keeps entries with effective causal sequence
`>= clear_floor`.

### Coordinate spaces and branch rewind

Hub feed `causal_seq` is an independent feed counter. Node transcript `seq`/`turn` (and branch rewind
`to_turn`) is a separate transcript coordinate space. Branch rewind MUST NOT compare a card's own feed
`causal_seq` against transcript `to_turn`: only transcript item effective causal sequences, anchor item
sequences and explicit retraction identities decide a card's verdict. A card anchored to an older-history
item therefore stays deferrable even when its independent feed `causal_seq` is far above `to_turn`, and a
card anchored to a retracted item retires even when its feed `causal_seq` is low.

Every card in `received` (and `hub_log` when deciding log pruning and stale delivery) receives a
three-state `branch_rewind` verdict:

- `keep`: the card id is a replacement of the same atomic rewrite; it has no explicit `after_item_id`; its
  anchor item is visible in the post-rewrite window (`visible_item_ids`); or the anchor was a pre-rewrite
  anchor whose transcript effective causal sequence is `<= to_turn` (`anchor_causal_seqs`). `keep` cards stay
  active (or stay in the hub log until delivered).
- `retire`: the card's explicit `after_item_id` is a removed item; its `turn_id` names a removed turn or
  removed item; its card id is already in the retired id set; or its anchor was a pre-rewrite anchor whose
  transcript effective causal sequence is `> to_turn`. Retired cards leave active state, resolved/settled state
  and the hub/inbox logs, and are recorded in the bounded retired id set so stale pages cannot resurrect them.
- `defer`: the card has an explicit anchor that is neither retracted nor currently in the visible anchor
  window (for example older history that is not loaded yet, or a forward anchor that arrives before its
  transcript item). It moves out of the active feed into the per-conversation deferred buffer, stays invisible
  and unresolved, and is reported as held in checkpoints.

A replacement card resets any prior `resolved`/`settled` state for its id first; it is installed into
received state (or dropped from received below the clear floor), added to the hub log, and resolves
atomically iff `hub.causal_fields` is true and its anchor is visible. Existing deferred cards are
reclassified by the same verdict when a new rewind applies, and replacement card ids are removed from the
retired id set.

### Deferred promotion, scope reconciliation, non-resurrection and the bounded anchor window

When the loaded transcript changes while a rewind context exists and `before_clear` is false
(`deliver_ws_item`, `catch_up_items`, `echo_user_item`, `prepend_transcript_page`, `trim_transcript_prefix`,
`leave_before_clear` or a `scope_switch`), clients extend the stored rewind context with the current loaded
transcript snapshot: the snapshot is ordered oldest-to-newest by the U7 ordering key, `visible_item_ids`,
`anchor_causal_seqs` (updating only existing anchor ids when their transcript sequence changed),
`visible_transcript_min_seq` (only moves lower) and `earlier_history_pending` are updated, then the deferred
buffer is reclassified. `keep` promotes the card into received state and resolves it atomically when
`hub.causal_fields` is true and its anchor item is visible in the transcript; `retire` moves it to the retired
id set; `defer` keeps it in the bounded deferred buffer. While `before_clear` is true the transcript snapshot
may change but extend/promotion is skipped; leaving the before-clear view reconciles against that snapshot.
Mount, remount, conversation switch and non-rewind leading-slice trims run the same reconciliation against
the already-loaded snapshot instead of waiting for another transcript mutation.

Retracted cards never resurrect: pagination, stale feed pages, catch-up and duplicate frames are classified
against the active context and a retired id is dropped instead of re-entering received or deferred state.

Every branch-rewind anchor collection is bounded by an explicit constant (`512` in production, or the case's
`anchor_window_limit`): `visible_item_ids`, `anchor_causal_seqs`, removed item ids, removed turn ids,
retired card ids and surviving-turn proof ids. Every stored anchor and retraction set stays at most that
many entries. Extending with a snapshot keeps live window ids first (all of them when the unique live window
fits the budget; otherwise deferred-anchor live ids first and then the newest live ids until the budget),
preserves surviving non-live historical ids in oldest-to-newest order and evicts the oldest non-live
historical ids once over budget, then drops the oldest remaining entries until the budget holds. Surviving
historical ids come before live ids in the stored window. When membership does not change, the stored window
is reused without copying, so unchanged streaming ticks and re-renders keep reference identity and per-effect
work stays proportional to the current live window plus the bounded cache. `anchor_causal_seqs` only updates
existing anchor ids (never adds newly loaded ids) so a forward transcript item can never mis-retire a
post-rewrite anchored card, and every companion collection caps to the same constant.

Classify all in-memory cards with the complete, untruncated incoming retraction evidence before bounding the
retained collections; then cap each set and record explicit truncation flags (`removedItemIdsTruncated`,
`removedTurnIdsTruncated`, `retiredCardIdsTruncated`) plus compact surviving-turn/item proof metadata. A new branch
rewind never carries the previous rewrite's surviving-turn proof forward: it rebuilds `survivingTurnIds` strictly from
the post-rewrite transcript snapshot and drops every id present in the complete merged `removedItemIds`/`removedTurnIds`
evidence before bounding. Non-destructive older-page reconciliation unions newly observed surviving turn identities from
the loaded transcript into `survivingTurnIds` while still excluding every removed id and keeping the set bounded. When
evidence is truncated, a turn-only card that is not a `postRewriteReplacement` and is not proven
alive by an authoritative surviving turn or item must never default to `keep`: with
`earlier_history_pending === false` it fails closed to `retire`; with `earlier_history_pending === true` it
fails closed to `defer` (hidden from active state, no proof while pending, and retired once pending becomes
false without proof). A card that names neither an item nor a turn stays `keep`: the client has no evidence about it
either way. A genuinely surviving older turn-only card converges to `keep` when the older
transcript page that proves its turn identity loads. Truncation never resurrects an evicted retracted card
on a stale replay, including chained rewinds: a turn proven surviving by rewrite 1 and retracted by chained
rewrite 2 is excluded from the rebuilt proof even after accumulated removals evict it from the bounded
removed-item/removed-turn sets.

### Events

| Event | Meaning |
| --- | --- |
| `hub_emits_feed {card}` | The hub emits a feed card (queued for WebSocket delivery; missed while disconnected). |
| `node_emits_user_item {item}` / `node_emits_assistant_item {item}` | The node emits a transcript item. |
| `deliver_ws_feed {id}` / `deliver_ws_item {id}` | WebSocket delivery of one feed card or item; out-of-order and duplicate frames are allowed and deduplicated by id. A card is classified with the active rewind verdict (retired dropped, unknown anchor deferred, keep active); an item reconciles an active rewind context and deferred buffer unless `before_clear` is true. |
| `disconnect` / `reconnect` | The connection drops or returns. |
| `catch_up_feed {ids}` / `catch_up_items {ids}` | Non-resume catch-up resends all entries known to the hub or node (`ids` must equal the emitted log); already-visible ids are deduplicated. After a `branch_rewind` the logs are the authoritative post-rewind history, so retracted entries are not resent and replacement entries are; delivered cards use the rewind verdict and delivered items reconcile an active rewind context unless `before_clear` is true. |
| `prepend_transcript_page {items, earlier_history_pending?}` / `prepend_feed_page {cards}` | Older history page arrives (for example to make an `after_item_id` anchor visible). Transcript pages reconcile an active rewind context unless `before_clear` is true; feed pages classify each card with the rewind verdict. |
| `deliver_optimistic_bubble {bubble}` | The local optimistic bubble renders immediately. |
| `user_send_accepted {id}` | The hub accepted the optimistic send. |
| `echo_user_item {item}` | The authoritative echo arrives; it replaces the optimistic bubble with the same `echo_of` id 1:1 and leaves one inline item. |
| `resolve_anchor {id}` | Resolves an explicit `after_item_id` anchor. It is valid only when the card is received and the anchor item is visible in the transcript; otherwise the card stays held (U7-ANCHOR-RESOLUTION). |
| `settle_fallback {id}` | Deterministic settled fallback for a held card (U7-SETTLED-LIVENESS); it places the card after all known user items and never before one. |
| `clear_floor {seq}` | Advances the inclusive clear floor (`seq` is the minimum kept effective causal sequence, `minimum: 1` with no upper cap); every transcript item, optimistic bubble and feed card with effective causal sequence below `seq` is dropped (U7-CONVERGENCE), accepted state is pruned for any dropped optimistic bubble, and the superseded rewind context and deferred buffer are cleared. Received cards use their effective causal sequence: a resolved anchored card inherits its visible anchor's effective causal sequence, a settled fallback card uses the highest visible user effective causal sequence, and any other card uses its visible anchor's effective causal sequence, else its own `causal_seq`, else `0`; an unsettled card is dropped when that effective causal sequence is below the floor, matching the L1 model. |
| `branch_rewind {to_turn, replacement, earlier_history_pending?}` | Authoritative atomic rewrite with `to_turn` compared only with transcript item effective causal sequences (never a card's own feed `causal_seq`): retracts transcript items, optimistic bubbles and node-log items whose transcript effective causal sequence is above `to_turn`, prunes accepted state for any removed optimistic bubble, builds the bounded rewind anchor window from the post-rewrite snapshot, classifies cards with the three-state `keep`/`defer`/`retire` verdict (removed anchors retire, unknown anchors defer, kept anchors stay), prunes retired entries from the hub/inbox/missed logs, and installs replacement items/cards into the transcript/received state and the node/hub logs in the same step. Replacement items/cards are always recorded in the logs; a replacement item below `clear_floor` stays out of the transcript. For every replacement card id, any prior `resolved`/`settled` state is discarded first; a replacement card below `clear_floor` is also removed from received state, otherwise it is received and resolves atomically iff `hub.causal_fields` is true and its anchor is visible. It is the only rewrite that clears the monotonic placement epoch. |
| `enter_before_clear` | Switches the client into the pre-clear history view (`before_clear = true`) without extending the rewind window or promoting deferred cards. |
| `leave_before_clear {earlier_history_pending?}` | Leaves the pre-clear history view (`before_clear = false`) and reconciles deferred cards against the already-loaded transcript snapshot. |
| `scope_switch {reason, items?, before_clear?, earlier_history_pending?}` | Models a mount, remount, conversation switch or leaving before-clear view: optionally replaces the loaded transcript snapshot, updates `before_clear` (leave_before_clear always sets it false), and reconciles the rewind context and deferred buffer against the snapshot when `before_clear` is false. |
| `trim_transcript_prefix {remove_ids, add_items?, earlier_history_pending?}` | Models a non-rewind leading-slice / prefix trim of the loaded transcript window (optionally adding new tail items) and reconciles the rewind window and deferred buffer against the trimmed snapshot unless `before_clear` is true. |
| `render_timeline` | Recomputes the rendered order; no state change (kept for explicit checkpoints). |

## Ordering key (U7-PRECISION)

One ordering key is used per sort and clip:

1. With `hub.causal_fields: true` and a causal key, order by
   `(causal_seq, role_rank, time_bucket, time_value_ns, id)`:
   - `causal_seq`: each entry's effective causal sequence as defined above: an item or
     optimistic bubble uses its positive integer `causal_seq` when present, else `turn`; a
     resolved card uses its visible anchor item's effective causal sequence; a settled fallback
     card uses the highest visible user effective causal sequence (`0` when none); any other
     card uses its visible anchor item's effective causal sequence, else its own `causal_seq`,
     else `0`.
   - `role_rank`: user `0`, assistant `1`, feed card `2`. This keeps a user item before its turn's
     card and the card before the next user item: `pos(u_T) < pos(c) < pos(u_{T+1})`.
   - `time_bucket`: `0` when `at_ns > 0` or `at_ms > 0`, else `1` (`Unknown`: missing, null, `<= 0`
     or invalid, never Epoch `0`).
   - `time_value_ns`: `at_ns` when `at_ns > 0`, else `at_ms * 1_000_000` when `at_ms > 0`, else `0`
     (with `time_bucket = 1` it sorts after every known time). Nanoseconds are never banded ahead of
     millisecond-only values; both use the same nanosecond scale.
   - `id`: stable lexicographic tie-break.
2. With `hub.causal_fields: false` (legacy hub), or an entry with no causal key, order by
   `(time_bucket, time_value_ns, id)` only. No anchor is fabricated.

Feed cards with a causal anchor stay held until `resolve_anchor` makes the anchor visible; cards with
no causal anchor stay held until `settle_fallback` (or until a legacy hub's wall-clock fallback
renders them directly). A held card is never rendered inline.

## Wire `clear_floor_seq` mapping

`docs/protocol/protocol.md` (`### Direction conversation clearing`) defines the wire
`clear_floor_seq` as an **exclusive** lower bound for default item reads: retained items satisfy
`seq > clear_floor_seq` (paging above the boundary requests `before_seq=<clear_floor_seq + 1>`).
This fixture contract's `clear_floor` is the **inclusive** minimum kept effective causal sequence:
retained entries satisfy `effective_causal_seq >= clear_floor`. The exact mapping is therefore:

- active clear floor with wire `clear_floor_seq = N`: `clear_floor = N + 1`;
- no active clear floor: `clear_floor = 0`.

The schema keeps `minimum: 0` on `initial.clear_floor`, `minimum: 1` on the `clear_floor` event
`seq`, and no artificial upper cap on either (matching `causal_seq`, which has `minimum: 1` and no
upper cap). `branch_rewind.to_turn` likewise has `minimum: 0` and no artificial upper cap, since it
is an inclusive effective-causal-sequence boundary.

## The 13 original scenarios

| Scenario | Contract clause | Expected outcome |
| --- | --- | --- |
| `feed_before_delayed_user_echo` | U7-CAUSAL-PRECEDENCE, U7-UNANCHORED-HOLD | Card held until the delayed user echo and anchor resolution; final `u1, f1`. |
| `hub_behind_node_clock_skew` | U7-CAUSAL-PRECEDENCE | Node clock ahead of hub; causal order `u1, f1` beats wall-clock `f1, u1`. |
| `node_behind_hub_clock_skew` | U7-CAUSAL-PRECEDENCE | Node clock behind hub; causal order `u1, f1, u2` beats wall-clock `u1, u2, f1`. |
| `ws_out_of_order_and_duplicate` | U7-CONVERGENCE | Out-of-order and duplicate frames deduplicate and converge to `u1, f1, u2`. |
| `reconnect_non_resume_catchup` | U7-CONVERGENCE | Non-resume catch-up resends all entries; held card resolves; converges to `u1, f1, u2`. |
| `optimistic_send_then_echo` | U4/U7 convergence | Optimistic bubble replaced 1:1 by the echo; final `u1, u2`. |
| `untimed_user_and_feed_item_no_epoch` | U7-PRECISION | Invalid `0`/null timestamps are Unknown, never Epoch; causal order `u1, f1, f2`. |
| `history_prepend_with_after_item_id` | U7-ANCHOR-RESOLUTION, U7-UNANCHORED-HOLD | Anchor out of window stays held; prepending the page resolves it; final `u1, a1, f1, u2`. |
| `clear_floor_drops_older_cards` | U7-CONVERGENCE | Clear floor 2 drops turn-1 items and card; final `u2, f2`. |
| `branch_rewind_atomic_replacement` | U7-MONOTONIC-STABILITY | Atomic replacement removes `u2, f2` and installs `u2b, f2b`; final `u1, f1, u2b, f2b`. |
| `settled_error_fallback_liveness` | U7-SETTLED-LIVENESS | Missing-anchor and unanchored cards settle after the known user item; final `u1, f1, f2`. |
| `same_ms_tiebreak_id_and_ns_precision` | U7-PRECISION | Same causal sequence: the A/B/C triple (`fa` at `1_000_000` ns, `fb` at ms 2000, `fc` at `2_000_000_100` ns) orders `A < B < C` (raw would give `B < A < C`, banded `A < C < B`), equal nanoseconds tie by id, and `f3` ms-only falls back to `2_000_000_000` ns; final `u1, fa, f3, fb, f1, f2, fc, f4`. |
| `legacy_hub_no_causal_fields_and_dock_separation` | U7-BACKWARD-COMPAT, U7-OUT-OF-BAND-SEPARATION | Legacy wall-clock fallback orders the A/B/C triple `fa, u1, f1, fb, fc, f2`; Dock/Tray/Decision/Plan entries add no inline position (`dock-only-1`/`tray-only-1` never enter `final_order`); `f1` is absent before `deliver_ws_feed("f1")` and appears exactly once after; duplicate delivery keeps one position per id. |

## Additional branch-rewind reconciliation scenarios

| Scenario | Contract clause | Expected outcome |
| --- | --- | --- |
| `branch_rewind_unknown_anchor_older_card_promotes` | U7-CONVERGENCE, U7-PRECISION | Post-rewind card `c1` (independent feed `causal_seq` 44 above `to_turn` 4) anchored to unloaded older-history `u1` enters `defer`; loading the older page promotes and resolves it between `u1` and `u4`; final `u1, c1, u4`. |
| `branch_rewind_retracted_tail_card_stays_hidden` | U7-CONVERGENCE | Retracted tail card `c-tail` (low feed `causal_seq` 1) stays retired across older transcript pagination and a stale feed page replay; final `u1, a1, c-kept`. |
| `branch_rewind_scope_change_reconciles_loaded_snapshot` | U7-CONVERGENCE | Remount reconciles `c1` and conversation switch reconciles `c6` against already-loaded cached transcript snapshots without another transcript mutation; final `u1, c1, u4, u6, c6`. |
| `branch_rewind_leave_before_clear_reconciles_deferred` | U7-CONVERGENCE | Loading the older page while `before_clear` is true keeps `c1` deferred and the window unchanged; leaving before-clear reconciles the snapshot and promotes `c1`; final `u1, c1, u4`. |
| `branch_rewind_leading_slice_trim_bounded_anchor_window` | U7-CONVERGENCE, R4 | With `anchor_window_limit` 2, leading-slice trim swaps `u3` for `u5`, evicts oldest non-live `u3`, promotes `c5`; loading `u1` protects `u1` and newest `u5`, keeps `c1` deferred then promotes it, and every window stays bounded; final `u1, c1, u4, u5, c5`. |
| `branch_rewind_truncated_retraction_turns_fail_closed` | U7-CONVERGENCE | With `anchor_window_limit` 2, a branch rewind removes three turn identities (`u3`, `u4`, `u5`) so the bounded removed-turn/removed-item/retired-card sets overflow and record truncation. All three retired turn-only cards leave active state immediately. While earlier history is pending, an unknown turn-only card and a stale replay of the evicted `c-removed-0` fail closed to `defer` while the genuinely surviving `c-alive` also waits; loading the older page proving `turn-alive` survives promotes `c-alive`, and unknown/stale cards retire once history is no longer pending and stay retired on a later stale replay; final `u0, u1, u2, c-alive`. |
| `branch_rewind_chained_stale_surviving_proof_fails_closed` | U7-CONVERGENCE | With `anchor_window_limit` 3, rewrite 1 retracts only `u-tail` and leaves turn `turn-t` surviving; chained rewrite 2 retracts `turn-t` plus three queued node-log items so accumulated removals overflow and evict `turn-t` from both bounded removed sets. `survivingTurnIds` is rebuilt fresh from the post-rewrite snapshot only (never carrying `turn-t` forward). The delayed pre-rewrite turn-only card `c-stale-turn` for `turn-t` defers while history is pending, retires once complete, and stays retired on a stale feed page replay; `c-unknown` also defers then retires. The genuinely surviving post-rewrite-2 `c-survivor` keeps immediately and `c-older` promotes when the older page proves `turn-older-alive` through reconciliation; final `u-old, u-s, c-older, c-survivor`. |

## Time placement

`cases.json` settles an unanchored card after the newest user item, which its transcripts always have. A real
conversation can go on for hours without one: background wakes, supervision rounds, work after a recap, a model switch,
a server background fold, or a compaction. `time_placement.json` pins what the clients draw there across 26 loaded
windows. Each case is one loaded window:

- `has_more`: an earlier page can still load. `error`: the latest turn failed.
- `items`: the loaded transcript in order. Optional fields model real transcript records: `wake: true` (a turn opened
  without a user message, or a wake arriving inside an unanswered turn), `text`, `compact` (with `trigger` such as
  `manual` or `auto`), `model_switch`, `model_refusal`, `turn_duration`, `fold` (`scope: "background"`), `tool_use_id`,
  `image`, `task`, and `drawn: false` for items that not every client renders as a row of its own, or not at the same place in
  their exchange (replays drop `drawn: false` ids before comparing with `expected_order`).
- `cards`: feed cards with their own time, anchored only where `after_item_id` is set.
- `expected_order`: the visible inline ids after the window settles. A card that waits for an earlier page is missing
  from it.

An exchange opens at a user message, at any `wake: true` item (including one before the answer of an unanswered turn),
at a server background fold, at the first work after a boundary, and at the first item of a complete transcript
(`docs/protocol/protocol.md`, "Exchanges"). A `recap`, a `model_switch`, a server background fold, and a standalone
compaction (trigger `manual` or `idle`, an idle compaction note, or the `/compact` command notice) end the exchange
above them. An automatic compaction inside ongoing work shown in the window does not split the exchange, while a
compaction with no shown work above it stands alone and ends before the work below it. An error notice or a refusal is
work, also when it is all there is of its exchange. A late record is neither work nor a boundary: a call's result or
picture (`tool_use_id`), unless it is a wake, and a `turn_duration`.

An unanchored card goes to the end of the last exchange open at its time, or above all of them. An anchored card goes
to the end of its anchor's exchange, whatever its time. With `has_more`, a card older than the first loaded item waits
unless its anchor is loaded (even after a failed turn), and a partial window's first row bounds nothing unless it is
itself an exchange opener. Cards without causal fields keep the same places. Web, Apple and HarmonyOS replay the file.
Android merges cards with its own code, which bounds them by user messages only, and does not replay it yet.

## Replay manifest

`replay_manifest.json` records which client lanes replay all 20 shared cases through their production
path and, separately, the server's formal trace emitter. `lanes` has one entry for each of the four
client lanes `web`, `apple`, `android` and `harmony`:

- `covered`: carries `test`, a repository-relative path that must exist, and the test's source text must
  reference `chat-timeline/cases.json`; the lane's test replays every required case with no skips.
- `pending`: carries `reason` and `tracking`; the lane has no production replay yet and is tracked as a
  gap.

`server_formal_trace` carries `test` and `model`: `test` is the existing repository-relative path
`server/internal/assistant/feedwindow/formal_trace_test.go`, whose source text must reference
`ChatTimelineU7.tla`, and `model` is the existing repository-relative path
`spec/formal/ux/chat-timeline/ChatTimelineU7.tla`. The server test emits a trace of the formal model; it
does not read `cases.json` and is not a replay of the 20 shared client cases.

The validator requires the exact top-level keys, every client lane to be present, covered test paths to
exist and reference `chat-timeline/cases.json`, both `server_formal_trace` paths to exist as
repository-relative files with the test referencing `ChatTimelineU7.tla`, and pending entries to name a
reason and tracking reference. Coverage is a one-way ratchet: against the base commit (`CI_BASE_SHA`,
else the merge base with `origin/main`), a client lane that was `covered` cannot become `pending`.

## Verification

```sh
python3 -B scripts/test/test_chat_timeline_fixtures.py -v
```

The validator checks `cases.json` against `schema.json`, requires all 13 original scenario names and the
7 additional branch-rewind scenarios (20 total, each once), and replays every event sequence through the
reference model, checking every held checkpoint, every optional `window_after_*` window checkpoint,
every optional `deferred_after_*` deferred-buffer checkpoint,
`final_order`, `forbidden_before`, causal precedence by effective causal sequence, unique inline ids,
disjoint resolved/settled card states, accepted optimistic send pruning alongside clipped optimistic
bubbles, clear floor clipping by effective causal sequence (including a resolved card whose own
`causal_seq` exceeds the floor while its anchor is clipped), branch rewind log pruning and replacement
state reset, three-state keep/defer/retire classification without cross-coordinate comparison, deferred
buffer promotion and atomic resolution, scope/before-clear reconciliation, fail-closed bounded
retraction truncation (overflow eviction, stale replay rejection, chained-rewrite proof invalidation and surviving
older-page convergence),
non-resurrection across pagination and stale pages, bounded anchor-window and retraction set size, settled fallback placement, monotonic
placement, the skew cases against wall-clock ordering, the untimed Unknown rule and the legacy
out-of-band separation. Synthetic regression cases additionally cover anchors whose `causal_seq`
differs from `turn`, both clear-floor clipping directions, clipped-anchor before card fallback
ordering, accepted optimistic send pruning on clear floor and branch rewind, branch rewind followed by
non-resume catch-up, and reused replacement card ids for settled, resolved and below-clear-floor states.
`TimePlacementFixtureTests` replays `time_placement.json` through a separate small model of the rules above.
Both this validator and the Web contract replay (`web/src/lib/chat-timeline-u7.contract.test.ts`)
include tamper probes that reject altered expectations, a reversed/omitted promoted card, an altered
held/window/deferred checkpoint, an oversized anchor window and a cross-coordinate verdict. The validator
also checks `replay_manifest.json`: the four client lanes, covered test paths whose text references
`chat-timeline/cases.json`, pending reasons and tracking references, the `server_formal_trace` test and
model with the test text referencing `ChatTimelineU7.tla`, and the coverage-only-up ratchet against the
base commit.
