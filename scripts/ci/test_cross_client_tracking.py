"""Tests for spec/cross-client-tracking.yaml validation and docs/cross-client-tracking.md generation."""
from pathlib import Path
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import cross_client_tracking as tracking  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]


def _sample_item(item_id="sample-item", **overrides):
    item = {
        "id": item_id,
        "title": "Sample cross-client feature",
        "priority": "P1",
        "kind": "feature",
        "client_changes": ["Adopt sample endpoint across mobile clients."],
        "impact": "Users on mobile clients cannot use the sample capability.",
        "rollout": "Additive endpoint; no switch required.",
        "clients": {
            "server": {"status": "shipped", "note": "Endpoint shipped on hub."},
            "web": {"status": "shipped", "note": "Web UI shipped."},
            "ios": {"status": "gap", "note": "Not implemented on iOS."},
            "android": {"status": "gap", "note": "Not implemented on Android."},
            "harmony": {"status": "gap", "note": "Not implemented on Harmony."},
        },
        "exit_bar": "All mobile clients implement and test the sample endpoint.",
        "evidence": {
            "issues": [12345],
            "paths": ["docs/sample.md"],
        },
    }
    item.update(overrides)
    return item


def _sample_doc(items=None):
    return {
        "schema_version": 1,
        "items": items if items is not None else [_sample_item()],
    }


class LiveRepositoryTrackingTests(unittest.TestCase):
    def test_repository_tracking_yaml_and_generated_markdown_are_valid_and_in_sync(self):
        errors = tracking.check_files(root=ROOT)
        self.assertEqual([], errors, "\n".join(errors))

    def test_repository_spec_has_expected_structure_and_no_exemptions(self):
        raw = (ROOT / tracking.DEFAULT_SPEC).read_text(encoding="utf-8")
        data = tracking.load_yaml_text(raw, source=str(tracking.DEFAULT_SPEC))
        self.assertEqual(set(data.keys()), {"schema_version", "items"})
        self.assertNotIn("exemptions", data)
        self.assertEqual(len(data["items"]), 29)
        self.assertEqual([item["id"] for item in data["items"] if item["priority"] == "P0"], [])


class TrackingValidationTests(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory(prefix="cross-client-tracking-")
        self.addCleanup(self._tmp.cleanup)
        self.root = Path(self._tmp.name)
        (self.root / "docs").mkdir()
        (self.root / "docs/sample.md").write_text("# Sample\n", encoding="utf-8")

    def test_duplicate_yaml_keys_are_rejected(self):
        duplicate_top = "schema_version: 1\nschema_version: 1\nitems: []\n"
        with self.assertRaisesRegex(ValueError, "duplicate key"):
            tracking.load_yaml_text(duplicate_top)

        duplicate_nested = (
            "schema_version: 1\n"
            "items:\n"
            "  - id: dup-test\n"
            "    clients:\n"
            "      server:\n"
            "        status: shipped\n"
            "        status: gap\n"
            "        note: detail\n"
        )
        with self.assertRaisesRegex(ValueError, "duplicate key"):
            tracking.load_yaml_text(duplicate_nested)

    def test_duplicate_item_ids_are_rejected(self):
        data = _sample_doc([_sample_item("dup-id"), _sample_item("dup-id")])
        errors = tracking.validate_data(data, root=self.root)
        self.assertTrue(any("duplicate item id 'dup-id'" in err for err in errors), errors)

    def test_invalid_status_kind_and_priority_enums_are_rejected(self):
        item = _sample_item(priority="P9", kind="refactor")
        item["clients"]["ios"]["status"] = "partial"
        errors = tracking.validate_data(_sample_doc([item]), root=self.root)
        self.assertTrue(any("invalid priority 'P9'" in err for err in errors), errors)
        self.assertTrue(any("invalid kind 'refactor'" in err for err in errors), errors)
        self.assertTrue(any("invalid status 'partial'" in err for err in errors), errors)

    def test_na_status_without_reason_is_rejected(self):
        item = _sample_item()
        item["clients"]["web"] = {"status": "n/a", "note": "   "}
        errors = tracking.validate_data(_sample_doc([item]), root=self.root)
        self.assertTrue(any("status 'n/a' requires a non-empty reason" in err for err in errors), errors)

    def test_missing_and_non_relative_evidence_paths_are_rejected(self):
        item = _sample_item()
        item["evidence"]["paths"] = ["docs/missing.md", "/etc/passwd", "../outside.md"]
        errors = tracking.validate_data(_sample_doc([item]), root=self.root)
        self.assertTrue(any("evidence path does not exist: docs/missing.md" in err for err in errors), errors)
        self.assertTrue(any("must be repository-relative" in err for err in errors), errors)
        self.assertTrue(any("must be normalized and repository-relative" in err for err in errors), errors)

    def test_unexpected_exemptions_key_is_rejected(self):
        data = _sample_doc()
        data["exemptions"] = ["single-client-experiment"]
        errors = tracking.validate_data(data, root=self.root)
        self.assertTrue(any("unexpected top-level key(s): exemptions" in err for err in errors), errors)

    def test_stale_or_hand_edited_markdown_drift_is_detected_and_write_restores_match(self):
        spec_path = self.root / tracking.DEFAULT_SPEC
        doc_path = self.root / tracking.DEFAULT_DOC
        spec_path.parent.mkdir(parents=True, exist_ok=True)
        item = _sample_item(desktop_note="Desktop Electron shell adds native menu integration.")
        import yaml

        spec_path.write_text(yaml.safe_dump(_sample_doc([item]), sort_keys=False), encoding="utf-8")

        self.assertEqual([], tracking.write_doc(root=self.root))
        self.assertEqual([], tracking.check_files(root=self.root))
        rendered = doc_path.read_text(encoding="utf-8")
        self.assertIn("**Desktop**: Desktop Electron shell adds native menu integration.", rendered)
        self.assertIn("| [sample-item](#sample-item) | `P1` | `feature` | `shipped` | `shipped` | `gap` | `gap` | `gap` |", rendered)

        # Hand-editing the generated Markdown causes --check to fail until regenerated.
        doc_path.write_text(rendered + "\n<!-- hand edit -->\n", encoding="utf-8")
        drift_errors = tracking.check_files(root=self.root)
        self.assertTrue(any("out of date" in err for err in drift_errors), drift_errors)

        self.assertEqual([], tracking.write_doc(root=self.root))
        self.assertEqual([], tracking.check_files(root=self.root))


if __name__ == "__main__":
    unittest.main()
