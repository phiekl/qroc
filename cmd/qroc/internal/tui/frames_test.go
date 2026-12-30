// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package tui

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/skip2/go-qrcode"
	"pxy.se/go/qroc"
)

func TestFrames(t *testing.T) {
	text := "QROC-SESSION1 PRIVATE [2001:DB8::1]:9009 " + strings.Repeat("A", 2580)
	qr, err := qrcode.New(text, qrcode.Medium)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(text))
	for _, v := range []int{4, 5, 9, 10, 26, 27, qr.VersionNumber - 1} {
		t.Run(fmt.Sprintf("version %d", v), func(t *testing.T) {
			frames, err := framesFor(qroc.QR{Text: text}, v)
			if err != nil {
				t.Fatal(err)
			}
			var collected strings.Builder
			for _, frame := range frames {
				if size := len(frame.Bitmap()); size != 25+4*v {
					t.Fatalf("unexpected QR width %d", size)
				}
				header := fmt.Sprintf("QF1 %X %04d/%04d ", hash[:16], collected.Len(), len(text))
				part, ok := strings.CutPrefix(frame.Content, header)
				if !ok || part == "" {
					t.Fatal("invalid header or empty fragment")
				}
				collected.WriteString(part)
			}
			if collected.String() != text {
				t.Fatal("the frames did not reproduce the invitation")
			}
		})
	}
}
