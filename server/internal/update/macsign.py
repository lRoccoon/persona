"""Keep the signing identity of locally built Mac programs across updates."""
import json
import os
from pathlib import Path
import re
import subprocess
import sys


CODESIGN = "/usr/bin/codesign"


def installed_signature(path):
    if not path.exists():
        return "", ""
    display = subprocess.run([CODESIGN, "-d", "-r-", "--verbose=2", str(path)],
                             capture_output=True, text=True, timeout=20)
    info = display.stderr + display.stdout
    if display.returncode:
        if "not signed at all" in info:
            return "", ""
        display.check_returncode()
    prior = re.search(r"^designated => (.+)$", info, re.M)
    if not prior or "Signature=adhoc" in info or "cdhash" in prior[1]:
        return "", ""
    identifier = re.search(r"^Identifier=(.+)$", info, re.M)
    return identifier[1] if identifier else "", prior[1]


def local_identity(installed, config, requirement):
    identity = os.environ.get("PERSONA_LINK_SIGNING_IDENTITY") or config.get("identity")
    if identity == "-" and not requirement:
        return None
    if identity:
        if not isinstance(identity, str) or identity.startswith("-") or not identity.strip():
            raise ValueError("a certificate is required to retain macOS privacy permissions")
        return identity
    listed = subprocess.check_output(["/usr/bin/security", "find-identity", "-v", "-p", "codesigning"],
                                     text=True, timeout=15)
    identities = re.findall(r'^\s*\d+\) ([0-9A-Fa-f]{40}) "', listed, re.M)
    if not requirement:
        return identities[0] if len(identities) == 1 else None
    for candidate in identities:
        match = subprocess.run([CODESIGN, "--verify", "-R", '=certificate leaf = H"' + candidate + '"',
                                str(installed)], capture_output=True, timeout=20)
        if match.returncode == 0:
            return candidate
    raise ValueError("the installed Mac signing identity is unavailable; the current build was kept")


def settings(runtime):
    setting = runtime / "node-signing.json"
    return json.loads(setting.read_text()) if setting.exists() else {}


def sign_binary(binary, installed, runtime, program):
    identifier, requirement = installed_signature(installed)
    config = settings(runtime)
    identity = local_identity(installed, config, requirement)
    if not identity:
        return
    if not identifier:
        node_id = config.get("identifier") if program in ("personad", "persona-node") else None
        identifier = node_id or "com.nwverse." + program
    subprocess.run([CODESIGN, "--force", "--sign", identity, "--identifier", identifier, "--timestamp=none", str(binary)],
                   check=True, timeout=20)
    verify = [CODESIGN, "--verify", "--strict"]
    if requirement:
        verify += ["-R", "=" + requirement]
    subprocess.run(verify + [str(binary)], check=True, timeout=20)


if __name__ == "__main__":
    if len(sys.argv) == 4 and sys.argv[1] == "identity":
        installed, runtime = map(Path, sys.argv[2:])
        print(local_identity(installed, settings(runtime), installed_signature(installed)[1]) or "-")
    elif len(sys.argv) == 6 and sys.argv[1] == "binary":
        sign_binary(Path(sys.argv[2]), Path(sys.argv[3]), Path(sys.argv[4]), sys.argv[5])
    else:
        sys.exit("expected identity INSTALLED RUNTIME or binary STAGED INSTALLED RUNTIME PROGRAM")
