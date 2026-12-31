"""The backend on the real LarkAgentX, with no network and no account: a push in LarkAgentX's own wire format through its
decoders, and credentials restored from the hub's store. It needs what the program downloads on first start, from the
data directory of an installed extension or a run of its own:
  LARKX_UPSTREAM=<its larkagentx-… directory> LARKX_DEPS=<its deps-… directory> python3 tests/test_real.py"""
import asyncio
import contextlib
import gc
import gzip
import io
import itertools
import json
import os
import sys
import tempfile
import types
import unittest
import zlib
from unittest import mock

ROOT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")
sys.path.insert(0, os.path.join(ROOT, "src"))

UPSTREAM = os.environ.get("LARKX_UPSTREAM", "")
DEPS = os.environ.get("LARKX_DEPS", "")

from larkx_persona.real import (
    Expired, PinPreparationError, RateLimitedError, RealBackend, SendPreparationError, SendRejectedError,
    mention_parts, mute_state, normalize_at_all_text, parse_markdown_rich_text,
)


class OutboundMarkdownTest(unittest.TestCase):
    def test_nested_styles_and_mentions_inside_links(self):
        targets = [{"id": "7001", "name": "Alice"}]
        url = "https://example.com"
        body = f"**outer _inner_ [docs]({url})** [**@Alice**]({url})"
        with self.assertRaises(ValueError):
            parse_markdown_rich_text(body, targets)
        blocks, inner, _, _ = parse_markdown_rich_text(body + " @Alice", targets)
        nodes = blocks[0][1]
        self.assertIn(("bold_italic", "inner"), nodes)
        self.assertIn(("link", "docs", url, "bold"), nodes)
        self.assertIn(("link", "@Alice", url, "bold"), nodes)
        self.assertEqual(sum(node[0] == "at" for node in nodes), 1)
        self.assertEqual(inner, "outer inner docs @Alice @Alice")

    def test_plain_text_without_mentions_stays_non_rich(self):
        blocks, inner, has_rich, has_md = parse_markdown_rich_text("@Example hi\n普通换行 2 * 3 * 4")
        self.assertFalse(has_rich)
        self.assertFalse(has_md)
        self.assertEqual(inner, "@Example hi\n普通换行 2 * 3 * 4")
        self.assertEqual([b[0] for b in blocks], ["line", "line"])

    def test_inline_markdown_and_mentions_parse_together(self):
        text = "@Alice **Root cause**: call `fetch_report` and check [docs](https://example.com/doc) *italic* `not @Alice`"
        blocks, inner, has_rich, has_md = parse_markdown_rich_text(text, mentions=[{"id": "7001", "name": "Alice"}])
        self.assertTrue(has_rich)
        self.assertTrue(has_md)
        self.assertEqual(blocks[0][0], "line")
        nodes = blocks[0][1]
        self.assertEqual(nodes[0], ("at", {"id": "7001", "name": "Alice"}))
        self.assertIn(("bold", "Root cause"), nodes)
        self.assertIn(("code", "fetch_report"), nodes)
        self.assertIn(("link", "docs", "https://example.com/doc"), nodes)
        self.assertIn(("italic", "italic"), nodes)
        # @Alice inside inline code stays literal code, not an AT element
        self.assertIn(("code", "not @Alice"), nodes)
        self.assertEqual(inner, "@Alice Root cause: call fetch_report and check docs italic not @Alice")

    def test_blocks_code_quote_lists_and_headings_parse(self):
        text = "\n".join([
            "## Summary",
            "1. Step one **check**",
            "2. Step two @Alice",
            "- Item A",
            "- Item B",
            "> Quoted line",
            "```python",
            "print(1)",
            "```",
        ])
        blocks, inner, has_rich, has_md = parse_markdown_rich_text(text, mentions=[{"id": "7001", "name": "Alice"}])
        self.assertTrue(has_rich)
        self.assertTrue(has_md)
        self.assertEqual([b[0] for b in blocks], ["line", "ol", "ul", "quote", "code_block"])
        self.assertEqual(blocks[0][1], [("bold", "Summary")])
        self.assertEqual(blocks[1][1], 1)
        self.assertEqual(blocks[1][2][1], [("text", "Step two "), ("at", {"id": "7001", "name": "Alice"})])
        self.assertEqual(blocks[4], ("code_block", "python", "print(1)"))
        self.assertIn("1. Step one check", inner)

    def test_unsafe_link_scheme_degrades_to_plain_text(self):
        blocks, inner, has_rich, has_md = parse_markdown_rich_text("Click [bad](javascript:alert(1))")
        self.assertFalse(has_rich)
        self.assertFalse(has_md)
        self.assertEqual(inner, "Click [bad](javascript:alert(1))")
        self.assertEqual(blocks, [("line", [("text", "Click [bad](javascript:alert(1))")])])

    def test_unwritten_mention_raises(self):
        with self.assertRaises(ValueError):
            parse_markdown_rich_text("**bold** without mention", mentions=[{"id": "7001", "name": "Alice"}])

    def test_overlong_ordered_list_marker_and_nested_fence_info_string(self):
        # CommonMark limits ordered-list markers to 1-9 digits so protobuf int32 start never overflows.
        blocks, inner, has_rich, has_md = parse_markdown_rich_text("202611270001. note")
        self.assertFalse(has_rich)
        self.assertFalse(has_md)
        self.assertEqual(blocks, [("line", [("text", "202611270001. note")])])
        self.assertEqual(inner, "202611270001. note")

        # A line like ```python inside a fenced code block is content, not a closing fence.
        nested = "```markdown\nExample:\n```python\nprint(1)\n```"
        blocks, _, has_rich, has_md = parse_markdown_rich_text(nested)
        self.assertTrue(has_rich)
        self.assertTrue(has_md)
        self.assertEqual(blocks, [("code_block", "markdown", "Example:\n```python\nprint(1)")])

    def test_underscore_identifiers_stay_plain_while_word_bounded_underscores_format(self):
        plain = "snake_case foo_bar_baz _leading_only trailing_only_ 1_2_3"
        blocks, inner, has_rich, has_md = parse_markdown_rich_text(plain)
        self.assertFalse(has_rich)
        self.assertFalse(has_md)
        self.assertEqual(inner, plain)
        self.assertEqual(blocks, [("line", [("text", plain)])])

        styled = "_italic_ __bold__ ___both___ ~~strike~~ ***tri***"
        blocks, inner, has_rich, has_md = parse_markdown_rich_text(styled)
        self.assertTrue(has_rich)
        self.assertTrue(has_md)
        nodes = blocks[0][1]
        for expected in (("italic", "italic"), ("bold", "bold"), ("bold_italic", "both"),
                         ("strike", "strike"), ("bold_italic", "tri")):
            self.assertIn(expected, nodes)
        self.assertEqual(inner, "italic bold both strike tri")

    def test_bare_urls_stay_plain_and_do_not_split_mentions(self):
        bare = "See https://example.com/@Alice for details"
        blocks, inner, has_rich, has_md = parse_markdown_rich_text(bare)
        self.assertFalse(has_rich)
        self.assertFalse(has_md)
        self.assertEqual(inner, bare)

        with self.assertRaises(ValueError):
            parse_markdown_rich_text(bare, mentions=[{"id": "7001", "name": "Alice"}])

        blocks, inner, has_rich, has_md = parse_markdown_rich_text(
            "@Alice check https://example.com/@Alice",
            mentions=[{"id": "7001", "name": "Alice"}],
        )
        self.assertTrue(has_rich)
        self.assertFalse(has_md)
        self.assertEqual(blocks[0][1], [("at", {"id": "7001", "name": "Alice"}), ("text", " check https://example.com/@Alice")])

    def test_leading_blank_lines_do_not_merge_at_all_into_markdown_block(self):
        for text in (
            "\n# 公告",
            "\n\n> 引用",
            "\n- 列表",
            "\n1. 列表",
            "\n```python\nprint(1)\n```",
            "\n| A | B |\n| --- | --- |\n| 1 | 2 |",
            "\n---",
        ):
            with self.subTest(text=text):
                normalized = normalize_at_all_text(text, True)
                self.assertTrue(normalized.startswith("@所有人\n"), normalized)
                first_content = next(line for line in text.splitlines() if line.strip())
                self.assertEqual(normalized.splitlines()[1], first_content)
                _, _, _, has_markdown = parse_markdown_rich_text(normalized, (), True)
                self.assertTrue(has_markdown)

    def test_at_all_match_does_not_hide_a_missing_named_mention(self):
        mentions = [{"id": "7001", "name": "Alice"}]
        with self.assertRaises(ValueError):
            parse_markdown_rich_text("@所有人 请看", mentions, True)
        with self.assertRaises(ValueError):
            mention_parts("@所有人 请看", mentions, True)

    def test_hr_and_gfm_tables_parse_as_markdown_while_pipes_without_sep_stay_plain(self):
        md = "---\n\n| Col | Val |\n| --- | :---: |\n| a | b |"
        blocks, inner, has_rich, has_md = parse_markdown_rich_text(md)
        self.assertTrue(has_rich)
        self.assertTrue(has_md)
        self.assertEqual([b[0] for b in blocks], ["hr", "line", "table"])
        self.assertIn("---", inner)
        self.assertIn("Col | Val", inner)
        self.assertIn("a | b", inner)

        _, plain_inner, plain_rich, plain_md = parse_markdown_rich_text("plain | pipes | only")
        self.assertFalse(plain_rich)
        self.assertFalse(plain_md)
        self.assertEqual(plain_inner, "plain | pipes | only")

    def test_mention_inline_code_styled_link_and_quote_emit_native_elements_without_light_rgb(self):
        from larkx_persona.real import _linked, _markdown, _populate_markdown_rich_text, _populate_rich_text, _post_blocks

        def encode_string_field(field_number, value):
            raw = value.encode("utf-8")
            out = bytearray([(field_number << 3) | 2])
            n = len(raw)
            while True:
                b = n & 0x7F
                n >>= 7
                out.append(b | (0x80 if n else 0))
                if not n:
                    break
            out.extend(raw)
            return bytes(out)

        class FakeProp:
            def __init__(self, payload=b""):
                self._payload = payload

            def SerializeToString(self):
                return self._payload

        class FakeElement:
            def __init__(self):
                self.tag = 0
                self.property = None
                self.style = {}
                self.childIds = []

            def HasField(self, name):
                return name == "property" and self.property is not None

        class ElementDict(dict):
            def __missing__(self, key):
                el = FakeElement()
                self[key] = el
                return el

        def make_req():
            rich = types.SimpleNamespace(
                version=0,
                innerText="",
                elementIds=[],
                atIds=[],
                anchorIds=[],
                imageIds=[],
                markdownIds=[],
                elements=types.SimpleNamespace(dictionary=ElementDict()),
            )
            return types.SimpleNamespace(atUserIdList=[], content=types.SimpleNamespace(richText=rich))

        rte = types.SimpleNamespace(
            TextProperty=lambda content="": FakeProp(encode_string_field(1, content) if content else b""),
            ParagraphProperty=lambda: FakeProp(b""),
            QuoteProperty=lambda: FakeProp(b""),
            CodeProperty=lambda: FakeProp(b""),
            AtProperty=lambda userId="", content="": FakeProp(
                encode_string_field(1, userId) + encode_string_field(2, content)
            ),
            AnchorProperty=lambda href="", content="", textContent="": FakeProp(
                encode_string_field(1, href) + encode_string_field(2, content) + encode_string_field(3, textContent)
            ),
            MarkdownProperty=lambda content="": FakeProp(encode_string_field(1, content)),
        )
        fake_L = types.SimpleNamespace(entities=types.SimpleNamespace(RichTextElement=rte))
        counter = [0]

        def next_cid():
            counter[0] += 1
            return "el_%d" % counter[0]

        fake_ids = types.SimpleNamespace(generate_request_cid=next_cid)

        def to_rich_dict(rich):
            return {
                "elementIds": list(rich.elementIds),
                "elements": {
                    "dictionary": {
                        eid: {"tag": el.tag, "property": el.property, "childIds": list(el.childIds)}
                        for eid, el in rich.elements.dictionary.items()
                    }
                },
            }

        def assert_no_light_code_rgb(rich):
            for eid, el in rich.elements.dictionary.items():
                self.assertTrue(el.HasField("property"), f"element {eid} (tag={el.tag}) missing property")
                for val in el.style.values():
                    self.assertNotIn(val.lower(), ("#eff0f1", "#1f2329"))

        # Exact #49150 repro: @mention line with inline code spans + non-mention MARKDOWN(49) paragraph.
        repro = "@Alice 已核对 `foo` 和 `bar`，结论如下：\n\n关键字段 `baz` 已确认无误。"
        mentions = [{"id": "7001", "name": "Alice"}]
        _, inner, _, _ = parse_markdown_rich_text(repro, mentions=mentions)
        req = make_req()
        _populate_markdown_rich_text(req, repro, mentions, inner, fake_L, fake_ids)
        rich = req.content.richText
        assert_no_light_code_rgb(rich)
        self.assertEqual([rich.elements.dictionary[eid].tag for eid in rich.elementIds], [3, 49])
        p_el = rich.elements.dictionary[rich.elementIds[0]]
        code_ids = [cid for cid in p_el.childIds if rich.elements.dictionary[cid].tag == 30]
        self.assertEqual(len(code_ids), 2)
        for cid, expected in zip(code_ids, ("foo", "bar")):
            code_el = rich.elements.dictionary[cid]
            self.assertEqual(code_el.property, b"")
            self.assertEqual(code_el.style, {})
            self.assertEqual(len(code_el.childIds), 1)
            child = rich.elements.dictionary[code_el.childIds[0]]
            self.assertEqual(child.tag, 1)
            self.assertEqual(child.style, {})
            self.assertEqual(child.property, encode_string_field(1, expected))
        rich_dict = to_rich_dict(rich)
        decoded_text, spans = _linked(rich_dict, always=True)
        self.assertEqual(decoded_text, "@Alice 已核对 foo 和 bar，结论如下：\n关键字段 `baz` 已确认无误。")
        self.assertEqual(len(spans), 1)
        self.assertEqual(decoded_text[spans[0]["start"]:spans[0]["end"]], "@Alice")
        md_readback = _markdown(rich_dict)
        self.assertIn("`foo`", md_readback)
        self.assertIn("`bar`", md_readback)
        self.assertIn("`baz`", md_readback)

        # Link with inline code label on a mention line stays a direct theme-safe A(6) element.
        link_text = "@Alice check [`code_link`](https://example.com/ref) and `snake_case`"
        _, link_inner, _, _ = parse_markdown_rich_text(link_text, mentions=mentions)
        link_req = make_req()
        _populate_markdown_rich_text(link_req, link_text, mentions, link_inner, fake_L, fake_ids)
        link_rich = link_req.content.richText
        assert_no_light_code_rgb(link_rich)
        link_p = link_rich.elements.dictionary[link_rich.elementIds[0]]
        self.assertEqual([link_rich.elements.dictionary[cid].tag for cid in link_p.childIds], [5, 1, 6, 1, 30])
        anchor_el = link_rich.elements.dictionary[link_rich.anchorIds[0]]
        self.assertEqual(anchor_el.style, {})
        self.assertIn("`snake_case`", _markdown(to_rich_dict(link_rich)))

        # Mention quote line emits native QUOTE(29) wrapping P(3) and round-trips without triple newlines.
        quote_text = "> @Alice quoted `foo`\n\nFollow up"
        _, quote_inner, _, _ = parse_markdown_rich_text(quote_text, mentions=mentions)
        quote_req = make_req()
        _populate_markdown_rich_text(quote_req, quote_text, mentions, quote_inner, fake_L, fake_ids)
        quote_rich = quote_req.content.richText
        assert_no_light_code_rgb(quote_rich)
        self.assertEqual([quote_rich.elements.dictionary[eid].tag for eid in quote_rich.elementIds], [29, 49])
        quote_el = quote_rich.elements.dictionary[quote_rich.elementIds[0]]
        self.assertEqual(len(quote_el.childIds), 1)
        quote_p = quote_rich.elements.dictionary[quote_el.childIds[0]]
        self.assertEqual(quote_p.tag, 3)
        self.assertEqual([quote_rich.elements.dictionary[cid].tag for cid in quote_p.childIds], [5, 1, 30])
        quote_md = _markdown(to_rich_dict(quote_rich))
        self.assertIn("> \\@Alice quoted `foo`", quote_md)
        self.assertNotIn("\n\n\n", quote_md)

        # Structured post spans with ["code"] and ["bold", "code"] emit CODE(30) without hardcoded light RGB.
        post = {
            "title": "Status",
            "content": [[
                {"tag": "text", "text": "plain_code", "style": ["code"]},
                {"tag": "text", "text": "bold_code", "style": ["bold", "code"]},
            ]],
        }
        _, post_blocks, post_inner = _post_blocks(post)
        post_req = make_req()
        _populate_rich_text(post_req, post_blocks, post_inner, fake_L, None, fake_ids, as_post=True)
        post_rich = post_req.content.richText
        assert_no_light_code_rgb(post_rich)
        post_p = post_rich.elements.dictionary[post_rich.elementIds[0]]
        self.assertEqual([post_rich.elements.dictionary[cid].tag for cid in post_p.childIds], [30, 30])
        first_code = post_rich.elements.dictionary[post_p.childIds[0]]
        second_code = post_rich.elements.dictionary[post_p.childIds[1]]
        self.assertEqual(post_rich.elements.dictionary[first_code.childIds[0]].style, {})
        self.assertEqual(post_rich.elements.dictionary[second_code.childIds[0]].style, {"fontWeight": "bold"})


class InboundMediaNormalizeTest(unittest.TestCase):
    @staticmethod
    def key(msg_type, data):
        return data.get("key", "") if isinstance(data, dict) else ""

    def media(self, name, data):
        from larkx_persona.real import normalize
        return normalize({"msg_id": "m1", "msg_type_name": name, "content_data": data}, self.key)["media"]

    def test_file_keeps_its_key_and_metadata(self):
        self.assertEqual(self.media("FILE", {
            "key": "file_key", "name": "report.pdf", "size": "2048", "mime": "application/pdf"}), [{
                "kind": "file", "name": "report.pdf", "key": "file_key", "size": 2048, "mime": "application/pdf"}])

    def test_voice_keeps_its_key_duration_and_size(self):
        self.assertEqual(self.media("AUDIO", {"key": "voice_key", "size": 512, "duration": 3200}),
                         [{"kind": "voice", "key": "voice_key", "size": 512, "duration_ms": 3200}])

    def test_video_keeps_its_key_duration_and_cover(self):
        self.assertEqual(self.media("MEDIA", {
            "key": "video_key", "name": "clip.mp4", "size": 4096, "mime": "video/mp4", "duration": "12000",
            "image": {"cover": {"key": "cover_key", "width": 640, "height": 360}}}), [{
                "kind": "video", "name": "clip.mp4", "key": "video_key", "size": 4096, "mime": "video/mp4",
                "duration_ms": 12000, "cover": "cover_key", "cover_width": 640, "cover_height": 360}])

    def test_video_cover_falls_back_to_other_image_variants(self):
        for image, key in (
            ({"origin": {"key": "origin_key"}}, "origin_key"),
            ({"thumbnail": {"key": "thumb_key"}}, "thumb_key"),
            ({"key": "set_key"}, "set_key"),
        ):
            with self.subTest(image=image):
                entry = self.media("MEDIA", {"key": "video_key", "name": "clip.mp4", "image": image})[0]
                self.assertEqual(entry["cover"], key)

    def test_resource_keys_are_stripped_from_file_voice_and_video_text(self):
        from larkx_persona.real import normalize
        cases = [
            ("FILE", "file_key", "[文件] report.pdf (application/pdf, 2048字节, key=file_key)",
             "[文件] report.pdf (application/pdf, 2048字节)"),
            ("AUDIO", "voice_key", "[语音] 时长3.2s, key=voice_key", "[语音] 时长3.2s"),
            ("MEDIA", "video_key", "[视频] clip.mp4 (时长12.0s, 4096字节, key=video_key)",
             "[视频] clip.mp4 (时长12.0s, 4096字节)"),
        ]
        for name, key, content, want in cases:
            with self.subTest(name=name):
                m = normalize({"msg_id": "m1", "msg_type_name": name, "content": content,
                               "content_data": {"key": key}}, self.key)
                self.assertEqual(m["text"], want)
                self.assertNotIn(key, m["text"])

    def test_missing_or_empty_metadata_is_omitted(self):
        self.assertEqual(self.media("FILE", {"name": "a.pdf"}), [{"kind": "file", "name": "a.pdf"}])
        self.assertEqual(self.media("AUDIO", {"key": "voice_key", "duration": 0, "size": ""}),
                         [{"kind": "voice", "key": "voice_key"}])

    def test_specific_mime_and_subsecond_duration_are_kept(self):
        docx = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
        self.assertEqual(self.media("FILE", {"key": "doc_key", "name": "a.docx", "mime": docx}),
                         [{"kind": "file", "name": "a.docx", "key": "doc_key", "mime": docx}])
        self.assertEqual(self.media("AUDIO", {"key": "a_key", "duration": 400}),
                         [{"kind": "voice", "key": "a_key", "duration_ms": 400}])


class MuteStateTest(unittest.TestCase):
    def test_reminder_fields_preserve_presence_and_never_use_mute_at_all(self):
        cases = [
            (None, "unknown"),
            ({}, "unknown"),
            ({"isRemind": False}, "muted"),
            ({"isRemind": True}, "normal"),
            ({"userSetting": {"isRemind": False}}, "muted"),
            ({"userSetting": {"isRemind": True}}, "normal"),
            ({"userSetting": {}}, "unknown"),
            ({"userSetting": {"isMuteAtAll": True}}, "unknown"),
            ({"userSetting": {"isMuteAtAll": False}}, "unknown"),
            ({"isRemind": False, "userSetting": {"isRemind": True}}, "unknown"),
            ({"isRemind": 0}, "unknown"),
            ({"isRemind": 1}, "unknown"),
            ({"isRemind": "false"}, "unknown"),
            ({"userSetting": {"isRemind": "false"}}, "unknown"),
            # Large-group auto-mute overrides legacy isRemind=True; botAutoMutes and noticeType are distinct settings.
            ({"isRemind": True, "userSetting": {"isRemind": True},
              "userAutoMuteSetting": {"largeChatAutoMute": {"isMute": True, "muteWay": 1}, "noticeType": 1}}, "muted"),
            ({"isRemind": True, "userAutoMuteSetting": {"largeChatAutoMute": {"isMute": True, "muteWay": 2}}}, "muted"),
            ({"userAutoMuteSetting": {"largeChatAutoMute": {"isMute": True}}}, "muted"),
            ({"chatAutoMuteSetting": {"largeChatAutoMute": {"isMute": True}}}, "muted"),
            ({"isRemind": True, "userSetting": {"isRemind": True},
              "userAutoMuteSetting": {"largeChatAutoMute": {"isMute": False}, "noticeType": 1}}, "normal"),
            ({"userAutoMuteSetting": {"largeChatAutoMute": {"isMute": False}}}, "unknown"),
            ({"isRemind": True, "userAutoMuteSetting": {"noticeType": 2, "showTopBanner": False}}, "normal"),
            ({"isRemind": True, "userAutoMuteSetting": {"botAutoMutes": {"9001": {"isMute": True}}}}, "normal"),
            ({"userAutoMuteSetting": {"botAutoMutes": {"9001": {"isMute": True}}}}, "unknown"),
            ({"isRemind": True, "userAutoMuteSetting": {"largeChatAutoMute": {"isMute": 1}}}, "normal"),
            ({"userAutoMuteSetting": {"largeChatAutoMute": {"isMute": "true"}}}, "unknown"),
        ]
        for info, expected in cases:
            with self.subTest(info=info):
                self.assertEqual(mute_state(info), expected)

    def test_chat_info_includes_unread_only_when_counters_are_present(self):
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        backend._client.get_chat_info.return_value = {
            "name": "话题大群",
            "type": 2,
            "chatMode": 3,
            "isRemind": True,
            "userSetting": {"isRemind": True},
            "userAutoMuteSetting": {"largeChatAutoMute": {"isMute": True, "muteWay": 1}, "noticeType": 1},
            "lastThreadPosition": 420,
            "readThreadPosition": 395,
            "lastThreadPositionBadgeCount": 1200,
            "readThreadPositionBadgeCount": 1175,
        }
        self.assertEqual(backend.chat_info("6001"), {
            "name": "话题大群", "last_position": 0, "mute": "muted", "kind": "group", "topic": True, "unread": 25,
        })
        backend._client.get_chat_info.return_value = {
            "name": "普通群",
            "type": 2,
            "isRemind": True,
            "lastMessagePosition": 100,
            "readPosition": 96,
            "lastMessagePositionBadgeCount": 90,
            "readPositionBadgeCount": 86,
        }
        self.assertEqual(backend.chat_info("6002"), {
            "name": "普通群", "last_position": 100, "mute": "normal", "kind": "group", "unread": 4,
        })

    def test_chat_info_keeps_existing_fields_and_returns_the_mute_state(self):
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        info = {"name": "项目群", "lastMessagePosition": 42, "userSetting": {"isRemind": False}}
        backend._client.get_chat_info.return_value = info
        self.assertEqual(backend.chat_info("6001"), {"name": "项目群", "last_position": 42, "mute": "muted"})
        for empty in (None, {}, {"userSetting": {}}, []):
            with self.subTest(empty=empty):
                backend._client.get_chat_info.return_value = empty
                self.assertEqual(backend.chat_info("6001"), {"name": "", "last_position": 0, "mute": "unknown"})

    def test_chat_infos_batches_pull_chats_by_ids_and_handles_missing_entries(self):
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        self.assertEqual(backend.chat_infos([]), {})
        backend._client.api.assert_not_called()

        backend._client.api.return_value = {
            "chats": {
                "6001": {"id": "6001", "name": "安静群", "lastMessagePosition": 12, "userSetting": {"isRemind": False}},
                "6002": {"id": "6002", "name": "项目群", "lastMessagePosition": 34, "userSetting": {"isRemind": True}},
                "6003": {"id": "6003", "name": "未返回提醒状态", "lastMessagePosition": 5},
            },
            "unauthorizedChatIds": ["6004"],
        }
        got = backend.chat_infos(["6001", "6002", "6003", "6004", "6001"])
        backend._client.api.assert_called_once_with(
            "chats.PullChatsByIdsRequest", {"chatIds": ["6001", "6002", "6003", "6004"]})
        self.assertEqual(got, {
            "6001": {"name": "安静群", "last_position": 12, "mute": "muted"},
            "6002": {"name": "项目群", "last_position": 34, "mute": "normal"},
            "6003": {"name": "未返回提醒状态", "last_position": 5, "mute": "unknown"},
            "6004": {"name": "", "last_position": 0, "mute": "unknown"},
        })

        backend._client.api.return_value = None
        self.assertEqual(backend.chat_infos(["6001"]), {"6001": {"name": "", "last_position": 0, "mute": "unknown"}})

    def test_a_bound_backend_stays_with_the_client_it_was_bound_to(self):
        """What an ended session still wanted to know is never asked as the account that signed in after it."""
        backend, old, new = RealBackend(ROOT, "", "test"), mock.MagicMock(), mock.MagicMock()
        backend._client, backend._auth = old, mock.Mock(user_id="7001")
        bound = backend.bound(lambda: None)
        backend._client, backend._auth = new, mock.Mock(user_id="7002")
        for question, args in (("chat_info", ("6001",)), ("is_thread_chat", ("6001",)), ("message_by_id", ("9001",)),
                               ("chat_members", ("6001",)), ("user_name", ("7003", "6001"))):
            with self.subTest(question):
                old.reset_mock()
                with contextlib.suppress(Exception):  # The answer of a mock need not make sense.
                    getattr(bound, question)(*args)
                self.assertTrue(old.mock_calls)
                self.assertEqual(new.mock_calls, [])
        self.assertEqual((bound._auth.user_id, backend._auth.user_id), ("7001", "7002"))
        with contextlib.suppress(Exception):
            backend.chat_info("6001")
        self.assertTrue(new.mock_calls)

    # (question, its arguments, how often it asks Feishu when that answers with the members below)
    LOOKUPS = (("chat_info", ("6001",), 1), ("is_thread_chat", ("6001",), 1), ("message_by_id", ("9001",), 1),
               ("chat_members", ("6001",), 2), ("user_name", ("7003", "6001"), 1))

    def session_backend(self, answer, check=lambda: None):
        """A bound backend whose client gets every answer from answer(how many came before), and what it asked."""
        asked = []

        def ask(*args, **_):
            asked.append(args)
            return answer(len(asked) - 1)

        backend = RealBackend(ROOT, "", "test")
        backend._client = types.SimpleNamespace(api=ask, get_chat_info=ask, get_user_name=ask, _thread_chats={})
        return backend.bound(check), asked

    @staticmethod
    def page(before):
        return {"chatters": {str(7001 + before): {"name": "Example"}}, "nextCursor": 0 if before else 5}

    def test_a_bound_backend_looks_at_its_session_before_every_request(self):
        class Over(Exception):
            pass

        for question, args, requests in self.LOOKUPS:
            for allowed in range(requests):
                with self.subTest(question, allowed=allowed):
                    backend, asked = self.session_backend(
                        self.page, mock.Mock(side_effect=[None] * allowed + [Over()] * 9))
                    with self.assertRaises(Over):
                        getattr(backend, question)(*args)
                    self.assertEqual(len(asked), allowed)

    def test_a_bound_backend_says_when_feishu_does_not_accept_the_sign_in(self):
        """In every lookup alike. Any other failure stays what it is, also where LarkAgentX itself hides it."""
        class AuthExpired(Exception):
            """Named as LarkAgentX's."""

        for (question, args, requests), (error, shown) in itertools.product(
                self.LOOKUPS, ((AuthExpired, Expired), (TimeoutError, TimeoutError))):
            for failing in range(requests):
                with self.subTest(question, error=error.__name__, failing=failing):
                    def answer(before):
                        if before == failing:
                            raise error("offline")
                        return self.page(before)

                    backend, asked = self.session_backend(answer)
                    with self.assertRaises(shown):
                        getattr(backend, question)(*args)
                    self.assertEqual(len(asked), failing + 1)

    def test_a_bound_backend_keeps_only_a_mode_that_feishu_gave(self):
        for info, mode, kept in (({"type": 2, "chatMode": 2}, True, {"6001": True}), ({"type": 3}, True, {"6001": True}),
                                 ({"type": 2, "chatMode": 1}, False, {"6001": False}), ({"type": 2}, False, {}),
                                 ({"type": 2, "chatMode": 99}, False, {}), (None, False, {})):
            with self.subTest(info):
                backend, asked = self.session_backend(lambda _: info)
                self.assertIs(backend.is_thread_chat("6001"), mode)
                self.assertEqual(backend._client._client._thread_chats, kept)
                self.assertIs(backend.is_thread_chat("6001"), mode)
                self.assertEqual(len(asked), 1 if kept else 2)

    def test_only_a_bound_backend_leaves_the_mode_out_of_a_single_message(self):
        """An answer asks where a message is, a reaction what it is about."""
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock(_thread_chats={})
        backend._client.api.return_value = {"messages": {"9001": {"id": "9001", "chatId": "6001"}}}
        backend._client.is_thread_chat.return_value = True
        decoded = backend._decode_raw_message = mock.Mock(return_value={"id": "9001"})
        self.assertEqual(backend.bound(lambda: None).message_by_id("9001"), {"id": "9001"})
        self.assertEqual(decoded.call_args.args[1:], ("6001", False))
        backend._client.is_thread_chat.assert_not_called()
        backend._client.get_chat_info.assert_not_called()
        self.assertEqual(backend.message_by_id("9001"), {"id": "9001"})
        self.assertEqual(decoded.call_args.args[1:], ("6001", True))

    def test_chat_info_names_the_chat_it_is_about(self):
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        backend._client.get_chat_info.return_value = {"id": "6002", "type": 1}
        got = backend.chat_info("6001")
        self.assertEqual((got["id"], got["kind"]), ("6002", "dm"))
        for value in (6001, "", "0", None, ["6001"]):
            with self.subTest(value=value):
                backend._client.get_chat_info.return_value = {"id": value, "type": 1}
                self.assertNotIn("id", backend.chat_info("6001"))

    def test_chat_info_says_a_member_count_only_when_feishu_does(self):
        # memberCount (Chat field 12 of the pinned proto) becomes members; anything but a positive whole number is no
        # count at all, so the connector leaves chat_members out instead of guessing.
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        for count, want in ((6, 6), ("12", 12), (" 3 ", 3), (0, None), (-2, None), (True, None), (2.5, None),
                            ("6人", None), ("²", None), ("", None), (None, None)):
            with self.subTest(memberCount=count):
                backend._client.get_chat_info.return_value = {"name": "项目群", "lastMessagePosition": 4, "memberCount": count}
                got = backend.chat_info("6001")
                self.assertEqual(got.get("members"), want)
                self.assertEqual((got["name"], got["last_position"]), ("项目群", 4))
        backend._client.api.return_value = {"chats": {"6001": {"id": "6001", "memberCount": 40}, "6002": {"id": "6002"}}}
        got = backend.chat_infos(["6001", "6002"])
        self.assertEqual(got["6001"]["members"], 40)
        self.assertNotIn("members", got["6002"])


class OwnerReactionsTest(unittest.TestCase):
    def test_reaction_counts_omit_people_deleted_and_unrequested_reactions(self):
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        backend._client.api.return_value = {"messageReactions": [
            {"messageId": "m1", "reactions": [{"type": "OK", "count": 2, "userIds": ["u"]},
                                              {"type": "DONE", "count": 0}]},
            {"messageId": "other", "reactions": [{"type": "OK", "count": 1}]}]}
        self.assertEqual(backend.reaction_counts(["m1"]), {"m1": {"OK": 2}})
        backend._client.api.assert_called_once_with(
            "reactions.PullReactionsRequest", {"messageIds": ["m1"], "fetchUsers": False})

        backend._auth = mock.Mock(user_id="u")
        mine = {}
        self.assertEqual(backend.reaction_counts(["m1"], mine), {"m1": {"OK": 2}})
        self.assertEqual(mine, {"m1": ["OK"]})

    def test_only_the_users_current_reactions_count(self):
        backend = RealBackend(ROOT, "", "test")
        backend._auth = mock.Mock(user_id=7001)
        backend._client = mock.Mock()
        backend._client.api.return_value = {"messageReactions": [
            {"messageId": "m1", "reactions": [{"type": "OK", "userIds": ["7001", "7002"]},
                                              {"type": "SMILE", "userIds": ["7002"]}]},
            {"messageId": "m2", "reactions": [{"type": "DONE", "userIds": ["7002"]}]},
            {"messageId": "m9", "reactions": [{"type": "OK", "userIds": ["7001"]}]},
        ]}
        self.assertEqual(backend.owner_reactions(["m1", "m2", "m3"]), {"m1": ["OK"], "m2": [], "m3": []})
        backend._client.api.assert_called_once_with(
            "reactions.PullReactionsRequest", {"messageIds": ["m1", "m2", "m3"], "fetchUsers": True})

    def test_typing_standard_reaction_is_included_for_counts_and_owner_only(self):
        backend = RealBackend(ROOT, "", "test")
        backend._auth = mock.Mock(user_id="u")
        backend._client = mock.Mock()
        backend._client.api.return_value = {"messageReactions": [
            {"messageId": "m1", "reactions": [{"type": "Typing", "count": 1, "userIds": ["u"]},
                                              {"type": "OK", "count": 2, "userIds": ["u"]},
                                              {"type": "DONE", "userIds": ["u"]}]},
            {"messageId": "m2", "reactions": [{"type": "Typing", "count": 1, "userIds": ["bot_1"]}]},
        ]}
        mine = {}
        self.assertEqual(backend.reaction_counts(["m1", "m2"], mine),
                         {"m1": {"Typing": 1, "OK": 2}, "m2": {"Typing": 1}})
        self.assertEqual(mine, {"m1": ["Typing", "OK"]})
        self.assertEqual(backend.owner_reactions(["m1", "m2"]),
                         {"m1": ["Typing", "OK", "DONE"], "m2": []})

    def test_pull_reactions_ignores_malformed_user_ids_while_keeping_valid_counts(self):
        backend = RealBackend(ROOT, "", "test")
        backend._auth = mock.Mock(user_id="7001")
        backend._client = mock.Mock()
        for bad_users in ([7001], {"7001": False}, ["7001", None], ["7001", ""], "7001"):
            with self.subTest(bad_users=bad_users):
                backend._client.api.return_value = {"messageReactions": [
                    {"messageId": "m1", "reactions": [{"type": "Typing", "count": 2, "userIds": bad_users}]},
                ]}
                mine = {}
                self.assertEqual(backend.reaction_counts(["m1"], mine), {"m1": {"Typing": 2}})
                self.assertEqual(mine, {})
                self.assertEqual(backend.owner_reactions(["m1"]), {"m1": []})
        for bad_me in ("", "0", 0, False, True, None):
            with self.subTest(bad_me=bad_me):
                backend._auth = mock.Mock(user_id=bad_me)
                backend._client.api.return_value = {"messageReactions": [
                    {"messageId": "m1", "reactions": [{"type": "Typing", "count": 1, "userIds": ["7001", "0"]}]},
                ]}
                mine = {}
                self.assertEqual(backend.reaction_counts(["m1"], mine), {"m1": {"Typing": 1}})
                self.assertEqual(mine, {})
                self.assertEqual(backend.owner_reactions(["m1"]), {"m1": []})

    def test_own_reaction_times_includes_owner_typing_and_excludes_other_users(self):
        backend = RealBackend(ROOT, "", "test")
        backend._auth = mock.Mock(user_id="7001")
        backend._api_call = mock.Mock(return_value={"messageReactions": [
            {"messageId": "m1", "reactions": [
                {"type": "VRHeadset", "count": 2, "userIds": ["7002", "7001"],
                 "nanoUpdateTimes": {"7002": 1793000001 * 10 ** 9, "7001": 1793000005 * 10 ** 9}},
                {"type": "Typing", "count": 1, "userIds": ["7001"],
                 "nanoUpdateTimes": {"7001": 1793000003 * 10 ** 9}},
            ]},
            {"messageId": "m2", "reactions": [
                {"type": "OK", "count": 1, "userIds": ["7002"],
                 "nanoUpdateTimes": {"7002": 1793000002 * 10 ** 9}},
                {"type": "Typing", "count": 1, "userIds": ["bot_1"],
                 "nanoUpdateTimes": {"bot_1": 1793000004 * 10 ** 9}},
            ]},
        ]})
        self.assertEqual(backend.own_reaction_times(["m1", "m2"]), [
            {"message": "m1", "key": "VRHeadset", "at": 1793000005.0, "user": "7001"},
            {"message": "m1", "key": "Typing", "at": 1793000003.0, "user": "7001"},
        ])

    def test_an_empty_answer_is_no_reactions(self):
        backend = RealBackend(ROOT, "", "test")
        backend._auth = mock.Mock(user_id="7001")
        backend._client = mock.Mock()
        backend._client.api.return_value = None
        self.assertEqual(backend.owner_reactions(["m1"]), {"m1": []})

class EmojiCatalogueTest(unittest.TestCase):
    def test_quick_reactions_dedupes_caps_and_caches_the_account_mru(self):
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        now = [1000.0]
        backend._clock = lambda: now[0]
        backend._client.api.return_value = {"userMruReactions": [
            "THUMBSUP", "OK", "THUMBSUP", "", 7, "bad key", "SMILE", "DONE",
            "HEART", "LAUGH", "CLAP", "PARTY", "SALUTE", "SOB", "THINKING",
            "GLANCE", "MUSCLE", "COFFEE", "ROSE", "CAKE", "FIRE",
        ]}
        got = backend.quick_reactions()
        self.assertEqual(got, ["THUMBSUP", "OK", "SMILE", "DONE", "HEART", "LAUGH", "CLAP", "PARTY",
                               "SALUTE", "SOB", "THINKING", "GLANCE"])
        backend._client.api.assert_called_once_with("reactions.PullUserMRUReactionsRequest", {})
        now[0] += 3601
        backend._client.api.return_value = {"userMruReactions": ["OK"]}
        self.assertEqual(backend.quick_reactions(), ["OK"])
        self.assertEqual(backend._client.api.call_count, 2)

    def test_quick_reactions_errors_and_empty_answers_are_empty(self):
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        backend._client.api.side_effect = RuntimeError("offline")
        self.assertEqual(backend.quick_reactions(), [])
        backend._client.api.side_effect = None
        for empty in (None, {}, {"userMruReactions": []}, {"userMruReactions": ["bad key"]}):
            with self.subTest(empty=empty):
                backend._client.api.return_value = empty
                self.assertEqual(backend.quick_reactions(), [])

    def test_emoji_catalogue_parses_resources_and_panel_groups(self):
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        now = [1000.0]
        backend._clock = lambda: now[0]

        def api(name, payload):
            if name == "reactions.PullEmojiResourcesRequest":
                self.assertEqual(payload, {"currentVersion": 0})
                return {"emojiResources": [
                    {"key": "THUMBSUP", "i18nText": {"defaultText": "Thumbs Up"}, "skinKeys": ["THUMBSUP_TONE1"]},
                    {"key": "OK", "i18nText": {}},
                    {"key": "GONE", "i18nText": {"defaultText": "Gone"}, "isDeleted": True},
                    {"key": "", "i18nText": {"defaultText": "Empty"}},
                    {"key": "BAD KEY", "i18nText": {"defaultText": "Bad"}},
                    {"key": "SMILE", "i18nText": {"defaultText": "  Smile  "}},
                    "junk",
                ]}
            self.assertEqual(name, "reactions.PullEmojiPanelRequest")
            self.assertEqual(payload, {})
            return {"emojisOrder": [
                {"title": {"defaultVal": "Feishu"}, "keys": [
                    {"key": "THUMBSUP"}, {"key": "UNKNOWN"}, {"key": "SMILE"}, {"key": "THUMBSUP"}, "junk"]},
                {"title": {"defaultVal": "Feishu"}, "keys": [{"key": "OK"}]},
                {"title": {"defaultVal": "More"}, "keys": [{"key": "THUMBSUP_TONE1"}]},
                {"title": {"defaultVal": ""}, "keys": [{"key": "NOPE"}]},
                {"title": {"defaultVal": "Empty"}, "keys": []},
            ]}

        backend._client.api.side_effect = api
        got = backend.emoji_catalogue()
        self.assertEqual(got["emojis"], {
            "THUMBSUP": {"label": "Thumbs Up"},
            "OK": {"label": "OK"},
            "SMILE": {"label": "Smile"},
        })
        self.assertEqual(got["groups"], [
            {"title": "Feishu", "keys": ["THUMBSUP", "SMILE"]},
            {"title": "Custom", "keys": ["OK"]},
            {"title": "More", "keys": ["THUMBSUP"]},
        ])
        self.assertEqual(backend._client.api.call_count, 2)
        # A second read inside the cache window finishes without another RPC.
        self.assertIs(backend.emoji_catalogue(), got)
        self.assertEqual(backend._client.api.call_count, 2)
        now[0] += 3601
        backend.emoji_catalogue()
        self.assertEqual(backend._client.api.call_count, 4)

    def test_emoji_catalogue_keeps_account_panel_titles_and_fills_blank_or_duplicate_ones(self):
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        backend._clock = lambda: 1000.0

        def api(name, payload):
            if name == "reactions.PullEmojiResourcesRequest":
                return {"emojiResources": [
                    {"key": "SMILE", "i18nText": {"defaultText": "Smile"}},
                    {"key": "OK", "i18nText": {"defaultText": "Okay"}},
                    {"key": "DONE", "i18nText": {"defaultText": "Done"}},
                    {"key": "HEART", "i18nText": {"defaultText": "Heart"}},
                ]}
            return {"emojisOrder": [
                {"title": {"defaultVal": "Frequently Used", "i18nVals": {"zh_cn": "常用"}}, "keys": [{"key": "SMILE"}]},
                {"title": {"defaultVal": "", "i18nVals": {"zh_cn": "收藏"}}, "keys": [{"key": "OK"}]},
                {"title": {"defaultVal": "   "}, "keys": [{"key": "DONE"}]},
                {"title": {"defaultVal": "Frequently Used"}, "keys": [{"key": "HEART"}]},
            ]}

        backend._client.api.side_effect = api
        got = backend.emoji_catalogue()
        self.assertEqual(got["groups"], [
            {"title": "Frequently Used", "keys": ["SMILE"]},
            {"title": "收藏", "keys": ["OK"]},
            {"title": "Feishu", "keys": ["DONE"]},
            {"title": "Custom", "keys": ["HEART"]},
        ])

    def test_emoji_caches_do_not_cross_accounts_or_outlive_logout(self):
        backend = RealBackend(ROOT, "", "test")
        client = mock.Mock()
        backend._client = client
        backend._clock = lambda: 1000.0
        backend._lark = mock.Mock()
        backend._lark.LarkClient.return_value = client
        auth = mock.Mock(user_id="u1")
        auth.region.label = "Feishu"
        backend._auth = auth

        def api(name, payload):
            if name == "reactions.PullEmojiResourcesRequest":
                return {"emojiResources": [{"key": "SMILE", "i18nText": {"defaultText": "Smile"}}]}
            if name == "reactions.PullEmojiPanelRequest":
                return {"emojisOrder": [{"title": {"defaultVal": "Feishu"}, "keys": [{"key": "SMILE"}]}]}
            return {"userMruReactions": ["SMILE"]}

        client.api.side_effect = api
        backend._open()
        self.assertEqual(backend.emoji_catalogue()["groups"][0]["title"], "Feishu")
        self.assertEqual(backend.quick_reactions(), ["SMILE"])
        calls = client.api.call_count

        other = mock.Mock(user_id="u2")
        other.region.label = "Feishu"
        backend._auth = other
        backend._open()
        self.assertIsNone(backend._emoji_cache)
        backend.emoji_catalogue()
        backend.quick_reactions()
        self.assertEqual(client.api.call_count, calls + 3)

        backend._auth.user_id = "u3"
        backend._save = lambda credentials: None
        backend._persist()
        self.assertIsNone(backend._emoji_cache)

        backend.logout()
        self.assertIsNone(backend._emoji_cache)
        self.assertIsNone(backend._quick_cache)

    def test_emoji_catalogue_falls_back_to_one_group_when_the_panel_is_unavailable(self):
        for panel in ("empty", RuntimeError("panel down")):
            with self.subTest(panel=panel):
                backend = RealBackend(ROOT, "", "test")
                backend._client = mock.Mock()
                backend._clock = lambda: 1000.0

                def api(name, payload, panel=panel):
                    if name == "reactions.PullEmojiResourcesRequest":
                        return {"emojiResources": [
                            {"key": "THUMBSUP", "i18nText": {"defaultText": "Thumbs Up"}},
                            {"key": "OK", "i18nText": {"defaultText": "Okay"}},
                        ]}
                    if isinstance(panel, Exception):
                        raise panel
                    return panel

                backend._client.api.side_effect = api
                got = backend.emoji_catalogue()
                self.assertEqual(got["groups"], [{"title": "Feishu", "keys": ["THUMBSUP", "OK"]}])
                self.assertEqual(set(got["emojis"]), {"THUMBSUP", "OK"})

    def test_emoji_catalogue_errors_and_empty_answers_are_empty(self):
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        backend._client.api.side_effect = RuntimeError("offline")
        self.assertEqual(backend.emoji_catalogue(), {})
        backend._client.api.assert_called_once_with("reactions.PullEmojiResourcesRequest", {"currentVersion": 0})
        backend._client.api.side_effect = None
        for empty in (None, {}, {"emojiResources": []}, {"emojiResources": [{"key": "GONE", "isDeleted": True}]}):
            with self.subTest(empty=empty):
                backend._client.api.return_value = empty
                self.assertEqual(backend.emoji_catalogue(), {})

    def test_emoji_catalogue_bounds_resources_and_groups(self):
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        backend._clock = lambda: 1000.0
        resources = [{"key": "K%d" % i, "i18nText": {"defaultText": "L%d" % i}} for i in range(600)]
        groups = [{"title": {"defaultVal": "G%d" % i},
                   "keys": [{"key": "K%d" % j} for j in range(250)]} for i in range(40)]

        def api(name, payload):
            return {"emojiResources": resources} if name == "reactions.PullEmojiResourcesRequest" else {"emojisOrder": groups}

        backend._client.api.side_effect = api
        got = backend.emoji_catalogue()
        self.assertEqual(len(got["emojis"]), 500)
        self.assertEqual(len(got["groups"]), 30)
        self.assertEqual(len(got["groups"][0]["keys"]), 200)

    def test_emoji_caches_reject_a_response_that_arrived_after_the_account_switched(self):
        import threading

        backend = RealBackend(ROOT, "", "test")
        client = mock.Mock()
        backend._client = client
        backend._clock = lambda: 1000.0
        backend._lark = mock.Mock()
        backend._lark.LarkClient.return_value = client
        auth = mock.Mock(user_id="u1")
        auth.region.label = "Feishu"
        backend._auth = auth
        backend._open()

        started, release = threading.Event(), threading.Event()
        blocked = [True]

        def api(name, payload):
            if blocked[0]:
                blocked[0] = False
                started.set()
                self.assertTrue(release.wait(5))
                if name == "reactions.PullUserMRUReactionsRequest":
                    return {"userMruReactions": ["OLD_MRU"]}
                if name == "reactions.PullEmojiResourcesRequest":
                    return {"emojiResources": [{"key": "SMILE", "i18nText": {"defaultText": "Old label"}}]}
                return {"emojisOrder": [{"title": {"defaultVal": "Old group"}, "keys": [{"key": "SMILE"}]}]}
            if name == "reactions.PullUserMRUReactionsRequest":
                return {"userMruReactions": ["NEW_MRU"]}
            if name == "reactions.PullEmojiResourcesRequest":
                return {"emojiResources": [{"key": "OK", "i18nText": {"defaultText": "New label"}}]}
            return {"emojisOrder": [{"title": {"defaultVal": "New group"}, "keys": [{"key": "OK"}]}]}

        client.api.side_effect = api

        # quick_reactions: a u1 fetch in flight must not populate the cache after u2 opens.
        out = {}
        worker = threading.Thread(target=lambda: out.__setitem__("quick", backend.quick_reactions()))
        worker.start()
        self.assertTrue(started.wait(5))
        other = mock.Mock(user_id="u2")
        other.region.label = "Feishu"
        backend._auth = other
        backend._open()
        release.set()
        worker.join(5)
        self.assertEqual(out["quick"], ["OLD_MRU"])
        self.assertIsNone(backend._quick_cache)
        self.assertEqual(backend.quick_reactions(), ["NEW_MRU"])

        # emoji_catalogue: the same race for a catalogue fetched for u2 while u3 opens.
        started.clear()
        release.clear()
        blocked[0] = True
        out.clear()
        worker = threading.Thread(target=lambda: out.__setitem__("catalogue", backend.emoji_catalogue()))
        worker.start()
        self.assertTrue(started.wait(5))
        third = mock.Mock(user_id="u3")
        third.region.label = "Feishu"
        backend._auth = third
        backend._open()
        release.set()
        worker.join(5)
        self.assertEqual(out["catalogue"]["emojis"], {"SMILE": {"label": "Old label"}})
        self.assertIsNone(backend._emoji_cache)
        fresh = backend.emoji_catalogue()
        self.assertEqual(fresh["emojis"], {"OK": {"label": "New label"}})
        self.assertIs(backend._emoji_cache, fresh)


    def test_forward_validation_raises_preparation_error_and_normalize_tracks_deleted(self):
        from larkx_persona.real import _validate_forward_cid, _validate_forward_id, normalize
        for bad in ("", "0", "9x"):
            with self.assertRaises(SendPreparationError):
                _validate_forward_id(bad, "message_id")
        with self.assertRaises(SendPreparationError):
            _validate_forward_cid("bad\ncid")
        norm = normalize({"msg_id": "9001", "chat_id": "6001", "chat_type": 2, "is_deleted": True}, lambda *_: "")
        self.assertTrue(norm["deleted"])
        norm2 = normalize({"msg_id": "9002", "chat_id": "6001", "chat_type": 2, "is_no_trace_removed": True},
                          lambda *_: "")
        self.assertTrue(norm2["deleted"])


class _PinClient:
    """The client surface pin reads and writes use, with scripted responses and names."""

    def __init__(self):
        self.calls = []
        self.pins_response = {}
        self.pins_by_message = {}
        self.names = {}
        self.errors = {}

    def api(self, name, params):
        self.calls.append((name, params))
        if name in self.errors:
            raise self.errors[name]
        if name == "pin.PullChatPinsRequest":
            return self.pins_response
        if name == "pin.PullPinsByMessageIDsRequest":
            return {"pins": self.pins_by_message}
        if name in ("pin.PutPinRequest", "pin.DeletePinRequest"):
            return {}
        raise AssertionError(name)

    def get_user_name(self, user, chat):
        return self.names.get(user)


def _pin_modules():
    decoders = types.ModuleType("larkx.proto.decoders")
    decoders.MSG_TYPE_NAMES = {4: "TEXT"}
    decoders.enum_to_int = lambda value: value if isinstance(value, int) else {"TEXT": 4}.get(value, 0)
    decoders.decode_message_content = lambda kind, content: (
        content.decode("utf-8") if isinstance(content, bytes) else str(content or ""), {})
    proto = types.ModuleType("larkx.proto")
    proto.decoders = decoders
    larkx = types.ModuleType("larkx")
    larkx.proto = proto
    return {"larkx": larkx, "larkx.proto": proto, "larkx.proto.decoders": decoders}


class PinsTest(unittest.TestCase):
    def backend(self, client, user="7001"):
        backend = RealBackend(ROOT, "", "test")
        backend._client = client
        backend._auth = mock.Mock(user_id=user)
        return backend

    def test_pins_payload_and_newest_first_decoded_entries(self):
        client = _PinClient()
        client.names = {"u1": "Ada", "7001": "Me"}
        client.pins_response = {
            "pins": [
                {"id": 1, "chatId": 22, "messageId": 100, "createTime": 1700000000000},
                {"id": 2, "chatId": 22, "messageId": 101, "createTime": 1700000300000},
                {"id": 3, "chatId": 22, "messageId": 102, "createTime": 1700000400000, "deletedTime": 1},
            ],
            "pinedMessages": {
                "100": {"id": 100, "fromId": "u1", "type": 4, "content": b"hello",
                        "createTime": 1700000000000},
                "101": {"id": 101, "fromId": "7001", "type": 4, "content": b"mine",
                        "createTime": 1700000300000},
                "102": {"id": 102, "fromId": "u1", "type": 4, "content": b"gone"},
            },
        }
        backend = self.backend(client)
        with mock.patch.dict(sys.modules, _pin_modules()):
            out = backend.pins("22", 20)
        self.assertEqual(client.calls, [("pin.PullChatPinsRequest", {
            "chatId": 22, "count": 20, "isPullUserAllPin": True, "withMessages": True})])
        self.assertEqual([p["message_id"] for p in out], ["101", "100"])
        self.assertEqual((out[0]["sender"], out[0]["sender_name"], out[0]["text"],
                          out[0]["create_time"], out[0]["mine"]),
                         ("7001", "Me", "mine", 1700000300, True))
        self.assertEqual((out[1]["pin_id"], out[1]["sender"], out[1]["sender_name"], out[1]["text"],
                          out[1]["create_time"], out[1]["mine"]),
                         ("1", "u1", "Ada", "hello", 1700000000, False))

        client.calls.clear()
        client.pins_response = {}
        with mock.patch.dict(sys.modules, _pin_modules()):
            self.assertEqual(backend.pins("22", 500), [])
        self.assertEqual(client.calls[-1][1]["count"], 100)

    def test_pin_ids_must_be_numeric_int64(self):
        client = _PinClient()
        backend = self.backend(client)
        self.assertTrue(backend.pin_add("22", "100"))
        self.assertEqual(client.calls, [("pin.PutPinRequest", {"chatId": 22, "messageId": 100})])
        self.assertTrue(backend.pin_add(22, 100))
        self.assertEqual(client.calls[-1], ("pin.PutPinRequest", {"chatId": 22, "messageId": 100}))
        client.calls.clear()
        for bad_chat in ("", "0", "abc", "9223372036854775808", True, None):
            with self.subTest(bad_chat=bad_chat):
                with self.assertRaises(SendPreparationError):
                    backend.pins(bad_chat, 20)
                with self.assertRaises(SendPreparationError):
                    backend.pin_add(bad_chat, "100")
                with self.assertRaises(SendPreparationError):
                    backend.pin_remove(bad_chat, "100")
        for bad_mid in ("", "0", "abc", "0123", "-1", "1.0", "9223372036854775808", True, None):
            with self.subTest(bad_mid=bad_mid):
                with self.assertRaises(SendPreparationError):
                    backend.pin_add("22", bad_mid)
                with self.assertRaises(SendPreparationError):
                    backend.pin_remove("22", bad_mid)
        self.assertEqual(client.calls, [])

    def test_pin_remove_looks_up_pin_id_and_deletes_by_int_ids(self):
        client = _PinClient()
        client.pins_by_message = {"100": {"id": "77", "chatId": "22", "deletedTime": 0}}
        backend = self.backend(client)
        self.assertTrue(backend.pin_remove("22", "100"))
        self.assertEqual(client.calls, [
            ("pin.PullPinsByMessageIDsRequest", {"messageIds": [100]}),
            ("pin.DeletePinRequest", {"id": 77, "chatId": 22}),
        ])

        client.calls.clear()
        client.pins_by_message = {"100": {"id": "77"}}
        self.assertTrue(backend.pin_remove("22", "100"))
        self.assertEqual(client.calls, [
            ("pin.PullPinsByMessageIDsRequest", {"messageIds": [100]}),
            ("pin.DeletePinRequest", {"id": 77, "chatId": 22}),
        ])

        for missing in ({}, {"100": {"id": 77, "deletedTime": 1}}):
            client.calls.clear()
            client.pins_by_message = missing
            with self.subTest(missing=missing), self.assertRaises(SendPreparationError):
                backend.pin_remove("22", "100")
            self.assertEqual(client.calls, [
                ("pin.PullPinsByMessageIDsRequest", {"messageIds": [100]}),
            ])

    def test_pin_writes_map_4xx_to_refusal_and_leave_other_failures_unknown(self):
        from larkx_persona.real import RateLimitedError

        class Response:
            def __init__(self, status_code):
                self.status_code = status_code

        def failure(status):
            error = RuntimeError("failed")
            error.response = Response(status)
            return error

        client = _PinClient()
        backend = self.backend(client)
        client.errors["pin.PutPinRequest"] = failure(403)
        with self.assertRaises(SendRejectedError) as raised:
            backend.pin_add("22", "100")
        self.assertEqual(raised.exception.status, 403)
        client.errors["pin.PutPinRequest"] = failure(429)
        with self.assertRaises(RateLimitedError):
            backend.pin_add("22", "100")
        client.errors["pin.PutPinRequest"] = failure(500)
        with self.assertRaises(RuntimeError) as raised:
            backend.pin_add("22", "100")
        self.assertNotIsInstance(raised.exception, SendRejectedError)

    def test_pin_remove_lookup_failure_is_a_preparation_error_not_a_write(self):
        class Response:
            status_code = 429

        client = _PinClient()
        backend = self.backend(client)
        client.errors["pin.PullPinsByMessageIDsRequest"] = RuntimeError("network failed")
        with self.assertRaises(PinPreparationError):
            backend.pin_remove("22", "100")
        self.assertEqual(client.calls, [("pin.PullPinsByMessageIDsRequest", {"messageIds": [100]})])

        limited = RuntimeError("too many requests")
        limited.response = Response()
        client.calls.clear()
        client.errors["pin.PullPinsByMessageIDsRequest"] = limited
        with self.assertRaises(RateLimitedError):
            backend.pin_remove("22", "100")
        self.assertEqual(client.calls, [("pin.PullPinsByMessageIDsRequest", {"messageIds": [100]})])

        client.calls.clear()
        client.errors.clear()
        client.pins_by_message = {"100": {"id": 77, "chatId": 22}}
        client.errors["pin.DeletePinRequest"] = RuntimeError("result unknown")
        with self.assertRaises(RuntimeError) as raised:
            backend.pin_remove("22", "100")
        self.assertNotIsInstance(raised.exception, PinPreparationError)


class _WsClient:
    """The client surface RealBackend's long-connection loop uses, recording ACKs, API pulls and dispatch order."""

    def __init__(self, responses=None, thread_chats=None, order=None):
        self.acks = []
        self.calls = []
        self.thread_queries = []
        self.responses = dict(responses or {})
        self.thread_chats = dict(thread_chats or {})
        self.order = order if order is not None else []

    async def send_ack(self, ws, sid):
        self.acks.append(sid)
        self.order.append(("ack", sid))

    def api(self, name, payload):
        self.calls.append((name, payload))
        result = self.responses.get(name)
        if isinstance(result, Exception):
            raise result
        return result

    def is_thread_chat(self, chat):
        self.thread_queries.append(str(chat))
        return bool(self.thread_chats.get(chat, False))


class CalendarEventsTest(unittest.TestCase):
    """The calendar read on the real backend, over a fake LarkAgentX client."""

    def backend(self):
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        backend._lark = mock.Mock(AuthExpired=type("AuthExpired", (Exception,), {}))
        return backend

    @staticmethod
    def instances():
        return [
            {"id": "i2", "eventRefId": "e2", "calendarId": "cal1", "beginTime": 1700007200, "endTime": 1700010800},
            {"id": "i1", "eventRefId": "e1", "calendarId": "cal1", "beginTime": 1700003600, "endTime": 1700007200},
            {"id": "i3", "eventRefId": "e3", "calendarId": "cal1", "beginTime": 1700010800, "endTime": 1700014400},
            {"id": "i4", "eventRefId": "e4", "calendarId": "cal1", "beginTime": 1700014400, "endTime": 1700018000},
            {"id": "i5", "eventRefId": "e5", "calendarId": "cal1", "beginTime": 1700018000, "endTime": 1700021600},
            {"id": "i6", "eventRefId": "e1", "calendarId": "cal1", "beginTime": 0},
        ]

    @staticmethod
    def events():
        return {
            "e1": {"summary": "Sprint review", "isFree": False, "isDeleted": False, "isAllDay": False,
                   "calendarId": "cal1", "start": 1690000000, "end": 1690003600, "url": ""},
            "e2": {"summary": "One-on-one", "isFree": False, "isDeleted": False, "isAllDay": True,
                   "calendarId": "cal1", "url": "https://calendar.example/event/e2"},
            "e3": {"summary": "Focus time", "isFree": True, "isDeleted": False, "calendarId": "cal1"},
            "e4": {"summary": "Old plan", "isFree": False, "isDeleted": True, "calendarId": "cal1"},
            "e5": {"summary": "   ", "isFree": False, "isDeleted": False, "calendarId": "cal1"},
        }

    def test_busy_instances_with_a_calendar_name(self):
        backend = self.backend()
        backend._client.api.side_effect = [
            {"calendars": [
                {"id": "cal1", "summary": " Work "},
                {"id": "cal2", "summary": "Gone", "isDeleted": True},
                {"id": "cal3", "summary": "Duplicate", "isDeleted": False},
                {"id": "cal3", "summary": "Duplicate again", "isDeleted": False},
            ]},
            {"calendarEventInstance": self.instances(), "events": self.events()},
        ]
        events = backend.calendar_events(1700000000, 1700600000, 200)
        self.assertEqual([e["id"] for e in events], ["i1", "i2"])
        first = events[0]
        self.assertEqual(first["ref"], "e1")
        self.assertEqual(first["calendar_id"], "cal1")
        self.assertEqual(first["calendar"], "Work")
        self.assertEqual(first["title"], "Sprint review")
        self.assertEqual(first["start"], 1700003600, "the instance's start, not the series'")
        self.assertEqual(first["end"], 1700007200)
        self.assertFalse(first["all_day"])
        self.assertEqual(first["url"], "")
        self.assertTrue(events[1]["all_day"])
        self.assertEqual(events[1]["url"], "https://calendar.example/event/e2")
        self.assertEqual(backend._client.api.call_args_list, [
            mock.call("calendars.ListCalendarListRequest", {}),
            mock.call("calendarevents.QueryInstanceRequest", {
                "calendarIds": ["cal1", "cal3"], "startTime": 1700000000, "endTime": 1700600000,
                "needsBriefEvents": True,
            }),
        ])
        self.assertNotIn("i3", [e["id"] for e in events], "a free event is not work on the calendar")
        self.assertNotIn("i4", [e["id"] for e in events], "a deleted event is gone")
        self.assertNotIn("i5", [e["id"] for e in events], "an event without a summary has nothing to show")
        self.assertNotIn("i6", [e["id"] for e in events], "an instance without a start is skipped")

    def test_newest_first_limit_and_dict_instances(self):
        backend = self.backend()
        backend._client.api.side_effect = [
            {"calendars": [{"id": "cal1", "summary": "Work"}]},
            {"calendarEventInstance": {"a": self.instances()[0], "b": self.instances()[1]},
             "events": self.events()},
        ]
        events = backend.calendar_events(1700000000, 1700600000, 1, order="newest")
        self.assertEqual([e["id"] for e in events], ["i2"])
        self.assertEqual(events[0]["calendar"], "Work")

    def test_the_calendar_list_is_followed_past_its_first_page(self):
        backend = self.backend()
        backend._client.api.side_effect = [
            {"calendars": [{"id": "cal3", "summary": "Team"}], "syncToken": "tok-1", "requireMore": True},
            {"calendars": [{"id": "cal1", "summary": "Work"}], "syncToken": "tok-2", "requireMore": False},
            {"calendarEventInstance": [self.instances()[1]], "events": self.events()},
        ]
        events = backend.calendar_events(1700000000, 1700600000, 200)
        self.assertEqual(events[0]["calendar"], "Work")
        self.assertEqual(backend._client.api.call_args_list[:2], [
            mock.call("calendars.ListCalendarListRequest", {}),
            mock.call("calendars.ListCalendarListRequest", {"syncToken": "tok-1"}),
        ])
        self.assertEqual(backend._client.api.call_args_list[2].args[1]["calendarIds"], ["cal3", "cal1"])

    def test_a_repeated_sync_token_ends_the_pages_and_ten_pages_are_the_cap(self):
        backend = self.backend()
        backend._client.api.side_effect = [
            {"calendars": [{"id": "cal1", "summary": "Work"}], "syncToken": "tok-1", "requireMore": True},
            {"calendars": [{"id": "cal2", "summary": "Team"}], "syncToken": "tok-1", "requireMore": True},
            {"calendarEventInstance": [], "events": {}},
        ]
        self.assertEqual(backend.calendar_events(1700000000, 1700600000, 200), [])
        self.assertEqual(backend._client.api.call_args_list[:2], [
            mock.call("calendars.ListCalendarListRequest", {}),
            mock.call("calendars.ListCalendarListRequest", {"syncToken": "tok-1"}),
        ])
        self.assertEqual(backend._client.api.call_args_list[2].args[0], "calendarevents.QueryInstanceRequest")

        backend = self.backend()
        pages = [{"calendars": [{"id": "cal%d" % (i % 10), "summary": "C"}], "syncToken": "tok-%d" % i,
                  "requireMore": True} for i in range(1, 13)]
        backend._client.api.side_effect = pages + [{"calendarEventInstance": [], "events": {}}]
        backend.calendar_events(1700000000, 1700600000, 200)
        list_calls = [c for c in backend._client.api.call_args_list
                      if c.args[0] == "calendars.ListCalendarListRequest"]
        self.assertEqual(len(list_calls), 10)
        self.assertEqual(len(backend._client.api.call_args_list), 11, "the query follows the tenth page")

    def test_no_calendars_asks_for_nothing(self):
        backend = self.backend()
        backend._client.api.return_value = {"calendars": [{"id": "cal2", "summary": "Gone", "isDeleted": True}]}
        self.assertEqual(backend.calendar_events(1700000000, 1700600000, 200), [])
        backend._client.api.assert_called_once_with("calendars.ListCalendarListRequest", {})

    def test_api_errors_stay_typed(self):
        backend = self.backend()
        response = mock.Mock(status_code=429, headers={"Retry-After": "2"})
        error = RuntimeError("429 rate limit")
        error.response = response
        backend._client.api.side_effect = error
        with self.assertRaises(RateLimitedError):
            backend.calendar_events(1, 2)

        backend = self.backend()
        backend._client.api.side_effect = backend._lark.AuthExpired("session expired")
        with self.assertRaises(Expired):
            backend.calendar_events(1, 2)


class DocTitlesAndThreadCountsTest(unittest.TestCase):
    def _backend(self):
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        return backend

    def test_doc_titles_batch_maps_urls_and_token_fallbacks(self):
        backend = self._backend()
        direct = "https://team.feishu.cn/docx/DirectTok1"
        trailing = "https://team.feishu.cn/docx/ToknFallback2/"
        titled = "https://team.feishu.cn/wiki/WikiTok3"
        missing = "https://team.feishu.cn/docx/MissingTok4"
        backend._client.api.return_value = {"docs": {
            direct: {"token": "DirectTok1", "name": "Direct Doc"},
            "https://team.feishu.cn/docx/ToknFallback2": {"token": "ToknFallback2", "title": "Fallback Doc"},
            "other-key": {"token": "WikiTok3", "name": "  Wiki Title  "},
            "empty": {"token": "OtherTok", "name": "   "},
        }}
        got = backend.doc_titles([direct, trailing, titled, missing, direct, "", None])
        backend._client.api.assert_called_once_with(
            "docs.PullDocByURLsRequest", {"urls": [direct, trailing, titled, missing]})
        self.assertEqual(got, {
            direct: "Direct Doc", trailing: "Fallback Doc", titled: "Wiki Title",
        })

        backend._client.api.reset_mock()
        self.assertEqual(backend.doc_titles([]), {})
        backend._client.api.assert_not_called()
        many = ["https://team.feishu.cn/docx/T%d" % i for i in range(25)]
        backend._client.api.return_value = {"docs": {}}
        self.assertEqual(backend.doc_titles(many), {})
        self.assertEqual(backend._client.api.call_args[0][1]["urls"], many[:20])

    def test_doc_titles_strip_query_and_fragment_from_token_fallback(self):
        backend = self._backend()
        query = "https://team.feishu.cn/docx/QueryTok5?from=copy"
        fragment = "https://team.feishu.cn/wiki/FragTok6#section-2"
        backend._client.api.return_value = {"docs": {
            "other-1": {"token": "QueryTok5", "name": "Query Doc"},
            "other-2": {"token": "FragTok6", "title": "Fragment Doc"},
        }}
        self.assertEqual(backend.doc_titles([query, fragment]), {
            query: "Query Doc", fragment: "Fragment Doc",
        })

    def test_doc_titles_failures_are_empty(self):
        backend = self._backend()
        backend._client.api.side_effect = RuntimeError("offline")
        self.assertEqual(backend.doc_titles(["https://team.feishu.cn/docx/Tok1"]), {})
        backend._client.api.side_effect = None
        backend._client.api.return_value = None
        self.assertEqual(backend.doc_titles(["https://team.feishu.cn/docx/Tok1"]), {})
        backend._client.api.return_value = {"docs": ["bad"]}
        self.assertEqual(backend.doc_titles(["https://team.feishu.cn/docx/Tok1"]), {})

    def test_thread_reply_counts_parses_reply_count_and_skips_unknown_threads(self):
        backend = self._backend()
        backend._client.api.return_value = {"threads": {
            "t1": {"id": "t1", "channelId": "c1", "rootMessageId": "r1", "replyCount": 4},
            "root2": {"id": "t2", "rootMessageId": "root2", "replyCount": "0"},
        }}
        got = backend.thread_reply_counts(["t1", "t2", "t3", "t1", " "])
        backend._client.api.assert_called_once_with(
            "thread.PullThreadsByIDsRequest", {"threadIds": ["t1", "t2", "t3"], "lastMessageCount": 0})
        self.assertEqual(got, {"t1": 4, "t2": 0})

        backend._client.api.reset_mock()
        self.assertEqual(backend.thread_reply_counts([]), {})
        backend._client.api.assert_not_called()
        backend._client.api.return_value = None
        self.assertEqual(backend.thread_reply_counts(["t1"]), {})


@unittest.skipUnless(UPSTREAM and DEPS, "needs LARKX_UPSTREAM and LARKX_DEPS")
class RealTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        sys.path[:0] = [UPSTREAM, DEPS]
        cls.home = tempfile.TemporaryDirectory()
        os.environ["LARKX_HOME"] = cls.home.name
        # Earlier tests leave garbage such as unclosed sockets. Collected in the middle of an import, its warning imports
        # something too, and that breaks the import locks of CPython 3.11 (a KeyError).
        gc.collect()
        gc.disable()
        try:
            import larkx
            from larkx import media
            from larkx.proto import decoders
            from larkx.proto import gateway
            from larkx.proto import lark_all_pb2 as lark
            from larkx.proto import proto_pb2 as P
        finally:
            gc.enable()
        cls.larkx, cls.media, cls.decoders, cls.P = larkx, media, decoders, P
        cls.gateway, cls.full_lark = gateway, lark
        cls.anchor = lark.entities.RichTextElement.AnchorProperty
        cls.image = lark.entities.RichTextElement.ImageProperty

    @classmethod
    def tearDownClass(cls):
        cls.home.cleanup()

    def frame(self, messages, at_me=()):
        P = self.P
        push = P.PushMessagesRequest()
        for m in messages:
            push.messages[m.id].CopyFrom(m)
        for key in at_me:
            push.messagesAtMe[key] = True
        packet = P.Packet()
        packet.cmd = 6
        packet.payload = push.SerializeToString()
        frame = P.Frame()
        frame.payload = packet.SerializeToString()
        return frame.SerializeToString()

    def message(self, msg_id, msg_type, content, chat_type=2, root=""):
        m = self.P.entities.Message()
        m.id, m.fromId, m.chatId = msg_id, "7001", "6001"
        m.type = msg_type
        m.chatType = chat_type
        m.createTime = 1793000000
        m.position = 42
        m.content = content
        if root:
            m.rootId = root
        return m

    def text(self, value):
        tc = self.P.TextContent()
        tc.text = value
        return tc.SerializeToString()

    def normalized(self, raw):
        from larkx_persona.real import normalize
        return [normalize(m, self.media.extract_resource_key) for m in self.decoders.decode_push_messages(raw)]

    def forward_reply(self, message_id="new-message"):
        response = self.full_lark.messages.PutTransmitMessageResponse()
        response.messages["6002"].id = message_id
        packet = self.P.Packet(status=0, payload=response.SerializeToString())
        return packet.SerializeToString()

    def test_forward_message_builds_cmd_51_for_a_group(self):
        backend = RealBackend(ROOT, self.home.name, "test")
        backend._client = mock.Mock()
        backend._client._gateway_post.return_value = self.forward_reply()

        result = backend.forward_message("9001", "6002", cid="cid-fixed")

        packet = self.P.Packet.FromString(backend._client._gateway_post.call_args.args[0].SerializeToString())
        request = self.full_lark.messages.PutTransmitMessageRequest.FromString(packet.payload)
        self.assertEqual(packet.cmd, 51)
        self.assertEqual((list(request.chatIds), request.messageId, request.version), (["6002"], "9001", 1))
        self.assertEqual(dict(request.cids), {"6002": "cid-fixed"})
        self.assertEqual((result["message_id"], result["status"]), ("new-message", 0))

    def test_forward_message_builds_topic_target(self):
        backend = RealBackend(ROOT, self.home.name, "test")
        backend._client = mock.Mock()
        backend._client._gateway_post.return_value = self.forward_reply()

        backend.forward_message("9001", "6002", thread_id="7001", cid="cid-topic")

        packet = self.P.Packet.FromString(backend._client._gateway_post.call_args.args[0].SerializeToString())
        request = self.full_lark.messages.PutTransmitMessageRequest.FromString(packet.payload)
        self.assertEqual(list(request.chatIds), [])
        self.assertEqual(request.targets["6002"].targetType, self.full_lark.messages.TOPIC_ONLY)
        self.assertEqual(dict(request.targets["6002"].threadIdsCidsMap), {"7001": "cid-topic"})

    def test_forward_message_rejects_invalid_ids_before_gateway(self):
        backend = RealBackend(ROOT, self.home.name, "test")
        backend._client = mock.Mock()
        for args in (("", "6002"), ("9x", "6002"), ("9001", ""), ("9001", "0"), ("9001", "6002", "bad")):
            with self.subTest(args=args), self.assertRaises(SendPreparationError):
                if len(args) == 3:
                    backend.forward_message(args[0], args[1], thread_id=args[2])
                else:
                    backend.forward_message(args[0], args[1])
        backend._client._gateway_post.assert_not_called()

    def test_forward_message_payloadless_zero_status_is_not_preparation_error(self):
        backend = RealBackend(ROOT, self.home.name, "test")
        backend._client = mock.Mock()
        backend._client._gateway_post.return_value = self.P.Packet(status=0, payload=b"").SerializeToString()
        with self.assertRaises(ValueError) as raised:
            backend.forward_message("9001", "6002", cid="cid-fixed")
        self.assertNotIsInstance(raised.exception, SendPreparationError)

    def test_forward_message_transmits_gateway_exception(self):
        backend = RealBackend(ROOT, self.home.name, "test")
        backend._client = mock.Mock()
        error = RuntimeError("gateway unavailable")
        backend._client._gateway_post.side_effect = error

        with self.assertRaises(RuntimeError) as raised:
            backend.forward_message("9001", "6002", cid="cid-fixed")
        self.assertIs(raised.exception, error)

    def test_forward_message_generates_a_cid_when_omitted(self):
        backend = RealBackend(ROOT, self.home.name, "test")
        backend._client = mock.Mock()
        backend._client._gateway_post.return_value = self.forward_reply()

        backend.forward_message("9001", "6002")

        packet = self.P.Packet.FromString(backend._client._gateway_post.call_args.args[0].SerializeToString())
        request = self.full_lark.messages.PutTransmitMessageRequest.FromString(packet.payload)
        self.assertRegex(request.cids["6002"], r"^[A-Za-z0-9]{10}$")

    def test_calendar_card_on_push_and_position_history(self):
        from larkx_persona import calendar_card
        from larkx.client import LarkClient
        with mock.patch.object(self.decoders, "decode_message_content", self.decoders.decode_message_content):
            calendar_card.install()
            calendar_card.install()
            card = self.full_lark.entities.GeneralCalendarContent()
            card.calendarType = card.RSVP_CARD
            info = card.rsvpCardInfo
            info.cardStatus = info.UPDATED
            event = info.basicEventInfo
            event.summary = "Team sync"
            event.description = "hidden"
            event.startTime, event.endTime = 1704067200, 1704070800
            event.startTimezone = "Asia/Shanghai"
            event.meetingRooms.extend(["Room A", "Room A"])
            wire = card.SerializeToString()
            raw = self.frame([self.message("1", 18, wire), self.message("2", 18, b"\xff"),
                              self.message("3", 4, self.text("hello"))])
            rows = {m["id"]: m["text"] for m in self.normalized(raw)}
            expected = "[日程已更新] Team sync\n2024-01-01 08:00–09:00 Asia/Shanghai\nRoom A"
            self.assertEqual(rows, {"1": expected, "2": calendar_card.FALLBACK, "3": "hello"})
            client = mock.Mock()
            client.api.return_value = {"messages": {"42": {"type": 18, "content": wire, "id": "1"}}}
            client.is_thread_chat.return_value = False
            self.assertEqual(LarkClient.pull_history(client, "6001", [42])[0]["content"], expected)
            info.cardStatus = info.INVALID
            self.assertEqual(calendar_card._summary(card), "[日程卡片已失效] Team sync")
            card.ClearField("rsvpCardInfo")
            card.eventCard.CopyFrom(event)
            card.eventCard.isAllDay = True
            card.eventCard.endTime = 1704240000
            self.assertIn("2024-01-01 至 2024-01-02 全天", calendar_card._summary(card))

    def test_topic_card_read_uses_the_pinned_thread_and_card_decoders(self):
        L = self.full_lark
        thread = L.thread.PullThreadsByIDsResponse()
        thread.threads["7001"].channelId = "6001"
        thread.threads["7001"].rootMessageId = "8001"
        content = L.entities.CardContent()
        content.cardId = "example-card"
        wire = self.message("8002", 14, content.SerializeToString(), root="8001")
        thread.threadMessages["7001"].lastMessages.add().ParseFromString(wire.SerializeToString())
        response = L.entities.BatchPullUniversalCardsByBizResponse()
        card = response.bizResults["8002"].card
        card.bizId, card.hostCardId = "8002", "example-card"
        card.content.card = json.dumps({"body": {"elements": [{"tag": "plain_text", "content": "Example card"}]}})
        backend = RealBackend(ROOT, self.home.name, "test")
        backend._client = mock.Mock()
        backend._client.api.side_effect = [
            self.gateway.response_to_dict(type(value), value.SerializeToString()) for value in (thread, response)
        ]
        rows = backend.topic_cards("6001", "8001", "7001", "8003", wire.createTime + 1, 40)
        self.assertEqual([(r["id"], r["text"]) for r in rows], [("8002", "[卡片] 消息卡片\nExample card")])
        self.assertEqual(backend._client.api.call_count, 2)

    def test_chat_info_uses_the_pinned_chat_setting_presence(self):
        L = self.full_lark
        chat_fields = L.entities.Chat.DESCRIPTOR.fields_by_name
        setting_fields = chat_fields["userSetting"].message_type.fields_by_name
        self.assertEqual((chat_fields["isRemind"].number, chat_fields["userSetting"].number), (27, 29))
        self.assertEqual((setting_fields["isRemind"].number, setting_fields["isMuteAtAll"].number), (1, 8))
        for remind, expected in ((None, "unknown"), (False, "muted"), (True, "normal")):
            with self.subTest(remind=remind):
                response = L.chats.PullChatsByIdsResponse()
                response.chats["6001"].name = "项目群"
                response.chats["6001"].lastMessagePosition = 42
                if remind is not None:
                    response.chats["6001"].userSetting.isRemind = remind
                decoded = self.gateway.response_to_dict(type(response), response.SerializeToString())
                info = decoded["chats"]["6001"]
                self.assertEqual("isRemind" in info.get("userSetting", {}), remind is not None)
                backend = RealBackend(ROOT, self.home.name, "test")
                backend._client = mock.Mock()
                backend._client.get_chat_info.return_value = info
                self.assertEqual(backend.chat_info("6001"),
                                 {"name": "项目群", "last_position": 42, "mute": expected})
        response = L.chats.PullChatsByIdsResponse()
        response.chats["6001"].userSetting.isMuteAtAll = True
        info = self.gateway.response_to_dict(type(response), response.SerializeToString())["chats"]["6001"]
        self.assertEqual(mute_state(info), "unknown")

        # Pin Chat.userAutoMuteSetting (#150) -> largeChatAutoMute (#1) -> isMute (#1) and Chat.chatMode THREAD_V2 (3).
        auto_mute_fields = chat_fields["userAutoMuteSetting"].message_type.fields_by_name
        large_mute_fields = auto_mute_fields["largeChatAutoMute"].message_type.fields_by_name
        self.assertEqual(chat_fields["userAutoMuteSetting"].number, 150)
        self.assertEqual((auto_mute_fields["largeChatAutoMute"].number, large_mute_fields["isMute"].number), (1, 1))
        self.assertEqual(chat_fields["chatMode"].enum_type.values_by_name["THREAD_V2"].number, 3)
        auto_resp = L.chats.PullChatsByIdsResponse()
        auto_chat = auto_resp.chats["6002"]
        auto_chat.name = "大群话题"
        auto_chat.type = 2
        auto_chat.chatMode = 3
        auto_chat.isRemind = True
        auto_chat.userSetting.isRemind = True
        auto_chat.userAutoMuteSetting.largeChatAutoMute.isMute = True
        auto_chat.userAutoMuteSetting.largeChatAutoMute.muteWay = 1
        auto_chat.userAutoMuteSetting.noticeType = 1
        auto_chat.lastThreadPosition = 500
        auto_chat.readThreadPosition = 470
        auto_chat.lastThreadPositionBadgeCount = 320
        auto_chat.readThreadPositionBadgeCount = 295
        auto_info = self.gateway.response_to_dict(type(auto_resp), auto_resp.SerializeToString())["chats"]["6002"]
        backend = RealBackend(ROOT, self.home.name, "test")
        backend._client = mock.Mock()
        backend._client.get_chat_info.return_value = auto_info
        self.assertEqual(backend.chat_info("6002"), {
            "name": "大群话题", "last_position": 0, "mute": "muted", "kind": "group", "topic": True, "unread": 25,
        })
        from larkx_persona.real import _chat_info
        self.assertEqual(_chat_info({"openChatId": "oc_group_123"})["open_chat_id"], "oc_group_123")
        self.assertNotIn("open_chat_id", _chat_info({"openChatId": "chat_123"}))
        for info, topic in (({"type": 2, "chatMode": 1}, False), ({"type": "GROUP", "chatMode": "DEFAULT"}, False),
                            ({"type": 2, "chatMode": 2}, True), ({"type": "GROUP", "chatMode": "THREAD_V2"}, True),
                            ({"type": 3}, True), ({"type": "TOPIC_GROUP"}, True), ({"type": 3, "chatMode": 1}, True),
                            # Not said, or not in a way larkx knows: that is not an ordinary group.
                            ({"type": 2}, None), ({"type": 2, "chatMode": 0}, None), ({"type": 2, "chatMode": 99}, None),
                            ({"type": 2, "chatMode": "NEWER"}, None), ({"type": 2, "chatMode": None}, None),
                            ({"type": 1}, None), ({"type": 1, "chatMode": 2}, None)):
            with self.subTest(info):
                said = _chat_info(info)
                self.assertEqual(said["kind"], "dm" if info["type"] == 1 else "group")
                self.assertIs(said.get("topic"), topic)
                self.assertEqual("topic" in said, topic is not None)

    def test_a_chat_mode_newer_than_the_pinned_protocol_is_not_an_ordinary_group(self):
        """Decoding keeps a number the protocol does not name."""
        L, backend = self.full_lark, RealBackend(ROOT, "", "test")
        number = L.entities.Chat.DESCRIPTOR.fields_by_name["chatMode"].number << 3
        tag = bytes([number]) if number < 128 else bytes([number & 127 | 128, number >> 7])
        backend._client = mock.Mock()
        for mode, topic in ((0, None), (1, False), (2, True), (3, True), (99, None)):
            with self.subTest(mode=mode):
                response = L.chats.PullChatsByIdsResponse()
                response.chats["6001"].MergeFromString(L.entities.Chat(type=2).SerializePartialToString() + tag + bytes([mode]))
                info = self.gateway.response_to_dict(type(response), response.SerializePartialToString())["chats"]["6001"]
                self.assertEqual(info["chatMode"], mode)
                backend._client.get_chat_info.return_value = info
                self.assertIs(backend.chat_info("6001").get("topic"), topic)

    def test_a_text_in_a_group_that_mentions_the_user(self):
        m = self.normalized(self.frame([self.message("9001", 4, self.text("周五开会"))], at_me=["9001"]))[0]
        self.assertEqual(m["id"], "9001")
        self.assertEqual(m["chat"], "6001")
        self.assertEqual(m["chat_kind"], "group")
        self.assertEqual(m["sender"], "7001")
        self.assertEqual(m["position"], 42)
        self.assertEqual(m["type"], "TEXT")
        self.assertEqual(m["text"], "周五开会")
        self.assertEqual(m["at"], 1793000000.0)
        self.assertTrue(m["at_me"])

    def test_a_direct_message(self):
        m = self.normalized(self.frame([self.message("9002", 4, self.text("在吗"), chat_type=1)]))[0]
        self.assertEqual(m["chat_kind"], "dm")
        self.assertFalse(m["at_me"])

    def test_reply_normalization_distinguishes_main_chat_quotes_from_topic_replies(self):
        for chat_type, position, thread_id, in_topic, topic_id in (
            (2, 42, "", False, "9000"),  # Regular group main stream.
            (2, 42, "9003", False, "9003"),  # The request's own ID is also used as a thread ID in the main stream.
            (2, -3, "", True, "9000"),  # Regular group topic reply.
            (2, 42, "9002", True, "9002"),  # A distinct thread ID is folded into the decoder's anchor.
            (3, 42, "", True, "9000"),  # Native topic group.
            (1, 42, "", False, ""),  # Direct chat main-stream quote.
            (1, -3, "", True, ""),  # Direct chat topic reply: in the topic, but no group topic routing.
        ):
            with self.subTest(chat_type=chat_type, position=position, thread_id=thread_id):
                reply = self.message("9003", 4, self.text("好"), chat_type=chat_type, root="9000")
                reply.position = position
                reply.parentId = "9001"
                if thread_id:
                    reply.threadId = thread_id
                m = self.normalized(self.frame([reply]))[0]
                self.assertIs(m["in_topic"], in_topic)
                self.assertEqual((m["root"], m["parent"], m["topic_id"]), ("9000", "9001", topic_id))

    def test_a_picture_has_its_key(self):
        content = self.P.ImageContent()
        content.imageV2.imageKey = "img_key"
        m = self.normalized(self.frame([self.message("9004", 5, content.SerializeToString())]))[0]
        self.assertEqual(m["type"], "IMAGE")
        self.assertEqual(m["media"], [{"kind": "image", "key": "img_key"}])

    def test_a_post_keeps_paragraph_children_and_inline_images_in_order(self):
        P = self.P
        content = P.PostContent()
        rich = content.richText
        rich.elementIds.extend(["10", "20", "30"])
        for key in ("31", "10", "21", "11", "30", "20"):
            rich.elements.dictionary[key].tag = 3 if key in ("10", "20", "30") else 1
        rich.elements.dictionary["10"].childIds.append("11")
        rich.elements.dictionary["20"].childIds.append("21")
        rich.elements.dictionary["30"].childIds.append("31")
        rich.elements.dictionary["11"].property = P.TextProperty(content="/agent\n").SerializeToString()
        rich.elements.dictionary["21"].tag = 2
        rich.elements.dictionary["21"].property = self.image(token="img_inline").SerializeToString()
        rich.elements.dictionary["31"].property = P.TextProperty(content="\ncheck this issue").SerializeToString()
        rich.imageIds.append("21")
        m = self.normalized(self.frame([self.message("9010", 2, content.SerializeToString())]))[0]
        self.assertEqual((m["text"], m["media"]),
                         ("[富文本] \n/agent\n[图片]\ncheck this issue", [{"kind": "image", "key": "img_inline"}]))

    def test_a_pasted_doc_link_keeps_its_title_and_address(self):
        # LarkAgentX's own text drops an A element whole; normalize rebuilds the text from the decoded rich text.
        P, url = self.P, "https://example.feishu.cn/docx/AbC123"
        words = P.TextProperty()
        words.content = "请看一下 "
        anchor = self.anchor()  # LarkAgentX's own schema for the A element
        anchor.href, anchor.content = url, "示例文档"
        anchor = anchor.SerializeToString()
        tc = P.TextContent()
        tc.text = "请看一下 "
        for key, tag, prop in (("1", 1, words.SerializeToString()), ("2", 6, anchor)):
            tc.richText.elementIds.append(key)
            element = tc.richText.elements.dictionary[key]
            element.tag, element.property = tag, prop
        m = self.normalized(self.frame([self.message("9005", 4, tc.SerializeToString())]))[0]
        self.assertEqual(m["text"], "请看一下 示例文档 " + url)
        self.assertEqual(m["markdown"], "请看一下 [示例文档](%s)" % url)

    def test_real_style_link_and_formatting_tag_descriptors(self):
        P = self.P
        content = P.TextContent()
        rich = content.richText
        rich.elementIds.extend(["bold", "space", "link"])
        rich.elements.dictionary["bold"].tag = 7
        rich.elements.dictionary["bold"].property = P.TextProperty(content="粗体").SerializeToString()
        rich.elements.dictionary["space"].tag = 1
        rich.elements.dictionary["space"].property = P.TextProperty(content=" ").SerializeToString()
        rich.elements.dictionary["link"].tag = 6
        rich.elements.dictionary["link"].property = self.anchor(
            href="https://example.com/docs", content="文档").SerializeToString()
        m = self.normalized(self.frame([self.message("9006", 4, content.SerializeToString())]))[0]
        self.assertEqual(m["markdown"], "**粗体** [文档](https://example.com/docs)")
        tags = P.RichTextElement.DESCRIPTOR.enum_types_by_name["Tag"].values_by_name
        self.assertEqual({name: tags[name].number for name in ("B", "I", "U", "UL", "OL", "LI", "CODE", "CODE_BLOCK")},
                         {"B": 7, "I": 8, "U": 9, "UL": 26, "OL": 27, "LI": 28, "CODE": 30, "CODE_BLOCK": 31})
        self.assertEqual(P.TextProperty.DESCRIPTOR.fields_by_name["content"].number, 1)

    def test_emotions_survive_the_wire_and_shift_mentions(self):
        element = self.full_lark.entities.RichTextElement
        self.assertEqual(element.Tag.EMOTION, 10)
        self.assertEqual(element.EmotionProperty.DESCRIPTOR.fields_by_name["key"].number, 1)
        rich = self.P.RichText()
        rich.elementIds.extend(["face", "at", "bad"])
        for name, key in (("face", "THUMBSUP"), ("bad", "bad]\\n")):
            rich.elements.dictionary[name].tag = 10
            rich.elements.dictionary[name].property = element.EmotionProperty(key=key).SerializeToString()
        rich.elements.dictionary["at"].tag = 5
        rich.elements.dictionary["at"].property = self.P.AtProperty(userId="7001", content="@Example").SerializeToString()
        content = self.P.TextContent(richText=rich)
        m = self.normalized(self.frame([self.message("9070", 4, content.SerializeToString())]))[0]
        self.assertEqual(m["text"], "[表情:THUMBSUP]@Example[表情]")
        self.assertIn("THUMBSUP", m["markdown"])
        at, = m["mentions"]
        self.assertEqual(m["text"][at["start"]:at["end"]], "@Example")

    def test_the_link_fields_real_py_reads_are_larkagentxs(self):
        # real.py reads an A element's href, content and textContent by number. LarkAgentX's proto.proto has no
        # AnchorProperty; its lark_all_pb2 has entities.RichTextElement.AnchorProperty. A pin bump that moves them
        # fails here.
        fields = {f.name: f.number for f in self.anchor.DESCRIPTOR.fields}
        self.assertEqual((fields["href"], fields["content"], fields["textContent"]), (1, 2, 3))

    def test_a_rich_text_self_mention_keeps_the_real_account_and_span(self):
        rich = self.P.RichText()
        rich.elementIds.extend(["1", "2", "3", "4", "5"])
        rich.elements.dictionary["1"].tag = 1
        rich.elements.dictionary["1"].property = self.P.TextProperty(content="请 ").SerializeToString()
        rich.elements.dictionary["2"].tag = 1
        rich.elements.dictionary["2"].property = self.P.TextProperty(content="@Example").SerializeToString()
        rich.elements.dictionary["3"].tag = 1
        rich.elements.dictionary["3"].property = self.P.TextProperty(content=" ").SerializeToString()
        rich.elements.dictionary["4"].tag = 5
        rich.elements.dictionary["4"].property = self.P.AtProperty(userId="7001", content="@Example").SerializeToString()
        rich.elements.dictionary["5"].tag = 1
        rich.elements.dictionary["5"].property = self.P.TextProperty(content=" 总结一下").SerializeToString()
        content = self.P.TextContent(richText=rich)
        m = self.normalized(self.frame([self.message("9005", 4, content.SerializeToString())]))[0]
        self.assertEqual(m["text"], "请 @Example @Example 总结一下")
        self.assertEqual(m["mentions"], [{"id": "7001", "start": 11, "end": 19, "label": "@Example"}])
        self.assertEqual(m["text"][m["mentions"][0]["start"]:m["mentions"][0]["end"]], "@Example")

    def test_an_at_without_a_target_does_not_invoke_an_account(self):
        rich = self.P.RichText()
        rich.elementIds.append("1")
        rich.elements.dictionary["1"].tag = 5
        rich.elements.dictionary["1"].property = self.P.AtProperty(content="@Example").SerializeToString()
        content = self.P.TextContent(richText=rich)
        m = self.normalized(self.frame([self.message("9006", 4, content.SerializeToString())]))[0]
        self.assertEqual(m["mentions"], [])

    def test_owner_reactions_ask_pull_reactions_and_read_its_answer(self):
        from larkx_persona.real import RealBackend
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._auth = mock.Mock(user_id=7001)
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        answer = self.full_lark.reactions.PullReactionsResponse()
        mine = answer.messageReactions.add(messageId="9001")
        mine.reactions.add(type="OK", userIds=["7001", "7002"])
        mine.reactions.add(type="SMILE", userIds=["7002"])
        answer.messageReactions.add(messageId="9002").reactions.add(type="DONE", userIds=["7002"])
        # A cancelled reaction is listed in the user's status but no longer among the reaction's users.
        answer.selfReactionStatus.add(userId="7001", messageId="9002", reactionType="DONE", isCancelled=True)
        response = self.P.Packet()
        response.payload = answer.SerializeToString()
        sent = []
        backend._client._gateway_post = lambda packet: sent.append(packet) or response.SerializeToString()
        self.assertEqual(backend.owner_reactions(["9001", "9002"]), {"9001": ["OK"], "9002": []})
        self.assertEqual(sent[0].cmd, 24)
        req = self.full_lark.reactions.PullReactionsRequest()
        req.ParseFromString(sent[0].payload)
        self.assertEqual((list(req.messageIds), req.fetchUsers), (["9001", "9002"], True))

    def test_an_explicit_mention_builds_an_at_element_and_notification_list(self):
        from larkx_persona.real import RealBackend
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = lambda chat: False
        sent = []
        backend._client._gateway_post = lambda packet: sent.append(packet) or response.SerializeToString()
        response = self.P.Packet()
        response.payload = self.P.PutMessageResponse().SerializeToString()
        self.assertFalse(backend.send("6001", "@Example @Example hi", None,
                                      mentions=[{"id": "7001", "name": "Example"}]))
        req = self.P.PutMessageRequest()
        req.ParseFromString(sent[0].payload)
        from larkx.proto import lark_all_pb2 as L
        full = L.messages.PutMessageRequest()
        full.ParseFromString(sent[0].payload)
        self.assertEqual(full.atUserIdList, [7001])
        self.assertEqual(req.content.richText.innerText, "@Example @Example hi")
        self.assertEqual(len(req.content.richText.atIds), 2)
        for key in req.content.richText.elementIds:
            element = req.content.richText.elements.dictionary[key]
            if element.tag != 5:
                continue
            at = self.P.AtProperty()
            at.ParseFromString(element.property)
            self.assertEqual((at.userId, at.content), ("7001", "@Example"))
        self.assertEqual(req.content.richText.elements.dictionary[req.content.richText.elementIds[-1]].tag, 1)

    def test_an_unwritten_or_unknown_mention_never_posts(self):
        from larkx_persona.real import RealBackend
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = mock_client = unittest.mock.Mock()
        with self.assertRaises(SendPreparationError):
            backend.send("6001", "hello", None, mentions=[{"id": "7001", "name": "Example"}])
        with self.assertRaises(SendPreparationError):
            backend.send("6001", "@Example hi", None, mentions=[{"id": "ou_not_numeric", "name": "Example"}])
        mock_client.send_msg.assert_not_called()
        mock_client._gateway_post.assert_not_called()

    def test_at_all_builds_one_special_at_and_only_numeric_notifications(self):
        from larkx.proto import lark_all_pb2 as L
        from larkx_persona.real import RealBackend
        response = self.P.Packet(payload=self.P.PutMessageResponse(message=self.P.entities.Message(id="9101")).SerializeToString())
        for text, expected_inner in (
            ("周五维护", "@所有人 周五维护"),
            ("@All 周五维护", "@所有人 周五维护"),
            ("@所有人 请确认，@All 不要重复", "@所有人 请确认，@All 不要重复"),
        ):
            with self.subTest(text=text):
                backend = RealBackend(ROOT, self.home.name, "feishu")
                backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
                backend._client.is_thread_chat = lambda chat: False
                sent = []
                backend._client._gateway_post = lambda packet: sent.append(packet) or response.SerializeToString()
                mentions = [{"id": "7001", "name": "Example"}]
                body = text + " @Example"
                self.assertEqual(backend.send("6001", body, None, mentions=mentions, at_all=True), "9101")
                req = L.messages.PutMessageRequest.FromString(sent[0].payload)
                self.assertEqual(list(req.atUserIdList), [7001])
                self.assertEqual(req.content.richText.innerText, expected_inner + " @Example")
                props = [L.entities.RichTextElement.AtProperty.FromString(
                    req.content.richText.elements.dictionary[eid].property) for eid in req.content.richText.atIds]
                self.assertEqual([(p.userId, p.content) for p in props],
                                 [("all", "@所有人"), ("7001", "@Example")])
                if text.startswith("@所有人 请确认"):
                    self.assertEqual(len(req.content.richText.atIds), 2)
                    self.assertIn("@All", req.content.richText.innerText)

    def test_at_all_false_and_code_tokens_stay_text(self):
        from larkx_persona.real import RealBackend
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = lambda chat: False
        backend._client.send_msg = unittest.mock.Mock(return_value="m1")
        text = "@所有人 请确认"
        backend.send("6001", text, None)
        backend._client.send_msg.assert_called_once_with(text, "6001", root_id=None)

        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = lambda chat: False
        sent = []
        ok = self.P.Packet(payload=self.P.PutMessageResponse(message=self.P.entities.Message(id="9102")).SerializeToString())
        backend._client._gateway_post = lambda packet: sent.append(packet) or ok.SerializeToString()
        markdown = "```\n@All\n```\n正文"
        backend.send("6001", markdown, None, at_all=True)
        req = self.full_lark.messages.PutMessageRequest.FromString(sent[0].payload)
        props = [self.full_lark.entities.RichTextElement.AtProperty.FromString(
            req.content.richText.elements.dictionary[eid].property) for eid in req.content.richText.atIds]
        self.assertEqual([(p.userId, p.content) for p in props], [("all", "@所有人")])
        self.assertTrue(req.content.richText.innerText.startswith("@所有人\n"))
        self.assertIn("@All", req.content.richText.innerText)

    def test_edit_at_all_builds_the_same_at_without_a_top_level_notification_list(self):
        from larkx_persona.real import RealBackend
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = mock.Mock()
        ok_pkt = self.P.Packet(status=0, payload=b"").SerializeToString()
        captured = []
        backend._client._gateway_post = lambda packet: captured.append(packet) or ok_pkt
        self.assertTrue(backend.edit_message("6001", "70001", "公告", at_all=True))
        req = self.full_lark.messages.EditMessageRequest.FromString(captured[0].payload)
        self.assertEqual(req.type, 4)
        props = [self.full_lark.entities.RichTextElement.AtProperty.FromString(
            req.content.richText.elements.dictionary[eid].property) for eid in req.content.richText.atIds]
        self.assertEqual([(p.userId, p.content) for p in props], [("all", "@所有人")])
        self.assertEqual(req.content.richText.innerText, "@所有人 公告")

    def test_plain_fallback_never_ats_all_inside_code_or_links(self):
        from larkx_persona.real import RealBackend
        cases = (
            "`@所有人` code\n\n@All real",
            "[@所有人](https://example.com/docs) @All real",
        )
        for text in cases:
            with self.subTest(text=text):
                backend = RealBackend(ROOT, self.home.name, "feishu")
                backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
                backend._client.is_thread_chat = lambda chat: False
                sent = []
                rejected = self.P.Packet(status=1).SerializeToString()
                ok = self.P.Packet(payload=self.P.PutMessageResponse(
                    message=self.P.entities.Message(id="9103")).SerializeToString()).SerializeToString()
                responses = iter([rejected, rejected, ok])
                backend._client._gateway_post = lambda packet: sent.append(packet) or next(responses)
                self.assertEqual(backend.send("6001", text, None, at_all=True), "9103")
                self.assertEqual(len(sent), 3)
                req = self.full_lark.messages.PutMessageRequest.FromString(sent[2].payload)
                self.assertEqual(req.type, 4)
                rich = req.content.richText
                props = [self.full_lark.entities.RichTextElement.AtProperty.FromString(
                    rich.elements.dictionary[eid].property) for eid in rich.atIds]
                self.assertEqual([(p.userId, p.content) for p in props], [("all", "@所有人")])
                plain_text = "".join(
                    self.full_lark.entities.RichTextElement.TextProperty.FromString(
                        rich.elements.dictionary[eid].property).content
                    for eid in rich.elementIds if rich.elements.dictionary[eid].tag == 1
                )
                protected = text.split("@All real", 1)[0]
                self.assertIn(protected, plain_text)

    def test_plain_fallback_adds_external_at_when_only_code_or_link_contains_all(self):
        from larkx_persona.real import RealBackend
        cases = (
            "`@所有人` code only",
            "[@所有人](https://example.com/docs) link only",
        )
        for text in cases:
            with self.subTest(text=text):
                backend = RealBackend(ROOT, self.home.name, "feishu")
                backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
                backend._client.is_thread_chat = lambda chat: False
                sent = []
                rejected = self.P.Packet(status=1).SerializeToString()
                ok = self.P.Packet(payload=self.P.PutMessageResponse(
                    message=self.P.entities.Message(id="9104")).SerializeToString()).SerializeToString()
                responses = iter([rejected, rejected, ok])
                backend._client._gateway_post = lambda packet: sent.append(packet) or next(responses)
                self.assertEqual(backend.send("6001", text, None, at_all=True), "9104")
                req = self.full_lark.messages.PutMessageRequest.FromString(sent[2].payload)
                rich = req.content.richText
                props = [self.full_lark.entities.RichTextElement.AtProperty.FromString(
                    rich.elements.dictionary[eid].property) for eid in rich.atIds]
                self.assertEqual([(p.userId, p.content) for p in props], [("all", "@所有人")])
                self.assertEqual(rich.innerText, "@所有人 " + text)
                plain_text = "".join(
                    self.full_lark.entities.RichTextElement.TextProperty.FromString(
                        rich.elements.dictionary[eid].property).content
                    for eid in rich.elementIds if rich.elements.dictionary[eid].tag == 1
                )
                self.assertIn(text, plain_text)

    def test_bold_link_packet_does_not_notify_label(self):
        from larkx.proto import ids
        from larkx_persona.real import _populate_rich_text

        req = self.full_lark.messages.PutMessageRequest(type=2)
        blocks, inner, _, _ = parse_markdown_rich_text("**[@Alice](https://example.com)**")
        _populate_rich_text(req, blocks, inner, self.full_lark, self.P, ids, as_post=True)
        rich = req.content.richText
        anchor, = rich.anchorIds
        self.assertEqual(rich.elements.dictionary[anchor].style["fontWeight"], "bold")
        self.assertFalse(req.atUserIdList)

    def test_populate_rich_text_round_trips_banner_and_markdown(self):
        from larkx.proto import ids
        from larkx_persona.real import _populate_rich_text

        request = self.full_lark.messages.PutMessageRequest
        req = request(type=2)
        blocks = [("banner_img", "sample-image", 640, 320), ("markdown", "**Summary**")]
        _populate_rich_text(req, blocks, "Summary", self.full_lark, self.P, ids, as_post=True)

        rich = request.FromString(req.SerializeToString()).content.richText
        self.assertEqual(rich.innerText, "Summary")
        paragraph_id, markdown_id = rich.elementIds
        image_id, = rich.imageIds
        self.assertEqual(list(rich.markdownIds), [markdown_id])
        elements = rich.elements.dictionary
        self.assertEqual(set(elements), {paragraph_id, image_id, markdown_id})
        self.assertEqual(elements[paragraph_id].tag, 3)
        self.assertEqual(list(elements[paragraph_id].childIds), [image_id])
        self.assertEqual(elements[image_id].tag, 2)
        image = self.image.FromString(elements[image_id].property)
        self.assertEqual((image.token, image.originKey), ("sample-image", "sample-image"))
        self.assertEqual((image.width, image.height), (640, 320))
        self.assertEqual((image.originWidth, image.originHeight), (640, 320))
        self.assertTrue(image.imgCanPreview)
        self.assertEqual(elements[markdown_id].tag, 49)
        markdown = self.full_lark.entities.RichTextElement.MarkdownProperty.FromString(elements[markdown_id].property)
        self.assertEqual(markdown.content, "**Summary**")

    def test_markdown_and_mentions_build_post_rich_text_and_fallback_on_reject(self):
        from larkx_persona.real import RealBackend
        rte_desc = self.full_lark.entities.RichTextElement
        tags = rte_desc.Tag.DESCRIPTOR.values_by_name
        self.assertEqual(tags["MARKDOWN"].number, 49)
        self.assertEqual(tags["CODE"].number, 30)
        self.assertEqual(tags["QUOTE"].number, 29)
        self.assertEqual(len(rte_desc.CodeProperty.DESCRIPTOR.fields), 0)
        self.assertEqual(len(rte_desc.QuoteProperty.DESCRIPTOR.fields), 0)
        self.assertEqual(rte_desc.MarkdownProperty.DESCRIPTOR.fields_by_name["content"].number, 1)
        self.assertEqual(rte_desc.MarkdownProperty.DESCRIPTOR.fields_by_name["atUserIds"].number, 3)
        self.assertEqual(self.full_lark.entities.RichText.DESCRIPTOR.fields_by_name["markdownIds"].number, 15)

        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = lambda chat: False
        sent = []
        ok_resp = self.P.PutMessageResponse()
        ok_resp.message.id = "m_rich"
        ok_pkt = self.P.Packet(status=0, payload=ok_resp.SerializeToString())
        backend._client._gateway_post = lambda packet: sent.append(packet) or ok_pkt.SerializeToString()

        # Pure Markdown without @mentions goes in a single native MARKDOWN(49) POST(type=2) element.
        pure_md = "# Heading\n\n`snake_case` **bold** ~~old~~\n\n| A | B |\n| --- | --- |\n| 1 | 2 |\n\n```python\nprint(1)\n```"
        self.assertEqual(backend.send("6001", pure_md, None), "m_rich")
        pure_req = self.full_lark.messages.PutMessageRequest()
        pure_req.ParseFromString(sent[0].payload)
        self.assertEqual(pure_req.type, 2)
        self.assertEqual(pure_req.content.title, "")
        self.assertTrue(pure_req.content.HasField("title"))
        pure_rich = pure_req.content.richText
        self.assertEqual(pure_rich.version, 1)
        self.assertEqual([pure_rich.elements.dictionary[eid].tag for eid in pure_rich.elementIds], [49])
        self.assertEqual(list(pure_rich.markdownIds), list(pure_rich.elementIds))
        md_prop = rte_desc.MarkdownProperty()
        md_prop.ParseFromString(pure_rich.elements.dictionary[pure_rich.elementIds[0]].property)
        self.assertEqual(md_prop.content, pure_md)

        # Markdown with explicit @mentions mixes MARKDOWN(49) for non-mention blocks with P(3)+AT(5) on mention lines.
        sent.clear()
        mixed = "\n".join([
            "## Summary",
            "@Example **重要** `cmd` [文档](https://example.com/a)",
            "- @Example follow up",
            "```python",
            'print("@Example")',
            "```",
            "| Owner | Task |",
            "| --- | --- |",
            "| @Example | ship |",
        ])
        self.assertEqual(backend.send("6001", mixed, None, mentions=[{"id": "7001", "name": "Example"}]), "m_rich")
        full = self.full_lark.messages.PutMessageRequest()
        full.ParseFromString(sent[0].payload)
        self.assertEqual(full.type, 2)
        self.assertEqual(full.content.title, "")
        self.assertEqual(list(full.atUserIdList), [7001])
        rich = full.content.richText
        for eid, el in rich.elements.dictionary.items():
            self.assertTrue(el.HasField("property"), f"element {eid} (tag={el.tag}) missing property field")
        top_tags = [rich.elements.dictionary[eid].tag for eid in rich.elementIds]
        # ## Summary stays MARKDOWN(49), then two mention lines become P(3), closed fence stays MARKDOWN(49),
        # and the mention-bearing table emits P(3) header + P(3) row.
        self.assertEqual(top_tags, [49, 3, 3, 49, 3, 3])
        self.assertEqual(len(rich.markdownIds), 2)
        self.assertEqual(len(rich.atIds), 3)
        self.assertEqual(len(rich.anchorIds), 1)
        p_el = rich.elements.dictionary[rich.elementIds[1]]
        child_tags = [rich.elements.dictionary[cid].tag for cid in p_el.childIds]
        self.assertEqual(child_tags, [5, 1, 1, 1, 30, 1, 6, 1])
        self.assertEqual(dict(rich.elements.dictionary[p_el.childIds[2]].style), {"fontWeight": "bold"})
        code_el = rich.elements.dictionary[p_el.childIds[4]]
        self.assertEqual(code_el.tag, 30)
        self.assertTrue(code_el.HasField("property"))
        self.assertEqual(dict(code_el.style), {})
        self.assertEqual(len(code_el.childIds), 1)
        code_child = rich.elements.dictionary[code_el.childIds[0]]
        self.assertEqual(code_child.tag, 1)
        self.assertEqual(dict(code_child.style), {})
        self.assertEqual(rte_desc.TextProperty.FromString(code_child.property).content, "cmd")
        fenced_prop = rte_desc.MarkdownProperty()
        fenced_prop.ParseFromString(rich.elements.dictionary[rich.elementIds[3]].property)
        self.assertIn('print("@Example")', fenced_prop.content)

        # Explicit gateway rejection (non-zero Packet.status, negative msg_id, or 4xx) falls back to inline TEXT(4),
        # and if still rejected, to plain TEXT(4) preserving @mentions.
        sent.clear()
        err_pkt = self.P.Packet(status=500)
        neg_resp = self.P.PutMessageResponse()
        neg_resp.message.id = "-1"
        neg_pkt = self.P.Packet(status=0, payload=neg_resp.SerializeToString())
        responses = iter([err_pkt.SerializeToString(), neg_pkt.SerializeToString(), ok_pkt.SerializeToString()])
        backend._client._gateway_post = lambda packet: sent.append(packet) or next(responses)
        self.assertEqual(backend.send("6001", "@Example **重要** ~~x~~", None, mentions=[{"id": "7001", "name": "Example"}]), "m_rich")
        self.assertEqual(len(sent), 3)
        inline_fb = self.full_lark.messages.PutMessageRequest()
        inline_fb.ParseFromString(sent[1].payload)
        self.assertEqual(inline_fb.type, 4)
        self.assertEqual([inline_fb.content.richText.elements.dictionary[e].tag for e in inline_fb.content.richText.elementIds], [5, 1, 1, 1, 1])
        self.assertEqual(dict(inline_fb.content.richText.elements.dictionary[inline_fb.content.richText.elementIds[2]].style), {"fontWeight": "bold"})
        self.assertEqual(dict(inline_fb.content.richText.elements.dictionary[inline_fb.content.richText.elementIds[4]].style), {"textDecoration": "lineThrough"})
        plain_fb = self.full_lark.messages.PutMessageRequest()
        plain_fb.ParseFromString(sent[2].payload)
        self.assertEqual(plain_fb.type, 4)
        self.assertEqual([plain_fb.content.richText.elements.dictionary[e].tag for e in plain_fb.content.richText.elementIds], [5, 1])
        self.assertEqual(list(plain_fb.atUserIdList), [7001])

        # HTTP 5xx responses may already have delivered the message: never retry with new cids.
        class HttpErr(Exception):
            def __init__(self, code):
                self.response = mock.Mock(status_code=code, content=b"")

        for code in (500, 502, 503, 504):
            sent.clear()
            def fail_5xx(packet, status=code):
                sent.append(packet)
                raise HttpErr(status)
            backend._client._gateway_post = fail_5xx
            self.assertIsNone(backend.send("6001", "**uncertain**", None))
            self.assertEqual(len(sent), 1)

        # HTTP 400 is an explicit rejection before delivery and does fall back.
        sent.clear()
        calls = iter([HttpErr(400), ok_pkt.SerializeToString()])
        def fail_400_then_ok(packet):
            sent.append(packet)
            nxt = next(calls)
            if isinstance(nxt, Exception):
                raise nxt
            return nxt
        backend._client._gateway_post = fail_400_then_ok
        self.assertEqual(backend.send("6001", "**bold**", None), "m_rich")
        self.assertEqual(len(sent), 2)

    def test_markdown_post_roundtrip_decodes_tag49_and_blocks_agent_loop(self):
        from larkx_persona.connector import AGENT_SUFFIX, Connector
        from larkx_persona.real import RealBackend
        from larkx_persona.store import Store
        backend = RealBackend(ROOT, self.home.name, "feishu")
        connector = Connector(backend, mock.Mock(spec=Store), None)
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = lambda chat: False
        sent = []
        ok_resp = self.P.PutMessageResponse()
        ok_resp.message.id = "m_rt"
        ok_pkt = self.P.Packet(status=0, payload=ok_resp.SerializeToString())
        backend._client._gateway_post = lambda packet: sent.append(packet) or ok_pkt.SerializeToString()

        pure_reply = "## Done\n- checked `snake_case`\n\n" + AGENT_SUFFIX
        mixed_reply = "## Update\n@Example please review [PR](https://example.com/1)\n\n" + AGENT_SUFFIX
        mixed_blanks = "## Header\n\n@Example line 1\n\n@Example line 2\n\n" + AGENT_SUFFIX
        cases = [
            (pure_reply, (), "pure"),
            (mixed_reply, ({"id": "7001", "name": "Example"},), "mixed"),
            (mixed_blanks, ({"id": "7001", "name": "Example"},), "mixed_blanks"),
        ]
        for body, mentions, label in cases:
            with self.subTest(case=label):
                sent.clear()
                self.assertEqual(backend.send("6001", body, None, mentions=mentions), "m_rt")
                req = self.full_lark.messages.PutMessageRequest()
                req.ParseFromString(sent[0].payload)
                self.assertEqual(req.type, 2)
                pc = self.full_lark.entities.PostContent(title=req.content.title, richText=req.content.richText)
                if label == "mixed_blanks":
                    rich = req.content.richText
                    markdown = self.full_lark.entities.RichTextElement.MarkdownProperty
                    parts = [markdown.FromString(rich.elements.dictionary[key].property).content
                             for key in rich.markdownIds]
                    self.assertEqual(parts, ["## Header\n", "\n" + AGENT_SUFFIX])
                raw = self.frame([self.message("9099", 2, pc.SerializeToString())])
                m = self.normalized(raw)[0]
                self.assertTrue(m["text"].rstrip().endswith(AGENT_SUFFIX), f"missing suffix in {m['text']!r}")
                self.assertNotIn("\n\n\n", m["markdown"])
                self.assertIsNone(connector._agent_request(m, "7001"))
                expected_spans = body.count("@Example") if mentions else 0
                self.assertEqual(len(m["mentions"]), expected_spans)
                for sp in m["mentions"]:
                    self.assertEqual(m["text"][sp["start"]:sp["end"]], "@Example")
        connector.store.claimed.assert_not_called()

    def test_mention_inline_code_styled_link_and_quote_roundtrip_without_light_rgb(self):
        from larkx_persona.connector import _post_echo_texts
        from larkx_persona.real import RealBackend, _linked
        rte_desc = self.full_lark.entities.RichTextElement
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = lambda chat: False
        sent = []
        ok_resp = self.P.PutMessageResponse()
        ok_resp.message.id = "m_code"
        ok_pkt = self.P.Packet(status=0, payload=ok_resp.SerializeToString())
        backend._client._gateway_post = lambda packet: sent.append(packet) or ok_pkt.SerializeToString()

        def assert_no_hardcoded_light_code_rgb(rich):
            for eid, el in rich.elements.dictionary.items():
                self.assertTrue(el.HasField("property"), f"element {eid} (tag={el.tag}) missing property")
                for val in el.style.values():
                    self.assertNotIn(val.lower(), ("#eff0f1", "#1f2329"))

        # Exact #49150 repro message: @mention + inline code on line 1, native MARKDOWN(49) below.
        repro = "@Alice 已核对 `foo` 和 `bar`，结论如下：\n\n关键字段 `baz` 已确认无误。"
        mentions = [{"id": "7001", "name": "Alice"}]
        self.assertEqual(backend.send("6001", repro, None, mentions=mentions), "m_code")
        req = self.full_lark.messages.PutMessageRequest.FromString(sent[0].payload)
        rich = req.content.richText
        assert_no_hardcoded_light_code_rgb(rich)
        self.assertEqual([rich.elements.dictionary[eid].tag for eid in rich.elementIds], [3, 49])
        p_el = rich.elements.dictionary[rich.elementIds[0]]
        code_els = [rich.elements.dictionary[cid] for cid in p_el.childIds if rich.elements.dictionary[cid].tag == 30]
        self.assertEqual(len(code_els), 2)
        for el, expected in zip(code_els, ("foo", "bar")):
            self.assertEqual(dict(el.style), {})
            self.assertEqual(len(el.childIds), 1)
            child = rich.elements.dictionary[el.childIds[0]]
            self.assertEqual(child.tag, 1)
            self.assertEqual(dict(child.style), {})
            self.assertEqual(rte_desc.TextProperty.FromString(child.property).content, expected)
        pc = self.full_lark.entities.PostContent(title=req.content.title, richText=rich)
        m = self.normalized(self.frame([self.message("9101", 2, pc.SerializeToString())]))[0]
        self.assertEqual(len(m["mentions"]), 1)
        self.assertEqual(m["text"][m["mentions"][0]["start"]:m["mentions"][0]["end"]], "@Alice")
        for token in ("`foo`", "`bar`", "`baz`"):
            self.assertIn(token, m["markdown"])

        # Code-styled link and quote mention line emit theme-safe A(6) and native QUOTE(29).
        sent.clear()
        combo = "> @Alice check [`code_link`](https://example.com/ref) and `snake_case`\n\nNext paragraph"
        self.assertEqual(backend.send("6001", combo, None, mentions=mentions), "m_code")
        req2 = self.full_lark.messages.PutMessageRequest.FromString(sent[0].payload)
        rich2 = req2.content.richText
        assert_no_hardcoded_light_code_rgb(rich2)
        self.assertEqual([rich2.elements.dictionary[eid].tag for eid in rich2.elementIds], [29, 49])
        quote_el = rich2.elements.dictionary[rich2.elementIds[0]]
        quote_p = rich2.elements.dictionary[quote_el.childIds[0]]
        self.assertEqual(quote_p.tag, 3)
        self.assertEqual([rich2.elements.dictionary[cid].tag for cid in quote_p.childIds], [5, 1, 6, 1, 30])
        self.assertEqual(dict(rich2.elements.dictionary[rich2.anchorIds[0]].style), {})
        pc2 = self.full_lark.entities.PostContent(title=req2.content.title, richText=rich2)
        m2 = self.normalized(self.frame([self.message("9102", 2, pc2.SerializeToString())]))[0]
        self.assertIn("> \\@Alice check [code\\_link](https://example.com/ref) and `snake_case`", m2["markdown"])
        self.assertNotIn("\n\n\n", m2["markdown"])

        # Structured send_post spans with ["code"] and ["bold", "code"] use CODE(30) and match echo suppression.
        sent.clear()
        post = {
            "title": "Report",
            "content": [[
                {"tag": "text", "text": "plain_code", "style": ["code"]},
                {"tag": "text", "text": " "},
                {"tag": "text", "text": "bold_code", "style": ["bold", "code"]},
            ]],
        }
        self.assertEqual(backend.send_post("6001", post, "root"), "m_code")
        req3 = self.full_lark.messages.PutMessageRequest.FromString(sent[0].payload)
        rich3 = req3.content.richText
        assert_no_hardcoded_light_code_rgb(rich3)
        p3 = rich3.elements.dictionary[rich3.elementIds[0]]
        self.assertEqual([rich3.elements.dictionary[cid].tag for cid in p3.childIds], [30, 1, 30])
        bold_code_el = rich3.elements.dictionary[p3.childIds[2]]
        self.assertEqual(dict(rich3.elements.dictionary[bold_code_el.childIds[0]].style), {"fontWeight": "bold"})
        rich3_dict = {
            "elementIds": list(rich3.elementIds),
            "elements": {
                "dictionary": {
                    eid: {"tag": el.tag, "property": el.property, "childIds": list(el.childIds)}
                    for eid, el in rich3.elements.dictionary.items()
                }
            },
        }
        decoded, _ = _linked(rich3_dict, always=True)
        self.assertIn(decoded.rstrip(), _post_echo_texts(post))

    def test_plain_override_preserves_literal_markdown(self):
        from larkx_persona.real import RealBackend
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = mock.Mock()
        backend._client.send_msg.return_value = "sent"
        self.assertEqual(backend.send("6001", "**literal**", "9001", plain=True), "sent")
        backend._client.send_msg.assert_called_once_with("**literal**", "6001", root_id="9001")

    def test_no_mentions_keeps_the_original_send_path(self):
        from larkx_persona.real import RealBackend
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = mock_client = unittest.mock.Mock()
        mock_client.is_thread_chat.return_value = False
        mock_client.send_msg.return_value = "m1"
        self.assertEqual(backend.send("6001", "@Example hi", None), "m1")
        mock_client.send_msg.assert_called_once_with("@Example hi", "6001", root_id=None)
        mock_client.send_msg.reset_mock()
        mock_client.send_msg.return_value = "m2"
        self.assertEqual(backend.send("6001", "thread reply", "9001", reply_in_thread=True), "m2")
        mock_client.send_msg.assert_called_once_with("thread reply", "6001", root_id="9001")
        mock_client.send_msg.return_value = "-1"
        with self.assertRaises(SendRejectedError):
            backend.send("6001", "rejected plain", None)
        for method in ("create_chat", "search", "history", "chat_info", "user_name", "chat_members", "download"):
            self.assertTrue(callable(getattr(backend, method)), method)

    def test_topic_group_new_topic_sets_is_thread_group_topic_across_all_send_paths(self):
        from larkx_persona.real import RealBackend
        from larkx.proto import lark_all_pb2 as L
        ok_resp = self.P.PutMessageResponse()
        ok_resp.message.id = "9100"
        ok_pkt = self.P.Packet(status=0, payload=ok_resp.SerializeToString()).SerializeToString()

        # 1) Plain text (no @mentions, no Markdown) starting a new topic in a topic group must bypass send_msg
        #    and set PutMessageRequest.isThreadGroupTopic=True.
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = lambda chat: True
        backend._client.send_msg = mock.Mock(side_effect=AssertionError("send_msg must not be used for new topic in topic group"))
        sent = []
        backend._client._gateway_post = lambda packet: sent.append(packet) or ok_pkt
        self.assertEqual(backend.send("6001", "plain topic body\nline 2", None), "9100")
        self.assertEqual(len(sent), 1)
        req = L.messages.PutMessageRequest.FromString(sent[0].payload)
        self.assertEqual((req.type, req.chatId, req.rootId, req.parentId), (4, "6001", "", ""))
        self.assertTrue(req.HasField("isThreadGroupTopic"))
        self.assertTrue(req.isThreadGroupTopic)
        self.assertFalse(req.HasField("isReplyInThread"))
        self.assertEqual(req.content.richText.innerText, "plain topic body\nline 2")

        # 2) Explicit @mention starting a new topic in a topic group sets isThreadGroupTopic=True and atUserIdList.
        sent.clear()
        self.assertEqual(
            backend.send("6001", "@Bot hello topic", None, mentions=[{"id": "7002", "name": "Bot"}]),
            "9100",
        )
        req = L.messages.PutMessageRequest.FromString(sent[0].payload)
        self.assertEqual((req.type, list(req.atUserIdList)), (4, [7002]))
        self.assertTrue(req.HasField("isThreadGroupTopic") and req.isThreadGroupTopic)
        self.assertFalse(req.HasField("isReplyInThread"))

        # 3) Markdown starting a new topic in a topic group sets isThreadGroupTopic=True on POST(2) and both fallbacks.
        sent.clear()
        rejected_pkt = self.P.Packet(status=1, payload=b"").SerializeToString()
        replies = iter([rejected_pkt, rejected_pkt, ok_pkt])
        backend._client._gateway_post = lambda packet: sent.append(packet) or next(replies)
        self.assertEqual(backend.send("6001", "**bold** topic", None), "9100")
        self.assertEqual(len(sent), 3)
        self.assertEqual([L.messages.PutMessageRequest.FromString(p.payload).type for p in sent], [2, 4, 4])
        for pkt in sent:
            r = L.messages.PutMessageRequest.FromString(pkt.payload)
            self.assertTrue(r.HasField("isThreadGroupTopic") and r.isThreadGroupTopic)
            self.assertFalse(r.HasField("isReplyInThread"))
            self.assertEqual((r.rootId, r.parentId), ("", ""))

        # 4) Replying inside a topic group (root set) must NOT set isThreadGroupTopic or isReplyInThread.
        sent.clear()
        backend._client._gateway_post = lambda packet: sent.append(packet) or ok_pkt
        self.assertEqual(backend.send("6001", "**bold** reply", "9001", reply_in_thread=True), "9100")
        r = L.messages.PutMessageRequest.FromString(sent[0].payload)
        self.assertEqual((r.rootId, r.parentId), ("9001", "9001"))
        self.assertFalse(r.HasField("isThreadGroupTopic"))
        self.assertFalse(r.HasField("isReplyInThread"))

        # 5) Regular group (is_thread_chat=False) top-level rich message must NOT set isThreadGroupTopic.
        sent.clear()
        backend._client.is_thread_chat = lambda chat: False
        self.assertEqual(backend.send("6001", "@Bot regular", None, mentions=[{"id": "7002", "name": "Bot"}]), "9100")
        r = L.messages.PutMessageRequest.FromString(sent[0].payload)
        self.assertFalse(r.HasField("isThreadGroupTopic"))

    def test_preparation_and_gateway_timeouts_have_distinct_outcomes(self):
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = mock.Mock()
        backend._client.is_thread_chat.side_effect = TimeoutError()
        with self.assertRaises(SendPreparationError):
            backend.send("6001", "plain", None)
        backend._client._gateway_post.assert_not_called()
        backend._client.send_msg.assert_not_called()
        backend._client.is_thread_chat.side_effect = None
        backend._client.is_thread_chat.return_value = False
        timeout = TimeoutError()
        timeout.response = mock.Mock(status_code=408, content=b"")
        backend._client._gateway_post.side_effect = timeout
        self.assertIsNone(backend.send("6001", "**message**", None))
        backend._client._gateway_post.assert_called_once()

    def test_explicit_gateway_rejection_raises_send_rejected_error_while_uncertain_stays_none(self):
        from larkx_persona.real import RealBackend
        from larkx.proto import lark_all_pb2 as L

        class HttpErr(Exception):
            def __init__(self, code, content=b""):
                self.response = mock.Mock(status_code=code, content=content)

        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = lambda chat: False

        # 1) Packet.status != 0 with LarkError payload must NOT crash with DecodeError; raises SendRejectedError.
        lark_err = L.errors.LarkError(code=230001, type=1, message="topic flag required\nsecret-line")
        err_pkt = self.P.Packet(status=1, payload=lark_err.SerializeToString()).SerializeToString()
        backend._client._gateway_post = lambda packet: err_pkt
        with self.assertRaises(SendRejectedError) as ctx:
            backend.send("6001", "@Bot hi", None, mentions=[{"id": "7002", "name": "Bot"}])
        self.assertEqual(ctx.exception.code, 230001)
        self.assertEqual(ctx.exception.err_msg, "topic flag required secret-line")
        self.assertIn("code=230001", str(ctx.exception))
        self.assertNotIn("@Bot hi", str(ctx.exception))

        # 2) HTTP 400 with JSON error extracts code/msg and never leaks unrelated JSON fields.
        backend._client._gateway_post = mock.Mock(
            side_effect=HttpErr(400, b'{"code": 99991663, "msg": "no permission", "token": "super-secret"}')
        )
        with self.assertRaises(SendRejectedError) as ctx:
            backend.send("6001", "@Bot hi", None, mentions=[{"id": "7002", "name": "Bot"}])
        self.assertEqual(ctx.exception.code, 99991663)
        self.assertEqual(ctx.exception.err_msg, "no permission")
        self.assertNotIn("super-secret", str(ctx.exception))

        # 3) Negative message id with status=0 is an explicit refusal and never parses PutMessageResponse as LarkError.
        neg_resp = self.P.PutMessageResponse()
        neg_resp.message.id = "-1"
        neg_pkt = self.P.Packet(status=0, payload=neg_resp.SerializeToString()).SerializeToString()
        backend._client._gateway_post = lambda packet: neg_pkt
        with self.assertRaises(SendRejectedError) as ctx:
            backend.send("6001", "@Bot hi", None, mentions=[{"id": "7002", "name": "Bot"}])
        self.assertIsNone(ctx.exception.code)
        self.assertEqual(ctx.exception.err_msg, "")

        # 4) Markdown where all 3 attempts are explicitly rejected raises SendRejectedError.
        sent = []
        replies = iter([err_pkt, err_pkt, err_pkt])
        backend._client._gateway_post = lambda packet: sent.append(packet) or next(replies)
        with self.assertRaises(SendRejectedError) as ctx:
            backend.send("6001", "**bold** body", None)
        self.assertEqual(len(sent), 3)
        self.assertEqual(ctx.exception.code, 230001)
        self.assertNotIn("bold", str(ctx.exception))

        # 5) Markdown where attempt 1 is rejected (400) and attempt 2 fails with 502 (uncertain) returns None
        #    without attempting fallback 3 or raising SendRejectedError.
        sent.clear()
        calls = iter([HttpErr(400, b'{"code": 4001, "msg": "bad"}'), HttpErr(502, b"")])
        def step_400_then_502(packet):
            sent.append(packet)
            raise next(calls)
        backend._client._gateway_post = step_400_then_502
        self.assertIsNone(backend.send("6001", "**bold**", None))
        self.assertEqual(len(sent), 2)

        # 6) Markdown where attempts 1 and 2 are rejected and attempt 3 returns empty msg_id (uncertain) returns None.
        sent.clear()
        empty_pkt = self.P.Packet(status=0, payload=self.P.PutMessageResponse().SerializeToString()).SerializeToString()
        replies = iter([err_pkt, err_pkt, empty_pkt])
        backend._client._gateway_post = lambda packet: sent.append(packet) or next(replies)
        self.assertIsNone(backend.send("6001", "**bold**", None))
        self.assertEqual(len(sent), 3)

        # 7) Network/timeout exception propagates directly without fallback or SendRejectedError.
        sent.clear()
        def raise_timeout(packet):
            sent.append(packet)
            raise TimeoutError("gateway timed out")
        backend._client._gateway_post = raise_timeout
        with self.assertRaises(TimeoutError):
            backend.send("6001", "**bold**", None)
        self.assertEqual(len(sent), 1)

    def test_plain_ack_uses_exact_parent_and_native_topic_reply(self):
        from larkx_persona.real import RealBackend
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = mock.Mock()
        backend._client.is_thread_chat.return_value = True
        response = self.P.PutMessageResponse()
        response.message.id = "9003"
        backend._client._gateway_post.return_value = self.P.Packet(
            payload=response.SerializeToString()).SerializeToString()

        self.assertEqual(backend.send("6001", "**收到**", "9001", plain_reply_to="9002"), "9003")
        backend._client.send_msg.assert_not_called()
        packet = backend._client._gateway_post.call_args.args[0]
        request = self.P.PutMessageRequest.FromString(packet.payload)
        self.assertEqual((request.type, request.rootId, request.parentId), (4, "9001", "9002"))
        self.assertFalse(request.HasField("isReplyInThread"))
        self.assertEqual(request.content.richText.innerText, "**收到**")
        self.assertEqual(list(request.content.richText.atIds), [])

    def test_reply_in_thread_false_without_mentions_sends_quoted_reply_in_main_chat(self):
        from larkx_persona.real import RealBackend
        from larkx.proto import lark_all_pb2 as L
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.send_msg = mock.Mock(side_effect=AssertionError("send_msg must not be used for quote-only replies"))
        backend._client.is_thread_chat = mock.Mock(side_effect=AssertionError("is_thread_chat is unnecessary when reply_in_thread is False"))
        sent = []
        resp = self.P.PutMessageResponse()
        resp.message.id = "9002"
        response = self.P.Packet(payload=resp.SerializeToString())
        backend._client._gateway_post = lambda packet: sent.append(packet) or response.SerializeToString()

        self.assertEqual(backend.send("6001", "quoted answer", "9001", reply_in_thread=False), "9002")
        self.assertEqual(len(sent), 1)
        self.assertEqual(sent[0].cmd, 5)
        req = self.P.PutMessageRequest()
        req.ParseFromString(sent[0].payload)
        full = L.messages.PutMessageRequest()
        full.ParseFromString(sent[0].payload)
        self.assertEqual((req.type, req.chatId, req.rootId, req.parentId), (4, "6001", "9001", "9001"))
        self.assertFalse(req.isReplyInThread)
        self.assertFalse(req.HasField("isReplyInThread"))
        self.assertFalse(full.isReplyInThread)
        self.assertFalse(full.HasField("isReplyInThread"))
        self.assertEqual(list(full.atUserIdList), [])
        self.assertEqual(list(req.content.richText.atIds), [])
        self.assertEqual(req.content.richText.innerText, "quoted answer")
        self.assertEqual(len(req.content.richText.elementIds), 1)
        el = req.content.richText.elements.dictionary[req.content.richText.elementIds[0]]
        self.assertEqual(el.tag, 1)
        tp = self.P.TextProperty()
        tp.ParseFromString(el.property)
        self.assertEqual(tp.content, "quoted answer")

    def test_reply_in_thread_false_with_mentions_omits_thread_flag_and_keeps_mentions(self):
        from larkx_persona.real import RealBackend
        from larkx.proto import lark_all_pb2 as L
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = mock.Mock(side_effect=AssertionError("is_thread_chat is unnecessary when reply_in_thread is False"))
        sent = []
        resp = self.P.PutMessageResponse()
        resp.message.id = "9003"
        response = self.P.Packet(payload=resp.SerializeToString())
        backend._client._gateway_post = lambda packet: sent.append(packet) or response.SerializeToString()

        msg_id = backend.send(
            "6001", "@Example quoted answer", "9001",
            mentions=[{"id": "7001", "name": "Example"}], reply_in_thread=False,
        )
        self.assertEqual(msg_id, "9003")
        full = L.messages.PutMessageRequest()
        full.ParseFromString(sent[0].payload)
        self.assertEqual((full.chatId, full.rootId, full.parentId), ("6001", "9001", "9001"))
        self.assertFalse(full.isReplyInThread)
        self.assertFalse(full.HasField("isReplyInThread"))
        self.assertEqual(list(full.atUserIdList), [7001])
        self.assertEqual(len(full.content.richText.atIds), 1)
        self.assertEqual(full.content.richText.innerText, "@Example quoted answer")

    def test_reply_in_thread_true_with_mentions_respects_regular_and_topic_chats(self):
        from larkx_persona.real import RealBackend
        from larkx.proto import lark_all_pb2 as L
        for is_topic_chat, expect_thread in ((False, True), (True, False)):
            with self.subTest(is_topic_chat=is_topic_chat):
                backend = RealBackend(ROOT, self.home.name, "feishu")
                backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
                backend._client.is_thread_chat = lambda chat, flag=is_topic_chat: flag
                sent = []
                resp = self.P.PutMessageResponse()
                resp.message.id = "9004"
                response = self.P.Packet(payload=resp.SerializeToString())
                backend._client._gateway_post = lambda packet: sent.append(packet) or response.SerializeToString()
                msg_id = backend.send(
                    "6001", "@Example in thread", "9001",
                    mentions=[{"id": "7001", "name": "Example"}], reply_in_thread=True,
                )
                self.assertEqual(msg_id, "9004")
                full = L.messages.PutMessageRequest()
                full.ParseFromString(sent[0].payload)
                self.assertEqual((full.rootId, full.parentId), ("9001", "9001"))
                self.assertIs(full.isReplyInThread, expect_thread)
                self.assertIs(full.HasField("isReplyInThread"), expect_thread)

    def test_a_mode_that_is_known_is_neither_looked_up_nor_taken_from_larkagentx(self):
        """LarkAgentX remembers the wrong mode, or none and cannot ask. A plain reply has the very fields it has when
        LarkAgentX itself sends it and knows the mode."""
        from larkx.proto import builders
        done = self.P.PutMessageResponse()
        done.message.id = "9004"
        post = {"title": "", "content": [{"tag": "markdown", "text": "ok"}]}
        ways = {
            "text": lambda b, root, **k: b.send("6001", "ok", root, **k),
            "plain text": lambda b, root, **k: b.send("6001", "**ok**", root, plain=True, **k),
            "mention": lambda b, root, **k: b.send("6001", "@Example ok", root, [{"id": "7001", "name": "Example"}], **k),
            "Markdown": lambda b, root, **k: b.send("6001", "**ok**", root, **k),
            "post": lambda b, root, **k: b.send_post("6001", post, root, **k),
            "picture": lambda b, root, **k: b.send_image("6001", {"kind": "image"}, root, **k),
            "file": lambda b, root, **k: b.send_media(
                "6001", {"kind": "file", "key": "file_1", "name": "a.txt", "size": 2, "mime": "text/plain"}, root, **k),
        }

        def fields(request):
            text = request.content.richText
            return (request.type, request.chatId, request.rootId, request.parentId, request.isNotified, request.version,
                    request.HasField("isReplyInThread"), request.isReplyInThread, text.innerText,
                    [(text.elements.dictionary[i].tag, text.elements.dictionary[i].property) for i in text.elementIds])

        for (way, send), topic, root, remembered in itertools.product(
                ways.items(), (True, False), ("9001", None), ("the wrong mode", "nothing")):
            with self.subTest(way, topic=topic, root=root, remembered=remembered):
                backend, sent = RealBackend(ROOT, self.home.name, "test"), []
                client = backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
                client._thread_chats = {"6001": not topic} if remembered == "the wrong mode" else {}
                client.api = mock.Mock(side_effect=TimeoutError("offline"))
                client._gateway_post = lambda packet: sent.append(packet) or self.P.Packet(
                    payload=done.SerializeToString()).SerializeToString()
                backend._upload_image = lambda item: "img_1"
                self.assertEqual(send(backend, root, thread_chat=topic), "9004")
                client.api.assert_not_called()
                self.assertEqual(len(sent), 1)
                request = self.full_lark.messages.PutMessageRequest.FromString(sent[0].payload)
                self.assertEqual((request.rootId, request.parentId), (root or "", root or ""))
                self.assertEqual(request.HasField("isReplyInThread"), bool(root) and not topic)
                self.assertEqual(request.HasField("isThreadGroupTopic"), not root and topic)
                if way == "text" and root:
                    usual = builders.build_send_message_packet("ok", "6001", "1", root_id=root, thread_chat=topic)
                    self.assertEqual(fields(self.P.PutMessageRequest.FromString(sent[0].payload)),
                                     fields(self.P.PutMessageRequest.FromString(usual.payload)))

    def test_reply_in_thread_false_with_markdown_and_plain_fallback_omits_thread_flag(self):
        from larkx_persona.real import RealBackend
        from larkx.proto import lark_all_pb2 as L
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.send_msg = mock.Mock(side_effect=AssertionError("send_msg must not be used when reply_in_thread is False"))
        backend._client.is_thread_chat = mock.Mock(side_effect=AssertionError("is_thread_chat is unnecessary when reply_in_thread is False"))
        sent = []
        rejected_pkt = self.P.Packet(status=1, payload=b"").SerializeToString()
        ok_resp = self.P.PutMessageResponse()
        ok_resp.message.id = "9005"
        ok_pkt = self.P.Packet(status=0, payload=ok_resp.SerializeToString()).SerializeToString()
        # Reject POST MARKDOWN(49) and inline TEXT(4) fallback so the final plain fallback runs too.
        replies = iter([rejected_pkt, rejected_pkt, ok_pkt])
        backend._client._gateway_post = lambda packet: sent.append(packet) or next(replies)

        self.assertEqual(backend.send("6001", "**bold** answer", "9001", reply_in_thread=False), "9005")
        self.assertEqual(len(sent), 3)
        for pkt in sent:
            full = L.messages.PutMessageRequest()
            full.ParseFromString(pkt.payload)
            self.assertEqual((full.chatId, full.rootId, full.parentId), ("6001", "9001", "9001"))
            self.assertFalse(full.isReplyInThread)
            self.assertFalse(full.HasField("isReplyInThread"))
        first = L.messages.PutMessageRequest()
        first.ParseFromString(sent[0].payload)
        self.assertEqual(first.type, 2)
        last = L.messages.PutMessageRequest()
        last.ParseFromString(sent[-1].payload)
        self.assertEqual(last.type, 4)
        self.assertEqual(last.content.richText.innerText, "**bold** answer")

    def test_chat_members_parses_humans_bots_nicknames_and_pagination(self):
        from larkx_persona.real import RealBackend
        from larkx.proto import gateway
        cmd, req_cls, resp_cls = gateway.resolve_cmd("chats.PullChatChattersRequest")
        self.assertEqual(cmd, 44)
        self.assertIsNotNone(req_cls)
        self.assertIsNotNone(resp_cls)

        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = mock_client = unittest.mock.Mock()
        mock_client.api.side_effect = [
            {
                "chatters": {
                    "7001": {"id": "7001", "name": "Alice", "type": 1},
                    "7002": {"id": "7002", "name": "Bot One", "type": "BOT"},
                    "bad": {"id": "not-numeric", "name": "Ignored", "type": 1},
                },
                "groupNicknames": {"7001": "Alice (Group)"},
                "nextCursor": 100,
            },
            {
                "chatters": {
                    "7003": {"id": "7003", "enUsName": "Bot Two", "type": 1, "botConfig": {"appId": "cli_1"}},
                },
                "nextCursor": 0,
            },
        ]
        members = backend.chat_members("6001", limit=50)
        self.assertEqual(
            members,
            [
                {"id": "7001", "name": "Alice (Group)", "real_name": "Alice", "kind": "user"},
                {"id": "7002", "name": "Bot One", "real_name": "Bot One", "kind": "bot"},
                {"id": "7003", "name": "Bot Two", "real_name": "Bot Two", "kind": "bot"},
            ],
        )
        self.assertEqual(mock_client.api.call_count, 2)
        self.assertEqual(mock_client.api.call_args_list[0].args[0], "chats.PullChatChattersRequest")
        self.assertEqual(mock_client.api.call_args_list[1].args[1]["cursor"], 100)

    def media_backend(self):
        from larkx.region import get_region
        from larkx_persona.real import RealBackend
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._auth = mock.Mock(region=get_region("feishu"), cookies={"session": "example"})
        return backend

    @staticmethod
    def answer(body, status=200):
        return mock.Mock(status_code=status, content=body)

    def test_a_picture_uploads_to_the_regions_file_host_as_the_web_client_does(self):
        from larkx.proto import lark_all_pb2 as L
        backend = self.media_backend()
        item = {"kind": "image", "name": "shot.png", "data": b"\x89PNG example", "mime": "image/png"}
        with mock.patch("requests.post", return_value=self.answer(L.pan.PutFileResponse(key="img_v3_example").SerializeToString())) as post:
            self.assertEqual(backend.upload(item), {"kind": "image", "key": "img_v3_example"})
        url = post.call_args.args[0]
        self.assertEqual(url, backend._auth.region.file_host + "/api/image")
        self.assertTrue(url.startswith("https://") and url.split("/")[2].endswith(".feishu.cn"))
        kwargs = post.call_args.kwargs
        self.assertEqual(kwargs["files"], {"image": ("shot.png", b"\x89PNG example", "image/png")})
        self.assertEqual(kwargs["cookies"], {"session": "example"})
        self.assertFalse(kwargs["allow_redirects"])
        self.assertEqual(kwargs["headers"]["origin"], backend._auth.region.web_origin)

    def test_a_file_uploads_in_parts_checked_by_crc32(self):
        import zlib
        from larkx.proto import lark_all_pb2 as L
        from larkx_persona import real
        pan = L.pan
        backend = self.media_backend()
        data = b"0123456789"
        item = {"kind": "file", "name": "report.pdf", "data": data, "mime": "application/pdf"}
        parts = [data[0:4], data[4:8], data[8:10]]
        answers = [self.answer(pan.CreateFileUploadResponse(uploadId="file_v3_example").SerializeToString())]
        answers += [self.answer(pan.UploadFilePartResponse(partId=i, crc32=zlib.crc32(p)).SerializeToString()) for i, p in enumerate(parts, 1)]
        answers.append(self.answer(pan.CompleteFileUploadResponse(code=0).SerializeToString()))
        with mock.patch.object(real, "UPLOAD_PART", 4), mock.patch("requests.post", side_effect=answers) as post:
            self.assertEqual(backend.upload(item), {"kind": "file", "key": "file_v3_example", "name": "report.pdf",
                                                    "size": 10, "mime": "application/pdf"})
        calls = post.call_args_list
        host = backend._auth.region.file_host
        self.assertEqual([c.args[0] for c in calls], [host + "/upload/create"] + [host + "/upload/part"] * 3 + [host + "/upload/complete"])
        created = pan.CreateFileUploadRequest.FromString(calls[0].kwargs["data"])
        self.assertEqual((created.fileType, created.fileName, created.fileSize), (1, "report.pdf", 10))
        for i, (c, p) in enumerate(zip(calls[1:4], parts), 1):
            self.assertEqual(c.kwargs["params"], {"upload_id": "file_v3_example", "part_id": i})
            self.assertEqual(c.kwargs["data"], p)
            self.assertEqual(c.kwargs["headers"]["content-type"], "application/octet-stream")
        complete = pan.CompleteFileUploadRequest.FromString(calls[4].kwargs["data"])
        self.assertEqual((complete.uploadId, complete.fileName, complete.mime), ("file_v3_example", "report.pdf", "application/pdf"))
        self.assertEqual(dict(complete.partToCrc32), {i: zlib.crc32(p) for i, p in enumerate(parts, 1)})

    def test_an_upload_that_fails_says_where_without_content_or_address(self):
        import requests
        from larkx.proto import lark_all_pb2 as L
        from larkx_persona.real import UploadError
        pan = L.pan
        backend = self.media_backend()
        image = {"kind": "image", "name": "a.png", "data": b"png", "mime": "image/png"}
        file = {"kind": "file", "name": "a.txt", "data": b"abc", "mime": "text/plain"}
        created = self.answer(pan.CreateFileUploadResponse(uploadId="file_v3_example").SerializeToString())
        cases = [
            (image, [self.answer(b"", 500)], "上传图片失败：HTTP 500"),
            (image, [requests.ConnectionError("https://secret.example/")], "上传图片失败：ConnectionError"),
            (image, [self.answer(pan.PutFileResponse().SerializeToString())], "没有返回图片 key"),
            (image, [self.answer(b"\xff\xff\xff")], "看不懂"),
            (file, [self.answer(pan.CreateFileUploadResponse(uploadId="../x").SerializeToString())], "没有返回 uploadId"),
            (file, [created, self.answer(pan.UploadFilePartResponse(partId=1, crc32=1).SerializeToString())], "校验和不一致"),
            (file, [created, self.answer(b"", 302)], "上传第 1 块失败：HTTP 302"),
        ]
        for item, answers, words in cases:
            with self.subTest(words=words), mock.patch("requests.post", side_effect=answers):
                with self.assertRaises(UploadError) as e:
                    backend.upload(item)
                self.assertIn(words, str(e.exception))
                self.assertNotIn("secret.example", str(e.exception))
        import zlib
        bad_finish = [created, self.answer(pan.UploadFilePartResponse(partId=1, crc32=zlib.crc32(b"abc")).SerializeToString()),
                      self.answer(pan.CompleteFileUploadResponse(code=1).SerializeToString())]
        with mock.patch("requests.post", side_effect=bad_finish), self.assertRaises(UploadError) as e:
            backend.upload(file)
        self.assertIn("完成上传失败：code=1", str(e.exception))

    def sent_media(self, uploaded, root=None, thread_chat=False, message_id="m_media"):
        from larkx.proto import lark_all_pb2 as L
        backend = self.media_backend()
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = lambda chat: thread_chat
        sent = []
        response = self.P.Packet()
        reply = self.P.PutMessageResponse()
        reply.message.id = message_id
        response.payload = reply.SerializeToString()
        backend._client._gateway_post = lambda packet: sent.append(packet) or response.SerializeToString()
        result = backend.send_media("6001", uploaded, root)
        self.assertEqual(sent[0].cmd, 5)
        return result, L.messages.PutMessageRequest.FromString(sent[0].payload)

    def test_rendered_post_and_image_use_native_message_packets(self):
        from larkx.proto import lark_all_pb2 as L
        backend = self.media_backend()
        reply = self.P.PutMessageResponse()
        reply.message.id = "confirmed"
        backend._client = mock.Mock()
        backend._client.is_thread_chat.return_value = False
        gateway = backend._client._gateway_post
        gateway.return_value = self.P.Packet(payload=reply.SerializeToString()).SerializeToString()
        post = {"title": "Report", "content": [
            [{"tag": "text", "text": "First", "style": ["bold"]}],
            [{"tag": "a", "text": "More", "href": "https://example.org"}],
        ]}
        self.assertEqual(backend.send_post("6001", post, "root"), "confirmed")
        req = L.messages.PutMessageRequest.FromString(gateway.call_args.args[0].payload)
        self.assertEqual((req.type, req.content.title, req.rootId, req.isReplyInThread), (2, "Report", "root", True))
        rich = req.content.richText
        self.assertEqual(rich.innerText, "First\nMore")
        elements = rich.elements.dictionary
        first, second = [elements[key] for key in rich.elementIds]
        self.assertEqual(elements[first.childIds[0]].style["fontWeight"], "bold")
        anchor = L.entities.RichTextElement.AnchorProperty.FromString(elements[second.childIds[0]].property)
        self.assertEqual(anchor.href, "https://example.org")
        with mock.patch.object(backend, "upload", return_value={"kind": "image", "key": "picture"}):
            self.assertEqual(backend.send_image("6001", {"kind": "image"}, "root", False), "confirmed")
        req = L.messages.PutMessageRequest.FromString(gateway.call_args.args[0].payload)
        self.assertEqual((req.type, req.content.imageKey, req.parentId, req.isReplyInThread), (5, "picture", "root", False))
        post["content"][1][0]["href"] = "file:///invalid"
        with self.assertRaises(SendPreparationError):
            backend.send_post("6001", post, "root")
        post["content"][1][0]["href"] = 1
        with self.assertRaises(SendPreparationError):
            backend.send_post("6001", post, "root")
        with mock.patch.object(backend, "upload", side_effect=TimeoutError), self.assertRaises(SendPreparationError):
            backend.send_image("6001", {"kind": "image"}, "root")
        self.assertEqual(gateway.call_count, 2)

    def test_post_echo_texts_match_decoded_send_post_wire_output(self):
        from larkx.proto import lark_all_pb2 as L
        from larkx_persona.connector import _post_echo_texts
        from larkx_persona.real import _linked

        backend = self.media_backend()
        reply = self.P.PutMessageResponse()
        reply.message.id = "confirmed"
        backend._client = mock.Mock()
        backend._client.is_thread_chat.return_value = False
        gateway = backend._client._gateway_post
        gateway.return_value = self.P.Packet(payload=reply.SerializeToString()).SerializeToString()

        posts = [
            {
                "title": "Forecast",
                "content": [
                    [{"tag": "text", "text": "/weather"}, {"tag": "a", "text": "details", "href": "https://example.com"},
                     {"tag": "text", "text": "now"}],
                    [{"tag": "badge", "text": "Base", "tone": "green"}, {"tag": "text", "text": " 80%", "style": ["bold"]}],
                    {"tag": "quote", "content": [{"tag": "text", "text": "quoted"}]},
                    {"tag": "markdown", "text": "**bold**"},
                    [{"tag": "text", "text": "after-md"}],
                ],
            },
            {
                "title": "",
                "content": [
                    [{"tag": "text", "text": "line1"}],
                    [{"tag": "text", "text": "line2"}],
                ],
            },
        ]
        for post in posts:
            with self.subTest(title=post["title"]):
                self.assertEqual(backend.send_post("6001", post, "root"), "confirmed")
                req = L.messages.PutMessageRequest.FromString(gateway.call_args.args[0].payload)
                rich = req.content.richText
                rich_dict = {
                    "elementIds": list(rich.elementIds),
                    "elements": {
                        "dictionary": {
                            eid: {"tag": el.tag, "property": el.property, "childIds": list(el.childIds)}
                            for eid, el in rich.elements.dictionary.items()
                        }
                    },
                }
                decoded, _ = _linked(rich_dict, always=True)
                candidates = _post_echo_texts(post)
                self.assertIn(decoded.rstrip(), candidates)
                self.assertIn(("[富文本] %s\n%s" % (post["title"], decoded)).rstrip(), candidates)

    def test_a_picture_message_carries_its_key_as_image_key_and_crypto_token(self):
        result, req = self.sent_media({"kind": "image", "key": "img_v3_example"})
        self.assertEqual(result, "m_media")
        self.assertEqual((req.type, req.chatId, req.content.imageKey, req.content.cryptoToken), (5, "6001", "img_v3_example", "img_v3_example"))
        self.assertTrue(req.isNotified)
        self.assertFalse(req.rootId or req.isReplyInThread)

    def test_a_file_message_carries_its_key_name_size_and_type(self):
        result, req = self.sent_media({"kind": "file", "key": "file_v3_example", "name": "report.pdf", "size": 10, "mime": "application/pdf"})
        self.assertEqual(result, "m_media")
        content = req.content
        self.assertEqual((req.type, content.fileKey, content.fileName, content.fileSize, content.fileMime),
                         (3, "file_v3_example", "report.pdf", 10, "application/pdf"))
        _, req = self.sent_media({"kind": "file", "key": "file_v3_example", "name": "blob", "size": 1, "mime": ""})
        self.assertFalse(req.content.HasField("fileMime"))

    def test_media_goes_into_a_topic_and_a_refused_one_is_not_sent(self):
        _, req = self.sent_media({"kind": "image", "key": "img_v3_example"}, root="m_root")
        self.assertEqual((req.rootId, req.parentId, req.isReplyInThread), ("m_root", "m_root", True))
        self.assertFalse(req.HasField("isThreadGroupTopic"))
        _, req = self.sent_media({"kind": "image", "key": "img_v3_example"}, root="m_root", thread_chat=True)
        self.assertEqual((req.rootId, req.isReplyInThread), ("m_root", False))
        self.assertFalse(req.HasField("isThreadGroupTopic"))
        # Starting a new topic in a topic group with a picture or file sets isThreadGroupTopic=True.
        for item in (
            {"kind": "image", "key": "img_v3_example"},
            {"kind": "file", "key": "file_v3_example", "name": "report.pdf", "size": 10, "mime": "application/pdf"},
        ):
            with self.subTest(kind=item["kind"]):
                _, req = self.sent_media(item, root=None, thread_chat=True)
                self.assertTrue(req.HasField("isThreadGroupTopic") and req.isThreadGroupTopic)
                self.assertFalse(req.HasField("isReplyInThread"))
                self.assertEqual((req.rootId, req.parentId), ("", ""))
        # Regular chat without root leaves isThreadGroupTopic unset.
        _, req = self.sent_media({"kind": "image", "key": "img_v3_example"}, root=None, thread_chat=False)
        self.assertFalse(req.HasField("isThreadGroupTopic"))
        # Negative message id is an explicit rejection; empty id with status=0 stays uncertain (None).
        with self.assertRaises(SendRejectedError):
            self.sent_media({"kind": "image", "key": "img_v3_example"}, message_id="-1")
        result, _ = self.sent_media({"kind": "image", "key": "img_v3_example"}, message_id="")
        self.assertIsNone(result)

        # Non-zero Packet.status and HTTP 4xx raise SendRejectedError; HTTP 5xx stays uncertain (None).
        from larkx.proto import lark_all_pb2 as L
        class HttpErr(Exception):
            def __init__(self, code, content=b""):
                self.response = mock.Mock(status_code=code, content=content)

        backend = self.media_backend()
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = lambda chat: False
        err_pkt = self.P.Packet(
            status=1,
            payload=L.errors.LarkError(code=230002, message="media refused").SerializeToString(),
        ).SerializeToString()
        backend._client._gateway_post = lambda packet: err_pkt
        with self.assertRaises(SendRejectedError) as ctx:
            backend.send_media("6001", {"kind": "image", "key": "img_v3_example"}, None)
        self.assertEqual((ctx.exception.code, ctx.exception.err_msg), (230002, "media refused"))
        backend._client._gateway_post = mock.Mock(side_effect=HttpErr(403, b'{"code": 4031, "msg": "forbidden"}'))
        with self.assertRaises(SendRejectedError) as ctx:
            backend.send_media("6001", {"kind": "image", "key": "img_v3_example"}, None)
        self.assertEqual((ctx.exception.code, ctx.exception.err_msg), (4031, "forbidden"))
        backend._client._gateway_post = mock.Mock(side_effect=HttpErr(502, b""))
        self.assertIsNone(backend.send_media("6001", {"kind": "image", "key": "img_v3_example"}, None))

    def test_credentials_go_through_the_hub_and_never_a_file(self):
        from larkx_persona.real import RealBackend
        saved = []
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._lark = self.larkx
        backend.on_credentials(saved.append)
        creds = {"region": "feishu", "cookies": {"session": "s"}, "device_id": "d", "app_key": "a", "user_id": "u", "csrf_token": "c", "web_app_id": "w"}
        backend._auth = backend._hub_auth(creds)
        self.assertEqual(backend._auth.cookies, {"session": "s"})
        self.assertEqual(backend._auth.user_id, "u")
        backend._auth.save()
        self.assertEqual(saved[0]["cookies"], {"session": "s"})
        self.assertEqual(saved[0]["user_id"], "u")
        self.assertFalse(os.path.exists(os.path.join(self.home.name, "credentials.json")))

    def test_v050_v060_gateway_payloads_strict_protobuf_roundtrip(self):
        """Every gateway request added in 0.5.0–0.6.0 parses with ignore_unknown_fields=False against pinned lark_all_pb2."""
        from google.protobuf import json_format
        from larkx.proto import gateway, lark_all_pb2 as L
        from larkx_persona import feed

        payloads = [
            ("feed.PullFeedCardsRequest", {"type": 1, "pullType": 1, "count": 100, "withMessageEntity": True}),
            ("feed.PullFeedCardsRequest", {"type": 1, "pullType": 2, "count": 50, "parentCardId": 77, "withMessageEntity": True}),
            ("feed.PullFeedCardsByIdsRequest", {"cardIds": ["100", "200"]}),
            ("chats.PullChatsByIdsRequest", {"chatIds": ["100"]}),
            ("messages.PullMessagesByPositionsRequest", {"chatId": "100", "positions": [1, 2, 3]}),
            ("usearch.UniversalSearchRequest",
             feed.build_message_search_request("deploy", chat="100", sender="200", at_user="300", since=100, until=200, limit=15)),
            ("usearch.UniversalSearchRequest",
             feed.build_doc_search_request("design", owner="200", chat="100", only_title=True, limit=10)),
            ("messages.DeleteMessageRequest", {"id": "99999"}),
            ("messages.PullMessageReadStateRequest", {"pairs": [{"chatId": "100", "messageId": "99999"}], "needUsers": True}),
            ("thread.PullThreadsByIDsRequest", {"threadIds": ["888"], "lastMessageCount": 10}),
            ("thread.PullThreadsByIDsRequest", {"threadIds": ["888", "889"], "lastMessageCount": 0}),
            ("docs.PullDocByURLsRequest", {"urls": ["https://example.feishu.cn/docx/doxcnExample1"]}),
            ("thread.PullThreadMessagesByPositionsRequest",
             {"threadId": "888", "channelId": "100", "channelType": 1, "positions": [1, 2], "onlyVisibleMessages": True}),
        ]
        for req_name, data in payloads:
            with self.subTest(req_name=req_name):
                cmd, req_cls, _ = gateway.resolve_cmd(req_name)
                msg = req_cls()
                json_format.ParseDict(data, msg, ignore_unknown_fields=False)
                self.assertGreater(cmd, 0)
                self.assertGreater(len(msg.SerializeToString()), 0)

        # Verify EditMessageRequest packet built by RealBackend.edit_message parses cleanly
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = mock.Mock()
        captured = []
        ok_pkt = self.P.Packet(status=0, payload=b"").SerializeToString()
        def capture(packet):
            captured.append(packet)
            return ok_pkt
        backend._client._gateway_post = capture
        self.assertTrue(backend.edit_message("100", "70001", "**updated** text"))
        self.assertEqual(len(captured), 1)
        self.assertEqual(captured[0].cmd, 900010)
        edit_req = L.messages.EditMessageRequest()
        edit_req.ParseFromString(captured[0].payload)
        self.assertEqual(edit_req.msgId, 70001)
        self.assertEqual(edit_req.type, 2)
        self.assertGreater(len(edit_req.content.richText.markdownIds), 0)

    def ws_backend(self):
        backend = RealBackend(ROOT, self.home.name, "test")
        backend._auth = mock.Mock(user_id="7001")
        backend._extract_key = self.media.extract_resource_key
        backend._lark = self.larkx
        return backend

    def ws_handle(self, backend, raw, client, delivered=None):
        delivered = [] if delivered is None else delivered

        async def received(message):
            delivered.append(message)

        asyncio.run(backend._handle_ws_raw(raw, object(), client, received, self.P, self.full_lark))
        return delivered

    def ws_frame(self, packet, encoding="gzip"):
        frame = self.P.Frame()
        frame.payloadType = "pb"
        if encoding not in (None, "gzip-magic"):
            frame.payloadEncoding = encoding
        raw = packet.SerializeToString()
        if encoding in ("gzip", "gzip-magic"):
            frame.payload = gzip.compress(raw)
        elif encoding in ("deflate", "zlib"):
            frame.payload = zlib.compress(raw)
        else:
            frame.payload = raw
        return frame.SerializeToString()

    def ws_packet(self, cmd, payload, sid=None):
        packet = self.P.Packet()
        packet.cmd = cmd
        packet.payload = payload
        if sid is not None:
            packet.sid = sid
        return packet

    def ws_message(self, msg_id, text, *, chat_id="6001", chat_type=2, position=1, from_id="7002", from_type=1):
        message = self.P.entities.Message()
        message.id, message.fromId, message.chatId = msg_id, from_id, chat_id
        message.type, message.chatType = 4, chat_type
        message.createTime, message.position, message.fromType = 1793000000, position, from_type
        message.content = self.text(text)
        return message

    def ws_full_message(self, msg_id, text, *, chat_id="6001", chat_type=2, position=1, from_id="7002", from_type=1):
        message = self.full_lark.entities.Message()
        message.id, message.fromId, message.chatId = msg_id, from_id, chat_id
        message.type, message.chatType = 4, chat_type
        message.createTime, message.position, message.fromType = 1793000000, position, from_type
        message.content = self.text(text)
        return message

    def test_ws_gzip_push_messages_wire_decode_ack_and_metadata(self):
        backend = self.ws_backend()
        push = self.P.PushMessagesRequest()
        message = self.ws_message("m1", "/ai hello")
        message.isRemoved = True
        message.isNoTraceRemoved = True
        message.atOutChatterIds.append("all")
        push.messages["k1"].CopyFrom(message)
        push.messagesAtMe["m1"] = True
        packet = self.ws_packet(6, push.SerializeToString(), sid="sid-6")
        frame = self.ws_frame(packet, "gzip")
        client = _WsClient()
        delivered = self.ws_handle(backend, frame, client)
        self.assertEqual(client.acks, ["sid-6"])
        self.assertEqual(len(delivered), 1)
        got = delivered[0]
        self.assertEqual((got["id"], got["text"], got["sender_type"]), ("m1", "/ai hello", "user"))
        self.assertTrue(got["at_me"])
        self.assertTrue(got["at_all"])
        self.assertTrue(got["recalled"])
        self.assertTrue(got["deleted"])

        # lark_all's extended Message fields (atUserIdList, createTimeMs, fromType, topic root) over the wire.
        thread_push = self.full_lark.messages.PushMessagesRequest()
        thread = thread_push.messages["k2"]
        thread.id, thread.fromId, thread.chatId = "m2", "7003", "6002"
        thread.type, thread.chatType, thread.fromType = 4, 2, 2
        thread.createTime, thread.createTimeMs, thread.position = 123, 1793000002000, 5
        thread.atUserIdList.append(7001)
        thread.isRemoved = True
        thread.isNoTraceRemoved = True
        thread.content = self.text("thread root")
        packet2 = self.ws_packet(6, thread_push.SerializeToString())
        client2 = _WsClient(thread_chats={"6002": True})
        delivered2 = self.ws_handle(backend, self.ws_frame(packet2, "gzip-magic"), client2)
        got2 = delivered2[0]
        self.assertEqual((got2["id"], got2["sender_type"]), ("m2", "bot"))
        self.assertTrue(got2["at_me"])
        self.assertAlmostEqual(got2["at"], 1793000002.0)
        self.assertTrue(got2["in_topic"])
        self.assertEqual((got2["root"], got2["topic_id"]), ("m2", "m2"))
        self.assertEqual(client2.acks, [])

    def test_ws_gzip_post_rich_text_roundtrip_with_real_decoders(self):
        P = self.P
        content = P.PostContent(title="周报")
        rich = content.richText
        long_text = "这是一段很长的发布检查说明。" * 150
        rich.elementIds.extend(["p0", "p1", "code", "quote", "md"])
        rich.elements.dictionary["p0"].tag = 3
        rich.elements.dictionary["p0"].property = P.TextProperty(content="/ai 检查发布状态").SerializeToString()
        rich.elements.dictionary["p1"].tag = 3
        rich.elements.dictionary["p1"].property = P.TextProperty(content=long_text).SerializeToString()
        rich.elements.dictionary["code"].tag = 31
        rich.elements.dictionary["code"].property = P.TextProperty(content="def check():\n    return 'ok'").SerializeToString()
        rich.elements.dictionary["quote"].tag = 29
        rich.elements.dictionary["quote"].property = P.TextProperty(content="引用块内容").SerializeToString()
        rich.elements.dictionary["md"].tag = 49
        rich.elements.dictionary["md"].property = self.full_lark.entities.RichTextElement.MarkdownProperty(
            content="**重点**").SerializeToString()
        message = self.P.entities.Message()
        message.id, message.fromId, message.chatId = "m_post", "7002", "6001"
        message.type, message.chatType, message.position = 2, 2, 1
        message.createTime = 1793000000
        message.content = content.SerializeToString()
        push = self.P.PushMessagesRequest()
        push.messages["k"].CopyFrom(message)
        delivered = self.ws_handle(
            self.ws_backend(), self.ws_frame(self.ws_packet(6, push.SerializeToString())), _WsClient())
        got = delivered[0]
        self.assertEqual((got["id"], got["type"]), ("m_post", "POST"))
        self.assertGreater(len(got["text"]), 2000)
        self.assertTrue(got["text"].startswith("[富文本] 周报\n/ai 检查发布状态"))
        self.assertIn("```", got["markdown"])
        self.assertIn("> 引用块内容", got["markdown"])

    def test_ws_frame_encodings_with_real_frame(self):
        backend = self.ws_backend()
        push = self.P.PushMessagesRequest()
        push.messages["k"].CopyFrom(self.ws_message("m-enc", "encoded"))
        packet = self.ws_packet(6, push.SerializeToString())
        for encoding in ("gzip", "gzip-magic", "deflate", "zlib", "pb", "identity"):
            with self.subTest(encoding=encoding):
                delivered = self.ws_handle(backend, self.ws_frame(packet, encoding), _WsClient())
                self.assertEqual([m["id"] for m in delivered], ["m-enc"])
        json_frame = self.P.Frame()
        json_frame.payloadEncoding = "json"
        json_frame.payload = b'{"sid": "no-ack", "cmd": 6}'
        client = _WsClient()
        self.assertEqual(self.ws_handle(backend, json_frame.SerializeToString(), client), [])
        self.assertEqual(client.acks, [])

        for payload_type, payload_encoding in (("json", "utf8"), ("json", ""), (" JSON ", "br"), ("json", None)):
            with self.subTest(payload_type=payload_type, payload_encoding=payload_encoding):
                typed = self.P.Frame()
                typed.payloadType = payload_type
                if payload_encoding is not None:
                    typed.payloadEncoding = payload_encoding
                typed.payload = b'{"type": "pong", "sid": "no-ack"}'
                client = _WsClient()
                stderr = io.StringIO()
                with contextlib.redirect_stderr(stderr):
                    handled = self.ws_handle(backend, typed.SerializeToString(), client)
                self.assertEqual(handled, [])
                self.assertEqual(client.acks, [])
                self.assertEqual(stderr.getvalue(), "")
                good = self.ws_frame(packet, "gzip")
                self.assertEqual([m["id"] for m in self.ws_handle(backend, good, client)], ["m-enc"])
                self.assertEqual(stderr.getvalue(), "")

    def test_ws_topic_group_zero_root_id_wire_format(self):
        backend = self.ws_backend()
        live_push = self.P.PushMessagesRequest()
        root = live_push.messages["k1"]
        root.id, root.fromId, root.chatId = "m_root", "7002", "6002"
        root.type, root.chatType, root.position = 4, 2, 1
        root.createTime, root.content = 1793000000, self.text("topic root")
        root.rootId = "0"
        client = _WsClient(thread_chats={"6002": True})
        delivered = self.ws_handle(backend, self.ws_frame(self.ws_packet(6, live_push.SerializeToString())), client)
        self.assertEqual(client.thread_queries, ["6002"])
        self.assertEqual(len(delivered), 1)
        self.assertTrue(delivered[0]["in_topic"])
        self.assertEqual((delivered[0]["root"], delivered[0]["topic_id"]), ("m_root", "m_root"))

        plain_push = self.P.PushMessagesRequest()
        plain = plain_push.messages["k2"]
        plain.id, plain.fromId, plain.chatId = "m_plain", "7002", "6002"
        plain.type, plain.chatType, plain.position = 4, 2, 1
        plain.createTime, plain.content = 1793000000, self.text("plain group")
        plain.rootId = "0"
        plain_client = _WsClient(thread_chats={"6002": False})
        plain_delivered = self.ws_handle(
            backend, self.ws_frame(self.ws_packet(6, plain_push.SerializeToString())), plain_client)
        self.assertEqual(plain_client.thread_queries, ["6002"])
        self.assertFalse(plain_delivered[0]["in_topic"])
        self.assertEqual(plain_delivered[0]["root"], "")

        real_root_push = self.P.PushMessagesRequest()
        reply = real_root_push.messages["k3"]
        reply.id, reply.fromId, reply.chatId = "m_reply", "7002", "6002"
        reply.type, reply.chatType, reply.position = 4, 2, -1
        reply.createTime, reply.content = 1793000000, self.text("reply")
        reply.rootId, reply.threadId = "r_real", "0"
        root_client = _WsClient(thread_chats={"6002": True})
        root_delivered = self.ws_handle(
            backend, self.ws_frame(self.ws_packet(6, real_root_push.SerializeToString())), root_client)
        self.assertEqual(root_client.thread_queries, [])
        self.assertEqual((root_delivered[0]["root"], root_delivered[0]["topic_id"]), ("r_real", "r_real"))

    def test_ws_cmd134_batch_copy_zero_root_id_wire_format(self):
        from protobuf_to_dict import protobuf_to_dict
        backend = self.ws_backend()
        batch = self.full_lark.messages.PushBatchCopyMessages()
        batch.messageIds.extend([101, 102])
        last = batch.lastMessage
        last.id, last.fromId, last.chatId = "102", "7002", "6002"
        last.type, last.chatType, last.position = 4, 2, 30
        last.createTime, last.content = 1793000010, self.text("last root")
        last.rootId = "0"
        response = self.full_lark.messages.PullMessagesByIdsResponse()
        first = response.messages["101"]
        first.id, first.fromId, first.chatId = "101", "7002", "6002"
        first.type, first.chatType, first.position, first.createTime = 4, 2, 10, 1793000001
        first.content = self.text("pulled root")
        first.rootId = "0"
        client = _WsClient(
            {"messages.PullMessagesByIdsRequest": protobuf_to_dict(response)},
            thread_chats={"6002": True},
        )
        delivered = self.ws_handle(backend, self.ws_frame(self.ws_packet(134, batch.SerializeToString())), client)
        self.assertEqual(client.thread_queries, ["6002", "6002"])
        self.assertEqual([m["id"] for m in delivered], ["101", "102"])
        for message in delivered:
            self.assertTrue(message["in_topic"])
            self.assertEqual((message["root"], message["topic_id"]), (message["id"], message["id"]))

    def test_ws_cmd6000_pull_packets_by_sids_wire_format(self):
        from protobuf_to_dict import protobuf_to_dict
        backend = self.ws_backend()
        inner = self.full_lark.improto.Packet(sid="2")
        inner.compactedSids.extend([3, 2, 1, 1])
        response = self.full_lark.improto.PullPacketsBySidsResponse()
        for sid, msg_id in (("1", "m-sid-1"), ("2", "m-sid-2"), ("3", "m-sid-3")):
            push = self.full_lark.messages.PushMessagesRequest()
            push.messages["k"].CopyFrom(self.ws_full_message(msg_id, "from " + sid))
            response.packets[sid].sid = sid
            response.packets[sid].cmd = 6
            response.packets[sid].payload = push.SerializeToString()
        client = _WsClient({"improto.PullPacketsBySidsRequest": protobuf_to_dict(response)})
        delivered = self.ws_handle(
            backend,
            self.ws_frame(self.ws_packet(6000, inner.SerializeToString(), sid="outer")),
            client,
        )
        self.assertEqual(client.acks, ["outer"])
        self.assertEqual(client.calls, [("improto.PullPacketsBySidsRequest", {"sids": ["2", "3", "1"]})])
        self.assertEqual([m["id"] for m in delivered], ["m-sid-2", "m-sid-3", "m-sid-1"])

    def ws_reactions(self, backend, raw, client=None):
        """The reactions one frame hands on, and the messages it hands on."""
        reactions, messages = [], []

        async def received(message):
            messages.append(message)

        async def reacted(event):
            reactions.append(event)

        asyncio.run(backend._handle_ws_raw(
            raw, object(), client or _WsClient({}), received, self.P, self.full_lark, reacted))
        return reactions, messages

    def reaction_push(self):
        """Two people have VRHeadset on m1, the owner has Typing on m1, and another user/bot has OK and Typing on m2."""
        push = self.full_lark.reactions.PushReactions()
        for mid, key, users in (("m1", "VRHeadset", {"7002": 1793000001, "7001": 1793000005}),
                                ("m2", "OK", {"7002": 1793000002}), ("m1", "Typing", {"7001": 1793000003}),
                                ("m2", "Typing", {"7002": 1793000004})):
            item = push.messageReactions.add(messageId=mid)
            reaction = item.reactions.add(type=key, count=len(users))
            for user, at in users.items():
                reaction.userIds.append(user)
                reaction.nanoUpdateTimes[user] = at * 10 ** 9
        return push

    def reaction_status(self, user, cancelled=False, key="VRHeadset"):
        push = self.full_lark.reactions.PushReactionStatus()
        push.userReactionStatus.add(userId=user, messageId="m1", reactionType=key, isCancelled=cancelled,
                                    nanoUpdateTime=1793000005 * 10 ** 9)
        return push

    def test_ws_reaction_pushes_hand_on_only_the_users_own(self):
        mine = [{"message": "m1", "key": "VRHeadset", "at": 1793000005.0, "user": "7001"}]
        mine_push = mine + [{"message": "m1", "key": "Typing", "at": 1793000003.0, "user": "7001"}]
        mine_typing = [{"message": "m1", "key": "Typing", "at": 1793000005.0, "user": "7001"}]
        backend = self.ws_backend()
        for cmd, push, expected in ((27, self.reaction_push(), mine_push), (137, self.reaction_status("7001"), mine),
                                    (137, self.reaction_status("7001", key="Typing"), mine_typing),
                                    (137, self.reaction_status("7002"), []),
                                    (137, self.reaction_status("7002", key="Typing"), []),
                                    (137, self.reaction_status("7001", cancelled=True), [])):
            with self.subTest(cmd=cmd, expected=len(expected)):
                client = _WsClient({})
                raw = self.ws_frame(self.ws_packet(cmd, push.SerializeToString(), sid="s1"))
                self.assertEqual(self.ws_reactions(backend, raw, client), (expected, []))
                self.assertEqual(client.acks, ["s1"])

    def test_ws_reaction_pushes_are_skipped_undecoded_without_a_listener(self):
        backend = self.ws_backend()
        with mock.patch.object(backend, "_handle_push_reactions") as decode:
            raw = self.ws_frame(self.ws_packet(27, self.reaction_push().SerializeToString()))
            self.assertEqual(self.ws_handle(backend, raw, _WsClient({})), [])
        decode.assert_not_called()

    def test_ws_reactions_compacted_into_cmd6000_are_handed_on(self):
        from protobuf_to_dict import protobuf_to_dict
        response = self.full_lark.improto.PullPacketsBySidsResponse()
        for sid, cmd, payload in (("1", 27, self.reaction_push()), ("2", 137, self.reaction_status("7002"))):
            response.packets[sid].sid, response.packets[sid].cmd = sid, cmd
            response.packets[sid].payload = payload.SerializeToString()
        inner = self.full_lark.improto.Packet(sid="1")
        inner.compactedSids.append(2)
        raw = self.ws_frame(self.ws_packet(6000, inner.SerializeToString(), sid="outer"))
        client = _WsClient({"improto.PullPacketsBySidsRequest": protobuf_to_dict(response)})
        reactions, messages = self.ws_reactions(self.ws_backend(), raw, client)
        self.assertEqual(reactions, [
            {"message": "m1", "key": "VRHeadset", "at": 1793000005.0, "user": "7001"},
            {"message": "m1", "key": "Typing", "at": 1793000003.0, "user": "7001"},
        ])
        self.assertEqual(messages, [])

    def test_pulled_reactions_carry_the_users_own_time(self):
        from protobuf_to_dict import protobuf_to_dict
        response = self.full_lark.reactions.PullReactionsResponse()
        response.messageReactions.extend(self.reaction_push().messageReactions)
        backend = self.ws_backend()
        backend._client = _WsClient({"reactions.PullReactionsRequest": protobuf_to_dict(response)})
        self.assertEqual(backend.own_reaction_times(["m1", "m2"]), [
            {"message": "m1", "key": "VRHeadset", "at": 1793000005.0, "user": "7001"},
            {"message": "m1", "key": "Typing", "at": 1793000003.0, "user": "7001"},
        ])
        self.assertEqual(backend._client.calls,
                         [("reactions.PullReactionsRequest", {"messageIds": ["m1", "m2"], "fetchUsers": True})])
        self.assertEqual(backend.own_reaction_times([]), [])

    def test_a_message_is_read_by_id_without_knowing_its_chat(self):
        from protobuf_to_dict import protobuf_to_dict
        response = self.full_lark.messages.PullMessagesByIdsResponse()
        m = response.messages["101"]
        m.id, m.fromId, m.chatId, m.type, m.chatType, m.position = "101", "7002", "6001", 4, 1, 10
        m.createTime, m.content = 1793000001, self.text("hello")
        backend = self.ws_backend()
        backend._client = _WsClient({"messages.PullMessagesByIdsRequest": protobuf_to_dict(response)})
        got = backend.message_by_id("101")
        self.assertEqual((got["id"], got["chat"], got["chat_kind"], got["text"]), ("101", "6001", "dm", "hello"))
        self.assertIsNone(backend.message_by_id("102"))
        self.assertIsNone(backend.message_by_id("0"))

    def test_ws_cmd134_batch_copy_wire_format_and_position_sort(self):
        from protobuf_to_dict import protobuf_to_dict
        backend = self.ws_backend()
        batch = self.full_lark.messages.PushBatchCopyMessages()
        batch.messageIds.extend([101, 102, 102, 103])
        last = batch.lastMessage
        last.id, last.fromId, last.chatId = "102", "7002", "6001"
        last.type, last.chatType, last.position = 4, 2, 30
        last.createTime, last.content = 1793000010, self.text("last")
        response = self.full_lark.messages.PullMessagesByIdsResponse()
        first = response.messages["101"]
        first.id, first.fromId, first.chatId = "101", "7002", "6001"
        first.type, first.chatType, first.position, first.createTime = 4, 2, 10, 1793000001
        first.content = self.text("first")
        third = response.messages["103"]
        third.id, third.fromId, third.channelId = "103", "7002", "6002"
        third.type, third.chatType, third.position, third.createTime = 4, 2, 20, 1793000002
        third.content = self.text("third")
        client = _WsClient(
            {"messages.PullMessagesByIdsRequest": protobuf_to_dict(response)},
            thread_chats={"6002": True},
        )
        delivered = self.ws_handle(backend, self.ws_frame(self.ws_packet(134, batch.SerializeToString())), client)
        self.assertEqual(client.calls, [("messages.PullMessagesByIdsRequest", {"messageIds": ["101", "103"]})])
        self.assertEqual([m["id"] for m in delivered], ["101", "103", "102"])
        self.assertEqual([m["position"] for m in delivered], [10, 20, 30])
        self.assertEqual([m["chat"] for m in delivered], ["6001", "6002", "6001"])
        self.assertTrue(delivered[1]["in_topic"])
        self.assertEqual((delivered[1]["root"], delivered[1]["topic_id"]), ("103", "103"))


if __name__ == "__main__":
    unittest.main()
