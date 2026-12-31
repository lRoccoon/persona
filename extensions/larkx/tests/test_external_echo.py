"""External outbound-sender echo registry and text normalization."""
import itertools
import json
import os
import random
import sqlite3
import sys
import tempfile
import threading
import time
import unittest
from concurrent.futures import ThreadPoolExecutor, TimeoutError as NotDone
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import test_connector as tc
from larkx_persona.connector import (
    Connector, answer_fingerprint, echo_fingerprints, read_back_fingerprints, sent_fingerprint)
from larkx_persona.mention_marks import mark, same_answer
from larkx_persona.real import mark_at_tags, normalize
from larkx_persona.store import MAIN_STREAM, Store

ME = tc.ME
VISITOR = "u_visitor"


def echo_message(msg_id, chat, text, *, sender=ME, **extra):
    m = tc.message(msg_id, chat, 2, sender=sender, text=text)
    m.update(extra)
    return m


def delivery(ref="channel:r1", *, account=ME, chat="c1", text="answer", now=1_000_000.0, ttl=3600,
             anchor=MAIN_STREAM, request="request"):
    return {"ref": ref, "account": account, "chat": chat, "anchor": anchor, "request": request,
            "fingerprint": echo_fingerprints(text).pop(),
            "extension": "example-sender", "created_at": now, "deadline": now + ttl}


# The tables of an outbound_sender database as versions since 0.30.0 created them before anchors.
SCHEMA_BEFORE_ANCHORS = """
CREATE TABLE sends (key TEXT PRIMARY KEY, result TEXT, account TEXT, owner TEXT);
CREATE TABLE outbound_deliveries (
  ref TEXT PRIMARY KEY, account TEXT NOT NULL, chat TEXT NOT NULL, fingerprint TEXT NOT NULL,
  extension TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'offered', created_at REAL NOT NULL, deadline REAL NOT NULL,
  matched_at REAL NOT NULL DEFAULT 0, message_id TEXT NOT NULL DEFAULT '');
CREATE INDEX outbound_deliveries_deadline ON outbound_deliveries (deadline);
"""


class EchoTextTest(unittest.TestCase):
    def test_markdown_and_rich_text_readback_have_one_fingerprint(self):
        source = (
            "# Report\n"
            "- **done** `foo_bar` and [docs](https://example.com/a)\n"
            "1. first\n"
            "> quoted"
        )
        readback = "Report\ndone foo_bar and docs\n1. first\nquoted"
        self.assertEqual(echo_fingerprints(source), echo_fingerprints(readback))

    def test_whitespace_is_ignored(self):
        self.assertEqual(echo_fingerprints("hello   world\n\n\there"), echo_fingerprints("hello world here"))
        self.assertEqual(echo_fingerprints("第一段\n\n第二段"), echo_fingerprints("第一段第二段"))

    def test_different_words_never_match(self):
        self.assertNotEqual(echo_fingerprints("请确认订单号"),
                            echo_fingerprints("请确认订单号吗"))
        self.assertNotEqual(echo_fingerprints("meeting at 3"),
                            echo_fingerprints("meeting at 4"))
        self.assertNotEqual(echo_fingerprints("/agent deploy"),
                            echo_fingerprints("/agent deploy now"))

    def test_markdown_field_is_a_second_variant(self):
        forms = echo_fingerprints("Report", "## Report\n- **done**")
        self.assertIn("Report", forms)
        self.assertIn("Reportdone", forms)

    def test_empty_text_has_no_fingerprint(self):
        self.assertEqual(echo_fingerprints("   "), set())


# Rich-text element tags as larkx's decoder reads them.
T, P, AT, A, BOLD, ITALIC = 1, 3, 5, 6, 7, 8
H1, H2, H3, UL, OL, LI, QUOTE, CODE, CODE_BLOCK, HR, NATIVE = 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 49


def text_echo(msg_id, chat, *elements, **raw):
    """A text message of the user's as real.normalize decodes it. An element is a text or (account, label) for a mention;
    raw are other fields Feishu gives, such as chat_type, position, root_id and parent_id."""
    fixture = tc.NormalizeTest()
    data = fixture.rich(*((T, fixture.prop((1, e))) if isinstance(e, str) else
                          (AT, fixture.prop(*((1, e[0]), (2, e[1])))) for e in elements))
    text = "".join(e if isinstance(e, str) else e[1] or "[@]" for e in elements)
    return dict(normalize({"msg_id": msg_id, "chat_id": chat, "msg_type": 4, "msg_type_name": "TEXT", "content": text,
                           "content_data": data, "position": 2, "create_time": time.time(), **raw}, fixture.key), sender=ME)


def post_echo(msg_id, chat, *elements, title="", position=2, **more):
    """A rich-text message of the user's as real.normalize decodes it. An element is (tag, text or fields, *children)."""
    fixture, nodes = tc.NormalizeTest(), {}

    def add(element):
        tag, value, *children = element
        key = str(len(nodes) + 1)
        nodes[key] = {}
        fields = ((1, value),) if isinstance(value, str) else value or ()
        nodes[key].update(fixture.node(tag, fields=fields, children=[add(child) for child in children]))
        return key

    data = dict(fixture.tree([add(element) for element in elements], nodes), title=title)
    raw = {"msg_id": msg_id, "chat_id": chat, "msg_type": 2, "msg_type_name": "POST", "content": "",
           "content_data": data, "position": position, "create_time": time.time(), **more}
    return dict(normalize(raw, fixture.key), sender=ME)


def link(label, url):
    return (A, ((1, url), (2, label)))


class ReadBackTest(unittest.TestCase):
    """What the real decoder makes of a sent answer has the fingerprint registered for its Markdown."""

    URL = "https://example.com/a"
    CASES = {
        "one paragraph": ("可以，明天上线", [(P, None, (T, "可以，明天上线"))]),
        "two paragraphs": ("第一段\n\n第二段", [(P, None, (T, "第一段")), (P, None, (T, "第二段"))]),
        "bold": ("**结论**：可以", [(P, None, (T, "结论"), (T, "：可以"))]),
        "bold and italic elements": ("**结论**：*可以*", [(P, None, (BOLD, "结论"), (T, "："), (ITALIC, "可以"))]),
        "special characters": ("v1.2 (beta) a_b #3 - ok, 2 * 3 * 4", [(P, None, (T, "v1.2 (beta) a_b #3 - ok, 2 * 3 * 4"))]),
        "link": ("见 [文档](%s) 说明" % URL, [(P, None, (T, "见 "), link("文档", URL), (T, " 说明"))]),
        "labelled and bare links": ("见 [文档](%s) 和 %s/b" % (URL, URL),
                                    [(P, None, (T, "见 "), link("文档", URL), (T, " 和 "), link("", URL + "/b"))]),
        "native markdown": ("**结论**\n- 一\n- 二", [(P, None, (NATIVE, "**结论**\n- 一\n- 二"))]),
        "headings": ("# 一级\n## 二级\n### 三级\n正文", [(H1, "一级"), (H2, "二级"), (H3, "三级"), (P, None, (T, "正文"))]),
        "bullets": ("要点：\n- 一\n* 二", [(P, None, (T, "要点：")), (UL, None, (LI, None, (T, "一")), (LI, None, (T, "二")))]),
        "numbered list": ("1. 甲\n2. 乙 v1.2", [(OL, None, (LI, None, (T, "甲")), (LI, None, (T, "乙 v1.2")))]),
        "nested list": ("- 一\n    - 二\n        - 三\n- 四", [(UL, None, (LI, None, (T, "一"), (UL, None, (
            LI, None, (T, "二"), (UL, None, (LI, None, (T, "三")))))), (LI, None, (T, "四")))]),
        "numbered list with bullets": ("1. 甲\n   - 细节\n2. 乙", [(OL, None, (LI, None, (T, "甲"), (UL, None, (
            LI, None, (T, "细节")))), (LI, None, (T, "乙")))]),
        "inline code": ("运行 `a_b --x=1` 即可", [(P, None, (T, "运行 "), (CODE, "a_b --x=1"), (T, " 即可"))]),
        "code block": ("如下：\n```python\n# note\nprint(1)\n```\n完", [
            (P, None, (T, "如下：")), (CODE_BLOCK, "# note\nprint(1)\n"), (P, None, (T, "完"))]),
        "quote": ("> 引用 (a)\n\n回答", [(QUOTE, None, (P, None, (T, "引用 (a)"))), (P, None, (T, "回答"))]),
        "rule": ("上\n\n---\n\n下", [(P, None, (T, "上")), (HR, None), (P, None, (T, "下"))]),
        "native table": ("| 项 | 值 |\n|---|---|\n| a_b | 1.2 |", [(NATIVE, "| 项 | 值 |\n|---|---|\n| a_b | 1.2 |")]),
    }

    def matches(self, body, echo):
        return bool(echo_fingerprints(body) & read_back_fingerprints(echo))

    def test_every_supported_format_matches_with_and_without_a_title(self):
        for name, (body, elements) in self.CASES.items():
            for title in ("", "回复 (1)"):
                with self.subTest(name, title=title):
                    self.assertTrue(self.matches(body, post_echo("e", "c", *elements, title=title)))

    def test_no_format_matches_another_answer(self):
        for name, (_, elements) in self.CASES.items():
            echo = post_echo("e", "c", *elements)
            for other, (body, _) in self.CASES.items():
                if other != name and not {name, other} <= {"bold", "bold and italic elements"}:
                    with self.subTest(name, other=other):
                        self.assertFalse(self.matches(body, echo))

    def test_any_changed_word_number_mark_or_paragraph_is_another_message(self):
        body = "可以，3 点上线 (v1.2)。\n\n1. 不要回滚"
        for same, words in ((True, ("可以，3 点上线 (v1.2)。", "1. 不要回滚")),
                            (False, ("可以，4 点上线 (v1.2)。", "1. 不要回滚")),
                            (False, ("可以，3 点上线 (v12)。", "1. 不要回滚")),
                            (False, ("可以，3 点上线 (v1.2)！", "1. 不要回滚")),
                            (False, ("可以，3 点上线 v1.2。", "1. 不要回滚")),
                            (False, ("可以，3 点上线 (v1.2)。", "1. 要回滚")),
                            (False, ("可以，3 点上线 (v1.2)。", "2. 不要回滚")),
                            (False, ("可以，3 点上线 (v1.2)。",)),
                            (False, ("可以，3 点上线 (v1.2)。", "1. 不要回滚", "好"))):
            with self.subTest(words):
                self.assertEqual(self.matches(body, post_echo("e", "c", *((P, None, (T, w)) for w in words))), same)

    def test_marks_that_only_look_like_markdown_are_kept(self):
        for body, other in (("#3 已修", "3 已修"), ("-5 度", "5 度"), ("1. 通过", "2. 通过"), ("a_b", "ab"), ("2 * 3", "2 3")):
            with self.subTest(body):
                self.assertTrue(self.matches(body, post_echo("e", "c", (P, None, (T, body)))))
                self.assertFalse(self.matches(body, post_echo("e", "c", (P, None, (T, other)))))

    def test_the_title_line_belongs_to_decoded_rich_text_only(self):
        typed = tc.message("m", "c", 1, sender=ME, text="[富文本] 回复\n正文")
        self.assertFalse(self.matches("正文", dict(typed, markdown="")))
        self.assertTrue(self.matches("[富文本] 回复\n正文", dict(typed, markdown="")))

    def test_formats_that_cannot_be_read_back(self):
        # Documented limits: the decoded message no longer has what the answer said.
        for name, body, elements in (
            ("list numbers the sender changed", "3. 甲", [(OL, None, (LI, None, (T, "甲")))]),
            ("a table drawn as text", "| a | b |\n|---|---|\n| 1 | 2 |", [(P, None, (T, "a b")), (P, None, (T, "1 2"))]),
        ):
            with self.subTest(name):
                self.assertFalse(self.matches(body, post_echo("e", "c", *elements)))
        card = normalize({"msg_id": "e", "chat_id": "c", "msg_type_name": "CARD", "content": "[卡片] 正文",
                          "content_data": {}}, lambda *_: "")
        self.assertFalse(self.matches("正文", card))


def at(user, label=""):
    return (AT, ((1, user), (2, label)))


class MentionReadBackTest(unittest.TestCase):
    """An answer that mentions people is read back when the same accounts are mentioned at the same places, whatever
    label Feishu gives them; names decide only for an <at> tag, whose ou_… id larkx cannot look up."""

    NAMES = {"7001": ["小王", "王小明"], "7002": ["Li Lei"]}

    def answer(self, body, names=NAMES):
        return answer_fingerprint(body, [{"id": account, "name": known[0]} for account, known in names.items()])[0]

    def reported(self, text, body, names=NAMES):
        return sent_fingerprint(text, {"fingerprint": self.answer(body, names), "mentions": json.dumps(names)})

    def matches(self, body, echo, names=NAMES):
        return any(same_answer(self.answer(body, names), f, names) for f in read_back_fingerprints(echo))

    def test_every_label_and_message_type(self):
        def item(*children):
            return (LI, None, *children)

        lei = at("7002", "Li Lei")
        for label in ("@小王", "小王", "", "王小明", "@王小明", "改过的新名字"):
            wang = at("7001", label)
            for name, body, echo in (
                ("text", "@小王 请看 v1.2", text_echo("e", "c", ("7001", label), " 请看 v1.2")),
                ("text around", "好的，@小王 请看", text_echo("e", "c", "好的，", ("7001", label), " 请看")),
                ("twice", "@小王 你好，@小王", text_echo("e", "c", ("7001", label), " 你好，", ("7001", label))),
                ("two people", "@小王 @Li Lei 请看", text_echo("e", "c", ("7001", label), " ", ("7002", "Li Lei"), " 请看")),
                ("post", "**结论** @小王 可以", post_echo("e", "c", (P, None, (BOLD, "结论"), (T, " "), wang, (T, " 可以")))),
                ("titled post", "@小王 可以", post_echo("e", "c", (P, None, wang, (T, " 可以")), title="回复 @小王")),
                ("two paragraphs", "第一段\n\n@小王 请看", post_echo("e", "c", (P, None, (T, "第一段")), (P, None, wang, (T, " 请看")))),
                ("numbered list", "1. @小王 上线\n2. 通知 小李", post_echo("e", "c", (
                    OL, None, item(wang, (T, " 上线")), item((T, "通知 小李"))))),
                ("nested numbered list", "1. 甲\n   1. @小王 看\n   2. @Li Lei 改\n2. 乙", post_echo("e", "c", (
                    OL, None, item((T, "甲"), (OL, None, item(wang, (T, " 看")), item(lei, (T, " 改")))), item((T, "乙"))))),
                ("bullets", "- @小王 上线\n- @Li Lei 验证", post_echo("e", "c", (
                    UL, None, item(wang, (T, " 上线")), item(lei, (T, " 验证"))))),
            ):
                with self.subTest(name, label=label):
                    self.assertTrue(self.matches(body, echo))

    def test_a_mention_of_nobody_certain_is_not_left_out(self):
        """An answer without mentions is not one that has a mention larkx cannot tell whose."""
        for name, echo in (
            ("text", text_echo("e", "c", ("", ""), "请看")),
            ("rich text", post_echo("e", "c", (P, None, at("", ""), (T, "请看")))),
            ("native Markdown", post_echo("e", "c", (P, None, (NATIVE, "<at>小王</at>请看")))),
        ):
            with self.subTest(name):
                self.assertFalse(self.matches("请看", echo))

    def test_any_number_of_people_whose_names_all_changed(self):
        people = {"80%02d" % i: ["名%d" % i, "别名%d" % i, "又名%d" % i] for i in range(20)}
        body = " ".join("@" + known[0] for known in people.values())
        self.assertTrue(self.matches(body, text_echo("e", "c", *((user, "改名 %s" % user) for user in people)), people))
        others = [*list(people)[:-1], "9999"]
        self.assertFalse(self.matches(body, text_echo("e", "c", *((user, people.get(user, ["名19"])[0]) for user in others)), people))

    def test_other_people_words_and_places_are_another_message(self):
        body = "@小王 请看"
        for name, echo in (
            ("another person of the same name", text_echo("e", "c", ("7009", "小王"), " 请看")),
            ("another person of the same name, shown with @", text_echo("e", "c", ("7009", "@小王"), " 请看")),
            ("another person of the same name in rich text", post_echo("e", "c", (P, None, at("7009", "小王"), (T, " 请看")))),
            ("the other person of the answer", text_echo("e", "c", ("7002", "小王"), " 请看")),
            ("a mention of nobody", text_echo("e", "c", ("", "@小王"), " 请看")),
            ("the same text without a mention", text_echo("e", "c", "@小王 请看")),
            ("the same rich text without a mention", post_echo("e", "c", (P, None, (T, "@小王 请看")))),
            ("the same native Markdown without a mention", post_echo("e", "c", (P, None, (NATIVE, "@小王 请看")))),
            ("the name as code", post_echo("e", "c", (P, None, (CODE, "@小王"), (T, " 请看")))),
            ("the name typed", text_echo("e", "c", "小王 请看")),
            ("a tag typed in a text", text_echo("e", "c", '<at user_id="7001">小王</at> 请看')),
            ("a tag typed in rich text", post_echo("e", "c", (P, None, (T, '<at user_id="7001">小王</at> 请看')))),
            ("a tag as code", post_echo("e", "c", (P, None, (NATIVE, '`<at user_id="7001">小王</at>` 请看')))),
            ("a tag in a code block", post_echo("e", "c", (P, None, (NATIVE, '```\n<at user_id="7001">小王</at> 请看\n```')))),
            ("other words", text_echo("e", "c", ("7001", "小王"), " 请看看")),
            ("a mention more", text_echo("e", "c", ("7001", "小王"), ("7002", "Li Lei"), " 请看")),
            ("a mention elsewhere", text_echo("e", "c", "请看 ", ("7001", "小王"))),
        ):
            with self.subTest(name):
                self.assertFalse(self.matches(body, echo))
        swapped = text_echo("e", "c", ("7002", "小王"), " 问 ", ("7001", "Li Lei"))
        self.assertFalse(self.matches("@小王 问 @Li Lei", swapped))

    def test_what_is_only_text_in_the_answer_is_only_text_in_its_copy(self):
        tag = '<at user_id="ou_x">小王</at>'
        for name, body, same, other in (
            ("nobody larkx knows", "@路人 请看", text_echo("e", "c", "@路人 请看"), text_echo("e", "c", ("7003", "@路人"), " 请看")),
            ("everyone", "@所有人 开会", text_echo("e", "c", "@所有人 开会"), text_echo("e", "c", ("all", "@所有人"), " 开会")),
            ("a name in code", "运行 `@小王` 请看", post_echo("e", "c", (P, None, (T, "运行 "), (CODE, "@小王"), (T, " 请看"))),
             post_echo("e", "c", (P, None, (T, "运行 "), at("7001", "@小王"), (T, " 请看")))),
            ("a name typed before its mention", "小王 问 @小王", text_echo("e", "c", "小王 问 ", ("7001", "小王")),
             text_echo("e", "c", ("7001", "小王"), " 问 小王")),
            ("a tag", tag + " 请看", text_echo("e", "c", tag + " 请看"), post_echo("e", "c", (P, None, (NATIVE, tag + " 请看")))),
            ("a tag in code", "`%s` 请看" % tag, post_echo("e", "c", (P, None, (NATIVE, "`%s` 请看" % tag))),
             post_echo("e", "c", (P, None, (NATIVE, tag + " 请看")))),
        ):
            with self.subTest(name):
                self.assertTrue(self.matches(body, same))
                self.assertFalse(self.matches(body, other))

    def test_mention_tags_in_native_markdown(self):
        body = "1. @小王 上线\n2. @Li Lei 验证"
        for tag, same in (
            ('<at user_id="7001">小王</at>', True), ('<at user_id="7001">改过的新名字</at>', True),
            ('<at user_id="7001"></at>', True), ("<at id=ou_x>小王</at>", True), ("<at id=ou_x>@王小明</at>", True),
            ("<AT user_id='ou_x'> 小王 </AT>", True), ("<at open_id=ou_x>小 王</at>", True),
            ('<at user_id = "7001">改过的新名字</at>', True), ("<at\tuser_id\t=\t'ou_x' >小王</at>", True),
            ('<at user_id="7001" user_name="谁" id=7001>小王</at>', True),
            # The account decides where there is one, however the tag is written.
            ('<at user_id="7009">小王</at>', False), ('<at user_id = "7009">小王</at>', False),
            ("<at user_id= 7009>小王</at>", False), ('<at user_id="07001">小王</at>', False),
            ('<at user_name="x" user_id="7009">小王</at>', False),
            # Without one certain id the name proves nothing.
            ("<at>小王</at>", False), ("<at >小王</at>", False), ('<at user_id="">小王</at>', False),
            ('<at user_id="bogus">小王</at>', False), ('<at user_id="ou_">小王</at>', False), ('<at user_id="ou_x y">小王</at>', False),
            ('<at user_id="on_x">小王</at>', False), ('<at email="ou_x">小王</at>', False), ('<at user_name="小王">小王</at>', False),
            ('<at user_id="7001" open_id="ou_x">小王</at>', False), ('<at user_id="ou_x" user_id="7009">小王</at>', False),
            ('<at user_id="ou_x" id="ou_y">小王</at>', False), ('<at user_id="ou_x>小王</at>', False), ("<at ou_x>小王</at>", False),
            ('<at user_id="ou_x" 7009>小王</at>', False), ('<at user_id="７００１">小王</at>', False),
            ('<at user_id="ou_x">改过的新名字</at>', False), ('<at user_id="ou_x"></at>', False), ("<at>小李</at>", False),
            ('<at user_id="all">小王</at>', False), ('<at user_id="ou_x">小王', False), ("&lt;at&gt;小王&lt;/at&gt;", False),
        ):
            with self.subTest(tag):
                sent = "1. %s 上线\n2. <at user_id=\"7002\">Li Lei</at> 验证" % tag
                self.assertEqual(self.matches(body, post_echo("e", "c", (P, None, (NATIVE, sent)))), same)

    def test_a_name_two_mentioned_people_have_is_nobodys(self):
        names = {"7001": ["小王", "王明"], "7002": ["王明"]}
        body = "@小王 @王明 请看"
        native = '<at user_id="ou_1">小王</at> <at user_id="%s">王明</at> 请看'
        self.assertFalse(self.matches(body, post_echo("e", "c", (P, None, (NATIVE, native % "ou_2"))), names))
        first = '<at user_id="ou_1">王明</at> <at user_id="7002">王明</at> 请看'
        self.assertFalse(self.matches(body, post_echo("e", "c", (P, None, (NATIVE, first))), names))
        self.assertTrue(self.matches(body, post_echo("e", "c", (P, None, (NATIVE, native % "7002"))), names))

    def test_a_reported_text_may_have_the_names_or_the_tags(self):
        body = "@小王 请看 `@小王`"
        for text in (body, '<at user_id="ou_x">小王</at> 请看 `@小王`', '<at user_id="7001">谁</at> 请看 `@小王`'):
            with self.subTest(text):
                self.assertEqual(self.reported(text, body), self.answer(body))
        # Whom the sender mentioned is as uncertain in what it reports as in the copy: only its report counts then.
        for renamed in ('<at user_id="ou_x">新名字</at> 请看', "<at>小王</at> 请看", '<at user_id="bogus">小王</at> 请看'):
            with self.subTest(renamed):
                echo = post_echo("e", "c", (P, None, (NATIVE, renamed)))
                sent = self.reported(renamed, "@小王 请看")
                self.assertFalse(any(same_answer(sent, f, self.NAMES) for f in read_back_fingerprints(echo)))
                self.assertFalse(self.matches("@小王 请看", echo))
        # A tag that is only words in the answer is no mention when the report repeats them.
        self.assertEqual(self.reported(renamed, renamed), self.answer(renamed))
        self.assertTrue(self.matches(renamed, text_echo("e", "c", renamed)))
        self.assertFalse(self.matches(renamed, echo))

    def test_nobody_can_write_a_mention_by_hand(self):
        forged = mark("7001") + " 请看"
        for echo in (text_echo("e", "c", forged), post_echo("e", "c", (P, None, (T, forged))),
                     post_echo("e", "c", (P, None, (NATIVE, forged))), text_echo("e", "c", forged, ("7002", "Li Lei"))):
            with self.subTest(echo["type"]):
                self.assertFalse(self.matches("@小王 请看", echo))
                self.assertFalse(any(mark("7001") in f for f in read_back_fingerprints(echo)))
        self.assertNotIn(mark("7001"), self.answer(forged))
        self.assertNotIn(mark("7001"), self.reported(forged, "@小王 请看"))

    def test_mentions_the_decoder_did_not_mark_prove_nothing(self):
        kept = {"text": "@小王 请看", "markdown": "", "type": "TEXT", "mentions": [{"id": "7001", "start": 0, "end": 3, "label": "@小王"}]}
        self.assertEqual(read_back_fingerprints(kept), set())

    def test_long_broken_tags_take_time_in_proportion_to_their_length(self):
        """A second look at each character per tag or space takes seconds at one of the shorter lengths already."""
        for piece in (" ", "\t\n", "<at ", '<at user_id="ou_x" ', "<at> x ", "</at>", " id=", "<at><at>", " id = '",
                      "<at" + " x" * 240 + " id =" + " " * 10 + ">小王</at>"):
            for start in ("", "<at", '<at user_id="ou_x">'):
                with self.subTest(piece, start=start):
                    for size in (2_000, 32_000, 200_000):
                        text = start + piece * (size // len(piece))
                        began = time.thread_time()
                        self.reported(text, "@小王 请看")
                        mark_at_tags(text)
                        self.assertLess(time.thread_time() - began, 3, size)


class DeliveryStoreTest(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.path = os.path.join(self.directory.name, "larkx.db")
        self.store = Store(self.path)
        self.now = 1_000_000.0

    def tearDown(self):
        self.store.close()

    def consume(self, account, chat, text, message_id, *, now, at=None, store=None, anchor=MAIN_STREAM, quote=""):
        """The ref the message confirms (several joined), "" when it is no echo, UNDECIDED when it may be of several."""
        store = store or self.store
        store.clock = lambda: now
        confirmed = store.consume_external_echo(
            account, chat, echo_fingerprints(text), message_id, anchor=anchor, quote=quote, at=now if at is None else at)
        return "" if confirmed is None else "+".join(confirmed) or self.UNDECIDED

    UNDECIDED = "undecided"

    def settle(self, ref, state, *, store=None, now=None, **reported):
        store = store or self.store
        store.clock = lambda: self.now if now is None else now
        return store.settle_outbound_delivery(ref, state, **reported)

    def state(self, ref):
        row = self.store.outbound_delivery(ref)
        return row["state"], bool(row["matched_at"])

    def create(self, **kwargs):
        row = delivery(**kwargs)
        self.store.create_outbound_delivery(lambda _: row)
        return row

    def test_consume_records_the_message_id_and_marks_matched(self):
        self.create()
        ref = self.consume(ME, "c1", "answer", "m1", now=self.now)
        self.assertEqual(ref, "channel:r1")
        self.assertTrue(self.store.sent_message("m1", ME))
        row = self.store.outbound_delivery("channel:r1")
        self.assertEqual(row["message_id"], "m1")
        self.assertTrue(row["matched_at"])

    def test_account_and_chat_are_isolated(self):
        self.create()
        self.assertEqual("", self.consume("other", "c1", "answer", "m1", now=self.now))
        self.assertEqual("", self.consume(ME, "other-chat", "answer", "m1", now=self.now))
        self.assertEqual("channel:r1", self.consume(ME, "c1", "answer", "m1", now=self.now))

    def test_only_a_confirmed_delivery_matches_after_its_deadline(self):
        for state, before, after in (("offered", True, False), ("succeeded", True, True), ("failed", False, False)):
            for now, matches in ((self.now + 9, before), (self.now + 11, after)):
                with self.subTest(state=state, now=now):
                    ref = "channel:%s:%s" % (state, now)
                    self.create(ref=ref, chat=ref, ttl=10)
                    if state != "offered":
                        self.settle(ref, state)
                    self.assertEqual(ref if matches else "", self.consume(ME, ref, "answer", "m:" + ref, now=now))
                    self.assertEqual(self.store.outbound_delivery(ref)["state"], "succeeded" if matches else state)

    def test_an_ended_delivery_keeps_its_state_and_reported_id(self):
        self.create()
        self.settle("channel:r1", "succeeded", message_id="om_1")
        self.assertIsNone(self.settle("channel:r1", "failed"))
        self.consume(ME, "c1", "answer", "m1", now=self.now)
        row = self.store.outbound_delivery("channel:r1")
        self.assertEqual((row["state"], row["message_id"]), ("succeeded", "om_1"))
        self.assertTrue(self.store.sent_message("m1", ME))

    def test_a_message_older_than_the_request_never_matches(self):
        for state in ("offered", "succeeded"):
            with self.subTest(state):
                ref = "channel:" + state
                self.create(ref=ref, chat=ref)
                if state == "succeeded":
                    self.settle(ref, state, message_id="om_1")
                before = self.store.outbound_delivery(ref)
                for at in (0, self.now - 86400, self.now - 0.001):
                    self.assertEqual("", self.consume(ME, ref, "answer", "old", now=self.now + 1, at=at))
                self.assertEqual(self.store.outbound_delivery(ref), before)
                self.assertFalse(self.store.sent_message("old", ME))
                # Feishu may stamp the request and its answer with the same time.
                self.assertEqual(ref, self.consume(ME, ref, "answer", "new:" + ref, now=self.now + 1, at=self.now))

    def test_one_message_confirms_one_delivery(self):
        self.create(ref="channel:r1")
        self.assertEqual("channel:r1", self.consume(ME, "c1", "answer", "m1", now=self.now))
        self.create(ref="channel:r2")
        self.assertEqual("", self.consume(ME, "c1", "answer", "m1", now=self.now))
        self.assertEqual("channel:r2", self.consume(ME, "c1", "answer", "m2", now=self.now))

    def test_identical_answers_are_confirmed_once_both_echoes_are_read(self):
        self.create(ref="channel:r1")
        self.create(ref="channel:r2")
        self.assertEqual(self.UNDECIDED, self.consume(ME, "c1", "answer", "m1", now=self.now))
        # It is an echo either way, and reading it again does not make it two.
        self.assertTrue(self.store.sent_message("m1", ME))
        self.assertEqual("", self.consume(ME, "c1", "answer", "m1", now=self.now))
        self.assertEqual((self.state("channel:r1"), self.state("channel:r2")), (("offered", False),) * 2)
        self.assertEqual("channel:r1+channel:r2", self.consume(ME, "c1", "answer", "m2", now=self.now))
        self.assertEqual([self.store.outbound_delivery("channel:r%d" % i)["message_id"] for i in (1, 2)], ["m1", "m2"])
        self.assertEqual("", self.consume(ME, "c1", "answer", "m3", now=self.now))
        self.assertTrue(self.store.sent_message("m2", ME))
        self.assertFalse(self.store.sent_message("m3", ME))

    def test_the_order_of_echoes_and_reports_does_not_matter(self):
        """Two same-worded answers in one place; each story is told in every order its events can come in."""
        def echo(ident):
            return lambda store, run: self.consume(ME, run, "answer", ident + run, now=self.now, store=store)

        def report(ref, state, message_id=""):
            return lambda store, run: self.settle(ref + run, state, message_id=message_id, store=store)

        def expire(ref):
            """The deadline is over. The one who waits closes the offer at once, or only when all else has happened."""
            def event(store, run):
                store._do("UPDATE outbound_deliveries SET deadline = ? WHERE ref = ?", self.now, ref + run)
                if not late:
                    store.expire_outbound_delivery(ref + run)
            return event

        sent, failed = "succeeded", "failed"
        offered, reported, matched = ("offered", False), ("succeeded", False), ("succeeded", True)
        lost, closed, copied = ("failed", False), ("closed", False), ("closed", True)
        stories = {  # The events, then how a and b must end; {} where it depends on what was known when a expired.
            "b delivered, a failed": ([echo("m1"), report("b", sent, "om_b"), report("a", failed)], lost, matched),
            "b delivered, a silent": ([echo("m1"), report("b", sent, "om_b")], offered, reported),
            "both delivered, a without a report": ([echo("m1"), echo("m2"), report("b", sent, "om_b")], matched, matched),
            "both reported": ([echo("m1"), echo("m2"), report("a", sent), report("b", sent)], matched, matched),
            "both failed": ([report("a", failed), report("b", failed)], lost, lost),
            "a failed, b without a report": ([echo("m1"), report("a", failed)], lost, matched),
            "a expired, b failed": ([echo("m1"), expire("a"), report("b", failed)], {matched, copied, closed}, lost),
            "a expired, b delivered": ([echo("m1"), expire("a"), report("b", sent)], closed, reported),
            "a expired, both delivered": ([echo("m1"), echo("m2"), expire("a")], {matched, copied}, matched),
        }
        for name, (events, a, b) in stories.items():
            for index, order in enumerate(itertools.permutations(range(len(events)))):
                ends = {}
                for reopened, late in itertools.product((False, True), (False, True) if "expired" in name else (False,)):
                    with self.subTest(name, order=order, reopened=reopened, late=late):
                        run = ":%s:%d:%s:%s" % (name, index, reopened, late)
                        for ref in ("a", "b"):
                            self.create(ref=ref + run, chat=run)
                        for event in order:
                            events[event](self.store, run)
                            if reopened:
                                self.store.close()
                                self.store = Store(self.path)
                        if late:
                            self.store.expire_outbound_delivery("a" + run)
                        for ref, want in (("a", a), ("b", b)):
                            self.assertIn(self.state(ref + run), want if isinstance(want, set) else {want})
                            # What the clock says counts, not how soon the offer is closed.
                            self.assertEqual(self.state(ref + run), ends.setdefault(ref, self.state(ref + run)))

    def test_an_offer_past_its_deadline_only_casts_doubt(self):
        """Offered until 120 and 130; the first one is sent at 115 without a report, and its echo is read at 121.

        Whether anybody has closed the first offer by then makes no difference.
        """
        base = self.now
        for closed, then in itertools.product((False, True), ("b fails", "b is read back", "b is reported", "b expires")):
            with self.subTest(closed=closed, then=then):
                chat = "%s:%s" % (closed, then)
                a, b, echo = ("%s:%s" % (x, chat) for x in ("a", "b", "echo"))
                self.create(ref=a, chat=chat, now=base + 100, ttl=20)
                self.create(ref=b, chat=chat, now=base + 101, ttl=29)
                if closed:
                    self.store.expire_outbound_delivery(a)
                waiting = "closed" if closed else "offered"
                self.assertEqual(self.UNDECIDED, self.consume(ME, chat, "answer", echo, at=base + 115, now=base + 121))
                self.assertEqual((self.state(a), self.state(b)), ((waiting, False), ("offered", False)))
                if then == "b fails":
                    # Now the echo is a's for certain. That neither confirms a nor closes it: its wait does that.
                    self.assertEqual(self.settle(b, "failed", now=base + 122), [])
                    self.assertEqual((self.state(a), self.state(b)), ((waiting, True), ("failed", False)))
                elif then == "b is read back":
                    self.assertEqual(b, self.consume(ME, chat, "answer", "b:" + echo, now=base + 122))
                    self.assertEqual(self.store.outbound_delivery(b)["message_id"], "b:" + echo)
                    self.assertEqual((self.state(a), self.state(b)), ((waiting, True), ("succeeded", True)))
                elif then == "b is reported":
                    self.assertEqual(self.settle(b, "succeeded", now=base + 122, message_id="om:" + echo), [])
                    self.assertEqual((self.state(a), self.state(b)), ((waiting, False), ("succeeded", False)))
                else:
                    self.store.expire_outbound_delivery(b)
                    self.assertEqual((self.state(a), self.state(b)), ((waiting, False), ("closed", False)))
                self.store.expire_outbound_delivery(a)
                self.assertEqual(self.state(a)[0], "closed")

    def test_an_echo_sent_after_a_deadline_is_not_of_that_offer(self):
        for closed in (False, True):
            with self.subTest(closed=closed):
                chat = "chat:%s" % closed
                self.create(ref="a:" + chat, chat=chat, ttl=20)
                self.create(ref="b:" + chat, chat=chat, ttl=30)
                if closed:
                    self.store.expire_outbound_delivery("a:" + chat)
                self.assertEqual("b:" + chat, self.consume(
                    ME, chat, "answer", "echo:" + chat, at=self.now + 20.001, now=self.now + 21))

    def test_a_receipt_that_names_the_message_decides_in_either_order(self):
        for receipt_first in (True, False):
            with self.subTest(receipt_first=receipt_first):
                a, b, chat, echo = ("%s:%s" % (x, receipt_first) for x in ("a", "b", "chat", "7100"))
                self.create(ref=a, chat=chat)
                self.create(ref=b, chat=chat)
                if receipt_first:
                    self.settle(b, "succeeded", message_id=echo)
                    # The send result is recorded under the reported id as well.
                    self.store.record_sent_message("channel:done:" + b, echo, ME)
                    # The id is enough: neither the words nor the place of this copy are the offered ones.
                    self.assertEqual(b, self.consume(ME, chat, "other", echo, now=self.now, at=0, quote="else"))
                else:
                    self.assertEqual(self.UNDECIDED, self.consume(ME, chat, "answer", echo, now=self.now))
                    self.assertEqual(self.settle(b, "succeeded", message_id=echo), [b])
                self.assertEqual((self.state(a), self.state(b)), (("offered", False), ("succeeded", True)))
                # So the next copy can only be of the other one.
                self.assertEqual(a, self.consume(ME, chat, "answer", "next:" + echo, now=self.now))

    def test_a_receipt_for_a_message_that_already_counts_changes_nothing(self):
        self.create(ref="a")
        self.create(ref="b", text="other")
        self.assertEqual("a", self.consume(ME, "c1", "answer", "m1", now=self.now))
        self.assertEqual(self.settle("b", "succeeded", message_id="m1"), [])
        self.assertEqual("", self.consume(ME, "c1", "answer", "m1", now=self.now))
        self.assertEqual((self.state("a"), self.state("b")), (("succeeded", True), ("succeeded", False)))

    def test_a_report_of_other_words_gives_an_undecided_echo_up(self):
        for ref in ("a", "b"):
            self.create(ref=ref)
        self.assertEqual(self.UNDECIDED, self.consume(ME, "c1", "answer", "m1", now=self.now))
        self.assertEqual(self.settle(
            "b", "succeeded", fingerprint=echo_fingerprints("reworded").pop()), ["a"])
        self.assertEqual((self.state("a"), self.state("b")), (("succeeded", True), ("succeeded", False)))
        self.assertEqual("b", self.consume(ME, "c1", "reworded", "m2", now=self.now))

    def test_the_place_decides_which_delivery_an_echo_can_be_of(self):
        main, topic = MAIN_STREAM, "topic:t"
        # where the answers go -> where a read-back stands: the one it confirms, UNDECIDED, or "" for the user's own.
        cases = {
            (("a", main, "q1"), ("b", main, "q2")): {
                (main, "q1"): "a", (main, "q2"): "b", (main, ""): self.UNDECIDED, (main, "q3"): "", (topic, "q1"): "",
                (topic, ""): ""},
            (("a", topic, "q1"), ("b", topic, "q2")): {
                (topic, "q1"): "a", (topic, "q2"): "b", (topic, ""): self.UNDECIDED, (topic, "q3"): self.UNDECIDED,
                ("topic:other", ""): "", ("topic:other", "q1"): "", (main, ""): "", (main, "q1"): ""},
            (("a", main, "q1"), ("b", topic, "q2")): {
                (main, ""): "a", (main, "q1"): "a", (main, "q2"): "", (topic, ""): "b", (topic, "q1"): "b"},
        }
        for offers, places in cases.items():
            for state in ("offered", "succeeded"):
                for index, ((anchor, quote), want) in enumerate(places.items()):
                    with self.subTest(offers=offers, state=state, anchor=anchor, quote=quote):
                        run = ":%s:%s:%d" % (offers, state, index)
                        for ref, where, request in offers:
                            self.create(ref=ref + run, chat=run, anchor=where, request=request)
                            if state != "offered":
                                self.settle(ref + run, state)
                        got = self.consume(ME, run, "answer", "m" + run, now=self.now, anchor=anchor, quote=quote)
                        self.assertEqual(got, want + run if want in ("a", "b") else want)
                        self.assertEqual(self.store.sent_message("m" + run, ME), bool(want))

    def test_a_message_without_a_provable_time_is_confirmed_by_its_id_only(self):
        self.create(ref="a")
        self.assertEqual("", self.consume(ME, "c1", "answer", "m1", now=self.now, at=0))
        self.settle("a", "succeeded", message_id="m2")
        self.assertEqual("", self.consume(ME, "c1", "answer", "m1", now=self.now, at=0))
        self.assertEqual("a", self.consume(ME, "c1", "answer", "m2", now=self.now, at=0))

    def test_a_message_kept_before_the_offer_never_matches(self):
        def keep(ident, history_only=False):
            self.store.add_message(echo_message(ident, "c1", "answer", at=self.now + 1), "我", True, history_only=history_only)

        keep("typed")
        self.create(ref="a")
        # Written after the request, but larkx had it before there was an answer to send.
        self.assertEqual("", self.consume(ME, "c1", "answer", "typed", now=self.now + 2, at=self.now + 1))
        # One kept since then counts, however it got here.
        keep("history", history_only=True)
        self.assertEqual("a", self.consume(ME, "c1", "answer", "history", now=self.now + 2, at=self.now + 1))

    def test_a_message_larkx_sent_itself_is_no_echo(self):
        self.create(ref="a")
        self.store.record_sent_message("channel:own", "m1", ME)
        self.assertEqual("", self.consume(ME, "c1", "answer", "m1", now=self.now))
        self.assertEqual("a", self.consume(ME, "c1", "answer", "m2", now=self.now))

    def interleave(self, store, rival):
        """Runs an echo's match on store and lets rival, on a second connection, start in the middle of it."""
        inside, go = threading.Event(), threading.Event()
        real = store._awaiting

        def paused(*args):
            rows = real(*args)
            inside.set()
            self.assertTrue(go.wait(5))
            return rows

        with ThreadPoolExecutor(2) as pool, mock.patch.object(store, "_awaiting", paused):
            first = pool.submit(self.consume, ME, "c1", "answer", "m1", now=self.now, store=store)
            self.assertTrue(inside.wait(5))
            second = pool.submit(rival)
            time.sleep(0.2)
            waited = not second.done()
            go.set()
            return first.result(10), second.result(10), waited

    def test_another_connection_cannot_come_between_match_and_update(self):
        other = Store(self.path)
        self.addCleanup(other.close)
        rivals = {
            "the same message": (lambda: self.consume(ME, "c1", "answer", "m1", now=self.now, store=other), ""),
            "a second message": (lambda: self.consume(ME, "c1", "answer", "m2", now=self.now, store=other), ""),
            "a failure report": (lambda: self.settle("a", "failed", store=other), None),
            "a success report": (lambda: self.settle("a", "succeeded", message_id="om_1", store=other), None),
        }
        for name, (rival, result) in rivals.items():
            with self.subTest(name):
                self.create(ref="a")
                self.assertEqual(self.interleave(self.store, rival), ("a", result, True))
                row = other.outbound_delivery("a")
                self.assertEqual((row["state"], row["message_id"]), ("succeeded", "m1"))
                self.assertFalse(other.sent_message("m2", ME))
                self.store._do("DELETE FROM outbound_deliveries")
                self.store._do("DELETE FROM sends")

    def test_two_connections_settle_two_same_answers_one_each(self):
        other = Store(self.path)
        self.addCleanup(other.close)
        for ref in ("a", "b"):
            self.create(ref=ref)
        first, second, waited = self.interleave(
            self.store, lambda: self.consume(ME, "c1", "answer", "m2", now=self.now, store=other))
        self.assertEqual((first, second, waited), (self.UNDECIDED, "a+b", True))
        self.assertEqual({other.outbound_delivery(ref)["message_id"] for ref in ("a", "b")}, {"m1", "m2"})

    def test_a_taken_ledger_entry_undoes_the_whole_match(self):
        self.create(ref="a")
        offer = self.store._awaiting(ME, "c1", echo_fingerprints("answer"), "m1", self.now, self.now)
        self.store.record_sent_message("external-echo:m1", "m1", ME)
        # Not what the lookup says, but what a unique key is for.
        with mock.patch.object(self.store, "_awaiting", return_value=offer), self.assertRaises(sqlite3.IntegrityError):
            self.consume(ME, "c1", "answer", "m1", now=self.now)
        self.assertEqual(self.state("a"), ("offered", False))
        self.assertEqual(self.store._all("SELECT * FROM outbound_echoes"), [])
        self.assertEqual("a", self.consume(ME, "c1", "answer", "m2", now=self.now))

    def test_actual_sent_text_updates_the_fingerprint(self):
        self.create(text="planned text")
        self.settle(
            "channel:r1", "succeeded", fingerprint=echo_fingerprints("actual").pop())
        self.assertEqual("", self.consume(ME, "c1", "planned text", "m1", now=self.now))
        self.assertEqual("channel:r1", self.consume(ME, "c1", "actual", "m2", now=self.now))

    def test_delivery_survives_restart(self):
        self.create()
        self.store.close()
        reopened = Store(self.path)
        try:
            self.assertEqual("channel:r1", self.consume(ME, "c1", "answer", "m1", now=self.now + 1, store=reopened))
            self.assertTrue(reopened.sent_message("m1", ME))
        finally:
            reopened.close()

    def test_an_undecided_echo_survives_a_restart_and_goes_with_its_deliveries(self):
        now = time.time()
        for ref in ("a", "b"):
            self.create(ref=ref, now=now, ttl=25)
        self.assertEqual(self.UNDECIDED, self.consume(ME, "c1", "answer", "m1", now=now))
        self.store.close()
        self.store = Store(self.path)
        self.store.prune(0)
        self.assertEqual(self.settle("a", "failed"), ["b"])
        for ref in ("c", "d"):
            self.create(ref=ref, now=now, ttl=25)
        self.assertEqual(self.UNDECIDED, self.consume(ME, "c1", "answer", "m2", now=now))
        with mock.patch("larkx_persona.store.time.time", return_value=now + 3 * 86400):
            self.store.prune(0)
        self.assertEqual(self.store._all("SELECT * FROM outbound_echoes"), [])

    def reopen_from_before_mentions(self):
        """The database as a version without that column left it, opened by this one."""
        self.store.close()
        old = sqlite3.connect(self.path)
        old.execute("ALTER TABLE outbound_deliveries DROP COLUMN mentions")
        old.commit()
        old.close()
        self.store = Store(self.path)

    def test_deliveries_from_before_mentions_were_kept(self):
        """Such a delivery does not say whom its answer mentions. Its words confirm it, unless they may be a mention: then
        neither the same words typed nor a real mention do, only the report."""
        tag = '<at user_id="7001">小王</at> 请看'
        for ref, text in (("plain", "answer"), ("mention", "@小王 请看"), ("tag", tag)):
            self.create(ref=ref, text=text)
        self.reopen_from_before_mentions()
        self.assertEqual({r["mentions"] for r in self.store._all("SELECT mentions FROM outbound_deliveries")}, {""})
        copies = {
            "typed": text_echo("typed", "c1", "@小王 请看"), "mentioned": text_echo("mentioned", "c1", ("7001", "@小王"), " 请看"),
            "another": text_echo("another", "c1", ("7009", "@小王"), " 请看"), "typed tag": text_echo("typed tag", "c1", tag),
            "native tag": post_echo("native tag", "c1", (P, None, (NATIVE, tag))),
        }
        self.store.clock = lambda: self.now
        for name, copy in copies.items():
            with self.subTest(name):
                read = read_back_fingerprints(copy)
                self.assertTrue(read)
                self.assertFalse(self.store.awaits_external_echo(ME, "c1", read, name, at=self.now))
                self.assertIsNone(self.store.consume_external_echo(
                    ME, "c1", read, name, anchor=MAIN_STREAM, quote="", at=self.now))
        self.assertEqual("plain", self.consume(ME, "c1", "answer", "m1", now=self.now))
        for ref, name in (("mention", "mentioned"), ("tag", "native tag")):
            with self.subTest(ref):
                self.assertEqual(self.state(ref), ("offered", False))
                self.assertEqual([], self.settle(ref, "succeeded", message_id=name))
                self.assertEqual([ref], self.store.consume_external_echo(
                    ME, "c1", read_back_fingerprints(copies[name]), name, anchor=MAIN_STREAM, quote="", at=self.now))

    def test_a_copy_left_undecided_before_mentions_were_kept_confirms_no_mention(self):
        for text, confirmed in (("answer", ["answer-a"]), ("@小王 请看", [])):
            with self.subTest(text):
                a, b = text.split()[0] + "-a", text.split()[0] + "-b"
                for ref in (a, b):
                    self.create(ref=ref, text=text)
                self.assertEqual(self.UNDECIDED, self.consume(ME, "c1", text, "m-" + a, now=self.now))
                self.reopen_from_before_mentions()
                self.assertEqual(confirmed, self.settle(b, "failed"))
                self.assertEqual(self.state(a)[0], "succeeded" if confirmed else "offered")

    def test_nothing_is_written_while_an_offer_is_composed(self):
        """What the offer says of a message still holds when the offer exists, for this process and any other."""
        self.store.add_message(tc.message("root", "c1", 1, text="根消息"), "谁", False)
        other = sqlite3.connect(self.path, timeout=0)
        self.addCleanup(other.close)
        with ThreadPoolExecutor(max_workers=1) as elsewhere:
            recalls = []

            def compose(now):
                recalls.append(elsewhere.submit(self.store.mark_recalled, "root"))
                with self.assertRaises(NotDone):
                    recalls[0].result(0.1)
                with self.assertRaises(sqlite3.OperationalError):
                    other.execute("UPDATE messages SET recalled = 1 WHERE id = 'root'")
                self.assertFalse(self.store.message("root")["recalled"])
                return delivery(ref="composed", now=now)

            self.assertEqual(self.store.create_outbound_delivery(compose)["ref"], "composed")
            recalls[0].result(5)
        self.assertTrue(self.store.message("root")["recalled"])
        self.assertIsNone(self.store.create_outbound_delivery(lambda _: None))
        with self.assertRaises(KeyError):
            self.store.create_outbound_delivery(lambda _: {})
        self.create(ref="after")  # Neither left a transaction open.
        self.assertEqual([r["ref"] for r in self.store._all("SELECT ref FROM outbound_deliveries ORDER BY rowid")],
                         ["composed", "after"])

    def test_the_mode_of_the_chat_is_kept_with_the_delivery(self):
        """Known to be a topic group, known not to be one, and not known are three things, also after a restart."""
        for ref, mode in (("yes", True), ("no", False), ("unknown", None)):
            self.store.create_outbound_delivery(lambda _: dict(delivery(ref=ref), topic_group=mode))
        self.store.close()
        self.store = Store(self.path)
        self.assertEqual({ref: self.store.outbound_delivery(ref)["topic_group"] for ref in ("yes", "no", "unknown")},
                         {"yes": 1, "no": 0, "unknown": None})

    def test_what_the_store_forgets_leaves_a_trace(self):
        """Feishu's answer about a message is not used across it; see _offer_answer."""
        other = Store(self.path)
        self.addCleanup(other.close)
        self.store.add_message(tc.message("kept", "c1", 1, at=self.now), "", False)
        seen = {self.store.forgotten()}
        for name, change, forgets in (
                ("nothing is old enough", lambda: other.prune(1), False),
                ("a kept message is recalled", lambda: other.mark_recalled("kept"), False),
                ("a kept message is deleted", lambda: other.mark_deleted("kept"), False),
                ("an unknown message is recalled", lambda: other.mark_recalled("gone"), True),
                ("an unknown message is deleted", lambda: other.mark_deleted("gone"), True),
                ("a message is pruned", lambda: other.prune(self.now + 1), True),
                ("there is nothing left to prune", lambda: other.prune(self.now + 1), False)):
            with self.subTest(name):
                change()
                self.assertEqual(self.store.forgotten() not in seen, forgets)
                seen.add(self.store.forgotten())
        self.assertIsNone(self.store.message("kept"))

    def test_deliveries_from_before_anchors_are_confirmed_by_their_report_only(self):
        self.store.close()
        os.remove(self.path)
        old = sqlite3.connect(self.path)
        old.executescript(SCHEMA_BEFORE_ANCHORS)
        for ref, state, message_id in (
                ("open", "offered", ""), ("sent", "succeeded", "om_1"), ("named", "succeeded", "m9"), ("ended", "closed", "")):
            old.execute("INSERT INTO outbound_deliveries (ref, account, chat, fingerprint, extension, state, created_at,"
                        " deadline, message_id) VALUES (?, ?, 'c1', 'answer', 'example-sender', ?, ?, ?, ?)",
                        (ref, ME, state, self.now, self.now + 3600, message_id))
        old.execute("INSERT INTO sends (key, result, account) VALUES ('external-echo:m0', 'm0', ?)", (ME,))
        old.execute("INSERT INTO sends (key, account, owner) VALUES ('ended', ?, 'old')", (ME,))
        old.commit()
        old.close()

        def columns():
            return [r["name"] for r in self.store._all("PRAGMA table_info(outbound_deliveries)")]

        self.store = Store(self.path)
        migrated = columns()
        self.assertEqual(migrated[-6:], ["anchor", "request", "after_seq", "expired", "mentions", "topic_group"])
        rows = self.store._all("SELECT * FROM outbound_deliveries ORDER BY rowid")
        self.assertEqual({r["topic_group"] for r in rows}, {None})  # Nobody knows, which is not an ordinary group.
        self.assertEqual([(r["ref"], r["state"], r["message_id"], r["anchor"], r["request"], r["after_seq"]) for r in rows],
                         [("open", "offered", "", "", "", 0), ("sent", "succeeded", "om_1", "", "", 0),
                          ("named", "succeeded", "m9", "", "", 0), ("ended", "closed", "", "", "", 0)])
        for opened in (1, 2, 3):
            with self.subTest(opened=opened):
                self.assertEqual(columns(), migrated)
                self.assertTrue(self.store.sent_message("m0", ME))
                self.assertFalse(self.store.take_over_failed_send("ended", ME, "new"))  # It may have been sent.
                for index, place in enumerate(({}, {"quote": "request"}, {"anchor": "topic:t"}, {"anchor": ""})):
                    self.assertEqual("", self.consume(
                        ME, "c1", "answer", "own:%d:%d" % (opened, index), now=self.now, **place))
                self.assertEqual([r["state"] for r in self.store._all("SELECT state FROM outbound_deliveries ORDER BY rowid")],
                                 ["offered" if opened < 3 else "succeeded", "succeeded", "succeeded", "closed"])
                if opened == 2:
                    self.settle("open", "succeeded", message_id="om_2")
                self.store.close()
                self.store = Store(self.path)
        self.assertEqual(self.store.outbound_delivery("open")["message_id"], "om_2")
        # The receipt still tells which message a delivery is, and new deliveries work next to the old ones.
        self.assertEqual("named", self.consume(ME, "c1", "answer", "m9", now=self.now))
        self.create(ref="new")
        self.assertEqual("new", self.consume(ME, "c1", "answer", "m10", now=self.now))

    def test_every_state_is_kept_for_a_day_after_the_deadline(self):
        real_now = time.time()
        for state in ("offered", "succeeded", "failed", "matched"):
            for age, kept in ((100, True), (2 * 86400, False)):
                with self.subTest(state=state, age=age):
                    ref = "channel:%s:%d" % (state, age)
                    self.create(ref=ref, chat=ref, now=real_now - age, ttl=1)
                    if state == "matched":
                        self.assertEqual(ref, self.consume(ME, ref, "answer", "m:" + ref, now=real_now - age))
                    elif state != "offered":
                        self.settle(ref, state)
                    self.store.prune(0)
                    self.assertEqual(self.store.outbound_delivery(ref) is not None, kept)

    def test_reclaim_takes_over_only_an_unfinished_claim(self):
        key = "channel:r1"
        self.store.claim_send(key, account=ME, owner="old")
        self.store.reclaim_send(key, ME, "new")
        self.store.finish_send(key, "om_old", owner="old")
        self.assertEqual(self.store.send_result(key), "")
        self.store.finish_send(key, "om_new", owner="new")
        self.store.reclaim_send(key, ME, "later")
        self.assertEqual(self.store.send_result(key), "om_new")

    def test_only_a_failed_delivery_is_taken_over(self):
        for state, taken in (("offered", False), ("succeeded", False), ("closed", False), ("failed", True)):
            for result in (None, "om_1"):
                with self.subTest(state=state, result=result):
                    ref = "channel:%s:%s" % (state, result)
                    self.create(ref=ref, chat=ref)
                    self.store.claim_send(ref, account=ME, owner="old")
                    self.store._do("UPDATE outbound_deliveries SET state = ? WHERE ref = ?", state, ref)
                    if result:
                        self.store.finish_send(ref, result, owner="old")
                    self.assertFalse(self.store.take_over_failed_send(ref, "other", "new"))
                    taken_now = taken and not result
                    self.assertEqual(self.store.take_over_failed_send(ref, ME, "new"), taken_now)
                    self.assertFalse(self.store.take_over_failed_send(ref, ME, "newer"))
                    self.assertEqual(self.state(ref)[0], "closed" if taken_now else state)
                    owner = self.store._one("SELECT owner FROM sends WHERE key = ?", ref)["owner"]
                    self.assertEqual(owner, "new" if taken_now else "old")

    def test_two_connections_take_a_failed_delivery_over_once(self):
        other = Store(self.path)
        self.addCleanup(other.close)
        for number in range(20):
            ref, start = "channel:r%d" % number, threading.Barrier(2)
            self.create(ref=ref)
            self.store.claim_send(ref, account=ME, owner="old")
            self.settle(ref, "failed")

            def take(store, owner):
                start.wait(5)
                return store.take_over_failed_send(ref, ME, owner)

            with ThreadPoolExecutor(2) as pool:
                calls = {owner: pool.submit(take, store, owner) for owner, store in (("a", self.store), ("b", other))}
                winners = [owner for owner, call in calls.items() if call.result(10)]
            self.assertEqual(winners, [other._one("SELECT owner FROM sends WHERE key = ?", ref)["owner"]])


def can_place(echoes, taken=frozenset()):
    """Whether every echo ({refs it fits}, ...) can have a delivery of its own. Tries everything."""
    return not echoes or any(can_place(echoes[1:], taken | {ref}) for ref in echoes[0] - taken)


class DeliveryRandomTest(unittest.TestCase):
    """Seeded model of offer/report/close/echo/expiry across restarts."""

    def test_random_lifecycle(self):
        rng = random.Random(31337)
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)

        def reopen():
            opened = Store(os.path.join(directory.name, "larkx.db"))
            opened._db.execute("PRAGMA synchronous = OFF")  # Thousands of steps; none of them is a power cut.
            opened.clock = lambda: now
            return opened

        store = reopen()
        now, ttl = 2_000_000.0, 100.0
        # Mostly one account and one chat, so that answers do get in each other's way.
        accounts, chats = ("u_me",) * 7 + ("u_other",), ("c1",) * 7 + ("c2",)
        texts = ("hello", "hello", "hello", "report")
        anchors, requests = (MAIN_STREAM, "topic:a"), ("q1", "q2", "q3")
        rows, undecided, read = {}, {}, []
        seen = dict.fromkeys(("one", "several", "kept", "later", "too old", "again", "elsewhere", "named",
                              "may be an expired one's", "may be one nobody closed yet", "of an expired one only",
                              "is one's nobody closed yet"), 0)

        def is_open(row):
            return row["state"] == "succeeded" or row["state"] == "offered" and row["deadline"] > now

        def decide():
            """What the undecided echoes confirm by now: the deliveries without which one of them would be nobody's."""
            confirmed = {ref for ref in set().union(*undecided.values(), ())
                         if not can_place([refs - {ref} for refs in undecided.values()])}
            opened = {ref for ref in confirmed if is_open(rows[ref])}
            for ref in confirmed:
                seen["is one's nobody closed yet"] += ref not in opened and rows[ref]["state"] == "offered"
                rows[ref].update(state="succeeded" if ref in opened else rows[ref]["state"], matched=True)
            left = {m: refs - confirmed for m, refs in undecided.items() if refs - confirmed}
            self.assertEqual(len(undecided) - len(left), len(confirmed))  # One echo is used up by each.
            undecided.clear()
            undecided.update(left)
            return opened

        def check_and_forget():
            """Compares every delivery, and lets a day pass so that prune drops them all."""
            for ref, row in rows.items():
                kept = store.outbound_delivery(ref)
                self.assertEqual((kept["state"], bool(kept["matched_at"])), (row["state"], row["matched"]))
            named = [r["message_id"] for r in store._all("SELECT message_id FROM outbound_deliveries WHERE message_id != ''")]
            self.assertEqual(len(named), len(set(named)))
            with mock.patch("larkx_persona.store.time.time", return_value=now + 2 * 86400):
                store.prune(0)
            for table in ("outbound_deliveries", "outbound_echoes"):
                self.assertEqual(store._all("SELECT * FROM " + table), [])
            rows.clear()
            undecided.clear()

        for step in range(20000):
            if step % 100 == 0:
                check_and_forget()
                now += 2 * 86400
            action = rng.randrange(7)
            key, text = (rng.choice(accounts), rng.choice(chats)), rng.choice(texts)
            anchor, request = rng.choice(anchors), rng.choice(requests)
            if action in (0, 1):
                ref = "channel:r%d" % step
                store.create_outbound_delivery(lambda _: delivery(
                    ref, account=key[0], chat=key[1], text=text, now=now, ttl=ttl, anchor=anchor, request=request))
                rows[ref] = {"key": key, "text": text, "anchor": anchor, "request": request, "state": "offered",
                             "at": now, "deadline": now + ttl, "matched": False, "message": "", "expired": False}
            elif action in (2, 3):
                quote = rng.choice(("", "", *requests, "q4"))
                if read and rng.random() < 0.3:
                    message, at, key, text, anchor, quote, used = rng.choice(read)
                else:
                    message, at, used = "m%d" % step, now - rng.choice((0, 0, 30, 60)), False
                    named = [r["message"] for r in rows.values() if r["message"].startswith("n") and not r["matched"]]
                    if named and rng.random() < 0.5:
                        message = rng.choice(named)
                        key = next(r["key"] for r in rows.values() if r["message"] == message)
                live = {ref: r for ref, r in rows.items() if r["key"] == key and not r["matched"] and not used and (
                    is_open(r) or (r["state"] == "offered" or r["expired"]) and r["deadline"] >= at)}
                worded = {ref for ref, r in live.items() if r["text"] == text}
                timely = {ref for ref in worded if live[ref]["at"] <= at}
                here = {ref for ref in timely if live[ref]["anchor"] == anchor}
                quoted = {ref for ref in here if live[ref]["request"] == quote}
                fits = quoted if quoted or quote and anchor == MAIN_STREAM else here
                fits = {ref for ref, r in live.items() if r["message"] == message} or fits
                over = {live[ref]["state"] for ref in fits if not is_open(live[ref])}
                if not any(is_open(live[ref]) for ref in fits):
                    seen["of an expired one only"] += bool(fits)
                    fits = set()
                want = None
                if fits:
                    undecided[message] = set(fits)
                    want = decide()
                got = store.consume_external_echo(
                    *key, echo_fingerprints(text), message, anchor=anchor, quote=quote, at=at)
                self.assertEqual(None if got is None else set(got), want)
                self.assertEqual(store.sent_message(message, key[0]), bool(fits) or used)
                read = [r for r in read if r[0] != message] + [(message, at, key, text, anchor, quote, bool(fits) or used)]
                seen["one"] += want is not None and len(want) == 1
                seen["several"] += want is not None and len(want) > 1
                seen["kept"] += want == set()
                seen["named"] += message.startswith("n") and bool(fits)
                seen["again"] += used
                seen["may be an expired one's"] += "closed" in over and bool(fits)
                seen["may be one nobody closed yet"] += "offered" in over and bool(fits)
                seen["too old"] += bool(worded) and not timely and not fits
                seen["elsewhere"] += bool(timely) and not fits
            elif action == 4:
                now += rng.choice((1, 1, 10, 50, 100))
            elif action == 5:
                store.close()
                store = reopen()
            elif rows:
                open_question = sorted(set().union(*undecided.values()))
                recent = open_question if open_question and rng.random() < 0.3 else list(rows)[-6:]
                ref, state = rng.choice(recent), rng.choice(("succeeded", "failed", "expired"))
                row, message, fingerprint = rows[ref], "", ""
                if state == "expired":
                    ends = row["state"] in ("offered", "failed")
                    self.assertEqual(store.expire_outbound_delivery(ref), ends)
                    if ends:
                        row.update(state="closed", expired=row["state"] == "offered")
                    continue
                if state == "succeeded":
                    message = rng.choice(("", "om_%d" % step, "n%d" % step, *(m for m, refs in undecided.items() if ref in refs)))
                    fingerprint = rng.choice(("", echo_fingerprints(text).pop()))
                want = None
                if row["state"] == "offered" and row["deadline"] > now:
                    row.update(state=state, message=message)
                    if state == "failed" or fingerprint and text != row["text"] or message in undecided:
                        undecided = {m: refs - {ref} for m, refs in undecided.items()}
                    if message in undecided:
                        undecided[message] = {ref}
                    undecided = {m: refs for m, refs in undecided.items() if refs}
                    if fingerprint:
                        row["text"] = text
                    want = decide()
                got = store.settle_outbound_delivery(ref, state, message_id=message, fingerprint=fingerprint)
                self.assertEqual(None if got is None else set(got), want)
                seen["later"] += bool(want)
        check_and_forget()
        for name, count in seen.items():
            self.assertGreater(count, 10, name)
        store.close()


class ExternalEchoEntryTest(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.store = Store(os.path.join(self.directory.name, "x.db"))
        self.backend = tc.Backend()
        self.hub = tc.Hub()
        self.c = Connector(self.backend, self.store, self.hub)
        self.c._account_id = ME
        self.c._signed_in = True
        self.now = time.time() - 60  # When the request was sent; the echoes come after it.

    def tearDown(self):
        self.c.close()

    def register(self, text="answer body", request="request"):
        self.store.create_outbound_delivery(lambda _: delivery(
            ref="channel:ref", text=text, now=self.now, ttl=3600, request=request))

    def test_agent_match_and_command_hook_entries_ignore_the_echo(self):
        report_body = "## Report\n- **done**"
        self.register(text=report_body)
        echo = echo_message("e1", "c1", report_body)
        self.assertTrue(self.c._is_outgoing(echo))
        self.assertIsNone(self.c._agent_request(echo, ME))
        command_body = "/todo not a new command"
        self.store.create_outbound_delivery(lambda _: delivery(
            ref="channel:ref2", text=command_body, now=self.now, ttl=3600))
        self.assertTrue(self.c._is_outgoing(
            echo_message("e2", "c1", command_body)))

    def test_rich_text_read_back_is_outgoing_and_remembered(self):
        self.register(text="**All** good.")
        echo = post_echo("e1", "c1", (P, None, (T, "All"), (T, " good.")), title="Reply")
        self.assertTrue(self.c._is_outgoing(echo))
        self.assertTrue(self.store.sent_message("e1", ME))
        self.assertIsNone(self.c._agent_request(echo, ME))

    def test_guest_chain_yield_does_not_count_the_external_echo_as_human_reply(self):
        self.store.touch_chat("c1", "dm", self.now)
        guest = tc.message("g1", "c1", 1, sender=VISITOR, text="/agent question")
        self.store.add_message(guest, "访客", False)
        self.store.register_guest_request("g1", "c1", VISITOR, self.now, account=ME)
        self.register(request="g1")
        echo = echo_message("e1", "c1", "answer body")
        echo["parent"] = "g1"
        self.store.add_message(echo, "我", True)
        self.assertFalse(self.c._guest_human_reply_exists(guest, "", ME))

    def test_inbox_treats_the_echo_as_the_owner_reply(self):
        self.store.touch_chat("c1", "dm", self.now)
        self.store.add_message(tc.message("g1", "c1", 1, sender=VISITOR, text="question"),
                              "访客", False)
        self.register()
        self.store.add_message(echo_message("e1", "c1", "answer body"), "我", True)
        with unittest.mock.patch.object(self.c, "_refresh_mutes"):
            things = self.c.inbox_collect({})["things"]
        thread = next(t for t in things if t["thread"] == "c1")
        self.assertEqual(thread["done"], "replied")

    def test_restarted_connector_recognizes_echo_from_database(self):
        self.register()
        self.c.store.close()
        reopened_store = Store(os.path.join(self.directory.name, "x.db"))
        c2 = Connector(tc.Backend(), reopened_store, tc.Hub())
        try:
            self.assertFalse(c2._is_outgoing(echo_message("old", "c1", "answer body", at=self.now - 86400)))
            self.assertTrue(c2._is_outgoing(echo_message("e1", "c1", "answer body")))
        finally:
            c2.close()

    def test_an_echo_kept_by_catch_up_first_is_matched_and_a_later_push_changes_nothing(self):
        """After a restart the gap is read before the long connection brings the same message once more."""
        answer = "answer body"
        self.store.add_message(tc.message("request", "c1", 1, sender=ME, text="/agent hello", at=self.now), "我", True)
        self.store.touch_chat("c1", "dm", self.now)
        self.register(text=answer)
        self.c.close()
        backend, hub, store = tc.Backend(), tc.Hub(), Store(os.path.join(self.directory.name, "x.db"))
        self.c = c = Connector(backend, store, hub)
        c._account_id, c._signed_in = ME, True
        own = echo_message("typed", "c1", "/agent something else", at=self.now + 1)
        echo = echo_message("e1", "c1", answer, position=3)
        backend.chats["c1"] = {"name": "", "last_position": 3}
        backend.older = {2: own, 3: echo}
        with mock.patch.object(c, "_maybe_agent") as agent, mock.patch.object(c, "_maybe_hook") as hook:
            c.catch_up()
            row = store.outbound_delivery("channel:ref")
            self.assertEqual((row["state"], row["message_id"]), ("succeeded", "e1"))
            self.assertTrue(row["matched_at"])
            for m in (echo, own):
                c._on_live(m)
            agent.assert_not_called()
            hook.assert_not_called()
        self.assertEqual(store.outbound_delivery("channel:ref"), row)
        self.assertTrue(c._is_outgoing(echo))
        self.assertFalse(c._is_outgoing(own))
        self.assertEqual(hub.received if hasattr(hub, "received") else [], [])

    def test_an_echo_an_earlier_version_kept_is_matched_when_it_is_read_again(self):
        self.register()
        echo = echo_message("e1", "c1", "answer body")
        self.store.add_message(echo, "我", True)
        self.assertFalse(self.c.on_message(echo))
        self.assertEqual(self.store.outbound_delivery("channel:ref")["message_id"], "e1")


if __name__ == "__main__":
    unittest.main()
