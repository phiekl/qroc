// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package scanfile

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pxy.se/go/qroc"
)

func TestWrite(t *testing.T) {
	parent := t.TempDir()
	path := filepath.Join(parent, "scans")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	target := filepath.Join(parent, "outside")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(path, "20261203-100405.000000123")
	if err := os.Symlink(target, base+".json"); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 12, 3, 10, 4, 5, 123, time.UTC)
	for _, tt := range []struct{ suffix, text string }{{"-2", "true"}, {"-3", "false"}} {
		name, err := Write(dir, when, []byte(tt.text))
		if err != nil || name != base+tt.suffix+".json" {
			t.Fatalf("unexpected file %q: %v", name, err)
		}
	}
	for name, want := range map[string]string{target: "keep", base + "-2.json": "true", base + "-3.json": "false"} {
		if got, err := os.ReadFile(name); err != nil || string(got) != want {
			t.Errorf("%s contains %q: %v", name, got, err)
		}
	}
}

func TestReceive(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	for _, name := range []string{"../outside", "a/b", "a\\b", ".", "..", "a\u202eb", "a\nb", "ok.txt"} {
		t.Run(name, func(t *testing.T) {
			called := false
			_, err := Receive(dir, qroc.File{Name: name}, func(w io.Writer) error {
				called = true
				if _, err := io.WriteString(w, "partial"); err != nil {
					return err
				}
				return io.ErrUnexpectedEOF
			})
			if err == nil || called != (name == "ok.txt") || called && !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("unexpected file handling: %v, %v", called, err)
			}
			if entries, err := os.ReadDir(dir.Name()); err != nil || len(entries) != 0 {
				t.Fatalf("left %v: %v", entries, err)
			}
		})
	}
}

func TestMovedDirectory(t *testing.T) {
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
	if err := os.Rename(old, moved); err != nil {
		t.Fatal(err)
	}
	text, err := Write(dir, time.Now(), []byte("text"))
	if err != nil {
		t.Fatal(err)
	}
	file, err := Receive(dir, qroc.File{Name: "file.txt"}, func(w io.Writer) error {
		_, err := io.WriteString(w, "text")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{text, file} {
		if data, err := os.ReadFile(path); err != nil || filepath.Dir(path) != moved || string(data) != "text" {
			t.Errorf("%s contains %q: %v", path, data, err)
		}
	}
}

func TestRepeatedNames(t *testing.T) {
	x := strings.Repeat("x", 251)
	for _, tt := range []struct{ name, file, second, third string }{
		{"short", "photo.jpg", "photo-2.jpg", "photo-3.jpg"},
		{"no extension", "notes", "notes-2", "notes-3"},
		{"only an extension", ".profile", "-2.profile", "-3.profile"},
		{"just fits", x[:249] + ".jpg", x[:249] + "-2.jpg", x[:249] + "-3.jpg"},
		{"too long", x[:250] + ".jpg", x[:249] + "-2.jpg", x[:249] + "-3.jpg"},
		{"at the limit", x + ".jpg", x[:249] + "-2.jpg", x[:249] + "-3.jpg"},
		{"wide characters", strings.Repeat("å", 125) + ".jpg", strings.Repeat("å", 124) + "-2.jpg", strings.Repeat("å", 124) + "-3.jpg"},
		{"long extension", "a.y" + x, "file-", "file-"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir, err := os.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = dir.Close() }()
			for i, want := range []string{tt.file, tt.second, tt.third} {
				path, err := Receive(dir, qroc.File{Name: tt.file}, func(w io.Writer) error {
					_, err := fmt.Fprint(w, i)
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
				got := filepath.Base(path)
				if got != want && (want != "file-" || !strings.HasPrefix(got, want)) {
					t.Errorf("file %d is called %q, want %q", i+1, got, want)
				}
				if data, err := os.ReadFile(path); err != nil || string(data) != fmt.Sprint(i) {
					t.Errorf("file %d contains %q: %v", i+1, data, err)
				}
			}
		})
	}
}

func TestMessageTypes(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	for _, tt := range []struct{ ext, text string }{
		{".txt", "hello\n\x1b[2J"},
		{".bin", "\x00\xff"},
		{".json", " { \"x\": 1 } "},
	} {
		t.Run(tt.ext, func(t *testing.T) {
			name, err := Write(dir, time.Now(), []byte(tt.text))
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(name)
			if err != nil || filepath.Ext(name) != tt.ext || string(data) != tt.text {
				t.Fatalf("saved %q in %s: %v", data, name, err)
			}
		})
	}
}
