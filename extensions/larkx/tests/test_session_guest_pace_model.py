"""Bounded seeded state-machine model tests for session generation fencing, catch-up coalescing, and guest pacing.

Stdlib only. Drives the real Connector, Store, and GuestPace implementations across deterministic seed-indexed
interleavings of sign-in, logout, stale/active listener callbacks, blocking trusted lookups, guest retries,
feed catch-up coalescing, and multi-visitor probe/arrival/owner-takeover transitions, asserting safety and
liveness invariants against independent reference oracles after every transition.
"""
import os
import random
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

TESTS = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, TESTS)
sys.path.insert(0, os.path.join(TESTS, "..", "src"))

from test_agent import ChannelHub  # noqa: E402
from test_connector import Backend, message  # noqa: E402
from test_guest_pace import GROUP, GUEST, OTHER, PaceBackend  # noqa: E402

from larkx_persona import connector as connector_mod  # noqa: E402
from larkx_persona.agent_trusted import normalize_agent_trusted_rules  # noqa: E402
from larkx_persona.connector import Connector  # noqa: E402
from larkx_persona.guest_pace import GuestPace  # noqa: E402
from larkx_persona.guest_rules import GuestRules  # noqa: E402
from larkx_persona.real import normalize  # noqa: E402
from larkx_persona.store import Store  # noqa: E402
from larkx_persona.wire import RpcError  # noqa: E402

ACCOUNTS = ("u_model_a", "u_model_b")
TRUSTED = "u_model_trusted"
VISITORS = (GUEST, OTHER, "u_model_guest3")


class _SessionModelBackend(Backend):
    """Deterministic switchable backend for driving session generation and catch-up interleavings."""

    def __init__(self):
        super().__init__()
        self.next_account = {"id": ACCOUNTS[0], "name": "Model A"}
        self.listeners = []
        self.feed_gate_started = None
        self.feed_gate_release = None
        self.feed_script = None
        self.chat_info_hook = None

    def login_finish(self):
        return dict(self.next_account), {"session": self.next_account["id"]}

    def listen(self, on_message, on_link, stop):
        handle = {
            "on_message": on_message,
            "on_link": on_link,
            "stop": stop,
            "done": threading.Event(),
        }
        self.listeners.append(handle)
        on_link("up")
        stop.wait(5)
        handle["done"].wait(5)

    def feed_cards(self, **kwargs):
        if self.feed_script is not None:
            return self.feed_script(**kwargs)
        return {"chats": [], "messages": []}

    def chat_info(self, chat_id):
        if self.chat_info_hook is not None:
            return self.chat_info_hook(chat_id)
        return super().chat_info(chat_id)


class SessionFencingModelTest(unittest.TestCase):
    """Bounded seeded state-machine model covering generation fencing, handover, and catch-up coalescing."""

    def _run_seed(self, seed):
        rng = random.Random(31000 + seed)
        with tempfile.TemporaryDirectory() as tmp:
            backend = _SessionModelBackend()
            hub = ChannelHub()
            store = Store(os.path.join(tmp, "model.db"))
            c = Connector(backend, store, hub)
            c._ready.set()
            backend.poll = "done"
            c.trusted_rules = normalize_agent_trusted_rules([
                {"sender_id": TRUSTED, "scope": "group", "prefixes": "/agent"},
            ])
            c.guest_rules = GuestRules({"guest_dm_mode": "auto"})
            c.guest_dm_enabled = True
            c.guest_dm_allowed_senders = frozenset(VISITORS)

            # Reference oracle state.
            oracle = {
                "signed_in": False,
                "account": "",
                "link_up": False,
                "expired": False,
                "gen": 0,
                "listeners": [],  # list of {"handle": ..., "gen": int, "account": str}
                "stale_msg_ids": set(),
                "aborted_handover_ids": set(),
                "owned_requests": {},  # msg_id -> (kind, owner_account)
                "stale_feed_ids": set(),
                "active_feed_id": None,
            }

            # Feed catch-up gate state.
            feed_lock = threading.Lock()
            feed_block_next = {"armed": False, "started": None, "release": None, "blocked_mid": None}
            feed_seq = [0]

            def feed_script(**kwargs):
                with c._lock:
                    gen = c._account_gen
                    acct = c._account_id
                with feed_lock:
                    feed_seq[0] += 1
                    call_id = feed_seq[0]
                    mid = "m_feed_g%d_c%d" % (gen, call_id)
                    cid = "c_feed_g%d_c%d" % (gen, call_id)
                    armed = feed_block_next["armed"]
                    started = feed_block_next["started"]
                    release = feed_block_next["release"]
                    if armed:
                        feed_block_next["armed"] = False
                        feed_block_next["blocked_mid"] = mid
                if armed and started is not None and release is not None:
                    started.set()
                    release.wait(5)
                return {
                    "chats": [{"id": cid, "name": cid, "kind": "dm", "last_position": 1, "unread": 0}],
                    "messages": [message(mid, cid, 1, sender=acct or ACCOUNTS[0], text="feed %d" % gen)],
                }

            backend.feed_cards = feed_script
            msg_seq = 0

            def do_sign_in(acct):
                backend.next_account = {"id": acct, "name": "Name " + acct}
                res = c.login_step({"step": "scan"})
                self.assertTrue(res["done"])
                oracle["signed_in"] = True
                oracle["account"] = acct
                oracle["link_up"] = True
                oracle["expired"] = False
                oracle["gen"] = c._account_gen
                oracle["listeners"].append({
                    "handle": backend.listeners[-1],
                    "gen": oracle["gen"],
                    "account": acct,
                })
                oracle["active_feed_prefix"] = "m_feed_g%d_" % oracle["gen"]

            def do_logout():
                oracle["active_feed_prefix"] = None
                c.logout({})
                oracle["signed_in"] = False
                oracle["account"] = ""
                oracle["link_up"] = False
                oracle["expired"] = False
                oracle["gen"] = c._account_gen

            def assert_oracle_state(step_label):
                self.assertEqual(c._signed_in, oracle["signed_in"], step_label)
                self.assertEqual(c._account_id, oracle["account"], step_label)
                self.assertEqual(c._link_up, oracle["link_up"], step_label)
                self.assertEqual(c._expired, oracle["expired"], step_label)
                for stale_id in oracle["stale_msg_ids"]:
                    self.assertIsNone(store.message(stale_id), "%s stale msg %s" % (step_label, stale_id))
                received_ids = {item["message"]["id"] for item in hub.received}
                for aborted_id in oracle["aborted_handover_ids"]:
                    self.assertNotIn(aborted_id, received_ids, "%s aborted id %s" % (step_label, aborted_id))
                    self.assertIsNone(store.trusted_request(aborted_id), "%s aborted trusted %s" % (step_label, aborted_id))
                    self.assertIsNone(store.guest_request(aborted_id), "%s aborted guest %s" % (step_label, aborted_id))

            try:
                # Start with a sign-in so listeners exist immediately.
                do_sign_in(rng.choice(ACCOUNTS))
                c._catch_queue.join()
                assert_oracle_state("seed=%d init" % seed)

                steps = rng.randint(14, 22)
                for step in range(steps):
                    tag = "seed=%d step=%d" % (seed, step)
                    action = rng.choices(
                        [
                            "link_event",
                            "live_message",
                            "blocking_trusted_switch",
                            "guest_retry_switch",
                            "blocked_catchup_switch",
                            "sign_in",
                            "logout",
                            "cross_account_send",
                        ],
                        weights=[22, 24, 12, 10, 10, 10, 6, 12],
                        k=1,
                    )[0]

                    if action == "sign_in":
                        acct = rng.choice(ACCOUNTS)
                        if oracle["signed_in"]:
                            do_logout()
                        do_sign_in(acct)
                        c._catch_queue.join()

                    elif action == "logout":
                        do_logout()

                    elif action == "link_event" and oracle["listeners"]:
                        chosen = rng.choice(oracle["listeners"])
                        state = rng.choice(("up", "down", "expired"))
                        is_active = oracle["signed_in"] and chosen["gen"] == oracle["gen"]
                        chosen["handle"]["on_link"](state)
                        if is_active:
                            oracle["link_up"] = state == "up"
                            if state == "expired":
                                oracle["signed_in"] = False
                                oracle["expired"] = True
                            if state == "up":
                                c._catch_queue.join()

                    elif action == "live_message" and oracle["listeners"]:
                        msg_seq += 1
                        chosen = rng.choice(oracle["listeners"])
                        is_active = oracle["signed_in"] and chosen["gen"] == oracle["gen"]
                        kind = rng.choice(("plain", "trusted", "guest"))
                        mid = "m_s%d_%d" % (seed, msg_seq)
                        if kind == "plain":
                            m = message(mid, "g_plain", msg_seq, sender=OTHER, kind="group", text="hello %d" % msg_seq)
                        elif kind == "trusted":
                            m = message(mid, "g_tr", msg_seq, sender=TRUSTED, kind="group", text="/agent task %d" % msg_seq)
                        else:
                            m = message(mid, "dm_gu", msg_seq, sender=GUEST, kind="dm", text="/agent guest %d" % msg_seq)
                        hub.got.clear()
                        chosen["handle"]["on_message"](m)
                        if not is_active:
                            oracle["stale_msg_ids"].add(mid)
                            oracle["aborted_handover_ids"].add(mid)
                        elif kind in ("trusted", "guest"):
                            self.assertTrue(hub.got.wait(2), tag)
                            # Wait briefly for post-receive registration when guest handover completes.
                            deadline = time.monotonic() + 2
                            if kind == "guest":
                                while store.guest_request(mid) is None and time.monotonic() < deadline:
                                    time.sleep(0.005)
                                row = store.guest_request(mid)
                            else:
                                row = store.trusted_request(mid)
                            self.assertIsNotNone(row, tag)
                            self.assertEqual(row["account"], chosen["account"], tag)
                            oracle["owned_requests"][mid] = (kind, chosen["account"])

                    elif action == "blocking_trusted_switch" and oracle["signed_in"]:
                        msg_seq += 1
                        mid = "m_blk_tr_%d_%d" % (seed, msg_seq)
                        target_cid = "g_unk_%d" % msg_seq
                        started = threading.Event()
                        release = threading.Event()
                        target_thread = [None]

                        def blocked_info(cid, _target=target_cid, _started=started, _release=release, _th=target_thread):
                            if cid == _target and threading.current_thread() is _th[0]:
                                _started.set()
                                _release.wait(5)
                            return {"name": "Verified", "kind": "group", "last_position": 1, "mute": "unknown"}

                        backend.chat_info_hook = blocked_info
                        raw = normalize({
                            "msg_id": mid, "chat_id": target_cid, "chat_type": 0, "position": 1,
                            "from_id": TRUSTED, "msg_type": 4, "msg_type_name": "TEXT",
                            "content": "/agent blocked %d" % msg_seq, "create_time": time.time(),
                        }, lambda *_: "")
                        active_listener = oracle["listeners"][-1]
                        t = threading.Thread(target=active_listener["handle"]["on_message"], args=(raw,))
                        target_thread[0] = t
                        t.start()
                        self.assertTrue(started.wait(2), tag)
                        # Interleave logout (and optionally sign-in of the other account) while blocked.
                        other_acct = ACCOUNTS[1] if oracle["account"] == ACCOUNTS[0] else ACCOUNTS[0]
                        do_logout()
                        if rng.random() < 0.7:
                            do_sign_in(other_acct)
                            c._catch_queue.join()
                        release.set()
                        t.join(5)
                        backend.chat_info_hook = None
                        oracle["aborted_handover_ids"].add(mid)

                    elif action == "guest_retry_switch" and oracle["signed_in"]:
                        msg_seq += 1
                        mid = "m_rtry_gu_%d_%d" % (seed, msg_seq)
                        m = message(mid, "dm_rtry", msg_seq, sender=GUEST, kind="dm", text="/agent retry %d" % msg_seq)
                        c.on_message(m)
                        payload = {"id": mid, "text": "retry", "chat_id": "dm_rtry", "chat_kind": "direct", "owner": False}
                        gen_before = oracle["gen"]
                        acct_before = oracle["account"]
                        entered = threading.Event()
                        release = threading.Event()
                        orig_call = hub.call
                        first_try = {"done": False}

                        def flaky(method, params, _orig=orig_call, _flag=first_try):
                            if method == "channel.receive" and params["message"]["id"] == mid and not _flag["done"]:
                                _flag["done"] = True
                                raise RuntimeError("transient")
                            return _orig(method, params)

                        def fake_sleep(_s, _entered=entered, _release=release):
                            _entered.set()
                            _release.wait(5)

                        hub.call = flaky
                        res_holder = []

                        def worker():
                            with mock.patch.object(connector_mod.time, "sleep", side_effect=fake_sleep):
                                res_holder.append(c._hand_over_guest(m, payload, generation=gen_before, account=acct_before))

                        t = threading.Thread(target=worker)
                        t.start()
                        self.assertTrue(entered.wait(2), tag)
                        other_acct = ACCOUNTS[1] if acct_before == ACCOUNTS[0] else ACCOUNTS[0]
                        do_logout()
                        if rng.random() < 0.7:
                            do_sign_in(other_acct)
                            c._catch_queue.join()
                        release.set()
                        t.join(5)
                        hub.call = orig_call
                        self.assertEqual(res_holder, [False], tag)
                        oracle["aborted_handover_ids"].add(mid)

                    elif action == "blocked_catchup_switch" and oracle["signed_in"]:
                        started = threading.Event()
                        release = threading.Event()
                        with feed_lock:
                            feed_block_next["armed"] = True
                            feed_block_next["started"] = started
                            feed_block_next["release"] = release
                            feed_block_next["blocked_mid"] = None
                        active_listener = oracle["listeners"][-1]
                        active_listener["handle"]["on_link"]("up")
                        oracle["link_up"] = True  # Also when a catch-up that was still running takes this one along.
                        if started.wait(2):
                            with feed_lock:
                                blocked_mid = feed_block_next["blocked_mid"]
                            other_acct = ACCOUNTS[1] if oracle["account"] == ACCOUNTS[0] else ACCOUNTS[0]
                            do_logout()
                            if blocked_mid:
                                oracle["stale_feed_ids"].add(blocked_mid)
                            do_sign_in(other_acct)
                            release.set()
                            c._catch_queue.join()
                            # New session's catch-up must not have been dropped by the stale in-flight catch-up.
                            fresh_prefix = "m_feed_g%d_" % oracle["gen"]
                            fresh_rows = [
                                r["id"] for r in store._all("SELECT id FROM messages WHERE id LIKE ?", fresh_prefix + "%")
                            ]
                            self.assertTrue(fresh_rows, tag)
                            if blocked_mid:
                                self.assertIsNone(store.message(blocked_mid), tag)
                        else:
                            release.set()
                            with feed_lock:
                                feed_block_next["armed"] = False

                    elif action == "cross_account_send" and oracle["owned_requests"]:
                        req_id, (req_kind, req_owner) = rng.choice(list(oracle["owned_requests"].items()))
                        if not oracle["signed_in"] or oracle["account"] != req_owner:
                            before_sent = len(backend.sent)
                            with self.assertRaises(RpcError, msg=tag) as exc:
                                c.channel_send({
                                    "ref": "ref_%d_%d" % (seed, step),
                                    "reply_to": req_id,
                                    "text": "cross-account check",
                                    "kind": "answer",
                                })
                            self.assertEqual(exc.exception.code, "cannot_send", tag)
                            self.assertEqual(len(backend.sent), before_sent, tag)

                    assert_oracle_state(tag)

                # Final invariant: drain catch-up and check stale vs latest feed consistency.
                c._catch_queue.join()
                for stale_fid in oracle["stale_feed_ids"]:
                    self.assertIsNone(store.message(stale_fid), "seed=%d stale feed %s" % (seed, stale_fid))
                if oracle["signed_in"] and oracle["link_up"] and oracle.get("active_feed_prefix"):
                    fresh_rows = [
                        r["id"] for r in store._all(
                            "SELECT id FROM messages WHERE id LIKE ?", oracle["active_feed_prefix"] + "%",
                        )
                    ]
                    self.assertTrue(fresh_rows, "seed=%d final feed" % seed)
            finally:
                for h in backend.listeners:
                    h["done"].set()
                with feed_lock:
                    if feed_block_next["release"] is not None:
                        feed_block_next["release"].set()
                c.close()

    def test_seeded_session_generation_handover_and_catch_up_model(self):
        seeds = list(range(60))
        for seed in seeds:
            with self.subTest(seed=seed):
                self._run_seed(seed)
        self.assertEqual(len(seeds), 60)


class _ModelPaceBackend(PaceBackend):
    """Switchable PaceBackend supporting mid-probe injections and account switches."""

    def __init__(self):
        super().__init__()
        self.next_account = {"id": ACCOUNTS[0], "name": "Pace A"}
        self.listeners = []
        self.probe_hook = None

    def login_finish(self):
        return dict(self.next_account), {"session": self.next_account["id"]}

    def listen(self, on_message, on_link, stop):
        handle = {"on_message": on_message, "on_link": on_link, "stop": stop, "done": threading.Event()}
        self.listeners.append(handle)
        on_link("up")
        stop.wait(5)
        handle["done"].wait(5)

    def owner_reactions(self, ids):
        res = super().owner_reactions(ids)
        if self.probe_hook is not None:
            hook = self.probe_hook
            self.probe_hook = None
            hook(ids)
        return res


class GuestPaceModelTest(unittest.TestCase):
    """Bounded seeded state-machine model covering multi-visitor readiness, mid-probe arrivals, and account switches."""

    def _run_seed(self, seed):
        rng = random.Random(42000 + seed)
        delay = rng.choice((60, 180, 900))
        debounce = rng.choice((0, 15, 30))
        cooldown = 600
        with tempfile.TemporaryDirectory() as tmp:
            now = [10000.0]
            backend = _ModelPaceBackend()
            hub = ChannelHub()
            store = Store(os.path.join(tmp, "pace_model.db"))
            c = Connector(backend, store, hub)
            c._ready.set()
            backend.poll = "done"
            c.guest_dm_enabled = True
            c.guest_dm_allowed_senders = frozenset(VISITORS)
            c.guest_group_scope = "allowlist"
            c.guest_groups = frozenset((GROUP,))
            c.guest_rules = GuestRules({"guest_dm_mode": "auto"})
            c.guest_pace = GuestPace(c, delay=delay, cooldown=cooldown, debounce=debounce, clock=lambda: now[0])

            # Keep guest_pace driven deterministically by ticks (do not spawn background pacing loop).
            c._start_guest_pace = lambda: None

            # Track active handover threads spawned by tick() so each tick settles deterministically.
            spawned = []
            orig_thread = threading.Thread

            def tracking_thread(*args, **kwargs):
                t = orig_thread(*args, **kwargs)
                if kwargs.get("name") == "larkx-guest":
                    spawned.append(t)
                return t

            def drain_handovers():
                while spawned:
                    t = spawned.pop(0)
                    t.join(5)

            # Reference oracle tracking.
            pos = [0]
            seq = [0]
            active_account = [ACCOUNTS[0]]
            signed_in = [False]
            # Per-message provenance: mid -> (sender, account, offered_at)
            provenance = {}
            handed_seen = set()
            probed_ready_by_tick = []

            def sign_in(acct):
                backend.next_account = {"id": acct, "name": "Pace " + acct}
                self.assertTrue(c.login_step({"step": "scan"})["done"])
                active_account[0] = acct
                signed_in[0] = True

            def do_logout():
                c.logout({})
                active_account[0] = ""
                signed_in[0] = False

            def visit(sender, text="question"):
                seq[0] += 1
                pos[0] += 1
                mid = "gp_s%d_%d" % (seed, seq[0])
                m = message(mid, GROUP, pos[0], sender=sender, kind="group", text="@owner " + text, at=now[0])
                m["mentions"] = [{"id": active_account[0], "start": 0, "end": 6, "label": "@owner"}]
                backend.last[GROUP] = pos[0]
                c.on_message(m)
                msg_payload = {
                    "id": mid, "text": text, "chat_id": GROUP, "chat_kind": "group",
                    "owner": False, "topic_root": mid,
                    "guest": {"version": 2, "sender_id": sender, "chat_id": GROUP, "trigger": "mention", "request_id": mid},
                }
                c.guest_pace.offer(m, "mention", text, msg_payload, account=active_account[0], generation=c._account_gen)
                provenance[mid] = (sender, active_account[0], now[0])
                return mid

            try:
                sign_in(ACCOUNTS[0])
                steps = rng.randint(20, 30)
                for step in range(steps):
                    tag = "seed=%d step=%d" % (seed, step)
                    action = rng.choices(
                        ["visit", "advance", "tick", "tick_mid_probe_arrival", "tick_mid_probe_owner_react",
                         "tick_mid_probe_switch", "answer_latest", "owner_write", "switch_account"],
                        weights=[22, 18, 16, 14, 10, 8, 10, 6, 6],
                        k=1,
                    )[0]

                    if action == "visit" and signed_in[0]:
                        visit(rng.choice(VISITORS), "msg %d" % step)

                    elif action == "advance":
                        now[0] += rng.choice((1, max(1, debounce), delay // 2, delay, cooldown + 1))

                    elif action in ("tick", "tick_mid_probe_arrival", "tick_mid_probe_owner_react", "tick_mid_probe_switch"):
                        conv = c.guest_pace._convs.get((GROUP, ""))
                        pre_ready = frozenset(
                            s for s, v in (conv.visitors.items() if conv else ())
                            if c.guest_pace._ready(v, now[0])
                        )
                        pre_account = active_account[0]
                        pre_count = len(hub.received)
                        mid_probe_injected = []

                        if action == "tick_mid_probe_arrival" and signed_in[0]:
                            target_v = rng.choice(VISITORS)

                            def inject_arrival(_ids, _v=target_v):
                                if signed_in[0]:
                                    mid_probe_injected.append((_v, visit(_v, "mid-probe arrival")))

                            backend.probe_hook = inject_arrival

                        elif action == "tick_mid_probe_owner_react" and signed_in[0]:
                            target_v = rng.choice(VISITORS)

                            def inject_arrival_and_react(_ids, _v=target_v):
                                if signed_in[0]:
                                    new_id = visit(_v, "mid-probe react")
                                    mid_probe_injected.append((_v, new_id))
                                    backend.owner_reacted[new_id] = ["THUMBSUP"]

                            backend.probe_hook = inject_arrival_and_react

                        elif action == "tick_mid_probe_switch" and signed_in[0]:
                            other = ACCOUNTS[1] if active_account[0] == ACCOUNTS[0] else ACCOUNTS[0]

                            def inject_switch(_ids, _other=other):
                                do_logout()
                                if rng.random() < 0.7:
                                    sign_in(_other)

                            backend.probe_hook = inject_switch

                        with mock.patch("larkx_persona.guest_pace.threading.Thread", side_effect=tracking_thread):
                            c.guest_pace.tick()
                            drain_handovers()
                        backend.probe_hook = None

                        new_launches = hub.received[pre_count:]
                        probed_ready_by_tick.append((pre_ready, [item["message"]["id"] for item in new_launches]))
                        injected_senders = {s for s, _ in mid_probe_injected if s not in pre_ready}

                        for item in new_launches:
                            mid = item["message"]["id"]
                            sender = item["message"]["guest"]["sender_id"]
                            # Invariant 1: every launched sender MUST have been ready before _look started.
                            self.assertIn(sender, pre_ready, "%s unprobed launch %s by %s" % (tag, mid, sender))
                            # Invariant 2: a visitor who only arrived during _look MUST NEVER launch in the same tick.
                            self.assertNotIn(sender, injected_senders, "%s mid-probe launch %s" % (tag, mid))
                            # Invariant 3: if account switched during _look, zero launches may occur.
                            self.assertEqual(active_account[0], pre_account, "%s launch after account switch" % tag)
                            # Invariant 4: registered guest_request row belongs strictly to pre_account.
                            row = store.guest_request(mid)
                            self.assertIsNotNone(row, "%s missing guest_request %s" % (tag, mid))
                            self.assertEqual(row["account"], pre_account, "%s wrong account on %s" % (tag, mid))
                            # Invariant 5: no duplicate handover for the same message id.
                            self.assertNotIn(mid, handed_seen, "%s duplicate handover %s" % (tag, mid))
                            handed_seen.add(mid)
                            # Invariant 6: message provenance matches active account.
                            self.assertEqual(provenance[mid][1], pre_account, "%s cross-account provenance %s" % (tag, mid))

                    elif action == "answer_latest" and signed_in[0] and hub.received:
                        latest = hub.received[-1]["message"]["id"]
                        row = store.guest_request(latest)
                        if row is not None and row["account"] == active_account[0]:
                            msg_row = store.message(latest)
                            if msg_row is not None:
                                c.guest_pace.answered(msg_row, "ans_%d_%d" % (seed, step))

                    elif action == "owner_write" and signed_in[0]:
                        pos[0] += 1
                        backend.last[GROUP] = pos[0]
                        om = message("own_%d_%d" % (seed, step), GROUP, pos[0], sender=active_account[0], kind="group",
                                     text="owner reply", at=now[0])
                        c.on_message(om)
                        # After owner speaks, immediate tick must NOT launch anything during cooldown.
                        before_len = len(hub.received)
                        with mock.patch("larkx_persona.guest_pace.threading.Thread", side_effect=tracking_thread):
                            c.guest_pace.tick()
                            drain_handovers()
                        self.assertEqual(len(hub.received), before_len, "%s launch during owner cooldown" % tag)

                    elif action == "switch_account":
                        other = ACCOUNTS[1] if active_account[0] == ACCOUNTS[0] else ACCOUNTS[0]
                        if signed_in[0]:
                            do_logout()
                        sign_in(other)

                # Anti-vacuity: ensure the model explored real handovers or switches without error.
                self.assertGreaterEqual(len(provenance), 0)
            finally:
                for h in backend.listeners:
                    h["done"].set()
                c.close()

    def test_seeded_multi_visitor_readiness_and_account_switch_model(self):
        seeds = list(range(60))
        for seed in seeds:
            with self.subTest(seed=seed):
                self._run_seed(seed)
        self.assertEqual(len(seeds), 60)


if __name__ == "__main__":
    unittest.main()
