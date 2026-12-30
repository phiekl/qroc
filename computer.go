// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package qroc

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"unicode/utf8"

	"filippo.io/age"
	"golang.org/x/crypto/ssh"
	"pxy.se/go/croc-client/src/croc"

	"pxy.se/go/qroc/internal/protocol"
	"pxy.se/go/qroc/internal/relay"
)

// Options configures a Computer. The zero value uses public croc relays.
type Options struct {
	// Relay selects a private relay. Its port defaults to 9009.
	Relay string
	// Password overrides the default croc password for a private relay.
	Password string
	// Transport optionally handles each incoming transfer in place of
	// the built-in croc client. The caller owns its resources.
	Transport Transport
	// Send selects a session that sends files or text to the phone.
	Send bool
	// OpenStream optionally handles the separate room for each batch. If it
	// fails, QROC uses the stream from OpenControl to tell the phone.
	OpenStream func(context.Context, Room) (Stream, error)
	// OpenControl optionally opens the independent two-way stream for Watch.
	// One reader and one writer may run concurrently. Close must unblock both.
	OpenControl func(context.Context, Room) (Stream, error)
}

// Room contains only what a relay process needs for one transfer.
type Room struct {
	// Relays lists one or two IP addresses with ports for the same relay.
	Relays   []string
	Password string
	// Code is croc's code for a Transport and the name of the room for a Stream.
	Code string
	// Passphrase is for croc's key exchange in the room for a Stream.
	Passphrase string
}

// Transport receives one signed ciphertext. It must call joined once
// after entering the room and before waiting for a peer. If joined fails,
// it must stop and return that error. It must respect cancellation.
type Transport func(ctx context.Context, room Room, joined func() error) ([]byte, error)

func receive(ctx context.Context, room Room, joined func() error) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var joinErr error
	text, err := croc.Receive(ctx, croc.Options{
		Relays: room.Relays, Password: room.Password, Code: room.Code,
		Joined: func() {
			if joinErr = joined(); joinErr != nil {
				cancel()
			}
		},
	})
	if joinErr != nil {
		return nil, joinErr
	}
	if err != nil {
		return nil, fmt.Errorf("receive message: %w", err)
	}
	return []byte(text), nil
}

// Computer displays the QR codes and exchanges messages and files with one
// paired phone. Create it with NewComputer and do not copy it.
type Computer struct {
	session    session
	options    Options
	addresses  []string
	identity   *age.HybridIdentity
	signer     ssh.PublicKey
	fileSigner ssh.Signer
}

// NewComputer validates the settings. Pair contacts the relay and
// generates the temporary age key after joining the first room.
func NewComputer(options Options) (*Computer, error) {
	if options.Relay != "" {
		if len(options.Password) > 256 || !utf8.ValidString(options.Password) {
			return nil, errors.New("the relay password must be valid UTF-8 of at most 256 bytes")
		}
		name, err := relay.RelayName(options.Relay)
		if err != nil {
			return nil, err
		}
		options.Relay = name
	} else if options.Password != "" {
		return nil, errors.New("a relay password requires a private relay")
	}
	if options.Transport == nil {
		options.Transport = receive
	}
	return &Computer{options: options}, nil
}

// Relay returns the selected relay address including its port after pairing.
func (c *Computer) Relay() string { return c.options.Relay }

// Close discards the computer's keys and ends the session.
func (c *Computer) Close() error {
	c.session.close()
	c.identity, c.signer, c.addresses = nil, nil, nil
	c.fileSigner = nil
	c.options = Options{}
	return nil
}

// Pair displays the invitation and then the verification QR. Each call to
// show should return once the code is on display. Keep the invitation private.
// Pair returns only after checking the phone's signed confirmation or on error.
func (c *Computer) Pair(ctx context.Context, show func(QR) error) (err error) {
	if c.session.closed || c.options.Transport == nil {
		return ErrClosed
	}
	if c.session.key != nil {
		return errors.New("the computer is already paired")
	}
	defer func() {
		if err != nil {
			_ = c.Close()
		}
	}()
	if show == nil {
		return errors.New("pairing requires a QR display")
	}
	invite := invitation{
		Private: c.options.Relay != "", Password: c.options.Password,
		Code: rand.Text(), ConfirmCode: rand.Text(), Challenge: rand.Text(),
	}
	for invite.ConfirmCode[:4] == invite.Code[:4] {
		invite.ConfirmCode = rand.Text()
	}
	intro, err := c.invite(ctx, &invite, show)
	if err != nil {
		return err
	}
	c.signer, err = protocol.Introduce(intro, c.identity, invite.Challenge)
	if err != nil {
		return err
	}
	// The phone must see the second QR before it can request files
	// or write to the computer's temporary directory.
	challenge := rand.Text()
	reply, err := c.wait(ctx, invite.ConfirmCode, func() error {
		verification := verificationQR(c.identity.Recipient().String(), c.signer.Marshal())
		verification.Text += ":" + challenge
		return show(verification)
	})
	if err != nil {
		return err
	}
	c.session.key, err = protocol.Confirm(reply, c.identity, challenge, c.signer)
	return err
}

// Only try another public relay before showing the invitation. The
// phone will keep using the relay named in that invitation.
func (c *Computer) invite(ctx context.Context, i *invitation, show func(QR) error) ([]byte, error) {
	names := []string{c.options.Relay}
	lookup := relay.Lookup
	var err error
	if !i.Private {
		names, err = relay.PublicRelays(ctx)
		if err != nil {
			return nil, err
		}
		lookup = relay.LookupPublic
	}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c.addresses, err = lookup(ctx, name)
		if err != nil {
			continue
		}
		c.options.Relay, i.Relay = name, name
		joined := false
		var intro []byte
		intro, err = c.wait(ctx, i.Code, func() error {
			joined = true
			id, err := age.GenerateHybridIdentity()
			if err != nil {
				return fmt.Errorf("generate session key: %w", err)
			}
			c.identity = id
			i.PublicKey = id.Recipient().String()
			if c.options.Send {
				c.fileSigner, err = protocol.GenerateSigner()
				if err != nil {
					return err
				}
				i.Download = true
				i.Challenge = protocol.Fingerprint(c.fileSigner.PublicKey())
			}
			qr, err := i.qr()
			if err != nil {
				return err
			}
			return show(qr)
		})
		if joined {
			return intro, err
		}
	}
	return nil, fmt.Errorf("could not join the relay: %w", err)
}

func (c *Computer) wait(ctx context.Context, code string, joined func() error) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	room := Room{Relays: c.addresses, Password: c.options.Password, Code: code}
	var called bool
	var joinErr error
	data, err := c.options.Transport(ctx, room, func() error {
		if called {
			joinErr = errors.New("transport joined the same room twice")
		} else {
			called = true
			joinErr = joined()
		}
		return joinErr
	})
	if joinErr != nil {
		return nil, joinErr
	}
	if err != nil {
		return nil, err
	}
	if !called || len(data) == 0 || len(data) > croc.MaxTextSize {
		return nil, errors.New("invalid transport response")
	}
	return data, nil
}

// Receive waits for the next message and returns the original bytes after
// checking the signature, recipient and counter. An error ends the pairing.
func (c *Computer) Receive(ctx context.Context) ([]byte, error) {
	return c.receive(ctx, nil)
}
