#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 Philip Eklöf
#
# SPDX-License-Identifier: MIT

"""Updates the tools and libraries that QROC is built with.

The Makefile calls this as "make update" and gives it the command that builds
the app with Gradle. What to update is set in the variables that doc/updating.md
describes. Without any it only shows which newer versions there are.

Everything that has a signature is checked against the keys in the repository
before it's used. If anything is wrong, the files are put back as they were.
"""

import concurrent.futures
import contextlib
import hashlib
import itertools
import json
import os
import re
import subprocess
import sys
import tempfile
import urllib.parse
from pathlib import Path
from xml.etree import ElementTree

import deps
from deps import (
    DEPS,
    LIST,
    TOOLS,
    XMLNS,
    Stop,
    address,
    fetch,
    file_address,
    listed_files,
    open_url,
    read_tools,
)

KEYS = Path("android/gradle/verification-keyring.keys")
APP = Path("android/app/build.gradle.kts")
PLUGIN = Path("android/build.gradle.kts")
GO_MOD = Path("go.mod")
FILES = (TOOLS, KEYS, LIST, APP, PLUGIN, GO_MOD, Path("go.sum"))

VARIABLES = ("GOLANG", "JAVA", "GRADLE", "SDK", "GOMOD", "ANDROID")


def run(*command):
    """Runs a command and returns its output."""
    result = subprocess.run(command, check=False, stdout=subprocess.PIPE, text=True)
    if result.returncode:
        raise Stop(f"{' '.join(command)} failed")
    return result.stdout


def number(version):
    return [int(part) for part in re.findall(r"\d+", version)]


def order(version):
    """Returns a key that puts betas and the like before the final version."""
    release, suffix = re.findall(r"^\D*([\d.]*)(.*)$", version)[0]
    # Guava has -android and -jre at the end of its final versions.
    final = not re.search(r"-(?!(android|jre)$)", suffix)
    parts = re.findall(r"([a-z]*)(\d*)", suffix.lower())
    return number(release), final, [(word, int(part or 0)) for word, part in parts]


def newest(versions, suffix=""):
    """Returns the highest version, leaving out betas and the like."""
    pattern = r"\d+(\.\d+)*" + re.escape(suffix)
    stable = [v for v in versions if re.fullmatch(pattern, v)]
    if not stable:
        raise Stop("There is no stable version")
    return max(stable, key=order)


def replace(path, old, new):
    text = path.read_text()
    if old not in text:
        raise Stop(f"{path} doesn't contain {old}")
    path.write_text(text.replace(old, new))


# Signatures


def gpg(*arguments):
    # The names of the owners aren't always valid UTF-8.
    return subprocess.run(
        ("gpg", "--batch", *arguments),
        check=False,
        capture_output=True,
        text=True,
        errors="replace",
    )


def key_owners():
    """Maps the fingerprint of every key to that of the main key it's under."""
    owners = {}
    main = None
    listing = gpg("--list-keys", "--with-colons", "--with-subkey-fingerprint")
    for line in listing.stdout.splitlines():
        fields = line.split(":")
        if fields[0] == "pub":
            main = None
        elif fields[0] == "fpr":
            main = main or fields[9]
            owners[fields[9]] = main
    return owners


def fetch_key(key):
    for url in read_tools()["key-servers"]:
        path = f"/pks/lookup?op=get&options=mr&search=0x{key}"
        try:
            data = fetch(url + path, missing_ok=True)
        except Stop as error:
            print(f"Warning: {error}")
            continue
        if data:
            with tempfile.NamedTemporaryFile() as file:
                file.write(data)
                file.flush()
                gpg("--import", file.name)


def signer(name, data, signature):
    """Checks a signature and returns the key that made it and its main key.

    A key that isn't in the repository is downloaded, but whether it's trusted
    is up to the caller. That is mostly because the owner of a key which is
    trusted has added another key under it.
    """
    with tempfile.TemporaryDirectory() as directory:
        file = Path(directory, "file")
        file.write_bytes(data)
        file.with_suffix(".sig").write_bytes(signature)
        for last in (False, True):
            result = gpg("--status-fd", "1", "--verify", f"{file}.sig", str(file))
            valid = re.search(
                r"VALIDSIG (\w+) .*?(\w{40})$", result.stdout, re.MULTILINE
            )
            revoked = "REVKEYSIG" in result.stdout
            if valid and not revoked and result.returncode == 0:
                return valid.groups()
            unknown = re.search(
                r"ERRSIG (\w+) .*?(\w{40})?$", result.stdout, re.MULTILINE
            )
            if not unknown:
                raise Stop(f"The signature of {name} is wrong:\n{result.stderr}")
            key = unknown[2] or unknown[1]
            if last:
                raise Stop(f"{name} is signed with the key {key}, which wasn't found")
            fetch_key(key)


def save_keys():
    """Stores the keys, including new ones, which are trusted by now."""
    options = ("--armor", "--export-options", "export-clean")
    KEYS.write_text(gpg(*options, "--export").stdout)


def approved(main):
    """Says whether the user has asked to trust a main key."""
    wanted = os.environ.get("TRUST", "").upper().replace(" ", "").split(",")
    return main in wanted


def refuse(name, main, whom):
    owner = gpg("--list-keys", main).stdout
    raise Stop(
        f"{name} is signed with a key that isn't trusted for {whom}:\n\n{owner}\n"
        f"If that key is right, run the same command with TRUST={main} added."
    )


# Go, Java, Gradle and the Android SDK


def newest_go(tool):
    versions = fetch(address(tool, "latest"))
    pattern = r"^v0\.0\.1-go(.*)\.linux-amd64$"
    return newest(re.findall(pattern, versions.decode(), re.MULTILINE))


def newest_java(tool, major=None):
    url = address(tool, "latest", major)
    try:
        with open_url(url) as response:
            tag = response.url
    except OSError as error:
        raise Stop(f"{url}: {error}") from error
    return urllib.parse.unquote(tag).rpartition("/jdk-")[2]


def newest_gradle(tool):
    return json.loads(fetch(address(tool, "latest")))["version"]


def update_tool(tools, name, version):
    tool = tools[name]
    if version == tool["version"]:
        return
    if not re.fullmatch(r"\d+([.+]\d+)*", version):
        raise Stop(f"{version} isn't a version of {name}")
    url = address(tool, "url", version)
    print(f"Downloading: {url}")
    data = fetch(url)
    _, main = signer(url, data, fetch(address(tool, "signature", version)))
    if main != tool["key"]:
        if not approved(main):
            refuse(url, main, name)
        tool["key"] = main
    print(f"Verified: gpg signature by trusted key {main}")
    save_keys()
    tool.update(version=version, sha256=hashlib.sha256(data).hexdigest())


def sdk_packages():
    """Maps the directories of the SDK to a version, address and SHA-1."""
    packages = {}
    url = read_tools()["sdk-list"]
    root = ElementTree.fromstring(fetch(url))
    for package in root.iter("remotePackage"):
        directory = "android/" + package.get("path", "").replace(";", "/")
        version = directory.rpartition("/")[2]
        if version.startswith("android-"):
            revision = package.findtext("revision/major")
            version = f"{version.removeprefix('android-')} r{revision}"
        for archive in package.iter("archive"):
            if archive.findtext("host-os") in (None, "linux"):
                packages[directory] = (
                    version,
                    urllib.parse.urljoin(url, archive.findtext("complete/url")),
                    archive.findtext("complete/checksum"),
                )
    return packages


def sdk_versions(packages, kind):
    prefix = f"android/{kind}"
    return [n.removeprefix(prefix) for n in packages if n.startswith(prefix)]


def update_sdk(tools, wanted):
    packages = sdk_packages()
    old = [name for name in tools if name.startswith("android/")]
    platform = next(name for name in old if "/platforms/" in name)
    if wanted != "yes":
        api = platform.rpartition("-")[2].partition(".")[0]
        platform = f"android/platforms/android-{wanted}"
        # The names have two parts since Android 36.1.
        if platform not in packages:
            platform += ".0"
        if not wanted.isdecimal() or platform not in packages:
            raise Stop(f"There is no Android platform {wanted}")
        replace(APP, f"compileSdk = {api}\n", f"compileSdk = {wanted}\n")
    build_tools = newest(sdk_versions(packages, "build-tools/"))
    before = next(name for name in old if "/build-tools/" in name)
    replace(APP, f'"{before.rpartition("/")[2]}"', f'"{build_tools}"')
    old = {name: tools.pop(name) for name in old}
    for name in (platform, f"android/build-tools/{build_tools}"):
        version, url, sha1 = packages[name]
        if name in old and old[name]["url"] == url:
            tools[name] = old[name]
            continue
        print(f"Downloading: {url}")
        data = fetch(url)
        if hashlib.sha1(data).hexdigest() != sha1:
            raise Stop(f"{url} has another checksum than Google's list")
        print("Verified: SHA-1 matches Google's list")
        print("Warning: no signature, as the Android SDK has none")
        sha256 = hashlib.sha256(data).hexdigest()
        tools[name] = {"version": version, "url": url, "sha256": sha256}


def update_tools(wanted):
    data = read_tools()
    tools = data["tools"]
    before = json.dumps(data)
    if version := wanted.get("GOLANG"):
        version = newest_go(tools["go"]) if version == "yes" else version
        update_tool(tools, "go", version)
        # Go refuses to read a module that asks for a later version.
        text = re.sub(r"(?m)^go .*$", f"go {version}", GO_MOD.read_text())
        GO_MOD.write_text(text)
    if version := wanted.get("JAVA"):
        if version == "yes":
            version = newest_java(tools["java"])
        elif version.isdecimal():
            version = newest_java(tools["java"], version)
        update_tool(tools, "java", version)
    if version := wanted.get("GRADLE"):
        version = newest_gradle(tools["gradle"]) if version == "yes" else version
        update_tool(tools, "gradle", version)
    if version := wanted.get("SDK"):
        update_sdk(tools, version)
    if json.dumps(data) != before:
        TOOLS.write_text(json.dumps(data, indent=2, sort_keys=True) + "\n")
        deps.download()


# Go modules


def required_modules():
    """Lists the modules that go.mod names.

    The second list only has those that the code uses itself.
    """
    required = json.loads(run("go", "mod", "edit", "-json"))["Require"]
    direct = [module for module in required if not module.get("Indirect")]
    return [m["Path"] for m in required], [m["Path"] for m in direct]


def update_modules(wanted):
    """Lets Go update modules, which it checks with its checksum database.

    A single one is only updated if go.mod names it already.
    """
    required, modules = required_modules()
    if wanted != "all":
        name = wanted.partition("@")[0]
        if name not in required:
            raise Stop(f"go.mod doesn't name the module {name}")
        modules = [wanted]
    modules = [m if "@" in m else m + "@latest" for m in modules]
    run("go", "get", "--", *modules)
    run("go", "mod", "tidy")


# Android libraries


def declared_libraries():
    """Maps libraries to their file, text, version and group to update together."""
    found = {}
    pattern = r'(constraints\s*\{\s*implementation\()?"([^":]+:[^":]+):([^":]+)"'
    for match in re.finditer(pattern, APP.read_text()):
        constraint, name, version = match.groups()
        # CameraX libraries move together. Constraints only apply to one module.
        group = name if constraint else name.partition(":")[0]
        found[name] = (APP, match[0], version, group)
    for match in re.finditer(r'id\("(.+?)"\) version "(.+?)"', PLUGIN.read_text()):
        found[match[1]] = (PLUGIN, match[0], match[2], match[1])
    return found


def newest_library(library, old):
    group, _, module = library.partition(":")
    module = module or f"{group}.gradle.plugin"
    url = file_address("", group, module, "").rpartition(f"/{module}/")[0]
    data = fetch(f"{url}/{module}/maven-metadata.xml")
    # Guava publishes separate Android and JRE releases in the same list.
    suffix = re.search(r"-(android|jre)$", old)
    versions = (v.text for v in ElementTree.fromstring(data).iter("version"))
    return newest(versions, suffix[0] if suffix else "")


def runtime_version(name):
    """Asks the installed Gradle which version the app uses."""
    report = run(
        str(DEPS / "gradle/bin/gradle"),
        "-p",
        "android",
        "--offline",
        "-q",
        "--console=plain",
        ":app:dependencyInsight",
        "--configuration",
        "debugRuntimeClasspath",
        "--dependency",
        name,
    )
    # The heading has the selected version. Later lines may show older requests
    # followed by an arrow and the selected version.
    match = re.search(
        rf"^{re.escape(name)}:([\w.-]+)(?: \(.*\))?$", report, re.MULTILINE
    )
    if not match:
        raise Stop(f"Gradle didn't find {name} in the app's runtime dependencies")
    return match[1]


def check_minimum(name, version, minimum=None):
    """Rejects a lower minimum when another dependency keeps the version up."""
    current = runtime_version(name)
    # When Gradle selected our minimum, lowering it may lower the version too.
    if minimum is not None and order(current) <= order(minimum):
        return current
    if version and order(version) < order(current):
        raise Stop(
            f"The app already uses {name}:{current}. "
            f"A minimum of {version} would leave that version unchanged."
        )
    return current


def android_target(wanted, libraries):
    """Splits a library or plugin name from its optional version."""
    if wanted == "all" or wanted in libraries:
        return wanted, None
    name, version = wanted, None
    base, _, value = wanted.rpartition(":")
    if base in libraries or wanted.count(":") == 2:
        name, version = base, value
    if (name not in libraries and not re.fullmatch(r"[\w.-]+:[\w.-]+", name)) or (
        version is not None and not re.fullmatch(r"[\w.-]+", version)
    ):
        raise Stop(
            f"Invalid ANDROID={wanted}. Choose all, {', '.join(libraries)} "
            "or an indirect library as GROUP:NAME."
        )
    return name, version


def change_versions(wanted):
    """Writes the wanted versions to the build files."""
    libraries = declared_libraries()
    name, version = android_target(wanted, libraries)
    if name != "all" and name not in libraries:
        old = check_minimum(name, version)
        new = version or max(old, newest_library(name, old), key=order)
        if new != old:
            line = f'    constraints {{ implementation("{name}:{new}") }}\n'
            start = "dependencies {\n"
            replace(APP, start, start + line)
        return
    target = None if name == "all" else libraries[name][3]
    for library, (path, text, old, group) in libraries.items():
        if target is None or group == target:
            if version and text.startswith("constraints"):
                check_minimum(library, version, minimum=old)
            new = version or max(old, newest_library(library, old), key=order)
            replace(path, text, text.removesuffix(f'{old}"') + f'{new}"')


def listed_versions(files):
    """Maps each library to the versions that its files have."""
    versions = {}
    for _, group, module, version in sorted(files):
        old = versions.setdefault((group, module), [])
        if version not in old:
            old.append(version)
    return versions


def is_trusted(text, main, group):
    """Says whether Gradle's list trusts a main key for a group."""
    owners = key_owners()
    for key in ElementTree.fromstring(text).iterfind(".//v:trusted-key", XMLNS):
        if owners.get(key.get("id")) != main:
            continue
        for scope in (key, *key):
            pattern = scope.get("group")
            if pattern == group:
                return True
            if pattern and scope.get("regex") == "true" and re.search(pattern, group):
                return True
    return False


def refused_files(output):
    """Finds the files in Gradle's message, which has a line for each or one."""
    pattern = r"(?:- |: )(\S+) \(([^:\s]+):([^:\s]+):([^:\s)]+)\) from repository"
    return set(re.findall(pattern, output))


def check_file(file, text, before):
    """Checks a file's signature with the keys that Gradle's list trusts.

    Returns the file's checksum, if it is signed, and what has to be added to the
    list if the user has asked to trust the key. It stops if the file has no
    signature, but the version before had one.
    """
    name, group, module, version = file
    url = file_address(name, group, module, version)
    data = fetch(url)
    signature = fetch(url + ".asc", missing_ok=True)
    line = ""
    if signature:
        _, main = signer(url, data, signature)
        if not is_trusted(text, main, group):
            if not approved(main):
                refuse(url, main, group)
            line = f'         <trusted-key id="{main}" group="{group}"/>\n'
    else:
        # The servers have signatures for all files of a version or for none,
        # and every version has a POM.
        for old in before.get((group, module), ()):
            pom = file_address(f"{module}-{old}.pom", group, module, old)
            if fetch(pom + ".asc", missing_ok=True):
                raise Stop(f"{url} has no signature, but version {old} had one")
        print(f"Warning: no signature: {url}")
    return hashlib.sha256(data).hexdigest(), bool(signature), line


def write_list(text, files, keys=()):
    """Writes Gradle's list with these files instead of those that it had."""
    text = re.sub(r"(?s) *<component .*?</component>\n", "", text)
    end = "      </trusted-keys>\n"
    text = text.replace(end, "".join(sorted(keys)) + end)
    components = ""
    libraries = itertools.groupby(
        sorted(files, key=lambda f: (f[1:], f[0])), lambda f: f[1:]
    )
    for (group, module, version), names in libraries:
        components += (
            f'      <component group="{group}" name="{module}" version="{version}">\n'
        )
        for file in names:
            components += (
                f'         <artifact name="{file[0]}">\n'
                f'            <sha256 value="{files[file]}"/>\n'
                "         </artifact>\n"
            )
        components += "      </component>\n"
    end = "   </components>\n"
    LIST.write_text(text.replace(end, components + end))


def committed_list():
    return run("git", "show", f"HEAD:{LIST}")


def known_files(committed, text):
    """Returns the files of both lists, which must agree on their checksums.

    The list lacks files if an earlier update was killed, but Git has them all.
    """
    committed, files = listed_files(committed), listed_files(text)
    for file in sorted(committed.keys() & files.keys()):
        if committed[file] != files[file]:
            raise Stop(f"{LIST} has another checksum for {file[0]} than Git has")
    return committed | files


@contextlib.contextmanager
def without_libraries():
    """Moves the libraries aside, and puts them back if the update fails.

    Gradle would look for a library's other files only among them. They stay
    aside after an update, as it may still be stopped and reverted.
    """
    current, old = DEPS / "maven", DEPS / "maven.old"
    with deps.lock():
        # An update that was killed after its download may have left this.
        deps.remove(old)
        if current.exists():
            current.rename(old)
    try:
        yield
    except BaseException:
        with deps.lock():
            if old.exists():
                deps.remove(current, old)
        raise


def update_list(gradle):
    """Finds out which files Gradle needs and writes their checksums.

    Gradle refuses a file that isn't in its list before it uses it, but doesn't
    find all of them at once. The list therefore starts empty and gets what
    Gradle has refused until the build works. A file that was in the list has to
    be the same as before, and the signatures of the others are checked.
    """
    print("Resolving: Android libraries (takes a few minutes)")
    text = LIST.read_text()
    known = known_files(committed_list(), text)
    before = listed_versions(known)
    # The licences are checked at the end, as they may have to be added.
    options = ("-x", "checkLicences", "--refresh-dependencies")
    verbose = "-Dorg.gradle.dependency.verification.console=verbose"
    files = {}
    keys = set()
    while True:
        write_list(text, files, keys)
        result = subprocess.run(
            (*gradle, *options, verbose),
            check=False,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
        )
        if result.returncode == 0:
            break
        refused = refused_files(result.stdout)
        for file in refused & files.keys():
            raise Stop(f"{file_address(*file)} has another checksum than it should")
        if not refused:
            raise Stop(f"{result.stdout}\nGradle failed")
        files |= {file: known[file] for file in refused & known.keys()}
        new = sorted(refused - known.keys())
        print(f"Resolving: {len(refused)} more files, {len(new)} new")
        with concurrent.futures.ThreadPoolExecutor(16) as pool:
            results = pool.map(lambda file: check_file(file, text, before), new)
            signatures = 0
            for file, (sha256, signed, line) in zip(new, results, strict=True):
                files[file] = sha256
                signatures += signed
                if line:
                    keys.add(line)
        if signatures:
            print(f"Verified: gpg signatures of {signatures} new files")
        if signatures < len(new):
            print(f"Warning: {len(new) - signatures} new files have no signature")
    print(f"Verified: SHA-256 of all {len(files)} files")
    save_keys()
    after = listed_versions(files)
    for library in sorted(before.keys() | after.keys()):
        old, new = (", ".join(v.get(library, ["none"])) for v in (before, after))
        if old != new:
            print(f"Changed: {':'.join(library)} {old} -> {new}")


# The command


def show():
    """Prints what could be updated, and how."""
    tools = read_tools()["tools"]
    go, java, gradle = (tools[name] for name in ("go", "java", "gradle"))
    rows = [
        ("Go", go["version"], newest_go(go), "GOLANG=yes"),
        ("Java", java["version"], newest_java(java), "JAVA=yes"),
        ("Gradle", gradle["version"], newest_gradle(gradle), "GRADLE=yes"),
    ]
    packages = sdk_packages()
    platform = next(name for name in tools if "/platforms/" in name)
    build_tools = next(name for name in tools if "/build-tools/" in name)
    old, new = tools[platform]["version"], packages[platform][0]
    rows.append(("Android platform", old, new, "SDK=yes"))
    old = str(number(old)[0])
    new = str(number(newest(sdk_versions(packages, "platforms/android-")))[0])
    rows.append(("Android platform", old, new, f"SDK={new}"))
    new = newest(sdk_versions(packages, "build-tools/"))
    rows.append(("Android build tools", tools[build_tools]["version"], new, "SDK=yes"))
    template = "{{.Path}} {{.Version}} {{with .Update}}{{.Version}}{{end}}"
    _, modules = required_modules()
    listing = run("go", "list", "-m", "-u", "-f", template, *modules)
    for line in listing.splitlines():
        name, old, new = line.split(" ")
        rows.append((name, old, new or old, f"GOMOD={name}"))
    for name, (_, _, old, _) in declared_libraries().items():
        rows.append((name, old, newest_library(name, old), f"ANDROID={name}"))
    rows = [row for row in rows if order(row[2]) > order(row[1])]
    if not rows:
        print("Everything is up to date")
        return
    print("Nothing has been updated. These updates are available, each with the")
    print("command that installs it:\n")
    for name, old, new, variable in rows:
        print(f"{name} {old} -> {new}\n    make update {variable}")


def update(wanted, gradle):
    # The offline query needs the Gradle version that matches the local files.
    if "ANDROID" in wanted:
        change_versions(wanted["ANDROID"])
    if wanted.keys() & {"GOLANG", "JAVA", "GRADLE", "SDK"}:
        update_tools(wanted)
    if "GOMOD" in wanted:
        update_modules(wanted["GOMOD"])
    # Another version of Gradle may need other files too.
    if wanted.keys() & {"ANDROID", "GRADLE"}:
        with without_libraries():
            update_list(gradle)
            deps.download()
        return
    deps.download()


def main(gradle):
    # The commands below don't belong to the make that has called this.
    os.environ.pop("MAKEFLAGS", None)
    wanted = {name: os.environ[name] for name in VARIABLES if os.environ.get(name)}
    if not wanted:
        show()
        return
    before = {path: path.read_bytes() for path in FILES}
    with tempfile.TemporaryDirectory() as home:
        os.environ["GNUPGHOME"] = home
        gpg("--import", str(KEYS))
        try:
            update(wanted, gradle)
        except BaseException:
            for path, data in before.items():
                path.write_bytes(data)
            print("Reverted: all versions are as they were", file=sys.stderr)
            raise
    # From here on nothing puts the old versions back.
    with deps.lock():
        deps.remove(DEPS / "maven.old")
    if all(path.read_bytes() == data for path, data in before.items()):
        print("Unchanged: there was nothing to update")
        return
    for command in (("make", "-j", "check"), ("make", "apk-debug")):
        if subprocess.run(command, check=False).returncode:
            raise Stop(
                f"The versions have been updated, but {' '.join(command)} fails.\n"
                "Fix that, or undo the update with git."
            )
    subprocess.run(("git", "--no-pager", "diff", "--stat"), check=False)
    print("Done: try the app before you commit the update")


if __name__ == "__main__":
    deps.run_script(lambda: main(sys.argv[1:]))
