// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package qroc

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"filippo.io/age"

	"pxy.se/go/qroc/internal/protocol"
	"pxy.se/go/qroc/internal/relay"
)

// QR holds the exact text to encode in a QR symbol. Keep it private.
// An invitation contains pairing codes and may include a relay password.
type QR struct {
	// Text is the complete invitation, or what the verification QR contains.
	Text string
	// Verification marks the second QR, which identifies both session keys.
	Verification bool
}

type invitation struct {
	Relay, Password              string
	Private, Download            bool
	Code, ConfirmCode, Challenge string
	PublicKey                    string
}

func (i invitation) qr() (QR, error) {
	mode := "PUBLIC"
	if i.Private {
		mode = "PRIVATE"
	} else if i.Password != "" {
		return QR{}, errors.New("public pairing cannot share a relay password")
	}
	password := "-"
	if i.Password != "" {
		if len(i.Password) > 256 || !utf8.ValidString(i.Password) {
			return QR{}, errors.New("the relay password must be valid UTF-8 of at most 256 bytes")
		}
		password = fmt.Sprintf("%X", i.Password)
	}
	// Uppercase enables the more compact QR alphanumeric mode.
	kind := protocol.SessionInvitation
	if i.Download {
		kind = protocol.FilesInvitation
	}
	text := fmt.Sprintf("%s%d %s %s %s %s %s %s %s", kind, protocol.Version, mode, strings.ToUpper(i.Relay),
		i.Code, i.ConfirmCode, i.Challenge, password, strings.ToUpper(i.PublicKey))
	return QR{Text: text}, nil
}

func parseInvitation(text string) (*invitation, error) {
	version, ok := protocol.InvitationVersion(text)
	if !ok {
		return nil, errors.New("invalid pairing invitation")
	}
	// Anything after the version can look different in another one.
	if version != protocol.Version {
		older := "computer"
		if version > protocol.Version {
			older = "phone"
		}
		return nil, fmt.Errorf("%w: the %s needs an update", ErrVersion, older)
	}
	if len(text) > maxInvitation {
		return nil, errors.New("pairing invitation is too long")
	}
	fields := strings.SplitN(text, " ", 8)
	if len(fields) != 8 || (fields[1] != "PRIVATE" && fields[1] != "PUBLIC") {
		return nil, errors.New("invalid pairing invitation")
	}
	name, err := relay.RelayName(fields[2])
	if err != nil || strings.ToUpper(name) != fields[2] {
		return nil, errors.New("invalid relay address in invitation")
	}
	for _, field := range fields[3:6] {
		if !protocol.ValidChallenge(field) {
			return nil, errors.New("invalid pairing code or challenge")
		}
	}
	if fields[3][:4] == fields[4][:4] {
		return nil, errors.New("pairing needs two distinct rooms")
	}
	i := &invitation{
		Download: strings.HasPrefix(text, protocol.FilesInvitation), Private: fields[1] == "PRIVATE",
		Relay: name, Code: fields[3], ConfirmCode: fields[4], Challenge: fields[5],
	}
	if encoded := fields[6]; encoded != "-" {
		password, err := hex.DecodeString(encoded)
		if !i.Private || err != nil || len(password) == 0 || len(password) > 256 ||
			!utf8.Valid(password) || strings.ToUpper(encoded) != encoded {
			return nil, errors.New("invalid relay password in invitation")
		}
		i.Password = string(password)
	}
	key, err := age.ParseHybridRecipient(strings.ToLower(fields[7]))
	if err != nil {
		return nil, errors.New("invalid age key in invitation")
	}
	i.PublicKey = key.String()
	if fields[7] != i.PublicKey && fields[7] != strings.ToUpper(i.PublicKey) {
		return nil, errors.New("invalid age key encoding in invitation")
	}
	return i, nil
}

func verificationQR(recipient string, phone []byte) QR {
	data := append([]byte("qroc-pair-v1\x00"+recipient+"\x00"), phone...)
	hash := sha256.Sum256(data)
	digits := fmt.Sprintf("%060d", new(big.Int).SetBytes(hash[:]))
	return QR{Text: "QROC1:" + digits[len(digits)-60:], Verification: true}
}

const (
	maxInvitation = 4096
	frameHeader   = len("QF1 00000000000000000000000000000000 0000/0000 ")
)

func frameTag(text string) string {
	hash := sha256.Sum256([]byte(text))
	return fmt.Sprintf("%X", hash[:16])
}

// Frame returns a single animation frame with size bytes from the invitation
// at the given byte offset. The header adds 47 bytes. Renderers can vary the
// size to fit each symbol.
func (q QR) Frame(offset, size int) (string, error) {
	if q.Verification || len(q.Text) > maxInvitation || offset < 0 || size <= 0 || size > len(q.Text)-offset {
		return "", errors.New("invalid invitation frame")
	}
	return fmt.Sprintf("QF1 %s %04d/%04d %s", frameTag(q.Text), offset, len(q.Text), q.Text[offset:offset+size]), nil
}

// Frames returns the text for each QR symbol in a loop. Each fits in
// maxBytes including its header. A code that fits uses one symbol without
// a header. The verification QR must fit in one symbol.
func (q QR) Frames(maxBytes int) ([]string, error) {
	if len(q.Text) == 0 || len(q.Text) > maxInvitation {
		return nil, errors.New("invalid QR text length")
	}
	if len(q.Text) <= maxBytes {
		return []string{q.Text}, nil
	}
	if q.Verification || maxBytes <= frameHeader {
		return nil, errors.New("QR symbol is too small")
	}
	size := maxBytes - frameHeader
	var frames []string
	for offset := 0; offset < len(q.Text); offset += size {
		frame, err := q.Frame(offset, min(size, len(q.Text)-offset))
		if err != nil {
			return nil, err
		}
		frames = append(frames, frame)
	}
	return frames, nil
}

// A scanner can see overlapping parts in any order as the display resizes.
// The invitation uses printable ASCII. Zero marks a missing byte.
type invitationReader struct {
	tag      string
	data     []byte
	received int
}

var framePattern = regexp.MustCompile("^QF1 ([0-9A-F]{32}) ([0-9]{4})/([0-9]{4}) ([ -~]+)$")

func (r *invitationReader) clear() {
	clear(r.data)
	*r = invitationReader{}
}

// read returns nil, nil until the invitation is complete. The scanner may
// see any other code first, which it skips. Frames that contradict each other
// start a new collection. Only a complete invitation can be an error.
func (r *invitationReader) read(text string) (*invitation, error) {
	if _, ok := protocol.InvitationVersion(text); ok {
		r.clear()
		return parseInvitation(text)
	}
	if len(text) > frameHeader+maxInvitation {
		return nil, nil
	}
	fields := framePattern.FindStringSubmatch(text)
	if fields == nil {
		return nil, nil
	}
	tag, part := fields[1], fields[4]
	offset, offsetErr := strconv.Atoi(fields[2])
	size, sizeErr := strconv.Atoi(fields[3])
	if offsetErr != nil || sizeErr != nil || size > maxInvitation || offset+len(part) > size {
		return nil, nil
	}
	if tag != r.tag || len(r.data) != size {
		r.clear()
		r.tag, r.data = tag, make([]byte, size)
	}
	for i := range len(part) {
		switch r.data[offset+i] {
		case 0:
			r.data[offset+i] = part[i]
			r.received++
		case part[i]:
		default:
			r.clear()
			return nil, nil
		}
	}
	if r.received < size {
		return nil, nil
	}
	full := string(r.data)
	r.clear()
	if frameTag(full) != tag {
		return nil, nil
	}
	return parseInvitation(full)
}
