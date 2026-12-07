"""deploy.sh hardening: ad-hoc identifier for persona-hub, version check in install_program, and local hub deploys."""
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
DEPLOY = ROOT / "scripts/deploy/deploy.sh"
BASH = shutil.which("bash") or "/bin/bash"
DEPLOY_TIMEOUT = 120


def executable(path, text):
    path.write_text(text, encoding="utf-8")
    path.chmod(0o755)


def extract_function(source, name):
    match = re.search(rf"^{re.escape(name)}\(\) \{{\n.*?^\}}\n", source, re.S | re.M)
    assert match, f"{name} not found in deploy.sh"
    return match.group(0)


class InstallProgramHardeningTests(unittest.TestCase):
    def setUp(self):
        self.source = DEPLOY.read_text(encoding="utf-8")
        self.guard = (
            "hub_program_recovery_guard="
            + self.source.split("hub_program_recovery_guard=", 1)[1].split("\n# Run the candidate", 1)[0]
            + "\n"
        )
        self.adhoc = extract_function(self.source, "adhoc_identifiers")
        self.install = extract_function(self.source, "install_program")

    def _setup_workspace(self, tmp):
        root = Path(tmp)
        work = root / "server"
        (work / "bin").mkdir(parents=True)
        scripts = root / "scripts"
        scripts.mkdir()
        shutil.copy2(ROOT / "scripts/persona_identity.py", scripts / "persona_identity.py")
        state = root / "state with spaces"
        (state / "bin").mkdir(parents=True)
        tools = root / "tools"
        tools.mkdir()
        return root, work, state, tools

    def test_persona_hub_darwin_build_gets_adhoc_identifier_before_install(self):
        with tempfile.TemporaryDirectory() as tmp:
            root, work, state, tools = self._setup_workspace(tmp)
            log = root / "codesign.log"
            executable(tools / "uname", f"#!{BASH}\nprintf 'Darwin\\n'\n")
            executable(
                tools / "codesign",
                f"#!{BASH}\nprintf '%s\\n' \"$*\" >> {shlex.quote(str(log))}\n",
            )
            signing = work / "internal/update/macsign.py"
            signing.parent.mkdir(parents=True)
            signing.write_text(
                "from pathlib import Path\nimport sys\n"
                "assert sys.argv[1] == 'binary'\n"
                "staged, installed, runtime = map(Path, sys.argv[2:5])\n"
                "assert staged.is_file() and staged == runtime / 'bin/persona-hub.new'\n"
                "assert installed == runtime / 'bin/persona-hub'\n"
                "staged.with_suffix('.checked').touch()\n"
            )
            for plat, expect_signed in (("darwin-arm64", True), ("darwin-amd64", True), ("linux-amd64", False)):
                log.write_text("", encoding="utf-8")
                script = (
                    "set -eu\n"
                    "LDFLAGS=fixture\n"
                    "TAGS=fixture\n"
                    "PERSONA_HUB_SSH=unused\n"
                    "is_here() { return 0; }\n"
                    "state_root() { printf '%s' \"$PERSONA_HOME\"; }\n"
                    "go() {\n"
                    "  local out=\"\"\n"
                    "  while [ $# -gt 0 ]; do\n"
                    "    if [ \"$1\" = -o ]; then out=$2; shift 2; else shift; fi\n"
                    "  done\n"
                    "  printf '#!/bin/sh\\n[ \"$1\" = version ] && exit 0\\nexit 2\\n' > \"$out\"\n"
                    "  chmod 755 \"$out\"\n"
                    "}\n"
                    + self.guard
                    + self.adhoc
                    + self.install
                    + f"install_program hub {plat} persona-hub\n"
                )
                env = {
                    "PATH": str(tools) + os.pathsep + os.environ["PATH"],
                    "HOME": str(root),
                    "PERSONA_HOME": str(state),
                }
                result = subprocess.run(
                    [BASH, "--noprofile", "--norc", "-c", script],
                    cwd=work,
                    env=env,
                    capture_output=True,
                    text=True,
                    timeout=30,
                )
                self.assertEqual(result.returncode, 0, result.stderr)
                recorded = log.read_text(encoding="utf-8").splitlines()
                checked = state / "bin/persona-hub.checked"
                self.assertEqual(checked.exists(), expect_signed)
                checked.unlink(missing_ok=True)
                if expect_signed:
                    self.assertEqual(
                        recorded,
                        [f"--force --sign - --identifier com.nwverse.persona-hub bin/persona-hub-{plat}"],
                    )
                else:
                    self.assertEqual(recorded, [])

    def test_install_program_checks_version_before_replacing_local_and_remote(self):
        for mode in ("local", "remote"):
            for candidate_ok in (False, True):
                with self.subTest(mode=mode, candidate_ok=candidate_ok), tempfile.TemporaryDirectory() as tmp:
                    root, work, state, _ = self._setup_workspace(tmp)
                    target = state / "bin/persona-hub"
                    prev = state / "bin/persona-hub.prev"
                    target.write_text("#!/bin/sh\necho old\n", encoding="utf-8")
                    target.chmod(0o755)
                    prev.write_text("#!/bin/sh\necho rollback\n", encoding="utf-8")
                    prev.chmod(0o755)
                    version_log = root / "version.log"
                    if candidate_ok:
                        candidate_body = (
                            "#!/bin/sh\n"
                            f"printf '%s\\n' \"$*\" >> {shlex.quote(str(version_log))}\n"
                            "[ \"$1\" = version ] && echo 'v1.0.0-new' && exit 0\n"
                            "exit 2\n"
                        )
                    else:
                        candidate_body = (
                            "#!/bin/sh\n"
                            f"printf '%s\\n' \"$*\" >> {shlex.quote(str(version_log))}\n"
                            "echo 'cannot execute binary' >&2\n"
                            "exit 126\n"
                        )
                    script = (
                        "set -eu\n"
                        "LDFLAGS=fixture\n"
                        "TAGS=fixture\n"
                        "PERSONA_HUB_SSH=unused\n"
                        f"is_here() {{ [ {shlex.quote(mode)} = local ]; }}\n"
                        "state_root() { printf '%s' \"$PERSONA_HOME\"; }\n"
                        "persona_alias_binaries() { python3 ../scripts/persona_identity.py --alias-binaries \"$1\"; }\n"
                        "export -f persona_alias_binaries\n"
                        "remote_state() { bash -c \"$2\"; }\n"
                        "go() {\n"
                        "  local out=\"\"\n"
                        "  while [ $# -gt 0 ]; do\n"
                        "    if [ \"$1\" = -o ]; then out=$2; shift 2; else shift; fi\n"
                        "  done\n"
                        f"  printf %s {shlex.quote(candidate_body)} > \"$out\"\n"
                        "  chmod 755 \"$out\"\n"
                        "}\n"
                        + self.guard
                        + self.install
                        + "install_program hub linux-amd64 persona-hub\n"
                    )
                    env = {
                        "PATH": os.environ["PATH"],
                        "HOME": str(root),
                        "PERSONA_HOME": str(state),
                    }
                    result = subprocess.run(
                        [BASH, "--noprofile", "--norc", "-c", script],
                        cwd=work,
                        env=env,
                        capture_output=True,
                        text=True,
                        timeout=30,
                    )
                    self.assertEqual(version_log.read_text(encoding="utf-8").splitlines(), ["version"])
                    self.assertFalse((state / "bin/persona-hub.new").exists(), ".new staged binary leaked")
                    if candidate_ok:
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertIn("v1.0.0-new", target.read_text(encoding="utf-8"))
                        self.assertEqual(prev.read_text(encoding="utf-8"), "#!/bin/sh\necho old\n")
                    else:
                        self.assertNotEqual(result.returncode, 0)
                        self.assertIn("does not run there", result.stderr)
                        self.assertEqual(target.read_text(encoding="utf-8"), "#!/bin/sh\necho old\n")
                        self.assertEqual(prev.read_text(encoding="utf-8"), "#!/bin/sh\necho rollback\n")


class LocalHubDeployTests(unittest.TestCase):
    """When is_here \"$HUB\" is true, deploy.sh runs all hub steps locally without invoking ssh."""

    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="persona-local-hub-deploy-")
        self.addCleanup(temporary.cleanup)
        self.base = Path(temporary.name)
        self.repo = self.base / "repo"
        self.repo.mkdir()
        (self.repo / "server").mkdir()
        (self.repo / "web").mkdir()
        shutil.copy2(ROOT / "server/build-tags.txt", self.repo / "server/build-tags.txt")
        signing = self.repo / "server/internal/update/macsign.py"
        signing.parent.mkdir(parents=True)
        signing.write_text("import sys\nassert sys.argv[1] == 'binary'\n")

        shutil.copytree(ROOT / "scripts", self.repo / "scripts", ignore=shutil.ignore_patterns("__pycache__"))
        (self.repo / "web/package.json").write_text("{}", encoding="utf-8")
        (self.repo / "web/package-lock.json").write_text("{}", encoding="utf-8")
        (self.repo / "web/node_modules").mkdir()

        self.home = self.base / "home"
        self.home.mkdir()
        self.state = self.home / "local hub profile"
        self.state.mkdir()
        (self.state / "hub.json").write_text(
            json.dumps({"database_url": "postgres://persona@localhost/persona?sslmode=disable"}),
            encoding="utf-8",
        )
        unit = self.home / ".config/systemd/user/personad.service"
        unit.parent.mkdir(parents=True)
        unit.write_text("[Service]\nEnvironment=" + shlex.quote("PERSONA_HOME=" + str(self.state)) + "\n", encoding="utf-8")

        self.calls = self.base / "calls.log"
        self.calls.write_text("", encoding="utf-8")
        self.commands = self.base / "commands"
        self.commands.mkdir()

        # Any ssh call must fail immediately so local-hub execution is strictly enforced.
        executable(
            self.commands / "ssh",
            f"#!{BASH}\necho \"unexpected ssh call: $*\" >&2\nexit 99\n",
        )
        fixture_binary = (
            "#!/bin/sh\n"
            f"printf 'bin:%s %s\\n' \"$(basename \"$0\")\" \"$*\" >> {shlex.quote(str(self.calls))}\n"
            "if [ \"$1 $2\" = \"hub publish-packages\" ]; then mkdir -p \"$PERSONA_HOME/bin/nodes\" && cp \"$3\"/* \"$PERSONA_HOME/bin/nodes/\"; exit 0; fi\n"
            "printf 'fixture-binary\\n'\n"
        )
        executable(
            self.commands / "go",
            f"#!{sys.executable}\n"
            f"BINARY = {fixture_binary!r}\n"
            "import pathlib, sys\n"
            "if sys.argv[1] == 'generate': sys.exit(0)\n"
            "if sys.argv[1] == 'build':\n"
            "    p = pathlib.Path(sys.argv[sys.argv.index('-o') + 1])\n"
            "    p.parent.mkdir(parents=True, exist_ok=True)\n"
            "    p.write_text(BINARY)\n"
            "    p.chmod(0o755)\n"
            "    sys.exit(0)\n"
            "sys.exit(2)\n",
        )
        executable(
            self.commands / "npm",
            f"#!{sys.executable}\n"
            "from pathlib import Path\n"
            "p = Path('dist')\n"
            "(p / 'assets').mkdir(parents=True, exist_ok=True)\n"
            "(p / 'index.html').write_text('local hub web')\n"
            "(p / 'assets/app-v1.js').write_text('console.log(1)')\n",
        )
        executable(
            self.commands / "git",
            f"#!{BASH}\n"
            "case \"$1\" in\n"
            "  describe) printf 'fixture-version\\n' ;;\n"
            "  rev-parse) printf '%s\\n' 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' ;;\n"
            "  remote) printf 'https://github.com/example/persona.git\\n' ;;\n"
            "  log) printf '%s 1796000000 fixture commit\\n' 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' ;;\n"
            "esac\n",
        )
        executable(self.commands / "gh", f"#!{BASH}\nprintf '[]\\n'\n")
        executable(self.commands / "hostname", f"#!{BASH}\nprintf 'this-local-hub\\n'\n")
        executable(self.commands / "scutil", f"#!{BASH}\nexit 1\n")
        executable(
            self.commands / "systemctl",
            f"#!{BASH}\nprintf 'systemctl:%s\\n' \"$*\" >> {shlex.quote(str(self.calls))}\n",
        )
        executable(
            self.commands / "docker",
            f"#!{BASH}\n"
            f"printf 'docker:%s\\n' \"$1\" >> {shlex.quote(str(self.calls))}\n"
            "case \"$1\" in\n"
            "  ps) printf 'persona-postgres\\n' ;;\n"
            "  inspect) printf 'POSTGRES_USER=persona\\n' ;;\n"
            "  exec) case \"$3\" in psql) printf '1\\n' ;; esac ;;\n"
            "esac\n",
        )
        executable(
            self.commands / "codesign",
            f"#!{BASH}\nprintf 'codesign:%s\\n' \"$*\" >> {shlex.quote(str(self.calls))}\n",
        )

        config = self.base / "config.json"
        config.write_text(
            json.dumps({
                "hub": {"machine": "local-hub"},
                "machines": [
                    {
                        "id": "local-hub",
                        "ssh": "unreachable.invalid",
                        "os": "darwin",
                        "arch": "arm64",
                        "hostnames": ["this-local-hub"],
                    }
                ],
            }),
            encoding="utf-8",
        )
        self.env = {
            "HOME": str(self.home),
            "PATH": str(self.commands) + os.pathsep + os.environ["PATH"],
            "PYTHONDONTWRITEBYTECODE": "1",
            "PERSONA_CONFIG": str(config),
            "PERSONA_SKIP_HERDR": "1",
            "PERSONA_SKIP_BWRAP": "1",
            "PERSONA_OPERATION_DEPLOY_LOCKED": "1",
        }

    def test_local_hub_web_deploy_runs_without_ssh(self):
        result = subprocess.run(
            [BASH, str(self.repo / "scripts/deploy/deploy.sh"), "web"],
            env=self.env,
            capture_output=True,
            text=True,
            timeout=DEPLOY_TIMEOUT,
        )
        self.assertEqual(result.returncode, 0, result.stdout + "\n" + result.stderr)
        self.assertNotIn("unexpected ssh call", result.stderr)
        self.assertEqual((self.state / "web/index.html").read_text(encoding="utf-8"), "local hub web")
        self.assertEqual((self.state / "web/.assets-own").read_text(encoding="utf-8").splitlines(), ["assets/app-v1.js"])

    def test_local_hub_full_deploy_runs_all_hub_steps_without_ssh(self):
        result = subprocess.run(
            [BASH, str(self.repo / "scripts/deploy/deploy.sh"), "--admin-access", "lan", "local-hub"],
            env=self.env,
            capture_output=True,
            text=True,
            timeout=DEPLOY_TIMEOUT,
        )
        self.assertEqual(result.returncode, 0, result.stdout + "\n" + result.stderr)
        self.assertNotIn("unexpected ssh call", result.stderr)

        for name in (
            "personad",
            "persona-hub",
            "persona-manager",
            "deployed-commits.txt",
            "nodes/personad-linux-amd64",
            "nodes/personad-darwin-arm64",
            "nodes/persona-link-darwin-arm64",
        ):
            self.assertTrue((self.state / "bin" / name).is_file(), name)
        self.assertEqual((self.state / "web/index.html").read_text(encoding="utf-8"), "local hub web")
        self.assertEqual((self.state / "web/.assets-own").read_text(encoding="utf-8").splitlines(), ["assets/app-v1.js"])

        log_lines = self.calls.read_text(encoding="utf-8").splitlines()
        self.assertIn("bin:personad upgrade check", log_lines)
        self.assertIn("bin:personad.new version", log_lines)
        self.assertIn("bin:persona-hub.new version", log_lines)
        self.assertIn("bin:persona-manager.new version", log_lines)
        self.assertIn("bin:personad hub admin access lan", log_lines)
        self.assertIn("bin:personad hub sync-local-node", log_lines)
        self.assertTrue(any(line.startswith("bin:personad hub publish-packages ") for line in log_lines), log_lines)
        self.assertTrue(any(line.startswith("docker:") for line in log_lines), log_lines)
        self.assertTrue(any(line.startswith("systemctl:") for line in log_lines), log_lines)
        if os.uname().sysname == "Darwin":
            self.assertIn(
                "codesign:--force --sign - --identifier com.nwverse.persona-hub bin/persona-hub-darwin-arm64",
                log_lines,
            )


if __name__ == "__main__":
    unittest.main()
