// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package send

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"filippo.io/age"
	"filippo.io/age/armor"
	"pxy.se/go/ssh-sign/pkg/sshsig"

	"pxy.se/go/qroc/internal/protocol"
)

func TestSeal(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	keys, err := protocol.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	recipient := id.Recipient().String()
	const challenge = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	const secret = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
	for _, tt := range []struct {
		name      string
		request   Request
		want      string
		namespace string
	}{
		{"scan", Request{Text: " [1]\n"}, "qroc scan v1 0\n [1]\n", "message@qroc.pxy.se"},
		{"file request", Request{Files: true, Text: "ABCDEFGHIJKLMNOPQRSTUVWXYZ -"},
			"qroc files v1 0\nABCDEFGHIJKLMNOPQRSTUVWXYZ -", "message@qroc.pxy.se"},
		{"introduce", Request{Pair: true, Challenge: challenge},
			"qroc pairing v1 " + challenge, "pair@qroc.pxy.se"},
		{"confirm", Request{Pair: true, Challenge: challenge, Confirm: true, Secret: secret},
			"qroc confirm v1 " + challenge + " " + secret, "pair@qroc.pxy.se"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			request := tt.request
			request.PublicKey, request.SigningKey = recipient, keys
			message, err := request.seal()
			if err != nil {
				t.Fatal(err)
			}
			encrypted, signed, ok := strings.Cut(message, armor.Footer+"\n")
			if !ok {
				t.Fatal("no age footer")
			}
			encrypted += armor.Footer + "\n"
			sig, err := sshsig.SignatureRead(strings.NewReader(signed))
			if err != nil {
				t.Fatal(err)
			}
			if sig.Namespace != tt.namespace || !bytes.Equal(sig.PublicKey.Marshal(), keys.PublicKey().Marshal()) {
				t.Fatal("wrong namespace or phone key")
			}
			if err := sshsig.SignatureVerify(strings.NewReader(encrypted), sig); err != nil {
				t.Fatal(err)
			}
			if err := sshsig.SignatureVerify(strings.NewReader(strings.TrimSuffix(encrypted, "\n")), sig); err == nil {
				t.Error("the signature verified without the final newline")
			}
			plain, err := age.Decrypt(armor.NewReader(strings.NewReader(encrypted)), id)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(plain)
			if err != nil || string(got) != tt.want {
				t.Errorf("decrypted %q and %v, want %q", got, err, tt.want)
			}
		})
	}
	if _, err := (Request{Text: "{}", PublicKey: recipient, SigningKey: keys, Pair: true, Challenge: challenge}).seal(); err == nil {
		t.Fatal("accepted arbitrary text for pairing")
	}
}
