// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package send

import (
	"io"
	"strings"
	"testing"

	"filippo.io/age"
	"filippo.io/age/armor"
	"golang.org/x/crypto/ssh"

	"pxy.se/go/qroc/internal/protocol"
)

// keys has what a request needs to encrypt and sign.
type keys struct {
	identity *age.HybridIdentity
	signing  ssh.Signer
}

func newKeys(t *testing.T) keys {
	t.Helper()
	identity, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	signing, err := protocol.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	return keys{identity, signing}
}

// request returns a request that has only what is required.
func (k keys) request() Request {
	return Request{
		Relays:    []string{"192.0.2.1:9009"},
		PublicKey: k.identity.Recipient().String(), Code: "nwzZuUCX/kkpkY0riUKzRDlXQmGjXcUBY/BsZ9TkiJk",
		SigningKey: k.signing,
		Text:       "text",
	}
}

func TestPrepareKeepsValues(t *testing.T) {
	r := newKeys(t).request()
	r.Relays = []string{"192.0.2.1:9009", "[2001:db8::1]:9009"}
	r.Password, r.Code = "relay password", "nwzZuUCX/kkpkY0riUKzRDlXQmGjXcUBY/BsZ9TkiJk"
	if err := r.Prepare(); err != nil {
		t.Fatal(err)
	}
	if r.Password != "relay password" || r.Code != "nwzZuUCX/kkpkY0riUKzRDlXQmGjXcUBY/BsZ9TkiJk" {
		t.Errorf("request was changed to %+v", r)
	}
}

func TestPrepareEncrypts(t *testing.T) {
	k, other := newKeys(t), newKeys(t)
	r := k.request()
	r.Text = " text\n"
	if err := r.Prepare(); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.Text, armor.Header) {
		t.Fatalf("text = %q, want it encrypted", r.Text)
	}
	encrypted, _, _ := strings.Cut(r.Text, armor.Footer+"\n")
	encrypted += armor.Footer + "\n"
	plain, err := age.Decrypt(armor.NewReader(strings.NewReader(encrypted)), k.identity)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(plain)
	if err != nil || string(got) != "qroc scan v1 0\n text\n" {
		t.Errorf("decrypted %q and %v", got, err)
	}
	_, err = age.Decrypt(armor.NewReader(strings.NewReader(encrypted)), other.identity)
	if err == nil {
		t.Error("someone else could decrypt the text")
	}
}

// TestPrepareRejectsKeys checks that the text isn't sent if any of the keys
// can't be used, and that the error doesn't repeat the key.
func TestPrepareRejectsKeys(t *testing.T) {
	k := newKeys(t)
	valid := k.identity.Recipient().String()
	tests := []struct{ name, key string }{
		{"classic", "age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p"},
		{"cut off", valid[:len(valid)-1]},
		{"two keys", valid + "\n" + valid},
		{"private", k.identity.String()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := k.request()
			r.PublicKey = tt.key
			err := r.Prepare()
			if err == nil {
				t.Fatal("the key was accepted")
			}
			if want := "a public key is not a valid post-quantum age key"; err.Error() != want {
				t.Errorf("error = %q, want %q", err, want)
			}
		})
	}
}

func TestPrepareErrors(t *testing.T) {
	k := newKeys(t)
	tests := []struct {
		name   string
		change func(*Request)
		want   string
	}{
		{"unexpected secret", func(r *Request) { r.Secret = "secret" }, "only confirmation"},
		{"no relay", func(r *Request) { r.Relays = nil }, "relay addresses"},
		{"empty relay", func(r *Request) { r.Relays = []string{""} }, "check relay address"},
		{"host name", func(r *Request) { r.Relays = []string{"relay.example:9009"} }, "check relay address"},
		{"three relays", func(r *Request) { r.Relays = []string{"a", "b", "c"} }, "relay addresses"},
		{"no text", func(r *Request) { r.Text = "" }, "no text"},
		{"confirmation as data", func(r *Request) { r.Confirm = true }, "only pairing"},
		{"no introduction challenge", func(r *Request) { r.Text = ""; r.Code = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"; r.Pair = true }, "invalid pairing challenge"},
		{"no confirmation challenge", func(r *Request) {
			r.Text = ""
			r.Code = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
			r.Pair = true
			r.Confirm = true
			r.Secret = strings.Repeat("A", 43)
		}, "invalid pairing challenge"},
		{"bad challenge", func(r *Request) {
			r.Text = ""
			r.Code = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
			r.Pair = true
			r.Challenge = "bad"
		}, "invalid pairing challenge"},
		{"pair with text", func(r *Request) { r.Code = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"; r.Pair = true }, "pairing needs"},
		{"missing signing key", func(r *Request) { r.SigningKey = nil }, "missing signing key"},
		{"no public key", func(r *Request) { r.PublicKey = "" }, "no public key"},
		{"short code", func(r *Request) { r.Code = "12345" }, "check code"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := k.request()
			tt.change(&r)
			err := r.Prepare()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want one with %q", err, tt.want)
			}
		})
	}
}
