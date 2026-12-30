// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package tui

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"pxy.se/go/qroc/cmd/qroc/internal/pretty"
)

const (
	accent  = "1;38;5;215"
	ink     = "38;5;223"
	dim     = "38;5;137"
	qrStyle = "97;40"
)

type frame struct {
	strings.Builder
	w, h                     int
	left, top, width, height int
	key                      func(string)
	animated                 bool
}

func newFrame(w, h int) *frame {
	f := &frame{w: w, h: h, width: min(72, w-2), height: min(19, h)}
	f.left = (w - f.width) / 2
	f.top = (h - f.height) / 2
	return f
}

// wide covers what EastAsianWidth.txt lists as wide or fullwidth. It joins
// nearby ranges and takes in whole blocks of symbols, as terminals disagree
// on some of them. A symbol that is narrower than this only makes a line
// wrap early. One that is wider would run into the next row and be drawn over.
var wide = &unicode.RangeTable{
	R16: []unicode.Range16{
		{0x1100, 0x115f, 1}, // Hangul
		{0x231a, 0x231b, 1},
		{0x2329, 0x232a, 1},
		{0x23e9, 0x23f3, 1},
		{0x25fd, 0x25fe, 1},
		{0x2600, 0x27bf, 1}, // Symbols and dingbats
		{0x2b1b, 0x2b1c, 1},
		{0x2b50, 0x2b55, 1},
		{0x2e80, 0xa4cf, 1}, // Chinese, Japanese and Yi
		{0xa960, 0xa97f, 1},
		{0xac00, 0xd7a3, 1}, // Hangul
		{0xf900, 0xfaff, 1},
		{0xfe10, 0xfe1f, 1},
		{0xfe30, 0xfe6f, 1},
		{0xff00, 0xff60, 1},
		{0xffe0, 0xffe6, 1},
	},
	R32: []unicode.Range32{
		{0x16fe0, 0x18dff, 1}, // Tangut and Khitan
		{0x1aff0, 0x1b2ff, 1},
		{0x1d300, 0x1d37f, 1},
		{0x1f000, 0x1faff, 1}, // Emoji
		{0x20000, 0x3fffd, 1}, // Chinese
	},
}

// width counts terminal cells. Combining marks take no extra space.
func width(r rune) int {
	switch {
	case unicode.Is(unicode.Mn, r):
		return 0
	case unicode.Is(wide, r):
		return 2
	}
	return 1
}

func cells(s string) int {
	n := 0
	for _, r := range s {
		n += width(r)
	}
	return n
}

func clip(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	if cells(s) <= maxWidth {
		return s
	}
	for i, r := range s {
		maxWidth -= width(r)
		if maxWidth < 1 {
			return s[:i] + "…"
		}
	}
	return s
}

func (f *frame) put(x, y int, style, text string) {
	if x < 0 || y < 0 || x >= f.w || y >= f.h {
		return
	}
	fmt.Fprintf(&f.Builder, "\x1b[%d;%dH", y+1, x+1)
	if style != "" {
		fmt.Fprintf(&f.Builder, "\x1b[%sm%s\x1b[0m", style, text)
	} else {
		f.WriteString(text)
	}
}

func (f *frame) center(y int, style, text string) {
	text = clip(text, f.w)
	f.put((f.w-cells(text))/2, y, style, text)
}

func (f *frame) line(row int, style, text string) {
	f.put(f.left+2, f.top+row, style, clip(text, f.width-4))
}

func (f *frame) logo() {
	for i, row := range []string{
		"▄▀▀▀▄  █▀▀▀▄  ▄▀▀▀▄  ▄▀▀▀▀",
		"█   █  █▄▄▄▀  █   █  █    ",
		"▀▄▄▀▄  █  ▀▄  ▀▄▄▄▀  ▀▄▄▄▄",
	} {
		f.center(f.top-4+i, accent, row)
	}
}

func (f *frame) header(title string) {
	f.line(0, accent, "▞ QROC")
	f.put(f.left+10, f.top, ink, clip(" /  "+title, f.width-12))
	f.put(f.left, f.top+1, dim, strings.Repeat("─", f.width))
}

func (f *frame) panel(title, footer string) {
	f.header(title)
	f.put(f.left, f.top+f.height-3, dim, strings.Repeat("─", f.width))
	f.line(f.height-2, ink, footer)
}

// wrap keeps the colours that pretty.JSON assigned across line breaks.
// Only the formatter can supply escape sequences here.
func wrap(text string, limit int) []string {
	var lines []string
	var b strings.Builder
	col := 0
	sgr := ""
	for len(text) > 0 {
		if rest, ok := strings.CutPrefix(text, "\x1b["); ok {
			code, tail, _ := strings.Cut(rest, "m")
			sgr = "\x1b[" + code + "m"
			b.WriteString(sgr)
			if code == "0" {
				sgr = ""
			}
			text = tail
			continue
		}
		r, n := utf8.DecodeRuneInString(text)
		text = text[n:]
		if r == '\n' || col+width(r) > limit {
			if sgr != "" {
				b.WriteString("\x1b[0m")
			}
			lines = append(lines, b.String())
			b.Reset()
			b.WriteString(sgr)
			col = 0
			if r == '\n' {
				continue
			}
		}
		b.WriteRune(r)
		col += width(r)
	}
	return append(lines, b.String())
}

func safe(s string) string { return pretty.Escape(s) }
