// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"pxy.se/go/qroc"
)

// fileEvent has the fields that the helper sends during a file transfer.
type fileEvent struct {
	Sent    bool        `json:"sent"`
	Files   []qroc.File `json:"files"`
	Read    int         `json:"read"`
	Written int         `json:"written"`
	Chunk   []byte      `json:"chunk"`
	End     bool        `json:"end"`
}

func (s *sender) nextFile(t *testing.T) (e fileEvent) {
	t.Helper()
	s.decode(t, &e)
	return e
}

// testBatch returns a file of several blocks and an empty one.
func testBatch() ([]qroc.File, [][]byte) {
	large := bytes.Repeat([]byte{0, 255, 42, 128}, 290001)
	return []qroc.File{{Name: "photo.bin", Size: int64(len(large))}, {Name: "empty"}}, [][]byte{large, nil}
}

// saveFiles accepts a batch on the computer and writes file i to saved[i].
func saveFiles(ctx context.Context, c *qroc.Computer, saved []bytes.Buffer) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := c.ReceiveItem(ctx, qroc.FileSink{
			Accept: func([]qroc.File) error { return nil },
			Save:   func(i int, _ qroc.File, write func(io.Writer) error) error { return write(&saved[i]) },
		})
		done <- err
	}()
	return done
}

// upload answers the requests for one file, of which e is the first. It checks
// that the computer confirms every byte and returns the event after that.
func (s *sender) upload(t *testing.T, e fileEvent, contents []byte) fileEvent {
	t.Helper()
	sent, written := 0, 0
	respond := func(field string, value any) {
		t.Helper()
		s.respond(t, field, value)
		for e = s.nextFile(t); e.Written != 0; e = s.nextFile(t) {
			if e.Written <= written || e.Written > sent {
				t.Fatalf("confirmed %d bytes after %d, but only %d are sent", e.Written, written, sent)
			}
			written = e.Written
			s.respond(t, "ok", true)
		}
	}
	for {
		if e.Read <= 0 {
			t.Fatalf("expected a request for data, got %+v", e)
		}
		if sent == len(contents) {
			break
		}
		block := contents[sent:min(sent+e.Read, len(contents))]
		sent += len(block)
		respond("chunk", block)
	}
	respond("end", true)
	if written != len(contents) {
		t.Fatalf("confirmed %d bytes, want %d", written, len(contents))
	}
	return e
}

func TestHelperUpload(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	s, c, addresses := pair(t, ctx, startRelay(t))
	files, contents := testBatch()
	saved := make([]bytes.Buffer, len(files))
	done := saveFiles(ctx, c, saved)
	s.write(t, request{Relays: addresses, Upload: files})
	e := s.nextFile(t)
	for _, data := range contents {
		e = s.upload(t, e, data)
	}
	if !e.Sent {
		t.Fatalf("expected sent, got %+v", e)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for i, want := range contents {
		if !bytes.Equal(saved[i].Bytes(), want) {
			t.Errorf("saved other contents for %s", files[i].Name)
		}
	}

	// The session goes on after the files.
	scan := []byte{0, 1, 255, 128}
	s.write(t, request{Relays: addresses, Data: scan})
	if got, err := c.Receive(ctx); err != nil || !bytes.Equal(got, scan) {
		t.Fatalf("received %x, %v", got, err)
	}
	s.sent(t)
	s.finish(t, true)
}

func TestHelperShortFile(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	s, c, addresses := pair(t, ctx, startRelay(t))
	done := saveFiles(ctx, c, make([]bytes.Buffer, 1))
	s.write(t, request{Relays: addresses, Upload: []qroc.File{{Name: "short", Size: 5}}})
	for _, reply := range []struct {
		field string
		value any
	}{{"chunk", []byte("four")}, {"end", true}} {
		if e := s.nextFile(t); e.Read <= 0 {
			t.Fatalf("expected a request for data, got %+v", e)
		}
		s.respond(t, reply.field, reply.value)
	}
	if e := s.failed(t); !strings.Contains(e.Error, "shorter") || e.Unsent || e.RelayFailed {
		t.Errorf("unexpected short file message: %+v", e)
	}
	if err := <-done; err == nil {
		t.Error("the computer accepted a short file")
	}
}

// download requests the files and checks that the helper offers them.
func (s *sender) download(t *testing.T, addresses []string, files []qroc.File) {
	t.Helper()
	s.write(t, request{Relays: addresses, Download: true})
	if e := s.nextFile(t); !slices.Equal(e.Files, files) {
		t.Fatalf("offered %+v, want %+v", e, files)
	}
}

func TestHelperDownload(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	s, c, addresses := pairMode(t, ctx, startRelay(t), true)
	files, contents := testBatch()
	done := make(chan error, 1)
	go func() {
		done <- c.SendFiles(ctx, files, func(i int) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(contents[i])), nil
		})
	}()
	offline := strings.Replace(addresses[0], "127.0.0.1", "127.0.0.2", 1)
	s.write(t, request{Relays: []string{offline}, Download: true})
	if e := s.next(t); !e.Unsent || !e.RelayFailed {
		t.Fatalf("cannot retry an offline download: %+v", e)
	}
	s.download(t, addresses, files)
	s.respond(t, "ok", true)
	for i, want := range contents {
		var got []byte
		e := s.nextFile(t)
		for ; e.Chunk != nil; e = s.nextFile(t) {
			got = append(got, e.Chunk...)
			s.respond(t, "ok", true)
		}
		if !e.End {
			t.Fatalf("expected the end of %s, got %+v", files[i].Name, e)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("received other contents for %s", files[i].Name)
		}
		s.respond(t, "ok", true)
	}
	s.sent(t)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s.finish(t, true)
}

func TestHelperDecline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	s, c, addresses := pairMode(t, ctx, startRelay(t), true)
	files, _ := testBatch()
	opened := false
	done := make(chan error, 1)
	go func() {
		done <- c.SendFiles(ctx, files, func(int) (io.ReadCloser, error) {
			opened = true
			return nil, errors.New("unexpected read")
		})
	}()
	s.download(t, addresses, files)
	s.respond(t, "ok", false)
	s.failed(t)
	if err := <-done; !errors.Is(err, qroc.ErrDeclined) || opened {
		t.Errorf("decline opened input = %v, error = %v", opened, err)
	}
}

// TestHelperLosesComputer ends the session on the computer after the phone has
// accepted the files.
func TestHelperLosesComputer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	s, c, addresses := pairMode(t, ctx, startRelay(t), true)
	files, _ := testBatch()
	done := make(chan error, 1)
	go func() {
		done <- c.SendFiles(ctx, files, func(int) (io.ReadCloser, error) {
			return nil, errors.New("session ended")
		})
	}()
	s.download(t, addresses, files)
	s.respond(t, "ok", true)
	// The app tells the reasons apart by the exit code.
	if e := s.failed(t); !strings.HasPrefix(e.Error, "Lost contact with the computer.") || e.Unsent || s.cmd.ProcessState.ExitCode() != 4 {
		t.Errorf("unexpected disconnection message: %+v, %v", e, s.cmd.ProcessState)
	}
	if err := <-done; err == nil {
		t.Error("sent a missing file")
	}
}
