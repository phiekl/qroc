// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package tui

import (
	"fmt"
	"strings"

	"github.com/skip2/go-qrcode"
	"pxy.se/go/qroc"
)

// ShowQR displays the verification QR, or the pairing QR as smaller codes
// in turn when the full invitation does not fit.
func (t *Task) ShowQR(qr qroc.QR) error {
	code, err := qrcode.New(qr.Text, qrcode.Medium)
	if err != nil {
		return fmt.Errorf("encode QR: %w", err)
	}
	if qr.Verification {
		return t.verification(code)
	}
	full := strings.Split(strings.TrimSuffix(code.ToSmallString(false), "\n"), "\n")
	var frames [][]string
	var version, index int
	return t.show(func(f *frame) {
		if cells(full[0]) <= f.w && len(full) <= f.h {
			f.invitation(full, "Keep this code private.     N New session   Q Quit")
			return
		}
		// QR version v has 17 + 4v modules plus four quiet modules on
		// each side. Each terminal row holds two modules. Reserve one
		// row for progress and use at least version 4 (41 by 21).
		v := (min(f.w, 2*(f.h-1)) - 25) / 4
		if v < 4 {
			f.panel("Pair phone", "N New session   Q Quit")
			f.center(f.h/2-1, accent, "Resize to show the pairing QR")
			f.center(f.h/2+1, ink, fmt.Sprintf("Need 41 × 22   Now %d × %d", f.w, f.h))
			return
		}
		if version != v {
			codes, err := framesFor(qr, v)
			if err != nil {
				f.panel("Pair phone", "N New session   Q Quit")
				f.line(3, ink, safe(err.Error()))
				return
			}
			frames = make([][]string, len(codes))
			for i, c := range codes {
				frames[i] = strings.Split(strings.TrimSuffix(c.ToSmallString(false), "\n"), "\n")
			}
			version, index = v, 0
		}
		f.animated = true
		footer := fmt.Sprintf("Frame %02d/%02d   Keep private   N New   Q Quit", index+1, len(frames))
		if f.w < cells(footer) {
			footer = fmt.Sprintf("Frame %02d/%02d  Keep private  N New  Q Quit", index+1, len(frames))
		} else if title := "Scan the pairing QR   /   " + footer; f.h == len(frames[index])+1 && cells(title) <= f.w {
			// There is no row for the title above the code.
			footer = title
		}
		f.invitation(frames[index], footer)
		index = (index + 1) % len(frames)
	})
}

func (f *frame) invitation(qr []string, footer string) {
	top := (f.h - len(qr)) / 2
	if top > 0 {
		f.center(top-1, accent, "QROC   /   Scan the pairing QR")
	}
	for i, row := range qr {
		f.center(top+i, qrStyle, row)
	}
	if f.h > len(qr) {
		f.center(top+len(qr), ink, footer)
	}
}

func (t *Task) verification(code *qrcode.QRCode) error {
	qr := strings.Split(strings.TrimSuffix(code.ToSmallString(false), "\n"), "\n")
	return t.show(func(f *frame) {
		// At minimum height the shortcuts share the title row.
		top := max(1, (f.h-len(qr)-2)/2)
		if f.h == len(qr)+3 {
			f.center(0, accent, "Scan the verification QR  N New  Q Quit")
		} else {
			f.center(0, accent, "QROC   /   Scan the verification QR")
			f.center(f.h-1, ink, "N New session   Q Quit")
		}
		if w, h := cells(qr[0]), len(qr)+3; f.w < w || f.h < h {
			f.center(f.h/2-1, accent, "Resize to show the verification QR")
			f.center(f.h/2+1, ink, fmt.Sprintf("Need %d × %d   Now %d × %d", w, h, f.w, f.h))
			return
		}
		for i, row := range qr {
			f.center(top+i, qrStyle, row)
		}
		f.center(top+len(qr), accent, "Your phone checks both keys")
		f.center(top+len(qr)+1, ink, "and signs the confirmation.")
	})
}

// framesFor splits the ASCII invitation into equal-sized QR symbols. Byte
// offsets let the phone combine frames even after the terminal resizes.
func framesFor(qr qroc.QR, version int) ([]*qrcode.QRCode, error) {
	text := qr.Text
	var frames []*qrcode.QRCode
	for start := 0; start < len(text); {
		// The relay may contain brackets or underscores. Ask the encoder
		// how much fits instead of assuming QR alphanumeric mode.
		encode := func(end int) (*qrcode.QRCode, error) {
			frame, err := qr.Frame(start, end-start)
			if err != nil {
				return nil, err
			}
			return qrcode.NewWithForcedVersion(frame, version, qrcode.Medium)
		}
		end := start + 1
		best, err := encode(end)
		if err != nil {
			return nil, fmt.Errorf("encode pairing frame: %w", err)
		}
		for high := len(text); end < high; {
			mid := (end + high + 1) / 2
			if qr, err := encode(mid); err == nil {
				best, end = qr, mid
			} else {
				high = mid - 1
			}
		}
		frames = append(frames, best)
		start = end
	}
	return frames, nil
}
