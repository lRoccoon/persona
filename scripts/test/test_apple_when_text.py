#!/usr/bin/env python3
"""The iPhone app says when something happened one way (docs/design/DESIGN_SYSTEM.md "5.8 Times"): `WhenText`
(apple/Persona/DesignSystem/WhenText.swift), "Just now", minutes and hours today, the date before today. `Fmt.relative`
(apple/Shared/Design/Theme.swift) still says "Yesterday", a weekday or a clock time; it stays only for the targets that
cannot see WhenText (the watch, widgets, the share extension, modules and Shared itself). No file of the app target may
call it again (#23844), except on a line that says why with `// when-ok: <reason>` (a time ahead, which 5.8 does not
cover).

  python3 scripts/test/test_apple_when_text.py
"""
from pathlib import Path
import re
import unittest

ROOT = Path(__file__).resolve().parents[2]
APP = ROOT / "apple" / "Persona"
CALL = re.compile(r"\bFmt\s*\.\s*relative\s*\(")
BLOCK = re.compile(r"/\*.*?\*/", re.S)
ESCAPE = re.compile(r"//\s*when-ok:\s*\S")


def code_lines(text: str) -> list[str]:
    """The lines with comments blanked (block comments keep their line breaks), so a doc comment naming it is fine."""
    text = BLOCK.sub(lambda m: "\n" * m.group(0).count("\n"), text)
    return ["" if ESCAPE.search(line) else line.split("//", 1)[0] for line in text.splitlines()]


def offenders() -> list[str]:
    found = []
    for path in sorted(APP.rglob("*.swift")):
        for number, line in enumerate(code_lines(path.read_text(encoding="utf-8")), 1):
            if CALL.search(line):
                found.append(f"{path.relative_to(ROOT)}:{number}")
    return found


class WhenTextTest(unittest.TestCase):
    def test_the_app_says_past_moments_with_when_text(self):
        self.assertEqual(offenders(), [], "say it with WhenText.text(of:) (apple/Persona/DesignSystem/WhenText.swift)")

    def test_a_call_is_caught(self):
        self.assertTrue(CALL.search('Text(Fmt.relative(at, now: now))'))
        self.assertFalse(CALL.search('Text(WhenText.text(of: at, now: now))'))
        self.assertEqual(code_lines('x(Fmt.relative(a)) // when-ok: a time ahead'), [""])
        self.assertEqual(code_lines('x(Fmt.relative(a)) // when-ok:'), ["x(Fmt.relative(a)) "])


if __name__ == "__main__":
    unittest.main()
