# SPDX-FileCopyrightText: 2026 Philip Eklöf
#
# SPDX-License-Identifier: MIT

"""The release check rebuilds the commit in a verified APK."""

import io
import json
import os
import shutil
import struct
import subprocess
import tempfile
import unittest
import zipfile
from pathlib import Path

from reproducible import Stop, unsigned_bytes

ROOT = Path(__file__).resolve().parents[2]


def packages():
    """Create a ZIP with and without a simulated APK signing block."""
    data = io.BytesIO()
    with zipfile.ZipFile(data, "w") as archive:
        archive.writestr("lib/arm64-v8a/libsender.so", b"sender")
    unsigned = data.getvalue()
    offset = int.from_bytes(unsigned[-6:-2], "little")
    block = struct.pack("<Q8sQ16s", 32, b"test", 32, b"APK Sig Block 42")
    signed = (
        unsigned[:offset]
        + block
        + unsigned[offset:-6]
        + struct.pack("<I", offset + len(block))
        + unsigned[-2:]
    )
    return unsigned, signed


class Reproducible(unittest.TestCase):
    def test_compare(self):
        unsigned, signed = packages()
        self.assertEqual(unsigned_bytes(signed), unsigned)
        wrong_size = bytearray(signed)
        wrong_size[signed.index(b"APK Sig Block 42") - 8] ^= 1
        for case, data in (
            ("unsigned", unsigned),
            ("truncated", signed[:-1]),
            ("bad size", bytes(wrong_size)),
            ("bad offset", signed[:-6] + b"\xff" * 4 + signed[-2:]),
        ):
            with self.subTest(case=case), self.assertRaises(Stop):
                unsigned_bytes(data)

    def test_target(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            env = {"PATH": os.environ["PATH"], "HOME": directory}

            def git(*args):
                return subprocess.check_output(
                    ["git", *args], cwd=root, env=env, text=True
                ).strip()

            git("init", "-q")
            git("config", "user.name", "Test")
            git("config", "user.email", "test@example.org")
            git("config", "commit.gpgsign", "false")
            unsigned, signed = packages()
            (root / "expected").write_bytes(unsigned)
            (root / "Makefile").write_text(
                "apk-release:\n\tmkdir build\n\tcp expected build/qroc-release-unsigned.apk\n"
            )
            git("add", "expected", "Makefile")
            git("commit", "-qm", "Release")
            commit = git("rev-parse", "HEAD")

            for name in "scripts", "signing":
                (root / name).mkdir()
            for name in (
                "Makefile",
                "scripts/deps.py",
                "scripts/verify.py",
                "scripts/reproducible.py",
                "signing/cert.pem",
            ):
                shutil.copy(ROOT / name, root / name)
            git("add", "Makefile")
            git("commit", "-qm", "Add verification")
            head = git("rev-parse", "HEAD")
            (root / "expected").write_bytes(b"local edit")
            (root / "tools.json").write_text('{"tools":{"android/build-tools/37":{}}}')
            verifier = root / "deps/android/build-tools/37/apksigner"
            verifier.parent.mkdir(parents=True)
            verifier.write_text(
                "#!/bin/sh\ntest ! -f reject || exit 1\n"
                'echo "Number of signers: 1"\ncat signing/cert.pem\n'
            )
            verifier.chmod(0o755)
            go = root / "deps/go/bin/go"
            go.parent.mkdir(parents=True)
            go.write_text("#!/bin/sh\ncat info.json\n")
            go.chmod(0o755)
            apk = root / "download.apk"
            saved = root / "build/qroc-release-unsigned.apk"
            saved.parent.mkdir()
            saved.write_bytes(b"previous build")

            # Change only a timestamp in a local ZIP header. Comparing the
            # extracted files would miss this difference.
            changed = bytearray(signed)
            changed[10] ^= 1
            for case, revision, data, error in (
                ("match", commit, signed, ""),
                ("changed timestamp", commit, changed, "differs from"),
                ("unknown commit", "f" * 40, signed, "missing from"),
                ("invalid revision", "HEAD", signed, "clean Git commit"),
                ("dirty release", commit, signed, "clean Git commit"),
                ("bad signature", commit, signed, "could not verify"),
            ):
                with self.subTest(case=case):
                    apk.write_bytes(data)
                    if case == "bad signature":
                        (root / "reject").touch()
                    else:
                        (root / "reject").unlink(missing_ok=True)
                    settings = [
                        {"Key": "vcs.revision", "Value": revision},
                        {
                            "Key": "vcs.modified",
                            "Value": str(case == "dirty release").lower(),
                        },
                    ]
                    (root / "info.json").write_text(json.dumps({"Settings": settings}))
                    result = subprocess.run(
                        ["make", "verify-reproducible", "SIGNED_APK=download.apk"],
                        cwd=root,
                        env=env,
                        check=False,
                        capture_output=True,
                        text=True,
                    )
                    self.assertEqual(result.returncode == 0, not error, result.stderr)
                    if error:
                        self.assertIn(error, result.stderr)
                    else:
                        self.assertIn(
                            f"Reproduced download.apk from {commit}", result.stdout
                        )
                    self.assertEqual(git("rev-parse", "HEAD"), head)
                    self.assertEqual((root / "expected").read_bytes(), b"local edit")
                    self.assertEqual(apk.read_bytes(), data)
                    self.assertEqual(list(saved.parent.iterdir()), [saved])
                    self.assertEqual(saved.read_bytes(), b"previous build")
