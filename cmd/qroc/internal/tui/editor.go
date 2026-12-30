// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"pxy.se/go/qroc"
)

// EditText opens a multiline draft. Only Ctrl+S confirms a nonempty message.
func EditText(ctx context.Context, suspend func() error, draft *string) error {
	e := editor{text: []rune(*draft), size: len(*draft)}
	e.pos = len(e.text)
	if err := loop(ctx, suspend, e.draw, controls{editor: &e}); err != nil {
		return err
	}
	*draft = string(e.text)
	return nil
}

type editor struct {
	text             []rune
	pos, size        int
	width, page, top int
	notice           string
	rejected, shown  bool
	clipboard        strings.Builder
	overflow         bool
}

// reject warns that the draft lacks some of the input. More typing or a
// shortcut can arrive before the next redraw. The warning stays until the
// editor has shown it and Ctrl+S dismisses it.
func (e *editor) reject(notice string) {
	e.notice, e.rejected, e.shown = notice, true, false
}

func (e *editor) replace(from, to int, value string) {
	size := e.size - len(string(e.text[from:to])) + len(value)
	if size > qroc.MaxTextBytes || !utf8.ValidString(value) {
		e.reject("Use up to 64 KiB of UTF-8.")
		return
	}
	runes := []rune(value)
	e.text = slices.Replace(e.text, from, to, runes...)
	e.pos, e.size = from+len(runes), size
	if !e.rejected {
		e.notice = ""
	}
}

// A bracketed paste may split a UTF-8 character or contain shortcuts.
// Insert it all at once and never silently truncate a message.
func (e *editor) paste(part string, complete bool) {
	if e.clipboard.Len()+len(part) > qroc.MaxTextBytes {
		e.overflow = true
	} else if !e.overflow {
		e.clipboard.WriteString(part)
	}
	if !complete {
		return
	}
	if e.overflow {
		e.reject("Paste exceeds 64 KiB.")
	} else {
		text := strings.ReplaceAll(e.clipboard.String(), "\r\n", "\n")
		e.replace(e.pos, e.pos, strings.ReplaceAll(text, "\r", "\n"))
	}
	e.clipboard.Reset()
	e.overflow = false
}

func (e *editor) key(k string) bool {
	switch k {
	case "":
		return false
	case "\x13":
		if e.rejected {
			if e.shown {
				e.notice, e.rejected = "", false
			}
			return false
		}
		if len(e.text) == 0 {
			e.notice = "Type or paste text first."
			return false
		}
		return true
	case "\r", "\n":
		e.replace(e.pos, e.pos, "\n")
	case "left", "\x02":
		e.pos = max(0, e.pos-1)
	case "right", "\x06":
		e.pos = min(len(e.text), e.pos+1)
	case "up", "down", "pgup", "pgdn":
		e.move(k)
	case "home", "\x01", "\x15":
		start := e.pos
		for start > 0 && e.text[start-1] != '\n' {
			start--
		}
		if k == "\x15" {
			e.replace(start, e.pos, "")
		} else {
			e.pos = start
		}
	case "end", "\x05", "\x0b":
		end := e.pos
		for end < len(e.text) && e.text[end] != '\n' {
			end++
		}
		if k == "\x0b" {
			e.replace(e.pos, end, "")
		} else {
			e.pos = end
		}
	case "wordleft":
		e.pos = e.wordStart()
	case "wordright":
		e.pos = e.wordEnd()
	case "deletewordleft":
		e.replace(e.wordStart(), e.pos, "")
	case "deletewordright":
		e.replace(e.pos, e.wordEnd(), "")
	case "\x17":
		start := e.pos
		for start > 0 && unicode.IsSpace(e.text[start-1]) {
			start--
		}
		for start > 0 && !unicode.IsSpace(e.text[start-1]) {
			start--
		}
		e.replace(start, e.pos, "")
	case "\x7f", "\b":
		e.replace(max(0, e.pos-1), e.pos, "")
	case "delete", "\x04":
		e.replace(e.pos, min(len(e.text), e.pos+1), "")
	default:
		if r, n := utf8.DecodeRuneInString(k); n == len(k) && (k == "\t" || !unicode.IsControl(r)) {
			e.replace(e.pos, e.pos, k)
		}
	}
	return false
}

// inWord reports whether r is part of a word for the shortcuts with Alt. As in
// bash, a word consists of letters and digits. A mark belongs to its letter.
// Ctrl+W instead deletes everything back to a space.
func inWord(r rune) bool {
	return unicode.In(r, unicode.L, unicode.M, unicode.Nd)
}

func (e *editor) wordStart() int {
	pos := e.pos
	for pos > 0 && !inWord(e.text[pos-1]) {
		pos--
	}
	for pos > 0 && inWord(e.text[pos-1]) {
		pos--
	}
	return pos
}

func (e *editor) wordEnd() int {
	pos := e.pos
	for pos < len(e.text) && !inWord(e.text[pos]) {
		pos++
	}
	for pos < len(e.text) && inWord(e.text[pos]) {
		pos++
	}
	return pos
}

func glyphWidth(r rune) int {
	if r == '\n' || r >= ' ' && r <= '~' {
		return 1
	}
	return cells(safe(string(r)))
}

// lines records the rune at the start of each visual row. Reserve a
// row for the cursor when the text ends with a completely filled line.
func (e *editor) lines() ([]int, int) {
	starts := []int{0}
	row, col := 0, 0
	for i, r := range e.text {
		n := glyphWidth(r)
		// The cursor fits in the margin before a line break.
		if r != '\n' && col+n > e.width {
			starts = append(starts, i)
			col = 0
		}
		if i == e.pos {
			row = len(starts) - 1
		}
		col += n
		if r == '\n' {
			starts = append(starts, i+1)
			col = 0
		}
	}
	if col == e.width {
		starts = append(starts, len(e.text))
	}
	if e.pos == len(e.text) {
		row = len(starts) - 1
	}
	return starts, row
}

func (e *editor) move(k string) {
	starts, row := e.lines()
	delta := 1
	if k == "pgup" || k == "pgdn" {
		delta = e.page
	}
	if k == "up" || k == "pgup" {
		delta = -delta
	}
	target := max(0, min(len(starts)-1, row+delta))
	col := cells(safe(string(e.text[starts[row]:e.pos])))
	e.pos = starts[target]
	for e.pos < len(e.text) && e.text[e.pos] != '\n' {
		col -= glyphWidth(e.text[e.pos])
		if col < 0 || target+1 < len(starts) && e.pos+1 == starts[target+1] {
			break
		}
		e.pos++
	}
}

func (e *editor) draw(f *frame) {
	f.width, f.height = min(96, f.w-2), min(32, f.h)
	f.left, f.top = (f.w-f.width)/2, (f.h-f.height)/2
	e.width, e.page = f.width-4, f.height-8
	starts, row := e.lines()
	e.top = max(0, min(e.top, row, len(starts)-e.page), row-e.page+1)
	footer, hint := "Ctrl+S Pair   Enter New line   Ctrl+C Cancel", ""
	if cells(footer) > e.width {
		footer, hint = "Ctrl+S Pair   Ctrl+C Cancel", "Enter inserts a new line."
	}
	if e.rejected {
		footer = "Ctrl+S Dismiss   Ctrl+C Cancel"
	}
	f.panel("Send text", footer)
	f.line(2, dim, fmt.Sprintf("%d / %d bytes", e.size, qroc.MaxTextBytes))
	f.put(f.left, f.top+3, accent, "━━ Message "+strings.Repeat("━", f.width-11))
	for i := e.top; i < min(len(starts), e.top+e.page); i++ {
		start, end := starts[i], len(e.text)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		if end > start && e.text[end-1] == '\n' {
			end--
		}
		y := f.top + 4 + i - e.top
		f.put(f.left+2, y, ink, safe(string(e.text[start:end])))
		if i == row {
			x := cells(safe(string(e.text[start:e.pos])))
			cursor := " "
			if e.pos < end {
				cursor = safe(string(e.text[e.pos]))
			}
			f.put(f.left+2+x, y, "7;"+accent, cursor)
		}
	}
	if len(starts) > e.page {
		hint = fmt.Sprintf("↑↓  %d / %d", row+1, len(starts))
	}
	if e.notice != "" {
		hint, e.shown = e.notice, true
	} else if len(e.text) == 0 {
		hint = "Type or paste your message."
	}
	f.line(f.height-4, dim, hint)
}
