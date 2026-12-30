#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 Philip Eklöf
#
# SPDX-License-Identifier: MIT

"""Checks an APK's signature against the QROC release certificate."""

import hashlib
import re
import ssl
import subprocess
import sys
from pathlib import Path

from deps import DEPS, Stop, read_tools, run_script


def verify(apk):
    if not apk.is_file():
        raise Stop(f"{apk} is missing. See doc/releasing.md to sign it.")
    tools = read_tools()["tools"]
    directory = next(name for name in tools if name.startswith("android/build-tools/"))
    verifier = DEPS / directory / "apksigner"
    if not verifier.is_file():
        raise Stop(f"Run make deps to install {verifier}.")

    result = subprocess.run(
        [
            verifier,
            "-J-enable-native-access=ALL-UNNAMED",
            "verify",
            "--verbose",
            "--print-certs-pem",
            "--in",
            apk,
        ],
        check=False,
        stdout=subprocess.PIPE,
        text=True,
    )
    if result.returncode:
        raise Stop(f"apksigner could not verify {apk}.")

    counts = re.findall(r"^Number of signers: (.*)$", result.stdout, re.MULTILINE)
    certificates = re.findall(
        r"^-----BEGIN CERTIFICATE-----$.*?^-----END CERTIFICATE-----$",
        result.stdout,
        re.MULTILINE | re.DOTALL,
    )
    if counts != ["1"] or len(certificates) != 1:
        raise Stop("Expected one signer with one certificate.")

    try:
        expected = Path("signing/cert.pem").read_text().strip()
    except OSError as error:
        raise Stop(f"Cannot read signing/cert.pem: {error}") from error
    if certificates[0] != expected:
        raise Stop("The signing certificate does not match signing/cert.pem.")
    digest = hashlib.sha256(ssl.PEM_cert_to_DER_cert(expected)).hexdigest()
    print(f"Verified {apk} with the QROC release certificate.")
    print(f"Certificate SHA-256: {digest}")


if __name__ == "__main__":
    run_script(lambda: verify(Path(sys.argv[1])))
