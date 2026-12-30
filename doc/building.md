<!--
SPDX-FileCopyrightText: 2026 Philip Eklöf

SPDX-License-Identifier: MIT
-->

# Building QROC

```
make                     # the command and the debug APK
make receiver            # the command, build/qroc
make tarball             # the command, packed for a release
make apk-debug           # the debug APK, build/qroc-debug.apk
make release             # the tarball and the unsigned release APK
make apk-release         # the unsigned APK, build/qroc-release-unsigned.apk
make verify-sign         # check the signed APK against signing/cert.pem
make verify-reproducible # rebuild the signed release and compare every byte
make deps                # download everything that the builds need
make downloads           # save the same files for an offline computer
make update              # show newer versions of tools and libraries
make -j check            # all checks
make screenshots         # record both GIFs in the README
make clean               # remove build/
```

[Releasing](releasing.md) tells how to sign and verify a release, and
[Updating](updating.md) how to update the tools and libraries.

## The command

On 64-bit x86 Linux, `make receiver` uses the same Go version as the app, even
when a newer one is installed. It needs Python 3.12 or later to check the
version in `deps/` and download Go if it is missing or has changed in
[`tools.json`](../tools.json).

To use the Go on your path, set `USE_SYSTEM_GO=yes` in the environment or run
`make receiver USE_SYSTEM_GO=yes`. This skips the Go download even when the
installed version is too old. Other architectures always use the Go on your
path. It must be at least as new as the version in [`go.mod`](../go.mod).

The setting only applies to the command. Go still downloads missing modules.
Both APK builds always use the Go version in `tools.json`.

## The app

The app can only be built on 64-bit Linux on x86, with Python 3.12 or later and
a clone with the whole git history. The first build downloads Go, Java, Gradle,
the needed parts of the Android SDK and all libraries to `deps/`, which takes
about 2 GB. By running it you accept the
[terms of the Android SDK](https://developer.android.com/studio/terms). Later
builds work offline until a version changes.

Both APK builds also run the app's unit tests and lint. The debug app is signed
with a debug key. Install it with:

```
adb install build/qroc-debug.apk
```

## Without internet access

To build on a computer without internet access, run `make downloads` on another
one and copy `downloads/` to the same place in the repository there. It takes
about 800 MB and has the original files of all tools and libraries. The build
checks each of them against the checksums in the repository before it unpacks or
uses it. You don't have to trust the other computer, but the repository on the
offline one must be a copy that you trust.

Don't copy `deps/` from a computer that you don't trust. The files there have
been unpacked and are used without checking them again.

## Versions

The version comes from git. `versionName` is the latest tag that starts with
`v`, followed by the commit if it isn't the tagged one. Without a tag it's only
the commit. Changes to tracked files add `-dirty`. `qroc --version` shows the
same without the `v`.

`versionCode` is the only version that Android compares. It refuses an app with
a lower number than the one it has. The build makes the number from the latest
tag and how many commits came after it:

| Commit                    | `versionCode` |
|---------------------------|---------------|
| `v0.1.0`                  | 100000        |
| 5 commits after it        | 100005        |
| `v0.1.1`                  | 101000        |
| 45 commits after `v1.2.3` | 10203045      |

Only releases need a tag, as each later commit gets a higher number by itself.
The count stops at 999. Without any tag, the number is only the count of all
commits. Add `-d` to `adb install` to install a debug build with a lower number,
as after folding commits.

## Checks

The checks need `staticcheck`, `reuse`, `ruff`, `ty` and `gpg`. If there is no
Go in `deps/`, they use the installed one, which must be at least as new as the
version in `go.mod`. [Testing](testing.md) says what they cover.

## Recording the GIFs

`make screenshots` replaces `doc/screenshots/receive.gif` and
`doc/screenshots/files.gif` after both transfers have succeeded. It needs read
and write access to `/dev/kvm`. The first run downloads about 1.2 GB for
Google's emulator, platform tools and an Android 16 image, under the same terms
as the Android SDK. Allow about 5 GB of space for these and the temporary
device.

To change the ticket, the files or the timing, edit `record_test.go` in
`doc/screenshots/gen`, which is a Go module of its own. The versions and
checksums of the downloads are under `screenshots` in `tools.json`.

The script builds a temporary copy of the app for the emulator. Only this copy
allows screenshots and reads images in place of what the camera sees. It also
makes `qroc` read files slowly, to show the progress on a local relay. The GIFs
leave out most of the pairing codes and the choice of folder. The emulator
writes its log to `build/screenshots.log`.

## The fork of croc

The official croc brings more than a hundred other Go modules, most of them for
features that QROC never uses. QROC uses a fork instead, the Go module
`pxy.se/go/croc-client`. It can only send and receive a text or a single file
through a relay, and connect two programs that exchange messages of their own.
QROC uses that for files and for the connection that stays open. The fork needs
four modules, doesn't print or log anything, and keeps the text in memory only.
It also doesn't tell the receiver which IP address the phone has. Its own README
says how it differs from the official croc and how to update it.

To use a change to the fork that doesn't have a version yet, make a Go workspace
in the top directory with your copy of the fork:

```
go work init . ./doc/screenshots/gen /path/to/croc-client
```

All builds then use that copy as it is. Git ignores the file `go.work`, and
`go.mod` doesn't change. Delete `go.work` before a release, as others can only
build with the version in `go.mod`.

## Licences

`scripts/licences.py` collects the licences that the app shows, and those that
come with `qroc` in the tarball as `LICENSES.txt`. It finds the Go modules by
itself and names croc's word lists, but the Android libraries are listed by hand
in `android/LICENSE-libraries.txt`. Both APK builds stop if one is missing. A
module from a Go workspace has `(devel)` in place of a version.
