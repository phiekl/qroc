// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

// Package helper connects the Android app to a qroc.Phone over pipes.
package helper

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"

	"pxy.se/go/qroc"
	"pxy.se/go/qroc/internal/protocol"
	"pxy.se/go/qroc/internal/relay"
	"pxy.se/go/qroc/internal/send"
)

type payload struct {
	Invitation   string       `json:"invitation"`
	Verification string       `json:"verification"`
	Data         string       `json:"data"`
	Upload       *[]qroc.File `json:"upload"`
	Download     bool         `json:"download"`
	Chunk        string       `json:"chunk"`
	End          bool         `json:"end"`
	OK           *bool        `json:"ok"`
}

type request struct {
	Relays []string `json:"relays"`
	payload
}

type event struct {
	Sent        bool   `json:"sent,omitempty"`
	Error       string `json:"error,omitempty"`
	RelayFailed bool   `json:"relay_failed,omitempty"`
	TimedOut    bool   `json:"timed_out,omitempty"`
	Mismatch    bool   `json:"mismatch,omitempty"`
	Unsent      bool   `json:"unsent,omitempty"`
}

type session struct {
	in  <-chan request
	out *json.Encoder
	// current starts the operation in progress. Replies don't change it.
	current request
}

// Run reads one JSON request per line and reports the result of each
// transfer. A failed send can be retried before admission. Closing stdin
// cancels the session even during a transfer.
func Run(ctx context.Context, stdin io.Reader, stdout io.Writer) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	in := make(chan request)
	h := session{in: in, out: json.NewEncoder(stdout)}
	// Android closes the pipe when the session ends. If a transfer
	// fails first the process exits as soon as it reports the error.
	go func() { cancel(read(ctx, stdin, in)) }()
	if err := h.run(ctx); err != nil {
		return errors.Join(err, h.report(err))
	}
	return nil
}

func read(ctx context.Context, stdin io.Reader, in chan<- request) error {
	lines := bufio.NewScanner(stdin)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var req request
		if err := json.Unmarshal(lines.Bytes(), &req); err != nil {
			return fmt.Errorf("read request: %w", err)
		}
		select {
		case in <- req:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("read request: %w", err)
	}
	return io.EOF
}

func (h *session) next(ctx context.Context) (request, error) {
	select {
	case req := <-h.in:
		return req, nil
	case <-ctx.Done():
		return request{}, context.Cause(ctx)
	}
}

func (r request) pairing() bool { return r.Invitation != "" || r.Verification != "" }

func isNetworkError(err error) bool {
	_, ok := errors.AsType[net.Error](err)
	return ok
}

func (h *session) report(err error) error {
	e := event{Sent: err == nil}
	if err != nil {
		e.Error = err.Error()
		e.Mismatch = errors.Is(err, qroc.ErrVerification)
		e.Unsent = errors.Is(err, qroc.ErrUnsent)
		if errors.Is(err, qroc.ErrPeerClosed) {
			e.Error = "The computer ended the session."
		} else if errors.Is(err, qroc.ErrConnectionLost) {
			e.Error = "Lost contact with the computer. Pair again to continue."
		} else if failure, ok := errors.AsType[*send.RelayError](err); ok {
			e.RelayFailed, e.TimedOut = true, failure.TimedOut
			if failure.MayHaveJoined && !h.current.pairing() {
				e.Error = "The relay did not confirm the connection. Press N on the computer to pair again."
			}
		} else if errors.Is(err, qroc.ErrShortFile) {
			e.Error = "The file was shorter than its reported size. Check the file before sending it again."
		} else if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || isNetworkError(err) {
			e.Error = "The connection was lost. Check the computer and pair again."
		}
	}
	if err := h.out.Encode(e); err != nil {
		return fmt.Errorf("write transfer status: %w", err)
	}
	return nil
}

func (h *session) run(ctx context.Context) (err error) {
	phone, err := qroc.NewPhone()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, phone.Close()) }()
	phone.Resolve = h.resolve
	phone.UploadProgress = func(index int, written int64) error {
		return h.ack(ctx, "written", written)
	}
	if err := phone.Pair(ctx, h.scan); err != nil {
		return err
	}
	ctx, err = phone.Watch(ctx)
	if err != nil {
		return err
	}
	defer func() {
		switch cause := context.Cause(ctx); cause {
		case qroc.ErrPeerClosed, qroc.ErrConnectionLost:
			err = cause
		}
	}()
	// The confirmation has reached the computer.
	if err := h.report(nil); err != nil {
		return err
	}
	for {
		h.current, err = h.next(ctx)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		err = h.transfer(ctx, phone)
		if err != nil && !errors.Is(err, qroc.ErrUnsent) {
			return err
		}
		done := err == nil && h.current.Download
		if err := h.report(err); err != nil || done {
			return err
		}
	}
}

// The library asks for the invitation first. It asks for the verification
// QR once the introduction has reached the computer.
func (h *session) scan(ctx context.Context) (string, error) {
	if h.current.Invitation == "" {
		return h.invitation(ctx)
	}
	if err := h.report(nil); err != nil {
		return "", err
	}
	return h.verification(ctx)
}

// Android has already collected the frames of the invitation.
func (h *session) invitation(ctx context.Context) (text string, err error) {
	if h.current, err = h.next(ctx); err != nil {
		return "", err
	}
	text = h.current.Invitation
	if _, ok := protocol.InvitationVersion(text); !ok || h.current.payload != (payload{Invitation: text}) {
		return "", errors.New("expected a complete pairing invitation")
	}
	return text, nil
}

func (h *session) verification(ctx context.Context) (text string, err error) {
	if h.current, err = h.next(ctx); err != nil {
		return "", err
	}
	text = h.current.Verification
	if h.current.payload != (payload{Verification: text}) || text == "" {
		return "", errors.New("expected a verification QR")
	}
	if !strings.HasPrefix(text, "QROC1:") {
		return "", qroc.ErrVerification
	}
	return text, nil
}

// Android checks the public list and resolves the relay before each
// transfer. The helper connects only to the supplied IP addresses.
func (h *session) resolve(ctx context.Context, name string, private bool) ([]string, error) {
	_, port, err := net.SplitHostPort(name)
	if err != nil {
		return nil, fmt.Errorf("read relay port: %w", err)
	}
	for {
		addresses := h.current.Relays
		if len(addresses) < 1 || len(addresses) > 2 {
			return nil, errors.New("expected one or two relay addresses")
		}
		for _, addr := range addresses {
			endpoint, err := netip.ParseAddrPort(addr)
			if err != nil {
				return nil, fmt.Errorf("check relay address: %w", err)
			}
			if fmt.Sprint(endpoint.Port()) != port || (!private && !relay.PublicIP(endpoint.Addr())) {
				return nil, errors.New("unexpected relay address")
			}
		}
		err := send.Ping(ctx, addresses)
		if err == nil {
			return addresses, nil
		}
		// After pairing, the library reports a failed ping as ErrUnsent.
		if failure, ok := errors.AsType[*send.RelayError](err); !ok || !failure.TimedOut || !h.current.pairing() {
			return nil, err
		}
		// Android may ask for local network permission and pair again.
		// Only the IP addresses may change. No transfer has begun yet.
		if err := h.report(err); err != nil {
			return nil, err
		}
		retry, err := h.next(ctx)
		if err != nil {
			return nil, err
		}
		if retry.payload != h.current.payload {
			return nil, errors.New("expected the same transfer after a relay timeout")
		}
		h.current = retry
	}
}

func (h *session) transfer(ctx context.Context, phone *qroc.Phone) error {
	p := h.current.payload
	switch {
	case p.Upload != nil && p == (payload{Upload: p.Upload}):
		return phone.SendFiles(ctx, *p.Upload, func(int) (io.ReadCloser, error) {
			return io.NopCloser(&source{ctx, h}), nil
		})
	case p == (payload{Download: true}):
		return phone.ReceiveFiles(ctx, qroc.FileSink{
			Text:   func(text string) error { return h.ack(ctx, "text", text) },
			Accept: func(files []qroc.File) error { return h.ack(ctx, "files", files) },
			Save: func(_ int, _ qroc.File, write func(io.Writer) error) error {
				if err := write(destination{ctx, h}); err != nil {
					return err
				}
				return h.ack(ctx, "end", true)
			},
		})
	case p.Data != "" && p == (payload{Data: p.Data}):
		data, err := base64.StdEncoding.Strict().DecodeString(p.Data)
		if err != nil {
			return fmt.Errorf("decode scan: %w", err)
		}
		return phone.Send(ctx, data)
	default:
		return errors.New("expected a scan or file transfer")
	}
}

// Ask Android for one block at a time. Neither endpoint needs to hold
// the whole file, and the helper never receives a filesystem path.
type source struct {
	ctx context.Context
	h   *session
}

func (s *source) Read(buf []byte) (int, error) {
	if err := s.h.out.Encode(map[string]int{"read": len(buf)}); err != nil {
		return 0, fmt.Errorf("request file data: %w", err)
	}
	req, err := s.h.next(s.ctx)
	if err != nil {
		return 0, fmt.Errorf("read file data: %w", err)
	}
	p := req.payload
	if p == (payload{End: true}) {
		return 0, io.EOF
	}
	data, err := base64.StdEncoding.Strict().DecodeString(p.Chunk)
	if err != nil || p != (payload{Chunk: p.Chunk}) || len(data) == 0 || len(data) > len(buf) {
		return 0, errors.New("invalid file data")
	}
	return copy(buf, data), nil
}

type destination struct {
	ctx context.Context
	h   *session
}

func (d destination) Write(data []byte) (int, error) {
	if err := d.h.ack(d.ctx, "chunk", data); err != nil {
		return 0, err
	}
	return len(data), nil
}

func (h *session) ack(ctx context.Context, field string, value any) error {
	if err := h.out.Encode(map[string]any{field: value}); err != nil {
		return fmt.Errorf("write file event: %w", err)
	}
	req, err := h.next(ctx)
	if err != nil {
		return fmt.Errorf("read file reply: %w", err)
	}
	ok := req.OK
	if ok == nil || req.payload != (payload{OK: ok}) {
		return errors.New("expected a file reply")
	}
	if !*ok {
		if field == "files" {
			return qroc.ErrDeclined
		}
		return errors.New("file transfer cancelled")
	}
	return nil
}
