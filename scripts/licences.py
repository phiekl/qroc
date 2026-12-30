#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 Philip Eklöf
#
# SPDX-License-Identifier: MIT

"""Prints the licences of QROC and of everything that is part of a program.

The argument is qroc for the command, or sender for the helper and the rest of
the APK. The Go modules are looked up, and android/LICENSE-libraries.txt has the
Android libraries.
"""

import os
import re
import subprocess
import sys
from pathlib import Path

from deps import Stop, run_script

PLATFORMS = {"qroc": ("linux", "amd64"), "sender": ("android", "arm64")}
NAMES = re.compile(r"(licen[cs]e|copying|notice|third_party_notices)", re.IGNORECASE)
# A module that is only on this computer has no version.
MODULES = (
    '{{with .Module}}{{if ne .Path "pxy.se/go/qroc"}}'
    '{{.Path}} {{or .Version "(devel)"}} {{.Dir}}{{end}}{{end}}'
)


def go(*arguments):
    command = ("go", *arguments)
    return subprocess.run(command, check=True, stdout=subprocess.PIPE, text=True).stdout


def section(title, *files):
    print(f"\n\n======== {title} ========\n")
    for file in files:
        # Not every licence is valid UTF-8.
        sys.stdout.flush()
        sys.stdout.buffer.write(file.read_bytes() + b"\n")


def main():
    program = sys.argv[1]
    system, architecture = PLATFORMS[program]
    os.environ.update(CGO_ENABLED="0", GOOS=system, GOARCH=architecture)
    print("QROC\n")
    print(Path("LICENSE").read_text(), end="")
    if program == "sender":
        section("Android libraries", Path("android/LICENSE-libraries.txt"))
    section("Go", Path(go("env", "GOROOT").strip(), "LICENSE"))
    listing = go("list", "-deps", "-f", MODULES, f"./cmd/{program}")
    for module in sorted(set(listing.splitlines()) - {""}):
        path, version, directory = module.split(" ", 2)
        files = [
            file
            for file in sorted(Path(directory).iterdir())
            if NAMES.match(file.name) and file.suffix != ".go" and file.is_file()
        ]
        if not files:
            raise Stop(f"{path} {version} has no licence file")
        section(f"{path} {version}", *files)
    # The README says where these come from and how they were changed.
    croc = go("list", "-m", "-f", "{{.Dir}}", "pxy.se/go/croc-client").strip()
    words = Path(croc, "src/codephrase/wordlists")
    names = "README.md", "LICENSE.txt", "google-LICENSE.md"
    section("Word lists in croc", *(words / name for name in names))


if __name__ == "__main__":
    run_script(main)
