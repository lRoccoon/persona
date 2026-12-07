"""The local installer stages a complete app before replacing an existing bundle."""
import importlib.util
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch


spec = importlib.util.spec_from_file_location("install_mac_link", Path(__file__).resolve().parents[1] / "app/install_mac_link.py")
installer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(installer)


spec = importlib.util.spec_from_file_location("macsign", Path(__file__).resolve().parents[2] / "server/internal/update/macsign.py")
macsign = importlib.util.module_from_spec(spec)
spec.loader.exec_module(macsign)


class MacBuildSigningTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)

    def test_local_mac_build_keeps_the_installed_certificate_and_identifier(self):
        installed, staged = self.root / "persona-hub", self.root / "candidate"
        installed.write_text("old")
        staged.write_text("new")
        old_id, other_id = "A" * 40, "B" * 40
        requirement = 'identifier "local.hub" and certificate leaf = H"' + old_id + '"'
        calls = []

        def run(args, **kwargs):
            calls.append(args)
            if "-d" in args:
                return subprocess.CompletedProcess(args, 0, "", "Identifier=local.hub\ndesignated => " + requirement)
            return subprocess.CompletedProcess(args, int(other_id in " ".join(args)), "", "")

        with patch.object(macsign.subprocess, "run", side_effect=run), patch.object(
            macsign.subprocess, "check_output", return_value=f'  1) {other_id} "Other"\n  2) {old_id} "Local"\n'
        ), patch.dict(os.environ, {"PERSONA_LINK_SIGNING_IDENTITY": ""}):
            macsign.sign_binary(staged, installed, self.root, "persona-hub")
        self.assertIn(["/usr/bin/codesign", "--force", "--sign", old_id, "--identifier", "local.hub",
                       "--timestamp=none", str(staged)], calls)
        self.assertEqual(calls[-1][-3:], ["-R", "=" + requirement, str(staged)])
        self.assertEqual(installed.read_text(), "old")

    def test_local_mac_build_does_not_downgrade_when_the_installed_key_is_missing(self):
        installed = self.root / "personad"
        installed.write_text("old")
        requirement = 'Identifier=local.hub\ndesignated => identifier "local.hub" and anchor trusted'
        with patch.object(macsign.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, "", requirement)), \
             patch.object(macsign.subprocess, "check_output", return_value="0 valid identities found"), \
             patch.dict(os.environ, {"PERSONA_LINK_SIGNING_IDENTITY": ""}):
            with self.assertRaisesRegex(ValueError, "signing identity is unavailable"):
                macsign.sign_binary(self.root / "new", installed, self.root, "personad")
        self.assertEqual(installed.read_text(), "old")


class MacLinkInstallTests(unittest.TestCase):
    def check_update(self, reject):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source, installed = root / "Built.app", root / "Installed.app"
            for bundle, version in ((source, "new"), (installed, "old")):
                bundle.mkdir()
                (bundle / "version").write_text(version)
                for path in installer.COMPONENTS[1:]:
                    (bundle / path).parent.mkdir(parents=True, exist_ok=True)
                    (bundle / path).touch()
            requirements = []

            def run(argv, **kwargs):
                if argv[0] == "ditto":
                    shutil.copytree(argv[1], argv[2])
                elif "-d" in argv:
                    return subprocess.CompletedProcess(argv, 0, 'designated => identifier "local.app" and anchor trusted', "")
                elif "-R" in argv:
                    self.assertEqual((installed / "version").read_text(), "old")
                    requirements.append(argv[-1].name)
                    if reject and argv[-1].name == "Persona Screen.app":
                        raise subprocess.CalledProcessError(1, argv)
                return subprocess.CompletedProcess(argv, 0)
            with patch.object(installer.subprocess, "run", side_effect=run):
                if reject:
                    with self.assertRaises(subprocess.CalledProcessError):
                        installer.install(source, installed)
                    self.assertEqual((installed / "version").read_text(), "old")
                else:
                    installer.install(source, installed)
                    self.assertEqual(len(requirements), len(installer.COMPONENTS))
                    self.assertEqual((installed / "version").read_text(), "new")
            self.assertEqual(sorted(p.name for p in root.iterdir()), ["Built.app", "Installed.app"])

    @unittest.skipUnless(sys.platform == "darwin", "uses the macOS directory exchange")
    def test_exchanges_the_complete_bundle(self):
        self.check_update(False)

    def test_keeps_the_existing_bundle_when_a_helper_fails_verification(self):
        self.check_update(True)


if __name__ == "__main__":
    unittest.main()
