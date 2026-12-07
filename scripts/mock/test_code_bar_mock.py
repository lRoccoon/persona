"""The mock hub's reply with a long code block (code_bar_mock.py, #25186): a short block, a block much taller than a
screen and words after it, in an Agents chat only with the switch on.

    python3 -B -m unittest scripts/mock/test_code_bar_mock.py
"""
import importlib
import os
import re
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import code_bar_mock as m  # noqa: E402


class Hub:
    def __init__(self):
        self.ITEMS = {}
        self.SESSIONS = []

    def it(self, role, kind, seq, text=""):
        return {"role": role, "kind": kind, "seq": seq, "text": text}

    def sess(self, machine, session_id, title, cwd, *rest):
        return {"machine_id": machine, "session_id": session_id, "title": title, "cwd": cwd}


class Domain:
    def __init__(self):
        self.hub = Hub()
        self.helps = []

    def help(self, line):
        self.helps.append(line)


def registered(mode):
    os.environ["MOCK_CODE_BAR"] = mode
    try:
        importlib.reload(m)
        d = Domain()
        m.register(d)
        return d
    finally:
        os.environ.pop("MOCK_CODE_BAR", None)
        importlib.reload(m)


class CodeBarMockTest(unittest.TestCase):
    def test_the_reply_has_a_short_block_a_long_one_and_words_after(self):
        blocks = re.findall(r"^```(\w*)\n(.*?)^```", m.REPLY, re.M | re.S)
        self.assertEqual([lang for lang, _ in blocks], ["bash", "python"])
        self.assertEqual(blocks[0][1].count("\n"), 1)
        self.assertEqual(blocks[1][1].count("\n"), 140)
        self.assertTrue(m.REPLY.rstrip().endswith(m.LAST))

    def test_the_switch_adds_the_chat(self):
        d = registered("1")
        self.assertEqual([s["session_id"] for s in d.hub.SESSIONS], [m.SESSION])
        self.assertEqual([i["role"] for i in d.hub.ITEMS[m.SESSION]], ["user", "assistant"])
        self.assertEqual(len(d.helps), 1)

    def test_off_it_adds_nothing(self):
        d = registered("")
        self.assertEqual(d.hub.SESSIONS, [])
        self.assertEqual(d.hub.ITEMS, {})


if __name__ == "__main__":
    unittest.main()
