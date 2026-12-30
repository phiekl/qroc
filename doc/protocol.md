<!--
SPDX-FileCopyrightText: 2026 Philip Eklöf

SPDX-License-Identifier: MIT
-->

# The QROC protocol

One computer pairs with one phone. A session is temporary. Neither side
needs a saved identity. The computer generates a hybrid age key and the
phone generates an SSH signing key for this session.

Each message or file request travels as a single croc text.
Both endpoints join a fresh room for each transfer. The computer
displays each QR only after joining its room. The phone reads both
codes from the same trusted display. A private invitation can direct
the phone to a local address. For public relays both endpoints check
[the public list](manual.md#public-relays) and exclude local addresses.

## Invitation

The invitation is the text in the pairing QR. It contains eight fields
separated by spaces.

1. `QROC-SESSION1` lets the phone send. `QROC-FILES1` lets it receive
   files from the computer. The number is the [version](#versions).
2. `PUBLIC` or `PRIVATE` selects the relay policy.
3. The uppercase relay address includes its port.
4. A random code selects the introduction room.
5. A different random code selects the confirmation room.
6. The phone's introduction must contain this fresh challenge. With
   `QROC-FILES1` it is the fingerprint of the key that
   [signs the files](#file-batches-and-text-downloads).
7. The private relay password uses uppercase hex, or `-` for no password.
8. The temporary age public key uses uppercase Bech32.

The codes and challenge each contain 26 to 64 uppercase Base32
characters without padding. The first four characters of the two room
codes must differ. The password is at most 256 bytes of UTF-8. A public
invitation must use `-`. The entire invitation fits in 4096 ASCII bytes.

## Animated invitations

Each frame contains `QF1 TAG OFFSET/SIZE PART`. The tag is the first 16
bytes of the SHA-256 digest of the complete ASCII invitation in uppercase
hex. The offset starts at zero. Both the byte offset and total byte count
use four decimal digits. The part is a slice of the original invitation,
including any spaces at its edges.

The phone collects at most 4096 bytes in memory. Offsets let it reuse
overlapping parts when the display resizes. A different tag or size
starts a new collection. The phone discards conflicting fragments and
checks the digest before parsing the invitation. It skips codes that
are neither a frame nor an invitation. Ending the pairing attempt clears
any partial invitation.

## Versions

The number in the first word of the invitation is the version of the whole
protocol. It is 1 in the first release and goes up with every change that makes
two versions incompatible. The phone only supports its own version. For any
other, it ends the pairing before it contacts the relay and tells which device
to update. The devices never agree on an older version, as that could be used to
trick them into weaker protection.

An app has to recognize the invitations of all later versions to be able to say
that it needs an update. These things never change:

- The invitation starts with `QROC-SESSION` or `QROC-FILES`, the version and a
  space. The version is a decimal number of at most four digits without leading
  zeros.
- The invitation fits in 4096 printable ASCII bytes, and its frames have the
  format above.

The numbers in other texts, such as `qroc pairing v1`, only keep the kinds of
messages apart. They don't have to change with the version.

## Pairing messages

The phone encrypts each message for the computer's age key. The
croc text consists of ASCII armored age ciphertext immediately
followed by an armored SSHSIG signature. The signed bytes include
the final newline of the age armor. The phone uses a temporary
`ssh-mldsa44-ed25519` key. The computer checks the SSHSIG namespace and
signature before decrypting. Both pairing messages use `pair@qroc.pxy.se`.
The introduction contains `qroc pairing v1 CHALLENGE`. The computer
learns the phone's public key from the signature.

## Verification QR

Both devices hash the ASCII string `qroc-pair-v1`, a zero byte, the
lowercase age public key, another zero byte and the binary SSH public
key in wire format with SHA-256. They read the digest as an unsigned
big-endian integer and keep the last 60 decimal digits, padding with
zeros on the left. The verification QR contains `QROC1:` followed
by those digits without spaces, a colon and a new random Base32 challenge.
The computer requires this second challenge in the signed confirmation.
Possession of the invitation alone cannot authorize file transfers.

For the keys `age1pq1example` and `00 01 80 ff`, the QR begins like this:

```
QROC1:646667431862219233672320497364239266607141037911778342889334
```

## Transfer codes

After checking the verification QR, the phone sends `qroc confirm v1 CHALLENGE`
followed by a space and a fresh random 32-byte secret in unpadded
standard Base64. The computer requires the same signer and the fresh
challenge from the verification QR.

The first message uses counter zero. Both devices compute HMAC-SHA-256
with the secret as key and the eight-byte big-endian counter as message.
The unpadded standard Base64 encoding of the result is the croc code.
For the key containing bytes 0 through 31 and counter zero it is
`nwzZuUCX/kkpkY0riUKzRDlXQmGjXcUBY/BsZ9TkiJk`.

## Session notifications

After confirmation the applications join one additional bidirectional
room on the same relay. This connection stays open between transfers.
It is [encrypted by croc](#encrypted-rooms) like a file stream. It never
advances the transfer counter or carries user data.

Define `tag(key, label, data)` as HMAC-SHA-256 of the ASCII prefix
`qroc control v1 `, the ASCII label and the raw data, in that order.
The data defaults to empty. The room name is the uppercase unpadded
Base32 encoding of `tag(secret, "room")`. Each device derives its
outgoing key with `tag(secret, "phone")` or `tag(secret, "computer")`
and checks incoming messages with the other device's key.

Each frame carries 32 bytes. Both devices send a fresh random challenge
on each connection and answer the other's challenge with
`tag(key, "proof", challenge)`. A valid reply resets the reconnect
limit. On a broken connection both devices try the same room again
after five seconds. The first time in a session they try after 100
milliseconds, also while leaving, as an old relay can break the first
connection. They allow up to four minutes to reestablish contact.
After a phone switches networks, the relay can take about 150 seconds
to release its old connection.

Either device can send `tag(key, "bye")` at any time, including during
the challenge exchange. The peer returns `tag(key, "ack")` and ends the
session. The departing device waits at most two seconds. A device that
finds its file connection broken sends `tag(key, "lost")` in place of
`bye` and the peer then reports a lost connection. This also applies if
the connection breaks during the key exchange for a batch. An ordinary
disconnect carries no proof of an intentional goodbye. A completed or
declined download uses its existing receipt instead of a goodbye, as
messages on separate connections can arrive in either order.

## Encrypted rooms

The session notifications and each batch have a room for messages in both
directions. They use `Connect` of the
[fork of croc](building.md#the-fork-of-croc). It starts like any croc transfer,
with a SPAKE2 key exchange that confirms the key, and then encrypts each message
with that key and AES-256-GCM. The computer takes croc's receiving side and the
phone its sending side, as for a text.

The passphrase for the key exchange is the uppercase unpadded Base32 encoding of
`tag(secret, "code", ROOM)`, with the name of the room as ASCII. For the key
containing bytes 0 through 31 and the room `EXAMPLE` it is
`NHSSA36JFDJPTTCAWPCDAQO2WNXAGCR6OU7Y24BHBINHXPXVTKJA`. The relay only gets the
SHA-256 digest of the room name followed by `croc`, in lowercase hex. Croc does
the same with the room of a code, which is the first four characters of it. In
Base32 that would only give about a million rooms, and two sessions could meet
in one that stays open. The rooms here have long names of their own instead.

This hides what the messages look like. Age and SSHSIG still protect everything
inside. Croc's encryption doesn't notice if the relay repeats a message or
leaves one out, and SPAKE2 isn't a post-quantum algorithm.

Someone who looks for QROC in particular may still recognize it. A session has
several short transfers after each other and one connection that stays open.
Files go through the main port of the relay, in larger blocks than croc uses. It
would take a real croc transfer for each file to hide that. QROC would then lose
the receipts for each block and couldn't check a signature before it writes the
data.

## Messages

The phone signs scans, typed text and file requests with the SSHSIG
namespace `message@qroc.pxy.se`. For scans and typed text, the plaintext
starts with `qroc scan v1 COUNTER` followed by a newline and the original
payload bytes. The counter is decimal with no leading zeros except for
zero itself. The library and both applications accept nonempty binary
messages.

The computer checks the confirmed signing key, signature and expected
counter. The phone advances after croc reports success. The computer
advances after verifying the message. The phone can reuse the counter
only when it knows it never entered the room. The relay can connect
both sides before its admission reply reaches the phone. If that reply
is lost, the computer may already have left. Start a new pairing in
that case and after any later failure. A lost transfer acknowledgement
can leave the phone unsure whether its message arrived.

The computer can join the same room again if it loses its connection
before a phone has answered. The counter and the code stay the same.

## File batches and text downloads

In computer send mode the computer also generates an ephemeral
`ssh-mldsa44-ed25519` signer. Its introduction challenge is the SHA-256
digest of the SSH public key in wire format, in uppercase unpadded
Base32. The phone checks that fingerprint on every incoming file frame.

The phone initiates each batch with a signed, encrypted message using
`qroc files v1 COUNTER` and a newline in place of the scan prefix.
The body contains a fresh random Base32 room name, a space and either
`-` for an upload or the phone's fresh hybrid age recipient for a
download. The request consumes one counter. Scanned bytes cannot act as
requests even if their contents look identical.

The peers use the same relay and password to join that
[encrypted room](#encrypted-rooms). There is one key exchange for the whole
batch.
Each offer, block and end marker uses armored age followed by SSHSIG
with namespace `files@qroc.pxy.se`. The recipient verifies the paired
signer before decrypting. The plaintext begins with
`qroc block v1 COUNTER SEQUENCE` and a newline. The sequence starts at
zero and increases with each frame across the whole batch. A frame fits in
1 MiB before croc encrypts it.

- The offer contains a fresh 32-byte random receipt followed by a JSON
  array of up to 256 objects with `name` and `size`. Names are single UTF-8
  components of up to 255 bytes. A size of -1 means unknown.
- For a text download, the computer replaces the JSON array with the
  ASCII word `text`, a newline and 1 to 65536 bytes of UTF-8. The phone
  returns the receipt after accepting the verified message. There are no
  further blocks or end markers.
- A data block starts with byte zero and carries 1 to 262144 bytes.
  When the phone requests progress reports, the block starts with
  byte two and a fresh random 32-byte receipt before the data. The
  recipient returns this receipt after verifying and writing the block.
  The phone keeps at most four such blocks in flight and checks the
  receipts in order before sending the end marker.
- An end marker contains byte one and 31 fresh random bytes. It is the
  file receipt. The recipient checks the size if known.

The recipient returns the offer receipt in a separate frame after
acceptance, and each file receipt after saving the verified file.
To decline, the recipient returns the SHA-256 digest of the offer
receipt. This tells the sender to stop without disclosing the value
that would authorize sending files.
The sender waits for the matching receipt before reading the next file.
A missing or invalid frame or receipt ends the session.
