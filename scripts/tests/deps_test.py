# SPDX-FileCopyrightText: 2026 Philip Eklöf
#
# SPDX-License-Identifier: MIT

"""Tests deps.py without the network."""

import concurrent.futures
import contextlib
import fcntl
import hashlib
import io
import os
import shutil
import tarfile
import tempfile
import unittest
import zipfile
from pathlib import Path
from unittest import mock

import screenshots
import update
from update import deps

LIST = """<verification-metadata xmlns="https://schema.gradle.org/dependency-verification">
   <components>
      <component group="org.a" name="b" version="1">
         <artifact name="b-1.jar">
            <sha256 value="SHA256"/>
         </artifact>
      </component>
   </components>
</verification-metadata>
"""


def make_archive(kind):
    """Makes an archive with a program and a text file in one directory."""
    files = (("top/bin/run", 0o755), ("top/text", 0o644))
    result = io.BytesIO()
    if kind == "zip":
        with zipfile.ZipFile(result, "w") as archive:
            for name, mode in files:
                info = zipfile.ZipInfo(name)
                info.external_attr = mode << 16
                archive.writestr(info, name)
    else:
        with tarfile.open(fileobj=result, mode="w:gz") as archive:
            for name, mode in files:
                info = tarfile.TarInfo(name)
                info.mode, info.size = mode, len(name)
                archive.addfile(info, io.BytesIO(name.encode()))
    return result.getvalue()


class Addresses(unittest.TestCase):
    def test_file_address(self):
        for arguments, address in (
            (
                ("a-1.aar", "androidx.a", "a", "1"),
                "https://dl.google.com/dl/android/maven2/androidx/a/a/1/a-1.aar",
            ),
            (
                ("other.jar", "com.androidish", "b", "2"),
                "https://repo.maven.apache.org/maven2/com/androidish/b/2/b-2.jar",
            ),
        ):
            with self.subTest(address):
                self.assertEqual(deps.file_address(*arguments), address)

    def test_address(self):
        tool = {"version": "25.0.1+2", "url": "{major}/jdk-{version}/{version_}.zip"}
        for version, address in (
            (None, "25/jdk-25.0.1+2/25.0.1_2.zip"),
            ("29+3", "29/jdk-29+3/29_3.zip"),
        ):
            with self.subTest(address):
                self.assertEqual(deps.address(tool, "url", version), address)


class Downloads(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.deps = Path(directory.name, "deps")
        self.deps.mkdir()
        self.fetch = mock.Mock()
        for patch in (
            mock.patch.object(deps, "DEPS", self.deps),
            mock.patch.object(deps, "LIST", Path(directory.name, "list.xml")),
            mock.patch.object(deps, "fetch", self.fetch),
            contextlib.redirect_stdout(io.StringIO()),
        ):
            patch.__enter__()
            self.addCleanup(patch.__exit__, None, None, None)

    def get(self, name, data, sha256=None):
        self.fetch.return_value = data
        sha256 = sha256 or hashlib.sha256(data).hexdigest()
        deps.get_tool(name, {"version": "1", "url": "{version}", "sha256": sha256})

    def test_go_only(self):
        tools = {"go": {"version": "1"}, "java": {"version": "2"}}
        with (
            mock.patch.object(deps, "read_tools", return_value={"tools": tools}),
            mock.patch.object(deps, "get_tool") as get_tool,
            mock.patch.object(deps.platform, "system", return_value="Linux"),
            mock.patch.object(deps.platform, "machine", return_value="x86_64"),
        ):
            deps.download(go_only=True)
            get_tool.assert_called_once_with("go", tools["go"])

    def test_saved_originals(self):
        archive, jar = make_archive("zip"), b"jar"
        server = {
            "https://example.org/go-1.zip": archive,
            "https://example.org/java-1.zip": archive,
            "https://maven.example.org/org/a/b/1/b-1.jar": jar,
        }
        tool = {"version": "1", "sha256": hashlib.sha256(archive).hexdigest()}
        tools = {
            "maven": {"central": "https://maven.example.org/"},
            "tools": {
                name: {**tool, "url": f"https://example.org/{name}-{{version}}.zip"}
                for name in ("go", "java")
            },
        }
        deps.LIST.write_text(LIST.replace("SHA256", hashlib.sha256(jar).hexdigest()))
        self.fetch.side_effect = server.__getitem__

        def go(_, check, env=None):
            if env:
                module = Path(env["GOMODCACHE"], "cache/download/module.zip")
                module.parent.mkdir(parents=True)
                module.touch()

        saved = Path("downloads")
        with (
            contextlib.chdir(self.deps.parent),
            mock.patch.object(deps, "read_tools", return_value=tools),
            mock.patch.object(deps.subprocess, "run", side_effect=go),
            mock.patch.object(deps.platform, "system", return_value="Linux"),
            mock.patch.object(deps.platform, "machine", return_value="x86_64"),
        ):
            deps.download(save=True)
            # Another version doesn't need this one.
            (saved / "example.org/go-0.zip").touch()
            self.fetch.reset_mock()
            deps.download(save=True)
            self.assertEqual(
                {str(path) for path in saved.rglob("*") if path.is_file()},
                {f"downloads/{url[8:]}" for url in server}
                | {"downloads/gomod/module.zip"},
            )
            # The other computer only gets these files and has nothing else.
            for changed, target in (
                ("example.org/java-1.zip", "java"),
                ("maven.example.org/org/a/b/1/b-1.jar", "maven"),
            ):
                with self.subTest(changed):
                    shutil.rmtree(self.deps)
                    data = (saved / changed).read_bytes()
                    (saved / changed).write_bytes(b"changed")
                    message = f"^downloads/{changed} has the wrong checksum$"
                    with self.assertRaisesRegex(deps.Stop, message):
                        deps.download()
                    self.assertFalse((self.deps / target).exists())
                    (saved / changed).write_bytes(data)
            shutil.rmtree(self.deps)
            deps.download()
            self.fetch.assert_not_called()
        for name in ("go", "java"):
            self.assertEqual((self.deps / name / "text").read_text(), "top/text")
        self.assertEqual((self.deps / "maven/org/a/b/1/b-1.jar").read_bytes(), jar)

    def test_tool(self):
        for name, kind in (
            ("tool", "zip"),
            ("tool", "tar.gz"),
            ("screenshots/tool", "zip"),
            ("screenshots/system-images/android-36/default/x86_64", "zip"),
        ):
            with self.subTest(name, kind=kind):
                archive = make_archive(kind)
                self.get(name, archive)
                tool = self.deps / name
                self.assertTrue(os.access(tool / "bin/run", os.X_OK))
                self.assertFalse(os.access(tool / "text", os.X_OK))
                self.assertEqual((tool / "text").read_text(), "top/text")
                self.fetch.reset_mock()
                self.get(name, archive)
                self.fetch.assert_not_called()

    def test_interrupted_tool(self):
        new = make_archive("tar.gz")
        self.get("tool", make_archive("zip"))
        with (
            mock.patch.object(deps, "unpack", side_effect=KeyboardInterrupt),
            self.assertRaises(KeyboardInterrupt),
        ):
            self.get("tool", new)
        # The old version stays until the new one is unpacked.
        self.fetch.reset_mock()
        self.get("tool", make_archive("zip"))
        self.fetch.assert_not_called()
        self.assertEqual((self.deps / "tool/text").read_text(), "top/text")
        with (
            mock.patch.object(os, "unlink", side_effect=KeyboardInterrupt),
            self.assertRaises(KeyboardInterrupt),
        ):
            self.get("tool", new)
        # The new version is in place before the old one is deleted.
        self.fetch.reset_mock()
        self.get("tool", new)
        self.fetch.assert_not_called()
        self.assertEqual((self.deps / "tool/text").read_text(), "top/text")

    def test_parallel_downloads(self):
        archive = make_archive("zip")
        tool = {
            "version": "1",
            "url": "",
            "sha256": hashlib.sha256(archive).hexdigest(),
        }
        self.fetch.return_value = archive
        names = ("go", "java")
        tools = {"tools": dict.fromkeys(names, tool)}
        with (
            mock.patch.object(deps, "read_tools", return_value=tools),
            mock.patch.object(deps, "get_libraries"),
            mock.patch.object(deps.subprocess, "run"),
            mock.patch.object(deps.platform, "system", return_value="Linux"),
            mock.patch.object(deps.platform, "machine", return_value="x86_64"),
            concurrent.futures.ThreadPoolExecutor(8) as pool,
        ):
            for job in [
                pool.submit(deps.download, go_only=number % 2 == 0)
                for number in range(8)
            ]:
                job.result()
        # The others waited, and found what the first had downloaded.
        self.assertEqual(self.fetch.call_count, len(names))
        for name in names:
            for file in ("bin/run", "text"):
                self.assertEqual((self.deps / name / file).read_text(), f"top/{file}")

    def check_lock(self, *_):
        directory = os.open(self.deps, os.O_RDONLY)
        try:
            with self.assertRaises(BlockingIOError):
                fcntl.flock(directory, fcntl.LOCK_EX | fcntl.LOCK_NB)
        finally:
            os.close(directory)

    def test_other_scripts_take_the_lock(self):
        tools = {"screenshots": {"emulator": {}}}
        with (
            mock.patch.object(screenshots, "read_tools", return_value=tools),
            mock.patch.object(
                screenshots, "get_tool", side_effect=self.check_lock
            ) as get_tool,
        ):
            screenshots.get_tools()
        get_tool.assert_called_once()
        with (
            mock.patch.object(update, "DEPS", self.deps),
            mock.patch.object(deps, "remove", side_effect=self.check_lock) as remove,
            self.assertRaises(KeyboardInterrupt),
            update.without_libraries(),
        ):
            (self.deps / "maven.old").mkdir()
            # The update downloads here, which takes the lock itself.
            with deps.lock():
                pass
            raise KeyboardInterrupt
        self.assertEqual(remove.call_count, 2)

    def test_wrong_checksum(self):
        self.get("tool", make_archive("zip"))
        with self.assertRaisesRegex(deps.Stop, "wrong checksum"):
            self.get("tool", make_archive("tar.gz"), "0")
        self.assertEqual([path.name for path in self.deps.iterdir()], ["tool"])

    def test_platform(self):
        for api in ("36", "37.0"):
            self.get(f"android/platforms/android-{api}", make_archive("zip"))
        platforms = self.deps / "android/platforms"
        self.assertEqual([path.name for path in platforms.iterdir()], ["android-37.0"])
        text = (platforms / "android-37.0/package.xml").read_text()
        self.assertIn("<api-level>37.0</api-level>", text)
        write = Path.write_text
        for failing in ("package.xml", ".sha256"):

            def write_text(path, text, failing=failing):
                if path.name == failing:
                    raise KeyboardInterrupt
                return write(path, text)

            with self.subTest(failing):
                with (
                    mock.patch.object(Path, "write_text", write_text),
                    self.assertRaises(KeyboardInterrupt),
                ):
                    self.get("android/platforms/android-37.0", make_archive("tar.gz"))
                self.fetch.reset_mock()
                self.get("android/platforms/android-37.0", make_archive("zip"))
                self.fetch.assert_not_called()
                self.assertTrue((platforms / "android-37.0/package.xml").exists())

    def test_libraries(self):
        sha256 = hashlib.sha256(b"jar").hexdigest()
        deps.LIST.write_text(LIST.replace("SHA256", sha256))
        self.fetch.return_value = b"changed"
        with self.assertRaisesRegex(deps.Stop, "wrong checksum"):
            deps.get_libraries()
        self.assertFalse((self.deps / "maven").exists())
        self.fetch.return_value = b"jar"
        deps.get_libraries()
        jar = self.deps / "maven/org/a/b/1/b-1.jar"
        self.assertEqual(jar.read_bytes(), b"jar")
        # They stay until those of another list are complete.
        wanted = deps.LIST.read_text()
        artifact = wanted[wanted.index("<artifact") : wanted.index("</component>")]
        for text, message in (
            (wanted.replace(artifact, artifact * 2), "twice"),
            (LIST.replace("SHA256", "0"), "wrong checksum"),
        ):
            with self.subTest(message):
                deps.LIST.write_text(text)
                with self.assertRaisesRegex(deps.Stop, message):
                    deps.get_libraries()
                self.assertEqual(jar.read_bytes(), b"jar")
        deps.LIST.write_text(wanted)
        self.fetch.reset_mock()
        deps.get_libraries()
        self.fetch.assert_not_called()
        # New ones are in place before the old ones are deleted.
        deps.LIST.write_text(wanted + "\n")
        with (
            mock.patch.object(os, "unlink", side_effect=KeyboardInterrupt),
            self.assertRaises(KeyboardInterrupt),
        ):
            deps.get_libraries()
        self.fetch.reset_mock()
        deps.get_libraries()
        self.fetch.assert_not_called()
        self.assertEqual(jar.read_bytes(), b"jar")

    def test_interrupted_removal(self):
        directory = self.deps / "maven"
        directory.mkdir()
        (directory / "list.xml").touch()
        with (
            mock.patch.object(os, "unlink", side_effect=KeyboardInterrupt),
            self.assertRaises(KeyboardInterrupt),
        ):
            deps.remove(directory)
        self.assertFalse(directory.exists())
        deps.remove(directory)
        self.assertEqual(list(self.deps.iterdir()), [])

    def test_libraries_of_stopped_update(self):
        sha256 = hashlib.sha256(b"jar").hexdigest()
        deps.LIST.write_text(LIST.replace("SHA256", sha256))
        self.fetch.return_value = b"jar"
        current, old = self.deps / "maven", self.deps / "maven.old"
        for text, installed, fetched in (
            (deps.LIST.read_text(), False, False),
            (deps.LIST.read_text(), True, False),
            ("other", False, True),
        ):
            with self.subTest(text, installed=installed):
                old.mkdir()
                (old / "list.xml").write_text(text)
                if installed:
                    current.mkdir()
                    (current / "list.xml").write_text("new")
                self.fetch.reset_mock()
                deps.get_libraries()
                self.assertEqual(self.fetch.called, fetched)
                self.assertEqual(
                    (current / "list.xml").read_text(), deps.LIST.read_text()
                )
                # The update still needs the others if it fails.
                self.assertEqual(old.exists(), fetched)
                shutil.rmtree(current)


if __name__ == "__main__":
    unittest.main()
