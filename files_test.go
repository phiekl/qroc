// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package qroc

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"
	"pxy.se/go/qroc/internal/protocol"
	"pxy.se/go/qroc/internal/send"
)

type frames struct{ queue [][]byte }

func (f *frames) WriteFrame(data []byte) error {
	f.queue = append(f.queue, data)
	return nil
}

func (f *frames) ReadFrame() ([]byte, error) {
	if len(f.queue) == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	data := f.queue[0]
	f.queue = f.queue[1:]
	return data, nil
}

func (f *frames) Close() error { return nil }

func TestFileNames(t *testing.T) {
	for _, tt := range []struct {
		name  string
		valid bool
	}{
		{"نامه\u200cها.txt", true}, {"👩\u200d💻.txt", true},
		{"\u200d", false}, {"\u200c ", false}, {"\u200b.txt", false},
		{"hidden\u202e.txt", false}, {"../file", false}, {"a\nb", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := (File{Name: tt.name}).Validate()
			if (err == nil) != tt.valid {
				t.Fatalf("Validate(%q) = %v", tt.name, err)
			}
		})
	}
}

func TestUploadWaitsForReceipts(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := protocol.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	for _, blocks := range []int{1, uploadWindow + 1} {
		t.Run(fmt.Sprintf("%d blocks", blocks), func(t *testing.T) {
			// A buffered write alone cannot confirm progress. The stream
			// returns an unrelated frame in place of the first receipt.
			wire := &frames{queue: [][]byte{make([]byte, receiptSize)}}
			writer := batch{Stream: wire, signer: signer, recipient: id.Recipient().String(),
				progress: func(int, int64) error {
					t.Fatal("reported progress without a receipt")
					return nil
				},
			}
			data := make([]byte, blocks*blockSize)
			err := writer.copyFrom(bytes.NewReader(data), make([]byte, blockSize+1+receiptSize), -1, 0)
			if err == nil || len(wire.queue) != min(blocks, uploadWindow) {
				t.Fatalf("sent %d blocks, error = %v", len(wire.queue), err)
			}
		})
	}
}

func TestFileBlocks(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := protocol.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	key := protocol.Fingerprint(signer.PublicKey())
	wire := new(frames)
	writer := batch{Stream: wire, signer: signer, recipient: id.Recipient().String()}
	marker := make([]byte, receiptSize)
	marker[0] = 1
	for _, data := range [][]byte{{0, 'a'}, {0, 'b'}, marker} {
		if err := writer.put(data); err != nil {
			t.Fatal(err)
		}
	}
	a, b, end := wire.queue[0], wire.queue[1], wire.queue[2]
	for _, tt := range []struct {
		name   string
		stream [][]byte
		size   int64
		valid  bool
	}{
		{"complete", [][]byte{a, b, end}, 2, true},
		{"unknown size", [][]byte{a, b, end}, -1, true},
		{"truncated", [][]byte{a, b}, -1, false},
		{"reordered", [][]byte{b, a, end}, 2, false},
		{"replayed", [][]byte{a, a, end}, 2, false},
		{"missing block", [][]byte{a, end}, -1, false},
		{"short", [][]byte{a, b, end}, 3, false},
		{"long", [][]byte{a, b, end}, 1, false},
		{"other signer", [][]byte{a, b, end}, 2, false},
		{"other batch", [][]byte{a, b, end}, 2, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reader := batch{Stream: &frames{tt.stream}, id: id, fingerprint: key}
			switch tt.name {
			case "other signer":
				reader.fingerprint = "unpaired"
			case "other batch":
				reader.counter++
			}
			var buf bytes.Buffer
			receipt, err := reader.copyTo(&buf, tt.size)
			if errors.Is(err, ErrShortFile) != (tt.name == "short") {
				t.Fatalf("unexpected file size error: %v", err)
			}
			if tt.valid {
				if err != nil || buf.String() != "ab" || !bytes.Equal(receipt, marker) {
					t.Fatalf("invalid result: %v", err)
				}
			} else if err == nil || receipt != nil {
				t.Fatal("acknowledged incomplete file")
			}
		})
	}
	buf := make([]byte, blockSize+1+receiptSize)
	err = writer.copyFrom(bytes.NewReader([]byte("x")), buf, 2, 0)
	if !errors.Is(err, ErrShortFile) || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("sent a shortened file: %v", err)
	}
}

// The phone asks for each batch. The computer must refuse one that doesn't fit
// the session before it joins the room.
func TestUnexpectedRequest(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := protocol.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	room, key := rand.Text(), make([]byte, 32)
	upload, download := room+" -", room+" "+id.Recipient().String()
	message := func(ctx context.Context, c *Computer) error { _, err := c.Receive(ctx); return err }
	item := func(ctx context.Context, c *Computer) error { _, err := c.ReceiveItem(ctx, FileSink{}); return err }
	text := func(ctx context.Context, c *Computer) error { return c.SendText(ctx, "hello") }
	for _, tt := range []struct {
		name  string
		send  bool
		files bool
		text  string
		run   func(context.Context, *Computer) error
	}{
		{"upload instead of a message", false, true, upload, message},
		{"download instead of a message", false, true, download, message},
		{"download from a receiving computer", false, true, download, item},
		{"upload to a sending computer", true, true, upload, text},
		{"message to a sending computer", true, false, download, text},
		{"invalid room", false, true, "room -", item},
		{"no recipient", true, true, room, text},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := send.Request{
				Relays: []string{"127.0.0.1:9009"}, Code: protocol.Code(key, 0),
				PublicKey: id.Recipient().String(), SigningKey: signer, Files: tt.files, Text: tt.text,
			}
			if err := req.Prepare(); err != nil {
				t.Fatal(err)
			}
			c := &Computer{session: session{key: slices.Clone(key)}, identity: id, signer: signer.PublicKey(), fileSigner: signer}
			c.options = Options{
				Send: tt.send,
				Transport: func(_ context.Context, _ Room, joined func() error) ([]byte, error) {
					return []byte(req.Text), joined()
				},
				OpenStream: func(context.Context, Room) (Stream, error) {
					t.Error("joined the room")
					return nil, io.EOF
				},
			}
			if err := tt.run(t.Context(), c); err == nil || !strings.Contains(err.Error(), "request") {
				t.Errorf("unexpected error: %v", err)
			}
			if !c.session.closed {
				t.Error("the session is still open")
			}
		})
	}
}

func TestTextReceipt(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := protocol.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, text string
	}{
		{"empty", ""},
		{"too long", string(bytes.Repeat([]byte{'a'}, MaxTextBytes+1))},
		{"invalid UTF-8", "\xff"},
		{"no handler", "hello"},
		{"handler error", "hello"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			wire := new(frames)
			writer := batch{Stream: wire, signer: signer, recipient: id.Recipient().String()}
			reader := batch{Stream: wire, id: id, fingerprint: protocol.Fingerprint(signer.PublicKey())}
			if err := writer.put(append(make([]byte, receiptSize), textPrefix+tt.text...)); err != nil {
				t.Fatal(err)
			}
			var sink FileSink
			called := false
			if tt.name != "no handler" {
				sink.Text = func(string) error {
					called = true
					return errors.New("cancelled")
				}
			}
			if err := reader.receiveFiles(sink); err == nil || len(wire.queue) != 0 || called != (tt.name == "handler error") {
				t.Fatalf("unexpected receipt or callback: %v, %d, %t", err, len(wire.queue), called)
			}
		})
	}
}
