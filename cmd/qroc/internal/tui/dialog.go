// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"pxy.se/go/qroc"
	"pxy.se/go/qroc/cmd/qroc/internal/pretty"
	"pxy.se/go/qroc/cmd/qroc/internal/receive"
	"pxy.se/go/qroc/cmd/qroc/internal/sandbox"
	"pxy.se/go/qroc/cmd/qroc/internal/scanfile"
)

const ended = "Session ended"

// Failed offers a fresh session after a connection or verification error.
func Failed(ctx context.Context, suspend func() error, title, hint, message string) error {
	return loop(ctx, suspend, failureView(title, hint, message, nil), controls{enter: ErrRestart})
}

// SendingText waits for the phone to acknowledge the message.
func (t *Task) SendingText() error {
	return t.show(func(f *frame) {
		f.panel("Sending text", "N New session   Q Quit")
		f.line(3, ink, "Waiting for the phone…")
	})
}

// Sent shows the completed transfer. A zero file count means text.
func Sent(ctx context.Context, suspend func() error, count int) error {
	summary := "1 file saved on phone"
	if count == 0 {
		summary = "Text received on phone"
	} else if count != 1 {
		summary = fmt.Sprintf("%d files saved on phone", count)
	}
	return loop(ctx, suspend, func(f *frame) {
		f.panel("Transfer complete", "Enter/Q Quit   N New session")
		f.line(3, accent, summary)
		f.line(6, accent, strings.Repeat("█", f.width-4))
		f.line(7, ink, "100%")
	}, controls{enter: ErrQuit})
}

func failureView(title, hint, message string, back func()) draw {
	details := false
	offset := 0
	return func(f *frame) {
		footer := "Enter Retry  Q Quit"
		body := message
		if back != nil {
			footer = "D Back  N New session  Q Quit"
		} else if details {
			footer = "Enter Retry  D Back  Q Quit"
		} else if title != "" {
			footer = "Enter Retry  D Details  Q Quit"
			body = hint
		}
		f.panel(ended, footer)
		top := 3
		if title != "" {
			f.line(top, accent, safe(title))
			top += 2
		}
		lines := wrapWords(safe(body), f.width-4)
		end := f.height - 3
		if len(lines) > end-top {
			end--
			f.line(end, dim, "↑↓ Scroll")
		}
		page := end - top
		offset = min(offset, max(0, len(lines)-page))
		for i, line := range lines[offset:min(offset+page, len(lines))] {
			f.line(top+i, ink, line)
		}
		f.key = func(k string) {
			switch k {
			case "d", "D":
				if back != nil {
					back()
				} else if title != "" {
					details = !details
					offset = 0
				}
			case "up", "k":
				offset = max(0, offset-1)
			case "down", "j":
				offset++
			}
		}
	}
}

// wrapWords only splits a word when it would not fit on a line by itself.
func wrapWords(text string, limit int) []string {
	var lines []string
	line := ""
	for word := range strings.FieldsSeq(text) {
		if line != "" {
			if cells(line)+1+cells(word) <= limit {
				line += " " + word
				continue
			}
			lines = append(lines, line)
		}
		parts := wrap(word, limit)
		lines = append(lines, parts[:len(parts)-1]...)
		line = parts[len(parts)-1]
	}
	return append(lines, line)
}

// Session starts the waiting screen after the phone confirms the pairing.
func (t *Task) Session(relay string, dir *os.File) error {
	t.receiving = true
	return t.post(func() draw {
		t.history = history{relay: safe(relay), dir: dir}
		return t.history.draw
	})
}

// Scan formats a verified message before adding it to this session.
func (t *Task) Scan(text []byte, received time.Time) error {
	if len(text) == 0 {
		return errors.New("empty scan")
	}
	kind, display := pretty.Scan(text)
	return t.post(func() draw {
		t.history.add(scan{kind: kind, received: received, display: display, original: text})
		return t.history.draw
	})
}

// fail leaves the scans on the screen and says why no more can arrive.
func (t *Task) fail(err error) error {
	return t.post(func() draw {
		t.history.notice, t.history.path = "", ""
		if errors.Is(err, qroc.ErrPeerClosed) {
			t.history.failure = "The phone ended the session. No more transfers will arrive."
		} else if errors.Is(err, qroc.ErrConnectionLost) {
			t.history.failure = "Connection lost. No more transfers will arrive."
		} else if failure, ok := errors.AsType[*receive.Failure](err); ok {
			t.history.failure, t.history.detail = failure.Title, failure.Detail
		} else {
			t.history.failure = pretty.Error(err)
		}
		return t.history.draw
	})
}

type scan struct {
	kind     string
	received time.Time
	display  string
	original []byte
	file     string // Its name in the session directory, once it's saved.
}

func (s scan) size() int { return len(s.original) + len(s.display) }

type history struct {
	dir                     *os.File
	notice, failure, detail string
	path                    string // Shown after the notice.
	overlay                 draw
	relay                   string
	scans                   []scan
	total                   uint64
	size                    int
	index                   int
	text                    string // What lines has.
	lines                   []string
	width, offset, page     int
}

func (h *history) add(s scan) {
	// Follow new arrivals unless the reader has gone back in history.
	follow := h.index >= len(h.scans)-1
	h.total++
	h.scans = append(h.scans, s)
	h.size += s.size()
	// Keep at least the last scan even if its formatted text is large.
	for len(h.scans) > 1 && (len(h.scans) > 1000 || h.size > 8<<20) {
		h.size -= h.scans[0].size()
		h.scans[0] = scan{}
		h.scans = h.scans[1:]
		h.index--
	}
	if follow {
		h.selectScan(len(h.scans) - 1)
	} else if h.index < 0 {
		h.selectScan(0)
	}
}

// The position just past the last scan is the waiting screen.
func (h *history) selectScan(index int) {
	h.index = index
	h.notice, h.path = "", ""
	h.lines, h.offset = nil, 0
}

// contents looks up a received file each time, as the user may have moved or
// deleted it or the directory.
func (h *history) contents(s scan) string {
	if s.kind != "file" {
		return s.display
	}
	if !scanfile.Exists(h.dir, s.file) {
		return s.display + "\nNo longer in the session directory: " + safe(s.file)
	}
	return s.display + "\nSaved " + safe(filepath.Join(scanfile.Path(h.dir), s.file))
}

// message wraps the notice, or why the session ended, to at most limit lines.
func (h *history) message(width, limit int) []string {
	text := safe(cmp.Or(h.notice, h.failure))
	if text == "" {
		return nil
	}
	lines := wrapWords(text, width)
	if h.path != "" {
		// Show the path exactly as it is, unlike the words before it.
		text += " " + safe(h.path)
		// Keep the filename together when it fits on its own line.
		if i := strings.LastIndexByte(text, '/') + 1; cells(text) > width &&
			cells(text[:i]) <= width && cells(text[i:]) <= width {
			text = text[:i] + "\n" + text[i:]
		}
		lines = wrap(text, width)
	}
	if len(lines) > limit {
		lines = lines[:limit]
		lines[limit-1] = "Resize for the full message"
	}
	return lines
}

func (h *history) draw(f *frame) {
	if h.overlay != nil {
		h.overlay(f)
		return
	}
	title, status := "Session", fmt.Sprintf("Paired   /   %d received", h.total)
	if h.failure != "" {
		title, status = ended, fmt.Sprintf("%d received", h.total)
	}
	if uint64(len(h.scans)) < h.total {
		status = fmt.Sprintf("%d received / %d in history", h.total, len(h.scans))
	}
	waiting := h.index == len(h.scans)
	var message []string
	if waiting {
		// Make the panel taller when a long message needs more rows.
		message = h.message(f.width-4, f.h-10)
		f.height = max(f.height, len(message)+10)
		f.top = (f.h - f.height) / 2
		if f.h >= f.height+5 {
			f.top += 2
			f.logo()
		}
		footer := "N New session   Q Quit"
		if h.index > 0 {
			footer = "← History   A Save all   N New   Q Quit"
			if cells(footer) > f.width-4 {
				footer = "← History   N New   Q Quit"
			}
		}
		f.panel(title, footer)
	} else {
		f.width, f.height = min(112, f.w-2), f.h
		f.left, f.top = (f.w-f.width)/2, 0
		f.header(title)
	}
	f.key = h.key
	if h.detail != "" {
		status = clip(status, f.width-4-cells("   D Details")) + "   D Details"
	}
	f.line(2, accent, status)
	compact := !waiting && f.h < 16
	if !compact {
		f.line(3, ink, h.relay)
	}
	security := "age + SSHSIG"
	if !sandbox.Available() {
		security += "   /   No Landlock"
	}
	if compact {
		f.line(3, dim, security)
	} else {
		f.line(4, dim, security)
	}
	if waiting {
		for i, line := range message {
			f.line(6+i, ink, line)
		}
		if message == nil {
			f.center(f.top+max(6, f.height/2), accent, "Waiting for a scan or files")
		}
		return
	}

	s := h.scans[h.index]
	number := h.total - uint64(len(h.scans)-1-h.index)
	top := 7
	if compact {
		top = 5
	}
	label := "Scan"
	if s.kind == "file" {
		label = "File"
	}
	f.line(top-1, ink, fmt.Sprintf("%s %d  %s", label, number, s.received.Format("2006-01-02 15:04:05")))

	// Reserve the shortcuts before measuring the scrollable area.
	footer := "←→ Items  ↑↓ Scroll  S Save  A Save all  Space Hide  N New session  Q Quit"
	end := f.height - 1
	if f.width < cells(footer)+4 {
		f.line(end, ink, "S Save A Save all N New Q Quit")
		end--
		footer = "←→ Items ↑↓ Scroll Space Hide"
	}
	f.line(end, ink, footer)
	// Keep at least one row of data even at the minimum size.
	lines := h.message(f.width-4, end-top-3)
	end -= len(lines)
	for i, line := range lines {
		f.line(end+i, accent, line)
	}
	h.page = end - top - 2
	if text := h.contents(s); h.lines == nil || h.width != f.width-4 || h.text != text {
		h.width, h.text = f.width-4, text
		h.lines = wrap(text, h.width)
	}
	h.offset = min(h.offset, max(0, len(h.lines)-h.page))
	header := "━━ Verified " + s.kind + " "
	if len(h.lines) > h.page {
		header += fmt.Sprintf(" ↑↓ %d/%d ", h.offset+h.page, len(h.lines))
	}
	header = clip(header, f.width-2)
	f.put(f.left, top, accent, header+strings.Repeat("━", f.width-cells(header)))
	visible := h.lines[h.offset:min(h.offset+h.page, len(h.lines))]
	for i, line := range visible {
		f.put(f.left+2, top+1+i, "", line)
	}
	f.put(f.left, top+1+len(visible), accent, strings.Repeat("━", f.width))
}

func (h *history) key(k string) {
	if (k == "d" || k == "D") && h.detail != "" {
		h.overlay = failureView(h.failure, "", h.detail, func() { h.overlay = nil })
		return
	}
	if k == "left" && h.index > 0 {
		h.selectScan(h.index - 1)
		return
	}
	if (k == "a" || k == "A") && len(h.scans) > 0 {
		h.save(h.scans)
		return
	}
	if h.index == len(h.scans) {
		return
	}
	switch k {
	case "s", "S":
		h.save(h.scans[h.index : h.index+1])
	case "right":
		if h.index+1 < len(h.scans) {
			h.selectScan(h.index + 1)
		}
	case " ":
		h.selectScan(len(h.scans))
	default:
		h.offset = scroll(k, h.offset, h.page, len(h.lines))
	}
}

func scroll(key string, offset, page, lines int) int {
	switch key {
	case "down", "j":
		offset++
	case "up", "k":
		offset--
	case "pgdn":
		offset += page
	case "pgup":
		offset -= page
	case "home", "g":
		offset = 0
	case "end", "G":
		offset = lines
	}
	return max(0, min(offset, lines-page))
}

func (h *history) save(scans []scan) {
	h.path = ""
	if h.dir == nil {
		h.notice = "Cannot save without a temporary directory"
		return
	}
	saved := 0
	var gone []string
	for i := range scans {
		s := &scans[i]
		// The user may have deleted or moved the file since then.
		if s.file == "" || !scanfile.Exists(h.dir, s.file) {
			if s.kind == "file" {
				gone = append(gone, s.file)
				continue
			}
			path, err := scanfile.Write(h.dir, s.received, s.original)
			if err != nil {
				h.notice = fmt.Sprintf("Saved %d/%d. %v", saved, len(scans), err)
				return
			}
			s.file = filepath.Base(path)
		}
		saved++
	}
	h.notice = ""
	if len(gone) > 0 {
		h.notice = "No longer in the session directory: " + strings.Join(gone, ", ") + ". "
	}
	if saved == 0 {
		return
	}
	dir := scanfile.Path(h.dir)
	switch {
	case len(scans) == 1:
		h.notice, h.path = "Saved", filepath.Join(dir, scans[0].file)
	case saved == 1:
		h.notice, h.path = h.notice+"Saved 1 item in", dir
	default:
		h.notice, h.path = h.notice+fmt.Sprintf("Saved %d items in", saved), dir
	}
}

// Saved adds a completed file to the same history as scans.
func (t *Task) Saved(path string, size int64) error {
	return t.post(func() draw {
		t.history.add(scan{kind: "file", received: time.Now(), file: filepath.Base(path), display: pretty.Bytes(size)})
		return t.history.draw
	})
}

// Progress shows the current file while keeping the session controls available.
func (t *Task) Progress(stage, name string, index, count int, done, size int64) error {
	return t.show(func(f *frame) {
		f.panel(stage, "N New session   Q Quit")
		f.line(3, accent, fmt.Sprintf("File %d / %d", index+1, count))
		f.line(4, ink, safe(name))
		label := pretty.Bytes(done)
		if size > 0 {
			fraction := min(1, float64(done)/float64(size))
			// Reading the last bytes does not confirm that the phone saved them.
			if stage == "Sending" {
				fraction = min(fraction, 0.99)
			}
			width := f.width - 4
			filled := int(float64(width) * fraction)
			f.line(6, accent, strings.Repeat("█", filled)+strings.Repeat("░", width-filled))
			label = fmt.Sprintf("%.0f%%   %d / %s", fraction*100, done, pretty.Bytes(size))
		}
		f.line(7, ink, label)
	})
}
