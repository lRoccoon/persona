"""The Android hub-edition harness must apply the same opt-in oracle as core-only-smoke (#21346).

`scripts/ci/android-core-only-hub.py` drives the production Android client against a disposable full hub. A fresh
sandbox hub has no `modules` settings row, so every built-in module loads except the manifest-declared opt-in ids
(`modapi.OptInModules()`, module.json `"default": "off"`; the Tasks Kernel pair is additionally gated by a setting
that defaults off). Comparing the loaded list against every `module.json` directory therefore fails the full phase
with "manager modules differ from the build manifest" even though the hub behaves correctly.

These tests pin the oracle to `module_ids() - opt_in_ids()` and pin the Compose lint-safe state collection in the
Cron editor test that the same Android lane runs.
"""

import importlib.util
import re
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
CI_DIR = ROOT / "scripts" / "ci"


def _load(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


smoke = _load("core_only_smoke_under_test", CI_DIR / "core-only-smoke.py")
android_hub = _load("android_core_only_hub_under_test", CI_DIR / "android-core-only-hub.py")

ANDROID_HUB_SOURCE = (CI_DIR / "android-core-only-hub.py").read_text()
CRON_TEST = (ROOT / "android/feature/assistant/src/test/kotlin/persona/feature/assistant/proactive/CronTaskEditorTest.kt").read_text()


class AndroidHubEditionOracleTests(unittest.TestCase):
    def test_opt_in_ids_match_default_off_manifests(self):
        opt_in = set(smoke.opt_in_ids())
        manifest_off = set()
        for manifest in (ROOT / "server/internal/modules").glob("*/module.json"):
            import json
            data = json.loads(manifest.read_text())
            if data.get("default") == "off":
                manifest_off.add(data["id"])
        self.assertEqual(opt_in, manifest_off)
        # The three opt-in modules that existed when this oracle was fixed, plus cache-monitor (#24935); the equality
        # above is the live contract.
        self.assertEqual(opt_in, {"cache-monitor", "execution-pools", "personal-todos", "task-workspace"})

    def test_full_edition_expected_set_excludes_opt_in(self):
        manifest = set(smoke.module_ids())
        expected = manifest - set(smoke.opt_in_ids())
        self.assertTrue(expected)
        self.assertNotIn("personal-todos", expected)
        self.assertNotIn("task-workspace", expected)
        self.assertNotIn("execution-pools", expected)
        # The modules the r6-r8 cloud runs observed loaded on a fresh full hub, plus second-opinion (#24418) and
        # web-publishing (#24819), built-ins that load by default and stay idle until configured.
        observed = {
            "briefing", "engines-extra", "github", "health", "imessage", "knowledge-history",
            "lark", "mail", "office", "phone-extra", "recording", "screen-share", "second-opinion",
            "voice", "volc", "web-publishing", "weekly-review",
        }
        self.assertEqual(expected, observed)

    def test_android_hub_script_uses_the_opt_in_oracle(self):
        # The full phase must derive its expectation from opt_in_ids(), not compare against every manifest directory.
        self.assertIn("smoke.opt_in_ids()", ANDROID_HUB_SOURCE)
        self.assertIn("set(manifest_ids) - opt_in_ids", ANDROID_HUB_SOURCE)
        # The health-flag loop must use the same per-module expectation rather than flagging opt-in modules on.
        self.assertIn("expected_flag = edition == \"full\" and module in expected_modules", ANDROID_HUB_SOURCE)
        # The stale unconditional equality must not return.
        self.assertNotIn('check((set(loaded) == set(module_ids))', ANDROID_HUB_SOURCE)

    def test_cron_editor_test_collects_state_in_composition(self):
        self.assertIn("import androidx.lifecycle.compose.collectAsStateWithLifecycle", CRON_TEST)
        self.assertIn("val state by store.state.collectAsStateWithLifecycle()", CRON_TEST)
        # Reading the StateFlow's value directly inside setContent trips StateFlowValueCalledInComposition.
        self.assertNotIn("state = store.state.value", CRON_TEST)


if __name__ == "__main__":
    unittest.main()
