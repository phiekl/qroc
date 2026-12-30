// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package qroc

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"filippo.io/age"
)

func sampleInvitation(t *testing.T) invitation {
	t.Helper()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return invitation{
		Relay: "one.example:9009", PublicKey: id.Recipient().String(),
		Code: "ABCDEFGHIJKLMNOPQRSTUVWXYZ", ConfirmCode: "ZYXWVUTSRQPONMLKJIHGFEDCBA",
		Challenge: "AAAAAAAAAAAAAAAAAAAAAAAAAA",
	}
}

func invitationQR(t *testing.T, invite invitation) QR {
	t.Helper()
	q, err := invite.qr()
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func TestInvitationQR(t *testing.T) {
	sample := sampleInvitation(t)
	for _, tt := range []struct {
		mode, relay, password, encoded string
	}{
		{"PUBLIC", "one.example:9009", "", "-"},
		{"PRIVATE", "[2001:db8::1]:1234", "", "-"},
		{"PRIVATE", "192.0.2.1:9009", "P ä!", "5020C3A421"},
		{"PRIVATE", "one.example:9009", strings.Repeat("x", 256), strings.Repeat("78", 256)},
	} {
		t.Run(tt.mode+"_"+tt.relay, func(t *testing.T) {
			i := sample
			i.Relay, i.Password, i.Private = tt.relay, tt.password, tt.mode == "PRIVATE"
			q := invitationQR(t, i)
			want := "QROC-SESSION1 " + tt.mode + " " + strings.ToUpper(tt.relay) + " " +
				i.Code + " " + i.ConfirmCode + " " + i.Challenge + " " + tt.encoded + " " + strings.ToUpper(i.PublicKey)
			if q.Verification || q.Text != want {
				t.Fatal("wrong session invitation")
			}
			var r invitationReader
			got, err := r.read(q.Text)
			if err != nil || got == nil || *got != i {
				t.Fatalf("the invitation did not round trip: %v", err)
			}
			lower := strings.Replace(q.Text, strings.ToUpper(i.PublicKey), i.PublicKey, 1)
			if got, err := r.read(lower); err != nil || got == nil || *got != i {
				t.Fatal("an all-lowercase age key should also work")
			}
		})
	}
	sample.Password = "secret"
	if _, err := sample.qr(); err == nil {
		t.Fatal("shared a password with a public relay")
	}
}

func TestInvalidInvitation(t *testing.T) {
	i := sampleInvitation(t)
	q := invitationQR(t, i)
	for _, tt := range []struct {
		name, from, to string
	}{
		{"kind", "SESSION1", "PAIR1"},
		{"mode", "PUBLIC", "UNKNOWN"},
		{"spacing", "PUBLIC ", "PUBLIC  "},
		{"port", "9009", "0"},
		{"padding", "9009", "09009"},
		{"user", "ONE.", "user@"},
		{"case", "ONE.", "one."},
		{"no port", ":9009", ""},
		{"short code", "ABC", ""},
		{"alphabet", "ABC", "123"},
		{"same room", "ZYXW", "ABCD"},
		{"challenge", i.Challenge, "A"},
		{"public password", " - ", " 5057 "},
		{"mixed case", "AGE1PQ", "age1PQ"},
		{"non-ASCII", "AGE1PQ", "ÅGE1PQ"},
		{"truncated", strings.ToUpper(i.PublicKey), "AGE1PQ1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var r invitationReader
			got, err := r.read(strings.Replace(q.Text, tt.from, tt.to, 1))
			if got != nil {
				t.Fatal("accepted an invalid invitation")
			}
			// It isn't a pairing QR if it doesn't start like one.
			if skipped := tt.name == "kind"; skipped != (err == nil) {
				t.Fatalf("unexpected error %v", err)
			}
		})
	}
	private := strings.Replace(q.Text, "PUBLIC", "PRIVATE", 1)
	for _, password := range []string{"", "5", "fF", "6a", "C0", "XY", strings.Repeat("51", 257)} {
		var r invitationReader
		if _, err := r.read(strings.Replace(private, " - ", " "+password+" ", 1)); err == nil {
			t.Fatal("accepted an invalid password")
		}
	}
}

// TestOtherVersion checks that the phone recognizes a pairing QR from another
// version, where the rest of the text can look different.
func TestOtherVersion(t *testing.T) {
	invite := sampleInvitation(t)
	session := invitationQR(t, invite).Text
	invite.Download = true
	for _, text := range []string{session, invitationQR(t, invite).Text, "QROC-FILES1 " + strings.Repeat("X", 4000)} {
		for version, older := range map[string]string{"0": "computer", "2": "phone", "9999": "phone"} {
			q := QR{Text: strings.Replace(text, "1 ", version+" ", 1)}
			frames, err := q.Frames(1000)
			if err != nil || len(frames) < 2 {
				t.Fatalf("%d frames, %v", len(frames), err)
			}
			for _, codes := range [][]string{{q.Text}, frames} {
				p, err := NewPhone()
				if err != nil {
					t.Fatal(err)
				}
				p.Resolve = func(context.Context, string, bool) ([]string, error) {
					return nil, errors.New("the phone looked up the relay")
				}
				err = p.Pair(t.Context(), func(context.Context) (string, error) {
					if len(codes) == 0 {
						return "", errors.New("the phone skipped the code")
					}
					code := codes[0]
					codes = codes[1:]
					return code, nil
				})
				if !errors.Is(err, ErrVersion) || !strings.Contains(err.Error(), "the "+older+" needs an update") {
					t.Errorf("%.20q: %v, want an error about the %s", q.Text, err, older)
				}
			}
		}
	}
	var r invitationReader
	for _, text := range []string{
		"QROC-SESSION2", "QROC-SESSION02 X", "QROC-SESSION-1 X", "QROC-SESSION X", "QROC-SESSION10000 X",
		"QROC-PAIR2 X", " QROC-SESSION2 X", "x\nQROC-SESSION2 X", "QROC1:23",
	} {
		if got, err := r.read(text); got != nil || err != nil {
			t.Errorf("did not skip %q: %v", text, err)
		}
	}
}

func TestVerificationQR(t *testing.T) {
	// The protocol document gives this example.
	const recipient = "age1pq1example"
	phone := []byte{0, 1, 128, 255}
	const want = "QROC1:646667431862219233672320497364239266607141037911778342889334"
	q := verificationQR(recipient, phone)
	if q.Text != want || !q.Verification {
		t.Fatal("wrong verification QR")
	}
	if verificationQR(recipient+"q", phone) == q || verificationQR(recipient, phone[:3]) == q {
		t.Fatal("the number did not change with the keys")
	}
	if _, err := q.Frames(len(want) - 1); err == nil {
		t.Fatal("split the verification QR")
	}
	if _, err := q.Frame(0, 1); err == nil {
		t.Fatal("encoded a verification fragment")
	}
}

func TestInvitationFrames(t *testing.T) {
	i := sampleInvitation(t)
	q := invitationQR(t, i)
	full, err := q.Frames(len(q.Text))
	if err != nil || len(full) != 1 || full[0] != q.Text {
		t.Fatal("expected one static invitation")
	}
	for _, size := range []int{48, 96, 512} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			frames, err := q.Frames(size)
			if err != nil {
				t.Fatal(err)
			}
			hash := sha256.Sum256([]byte(q.Text))
			var collected strings.Builder
			for _, frame := range frames {
				header := fmt.Sprintf("QF1 %X %04d/%04d ", hash[:16], collected.Len(), len(q.Text))
				part, ok := strings.CutPrefix(frame, header)
				if !ok || part == "" || len(frame) > size {
					t.Fatal("invalid header or frame size")
				}
				collected.WriteString(part)
			}
			if collected.String() != q.Text {
				t.Fatal("the frames did not reproduce the invitation")
			}
		})
	}
	if _, err := q.Frames(47); err == nil {
		t.Fatal("accepted a frame without a payload")
	}
	for _, bounds := range [][2]int{{0, 0}, {-1, 2}, {0, -1}, {1, math.MaxInt}, {math.MaxInt, 1}} {
		if _, err := q.Frame(bounds[0], bounds[1]); err == nil {
			t.Fatal("accepted invalid frame bounds")
		}
	}
}

func TestCollectInvitation(t *testing.T) {
	i := sampleInvitation(t)
	q := invitationQR(t, i)
	frame := func(start, end int) string {
		t.Helper()
		f, err := q.Frame(start, end-start)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	var r invitationReader
	partial := func(f string) {
		t.Helper()
		if got, err := r.read(f); got != nil || err != nil {
			t.Fatalf("expected a partial invitation: %v", err)
		}
	}
	head, tail := frame(0, 1040), frame(1040, len(q.Text))
	partial(tail)
	partial(tail)
	partial(frame(0, 720))
	if got, err := r.read(frame(640, 1111)); err != nil || got == nil || *got != i {
		t.Fatalf("failed to combine overlapping parts: %v", err)
	}
	partial(strings.Replace(head, frameTag(q.Text), strings.Repeat("A", 32), 1))
	partial(tail)
	changed := strings.Replace(head, "ONE.EXAMPLE", "TWO.EXAMPLE", 1)
	partial(changed)
	if r.data != nil {
		t.Fatal("kept an invitation with a wrong digest")
	}
	partial(head)
	partial("https://example.com")
	if r.received != 1040 {
		t.Fatal("another code discarded the fragments")
	}
	partial(changed)
	if r.data != nil {
		t.Fatal("kept conflicting fragments")
	}
	partial(tail)
	if got, err := r.read(q.Text); err != nil || got == nil || *got != i {
		t.Fatal("failed to replace a partial invitation with a static one")
	}
	partial(head)
}

func TestInvalidFrame(t *testing.T) {
	for _, part := range []string{"0000/9999 A", "0000/0000 A", "2079/2080 AB", "0000/2080 ", "0000/2080 ä", "-001/2080 A"} {
		t.Run(part, func(t *testing.T) {
			var r invitationReader
			got, err := r.read("QF1 5911C073136FFA9A100A691D086CFE78 " + part)
			if got != nil || err != nil || r.data != nil {
				t.Fatalf("did not skip an invalid frame: %v", err)
			}
		})
	}
}
