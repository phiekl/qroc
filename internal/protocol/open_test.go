// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package protocol

import (
	"bytes"
	"crypto/ed25519"
	"strings"
	"testing"

	"filippo.io/age"
	"filippo.io/age/armor"
	"golang.org/x/crypto/ssh"
	"pxy.se/go/ssh-sign/pkg/sshsig"
)

// sealed returns a text that is encrypted and signed as the app does it.
func sealed(t *testing.T, text string, to age.Recipient, key ssh.Signer, ns string) string {
	t.Helper()
	var b bytes.Buffer
	armored := armor.NewWriter(&b)
	w, err := age.Encrypt(armored, to)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := armored.Close(); err != nil {
		t.Fatal(err)
	}
	sig, err := sshsig.SignatureCreate(key, ns, bytes.NewReader(b.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	return b.String() + string(sshsig.Armor(sig))
}

func phoneSigner(t *testing.T) ssh.Signer {
	t.Helper()
	key, err := ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA44Ed25519)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func TestOpen(t *testing.T) {
	identity, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	other, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	phone, second := phoneSigner(t), phoneSigner(t)
	classic, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)))
	if err != nil {
		t.Fatal(err)
	}
	trusted := phone.PublicKey()
	to := identity.Recipient()
	const ns = "message@qroc.pxy.se"
	good := sealed(t, "qroc scan v1 0\ntext", to, phone, ns)
	if _, _, err := Open([]byte(good), trusted, identity, 1); err == nil {
		t.Fatal("accepted a previous scan in the next room")
	}
	footer := armor.Footer + "\n"
	unsigned, sig, _ := strings.Cut(good, footer)
	pair := sealed(t, "qroc pairing v1 ABCDEFGHIJKLMNOPQRSTUVWXYZ", to, phone, "pair@qroc.pxy.se")
	changed := strings.Replace(good, "\n", "\n ", 1)
	tests := []struct {
		name, received string
		key            ssh.PublicKey
		identity       *age.HybridIdentity
		want           string
	}{
		{"session phone", good, trusted, identity, ""},
		{"empty payload", sealed(t, "qroc scan v1 0\n", to, phone, ns), trusted, identity, "empty message"},
		{"different signer", good, second.PublicKey(), identity, "different sender"},
		{"unknown before decryption", good, second.PublicKey(), other, "different sender"},
		{"other recipient", good, trusted, other, "isn't encrypted to"},
		{"changed text", changed, trusted, identity, "signature is not valid"},
		{"verify before decryption", changed, trusted, other, "signature is not valid"},
		{"not signed", unsigned + footer, trusted, identity, "read signature"},
		{"two signatures", good + sig, trusted, identity, "read signature"},
		{"trailing data", good + "junk", trusted, identity, "read signature"},
		{"pairing as data", pair, trusted, identity, "wrong signature namespace"},
		{"file namespace", sealed(t, "qroc scan v1 0\ntext", to, phone, "files@qroc.pxy.se"), trusted, identity, "wrong signature namespace"},
		{"classic key", sealed(t, "text", to, classic, ns),
			classic.PublicKey(), identity, "must have type"},
		{"text before it", "text\n" + good, trusted, identity, "isn't a QROC message"},
		{"not encrypted", "text", trusted, identity, "isn't a QROC message"},
		{"empty", "", trusted, identity, "isn't a QROC message"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, _, err := Open([]byte(tt.received), tt.key, tt.identity, 0)
			if tt.want == "" {
				if string(text) != "text" || err != nil {
					t.Errorf("Open() = %q, %v", text, err)
				}
			} else if text != nil || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Open() = %q, %v, want an error with %q", text, err, tt.want)
			}
		})
	}
}

func TestIntroduce(t *testing.T) {
	identity, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	other, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	phone := phoneSigner(t)
	const challenge = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	const ns, message = "pair@qroc.pxy.se", "qroc pairing v1 " + challenge
	to := identity.Recipient()
	good := sealed(t, message, to, phone, ns)
	got, err := Introduce([]byte(good), identity, challenge)
	if err != nil || !bytes.Equal(got.Marshal(), phone.PublicKey().Marshal()) {
		t.Fatalf("wrong phone or error: %v", err)
	}

	for _, tt := range []struct {
		name, input, want string
	}{
		{"transfer", sealed(t, message, to, phone, "message@qroc.pxy.se"), "wrong signature namespace"},
		{"changed text", strings.Replace(good, "\n", "\n ", 1), "signature is not valid"},
		{"no challenge", sealed(t, "qroc pairing v1", to, phone, ns), "wrong pairing message"},
		{"different content", sealed(t, "{}", to, phone, ns), "wrong pairing message"},
		{"other recipient", sealed(t, message, other.Recipient(), phone, ns), "isn't encrypted to"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			key, err := Introduce([]byte(tt.input), identity, challenge)
			if key != nil || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Introduce returned %v, want no key and an error with %q", err, tt.want)
			}
		})
	}
}

func TestQRConfirmation(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	phone := phoneSigner(t)
	const challenge = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	message := func(text string, signer ssh.Signer) []byte {
		return []byte(sealed(t, text, id.Recipient(), signer, "pair@qroc.pxy.se"))
	}
	first := message("qroc pairing v1 "+challenge, phone)
	key, err := Introduce(first, id, challenge)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Introduce(first, id, "other"); err == nil {
		t.Fatal("accepted a different invitation")
	}
	const confirm = "qroc confirm v1 " + challenge + " AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
	sessionKey, err := Confirm(message(confirm, phone), id, challenge, key)
	if err != nil {
		t.Fatal(err)
	}
	for count, want := range map[uint64]string{
		0:       "nwzZuUCX/kkpkY0riUKzRDlXQmGjXcUBY/BsZ9TkiJk",
		1:       "xDLgWcN47vf+LxGBpAUINvUeCFb9dJN76BeE+g76ehw",
		1 << 32: "OOgOUuACzQhcuUWDu199KEMwhUbdN7ba8F2yWoWEHhQ",
	} {
		if Code(sessionKey, count) != want {
			t.Errorf("wrong code at %d", count)
		}
	}
	for _, tt := range []struct {
		name  string
		reply []byte
	}{
		{"introduction", first},
		{"short secret", message(confirm[:len(confirm)-1], phone)},
		{"other phone", message(confirm, phoneSigner(t))},
		{"other invitation", message("qroc confirm v1 other", phone)},
		{"manual", message("qroc pairing v1", phone)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Confirm(tt.reply, id, challenge, key); err == nil {
				t.Fatal("accepted invalid confirmation")
			}
		})
	}
}
