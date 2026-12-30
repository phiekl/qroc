<!--
SPDX-FileCopyrightText: 2026 Philip Eklöf

SPDX-License-Identifier: MIT
-->

# Testing QROC

## What the checks cover

`make -j check` runs the linters and all tests except those of the app. They
don't need a phone.

- **The library** pairs two endpoints over a relay on the same computer. Its
  tests cover messages and files in both directions, invitations in parts and
  from other versions of the protocol, retries, cancellation, goodbyes, and
  networks that change or fail. They check that blocks which are cut off,
  repeated, out of order or signed by someone else are refused, and requests
  that don't fit the session. `TestTraffic` records what goes through the relay
  and checks that croc has encrypted all of it. Others check that a device can
  leave right after pairing on a slow network, and what both say when the
  connection breaks before a batch.
- **`internal/protocol`**, **`internal/send`** and **`internal/relay`** check
  encryption, signatures, counters, challenges and the list of public relays.
  The tests check that scans and file requests use the same SSHSIG namespace
  and that the computer rejects the pairing and file namespaces for scans.
- **`cmd/sender`** runs the phone's helper against a local relay, with the same
  requests as the app. Its tests also cover wrong codes, declined offers and
  what can be retried, and check that the helper only talks to the relay and
  leaves no files behind. `make no-receive` checks that the helper doesn't
  contain croc's code for receiving a text.
- **`cmd/qroc/internal/cli`** runs `qroc` in a terminal with local relays and a
  simulated phone. Its tests go through pairing, scans, text and files in both
  directions, saving, suspending, new sessions and lost connections. They check
  that the phone doesn't keep a file that changes while it's sent, that it stops
  waiting when `qroc` can't get to the room for the files, and which files each
  process inherits.
- **The other packages in `cmd/qroc/internal`** have tests for the screens and
  the editor in small and resized terminals, the editor's shortcuts, the names
  of saved files, how data is shown, joining a room again and what each process
  can access.
- **`make test-scripts`** checks the scripts for downloads, updates and releases
  without the network. It checks when `make receiver` uses the Go in `deps/` and
  when it uses the one on your path. It installs tools and libraries from saved
  files and checks that changed ones are refused. It stops an update at each
  step and checks that the next build has the right files. For a release it
  checks what the tarball contains, and that the phone's helper gets its version
  from the tag, even if the commit was built before it had one. It uses a
  replacement for `apksigner`, and checks that wrong signatures and builds that
  differ are refused.

Each build of the app runs its unit tests. `QrTest` reads QR codes from images
and `JsonTest` checks how text is shown. `RecipientTest` checks invitations and
their version, filenames, the history and the exchange with the helper.
`PublicRelaysTest` and `RelayTest` check relay addresses. The rest of the app is
only tested on a phone.

## Recording transfers

[`make screenshots`](building.md#recording-the-gifs) pairs `qroc` with an
Android 16 emulator twice. It compares the saved scan and the downloaded files
with the originals, and checks that both GIFs loop. It gives images to the app
in place of what the camera sees. Test the camera on a phone.

## On a phone

Test on Android 16 and 17, with both a public and a private relay. Before a
release, test the signed release build, as the unit tests can't find mistakes in
how it's shrunk.

### Pairing

- Pair from a terminal of 80 × 24 and from one with room for the whole code.
  Cover the camera for a few codes and resize the terminal meanwhile.
- Scan the verification QR of another session. The phone must end the session.
- Build `qroc` with `Version` set to 2 in `internal/protocol/message.go`, and
  scan its pairing QR. The app ends the pairing and says that it needs an
  update. With 0 it says that `qroc` does.
- Deny camera access. Rotate the phone and switch to another app for a moment.
- On GrapheneOS, take the network permission from the app. Pairing must fail
  with an error.

### Screen and menu

- Set a short screen timeout. The screen stays on for a minute while scanning
  for pairing, verification and other codes, and can turn off after that. It can
  also turn off in the menu and while you review a scan.
- Open the menu before, during and after pairing, and rotate the phone there.
  The relay and the buttons use the width in both orientations, and the camera
  starts again when you go back. The menu counts the transfers.
- **Scan QR**, **Send files** and **Send text** can be read with large text.
- Press Back during pairing, while sending text and during a file transfer. The
  question fits what is going on, and only mentions saved files during a file
  transfer or after you have accepted files. **Continue** and **End session**
  are on rows of their own in both orientations. TalkBack reads the question.

### Scans and text

- Send a URL, a Wi-Fi code, a vCard, a binary code and text with several lines
  that you edit after the review. Compare what the computer saves with the
  originals. The receipt shows the right kind and size.
- Paste a JSON array of 16000 zeros without spaces. The review opens within a
  second or two.
- Turn on flight mode and tap **Send**. The review comes back with an error, and
  the same scan arrives once the network is back.
- Open each entry under **Sent this session**. **Back** in the app and in
  Android both return to the same place in a long list. Failed transfers aren't
  in the list, and a new pairing starts with an empty one.

### Files to the computer

- Send an empty file, and then several files with a large video and one whose
  size Android doesn't know. The counts and sizes on the receipt are right. The
  transfer continues past a minute, and you can send a scan afterwards.
- Pick a file from a slow app, press Back before the list is shown and pick
  another. The list keeps the second one.
- Send a small and a large file, and cancel during the second. **Session ended**
  only shows the first one. Do the same with a lost connection. The next pairing
  clears the list.
- Try to send while offline, and again with the network back. You don't have to
  pair again.
- Send files with a Persian name and with a joined emoji. A name with a control
  character gives an error and leaves the session open.
- Edit a large file while it's sent. The phone says that it changed, and the
  computer doesn't keep it.
- Limit the upload to 48 KiB/s. The progress continues until the last block.
- Leave a long transfer in the background for over two minutes. The session is
  still there.
- Cut the network during a large file. The phone gives up after a minute.

### Files to the phone

- Compare the sizes on both devices. A file of 1,300,000 bytes is 1.30 MB.
- Decline, and then pair again and accept. Cancel when you choose the folder,
  and open it again.
- Save to a folder that already has a file with the same name. Compare the new
  files with the originals, and check that the old one is still the same.
- Send `12:30.txt` together with `12_30.txt`. **Saved** shows the names that the
  files have in the folder.
- Send an empty file, and a batch of empty files that takes more than a minute
  to save with a slow app.
- Cancel on each device. Only complete files have their final names. The phone
  shows no raw network error when you press N on the computer.
- The computer stays at 100% with the number of files until you press Enter or
  Q. It says so when the phone has declined.

### Text to the phone

- Run `qroc --text 'hello'`, change the text, paste another line and press
  Ctrl+S. The phone shows **Received text** without asking for a folder. Copy
  the text to another app and compare it.
- Send a line of 64 KiB, and then 64 KiB of control characters. **Text preview**
  opens at once, and **Copy full text** copies everything.
- Return after two minutes in the background. The text is gone.
- Cut the network right after pairing. The phone offers to retry the
  **Incoming transfer** without mentioning files.

### Ending a session

- End a session on the phone before you have sent anything. The computer stops
  waiting. End another after two messages and a file. You can still browse and
  save them on the computer.
- Press N and Q in different sessions while the phone is idle, shows a file
  offer and has the menu open. The phone says that the computer ended the
  session and offers to pair again.
- Leave an idle session in the background for over two minutes and open the app
  again. The session has expired, and the computer gets the goodbye if it's
  still connected.
- Switch from Wi-Fi to mobile data on a public relay. Send another scan after
  three minutes without pairing again, and end the session on the computer.
