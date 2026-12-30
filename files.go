// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package qroc

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"filippo.io/age"
	"golang.org/x/crypto/ssh"

	"pxy.se/go/qroc/internal/protocol"
	"pxy.se/go/qroc/internal/send"
)

// ErrShortFile means a file ended before its advertised size. It wraps
// io.ErrUnexpectedEOF to distinguish a short file from a truncated frame.
var ErrShortFile = fmt.Errorf("file is shorter than advertised: %w", io.ErrUnexpectedEOF)

// File describes one regular file. Size is -1 for an unknown length.
type File struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// Validate checks a single filename and the advertised size.
func (f File) Validate() error {
	if !validName(f.Name) {
		return errors.New("expected a single printable filename of at most 255 bytes")
	}
	if f.Size < -1 {
		return errors.New("invalid file size")
	}
	return nil
}

func validName(name string) bool {
	if len(name) > 255 || name == "." || name == ".." || !utf8.ValidString(name) {
		return false
	}
	visible := false
	for _, r := range name {
		if r == '\u200c' || r == '\u200d' {
			continue
		}
		if r == '/' || r == '\\' || unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return false
		}
		if !unicode.IsSpace(r) {
			visible = true
		}
	}
	return visible
}

// MaxFiles bounds a single offer.
const MaxFiles = 256

func validateFiles(files []File) error {
	if len(files) == 0 || len(files) > MaxFiles {
		return fmt.Errorf("select between 1 and %d files", MaxFiles)
	}
	for _, f := range files {
		if err := f.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// FileSource opens the file at the given index after the offer is accepted.
// QROC closes each reader before opening the next one.
type FileSource func(index int) (io.ReadCloser, error)

// FileSink decides whether to accept the entire offer. Accept can return
// ErrDeclined to notify the sender. Save must call write
// once and publish the file only after write succeeds. Returning an error
// from either callback ends the session without acknowledging the file.
type FileSink struct {
	// Text optionally accepts a verified text download instead of files.
	// Returning nil acknowledges the message to the computer.
	Text   func(string) error
	Accept func([]File) error
	Save   func(index int, file File, write func(io.Writer) error) error
}

// A batch has one room and one sequence of signed frames. The first
// frame describes every file. A receipt ends each file.
type batch struct {
	Stream
	counter, sequence uint64

	// To send, encrypt to the recipient and sign.
	recipient string
	signer    ssh.Signer
	progress  func(int, int64) error

	// To receive, require the signing key with this fingerprint and decrypt.
	fingerprint string
	id          *age.HybridIdentity
}

func (b *batch) prefix() string {
	return fmt.Sprintf("qroc block v1 %d %d\n", b.counter, b.sequence)
}

func (b *batch) put(data []byte) error {
	sealed, err := send.Seal(b.prefix()+string(data), protocol.FileNamespace, b.recipient, b.signer)
	if err != nil {
		return err
	}
	b.sequence++
	return b.WriteFrame([]byte(sealed))
}

func (b *batch) get() ([]byte, error) {
	frame, err := b.ReadFrame()
	if err != nil {
		return nil, err
	}
	data, err := protocol.OpenBlock(frame, b.fingerprint, b.id)
	if err != nil {
		return nil, err
	}
	body, ok := bytes.CutPrefix(data, []byte(b.prefix()))
	if !ok {
		return nil, errors.New("file block out of order")
	}
	b.sequence++
	return body, nil
}

// Only the recipient can read the fresh receipt inside an encrypted
// offer or end marker. Wait for it before opening the next file.
const receiptSize = 32

func (b *batch) confirm(payload []byte) error {
	receipt := make([]byte, receiptSize)
	rand.Read(receipt)
	if payload == nil {
		receipt[0] = 1
	}
	if err := b.put(append(slices.Clone(receipt), payload...)); err != nil {
		return err
	}
	reply, err := b.ReadFrame()
	if err != nil {
		return fmt.Errorf("wait for acceptance: %w", err)
	}
	if payload != nil {
		declined := sha256.Sum256(receipt)
		if bytes.Equal(reply, declined[:]) {
			return ErrDeclined
		}
	}
	if !bytes.Equal(reply, receipt) {
		return errors.New("wrong file receipt")
	}
	return nil
}

const blockSize = 256 << 10

func (b *batch) sendFiles(files []File, open FileSource) error {
	if open == nil {
		return errors.New("missing file source")
	}
	data, err := json.Marshal(files)
	if err != nil {
		return fmt.Errorf("encode offer: %w", err)
	}
	if err := b.confirm(data); err != nil {
		return err
	}
	buf := make([]byte, blockSize+1+receiptSize)
	for i, f := range files {
		reader, err := open(i)
		if err != nil {
			return fmt.Errorf("open file %d: %w", i+1, err)
		}
		if err := errors.Join(b.copyFrom(reader, buf, f.Size, i), reader.Close()); err != nil {
			return fmt.Errorf("send file %d (%s): %w", i+1, f.Name, err)
		}
		if err := b.confirm(nil); err != nil {
			return err
		}
	}
	return nil
}

// Keep a few blocks in flight to avoid waiting a round trip for every
// read. A progress update always follows a write at the destination.
const uploadWindow = 4

func (b *batch) copyFrom(reader io.Reader, buf []byte, size int64, index int) error {
	type pending struct {
		token [receiptSize]byte
		total int64
	}
	var window [uploadWindow]pending
	var sent, acknowledged int
	ack := func() error {
		p := &window[acknowledged%uploadWindow]
		reply, err := b.ReadFrame()
		if err != nil {
			return fmt.Errorf("wait for block receipt: %w", err)
		}
		if !bytes.Equal(reply, p.token[:]) {
			return errors.New("wrong block receipt")
		}
		acknowledged++
		return b.progress(index, p.total)
	}

	header := 1
	buf[0] = 0
	if b.progress != nil {
		buf[0] = 2
		header += receiptSize
	}
	var total int64
	for {
		n, err := reader.Read(buf[header : header+blockSize])
		if n > 0 {
			total += int64(n)
			if size >= 0 && total > size {
				return errors.New("file grew during transfer")
			}
			if b.progress != nil {
				p := &window[sent%uploadWindow]
				p.total = total
				rand.Read(p.token[:])
				copy(buf[1:header], p.token[:])
				sent++
			}
			if err := b.put(buf[:n+header]); err != nil {
				return err
			}
			if sent-acknowledged == uploadWindow {
				if err := ack(); err != nil {
					return err
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read file: %w", err)
		}
	}
	if size >= 0 && total != size {
		return ErrShortFile
	}
	for acknowledged < sent {
		if err := ack(); err != nil {
			return err
		}
	}
	return nil
}

// MaxTextBytes limits a computer's text message to 64 KiB of UTF-8.
const MaxTextBytes = 64 << 10

const textPrefix = "text\n"

func validText(text string) bool {
	return len(text) > 0 && len(text) <= MaxTextBytes && utf8.ValidString(text)
}

func (b *batch) receiveFiles(sink FileSink) error {
	offer, err := b.get()
	if err != nil {
		return err
	}
	if len(offer) <= receiptSize {
		return errors.New("invalid file offer")
	}
	if data, ok := bytes.CutPrefix(offer[receiptSize:], []byte(textPrefix)); ok {
		text := string(data)
		if sink.Text == nil || !validText(text) {
			return errors.New("unexpected or invalid text download")
		}
		if err := sink.Text(text); err != nil {
			return fmt.Errorf("receive text: %w", err)
		}
		return b.WriteFrame(offer[:receiptSize])
	}
	if sink.Accept == nil || sink.Save == nil {
		return errors.New("no file destination")
	}
	var files []File
	if json.Unmarshal(offer[receiptSize:], &files) != nil {
		return errors.New("invalid file offer")
	}
	if err := validateFiles(files); err != nil {
		return err
	}
	if err := sink.Accept(slices.Clone(files)); err != nil {
		if errors.Is(err, ErrDeclined) {
			// A decline must not reveal the receipt that accepts the offer.
			declined := sha256.Sum256(offer[:receiptSize])
			return errors.Join(err, b.WriteFrame(declined[:]))
		}
		return err
	}
	if err := b.WriteFrame(offer[:receiptSize]); err != nil {
		return err
	}
	for i, f := range files {
		var receipt []byte
		called := false
		err := sink.Save(i, f, func(w io.Writer) error {
			if called {
				return errors.New("file already read")
			}
			called = true
			var err error
			receipt, err = b.copyTo(w, f.Size)
			return err
		})
		if err != nil {
			return fmt.Errorf("save file %d: %w", i+1, err)
		}
		if receipt == nil {
			return errors.New("file not saved")
		}
		if err := b.WriteFrame(receipt); err != nil {
			return err
		}
	}
	return nil
}

func (b *batch) copyTo(w io.Writer, size int64) ([]byte, error) {
	var total int64
	for {
		data, err := b.get()
		if err != nil {
			return nil, err
		}
		if len(data) == receiptSize && data[0] == 1 {
			if size >= 0 && total != size {
				return nil, ErrShortFile
			}
			return data, nil
		}
		var token []byte
		switch {
		case len(data) > 1 && data[0] == 0:
			data = data[1:]
		case len(data) > receiptSize+1 && data[0] == 2:
			token, data = data[1:1+receiptSize], data[1+receiptSize:]
		default:
			return nil, errors.New("invalid file block")
		}
		if len(data) > blockSize {
			return nil, errors.New("oversized file block")
		}
		total += int64(len(data))
		if size >= 0 && total > size {
			return nil, errors.New("file exceeds advertised size")
		}
		n, err := w.Write(data)
		if err != nil {
			return nil, fmt.Errorf("write file: %w", err)
		}
		if n != len(data) {
			return nil, io.ErrShortWrite
		}
		if token != nil {
			if err := b.WriteFrame(token); err != nil {
				return nil, fmt.Errorf("send block receipt: %w", err)
			}
		}
	}
}

// SendFiles sends a batch to the paired computer and waits for each receipt.
func (p *Phone) SendFiles(ctx context.Context, files []File, open FileSource) error {
	if err := p.session.ready(); err != nil {
		return err
	}
	if err := validateFiles(files); err != nil {
		return fmt.Errorf("%w: %w", ErrUnsent, err)
	}
	if p.invite.Download {
		return errors.New("this session only receives files")
	}
	b := batch{recipient: p.invite.PublicKey, signer: p.signer, progress: p.UploadProgress}
	return p.transferBatch(ctx, b, noRecipient, func(b *batch) error { return b.sendFiles(files, open) })
}

// ReceiveFiles retrieves files or text from a computer in send mode.
func (p *Phone) ReceiveFiles(ctx context.Context, sink FileSink) error {
	if err := p.session.ready(); err != nil {
		return err
	}
	if !p.invite.Download {
		return errors.New("this session only sends")
	}
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		return fmt.Errorf("generate file key: %w", err)
	}
	// The challenge of a download invitation is the fingerprint of the key
	// that signs the files.
	b := batch{fingerprint: p.invite.Challenge, id: id}
	return p.transferBatch(ctx, b, id.Recipient().String(), func(b *batch) error { return b.receiveFiles(sink) })
}

// noRecipient takes the place of an age key when the phone asks to send.
const noRecipient = "-"

// transferBatch asks the computer to join a fresh room and runs transfer there.
func (p *Phone) transferBatch(ctx context.Context, b batch, recipient string, transfer func(*batch) error) (err error) {
	b.counter = p.session.counter
	room := rand.Text()
	if err := p.request(ctx, room+" "+recipient, true); err != nil {
		return err
	}
	// The request consumed the counter. Any later failure ends the session.
	defer func() {
		if err != nil {
			_ = p.Close()
		}
	}()
	b.Stream, err = openPhoneStream(ctx, Room{
		Relays: p.addresses, Password: p.invite.Password, Code: room, Passphrase: p.session.passphrase(room),
	})
	if err != nil {
		return p.session.fail(err)
	}
	defer func() { err = p.session.finishBatch(b.Stream, p.invite.Download, err) }()
	return transfer(&b)
}

// ReceiveItem receives one message or writes a batch to sink and returns
// a nil message. A failed transfer ends the session.
func (c *Computer) ReceiveItem(ctx context.Context, sink FileSink) ([]byte, error) {
	sink.Text = nil
	return c.receive(ctx, &sink)
}

// SendFiles waits for the paired phone to request the files and accept
// the offer. It returns after the phone acknowledges every file.
func (c *Computer) SendFiles(ctx context.Context, files []File, open FileSource) error {
	// Close clears the options along with the direction.
	if err := c.session.ready(); err != nil {
		return err
	}
	if !c.options.Send {
		return errors.New("this session only receives")
	}
	if err := validateFiles(files); err != nil {
		return err
	}
	return c.send(ctx, func(b *batch) error { return b.sendFiles(files, open) })
}

// SendText sends one nonempty UTF-8 message to the paired phone and waits
// for its receipt. Set Options.Send before pairing.
func (c *Computer) SendText(ctx context.Context, text string) error {
	if err := c.session.ready(); err != nil {
		return err
	}
	if !c.options.Send {
		return errors.New("this session only receives")
	}
	if !validText(text) {
		return fmt.Errorf("expected 1 to %d bytes of UTF-8 text", MaxTextBytes)
	}
	return c.send(ctx, func(b *batch) error { return b.confirm([]byte(textPrefix + text)) })
}

// batchRequest is the phone's request to meet in another room for a batch.
type batchRequest struct {
	counter uint64
	room    string
	// recipient is the phone's age key for a download or noRecipient.
	recipient string
}

// next waits for the phone. It returns either a message or a request.
func (c *Computer) next(ctx context.Context) ([]byte, *batchRequest, error) {
	counter := c.session.counter
	data, err := c.wait(ctx, protocol.Code(c.session.key, counter), func() error { return nil })
	if err != nil {
		return nil, nil, err
	}
	data, isRequest, err := protocol.Open(data, c.signer, c.identity, counter)
	if err != nil {
		return nil, nil, err
	}
	c.session.counter++
	if !isRequest {
		return data, nil, nil
	}
	room, recipient, ok := strings.Cut(string(data), " ")
	if !ok || !protocol.ValidChallenge(room) {
		return nil, nil, errors.New("invalid file request")
	}
	return nil, &batchRequest{counter, room, recipient}, nil
}

// receive returns the next message, or nil after writing a batch to sink.
// Without a sink the phone can only send a message.
func (c *Computer) receive(ctx context.Context, sink *FileSink) (_ []byte, err error) {
	if c.options.Send {
		return nil, errors.New("this session only sends to the phone")
	}
	if err := c.session.ready(); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = c.Close()
		}
	}()
	data, request, err := c.next(ctx)
	if err != nil || request == nil {
		return data, err
	}
	if sink == nil || request.recipient != noRecipient {
		return nil, errors.New("unexpected file request")
	}
	b := batch{fingerprint: protocol.Fingerprint(c.signer), id: c.identity}
	return nil, c.transferBatch(ctx, b, request, func(b *batch) error { return b.receiveFiles(*sink) })
}

// send waits for the phone to request a download and runs transfer.
func (c *Computer) send(ctx context.Context, transfer func(*batch) error) (err error) {
	defer func() {
		if err != nil {
			_ = c.Close()
		}
	}()
	_, request, err := c.next(ctx)
	if err != nil {
		return err
	}
	if request == nil || request.recipient == noRecipient {
		return errors.New("expected a download request")
	}
	b := batch{recipient: request.recipient, signer: c.fileSigner}
	return c.transferBatch(ctx, b, request, transfer)
}

// transferBatch joins the room that the phone asked for and runs transfer.
func (c *Computer) transferBatch(ctx context.Context, b batch, request *batchRequest, transfer func(*batch) error) (err error) {
	b.counter = request.counter
	connect := c.options.OpenStream
	if connect == nil {
		connect = OpenStream
	}
	b.Stream, err = connect(ctx, Room{
		Relays: c.addresses, Password: c.options.Password, Code: request.room,
		Passphrase: c.session.passphrase(request.room),
	})
	if err != nil {
		return c.session.fail(err)
	}
	defer func() { err = c.session.finishBatch(b.Stream, c.options.Send, err) }()
	return transfer(&b)
}
