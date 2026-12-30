// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package send

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"filippo.io/age"
	"filippo.io/age/armor"
)

// encrypt seals the text for the one computer in the session.
func encrypt(text, key string) (string, error) {
	recipient, err := age.ParseHybridRecipient(key)
	if err != nil {
		return "", errors.New("a public key is not a valid post-quantum age key")
	}
	var b strings.Builder
	armored := armor.NewWriter(&b)
	w, err := age.Encrypt(armored, recipient)
	if err != nil {
		return "", fmt.Errorf("start encryption: %w", err)
	}
	if _, err := io.WriteString(w, text); err != nil {
		return "", fmt.Errorf("encrypt text: %w", err)
	}
	if err := w.Close(); err != nil {
		return "", fmt.Errorf("finish encryption: %w", err)
	}
	if err := armored.Close(); err != nil {
		return "", fmt.Errorf("finish armor: %w", err)
	}
	return b.String(), nil
}
