"""spec/fixtures/chat-timeline: U7 chat timeline causal ordering contract fixtures.

Run: python3 -B scripts/test/test_chat_timeline_fixtures.py -v

Validates cases.json against schema.json with the repository's standard-library schema validator, then replays every
event sequence through a small reference model of the cross-client contract documented in spec/fixtures/chat-timeline/README.md:
held checkpoints, the single ordering key (effective causal sequence -> role rank -> ns -> ms fallback -> id; invalid
time is Unknown, never Epoch/0), clear floor, deterministic settled fallback, branch rewind with three-state
keep/defer/retire classification, deferred promotion, scope/before-clear reconciliation, fail-closed bounded
retraction truncation, non-resurrection, the bounded anchor and retraction windows, optimistic echo reconciliation,
legacy hub fallback and out-of-band surface separation. Every one of the 13 original required scenarios and the 7
additional branch-rewind scenarios (20 total) must be present.

Effective causal sequence (U7-PRECISION, one key per sort or clip): an item or optimistic bubble uses its positive
integer causal_seq when present, otherwise its turn. A resolved card uses its visible anchor item's effective causal
sequence; a settled fallback card uses the highest visible user effective causal sequence (0 when none); any other card
uses its visible anchor item's effective causal sequence, otherwise its own positive integer causal_seq, otherwise 0.
Ordering and clear_floor compare this effective causal sequence, never raw turn when causal_seq differs. Hub feed
causal_seq is an independent coordinate space from Node transcript seq/turn/to_turn: branch rewind never compares a
card's own feed causal_seq with to_turn and instead classifies cards with the three-state keep/defer/retire verdict.

Wire clear_floor_seq mapping (docs/protocol/protocol.md, "### Direction conversation clearing"): the wire
clear_floor_seq is an exclusive lower bound (seq > clear_floor_seq). The fixture contract's clear_floor is the
inclusive minimum kept effective causal sequence (effective_causal_seq >= clear_floor), so an active wire
clear_floor_seq maps directly to clear_floor = clear_floor_seq + 1; clear_floor = 0 when no clear floor is active.

time_placement.json covers what cases.json leaves to the clock: where a card without an anchor goes among exchanges
that no user message opened, and which cards wait for an earlier page. TimePlacementFixtureTests replays it.
"""
import importlib.util
import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]
DIR = ROOT / "spec" / "fixtures" / "chat-timeline"
SCHEMA_PATH = DIR / "schema.json"
CASES_PATH = DIR / "cases.json"
MANIFEST_PATH = DIR / "replay_manifest.json"
MANIFEST_REL = "spec/fixtures/chat-timeline/replay_manifest.json"
TIME_PLACEMENT_PATH = DIR / "time_placement.json"
README_PATH = DIR / "README.md"
REPLAY_LANES = ("web", "apple", "android", "harmony")
CASES_REFERENCE = "chat-timeline/cases.json"
FORMAL_MODEL_REFERENCE = "ChatTimelineU7.tla"

REQUIRED_CASES = (
    "feed_before_delayed_user_echo",
    "hub_behind_node_clock_skew",
    "node_behind_hub_clock_skew",
    "ws_out_of_order_and_duplicate",
    "reconnect_non_resume_catchup",
    "optimistic_send_then_echo",
    "untimed_user_and_feed_item_no_epoch",
    "history_prepend_with_after_item_id",
    "clear_floor_drops_older_cards",
    "branch_rewind_atomic_replacement",
    "settled_error_fallback_liveness",
    "same_ms_tiebreak_id_and_ns_precision",
    "legacy_hub_no_causal_fields_and_dock_separation",
)
ORIGINAL_REQUIRED_CASES = REQUIRED_CASES
ADDITIONAL_REQUIRED_CASES = (
    "branch_rewind_unknown_anchor_older_card_promotes",
    "branch_rewind_retracted_tail_card_stays_hidden",
    "branch_rewind_scope_change_reconciles_loaded_snapshot",
    "branch_rewind_leave_before_clear_reconciles_deferred",
    "branch_rewind_leading_slice_trim_bounded_anchor_window",
    "branch_rewind_truncated_retraction_turns_fail_closed",
    "branch_rewind_chained_stale_surviving_proof_fails_closed",
)
ALL_REQUIRED_CASES = ORIGINAL_REQUIRED_CASES + ADDITIONAL_REQUIRED_CASES
SKEW_CASES = {"hub_behind_node_clock_skew", "node_behind_hub_clock_skew"}
HELD_KEY = "held_after_"
WINDOW_KEY = "window_after_"
DEFERRED_KEY = "deferred_after_"
DEFAULT_ANCHOR_LIMIT = 512
BEFORE_CLEAR_DEFAULT = False


def load_module(name):
    spec = importlib.util.spec_from_file_location(name, ROOT / "scripts" / "test" / f"{name}.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


ext = load_module("test_extension_schema")


def valid_positive_int(value):
    return isinstance(value, int) and not isinstance(value, bool) and value > 0


def effective_causal_seq(entry):
    """The entry's single causal key: positive integer causal_seq when present, else its turn."""
    seq = entry.get("causal_seq")
    return seq if valid_positive_int(seq) else entry["turn"]


def time_key(entry):
    """(time_bucket, time_value_ns): bucket 0 is known, bucket 1 is Unknown.

    time_value_ns is at_ns when positive, else at_ms * 1_000_000 when at_ms is positive, else 0
    with bucket 1. Nanoseconds and millisecond-only values share one nanosecond scale and are never
    banded separately; invalid or missing timestamps (0, negative, null) are Unknown, never Epoch 0.
    """
    ns = entry.get("at_ns")
    if valid_positive_int(ns):
        return (0, ns)
    ms = entry.get("at_ms")
    if valid_positive_int(ms):
        return (0, ms * 1_000_000)
    return (1, 0)


class State:
    def __init__(self, case):
        self.case = case
        self.hub_causal = bool(case["hub"]["causal_fields"])
        self.connected = True
        self.rewritten = False
        self.clear_floor = 0
        self.hub_log = {}
        self.node_log = {}
        self.inbox_feed = set()
        self.missed_feed = set()
        self.inbox_items = set()
        self.missed_items = set()
        self.received = {}
        self.transcript = {}
        self.optimistic = {}
        self.accepted = set()
        self.resolved = set()
        self.settled = set()
        self.out_of_band = list(case["initial"].get("out_of_band", []))
        self.before_clear = bool(case["initial"].get("before_clear", BEFORE_CLEAR_DEFAULT))
        self.anchor_limit = int(case.get("anchor_window_limit", DEFAULT_ANCHOR_LIMIT))
        self.deferred = {}
        self.rewind = None

    def seed_initial(self, errors):
        initial = self.case["initial"]
        self.clear_floor = initial["clear_floor"]
        for item in initial["transcript"]:
            self.transcript[item["id"]] = item
            self.node_log[item["id"]] = item
        for card in initial["feed"]:
            self.received[card["id"]] = card
            self.hub_log[card["id"]] = card
        for bubble in initial["optimistic"]:
            self.optimistic[bubble["id"]] = bubble
        for key in ("held", "resolved", "settled"):
            for card_id in initial[key]:
                if card_id not in self.received:
                    errors.append(f"initial.{key}: {card_id} is not in initial.feed")
        for card_id in initial["resolved"]:
            self.resolved.add(card_id)
        for card_id in initial["settled"]:
            self.settled.add(card_id)
        if self.resolved & self.settled:
            errors.append("initial: resolved and settled overlap")
        expected_held = self.held_ids()
        if sorted(initial["held"]) != sorted(expected_held):
            errors.append(
                f"initial.held {sorted(initial['held'])} does not match received minus resolved/settled "
                f"{sorted(expected_held)}"
            )
        for item in self.transcript.values():
            if effective_causal_seq(item) < self.clear_floor:
                errors.append(f"initial.transcript: {item['id']} is below clear floor {self.clear_floor}")
        for bubble in self.optimistic.values():
            if effective_causal_seq(bubble) < self.clear_floor:
                errors.append(f"initial.optimistic: {bubble['id']} is below clear floor {self.clear_floor}")
        for card in self.received.values():
            if self.card_causal_seq(card) < self.clear_floor:
                errors.append(f"initial.feed: {card['id']} is below clear floor {self.clear_floor}")

    def visible_users(self):
        return [item for item in self.transcript.values()
                if item["role"] == "user" and effective_causal_seq(item) >= self.clear_floor]

    def max_user_causal_seq(self):
        seqs = [effective_causal_seq(item) for item in self.visible_users()]
        return max(seqs) if seqs else 0

    def anchor_causal_seq(self, card):
        anchor_id = card.get("after_item_id")
        if anchor_id and anchor_id in self.transcript:
            return effective_causal_seq(self.transcript[anchor_id])
        seq = card.get("causal_seq")
        if valid_positive_int(seq):
            return seq
        return 0

    def card_causal_seq(self, card):
        card_id = card["id"]
        if card_id in self.resolved:
            return self.anchor_causal_seq(card)
        if card_id in self.settled:
            return self.max_user_causal_seq()
        return self.anchor_causal_seq(card)

    def held_ids(self):
        if not self.hub_causal:
            return set()
        return (set(self.received) | set(self.deferred)) - self.resolved - self.settled

    def transcript_snapshot(self):
        """The currently loaded transcript window in U7 order (oldest first, deterministic across clients)."""
        def order_key(item):
            bucket, value = time_key(item)
            role_rank = 0 if item["role"] == "user" else 1
            return (effective_causal_seq(item), role_rank, bucket, value, item["id"])
        return sorted(self.transcript.values(), key=order_key)

    def retraction_evidence_incomplete(self, context):
        return bool(
            context.get("removed_item_ids_truncated")
            or context.get("removed_turn_ids_truncated")
            or context.get("retired_card_ids_truncated")
            or len(context.get("removed_item_ids", ())) > self.anchor_limit
            or len(context.get("removed_turn_ids", ())) > self.anchor_limit
            or len(context.get("retired_card_ids", ())) > self.anchor_limit
        )

    def rewind_verdict(self, card, rewind=None):
        """Three-state branch-rewind verdict without ever comparing a card's feed causal_seq with transcript to_turn."""
        context = rewind if rewind is not None else self.rewind
        if context is None:
            return "keep"
        replacement_ids = {entry["id"] for entry in context.get("replacement_cards", [])}
        if card["id"] in replacement_ids:
            return "keep"
        anchor = card.get("after_item_id")
        anchor = anchor if isinstance(anchor, str) and anchor else None
        turn_id = card.get("turn_id")
        turn_id = turn_id if isinstance(turn_id, str) and turn_id else None
        if anchor is not None and anchor in context["removed_item_ids"]:
            return "retire"
        if turn_id is not None and (
            turn_id in context["removed_turn_ids"] or turn_id in context["removed_item_ids"]
        ):
            return "retire"
        if card["id"] in context["retired_card_ids"]:
            return "retire"
        if anchor is None:
            if turn_id is not None and (
                turn_id in context["visible_item_ids"]
                or turn_id in context.get("surviving_turn_ids", set())
            ):
                return "keep"
            if turn_id is not None and self.retraction_evidence_incomplete(context):
                return "defer" if context.get("earlier_history_pending") else "retire"
            return "keep"
        anchor_seq = context["anchor_causal_seqs"].get(anchor)
        if anchor_seq is not None:
            return "retire" if anchor_seq > context["to_turn"] else "keep"
        if anchor in context["visible_item_ids"]:
            return "keep"
        return "defer"

    def _bound_rewind(self, context, proof_priority=None):
        limit = self.anchor_limit
        original_removed_item_ids = set(context.get("removed_item_ids", ()))
        original_removed_turn_ids = set(context.get("removed_turn_ids", ()))
        visible = list(context["visible_item_ids"])
        if len(visible) > limit:
            visible = visible[-limit:]
        context["visible_item_ids"] = visible
        seqs = context["anchor_causal_seqs"]
        if len(seqs) > limit:
            bounded = {}
            for anchor_id in visible:
                if anchor_id in seqs and len(bounded) < limit:
                    bounded[anchor_id] = seqs[anchor_id]
            if len(bounded) < limit:
                remaining = [(key, value) for key, value in seqs.items() if key not in bounded]
                room = limit - len(bounded)
                for key, value in remaining[max(0, len(remaining) - room):]:
                    bounded[key] = value
            context["anchor_causal_seqs"] = bounded
        for key in ("removed_item_ids", "removed_turn_ids", "retired_card_ids"):
            values = set(context.get(key, ()))
            truncated = bool(context.get(key + "_truncated"))
            if len(values) > limit:
                ordered = sorted(values)
                values = set(ordered[-limit:])
                truncated = True
            context[key] = values
            context[key + "_truncated"] = truncated
        proof = {
            turn_id for turn_id in context.get("surviving_turn_ids", ())
            if turn_id not in original_removed_item_ids and turn_id not in original_removed_turn_ids
        }
        if len(proof) > limit:
            if proof_priority is not None:
                priority = {turn_id for turn_id in proof_priority if isinstance(turn_id, str) and turn_id}
            else:
                priority = set()
                for card in list(self.deferred.values()) + list(self.received.values()):
                    turn_id = card.get("turn_id")
                    if isinstance(turn_id, str) and turn_id:
                        priority.add(turn_id)
            bounded = set()
            for turn_id in sorted(priority):
                if len(bounded) >= limit:
                    break
                if turn_id in proof:
                    bounded.add(turn_id)
            remaining = sorted(proof - bounded)
            room = limit - len(bounded)
            for turn_id in remaining[max(0, len(remaining) - room):]:
                bounded.add(turn_id)
            proof = bounded
        context["surviving_turn_ids"] = proof
        return context

    def extend_rewind_window(self, earlier_history_pending=None):
        """Extend the stored rewind window with the current transcript snapshot, promote deferred cards, and stay bounded."""
        context = self.rewind
        if context is None:
            return None
        limit = self.anchor_limit
        snapshot = self.transcript_snapshot()
        live_ids = []
        live_set = set()
        live_seq_by_id = {}
        for item in snapshot:
            item_id = item["id"]
            seq = effective_causal_seq(item)
            if item_id not in live_set:
                live_set.add(item_id)
                live_ids.append(item_id)
            if seq > 0 and (item_id not in live_seq_by_id or seq < live_seq_by_id[item_id]):
                live_seq_by_id[item_id] = seq
        min_seq = context.get("visible_transcript_min_seq")
        for seq in live_seq_by_id.values():
            if min_seq is None or seq < min_seq:
                min_seq = seq
        seqs = dict(context["anchor_causal_seqs"])
        for item_id, seq in live_seq_by_id.items():
            if item_id in seqs and seqs[item_id] != seq:
                seqs[item_id] = seq
        protected_live = []
        protected_seen = set()
        for card in self.deferred.values():
            anchor = card.get("after_item_id")
            if isinstance(anchor, str) and anchor and anchor in live_set and anchor not in protected_seen:
                protected_seen.add(anchor)
                protected_live.append(anchor)
        if len(live_ids) <= limit:
            selected_live = live_ids
        else:
            chosen = set()
            for item_id in protected_live:
                if len(chosen) >= limit:
                    break
                chosen.add(item_id)
            for item_id in reversed(live_ids):
                if len(chosen) >= limit:
                    break
                chosen.add(item_id)
            selected_live = [item_id for item_id in live_ids if item_id in chosen]
        historical = [item_id for item_id in context["visible_item_ids"] if item_id not in live_set]
        room = max(0, limit - len(selected_live))
        kept_historical = historical[len(historical) - room:] if room > 0 else []
        next_order = kept_historical + selected_live
        old_order = list(context["visible_item_ids"])
        if set(old_order) == set(next_order):
            ordered = old_order if old_order else next_order
        else:
            ordered = next_order
        pending = context["earlier_history_pending"] if earlier_history_pending is None else bool(earlier_history_pending)
        proof = {
            turn_id for turn_id in context.get("surviving_turn_ids", ())
            if turn_id not in context["removed_item_ids"] and turn_id not in context["removed_turn_ids"]
        }
        for item in snapshot:
            item_id = item["id"]
            if item_id not in context["removed_item_ids"] and item_id not in context["removed_turn_ids"]:
                proof.add(item_id)
            turn_id = item.get("turn_id")
            if (isinstance(turn_id, str) and turn_id
                    and turn_id not in context["removed_item_ids"]
                    and turn_id not in context["removed_turn_ids"]):
                proof.add(turn_id)
        next_context = dict(context)
        next_context.update({
            "visible_item_ids": ordered,
            "anchor_causal_seqs": seqs,
            "visible_transcript_min_seq": min_seq,
            "earlier_history_pending": pending,
            "surviving_turn_ids": proof,
        })
        self._bound_rewind(next_context)
        self.rewind = next_context
        self._reconcile_deferred()
        return next_context

    def _reconcile_deferred(self):
        if not self.deferred or self.rewind is None:
            return
        promoted = {}
        retired = []
        remaining = {}
        for card_id, card in self.deferred.items():
            verdict = self.rewind_verdict(card)
            if verdict == "keep":
                promoted[card_id] = card
            elif verdict == "retire":
                retired.append(card_id)
            else:
                remaining[card_id] = card
        if not promoted and not retired:
            return
        self.deferred = remaining
        if retired:
            self.rewind["retired_card_ids"].update(retired)
            self._bound_rewind(self.rewind)
        for card_id, card in promoted.items():
            self.received.setdefault(card_id, card)
            anchor = card.get("after_item_id")
            if self.hub_causal and isinstance(anchor, str) and anchor in self.transcript:
                self.resolved.add(card_id)
                self.settled.discard(card_id)

    def reconcile_transcript_change(self, earlier_history_pending=None):
        if self.rewind is not None and not self.before_clear:
            self.extend_rewind_window(earlier_history_pending)

    def deliver_feed_card(self, card, where):
        """Classify a received or paged feed card against the active branch-rewind context."""
        card_id = card["id"]
        if self.card_causal_seq(card) < self.clear_floor:
            return
        if self.rewind is not None:
            verdict = self.rewind_verdict(card)
            if verdict == "retire":
                self.deferred.pop(card_id, None)
                return
            if verdict == "defer":
                if card_id not in self.received:
                    self.deferred.setdefault(card_id, card)
                return
            self.deferred.pop(card_id, None)
        else:
            self.deferred.pop(card_id, None)
        self.received.setdefault(card_id, card)

    def prune_accepted_echoes(self):
        """Keep accepted optimistic sends only for optimistic bubbles still active after a clip."""
        active_echoes = {bubble["echo_of"] for bubble in self.optimistic.values()}
        self.accepted &= active_echoes

    def rendered(self):
        candidates = []
        for item in self.transcript.values():
            causal = effective_causal_seq(item)
            if causal < self.clear_floor:
                continue
            role = 0 if item["role"] == "user" else 1
            candidates.append((item["id"], item, causal, role))
        for bubble in self.optimistic.values():
            causal = effective_causal_seq(bubble)
            if causal < self.clear_floor:
                continue
            candidates.append((bubble["id"], bubble, causal, 0))
        if self.hub_causal:
            for card_id in sorted(self.resolved):
                card = self.received[card_id]
                causal = self.card_causal_seq(card)
                if causal >= self.clear_floor:
                    candidates.append((card_id, card, causal, 2))
            for card_id in sorted(self.settled):
                card = self.received[card_id]
                causal = self.card_causal_seq(card)
                if causal >= self.clear_floor:
                    candidates.append((card_id, card, causal, 2))
        else:
            for card_id in sorted(self.received):
                card = self.received[card_id]
                if self.card_causal_seq(card) >= self.clear_floor:
                    candidates.append((card_id, card, 0, 2))

        def sort_key(entry):
            entry_id, record, causal, role = entry
            bucket, value = time_key(record)
            if self.hub_causal:
                return (0, causal, role, bucket, value, entry_id)
            return (1, 0, 0, bucket, value, entry_id)

        return [entry_id for entry_id, _record, _causal, _role in sorted(candidates, key=sort_key)]

    def wall_clock_rendered(self):
        """Wall-clock-only ordering over the same rendered entries (ignores causal keys)."""
        entries = []
        for entry_id in self.rendered():
            record = self.transcript.get(entry_id) or self.received.get(entry_id) or self.optimistic.get(entry_id)
            bucket, value = time_key(record)
            entries.append(((bucket, value, entry_id), entry_id))
        return [entry_id for _key, entry_id in sorted(entries)]


def check_state_invariants(state, rendered_ids, placed_after, errors, where):
    if not state.resolved.isdisjoint(state.settled):
        errors.append(f"{where}: resolved and settled overlap: {sorted(state.resolved & state.settled)}")
    if len(rendered_ids) != len(set(rendered_ids)):
        errors.append(f"{where}: duplicate inline ids in {rendered_ids}")
    for bubble in state.optimistic.values():
        if bubble["id"] in rendered_ids and bubble["echo_of"] in rendered_ids:
            errors.append(f"{where}: optimistic bubble {bubble['id']} rendered with echo {bubble['echo_of']}")
    active_echoes = {bubble["echo_of"] for bubble in state.optimistic.values()}
    stale_accepted = sorted(state.accepted - active_echoes)
    if stale_accepted:
        errors.append(f"{where}: accepted optimistic sends without an active bubble: {stale_accepted}")
    index = {entry_id: position for position, entry_id in enumerate(rendered_ids)}
    for card_id in sorted(state.resolved):
        card = state.received.get(card_id)
        if card is None:
            errors.append(f"{where}: resolved card {card_id} is not received")
            continue
        anchor_id = card.get("after_item_id")
        if not anchor_id or anchor_id not in state.transcript:
            errors.append(f"{where}: resolved card {card_id} has no visible anchor {anchor_id!r}")
            continue
        if anchor_id not in index or card_id not in index:
            errors.append(f"{where}: resolved card {card_id} or anchor {anchor_id} is not rendered")
            continue
        if index[anchor_id] > index[card_id]:
            errors.append(f"{where}: resolved card {card_id} sorts before its anchor {anchor_id}")
        anchor_seq = effective_causal_seq(state.transcript[anchor_id])
        next_users = [item["id"] for item in state.transcript.values()
                      if item["role"] == "user"
                      and effective_causal_seq(item) > anchor_seq
                      and item["id"] in index]
        if next_users:
            next_id = min(next_users,
                          key=lambda item_id: (effective_causal_seq(state.transcript[item_id]), item_id))
            if index[card_id] > index[next_id]:
                errors.append(f"{where}: resolved card {card_id} sorts after next user {next_id}")
    for card_id in sorted(state.settled):
        if card_id not in state.received:
            errors.append(f"{where}: settled card {card_id} is not received")
            continue
        if card_id not in index:
            errors.append(f"{where}: settled card {card_id} is not rendered")
            continue
        for user in state.visible_users():
            if user["id"] in index and index[user["id"]] > index[card_id]:
                errors.append(f"{where}: settled fallback {card_id} sorts before known user {user['id']}")
    if not state.rewritten:
        for card_id, anchor_id in placed_after:
            if card_id in index and anchor_id in index and index[anchor_id] > index[card_id]:
                errors.append(f"{where}: card {card_id} jumped before {anchor_id} without a rewrite")
    for entry_id in rendered_ids:
        record = state.transcript.get(entry_id) or state.received.get(entry_id) or state.optimistic.get(entry_id)
        if record is None:
            errors.append(f"{where}: rendered entry {entry_id} has no source record")
            continue
        if entry_id in state.transcript or entry_id in state.optimistic:
            seq = effective_causal_seq(record)
        else:
            seq = state.card_causal_seq(record)
        if seq < state.clear_floor:
            errors.append(f"{where}: rendered entry {entry_id} is below clear floor {state.clear_floor}")
    for bubble in state.optimistic.values():
        if effective_causal_seq(bubble) < state.clear_floor:
            errors.append(f"{where}: optimistic bubble {bubble['id']} is below clear floor {state.clear_floor}")
    for card_id in state.received:
        if state.card_causal_seq(state.received[card_id]) < state.clear_floor:
            errors.append(f"{where}: received card {card_id} is below clear floor {state.clear_floor}")
    for item in state.transcript.values():
        if effective_causal_seq(item) < state.clear_floor:
            errors.append(f"{where}: visible item {item['id']} is below clear floor {state.clear_floor}")
    if set(state.deferred) & set(state.received):
        errors.append(f"{where}: cards both active and deferred: {sorted(set(state.deferred) & set(state.received))}")
    if set(state.deferred) & (state.resolved | state.settled):
        errors.append(f"{where}: deferred cards resolved/settled: {sorted(set(state.deferred) & (state.resolved | state.settled))}")
    for card_id in sorted(state.deferred):
        if card_id in index:
            errors.append(f"{where}: deferred card {card_id} is rendered inline")
    if state.rewind is not None:
        rewind = state.rewind
        limit = state.anchor_limit
        if len(rewind["visible_item_ids"]) > limit:
            errors.append(f"{where}: rewind anchor window {len(rewind['visible_item_ids'])} exceeds bound {limit}")
        if len(rewind["anchor_causal_seqs"]) > limit:
            errors.append(f"{where}: rewind anchor causal seqs {len(rewind['anchor_causal_seqs'])} exceeds bound {limit}")
        for key in ("removed_item_ids", "removed_turn_ids", "retired_card_ids", "surviving_turn_ids"):
            values = rewind.get(key, ())
            if len(values) > limit:
                errors.append(f"{where}: rewind {key} {len(values)} exceeds bound {limit}")
        stale_proof = sorted(
            set(rewind.get("surviving_turn_ids", ()))
            & (set(rewind["removed_item_ids"]) | set(rewind["removed_turn_ids"]))
        )
        if stale_proof:
            errors.append(f"{where}: rewind surviving_turn_ids contains removed ids: {stale_proof}")
        retired = rewind["retired_card_ids"]
        resurrected = sorted(retired & (set(state.received) | set(state.deferred)))
        if resurrected:
            errors.append(f"{where}: retracted cards resurrected: {resurrected}")
        for entry_id in rendered_ids:
            if entry_id in retired:
                errors.append(f"{where}: retracted card {entry_id} rendered inline")
        if not state.before_clear:
            for card_id, card in state.deferred.items():
                anchor_id = card.get("after_item_id")
                if (isinstance(anchor_id, str) and anchor_id in state.transcript
                        and state.rewind_verdict(card, rewind) == "keep"):
                    errors.append(f"{where}: deferred card {card_id} not promoted despite visible anchor {anchor_id}")
                turn_id = card.get("turn_id")
                if (anchor_id is None and isinstance(turn_id, str)
                        and (turn_id in rewind.get("surviving_turn_ids", set())
                             or turn_id in rewind["visible_item_ids"])
                        and state.rewind_verdict(card, rewind) == "keep"):
                    errors.append(f"{where}: deferred turn-only card {card_id} not promoted despite surviving turn {turn_id}")
    for card_id in sorted(state.resolved):
        card = state.received.get(card_id)
        anchor_id = card.get("after_item_id") if card else None
        if anchor_id and anchor_id in index and card_id in index and index[anchor_id] < index[card_id]:
            placed_after.add((card_id, anchor_id))


def apply_event(state, event, errors, where):
    kind = event["type"]
    if kind == "hub_emits_feed":
        card = event["card"]
        card_id = card["id"]
        if card_id in state.hub_log or card_id in state.received or card_id in state.inbox_feed:
            errors.append(f"{where}: duplicate hub feed emission {card_id}")
            return
        if card_id in state.missed_feed:
            errors.append(f"{where}: duplicate hub feed emission {card_id}")
            return
        state.hub_log[card_id] = card
        (state.inbox_feed if state.connected else state.missed_feed).add(card_id)
    elif kind in ("node_emits_user_item", "node_emits_assistant_item"):
        item = event["item"]
        item_id = item["id"]
        expected_role = "user" if kind == "node_emits_user_item" else "assistant"
        if item["role"] != expected_role:
            errors.append(f"{where}: {kind} item {item_id} has role {item['role']}")
            return
        if item_id in state.node_log or item_id in state.transcript or item_id in state.inbox_items:
            errors.append(f"{where}: duplicate node item emission {item_id}")
            return
        if item_id in state.missed_items:
            errors.append(f"{where}: duplicate node item emission {item_id}")
            return
        state.node_log[item_id] = item
        (state.inbox_items if state.connected else state.missed_items).add(item_id)
    elif kind == "deliver_ws_feed":
        card_id = event["id"]
        if card_id in state.inbox_feed:
            state.inbox_feed.remove(card_id)
        elif card_id in state.received:
            return  # duplicate frame deduplicated
        else:
            errors.append(f"{where}: deliver_ws_feed {card_id} is not in flight or received")
            return
        card = state.hub_log.get(card_id) or state.received.get(card_id)
        if card is None:
            errors.append(f"{where}: deliver_ws_feed {card_id} has no card record")
            return
        state.deliver_feed_card(card, where)
    elif kind == "deliver_ws_item":
        item_id = event["id"]
        if item_id in state.inbox_items:
            state.inbox_items.remove(item_id)
        elif item_id in state.transcript:
            return  # duplicate frame deduplicated
        else:
            errors.append(f"{where}: deliver_ws_item {item_id} is not in flight or visible")
            return
        item = state.node_log.get(item_id) or state.transcript.get(item_id)
        if item is None:
            errors.append(f"{where}: deliver_ws_item {item_id} has no item record")
            return
        if effective_causal_seq(item) < state.clear_floor:
            return
        state.transcript.setdefault(item_id, item)
        state.reconcile_transcript_change()
    elif kind == "disconnect":
        if not state.connected:
            errors.append(f"{where}: disconnect while already disconnected")
        state.connected = False
    elif kind == "reconnect":
        if state.connected:
            errors.append(f"{where}: reconnect while already connected")
        state.connected = True
    elif kind == "catch_up_feed":
        if not state.connected:
            errors.append(f"{where}: catch_up_feed while disconnected")
            return
        ids = list(event["ids"])
        if sorted(ids) != sorted(state.hub_log):
            errors.append(f"{where}: non-resume catch_up_feed ids {sorted(ids)} != hub log {sorted(state.hub_log)}")
        for card_id in ids:
            card = state.hub_log.get(card_id)
            if card is None:
                errors.append(f"{where}: catch_up_feed unknown card {card_id}")
                continue
            state.missed_feed.discard(card_id)
            state.deliver_feed_card(card, where)
    elif kind == "catch_up_items":
        if not state.connected:
            errors.append(f"{where}: catch_up_items while disconnected")
            return
        ids = list(event["ids"])
        if sorted(ids) != sorted(state.node_log):
            errors.append(f"{where}: non-resume catch_up_items ids {sorted(ids)} != node log {sorted(state.node_log)}")
        for item_id in ids:
            item = state.node_log.get(item_id)
            if item is None:
                errors.append(f"{where}: catch_up_items unknown item {item_id}")
                continue
            state.missed_items.discard(item_id)
            if effective_causal_seq(item) < state.clear_floor:
                continue
            state.transcript.setdefault(item_id, item)
            state.reconcile_transcript_change()
    elif kind == "prepend_transcript_page":
        for item in event["items"]:
            if effective_causal_seq(item) < state.clear_floor:
                continue
            state.transcript.setdefault(item["id"], item)
        state.reconcile_transcript_change(event.get("earlier_history_pending"))
    elif kind == "prepend_feed_page":
        for card in event["cards"]:
            state.deliver_feed_card(card, where)
    elif kind == "deliver_optimistic_bubble":
        bubble = event["bubble"]
        if bubble["id"] in state.optimistic or bubble["echo_of"] in state.transcript:
            errors.append(f"{where}: duplicate or already-echoed optimistic bubble {bubble['id']}")
            return
        if effective_causal_seq(bubble) < state.clear_floor:
            return
        state.optimistic[bubble["id"]] = bubble
    elif kind == "user_send_accepted":
        matches = [bubble for bubble in state.optimistic.values() if bubble["echo_of"] == event["id"]]
        if not matches:
            errors.append(f"{where}: user_send_accepted {event['id']} has no optimistic bubble")
            return
        state.accepted.add(event["id"])
    elif kind == "echo_user_item":
        item = event["item"]
        if item["role"] != "user":
            errors.append(f"{where}: echo_user_item {item['id']} is not a user item")
            return
        if item["id"] not in state.accepted:
            errors.append(f"{where}: echo_user_item {item['id']} arrived before user_send_accepted")
        for bubble_id in [bubble_id for bubble_id, bubble in state.optimistic.items()
                          if bubble["echo_of"] == item["id"]]:
            del state.optimistic[bubble_id]
        state.accepted.discard(item["id"])
        if effective_causal_seq(item) >= state.clear_floor:
            state.transcript.setdefault(item["id"], item)
        state.reconcile_transcript_change()
    elif kind == "resolve_anchor":
        card_id = event["id"]
        card = state.received.get(card_id)
        if card is None:
            errors.append(f"{where}: resolve_anchor {card_id} is not received")
            return
        if not state.hub_causal:
            errors.append(f"{where}: resolve_anchor {card_id} on a legacy hub without causal fields")
            return
        anchor_id = card.get("after_item_id")
        if not anchor_id or anchor_id not in state.transcript:
            errors.append(f"{where}: resolve_anchor {card_id} anchor {anchor_id!r} is not visible")
            return
        if card_id in state.settled:
            errors.append(f"{where}: resolve_anchor {card_id} already settled")
            return
        state.resolved.add(card_id)
    elif kind == "settle_fallback":
        card_id = event["id"]
        card = state.received.get(card_id)
        if card is None:
            errors.append(f"{where}: settle_fallback {card_id} is not received")
            return
        if card_id in state.resolved:
            errors.append(f"{where}: settle_fallback {card_id} already resolved")
            return
        state.settled.add(card_id)
    elif kind == "clear_floor":
        seq = event["seq"]
        if seq <= state.clear_floor:
            errors.append(f"{where}: clear_floor seq {seq} does not advance {state.clear_floor}")
        state.clear_floor = max(state.clear_floor, seq)
        floor = state.clear_floor
        # Evaluate every effective causal sequence before mutating the transcript and optimistic sets:
        # anchored cards inherit their visible anchor's effective causal sequence, and settled fallback
        # cards use the highest visible user effective causal sequence.
        drop_cards = [card_id for card_id in state.received
                      if state.card_causal_seq(state.received[card_id]) < floor]
        keep_transcript = {k: v for k, v in state.transcript.items()
                           if effective_causal_seq(v) >= floor}
        keep_optimistic = {k: v for k, v in state.optimistic.items()
                           if effective_causal_seq(v) >= floor}
        keep_inbox_feed = {cid for cid in state.inbox_feed
                           if cid in state.hub_log and state.card_causal_seq(state.hub_log[cid]) >= floor}
        keep_missed_feed = {cid for cid in state.missed_feed
                            if cid in state.hub_log and state.card_causal_seq(state.hub_log[cid]) >= floor}
        keep_inbox_items = {iid for iid in state.inbox_items
                            if iid in state.node_log and effective_causal_seq(state.node_log[iid]) >= floor}
        keep_missed_items = {iid for iid in state.missed_items
                             if iid in state.node_log and effective_causal_seq(state.node_log[iid]) >= floor}
        for card_id in drop_cards:
            if card_id in state.received:
                del state.received[card_id]
            state.resolved.discard(card_id)
            state.settled.discard(card_id)
        state.transcript = keep_transcript
        state.optimistic = keep_optimistic
        state.prune_accepted_echoes()
        state.inbox_feed = keep_inbox_feed
        state.missed_feed = keep_missed_feed
        state.inbox_items = keep_inbox_items
        state.missed_items = keep_missed_items
        state.rewind = None
        state.deferred = {}
    elif kind == "branch_rewind":
        to_turn = event["to_turn"]
        state.rewritten = True
        # to_turn is an inclusive transcript-space boundary compared only with transcript item effective causal
        # sequences and anchor item sequences. A card's own feed causal_seq is an independent counter and is never
        # compared with to_turn.
        previous_context = state.rewind
        removed_items = {item_id for item_id, item in state.transcript.items()
                         if effective_causal_seq(item) > to_turn}
        removed_log_items = {item_id for item_id, item in state.node_log.items()
                             if effective_causal_seq(item) > to_turn}
        retracted_items = removed_items | removed_log_items
        anchor_causal_seqs = {item_id: effective_causal_seq(item)
                              for item_id, item in state.transcript.items()}
        removed_turn_ids = set(retracted_items)
        for item_id in retracted_items:
            item = state.transcript.get(item_id) or state.node_log.get(item_id)
            if item is not None:
                turn_id = item.get("turn_id")
                if isinstance(turn_id, str) and turn_id:
                    removed_turn_ids.add(turn_id)
        replacement = event["replacement"]
        replacement_items = replacement.get("items", [])
        replacement_cards = replacement.get("cards", [])
        replacement_ids = {card["id"] for card in replacement_cards}
        removed_item_ids = set(previous_context["removed_item_ids"]) if previous_context else set()
        removed_item_ids |= retracted_items
        removed_turn_ids_all = set(previous_context["removed_turn_ids"]) if previous_context else set()
        removed_turn_ids_all |= removed_turn_ids
        retired_card_ids = set(previous_context["retired_card_ids"]) if previous_context else set()
        retired_card_ids -= replacement_ids
        state.transcript = {k: v for k, v in state.transcript.items()
                            if k not in retracted_items and effective_causal_seq(v) <= to_turn}
        state.node_log = {k: v for k, v in state.node_log.items()
                          if k not in retracted_items and effective_causal_seq(v) <= to_turn}
        state.optimistic = {k: v for k, v in state.optimistic.items()
                            if effective_causal_seq(v) <= to_turn}
        state.prune_accepted_echoes()
        for item in replacement_items:
            item_seq = effective_causal_seq(item)
            state.node_log[item["id"]] = item
            if item_seq >= state.clear_floor:
                state.transcript[item["id"]] = item
            else:
                state.transcript.pop(item["id"], None)
        post_snapshot = state.transcript_snapshot()
        visible_ids = [item["id"] for item in post_snapshot]
        if len(visible_ids) > state.anchor_limit:
            visible_ids = visible_ids[-state.anchor_limit:]
        min_seqs = [effective_causal_seq(item) for item in post_snapshot if effective_causal_seq(item) > 0]
        visible_min = min(min_seqs) if min_seqs else (
            previous_context.get("visible_transcript_min_seq") if previous_context else None
        )
        surviving_turn_ids = set()
        for item in post_snapshot:
            item_id = item["id"]
            if item_id not in removed_item_ids and item_id not in removed_turn_ids_all:
                surviving_turn_ids.add(item_id)
            turn_id = item.get("turn_id")
            if (isinstance(turn_id, str) and turn_id
                    and turn_id not in removed_item_ids
                    and turn_id not in removed_turn_ids_all):
                surviving_turn_ids.add(turn_id)
        context = {
            "to_turn": to_turn,
            "anchor_causal_seqs": anchor_causal_seqs,
            "visible_item_ids": list(visible_ids),
            "removed_item_ids": removed_item_ids,
            "removed_turn_ids": removed_turn_ids_all,
            "retired_card_ids": retired_card_ids,
            "removed_item_ids_truncated": bool(previous_context.get("removed_item_ids_truncated")) if previous_context else False,
            "removed_turn_ids_truncated": bool(previous_context.get("removed_turn_ids_truncated")) if previous_context else False,
            "retired_card_ids_truncated": bool(previous_context.get("retired_card_ids_truncated")) if previous_context else False,
            "surviving_turn_ids": surviving_turn_ids,
            "visible_transcript_min_seq": visible_min,
            "earlier_history_pending": bool(event.get("earlier_history_pending", False)),
            "replacement_cards": list(replacement_cards),
        }
        newly_retired = set()
        new_received = {}
        new_deferred = dict(state.deferred)
        for card_id, card in state.received.items():
            if card_id in replacement_ids:
                continue
            verdict = state.rewind_verdict(card, context)
            if verdict == "retire":
                newly_retired.add(card_id)
                state.resolved.discard(card_id)
                state.settled.discard(card_id)
            elif verdict == "defer":
                new_deferred[card_id] = card
                state.resolved.discard(card_id)
                state.settled.discard(card_id)
            else:
                new_received[card_id] = card
        for card_id, card in state.deferred.items():
            verdict = state.rewind_verdict(card, context)
            if verdict == "retire":
                newly_retired.add(card_id)
            elif verdict == "keep":
                new_received[card_id] = card
                anchor_id = card.get("after_item_id")
                if state.hub_causal and isinstance(anchor_id, str) and anchor_id in state.transcript:
                    state.resolved.add(card_id)
                    state.settled.discard(card_id)
            else:
                new_deferred.setdefault(card_id, card)
        new_hub_log = {}
        for card_id, card in state.hub_log.items():
            if card_id in replacement_ids:
                continue
            verdict = state.rewind_verdict(card, context)
            if verdict == "retire":
                newly_retired.add(card_id)
                continue
            new_hub_log[card_id] = card
        context["retired_card_ids"] = set(context["retired_card_ids"]) | newly_retired
        full_context = dict(context)
        if state.retraction_evidence_incomplete(full_context):
            proof = set(full_context.get("surviving_turn_ids", ()))
            for item_id in full_context["visible_item_ids"]:
                if item_id not in full_context["removed_item_ids"] and item_id not in full_context["removed_turn_ids"]:
                    proof.add(item_id)
            full_context["surviving_turn_ids"] = proof
        context = dict(full_context)
        proof_priority = set()
        for card in [*new_received.values(), *new_deferred.values(), *replacement_cards]:
            turn_id = card.get("turn_id")
            if isinstance(turn_id, str) and turn_id:
                proof_priority.add(turn_id)
        state._bound_rewind(context, proof_priority=proof_priority)
        state.hub_log = new_hub_log
        state.received = new_received
        state.deferred = {cid: card for cid, card in new_deferred.items()
                          if cid not in context["retired_card_ids"]}
        for card in replacement_cards:
            card_id = card["id"]
            state.resolved.discard(card_id)
            state.settled.discard(card_id)
            state.hub_log[card_id] = card
            if state.card_causal_seq(card) < state.clear_floor:
                state.received.pop(card_id, None)
                state.deferred.pop(card_id, None)
                continue
            state.received[card_id] = card
            anchor_id = card.get("after_item_id")
            if state.hub_causal and anchor_id and anchor_id in state.transcript:
                state.resolved.add(card_id)
        state.resolved = {cid for cid in state.resolved if cid in state.received}
        state.settled = {cid for cid in state.settled if cid in state.received}
        state.inbox_feed = {cid for cid in state.inbox_feed
                            if cid in state.hub_log
                            and state.rewind_verdict(state.hub_log[cid], full_context) != "retire"}
        state.missed_feed = {cid for cid in state.missed_feed
                             if cid in state.hub_log
                             and state.rewind_verdict(state.hub_log[cid], full_context) != "retire"}
        state.inbox_items = {iid for iid in state.inbox_items
                             if iid in state.node_log and effective_causal_seq(state.node_log[iid]) <= to_turn}
        state.missed_items = {iid for iid in state.missed_items
                              if iid in state.node_log and effective_causal_seq(state.node_log[iid]) <= to_turn}
        state.rewind = context
    elif kind == "enter_before_clear":
        if state.before_clear:
            errors.append(f"{where}: enter_before_clear while already in the before-clear view")
        state.before_clear = True
    elif kind == "leave_before_clear":
        if not state.before_clear:
            errors.append(f"{where}: leave_before_clear while not in the before-clear view")
        state.before_clear = False
        state.reconcile_transcript_change(event.get("earlier_history_pending"))
    elif kind == "scope_switch":
        reason = event.get("reason")
        if reason not in ("mount", "remount", "conversation_switch", "leave_before_clear"):
            errors.append(f"{where}: unknown scope_switch reason {reason!r}")
            return
        if "items" in event:
            state.transcript = {}
            for item in event["items"]:
                if effective_causal_seq(item) < state.clear_floor:
                    continue
                state.transcript[item["id"]] = item
        if reason == "leave_before_clear":
            state.before_clear = False
        elif "before_clear" in event:
            state.before_clear = bool(event["before_clear"])
        state.reconcile_transcript_change(event.get("earlier_history_pending"))
    elif kind == "trim_transcript_prefix":
        for item_id in event["remove_ids"]:
            state.transcript.pop(item_id, None)
        for item in event.get("add_items", []):
            if effective_causal_seq(item) < state.clear_floor:
                continue
            state.transcript[item["id"]] = item
        state.reconcile_transcript_change(event.get("earlier_history_pending"))
    elif kind == "render_timeline":
        pass
    else:
        errors.append(f"{where}: unknown event type {kind!r}")


def simulate(case):
    errors = []
    state = State(case)
    state.seed_initial(errors)
    checkpoints = {}
    checkpoint_rendered = {}
    checkpoint_windows = {}
    checkpoint_deferred = {}
    placed_after = set()
    for index, event in enumerate(case["events"]):
        where = f"{case['name']} event {index} ({event['type']})"
        apply_event(state, event, errors, where)
        rendered_ids = state.rendered()
        check_state_invariants(state, rendered_ids, placed_after, errors, where)
        checkpoint = event.get("checkpoint")
        if checkpoint is not None:
            if checkpoint in checkpoints:
                errors.append(f"{where}: duplicate checkpoint {checkpoint}")
            checkpoints[checkpoint] = sorted(state.held_ids())
            checkpoint_rendered[checkpoint] = list(rendered_ids)
            checkpoint_windows[checkpoint] = sorted(state.rewind["visible_item_ids"]) if state.rewind else []
            checkpoint_deferred[checkpoint] = sorted(state.deferred)
    state.checkpoint_rendered = checkpoint_rendered
    state.checkpoint_windows = checkpoint_windows
    state.checkpoint_deferred = checkpoint_deferred
    return state, errors, checkpoints


def _item(item_id, role, turn, causal_seq=None, at_ns=None, at_ms=None):
    return {
        "id": item_id,
        "role": role,
        "turn": turn,
        "causal_seq": causal_seq,
        "at_ns": at_ns,
        "at_ms": at_ms,
    }


def _card(card_id, causal_seq=None, after_item_id=None, at_ns=None, at_ms=None):
    return {
        "id": card_id,
        "kind": "card",
        "causal_seq": causal_seq,
        "after_item_id": after_item_id,
        "at_ns": at_ns,
        "at_ms": at_ms,
    }


def _bubble(bubble_id, echo_of, turn, causal_seq=None, at_ns=None, at_ms=None):
    return {
        "id": bubble_id,
        "echo_of": echo_of,
        "turn": turn,
        "causal_seq": causal_seq,
        "at_ns": at_ns,
        "at_ms": at_ms,
    }


def _initial(**overrides):
    initial = {
        "transcript": [],
        "feed": [],
        "held": [],
        "resolved": [],
        "settled": [],
        "clear_floor": 0,
        "optimistic": [],
    }
    initial.update(overrides)
    return initial


def _case(name, events, initial=None, hub_causal=True):
    return {
        "name": name,
        "description": f"Synthetic validator regression case: {name}",
        "hub": {"causal_fields": hub_causal, "clock_skew": "none"},
        "initial": initial if initial is not None else _initial(),
        "events": events,
    }


def _not_repo_relative(path):
    return path.startswith("/") or "\\" in path or ".." in Path(path).parts


def validate_replay_manifest(manifest, root=ROOT, check_files=True):
    """The replay manifest names the four client replay lanes and, separately, the server formal trace emitter.
    Covered client lanes cite an existing test path whose text references chat-timeline/cases.json; pending lanes
    cite a reason and a tracking reference. server_formal_trace cites the existing server trace test, whose text
    references ChatTimelineU7.tla, and the existing model; it does not claim a replay of the shared client cases.
    With check_files=False only structure, keys, statuses, non-empty fields and repository-relative paths are
    validated, so a historical base manifest may name a test path that was renamed or moved since."""
    errors = []
    if not isinstance(manifest, dict):
        return ["replay manifest must be an object"]
    if set(manifest) != {"version", "lanes", "server_formal_trace"}:
        errors.append(
            f"replay manifest keys must be version, lanes and server_formal_trace, got {sorted(manifest)}"
        )
    if manifest.get("version") != 1:
        errors.append(f"replay manifest version must be 1, got {manifest.get('version')!r}")
    lanes = manifest.get("lanes")
    if not isinstance(lanes, dict):
        errors.append("replay manifest lanes must be an object")
    else:
        if set(lanes) != set(REPLAY_LANES):
            missing = sorted(set(REPLAY_LANES) - set(lanes))
            extra = sorted(set(lanes) - set(REPLAY_LANES))
            if missing:
                errors.append(f"replay manifest missing lanes: {missing}")
            if extra:
                errors.append(f"replay manifest unknown lanes: {extra}")
        for lane in REPLAY_LANES:
            entry = lanes.get(lane)
            if not isinstance(entry, dict):
                errors.append(f"replay manifest {lane} must be an object")
                continue
            status = entry.get("status")
            if status not in ("covered", "pending"):
                errors.append(f"replay manifest {lane} status must be covered or pending, got {status!r}")
                continue
            if status == "covered":
                if set(entry) != {"status", "test"}:
                    errors.append(
                        f"replay manifest covered lane {lane} must have only status and test, got {sorted(entry)}"
                    )
                test = entry.get("test")
                if not isinstance(test, str) or not test:
                    errors.append(f"replay manifest covered lane {lane} needs a non-empty test path")
                elif _not_repo_relative(test):
                    errors.append(f"replay manifest lane {lane} test path {test!r} must be repository-relative")
                elif check_files:
                    path = root / test
                    if not path.is_file():
                        errors.append(f"replay manifest lane {lane} test {test!r} does not exist")
                    else:
                        try:
                            text = path.read_text(encoding="utf-8")
                        except (OSError, UnicodeDecodeError) as exc:
                            errors.append(f"replay manifest lane {lane} test {test!r} cannot be read: {exc}")
                        else:
                            if CASES_REFERENCE not in text:
                                errors.append(
                                    f"replay manifest covered lane {lane} test {test!r} does not reference "
                                    f"{CASES_REFERENCE}"
                                )
            else:
                if set(entry) != {"status", "reason", "tracking"}:
                    errors.append(
                        f"replay manifest pending lane {lane} must have only status, reason and tracking, "
                        f"got {sorted(entry)}"
                    )
                for key in ("reason", "tracking"):
                    if not isinstance(entry.get(key), str) or not entry[key].strip():
                        errors.append(f"replay manifest pending lane {lane} needs a non-empty {key}")
    formal = manifest.get("server_formal_trace")
    if not isinstance(formal, dict):
        errors.append("replay manifest server_formal_trace must be an object")
    else:
        if set(formal) != {"test", "model"}:
            errors.append(
                f"replay manifest server_formal_trace must have only test and model, got {sorted(formal)}"
            )
        for key in ("test", "model"):
            value = formal.get(key)
            if not isinstance(value, str) or not value:
                errors.append(f"replay manifest server_formal_trace needs a non-empty {key}")
            elif _not_repo_relative(value):
                errors.append(
                    f"replay manifest server_formal_trace {key} {value!r} must be repository-relative"
                )
            elif check_files and not (root / value).is_file():
                errors.append(f"replay manifest server_formal_trace {key} {value!r} does not exist")
            elif check_files and key == "test":
                try:
                    text = (root / value).read_text(encoding="utf-8")
                except (OSError, UnicodeDecodeError) as exc:
                    errors.append(f"replay manifest server_formal_trace test {value!r} cannot be read: {exc}")
                else:
                    if FORMAL_MODEL_REFERENCE not in text:
                        errors.append(
                            f"replay manifest server_formal_trace test {value!r} does not reference "
                            f"{FORMAL_MODEL_REFERENCE}"
                        )
    return errors


def coverage_problems(manifest, base_manifest, root=ROOT):
    """Replay coverage only goes up: a client lane covered at the base commit cannot become pending. The base
    manifest is historical, so its covered test paths are checked for shape only, never for current disk presence."""
    errors = validate_replay_manifest(manifest, root)
    if errors or base_manifest is None:
        return errors
    base_errors = validate_replay_manifest(base_manifest, root, check_files=False)
    if base_errors:
        return [f"base {error}" for error in base_errors]
    for lane in REPLAY_LANES:
        if base_manifest["lanes"][lane]["status"] == "covered" and manifest["lanes"][lane]["status"] == "pending":
            errors.append(f"U7 replay coverage only goes up: {lane} was covered at the base commit and is pending now")
    return errors


def _git(root, *args):
    return subprocess.run(["git", *args], cwd=root, capture_output=True, text=True, timeout=60)


def base_replay_manifest(root=ROOT):
    """The manifest at the base commit (CI_BASE_SHA, else the merge base with origin's default branch), or None
    when no base ref resolves or the file did not exist there. A base commit that exists but whose tree or file
    cannot be read is an error, never treated as 'new there'."""
    base = os.environ.get("CI_BASE_SHA", "").strip()
    if not base:
        for ref in ("refs/remotes/origin/HEAD", "refs/remotes/origin/main"):
            merge = _git(root, "merge-base", "HEAD", ref)
            if merge.returncode == 0:
                base = merge.stdout.strip()
                break
    if not base:
        return None
    listed = _git(root, "ls-tree", "-z", "--full-tree", base, "--", MANIFEST_REL)
    if listed.returncode != 0:
        raise RuntimeError(f"cannot read the tree of the base commit {base}: {listed.stderr.strip()}")
    if not any(entry.partition("\t")[2] == MANIFEST_REL for entry in listed.stdout.split("\0")):
        return None
    shown = _git(root, "show", f"{base}:{MANIFEST_REL}")
    if shown.returncode != 0:
        raise RuntimeError(f"cannot read {base}:{MANIFEST_REL}: {shown.stderr.strip()}")
    return json.loads(shown.stdout)


class ChatTimelineFixtureTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.schema = json.loads(SCHEMA_PATH.read_text(encoding="utf-8"))
        cls.document = json.loads(CASES_PATH.read_text(encoding="utf-8"))
        cls.manifest = json.loads(MANIFEST_PATH.read_text(encoding="utf-8"))
        cls.validator = ext.Validator({SCHEMA_PATH.name: cls.schema})
        cls.cases = {case["name"]: case for case in cls.document["cases"]}

    def test_files_exist(self):
        self.assertTrue(README_PATH.is_file())
        self.assertTrue(SCHEMA_PATH.is_file())
        self.assertTrue(CASES_PATH.is_file())
        self.assertTrue(MANIFEST_PATH.is_file())

    def test_document_matches_schema(self):
        errors = self.validator.errors(self.schema, self.document, SCHEMA_PATH.name)
        self.assertEqual(errors, [])

    def test_all_thirteen_scenarios_present_once(self):
        names = [case["name"] for case in self.document["cases"]]
        for required in ORIGINAL_REQUIRED_CASES:
            self.assertEqual(names.count(required), 1, f"missing original scenario {required}")
        self.assertEqual(len(set(names)), len(names))

    def test_all_required_scenarios_present_once(self):
        names = [case["name"] for case in self.document["cases"]]
        self.assertEqual(len(names), len(ALL_REQUIRED_CASES))
        self.assertEqual(sorted(names), sorted(ALL_REQUIRED_CASES))
        self.assertEqual(len(set(names)), len(names))

    def test_expected_keys_are_held_checkpoints_and_final_fields(self):
        for case in self.document["cases"]:
            expected = case["expected"]
            checkpoint_names = {event["checkpoint"] for event in case["events"] if "checkpoint" in event}
            held_keys = {key for key in expected if key.startswith(HELD_KEY)}
            window_keys = {key for key in expected if key.startswith(WINDOW_KEY)}
            deferred_keys = {key for key in expected if key.startswith(DEFERRED_KEY)}
            self.assertTrue(held_keys, f"{case['name']}: expected needs at least one held_after_* key")
            self.assertEqual(set(expected), held_keys | window_keys | deferred_keys | {"final_order", "forbidden_before"})
            self.assertEqual({key[len(HELD_KEY):] for key in held_keys}, checkpoint_names)
            self.assertTrue({key[len(WINDOW_KEY):] for key in window_keys} <= checkpoint_names)
            self.assertTrue({key[len(DEFERRED_KEY):] for key in deferred_keys} <= checkpoint_names)
            self.assertTrue(expected["forbidden_before"],
                            f"{case['name']}: forbidden_before must be non-empty")

    def collect_case_mismatches(self, case):
        mismatches = []
        state, errors, checkpoints = simulate(case)
        mismatches.extend(errors)
        expected = case["expected"]
        for key, value in expected.items():
            if key.startswith(HELD_KEY):
                checkpoint = key[len(HELD_KEY):]
                if checkpoint not in checkpoints:
                    mismatches.append(f"{case['name']}: missing checkpoint {checkpoint}")
                elif sorted(value) != checkpoints[checkpoint]:
                    mismatches.append(
                        f"{case['name']}: held_after_{checkpoint} expected {sorted(value)} got {checkpoints[checkpoint]}"
                    )
            elif key.startswith(WINDOW_KEY):
                checkpoint = key[len(WINDOW_KEY):]
                if checkpoint not in state.checkpoint_windows:
                    mismatches.append(f"{case['name']}: missing window checkpoint {checkpoint}")
                elif sorted(value) != state.checkpoint_windows[checkpoint]:
                    mismatches.append(
                        f"{case['name']}: window_after_{checkpoint} expected {sorted(value)} "
                        f"got {state.checkpoint_windows[checkpoint]}"
                    )
            elif key.startswith(DEFERRED_KEY):
                checkpoint = key[len(DEFERRED_KEY):]
                if checkpoint not in state.checkpoint_deferred:
                    mismatches.append(f"{case['name']}: missing deferred checkpoint {checkpoint}")
                elif sorted(value) != state.checkpoint_deferred[checkpoint]:
                    mismatches.append(
                        f"{case['name']}: deferred_after_{checkpoint} expected {sorted(value)} "
                        f"got {state.checkpoint_deferred[checkpoint]}"
                    )
        final_order = state.rendered()
        if final_order != expected["final_order"]:
            mismatches.append(f"{case['name']}: final_order expected {expected['final_order']} got {final_order}")
        if len(final_order) != len(set(final_order)):
            mismatches.append(f"{case['name']}: duplicate inline ids {final_order}")
        for pair in expected["forbidden_before"]:
            first, second = pair
            if first not in final_order:
                mismatches.append(f"{case['name']}: forbidden_before {pair} first missing")
            elif second not in final_order:
                mismatches.append(f"{case['name']}: forbidden_before {pair} second missing")
            elif final_order.index(first) <= final_order.index(second):
                mismatches.append(f"{case['name']}: forbidden_before {pair} violated in {final_order}")
        return mismatches

    def test_every_case_replays_to_expected_contract(self):
        for case in self.document["cases"]:
            with self.subTest(case=case["name"]):
                self.assertEqual(self.collect_case_mismatches(case), [])

    def test_tamper_probes_reject_wrong_expectations_and_coordinate_bugs(self):
        rewind_case = self.cases["branch_rewind_unknown_anchor_older_card_promotes"]
        tampered = json.loads(json.dumps(rewind_case))
        tampered["expected"]["final_order"] = [
            entry for entry in tampered["expected"]["final_order"] if not entry.startswith("c")
        ]
        self.assertTrue(self.collect_case_mismatches(tampered))
        tampered_held = json.loads(json.dumps(rewind_case))
        non_empty_held_key = next(
            key for key, value in tampered_held["expected"].items()
            if key.startswith(HELD_KEY) and value
        )
        tampered_held["expected"][non_empty_held_key] = []
        self.assertTrue(self.collect_case_mismatches(tampered_held))
        trim_case = self.cases["branch_rewind_leading_slice_trim_bounded_anchor_window"]
        tampered_window = json.loads(json.dumps(trim_case))
        window_key = next(key for key in tampered_window["expected"] if key.startswith(WINDOW_KEY))
        tampered_window["expected"][window_key] = ["u-bogus"]
        self.assertTrue(self.collect_case_mismatches(tampered_window))
        truncated_case = self.cases["branch_rewind_truncated_retraction_turns_fail_closed"]
        tampered_deferred = json.loads(json.dumps(truncated_case))
        deferred_key = "deferred_after_after_stale_pending"
        tampered_deferred["expected"][deferred_key] = ["c-alive"]
        self.assertTrue(self.collect_case_mismatches(tampered_deferred))
        tampered_stale = json.loads(json.dumps(truncated_case))
        tampered_stale["expected"]["held_after_after_stale_pending"] = ["c-alive"]
        self.assertTrue(self.collect_case_mismatches(tampered_stale))
        chained_case = self.cases["branch_rewind_chained_stale_surviving_proof_fails_closed"]
        tampered_chained_deferred = json.loads(json.dumps(chained_case))
        tampered_chained_deferred["expected"]["deferred_after_after_stale_pending"] = []
        self.assertTrue(self.collect_case_mismatches(tampered_chained_deferred))
        tampered_chained_held = json.loads(json.dumps(chained_case))
        tampered_chained_held["expected"]["held_after_after_older_page"] = ["c-older", "c-stale-turn", "c-survivor"]
        self.assertTrue(self.collect_case_mismatches(tampered_chained_held))
        # The reference verdict never compares a card's independent feed causal_seq with transcript to_turn: a high
        # feed counter on an unknown older-history anchor defers instead of retiring.
        older_card = _card("c-feed-high", 999, "u1", 2000, 2)
        rewind_context = {
            "to_turn": 1,
            "anchor_causal_seqs": {"u2": 2},
            "visible_item_ids": ["u2"],
            "removed_item_ids": {"u2"},
            "removed_turn_ids": {"u2"},
            "retired_card_ids": set(),
            "visible_transcript_min_seq": None,
            "earlier_history_pending": True,
            "replacement_cards": [],
        }
        state = State(_case("tamper_verdict_probe", []))
        self.assertEqual(state.rewind_verdict(older_card, rewind_context), "defer")
        retracted_card = _card("c-retracted", 1, "u2", 2000, 2)
        self.assertEqual(state.rewind_verdict(retracted_card, rewind_context), "retire")
        # Truncated retraction evidence must fail closed for unproven turn-only cards: never default to keep.
        truncated_context = dict(rewind_context)
        truncated_context.update({
            "removed_turn_ids_truncated": True,
            "earlier_history_pending": True,
            "surviving_turn_ids": {"u-alive"},
        })
        unknown_turn_card = dict(_card("c-turn-unknown", 1, None, 2000, 2), turn_id="u-unknown")
        alive_turn_card = dict(_card("c-turn-alive", 1, None, 2000, 2), turn_id="u-alive")
        self.assertEqual(state.rewind_verdict(unknown_turn_card, truncated_context), "defer")
        self.assertEqual(state.rewind_verdict(alive_turn_card, truncated_context), "keep")
        truncated_context["earlier_history_pending"] = False
        self.assertEqual(state.rewind_verdict(unknown_turn_card, truncated_context), "retire")
        # Altering the capture window bound beyond the case limit is caught by the bounded-window invariant.
        oversized = _case(
            "tamper_window_bound_probe",
            [{"type": "render_timeline", "checkpoint": "after_events"}],
        )
        oversized["anchor_window_limit"] = 1
        oversized_state = State(oversized)
        oversized_state.rewind = {
            "to_turn": 1,
            "anchor_causal_seqs": {},
            "visible_item_ids": ["u1", "u2"],
            "removed_item_ids": set(),
            "removed_turn_ids": set(),
            "retired_card_ids": set(),
            "visible_transcript_min_seq": None,
            "earlier_history_pending": False,
            "replacement_cards": [],
        }
        probe_errors = []
        check_state_invariants(oversized_state, oversized_state.rendered(), set(), probe_errors, "tamper")
        self.assertTrue(any("exceeds bound" in error for error in probe_errors), probe_errors)

    def test_card_without_item_and_turn_is_kept_when_retraction_evidence_was_cut(self) -> None:
        state = State(_case("free_card_verdict_probe", []))
        free_card = _card("c-free", 5, None, 2000, 2)
        for flag in ("removed_item_ids_truncated", "removed_turn_ids_truncated", "retired_card_ids_truncated"):
            for pending in (True, False):
                context = {
                    "to_turn": 1,
                    "anchor_causal_seqs": {"u1": 1, "u2": 2},
                    "visible_item_ids": ["u1"],
                    "removed_item_ids": {"u2"},
                    "removed_turn_ids": {"u2"},
                    "retired_card_ids": set(),
                    "surviving_turn_ids": {"u1"},
                    "visible_transcript_min_seq": None,
                    "earlier_history_pending": pending,
                    "replacement_cards": [],
                    flag: True,
                }
                with self.subTest(flag=flag, pending=pending):
                    self.assertEqual(state.rewind_verdict(free_card, context), "keep")
                    unknown_turn_card = dict(free_card, turn_id="u9")
                    self.assertEqual(state.rewind_verdict(unknown_turn_card, context), "defer" if pending else "retire")

    def test_clock_skew_cases_actually_differ_from_wall_clock(self):
        for name in sorted(SKEW_CASES):
            case = self.cases[name]
            self.assertNotEqual(case["hub"]["clock_skew"], "none")
            state, errors, _checkpoints = simulate(case)
            self.assertEqual(errors, [])
            self.assertNotEqual(state.wall_clock_rendered(), case["expected"]["final_order"],
                                f"{name}: fixture must exercise causal ordering against wall-clock skew")

    def test_untimed_entries_are_unknown_never_epoch(self):
        case = self.cases["untimed_user_and_feed_item_no_epoch"]
        entries = []
        for event in case["events"]:
            for key in ("card", "item", "bubble"):
                if key in event:
                    entries.append(event[key])
            for key in ("items", "cards"):
                entries.extend(event.get(key, []))
        invalid = [entry for entry in entries
                   if entry.get("at_ns") in (0, None) or entry.get("at_ms") in (0, None)]
        self.assertTrue(invalid, "untimed fixture must carry invalid or missing timestamps")
        for entry in entries:
            ns, ms = entry.get("at_ns"), entry.get("at_ms")
            if ns in (0, None) and ms in (0, None):
                self.assertEqual(time_key(entry), (1, 0), f"{entry['id']} must be Unknown")
            elif ns in (0, None):
                self.assertEqual(time_key(entry), (0, ms * 1_000_000))
        state, errors, _checkpoints = simulate(case)
        self.assertEqual(errors, [])
        self.assertEqual(state.rendered(), ["u1", "f1", "f2"])

    def test_legacy_hub_fallback_and_out_of_band_separation(self):
        case = self.cases["legacy_hub_no_causal_fields_and_dock_separation"]
        self.assertFalse(case["hub"]["causal_fields"])
        out_of_band = case["initial"]["out_of_band"]
        surfaces = {entry["surface"] for entry in out_of_band}
        self.assertEqual(surfaces, {"dock", "tray", "decision", "plan"})
        out_of_band_ids = {entry["id"] for entry in out_of_band}
        self.assertTrue({"dock-only-1", "tray-only-1"} <= out_of_band_ids)
        state, errors, _checkpoints = simulate(case)
        self.assertEqual(errors, [])
        final_order = case["expected"]["final_order"]
        self.assertEqual(state.rendered(), final_order)
        self.assertEqual(state.wall_clock_rendered(), final_order)
        self.assertTrue(case["expected"]["forbidden_before"])
        for entry in out_of_band:
            self.assertLessEqual(final_order.count(entry["id"]), 1,
                                 f"out-of-band {entry['surface']}:{entry['id']} must not add an inline position")
            if entry["id"] in ("dock-only-1", "tray-only-1") or entry["surface"] in ("decision", "plan"):
                self.assertNotIn(entry["id"], final_order)
        before = state.checkpoint_rendered["before_f1_delivery"]
        after = state.checkpoint_rendered["after_f1_delivery"]
        self.assertNotIn("f1", before, "f1 must not be inline before deliver_ws_feed(f1)")
        self.assertEqual(after.count("f1"), 1, "f1 must be inline exactly once after delivery")
        self.assertEqual(final_order.count("f1"), 1)
        self.assertEqual(state.held_ids(), set())

    def test_optimistic_echo_reconciles_one_to_one(self):
        case = self.cases["optimistic_send_then_echo"]
        state, errors, _checkpoints = simulate(case)
        self.assertEqual(errors, [])
        final_order = case["expected"]["final_order"]
        self.assertEqual(state.rendered(), final_order)
        self.assertNotIn("opt:u2", final_order)
        self.assertEqual(final_order.count("u2"), 1)

    def test_clear_floor_and_branch_rewind_replacements(self):
        clear_case = self.cases["clear_floor_drops_older_cards"]
        state, errors, _checkpoints = simulate(clear_case)
        self.assertEqual(errors, [])
        for old in ("u1", "a1", "f1"):
            self.assertNotIn(old, state.rendered())
        self.assertEqual(state.rendered(), ["u2", "f2"])
        rewind_case = self.cases["branch_rewind_atomic_replacement"]
        state, errors, _checkpoints = simulate(rewind_case)
        self.assertEqual(errors, [])
        self.assertTrue(state.rewritten)
        self.assertNotIn("u2", state.rendered())
        self.assertNotIn("f2", state.rendered())
        self.assertEqual(state.rendered(), ["u1", "f1", "u2b", "f2b"])

    def test_anchored_card_inherits_anchor_effective_causal_seq(self):
        self.assertEqual(effective_causal_seq({"turn": 1, "causal_seq": 41}), 41)
        self.assertEqual(effective_causal_seq({"turn": 2, "causal_seq": None}), 2)
        self.assertEqual(effective_causal_seq({"turn": 3, "causal_seq": 0}), 3)
        case = _case("anchored_card_effective_causal_seq", [
            {"type": "node_emits_user_item", "item": _item("u1", "user", 1, 41, 1000, 1)},
            {"type": "deliver_ws_item", "id": "u1"},
            {"type": "node_emits_user_item", "item": _item("u2", "user", 2, 42, 4000, 4)},
            {"type": "deliver_ws_item", "id": "u2"},
            {"type": "hub_emits_feed", "card": _card("f1", None, "u1", 2000, 2)},
            {"type": "deliver_ws_feed", "id": "f1"},
            {"type": "resolve_anchor", "id": "f1"},
            {"type": "render_timeline", "checkpoint": "after_events"},
        ])
        state, errors, _checkpoints = simulate(case)
        self.assertEqual(errors, [])
        self.assertEqual(state.anchor_causal_seq(state.received["f1"]), 41)
        self.assertEqual(state.card_causal_seq(state.received["f1"]), 41)
        self.assertEqual(state.rendered(), ["u1", "f1", "u2"])

    def test_clear_floor_clips_by_effective_causal_seq_both_directions(self):
        kept_case = _case("clear_floor_retains_high_effective_seq", [
            {"type": "node_emits_user_item", "item": _item("u1", "user", 1, 10, 1000, 1)},
            {"type": "deliver_ws_item", "id": "u1"},
            {"type": "hub_emits_feed", "card": _card("f1", 1, "u1", 2000, 2)},
            {"type": "deliver_ws_feed", "id": "f1"},
            {"type": "resolve_anchor", "id": "f1"},
            {"type": "deliver_optimistic_bubble",
             "bubble": _bubble("opt:u9", "u9_echo", 1, 10, 1500, 1)},
            {"type": "user_send_accepted", "id": "u9_echo"},
            {"type": "clear_floor", "seq": 5, "checkpoint": "after_clear"},
            {"type": "render_timeline", "checkpoint": "after_events"},
        ])
        state, errors, _checkpoints = simulate(kept_case)
        self.assertEqual(errors, [])
        self.assertIn("u1", state.transcript)
        self.assertIn("f1", state.received)
        self.assertIn("f1", state.resolved)
        self.assertIn("opt:u9", state.optimistic)
        self.assertEqual(state.accepted, {"u9_echo"})
        self.assertEqual(state.rendered(), ["u1", "opt:u9", "f1"])

        seeded_case = _case(
            "initial_clear_floor_retains_high_effective_seq",
            [{"type": "render_timeline", "checkpoint": "after_events"}],
            initial=_initial(
                transcript=[_item("u1", "user", 1, 10, 1000, 1)],
                feed=[_card("f1", 1, "u1", 2000, 2)],
                resolved=["f1"],
                clear_floor=5,
            ),
        )
        state, errors, _checkpoints = simulate(seeded_case)
        self.assertEqual(errors, [])
        self.assertEqual(state.rendered(), ["u1", "f1"])

        dropped_case = _case("clear_floor_drops_low_effective_seq", [
            {"type": "node_emits_user_item", "item": _item("u_exact", "user", 2, 1, 2000, 2)},
            {"type": "deliver_ws_item", "id": "u_exact"},
            {"type": "hub_emits_feed", "card": _card("f_exact", None, "u_exact", 2500, 3)},
            {"type": "deliver_ws_feed", "id": "f_exact"},
            {"type": "resolve_anchor", "id": "f_exact"},
            {"type": "deliver_optimistic_bubble",
             "bubble": _bubble("opt:u_exact", "u_exact_echo", 2, 1, 2100, 2)},
            {"type": "node_emits_user_item", "item": _item("u_high_turn", "user", 6, 1, 3000, 3)},
            {"type": "deliver_ws_item", "id": "u_high_turn"},
            {"type": "hub_emits_feed", "card": _card("f_high_turn", None, "u_high_turn", 3500, 4)},
            {"type": "deliver_ws_feed", "id": "f_high_turn"},
            {"type": "resolve_anchor", "id": "f_high_turn"},
            {"type": "deliver_optimistic_bubble",
             "bubble": _bubble("opt:u_high_turn", "u_high_echo", 6, 1, 3100, 3)},
            {"type": "clear_floor", "seq": 5, "checkpoint": "after_clear"},
            {"type": "render_timeline", "checkpoint": "after_events"},
        ])
        state, errors, _checkpoints = simulate(dropped_case)
        self.assertEqual(errors, [])
        for dropped in ("u_exact", "u_high_turn"):
            self.assertNotIn(dropped, state.transcript)
        for dropped in ("f_exact", "f_high_turn"):
            self.assertNotIn(dropped, state.received)
            self.assertNotIn(dropped, state.resolved)
        for dropped in ("opt:u_exact", "opt:u_high_turn"):
            self.assertNotIn(dropped, state.optimistic)
        self.assertEqual(state.rendered(), [])

    def test_clear_floor_drops_resolved_card_with_clipped_anchor_before_fallback(self):
        case = _case("clear_floor_clips_anchor_before_card_fallback", [
            {"type": "node_emits_user_item", "item": _item("u1", "user", 1, 1, 1000, 1)},
            {"type": "deliver_ws_item", "id": "u1"},
            {"type": "hub_emits_feed", "card": _card("f1", 41, "u1", 2000, 2)},
            {"type": "deliver_ws_feed", "id": "f1"},
            {"type": "resolve_anchor", "id": "f1"},
            {"type": "render_timeline", "checkpoint": "before_clear"},
            {"type": "clear_floor", "seq": 5, "checkpoint": "after_clear"},
            {"type": "render_timeline", "checkpoint": "after_events"},
        ])
        state, errors, _checkpoints = simulate(case)
        self.assertEqual(errors, [])
        self.assertEqual(state.checkpoint_rendered["before_clear"], ["u1", "f1"])
        self.assertNotIn("u1", state.transcript)
        self.assertNotIn("f1", state.received)
        self.assertNotIn("f1", state.resolved)
        self.assertNotIn("f1", state.rendered())
        self.assertEqual(state.resolved, set())
        self.assertEqual(state.rendered(), [])

    def test_clear_floor_and_branch_rewind_prune_accepted_optimistic_sends(self):
        clear_case = _case("clear_floor_prunes_accepted_optimistic_send", [
            {"type": "deliver_optimistic_bubble",
             "bubble": _bubble("opt:u_low", "u_low", 2, 1, 2000, 2)},
            {"type": "user_send_accepted", "id": "u_low"},
            {"type": "clear_floor", "seq": 5, "checkpoint": "after_clear"},
            {"type": "render_timeline", "checkpoint": "after_events"},
        ])
        state, errors, _checkpoints = simulate(clear_case)
        self.assertEqual(errors, [])
        self.assertEqual(state.optimistic, {})
        self.assertEqual(state.accepted, set())
        self.assertEqual(state.rendered(), [])

        clear_echo_case = _case("clear_floor_rejects_late_echo_after_pruned_optimistic", [
            {"type": "deliver_optimistic_bubble",
             "bubble": _bubble("opt:u_low", "u_low", 2, 1, 2000, 2)},
            {"type": "user_send_accepted", "id": "u_low"},
            {"type": "clear_floor", "seq": 5},
            {"type": "echo_user_item", "item": _item("u_low", "user", 6, 6, 6000, 6)},
            {"type": "render_timeline", "checkpoint": "after_events"},
        ])
        state, errors, _checkpoints = simulate(clear_echo_case)
        self.assertEqual(len(errors), 1, errors)
        self.assertTrue(any("arrived before user_send_accepted" in error for error in errors), errors)

        rewind_case = _case("branch_rewind_prunes_accepted_optimistic_send", [
            {"type": "deliver_optimistic_bubble",
             "bubble": _bubble("opt:u2", "u2", 2, 2, 4000, 4)},
            {"type": "user_send_accepted", "id": "u2"},
            {
                "type": "branch_rewind",
                "to_turn": 1,
                "replacement": {"items": [], "cards": []},
                "checkpoint": "after_rewind",
            },
            {"type": "render_timeline", "checkpoint": "after_events"},
        ])
        state, errors, _checkpoints = simulate(rewind_case)
        self.assertEqual(errors, [])
        self.assertEqual(state.optimistic, {})
        self.assertEqual(state.accepted, set())
        self.assertEqual(state.rendered(), [])

        rewind_echo_case = _case("branch_rewind_rejects_late_echo_after_pruned_optimistic", [
            {"type": "deliver_optimistic_bubble",
             "bubble": _bubble("opt:u2", "u2", 2, 2, 4000, 4)},
            {"type": "user_send_accepted", "id": "u2"},
            {
                "type": "branch_rewind",
                "to_turn": 1,
                "replacement": {"items": [], "cards": []},
            },
            {"type": "echo_user_item", "item": _item("u2", "user", 2, 2, 4100, 4)},
            {"type": "render_timeline", "checkpoint": "after_events"},
        ])
        state, errors, _checkpoints = simulate(rewind_echo_case)
        self.assertEqual(len(errors), 1, errors)
        self.assertTrue(any("arrived before user_send_accepted" in error for error in errors), errors)

    def test_branch_rewind_prunes_logs_for_non_resume_catch_up(self):
        case = _case("branch_rewind_prunes_catch_up_logs", [
            {"type": "node_emits_user_item", "item": _item("u1", "user", 1, 1, 1000, 1)},
            {"type": "deliver_ws_item", "id": "u1"},
            {"type": "hub_emits_feed", "card": _card("f1", 1, "u1", 2000, 2)},
            {"type": "deliver_ws_feed", "id": "f1"},
            {"type": "resolve_anchor", "id": "f1"},
            {"type": "node_emits_user_item", "item": _item("u2", "user", 2, 2, 4000, 4)},
            {"type": "deliver_ws_item", "id": "u2"},
            {"type": "hub_emits_feed", "card": _card("f2", 2, "u2", 3000, 3)},
            {"type": "deliver_ws_feed", "id": "f2"},
            {"type": "resolve_anchor", "id": "f2"},
            {"type": "disconnect"},
            {"type": "node_emits_user_item", "item": _item("u3", "user", 3, 3, 5000, 5)},
            {"type": "hub_emits_feed", "card": _card("f3", 3, "u3", 5500, 5)},
            {"type": "hub_emits_feed", "card": _card("f4", 4, "u3", 6000, 6)},
            {"type": "reconnect"},
            {
                "type": "branch_rewind",
                "to_turn": 1,
                "replacement": {
                    "items": [_item("u2b", "user", 2, 2, 4100, 4)],
                    "cards": [_card("f2b", 2, "u2b", 4200, 4)],
                },
                "checkpoint": "after_rewind",
            },
            {"type": "disconnect"},
            {"type": "reconnect"},
            {"type": "catch_up_feed", "ids": ["f1", "f2b"], "checkpoint": "after_catch_up_feed"},
            {"type": "catch_up_items", "ids": ["u1", "u2b"], "checkpoint": "after_catch_up_items"},
            {"type": "render_timeline", "checkpoint": "after_events"},
        ])
        state, errors, checkpoints = simulate(case)
        self.assertEqual(errors, [])
        self.assertEqual(sorted(state.node_log), ["u1", "u2b"])
        self.assertEqual(sorted(state.hub_log), ["f1", "f2b"])
        self.assertEqual(state.missed_items, set())
        self.assertEqual(state.missed_feed, set())
        for retracted in ("u2", "u3", "f2", "f3", "f4"):
            self.assertNotIn(retracted, state.rendered())
            self.assertNotIn(retracted, state.transcript)
            self.assertNotIn(retracted, state.received)
            self.assertNotIn(retracted, state.hub_log)
            self.assertNotIn(retracted, state.node_log)
        self.assertEqual(state.rendered(), ["u1", "f1", "u2b", "f2b"])
        self.assertEqual(checkpoints["after_rewind"], [])

    def test_branch_rewind_replacement_reused_settled_card_resolves_once(self):
        case = _case("branch_rewind_reused_settled_card", [
            {"type": "node_emits_user_item", "item": _item("u1", "user", 1, 1, 1000, 1)},
            {"type": "deliver_ws_item", "id": "u1"},
            {"type": "hub_emits_feed", "card": _card("f1", None, "u_missing", 2000, 2)},
            {"type": "deliver_ws_feed", "id": "f1"},
            {"type": "settle_fallback", "id": "f1", "checkpoint": "settled"},
            {
                "type": "branch_rewind",
                "to_turn": 1,
                "replacement": {
                    "items": [],
                    "cards": [_card("f1", 1, "u1", 2100, 2)],
                },
                "checkpoint": "after_rewind",
            },
            {"type": "render_timeline", "checkpoint": "after_events"},
        ])
        state, errors, _checkpoints = simulate(case)
        self.assertEqual(errors, [])
        self.assertEqual(state.resolved, {"f1"})
        self.assertEqual(state.settled, set())
        self.assertTrue(state.resolved.isdisjoint(state.settled))
        self.assertEqual(state.rendered(), ["u1", "f1"])
        self.assertEqual(state.rendered().count("f1"), 1)

    def test_branch_rewind_replacement_reused_resolved_card_missing_anchor_held(self):
        case = _case("branch_rewind_reused_resolved_card_missing_anchor", [
            {"type": "node_emits_user_item", "item": _item("u1", "user", 1, 1, 1000, 1)},
            {"type": "deliver_ws_item", "id": "u1"},
            {"type": "hub_emits_feed", "card": _card("f1", 1, "u1", 2000, 2)},
            {"type": "deliver_ws_feed", "id": "f1"},
            {"type": "resolve_anchor", "id": "f1", "checkpoint": "resolved"},
            {
                "type": "branch_rewind",
                "to_turn": 1,
                "replacement": {
                    "items": [],
                    "cards": [_card("f1", 1, "u_missing", 2100, 2)],
                },
                "checkpoint": "after_rewind",
            },
            {"type": "render_timeline", "checkpoint": "after_events"},
        ])
        state, errors, checkpoints = simulate(case)
        self.assertEqual(errors, [])
        self.assertEqual(state.resolved, set())
        self.assertEqual(state.settled, set())
        self.assertEqual(state.held_ids(), {"f1"})
        self.assertEqual(state.rendered(), ["u1"])
        self.assertNotIn("f1", state.rendered())
        self.assertEqual(checkpoints["after_rewind"], ["f1"])

    def test_branch_rewind_replacement_below_clear_floor_resets_prior_state(self):
        case = _case("branch_rewind_replacement_below_clear_floor", [
            {"type": "node_emits_user_item", "item": _item("u1", "user", 1, 10, 1000, 1)},
            {"type": "deliver_ws_item", "id": "u1"},
            {"type": "hub_emits_feed", "card": _card("f1", None, "u1", 2000, 2)},
            {"type": "deliver_ws_feed", "id": "f1"},
            {"type": "resolve_anchor", "id": "f1"},
            {"type": "clear_floor", "seq": 5, "checkpoint": "after_clear"},
            {
                "type": "branch_rewind",
                "to_turn": 10,
                "replacement": {
                    "items": [],
                    "cards": [_card("f1", 1, "u_missing", 2100, 2)],
                },
                "checkpoint": "after_rewind",
            },
            {"type": "render_timeline", "checkpoint": "after_events"},
        ])
        state, errors, checkpoints = simulate(case)
        self.assertEqual(errors, [])
        self.assertEqual(state.resolved, set())
        self.assertEqual(state.settled, set())
        self.assertNotIn("f1", state.received)
        self.assertIn("f1", state.hub_log)
        self.assertEqual(state.hub_log["f1"]["causal_seq"], 1)
        self.assertEqual(state.rendered(), ["u1"])
        self.assertEqual(checkpoints["after_rewind"], [])

    def test_replay_manifest_holds_and_coverage_only_goes_up(self):
        self.assertEqual(validate_replay_manifest(self.manifest), [])
        self.assertEqual(coverage_problems(self.manifest, base_replay_manifest()), [])

    def test_replay_manifest_separates_server_formal_trace_from_client_lanes(self):
        self.assertEqual(set(self.manifest["lanes"]), {"web", "apple", "android", "harmony"})
        self.assertNotIn("server", self.manifest["lanes"])
        self.assertEqual(self.manifest["lanes"]["web"], {
            "status": "covered",
            "test": "web/src/lib/chat-timeline-u7.contract.test.ts",
        })
        self.assertEqual(self.manifest["lanes"]["apple"], {
            "status": "covered",
            "test": "apple/Packages/PersonaKit/Tests/PersonaKitTests/ChatTimelineU7ContractTests.swift",
        })
        for lane in ("android", "harmony"):
            self.assertEqual(self.manifest["lanes"][lane]["status"], "pending")
            self.assertEqual(self.manifest["lanes"][lane]["tracking"], "#40625")
            self.assertTrue(self.manifest["lanes"][lane]["reason"].strip())
        self.assertEqual(self.manifest["server_formal_trace"], {
            "test": "server/internal/assistant/feedwindow/formal_trace_test.go",
            "model": "spec/formal/ux/chat-timeline/ChatTimelineU7.tla",
        })

    def test_tamper_replay_manifest_is_rejected(self):
        def mutated(change):
            manifest = json.loads(json.dumps(self.manifest))
            change(manifest)
            return validate_replay_manifest(manifest)

        errors = mutated(lambda m: m["lanes"].pop("web"))
        self.assertTrue(any("missing lanes" in error for error in errors), errors)
        errors = mutated(lambda m: m["lanes"].update(desktop={"status": "pending", "reason": "x", "tracking": "#1"}))
        self.assertTrue(any("unknown lanes" in error for error in errors), errors)
        errors = mutated(lambda m: m["lanes"].update(
            server={"status": "covered", "test": "server/internal/assistant/feedwindow/formal_trace_test.go"}))
        self.assertTrue(any("unknown lanes" in error for error in errors), errors)
        errors = mutated(lambda m: m["lanes"]["web"].update(test="web/src/lib/missing.test.ts"))
        self.assertTrue(any("does not exist" in error for error in errors), errors)
        errors = mutated(lambda m: m["lanes"]["web"].update(test="scripts/test/test_core_paths.py"))
        self.assertTrue(any("does not reference chat-timeline/cases.json" in error for error in errors), errors)
        errors = mutated(lambda m: m["lanes"]["web"].update(test="../outside.test.ts"))
        self.assertTrue(any("repository-relative" in error for error in errors), errors)
        errors = mutated(lambda m: m["lanes"]["web"].update(reason="extra"))
        self.assertTrue(any("only status and test" in error for error in errors), errors)
        errors = mutated(lambda m: m["lanes"]["android"].pop("tracking"))
        self.assertTrue(any("tracking" in error for error in errors), errors)
        errors = mutated(lambda m: m["lanes"]["apple"].update(status="unknown"))
        self.assertTrue(any("covered or pending" in error for error in errors), errors)
        errors = mutated(lambda m: m.update(extra=1))
        self.assertTrue(any("version, lanes and server_formal_trace" in error for error in errors), errors)
        errors = mutated(lambda m: m.pop("server_formal_trace"))
        self.assertTrue(any("server_formal_trace must be an object" in error for error in errors), errors)
        errors = mutated(lambda m: m["server_formal_trace"].update(extra="x"))
        self.assertTrue(any("only test and model" in error for error in errors), errors)
        errors = mutated(lambda m: m["server_formal_trace"].update(
            test="server/internal/assistant/feedwindow/missing_test.go"))
        self.assertTrue(any("server_formal_trace test" in error and "does not exist" in error for error in errors),
                        errors)
        errors = mutated(lambda m: m["server_formal_trace"].update(model="/abs/ChatTimelineU7.tla"))
        self.assertTrue(any("server_formal_trace model" in error and "repository-relative" in error
                            for error in errors), errors)
        errors = mutated(lambda m: m["server_formal_trace"].update(
            test="web/src/lib/chat-timeline-u7.contract.test.ts"))
        self.assertTrue(any("does not reference ChatTimelineU7.tla" in error for error in errors), errors)
        errors = mutated(lambda m: m["server_formal_trace"].update(
            model="spec/fixtures/chat-timeline/missing.tla"))
        self.assertTrue(any("server_formal_trace model" in error and "does not exist" in error for error in errors),
                        errors)

    def test_base_manifest_may_name_a_renamed_or_moved_test_path(self):
        base = json.loads(json.dumps(self.manifest))
        base["lanes"]["web"]["test"] = "web/src/lib/old-chat-timeline-u7.contract.test.ts"
        base["lanes"]["apple"]["test"] = "apple/Old/ChatTimelineU7ContractTests.swift"
        base["server_formal_trace"]["test"] = "server/internal/assistant/feedwindow/old_formal_trace_test.go"
        base["server_formal_trace"]["model"] = "spec/formal/ux/chat-timeline/OldChatTimelineU7.tla"
        self.assertEqual(validate_replay_manifest(base, check_files=False), [])
        self.assertTrue(any("does not exist" in error for error in validate_replay_manifest(base)))
        self.assertEqual(coverage_problems(self.manifest, base), [])

    def test_structurally_invalid_base_manifest_is_reported_with_base_prefix(self):
        for change in (
            lambda m: m["lanes"].pop("web"),
            lambda m: m["lanes"]["web"].update(status="unknown"),
            lambda m: m["lanes"]["web"].update(test="../outside.test.ts"),
            lambda m: m["lanes"]["android"].pop("reason"),
            lambda m: m.update(version=2),
            lambda m: m.pop("server_formal_trace"),
        ):
            base = json.loads(json.dumps(self.manifest))
            change(base)
            errors = coverage_problems(self.manifest, base)
            self.assertTrue(errors and all(error.startswith("base ") for error in errors), errors)

    def test_base_renamed_path_with_head_regression_is_still_blocked(self):
        base = json.loads(json.dumps(self.manifest))
        base["lanes"]["web"]["test"] = "web/src/lib/old-chat-timeline-u7.contract.test.ts"
        head = json.loads(json.dumps(self.manifest))
        head["lanes"]["web"] = {"status": "pending", "reason": "Regressed.", "tracking": "#40625"}
        errors = coverage_problems(head, base)
        self.assertTrue(any("only goes up" in error and "web" in error for error in errors), errors)

    def test_replay_coverage_cannot_regress_against_base(self):
        base = json.loads(json.dumps(self.manifest))
        for lane in ("web", "apple"):
            with self.subTest(lane=lane):
                head = json.loads(json.dumps(self.manifest))
                head["lanes"][lane] = {
                    "status": "pending",
                    "reason": "Regressed.",
                    "tracking": "#40625",
                }
                errors = coverage_problems(head, base)
                self.assertTrue(any("only goes up" in error and lane in error for error in errors), errors)
        bad_base = json.loads(json.dumps(base))
        bad_base["lanes"]["web"] = {"status": "covered"}
        errors = coverage_problems(self.manifest, bad_base)
        self.assertTrue(errors and all(error.startswith("base ") for error in errors), errors)


def compaction_notice(item):
    """What a notice says about a compaction: "command", "idle" (the note), "manual", "auto", or None for other items."""
    text = item.get("text", "")
    if item["kind"] != "notice" or item.get("wake"):
        return None
    if text == "\u538b\u7f29\u4e0a\u4e0b\u6587":  # The hub's text for /compact.
        return "command"
    if text.startswith("Compacted"):
        return "idle" if text.startswith("Compacted while idle") else "auto"
    if "compact" in item or text == "\u5df2\u4ece\u538b\u7f29\u7684\u4e0a\u4e0b\u6587\u7ee7\u7eed":  # The summary's notice.
        return item.get("compact", {}).get("trigger", "auto")
    return None


def late_record(item):
    """A call's result or picture, or the record of a turn's end: it belongs to earlier work, wherever it lands."""
    if item.get("wake"):
        return False
    return item["kind"] in ("tool_result", "turn_duration") or (item["kind"] == "image" and "tool_use_id" in item)


def place_by_time(case):
    """The reference order of one time_placement.json case.

    An exchange opens at a user message, at a wake, at a background fold, at the first work after a boundary, and at the
    first row of a complete transcript. A recap, a model switch and a fold are boundaries. So is a compaction, unless it
    interrupts work of its exchange that the window shows. Every other row is work, also an error or a refusal. A late
    record is neither work nor a boundary. A card stays at the end of its exchange: its anchor's, or the last one open
    when the card was written.
    """
    items = case["items"]
    exchanges = []
    ended, working, started = not case["has_more"], False, False
    for item in items:
        if late_record(item):
            if not exchanges:
                exchanges.append({"at": 0, "items": []})
            exchanges[-1]["items"].append(item)
            continue
        compaction = compaction_notice(item)
        fold = item["kind"] == "fold" and item.get("fold", {}).get("scope") == "background"
        closes = item["kind"] == "recap" or "model_switch" in item or fold
        work = not closes and not compaction
        opens = item["role"] == "user" or item.get("wake") or fold or (ended and work)
        first = not started and not case["has_more"]
        started = True
        if opens or first or not exchanges:
            # A window that opens inside an exchange does not show when that exchange began.
            exchanges.append({"at": item["at_ms"] if opens or first else 0, "items": []})
        if opens or work:
            ended, working = False, True
        if closes or compaction in ("command", "idle", "manual") or (compaction and not working):
            ended, working = True, False
        exchanges[-1]["items"].append(item)
    placed = {index: [] for index in range(-1, len(exchanges))}
    for card in case["cards"]:
        waits = case["has_more"] and card["at_ms"] < items[0]["at_ms"]
        anchor = card.get("after_item_id")
        home = next((n for n, e in enumerate(exchanges) if any(i["id"] == anchor for i in e["items"])), None)
        if home is None and waits:
            continue
        if home is None and anchor is not None:
            if not case["error"] and case["has_more"]:
                continue
            home = max(n for n, e in enumerate(exchanges) if any(i["role"] == "user" for i in e["items"]))
        elif home is None:
            home = max((n for n, e in enumerate(exchanges) if e["at"] <= card["at_ms"]), default=-1)
        placed[home].append(card)
    order = []
    for index in range(-1, len(exchanges)):
        if index >= 0:
            order += [item["id"] for item in exchanges[index]["items"] if item.get("drawn", True)]
        order += [card["id"] for card in sorted(placed[index], key=lambda card: (card["at_ms"], card["id"]))]
    return order


class TimePlacementFixtureTests(unittest.TestCase):
    NAMES = (
        "old_cards_stay_above_later_wakes",
        "complete_window_can_open_inside_an_exchange",
        "work_after_a_recap_starts_an_exchange",
        "a_card_follows_the_reply_of_its_wake",
        "older_cards_wait_for_their_page",
        "an_anchored_card_stays_above_later_wakes",
        "a_failed_turn_does_not_pull_down_unloaded_cards",
        "work_after_a_manual_compaction_starts_an_exchange",
        "work_after_an_idle_compaction_starts_an_exchange",
        "work_after_a_compact_command_starts_an_exchange",
        "an_automatic_compaction_inside_work_starts_none",
        "a_window_can_open_with_a_compaction",
        "a_compaction_inside_a_partial_window_bounds_its_cards",
        "work_after_a_model_switch_starts_an_exchange",
        "a_turn_end_record_starts_none",
        "a_wake_before_the_answer_starts_an_exchange",
        "a_background_fold_is_an_exchange_of_its_own",
        "every_boundary_in_one_window",
        "an_error_notice_alone_starts_an_exchange",
        "a_refusal_alone_starts_an_exchange",
        "a_late_result_starts_none",
        "a_complete_window_can_open_with_a_late_result",
        "a_complete_window_can_open_with_work",
        "a_report_under_its_call_moves_no_row",
        "an_agents_picture_starts_an_exchange",
        "a_failed_day_in_one_window",
    )
    OPTIONAL_ITEM_KEYS = {
        "wake", "text", "compact", "model_switch", "model_refusal", "turn_duration", "fold", "tool_use_id", "image",
        "task", "drawn",
    }
    READERS = (
        "web/src/lib/feed-time-placement.test.ts",
        "apple/Packages/PersonaKit/Tests/PersonaKitTests/ChatTimelineU7PlacementTests.swift",
        "apple/PersonaTests/ChatTimelineU7Tests.swift",
        "harmony/tests/conversation-causality-live.test.mjs",
    )

    @classmethod
    def setUpClass(cls):
        cls.document = json.loads(TIME_PLACEMENT_PATH.read_text(encoding="utf-8"))

    def test_cases_are_well_formed_and_none_is_missing(self):
        self.assertEqual({"version", "cases"}, set(self.document))
        self.assertEqual(1, self.document["version"])
        self.assertEqual(self.NAMES, tuple(case["name"] for case in self.document["cases"]))
        item_keys, card_keys = {"id", "seq", "role", "kind", "at_ms"}, {"id", "causal_seq", "causal_epoch", "at_ms"}
        for case in self.document["cases"]:
            with self.subTest(case=case["name"]):
                self.assertEqual({"name", "description", "has_more", "error", "items", "cards", "expected_order"}, set(case))
                for item in case["items"]:
                    self.assertEqual(item_keys, set(item) - self.OPTIONAL_ITEM_KEYS)
                    self.assertIs(False, item.get("drawn", False))
                for card in case["cards"]:
                    self.assertEqual(card_keys, set(card) - {"after_item_id"})
                self.assertEqual(sorted(i["seq"] for i in case["items"]), [i["seq"] for i in case["items"]])
                self.assertEqual(sorted(i["at_ms"] for i in case["items"]), [i["at_ms"] for i in case["items"]])
                ids = [entry["id"] for entry in case["items"] + case["cards"]]
                self.assertEqual(len(ids), len(set(ids)))

    def test_every_case_replays_to_its_order(self):
        for case in self.document["cases"]:
            with self.subTest(case=case["name"]):
                self.assertEqual(case["expected_order"], place_by_time(case))

    def test_a_card_below_a_later_exchange_is_rejected(self):
        for case in self.document["cases"]:
            wrong = json.loads(json.dumps(case))
            first_card = next(entry for entry in wrong["expected_order"] if entry.startswith("c"))
            wrong["expected_order"].remove(first_card)
            wrong["expected_order"].append(first_card)
            if wrong["expected_order"] != case["expected_order"]:
                with self.subTest(case=case["name"]):
                    self.assertNotEqual(wrong["expected_order"], place_by_time(wrong))

    def test_every_replaying_client_reads_the_shared_file(self):
        for reader in self.READERS:
            with self.subTest(reader=reader):
                self.assertIn("chat-timeline/time_placement.json", (ROOT / reader).read_text(encoding="utf-8"))


class ReplayManifestBaseTests(unittest.TestCase):
    def test_base_replay_manifest_reads_the_file_at_the_base_commit(self):
        with tempfile.TemporaryDirectory() as directory, mock.patch.dict(os.environ, {"CI_BASE_SHA": ""}):
            root = Path(directory)

            def git(*args):
                subprocess.run(
                    ["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", *args],
                    cwd=root, check=True, capture_output=True, timeout=60,
                )

            git("init", "-q")
            path = root / MANIFEST_REL
            path.parent.mkdir(parents=True)
            base = {
                "version": 1,
                "lanes": {
                    "web": {"status": "covered", "test": "web/src/lib/chat-timeline-u7.contract.test.ts"},
                    "apple": {
                        "status": "covered",
                        "test": "apple/Packages/PersonaKit/Tests/PersonaKitTests/ChatTimelineU7ContractTests.swift",
                    },
                    "android": {"status": "pending", "reason": "r", "tracking": "#40625"},
                    "harmony": {"status": "pending", "reason": "r", "tracking": "#40625"},
                },
                "server_formal_trace": {
                    "test": "server/internal/assistant/feedwindow/formal_trace_test.go",
                    "model": "spec/formal/ux/chat-timeline/ChatTimelineU7.tla",
                },
            }
            path.write_text(json.dumps(base) + "\n", encoding="utf-8")
            git("add", ".")
            git("commit", "-q", "-m", "base manifest")
            base_sha = subprocess.run(
                ["git", "rev-parse", "HEAD"], cwd=root, check=True, capture_output=True, text=True,
            ).stdout.strip()
            path.write_text(json.dumps(base, indent=2) + "\n", encoding="utf-8")
            git("add", ".")
            git("commit", "-q", "-m", "reformat")
            os.environ["CI_BASE_SHA"] = base_sha
            self.assertEqual(base, base_replay_manifest(root))
            os.environ["CI_BASE_SHA"] = ""
            self.assertIsNone(base_replay_manifest(root))


if __name__ == "__main__":
    unittest.main(verbosity=2)
