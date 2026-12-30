// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package send

import (
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"
	"pxy.se/go/ssh-sign/pkg/sshsig"

	"pxy.se/go/qroc/internal/protocol"
)

// seal signs the entire armored ciphertext, including its final newline.
// Only a pairing message to one computer can use the pairing namespace.
func (r Request) seal() (string, error) {
	namespace := protocol.MessageNamespace
	text := r.Text
	if r.Pair {
		if text != "" {
			return "", errors.New("pairing needs an empty text")
		}
		namespace = protocol.PairNamespace
		switch {
		case !protocol.ValidChallenge(r.Challenge):
			return "", errors.New("invalid pairing challenge")
		case r.Confirm:
			text = protocol.ConfirmationPrefix(r.Challenge) + r.Secret
		default:
			text = protocol.Introduction(r.Challenge)
		}
	} else if r.Confirm || r.Challenge != "" {
		return "", errors.New("only pairing can include a challenge or confirmation")
	}
	if text == "" {
		return "", errors.New("there is no text to send")
	}
	if !r.Pair {
		if r.Files {
			text = protocol.FilePrefix(r.Counter) + text
		} else {
			text = protocol.MessagePrefix(r.Counter) + text
		}
	}
	if r.PublicKey == "" {
		return "", errors.New("there is no public key to encrypt to")
	}
	return Seal(text, namespace, r.PublicKey, r.SigningKey)
}

// Seal encrypts one plaintext and signs the entire armored ciphertext.
func Seal(text, namespace, key string, signer ssh.Signer) (string, error) {
	encrypted, err := encrypt(text, key)
	if err != nil {
		return "", err
	}
	if signer == nil {
		return "", errors.New("missing signing key")
	}
	sig, err := sshsig.SignatureCreate(signer, namespace, strings.NewReader(encrypted))
	if err != nil {
		return "", fmt.Errorf("sign encrypted text: %w", err)
	}
	return encrypted + string(sshsig.Armor(sig)), nil
}
