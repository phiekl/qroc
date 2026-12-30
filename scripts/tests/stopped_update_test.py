# SPDX-FileCopyrightText: 2026 Philip Eklöf
#
# SPDX-License-Identifier: MIT

"""Stops an update at each of its changes to files and builds with what is left.

This uses the real update.py and deps.py, with stand-ins for the network, Gradle
and the other commands that they run.
"""

import concurrent.futures
import contextlib
import hashlib
import io
import itertools
import json
import os
import sys
import tempfile
import traceback
import unittest
import zipfile
from unittest import mock

import update
from update import deps

LIBRARIES = {"old": "abc", "new": "abxy"}
STOPPED, FINISHED, FAILED = range(3)


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def archive(version):
    result = io.BytesIO()
    with zipfile.ZipFile(result, "w") as file:
        for name in ("a", "b", "lib/c"):
            # The checksum would change with the time that a plain name gets.
            file.writestr(zipfile.ZipInfo(f"java/{name}"), version)
    return result.getvalue()


def write_libraries(version):
    components = "".join(
        f'<component group="g" name="{name}" version="1"><artifact name="{name}-1.jar">'
        f'<sha256 value="{sha256(name.encode())}"/></artifact></component>'
        for name in LIBRARIES[version]
    )
    namespace = deps.XMLNS["v"]
    deps.LIST.write_text(
        f'<verification-metadata xmlns="{namespace}"><components>{components}'
        "</components></verification-metadata>"
    )


def write_java(version):
    java = {
        "version": version,
        "url": "https://java/{version}",
        "sha256": sha256(archive(version)),
    }
    servers = {"google": "https://google/", "central": "https://central/"}
    deps.TOOLS.write_text(json.dumps({"maven": servers, "tools": {"java": java}}))


def write_versions():
    for path in update.FILES:
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("old")
    write_libraries("old")
    write_java("old")


def fetch(url, missing_ok=False):
    name = url.rpartition("/")[2]
    return archive(name) if "//java/" in url else name.removesuffix("-1.jar").encode()


def update_java(_):
    write_java("new")
    deps.download()


def stop_at(step, how):
    steps = itertools.count(1)

    def hook(event, arguments):
        if event == "open":
            flags = arguments[2]
            changes = isinstance(flags, int) and flags & (os.O_WRONLY | os.O_RDWR)
        else:
            changes = event in ("os.mkdir", "os.remove", "os.rename", "os.rmdir")
        if changes and next(steps) == step:
            if how == "killed":
                os._exit(STOPPED)
            raise KeyboardInterrupt

    # Python can't remove this again.
    sys.addaudithook(hook)


class MainThread(concurrent.futures.Executor):
    """Runs everything at once, as a fork isn't safe while threads are exiting."""

    def submit(self, function, /, *arguments, **keywords):
        future = concurrent.futures.Future()
        future.set_result(function(*arguments, **keywords))
        return future


@contextlib.contextmanager
def temporary_directory():
    with (
        tempfile.TemporaryDirectory() as directory,
        # A killed update leaves its temporary files.
        mock.patch.object(tempfile, "tempdir", directory),
        contextlib.chdir(directory),
    ):
        yield


def stopped_update(step, how):
    """Runs an update in another process, and tells whether it was stopped."""
    child = os.fork()
    if child == 0:
        result = FAILED
        try:
            with contextlib.redirect_stderr(io.StringIO()):
                stop_at(step, how)
                update.main(())
            result = FINISHED
        except KeyboardInterrupt:
            result = STOPPED
        finally:
            if result == FAILED:
                traceback.print_exc()
            # Leave the rest of the tests to the parent.
            os._exit(result)
    result = os.waitstatus_to_exitcode(os.waitpid(child, 0)[1])
    if result not in (STOPPED, FINISHED):
        raise AssertionError("The update failed")
    return result == STOPPED


class StoppedUpdate(unittest.TestCase):
    def check_files(self):
        """Compares what is installed with the versions that are set."""
        for name in ("removed", "tmp"):
            self.assertFalse((deps.DEPS / name).exists())
        for file, checksum in deps.listed_files(deps.LIST.read_text()).items():
            data = (deps.DEPS / "maven" / deps.file_path(*file)).read_bytes()
            self.assertEqual(sha256(data), checksum)
        java = deps.read_tools()["tools"]["java"]["version"]
        for name in ("a", "b", "lib/c"):
            self.assertEqual((deps.DEPS / "java" / name).read_text(), java)

    def check(self, variable, how, step):
        """Returns whether the update has as many steps as this one."""
        write_versions()
        deps.download()
        variables = dict.fromkeys(update.VARIABLES, "") | {variable: "yes"}
        with mock.patch.dict(os.environ, variables):
            if not stopped_update(
                step, "interrupted" if how == "interrupted" else "killed"
            ):
                return False
        if how == "undone":
            write_versions()
        offline = mock.patch.object(deps, "fetch", side_effect=deps.Stop("offline"))
        try:
            with offline:
                deps.download()
        except deps.Stop:
            # Only the libraries have a backup, which Ctrl+C has to put back.
            self.assertFalse(how == "interrupted" and variable == "ANDROID")
            deps.download()
        self.check_files()
        return True

    def test_every_step(self):
        with (
            mock.patch.object(deps, "fetch", fetch),
            mock.patch.object(
                deps.concurrent.futures, "ThreadPoolExecutor", lambda _: MainThread()
            ),
            mock.patch.object(deps.platform, "system", return_value="Linux"),
            mock.patch.object(deps.platform, "machine", return_value="x86_64"),
            mock.patch.object(
                deps.subprocess, "run", return_value=mock.Mock(returncode=0)
            ),
            mock.patch.multiple(
                update,
                gpg=mock.DEFAULT,
                change_versions=lambda _: update.APP.write_text("new"),
                update_list=lambda _: write_libraries("new"),
                update_tools=update_java,
            ),
            contextlib.redirect_stdout(io.StringIO()),
        ):
            for variable, how in itertools.product(
                ("ANDROID", "JAVA"), ("interrupted", "killed", "undone")
            ):
                # A failure ends the steps, as an update that always fails would
                # otherwise go on forever.
                with self.subTest(variable, how=how):
                    for step in itertools.count(1):
                        try:
                            with temporary_directory():
                                if not self.check(variable, how, step):
                                    break
                        except Exception as error:
                            error.add_note(f"This was at step {step}")
                            raise
                    self.assertGreater(step, 20)


if __name__ == "__main__":
    unittest.main()
