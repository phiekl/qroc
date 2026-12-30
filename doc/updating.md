<!--
SPDX-FileCopyrightText: 2026 Philip Eklöf

SPDX-License-Identifier: MIT
-->

# Updating the tools and libraries

Nothing is updated by itself. `make update` shows which newer versions there are
and how to get them. Set what to update in these variables. They can be
combined, as in `make update GOLANG=yes GOMOD=all`.

- `GOLANG` updates Go. Set it to `yes` or a version, such as `1.27.5`.
- `JAVA` updates Java. `yes` keeps the major version. Set it to a version, such
  as `29` or `25.0.5.1+2`, to choose another one.
- `GRADLE` updates Gradle. Set it to `yes` or a version, such as `9.9.4`.
- `SDK` updates the Android SDK. `yes` updates the build tools and gets fixes to
  the platform. A number, such as `37`, also changes the platform. The app then
  targets that version of Android and needs at least the one before.
- `GOMOD` updates Go modules. `all` updates those that QROC uses itself. Set
  it to `MODULE` or `MODULE@v1.2.3` for a single one, also one that another
  module brings in.
- `ANDROID` updates Android libraries. `all` updates all of them and the Android
  plugin. Set it to `GROUP:NAME` or `GROUP:NAME:1.2.3` for one library along
  with the others in its group. The plugin is `com.android.application` or
  `com.android.application:9.5.3`.

A version can also be older than the current one. Without a version, the update
skips betas, and keeps to the `-android` or `-jre` versions of libraries that
have both.

`ANDROID` can also name a library that another one brings into the app, such as
Guava:

```
make update ANDROID=com.google.guava:guava
```

This sets a minimum version for that library in `android/app/build.gradle.kts`.
`make update` then checks it like the others, and `ANDROID=all` updates it. The
minimum doesn't add the library if nothing needs it, and Gradle still picks a
higher version if another library needs that. You can also set a version
yourself, as in `ANDROID=com.google.guava:guava:33.8.0-android`. The update
refuses one that is lower than the version in use, unless it's only the minimum
that keeps it that high.

The update also needs `gpg`, which a build doesn't. It checks the signatures,
writes the new versions and checksums, runs `make -j check` and
`make apk-debug`, and shows what has changed. It doesn't commit anything. Try
the app on a phone before you commit. If something goes wrong before the checks,
the updater restores the previous versions and the Android libraries that belong
to them. If it's killed, undo its changes with git. The next build then finds
the old libraries or downloads them again.

Don't run `make deps` or build the app in the same checkout during an update.
Gradle's list of libraries is incomplete meanwhile. The build could fail, or
take the old libraries that the update needs if it's stopped.

Prefer a major version of Java with long term support, such as 25. Java only
runs the build.

Some things still have to be done by hand:

- If the app contains a project that is new, `make apk-debug` stops until
  `android/LICENSE-libraries.txt` covers it.
- If the app's code doesn't build with a new Android library, change the code
  first and run the update again.
- A new platform also raises the oldest Android version that the app runs on,
  and changes how Android treats the app. Read what changes for apps that target
  the new version, and try the app on both versions. Also change the versions in
  the [README](../README.md) and in [testing](testing.md).
- A new major version of a Go module has another path, and `make update` doesn't
  show it.
- The fork of croc is only updated when it has a new version itself. Its README
  says what to look at when there is a new version of the official croc.
- To add an Android library, write it with its version in
  `android/app/build.gradle.kts` and run the update with that version.

Gradle doesn't read `HTTPS_PROXY`. If it needs a proxy to update the Android
libraries, set that in `~/.gradle/gradle.properties`.

## README recordings

`make check` and `make update` skip the recorder's Go module. Update its
dependencies with `go get MODULE@VERSION` in `doc/screenshots/gen`. Run
`go mod tidy`, `go vet ./...` and `staticcheck ./...` there.

The updater also skips the emulator, platform tools and Android image. Edit
their versions, download URLs and SHA-256 checksums under `screenshots` in
`tools.json`. If the image directory changes, update `image.sysdir.1` and
`target` in `scripts/screenshots.py` too.

Run [`make screenshots`](building.md#recording-the-gifs) from the repository
root to test both transfers. This replaces both README GIFs.

## Checksums

Nothing is downloaded and used unless its checksum is the one in the repository:

- `tools.json` has those of Go, Java, Gradle and the Android SDK, along with
  their versions. It also has the addresses that these and the Android libraries
  are downloaded from. `{version}` stands for the version there, `{version_}`
  for the same with `_` instead of `+`, and `{major}` for its first number.
- `android/gradle/verification-metadata.xml` has those of the Android libraries
  and Gradle's plugins. Gradle checks them again when it builds.
- `go.sum` and `doc/screenshots/gen/go.sum` have those of the Go modules.

## Signatures

A new checksum only says that the file stays the same from then on. The update
checks who made the file as well:

- **Go, Java and Gradle** have to be signed with the key whose fingerprint is in
  `tools.json`.
- **Android libraries and plugins** have to be signed with a key that
  `verification-metadata.xml` trusts for their group. Some have no signature,
  and the update shows a warning when it comes across a new one, and how many
  there were. It stops if the version before had a signature. Gradle refuses
  each file until the update has checked it and written down its checksum. That
  takes several rounds, as Gradle doesn't find all files at once. The checksum
  of a file that was in the list already, or in the one that is committed, can't
  change. The update stops if those two lists don't agree.
- **Go modules** have no signatures. Go compares them with its public
  [checksum database](https://sum.golang.org), which makes sure that everyone
  gets the same files.
- **The Android SDK** has no signatures either. It's compared with the checksums
  in
  [Google's list](https://dl.google.com/android/repository/repository2-3.xml),
  and the update shows a warning.

The keys are in `android/gradle/verification-keyring.keys`. If a file is signed
with another key, the update gets that from a key server. It stops and shows the
key, unless the key belongs to one that is trusted already. Check that it's the
right one, for example on the project's website, and run the same command with
`TRUST=FINGERPRINT` added. The key is then stored with the others. Several
fingerprints are separated by commas.
