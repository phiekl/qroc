# SPDX-FileCopyrightText: 2026 Philip Eklöf
#
# SPDX-License-Identifier: MIT

"""These tests check how make builds the command and releases the APK."""

import json
import os
import shutil
import subprocess
import tarfile
import tempfile
import unittest
from pathlib import Path

MAKEFILE = Path(__file__).resolve().parents[2] / "Makefile"


def commit(root, env):
    for arguments in (
        ("init", "-q"),
        ("config", "user.name", "Test"),
        ("config", "user.email", "test@example.org"),
        ("add", "."),
        ("commit", "-qm", "Release"),
    ):
        subprocess.run(["git", *arguments], cwd=root, env=env, check=True)


class Release(unittest.TestCase):
    def test_receiver_go(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "scripts").mkdir()
            (root / "deps/go/bin").mkdir(parents=True)
            # Both copies of Go accept the module. Record which one runs and
            # whether make checks the cached version before using it.
            for name, script in (
                ("uname", 'echo Linux "$machine"'),
                ("go", "echo system $GOPROXY >> log"),
                ("deps/go/bin/go", "echo cached $GOPROXY >> log"),
                ("scripts/deps.py", 'echo "$*" >> log'),
            ):
                path = root / name
                path.write_text(f"#!/bin/sh\n{script}\n")
                path.chmod(0o755)
            for machine, system, expected in (
                ("x86_64", "", ["--go-only", "cached"]),
                ("x86_64", "yes", ["system"]),
                ("aarch64", "", ["system"]),
            ):
                with self.subTest(machine=machine, system=system):
                    env = {"PATH": f"{root}:{os.environ['PATH']}", "machine": machine}
                    if system:
                        env["USE_SYSTEM_GO"] = system
                    log = root / "log"
                    log.write_text("")
                    subprocess.run(
                        ["make", "-f", str(MAKEFILE), "receiver"],
                        cwd=root,
                        env=env,
                        check=True,
                        capture_output=True,
                    )
                    self.assertEqual(log.read_text().splitlines(), expected)
            # Go looks for saved modules before it asks a server.
            (root / "downloads/gomod").mkdir(parents=True)
            saved = f"file://{root.resolve()}/downloads/gomod"
            for proxy, expected in (
                ("", f"{saved},https://proxy.golang.org,direct"),
                ("https://example.org,off", f"{saved},https://example.org,off"),
            ):
                with self.subTest(proxy=proxy):
                    subprocess.run(
                        ["make", "-f", str(MAKEFILE), "receiver"],
                        cwd=root,
                        env={**env, "GOPROXY": proxy},
                        check=True,
                        capture_output=True,
                    )
                    last = log.read_text().splitlines()[-1]
                    self.assertEqual(last, f"system {expected}")

    def test_helper_version(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory, "repo")
            (root / "cmd/sender").mkdir(parents=True)
            (root / "cmd/sender/main.go").write_text("package main\n\nfunc main() {}\n")
            (root / "go.mod").write_text("module example.org/qroc\n\ngo 1.24\n")
            (root / ".gitignore").write_text("android/\ndeps/\n")
            # The compiled standard library can come from the usual cache.
            cache = subprocess.check_output(["go", "env", "GOCACHE"], text=True)
            env = {
                "PATH": os.environ["PATH"],
                "HOME": directory,
                "GOCACHE": cache.strip(),
            }

            def run(*command):
                return subprocess.run(
                    command,
                    cwd=root,
                    env=env,
                    check=True,
                    capture_output=True,
                    text=True,
                ).stdout

            def version():
                run("make", "-f", str(MAKEFILE), "-o", "deps", "helper-android")
                sender = "android/app/src/main/jniLibs/arm64-v8a/libsender.so"
                info = json.loads(run("go", "version", "-m", "-json", sender))
                return info["Main"]["Version"]

            commit(root, env)
            # The first build leaves a version without the tag in Go's cache.
            self.assertRegex(version(), r"^v0\.0\.0-\d{14}-[0-9a-f]{12}$")
            run("git", "tag", "v0.1.0")
            self.assertEqual(version(), "v0.1.0")

    def test_release(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            gradle = (
                root / "android/app/build/outputs/apk/release/app-release-unsigned.apk"
            )
            gradle.parent.mkdir(parents=True)
            gradle.write_bytes(b"release")
            unsigned = root / "build/qroc-release-unsigned.apk"
            make = ["make", "-f", str(MAKEFILE)]
            env = {"PATH": os.environ["PATH"], "HOME": directory}
            (root / ".gitignore").write_text("android/\nbuild/\n")
            commit(root, {**env, "GIT_COMMITTER_DATE": "@1700000000 +0100"})
            subprocess.run(["git", "tag", "v0.1.0"], cwd=root, env=env, check=True)
            qroc = root / "build/qroc"
            qroc.parent.mkdir()
            qroc.write_bytes(b"qroc")
            qroc.chmod(0o700)
            for name, text in (
                ("doc/manual.md", "manual"),
                ("scripts/licences.py", '#!/bin/sh\necho "licences of $*"\n'),
            ):
                path = root / name
                path.parent.mkdir()
                path.write_text(text)
                path.chmod(0o700 if path.suffix == ".py" else 0o600)

            # Skip the tools that build the receiver and Gradle's input files.
            build = subprocess.run(
                make
                + [
                    "-o",
                    "receiver",
                    "-o",
                    "helper-android",
                    "-o",
                    "licences",
                    "RUN_GRADLE=true",
                    "release",
                ],
                cwd=root,
                env=env,
                check=True,
                capture_output=True,
                text=True,
            )
            tarball = root / "build/qroc-v0.1.0-linux-amd64.tar.gz"
            self.assertIn(str(tarball.relative_to(root)), build.stdout)
            with tarfile.open(tarball) as archive:
                packed = {}
                for member in archive:
                    file = archive.extractfile(member)
                    assert file
                    packed[member.name] = (member.mode, file.read())
                    self.assertEqual((member.uid, member.gid), (0, 0))
                    self.assertEqual(member.mtime, 1700000000)
            top = "qroc-v0.1.0-linux-amd64"
            self.assertEqual(
                packed,
                {
                    f"{top}/qroc": (0o755, b"qroc"),
                    f"{top}/LICENSES.txt": (0o644, b"licences of qroc\n"),
                    f"{top}/manual.md": (0o644, b"manual"),
                },
            )
            # A time in the gzip header would differ between two builds.
            self.assertEqual(tarball.read_bytes()[4:8], bytes(4))

            self.assertEqual(unsigned.read_bytes(), b"release")

    def test_verify_sign(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for name in "scripts", "signing":
                (root / name).mkdir()
            for name in (
                "Makefile",
                "scripts/deps.py",
                "scripts/verify.py",
                "signing/cert.pem",
            ):
                shutil.copy(MAKEFILE.parent / name, root / name)
            (root / "tools.json").write_text('{"tools":{"android/build-tools/37":{}}}')
            verifier = root / "deps/android/build-tools/37/apksigner"
            verifier.parent.mkdir(parents=True)
            verifier.write_text(
                "#!/bin/sh\n"
                'test "$*" = "-J-enable-native-access=ALL-UNNAMED verify --verbose '
                '--print-certs-pem --in build/qroc-release-signed.apk" || exit 2\n'
                'cat report\nexit "$status"\n'
            )
            verifier.chmod(0o755)
            apk = root / "build/qroc-release-signed.apk"
            apk.parent.mkdir()
            apk.write_bytes(b"signed")
            cert = (root / "signing/cert.pem").read_text()
            report = "Number of signers: 1\n" + cert

            for case, output, status, success in (
                ("release", report, 0, True),
                ("bad signature", report, 1, False),
                (
                    "wrong signer",
                    report.replace(cert.splitlines()[1], "QUJD"),
                    0,
                    False,
                ),
                ("missing certificate", "Number of signers: 1\n", 0, False),
                ("extra certificate", report + cert, 0, False),
                ("two signers", "Number of signers: 2\n" + cert, 0, False),
            ):
                with self.subTest(case=case):
                    (root / "report").write_text(output)
                    result = subprocess.run(
                        ["make", "verify-sign"],
                        check=False,
                        cwd=root,
                        env={"PATH": os.environ["PATH"], "status": str(status)},
                        capture_output=True,
                        text=True,
                    )
                    self.assertEqual(result.returncode == 0, success, result.stderr)
                    self.assertEqual(apk.read_bytes(), b"signed")
