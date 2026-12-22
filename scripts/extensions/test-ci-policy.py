#!/usr/bin/env python3
"""Policy checks for manual monorepo extension publication."""
import os
import re
import subprocess
import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "scripts"))
import host_bash  # noqa: E402
PUBLISH_WORKFLOW = ROOT / ".github/workflows/extensions-publish.yml"


def events(text):
    starts = list(re.finditer(r"^on:\s*$", text, re.MULTILINE))
    if len(starts) != 1:
        raise ValueError("one explicit on block is required")
    tail = text[starts[0].end():]
    end = re.search(r"^\S", tail, re.MULTILINE)
    block = tail[:end.start()] if end else tail
    return re.findall(r"^  ([a-z_]+):", block, re.MULTILINE)


def job(text, name):
    start = re.search(r"^  " + re.escape(name) + r":\s*$", text, re.MULTILINE)
    if not start:
        raise ValueError("missing job " + name)
    tail = text[start.end():]
    end = re.search(r"^  [a-z-]+:\s*$", tail, re.MULTILINE)
    return tail[:end.start()] if end else tail


class PublicationPolicyTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = PUBLISH_WORKFLOW.read_text()

    def test_only_manual_dispatch_can_run(self):
        self.assertEqual(events(self.text), ["workflow_dispatch"])
        self.assertRegex(self.text, r"on:\n  workflow_dispatch:")
        for event in ("push", "pull_request", "schedule", "release", "merge_group"):
            with self.subTest(event=event):
                changed = self.text.replace("on:\n", "on:\n  " + event + ":\n", 1)
                self.assertNotEqual(events(changed), ["workflow_dispatch"])

    def test_inline_or_duplicate_event_blocks_are_not_guessed(self):
        for text in ("on: [workflow_dispatch]\n", "on:\n  workflow_dispatch:\non:\n  push:\n"):
            with self.assertRaises(ValueError):
                events(text)

    def test_manual_defaults_require_explicit_cutover_confirmation(self):
        self.assertRegex(
            self.text,
            r"phase:\s+type: choice\s+options: \[packages, catalog\][\s\S]*?default: packages")
        self.assertRegex(self.text, r"mode:\s+type: choice\s+options: \[versions, bootstrap\][\s\S]*?default: versions")
        self.assertRegex(self.text, r"confirm_cutover:[\s\S]*?default: false")
        gate = job(self.text, "gate")
        self.assertIn('[ "$CONFIRM" != "true" ]', gate)
        self.assertIn('[ "$REF_NAME" != "main" ]', gate)

    def test_gate_script_requires_confirmation_and_main(self):
        gate = job(self.text, "gate")
        script = gate.split("        run: |\n", 1)[1]
        script = "\n".join(line[10:] if line.startswith(" " * 10) else line for line in script.splitlines())
        cases = [("true", "main", 0), ("false", "main", 1), ("", "main", 1), ("true", "feature", 1)]
        for confirm, ref_name, status in cases:
            with self.subTest(confirm=confirm, ref=ref_name):
                result = subprocess.run(
                    [host_bash.bash(), "-e", "-c", script],
                    check=False,
                    capture_output=True,
                    text=True,
                    env={**os.environ, "CONFIRM": confirm, "REF_NAME": ref_name},
                )
                self.assertEqual(result.returncode, status, result.stdout + result.stderr)

    def test_publication_permissions_and_confirmation_stay_separate(self):
        self.assertIn("permissions:\n  contents: read\n", self.text)
        self.assertIn("group: persona-extension-oci-publication", self.text)
        self.assertIn("cancel-in-progress: false", self.text)
        packages = job(self.text, "packages")
        self.assertIn("needs: [gate]", packages)
        self.assertIn("inputs.phase == 'packages'", packages)
        self.assertIn("packages: write", packages)
        self.assertIn("uses: actions/upload-artifact@v4", packages)
        self.assertIn("overwrite: true", packages)
        self.assertIn("python3 -I scripts/extensions/publish-oci.py push", packages)
        self.assertIn('MODE: ${{ inputs.mode }}', packages)
        anonymous = job(self.text, "anonymous")
        self.assertIn("needs: [gate, packages]", anonymous)
        self.assertIn("!cancelled()", anonymous)
        self.assertIn("inputs.phase == 'packages' && needs.packages.result == 'success'", anonymous)
        self.assertIn("inputs.phase == 'catalog' && needs.packages.result == 'skipped'", anonymous)
        self.assertIn("run-id: ${{ steps.package-run.outputs.run_id }}", anonymous)
        self.assertIn("python3 -I scripts/extensions/publish-oci.py catalog", anonymous)
        self.assertIn("secrets.EXTENSION_MARKET_SIGNING_KEY", anonymous)
        self.assertIn("name: signed-oci-catalog", anonymous)

    def test_mirror_is_manual_opt_in_and_only_pushes_a_catalog_branch(self):
        anonymous = job(self.text, "anonymous")
        mirror = anonymous.split("Mirror signed catalog", 1)[1]
        self.assertIn("steps.payload.outputs.path != '' && inputs.mirror_to_distribution_repo == true", mirror)
        self.assertIn("secrets.EXTENSION_INDEX_DEPLOY_KEY", mirror)
        self.assertIn('branch="catalog/sync-${GITHUB_SHA:0:10}-${GITHUB_RUN_ID}"', mirror)
        self.assertIn('git push origin "$branch"', mirror)
        self.assertNotIn("HEAD:main", mirror)


if __name__ == "__main__":
    unittest.main()
