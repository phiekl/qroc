// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

// Package protocol defines the messages exchanged during a QROC session.
package protocol

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"

	"filippo.io/age"
	"filippo.io/age/armor"
	"golang.org/x/crypto/ssh"
	"pxy.se/go/ssh-sign/pkg/sshsig"
)

// Code derives a croc code from the pairing secret and the zero-based
// counter encoded as eight bytes in network order.
func Code(key []byte, counter uint64) string {
	mac := hmac.New(sha256.New, key)
	mac.Write(binary.BigEndian.AppendUint64(nil, counter))
	return base64.RawStdEncoding.EncodeToString(mac.Sum(nil))
}

// Open verifies a scan or file request and reports which one it is.
func Open(received []byte, sender ssh.PublicKey, identity *age.HybridIdentity, counter uint64) (data []byte, files bool, err error) {
	encrypted, signer, err := verify(received, MessageNamespace)
	if err != nil {
		return nil, false, err
	}
	if !bytes.Equal(sender.Marshal(), signer.Marshal()) {
		return nil, false, errors.New("a different sender signed this scan")
	}
	plain, err := decrypt(encrypted, identity)
	if err != nil {
		return nil, false, err
	}
	text, ok := bytes.CutPrefix(plain, []byte(MessagePrefix(counter)))
	if !ok {
		text, ok = bytes.CutPrefix(plain, []byte(FilePrefix(counter)))
		files = ok
	}
	if !ok {
		return nil, false, errors.New("wrong scan counter")
	}
	if len(text) == 0 {
		return nil, false, errors.New("empty message")
	}
	return text, files, nil
}

// Introduce verifies the sender's reply to this QR invitation.
func Introduce(received []byte, identity *age.HybridIdentity, challenge string) (ssh.PublicKey, error) {
	sender, text, err := openPair(received, identity)
	if err != nil {
		return nil, err
	}
	if text != Introduction(challenge) {
		return nil, errors.New("wrong pairing message")
	}
	return sender, nil
}

// Confirm checks the same sender signed the challenge and session secret.
func Confirm(received []byte, identity *age.HybridIdentity, challenge string, sender ssh.PublicKey) ([]byte, error) {
	signer, text, err := openPair(received, identity)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(signer.Marshal(), sender.Marshal()) {
		return nil, errors.New("a different sender confirmed the pairing")
	}
	encoded, ok := strings.CutPrefix(text, ConfirmationPrefix(challenge))
	key, err := base64.RawStdEncoding.Strict().DecodeString(encoded)
	if !ok || len(encoded) != 43 || err != nil || len(key) != 32 {
		return nil, errors.New("wrong pairing confirmation")
	}
	return key, nil
}

func openPair(received []byte, identity *age.HybridIdentity) (ssh.PublicKey, string, error) {
	encrypted, signer, err := verify(received, PairNamespace)
	if err != nil {
		return nil, "", err
	}
	message, err := decrypt(encrypted, identity)
	if err != nil {
		return nil, "", err
	}
	return signer, string(message), nil
}

// verify checks the signature over the exact armor, including the newline
// that separates it from the signature.
func verify(received []byte, namespace string) ([]byte, ssh.PublicKey, error) {
	footer := []byte("\n" + armor.Footer + "\n")
	end := bytes.Index(received, footer)
	if !bytes.HasPrefix(received, []byte(armor.Header+"\n")) || end < 0 {
		return nil, nil, errors.New("the received text isn't a QROC message")
	}
	encrypted, signed := received[:end+len(footer)], received[end+len(footer):]
	sig, err := sshsig.SignatureRead(bytes.NewReader(signed))
	if err != nil {
		return nil, nil, fmt.Errorf("read signature: %w", err)
	}
	if sig.Namespace != namespace {
		return nil, nil, errors.New("wrong signature namespace")
	}
	if sig.PublicKey.Type() != ssh.KeyAlgoMLDSA44Ed25519 {
		return nil, nil, errors.New("the sender key must have type ssh-mldsa44-ed25519")
	}
	if err := sshsig.SignatureVerify(bytes.NewReader(encrypted), sig); err != nil {
		return nil, nil, fmt.Errorf("the signature is not valid: %w", err)
	}
	return encrypted, sig.PublicKey, nil
}

func decrypt(encrypted []byte, identity *age.HybridIdentity) ([]byte, error) {
	plain, err := age.Decrypt(armor.NewReader(bytes.NewReader(encrypted)), identity)
	if _, ok := errors.AsType[*age.NoIdentityMatchError](err); ok {
		return nil, errors.New("the text isn't encrypted to this age key")
	}
	if err != nil {
		return nil, fmt.Errorf("decrypt text: %w", err)
	}
	text, err := io.ReadAll(plain)
	if err != nil {
		return nil, fmt.Errorf("decrypt text: %w", err)
	}
	return text, nil
}

// Fingerprint identifies the file signer in an invitation or a paired session.
func Fingerprint(key ssh.PublicKey) string {
	sum := sha256.Sum256(key.Marshal())
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:])
}

// FilePrefix distinguishes a file request from arbitrary scanned bytes.
func FilePrefix(counter uint64) string { return fmt.Sprintf("qroc files v1 %d\n", counter) }

// OpenBlock verifies the expected signer before decrypting a file frame.
func OpenBlock(data []byte, fingerprint string, id *age.HybridIdentity) ([]byte, error) {
	encrypted, key, err := verify(data, FileNamespace)
	if err != nil {
		return nil, err
	}
	if Fingerprint(key) != fingerprint {
		return nil, errors.New("unexpected file signer")
	}
	return decrypt(encrypted, id)
}
