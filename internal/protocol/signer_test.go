// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package protocol

import (
	"crypto/rand"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestPhoneKey(t *testing.T) {
	signer, err := GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	public := signer.PublicKey()
	if public.Type() != ssh.KeyAlgoMLDSA44Ed25519 {
		t.Fatal("unexpected key type")
	}
	message := []byte("test")
	signature, err := signer.Sign(rand.Reader, message)
	if err != nil {
		t.Fatal(err)
	}
	if err := public.Verify(message, signature); err != nil {
		t.Fatal(err)
	}
	if err := public.Verify([]byte("other"), signature); err == nil {
		t.Fatal("the signature verified for a different message")
	}
}
