// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package qroc

import (
	"context"
	"errors"
	"fmt"

	"pxy.se/go/croc-client/src/croc"
)

// Stream carries bounded frames between paired devices. Closing a stream
// releases its room. Implementations must unblock on context cancellation.
type Stream interface {
	WriteFrame([]byte) error
	ReadFrame() ([]byte, error)
	Close() error
}

// connection is a Stream with croc's encryption.
type connection struct{ conn *croc.Conn }

// OpenStream joins room.Code on the computer's side. It returns when the phone
// is there too and has shown that it knows room.Passphrase. The relay only sees
// what croc has encrypted. QROC protects each frame separately inside that.
func OpenStream(ctx context.Context, room Room) (Stream, error) {
	return openStream(ctx, room, croc.Receiver)
}

// The sides are the same as for a text, where the computer receives.
func openPhoneStream(ctx context.Context, room Room) (Stream, error) {
	return openStream(ctx, room, croc.Sender)
}

func openStream(ctx context.Context, room Room, side croc.Side) (Stream, error) {
	conn, err := croc.Connect(ctx, croc.Options{
		Relays: room.Relays, Password: room.Password, Code: room.Passphrase,
	}, room.Code, side)
	if err == nil {
		return &connection{conn}, nil
	}
	// The relay has let us in, and it is the other device that we have lost.
	if ctx.Err() == nil && !errors.Is(err, croc.ErrRelay) {
		err = fmt.Errorf("%w: %w", ErrConnectionLost, err)
	}
	return nil, fmt.Errorf("join file room: %w", err)
}

func (c *connection) Close() error {
	c.conn.Close()
	return nil
}

func (c *connection) WriteFrame(data []byte) error {
	if len(data) == 0 || len(data) > croc.MaxTextSize {
		return errors.New("invalid file frame size")
	}
	if err := c.conn.Send(data); err != nil {
		return fmt.Errorf("send file frame: %w: %w", ErrConnectionLost, err)
	}
	return nil
}

func (c *connection) ReadFrame() ([]byte, error) {
	data, err := c.conn.Receive()
	if err != nil {
		return nil, fmt.Errorf("read file frame: %w: %w", ErrConnectionLost, err)
	}
	if len(data) == 0 {
		return nil, errors.New("empty file frame")
	}
	return data, nil
}
