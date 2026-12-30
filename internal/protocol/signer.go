// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package protocol

import (
	"fmt"

	"golang.org/x/crypto/ssh"
)

// GenerateSigner makes a fresh SSH signer without an agent.
func GenerateSigner() (ssh.Signer, error) {
	private, err := ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA44Ed25519)
	if err != nil {
		return nil, fmt.Errorf("generate signing key: %w", err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		return nil, fmt.Errorf("load signing key: %w", err)
	}
	return signer, nil
}
