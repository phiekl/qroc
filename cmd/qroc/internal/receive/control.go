// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package receive

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"

	"pxy.se/go/qroc"
)

// The session process never receives a network socket. It gives the
// relay process one end of a new local socket for each control room.
// Closing that socket cannot disrupt a file or the next connection.
func socketPair() (*os.File, *os.File, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open control sockets: %w", err)
	}
	return os.NewFile(uintptr(fds[0]), "session"), os.NewFile(uintptr(fds[1]), "relay"), nil
}

// OpenControl asks the relay process to carry control frames independently
// of the transfer pipes. Only the name and the passphrase of the room and
// opaque frames cross over. The relay process reads the frames once the phone
// is in the room too.
func (t *Transfer) OpenControl(ctx context.Context, room qroc.Room) (qroc.Stream, error) {
	local, remote, err := socketPair()
	if err != nil {
		return nil, err
	}
	defer func() { _ = remote.Close() }()
	rights := unix.UnixRights(int(remote.Fd()))
	if err := unix.Sendmsg(int(t.control.Fd()), []byte(room.Code+" "+room.Passphrase), rights, nil, unix.MSG_DONTWAIT); err != nil {
		_ = local.Close()
		return nil, fmt.Errorf("request control room: %w", err)
	}
	return &control{local, context.AfterFunc(ctx, func() { _ = local.Close() })}, nil
}

type control struct {
	file *os.File
	stop func() bool
}

func (c *control) Close() error {
	c.stop()
	return c.file.Close()
}

func (c *control) WriteFrame(data []byte) error {
	if _, err := c.file.Write(data); err != nil {
		return fmt.Errorf("forward control message: %w", err)
	}
	return nil
}

func (c *control) ReadFrame() ([]byte, error) {
	var packet [64]byte
	n, err := c.file.Read(packet[:])
	if err != nil {
		return nil, fmt.Errorf("read control message: %w", err)
	}
	if n == len(packet) {
		return nil, errors.New("oversized control message")
	}
	return packet[:n], nil
}

// The session sends exactly one socket with each new room.
func serveControl(ctx context.Context, room qroc.Room) {
	const fd = 3
	if err := unix.SetNonblock(fd, false); err != nil {
		return
	}
	var packet [256]byte
	rights := make([]byte, unix.CmsgSpace(4))
	for {
		n, oob, flags, _, err := unix.Recvmsg(fd, packet[:], rights, unix.MSG_CMSG_CLOEXEC)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil || n == 0 || flags&unix.MSG_TRUNC != 0 {
			return
		}
		msg, err := unix.ParseSocketControlMessage(rights[:oob])
		if err != nil || len(msg) != 1 {
			return
		}
		fds, err := unix.ParseUnixRights(&msg[0])
		if err != nil || len(fds) != 1 {
			return
		}
		room.Code, room.Passphrase, _ = strings.Cut(string(packet[:n]), " ")
		bridge(ctx, room, os.NewFile(uintptr(fds[0]), "control"))
	}
}

func bridge(ctx context.Context, room qroc.Room, file *os.File) {
	defer func() { _ = file.Close() }()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := qroc.OpenStream(ctx, room)
	if err != nil {
		return
	}
	defer func() { _ = stream.Close() }()
	local := control{file: file}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		for {
			data, err := local.ReadFrame()
			if err != nil || stream.WriteFrame(data) != nil {
				return
			}
		}
	}()
	for {
		data, err := stream.ReadFrame()
		if err != nil || len(data) > 63 || local.WriteFrame(data) != nil {
			break
		}
	}
	_ = file.Close()
	cancel()
	<-done
}
