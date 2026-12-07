import importlib.util
import json
from pathlib import Path
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]


def load_core_sample():
    spec = importlib.util.spec_from_file_location("core_sample_under_test", ROOT / "scripts/ci" / "core-sample.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


core_sample = load_core_sample()


class CoreSamplePackageNameTests(unittest.TestCase):
    def test_packed_package_uses_the_manifest_version_of_the_real_quicknotes_sample(self):
        sample = ROOT / "sdk" / "examples" / "quicknotes"
        manifest = json.loads((sample / "persona-extension.json").read_text())
        package = core_sample.packed_package(sample)
        self.assertEqual(manifest["id"], "quicknotes")
        self.assertEqual(manifest["version"], "0.2.0")
        self.assertEqual(package.name, f"{manifest['id']}-{manifest['version']}.tar.gz")
        self.assertEqual(package, sample / "dist" / "quicknotes-0.2.0.tar.gz")

    def test_packed_package_follows_a_bumped_manifest_in_a_copy(self):
        with tempfile.TemporaryDirectory(prefix="core-sample-manifest-") as directory:
            sample = Path(directory) / "quicknotes"
            sample.mkdir()
            (sample / "persona-extension.json").write_text(
                json.dumps({"manifest_version": 1, "id": "quicknotes", "version": "1.2.3"}))
            self.assertEqual(core_sample.packed_package(sample).name, "quicknotes-1.2.3.tar.gz")

    def test_packed_package_reads_a_renamed_extension_id(self):
        with tempfile.TemporaryDirectory(prefix="core-sample-manifest-") as directory:
            sample = Path(directory) / "renamed"
            sample.mkdir()
            (sample / "persona-extension.json").write_text(
                json.dumps({"id": "my-sample", "version": "0.0.9"}))
            package = core_sample.packed_package(sample)
            self.assertEqual(package, sample / "dist" / "my-sample-0.0.9.tar.gz")

    def test_packed_package_rejects_a_manifest_without_a_version(self):
        with tempfile.TemporaryDirectory(prefix="core-sample-manifest-") as directory:
            sample = Path(directory)
            (sample / "persona-extension.json").write_text(json.dumps({"id": "quicknotes"}))
            with self.assertRaises(core_sample.Failed):
                core_sample.packed_package(sample)

    def test_packed_package_rejects_unsafe_id_or_version(self):
        with tempfile.TemporaryDirectory(prefix="core-sample-manifest-") as directory:
            sample = Path(directory)
            (sample / "persona-extension.json").write_text(
                json.dumps({"id": "../escape", "version": "0.2.0"}))
            with self.assertRaises(core_sample.Failed):
                core_sample.packed_package(sample)


if __name__ == "__main__":
    unittest.main()
