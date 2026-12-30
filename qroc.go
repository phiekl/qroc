// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

// Package qroc pairs a computer and a phone through two QR codes and
// transfers signed, encrypted byte messages over a croc relay. Computer is
// the device that displays the codes and Phone the one that scans them.
//
// Use NewComputer and NewPhone once per session. Call Pair on each side,
// then call Send on the phone and Receive on the computer once per message.
// Use ReceiveItem for sessions that can also receive files. Set Options.Send
// to send files or text to the phone instead. Pass a context with a
// deadline if the peer might leave. A failed transfer ends the session
// unless the error is ErrUnsent. A successful send means the transfer
// finished. It does not imply the receiving application accepted the message.
//
// Call methods on each endpoint sequentially. Cancel a pending operation
// through its context and wait for it to return before calling Close.
// The package does not read settings, render QR symbols or save messages.
package qroc

import (
	"errors"
	"math"
)

var (
	// ErrVersion means the pairing QR is from an incompatible version of QROC.
	ErrVersion = errors.New("the devices have different versions of the QROC protocol")
	// ErrVerification means the second QR did not identify both session keys.
	ErrVerification = errors.New("the verification QR does not match the session keys")
	// ErrNotPaired means the endpoint has not completed pairing.
	ErrNotPaired = errors.New("the session is not paired")
	// ErrUnsent means the phone did not enter the room. The session
	// stays open for another message or upload.
	ErrUnsent = errors.New("nothing was sent")
	// ErrDeclined means the recipient declined the file offer.
	ErrDeclined = errors.New("file offer declined")
	// ErrClosed means the session has ended. Create a new endpoint to pair again.
	ErrClosed = errors.New("the session has ended")
)

type session struct {
	monitor *monitor
	key     []byte
	counter uint64
	closed  bool
}

func (s *session) ready() error {
	if s.closed {
		return ErrClosed
	}
	if s.key == nil {
		return ErrNotPaired
	}
	if s.counter == math.MaxUint64 {
		return errors.New("the session has reached its message limit")
	}
	return nil
}

func (s *session) close() {
	if s.monitor != nil {
		s.monitor.stop(nil)
		<-s.monitor.done
	}
	clear(s.key)
	*s = session{closed: true}
}
