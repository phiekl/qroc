<!--
SPDX-FileCopyrightText: 2026 Philip Eklöf

SPDX-License-Identifier: MIT
-->

# <img src="doc/logo.svg" alt="QROC" height="96">

QROC sends QR scans, text and files from an Android phone to a Linux computer,
and text and files from the computer to the phone. The phone pairs with the
computer by scanning two QR codes in the terminal. Everything is encrypted,
signed and sent through a [croc](https://github.com/schollz/croc) relay.

The app is for arm64 devices with Android 16 or 17, primarily GrapheneOS. There
is also a [Go library](doc/library.md) for pairing and sending messages from
your own code.

## Installing the app

[<img src="doc/badge_obtainium.png" alt="Get it on Obtainium" height="72">](https://apps.obtainium.imranr.dev/redirect?r=obtainium://app/%7B%22id%22%3A%20%22se.pxy.qroc%22%2C%20%22name%22%3A%20%22QROC%22%2C%20%22author%22%3A%20%22PXY%22%2C%20%22url%22%3A%20%22https%3A%2F%2Fpxy.se%2Fapk%2Fqroc-release-signed.apk%22%2C%20%22additionalSettings%22%3A%20%22%7B%5C%22versionSource%5C%22%3A%20%5C%22apk%5C%22%2C%20%5C%22allowedSigningCertHashes%5C%22%3A%20%5C%22A4%3AF2%3A6D%3A16%3AAF%3AF5%3A2A%3A35%3AEA%3AB6%3AFF%3A1C%3A49%3A41%3AE7%3A4E%3AB1%3A93%3AB3%3A5B%3AB2%3A00%3A2E%3AE2%3AC6%3A05%3A09%3A1C%3A06%3A03%3AB4%3A7D%5C%22%7D%22%7D)

[Obtainium](https://obtainium.imranr.dev) is the recommended way to install the
app. It also tells you when there is a new version. Obtainium 1.7.6 or later is
recommended, as its **Version from APK** feature reads the app's real version.
Open the badge's link on your phone to add the app with this address:

```
https://pxy.se/apk/qroc-release-signed.apk
```

Android only checks that an update is signed with the same key as the installed
app. The link makes Obtainium check the first install too. It fills in
**Expected signing certificate hashes** in the app's options with the SHA-256
fingerprint of the certificate in [signing/cert.pem](signing/cert.pem):

```
A4:F2:6D:16:AF:F5:2A:35:EA:B6:FF:1C:49:41:E7:4E:B1:93:B3:5B:B2:00:2E:E2:C6:05:09:1C:06:03:B4:7D
```

You can calculate the fingerprint yourself in a clone of this repository:

```
openssl x509 -in signing/cert.pem -noout -fingerprint -sha256
```

The [releases on GitHub](https://github.com/phiekl/qroc/releases) have copies of
the same APKs.

## Installing `qroc` on the computer

For 64-bit x86 Linux, download the tarball from the
[latest release](https://github.com/phiekl/qroc/releases/latest), unpack it and
copy `qroc` to a directory on your path:

```
tar -xzf qroc-v0.1.0-linux-amd64.tar.gz
cp qroc-v0.1.0-linux-amd64/qroc ~/.local/bin/
```

You can also install it with Go, which must be at least as new as the version in
[go.mod](go.mod). Go puts it in `~/go/bin` unless you have set another
directory.

```
go install pxy.se/go/qroc/cmd/qroc@latest
```

Or build it in a clone of this repository:

```
make receiver
cp build/qroc ~/.local/bin/
```

[Building](doc/building.md) tells what that needs, and how to build the app.

## Checking a download

The APK and the tarball are logged with [Sigsum](https://www.sigsum.org). Each
has a proof of that, which is signed with an SSH key. To check a file, download
its `.proof` and `.proof.sig` too and run this in a clone of this repository,
with [`ssh-sign`](https://pxy.se/go/ssh-sign) and `sigsum-verify` from
[sigsum-go](https://git.glasklar.is/sigsum/core/sigsum-go):

```
file=~/Downloads/qroc-v0.1.0-linux-amd64.tar.gz
ssh-sign check -k "$(cat signing/ssh.pub)" -n rel-qroc \
    -f $file.proof -s $file.proof.sig
sigsum-verify -k signing/sigsum.pub -P sigsum-generic-2025-1 \
    $file.proof < $file
```

## Using it

### From phone to computer

Run `qroc` in a terminal.

1. Open the app, allow camera access and point the camera at the pairing QR in
   the terminal.
2. Keep the camera there while the phone scans the verification QR, which it
   uses to check the keys of both devices.
3. Choose **Scan QR**, **Send text** or **Send files**. Review the content and
   tap **Send**.
4. The computer shows the message, or where it saved each file. Press S to save
   a message as **plaintext**, N to start a new session or Q to quit.

<img src="doc/screenshots/receive.gif" width="800"
     alt="The phone scans a ticket from Göteborg to København and sends
          the JSON. The computer verifies it and saves it when you press S.">

### From computer to phone

Give the paths of the files to `qroc`, or write a message with `qroc --text`:

```
qroc Göteborg.pdf København.jpg
```

Check the files and press Enter, or press Ctrl+S when you have written the
message. Then pair as above. The phone shows a message at once. For files, tap
**Accept and save** and choose a folder.

<img src="doc/screenshots/files.gif" width="800"
     alt="The computer lists two files and their sizes. The phone accepts
          them and confirms both are saved as the computer reaches 100%.">

The [manual](doc/manual.md) has the details, such as all keys and what to do
when a transfer fails.

## Security

**Keep both QR codes private.** The pairing QR contains the codes for the
session, and the password of your own relay if you use one. Only scan a QR from
a computer that you intend to pair with. The recordings above only show a few
codes from expired sessions on a local relay.

Each session has fresh keys, and neither device saves the pairing. Scans and
text stay in memory unless you save them. The verification QR identifies the
keys of both devices.

Each device encrypts what it sends with [age](https://age-encryption.org) and
signs the result with SSHSIG. Both use post-quantum algorithms together with
classical ones, ML-KEM-768 with X25519 for the encryption and ML-DSA-44 with
Ed25519 for the signatures. The other device verifies the signature before it
decrypts anything. Croc encrypts all of it once more, with a key that the two
devices agree on for each transfer. See [the protocol](doc/protocol.md) for the
details.

The devices only connect to the relay, never to each other. The relay can't read
what you send, but it can see the addresses of both devices, the time and the
size of each transfer. QROC uses croc's public relays unless you set
[your own](doc/manual.md#your-own-relay).

## Documentation

- [Manual](doc/manual.md): using QROC and your own relay
- [Building](doc/building.md): the make targets, offline builds and versions
- [Releasing](doc/releasing.md): building, signing and publishing a release
- [Updating](doc/updating.md): new versions of tools and libraries
- [Testing](doc/testing.md): what the checks cover and what to try on a phone
- [Go library](doc/library.md): pairing and sending messages from your own code
- [Protocol](doc/protocol.md): the QR codes, keys and messages
- [The `qroc` command](cmd/qroc/README.md): its processes and their access
- [The phone's helper](cmd/sender/README.md): how the app talks to it

## Licence

QROC is under the MIT licence. So is croc. The app shows the licences of
everything it contains under **Menu**, and the tarball has those of `qroc` in
`LICENSES.txt`. The Obtainium badge above comes from Obtainium, which is under
the GNU GPL version 3.
