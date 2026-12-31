"""End-to-end outbound_sender extension point: claim, report, echo and fallback over the HTTP socket."""
import contextlib
import copy
import http.client
import io
import itertools
import json
import os
import socket
import sqlite3
import sys
import tempfile
import threading
import time
import unittest
from concurrent.futures import ThreadPoolExecutor, wait
from types import SimpleNamespace
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import test_agent
import test_connector as tc
import test_real
from test_external_echo import AT, BOLD, LI, NATIVE, OL, P, T, UL, post_echo, text_echo
from larkx_persona import connector as connector_mod
from larkx_persona.fixture import FixtureBackend
from larkx_persona.hooks import Hooks
from larkx_persona.main import Plugin
from larkx_persona.mention_marks import mark, mark_name
from larkx_persona.messaging import SENDER_PREFIX, start
from larkx_persona.real import RealBackend, SendRejectedError
from larkx_persona.routes import load_route_config
from larkx_persona.store import MAIN_STREAM, Store
from larkx_persona.wire import Peer, RpcError

ME = tc.ME
SENDER = "example-sender"
DEVICE = "extension:" + SENDER


class OutboundSenderTest(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.sock_path = os.path.join(self.directory.name, "api")
        test_agent.CommandThreadTest.initialize(self, data_dir=self.directory.name)
        self.c = self.c_connector = self.plugin.connector
        # Feishu knows the kind of every chat, and every message an answer goes under, also one larkx does not keep.
        self.backend.chat_info = lambda chat: {"kind": "dm"} if chat.startswith("direct") else self.group_info()
        self.backend.message_by_id = lambda ident: dict(self.group_message(ident, "原消息"), sender="u_other")
        self.c.set_outbound_contributions(
            {"outbound_sender": [{"extension": SENDER, "item": {"id": "default"}}]})
        self.server = start(SimpleNamespace(connector=self.c), self.sock_path)
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        self.executor = ThreadPoolExecutor(max_workers=4)
        self.addCleanup(self.executor.shutdown, wait=True)
        self.receive("/agent hello")

    @staticmethod
    def group_info(topic=False, **more):
        """What Feishu says of an ordinary group or a topic group."""
        return {"kind": "group", "topic": topic, **more}

    def receive(self, text):
        test_agent.CommandThreadTest.receive(
            self, tc.message("request", "direct", 1, sender=ME, text=text))

    def echo(self, ident, text, **extra):
        """The user's own message in the topic under the request, where an answer to it goes."""
        return tc.message(ident, "direct", -3, sender=ME, text=text, root="request", parent="request", in_topic=True,
                          **{"at": time.time(), **extra})

    def request(self, method, path, body=None, headers=None, timeout=30):
        conn = http.client.HTTPConnection("local", timeout=timeout)
        conn.sock = socket.socket(socket.AF_UNIX)
        conn.sock.settimeout(timeout)
        conn.sock.connect(self.sock_path)
        with conn.sock:
            data = json.dumps(body).encode() if body is not None else None
            base = {"X-Persona-Role": "extension", "X-Persona-Device": DEVICE}
            if headers:
                base.update(headers)
            conn.request(method, SENDER_PREFIX + path, data, base)
            res = conn.getresponse()
            raw = res.read()
            return res.status, json.loads(raw) if raw else {}

    def wait_for_waiter(self, timeout=5):
        deadline = time.time() + timeout
        while time.time() < deadline:
            with self.c._outbound_lock:
                if self.c._outbound_waiters:
                    return
            time.sleep(0.01)
        self.fail("no claim waiter")

    def claim_async(self, wait=25):
        future = self.executor.submit(self.request, "GET", "claim?wait=%d" % wait)
        self.wait_for_waiter()
        return future

    def send(self, ref, text="body"):
        return self.executor.submit(
            self.c.channel_send, {"ref": ref, "reply_to": "request", "text": text, "kind": "answer"})

    def report(self, ref, ok=True, **extra):
        return self.request("POST", "report", {"ref": "channel:" + ref, "ok": ok, **extra})[0]

    def done_reactions(self):
        return len([r for r in self.backend.reactions if r == ("+", "request", "DONE")])

    def wait_until(self, condition, what, timeout=10):
        end = time.monotonic() + timeout
        while not condition():
            if time.monotonic() > end:
                self.fail("timed out waiting for " + what)
            time.sleep(0.005)

    def connector_events(self, event):
        """Events the connector creates meanwhile are of this class; every other thread keeps the real one."""
        return mock.patch.object(
            connector_mod, "threading", SimpleNamespace(**{**vars(threading), "Event": event}))

    def assert_unknown(self, call):
        """The outcome another holder of the claim always got: nothing is sent and nothing is confirmed."""
        with self.assertRaises(RpcError) as caught:
            call()
        self.assertEqual(caught.exception.message, connector_mod._UNKNOWN_SEND)

    def deliver_row(self, ref, *, ttl, text="body", request="request", anchor="topic:request", mentions=None,
                    topic_group=None):
        """What an earlier process left behind: a held claim and an offer that was handed out."""
        now, asked = time.time(), self.c.store.message(request)
        self.c.store.claim_send("channel:" + ref, account=ME, owner="earlier-process")
        self.c.store.create_outbound_delivery(lambda _: {
            "ref": "channel:" + ref, "account": ME, "chat": asked["chat"], "anchor": anchor, "request": request,
            "fingerprint": connector_mod.answer_fingerprint(
                text, [{"id": account, "name": known[0]} for account, known in (mentions or {}).items()])[0],
            "mentions": mentions, "topic_group": topic_group,
            "extension": SENDER, "created_at": asked["at"], "deadline": now + ttl})

    def concurrent_same_ref(self, finish, self_sent, result):
        """Two calls hold one ref: the first owns the only wait, the second never waits, claims or sends."""
        with mock.patch.object(connector_mod, "OUTBOUND_REPORT_WAIT_SECONDS", 25 if finish else 1):
            claim = self.claim_async()
            first = self.send("c1")
            self.assertEqual(claim.result(5)[1]["offer"]["ref"], "channel:c1")
            self.assert_unknown(self.send("c1").result)
            if finish:
                finish()
            got = first.result(10)
        self.assertEqual(got, result or {"message_id": self.c.store.send_result("channel:c1")})
        self.assertEqual(len(self.backend.sent), self_sent)
        self.assertEqual(self.done_reactions(), 1)
        # A later retry replays the one result.
        self.assertEqual(self.send("c1").result(5), got)
        self.assertEqual(len(self.backend.sent), self_sent)
        self.assertEqual(self.done_reactions(), 1)

    def test_concurrent_same_ref_success_sends_nothing_itself(self):
        self.concurrent_same_ref(
            lambda: self.assertEqual(self.report("c1", message_id="om_1"), 200), 0, {"message_id": "om_1"})

    def test_concurrent_same_ref_failure_self_sends_exactly_once(self):
        self.concurrent_same_ref(lambda: self.assertEqual(self.report("c1", ok=False), 200), 1, None)

    def test_concurrent_same_ref_deadline_self_sends_exactly_once(self):
        self.concurrent_same_ref(None, 1, None)

    def test_one_claim_receives_only_the_first_of_two_replies(self):
        released = threading.Event()

        class HeldEvent(threading.Event):
            """Keeps the claimer from running again until both replies were offered."""
            def wait(self, timeout=None):
                got = super().wait(timeout)
                released.wait(10)
                return got

        with self.connector_events(HeldEvent):
            claim = self.claim_async()
        first = self.send("d1", "first")
        self.wait_until(lambda: self.c.store.outbound_delivery("channel:d1"), "the first offer")
        self.assertTrue(self.send("d2", "second").result(10)["message_id"])
        self.assertIsNone(self.c.store.outbound_delivery("channel:d2"))
        released.set()
        self.assertEqual(claim.result(5)[1]["offer"]["body"], "first")
        self.assertEqual(self.report("d1", message_id="om_1"), 200)
        self.assertEqual(first.result(5), {"message_id": "om_1"})
        self.assertEqual([m[1].splitlines()[0] for m in self.backend.sent], ["second"])

    def test_offer_placed_as_the_claim_times_out_is_not_lost(self):
        timed_out, offered = threading.Event(), threading.Event()

        class LateEvent(threading.Event):
            """Reports a timeout, but only returns once an offer was placed after it."""
            def wait(self, timeout=None):
                timed_out.set()
                offered.wait(10)
                return False

        with self.connector_events(LateEvent):
            claim = self.claim_async()
            self.assertTrue(timed_out.wait(5))
        send = self.send("t1")
        self.wait_until(lambda: self.c.store.outbound_delivery("channel:t1"), "the offer")
        offered.set()
        self.assertEqual(claim.result(5)[1]["offer"]["ref"], "channel:t1")
        self.assertEqual(self.report("t1", message_id="om_1"), 200)
        self.assertEqual(send.result(5), {"message_id": "om_1"})
        self.assertEqual(self.backend.sent, [])

    def test_report_arriving_as_the_wait_times_out_still_counts(self):
        waiting, reported = threading.Event(), threading.Event()

        class LateEvent(threading.Event):
            def wait(self, timeout=None):
                waiting.set()
                reported.wait(10)
                return False

        claim = self.claim_async()
        with self.connector_events(LateEvent):
            send = self.send("t2")
            self.assertTrue(waiting.wait(5))
        claim.result(5)
        self.assertEqual(self.report("t2", message_id="om_2"), 200)
        reported.set()
        self.assertEqual(send.result(5), {"message_id": "om_2"})
        self.assertEqual(self.backend.sent, [])

    def test_restart_after_the_deadline_self_sends_without_a_second_offer(self):
        self.deliver_row("e1", ttl=-10)
        self.claim_async(wait=25)
        self.assertTrue(self.send("e1").result(10)["message_id"])
        self.assertEqual(len(self.backend.sent), 1)
        self.assertIn("AI 代答", self.backend.sent[0][1])
        # The live claim was left alone: it is still there for another reply.
        self.assertEqual(len(self.c._outbound_waiters), 1)
        self.assertEqual(self.c.store.outbound_delivery("channel:e1")["state"], "closed")
        other = self.send("e2", "other")
        self.wait_until(lambda: self.c.store.outbound_delivery("channel:e2"), "the other offer")
        self.assertEqual(self.report("e2", message_id="om_2"), 200)
        other.result(5)

    def test_restart_before_the_deadline_waits_for_the_original_report(self):
        self.deliver_row("e3", ttl=25)
        claim = self.claim_async()
        first = self.send("e3")
        self.wait_until(lambda: "channel:e3" in self.c._outbound_waits, "the resumed wait")
        # Resuming is exclusive as well: a second call neither waits nor takes the claim.
        self.assert_unknown(self.send("e3").result)
        self.assertEqual(self.report("e3", message_id="om_3"), 200)
        self.assertEqual(first.result(5), {"message_id": "om_3"})
        self.assertEqual(self.c.store.send_result("channel:e3"), "om_3")
        self.assertEqual(self.backend.sent, [])
        self.assertEqual(self.done_reactions(), 1)
        self.assertFalse(claim.done())
        other = self.send("e4", "other")
        self.assertEqual(claim.result(5)[1]["offer"]["body"], "other")
        self.assertEqual(self.report("e4", message_id="om_4"), 200)
        other.result(5)

    def test_restart_after_a_recorded_success_returns_it(self):
        self.deliver_row("e5", ttl=25)
        self.c.store.settle_outbound_delivery("channel:e5", "succeeded", message_id="om_5")
        self.pass_deadline("e5")
        self.assertEqual(self.send("e5").result(5), {"message_id": "om_5"})
        self.assertEqual(self.c.store.send_result("channel:e5"), "om_5")
        self.assertEqual(self.backend.sent, [])

    def test_restart_with_a_closed_delivery_and_a_held_claim_is_unknown(self):
        # The earlier process had started its own send, which may have gone out. An earlier version closed a failed
        # delivery at once, so it does not say whether that send had started.
        self.deliver_row("e6", ttl=25)
        self.c.store._do("UPDATE outbound_deliveries SET state = 'closed' WHERE ref = 'channel:e6'")
        self.assertEqual(self.report("e6", ok=False), 404)
        self.assert_unknown(self.send("e6").result)
        self.assertEqual(self.backend.sent, [])

    def test_restart_with_a_failure_reported_before_the_retry_sends_exactly_once(self):
        """The sender repeats its unreported results as soon as it is back, before the hub asks for the answer again."""
        self.deliver_row("e7", ttl=25)
        self.assertEqual(self.report("e7", ok=False), 200)
        self.pass_deadline("e7")  # The retry may come any time later.
        real, sending, others_done = self.backend.send, threading.Event(), threading.Event()

        def send(*args, **kwargs):
            sending.set()
            self.assertTrue(others_done.wait(10))
            return real(*args, **kwargs)

        with mock.patch.object(self.backend, "send", side_effect=send):
            retries = [self.send("e7") for _ in range(3)]
            self.assertTrue(sending.wait(5))
            self.wait_until(lambda: sum(r.done() for r in retries) == 2, "the other retries")
            others_done.set()
            winner, = [r for r in retries if r.exception(10) is None]
        for other in retries:
            if other is not winner:
                self.assert_unknown(other.result)
        self.assertEqual([m[1].splitlines()[0] for m in self.backend.sent], ["body"])
        self.assertEqual(winner.result(), {"message_id": self.c.store.send_result("channel:e7")})
        self.assertEqual(self.send("e7").result(5), winner.result())
        self.assertEqual((len(self.backend.sent), self.done_reactions()), (1, 1))

    def test_a_send_that_started_after_a_reported_failure_is_not_repeated(self):
        self.deliver_row("e8", ttl=25)
        self.assertEqual(self.report("e8", ok=False), 200)
        with mock.patch.object(self.backend, "send", side_effect=OSError("cut off")) as send:
            for _ in range(2):
                self.assert_unknown(self.send("e8").result)
        self.assertEqual(send.call_count, 1)
        self.assertEqual(self.backend.sent, [])

    def test_a_retry_between_a_reported_failure_and_the_send_it_causes_sends_nothing(self):
        released = threading.Event()

        class HeldEvent(threading.Event):
            """Keeps the call that waits for the report from going on at once."""
            def wait(self, timeout=None):
                got = super().wait(timeout)
                released.wait(10)
                return got

        claim = self.claim_async()
        with self.connector_events(HeldEvent):
            first = self.send("c2")
            claim.result(5)
        self.assertEqual(self.report("c2", ok=False), 200)
        self.assert_unknown(self.send("c2").result)
        self.assertEqual(self.backend.sent, [])
        released.set()
        self.assertTrue(first.result(5)["message_id"])
        self.assertEqual(len(self.backend.sent), 1)

    def test_an_answer_another_process_took_over_is_not_sent_here(self):
        claim = self.claim_async()
        waiting = self.send("e9")
        claim.result(5)
        self.c.store.settle_outbound_delivery("channel:e9", "failed")
        self.assertTrue(self.c.store.take_over_failed_send("channel:e9", ME, "other-process"))
        self.expire("e9")
        self.assert_unknown(waiting.result)
        # The same when the other process is only a moment faster than this one's retry.
        self.deliver_row("e10", ttl=25)
        self.assertEqual(self.report("e10", ok=False), 200)
        take = self.c.store.take_over_failed_send

        def second(key, account, owner):
            with contextlib.closing(Store(os.path.join(self.directory.name, "larkx.db"))) as other:
                self.assertTrue(other.take_over_failed_send(key, account, "other-process"))
            return take(key, account, owner)

        with mock.patch.object(self.c.store, "take_over_failed_send", side_effect=second):
            self.assert_unknown(self.send("e10").result)
        self.assertEqual(self.backend.sent, [])

    def test_retry_after_a_failed_self_send_is_not_offered_again(self):
        claim = self.claim_async()
        send = self.send("f1")
        claim.result(5)
        with mock.patch.object(self.c, "_context_mentions", side_effect=RuntimeError("x")):
            self.assertEqual(self.report("f1", ok=False), 200)
            with self.assertRaises(RpcError) as caught:
                send.result(10)
        self.assertEqual(caught.exception.code, connector_mod.CANNOT_SEND)
        self.assertEqual(self.backend.sent, [])
        self.claim_async()
        self.assertTrue(self.send("f1").result(10)["message_id"])
        self.assertEqual(len(self.c._outbound_waiters), 1)
        self.assertEqual(len(self.backend.sent), 1)
        self.assertIn("AI 代答", self.backend.sent[0][1])
        other = self.send("f2", "other")
        self.wait_until(lambda: self.c.store.outbound_delivery("channel:f2"), "the other offer")
        self.assertEqual(self.report("f2"), 200)
        other.result(5)

    def test_echo_after_the_deadline_of_a_confirmed_delivery_is_recognized(self):
        with mock.patch.object(connector_mod, "OUTBOUND_REPORT_WAIT_SECONDS", 1):
            claim = self.claim_async()
            send = self.send("g1")
            claim.result(5)
            self.assertEqual(self.report("g1", message_id="om_g"), 200)
            send.result(5)
        deadline = self.c.store.outbound_delivery("channel:g1")["deadline"]
        self.wait_until(lambda: time.time() > deadline, "the deadline")
        late = self.echo("late", "body")
        self.assertTrue(self.c._is_outgoing(late, pushed=False))
        self.assertTrue(self.c.store.sent_message("late", ME))
        # One delivery stands for one message: the same words written again are the user's own.
        self.assertFalse(self.c._is_outgoing(self.echo("own", "body"), pushed=False))

    def test_success_without_an_id_is_replayed_after_the_delivery_is_pruned(self):
        claim = self.claim_async()
        send = self.send("h1")
        claim.result(5)
        self.assertEqual(self.report("h1"), 200)
        self.assertEqual(send.result(5), {"external": True})
        self.deliver_row("h2", ttl=25)
        resumed = self.send("h2")
        self.wait_until(lambda: "channel:h2" in self.c._outbound_waits, "the resumed wait")
        self.assertEqual(self.report("h2"), 200)
        self.assertEqual(resumed.result(5), {"external": True})
        with mock.patch("larkx_persona.store.time.time", return_value=time.time() + 3 * 86400):
            self.c.store.prune(0)
        for ref in ("h1", "h2"):
            self.assertIsNone(self.c.store.outbound_delivery("channel:" + ref))
            self.assertEqual(self.send(ref).result(5), {"external": True})
        self.assertEqual(self.backend.sent, [])

    def test_success_is_kept_when_the_account_signs_out_during_the_wait(self):
        claim = self.claim_async()
        send = self.send("i1")
        claim.result(5)
        self.c.logout({})
        self.assertEqual(self.report("i1", message_id="om_i"), 200)
        self.assertEqual(send.result(5), {"message_id": "om_i"})
        self.assertEqual(self.c.store.send_result("channel:i1"), "om_i")
        self.assertEqual(self.backend.sent, [])

    def test_external_success_still_resets_a_ttl_route(self):
        routes = os.path.join(self.directory.name, "routes.json")
        with open(routes, "w", encoding="utf-8") as f:
            json.dump({"routes": [{"prefix": "/quick", "direct": True, "session_mode": "per_chat_ttl",
                                   "ttl_seconds": 3600, "reset_on_reply": ["expired"]}]}, f)
        os.chmod(routes, 0o600)
        self.c.configure_routes(load_route_config(self.directory.name, "/agent")[0])

        def ask(ident):
            return test_agent.CommandThreadTest.receive(
                self, tc.message(ident, "direct", 1, sender=ME, text="/quick check"))["thread"]

        def answer(ident, text):
            claim = self.claim_async()
            send = self.executor.submit(
                self.c.channel_send, {"ref": ident, "reply_to": ident, "text": text, "kind": "answer"})
            claim.result(5)
            self.assertEqual(self.report(ident, message_id="om_" + ident), 200)
            self.assertEqual(send.result(5), {"message_id": "om_" + ident})

        thread = ask("q1")
        answer("q1", "fine")
        self.assertEqual(ask("q2"), thread)
        answer("q2", "expired")
        self.assertNotEqual(ask("q3"), thread)
        self.assertEqual(self.backend.sent, [])

    def test_claim_report_and_done_reaction(self):
        claim = self.claim_async()
        send = self.executor.submit(
            self.c.channel_send, {"ref": "r1", "reply_to": "request", "text": "answer body",
                                  "kind": "answer"})
        status, offer = claim.result(5)
        self.assertEqual(status, 200)
        self.assertEqual(offer["offer"]["ref"], "channel:r1")
        self.assertEqual(offer["offer"]["body"], "answer body")
        self.assertEqual(offer["offer"]["chat_id"], "direct")
        self.assertEqual(offer["offer"]["message_id"], "request")
        self.assertTrue(offer["offer"]["in_thread"])
        self.assertEqual(offer["offer"]["reply_to_id"], "request")
        self.assertIn("deadline", offer["offer"])
        self.assertEqual(offer["offer"]["summary"], "/agent hello")
        # Feishu did not name the chat, so the field is omitted.
        self.assertNotIn("open_chat_id", offer["offer"])

        status, data = self.request("POST", "report", {
            "ref": "channel:r1", "ok": True, "message_id": "om_ext", "text": "answer body"})
        self.assertEqual(status, 200, data)
        self.assertEqual(send.result(5), {"message_id": "om_ext"})
        self.assertEqual(self.backend.sent, [])
        self.assertIn(("+", "request", "DONE"), self.backend.reactions)
        # The no-suffix echo is recognized and remembered by id.
        self.assertTrue(self.c._is_outgoing(self.echo("num1", "answer body")))
        self.assertTrue(self.c.store.sent_message("num1", ME))

    def test_claim_missing_open_chat_id_can_be_reported_failed(self):
        claim = self.claim_async()
        send = self.executor.submit(
            self.c.channel_send, {"ref": "r2", "reply_to": "request", "text": "body", "kind": "answer"})
        offer = claim.result(5)[1]["offer"]
        self.assertNotIn("open_chat_id", offer)
        status, _ = self.request("POST", "report", {"ref": "channel:r2", "ok": False})
        self.assertEqual(status, 200)
        # Failure falls back to the regular suffix send.
        result = send.result(5)
        self.assertTrue(result.get("message_id"))
        self.assertEqual(len(self.backend.sent), 1)
        self.assertIn("AI 代答", self.backend.sent[0][1])

    def test_no_live_claim_self_sends_with_suffix(self):
        result = self.c.channel_send(
            {"ref": "r3", "reply_to": "request", "text": "body", "kind": "answer"})
        self.assertTrue(result.get("message_id"))
        self.assertEqual(len(self.backend.sent), 1)
        self.assertIn("AI 代答", self.backend.sent[0][1])
        self.assertIsNone(self.c.store.outbound_delivery("channel:r3"))

    def test_timeout_without_report_falls_back(self):
        with mock.patch.object(connector_mod, "OUTBOUND_REPORT_WAIT_SECONDS", 0.3):
            claim = self.claim_async(wait=2)
            send = self.executor.submit(
                self.c.channel_send, {"ref": "r4", "reply_to": "request", "text": "body", "kind": "answer"})
            claim.result(5)
            result = send.result(10)
        self.assertTrue(result.get("message_id"))
        self.assertEqual(len(self.backend.sent), 1)
        # Late report is rejected after fallback.
        status, _ = self.request("POST", "report", {"ref": "channel:r4", "ok": True})
        self.assertIn(status, (404, 409))

    def test_waiting_for_report_does_not_hold_session_lock(self):
        with mock.patch.object(connector_mod, "OUTBOUND_REPORT_WAIT_SECONDS", 2):
            claim = self.claim_async()
            send = self.executor.submit(
                self.c.channel_send, {"ref": "r10", "reply_to": "request", "text": "body",
                                      "kind": "answer"})
            claim.result(5)
            # The send thread is blocked on the report; the session lock must still be free.
            self.assertTrue(self.c._session_lock.acquire(timeout=2))
            try:
                incoming = tc.message("incoming", "direct", 2, sender="u_other", text="hello")
                self.c._on_live(incoming)
                self.assertTrue(self.c.store.message("incoming"))
            finally:
                self.c._session_lock.release()
            self.request("POST", "report",
                         {"ref": "channel:r10", "ok": True, "message_id": "om_10"})
            send.result(5)

    def test_trigger_body_is_not_offered(self):
        claim = self.claim_async(wait=1)
        send = self.executor.submit(
            self.c.channel_send,
            {"ref": "r5", "reply_to": "request", "text": "/agent loop", "kind": "answer"})
        result = send.result(5)
        self.assertTrue(result.get("message_id"))
        self.assertEqual(len(self.backend.sent), 1)
        self.assertIn("/agent loop", self.backend.sent[0][1])
        status, offer = claim.result(5)
        self.assertEqual(status, 200)
        self.assertIsNone(offer["offer"])

    def test_top_level_group_answer_is_not_offered(self):
        # An offer cannot say "no quote, no topic", so the owner's explicit placement stays with larkx.
        self.backend.is_thread_chat = lambda chat: False
        self.claim_async()
        for ident, text in (("top", "/agent --direct hello"), ("usual", "/agent hello")):
            test_agent.CommandThreadTest.receive(
                self, tc.message(ident, "team", 1, sender=ME, kind="group", text=text))
        answer = {"text": "body", "kind": "answer"}
        self.assertTrue(self.c.channel_send({"ref": "top", "reply_to": "top", **answer})["message_id"])
        self.assertEqual([m[:3] for m in self.backend.sent], [("team", "body\n\n" + self.c.suffix, None)])
        self.assertIsNone(self.c.store.outbound_delivery("channel:top"))
        # The same claim takes the next ordinary answer in that group.
        usual = self.executor.submit(self.c.channel_send, {"ref": "usual", "reply_to": "usual", **answer})
        self.wait_until(lambda: self.c.store.outbound_delivery("channel:usual"), "the offer")
        self.assertEqual(self.report("usual", message_id="om_u"), 200)
        self.assertEqual(usual.result(5), {"message_id": "om_u"})
        self.assertEqual(len(self.backend.sent), 1)

    ANSWER = "我去查一下"

    def group_message(self, ident, text, position=2, **extra):
        return tc.message(ident, "team", position, kind="group", sender=ME, text=text, **{"at": time.time(), **extra})

    def in_topic(self, ident, text, root, **extra):
        return self.group_message(ident, text, **{"position": -3, "root": root, "parent": root, "in_topic": True, **extra})

    def quoting(self, ident, text, parent, root=""):
        return self.group_message(ident, text, root=root or parent, parent=parent)

    def answer_in_group(self, ref, request, text=ANSWER):
        """A claimed offer of an answer to a group request, not delivered yet."""
        test_agent.CommandThreadTest.receive(self, request)
        claim = self.claim_async()
        send = self.executor.submit(
            self.c.channel_send, {"ref": ref, "reply_to": request["id"], "text": text, "kind": "answer"})
        self.assertEqual(claim.result(5)[1]["offer"]["message_id"], request["id"])
        return send

    def answer_again(self, ref, text=ANSWER):
        """The hub's retry of an answer to the group request ask-<ref>."""
        return self.executor.submit(
            self.c.channel_send, {"ref": ref, "reply_to": "ask-" + ref, "text": text, "kind": "answer"})

    def pass_deadline(self, ref):
        """The deadline of ref is over; its wait only gets to that with expire, as in a busy process."""
        self.c.store._do("UPDATE outbound_deliveries SET deadline = ? WHERE ref = ?", time.time(), "channel:" + ref)

    def while_another_connection_writes(self, call, ref):
        """The result of call, which has to wait for that write to end; the deadline of ref passes meanwhile."""
        waiting, store = threading.Event(), self.c.store._db
        with contextlib.closing(sqlite3.connect(os.path.join(self.directory.name, "larkx.db"))) as other:
            other.execute("BEGIN IMMEDIATE")
            store.set_trace_callback(lambda sql: waiting.set() if sql.startswith("BEGIN IMMEDIATE") else None)
            self.addCleanup(store.set_trace_callback, None)
            future = self.executor.submit(call)
            self.assertTrue(waiting.wait(5))
            other.execute("UPDATE outbound_deliveries SET deadline = ? WHERE ref = ?", (time.time(), "channel:" + ref))
            other.commit()
            return future.result(10)

    def expire(self, ref):
        """Ends the wait for ref without an outcome, the way its deadline does."""
        with self.c._outbound_lock:
            self.c._outbound_waits["channel:" + ref].set()

    def offered(self, ref):
        return self.c.store.outbound_delivery("channel:" + ref)["state"] == "offered"

    def main_stream(self):
        """Answers go to the group itself, not to a topic: offers say in_thread false."""
        self.c.reply_in_thread = False
        self.backend.is_thread_chat = lambda chat: False

    def test_same_words_in_another_topic_do_not_swallow_the_answer(self):
        """The user writes the very words of a claimed answer in another topic before the sender delivers it.

        Whatever ends the wait is what would have ended it without that message.
        """
        for ref in ("echo", "report", "failure", "deadline"):
            with self.subTest(ref):
                sent = len(self.backend.sent)
                send = self.answer_in_group(ref, self.in_topic("ask-" + ref, "/agent hello", "topic-a"))
                own = self.in_topic("own-" + ref, self.ANSWER, "topic-b")
                self.c._on_live(own)
                self.assertFalse(self.c._is_outgoing(own))
                self.assertFalse(self.c.store.sent_message(own["id"], ME))
                self.assertTrue(self.offered(ref))
                self.assertFalse(send.done())
                if ref == "echo":
                    self.c._on_live(self.in_topic("real", self.ANSWER, "topic-a"))
                    self.assertEqual(send.result(5), {"message_id": "real"})
                elif ref == "report":
                    self.assertEqual(self.report(ref, message_id="om_1"), 200)
                    self.assertEqual(send.result(5), {"message_id": "om_1"})
                    self.c._on_live(self.in_topic("real-" + ref, self.ANSWER, "topic-a"))
                else:
                    if ref == "failure":
                        self.assertEqual(self.report(ref, ok=False), 200)
                    else:
                        self.expire(ref)
                    self.assertTrue(send.result(5)["message_id"])
                    self.assertEqual([m[::2] for m in self.backend.sent[sent:]], [("team", "topic-a")])
                    # A receipt that comes after the answer went out itself changes nothing.
                    self.assertIn(self.report(ref, message_id="om_late"), (404, 409))
                    self.assertEqual(self.c.store.outbound_delivery("channel:" + ref)["state"], "closed")
                    continue
                self.assertEqual(len(self.backend.sent), sent)

    def test_same_words_answered_in_two_topics_at_once_are_confirmed_one_by_one(self):
        first = self.answer_in_group("a", self.in_topic("ask-a", "/agent hello", "topic-a"))
        second = self.answer_in_group("b", self.in_topic("ask-b", "/agent hello", "topic-b"))
        # The later offer is delivered first, and every message is looked at several times.
        for ident, root, send, waiting in (("echo-b", "topic-b", second, "a"), ("echo-a", "topic-a", first, "")):
            echo = self.in_topic(ident, self.ANSWER, root)
            self.c._on_live(echo)
            self.assertTrue(self.c._is_outgoing(echo) and self.c._is_outgoing(echo, pushed=False))
            self.assertEqual(send.result(5), {"message_id": ident})
            if waiting:
                self.assertTrue(self.offered(waiting))
        self.assertEqual(self.backend.sent, [])

    def test_two_same_answers_in_one_place_get_what_happened_to_each(self):
        """The second of two answers is delivered; its receipt and its copy come in either order.

        The first one then fails, is delivered too, or stays silent until the deadline.
        """
        places = {"a topic": lambda ident, text: self.in_topic(ident, text, "topic-a"), "the main stream": self.group_message}
        for number, (place, order, first_one) in enumerate(itertools.product(
                places, ("report, echo", "echo, report"), ("fails", "is reported", "is read back", "stays silent"))):
            with self.subTest(place, order=order, first_one=first_one):
                self.main_stream()
                a, b, sent = "a%d" % number, "b%d" % number, len(self.backend.sent)
                first = self.answer_in_group(a, places[place]("ask-" + a, "/agent hello"))
                second = self.answer_in_group(b, places[place]("ask-" + b, "/agent hello"))
                echo = places[place]("echo-" + b, self.ANSWER)
                for step in order.split(", "):
                    if step == "report":
                        self.assertEqual(self.report(b, message_id="om_" + b), 200)
                        self.assertEqual(second.result(5), {"message_id": "om_" + b})
                    else:
                        self.c._on_live(echo)
                        self.assertTrue(self.c._is_outgoing(echo) and self.c._is_outgoing(echo, pushed=False))
                    self.assertTrue(self.offered(a))
                self.assertFalse(first.done())
                if first_one == "is reported":
                    self.assertEqual(self.report(a, message_id="om_" + a), 200)
                    self.assertEqual(first.result(5), {"message_id": "om_" + a})
                elif first_one == "is read back":
                    self.c._on_live(places[place]("echo-" + a, self.ANSWER))
                    self.assertEqual(first.result(5), {"message_id": "echo-" + a})
                else:
                    if first_one == "fails":
                        self.assertEqual(self.report(a, ok=False), 200)
                    else:
                        self.expire(a)
                    self.assertTrue(first.result(5)["message_id"])
                alone = first_one in ("fails", "stays silent")
                self.assertEqual([m[0] for m in self.backend.sent[sent:]], ["team"] * alone)
                if first_one in ("is reported", "stays silent"):
                    # Also the silent one's: its result was unknown, not a failure, so the copy may still come.
                    self.c._on_live(places[place]("echo-" + a, self.ANSWER))
                # Nothing is left open that could take the user's own words for a copy.
                own = places[place]("own-" + a, self.ANSWER)
                self.c._on_live(own)
                self.assertFalse(self.c._is_outgoing(own))

    def test_a_failure_leaves_the_copy_to_the_other_answer(self):
        # No receipt for the delivered one at all: only the failure of the other says whose copy was read.
        self.main_stream()
        first = self.answer_in_group("a", self.group_message("ask-a", "/agent hello"))
        second = self.answer_in_group("b", self.group_message("ask-b", "/agent hello"))
        self.c._on_live(self.group_message("echo", self.ANSWER))
        self.assertTrue(self.offered("a") and self.offered("b"))
        self.assertEqual(self.report("a", ok=False), 200)
        self.assertEqual(second.result(5), {"message_id": "echo"})
        self.assertTrue(first.result(5)["message_id"])
        self.assertEqual([m[::2] for m in self.backend.sent], [("team", "ask-a")])

    def test_the_copy_of_an_answer_that_expired_does_not_confirm_the_other_one(self):
        """The first answer was delivered, but nobody said so until its deadline. The second one fails.

        Its copy is read before that deadline, after it but before the wait has closed the offer, or later still; the
        failure comes before or after the wait ends.
        """
        self.main_stream()
        for number, (read, fails) in enumerate((
                ("before the deadline", "before the wait ends"), ("before the deadline", "after the wait ended"),
                ("before the wait ends", "before the wait ends"), ("before the wait ends", "after the wait ended"),
                ("after the wait ended", "after the wait ended"))):
            with self.subTest(read=read, fails=fails):
                a, b = "a%d" % number, "b%d" % number
                first = self.answer_in_group(a, self.group_message("ask-" + a, "/agent hello"))
                second = self.answer_in_group(b, self.group_message("ask-" + b, "/agent hello"))
                copy = self.group_message("copy" + a, self.ANSWER)
                for now in ("before the deadline", "before the wait ends", "after the wait ended"):
                    if now == "before the wait ends":
                        self.pass_deadline(a)
                    elif now == "after the wait ended":
                        # Neither the copy nor the other answer has ended this one ahead of its wait.
                        self.assertTrue(self.offered(a))
                        self.assertFalse(first.done())
                        self.assertEqual(self.report(a, message_id="om_late"), 409)
                        self.expire(a)
                        self.assertTrue(first.result(5)["message_id"])
                    if read == now:
                        self.assertTrue(self.offered(b))
                        self.c._on_live(copy)
                        self.assertTrue(self.c._is_outgoing(copy))
                    if fails == now:
                        self.assertTrue(self.offered(b))
                        self.assertEqual(self.report(b, ok=False), 200)
                        self.assertTrue(second.result(5)["message_id"])
                self.assertEqual({m[2] for m in self.backend.sent}, {"ask-" + a, "ask-" + b})
                self.assertEqual(len(self.backend.sent), 2)
                self.backend.sent.clear()

    def test_a_report_that_settles_whose_copy_it_was_comes_too_late_for_an_answer_past_its_deadline(self):
        self.main_stream()
        for number, outcome in enumerate(({"ok": False}, {"message_id": "om_b", "text": "other words"})):
            with self.subTest(**outcome):
                a, b = "a%d" % number, "b%d" % number
                first = self.answer_in_group(a, self.group_message("ask-" + a, "/agent hello"))
                second = self.answer_in_group(b, self.group_message("ask-" + b, "/agent hello"))
                self.c._on_live(self.group_message("copy" + a, self.ANSWER))
                self.pass_deadline(a)
                self.assertEqual(self.report(b, **outcome), 200)
                self.assertTrue(second.result(5)["message_id"])
                # The copy can only be the first one's now, but that one goes the way of its deadline all the same.
                self.assertTrue(self.offered(a))
                self.assertFalse(first.done())
                self.expire(a)
                self.assertNotEqual(first.result(5)["message_id"], "copy" + a)
                self.assertEqual(self.backend.sent[-1][2], "ask-" + a)

    def test_a_deadline_that_passes_while_a_copy_is_looked_at_has_passed(self):
        """The copy is read in time, but only counts once nobody else can change the delivery."""
        self.main_stream()
        look = self.c._echo_place

        def ask_for_the_mode(copy, ref):
            with mock.patch.object(self.c, "_echo_place", side_effect=lambda *m: (self.pass_deadline(ref), look(*m))[1]):
                self.c.on_message(copy)

        def wait_for_the_lock(copy, ref):
            looked = threading.Event()
            with mock.patch.object(self.c, "_echo_place", side_effect=lambda *m: (look(*m), looked.set())[0]):
                with self.c._outbound_lock:
                    reading = self.executor.submit(self.c.on_message, copy)
                    self.assertTrue(looked.wait(5))
                    self.pass_deadline(ref)
                reading.result(10)

        def wait_for_the_database(copy, ref):
            self.while_another_connection_writes(lambda: self.c.on_message(copy), ref)

        for read in (ask_for_the_mode, wait_for_the_lock, wait_for_the_database):
            with self.subTest(read.__name__):
                ref, sent = read.__name__, len(self.backend.sent)
                send = self.answer_in_group(ref, self.group_message("ask-" + ref, "/agent hello"))
                read(self.group_message("copy-" + ref, self.ANSWER), ref)
                self.assertTrue(self.offered(ref))
                self.assertFalse(send.done())
                self.expire(ref)
                self.assertNotEqual(send.result(5)["message_id"], "copy-" + ref)
                self.assertEqual([m[2] for m in self.backend.sent[sent:]], ["ask-" + ref])

    def test_a_deadline_that_passes_while_a_failure_is_recorded_has_passed(self):
        """Two same answers and one copy; the second one's failure is reported in time, but has to wait to be recorded."""
        self.main_stream()
        for number, (late, status) in enumerate((("a", 200), ("b", 409))):
            with self.subTest(late=late):
                a, b, sent = "a%d" % number, "b%d" % number, len(self.backend.sent)
                first = self.answer_in_group(a, self.group_message("ask-" + a, "/agent hello"))
                second = self.answer_in_group(b, self.group_message("ask-" + b, "/agent hello"))
                self.c._on_live(self.group_message("copy-" + a, self.ANSWER))
                self.assertEqual(self.while_another_connection_writes(
                    lambda: self.report(b, ok=False), a if late == "a" else b), status)
                self.assertTrue(self.offered(a))
                self.assertFalse(first.done())
                self.assertEqual(self.offered(b), late == "b")
                for ref, send in ((b, second), (a, first)):
                    if self.offered(ref):
                        self.expire(ref)
                    self.assertNotEqual(send.result(5)["message_id"], "copy-" + a)
                self.assertEqual([m[2] for m in self.backend.sent[sent:]], ["ask-" + b, "ask-" + a])

    def test_a_quote_tells_two_same_answers_apart(self):
        self.main_stream()
        first = self.answer_in_group("a", self.group_message("ask-a", "/agent hello"))
        second = self.answer_in_group("b", self.group_message("ask-b", "/agent hello"))
        self.c._on_live(self.quoting("echo-b", self.ANSWER, "ask-b"))
        self.assertEqual(second.result(5), {"message_id": "echo-b"})
        self.assertTrue(self.offered("a"))
        self.c._on_live(self.group_message("echo-a", self.ANSWER))
        self.assertEqual(first.result(5), {"message_id": "echo-a"})
        self.assertEqual(self.backend.sent, [])

    def test_naming_the_topic_is_no_quote_of_the_request_that_opened_it(self):
        self.backend.is_thread_chat = lambda chat: False
        first = self.answer_in_group("a", self.group_message("ask-a", "/agent hello"))
        second = self.answer_in_group("b", self.in_topic("ask-b", "/agent hello", "ask-a"))
        # Every message sent to the topic names its root, whichever of the two it answers.
        self.c._on_live(self.in_topic("echo-1", self.ANSWER, "ask-a"))
        self.assertTrue(self.offered("a") and self.offered("b"))
        self.c._on_live(self.in_topic("echo-2", self.ANSWER, "ask-a"))
        self.assertEqual({first.result(5)["message_id"], second.result(5)["message_id"]}, {"echo-1", "echo-2"})

    def test_the_answer_larkx_sends_itself_is_no_copy_of_the_other_one(self):
        # A route without a suffix sends the very words that the other answer still waits for.
        routes = os.path.join(self.directory.name, "routes.json")
        with open(routes, "w", encoding="utf-8") as f:
            json.dump({"agent_defaults": {"suffix": ""}, "routes": []}, f)
        os.chmod(routes, 0o600)
        self.c.configure_routes(load_route_config(self.directory.name, "/agent")[0])
        real, copies = self.backend.send, []

        def send(chat, text, root, *args, **kwargs):
            ident = real(chat, text, root, *args, **kwargs)
            copies.append(self.in_topic(ident, text, root))
            self.c._on_live(copies[-1])  # The copy is faster than the answer to the request that sent it.
            return ident

        first = self.answer_in_group("a", self.in_topic("ask-a", "/agent hello", "topic-a"))
        second = self.answer_in_group("b", self.in_topic("ask-b", "/agent hello", "topic-a"))
        with mock.patch.object(self.backend, "send", side_effect=send):
            self.assertEqual(self.report("a", ok=False), 200)
            self.assertEqual(first.result(5), {"message_id": copies[0]["id"]})
        self.assertEqual([m[1] for m in self.backend.sent], [self.ANSWER])
        self.c._on_live(copies[0])
        self.assertTrue(self.c._is_outgoing(copies[0]))
        self.assertTrue(self.offered("b"))
        self.assertEqual(self.report("b", ok=False), 200)
        self.assertTrue(second.result(5)["message_id"])
        self.assertEqual(len(self.backend.sent), 2)

    def test_an_echo_is_recognized_only_where_the_answer_goes(self):
        text = self.ANSWER
        topic, quote = self.in_topic, self.quoting
        plain = self.group_message
        # name: (agent_reply_in_thread, agent_quoted_reply_target, topic group, request, real echoes, the user's own)
        cases = {
            "request in a topic": (
                True, "request", False, topic("ask", "/agent x", "a"),
                [topic("echo", text, "a"), topic("echo", text, "a", parent="ask")],
                [topic("own1", text, "b"), plain("own2", text), quote("own3", text, "a"), quote("own4", text, "ask", "a")]),
            "request in a topic, topics are off": (
                False, "request", False, topic("ask", "/agent x", "a"), [topic("echo", text, "a", parent="ask")],
                [topic("own1", text, "b", parent="ask2"), plain("own2", text)]),
            "topic opened under the request": (
                True, "request", False, plain("ask", "/agent x"), [topic("echo", text, "ask")],
                [topic("own1", text, "b"), plain("own2", text), quote("own3", text, "ask"), quote("own4", text, "other")]),
            "topic opened under a request that quotes": (
                True, "request", False, quote("ask", "/agent x", "old"), [topic("echo", text, "ask")],
                [topic("own1", text, "old"), quote("own2", text, "old"), quote("own3", text, "ask", "old")]),
            "topic opened under the quoted message": (
                True, "quoted", False, quote("ask", "/agent x", "old"), [topic("echo", text, "old")],
                [topic("own1", text, "ask"), quote("own2", text, "old"), quote("own3", text, "ask", "old")]),
            "topic group": (
                True, "request", True, topic("ask", "/agent x", "a", position=5), [quote("echo", text, "a")],
                [quote("own1", text, "b"), topic("own2", text, "own2", position=7)]),
            "main stream": (
                False, "request", False, plain("ask", "/agent x"), [plain("echo", text), quote("echo", text, "ask")],
                [quote("own1", text, "other"), topic("own2", text, "ask"), topic("own3", text, "b")]),
            "main stream, the request quotes": (
                False, "request", False, quote("ask", "/agent x", "old"),
                [plain("echo", text), quote("echo", text, "ask", "old")],
                [quote("own1", text, "old"), quote("own2", text, "other", "old"), topic("own3", text, "old")]),
        }
        runs = [(name, *setup, echo, own) for name, (*setup, echoes, own) in cases.items() for echo in echoes]
        for index, (name, in_thread, target, topic_group, request, echo, own) in enumerate(runs):
            with self.subTest(name, echo=(echo["in_topic"], echo["root"], echo["parent"])):
                self.c.reply_in_thread, self.c.quoted_reply_target = in_thread, target
                self.backend.is_thread_chat = lambda chat: topic_group
                self.backend.chat_info = lambda chat: self.group_info(topic_group)
                self.forget_chat_infos()
                ref = "p%d" % index
                # Message ids are unique for good; roots and parents that name the request follow it.
                rename = {"ask": "ask-" + ref}
                request, echo, *own = (
                    dict(m, id="%s-%s" % (m["id"], ref), root=rename.get(m["root"], m["root"]),
                         parent=rename.get(m["parent"], m["parent"])) for m in (request, echo, *own))
                send = self.answer_in_group(ref, request, text)
                for m in own:
                    self.c._on_live(m)
                    self.assertFalse(self.c._is_outgoing(m), m["id"])
                self.assertTrue(self.offered(ref))
                self.c._on_live(echo)
                self.assertTrue(self.c._is_outgoing(echo))
                self.assertEqual(send.result(5), {"message_id": echo["id"]})
        self.assertEqual(self.backend.sent, [])

    def offer_for(self, ref, request, text=ANSWER):
        """The offer of an answer to a request already received, and the call that waits for its outcome."""
        claim = self.claim_async()
        send = self.executor.submit(
            self.c.channel_send, {"ref": ref, "reply_to": request["id"], "text": text, "kind": "answer"})
        return claim.result(5)[1]["offer"], send

    def forget_chat_infos(self):
        """More than MEMBERS_CACHE_SECONDS go by, as in a long task."""
        with self.c._lock:
            for cache in (self.c._open_chat_ids, self.c._member_counts, self.c._members_cache):
                for chat, (at, *rest) in cache.items():
                    cache[chat] = (at - connector_mod.MEMBERS_CACHE_SECONDS - 1, *rest)

    def locks_are_free(self):
        """Asked from another thread, as both locks are reentrant."""
        def free():
            for lock in (self.c._session_lock, self.c._outbound_lock, self.c._lock):
                if not lock.acquire(timeout=1):
                    return False
                lock.release()
            return True
        with ThreadPoolExecutor(max_workers=1) as other:
            return other.submit(free).result(5)

    def in_background(self):
        """Whether the connector asks on its own, as in its catch-up after sign-in, and not for a call of the test."""
        thread = threading.current_thread()
        return thread is not threading.main_thread() and not thread.name.startswith("ThreadPoolExecutor")

    OFFER_FIELDS = {"ref", "body", "chat_id", "message_id", "in_thread", "requested_at", "summary", "deadline",
                    "chat_kind", "reply_to_id", "mention_targets"}

    def test_a_long_task_asks_for_the_open_chat_id_again_outside_the_locks(self):
        asked = []

        def chat_info(chat):
            if not self.in_background():
                asked.append((chat, self.locks_are_free(), time.time()))
            return self.group_info(members=3, open_chat_id="oc_example")

        self.backend.chat_info = chat_info
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        for ref, wait, lookups in (("soon", False, 0), ("late", True, 1), ("next", False, 0)):
            with self.subTest(ref):
                if wait:
                    self.forget_chat_infos()
                asked.clear()
                offer, send = self.offer_for(ref, request)
                self.assertEqual((offer["open_chat_id"], offer["chat_kind"]), ("oc_example", "group"))
                self.assertEqual(set(offer), self.OFFER_FIELDS | {"open_chat_id"})
                self.assertEqual([x[:2] for x in asked], [("team", True)] * lookups)
                # The time the lookup takes is not the sender's.
                deadline = self.c.store.outbound_delivery("channel:" + ref)["deadline"]
                self.assertTrue(all(deadline - connector_mod.OUTBOUND_REPORT_WAIT_SECONDS >= at for *_, at in asked))
                self.assertEqual(self.report(ref, message_id="om_" + ref), 200)
                self.assertEqual(send.result(5), {"message_id": "om_" + ref})

    def test_a_failed_lookup_does_not_stop_the_answer(self):
        self.backend.chat_info = mock.Mock(side_effect=TimeoutError("secret detail"))
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        with mock.patch.object(self.c, "_log") as log:
            offer, send = self.offer_for("offline", request)
        self.assertEqual(set(offer), self.OFFER_FIELDS)
        self.assertIn(mock.call("reading a chat's open_chat_id failed: TimeoutError"), log.mock_calls)
        self.assertEqual(self.report("offline", ok=False), 200)
        self.assertTrue(send.result(5)["message_id"])
        self.assertEqual([m[1] for m in self.backend.sent], [self.ANSWER + "\n\n" + self.c.suffix])

    def test_without_a_registered_sender_nothing_is_looked_up(self):
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        self.forget_chat_infos()
        asked = []
        self.backend.chat_info = lambda chat: {} if self.in_background() else asked.append(chat)
        self.c.set_outbound_contributions({})
        self.assertTrue(self.c.channel_send(
            {"ref": "alone", "reply_to": "ask", "text": self.ANSWER, "kind": "answer"})["message_id"])
        self.assertEqual(asked, [])

    def test_a_registered_sender_that_does_not_wait_costs_no_lookup(self):
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        self.forget_chat_infos()
        asked = []
        for name in ("chat_info", "chat_members", "messages_by_ids", "message_by_id"):
            setattr(self.backend, name, lambda *args, _name=name, **more: (
                None if self.in_background() else asked.append(_name)))
        with mock.patch.object(self.c, "_offer_answer", wraps=self.c._offer_answer) as offered:
            self.assertTrue(self.c.channel_send(
                {"ref": "alone", "reply_to": "ask", "text": "@路人 你好", "kind": "answer"})["message_id"])
        offered.assert_called_once()
        self.assertEqual(asked, ["chat_members"])  # Once, for the mentions of the answer larkx sends itself.

    def while_larkx_asks(self, ref, request, change):
        """What becomes of an answer when change happens during its lookups, and the offer its sender gets."""
        asked, go = threading.Event(), threading.Event()

        def chat_info(chat):
            if not self.in_background():
                asked.set()
                self.assertTrue(go.wait(10))
            return self.group_info(id=chat, open_chat_id="oc_of_the_old_session")

        self.forget_chat_infos()
        self.backend.chat_info = chat_info
        claim = self.claim_async(wait=2)
        send = self.executor.submit(self.c.channel_send, {
            "ref": ref, "reply_to": request["id"], "text": self.ANSWER, "kind": "answer"})
        self.assertTrue(asked.wait(5))
        change()
        go.set()
        return claim.result(10)[1]["offer"], send

    def switch_account(self, account):
        with self.c._session_lock, self.c._history_lock:
            self.c._stop.set()
            self.c._invalidate_session()
            self.c._begin({"id": account, "name": "x"})

    def test_an_answer_is_not_offered_for_a_session_that_is_over(self):
        """Signing out or switching accounts during the lookups takes the answer back; its claim is free again."""
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        for ref, change in (("out", lambda: self.c.logout({})), ("switched", lambda: self.switch_account("u_other"))):
            with self.subTest(ref):
                sent = len(self.backend.sent)
                offer, send = self.while_larkx_asks(ref, request, change)
                self.assertIsNone(offer)
                with self.assertRaises(RpcError) as refused:
                    send.result(5)
                self.assertEqual(refused.exception.code, connector_mod.CANNOT_SEND)
                self.assertIsNone(self.c.store.outbound_delivery("channel:" + ref))
                self.assertEqual(self.c._open_chat_ids, {})  # Nor is the answer kept for the next session.
                self.assertEqual(len(self.backend.sent), sent)
                # Nothing went out, so the same account may answer after all.
                self.switch_account(ME)
                self.assertTrue(self.c.channel_send(
                    {"ref": ref, "reply_to": "ask", "text": self.ANSWER, "kind": "answer"})["message_id"])
                self.assertEqual(len(self.backend.sent), sent + 1)

    def test_an_answer_of_an_earlier_session_of_the_same_account_is_sent_by_nobody(self):
        """Signing in again as the same person ends the session too. The hub is told that nothing went out, and the same
        answer can be claimed when it asks once more."""
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)

        def broken(*_):
            self.switch_account(ME)
            raise OSError("offline")

        for ref, failing in (("again", False), ("again, and a lookup fails", True)):
            with self.subTest(ref):
                if failing:
                    claim = self.claim_async(wait=1)
                    with mock.patch.object(self.c, "_chat_identity", side_effect=broken):
                        send = self.executor.submit(self.c.channel_send, {
                            "ref": ref, "reply_to": "ask", "text": self.ANSWER, "kind": "answer"})
                        offer = claim.result(5)[1]["offer"]
                        wait([send], 5)
                else:
                    offer, send = self.while_larkx_asks(ref, request, lambda: self.switch_account(ME))
                self.assertIsNone(offer)
                with self.assertRaises(RpcError) as refused:
                    send.result(5)
                self.assertEqual((refused.exception.code, refused.exception.message),
                                 (connector_mod.CANNOT_SEND, connector_mod.SESSION_CHANGED_ERROR))
                self.assertEqual(self.backend.sent, [])
                self.assertIsNone(self.c.store.outbound_delivery("channel:" + ref))
                self.assertFalse(self.c.store.claimed("channel:" + ref))
                offer, send = self.offer_for(ref, request)
                self.assertEqual(offer["ref"], "channel:" + ref)
                self.assertEqual(self.report(ref, message_id="om_1"), 200)
                self.assertEqual(send.result(5), {"message_id": "om_1"})
                self.assertEqual(self.backend.sent, [])

    def session_ends(self):
        """Every way a session ends."""
        return {
            "the same account signs in again": lambda: self.switch_account(ME),
            "another account signs in": lambda: self.switch_account("u_other"),
            "the user signs out": lambda: self.c.logout({}),
            "Feishu ends it": lambda: self.c._on_link("expired", self.c._account_gen),
        }

    def refused_and_asked_again(self, ref, request, offer, send):
        """Nobody has sent the answer ref, and it is offered when the hub asks once more after a new sign-in."""
        self.assertIsNone(offer)
        with self.assertRaises(RpcError) as refused:
            send.result(5)
        self.assertEqual(refused.exception.code, connector_mod.CANNOT_SEND)
        self.assertIsNone(self.c.store.outbound_delivery("channel:" + ref))
        self.assertFalse(self.c.store.claimed("channel:" + ref))
        self.assertNotIn("channel:" + ref, self.c._outbound_waits)
        self.assertEqual(self.backend.sent, [])
        self.switch_account(ME)
        offer, send = self.offer_for(ref, request)
        self.assertEqual(offer["ref"], "channel:" + ref)
        self.assertEqual(self.report(ref, message_id="om_" + ref), 200)
        self.assertEqual(send.result(5), {"message_id": "om_" + ref})
        self.assertEqual(self.backend.sent, [])
        return offer

    def test_a_session_that_ends_while_feishu_is_asked_for_the_target_gets_no_offer(self):
        for index, (name, end) in enumerate(self.session_ends().items()):
            with self.subTest(name):
                ref, root = "old%d" % index, "root%d" % index
                request = self.in_topic("ask-" + ref, "/agent hello", root)
                test_agent.CommandThreadTest.receive(self, request)
                asked, go = threading.Event(), threading.Event()

                def by_id(ident):
                    asked.set()
                    self.assertTrue(go.wait(10))
                    return dict(self.group_message(ident, "根消息"), sender="u_other")

                with mock.patch.object(self.backend, "message_by_id", side_effect=by_id):
                    claim = self.claim_async(wait=2)
                    send = self.executor.submit(self.c.channel_send, {
                        "ref": ref, "reply_to": request["id"], "text": self.ANSWER, "kind": "answer"})
                    self.assertTrue(asked.wait(5))
                    end()
                    go.set()
                    offer = claim.result(10)[1]["offer"]
                    wait([send], 5)
                    offer = self.refused_and_asked_again(ref, request, offer, send)
                self.assertEqual(offer["reply_to_id"], root)
                self.assertIsNone(self.c.store.message(root))

    def test_a_session_that_ends_while_the_hand_over_waits_gets_no_offer(self):
        """The answer waits for the lock it is handed over under when the long connection says that the session is over.
        Signing out has to wait for the hand-over instead."""
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        offer, send = self.while_the_hand_over_waits("expired", request, self.session_ends()["Feishu ends it"])
        self.refused_and_asked_again("expired", request, offer, send)

    def test_a_claim_that_ends_during_the_lookups_is_offered_nothing(self):
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)

        def claim_ends():
            end = time.time() + 10
            while self.c._outbound_waiters and time.time() < end:
                time.sleep(0.02)

        offer, send = self.while_larkx_asks("late", request, claim_ends)
        self.assertIsNone(offer)
        self.assertTrue(send.result(5)["message_id"])
        self.assertIsNone(self.c.store.outbound_delivery("channel:late"))
        self.assertEqual([m[1] for m in self.backend.sent], [self.ANSWER + "\n\n" + self.c.suffix])

    def test_signing_out_and_offering_wait_for_each_other(self):
        """The session cannot end between the last look at it and the hand-over."""
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        create, held = self.c.store.create_outbound_delivery, []

        def is_held(lock):
            free = lock.acquire(timeout=0.2)
            if free:
                lock.release()
            return not free

        def look(when):
            with ThreadPoolExecutor(max_workers=1) as other:
                # Signing out needs both, an expiry only the second.
                held.append((when, *(other.submit(is_held, x).result(5) for x in (self.c._session_lock, self.c._lock))))

        def created(compose):
            look("offered")
            woken = self.c._outbound_waiters[0]["event"]
            wake = woken.set
            woken.set = lambda: (look("woken"), wake())
            return create(compose)

        with mock.patch.object(self.c.store, "create_outbound_delivery", side_effect=created):
            offer, send = self.offer_for("held", request)
        self.assertEqual(held, [("offered", True, True), ("woken", True, True)])
        self.assertEqual(self.report("held", message_id="om_1"), 200)
        send.result(5)

    def test_an_open_chat_id_of_an_earlier_session_is_not_given(self):
        def facts(chat):
            with self.assertRaises(connector_mod.SessionOver):
                self.c._chat_facts(chat)
            return ""

        for name, ask in (("open id", self.c._chat_open_id), ("facts", facts)):
            with self.subTest(name):
                def chat_info(chat):
                    self.c._invalidate_session()
                    return {"id": chat, "kind": "group", "open_chat_id": "oc_of_the_old_session"}

                self.backend.chat_info = chat_info
                self.assertEqual(ask("team"), "")
                self.assertEqual((self.c._open_chat_ids, self.c._member_counts), ({}, {}))
                self.switch_account(ME)

    def test_an_offer_for_a_direct_chat(self):
        """The numeric id is enough; an oc_… id Feishu gives comes along. The other person's name never does."""
        direct = lambda ident, **more: tc.message(  # noqa: E731
            ident, "direct", **{"position": 5, **more}, sender=ME, text="/agent hello")
        in_topic = {"position": -2, "root": "root", "parent": "root", "in_topic": True}
        self.c.store.name_chat("direct", "示例联系人")
        self.c.on_message(tc.message("root", "direct", 1, sender="u_other", text="根消息"))
        for index, (kind, in_thread, place, target, info) in enumerate((
                ("dm", True, {}, "ask", {"open_chat_id": "oc_direct"}), ("dm", True, {}, "ask", {}),
                ("dm", False, {}, None, {}), ("dm", False, in_topic, "root", {}), ("dm", True, in_topic, "root", {}),
                ("bot", True, {}, "ask", {}), ("official", False, {}, None, {}))):
            with self.subTest(kind, in_thread=in_thread, target=target, info=info):
                ref = "d%d" % index
                self.c.reply_in_thread = in_thread
                self.backend.chat_info = lambda chat: {"kind": "dm", **info}
                self.forget_chat_infos()
                request = direct("ask-" + ref, **place)
                test_agent.CommandThreadTest.receive(self, request)
                self.c.store._do("UPDATE chats SET kind = ? WHERE id = 'direct'", kind)
                offer, send = self.offer_for(ref, request)
                target = request["id"] if target == "ask" else target
                self.assertEqual(set(offer), self.OFFER_FIELDS - (set() if target else {"reply_to_id"}) | set(info))
                self.assertEqual(
                    (offer["chat_id"], offer["chat_kind"], offer["message_id"], offer["in_thread"], offer.get("reply_to_id"),
                     offer.get("open_chat_id")),
                    ("direct", "dm", request["id"], target is not None, target, info.get("open_chat_id")))
                self.assertNotIn("示例联系人", json.dumps(offer, ensure_ascii=False))
                # The copy in that place confirms it, whoever reads it back.
                self.c._on_live(text_echo("echo-" + ref, "direct", self.ANSWER, chat_type=1, **(
                    {"position": -4, "root_id": target, "parent_id": target} if target else {"position": 9})))
                self.assertEqual(send.result(5), {"message_id": "echo-" + ref})
        self.assertEqual(self.backend.sent, [])

    def stays_with_larkx(self, ref, request, text=ANSWER):
        """larkx answers request itself although a sender is waiting, which is offered nothing."""
        claim, sent = self.claim_async(wait=1), len(self.backend.sent)
        result = self.c.channel_send({"ref": ref, "reply_to": request["id"], "text": text, "kind": "answer"})
        self.assertEqual(claim.result(5)[1], {"offer": None})
        self.assertIsNone(self.c.store.outbound_delivery("channel:" + ref))
        self.assertTrue(result["message_id"])
        self.assertEqual([m[:2] for m in self.backend.sent[sent:]], [(request["chat"], text + "\n\n" + self.c.suffix)])

    def test_a_chat_that_is_not_what_it_was_taken_for_is_not_offered(self):
        """Feishu's answer names another chat or another kind, or the messages disagree: no sender is told where to post.
        That holds for an answer Feishu gives now and for one that either lookup has kept."""
        right = {"id": "team", "kind": "group", "open_chat_id": "oc_team"}
        for name, info in (("another chat", {**right, "id": "elsewhere", "open_chat_id": "oc_elsewhere"}),
                           ("another kind", {**right, "kind": "dm"})):
            for kept_by in (None, self.c._chat_open_id, lambda chat: self.c._chat_member_count({"chat": chat})):
                with self.subTest(name, kept_by=kept_by):
                    ref = "k%d" % len(self.backend.sent)
                    request = self.group_message("ask-" + ref, "/agent hello")
                    self.backend.chat_info = lambda chat: dict(right)
                    test_agent.CommandThreadTest.receive(self, request)
                    self.forget_chat_infos()
                    self.backend.chat_info = lambda chat: dict(info)
                    if kept_by is not None:
                        self.assertFalse(kept_by("team"))
                    self.stays_with_larkx(ref, request)

    def test_messages_that_disagree_about_the_chat_stop_the_offer(self):
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        self.c.store._do("UPDATE messages SET said_kind = 'dm' WHERE id = 'ask'")
        self.stays_with_larkx("odd", request)

    def test_a_fetched_message_that_disagrees_about_the_chat_stops_the_offer(self):
        request = self.in_topic("ask", "/agent hello", "far")
        test_agent.CommandThreadTest.receive(self, request)
        root = dict(self.group_message("far", "根消息"), sender="u_other", chat_kind="dm")
        with mock.patch.object(self.backend, "message_by_id", side_effect=lambda _: root, create=True):
            self.stays_with_larkx("far", request)

    def test_only_a_message_known_to_be_in_the_chat_is_answered_under(self):
        """The sender replies to that message wherever it is, so an answer whose target is in another chat, in another
        kind of chat, withdrawn or not to be found stays with larkx. Nothing Feishu says of it is kept."""
        for name, kept, there in (
                ("in another chat", False, {"chat": "elsewhere"}), ("kept, in another chat", True, {"chat": "elsewhere"}),
                ("of another kind", False, {"chat_kind": "dm"}), ("recalled", False, {"recalled": True}),
                ("deleted", False, {"deleted": True}), ("kept, recalled", True, {"recalled": True}),
                ("kept, deleted", True, {"deleted": True}), ("not found", False, None),
                ("the lookup fails", False, TimeoutError("secret detail"))):
            with self.subTest(name):
                ident = "far-" + name
                found = dict(self.group_message(ident, "根消息"), sender="u_other", **there) if isinstance(there, dict) else there
                if kept:
                    self.c.on_message(dict(found, recalled=False, deleted=False))
                    if found.get("recalled") or found.get("deleted"):
                        self.c._on_live(found)
                request = self.in_topic("ask-" + name, "/agent hello", ident)
                test_agent.CommandThreadTest.receive(self, request)
                with mock.patch.object(self.backend, "message_by_id", side_effect=[found]) as asked, \
                        mock.patch.object(self.c, "_log") as log:
                    self.stays_with_larkx(name, request)
                self.assertEqual(asked.call_count, 0 if kept else 1)
                self.assertEqual(self.c.store.message(ident) is not None, kept)
                self.assertNotIn("secret detail", str(log.mock_calls))

    def while_the_hand_over_waits(self, ref, request, change):
        """The offer of an answer, or None, and the call that waits, when change happens after every lookup and before
        the answer gets the lock it is handed over under."""
        lock, looked_up, go, waits, sender = self.c._outbound_lock, threading.Event(), threading.Event(), threading.Event(), []
        look_up = self.c._expected_mentions

        class Watched:
            def acquire(self, *args, **more):
                if threading.get_ident() in sender:
                    waits.set()
                return lock.acquire(*args, **more)

            def release(self):
                lock.release()

            def __enter__(self):
                return self.acquire()

            def __exit__(self, *_):
                self.release()

        def last_lookup(*args):
            found = look_up(*args)
            sender.append(threading.get_ident())
            looked_up.set()
            self.assertTrue(go.wait(10))
            return found

        claim = self.claim_async(wait=2)
        with mock.patch.object(self.c, "_outbound_lock", Watched()), \
                mock.patch.object(self.c, "_expected_mentions", side_effect=last_lookup):
            send = self.executor.submit(self.c.channel_send, {
                "ref": ref, "reply_to": request["id"], "text": self.ANSWER, "kind": "answer"})
            self.assertTrue(looked_up.wait(5))
            with lock:
                go.set()
                self.assertTrue(waits.wait(5))
                self.assertFalse(send.done())
                change()
            return claim.result(10)[1]["offer"], send

    def test_what_is_withdrawn_while_the_hand_over_waits_is_not_told_to_the_sender(self):
        """Feishu's push comes in when the lookups are done and the answer only waits for the lock."""
        for index, (what, state, pruned) in enumerate(itertools.product(
                ("root", "ask"), ("recalled", "deleted"), (False, True))):
            with self.subTest(what, state=state, pruned=pruned):
                ref, sent = "held%d" % index, len(self.backend.sent)
                root = dict(self.group_message("root-" + ref, "根消息"), sender="u_other")
                self.c.on_message(root)
                request = self.in_topic("ask-" + ref, "/agent " + self.SECRET, root["id"])
                test_agent.CommandThreadTest.receive(self, request)
                gone = {"root": root, "ask": request}[what]
                offer, send = self.while_the_hand_over_waits(ref, request, lambda: (
                    self.withdrawn_and_pruned(gone, state) if pruned else self.c._on_live(dict(gone, **{state: True}))))
                if what == "root" or pruned:
                    # Nobody can answer under it, or nothing says any more whether it was withdrawn.
                    self.assertIsNone(offer)
                    self.assertIsNone(self.c.store.outbound_delivery("channel:" + ref))
                    self.assertTrue(send.result(5)["message_id"])
                    self.assertEqual([m[1] for m in self.backend.sent[sent:]], [self.ANSWER + "\n\n" + self.c.suffix])
                    continue
                self.assertEqual((offer["reply_to_id"], offer["summary"]), (root["id"], self.ANSWER))
                self.assertNotIn(self.SECRET, json.dumps(offer, ensure_ascii=False))
                self.assertEqual(self.report(ref, message_id="om_1"), 200)
                send.result(5)

    def withdrawn_and_pruned(self, gone, state="recalled"):
        """Feishu's push says that gone was withdrawn, and then the message is too old to be kept any longer."""
        self.c._on_live(dict(gone, **{state: True}))
        self.assertTrue(self.c.store.message(gone["id"])[state])
        self.c.store._do("UPDATE messages SET at = 1 WHERE id = ?", gone["id"])
        self.c._started_at = self.c._last_prune = 0.0
        self.c._prune()
        self.assertIsNone(self.c.store.message(gone["id"]))

    def test_a_chat_that_turns_out_to_be_another_while_the_hand_over_waits_is_not_offered(self):
        changes = {
            "another kind": lambda ident: self.c._on_live(
                dict(self.group_message("late", "x"), chat_kind="dm", sender="u_other")),
            "the message is in another chat": lambda ident: self.c._on_live(
                dict(self.group_message(ident, "别的会话"), chat="elsewhere", sender="u_other")),
            # Nothing in larkx moves a message; the offer does not rely on that.
            "the request is in another chat": lambda ident: self.c.store._do(
                "UPDATE messages SET chat = 'elsewhere' WHERE root = ?", ident),
        }
        for index, (name, change) in enumerate(reversed(changes.items())):
            with self.subTest(name):
                ref, ident, sent = "turned%d" % index, "far%d" % index, len(self.backend.sent)
                request = self.in_topic("ask-" + ref, "/agent hello", ident)
                test_agent.CommandThreadTest.receive(self, request)
                offer, send = self.while_the_hand_over_waits(ref, request, lambda: change(ident))
                self.assertIsNone(offer)
                self.assertIsNone(self.c.store.outbound_delivery("channel:" + ref))
                self.assertTrue(send.result(5)["message_id"])
                self.assertEqual([m[:2] for m in self.backend.sent[sent:]], [("team", self.ANSWER + "\n\n" + self.c.suffix)])

    def test_a_message_that_disagrees_and_comes_during_the_lookup_stops_the_offer(self):
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)

        def mentions(*args, strict=False, **_):
            if strict:  # The last lookup of an offer.
                self.c.store.add_message(dict(self.group_message("late", "x"), chat_kind="dm"), "我", True)
            return []

        with mock.patch.object(self.c, "_context_mentions", side_effect=mentions):
            self.stays_with_larkx("late", request, "@路人 看")

    def test_the_offer_names_the_message_larkx_itself_answers_under(self):
        topic, quote, plain = self.in_topic, self.quoting, self.group_message
        # name: (agent_reply_in_thread, agent_quoted_reply_target, request, whether in a topic, the message answered under)
        cases = {
            "topic opened under the request": (True, "request", plain("ask", "/agent 一"), True, "ask"),
            "request in a topic": (True, "request", topic("ask", "/agent 二", "root"), True, "root"),
            "request deep in a topic": (True, "request", topic("ask", "/agent 三", "root", parent="other"), True, "root"),
            "request in a topic, topics are off": (False, "request", topic("ask", "/agent 四", "root"), True, "root"),
            "main stream": (False, "request", plain("ask", "/agent 五"), False, "ask"),
            "main stream, the request quotes": (False, "request", quote("ask", "/agent 六", "old"), False, "ask"),
            "main stream, quoted target": (False, "quoted", quote("ask", "/agent 七", "old"), False, "ask"),
            "topic, the request quotes": (True, "request", quote("ask", "/agent 八", "old"), True, "ask"),
            "topic under the quoted message": (True, "quoted", quote("ask", "/agent 九", "old"), True, "old"),
        }
        self.backend.is_thread_chat = lambda chat: False
        for ident in ("root", "old", "other"):
            self.c.on_message(dict(self.group_message(ident, "别人的话"), sender="u_other"))
        for index, (name, (in_thread, quoted, request, threaded, target)) in enumerate(cases.items()):
            with self.subTest(name):
                self.c.reply_in_thread, self.c.quoted_reply_target = in_thread, quoted
                ref = "u%d" % index
                request["id"] = "ask-" + ref
                target = request["id"] if target == "ask" else target
                test_agent.CommandThreadTest.receive(self, request)
                offer, send = self.offer_for(ref, request)
                self.assertEqual((offer["message_id"], offer["in_thread"]), (request["id"], threaded))
                self.assertEqual(set(offer), self.OFFER_FIELDS - (set() if threaded else {"reply_to_id"}))
                self.assertEqual(offer.get("reply_to_id"), target if threaded else None)
                self.assertNotIn("别人的话", json.dumps(offer, ensure_ascii=False))
                self.assertEqual(self.c.store.outbound_delivery("channel:" + ref)["anchor"],
                                 "topic:" + target if threaded else MAIN_STREAM)
                # Given back, larkx sends the answer under that very message.
                self.assertEqual(self.report(ref, ok=False), 200)
                self.assertTrue(send.result(5)["message_id"])
                self.assertEqual(self.backend.sent[-1][2], target)

    def test_a_topic_group_is_answered_only_inside_its_topics(self):
        """As Feishu's gateway gives the messages: both numbers of a topic group's type, replies with a position like that
        of a quote in the main stream, and a first message without a sign of its topic when its chat's mode could not be
        looked up. Whatever larkx is set to, the answer goes to the topic of the request, and only its copy there counts,
        also when the mode cannot be looked up any more by then."""
        def raw(ident, text, root="", *, chat_type, marked=True, **more):
            where = {"root_id": root, "parent_id": root, "scope": "topic", "anchor": root} if root else {
                "scope": "topic", "anchor": ident} if marked else {}
            return text_echo(ident, "team", text, chat_type=chat_type, **{"position": 7, **where, **more})

        # name: (the request's root, the other fields of the request)
        requests = {"first message": ("", {}), "first message, mode unknown": ("", {"marked": False}),
                    "reply": ("root", {}), "reply to a reply": ("root", {"parent_id": "other"}),
                    "reply with a thread id": ("root", {"anchor": "thread-1"})}
        modes = {"known": lambda chat: True, "not known when asked": lambda chat: False}
        runs = itertools.product(requests.items(), (2, 3), (True, False), ("request", "quoted"), modes.items())
        for index, ((name, (root, more)), chat_type, in_thread, quoted, (mode, is_thread_chat)) in enumerate(runs):
            with self.subTest(name, chat_type=chat_type, in_thread=in_thread, quoted=quoted, mode=mode):
                ref, sent = "g%d" % index, len(self.backend.sent)
                self.c.reply_in_thread, self.c.quoted_reply_target = in_thread, quoted
                self.backend.is_thread_chat = is_thread_chat
                self.backend.chat_info = lambda chat: self.group_info(True)
                self.forget_chat_infos()
                request = raw("ask-" + ref, "/agent hello", root, chat_type=chat_type, **more)
                test_agent.CommandThreadTest.receive(self, request)
                offer, send = self.offer_for(ref, request, "@示例同事 " + self.ANSWER)
                target = root or request["id"]
                self.assertEqual(set(offer), self.OFFER_FIELDS)
                self.assertEqual(
                    (offer["chat_id"], offer["chat_kind"], offer["message_id"], offer["in_thread"], offer["reply_to_id"]),
                    ("team", "group", request["id"], True, target))
                self.assertEqual(self.c.store.outbound_delivery("channel:" + ref)["anchor"], "topic:" + target)
                self.backend.is_thread_chat = modes["not known when asked"]
                self.backend.chat_info = mock.Mock(side_effect=TimeoutError("offline"))
                self.forget_chat_infos()
                words = [("7001", "@示例同事"), " " + self.ANSWER]
                place = {"chat_type": chat_type, "position": 9, "scope": "topic"}
                for own, elements, where in (
                        ("topic", words, {"anchor": "own-topic-" + ref}),
                        ("elsewhere", words, {"root_id": "elsewhere", "parent_id": "elsewhere", "anchor": "elsewhere"}),
                        ("other", [("7002", "@示例机器人"), words[1]], {"root_id": target, "parent_id": target, "anchor": target})):
                    copy = text_echo("own-%s-%s" % (own, ref), "team", *elements, **place, **where)
                    self.c._on_live(copy)
                    self.assertFalse(self.c._is_outgoing(copy), own)
                self.assertTrue(self.offered(ref))
                self.c._on_live(text_echo(
                    "echo-" + ref, "team", *words, **place, root_id=target, parent_id=target, anchor=target))
                self.assertEqual(send.result(5), {"message_id": "echo-" + ref})
                self.assertEqual(len(self.backend.sent), sent)

    def test_an_answer_to_the_main_stream_needs_the_mode_of_the_group(self):
        """Without a target the sender would open a new topic if this is a topic group after all."""
        self.main_stream()
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        # Feishu does not answer, or calls the chat a group of a mode larkx does not know.
        for ref, said in (("offline", TimeoutError("secret detail")), ("new mode", {"kind": "group"})):
            with self.subTest(ref), mock.patch.object(self.c, "_log") as log:
                self.backend.chat_info = mock.Mock(side_effect=[said] * 9)
                self.forget_chat_infos()
                self.stays_with_larkx(ref, request)
                self.assertIn(
                    mock.call("external send skipped: whether the chat is a topic group is not known"), log.mock_calls)
        self.backend.chat_info = lambda chat: self.group_info()
        self.forget_chat_infos()
        offer, send = self.offer_for("known", request)
        self.assertEqual(set(offer), self.OFFER_FIELDS - {"reply_to_id"})
        self.assertFalse(offer["in_thread"])
        self.assertEqual(self.report("known", message_id="om_1"), 200)
        send.result(5)

    def out_of_reach(self):
        """Feishu does not say any more what the mode of a chat is; LarkAgentX then takes it for an ordinary one."""
        self.backend.chat_info = mock.Mock(side_effect=TimeoutError("offline"))
        self.backend.is_thread_chat = lambda chat: False
        self.forget_chat_infos()

    def in_topic_group(self, ident, text, root="", position=7):
        """A message of a topic group whose mode was not known when it came in: a reply looks like a quote then."""
        return self.group_message(ident, text, position, root=root, parent=root)

    def test_an_answer_in_a_topic_group_goes_out_once_and_in_one_place(self):
        """The offer, its read-back and larkx's own message agree about the topic, also when Feishu told the mode of the
        chat only before the offer, and also after a restart."""
        self.c.reply_in_thread = False
        self.c.on_message(dict(self.in_topic_group("root", "根消息"), sender="u_other"))
        own = self.backend.send = mock.Mock(side_effect=self.backend.send)
        for index, (root, outcome) in enumerate(itertools.product(
                ("root", ""), ("read back", "given back", "deadline", "not offered", "restart, read back", "restart, deadline"))):
            with self.subTest(outcome, root=root):
                ref, sent = "once%d" % index, len(self.backend.sent)
                request = self.in_topic_group("ask-" + ref, "/agent hello", root)
                target, body = root or request["id"], "@示例同事 " + ref
                echo = text_echo("echo-" + ref, "team", ("7001", "@示例同事"), " " + ref, chat_type=2, position=9,
                                 root_id=target, parent_id=target, scope="topic", anchor=target)
                self.backend.is_thread_chat = lambda chat: False
                self.backend.chat_info = lambda chat: self.group_info(True)
                self.forget_chat_infos()
                test_agent.CommandThreadTest.receive(self, request)
                if outcome == "not offered":
                    with mock.patch.object(self.c, "_expected_mentions", side_effect=TimeoutError("offline")):
                        self.stays_with_larkx(ref, request, body)
                elif outcome.startswith("restart"):
                    self.deliver_row(ref, ttl=25 if "read back" in outcome else 0, text=body, request=request["id"],
                                     anchor="topic:" + target, mentions={"7001": ["示例同事"]}, topic_group=True)
                    self.out_of_reach()
                    if "read back" in outcome:
                        self.c.on_message(echo)
                    send = self.answer_again(ref, body)
                else:
                    offer, send = self.offer_for(ref, request, body)
                    self.assertEqual((offer["in_thread"], offer["reply_to_id"]), (True, target))
                    self.out_of_reach()
                    if outcome == "read back":
                        self.c._on_live(echo)
                    elif outcome == "given back":
                        self.assertEqual(self.report(ref, ok=False), 200)
                    else:
                        self.pass_deadline(ref)
                        self.expire(ref)
                if "read back" in outcome:
                    self.assertEqual(send.result(5), {"message_id": echo["id"]})
                    self.assertEqual(len(self.backend.sent), sent)
                    self.assertTrue(self.c._is_outgoing(echo))
                    continue
                if outcome != "not offered":
                    self.assertTrue(send.result(5)["message_id"])
                self.assertEqual(self.backend.sent[sent:], [("team", body + "\n\n" + self.c.suffix, target)])
                self.assertIs(own.call_args.kwargs["thread_chat"], True)  # Nobody has to find that out again.

    def test_what_a_hook_makes_of_an_offered_answer_keeps_the_mode_of_the_chat(self):
        """The route has a hook only since the offer. Whatever that hook gives goes where the offer said."""
        post, image = {"title": "", "content": [{"tag": "markdown", "text": "好"}]}, {"kind": "image"}
        for index, (mode, (name, result, method)) in enumerate(itertools.product((True, False, None), (
                ("a post", {"post": post}, "send_post"),
                ("a post with a banner", {"post": dict(post, banner_path=os.path.realpath(self.sock_path))}, "send_post"),
                ("a picture", {"image_path": "shot.png"}, "send_image"),
                ("a refused post", {"post": post, "fail_closed": {"fallback_text": "看不了"}}, "send"),
                ("its own message with a receipt", {"message_id": "om_hook", "receipt_text": "已发送"}, "send"),
                ("other words", {"fallback_text": "看不了"}, "send")))):
            with self.subTest(name, mode=mode), mock.patch.object(connector_mod.outbound, "load", return_value=image):
                ref, methods = "hook%d" % index, {k: mock.Mock(return_value="om_" + k) for k in ("send", "send_post", "send_image")}
                if name == "a refused post":
                    methods["send_post"].side_effect = SendRejectedError(code=1, message="", status=None)
                request = self.in_topic_group("ask-" + ref, "/agent hello")
                test_agent.CommandThreadTest.receive(self, request)
                self.deliver_row(ref, ttl=0, request=request["id"], anchor="topic:elsewhere", topic_group=mode)
                with mock.patch.multiple(self.backend, create=True, **methods):
                    self.c._channel_out("channel:" + ref, "team", "正文", request["id"], account=ME, reply_in_thread=False,
                                        render=lambda: dict(result))
                (chat, _, root), more = methods[method].call_args
                self.assertEqual((chat, root, more.get("reply_in_thread", True)), ("team", "elsewhere", True))
                self.assertIs(more.get("thread_chat"), mode)

    def test_an_answer_goes_out_once_when_nobody_knows_the_mode_of_the_group(self):
        """An answer that goes to the same place in every kind of group is offered all the same. In a topic group its copy
        looks like a quote of the request, and is no copy only if Feishu says by then that the group is an ordinary one."""
        self.c.reply_in_thread = True
        for ref, said, recognized in (("nobody knows", None, True), ("a topic group", True, True), ("ordinary", False, False)):
            with self.subTest(ref):
                self.out_of_reach()
                request, sent = self.in_topic_group("ask-" + ref, "/agent hello"), len(self.backend.sent)
                test_agent.CommandThreadTest.receive(self, request)
                offer, send = self.offer_for(ref, request)
                self.assertEqual((offer["in_thread"], offer["reply_to_id"]), (True, request["id"]))
                self.assertIsNone(self.c.store.outbound_delivery("channel:" + ref)["topic_group"])
                if said is not None:
                    self.backend.chat_info = lambda chat: self.group_info(said)
                elsewhere = self.in_topic_group("other-" + ref, self.ANSWER, "elsewhere")
                self.c._on_live(elsewhere)
                self.assertFalse(self.c._is_outgoing(elsewhere))
                echo = self.in_topic_group("echo-" + ref, self.ANSWER, request["id"])
                self.c._on_live(echo)
                self.assertEqual(self.c._is_outgoing(echo), recognized)
                if not recognized:
                    self.assertEqual(self.report(ref, message_id="om_1"), 200)
                self.assertEqual(send.result(5), {"message_id": echo["id"] if recognized else "om_1"})
                self.assertEqual(len(self.backend.sent), sent)
        # A reply is answered under itself in an ordinary group and under its topic's first message in a topic group.
        self.out_of_reach()
        request = self.in_topic_group("ask-reply", "/agent hello", "root")
        test_agent.CommandThreadTest.receive(self, request)
        self.stays_with_larkx("reply", request)

    def test_a_quote_of_the_request_confirms_an_answer_whose_mode_was_never_kept(self):
        """Offered to the main stream when the mode was not known, and Feishu cannot be asked now either."""
        self.main_stream()
        request = self.group_message("ask-old", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        self.deliver_row("old", ttl=25, text=self.ANSWER, request="ask-old", anchor=connector_mod.MAIN_STREAM)
        self.assertIsNone(self.c.store.outbound_delivery("channel:old")["topic_group"])
        self.out_of_reach()
        echo = self.quoting("echo-old", self.ANSWER, "ask-old")
        self.c.on_message(echo)
        self.assertEqual(self.answer_again("old").result(5), {"message_id": "echo-old"})
        self.assertEqual(self.backend.sent, [])

    def test_a_known_ordinary_group_stays_one_for_the_read_back(self):
        """The user quotes the request with the very words of its answer when the mode cannot be looked up any more."""
        self.c.reply_in_thread = True
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        offer, send = self.offer_for("known", request)
        self.out_of_reach()
        own = self.quoting("own", self.ANSWER, "ask")
        self.c._on_live(own)
        self.assertFalse(self.c._is_outgoing(own))
        self.assertTrue(self.offered("known"))
        self.assertEqual(self.report("known", message_id="om_1"), 200)
        send.result(5)

    def test_what_feishu_says_of_the_target_and_what_larkx_has_must_both_fit(self):
        """The message arrives while Feishu is asked for it, and one of the two copies says what the other does not."""
        contradictions = {"in another chat": {"chat": "elsewhere"}, "of another kind": {"chat_kind": "dm"},
                          "of no known kind": {"chat_kind_unknown": True}, "recalled": {"recalled": True},
                          "deleted": {"deleted": True}, "a system line": {"type": "SYSTEM"}, "another message": {"id": "x"}}
        for index, ((name, wrong), wrong_one) in enumerate(itertools.product(
                contradictions.items(), ("Feishu's", "larkx's", "neither"))):
            if name == "another message" and wrong_one == "larkx's":
                continue  # Then larkx has none.
            with self.subTest(name, wrong_one=wrong_one):
                ref, ident = "both%d" % index, "far%d" % index
                fine = dict(self.group_message(ident, "根消息"), sender="u_other")
                request = self.in_topic("ask-" + ref, "/agent hello", ident)
                test_agent.CommandThreadTest.receive(self, request)

                def by_id(_):
                    self.c.on_message(dict(fine, **wrong) if wrong_one == "larkx's" else fine)
                    return dict(fine, **wrong) if wrong_one == "Feishu's" else fine

                with mock.patch.object(self.backend, "message_by_id", side_effect=by_id):
                    if wrong_one == "neither":
                        offer, send = self.offer_for(ref, request)
                        self.assertEqual(offer["reply_to_id"], ident)
                        self.assertEqual(self.report(ref, message_id="om_" + ref), 200)
                        send.result(5)
                    else:
                        self.stays_with_larkx(ref, request)
                # What the odd copies say of the chat must not stop the next case.
                self.c.store._do("DELETE FROM messages WHERE id = ?", ident)
                self.c.store._do("UPDATE chats SET kind = 'group' WHERE id = 'team'")

    def test_a_target_withdrawn_and_pruned_during_its_lookup_is_not_answered_under(self):
        """Feishu gave the message before it was withdrawn, and by the hand-over larkx has no trace of either."""
        def pruned_elsewhere(root):
            self.c._on_live(dict(root, recalled=True))
            other = Store(os.path.join(self.directory.name, "larkx.db"))
            self.addCleanup(other.close)
            other._do("UPDATE messages SET at = 1 WHERE id = ?", root["id"])
            self.assertEqual(other.prune(2), 1)

        changes = {
            "recalled and pruned": (lambda root: self.withdrawn_and_pruned(root), False),
            "deleted and pruned": (lambda root: self.withdrawn_and_pruned(root, "deleted"), False),
            "pruned by another process": (pruned_elsewhere, False),
            "recalled, and never kept": (lambda root: self.c.store.mark_recalled(root["id"]), False),
            "deleted, and never kept": (lambda root: self.c.store.mark_deleted(root["id"]), False),
            "nothing to prune": (lambda root: self.c.store.prune(1), True),
        }
        for index, (name, (change, offered)) in enumerate(changes.items()):
            for late in (False, True):
                with self.subTest(name, late=late):
                    ref, ident = "gone%d%d" % (index, late), "gone-root%d%d" % (index, late)
                    root = dict(self.group_message(ident, "根消息"), sender="u_other")
                    request = self.in_topic("ask-" + ref, "/agent hello", ident)
                    test_agent.CommandThreadTest.receive(self, request)
                    look_up = self.c._expected_mentions
                    # During the lookup of the message itself, or during the next one.
                    with mock.patch.object(self.backend, "message_by_id", side_effect=lambda _: (
                                None if late else change(root), root)[1]), \
                            mock.patch.object(self.c, "_expected_mentions", side_effect=lambda *args: (
                                change(root) if late else None, look_up(*args))[1]):
                        if not offered:
                            self.stays_with_larkx(ref, request)
                            continue
                        offer, send = self.offer_for(ref, request)
                    self.assertEqual(self.report(ref, message_id="om_" + ref), 200)
                    send.result(5)

    def test_no_question_of_an_ended_session_is_asked_in_the_next_one(self):
        """The session ends during one of the lookups of an answer. The next session gets neither the questions that were
        still to come nor what came of the last one."""
        questions = ("chat_info", "is_thread_chat", "message_by_id", "chat_members", "user_name")
        answers = {"chat_info": {"kind": "group"}, "is_thread_chat": True, "user_name": "示例访客",
                   "message_by_id": dict(self.group_message("far", "根消息"), sender="u_other"),
                   "chat_members": [{"id": "7001", "name": "示例同事", "real_name": "示例同事", "kind": "user"}]}
        self.c.on_message(dict(self.group_message("said", "你好"), sender="8001"))
        for index, (last, (how, end)) in enumerate(itertools.product(questions, self.session_ends().items())):
            with self.subTest(last, how=how):
                ref, asked = "ended%d" % index, []
                request = self.in_topic_group("ask-" + ref, "/agent hello", "far")
                test_agent.CommandThreadTest.receive(self, request)
                self.forget_chat_infos()
                self.c.store._do("DELETE FROM names")
                self.c.store._do("UPDATE messages SET sender_name = '示例访客' WHERE id = 'said'")
                claim = self.claim_async(wait=1)

                def ask(question):
                    def answer(*_, **__):
                        if self.in_background():
                            return None  # The catch-up of a new session asks for itself.
                        asked.append(question)
                        # The mode is looked up twice; the session ends with the lookup for the offer.
                        if question == last and (last != "is_thread_chat" or "chat_info" in asked):
                            end()
                        return answers[question]
                    return answer

                with contextlib.ExitStack() as patches:
                    for question in questions:
                        patches.enter_context(mock.patch.object(self.backend, question, ask(question), create=True))
                    send = self.executor.submit(self.c.channel_send, {
                        "ref": ref, "reply_to": request["id"], "text": "@示例访客 @示例同事 看", "kind": "answer"})
                    offer = claim.result(10)[1]["offer"]
                    wait([send], 5)
                self.assertIsNone(offer)
                with self.assertRaises(RpcError) as refused:
                    send.result(5)
                self.assertEqual(refused.exception.code, connector_mod.CANNOT_SEND)
                self.assertEqual(asked[-1], last)
                self.assertEqual(self.backend.sent, [])
                self.assertFalse(self.c.store.claimed("channel:" + ref))
                if how != "Feishu ends it":  # That leaves the caches to the next sign-in.
                    self.assertEqual((self.c._members_cache, self.c._open_chat_ids, self.c._member_counts), ({}, {}, {}))
                learned = {"chat_members": "7001", "user_name": "8001"}.get(last)
                self.assertEqual(self.c.store.name(learned or "nobody"), "")
                self.switch_account(ME)

    CHATS, MESSAGES, MEMBERS = "chats.PullChatsByIdsRequest", "messages.PullMessagesByIdsRequest", "chats.PullChatChattersRequest"

    def real_lookups(self, api):
        """The lookups of the real backend, for which api(question, how many of these came before) stands for Feishu."""
        counts = dict.fromkeys((self.CHATS, self.MESSAGES, self.MEMBERS), 0)

        def ask(question, _):
            if self.in_background():
                return None  # The catch-up of a new session asks for itself.
            counts[question] += 1
            return api(question, counts[question] - 1)

        class Client:
            """What the lookups use of LarkAgentX's."""
            def __init__(self):
                self.api, self._thread_chats = ask, {}

            def get_chat_info(self, chat):
                return ((self.api("chats.PullChatsByIdsRequest", {"chatIds": [chat]}) or {}).get("chats") or {}).get(chat)

            def is_thread_chat(self, chat):
                if chat not in self._thread_chats:
                    try:
                        self._thread_chats[chat] = self.get_chat_info(chat)["chatMode"] == 2
                    except Exception:
                        return False
                return self._thread_chats[chat]

        real = RealBackend("", "", "test")
        real._client, real._auth = Client(), SimpleNamespace(user_id=ME)
        real._decode_raw_message = lambda v, chat, thread_chat: dict(self.group_message(v["id"], "根消息"), sender="u_other")
        return counts, mock.patch.multiple(
            self.backend, create=True, bound=real.bound, is_thread_chat=real.is_thread_chat, Expired=real.Expired)

    def feishu(self, question, before, **mode):
        """What Feishu knows of the group team, whose message far larkx does not have. Its members come in two pages."""
        return {
            self.CHATS: {"chats": {"team": {"id": "team", "type": 2, **mode}}},
            self.MESSAGES: {"messages": {"far": {"id": "far", "chatId": "team"}}},
            self.MEMBERS: {"chatters": {str(7001 + before): {"name": ("示例同事", "示例机器人")[before]}},
                           "nextCursor": 0 if before else 9},
        }[question]

    def test_a_lookup_of_several_requests_stops_with_its_session(self):
        """Members come in pages, of which the next session gets none. Of the message to answer under nothing more is asked
        than where it is, whether or not the session goes on."""
        for index, (last, (how, end)) in enumerate(itertools.product(
                (self.MESSAGES, self.MEMBERS, None), self.session_ends().items())):
            if last is None and index % 4:
                continue  # Then the session goes on.
            with self.subTest(last, how=how):
                ref, request = "pages%d" % index, self.in_topic("ask-pages%d" % index, "/agent hello", "far")
                test_agent.CommandThreadTest.receive(self, request)
                self.forget_chat_infos()
                self.c.store._do("DELETE FROM names")

                def api(question, before):
                    if question == last:
                        end()
                    return self.feishu(question, before, chatMode=1)

                counts, lookups = self.real_lookups(api)
                claim = self.claim_async(wait=1)
                with lookups:
                    send = self.executor.submit(self.c.channel_send, {
                        "ref": ref, "reply_to": request["id"], "text": "@示例机器人 请看", "kind": "answer"})
                    offer = claim.result(10)[1]["offer"]
                    if last is not None:
                        wait([send], 5)
                self.assertEqual(counts, {self.CHATS: 1, self.MESSAGES: 1,
                                          self.MEMBERS: {self.MESSAGES: 0, self.MEMBERS: 1, None: 2}[last]})
                if last is not None:
                    self.assertEqual((self.c.store.name("7001"), self.c.store.name("7002")), ("", ""))
                    self.refused_and_asked_again(ref, request, offer, send)
                    continue
                self.assertEqual((offer["reply_to_id"], offer["mention_targets"]), ("far", [{"id": "7002", "name": "示例机器人"}]))
                self.assertEqual(self.report(ref, message_id="om_1"), 200)
                send.result(5)

    def test_a_sign_in_feishu_no_longer_accepts_ends_the_answer(self):
        """A lookup may be the first to hear of it, before the long connection. That is not a group whose mode or members
        nobody knows: neither a sender nor larkx gets to send the answer, and it can be asked for once more."""
        class AuthExpired(Exception):
            """Named as LarkAgentX's."""

        places = {"the mode, before the offer": (self.CHATS, 0), "the chat": (self.CHATS, 1), "the mode": (self.CHATS, 2),
                  "the message": (self.MESSAGES, 0), "the members": (self.MEMBERS, 0), "more members": (self.MEMBERS, 1)}
        for index, (error, (place, failing)) in enumerate(itertools.product((AuthExpired, TimeoutError), places.items())):
            with self.subTest(place, error=error.__name__):
                ref, request = "expired%d" % index, self.in_topic_group("ask-expired%d" % index, "/agent hello", "far")
                test_agent.CommandThreadTest.receive(self, request)

                def api(question, before):
                    if (question, before) == failing:
                        raise error("offline")
                    # The mode is asked for once more only while Feishu gives none.
                    return self.feishu(question, before, **({} if failing[0] == self.CHATS else {"chatMode": 2}))

                self.forget_chat_infos()
                if error is TimeoutError:  # Any other failure leaves the answer to larkx.
                    with self.real_lookups(lambda question, before: api(question, min(before, failing[1])))[1]:
                        self.stays_with_larkx(ref, request, "@示例同事 请看")
                    continue
                claim = self.claim_async(wait=1)
                with self.real_lookups(api)[1]:
                    send = self.executor.submit(self.c.channel_send, {
                        "ref": ref, "reply_to": request["id"], "text": "@示例同事 请看", "kind": "answer"})
                    offer = claim.result(10)[1]["offer"]
                    wait([send], 5)
                self.assertTrue(self.c._signed_in)  # The long connection says so for itself.
                self.refused_and_asked_again(ref, request, offer, send)
                if failing[0] != self.MEMBERS:
                    continue
                # The same without a sender, when larkx looks the members up for its own message.
                own = {"ref": "own-" + ref, "reply_to": request["id"], "text": "@示例同事 请看", "kind": "answer"}
                self.forget_chat_infos()
                with self.real_lookups(api)[1], self.assertRaises(RpcError) as refused:
                    self.c.channel_send(own)
                self.assertEqual(refused.exception.code, connector_mod.CANNOT_SEND)
                self.assertFalse(self.c.store.claimed("channel:" + own["ref"]))
                self.assertEqual(self.backend.sent, [])

    def test_no_name_is_learned_for_a_session_that_is_over(self):
        """The session ends while Feishu is asked for the members, of whom there are none. The people in the messages of
        the group are not looked at for the next session either."""
        self.c.on_message(dict(self.group_message("said", "@示例访客 你好"), sender="u_other",
                               mentions=[{"id": "7009", "label": "@示例访客"}]))
        body = "@示例访客 请看"
        for index, ((how, end), session_given) in enumerate(itertools.product(self.session_ends().items(), (True, False))):
            with self.subTest(how, session_given=session_given):
                ref, request = "names%d" % index, self.group_message("ask-names%d" % index, "/agent hello")
                test_agent.CommandThreadTest.receive(self, request)
                self.forget_chat_infos()
                self.c.store._do("DELETE FROM names")
                asked, ended = threading.Event(), threading.Event()

                def members(*_, **__):
                    if not self.in_background():
                        asked.set()
                        self.assertTrue(ended.wait(10))
                    return []

                claim = self.claim_async(wait=1) if session_given else None
                with mock.patch.object(self.backend, "chat_members", side_effect=members):
                    if session_given:
                        send = self.executor.submit(self.c.channel_send, {
                            "ref": ref, "reply_to": request["id"], "text": body, "kind": "answer"})
                    else:  # As for an answer of a route with a hook, which is never offered.
                        send = self.executor.submit(self.c._context_mentions, request, body)
                    self.assertTrue(asked.wait(5))
                    end()
                    ended.set()
                    wait([send], 5)
                self.assertEqual(self.c.store.name("7009"), "")
                if session_given:
                    self.refused_and_asked_again(ref, request, claim.result(5)[1]["offer"], send)
                else:
                    self.assertEqual(send.result(0), [{"id": "7009", "name": "示例访客"}])
                    self.switch_account(ME)
                self.assertEqual(self.c._context_mentions(request, body), [{"id": "7009", "name": "示例访客"}])
                self.assertEqual(self.c.store.name("7009"), "示例访客")  # The session that goes on learns it.

    def test_an_empty_list_of_members_does_not_outlive_its_session(self):
        for how, end in self.session_ends().items():
            with self.subTest(how):
                def members(*_, **__):
                    if not self.in_background():
                        end()
                    return []

                session = self.c._session()
                with mock.patch.object(self.backend, "chat_members", side_effect=members), \
                        self.assertRaises(connector_mod.SessionOver):
                    self.c._chat_members_cached("elsewhere", session=session)
                self.switch_account(ME)

    def test_a_lookup_goes_to_the_client_of_its_own_session(self):
        """Even one that starts at the very moment another account signs in."""
        asked, old = [], copy.copy(self.backend)
        for name, backend in (("old", old), ("new", self.backend)):
            backend.message_by_id = lambda ident, _name=name: (
                asked.append(_name), dict(self.group_message(ident, "根消息"), sender="u_other"))[1]
        request = self.in_topic("ask", "/agent hello", "far")
        test_agent.CommandThreadTest.receive(self, request)
        with mock.patch.object(self.backend, "bound", lambda check: old, create=True):
            offer, send = self.offer_for("bound", request)
        self.assertEqual(asked, ["old"])
        self.assertEqual(self.report("bound", message_id="om_1"), 200)
        send.result(5)

    def test_a_sign_in_before_larkx_sends_the_answer_itself_gives_it_up(self):
        """Nothing was handed out, or nothing came of it, and larkx's own message waits for the lock that a sign-in holds."""
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        deliver = self.c._external_deliver
        for index, (why, (how, end)) in enumerate(itertools.product(
                ("the mentions are not known", "given back"), self.session_ends().items())):
            with self.subTest(why, how=how):
                ref, sent = "signed%d" % index, len(self.backend.sent)

                def delivered(*args, **more):
                    result = deliver(*args, **more)
                    end()
                    return result

                failing = mock.patch.object(self.c, "_expected_mentions", side_effect=TimeoutError("offline")) \
                    if why != "given back" else contextlib.nullcontext()
                claim = self.claim_async(wait=1)
                with mock.patch.object(self.c, "_external_deliver", side_effect=delivered), failing:
                    send = self.executor.submit(self.c.channel_send, {
                        "ref": ref, "reply_to": "ask", "text": self.ANSWER, "kind": "answer"})
                    offer = claim.result(5)[1]["offer"]
                    self.assertEqual(offer is not None, why == "given back")
                    if offer:
                        self.assertEqual(self.report(ref, ok=False), 200)
                    with self.assertRaises(RpcError) as refused:
                        send.result(5)
                self.assertEqual(refused.exception.code, connector_mod.CANNOT_SEND)
                self.assertEqual(len(self.backend.sent), sent)
                self.assertFalse(self.c.store.claimed("channel:" + ref))
                # The answer goes out when the hub asks for it once more, and once.
                self.switch_account(ME)
                again = {"ref": ref, "reply_to": "ask", "text": self.ANSWER, "kind": "answer"}
                first = self.c.channel_send(again)
                self.assertEqual(self.c.channel_send(again), first)
                self.assertEqual(len(self.backend.sent), sent + 1)

    def test_an_answer_that_mentions_the_user_is_never_offered(self):
        """Its echo would be a mention of the user, which starts a request. Who is mentioned is looked up once, so a lookup
        that fails first and works then cannot say two things."""
        self.switch_account("7001")
        # The user's name in this group, which only the list of its members gives.
        members = [{"id": "7002", "name": "示例机器人"}, {"id": "7001", "name": "示例负责人"}]
        both = "@示例机器人 @示例负责人 请看"
        for index, (first, mention, body) in enumerate((
                ("fails", True, both), ("fails", False, both), ("works", True, both), ("works", False, both),
                # A name that is no mention hides nothing.
                ("works", True, "@示例负责人 运行 `@示例机器人`"), ("works", True, "@示例负责人\n```\n@示例机器人\n```"),
                ("works", True, "@示例负责人 见 [@示例机器人](https://example.com)"),
                ("works", True, "@示例负责人 https://example.com/@示例机器人"))):
            with self.subTest(first=first, mention=mention, body=body):
                self.c.mention, ref = mention, "self%d" % index
                request = dict(self.group_message("ask-" + ref, "/agent hello"), sender="7001")
                test_agent.CommandThreadTest.receive(self, request)
                self.forget_chat_infos()
                self.backend.chat_members = mock.Mock(
                    side_effect=[TimeoutError("offline")] * (first == "fails") + [members] * 9)
                self.stays_with_larkx(ref, request, body)
                # One lookup for the offer, and one for larkx's own message only when the first said nothing.
                self.assertEqual(self.backend.chat_members.call_count, 2 if first == "fails" else 1)
                offer, send = self.offer_for(ref + "b", request, "@示例机器人 请看")
                self.assertEqual(offer["mention_targets"], [{"id": "7002", "name": "示例机器人"}])
                self.assertEqual(self.report(ref + "b", message_id="om_" + ref), 200)
                send.result(5)

    def test_an_answer_that_mentions_a_bot_is_not_offered_while_a_mention_wakes_one(self):
        """larkx cannot recognize every copy, such as one that comes after the deadline, and a copy without the suffix would
        wake the bot like a question of the user's."""
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        self.backend.bot_identities = mock.Mock(side_effect=lambda ids: {uid: "" for uid in ids if uid == "7002"})
        bot, colleague = "@示例机器人 请看", "@示例同事 请看"
        by_mention = Hooks(secret="s", mention_targets=[json.dumps({"chatter_id": "7002", "url": "http://127.0.0.1:9/"})])
        self.assertTrue(by_mention.mention_targets)
        for name, wake, hooks, stays in (("off", False, None, ()), ("no target", False, Hooks(), ()),
                                         ("wake", True, None, (bot,)), ("hook", False, by_mention, (bot,))):
            self.c.bot_mention_wake, self.c.hooks = wake, hooks
            for index, body in enumerate((bot, colleague, self.ANSWER)):
                with self.subTest(name, body=body):
                    ref = "%s%d" % (name, index)
                    self.backend.bot_identities.reset_mock()
                    if body in stays:
                        self.stays_with_larkx(ref, request, body)
                    else:
                        offer, send = self.offer_for(ref, request, body)
                        self.assertEqual(self.report(ref, message_id="om_" + ref), 200)
                        send.result(5)
                    # Feishu is asked only when the answer has a mention that could matter.
                    self.assertEqual(self.backend.bot_identities.call_count, int(bool(stays) and body != self.ANSWER))
        self.c.bot_mention_wake, self.backend.bot_identities.side_effect = True, TimeoutError("offline")
        self.stays_with_larkx("unknown", request, colleague)

    def test_the_order_of_mentions_does_not_depend_on_the_order_of_the_members(self):
        """The longest name comes first, and equal ones in the order of their characters."""
        members = [{"id": "7003", "name": "同事乙"}, {"id": "7001", "name": "同事甲"}, {"id": "7002", "name": "同事丙"},
                   {"id": "7005", "name": "示例同事"}, {"id": "7004", "name": "陈一一", "real_name": "陈二二"}]
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        body = "@陈二二 @陈一一 @同事丙 @同事乙 @同事甲 @示例同事 请看"
        want = [{"id": "7005", "name": "示例同事"}, *({"id": i, "name": n} for n, i in sorted(
            (("同事甲", "7001"), ("同事乙", "7003"), ("同事丙", "7002"), ("陈一一", "7004"))))]
        kept = set()
        for index, order in enumerate((members, members[::-1], members[2:] + members[:2])):
            with self.subTest(index):
                self.forget_chat_infos()
                self.c.store._do("DELETE FROM names")
                self.backend.chat_members = lambda chat, limit=100: order
                offer, send = self.offer_for("order%d" % index, request, body)
                self.assertEqual(offer["mention_targets"], want)
                kept.add(self.c.store.outbound_delivery("channel:order%d" % index)["mentions"])
                self.assertEqual(self.report("order%d" % index, message_id="om_%d" % index), 200)
                send.result(5)
        self.assertEqual(len(kept), 1)

    SECRET = "撤回的 内容"

    def test_a_request_withdrawn_during_the_lookups_is_not_told_to_the_sender(self):
        """Its words are in the summary too. The main stream takes the answer all the same; a topic cannot be opened under
        the request any more."""
        for ref, withdraw, in_thread in (
                ("recalled", self.c.store.mark_recalled, False), ("deleted", self.c.store.mark_deleted, False),
                ("recalled, topic", self.c.store.mark_recalled, True), ("deleted, topic", self.c.store.mark_deleted, True)):
            with self.subTest(ref):
                self.main_stream()
                self.c.reply_in_thread = in_thread
                request = self.group_message("ask-" + ref, "/agent " + self.SECRET)
                test_agent.CommandThreadTest.receive(self, request)
                offer, send = self.while_larkx_asks(ref, request, lambda: withdraw(request["id"]))
                if in_thread:
                    self.assertIsNone(offer)
                    self.assertTrue(send.result(5)["message_id"])
                    continue
                self.assertEqual((offer["message_id"], offer["summary"]), (request["id"], self.ANSWER))
                self.assertNotIn("撤回", json.dumps(offer, ensure_ascii=False))
                self.assertEqual(self.report(ref, message_id="om_1"), 200)
                send.result(5)

    def test_a_request_time_no_message_can_have(self):
        """One from before 1970 counts as none, and one no calendar has leaves the answer to larkx."""
        for index, (at, offered) in enumerate(((-5, True), (0, True), (1e15, False), (float("inf"), False))):
            with self.subTest(at):
                ref = "t%d" % index
                request = self.group_message("ask-" + ref, "/agent hello")
                test_agent.CommandThreadTest.receive(self, request)
                self.c.store._do("UPDATE messages SET at = ? WHERE id = ?", at, request["id"])
                if not offered:
                    self.stays_with_larkx(ref, request)
                    continue
                offer, send = self.offer_for(ref, request)
                self.assertEqual(offer["requested_at"][:4], time.strftime("%Y", time.gmtime()))
                self.assertEqual(self.report(ref, message_id="om_" + ref), 200)
                send.result(5)

    def test_an_offer_that_cannot_be_prepared_leaves_the_answer_to_larkx(self):
        """Nothing was handed out, so the answer goes out once, and neither it nor a retry counts as possibly sent."""
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        look_up = self.c._context_mentions

        def offline(*args, strict=False, **more):
            if strict:  # For the offer.
                return look_up(*args, strict=True, **more)
            raise OSError("offline")

        for ref, place, step in (("mentions", self.c, "_expected_mentions"), ("row", self.c.store, "create_outbound_delivery")):
            for broken in (False, True):
                with self.subTest(ref, broken=broken):
                    ref_now, sent = ref + str(broken), len(self.backend.sent)
                    answer = {"ref": ref_now, "reply_to": "ask", "text": self.ANSWER, "kind": "answer"}
                    claim = self.claim_async(wait=1)
                    # Broken: Feishu does not take larkx's own message either.
                    failing = mock.patch.object(
                        self.c, "_context_mentions", side_effect=offline) if broken else contextlib.nullcontext()
                    with mock.patch.object(place, step, side_effect=OverflowError("secret detail")), failing, \
                            mock.patch.object(self.c, "_log") as log:
                        if broken:
                            with self.assertRaises(RpcError) as refused:
                                self.c.channel_send(answer)
                            self.assertEqual(refused.exception.code, connector_mod.CANNOT_SEND)
                        else:
                            first = self.c.channel_send(answer)
                            self.assertTrue(first["message_id"])
                    self.assertIn(mock.call("preparing an external send failed: OverflowError"), log.mock_calls)
                    self.assertEqual(claim.result(5)[1], {"offer": None})
                    again = self.c.channel_send(answer)
                    self.assertTrue(again["message_id"])
                    self.assertEqual(len(self.backend.sent), sent + 1)

    def test_a_reported_text_is_read_outside_the_locks(self):
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        offer, send = self.offer_for("long", request)
        free, read = [], connector_mod.sent_fingerprint

        def reading(text, row):
            free.append(self.locks_are_free())
            return read(text, row)

        with mock.patch.object(connector_mod, "sent_fingerprint", side_effect=reading):
            self.assertEqual(self.report("long", message_id="om_1", text="另一段正文"), 200)
        self.assertEqual(free, [True])
        self.assertEqual(self.c.store.outbound_delivery("channel:long")["fingerprint"], "另一段正文")
        send.result(5)

    def test_a_report_counts_only_while_its_sender_is_registered(self):
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        offer, send = self.offer_for("gone", request)
        read = connector_mod.sent_fingerprint

        def reading(text, row):
            self.c.set_outbound_contributions({})
            return read(text, row)

        with mock.patch.object(connector_mod, "sent_fingerprint", side_effect=reading):
            self.assertEqual(self.report("gone", message_id="om_1", text="另一段正文"), 403)
        self.assertTrue(self.offered("gone"))
        self.c._on_live(text_echo("echo", "team", self.ANSWER, chat_type=2, **(
            {"root_id": "ask", "parent_id": "ask", "position": -2} if offer["in_thread"] else {"position": 9})))
        send.result(30)

    def test_feishu_is_asked_only_for_a_target_larkx_does_not_have(self):
        asked, free = [], []

        def by_id(ident):
            asked.append(ident)
            free.append(self.locks_are_free())
            return dict(self.group_message(ident, "根消息"), sender="u_other")

        self.c.on_message(dict(self.group_message("kept", "根消息"), sender="u_other"))
        self.backend.is_thread_chat = lambda chat: False
        with mock.patch.object(self.backend, "message_by_id", side_effect=by_id):
            for ref, in_thread, request, lookups in (
                    ("far", True, self.in_topic("ask-far", "/agent hello", "far"), ["far"]),
                    ("kept", True, self.in_topic("ask-kept", "/agent hello", "kept"), []),
                    ("own", True, self.group_message("ask-own", "/agent hello"), []),
                    ("main", False, self.quoting("ask-main", "/agent hello", "quoted"), [])):
                with self.subTest(ref):
                    asked.clear()
                    self.c.reply_in_thread = in_thread
                    test_agent.CommandThreadTest.receive(self, request)
                    offer, send = self.offer_for(ref, request)
                    self.assertEqual((asked, offer["in_thread"]), (lookups, in_thread))
                    self.assertEqual(self.report(ref, message_id="om_1"), 200)
                    send.result(5)
        self.assertEqual(free, [True])
        self.assertIsNone(self.c.store.message("far"))

    def test_an_offer_lists_the_mentions_larkx_itself_would_make(self):
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        one, two = {"id": "7001", "name": "示例同事"}, {"id": "7002", "name": "示例机器人"}
        for ref, body, people in (
            ("none", "可以", []),
            ("one", "@示例同事 请看，@示例同事", [one]),
            ("both", "@示例同事 @示例机器人 请看", [two, one]),  # The longest name first, wherever it stands.
            ("others", "@所有人 @路人 me@example.com `@示例同事` 请看", []),
            # A name in code, a link or an address is no mention, and takes nothing from those that are.
            ("and code", "@示例同事 运行 `@示例机器人`", [one]),
            ("code first", "``@示例机器人`` @示例同事", [one]),
            ("and a code block", "@示例同事\n```\n@示例机器人\n```", [one]),
            ("and a link", "见 [@示例机器人](https://example.com) @示例同事", [one]),
            ("and an address", "@示例同事 https://example.com/@示例机器人", [one]),
            ("in code and outside", "`@示例机器人` @示例同事 @示例机器人", [two, one]),
            ("only in a link", "见 [@示例机器人](https://example.com)", []),
        ):
            with self.subTest(ref):
                offer, send = self.offer_for(ref, request, body)
                self.assertEqual(set(offer), self.OFFER_FIELDS)  # Also when nobody is mentioned.
                self.assertEqual(offer["mention_targets"], people)
                row = self.c.store.outbound_delivery("channel:" + ref)
                self.assertEqual({k: v[0] for k, v in json.loads(row["mentions"]).items()}, {x["id"]: x["name"] for x in people})
                self.assertEqual(row["fingerprint"], connector_mod.answer_fingerprint(body, people)[0])
                self.assertEqual(self.report(ref, message_id="om_" + ref), 200)
                send.result(5)

    def test_members_that_cannot_be_looked_up_are_not_nobody(self):
        """Empty mention_targets say that the answer mentions nobody. When larkx cannot tell, it sends the answer
        itself."""
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        members = self.backend.chat_members("team")
        for ref, answer, body, offered, people in (
            ("late", TimeoutError("secret detail"), "@示例同事 请看", False, None),
            ("late, no @", TimeoutError("secret detail"), "请看", True, []),
            ("nobody", [], "@示例同事 请看", True, []),
            ("again", members, "@示例同事 请看", True, [{"id": "7001", "name": "示例同事"}]),
        ):
            with self.subTest(ref), mock.patch.object(self.c, "_log") as log:
                self.forget_chat_infos()
                self.c.store._do("DELETE FROM names")
                self.backend.chat_members = mock.Mock(side_effect=[answer] * 9)
                if not offered:
                    self.stays_with_larkx(ref, request, body)
                    self.assertIn(mock.call("preparing an external send failed: TimeoutError"), log.mock_calls)
                    self.assertNotIn("secret detail", str(log.mock_calls))
                    continue
                offer, send = self.offer_for(ref, request, body)
                self.assertEqual(offer["mention_targets"], people)
                # The words alone are the whole answer only when it mentions nobody.
                self.c._on_live(text_echo("echo-" + ref, "team", body, chat_type=2, root_id="ask", parent_id="ask",
                                          scope="topic", anchor="ask", position=-4))
                self.assertEqual(self.offered(ref), bool(people))
                self.assertEqual(self.report(ref, ok=False), 200 if people else 404)
                self.assertTrue(send.result(5)["message_id"])

    def test_a_name_that_markdown_takes_apart_is_not_nobody(self):
        """larkx cannot mention 甲*乙* where Markdown reads the stars, so no sender hears that nobody is mentioned. In code
        the same name is no mention to begin with."""
        request = self.group_message("ask", "/agent hello")
        test_agent.CommandThreadTest.receive(self, request)
        self.backend.chat_members = lambda *_, **__: [
            {"id": "7001", "name": "示例同事"}, {"id": "7005", "name": "甲*乙*"}]
        self.forget_chat_infos()
        for ref, body in (("alone", "@甲*乙* 请看"), ("with another", "@示例同事 @甲*乙* 请看")):
            with self.subTest(ref):
                self.stays_with_larkx(ref, request, body)
        offer, send = self.offer_for("in code", request, "@示例同事 `@甲*乙*` 请看")
        self.assertEqual(offer["mention_targets"], [{"id": "7001", "name": "示例同事"}])
        self.assertEqual(self.report("in code", message_id="om_1"), 200)
        send.result(5)

    def test_answers_the_official_api_sent_are_confirmed_by_their_copy_alone(self):
        """The sender posts through the official API and never learns the result: its copy, decoded as Feishu's web
        gateway gives it back, must end the wait, or larkx would send the answer a second time."""
        group, direct, deep = {"chat_type": 2}, {"chat_type": 1}, {"position": -4}

        def replied(root, **more):
            return {"root_id": root, "parent_id": root, **more}

        def in_topic(root):
            return replied(root, scope="topic", anchor=root, **deep)

        # name: (answers go to topics, request, what Feishu says about the place of the copy)
        places = {
            "group": (False, self.group_message("ask", "/agent x"), group),
            "group, quoted": (False, self.group_message("ask", "/agent x"), {**group, **replied("ask")}),
            "group, topic under the request": (True, self.group_message("ask", "/agent x"), {**group, **in_topic("ask")}),
            "group, inside a topic": (True, self.in_topic("ask", "/agent x", "root"), {**group, **in_topic("root")}),
            "direct chat": (False, tc.message("ask", "direct", 5, sender=ME, text="/agent x"), direct),
            "direct chat, topic under the request": (
                True, tc.message("ask", "direct", 5, sender=ME, text="/agent x"), {**direct, **replied("ask", **deep)}),
            "direct chat, inside a topic": (
                True, tc.message("ask", "direct", -2, sender=ME, text="/agent x", root="root", parent="root", in_topic=True),
                {**direct, **replied("root", **deep)}),
        }
        tag = '<at user_id="ou_colleague">示例同事</at>'
        # name: (answer, the copy's builder and elements)
        copies = {
            "text": ("可以，%s 上线", text_echo, lambda n: ["可以，%s 上线" % n]),
            "mention": ("@示例同事 第 %s 版可以", text_echo, lambda n: [("7001", "@示例同事"), " 第 %s 版可以" % n]),
            "mention shown without @": (
                "@示例同事 第 %s 版好了", text_echo, lambda n: [("7001", "示例同事"), " 第 %s 版好了" % n]),
            "mention without a label": (
                "请 @示例同事 看第 %s 版", text_echo, lambda n: ["请 ", ("7001", ""), " 看第 %s 版" % n]),
            "post with a mention": ("**结论** @示例同事 第 %s 版", post_echo, lambda n: [
                (P, None, (BOLD, "结论"), (T, " "), (AT, ((1, "7001"), (2, "示例同事"))), (T, " 第 %s 版" % n))]),
            "numbered list with a mention without a label": ("1. @示例同事 上线\n2. 第 %s 版", post_echo, lambda n: [
                (OL, None, (LI, None, (AT, ((1, "7001"),)), (T, " 上线")), (LI, None, (T, "第 %s 版" % n)))]),
            "native Markdown with a mention": ("1. @示例同事 上线\n2. 第 %s 版", post_echo, lambda n: [
                (P, None, (NATIVE, "1. %s 上线\n2. 第 %s 版" % (tag, n)))]),
        }
        self.backend.is_thread_chat = lambda chat: False
        self.c.store.set_name("7001", "示例同事")
        for chat, kind in (("team", "group"), ("direct", "dm")):
            self.c.on_message(tc.message("root-" + chat, chat, 1, kind=kind, sender="u_other", text="根消息"))
            self.c.on_message(tc.message("known-" + chat, chat, 2, kind=kind, sender="7001", text="在"))
        number = itertools.count(1)
        for (place, (in_thread, request, where)), (copy, (body, build, elements)) in itertools.product(
                places.items(), copies.items()):
            with self.subTest(place, copy=copy):
                n, chat = str(next(number)), request["chat"]
                rename = {"ask": "ask-" + n, "root": "root-" + chat}
                asked = {k: rename.get(v, v) if k in ("id", "root", "parent") else v for k, v in request.items()}
                self.c.reply_in_thread = in_thread
                test_agent.CommandThreadTest.receive(self, dict(asked, at=time.time()))
                offer, send = self.offer_for(n, asked, body % n)
                self.assertEqual((offer["in_thread"], offer["chat_kind"]), (in_thread, "group" if where["chat_type"] == 2 else "dm"))
                echo = build("echo-" + n, chat, *elements(n), **{"position": 9, **{
                    k: rename.get(v, v) for k, v in where.items()}})
                # The same words elsewhere, or by the user without the mention or for somebody else, are no copy.
                self.c._on_live(dict(echo, id="own-" + n, root="elsewhere", parent="elsewhere", in_topic=True, position=-9))
                if "@" in body:
                    self.c._on_live(dict(echo, **{k: text_echo("typed-" + n, chat, body % n)[k] for k in (
                        "id", "type", "text", "markdown", "mentions")}, marked=None))
                    self.c._on_live(dict(echo, id="other-" + n, marked=[
                        f.replace(mark("7001"), mark("7009")).replace(mark_name("示例同事"), mark("7009")) for f in echo["marked"]]))
                self.assertFalse(send.done())
                self.assertTrue(self.offered(n))
                self.c._on_live(echo)
                self.assertEqual(send.result(5), {"message_id": "echo-" + n})
                self.assertTrue(self.c._is_outgoing(echo, pushed=False))
                self.assertIn(self.report(n, ok=False), (404, 409))
        self.assertEqual(self.backend.sent, [])

    def test_a_mention_is_recognized_after_a_restart_by_the_names_the_offer_kept(self):
        self.main_stream()
        request = self.group_message("ask-r", "/agent hello")
        self.c.store.add_message(request, "我", True)
        self.assertEqual(self.c._members_cache, {})
        for ref, native in (("r", False), ("tag", True)):
            with self.subTest(ref):
                self.c.store.add_message(dict(request, id="ask-" + ref), "我", True)
                body = "@王小明 请看 " + ref
                self.deliver_row(ref, ttl=25, text=body, request="ask-" + ref, anchor=MAIN_STREAM,
                                 mentions={"7009": ["王小明", "前端小王"]})
                self.c.on_message(
                    post_echo("echo-" + ref, "team", (NATIVE, '<at user_id="ou_w">前端小王</at> 请看 ' + ref), chat_type=2, position=9)
                    if native else text_echo("echo-" + ref, "team", ("7009", "Xiaoming"), " 请看 " + ref, chat_type=2, position=9))
                self.assertEqual(self.answer_again(ref, body).result(5), {"message_id": "echo-" + ref})
        self.assertEqual(self.backend.sent, [])

    def test_a_mention_is_recognized_by_either_name_of_a_chat_member(self):
        """The answer uses the name shown in the chat or the person's own, and the copy comes back with the other."""
        self.main_stream()
        self.backend.chat_members = lambda chat, limit=100: [
            {"id": "7009", "name": "前端小王", "real_name": "王小明", "kind": "user"}]
        for ref, written, label, native in (
                ("nick", "前端小王", "王小明", False), ("own", "王小明", "前端小王", False), ("none", "前端小王", "", False),
                ("nick tag", "前端小王", "王小明", True), ("own tag", "王小明", "前端小王", True)):
            with self.subTest(ref):
                request = self.group_message("ask-" + ref, "/agent hello")
                test_agent.CommandThreadTest.receive(self, request)
                offer, send = self.offer_for(ref, request, "@%s 请看 %s" % (written, ref))
                self.assertEqual(offer["mention_targets"], [{"id": "7009", "name": written}])
                with self.c._lock:
                    self.c._members_cache.clear()  # The offer has kept what it takes.
                self.c._on_live(post_echo("echo-" + ref, "team", (P, None, (
                    NATIVE, '<at user_id="ou_w">%s</at> 请看 %s' % (label, ref))), chat_type=2, position=9) if native else text_echo(
                        "echo-" + ref, "team", ("7009", label), " 请看 " + ref, chat_type=2, position=9))
                self.assertEqual(send.result(5), {"message_id": "echo-" + ref})
        self.assertEqual(self.backend.sent, [])

    def test_a_confirmed_answer_leaves_the_same_words_elsewhere_to_the_user(self):
        send = self.answer_in_group("done", self.in_topic("ask", "/agent hello", "topic-a"))
        self.assertEqual(self.report("done", message_id="om_1"), 200)
        self.assertEqual(send.result(5), {"message_id": "om_1"})
        self.assertFalse(self.c._is_outgoing(self.in_topic("own", self.ANSWER, "topic-b")))
        self.assertTrue(self.c._is_outgoing(self.in_topic("real", self.ANSWER, "topic-a")))

    def test_a_main_stream_answer_without_a_receipt(self):
        """The sender posts to the chat without a quote and, unsure of the result, reports nothing."""
        self.main_stream()
        for ref, arrives, wait in (("seen", True, 25), ("unseen", False, 1)):
            with self.subTest(ref), mock.patch.object(connector_mod, "OUTBOUND_REPORT_WAIT_SECONDS", wait):
                sent = len(self.backend.sent)
                send = self.answer_in_group(ref, self.group_message("ask-" + ref, "/agent hello"))
                self.assertEqual(self.c.store.outbound_delivery("channel:" + ref)["anchor"], MAIN_STREAM)
                if arrives:
                    self.c._on_live(self.group_message("echo-" + ref, self.ANSWER))
                    self.assertEqual(send.result(5), {"message_id": "echo-" + ref})
                else:
                    self.assertTrue(send.result(10)["message_id"])
                self.assertEqual(
                    [m[1:] for m in self.backend.sent[sent:]],
                    [] if arrives else [(self.ANSWER + "\n\n" + self.c.suffix, "ask-" + ref)])
                # The receipt that comes late after all is turned down and starts no second send.
                self.assertIn(self.report(ref, message_id="om_late"), (404, 409))
                self.assertIn(self.report(ref, ok=False), (404, 409))
                self.assertEqual(len(self.backend.sent), sent + (not arrives))
                self.assertEqual(self.c.channel_send(
                    {"ref": ref, "reply_to": "ask-" + ref, "text": self.ANSWER, "kind": "answer"}), send.result())

    def test_a_main_stream_answer_is_confirmed_after_a_restart(self):
        """The process ends between the offer and its outcome; the hub asks again after the restart."""
        self.main_stream()
        for ref, ends in (("before", "read back before the retry"), ("during", "read back during it"),
                          ("receipt", "reported during it"), ("nothing", "nothing heard")):
            with self.subTest(ends):
                sent, request = len(self.backend.sent), self.group_message("ask-" + ref, "/agent hello")
                self.c.store.add_message(request, "我", True)
                self.deliver_row(ref, ttl=0 if ref == "nothing" else 25, text=self.ANSWER, request=request["id"],
                                 anchor=MAIN_STREAM)
                echo = self.group_message("echo-" + ref, self.ANSWER)
                if ref == "before":
                    self.c.on_message(echo)
                send = self.answer_again(ref)
                if ref in ("during", "receipt"):
                    self.wait_until(lambda: "channel:" + ref in self.c._outbound_waits, "the resumed wait")
                    if ref == "during":
                        self.c.on_message(echo)
                    else:
                        self.assertEqual(self.report(ref, message_id="om_r"), 200)
                want = {"receipt": "om_r", "nothing": None}.get(ref, echo["id"])
                self.assertEqual(send.result(5)["message_id"], want or self.c.store.send_result("channel:" + ref))
                self.assertEqual(len(self.backend.sent), sent + (want is None))
                self.c.on_message(echo)  # Settled one way or the other, so that the next case has its own copy.

    def test_a_copy_caught_up_after_the_deadline_is_not_the_other_answers(self):
        """Two same answers were on offer when the process ended, and the first one was sent. The restarted process
        reads its copy before anything else: the deadline is over, but no wait has closed that offer yet.

        The second answer then fails or is delivered too, and the hub asks for the two again in either order.
        """
        self.main_stream()
        self.c.store.touch_chat("team", "group", time.time())
        for number, (order, second) in enumerate(itertools.product(("a, b", "b, a"), ("fails", "is read back"))):
            with self.subTest(order=order, second=second):
                now, first = time.time(), 10 * number + 1
                refs = {name: "%s%d" % (name, number) for name in ("a", "b")}
                for position, name, ttl in ((first, "a", -1), (first + 1, "b", 25)):
                    ask = self.group_message("ask-" + refs[name], "/agent hello", position, at=now - 30)
                    self.c.store.add_message(ask, "我", True)
                    self.deliver_row(refs[name], ttl=ttl, text=self.ANSWER, request=ask["id"], anchor=MAIN_STREAM)
                copy = self.group_message("copy-" + refs["a"], self.ANSWER, first + 2, at=now - 5)
                with mock.patch.object(self.backend, "chat_info", lambda chat: {
                        "last_position": copy["position"] if chat == "team" else 0}), \
                        mock.patch.object(self.backend, "history", lambda chat, positions: [copy]):
                    self.c.catch_up()
                self.assertIsNotNone(self.c.store.message(copy["id"]))
                self.assertTrue(self.c._is_outgoing(copy))
                for ref in refs.values():
                    row = self.c.store.outbound_delivery("channel:" + ref)
                    self.assertEqual((row["state"], row["matched_at"], row["message_id"]), ("offered", 0, ""))
                self.backend.sent.clear()
                for name in order.split(", "):
                    again = self.answer_again(refs[name])
                    if name == "b":
                        self.wait_until(lambda: "channel:" + refs["b"] in self.c._outbound_waits, "the resumed wait")
                        if second == "fails":
                            self.assertEqual(self.report(refs["b"], ok=False), 200)
                        else:
                            self.c.on_message(self.group_message("copy-" + refs["b"], self.ANSWER, first + 3))
                    ident = again.result(5)["message_id"]
                    self.assertEqual(ident == "copy-" + refs["b"], name == "b" and second == "is read back")
                self.assertEqual([m[2] for m in self.backend.sent], [
                    "ask-" + refs[name] for name in order.split(", ") if name == "a" or second == "fails"])

    def test_a_copy_caught_up_after_the_deadline_does_not_stop_the_retry(self):
        # With no other answer on offer it is no copy at all, and the offer stays the retry's to end.
        self.main_stream()
        self.c.store.add_message(self.group_message("ask-late", "/agent hello", at=time.time() - 30), "我", True)
        self.deliver_row("late", ttl=-1, text=self.ANSWER, request="ask-late", anchor=MAIN_STREAM)
        copy = self.group_message("copy", self.ANSWER, at=time.time() - 5)
        self.c.on_message(copy)
        self.assertFalse(self.c._is_outgoing(copy))
        self.assertTrue(self.offered("late"))
        self.assertTrue(self.answer_again("late").result(5)["message_id"])
        self.assertEqual([m[2] for m in self.backend.sent], ["ask-late"])
        self.assertFalse(self.offered("late"))

    def test_the_users_own_words_from_before_the_offer_are_read_again(self):
        self.main_stream()
        own = self.group_message("own", self.ANSWER, at=time.time() - 1)
        test_agent.CommandThreadTest.receive(self, self.group_message("ask", "/agent hello", at=time.time() - 5))
        self.c._on_live(own)
        claim = self.claim_async()
        send = self.executor.submit(
            self.c.channel_send, {"ref": "again", "reply_to": "ask", "text": self.ANSWER, "kind": "answer"})
        claim.result(5)
        # A reconnect reads the newest message of every chat once more.
        self.c.on_message(own)
        self.assertFalse(self.c._is_outgoing(self.c.store.message("own"), pushed=False))
        self.assertTrue(self.offered("again"))
        self.assertEqual(self.report("again", ok=False), 200)
        self.assertTrue(send.result(5)["message_id"])
        self.assertEqual(len(self.backend.sent), 1)

    def test_a_message_edited_into_the_words_of_an_answer(self):
        """An edit changes the kept message in place. It is as old as the message it changes, starts nothing, and one
        message still confirms at most one answer."""
        self.main_stream()
        earlier = self.group_message("own", "别的话", at=time.time() - 1)
        test_agent.CommandThreadTest.receive(self, self.group_message("ask", "/agent hello", at=time.time() - 5))
        self.c._on_live(earlier)
        received = len(self.hub.received)
        _, send = self.offer_for("edited", {"id": "ask"})

        def edit(message, text):
            self.c._on_live(dict(message, text=text))
            self.assertEqual(self.c.store.message(message["id"])["text"], text)

        # The user's own message from before the offer is no delivery, whatever it says now.
        edit(earlier, self.ANSWER)
        self.assertFalse(self.c._is_outgoing(self.c.store.message("own"), pushed=False))
        self.assertTrue(self.offered("edited"))
        # A sender that posts first and fills the answer in is confirmed by its edit.
        copy = self.group_message("copy", "…")
        self.c._on_live(copy)
        self.assertTrue(self.offered("edited"))
        edit(copy, self.ANSWER)
        self.assertEqual(send.result(5), {"message_id": "copy"})
        # Later edits of the delivered message start no request and confirm no other answer with the same words.
        _, other = self.offer_for("other", {"id": "ask"})
        edit(copy, "/agent 再来一次")
        edit(copy, self.ANSWER)
        self.assertTrue(self.c._is_outgoing(self.c.store.message("copy"), pushed=False))
        self.assertTrue(self.offered("other"))
        self.assertEqual(self.report("other", message_id="om_other"), 200)
        self.assertEqual(other.result(5), {"message_id": "om_other"})
        self.assertEqual(len(self.hub.received), received)
        self.assertEqual(self.backend.sent, [])

    def test_a_copy_without_a_time_waits_for_the_receipt(self):
        self.main_stream()
        send = self.answer_in_group("timeless", self.group_message("ask", "/agent hello"))
        # at is this computer's clock then, which any old message would pass with.
        copy = dict(self.group_message("copy", self.ANSWER, at=time.time()), at_missing=True)
        self.c._on_live(copy)
        self.assertFalse(self.c._is_outgoing(self.c.store.message("copy"), pushed=False))
        self.assertTrue(self.offered("timeless"))
        self.assertEqual(self.report("timeless", message_id="copy"), 200)
        self.assertEqual(send.result(5), {"message_id": "copy"})
        self.assertTrue(self.c._is_outgoing(copy))

    def test_chat_mode_is_looked_up_only_for_awaited_words(self):
        looked_up = []

        def lock_is_free():
            free = self.c._outbound_lock.acquire(timeout=1)
            if free:
                self.c._outbound_lock.release()
            return free

        # Asked from another thread: the lock is reentrant for the one that looks the mode up.
        self.backend.is_thread_chat = lambda chat: looked_up.append(self.executor.submit(lock_is_free).result(5))
        self.backend.chat_info = mock.Mock(side_effect=TimeoutError("offline"))
        send = self.answer_in_group("mode", self.group_message("ask", "/agent hello"))
        looked_up.clear()
        self.assertFalse(self.c._is_outgoing(self.quoting("own1", "别的话", "other")))
        self.assertEqual(looked_up, [])
        self.assertFalse(self.c._is_outgoing(self.quoting("own2", self.ANSWER, "other")))
        self.assertEqual(looked_up, [True])
        self.assertEqual(self.report("mode", message_id="om_1"), 200)
        send.result(5)

    def test_multiple_registrants_self_send_and_claim_forbidden(self):
        self.c.set_outbound_contributions({"outbound_sender": [
            {"extension": "a", "item": {"id": "1"}},
            {"extension": "b", "item": {"id": "2"}},
        ]})
        result = self.c.channel_send(
            {"ref": "r6", "reply_to": "request", "text": "body", "kind": "answer"})
        self.assertTrue(result.get("message_id"))
        self.assertEqual(len(self.backend.sent), 1)

    def test_unregistered_and_non_extension_callers_are_rejected(self):
        self.assertEqual(self.request("GET", "claim?wait=1",
                                       headers={"X-Persona-Device": "extension:other"})[0], 403)
        self.assertEqual(self.request("GET", "claim?wait=1",
                                       headers={"X-Persona-Role": "full"})[0], 403)
        self.assertEqual(self.request("GET", "claim?wait=1",
                                       headers={"X-Persona-Role": "answer"})[0], 403)
        self.assertEqual(self.request("GET", "claim?wait=1",
                                       headers={"X-Persona-Device": "device-1"})[0], 403)

    def scan_old_message(self, ident="old", text="body"):
        """An own message with the answer's words from a day before the request, read live and from history."""
        old = self.echo(ident, text, at=time.time() - 86400)
        self.c._on_live(old)
        self.assertFalse(self.c._is_outgoing(old))
        self.assertFalse(self.c._is_outgoing(self.c.store.message(ident), pushed=False))

    def test_an_older_message_with_the_same_words_is_no_delivery(self):
        self.scan_old_message()
        with mock.patch.object(connector_mod, "OUTBOUND_REPORT_WAIT_SECONDS", 1):
            claim = self.claim_async()
            send = self.send("m1")
            claim.result(5)
            self.scan_old_message()
            result = send.result(10)
        self.assertNotEqual(result, {"message_id": "old"})
        self.assertEqual(self.c.store.outbound_delivery("channel:m1")["state"], "closed")
        self.assertEqual([m[1] for m in self.backend.sent], ["body\n\n" + self.c.suffix])
        self.assertEqual(self.done_reactions(), 1)

    def test_the_real_echo_or_report_still_counts_after_an_older_message(self):
        at = self.c.store.message("request")["at"]
        for ref, finish, result in (
                ("m2", lambda: self.c._on_live(self.echo("same-second", "body", at=at)),
                 "same-second"),
                ("m3", lambda: self.assertEqual(self.report("m3", message_id="om_3"), 200), "om_3")):
            with self.subTest(ref):
                claim = self.claim_async()
                send = self.send(ref)
                claim.result(5)
                self.scan_old_message()
                finish()
                self.assertEqual(send.result(5), {"message_id": result})
        # The reported delivery still waits for its own echo.
        self.scan_old_message()
        self.assertFalse(self.c.store.outbound_delivery("channel:m3")["matched_at"])
        self.assertTrue(self.c._is_outgoing(self.echo("echo-m3", "body"), pushed=False))
        self.assertEqual(self.backend.sent, [])

    def test_an_older_message_does_not_end_a_wait_resumed_after_a_restart(self):
        self.deliver_row("m4", ttl=25)
        send = self.send("m4")
        self.wait_until(lambda: "channel:m4" in self.c._outbound_waits, "the resumed wait")
        self.scan_old_message()
        self.assertEqual(self.report("m4", message_id="om_4"), 200)
        self.assertEqual(send.result(5), {"message_id": "om_4"})
        self.assertEqual(self.backend.sent, [])

    def test_the_echo_of_an_earlier_reply_does_not_confirm_the_next_one(self):
        # Both answers are the same words, and the first one was read after the second request was sent.
        echo = self.echo("echo-1", "body")
        for ref in ("m5", "m6"):
            claim = self.claim_async()
            send = self.send(ref)
            claim.result(5)
            self.assertTrue(self.c._is_outgoing(echo, pushed=False))
            if ref == "m6":
                self.assertEqual(self.report(ref, message_id="om_6"), 200)
            self.assertEqual(send.result(5), {"message_id": {"m5": "echo-1", "m6": "om_6"}[ref]})
        self.assertEqual(self.backend.sent, [])

    def test_a_request_without_a_time_counts_from_the_offer(self):
        started = time.time()
        self.c.store._do("UPDATE messages SET at = 0 WHERE id = 'request'")
        claim = self.claim_async()
        send = self.send("m7")
        claim.result(5)
        self.assertGreaterEqual(self.c.store.outbound_delivery("channel:m7")["created_at"], started)
        self.scan_old_message()
        self.assertEqual(self.report("m7", message_id="om_7"), 200)
        self.assertEqual(send.result(5), {"message_id": "om_7"})

    def test_a_malformed_report_gets_a_400_answer(self):
        self.deliver_row("n1", ttl=25)
        for raw in (b"not json", b'{"ref": ', b"\xff\xfe", b"[]", b""):
            with self.subTest(raw):
                conn = http.client.HTTPConnection("local", timeout=10)
                conn.sock = socket.socket(socket.AF_UNIX)
                self.addCleanup(conn.sock.close)
                conn.sock.connect(self.sock_path)
                conn.request("POST", SENDER_PREFIX + "report", raw,
                             {"X-Persona-Role": "extension", "X-Persona-Device": DEVICE})
                res = conn.getresponse()
                self.assertEqual((res.status, json.loads(res.read())), (400, {"code": "invalid_params"}))
        self.assertEqual(self.c.store.outbound_delivery("channel:n1")["state"], "offered")

    def test_only_an_open_offer_accepts_a_report(self):
        for ref, ok in (("k1", True), ("k2", False)):
            claim = self.claim_async()
            send = self.send(ref)
            claim.result(5)
            self.assertEqual(self.report(ref, ok=ok, message_id="om_first"), 200)
            send.result(5)
            self.assertEqual(self.report(ref, message_id="om_second"), 404)
        self.assertEqual(self.c.store.send_result("channel:k1"), "om_first")
        # Past its deadline an offer is over even before the hub's retry closes it.
        self.deliver_row("k3", ttl=-10)
        self.assertEqual(self.report("k3", message_id="om_late"), 409)
        self.assertEqual(self.c.store.outbound_delivery("channel:k3")["state"], "offered")

    def test_report_unknown_ref_is_404(self):
        status, _ = self.request("POST", "report", {"ref": "channel:nope", "ok": True})
        self.assertEqual(status, 404)

    def test_change_event_replaces_registrations(self):
        self.plugin.handle_event("extension.contributions_changed", {
            "contributions_to_me": {"outbound_sender": [{"extension": "later", "item": {"id": "x"}}]}})
        self.assertEqual(self.c.outbound_sender_ids(), ["later"])
        status, _ = self.request("GET", "claim?wait=1",
                                headers={"X-Persona-Device": DEVICE})
        self.assertEqual(status, 403)
        status, _ = self.request("GET", "claim?wait=1",
                                headers={"X-Persona-Device": "extension:later"})
        self.assertEqual(status, 200)

    def test_rich_text_echo_before_a_report_counts_as_success(self):
        claim = self.claim_async()
        send = self.send("r12", "**Result**: v1.2 (beta)\n\n- done")
        claim.result(5)
        handed = len(self.hub.received)
        echo = post_echo("echo1", "direct", (P, None, (BOLD, "Result"), (T, ": v1.2 (beta)")),
                         (UL, None, (LI, None, (T, "done"))), title="Reply")
        echo.update(root="request", parent="request", in_topic=True)
        self.c._on_live(echo)
        # The sender never reports: the read-back alone completes the wait.
        self.assertEqual(send.result(5), {"message_id": "echo1"})
        self.assertEqual(self.report("r12", message_id="om_late"), 404)
        self.assertEqual(self.backend.sent, [])
        self.assertEqual(self.done_reactions(), 1)
        # The same message read again, as catch-up does, still starts nothing.
        self.assertTrue(self.c._is_outgoing(echo, pushed=False))
        self.assertIsNone(self.c._agent_request(echo, ME))
        self.assertEqual(len(self.hub.received), handed)

    def test_retry_after_external_success_does_not_send_or_react_again(self):
        claim = self.claim_async()
        send = self.executor.submit(
            self.c.channel_send, {"ref": "r9", "reply_to": "request", "text": "body", "kind": "answer"})
        claim.result(5)
        self.request("POST", "report",
                     {"ref": "channel:r9", "ok": True, "message_id": "om_9"})
        self.assertEqual(send.result(5), {"message_id": "om_9"})
        self.assertEqual(len([r for r in self.backend.reactions
                               if r[1] == "request" and r[2] == "DONE"]), 1)
        # Same ref again replays the stored id without a second send or reaction.
        self.assertEqual(self.c.channel_send(
            {"ref": "r9", "reply_to": "request", "text": "body", "kind": "answer"}),
            {"message_id": "om_9"})
        self.assertEqual(self.backend.sent, [])
        self.assertEqual(len([r for r in self.backend.reactions
                              if r[1] == "request" and r[2] == "DONE"]), 1)

    def test_retry_without_reported_id_returns_success_without_message_id(self):
        claim = self.claim_async()
        send = self.executor.submit(
            self.c.channel_send, {"ref": "r11", "reply_to": "request", "text": "body",
                                  "kind": "answer"})
        claim.result(5)
        self.request("POST", "report",
                     {"ref": "channel:r11", "ok": True})
        self.assertEqual(send.result(5), {"external": True})
        self.assertEqual(self.c.channel_send(
            {"ref": "r11", "reply_to": "request", "text": "body", "kind": "answer"}),
            {"external": True})
        self.assertEqual(self.backend.sent, [])


@unittest.skipUnless(test_real.UPSTREAM and test_real.DEPS, "needs LARKX_UPSTREAM and LARKX_DEPS")
class PacketTest(unittest.TestCase):
    """larkx's own message after an offer, as LarkAgentX's client puts it on the wire."""
    setUpClass = classmethod(test_real.RealTest.setUpClass.__func__)
    tearDownClass = classmethod(test_real.RealTest.tearDownClass.__func__)

    def test_it_keeps_the_mode_the_chat_had_at_the_offer(self):
        """Feishu refuses isReplyInThread in a topic group, and without it a reply lands outside the topic in any other.
        By now LarkAgentX remembers the wrong mode, or remembers none and cannot ask."""
        t = OutboundSenderTest()
        t.setUp()
        self.addCleanup(t.doCleanups)
        t.c.reply_in_thread = True
        real, sent, done = RealBackend(test_real.ROOT, self.home.name, "test"), [], self.P.PutMessageResponse()
        done.message.id = "9001"
        client = real._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        client.api = mock.Mock(side_effect=TimeoutError("offline"))
        client._gateway_post = lambda packet: sent.append(packet) or self.P.Packet(
            payload=done.SerializeToString()).SerializeToString()
        t.backend.send = real.send
        for index, (topic, remembered, outcome, body) in enumerate(itertools.product(
                (True, False), ("the wrong mode", "nothing"), ("given back", "deadline", "restart"),
                ("可以上线", "**结论** 可以上线", "@示例同事 可以上线"))):
            with self.subTest(topic=topic, remembered=remembered, outcome=outcome, body=body):
                ref, request = "wire%d" % index, t.in_topic_group("ask-wire%d" % index, "/agent hello")
                client._thread_chats = {"team": not topic} if remembered == "the wrong mode" else {}
                sent.clear()
                t.backend.chat_info = lambda chat: t.group_info(topic)
                t.forget_chat_infos()
                test_agent.CommandThreadTest.receive(t, request)
                if outcome == "restart":
                    t.deliver_row(ref, ttl=0, text=body, request=request["id"], anchor="topic:" + request["id"],
                                  topic_group=topic)
                    t.out_of_reach()
                    send = t.answer_again(ref, body)
                else:
                    send = t.offer_for(ref, request, body)[1]
                    t.out_of_reach()
                    if outcome == "given back":
                        self.assertEqual(t.report(ref, ok=False), 200)
                    else:
                        t.pass_deadline(ref)
                        t.expire(ref)
                self.assertEqual(send.result(5), {"message_id": "9001"})
                self.assertEqual(len(sent), 1)
                packet = self.full_lark.messages.PutMessageRequest.FromString(sent[0].payload)
                self.assertEqual((packet.chatId, packet.rootId, packet.parentId), ("team", request["id"], request["id"]))
                self.assertEqual((packet.HasField("isReplyInThread"), packet.isReplyInThread), (not topic, not topic))
                self.assertFalse(packet.HasField("isThreadGroupTopic"))
        client.api.assert_not_called()


class PeerFlowTest(unittest.TestCase):
    """The real stdio Peer delivers initialize and the contributions event, not direct handle calls."""

    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.sock_path = os.path.join(self.directory.name, "api")
        self.backend = FixtureBackend()
        self.plugin = Plugin(
            {"id": "larkx", "version": "0", "contributes": {}}, lambda *_: self.backend)
        host, plugin_sock = socket.socketpair()
        self.host = host
        host.settimeout(10)
        self.peer = Peer(plugin_sock.makefile("r"), plugin_sock.makefile("w"),
                         self.plugin.handle, self.plugin.handle_event)
        self.peer_thread = threading.Thread(target=self.peer.serve, daemon=True)
        self.peer_thread.start()
        self.server = None

    def tearDown(self):
        try:
            if self.server:
                self.server.shutdown()
                self.server.server_close()
        finally:
            self.host.close()

    def write(self, payload):
        self.host.sendall((json.dumps(payload) + "\n").encode())

    def read(self):
        line = b""
        while not line.endswith(b"\n"):
            chunk = self.host.recv(4096)
            if not chunk:
                raise AssertionError("peer closed")
            line += chunk
        return json.loads(line.decode())

    def initialize(self, contributions):
        self.write({"id": 1, "method": "initialize", "params": {
            "protocol": 1, "extension": {"data_dir": self.directory.name}, "config": {},
            "contributions_to_me": contributions}})
        response = self.read()
        self.assertEqual(response["id"], 1)
        self.assertIn("result", response)
        return self.plugin.connector

    def test_event_and_full_claim_report_echo_flow(self):
        c = self.initialize({"outbound_sender": [{"extension": "first-sender", "item": {"id": "1"}}]})
        self.assertEqual(c.outbound_sender_ids(), ["first-sender"])
        # The hub Notify frame has event/params and no method or id: the Peer must dispatch it.
        self.write({"event": "extension.contributions_changed", "params": {
            "contributions_to_me": {"outbound_sender": [
                {"extension": SENDER, "item": {"id": "default"}}]}}})
        deadline = time.time() + 5
        while time.time() < deadline and c.outbound_sender_ids() != [SENDER]:
            time.sleep(0.01)
        self.assertEqual(c.outbound_sender_ids(), [SENDER])

        c._begin({"id": ME, "name": "Test"})
        request = tc.message("request", "direct", 1, sender=ME, text="/agent hello")
        c.store.add_message(request, "我", True)

        self.server = start(SimpleNamespace(connector=c), self.sock_path)
        claim_holder = {}

        def claim():
            conn = http.client.HTTPConnection("local", timeout=30)
            conn.sock = socket.socket(socket.AF_UNIX)
            conn.sock.connect(self.sock_path)
            conn.request("GET", SENDER_PREFIX + "claim?wait=25",
                         headers={"X-Persona-Role": "extension", "X-Persona-Device": DEVICE})
            res = conn.getresponse()
            claim_holder["offer"] = json.loads(res.read())["offer"]

        claim_thread = threading.Thread(target=claim, daemon=True)
        claim_thread.start()
        deadline = time.time() + 5
        while time.time() < deadline and not c._outbound_waiters:
            time.sleep(0.01)

        self.write({"id": 2, "method": "channel.send", "params": {
            "ref": "r1", "reply_to": "request", "text": "answer body", "kind": "answer"}})
        deadline = time.time() + 5
        while time.time() < deadline and "offer" not in claim_holder:
            time.sleep(0.01)
        self.assertIsNotNone(claim_holder.get("offer"))
        self.assertEqual(claim_holder["offer"]["body"], "answer body")

        conn = http.client.HTTPConnection("local", timeout=10)
        conn.sock = socket.socket(socket.AF_UNIX)
        conn.sock.connect(self.sock_path)
        conn.request("POST", SENDER_PREFIX + "report",
                     json.dumps({"ref": "channel:r1", "ok": True, "message_id": "om_1"}).encode(),
                     {"X-Persona-Role": "extension", "X-Persona-Device": DEVICE,
                      "Content-Type": "application/json"})
        res = conn.getresponse()
        self.assertEqual(res.status, 200, res.read())
        response = self.read()
        self.assertEqual(response["id"], 2)
        self.assertEqual(response["result"], {"message_id": "om_1"})

        # The unsuffixed echo must not start another agent turn and the done reaction is sent once.
        echo = post_echo("echo1", "direct", (P, None, (T, "answer body")))
        echo.update(root="request", parent="request", in_topic=True)
        c._on_live(echo)
        self.assertTrue(c.store.sent_message("echo1", ME))
        self.assertIsNone(c._agent_request(echo, ME))
        done = [r for r in self.backend.reactions if r[1] == "request" and r[2] == "DONE"]
        self.assertEqual(len(done), 1)

    def test_the_last_of_two_registration_changes_wins(self):
        c = self.initialize({})
        real, applied = c.set_outbound_contributions, threading.Event()

        def slow_first(contributions):
            if contributions["outbound_sender"][0]["extension"] == "first":
                applied.wait(0.5)  # The second change overtakes this one unless events run in order.
            real(contributions)
            applied.set()

        with mock.patch.object(c, "set_outbound_contributions", side_effect=slow_first) as changes:
            for name in ("first", "second"):
                self.write({"event": "extension.contributions_changed", "params": {
                    "contributions_to_me": {"outbound_sender": [{"extension": name, "item": {"id": "1"}}]}}})
            # Events run on the reader, so the answer to a later request follows both.
            self.write({"id": 3, "method": "ping", "params": {}})
            self.assertEqual(self.read(), {"id": 3, "result": {}})
            self.assertEqual(changes.call_count, 2)
        self.assertEqual(c.outbound_sender_ids(), ["second"])

    def test_a_failing_event_is_logged_by_type_and_the_reader_goes_on(self):
        self.initialize({})
        log = io.StringIO()
        with contextlib.redirect_stderr(log), mock.patch.object(
                self.plugin.connector, "set_outbound_contributions", side_effect=ValueError("private detail")):
            self.write({"event": "extension.contributions_changed", "params": {}})
            self.write({"id": 4, "method": "ping", "params": {}})
            self.assertEqual(self.read()["id"], 4)
        self.assertIn("ValueError", log.getvalue())
        self.assertNotIn("private detail", log.getvalue())


if __name__ == "__main__":
    unittest.main()
