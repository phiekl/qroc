<!--
SPDX-FileCopyrightText: 2026 Philip Eklöf

SPDX-License-Identifier: MIT
-->

# Using QROC

This manual calls the program on the computer `qroc` and the one on the phone
the app. The [README](https://pxy.se/go/qroc) tells how to install both. Update
them together, as different versions may not work with each other. When you scan
the pairing QR, the app tells you if one of them is too old:

- "This QR is from a newer version of qroc. Update the app."
- "This QR is from an older version of qroc. Update qroc on the computer."

`qroc --help` shows the options and `qroc --version` the version.

## Pairing

1. Run `qroc` in a UTF-8 terminal on the computer. It shows the pairing QR.
2. Open the app, allow camera access and point the camera at the pairing QR. If
   the whole code doesn't fit in the terminal, `qroc` cycles through smaller
   ones. Hold the phone steady while it shows the progress. It picks up missed
   codes on the next pass.
3. Keep the camera there while the computer shows the verification QR. The phone
   uses it to check the keys of both devices, and then confirms the pairing. If
   the keys don't match, the phone ends the session. Check that you scan the
   right computer and press N there to pair again.

The terminal needs at least 41 columns and 24 rows. A larger terminal or a
smaller font usually means fewer codes to scan. You can resize the terminal
while scanning, as the phone keeps the parts that it has read.

**Keep both QR codes private.** The pairing QR contains the codes for the
session, and the password of your own relay if you use one. Only scan a QR from
a computer that you intend to pair with.

Each session has fresh keys and pairs one phone with one computer. Neither
device saves the pairing, and you have to pair again when you have closed either
program.

## From phone to computer

You can send scans, text and files in any order during a session. Tap
**Send more** after each transfer to return to the choices.

### Scans and text

Choose **Scan QR** to scan a code or **Send text** to type or paste up to 32768
characters. Review the content and tap **Send**.

Both devices show JSON with indentation and binary data as hexadecimal. The
computer also lays out Wi-Fi codes and vCards. Control characters, invisible
characters and those that change the direction of text are shown as escapes such
as `\u202e`, but the phone sends the original and the computer saves it. Neither
device follows links or acts on the content.

The app sends the exact bytes of a binary code. When a code says which character
encoding it uses, or has Latin-1 text next to kanji, the app can send the text
as UTF-8 instead. This can change bytes in a code that mixes kanji with binary
data.

### Files

Choose **Send files** and pick one or more files. Check the list and tap
**Send**. The computer saves each file when it's complete and shows where.

The progress counts what the computer has verified and written. Wait for the
receipt before you close the app. If the transfer stops partway through,
**Session ended** shows the files that the computer confirmed. Tap
**View files** to see their names. The computer may have saved one more file
just before the connection broke. Check there before you send the files again.

### On the computer

`qroc` shows what it receives between two lines, along with the time. New items
appear at once, unless you are looking at an older one.

| Key                      | What it does                                   |
|--------------------------|------------------------------------------------|
| Left and Right           | Show an older or a newer item                  |
| Space                    | Hide the item, until you press Left            |
| Up, Down, `k` and `j`    | Scroll by a line                               |
| Page Up and Page Down    | Scroll by a page                               |
| Home and End             | Go to the beginning or the end                 |
| S                        | Save the message                               |
| A                        | Save all messages, also those that are hidden  |
| D                        | Show or hide details when a connection failed  |
| N                        | Start a new session                            |
| Q or Ctrl+C              | Quit                                           |
| Ctrl+Z                   | Suspend `qroc`, until you run `fg`             |

If pairing fails, Enter also starts a new session. A transfer can time out on
the phone while `qroc` is suspended.

The history lasts one session and holds up to 1000 items or 8 MiB. The oldest
ones drop out first. When the session has ended, you can still browse the
history and save messages until you press N or Q.

### Saving on the computer

`qroc` makes a private directory for each session under `$TMPDIR`, or `/tmp` if
that isn't set. It saves files there by itself under their own names. A name
that is already taken gets a suffix.

Messages are only saved when you press S or A. The file has the exact bytes from
the phone as **plaintext**, and its name is the time when the computer received
the message, such as `20261203-100405.000000123.json`. Other text gets the
extension `.txt` and binary data `.bin`.

S and A skip messages that are already saved, but save a message again if you
have moved or deleted its file. They can't do that for a received file, and name
those that are gone. `qroc` only looks for the name of a file. If you move one
away and receive another with the same name, the history shows the new one for
both.

You can rename the directory during the session, and `qroc` then shows the new
path. The system may clear temporary files later. Move the files somewhere else
if you want to keep them. `qroc` removes the directory when the session ends if
it's empty. If it can't make a directory, you can still receive and read
messages.

## From computer to phone

### Sending files

Give the paths of the files to `qroc`:

```
qroc notes.txt pictures/*.jpg
```

Put `--` before a name that looks like an option, as in `qroc -- --help`.

Check the names and sizes and press Enter to start pairing, or Q to cancel. If
two files have the same name, `qroc` shows their paths, but the phone only gets
the names. If a file has changed size or been replaced in the meantime, `qroc`
shows the list again.

After pairing, the phone shows the offer. Tap **Decline** to end the session, or
**Accept and save** to choose where to save the files. The app makes a new
directory there, and needs a place where it can create directories and rename
files.

The computer shows **Transfer complete** at 100% once the phone has saved all
files. Press Enter or Q to quit, or N to offer the same paths again in a new
session. You can then review the files again.

### Sending text

`qroc --text` opens an editor for up to 64 KiB of text. You can also give it a
message to start with, as in `qroc --text 'hello'`. Leave that out for private
text, as arguments may show up in the shell's history and in process listings.

| Key                       | What it does                                  |
|---------------------------|-----------------------------------------------|
| Ctrl+S                    | Start pairing                                 |
| Ctrl+C                    | Cancel                                        |
| Enter                     | Start a new line                              |
| Arrows, Page Up/Down      | Move                                          |
| Alt+B and Alt+F           | Move back or forward by a word                |
| Home or Ctrl+A            | Go to the beginning of the line               |
| End or Ctrl+E             | Go to the end of the line                     |
| Ctrl+U and Ctrl+K         | Delete to the beginning or the end            |
| Alt+Backspace and Alt+D   | Delete the previous or the next word          |
| Ctrl+W                    | Delete back to the previous space             |
| Ctrl+D                    | Delete the next character                     |

If you paste too much, the editor leaves the text as it was and shows a warning.
Press Ctrl+S once to dismiss it and again to pair.

After pairing, the phone shows the text at once, or a **Text preview** if it's
long. **Copy text** and **Copy full text** both copy all of the original text.
The app clears the text from the screen when you pair again and when the session
expires in the background, but it can't clear the clipboard. On the computer, N
opens the editor again with the same text.

## File names and changed files

Each transfer can have up to 256 files, and each name up to 255 bytes in UTF-8.
QROC refuses names with path separators, control characters or other formatting
characters, except for the joiners in Persian words and emoji.

Android doesn't allow the characters `"*:<>?|` in names. The app replaces them
with underscores when it receives files, and numbers names that would be the
same. The offer shows the names after that. The place where you save the files
may still change a name. **Saved** then shows the new one, or asks you to check
it in the folder.

Both devices read each file twice and compare the contents, as another program
may write to the file meanwhile. If it has changed, the session ends and the
other device doesn't keep the file. Send it again when the other program is
done. The comparison can miss a program that keeps changing parts of a file back
and forth. A file from an app that gives other contents each time can't be sent.

If you cancel a transfer, the files that are complete stay in place. If the app
is stopped or can't write, a temporary file with a partial name may be left.

## On the phone

**Sent this session** below the choices lists what you have sent. Tap an entry
to see the message or the names and sizes of the files. The app keeps the latest
100 transfers in memory. Anyone with the unlocked phone can open them, including
passwords that you have sent. End the session to clear the list. Copies of the
text can remain in memory until Android reclaims it.

**Menu** shows if the phone is paired, which relay it uses and the number of
transfers. Tap **End session** there to end the session on both devices. N and Q
on the computer also end it on both.

The screen stays on during a transfer and for a minute while scanning. After
that, or in the menu, the phone can lock itself as usual.

The session ends when the app has been in the background for two minutes. During
a file transfer, that time starts when the transfer is done. Keep the app open
during a long transfer, as Android can still stop an app in the background. If
Android freezes the app, the computer may show **Paired** until you open the app
again.

Android blocks screenshots of the app and hides it in the recent apps.

## When a transfer fails

The phone gives up when a transfer has made no progress for a minute. If nothing
was sent, as when the phone is offline, the app returns to the review. Tap
**Send** to try again.

After any other failure, pair again on both devices. If the connection broke
just as a message arrived, the phone can't tell if the computer has it. Check
the computer before you send it again.

Between transfers, the devices stay in contact through the relay. If the
connection breaks, they have four minutes to connect again. That is enough for
the phone to change network, as from Wi-Fi to mobile data. After that the
session ends, and the app clears any text that you haven't sent.

Croc's relays close a connection after three hours by default, also during a
transfer. A file that was interrupted has to start over. Split the files into
several transfers if they could take longer than that.

## Relays

Both devices use [croc](https://github.com/schollz/croc) through a relay. They
never look for each other on the local network or connect directly. The relay
can't read what you send, but it can see the addresses of both devices, the time
and the size of each transfer.

### Public relays

By default, `qroc` looks up croc's public relays in the TXT record of
`relays.getcroc.com` and tries them in random order until one accepts it. The
phone checks that the relay is still in the list before each transfer. The list
is unsigned and depends on the name servers that the devices use. Both devices
refuse local addresses in it.

### Your own relay

Use a recent version of croc 11. File transfers can occasionally fail to start
with older versions such as 10.7.0 and 11.2.0. The relay needs at least two open
ports. For example, start it like this:

```
CROC_PASS=PASSWORD croc relay --ports 9009,9010
```

Then set these variables when you run `qroc`. The phone gets both from the
pairing QR.

```
QROC_RELAY=relay.example:9009 QROC_RELAY_PASSWORD=PASSWORD qroc
```

The port is 9009 if you leave it out, and the password is croc's own. The
password can have up to 256 bytes. `qroc` stops with an error if there is a
password but no relay. It never uses a public relay when you have set your own.
Android 17 may ask for permission to find nearby devices if the relay is on your
local network.
