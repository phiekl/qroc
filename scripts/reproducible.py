#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 Philip Eklöf
#
# SPDX-License-Identifier: MIT

"""Rebuilds a verified QROC release and compares every unsigned byte."""

import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import zipfile
from pathlib import Path

from verify import verify

from deps import DEPS, Stop, lock, run_script


def unsigned_bytes(apk: bytes) -> bytes:
    """Undo the two changes apk-piv-sign makes to a QROC release."""
    # The ZIP ends with a 22-byte directory record without a comment.
    # Signing moves the central directory and changes its offset here.
    end = len(apk) - 22
    if end < 0 or apk[end : end + 4] != b"PK\x05\x06" or apk[-2:] != b"\0\0":
        raise Stop("Expected a QROC APK with no ZIP comment.")
    directory = int.from_bytes(apk[-6:-2], "little")
    if (
        not 32 <= directory < end
        or apk[directory - 16 : directory] != b"APK Sig Block 42"
    ):
        raise Stop("The APK signing block is missing.")

    # The block ends just before the central directory. Its two length
    # fields count the whole block except for the first length field.
    size = int.from_bytes(apk[directory - 24 : directory - 16], "little")
    start = directory - size - 8
    if (
        size < 24
        or start < 0
        or int.from_bytes(apk[start : start + 8], "little") != size
    ):
        raise Stop("Invalid APK signing block length.")
    return apk[:start] + apk[directory:-6] + start.to_bytes(4, "little") + apk[-2:]


def revision(apk: Path, work: Path) -> str:
    sender = work / "libsender.so"
    with zipfile.ZipFile(apk) as archive:
        try:
            sender.write_bytes(archive.read("lib/arm64-v8a/libsender.so"))
        except KeyError as error:
            raise Stop("The APK has no QROC sender.") from error
    info = subprocess.check_output(["go", "version", "-m", "-json", sender])
    try:
        settings = {s["Key"]: s["Value"] for s in json.loads(info)["Settings"]}
    except (ValueError, KeyError, TypeError) as error:
        raise Stop("Cannot read the sender's build information.") from error
    commit = settings.get("vcs.revision", "")
    if (
        not re.fullmatch("[0-9a-f]{40}", commit)
        or settings.get("vcs.modified") != "false"
    ):
        raise Stop("The sender does not identify a clean Git commit.")

    # Only run build scripts from the history of the trusted checkout.
    result = subprocess.run(
        ["git", "merge-base", "--is-ancestor", commit, "HEAD"], check=False
    )
    if result.returncode:
        raise Stop(f"Commit {commit} is missing from this checkout's history.")
    return commit


def rebuild(work: Path, commit: str) -> bytes:
    print(f"Rebuilding QROC at {commit}.")
    repo = work / "qroc"
    subprocess.run(
        ["git", "clone", "-q", "--no-checkout", "--no-local", ".", repo], check=True
    )
    subprocess.run(["git", "checkout", "-q", "--detach", commit], cwd=repo, check=True)

    # An older release may need different versions. Give its downloader
    # a private copy and leave the current checkout's tools in place.
    with lock():
        for name in ("android", "go", "gomod", "gradle", "java", "maven"):
            if (DEPS / name).is_dir():
                shutil.copytree(DEPS / name, repo / "deps" / name, symlinks=True)
    env = os.environ.copy()
    for name in ("MAKEFLAGS", "MAKEOVERRIDES", "MFLAGS"):
        env.pop(name, None)
    env.update(
        GOCACHE=str(work / "go-cache"),
        GRADLE_USER_HOME=str(work / "gradle"),
        GRADLE_OPTS="-Dorg.gradle.daemon=false",
    )
    subprocess.run(["make", "apk-release"], cwd=repo, env=env, check=True)
    return (repo / "build/qroc-release-unsigned.apk").read_bytes()


def check(apk: Path) -> None:
    if not apk.is_file():
        raise Stop(f"{apk} is missing. See doc/releasing.md to sign it.")
    Path("build").mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(dir="build", prefix="rebuild-") as directory:
        work = Path(directory)
        # Verify the same copy that supplies the revision and the bytes.
        snapshot = work / "signed.apk"
        shutil.copyfile(apk, snapshot)
        verify(snapshot)
        expected = unsigned_bytes(snapshot.read_bytes())
        commit = revision(snapshot, work)
        actual = rebuild(work, commit)
        if actual != expected:
            raise Stop(
                f"The rebuild of {commit} differs from {apk}.\n"
                f"Expected SHA-256: {hashlib.sha256(expected).hexdigest()}\n"
                f"Rebuilt SHA-256:  {hashlib.sha256(actual).hexdigest()}"
            )
        print(f"Reproduced {apk} from {commit}.")
        print(f"Unsigned APK SHA-256: {hashlib.sha256(actual).hexdigest()}")


def main():
    try:
        check(Path(sys.argv[1]))
    except (OSError, zipfile.BadZipFile) as error:
        raise Stop(f"Cannot check the release: {error}") from error


if __name__ == "__main__":
    run_script(main)
