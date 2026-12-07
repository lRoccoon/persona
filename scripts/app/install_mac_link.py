"""Install a verified local Persona Link build at its existing Applications path."""
import ctypes
import os
from pathlib import Path
import subprocess
import sys
import tempfile


sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "server/internal/update"))
from macsign import installed_signature


COMPONENTS = ("", "Contents/Helpers/persona-link", "Contents/Helpers/persona-node",
              "Contents/Helpers/Persona Screen.app", "Contents/Helpers/Persona Input.app")


def install(source, target):
    with tempfile.TemporaryDirectory(prefix=".persona-link-", dir=target.parent) as staging:
        replacement = Path(staging) / target.name
        subprocess.run(["ditto", source, replacement], check=True)
        for relative in COMPONENTS:
            current, candidate = target / relative, replacement / relative
            check = ["codesign", "--verify", "--strict"]
            _, requirement = installed_signature(current)
            if requirement:
                check.extend(["-R", "=" + requirement])
            subprocess.run(check + [candidate], check=True)

        if not target.exists():
            replacement.rename(target)
            return
        # Both paths are on the Applications volume. The old bundle moves into staging in the same operation.
        swap = ctypes.CDLL(None, use_errno=True).renamex_np
        swap.argtypes = [ctypes.c_char_p, ctypes.c_char_p, ctypes.c_uint]
        if swap(os.fsencode(replacement), os.fsencode(target), 2) != 0:  # RENAME_SWAP in sys/stdio.h
            error = ctypes.get_errno()
            raise OSError(error, os.strerror(error), target)


if __name__ == "__main__":
    install(Path(sys.argv[1]), Path(sys.argv[2]))
