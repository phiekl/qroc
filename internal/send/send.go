// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

// Package send seals QROC messages and sends texts through a croc relay.
package send

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"golang.org/x/crypto/ssh"
	"pxy.se/go/croc-client/src/croc"
	"pxy.se/go/croc-client/src/tcp"

	"pxy.se/go/qroc/internal/protocol"
)

// pingTimeout is how long a relay has to answer. It is short, as there may be
// other relays to try.
const pingTimeout = 3 * time.Second

// RelayError reports a failed ping or a failure to confirm the first room.
type RelayError struct {
	err error
	// MayHaveJoined means the relay might already have connected the peers.
	// It can admit both of them before its reply reaches the sender.
	MayHaveJoined bool
	// TimedOut says that an address of the relay gave no answer at all.
	// Android 17 gives no other sign when an app may not use the local network.
	TimedOut bool
}

func (e *RelayError) Error() string { return e.err.Error() }

func (e *RelayError) Unwrap() error { return e.err }

// Request describes one text to send.
type Request struct {
	// Relays has the IP addresses of the relay with their ports, at most one
	// for IPv4 and one for IPv6. The first one that answers is used.
	Relays []string
	// Password is the relay's password. The one that croc uses unless told
	// otherwise applies when it is empty.
	Password string
	// The confirmation shares a random secret. Each scan binds its
	// own counter to the signed text.
	Code    string
	Secret  string
	Counter uint64
	// PublicKey identifies the one computer in this session.
	PublicKey string
	// SigningKey is the phone's private SSH key.
	SigningKey ssh.Signer
	// Pair sends a pairing message to one computer. The introduction
	// and confirmation each sign the challenge from their own QR.
	Pair      bool
	Challenge string
	Confirm   bool
	// Text is what is encrypted, signed and sent. Pairing leaves it empty.
	Text string
	// Files marks a request for a separate file stream.
	Files bool
}

func validSecret(s string) bool {
	b, err := base64.RawStdEncoding.Strict().DecodeString(s)
	return len(s) == 43 && err == nil && len(b) == 32
}

// Prepare checks the request, encrypts the text and signs it.
func (r *Request) Prepare() error {
	if len(r.Relays) == 0 || len(r.Relays) > 2 {
		return fmt.Errorf("need one or two relay addresses, got %d", len(r.Relays))
	}
	for _, relay := range r.Relays {
		// Looking up a name would mean talking to others than the relay.
		if _, err := netip.ParseAddrPort(relay); err != nil {
			return fmt.Errorf("check relay address: %w", err)
		}
	}
	if r.Pair {
		if !protocol.ValidChallenge(r.Code) || r.Counter != 0 {
			return errors.New("invalid pairing code or counter")
		}
	} else if !validSecret(r.Code) {
		return errors.New("check code: invalid session code")
	}
	if r.Confirm && r.Pair {
		if !validSecret(r.Secret) {
			return errors.New("invalid session secret")
		}
	} else if r.Secret != "" {
		return errors.New("only confirmation can share a session secret")
	}
	text, err := r.seal()
	if err != nil {
		return err
	}
	r.Text = text
	return nil
}

// Ping checks that the relay answers on at least one of its addresses, and
// returns a RelayError if it doesn't.
func Ping(ctx context.Context, relays []string) error {
	results := make(chan error, len(relays))
	for _, relay := range relays {
		go func() {
			results <- tcp.Ping(ctx, relay, pingTimeout)
		}()
	}
	var failed []error
	timedOut := false
	for range relays {
		err := <-results
		if err == nil {
			return nil
		}
		failed = append(failed, err)
		// Only one of the addresses may have timed out, while the other isn't
		// reachable at all.
		var netErr net.Error
		timedOut = timedOut || errors.As(err, &netErr) && netErr.Timeout()
	}
	return &RelayError{
		err:      fmt.Errorf("the relay did not answer: %w", errors.Join(failed...)),
		TimedOut: timedOut,
	}
}

// Send transfers a prepared request. Only failures before the first
// confirmed admission can return a RelayError.
func Send(ctx context.Context, r Request) error {
	joined := false
	o := croc.Options{Relays: r.Relays, Password: r.Password, Code: r.Code, Joined: func() { joined = true }}
	for {
		err := croc.Send(ctx, o, r.Text)
		switch {
		case err == nil:
			return nil
		case !joined && errors.Is(err, croc.ErrRelay):
			return &RelayError{err: err, MayHaveJoined: errors.Is(err, croc.ErrAdmissionUncertain)}
		case !errors.Is(err, croc.ErrNoReceiver):
			return fmt.Errorf("send: %w", err)
		}
		// A peer left before the transfer began. Give the relay time
		// to release the room before joining it again.
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
