// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package qroc_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"pxy.se/go/croc-client/src/croc"
	"pxy.se/go/croc-client/src/relaytest"
	"pxy.se/go/qroc"
	"pxy.se/go/qroc/internal/relay"
)

func endpoints(t *testing.T) (*qroc.Computer, *qroc.Phone) {
	t.Helper()
	const password = "local test ä"
	addr := relaytest.Start(t, password, 1)
	c, err := qroc.NewComputer(qroc.Options{Relay: addr, Password: password})
	if err != nil {
		t.Fatal(err)
	}
	p, err := qroc.NewPhone()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(c.Close(), p.Close()); err != nil {
			t.Error(err)
		}
	})
	return c, p
}

// pair passes the QR text through a channel in place of a screen and
// camera. It cancels the peer if either endpoint fails.
func pair(ctx context.Context, c *qroc.Computer, p *qroc.Phone, alter func(qroc.QR) qroc.QR) (error, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	display := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		err := c.Pair(ctx, func(q qroc.QR) error {
			frames, err := alter(q).Frames(180)
			if err != nil {
				return err
			}
			if !q.Verification {
				slices.Reverse(frames)
				// Include a stale frame while waiting for the second QR.
				frames = append(frames, frames[0])
				// The camera also sees codes that belong to something else
				// and a frame that contradicts the first one.
				conflict := frames[0][:len(frames[0])-1] + "?"
				frames = append([]string{"https://example.com", "", "QF1 ", conflict}, frames...)
			}
			frames = append([]string{"QROC2:123", "https://example.com"}, frames...)
			for _, text := range frames {
				select {
				case display <- text:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		})
		done <- err
		if err != nil {
			cancel()
		}
	}()
	err := p.Pair(ctx, func(ctx context.Context) (string, error) {
		select {
		case text := <-display:
			return text, nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})
	if err != nil {
		cancel()
	}
	return <-done, err
}

func TestSession(t *testing.T) {
	c, p := endpoints(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := p.Send(ctx, []byte("early")); !errors.Is(err, qroc.ErrNotPaired) {
		t.Fatal(err)
	}
	if _, err := c.Receive(ctx); !errors.Is(err, qroc.ErrNotPaired) {
		t.Fatal(err)
	}
	calls := 0
	receiveErr, sendErr := pair(ctx, c, p, func(q qroc.QR) qroc.QR {
		calls++
		if q.Verification != (calls == 2) {
			t.Error("wrong QR order")
		}
		return q
	})
	if receiveErr != nil || sendErr != nil || calls != 2 {
		t.Fatalf("pair: %v, %v, %d codes", receiveErr, sendErr, calls)
	}
	if c.Pair(ctx, nil) == nil || p.Pair(ctx, nil) == nil {
		t.Fatal("paired twice")
	}
	for _, message := range [][]byte{{0xff, 0, 0x80, '\n'}, []byte("non-JSON"), bytes.Repeat([]byte{0, 1, 2, 3}, 65536)} {
		sent := make(chan error, 1)
		go func() {
			err := p.Send(ctx, message)
			if err != nil {
				cancel()
			}
			sent <- err
		}()
		got, err := c.Receive(ctx)
		if err != nil {
			cancel()
		}
		if sendErr := <-sent; err != nil || sendErr != nil || !bytes.Equal(got, message) {
			t.Fatalf("transfer of %d bytes: got %d bytes, %v, %v", len(message), len(got), err, sendErr)
		}
	}
	cancel()
	if _, err := c.Receive(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := p.Send(ctx, []byte("last")); !errors.Is(err, context.Canceled) || !errors.Is(err, qroc.ErrUnsent) {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Receive(t.Context()); !errors.Is(err, qroc.ErrClosed) {
		t.Fatal(err)
	}
	if err := p.Send(t.Context(), nil); !errors.Is(err, qroc.ErrClosed) {
		t.Fatal(err)
	}
}

// The computer waits in the same room while the phone can't reach the relay.
func TestUnsent(t *testing.T) {
	c, p := endpoints(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if a, b := pair(ctx, c, p, func(q qroc.QR) qroc.QR { return q }); a != nil || b != nil {
		t.Fatalf("pair: %v, %v", a, b)
	}
	type result struct {
		data []byte
		err  error
	}
	received := make(chan result, 1)
	go func() {
		data, err := c.Receive(ctx)
		received <- result{data, err}
	}()
	offline := errors.New("offline")
	for _, tt := range []struct {
		name    string
		resolve func(context.Context, string, bool) ([]string, error)
		want    error
	}{
		{"lookup", func(context.Context, string, bool) ([]string, error) { return nil, offline }, offline},
		{"connection", func(context.Context, string, bool) ([]string, error) { return []string{"127.0.0.1:1"}, nil }, croc.ErrRelay},
	} {
		p.Resolve = tt.resolve
		if err := p.SendFiles(ctx, []qroc.File{{Name: "photo"}}, nil); !errors.Is(err, qroc.ErrUnsent) || !errors.Is(err, tt.want) {
			t.Fatalf("upload after %s: %v", tt.name, err)
		}
		if err := p.Send(ctx, []byte(tt.name)); !errors.Is(err, qroc.ErrUnsent) || !errors.Is(err, tt.want) {
			t.Fatalf("%s: %v", tt.name, err)
		}
	}
	p.Resolve = nil
	if err := p.Send(ctx, []byte("sent")); err != nil {
		t.Fatal(err)
	}
	if got := <-received; got.err != nil || string(got.data) != "sent" {
		t.Fatalf("received %q, %v", got.data, got.err)
	}
}

// Closing clears the direction of the session. The computer must still say
// that the session has ended.
func TestClosedComputer(t *testing.T) {
	files := []qroc.File{{Name: "notes.txt"}}
	for _, end := range []string{"close", "decline"} {
		t.Run(end, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			c, err := qroc.NewComputer(qroc.Options{
				Relay: relaytest.Start(t, croc.DefaultPassword, 1), Send: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := qroc.NewPhone()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = p.Close() }()
			receiveErr, sendErr := pair(ctx, c, p, func(q qroc.QR) qroc.QR { return q })
			if receiveErr != nil || sendErr != nil {
				t.Fatalf("pair: %v, %v", receiveErr, sendErr)
			}
			if end == "close" {
				if err := c.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				done := make(chan error, 1)
				go func() { done <- c.SendFiles(ctx, files, func(int) (io.ReadCloser, error) { return nil, io.EOF }) }()
				err := p.ReceiveFiles(ctx, qroc.FileSink{
					Accept: func([]qroc.File) error { return qroc.ErrDeclined },
					Save:   func(int, qroc.File, func(io.Writer) error) error { return nil },
				})
				if sendErr := <-done; !errors.Is(err, qroc.ErrDeclined) || !errors.Is(sendErr, qroc.ErrDeclined) {
					t.Fatalf("decline: %v, %v", err, sendErr)
				}
			}
			for name, err := range map[string]error{
				"files": c.SendFiles(ctx, files, nil), "text": c.SendText(ctx, "hello"),
			} {
				if !errors.Is(err, qroc.ErrClosed) {
					t.Errorf("%s: %v", name, err)
				}
			}
		})
	}
}

func TestVerificationRequired(t *testing.T) {
	c, p := endpoints(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	receiveErr, sendErr := pair(ctx, c, p, func(q qroc.QR) qroc.QR {
		if q.Verification {
			q.Text = "QROC1:X" + q.Text[len("QROC1:")+1:]
		}
		return q
	})
	if receiveErr == nil || !errors.Is(sendErr, qroc.ErrVerification) {
		t.Fatalf("pair: %v, %v", receiveErr, sendErr)
	}
	if err := p.Send(ctx, []byte("x")); !errors.Is(err, qroc.ErrClosed) {
		t.Fatal(err)
	}
	if _, err := c.Receive(ctx); !errors.Is(err, qroc.ErrClosed) {
		t.Fatal(err)
	}
}

func TestCallbacks(t *testing.T) {
	c, p := endpoints(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	failed := errors.New("callback failed")
	if err := c.Pair(ctx, func(qroc.QR) error { return failed }); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if err := p.Pair(ctx, func(context.Context) (string, error) { return "", failed }); !errors.Is(err, failed) {
		t.Fatal(err)
	}
}

func TestTransport(t *testing.T) {
	for _, tt := range []struct {
		name  string
		joins int
		want  int
	}{
		{"no join", 0, 0}, {"one join", 1, 1}, {"double join", 2, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			shown := 0
			const addr = "127.0.0.1:9009"
			transport := func(_ context.Context, room qroc.Room, joined func() error) ([]byte, error) {
				if !slices.Equal(room.Relays, []string{addr}) || room.Password != "test" || room.Code == "" {
					t.Error("incorrect room")
				}
				for range tt.joins {
					if err := joined(); err != nil {
						return nil, err
					}
				}
				return []byte("invalid message"), nil
			}
			c, err := qroc.NewComputer(qroc.Options{Relay: "127.0.0.1", Password: "test", Transport: transport})
			if err != nil {
				t.Fatal(err)
			}
			err = c.Pair(t.Context(), func(q qroc.QR) error {
				shown++
				if c.Relay() != addr || q.Verification {
					return fmt.Errorf("incorrect invitation for %s", c.Relay())
				}
				return nil
			})
			if err == nil || shown != tt.want {
				t.Fatalf("show called %d times, error %v", shown, err)
			}
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A public invitation must still be listed when the phone sends data.
// The test substitutes loopback addresses for DNS on both endpoints.
func TestPublicRelayChanges(t *testing.T) {
	oldList, oldLookup := relay.PublicRelays, relay.LookupPublic
	t.Cleanup(func() {
		relay.PublicRelays, relay.LookupPublic = oldList, oldLookup
	})
	addr := relaytest.Start(t, croc.DefaultPassword, 1)
	listed := true
	relay.PublicRelays = func(context.Context) ([]string, error) {
		if listed {
			return []string{addr}, nil
		}
		return []string{"other.example:9009"}, nil
	}
	relay.LookupPublic = relay.Lookup
	c, err := qroc.NewComputer(qroc.Options{})
	if err != nil {
		t.Fatal(err)
	}
	p, err := qroc.NewPhone()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(c.Close(), p.Close()); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if a, b := pair(ctx, c, p, func(q qroc.QR) qroc.QR { return q }); a != nil || b != nil {
		t.Fatalf("pair: %v, %v", a, b)
	}
	listed = false
	if err := p.Send(ctx, []byte("test")); err == nil || !strings.Contains(err.Error(), "public list") {
		t.Fatalf("expected the removed relay to be refused, got %v", err)
	}
}

func TestPrivateSettings(t *testing.T) {
	for _, tt := range []struct{ name, relay, password string }{
		{"missing relay", "", "private"},
		{"invalid address", "host:0", "private"},
		{"invalid password", "host", "\xff"},
		{"long password", "host", strings.Repeat("x", 257)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if c, err := qroc.NewComputer(qroc.Options{Relay: tt.relay, Password: tt.password}); err == nil || c != nil {
				t.Fatal("accepted invalid relay settings")
			}
		})
	}
}

func TestFreshConfirmation(t *testing.T) {
	c, p := endpoints(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var first string
	computerErr, _ := pair(ctx, c, p, func(q qroc.QR) qroc.QR {
		if !q.Verification {
			first = strings.Fields(q.Text)[5]
		} else {
			// The first challenge cannot authorize a transfer.
			q.Text = q.Text[:strings.LastIndexByte(q.Text, ':')+1] + first
		}
		return q
	})
	if computerErr == nil || !strings.Contains(computerErr.Error(), "wrong pairing confirmation") {
		t.Fatalf("unexpected result: %v", computerErr)
	}
}

// observedControl lets the test close a real room after the peer has
// returned its proof. The data connection must still work afterwards.
type observedControl struct {
	qroc.Stream
	frames int
	ready  chan<- qroc.Stream
}

func (s *observedControl) ReadFrame() ([]byte, error) {
	b, err := s.Stream.ReadFrame()
	if err == nil {
		s.frames++
		if s.frames == 2 {
			s.ready <- s.Stream
		}
	}
	return b, err
}

func TestReconnect(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	ready := make(chan qroc.Stream, 2)
	c, err := qroc.NewComputer(qroc.Options{
		Relay: relaytest.Start(t, croc.DefaultPassword, 1),
		OpenControl: func(ctx context.Context, room qroc.Room) (qroc.Stream, error) {
			s, err := qroc.OpenStream(ctx, room)
			if err != nil {
				return nil, err
			}
			return &observedControl{Stream: s, ready: ready}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	p, err := qroc.NewPhone()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	if a, b := pair(ctx, c, p, func(q qroc.QR) qroc.QR { return q }); a != nil || b != nil {
		t.Fatal(a, b)
	}
	computer, err := c.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	phone, err := p.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i, msg := range []string{"before", "after"} {
		var room qroc.Stream
		select {
		case room = <-ready:
		case <-computer.Done():
			t.Fatal(context.Cause(computer))
		}
		done := make(chan error, 1)
		go func() { done <- p.Send(phone, []byte(msg)) }()
		data, recvErr := c.Receive(computer)
		if sendErr := <-done; recvErr != nil || sendErr != nil || string(data) != msg {
			t.Fatalf("got %q, receive %v, send %v", data, recvErr, sendErr)
		}
		if i == 0 {
			if err := room.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	<-computer.Done()
	if !errors.Is(context.Cause(computer), qroc.ErrPeerClosed) {
		t.Fatal(context.Cause(computer))
	}
}
