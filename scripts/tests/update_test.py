# SPDX-FileCopyrightText: 2026 Philip Eklöf
#
# SPDX-License-Identifier: MIT

"""Tests update.py without the network, with keys that are made for it."""

import contextlib
import functools
import hashlib
import io
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import update

LIST = """<verification-metadata xmlns="https://schema.gradle.org/dependency-verification">
   <configuration>
      <trusted-keys>
         <trusted-key id="KEY" group="^org[.]known($|([.].*))" regex="true"/>
      </trusted-keys>
   </configuration>
   <components>
      <component group="org.known" name="lib" version="1.0">
         <artifact name="lib-1.0.jar">
            <sha256 value="0"/>
         </artifact>
      </component>
   </components>
</verification-metadata>
"""


# Refuses the files that it's given unless the list has their checksums, one at
# a time, as Gradle doesn't find all of them at once either.
GRADLE = """
import pathlib, sys
text = pathlib.Path(sys.argv[1]).read_text()
for argument in sys.argv[2:]:
    if argument.startswith("-"):
        break
    name, group, module, version, data = argument.split(":")
    if f'"{name}">\\n            <sha256 value="{data}"' not in text:
        sys.exit(f"failed: {name} ({group}:{module}:{version}) from repository X")
"""


class Versions(unittest.TestCase):
    def test_newest(self):
        versions = ["1.9.0", "1.10.0", "2.0.0-beta1", "1.10", "2.0-rc1"]
        self.assertEqual(update.newest(versions), "1.10.0")
        with self.assertRaises(update.Stop):
            update.newest(["1.0-alpha"])

    def test_order(self):
        for older, newer in (
            ("1.7.0-rc01", "1.7.0"),
            ("1.7.0-alpha05", "1.7.0-beta01"),
            ("1.7.0-beta02", "1.7.0-rc01"),
            ("1.7.0-rc02", "1.7.0-rc10"),
            ("1.7.0", "1.7.1-alpha01"),
            ("33.8.0-android-rc1", "33.8.0-android"),
            ("33.8.0-android", "33.10.0-android"),
            ("25.0.5+9", "25.0.5+11"),
            ("25.0.5+11", "25.0.5.1+2"),
            ("37 r1", "37 r2"),
            (
                "v0.0.0-20261010101010-ffffffffffff",
                "v0.0.0-20261111111111-000000000000",
            ),
            ("v0.0.0-20261111111111-000000000000", "v0.1.0"),
            ("v2.9.0+incompatible", "v2.10.0+incompatible"),
        ):
            with self.subTest(newer):
                self.assertLess(update.order(older), update.order(newer))
        self.assertEqual(update.order("1.7.0"), update.order("1.7.0"))

    def test_final_release(self):
        # A beta is updated to the final version, also for a whole group.
        rc = '"a.b:c:1.7.0-rc01" "a.b:d:1.7.0-rc01"'
        metadata = """<versions><version>1.7.0-rc01</version>
            <version>1.7.0</version></versions>"""
        with tempfile.TemporaryDirectory() as directory:
            app, plugin = Path(directory, "app"), Path(directory, "plugin")
            app.write_text(rc)
            plugin.write_text("")
            with (
                mock.patch.multiple(update, APP=app, PLUGIN=plugin),
                mock.patch.object(update, "fetch", return_value=metadata),
            ):
                update.change_versions("a.b:c")
            self.assertEqual(app.read_text(), rc.replace("-rc01", ""))

    def test_library_versions(self):
        versions = [
            "33.9-android",
            "33.10-android",
            "33.11-jre",
            "33.12",
            "34.0-beta-android",
            "34.0-android-rc1",
            "34.0-rc1",
        ]
        metadata = (
            "<versions>"
            + "".join(f"<version>{v}</version>" for v in versions)
            + "</versions>"
        )
        for old, expected in (
            ("33.3-android", "33.10-android"),
            ("33.3-jre", "33.11-jre"),
            ("33.3", "33.12"),
        ):
            with (
                self.subTest(old),
                mock.patch.object(update, "fetch", return_value=metadata),
            ):
                self.assertEqual(update.newest_library("a.b:c", old), expected)

    def test_indirect_library(self):
        name = "com.google.guava:guava"
        report = f"""{name}:33.3.1-android (by constraint)
   Variant androidRuntimeElements:
{name}:32.0.1-android -> 33.3.1-android
"""
        app = 'dependencies {\n    implementation("com.google.guava:other:1.0")\n}\n'
        metadata = """<versions><version>1.0</version>
            <version>33.8.0-android</version><version>33.9.0-jre</version>
        </versions>"""
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory, "app")
            path.write_text(app)
            with (
                mock.patch.object(update, "APP", path),
                mock.patch.object(update, "run", return_value=report) as gradle,
                mock.patch.object(update, "fetch", return_value=metadata) as fetch,
            ):
                update.change_versions(name)
                self.assertIn("debugRuntimeClasspath", gradle.call_args.args)
                constraint = (
                    f'constraints {{ implementation("{name}:33.8.0-android") }}'
                )
                self.assertIn(constraint, path.read_text())
                gradle.return_value = f"{name}:33.8.0-android (by constraint)"
                update.change_versions(f"{name}:33.7.2-android")
                self.assertIn(f"{name}:33.7.2-android", path.read_text())
                gradle.return_value = f"{name}:33.7.2-android (by constraint)"
                update.change_versions(f"{name}:33.8.1-android")
                self.assertIn(f"{name}:33.8.1-android", path.read_text())
                self.assertIn("com.google.guava:other:1.0", path.read_text())
                fetch.return_value = metadata.replace("33.8.0", "33.8.2")
                update.change_versions("all")
                update.change_versions("com.google.guava:other:2.0")
                self.assertEqual(gradle.call_count, 3)
                text = path.read_text()
                self.assertEqual(text.count(name), 1)
                self.assertIn(f"{name}:33.8.2-android", text)
                self.assertIn("com.google.guava:other:2.0", text)

    def test_indirect_version(self):
        for requested, changed in (("2.0", True), ("1.0", False)):
            with self.subTest(requested), tempfile.TemporaryDirectory() as directory:
                path = Path(directory, "app")
                app = "dependencies {\n}\n"
                path.write_text(app)
                with (
                    mock.patch.object(update, "APP", path),
                    mock.patch.object(update, "run", return_value="x.y:z:1.0\n"),
                    mock.patch.object(update, "fetch", side_effect=AssertionError),
                ):
                    update.change_versions(f"x.y:z:{requested}")
                self.assertEqual(path.read_text() != app, changed)
                if changed:
                    self.assertIn('implementation("x.y:z:2.0")', path.read_text())

    def test_combined_gradle_update(self):
        events = []

        def query(*args):
            self.assertIn("--offline", args)
            events.append("query")
            return "androidx.core:core:1.18.0\n"

        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory, "app")
            path.write_text("dependencies {\n}\n")
            with (
                mock.patch.multiple(
                    update,
                    APP=path,
                    DEPS=Path(directory),
                    run=query,
                    update_tools=lambda _: events.append("install"),
                    update_list=lambda _: events.append("resolve"),
                    newest_library=lambda *_: "1.19.0",
                ),
                mock.patch.object(update.deps, "DEPS", Path(directory)),
                mock.patch.object(update.deps, "download"),
            ):
                update.update({"GRADLE": "yes", "ANDROID": "androidx.core:core"}, ())
            self.assertEqual(events, ["query", "install", "resolve"])
            self.assertIn("androidx.core:core:1.19.0", path.read_text())

    def test_failed_update(self):
        # An offline build needs the libraries that match the old versions.
        def query(_):
            self.assertTrue((update.DEPS / "maven/list.xml").exists())

        def resolve(error, _):
            self.assertFalse((update.DEPS / "maven").exists())
            if error:
                raise error

        def download(error):
            (update.DEPS / "maven").mkdir()
            (update.DEPS / "maven/list.xml").write_text("new")
            if error:
                raise error

        for name, resolved, downloaded, expected in (
            ("resolving", update.Stop("Gradle failed"), None, "old"),
            ("interrupted", KeyboardInterrupt(), None, "old"),
            ("download", None, update.Stop("no network"), "old"),
            ("success", None, None, "new"),
        ):
            with (
                self.subTest(name),
                tempfile.TemporaryDirectory() as directory,
                mock.patch.multiple(
                    update,
                    DEPS=Path(directory),
                    change_versions=query,
                    update_list=functools.partial(resolve, resolved),
                ),
                mock.patch.multiple(
                    update.deps,
                    DEPS=Path(directory),
                    download=functools.partial(download, downloaded),
                ),
            ):
                maven, old = Path(directory, "maven"), Path(directory, "maven.old")
                maven.mkdir()
                (maven / "list.xml").write_text("old")
                # An earlier update that was killed has left this.
                old.mkdir()
                if expected == "old":
                    with self.assertRaises((update.Stop, KeyboardInterrupt)):
                        update.update({"ANDROID": "all"}, ())
                else:
                    update.update({"ANDROID": "all"}, ())
                self.assertEqual((maven / "list.xml").read_text(), expected)
                left = list(Path(directory).iterdir())
                self.assertCountEqual(
                    left, [maven] if expected == "old" else [maven, old]
                )
                if expected == "new":
                    self.assertEqual((old / "list.xml").read_text(), "old")

    def test_lower_minimum(self):
        name = "androidx.core:core"
        constraint = f'    constraints {{ implementation("{name}:1.8.0") }}\n'
        for line, requested in (
            ("", "1.9.0"),
            (constraint, "1.9.0"),
            (constraint, "1.7.0"),
        ):
            with (
                self.subTest(line, requested=requested),
                tempfile.TemporaryDirectory() as directory,
            ):
                path = Path(directory, "app")
                app = "dependencies {\n" + line + "}\n"
                path.write_text(app)
                with (
                    mock.patch.object(update, "APP", path),
                    mock.patch.object(update, "run", return_value=f"{name}:1.18.0\n"),
                    mock.patch.object(update, "update_list") as resolve,
                    mock.patch.object(update.deps, "download"),
                    self.assertRaisesRegex(update.Stop, "androidx.core:core:1.18.0"),
                ):
                    update.update({"ANDROID": f"{name}:{requested}"}, ())
                resolve.assert_not_called()
                self.assertEqual(path.read_text(), app)

    def test_invalid_android_option(self):
        with (
            mock.patch.object(update, "run", side_effect=AssertionError),
            mock.patch.object(update, "declared_libraries", return_value={"a.b:c": ()}),
            self.assertRaisesRegex(update.Stop, "yes.*all, a.b:c"),
        ):
            update.change_versions("yes")

    def test_absent_library(self):
        for report in ("No dependencies matching", "x.y:z:1.0 FAILED", "x.y:zz:1.0"):
            with (
                self.subTest(report),
                mock.patch.object(update, "run", return_value=report),
                mock.patch.object(update, "replace", side_effect=AssertionError),
                self.assertRaises(update.Stop),
            ):
                update.change_versions("x.y:z:2.0")

    def test_refused_files(self):
        one = "  One artifact failed verification: a-1.pom (b.c:a:1) from repository X"
        two = (
            "  2 artifacts failed verification:\n"
            "    - a-1.pom (b.c:a:1) from repository X\n"
            "    - d-2.jar (e:d:2) from repository X\n"
        )
        first, second = ("a-1.pom", "b.c", "a", "1"), ("d-2.jar", "e", "d", "2")
        self.assertEqual(update.refused_files(one), {first})
        self.assertEqual(update.refused_files(two), {first, second})
        self.assertEqual(update.refused_files("BUILD FAILED"), set())

    def test_required_modules(self):
        module = """{"Require": [{"Path": "a.b/c"},
            {"Path": "a.b/d", "Indirect": true}]}"""
        with mock.patch.object(update, "run", return_value=module):
            self.assertEqual(update.required_modules(), (["a.b/c", "a.b/d"], ["a.b/c"]))

    def test_update_modules(self):
        modules = ["a.b/c", "a.b/d", "a.b/indirect"], ["a.b/c", "a.b/d"]
        for wanted, expected in (
            ("all", ["a.b/c@latest", "a.b/d@latest"]),
            ("a.b/c@v1", ["a.b/c@v1"]),
            ("a.b/indirect", ["a.b/indirect@latest"]),
            ("a.b/other", None),
        ):
            run = mock.Mock()
            with (
                self.subTest(wanted),
                mock.patch.multiple(update, required_modules=lambda: modules, run=run),
            ):
                if expected is None:
                    with self.assertRaisesRegex(update.Stop, "name the module"):
                        update.update_modules(wanted)
                    run.assert_not_called()
                    continue
                update.update_modules(wanted)
                self.assertEqual(
                    run.mock_calls,
                    [
                        mock.call("go", "get", "--", *expected),
                        mock.call("go", "mod", "tidy"),
                    ],
                )

    def test_go_version(self):
        def install(tools, _, version):
            tools["go"]["version"] = version

        with tempfile.TemporaryDirectory() as directory:
            module = Path(directory, "go.mod")
            module.write_text("module x\n\ngo 1.27.5\n\nrequire y v1\n")

            def download():
                # Go can only read the module if it has the new version.
                self.assertEqual(
                    module.read_text(), "module x\n\ngo 1.27.4\n\nrequire y v1\n"
                )

            tools = {"tools": {"go": {"version": "1.27.5"}}}
            with (
                mock.patch.multiple(
                    update,
                    TOOLS=Path(directory, "tools.json"),
                    GO_MOD=module,
                    read_tools=lambda: tools,
                    update_tool=install,
                ),
                mock.patch.object(
                    update.deps, "download", side_effect=download
                ) as downloaded,
            ):
                update.update_tools({"GOLANG": "1.27.4"})
            downloaded.assert_called_once()

    def test_files(self):
        # An update that fails puts these back.
        for name in ("go.mod", "go.sum"):
            self.assertIn(Path(name), update.FILES)

    def test_change_versions(self):
        app = '"a.b:c:1.0" "a.b:d:1.0" "e.f:g:3.0"'
        plugin = 'id("p.q") version "4.0"'
        for wanted, expected in (
            ("all", '"a.b:c:2.0" "a.b:d:2.0" "e.f:g:3.0" id("p.q") version "4.0"'),
            ("a.b:c", '"a.b:c:2.0" "a.b:d:2.0" "e.f:g:3.0" id("p.q") version "4.0"'),
            (
                "e.f:g:2.5",
                '"a.b:c:1.0" "a.b:d:1.0" "e.f:g:2.5" id("p.q") version "4.0"',
            ),
            ("p.q:5.0", '"a.b:c:1.0" "a.b:d:1.0" "e.f:g:3.0" id("p.q") version "5.0"'),
        ):
            with self.subTest(wanted), tempfile.TemporaryDirectory() as directory:
                files = Path(directory, "app"), Path(directory, "plugin")
                files[0].write_text(app)
                files[1].write_text(plugin)
                with (
                    mock.patch.multiple(update, APP=files[0], PLUGIN=files[1]),
                    mock.patch.object(update, "newest_library", return_value="2.0"),
                ):
                    update.change_versions(wanted)
                text = " ".join(file.read_text() for file in files)
                self.assertEqual(text, expected)


class Signatures(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.directory = Path(directory.name)
        self.home("own")
        self.addCleanup(subprocess.run, ("gpgconf", "--kill", "all"), check=False)
        self.key = self.make_key("known")
        self.other = self.make_key("other")
        self.public = update.gpg("--armor", "--export", self.other).stdout.encode()
        self.web = {}
        list_file = self.directory / "list.xml"
        list_file.write_text(LIST.replace("KEY", self.key))
        self.keys = self.directory / "keys"
        for patch in (
            mock.patch.object(update, "KEYS", self.keys),
            mock.patch.object(update, "LIST", list_file),
            mock.patch.object(update, "committed_list", list_file.read_text),
            mock.patch.object(update, "DEPS", self.directory / "deps"),
            mock.patch.object(update, "fetch", self.fetch),
            mock.patch.dict(os.environ, {"TRUST": ""}),
        ):
            patch.start()
            self.addCleanup(patch.stop)

    def home(self, name):
        home = self.directory / name
        home.mkdir(mode=0o700)
        patch = mock.patch.dict(os.environ, {"GNUPGHOME": str(home)})
        patch.start()
        self.addCleanup(patch.stop)

    def make_key(self, name):
        update.gpg(
            "--passphrase", "", "--quick-gen-key", name, "ed25519", "sign", "never"
        )
        listing = update.gpg("--list-keys", "--with-colons", name).stdout
        return listing.partition("\nfpr:")[2].split(":")[8]

    def fetch(self, url, missing_ok=False):
        if url.startswith("https://first"):
            raise update.Stop("https://first is down")
        for part, data in self.web.items():
            if part in url:
                return data
        self.assertTrue(missing_ok, url)
        return None

    def sign(self, key, data):
        file = self.directory / "data"
        file.write_bytes(data)
        update.gpg("--yes", "--local-user", key, "--detach-sign", str(file))
        return Path(f"{file}.sig").read_bytes()

    def accept(self, *files, group="org.known"):
        """Updates the list for a build that needs these files."""
        arguments = []
        for name, version, data in files or [("lib-2.0.jar", "2.0", b"new")]:
            sha256 = hashlib.sha256(data).hexdigest()
            arguments.append(f"{name}:{group}:lib:{version}:{sha256}")
        with contextlib.redirect_stdout(io.StringIO()) as output:
            update.update_list(
                (sys.executable, "-c", GRADLE, str(update.LIST), *arguments)
            )
        return output.getvalue()

    def forget_other(self):
        """Leaves only the trusted key, as in the repository."""
        public = self.directory / "public"
        public.write_text(update.gpg("--armor", "--export", self.key).stdout)
        self.home("clean")
        update.gpg("--import", str(public))

    def test_trusted(self):
        self.web = {".jar.asc": self.sign(self.key, b"new"), ".jar": b"new"}
        output = self.accept()
        self.assertNotIn("Warning", output)
        self.assertIn("Verified: gpg signatures of 1 new files", output)
        self.assertIn("Changed: org.known:lib 1.0 -> 2.0", output)
        sha256 = hashlib.sha256(b"new").hexdigest()
        self.assertEqual(
            update.listed_files(update.LIST.read_text()),
            {("lib-2.0.jar", "org.known", "lib", "2.0"): sha256},
        )

    def test_listed_file(self):
        sha256 = hashlib.sha256(b"old").hexdigest()
        text = update.LIST.read_text().replace('value="0"', f'value="{sha256}"')
        update.LIST.write_text(text)
        old = ("lib-1.0.jar", "1.0", b"old")
        self.accept(old)
        self.assertEqual(update.LIST.read_text(), text)
        # A listed file has to stay the same, whoever has signed it.
        self.web = {".jar.asc": self.sign(self.key, b"new"), ".jar": b"new"}
        with self.assertRaisesRegex(update.Stop, "lib-1.0.jar has another checksum"):
            self.accept(("lib-1.0.jar", "1.0", b"new"))

    def test_killed_update(self):
        committed = update.LIST.read_text()
        update.write_list(committed, {})
        self.web = {".jar.asc": self.sign(self.key, b"new"), ".jar": b"new"}
        with (
            mock.patch.object(update, "committed_list", lambda: committed),
            self.assertRaisesRegex(update.Stop, "lib-1.0.jar has another checksum"),
        ):
            self.accept(("lib-1.0.jar", "1.0", b"new"))

    def test_conflicting_lists(self):
        committed = update.LIST.read_text()
        update.LIST.write_text(committed.replace('value="0"', 'value="1"'))
        with (
            mock.patch.object(update, "committed_list", lambda: committed),
            self.assertRaisesRegex(update.Stop, "another checksum for lib-1.0.jar"),
        ):
            self.accept(("lib-1.0.jar", "1.0", b"new"))

    def test_other_file(self):
        self.web = {".jar.asc": self.sign(self.key, b"new"), ".jar": b"new"}
        with self.assertRaisesRegex(update.Stop, "lib-2.0.jar has another checksum"):
            self.accept(("lib-2.0.jar", "2.0", b"other"))

    def test_changed_file(self):
        self.web = {".jar.asc": self.sign(self.key, b"new"), ".jar": b"changed"}
        with self.assertRaisesRegex(update.Stop, "is wrong"):
            self.accept()

    def test_other_group(self):
        self.web = {".jar.asc": self.sign(self.key, b"new"), ".jar": b"new"}
        with self.assertRaisesRegex(update.Stop, "isn't trusted for org.knownish"):
            self.accept(group="org.knownish")

    def test_unknown_key(self):
        self.web = {".jar.asc": self.sign(self.other, b"new"), ".jar": b"new"}
        self.forget_other()
        with self.assertRaisesRegex(update.Stop, "which wasn't found"):
            self.accept()
        self.web[self.other] = self.public
        with self.assertRaisesRegex(update.Stop, f"TRUST={self.other}"):
            self.accept()
        self.assertNotIn(self.other, update.LIST.read_text())
        os.environ["TRUST"] = self.other
        self.accept()
        self.assertIn(self.other, update.LIST.read_text())

    def test_save_keys(self):
        update.save_keys()
        lines = self.keys.read_text().splitlines()
        self.assertEqual(lines[0], "-----BEGIN PGP PUBLIC KEY BLOCK-----")
        self.assertNotIn("GNUPG", self.keys.read_text())
        self.home("copy")
        update.gpg("--import", str(self.keys))
        self.assertLessEqual({self.key, self.other}, update.key_owners().keys())

    def test_new_tool_key(self):
        tool = {"version": "1.0", "url": "go{version}", "signature": "go{version}.asc"}
        tools = {"go": {**tool, "key": self.key}}
        self.web = {".asc": self.sign(self.other, b"go"), "go1.1": b"go"}
        self.web["second"] = self.public
        self.forget_other()
        os.environ["TRUST"] = self.other
        servers = {"key-servers": ["https://first", "https://second"]}
        with (
            mock.patch.object(update, "read_tools", lambda: servers),
            contextlib.redirect_stdout(io.StringIO()) as output,
        ):
            update.update_tool(tools, "go", "1.1")
        self.assertIn("Warning: https://first is down", output.getvalue())
        self.assertEqual(tools["go"]["key"], self.other)
        self.home("copy")
        update.gpg("--import", str(self.keys))
        self.assertLessEqual({self.key, self.other}, update.key_owners().keys())

    def test_lost_signature(self):
        self.web = {"lib-1.0.pom.asc": b"signature", "lib-2.0.jar.asc": None}
        self.web["lib-2.0.jar"] = b"new"
        with self.assertRaisesRegex(update.Stop, "but version 1.0 had one"):
            self.accept()

    def test_never_signed(self):
        self.web = {".asc": None, ".jar": b"new"}
        output = self.accept()
        self.assertIn("Warning: no signature", output)
        self.assertIn("Warning: 1 new files have no signature", output)
        self.assertNotIn("Verified: gpg", output)
        sha256 = hashlib.sha256(b"new").hexdigest()
        self.assertIn(f'<sha256 value="{sha256}"/>', update.LIST.read_text())

    def test_tool(self):
        tool = {"version": "1.0", "url": "go{version}", "signature": "go{version}.asc"}
        tools = {"go": {**tool, "key": self.key}}
        self.web = {".asc": self.sign(self.other, b"go"), "go1.1": b"go"}
        with contextlib.redirect_stdout(io.StringIO()):
            with self.assertRaisesRegex(update.Stop, "isn't trusted for go"):
                update.update_tool(tools, "go", "1.1")
            self.assertEqual(tools["go"]["version"], "1.0")
            self.web[".asc"] = self.sign(self.key, b"go")
            update.update_tool(tools, "go", "1.1")
        self.assertEqual(tools["go"]["version"], "1.1")
        self.assertEqual(tools["go"]["sha256"], hashlib.sha256(b"go").hexdigest())


if __name__ == "__main__":
    unittest.main()
