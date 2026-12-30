// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package qroc

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"time"
)

var (
	// ErrPeerClosed means the paired device ended this session.
	ErrPeerClosed = errors.New("the other device ended the session")
	// ErrConnectionLost means a file connection broke or the control
	// connection could not be restored.
	ErrConnectionLost = errors.New("lost contact with the other device")
)

const (
	// After a network change the relay can keep the old connection
	// for about 150 seconds before it admits the phone again.
	reconnectLimit = 4 * time.Minute
	reconnectPause = 5 * time.Second
	// Croc 11.2.0 can pass on the first device's challenge before it
	// admits the second one, which then fails to join. A quick retry on
	// both devices leaves time for a goodbye. A session has only one, as
	// relays limit how often a device can join.
	quickPause = 100 * time.Millisecond
	// A device that leaves right after pairing first has to join the room
	// and do the key exchange. That takes 1.8 seconds if a message needs
	// 100 milliseconds to or from the relay. The app and the qroc command
	// allow a second more before they kill a process.
	goodbyeLimit = 2 * time.Second
)

// outcome tells how one attempt at a control connection ended.
type outcome int

const (
	// failed covers every case but the other two, as when the peer never
	// proved its identity.
	failed outcome = iota
	// broken means that an authenticated connection was lost.
	broken
	// ended means that a goodbye was confirmed or is not needed.
	ended
)

// Watch starts a two-way control connection after pairing. Use the returned
// context for transfers. Its cause is ErrPeerClosed for an authenticated
// goodbye or ErrConnectionLost if the peer stays unreachable or reports
// a broken file connection. Cancelling ctx allows up to two seconds for
// a goodbye before cancelling transfers. Close waits for the watcher to
// stop. Both endpoints must opt in.
func (c *Computer) Watch(ctx context.Context) (context.Context, error) {
	return c.session.watch(ctx, Room{Relays: c.addresses, Password: c.options.Password},
		"computer", "phone", c.options.OpenControl)
}

// Watch monitors the paired computer. See Computer.Watch.
func (p *Phone) Watch(ctx context.Context) (context.Context, error) {
	return p.session.watch(ctx, Room{Relays: p.addresses, Password: p.invite.Password},
		"phone", "computer", openPhoneStream)
}

type openControl func(context.Context, Room) (Stream, error)

type monitor struct {
	room          Room
	open          openControl
	send, receive []byte
	stop          context.CancelCauseFunc
	done          chan struct{}
}

func (s *session) watch(ctx context.Context, room Room, local, peer string, open openControl) (context.Context, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	if s.monitor != nil {
		return nil, errors.New("already watching the session")
	}
	if open == nil {
		open = OpenStream
	}
	room.Code = base32Text(tag(s.key, "room", nil))
	room.Passphrase = s.passphrase(room.Code)
	ctx, stop := context.WithCancelCause(ctx)
	m := &monitor{
		room: room, open: open, stop: stop, done: make(chan struct{}),
		send: tag(s.key, local, nil), receive: tag(s.key, peer, nil),
	}
	s.monitor = m
	// Keep the relay available for the goodbye even when the caller
	// has cancelled the session. No transfer keys enter this goroutine.
	live, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	go func() {
		defer close(m.done)
		defer clear(m.send)
		defer clear(m.receive)
		defer stop(nil)
		cancel(m.run(ctx))
	}()
	return live, nil
}

// passphrase returns what both devices use in the key exchange that croc does
// in a room for a stream.
func (s *session) passphrase(room string) string { return base32Text(tag(s.key, "code", []byte(room))) }

func base32Text(data []byte) string {
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(data)
}

// fail tells the peer that a transfer has failed and returns the error.
func (s *session) fail(err error) error {
	if s.monitor != nil {
		s.monitor.stop(err)
		<-s.monitor.done
	}
	return err
}

// finishBatch sends a goodbye before closing a failed file stream.
// Otherwise the peer can see the connection drop and send its own
// goodbye before we have recorded the local error.
func (s *session) finishBatch(stream Stream, download bool, err error) error {
	if s.monitor != nil && err != nil && !errors.Is(err, ErrDeclined) {
		_ = s.fail(err)
		// Stopping the watcher can already have closed the stream.
		_ = stream.Close()
		return err
	}
	err = errors.Join(err, stream.Close())
	// A receipt or a refusal already tells the computer how the download
	// ended. A separate goodbye could overtake it on the other connection.
	if s.monitor != nil && download && (err == nil || errors.Is(err, ErrDeclined)) {
		s.monitor.stop(ErrClosed)
	}
	return err
}

func tag(key []byte, label string, challenge []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("qroc control v1 " + label))
	mac.Write(challenge)
	return mac.Sum(nil)
}

func (m *monitor) run(ctx context.Context) error {
	// Losing a room can mean that the relay expired it. Give the
	// devices time to meet again without changing the transfer counter.
	wire, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stop := context.AfterFunc(ctx, func() {
		if context.Cause(ctx) == ErrClosed {
			cancel()
		} else {
			time.AfterFunc(goodbyeLimit, cancel)
		}
	})
	defer stop()
	until := time.Now().Add(reconnectLimit)
	quick := true
	for {
		attempt, closeAttempt := context.WithCancel(wire)
		timer := time.AfterFunc(time.Until(until), closeAttempt)
		result := failed
		if stream, err := m.open(attempt, m.room); err == nil {
			result = m.listen(ctx, attempt, stream, timer)
		}
		timer.Stop()
		closeAttempt()
		if result == broken {
			// Only a fresh proof of the peer's identity resets the limit.
			until = time.Now().Add(reconnectLimit)
		}
		if ctx.Err() != nil && (result == ended || !quick) {
			return context.Cause(ctx)
		}
		if time.Until(until) <= reconnectPause {
			return ErrConnectionLost
		}
		pause, leave := reconnectPause, ctx.Done()
		if quick {
			pause, leave, quick = quickPause, wire.Done(), false
		}
		select {
		case <-leave:
			return context.Cause(ctx)
		case <-time.After(pause):
		}
	}
}

// A peer can leave immediately after pairing, even before the first proof
// arrives.
func (m *monitor) listen(ctx, wire context.Context, stream Stream, timer *time.Timer) outcome {
	in := make(chan []byte)
	read, cancel := context.WithCancel(wire)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(in)
		for {
			data, err := stream.ReadFrame()
			if err != nil || len(data) != sha256.Size {
				return
			}
			select {
			case in <- data:
			case <-read.Done():
				return
			}
		}
	}()
	defer func() {
		cancel()
		_ = stream.Close()
		<-done
	}()
	challenge := make([]byte, sha256.Size)
	rand.Read(challenge)
	if err := stream.WriteFrame(challenge); err != nil {
		return failed
	}
	proof := tag(m.receive, "proof", challenge)
	bye := tag(m.receive, "bye", nil)
	lost := tag(m.receive, "lost", nil)
	ack := tag(m.receive, "ack", nil)
	leaving := ctx.Done()
	const (
		wantChallenge = iota
		wantProof
		connected
	)
	state := wantChallenge
	for {
		select {
		case <-wire.Done():
			return failed
		case <-leaving:
			cause := context.Cause(ctx)
			if cause == ErrClosed {
				return ended
			}
			leaving = nil
			label := "bye"
			if errors.Is(cause, ErrConnectionLost) {
				label = "lost"
			}
			if err := stream.WriteFrame(tag(m.send, label, nil)); err != nil {
				return failed
			}
		case data, ok := <-in:
			switch {
			case !ok:
				if state == connected {
					return broken
				}
				return failed
			case hmac.Equal(data, bye), hmac.Equal(data, lost):
				cause := ErrPeerClosed
				if hmac.Equal(data, lost) {
					cause = ErrConnectionLost
				}
				// The first cause wins. Record the goodbye before the
				// peer gets our reply and closes the file connection.
				m.stop(cause)
				_ = stream.WriteFrame(tag(m.send, "ack", nil))
				return ended
			case leaving == nil && hmac.Equal(data, ack):
				return ended
			case state == wantChallenge:
				if err := stream.WriteFrame(tag(m.send, "proof", data)); err != nil {
					return failed
				}
				state = wantProof
			case state == wantProof && hmac.Equal(data, proof) && timer.Stop():
				state = connected
			default:
				return failed
			}
		}
	}
}
