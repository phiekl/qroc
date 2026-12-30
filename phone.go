// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package qroc

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"
	"pxy.se/go/croc-client/src/croc"

	"pxy.se/go/qroc/internal/protocol"
	"pxy.se/go/qroc/internal/relay"
	"pxy.se/go/qroc/internal/send"
)

// Phone scans the QR codes and exchanges messages and files with one paired
// computer. Create it with NewPhone and do not copy it.
type Phone struct {
	// Resolve optionally replaces relay discovery before each transfer.
	// It must return one or two IP addresses with ports. For a public
	// invitation it must check the current list and exclude local IPs.
	Resolve func(ctx context.Context, relay string, private bool) ([]string, error)

	// UploadProgress runs after the computer writes a verified block.
	// The byte count starts over for each file. An error stops the batch.
	UploadProgress func(index int, written int64) error

	addresses []string
	session   session
	signer    ssh.Signer
	invite    invitation
}

// NewPhone generates a temporary SSH signing key for one pairing.
func NewPhone() (*Phone, error) {
	signer, err := protocol.GenerateSigner()
	if err != nil {
		return nil, err
	}
	return &Phone{signer: signer}, nil
}

// Download reports whether the paired display is offering files or text.
func (p *Phone) Download() bool { return p.session.key != nil && p.invite.Download }

// Close discards the phone's keys and ends the session.
func (p *Phone) Close() error {
	p.session.close()
	p.addresses, p.UploadProgress = nil, nil
	p.signer, p.invite, p.Resolve = nil, invitation{}, nil
	return nil
}

// Pair reads QR text from scan. It accepts a complete invitation or a
// sequence of frames, then requires a matching verification QR before
// sharing the session secret. It skips other codes until scan returns an
// error or ctx is done. An invitation from an incompatible version ends the
// pairing with ErrVersion. Only scan codes from a trusted display.
// A private invitation can direct the phone to a local network address.
func (p *Phone) Pair(ctx context.Context, scan func(context.Context) (string, error)) (err error) {
	if p.signer == nil {
		return ErrClosed
	}
	if p.session.key != nil {
		return errors.New("the phone is already paired")
	}
	defer func() {
		if err != nil {
			_ = p.Close()
		}
	}()
	if scan == nil {
		return errors.New("pairing requires a QR scanner")
	}
	var reader invitationReader
	defer reader.clear()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		text, err := scan(ctx)
		if err != nil {
			return fmt.Errorf("scan invitation: %w", err)
		}
		i, err := reader.read(text)
		if err != nil {
			return err
		}
		if i != nil {
			p.invite = *i
			break
		}
	}
	req := send.Request{Pair: true, Code: p.invite.Code, Challenge: p.invite.Challenge}
	if _, err := p.transfer(ctx, req); err != nil {
		return fmt.Errorf("introduce phone: %w", err)
	}
	expected := verificationQR(p.invite.PublicKey, p.signer.PublicKey().Marshal())
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		text, err := scan(ctx)
		if err != nil {
			return fmt.Errorf("scan verification QR: %w", err)
		}
		// The camera can still see the invitation as the display changes.
		if !strings.HasPrefix(text, "QROC1:") {
			continue
		}
		challenge, ok := strings.CutPrefix(text, expected.Text+":")
		if !ok || !protocol.ValidChallenge(challenge) {
			return ErrVerification
		}
		req.Challenge = challenge
		break
	}
	key := make([]byte, 32)
	rand.Read(key)
	req.Confirm, req.Code, req.Secret = true, p.invite.ConfirmCode, base64.RawStdEncoding.EncodeToString(key)
	if _, err := p.transfer(ctx, req); err != nil {
		clear(key)
		return fmt.Errorf("confirm pairing: %w", err)
	}
	p.session.key = key
	p.invite.Code, p.invite.ConfirmCode = "", ""
	return nil
}

func resolve(ctx context.Context, name string, private bool) ([]string, error) {
	if private {
		return relay.Lookup(ctx, name)
	}
	names, err := relay.PublicRelays(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(names, name) {
		return nil, errors.New("the selected relay is no longer on the public list")
	}
	return relay.LookupPublic(ctx, name)
}

// transfer reports whether the relay may have admitted the phone.
// The computer can lose its connection even if the phone got no reply.
func (p *Phone) transfer(ctx context.Context, req send.Request) (mayHaveJoined bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	lookup := p.Resolve
	if lookup == nil {
		lookup = resolve
	}
	addresses, err := lookup(ctx, p.invite.Relay, p.invite.Private)
	if err != nil {
		return false, fmt.Errorf("resolve relay: %w", err)
	}
	p.addresses = addresses
	req.Relays, req.Password = addresses, p.invite.Password
	req.SigningKey, req.PublicKey = p.signer, p.invite.PublicKey
	if err := req.Prepare(); err != nil {
		return false, err
	}
	err = send.Send(ctx, req)
	failure, ok := errors.AsType[*send.RelayError](err)
	return !ok || failure.MayHaveJoined, err
}

// Send transfers one nonempty byte message. The signed, armored ciphertext
// must fit in croc's 1 MiB text limit. A failed transfer ends the pairing
// unless the error is ErrUnsent.
func (p *Phone) Send(ctx context.Context, data []byte) error {
	if err := p.session.ready(); err != nil {
		return err
	}
	if p.invite.Download {
		return errors.New("this session only receives files")
	}
	if len(data) == 0 || len(data) > croc.MaxTextSize {
		_ = p.Close()
		return errors.New("invalid message size")
	}
	return p.request(ctx, string(data), false)
}

// Both messages and file requests consume one counter on success.
func (p *Phone) request(ctx context.Context, text string, files bool) error {
	mayHaveJoined, err := p.transfer(ctx, send.Request{
		Files: files, Text: text, Counter: p.session.counter, Code: protocol.Code(p.session.key, p.session.counter),
	})
	if err != nil && !mayHaveJoined {
		return fmt.Errorf("%w: %w", ErrUnsent, err)
	}
	if err != nil {
		_ = p.Close()
		return err
	}
	p.session.counter++
	return nil
}
