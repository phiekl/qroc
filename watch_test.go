// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package qroc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// The protocol document has the same example.
func TestPassphrase(t *testing.T) {
	var s session
	for i := range 32 {
		s.key = append(s.key, byte(i))
	}
	const want = "NHSSA36JFDJPTTCAWPCDAQO2WNXAGCR6OU7Y24BHBINHXPXVTKJA"
	if got := s.passphrase("EXAMPLE"); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

type testControl struct {
	ctx     context.Context
	cancel  context.CancelFunc
	in, out chan []byte
}

func (c *testControl) ReadFrame() ([]byte, error) {
	select {
	case b := <-c.in:
		return b, nil
	case <-c.ctx.Done():
		return nil, io.EOF
	}
}

func (c *testControl) WriteFrame(b []byte) error {
	select {
	case c.out <- b:
		return nil
	case <-c.ctx.Done():
		return io.ErrClosedPipe
	}
}

func (c *testControl) Close() error {
	c.cancel()
	return nil
}

func TestWatch(t *testing.T) {
	for _, name := range []string{"expiry", "network change", "both leave", "during ack", "peer lost", "report loss", "timeout", "forgery", "unresponsive"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				key := bytes.Repeat([]byte{7}, 32)
				s := session{key: key, counter: 42}
				defer s.close()
				rooms := make(chan *testControl, 1)
				var busyUntil time.Time
				open := func(ctx context.Context, r Room) (Stream, error) {
					if time.Now().Before(busyUntil) {
						return nil, errors.New("room full")
					}
					ctx, cancel := context.WithCancel(ctx)
					c := &testControl{ctx, cancel, make(chan []byte, 2), make(chan []byte, 3)}
					if name == "during ack" {
						c.out = make(chan []byte)
					}
					rooms <- c
					return c, nil
				}
				live, err := s.watch(t.Context(), Room{}, "computer", "phone", open)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.watch(t.Context(), Room{}, "computer", "phone", open); err == nil {
					t.Fatal("second watcher")
				}
				c := <-rooms
				first := <-c.out
				phone := tag(key, "phone", nil)
				switch name {
				case "expiry", "network change":
					c.in <- make([]byte, 32)
					c.in <- tag(phone, "proof", first)
					synctest.Wait()
					if name == "expiry" {
						time.Sleep(3 * time.Hour)
						if live.Err() != nil {
							t.Fatal(context.Cause(live))
						}
					} else {
						// The relay can keep the old phone connection for
						// 150 seconds after the phone leaves Wi-Fi.
						busyUntil = time.Now().Add(150 * time.Second)
					}
					c.cancel()
					select {
					case c = <-rooms:
					case <-live.Done():
						t.Fatal(context.Cause(live))
					}
					next := <-c.out
					if bytes.Equal(next, first) {
						t.Fatal("reused challenge")
					}
					if name == "network change" {
						c.in <- make([]byte, 32)
						c.in <- tag(phone, "proof", next)
						synctest.Wait()
						<-c.out
						time.Sleep(reconnectLimit)
						if live.Err() != nil {
							t.Fatal(context.Cause(live))
						}
					}
					c.in <- tag(phone, "bye", nil)
					<-live.Done()
					if !errors.Is(context.Cause(live), ErrPeerClosed) || s.counter != 42 {
						t.Fatalf("cause %v, counter %d", context.Cause(live), s.counter)
					}
					if !bytes.Equal(<-c.out, tag(tag(key, "computer", nil), "ack", nil)) {
						t.Fatal("missing acknowledgement")
					}
				case "both leave":
					// The phone sends its own goodbye when it sees the
					// file connection close after a local read error.
					s.monitor.stop(ErrShortFile)
					<-c.out
					c.in <- tag(phone, "bye", nil)
					<-live.Done()
					if !errors.Is(context.Cause(live), ErrShortFile) {
						t.Fatal(context.Cause(live))
					}
					if !bytes.Equal(<-c.out, tag(tag(key, "computer", nil), "ack", nil)) {
						t.Fatal("missing acknowledgement")
					}
				case "during ack":
					// The peer can close the file stream as soon as the
					// acknowledgement reaches it, before WriteFrame returns.
					c.in <- tag(phone, "bye", nil)
					synctest.Wait()
					s.monitor.stop(io.EOF)
					if !bytes.Equal(<-c.out, tag(tag(key, "computer", nil), "ack", nil)) {
						t.Fatal("missing acknowledgement")
					}
					<-live.Done()
					if !errors.Is(context.Cause(live), ErrPeerClosed) {
						t.Fatal(context.Cause(live))
					}
				case "peer lost":
					c.in <- tag(phone, "lost", nil)
					<-live.Done()
					if !errors.Is(context.Cause(live), ErrConnectionLost) {
						t.Fatal(context.Cause(live))
					}
					if !bytes.Equal(<-c.out, tag(tag(key, "computer", nil), "ack", nil)) {
						t.Fatal("missing acknowledgement")
					}
				case "report loss":
					s.monitor.stop(fmt.Errorf("read file frame: %w", ErrConnectionLost))
					if !bytes.Equal(<-c.out, tag(tag(key, "computer", nil), "lost", nil)) {
						t.Fatal("missing report of the broken file connection")
					}
					c.in <- tag(phone, "ack", nil)
					<-live.Done()
					if !errors.Is(context.Cause(live), ErrConnectionLost) {
						t.Fatal(context.Cause(live))
					}
				case "forgery":
					// Neither a reflection nor an old proof authenticates a peer.
					c.in <- tag(tag(key, "computer", nil), "bye", nil)
					c.in <- tag(phone, "proof", make([]byte, 32))
					synctest.Wait()
					time.Sleep(reconnectPause)
					c = <-rooms
					<-c.out
					c.in <- first
					c.in <- tag(phone, "proof", first)
					synctest.Wait()
					if c.ctx.Err() == nil || live.Err() != nil {
						t.Fatal("unexpected response to stale proof")
					}
				case "timeout":
					time.Sleep(reconnectLimit)
					<-live.Done()
					if !errors.Is(context.Cause(live), ErrConnectionLost) {
						t.Fatal(context.Cause(live))
					}
				case "unresponsive":
					start := time.Now()
					s.close()
					if time.Since(start) > goodbyeLimit || live.Err() == nil {
						t.Fatal("close did not stop the watcher")
					}
				}
			})
		})
	}
}

// An old relay can break the first connection of both devices. They must
// meet again before the one that leaves gives up on its goodbye.
func TestQuickRetry(t *testing.T) {
	for _, name := range []string{"leave", "peer leaves", "offline", "wait"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				key := bytes.Repeat([]byte{7}, 32)
				phone := tag(key, "phone", nil)
				computer := tag(key, "computer", nil)
				s := session{key: key}
				defer s.close()
				var attempts atomic.Int32
				rooms := make(chan *testControl, 1)
				live, err := s.watch(t.Context(), Room{}, "computer", "phone", func(ctx context.Context, _ Room) (Stream, error) {
					if attempts.Add(1) == 1 || name == "offline" || name == "wait" {
						return nil, errors.New("not encrypted with the same key")
					}
					ctx, cancel := context.WithCancel(ctx)
					c := &testControl{ctx, cancel, make(chan []byte, 2), make(chan []byte, 3)}
					rooms <- c
					return c, nil
				})
				if err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				switch name {
				case "leave":
					s.monitor.stop(nil)
					c := <-rooms
					<-c.out // The challenge comes first.
					if !bytes.Equal(<-c.out, tag(computer, "bye", nil)) {
						t.Fatal("missing goodbye")
					}
					c.in <- tag(phone, "ack", nil)
					<-live.Done()
				case "peer leaves":
					(<-rooms).in <- tag(phone, "bye", nil)
					<-live.Done()
					if !errors.Is(context.Cause(live), ErrPeerClosed) {
						t.Fatal(context.Cause(live))
					}
				case "offline":
					s.close()
					if n := attempts.Load(); n != 2 {
						t.Fatalf("tried %d times before leaving", n)
					}
				case "wait":
					time.Sleep(time.Minute)
					if n := attempts.Load(); live.Err() != nil || n > 14 {
						t.Fatalf("tried %d times in a minute, %v", n, context.Cause(live))
					}
					return
				}
				if time.Since(start) > goodbyeLimit/2 {
					t.Fatalf("took %v", time.Since(start))
				}
			})
		})
	}
}
