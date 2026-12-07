"""The native Mac app keeps up with the web client (#23942).

apple/Mac/parity.json lists every web route (web/src/lib/router.ts `Route`), every web module (web/src/modules) and how
the Mac app covers each: native (a Loom screen), hybrid (a screen plus the web page for the rest), web (the hub's page)
or none (with a reason). When the web gains a route, a module or a socket client feature (`CLIENT_FEATURES`, defined in
web/src/lib/early-contract.ts and re-exported by web/src/lib/api.ts), this fails until the parity file says what the Mac
does with it, so following the web is a checklist.

It also checks the parity file against the screens: a native or hybrid entry names a screen that exists, and a screen
named after a route is listed as native or hybrid. And every literal `/api/v1/…` path a screen asks the hub for is
documented in docs/protocol/protocol.md, so screens only use the published API.
"""

import json
from pathlib import Path
import re
import unittest

ROOT = Path(__file__).resolve().parents[2]
MAC = ROOT / "apple" / "Mac"
SCREENS = MAC / "Sources" / "PersonaMacLoom" / "Screens"
SWIFT_FEATURES = MAC / "Sources" / "PersonaMacKit" / "HubSocket.swift"
STATUSES = {"native", "hybrid", "web", "none"}


def web_routes():
    src = (ROOT / "web" / "src" / "lib" / "router.ts").read_text(encoding="utf-8")
    start = src.index("export type Route =")
    end = src.index(";\n\n", start)
    return set(re.findall(r'\{ name: "([a-z-]+)"', src[start:end]))


def web_modules():
    return {p.name for p in (ROOT / "web" / "src" / "modules").iterdir() if p.is_dir()}


def web_features():
    # Defined once in early-contract.ts (#25282), which api.ts and the inline preload script both read.
    path = ROOT / "web" / "src" / "lib" / "early-contract.ts"
    line = re.search(r"export const CLIENT_FEATURES = \[([^\]]*)\]", path.read_text(encoding="utf-8"))
    if line is None:
        raise AssertionError(f"no `export const CLIENT_FEATURES = [...]` in {path.relative_to(ROOT)}: "
                             "point web_features() at where it is defined now")
    return set(re.findall(r'"([^"]+)"', line.group(1)))


def mac_features():
    src = SWIFT_FEATURES.read_text(encoding="utf-8")
    line = re.search(r"static let requested = \[([^\]]*)\]", src)
    return set(re.findall(r'"([^"]+)"', line.group(1)))


def screens():
    return {p.name[:-5] for p in SCREENS.glob("*.loom") if not p.name.endswith(".test.loom")}


def protocol_paths():
    text = (ROOT / "docs" / "protocol" / "protocol.md").read_text(encoding="utf-8")
    out = []
    for path in re.findall(r"^\| (?:GET|POST|PUT|PATCH|DELETE) \| `(/api/v1/[^`]*)`", text, re.M):
        path = path.split("?")[0]
        pattern = re.sub(r"\\\{[^}]*\\\.\\\.\\\.\\\}", ".+", re.escape(path))
        pattern = re.sub(r"\\\{[^}]*\\\}", "[^/]+", pattern)
        out.append(re.compile(pattern + "$"))
    return out


class MacWebParityTest(unittest.TestCase):
    def setUp(self):
        self.parity = json.loads((MAC / "parity.json").read_text(encoding="utf-8"))

    def test_every_web_route_is_listed(self):
        listed = set(self.parity["routes"])
        self.assertEqual(sorted(web_routes() - listed), [], "web routes missing from apple/Mac/parity.json")
        self.assertEqual(sorted(listed - web_routes()), [], "parity.json lists routes the web no longer has")

    def test_every_web_module_is_listed(self):
        listed = set(self.parity["modules"])
        self.assertEqual(sorted(web_modules() - listed), [], "web modules missing from apple/Mac/parity.json")
        self.assertEqual(sorted(listed - web_modules()), [], "parity.json lists modules the web no longer has")

    def test_every_client_feature_is_handled_or_deferred(self):
        covered = mac_features() | set(self.parity["client_features_deferred"])
        self.assertEqual(sorted(web_features() - covered), [],
                         "web CLIENT_FEATURES the Mac neither requests (HubSocket.swift) nor defers (parity.json)")
        self.assertEqual(sorted(mac_features() - web_features()), [], "the Mac requests a feature the web does not")

    def test_entries_match_the_screens(self):
        have = screens()
        for table in ("routes", "modules", "mac"):
            for name, entry in self.parity[table].items():
                self.assertIn(entry["status"], STATUSES, f"{table}.{name}")
                if entry["status"] in ("native", "hybrid") and "screen" in entry:
                    self.assertIn(entry["screen"], have, f"{table}.{name} names a missing screen")
                if entry["status"] in ("hybrid", "none"):
                    self.assertTrue(entry.get("note"), f"{table}.{name} needs a note saying what is left out")
                if table == "routes" and entry["status"] in ("native", "hybrid"):
                    self.assertTrue(entry.get("screen"), f"routes.{name} is {entry['status']} without a screen")
        for name in have & set(self.parity["routes"]):
            self.assertIn(self.parity["routes"][name]["status"], ("native", "hybrid"), f"screen {name}.loom is not listed as native")

    def test_screens_use_documented_endpoints(self):
        patterns = protocol_paths()
        call = re.compile(r'hub\.(?:get|post|put|patch|delete)\("(/api/v1/[^"]*)"')
        for screen in sorted(SCREENS.glob("*.loom")):
            for raw in call.findall(screen.read_text(encoding="utf-8")):
                path = re.sub(r"\\\([^)]*\)", "x", raw).split("?")[0]
                self.assertTrue(any(p.match(path) for p in patterns), f"{screen.name}: {raw} is not in docs/protocol/protocol.md")


if __name__ == "__main__":
    unittest.main()
