<!--
SPDX-FileCopyrightText: 2026 Philip Eklöf

SPDX-License-Identifier: MIT
-->

# Releasing QROC

## The VMs

Each release uses four disposable VMs in Qubes OS.

- **`rel-qroc-clone`** clones the repository and downloads the dependencies.
- **`rel-qroc-build`** has no network, it builds the release.
- **`rel-qroc-signer`** has no network, it signs the release with a YubiKey.
- **`rel-qroc-sigsum`** sends the checksums to the public log and gets the
  proofs.

## The keys

The YubiKey has these keys. Their public parts are in [`signing/`](../signing).

| Slot | Signs                    | Public part  |
|------|--------------------------|--------------|
| `90` | The APK                  | `cert.pem`   |
| `88` | The checksums in the log | `sigsum.pub` |
| `9c` | The proofs from the log  | `ssh.pub`    |

Android only updates the app if the new version is signed with the same key and
certificate. Before the first release, make sure that you have a copy of the
key, as an encrypted file in a safe place or on a second YubiKey. A key that was
created on a YubiKey can't be copied from it. If the only copy is lost, everyone
has to uninstall the app to get a new version. Before you create or import a
key, check with `ykman piv info` that the slot isn't already in use. The new key
replaces the one that is there.

`rel-qroc-sigsum` gets a key of its own, that only makes the log count the
release in the rate limit for `pxy.se` - it's not used for signing the release.
The TXT record `_sigsum_v1.pxy.se` has the public part of this key.

## Tag the release

Commit everything in the dev environment. Then tag the commit to give the
release its [version](building.md#versions), and sign the tag. Use a tag like
`v1.2.3` with at most two digits in each part. The build stops at a tag such as
`v1.0.0-rc1`, as builds after it could get a higher number than the final
release.

```
(
  read -rep 'ENTER GIT TAG: ' TAG
  git tag -s "$TAG"
)
```

Don't push the tag to GitHub until the release works. Go's module proxy may keep
that version for good.

## Create disposable VMs

In `dom0`:
```
qvm-p-rel-dispvm-create qroc
```

## Copy the git repository

Copy the whole repo from the dev environment:

```
qvm-copy qroc # to rel-qroc-clone
```

## Build the release

### *rel-qroc-clone*

```
(
  set -eu
  read -rep 'ENTER GIT TAG: ' TAG
  set -x
  cd ~/QubesIncoming/dev/qroc
  git clean -dfx
  git reset --hard "$TAG"
  make downloads
  git bundle create downloads/qroc.bundle "$TAG"
  qvm-copy downloads # to rel-qroc-build
)
```

Don't copy the repo itself. Its `.git/config` could make `git verify-tag` accept
any tag, and a bundle has no settings.

*rel-qroc-clone* can be shut down now, not needed anymore.

### *rel-qroc-build*

```
(
  set -eu
  read -rep 'ENTER GIT TAG: ' TAG
  set -x
  cd ~/QubesIncoming/rel-qroc-clone
  git -c advice.detachedHead=false clone -b "$TAG" downloads/qroc.bundle qroc
  cd qroc
  git config --global gpg.ssh.allowedSignersFile ~/allowed_signers
  pk='AAAAC3NzaC1lZDI1NTE5AAAAIM4vyqlTYnqDPKepX/ZSM9xAjJDtKprEJlMdXVBrmbnQ'
  echo "phi@pxy.se namespaces=\"git\" ssh-ed25519 $pk" > ~/allowed_signers
  git verify-tag "$TAG"
)
```

Only go on if the tag has a good signature from the expected key.

```
(
  set -eux
  cd ~/QubesIncoming/rel-qroc-clone/qroc
  mv ../downloads .
  make release
  qvm-copy build/*.apk build/qroc-*.tar.gz # to rel-qroc-signer
)
```

## Sign and verify the APK

### *rel-qroc-signer*

With the YubiKey attached:
```
(
  set -eux
  sudo systemctl start pcscd
  cd ~/QubesIncoming/rel-qroc-build
  apk-piv-sign -s 90 -o qroc-release-signed.apk qroc-release-unsigned.apk
  qvm-copy qroc-release-signed.apk # to rel-qroc-build
)
```

### *rel-qroc-build*

```
(
  set -eux
  cd ~/QubesIncoming/rel-qroc-clone/qroc
  mv ../../rel-qroc-signer/qroc-release-signed.apk build/
  make verify-sign
)
```

Android's `apksigner` checks the signature. The APK must have exactly one
signer, with the certificate in [signing/cert.pem](../signing/cert.pem).

*rel-qroc-build* can be shut down now, not needed anymore.

## Try the release

### *rel-qroc-signer*

Copy the tarball to another online VM, unpack it and start `qroc`. Install the
signed APK on a phone, pair it and send a scan. The release leaves out unused
code and resources, and the unit tests can't find mistakes in that.
[Testing](testing.md#on-a-phone) has more to try.

```
qvm-copy ~/QubesIncoming/rel-qroc-build/qroc-*-linux-amd64.tar.gz
qvm-copy ~/QubesIncoming/rel-qroc-build/qroc-release-signed.apk
```

Uninstall the debug app first. A phone that has it refuses the release, as the
keys differ.

## Log the release

The APK and the tarball are logged with [Sigsum](https://www.sigsum.org). The
proofs show that the files are in a public log, and are signed too. Nothing can
be removed from the log. Do this when the release works.

### *rel-qroc-signer* (agent terminal)

```
(
  set -eux
  sudo systemctl start pcscd
  yubikey-agent -l ~/agent.88 -s 88
)
```

Keep this terminal running.

### *rel-qroc-signer*

```
(
  set -eux
  cd ~/QubesIncoming/rel-qroc-build
  apk=qroc-release-signed.apk
  tar="$(echo qroc-*-linux-amd64.tar.gz)"
  export SSH_AUTH_SOCK=~/agent.88
  sigsum-submit -k <(ssh-add -L) "$apk" "$tar"
  qvm-copy *.req # to rel-qroc-sigsum
)
```

### *rel-qroc-sigsum*

Paste the encrypted key for the submission and press Ctrl+D:

```
( umask 077; cat > ~/sigsum-sub.key; )
```

Then submit to the log:

```
(
  set -eux
  ssh-add -D
  ssh-add ~/sigsum-sub.key
  ssh-add -L > ~/sigsum-sub.pub
  cd ~/QubesIncoming/rel-qroc-signer
  sigsum-submit -a ~/sigsum-sub.pub -P sigsum-generic-2025-1 -d pxy.se *.req
  qvm-copy *.proof # to rel-qroc-signer
)
```

*rel-qroc-sigsum* can be shut down now, not needed anymore.

## Sign the proofs

### *rel-qroc-signer*

```
(
  set -eux
  cd ~/QubesIncoming/rel-qroc-sigsum
  apk=qroc-release-signed.apk
  tar_proof="$(echo qroc-*-linux-amd64.tar.gz.proof)"
  export SSH_AUTH_SOCK=~/agent.88
  sigsum-verify -k <(ssh-add -L) -P sigsum-generic-2025-1 "$tar_proof" \
      < ../rel-qroc-build/"${tar_proof%.proof}"; echo $?
  sigsum-verify -k <(ssh-add -L) -P sigsum-generic-2025-1 "$apk.proof" \
      < ../rel-qroc-build/"$apk"; echo $?
)
```

Only go on if both commands print 0.

### *rel-qroc-signer* (agent terminal)

Stop the agent in the agent terminal and start one for slot `9c`:

```
yubikey-agent -l ~/agent.9c -s 9c
```

### *rel-qroc-signer*

```
(
  set -eux
  export SSH_AUTH_SOCK=~/agent.9c
  key="$(ssh-add -L)"
  cd ~/QubesIncoming/rel-qroc-sigsum
  apk=qroc-release-signed.apk
  tar_proof="$(echo qroc-*-linux-amd64.tar.gz.proof)"
  ssh-sign sign -k "$key" -n rel-qroc < "$tar_proof" > "$tar_proof.sig"
  ssh-sign sign -k "$key" -n rel-qroc < "$apk.proof" > "$apk.proof.sig"
  ssh-sign check -k "$key" -n rel-qroc -f "$tar_proof" < "$tar_proof.sig"
  ssh-sign check -k "$key" -n rel-qroc -f "$apk.proof" < "$apk.proof.sig"
  qvm-copy {"${tar_proof%.proof}","$apk"}.proof{,.sig} \
    ../rel-qroc-build/{"${tar_proof%.proof}","$apk"} # to the VM with GitHub
)
```

*rel-qroc-signer* can be shut down now, not needed anymore.

## Publish the release


1. Push the tag to GitHub from the dev environment. The tag is also the
   version of the Go library and of `qroc`, and
   `go install pxy.se/go/qroc/cmd/qroc@latest` then installs the new one.
2. Create a new [GitHub release](https://github.com/phiekl/qroc/releases) and
   attach the six files.
3. Upload the APK as `https://pxy.se/apk/qroc-release-signed.apk` as well.
   Every release replaces the one before it at the same address.
4. Start another disposable VM.
   1. Download the release files.
   2. `git clone https://github.com/phiekl/qroc.git`
   3. Check the files as in the [README](../README.md#checking-a-download).
      This also shows that the keys in `signing/` are the right ones.

## Reproducible build

Anyone can check that a release was built from the code in this repository. This
needs a trusted checkout with the whole git history and tags, and the tools from
`make deps`:

```
make verify-reproducible
```

Add `SIGNED_APK=/path/to/release.apk` to check an APK that you have downloaded.

The command first does what `make verify-sign` does. It then reads the commit
from the Go helper in the APK and runs `make apk-release` for that commit in a
temporary clone under `build/`, without anything that was built before. It takes
the tools and libraries from `deps/` and downloads those that are missing there.
The commit must be in the history of your current branch, and the release must
have been built without changes or untracked files. Allow several GB of space.
Your checkout and the APKs in `build/` stay as they are.

Every byte must match, apart from the signature and the offset in the ZIP file
that changed with it. The command prints the SHA-256 checksum of the unsigned
APK if they do, and fails with both checksums otherwise.
