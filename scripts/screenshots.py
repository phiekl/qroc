#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 Philip Eklöf
#
# SPDX-License-Identifier: MIT

"""Records the README examples on a disposable Android 16 emulator."""

import json
import os
import shutil
import socket
import subprocess
import tempfile
import time
from pathlib import Path

from deps import DEPS, Stop, get_tool, lock, read_tools, run_script

OUTPUT = Path("doc/screenshots")
SDK = (DEPS / "screenshots").absolute()
DEVICE = """\
AvdId=qroc
abi.type=x86_64
hw.cpu.arch=x86_64
hw.lcd.width=720
hw.lcd.height=1440
hw.lcd.density=320
hw.keyboard=yes
hw.camera.back=none
hw.camera.front=none
hw.gpu.enabled=yes
hw.ramSize=2048
disk.dataPartition.size=3G
image.sysdir.1=system-images/android-36/default/x86_64/
tag.id=default
PlayStore.enabled=false
"""


def replace(path: Path, old: str, new: str) -> None:
    text = path.read_text()
    if text.count(old) != 1:
        raise Stop(f"Expected {old!r} once in {path}")
    path.write_text(text.replace(old, new))


def build_terminal(work: Path) -> None:
    """Pace the file reads to make progress visible on a loopback relay."""
    source = Path("cmd/qroc/internal/cli/files.go").resolve()
    slow = work / "files.go"
    shutil.copyfile(source, slow)
    replace(
        slow,
        "n, err := s.Reader.Read(p)",
        "time.Sleep(100 * time.Millisecond)\n\tn, err := s.Reader.Read(p)",
    )
    overlay = work / "overlay.json"
    overlay.write_text(json.dumps({"Replace": {str(source): str(slow)}}))
    subprocess.run(
        [
            "go",
            "build",
            "-overlay",
            overlay,
            "-o",
            work / "qroc",
            "./cmd/qroc",
        ],
        env=dict(os.environ, CGO_ENABLED="0"),
        check=True,
    )


def build_app(work: Path) -> Path:
    """Only the disposable copy can take screenshots or read QR images."""
    android = work / "android"
    (work / "deps").symlink_to(DEPS.resolve())
    shutil.copytree(
        "android",
        android,
        ignore=shutil.ignore_patterns(
            ".gradle", ".kotlin", "build", "jniLibs", "local.properties"
        ),
    )
    app = android / "app"
    main = app / "src/main"
    code = main / "java/se/pxy/qroc"
    replace(app / "build.gradle.kts", '"arm64-v8a"', '"x86_64"')
    replace(code / "MainActivity.kt", "window.addFlags(FLAG_SECURE)", "")
    shutil.copyfile(OUTPUT / "gen/Scanner.kt", code / "Scanner.kt")
    # The emulator runs a static Linux executable. This avoids needing
    # the NDK to link Go for Android on x86.
    sender = main / "jniLibs/x86_64/libsender.so"
    subprocess.run(
        ["go", "build", "-trimpath", "-o", sender, "./cmd/sender"],
        env=dict(
            os.environ, GOOS="linux", GOARCH="amd64", GOAMD64="v1", CGO_ENABLED="0"
        ),
        check=True,
    )
    subprocess.run(
        [DEPS / "gradle/bin/gradle", "-p", android, "--offline", "assembleDebug"],
        check=True,
    )
    return app / "build/outputs/apk/debug/app-debug.apk"


def ports() -> tuple[int, int]:
    """The emulator needs an even port and the next one. adb needs a third."""
    host = "127.0.0.1"
    with socket.socket() as server:
        server.bind((host, 0))
        for _ in range(10):
            with socket.socket() as first, socket.socket() as second:
                first.bind((host, 0))
                port = first.getsockname()[1]
                try:
                    second.bind((host, port ^ 1))
                except OSError:
                    continue
                return port & ~1, server.getsockname()[1]
    raise Stop("Could not find two adjacent ports for the emulator")


def record(work: Path, apk: Path) -> None:
    home = work / "avd"
    device = home / "qroc.avd"
    device.mkdir(parents=True)
    (device / "config.ini").write_text(DEVICE)
    (home / "qroc.ini").write_text(f"path={device}\ntarget=android-36\n")

    # A private adb server and an explicit serial keep other devices out
    # of the recording, including phones connected by USB.
    port, server = ports()
    env = dict(
        os.environ,
        ANDROID_HOME=str(SDK),
        ANDROID_SDK_ROOT=str(SDK),
        ANDROID_AVD_HOME=str(home),
        ANDROID_EMULATOR_HOME=str(home),
        ANDROID_SERIAL=f"emulator-{port}",
        ANDROID_ADB_SERVER_PORT=str(server),
        PATH=f"{SDK}/platform-tools:{os.environ['PATH']}",
    )
    env.pop("ADB_SERVER_SOCKET", None)
    log = Path("build/screenshots.log")
    with log.open("w") as out:
        subprocess.run(["adb", "start-server"], env=env, check=True)
        try:
            with subprocess.Popen(
                [
                    SDK / "emulator/emulator",
                    "-avd",
                    "qroc",
                    "-port",
                    str(port),
                    "-no-window",
                    "-no-audio",
                    "-no-snapshot",
                    "-no-boot-anim",
                    "-no-metrics",
                    "-gpu",
                    "swiftshader_indirect",
                    "-cores",
                    "4",
                ],
                stdout=out,
                stderr=subprocess.STDOUT,
                env=dict(env, LD_LIBRARY_PATH=str(SDK / "emulator/lib64/qt/lib")),
            ) as emulator:
                try:
                    print(f"Starting Android. The emulator writes to {log}.")
                    boot(emulator, env)
                    subprocess.run(["adb", "install", "-g", apk], env=env, check=True)
                    subprocess.run(
                        [
                            "go",
                            "-C",
                            OUTPUT / "gen",
                            "test",
                            "-count=1",
                            "-v",
                            "-timeout=5m",
                            "-record",
                            work,
                        ],
                        env=env,
                        check=True,
                    )
                finally:
                    emulator.terminate()
                    try:
                        emulator.wait(timeout=10)
                    except subprocess.TimeoutExpired:
                        emulator.kill()
        finally:
            subprocess.run(["adb", "kill-server"], env=env, check=True)


def boot(emulator: subprocess.Popen, env: dict[str, str]) -> None:
    deadline = time.monotonic() + 240
    while emulator.poll() is None and time.monotonic() < deadline:
        status = subprocess.run(
            ["adb", "shell", "getprop", "sys.boot_completed"],
            check=False,
            env=env,
            capture_output=True,
            timeout=15,
        )
        if status.stdout.strip() == b"1":
            # Android can finish booting before it mounts shared storage.
            storage = subprocess.run(
                [
                    "adb",
                    "shell",
                    "input keyevent 82 && test -d /sdcard && mkdir -p /sdcard/Documents/Trips",
                ],
                env=env,
                check=False,
                timeout=15,
            )
            if storage.returncode == 0:
                return
        time.sleep(2)
    raise Stop("Android did not start. See build/screenshots.log.")


def get_tools() -> None:
    print("License terms: https://developer.android.com/studio/terms")
    # A build at the same time would delete a download that isn't complete.
    with lock():
        for name, tool in read_tools()["screenshots"].items():
            get_tool(f"screenshots/{name}", tool)


def main() -> None:
    if not os.access("/dev/kvm", os.R_OK | os.W_OK):
        raise Stop("The recording needs access to /dev/kvm")
    get_tools()
    with tempfile.TemporaryDirectory(dir="build", prefix=".record-") as directory:
        work = Path(directory).resolve()
        build_terminal(work)
        record(work, build_app(work))
        for name in ("receive.gif", "files.gif"):
            (work / name).replace(OUTPUT / name)


if __name__ == "__main__":
    run_script(main)
