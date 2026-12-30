<!--
SPDX-FileCopyrightText: 2026 Philip Eklöf

SPDX-License-Identifier: MIT
-->

# The Go library

Add the library to your Go module and import `pxy.se/go/qroc`:

```
go get pxy.se/go/qroc@latest
```

To use a local checkout of this repository instead, run these commands
in your module with the path to it:

```
go mod edit -replace pxy.se/go/qroc=/path/to/qroc
go get pxy.se/go/qroc@v0.0.0
```

The two functions below run on different devices. A `Computer` displays
the QR codes and a `Phone` scans them. Each uses the `context`, `errors` and
`pxy.se/go/qroc` packages. Give the context a deadline or cancel it when the
user leaves.

## Receive a message

```go
func receive(ctx context.Context, show func(qroc.QR) error) (
    data []byte, err error,
) {
    c, err := qroc.NewComputer(qroc.Options{})
    if err != nil {
        return nil, err
    }
    defer func() { err = errors.Join(err, c.Close()) }()

    if err := c.Pair(ctx, show); err != nil {
        return nil, err
    }
    return c.Receive(ctx)
}
```

The zero value of `qroc.Options` selects a public relay. Set `Relay` and
optionally `Password` for a private one. The library reads no settings.

The display callback receives the pairing QR and later the verification
QR. Render `qr.Text` exactly and return once the code is on display.
Keep both private. To animate the pairing QR, cycle through the strings
from `qr.Frames(180)` for a budget of 180 bytes per symbol. Adjust the
budget to suit the display. When `qr.Verification` is true, replace the
pairing QR with the verification QR, which is always a single code.

## Send a message

```go
func send(ctx context.Context, scan func(context.Context) (string, error),
    data []byte,
) (err error) {
    p, err := qroc.NewPhone()
    if err != nil {
        return err
    }
    defer func() { err = errors.Join(err, p.Close()) }()

    if err := p.Pair(ctx, scan); err != nil {
        return err
    }
    return p.Send(ctx, data)
}
```

The scanner returns one decoded QR string per call, preserving spaces.
It must respect cancellation. The library assembles frames and checks
the verification QR against both keys before sending the confirmation. It
skips codes that don't belong to a pairing and calls the scanner again.
`Pair` returns an error matching `qroc.ErrVersion` if the computer has an
[incompatible version](protocol.md#versions) of QROC.
Only scan a trusted display. A private relay may be on your local
network.

To exchange more messages, repeat `Send` and `Receive` before closing.
Use each endpoint sequentially. If `errors.Is(err, qroc.ErrUnsent)`
is true, the phone did not enter the room. You can retry `Send` or
`Phone.SendFiles` with the same or different data. In download mode,
retry `Phone.ReceiveFiles`. Start a fresh session after any other error,
including a lost reply to a room request.
The library accepts nonempty byte slices, including binary data. The
encrypted, signed and armored message must fit in croc's 1 MiB limit.
See [the protocol](protocol.md) and [the loopback tests](../qroc_test.go)
for a complete exchange.

## Watch a session

After pairing, call `live, err := c.Watch(ctx)` on the computer and
`live, err := p.Watch(ctx)` on the phone. Check the error and use
`live` for transfers. Both calls start the connection in the background.
Applications that omit both calls still use independent transfers.

Wait on `live.Done()` while idle. Check `context.Cause(live)` for
`qroc.ErrPeerClosed` or `qroc.ErrConnectionLost`. Cancel the original
context to leave, wait for any active call to return and close the
endpoint. A goodbye can take up to two seconds. If a file transfer fails
locally, QROC sends the goodbye before closing the file stream. The
transfer error is then the cause of cancellation. If the file connection
itself breaks, both devices end the session with
`qroc.ErrConnectionLost`. A completed or declined download ends
monitoring with `qroc.ErrClosed` as its receipt already signals the
result. The watcher uses the relay addresses from verification.

## Exchange files

Use `Computer.ReceiveItem(ctx, sink)` in place of `Receive` to accept
files alongside messages. It returns a nil message after a batch.
The phone calls `Phone.SendFiles(ctx, files, open)`. To reverse the
direction set `Options.Send` before pairing. The computer calls
`Computer.SendFiles`. If `Phone.Download()` is true after pairing, the
phone calls `Phone.ReceiveFiles(ctx, sink)`.

The computer can also call `Computer.SendText(ctx, text)` in this mode.
Supply a nonempty UTF-8 string of up to `qroc.MaxTextBytes` bytes.
The phone receives it through `FileSink.Text` instead of `Accept` and
`Save`. The library acknowledges the message when `Text` returns nil.
A missing callback or an error ends the transfer without a receipt.

A `File` has a name and a byte count. Use -1 for an unknown count.
If the file ends before the advertised byte count, the library returns
an error matching `qroc.ErrShortFile`. It also matches `io.ErrUnexpectedEOF`.
The library calls the `FileSource` function once per file after acceptance
and closes each reader. The other device supplies a `FileSink`. Its `Accept`
callback reviews the entire list. Its `Save` callback calls the supplied
write function once, closes the destination and publishes it only on
success. Return `qroc.ErrDeclined` from `Accept` to tell the sender the
recipient declined. Other errors cancel the transfer. The library
acknowledges each file after `Save` returns successfully. Callbacks and
local I/O should respect cancellation.

Set `Phone.UploadProgress` before an upload to receive the file index
and running byte count as the computer writes each verified block. A
callback error ends the session. A block receipt does not guarantee
that the computer has saved the complete file.

## Use a separate network process

By default the library runs croc in the caller's process. A computer can
set these functions in `qroc.Options` to do the networking elsewhere, as
the [`qroc` command](../cmd/qroc/README.md) does:

- `Transport` receives a croc text. `Room.Code` is the code of the text.
- `OpenStream` opens an [encrypted room](protocol.md#encrypted-rooms) for
  files or for a text to the phone.
- `OpenControl` opens the encrypted room for `Watch`. The stream must
  handle a simultaneous read and write and unblock both on cancellation
  or close. It also has to work after a stream from `OpenStream` has
  failed, as QROC then uses it to tell the phone.

For the last two, `Room.Code` is the name of the room and
`Room.Passphrase` is for croc's key exchange. Your own functions can call
`qroc.OpenStream`, which returns once the phone is in the room too.
