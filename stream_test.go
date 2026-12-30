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
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pxy.se/go/croc-client/src/croc"
	"pxy.se/go/croc-client/src/relaytest"
	"pxy.se/go/qroc"
)

// network passes connections on to a relay, and keeps what goes through.
type network struct {
	// delay is how long everything takes in each direction.
	delay time.Duration
	// breaks is set to break the next connection of a device that is alone
	// in its room.
	breaks atomic.Bool

	mu   sync.Mutex
	data bytes.Buffer
}

func (n *network) contains(b []byte) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return bytes.Contains(n.data.Bytes(), b)
}

// listen starts a relay and returns its address in the network.
func (n *network) listen(t *testing.T) string {
	t.Helper()
	relay := relaytest.Start(t, croc.DefaultPassword, 1)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return // The test has ended.
			}
			go func() {
				// Connecting takes one round trip.
				time.Sleep(2 * n.delay)
				out, err := net.Dial("tcp", relay)
				if err != nil {
					_ = in.Close()
					return
				}
				go n.pass(in, out)
				n.pass(out, in)
			}()
		}
	}()
	return l.Addr().String()
}

// keepalive is what a relay sends to a device that is alone in its room.
const keepalive = "croc\x01\x00\x00\x00\x01"

// pass copies from one connection to another until the first one ends.
func (n *network) pass(to, from net.Conn) {
	type part struct {
		data []byte
		at   time.Time
	}
	parts := make(chan part, 1000)
	go func() {
		defer func() { _ = to.Close() }()
		for p := range parts {
			time.Sleep(time.Until(p.at))
			_, _ = to.Write(p.data)
		}
	}()
	defer close(parts)
	for {
		data := make([]byte, 64<<10)
		size, err := from.Read(data)
		n.mu.Lock()
		n.data.Write(data[:size])
		n.mu.Unlock()
		if size > 0 {
			parts <- part{data[:size], time.Now().Add(n.delay)}
		}
		if bytes.Contains(data[:size], []byte(keepalive)) && n.breaks.CompareAndSwap(true, false) {
			return // This closes the connection after the data.
		}
		if err != nil {
			parts <- part{at: time.Now().Add(n.delay)}
			return
		}
	}
}

// recordedControl keeps the messages of the connection that stays open.
type recordedControl struct {
	qroc.Stream
	frames chan []byte
}

func (s *recordedControl) WriteFrame(data []byte) error {
	s.frames <- bytes.Clone(data)
	return s.Stream.WriteFrame(data)
}

func (s *recordedControl) ReadFrame() ([]byte, error) {
	data, err := s.Stream.ReadFrame()
	if err == nil {
		s.frames <- bytes.Clone(data)
	}
	return data, err
}

// TestTraffic checks that croc encrypts everything, on top of age and the
// signatures. No one on the network should see that this isn't croc.
func TestTraffic(t *testing.T) {
	file := []qroc.File{{Name: "a.txt", Size: 4}}
	open := func(int) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("data")), nil }
	sink := qroc.FileSink{
		Accept: func([]qroc.File) error { return nil },
		Save:   func(_ int, _ qroc.File, write func(io.Writer) error) error { return write(io.Discard) },
		Text:   func(string) error { return nil },
	}
	receive := func(ctx context.Context, p *qroc.Phone) error { return p.ReceiveFiles(ctx, sink) }
	for _, tt := range []struct {
		name     string
		send     bool
		computer func(context.Context, *qroc.Computer) error
		phone    func(context.Context, *qroc.Phone) error
	}{
		{"idle", false, nil, nil},
		{"upload", false, func(ctx context.Context, c *qroc.Computer) error {
			_, err := c.ReceiveItem(ctx, sink)
			return err
		}, func(ctx context.Context, p *qroc.Phone) error { return p.SendFiles(ctx, file, open) }},
		{"download", true, func(ctx context.Context, c *qroc.Computer) error {
			return c.SendFiles(ctx, file, open)
		}, receive},
		{"text", true, func(ctx context.Context, c *qroc.Computer) error {
			return c.SendText(ctx, "text")
		}, receive},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			var n network
			frames := make(chan []byte, 100)
			c, p, live, _ := watchBoth(t, ctx, qroc.Options{
				Relay: n.listen(t), Send: tt.send,
				OpenControl: func(ctx context.Context, room qroc.Room) (qroc.Stream, error) {
					s, err := qroc.OpenStream(ctx, room)
					if err != nil {
						return nil, err
					}
					return &recordedControl{s, frames}, nil
				},
			})
			// Each device sends a challenge and answers the other one.
			var messages [][]byte
			for range 4 {
				select {
				case frame := <-frames:
					messages = append(messages, frame)
				case <-live.Done():
					t.Fatal(context.Cause(live))
				}
			}
			if tt.computer != nil {
				done := make(chan error, 1)
				go func() { done <- tt.computer(ctx, c) }()
				err := tt.phone(ctx, p)
				if err := errors.Join(<-done, err); err != nil {
					t.Fatal(err)
				}
			}
			if err := errors.Join(p.Close(), c.Close()); err != nil {
				t.Fatal(err)
			}
			// The last one is how a signature starts in Base64.
			for _, marker := range []string{"BEGIN AGE", "BEGIN SSH", "U1NIU0lH"} {
				if n.contains([]byte(marker)) {
					t.Errorf("%q went through the relay", marker)
				}
			}
			for _, message := range messages {
				if len(message) != 32 || n.contains(message) {
					t.Errorf("a message of %d bytes from the session connection went through the relay", len(message))
				}
			}
		})
	}
}

// watchBoth pairs a computer that has the options with a phone, and returns the
// context of each for transfers.
func watchBoth(t *testing.T, ctx context.Context, o qroc.Options) (c *qroc.Computer, p *qroc.Phone, computer, phone context.Context) {
	t.Helper()
	c, err := qroc.NewComputer(o)
	if err != nil {
		t.Fatal(err)
	}
	p, err = qroc.NewPhone()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = errors.Join(p.Close(), c.Close()) })
	if a, b := pair(ctx, c, p, func(q qroc.QR) qroc.QR { return q }); a != nil || b != nil {
		t.Fatal(a, b)
	}
	computer, err = c.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	phone, err = p.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return c, p, computer, phone
}

// TestGoodbyeOnSlowNetwork checks that a device can leave right after pairing.
// It first has to join the room and do the key exchange there.
func TestGoodbyeOnSlowNetwork(t *testing.T) {
	for _, name := range []string{"computer", "phone"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			n := network{delay: 80 * time.Millisecond}
			c, p, live, phone := watchBoth(t, ctx, qroc.Options{Relay: n.listen(t)})
			leave := p.Close
			if name == "computer" {
				live, leave = phone, c.Close
			}
			if err := leave(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-live.Done():
			case <-time.After(time.Second):
			}
			if !errors.Is(context.Cause(live), qroc.ErrPeerClosed) {
				t.Errorf("the other device got %v, want %v", context.Cause(live), qroc.ErrPeerClosed)
			}
		})
	}
}

// TestLostBeforeBatch checks that both devices say that the contact was lost if
// the connection for a batch breaks before the other device is there.
func TestLostBeforeBatch(t *testing.T) {
	for _, name := range []string{"computer", "phone"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			var n network
			c, p, computer, phone := watchBoth(t, ctx, qroc.Options{
				Relay: n.listen(t),
				OpenStream: func(ctx context.Context, _ qroc.Room) (qroc.Stream, error) {
					if name == "computer" {
						return nil, fmt.Errorf("join file room: %w", qroc.ErrConnectionLost)
					}
					n.breaks.Store(true)
					<-ctx.Done() // The phone is alone in the room.
					return nil, ctx.Err()
				},
			})
			sent := make(chan error, 1)
			go func() {
				sent <- p.SendFiles(phone, []qroc.File{{Name: "a.txt", Size: 4}}, func(int) (io.ReadCloser, error) {
					return nil, errors.New("unexpected read")
				})
			}()
			_, err := c.ReceiveItem(computer, qroc.FileSink{})
			for device, end := range map[string]struct {
				err  error
				live context.Context
			}{"computer": {err, computer}, "phone": {<-sent, phone}} {
				if end.err == nil || !errors.Is(context.Cause(end.live), qroc.ErrConnectionLost) {
					t.Errorf("the %s got %v and %v, want %v", device, end.err, context.Cause(end.live), qroc.ErrConnectionLost)
				}
			}
		})
	}
}
