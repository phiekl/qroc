// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"pxy.se/go/qroc"
	"pxy.se/go/qroc/cmd/qroc/internal/pretty"
)

func TestVerification(t *testing.T) {
	number := strings.Repeat("1234567890", 6)
	task := Task{ctx: t.Context(), updates: make(chan update, 1)}
	if err := task.ShowQR(qroc.QR{Text: "QROC1:" + number + ":ABCDEFGHIJKLMNOPQRSTUVWXYZ", Verification: true}); err != nil {
		t.Fatal(err)
	}
	draw := (<-task.updates)()
	for _, tt := range []struct {
		name string
		w, h int
		qr   bool
	}{
		{"normal", 80, 24, true},
		{"minimum", 41, 24, true},
		{"narrow", 50, 40, true},
		{"too small", 36, 12, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFrame(tt.w, tt.h)
			draw(f)
			screen := f.String()
			if strings.Contains(screen, "2 of 2") || !strings.Contains(screen, "verification QR") {
				t.Fatal("expected verification without a step count")
			}
			if tt.qr && (strings.Index(screen, "and signs the confirmation.") < strings.LastIndex(screen, "▀") ||
				!strings.Contains(screen, "Your phone checks both keys")) {
				t.Fatal("missing instructions below the verification QR")
			}
			if f.key != nil || strings.Contains(screen, "Compare") {
				t.Fatal("the screen still offers manual confirmation")
			}
			if strings.Contains(screen, number[:5]) {
				t.Fatal("unexpected digits or fingerprint")
			}
			if strings.Contains(screen, "█") != tt.qr || strings.Contains(screen, "Resize") == tt.qr {
				t.Fatal("expected the QR or resize instructions")
			}
		})
	}
}

func TestVerifiedJSON(t *testing.T) {
	for _, tt := range []struct {
		name string
		w, h int
		text string
	}{
		{"small", 36, 12, "[\"first\",\"second\",\"third\",\"last\"]"},
		{"short", 80, 24, "true"},
		{"wide", 180, 50, "{\n  \"example\": 42\n}"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			task := Task{ctx: t.Context(), updates: make(chan update, 1)}
			if err := task.Scan([]byte(tt.text), time.Date(2026, 12, 3, 10, 4, 5, 0, time.UTC)); err != nil {
				t.Fatal(err)
			}
			draw := (<-task.updates)()
			render := func() *frame {
				f := newFrame(tt.w, tt.h)
				draw(f)
				return f
			}
			check := func(f *frame, want string) {
				t.Helper()
				_, after, ok := strings.Cut(f.String(), "Verified JSON")
				if !ok {
					t.Fatal("missing JSON label")
				}
				_, after, top := strings.Cut(after, "━━")
				data, _, bottom := strings.Cut(after, strings.Repeat("━", f.width))
				if !top || !bottom || !strings.Contains(data, want) {
					t.Fatal("verified data is missing from between the dividers")
				}
			}
			first := tt.text[:1]
			f := render()
			check(f, first)
			if !strings.Contains(f.String(), "2026-12-03 10:04:05") {
				t.Fatal("missing receipt time")
			}
			f.key("end")
			last := tt.text[len(tt.text)-1:]
			f = render()
			check(f, last)
			f.key(" ")
			if screen := render().String(); strings.Contains(screen, "━") || !strings.Contains(screen, "Waiting for a scan") {
				t.Fatal("clearing the scan should restore the waiting screen")
			}
		})
	}
}

func TestWrap(t *testing.T) {
	text, err := pretty.JSON([]byte(`"abcd界e\u001b[0m"`), true)
	if err != nil {
		t.Fatal(err)
	}
	lines := wrap(text, 5)
	if len(lines) < 3 || !strings.HasSuffix(lines[0], "abcd\x1b[0m") || !strings.Contains(lines[1], "界e") {
		t.Fatalf("colour or width lost: %q", lines)
	}
	var plain strings.Builder
	for _, line := range lines {
		plain.WriteString(strings.NewReplacer("\x1b[32m", "", "\x1b[0m", "").Replace(line))
	}
	if plain.String() != `"abcd界e\u001b[0m"` {
		t.Fatal("the wrapped string changed")
	}
}

func TestWidth(t *testing.T) {
	for _, tt := range []struct {
		text string
		want int
	}{
		{"aé€…━█▀▞←→ﬁｦ", 1},
		{"✅⚡⭐⏰⌚⬛🀄🆗🈁🐊🫠", 2},
		{"界、ꀀ한ァＡ￥〈𠀀𗀀", 2},
		{"\u0301\u3099", 0},
	} {
		for _, r := range tt.text {
			if got := width(r); got != tt.want {
				t.Errorf("%q takes %d cells, want %d", r, got, tt.want)
			}
		}
	}
	// Every row must fit, and none of the letters may be missing.
	text, err := pretty.JSON([]byte(`"`+strings.Repeat("✅a", 100)+`"`), false)
	if err != nil {
		t.Fatal(err)
	}
	lines := wrap(text, 76)
	for _, line := range lines {
		if n := strings.Count(line, "✅"); utf8.RuneCountInString(line)+n > 76 {
			t.Errorf("a line with %d symbols is too long", n)
		}
	}
	if len(lines) != 4 || strings.Join(lines, "") != text {
		t.Errorf("wrapped into %d lines", len(lines))
	}
}

func TestKeys(t *testing.T) {
	for _, tt := range []struct {
		name, bytes, key string
		n                int
	}{
		{"arrow", "\x1b[A", "up", 3},
		{"application arrow", "\x1bOA", "up", 3},
		{"page", "\x1b[5~", "pgup", 4},
		{"unknown", "\x1b[12~", "", 5},
		{"F1 on the Linux console", "\x1b[[A", "", 4},
		{"rune", "å", "å", 2},
		{"paste", "\x1b[200~", "paste", 6},
		{"Alt+B", "\x1bb", "wordleft", 2},
		{"Alt+F", "\x1bf", "wordright", 2},
		{"Alt+B with Caps Lock", "\x1bB", "wordleft", 2},
		{"Alt+F with Caps Lock", "\x1bF", "wordright", 2},
		{"Alt+D", "\x1bd", "deletewordright", 2},
		{"Alt+D with Caps Lock", "\x1bD", "deletewordright", 2},
		{"Alt+Backspace", "\x1b\x7f", "deletewordleft", 2},
		{"Alt+Backspace as Ctrl+H", "\x1b\b", "deletewordleft", 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// A slow connection can split a key after any byte.
			for i := 1; i < len(tt.bytes); i++ {
				if key, n := parseKey(tt.bytes[:i]); key != "" || n != 0 {
					t.Fatalf("got %q %d from the first %d bytes", key, n, i)
				}
			}
			if key, n := parseKey(tt.bytes + "x"); key != tt.key || n != tt.n {
				t.Fatalf("got %q %d", key, n)
			}
		})
	}
	// Whatever comes before the last key must not hide it.
	for _, tt := range []struct{ bytes, key string }{
		{"\x1bq", "q"},
		{"\x1bå", "å"},
		{"\x1b\x03", "\x03"},
		{"\x1b[\x03", "\x03"},
		{"\x1b\x1b\x1b[A", "up"},
		{"\x1b[1;\x1b[B", "down"},
		{"\xc3q", "q"},
	} {
		t.Run(fmt.Sprintf("%q", tt.bytes), func(t *testing.T) {
			var keys []string
			for rest := tt.bytes; rest != ""; {
				key, n := parseKey(rest)
				if n == 0 {
					t.Fatalf("still waiting after %q", rest)
				}
				if key != "" {
					keys = append(keys, key)
				}
				rest = rest[n:]
			}
			if len(keys) != 1 || keys[0] != tt.key {
				t.Fatalf("got %q", keys)
			}
		})
	}
}

func TestInvitationSize(t *testing.T) {
	task := Task{ctx: t.Context(), updates: make(chan update, 1)}
	invite := qroc.QR{Text: strings.Repeat("QROC", 520)}
	if err := task.ShowQR(invite); err != nil {
		t.Fatal(err)
	}
	draw := (<-task.updates)()
	render := func(w, h int) string {
		f := newFrame(w, h)
		draw(f)
		if strings.Contains(f.String(), "1 of 2") || strings.Contains(f.String(), "1 / 2") {
			t.Fatal("unexpected step count on pairing screen")
		}
		return f.String()
	}
	first := render(80, 24)
	if !strings.Contains(first, "Frame 01/") || !strings.Contains(first, "█") {
		t.Fatal("an ordinary terminal should show a sequence of QR codes")
	}
	if !strings.Contains(render(80, 24), "Frame 02/") {
		t.Fatal("the sequence did not advance")
	}
	if !strings.Contains(render(36, 12), "Resize") {
		t.Fatal("missing resize instructions")
	}
	full := render(220, 108)
	if strings.Contains(full, "Frame ") || !strings.Contains(full, "█") || render(220, 108) != full {
		t.Fatal("a large terminal should show the original static QR")
	}
}

func TestHistory(t *testing.T) {
	task := Task{ctx: t.Context(), updates: make(chan update, 1)}
	if err := task.Scan(nil, time.Now()); err == nil || len(task.updates) != 0 {
		t.Fatal("an empty scan entered history")
	}
	var show draw
	add := func(text string) {
		t.Helper()
		if err := task.Scan([]byte(text), time.Now()); err != nil {
			t.Fatal(err)
		}
		show = (<-task.updates)()
	}
	render := func(w, h int, want string) *frame {
		t.Helper()
		f := newFrame(w, h)
		show(f)
		for _, label := range []string{want, "←→ Items", "↑↓ Scroll", "Space Hide", "S Save", "A Save all", "N New", "Q Quit"} {
			if !strings.Contains(f.String(), label) {
				t.Fatalf("missing %q at %dx%d", label, w, h)
			}
		}
		return f
	}
	add(`"start` + strings.Repeat("x", 100000) + `last"`)
	add(`"second"`)
	f := render(80, 24, "second")
	f.key("left")
	f = render(36, 12, "start")
	f.key("end")
	render(36, 12, "last")
	add(`"third"`)
	f = render(36, 12, "last")
	f.key("home")
	f = render(80, 24, "start")
	f.key("right")
	f = render(80, 24, "second")
	f.key(" ")
	f = newFrame(36, 12)
	show(f)
	if !strings.Contains(f.String(), "← History") || strings.Contains(f.String(), "second") {
		t.Fatal("Space did not hide the selected scan")
	}
	f.key("left")
	render(36, 12, "third")
}

func TestHistoryLimit(t *testing.T) {
	var h history
	h.add(scan{display: "first"})
	h.add(scan{display: "second"})
	h.key("left")
	for range 999 {
		h.add(scan{display: "later"})
	}
	if len(h.scans) != 1000 || h.scans[h.index].display != "second" {
		t.Fatal("expected to select the oldest available scan")
	}
	h.add(scan{display: strings.Repeat("x", 8<<20)})
	if len(h.scans) != 1 || h.index != 0 || h.total != 1002 {
		t.Fatal("unexpected history after a large scan")
	}
}

func TestEndedSession(t *testing.T) {
	task := Task{ctx: t.Context(), updates: make(chan update, 1)}
	if err := task.Scan([]byte(`"kept"`), time.Now()); err != nil {
		t.Fatal(err)
	}
	(<-task.updates)()
	if err := task.fail(errors.New("lost\nconnection")); err != nil {
		t.Fatal(err)
	}
	show := (<-task.updates)()
	for _, size := range [][2]int{{36, 12}, {80, 24}, {120, 40}} {
		check := func(shown, hidden string) *frame {
			t.Helper()
			f := newFrame(size[0], size[1])
			show(f)
			for _, label := range []string{"Session ended", "lost. connection", "N New", "Q Quit", shown} {
				if !strings.Contains(f.String(), label) {
					t.Fatalf("missing %q at %v", label, size)
				}
			}
			for _, label := range []string{"Paired", "Waiting", hidden} {
				if strings.Contains(f.String(), label) {
					t.Fatalf("unexpected %q at %v", label, size)
				}
			}
			return f
		}
		check("kept", "← History").key(" ")
		check("← History", "kept").key("left")
	}
}

func TestPhoneLeft(t *testing.T) {
	task := Task{ctx: t.Context(), updates: make(chan update, 1)}
	if err := task.Scan([]byte("kept"), time.Now()); err != nil {
		t.Fatal(err)
	}
	(<-task.updates)()
	if err := task.fail(qroc.ErrPeerClosed); err != nil {
		t.Fatal(err)
	}
	show := (<-task.updates)()
	for _, item := range []string{"kept", "History"} {
		f := newFrame(36, 12)
		show(f)
		for _, label := range []string{item, "The phone ended the session.", "No more transfers will arrive.", "N New", "Q Quit"} {
			if !strings.Contains(f.String(), label) {
				t.Fatalf("missing %q on the smallest screen", label)
			}
		}
		f.key(" ")
	}
}

func TestSaveNotice(t *testing.T) {
	h := history{}
	h.add(scan{kind: "JSON", display: strings.Repeat("x", 4000)})
	h.key("s")
	if !strings.Contains(h.notice, "Cannot save") {
		t.Fatal("expected an explanation when saving is unavailable")
	}
	h.notice, h.path = "Saved", "/tmp/qroc-1234567890/20261203-100405.000000123.json"
	for _, size := range [][2]int{{36, 12}, {41, 22}, {80, 24}, {120, 40}} {
		f := newFrame(size[0], size[1])
		h.draw(f)
		for _, label := range []string{"Saved /tmp/", "20261203-100405.000000123.json", "Verified JSON", "xxx", "S Save", "A Save all", "Q Quit"} {
			if !strings.Contains(f.String(), label) {
				t.Fatalf("missing %q at %v", label, size)
			}
		}
	}
	h.path = "/tmp/\x1b[2J" + strings.Repeat("long", 50)
	f := newFrame(36, 12)
	h.draw(f)
	if strings.Contains(f.String(), "\x1b[2J") || !strings.Contains(f.String(), "Resize for the full message") {
		t.Fatal("the path should be escaped and indicate that it is clipped")
	}
	h.key("s")
	if h.path != "" {
		t.Fatal("the old path stayed after a failure to save")
	}
	h.notice = "Saved 1/2. create 20261203-100405.000000123.json: no space left on device"
	f = newFrame(72, 24)
	h.draw(f)
	if !strings.Contains(f.String(), "Saved 1/2. create 20261203") {
		t.Fatal("the count was split like a path")
	}
}

func TestSaveHidden(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	h := history{dir: dir}
	h.key("a")
	if h.notice != "" {
		t.Fatalf("saved an empty history: %s", h.notice)
	}
	for _, text := range []string{"first", "second"} {
		h.add(scan{kind: "text", display: text, original: []byte(text)})
	}
	h.key(" ")
	for _, k := range []string{"s", "A"} {
		h.key(k)
		files, err := os.ReadDir(dir.Name())
		if want := map[string]int{"s": 0, "A": 2}[k]; err != nil || len(files) != want {
			t.Fatalf("%s saved %v, %v", k, files, err)
		}
	}
	for _, failure := range []string{"", "Connection lost."} {
		h.failure = failure
		for _, size := range [][2]int{{36, 12}, {80, 24}} {
			f := newFrame(size[0], size[1])
			h.draw(f)
			if !strings.Contains(f.String(), "Saved 2 items in") || !strings.Contains(f.String(), "← History") ||
				strings.Contains(f.String(), "second") {
				t.Fatalf("expected a notice and no scan at %v: %q", size, f.String())
			}
		}
	}
	h.key("left")
	if h.notice != "" || h.index != 1 {
		t.Fatal("the notice stayed after opening a scan")
	}
}

func TestSavedPath(t *testing.T) {
	const dir = "/tmp/qroc-1234567890/"
	name := strings.Repeat("name", 8)
	for _, tt := range []struct {
		name, path string
		w, h       int
		want       string
	}{
		{"spaces", dir + "report  2.jpg", 80, 24, "Saved " + dir + "report  2.jpg"},
		{"separate lines", dir + "20261203-100405.000000123.json", 36, 12, "Saved " + dir + "|20261203-100405.000000123.json"},
		{"split name", dir + name, 36, 12, "Saved " + dir + "nam|" + name[3:]},
		{"too long", dir + name + name, 36, 12, "Saved " + dir + "nam|Resize for the full message"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := history{}
			h.add(scan{kind: "text", display: "x"})
			for _, hidden := range []bool{false, true} {
				if hidden {
					h.key(" ")
				}
				h.notice, h.path = "Saved", tt.path
				f := newFrame(tt.w, tt.h)
				h.draw(f)
				for line := range strings.SplitSeq(tt.want, "|") {
					if !strings.Contains(f.String(), "m"+line+"\x1b") {
						t.Fatalf("hidden %t: missing %q in %q", hidden, line, f.String())
					}
				}
			}
		})
	}
}

// The user can move the directory while the history still shows a file in it.
func TestMovedFile(t *testing.T) {
	parent := t.TempDir()
	old, moved := filepath.Join(parent, "old"), filepath.Join(parent, "moved")
	if err := os.Mkdir(old, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(old)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	path := filepath.Join(old, "notes  1.txt")
	if err := os.WriteFile(path, []byte("draft"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := Task{ctx: t.Context(), updates: make(chan update, 1), history: history{dir: dir}}
	if err := task.Saved(path, 5); err != nil {
		t.Fatal(err)
	}
	show := (<-task.updates)()
	for _, path := range []string{old, moved} {
		f := newFrame(200, 24)
		show(f)
		for _, line := range []string{"5 bytes", "Saved " + path + "/notes  1.txt"} {
			if !strings.Contains(f.String(), line+"\x1b") {
				t.Fatalf("missing %q in %q", line, f.String())
			}
		}
		if path == old {
			if err := os.Rename(old, moved); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// The user can delete saved files while the history still has them.
func TestDeletedFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scans")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	h := history{dir: dir}
	remove := func(name string) {
		t.Helper()
		if err := os.Remove(filepath.Join(path, name)); err != nil {
			t.Fatal(err)
		}
	}
	check := func(key, notice, shown string, files int) {
		t.Helper()
		h.key(key)
		if h.notice != notice || (h.path != "") != strings.Contains(notice, "Saved ") {
			t.Fatalf("%s says %q and %q, want %q", key, h.notice, h.path, notice)
		}
		f := newFrame(200, 24)
		h.draw(f)
		if !strings.Contains(f.String(), shown) || strings.Contains(f.String(), "(deleted)") {
			t.Fatalf("missing %q in %q", shown, f.String())
		}
		if got, _ := os.ReadDir(path); len(got) != files {
			t.Fatalf("%d files after %s, want %d", len(got), key, files)
		}
	}
	for _, text := range []string{"first", "second"} {
		h.add(scan{kind: "text", display: text, original: []byte(text)})
	}
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(path, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		h.add(scan{kind: "file", display: "0 bytes", file: name})
	}
	check("a", "Saved 4 items in", "Saved "+path+"/b.txt", 4)
	// A message is still here and can be saved again. A file isn't.
	remove(h.scans[0].file)
	check("a", "Saved 4 items in", "Saved "+path+"/b.txt", 4)
	remove("b.txt")
	const gone = "No longer in the session directory: "
	check("s", gone+"b.txt. ", gone+"b.txt", 3)
	check("a", gone+"b.txt. Saved 3 items in", gone+"b.txt", 3)
	remove("a.txt")
	remove(h.scans[1].file)
	h.scans = h.scans[1:]
	h.selectScan(0)
	check("a", gone+"a.txt, b.txt. Saved 1 item in", "second", 2)
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	h.key("s")
	if !strings.HasPrefix(h.notice, "Saved 0/1. ") || !strings.HasSuffix(h.notice, "the session directory has been deleted") || h.path != "" {
		t.Fatalf("saving in a deleted directory says %q and %q", h.notice, h.path)
	}
}

func TestLongPathHidden(t *testing.T) {
	const length = 800
	h := history{notice: "Saved", path: "/tmp/" + strings.Repeat("x", length) + "/file"}
	for _, tt := range []struct {
		w, h int
		full bool
	}{{80, 19, false}, {80, 24, true}, {240, 80, true}} {
		f := newFrame(tt.w, tt.h)
		h.draw(f)
		screen := f.String()
		if full := strings.Count(screen, "x") == length; full != tt.full ||
			strings.Contains(screen, "Resize for the full message") == tt.full {
			t.Fatalf("expected the full path %t at %dx%d: %q", tt.full, tt.w, tt.h, screen)
		}
		if !strings.Contains(screen, "QROC") || !strings.Contains(screen, "Q Quit") {
			t.Fatalf("the panel doesn't fit at %dx%d", tt.w, tt.h)
		}
	}
}

func TestFailureView(t *testing.T) {
	const hint = "Press Enter to start a new session, then scan the new pairing QR."
	const diagnostic = "receive: the two sides have different codes, or the other side has left: the connection to the other side was lost: read tcp 192.0.2.1:53180->192.0.2.2:9009: read: connection reset by peer"
	draw := failureView("Connection lost", hint, diagnostic, nil)
	render := func(w, h int) *frame {
		f := newFrame(w, h)
		draw(f)
		return f
	}
	f := render(36, 12)
	for _, want := range []string{"Connection lost", "Enter Retry  D Details  Q Quit", "pairing QR."} {
		if !strings.Contains(f.String(), want) || strings.Contains(f.String(), "receive:") {
			t.Fatalf("unexpected summary: %q", f.String())
		}
	}
	f.key("d")
	f = render(36, 12)
	if !strings.Contains(f.String(), "↑↓ Scroll") || !strings.Contains(f.String(), "D Back") {
		t.Fatalf("missing shortcuts: %q", f.String())
	}
	for range 15 {
		f.key("down")
	}
	if !strings.Contains(render(36, 12).String(), "peer") {
		t.Fatal("cannot reach the end of the network error")
	}
	f = render(80, 24)
	if !strings.Contains(f.String(), "different codes,") || !strings.Contains(f.String(), "connection reset by peer") {
		t.Fatalf("unexpected wrapping after resize: %q", f.String())
	}
	f.key("D")
	if strings.Contains(render(80, 24).String(), "192.0.2") {
		t.Fatal("the relay diagnostic stayed visible")
	}
}

func TestWrapWords(t *testing.T) {
	for _, tt := range []struct{ name, text, want string }{
		{"punctuation", "retry later, please", "retry|later,|please"},
		{"long word", "try 123456789 now", "try|12345678|9 now"},
		{"wide", "a 界界界界", "a|界界界界"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := strings.Join(wrapWords(tt.text, 8), "|"); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestExactSizes(t *testing.T) {
	for size, want := range []string{"0 bytes", "1 byte", "2 bytes"} {
		t.Run(want, func(t *testing.T) {
			dir, err := os.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = dir.Close() }()
			task := Task{ctx: t.Context(), updates: make(chan update, 2), history: history{dir: dir}}
			if err := errors.Join(
				task.Progress("Receiving", "test.bin", 0, 1, int64(size), int64(size)),
				task.Saved(filepath.Join(dir.Name(), "test.bin"), int64(size)),
			); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				f := newFrame(80, 24)
				(<-task.updates)()(f)
				// The size is at the end of its line.
				if !strings.Contains(f.String(), want+"\x1b") {
					t.Fatalf("missing %q in %q", want, f.String())
				}
			}
		})
	}
}

func TestFileSize(t *testing.T) {
	for _, tt := range []struct {
		size float64
		want string
	}{
		{0, "0 bytes"}, {1, "1 byte"}, {900, "900 bytes"},
		{901, "0.90 kB"}, {1125, "1.13 kB"}, {99_000, "99.00 kB"},
		{100_000, "100 kB"}, {900_000, "900 kB"}, {900_001, "0.90 MB"},
		{1_300_000, "1.30 MB"}, {1_500_000_000, "1.50 GB"},
	} {
		t.Run(tt.want, func(t *testing.T) {
			if got := fileSize(tt.size); got != tt.want {
				t.Fatalf("got %q, want %q for %.0f bytes", got, tt.want, tt.size)
			}
		})
	}
}

func TestFileReview(t *testing.T) {
	files := make([]qroc.File, qroc.MaxFiles)
	for i := range files {
		files[i] = qroc.File{Name: fmt.Sprintf("file-%03d", i), Size: 1536}
	}
	draw := fileReview("Review files", files)
	render := func(w, h int) *frame {
		t.Helper()
		f := newFrame(w, h)
		draw(f)
		for _, want := range []string{"256 files selected", "393 kB", "Enter Continue", "Q Cancel", "1.54 kB"} {
			if !strings.Contains(f.String(), want) {
				t.Fatalf("missing %q in %q", want, f.String())
			}
		}
		return f
	}
	f := render(36, 12)
	for _, tt := range []struct {
		key   string
		first int
	}{
		{"down", 1}, {"pgdn", 4}, {"up", 3}, {"pgup", 0}, {"end", 253},
		{"down", 253}, {"home", 0}, {"up", 0},
	} {
		f.key(tt.key)
		f = render(36, 12)
		if !strings.Contains(f.String(), files[tt.first].Name) ||
			!strings.Contains(f.String(), files[tt.first+2].Name) {
			t.Fatalf("wrong page after %s: %q", tt.key, f.String())
		}
	}
	f.key("end")
	if !strings.Contains(render(120, 40).String(), "file-255") {
		t.Fatal("resizing hid the last file")
	}
}

func TestReviewPath(t *testing.T) {
	path := "/tmp/\x1b[2J/" + strings.Repeat("界", 24) + "/photo.jpg"
	draw := fileReview("Review files", []qroc.File{{Name: path, Size: 1}})
	f := newFrame(36, 12)
	draw(f)
	if !strings.Contains(f.String(), `/tmp/\u001b[2J/`) || !strings.Contains(f.String(), "1 byte") {
		t.Fatalf("missing escaped path or size: %q", f.String())
	}
	f.key("end")
	f = newFrame(36, 12)
	draw(f)
	if !strings.Contains(f.String(), ".jpg") {
		t.Fatal("cannot read the end of the path")
	}
	f = newFrame(120, 24)
	draw(f)
	if !strings.Contains(f.String(), safe(path)) {
		t.Fatal("the path did not reflow on resize")
	}
}

func TestEditor(t *testing.T) {
	for _, tt := range []struct {
		name, text string
		keys       []string
		want       string
	}{
		{"delete", "ab界", []string{"home", "right", "\x04", "delete"}, "a"},
		{"word", "a one-two", []string{"\x17", "å"}, "a å"},
		{"word before", "a one-två, ", []string{"deletewordleft", "3"}, "a one-3"},
		{"word after", "a, två-b", []string{"home", "right", "deletewordright", "3"}, "a3-b"},
		{"no word", "-", []string{"deletewordright", "deletewordleft", "deletewordleft", "3"}, "3"},
		{"line", "a\nbcd", []string{"\x01", "right", "\x0b", "\x15", "B"}, "a\nB"},
		{"wide", "界x\nab", []string{"up", "!", "down", "?"}, "界!x\nab?"},
		{"wrap", strings.Repeat("x", 31), []string{"up", "!"}, "x!" + strings.Repeat("x", 30)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := editor{}
			e.paste(tt.text, true)
			for _, k := range tt.keys {
				e.draw(newFrame(36, 12))
				if e.key(k) {
					t.Fatal("unexpected confirmation")
				}
			}
			if string(e.text) != tt.want || e.size != len(tt.want) || !e.key("\x13") {
				t.Fatalf("got %q (%d bytes), want %q", string(e.text), e.size, tt.want)
			}
		})
	}
}

// The words are the same as in bash.
func TestEditorWords(t *testing.T) {
	const text = " one-two_3,\n\n cafe\u0301 界x! "
	var e editor
	e.paste(text, true)
	e.pos = 0
	for _, tt := range []struct {
		key  string
		want []string
	}{
		{"wordright", []string{"-two", "_3", ",\n", " 界x", "! ", ""}},
		{"wordleft", []string{"界x!", "cafe", "3,", "two", "one", " one", " one"}},
	} {
		for _, want := range tt.want {
			e.key(tt.key)
			if rest := string(e.text[e.pos:]); !strings.HasPrefix(rest, want) || want == "" && rest != "" {
				t.Fatalf("%s moved to %q, want %q", tt.key, rest, want)
			}
		}
	}
	if string(e.text) != text {
		t.Fatalf("the text changed to %q", string(e.text))
	}
}

// The panel only explains the keys that are needed to send the text.
func TestEditorHints(t *testing.T) {
	for _, width := range []int{36, 49, 50, 80, 120} {
		var e editor
		e.paste("text", true)
		f := newFrame(width, 24)
		e.draw(f)
		if got := strings.Count(f.String(), "Enter"); got != 1 {
			t.Errorf("Enter is explained %d times at width %d", got, width)
		}
		for _, key := range []string{"Alt+", "Ctrl+W", "Ctrl+U", "Ctrl+K"} {
			if strings.Contains(f.String(), key) {
				t.Errorf("%s is shown at width %d", key, width)
			}
		}
	}
}

// A line break right after the last column must not add a blank row.
func TestEditorFullLine(t *testing.T) {
	const width = 68
	for _, tt := range []struct{ length, row int }{
		{width - 1, 1}, {width, 1}, {width + 1, 2},
	} {
		t.Run(fmt.Sprintf("%d characters", tt.length), func(t *testing.T) {
			var e editor
			e.paste(strings.Repeat("x", tt.length)+"\nb", true)
			at := func(row, col int, style, text string) string {
				return fmt.Sprintf("\x1b[%d;%dH\x1b[%sm%s", row, col, style, text)
			}
			f := newFrame(74, 24)
			e.draw(f)
			if e.width != width {
				t.Fatalf("the editor is %d wide", e.width)
			}
			first, left := f.top+5, f.left+3
			if !strings.Contains(f.String(), at(first+tt.row, left, ink, "b")) {
				t.Fatalf("the second line is not on row %d: %q", tt.row, f.String())
			}
			// Move from the end of the last line to the line break.
			e.key("up")
			e.key("end")
			if e.pos != tt.length {
				t.Fatalf("moved to %d", e.pos)
			}
			f = newFrame(74, 24)
			e.draw(f)
			row, col := (tt.length-1)/width, (tt.length-1)%width+1
			if !strings.Contains(f.String(), at(first+row, left+col, "7;"+accent, " ")) {
				t.Fatalf("the cursor is not at the end of the line: %q", f.String())
			}
			e.key("down")
			e.key("end")
			if e.pos != len(e.text) {
				t.Fatalf("moved back to %d", e.pos)
			}
		})
	}
}

func TestEditorPaste(t *testing.T) {
	var e editor
	paste := "界\x13\x03\r\n\x1b[2J"
	for i := 0; i < len(paste); i++ {
		e.paste(paste[i:i+1], i == len(paste)-1)
	}
	original := "界\x13\x03\n\x1b[2J"
	if string(e.text) != original {
		t.Fatalf("paste changed to %q", string(e.text))
	}
	f := newFrame(36, 12)
	e.draw(f)
	if strings.Contains(f.String(), "\x1b[2J") || !strings.Contains(f.String(), `\u001b[2J`) {
		t.Fatal("unescaped paste")
	}
	e.paste(strings.Repeat("x", qroc.MaxTextBytes+1), true)
	f = newFrame(36, 12)
	e.draw(f)
	if !strings.Contains(f.String(), "Ctrl+S Dismiss") {
		t.Error("missing shortcut to dismiss the paste warning")
	}
	if e.notice == "" || e.key("\x13") || e.notice != "" {
		t.Fatal("first Ctrl+S should only dismiss the paste warning")
	}
	if !e.key("\x13") || string(e.text) != original {
		t.Fatal("second Ctrl+S should confirm the unchanged draft")
	}
}

// The terminal can deliver rejected text, more typing and Ctrl+S together.
func TestRejectedText(t *testing.T) {
	full := strings.Repeat("x", qroc.MaxTextBytes-1)
	for _, tt := range []struct {
		name, text, paste, want string
	}{
		{"oversized paste", "a", strings.Repeat("x", qroc.MaxTextBytes+1), "a!"},
		{"paste without room", "ab", full, "ab!"},
		{"wide character without room", full, "界", full + "!"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var e editor
			e.paste(tt.text, true)
			e.paste(tt.paste, true)
			if e.key("!") || e.key("\x13") || e.key("\x13") {
				t.Fatal("confirmed before showing the warning")
			}
			for _, shown := range []bool{true, false} {
				f := newFrame(74, 24)
				e.draw(f)
				if strings.Contains(f.String(), "64 KiB") != shown || strings.Contains(f.String(), "Ctrl+S Dismiss") != shown {
					t.Fatalf("expected a warning: %v", shown)
				}
				if e.key("\x13") == shown {
					t.Fatalf("confirmed with a warning: %v", shown)
				}
			}
			if string(e.text) != tt.want {
				t.Fatalf("got %d bytes, want %d", len(string(e.text)), len(tt.want))
			}
		})
	}
}
