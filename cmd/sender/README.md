<!--
SPDX-FileCopyrightText: 2026 Philip Eklöf

SPDX-License-Identifier: MIT
-->

# The phone's helper

The app starts one `sender` process per session. Android bundles it as
`libsender.so`. The helper owns the signing key, verification check,
shared secret and transfer counter.
The app assembles the invitation, checks its version and the public relay
list, resolves the address and handles local network permissions. Closing
standard input asks the helper to notify the computer and end the session.

After verification the helper watches for the computer leaving while
it waits for requests from the app. It uses a separate relay connection.
It reports an error and exits with status 3 if the computer ended the
session or 4 if contact could not be restored. The app watches the exit
status even when no transfer worker is reading replies.

Each transfer starts with a JSON line containing `relays` (one or two
IP addresses with ports) and one operation. The first two operations
are `invitation` and `verification` with the original QR text. A message
uses `data` with its bytes in standard Base64. The final reply reports
`sent` or an `error`. A verification failure sets `mismatch`. A relay
failure sets `relay_failed`. If a ping times out, `timed_out` lets the
app request local network permission and retry the same message with
fresh addresses before any transfer begins.
After pairing, `unsent` allows another attempt with any message or
batch, or a fresh download request in download mode. A relay failure
alone does not mean that a retry is possible.

For `upload`, the value is an array of names and sizes. The helper
requests blocks with `read` and a byte limit. The app answers with
`chunk` in standard Base64 or `end` set to true for each file.
The helper reports `written` with the running byte count for the current
file as the computer confirms blocks. The app answers each such report
with `ok` set to true, including those after `end`.

For `download` set to true, the helper reports a verified `text` string
or a `files` list. The app accepts text in memory and replies with
`ok` set to true. The helper sends the receipt and reports `sent`.

For files, the user reviews the offer on the phone.
The app answers with `ok` set to true after the user accepts and picks a
folder or false to decline the offer. It acknowledges each `chunk` after
writing and each `end` after renaming the completed document.
Declining closes the session. The app keeps the document URIs and handles
all filesystem access.
