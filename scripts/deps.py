#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 Philip Eklöf
#
# SPDX-License-Identifier: MIT

"""Downloads everything that a build of QROC needs to deps/.

The Makefile calls this and sets the variables that make Go and Gradle use that
directory. Nothing is written there unless it has the right checksum. That also
goes for the files in downloads/, which come from another computer.
"""

import argparse
import concurrent.futures
import contextlib
import fcntl
import hashlib
import http.client
import io
import json
import os
import platform
import re
import shutil
import subprocess
import sys
import tarfile
import urllib.error
import urllib.request
import zipfile
from pathlib import Path
from xml.etree import ElementTree

TOOLS = Path("tools.json")
LIST = Path("android/gradle/verification-metadata.xml")
DEPS = Path("deps")
DOWNLOADS = Path("downloads")
XMLNS = {"v": "https://schema.gradle.org/dependency-verification"}

# Google's own installer writes this next to an Android platform. Gradle doesn't
# find platforms from 36.1 on without it.
PACKAGE = """\
<r:repository
    xmlns:r="http://schemas.android.com/repository/android/common/02"
    xmlns:s="http://schemas.android.com/sdk/android/repo/repository2/03"
    xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
  <localPackage path="platforms;android-{0}">
    <type-details xsi:type="s:platformDetailsType">
      <api-level>{0}</api-level><codename/>
      <base-extension>true</base-extension><layoutlib api="15"/>
    </type-details>
    <revision><major>1</major></revision>
    <display-name>Android SDK Platform {0}</display-name>
  </localPackage>
</r:repository>
"""


class Stop(Exception):
    """Ends the script with a message."""


def read_tools():
    return json.loads(TOOLS.read_text())


def open_url(url):
    response = urllib.request.urlopen(url, timeout=60)
    if not response.url.startswith("https://"):
        raise Stop(f"{url} leads to {response.url}, which isn't encrypted")
    return response


def fetch(url, missing_ok=False):
    """Returns what is at the address, or None if it's missing and may be."""
    try:
        with open_url(url) as response:
            return response.read()
    except urllib.error.HTTPError as error:
        if missing_ok and error.code == 404:
            return None
        raise Stop(f"{url}: {error}") from error
    except (OSError, http.client.HTTPException) as error:
        raise Stop(f"{url}: {error}") from error


def saved_path(url):
    """Returns where make downloads saves what is at the address."""
    return DOWNLOADS / url.removeprefix("https://")


def fetch_checked(url, sha256):
    """Returns the saved file or downloads it. Both must have the checksum."""
    saved = saved_path(url)
    source, data = (saved, saved.read_bytes()) if saved.exists() else (url, fetch(url))
    if hashlib.sha256(data).hexdigest() != sha256:
        raise Stop(f"{source} has the wrong checksum")
    return data


def fetch_libraries(files):
    """Gets several Android libraries at once.

    This takes the address, the checksum and the new path of each file.
    """
    verb = "Checking" if DOWNLOADS.exists() else "Downloading"
    print(f"{verb}: Android libraries ({len(files)} files)")

    def get(url, sha256, path):
        data = fetch_checked(url, sha256)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)

    with concurrent.futures.ThreadPoolExecutor(16) as pool:
        jobs = [pool.submit(get, *file) for file in files]
        try:
            for job in concurrent.futures.as_completed(jobs):
                job.result()
        except BaseException:
            pool.shutdown(cancel_futures=True)
            raise
    print(f"Verified: SHA-256 matches {LIST}")


def address(tool, kind, version=None):
    """Fills in one of a tool's addresses."""
    version = version or tool["version"]
    return tool[kind].format_map(
        {
            "version": version,
            "version_": version.replace("+", "_"),
            "major": re.split(r"\D", version)[0],
        }
    )


def file_path(name, group, module, version):
    """Returns the path of an Android library's file on a Maven server."""
    # A few files have another name on the server.
    if not name.startswith(f"{module}-{version}"):
        name = f"{module}-{version}.{name.rpartition('.')[2]}"
    return f"{group.replace('.', '/')}/{module}/{version}/{name}"


def file_address(name, group, module, version):
    google = re.match(r"(androidx|com\.android)(\.|$)", group)
    server = read_tools()["maven"]["google" if google else "central"]
    return server + file_path(name, group, module, version)


def listed_files(text):
    """Maps each file in Gradle's list to its checksum.

    A file is its name and the group, name and version of its library.
    """
    files = {}
    for component in ElementTree.fromstring(text).iterfind(".//v:component", XMLNS):
        library = [component.get(key) for key in ("group", "name", "version")]
        for artifact in component.iterfind("v:artifact", XMLNS):
            (checksum,) = artifact.iterfind("v:sha256", XMLNS)
            file = (artifact.get("name"), *library)
            if file in files:
                raise Stop(f"{LIST} has {file[0]} twice")
            files[file] = checksum.get("value")
    return files


def unpack(data, directory):
    """Unpacks a zip or tar.gz file, with the permissions that it has."""
    file = io.BytesIO(data)
    if not zipfile.is_zipfile(file):
        file.seek(0)
        with tarfile.open(fileobj=file, mode="r:gz") as archive:
            archive.extractall(directory, filter="data")
        return
    with zipfile.ZipFile(file) as archive:
        for info in archive.infolist():
            path = archive.extract(info, directory)
            if info.external_attr >> 16 & 0o100:
                os.chmod(path, 0o755)


def remove(directory, replacement=None):
    """Removes a directory, and moves its replacement there if it has one.

    The replacement must be complete. The old directory is moved away before
    it's deleted, as half of it must never look like all of it.
    """
    removed = DEPS / "removed"
    shutil.rmtree(removed, ignore_errors=True)
    if directory.exists():
        directory.rename(removed)
    if replacement:
        replacement.rename(directory)
    if removed.exists():
        shutil.rmtree(removed)


def fetch_tool(name, tool):
    url = address(tool, "url")
    saved = saved_path(url)
    print(f"Checking: {saved}" if saved.exists() else f"Downloading: {url}")
    if name.startswith("android/"):
        print("License terms: https://developer.android.com/studio/terms")
    data = fetch_checked(url, tool["sha256"])
    print(f"Verified: SHA-256 matches {TOOLS}")
    return data


def get_tool(name, tool):
    """Puts a tool in deps/, unless that has been done before."""
    target = DEPS / name
    done = target / ".sha256"
    if done.exists() and done.read_text().strip() == tool["sha256"]:
        return
    data = fetch_tool(name, tool)
    temporary = DEPS / "tmp"
    shutil.rmtree(temporary, ignore_errors=True)
    unpack(data, temporary)
    # The archives have a single directory at the top.
    (top,) = temporary.iterdir()
    if "/platforms/" in name:
        api = name.rpartition("-")[2]
        (top / "package.xml").write_text(PACKAGE.format(api))
    (top / done.name).write_text(tool["sha256"] + "\n")
    if name.startswith("android/"):
        # Only one version of each part of the Android SDK is kept.
        top.rename(temporary / target.name)
        target.parent.parent.mkdir(exist_ok=True)
        remove(target.parent, temporary)
    else:
        # The tools for recording are in a directory of their own, and the system
        # image is several levels down.
        target.parent.mkdir(parents=True, exist_ok=True)
        remove(target, top)
        temporary.rmdir()


def is_file_with(path, data):
    return path.exists() and path.read_bytes() == data


def get_libraries():
    """Downloads the files that Gradle has written down in its list.

    They go to a directory that is laid out like the servers they come from.
    """
    wanted = LIST.read_bytes()
    current, old = DEPS / "maven", DEPS / "maven.old"
    if is_file_with(current / "list.xml", wanted):
        return
    # An update that was stopped may have left the right ones there.
    if is_file_with(old / "list.xml", wanted):
        remove(current, old)
        return
    files = listed_files(wanted)
    temporary = DEPS / "tmp"
    shutil.rmtree(temporary, ignore_errors=True)
    fetch_libraries(
        [
            (file_address(*file), sha256, temporary / file_path(*file))
            for file, sha256 in files.items()
        ]
    )
    (temporary / "list.xml").write_bytes(wanted)
    remove(current, temporary)


def save_originals():
    """Saves the original files for a computer without internet access.

    They replace those from the last time, which are only downloaded again if
    they have changed.
    """
    temporary = DEPS / "tmp"
    for name, tool in read_tools()["tools"].items():
        data = fetch_tool(name, tool)
        path = temporary / saved_path(address(tool, "url"))
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)
    libraries = []
    for file, sha256 in listed_files(LIST.read_bytes()).items():
        url = file_address(*file)
        libraries.append((url, sha256, temporary / saved_path(url)))
    fetch_libraries(libraries)
    # Go keeps what it downloads in the same way as a server for modules.
    cache = temporary.absolute() / "gomod"
    print("Downloading: Go modules")
    environment = {**os.environ, "GOMODCACHE": str(cache)}
    subprocess.run(("go", "mod", "download"), check=True, env=environment)
    print("Verified: checksums match go.sum")
    (cache / "cache/download").rename(temporary / DOWNLOADS / "gomod")
    remove(DOWNLOADS, temporary / DOWNLOADS)
    shutil.rmtree(temporary)


@contextlib.contextmanager
def lock():
    """Waits until no other build downloads anything, and makes others wait.

    All that changes something in deps/ needs this, as the directories for what
    isn't complete are the same for all.
    """
    # This locks the directory itself, which needs no other file in it.
    directory = os.open(DEPS, os.O_RDONLY)
    try:
        fcntl.flock(directory, fcntl.LOCK_EX)
        yield
    finally:
        os.close(directory)


def download(*, go_only=False, save=False):
    if (platform.system(), platform.machine()) != ("Linux", "x86_64"):
        raise Stop("The downloads are for 64-bit Linux on x86 only")
    os.umask(0o022)
    DEPS.mkdir(exist_ok=True)
    # Two of these run at once with make -j receiver deps.
    with lock():
        # A download that was stopped may have left these.
        for name in ("removed", "tmp"):
            shutil.rmtree(DEPS / name, ignore_errors=True)
        if go_only or save:
            get_tool("go", read_tools()["tools"]["go"])
            if save:
                save_originals()
            return
        for name, tool in read_tools()["tools"].items():
            get_tool(name, tool)
        # Go only downloads those that are missing, but checks all of them.
        print("Checking: Go modules")
        subprocess.run(("go", "mod", "download"), check=True)
        print("Verified: checksums match go.sum")
        get_libraries()


def run_script(main):
    """Runs a script from the top of the repository and prints its errors."""
    os.chdir(Path(__file__).parent.parent)
    # Keep the messages in order with those of the commands.
    if isinstance(sys.stdout, io.TextIOWrapper):
        sys.stdout.reconfigure(line_buffering=True)
    try:
        main()
    except (Stop, subprocess.CalledProcessError) as error:
        sys.exit(f"Error: {error}")
    except KeyboardInterrupt:
        sys.exit(130)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--go-only", action="store_true", help="Download only Go.")
    parser.add_argument(
        "--save", action="store_true", help="Save the original files in downloads/."
    )
    args = parser.parse_args()
    run_script(lambda: download(go_only=args.go_only, save=args.save))
