// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"pxy.se/go/croc-client/src/croc"
	"pxy.se/go/croc-client/src/relaytest"

	"pxy.se/go/qroc"
)

// These tests exercise the terminal, the offline session and the network
// process together.

// largeFile needs several blocks. The terminal shows its size as 1.30 MB.
var largeFile = bytes.Repeat([]byte{0, 255, 42, 13, 10}, 260000)

// writeFiles makes a large file and an empty one with these names.
func writeFiles(t *testing.T, dir, large, empty string) {
	t.Helper()
	for name, data := range map[string][]byte{large: largeFile, empty: nil} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// startOnRelay runs cmd with a relay of its own.
func startOnRelay(t *testing.T, cmd *exec.Cmd) *terminal {
	t.Helper()
	cmd.Env = append(cmd.Env, "QROC_RELAY="+relaytest.Start(t, croc.DefaultPassword, 1))
	return startTerminal(t, cmd)
}

// continueReview checks that the review shows these texts in this order.
func (p *terminal) continueReview(shown ...string) {
	p.t.Helper()
	p.until("Review files")
	p.until("Enter Continue")
	for _, text := range shown {
		p.until(text)
	}
	p.press("\r")
}

// replaceFile leaves open descriptors pointing at the old contents. Editors
// often save a file this way.
func replaceFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := errors.Join(os.WriteFile(path+"~", data, 0o600), os.Rename(path+"~", path)); err != nil {
		t.Fatal(err)
	}
}

func unexpectedSave(int, qroc.File, func(io.Writer) error) error {
	return errors.New("unexpected save")
}

// download gets all files on the phone and checks them. Files without contents
// must be empty. It returns once the terminal shows that they are saved.
func download(ctx context.Context, p *terminal, app *qroc.Phone, contents []byte, names ...string) {
	p.t.Helper()
	if !app.Download() {
		p.t.Fatal("the computer does not send")
	}
	files := make([]qroc.File, len(names))
	for i, name := range names {
		files[i].Name = name
	}
	files[0].Size = int64(len(contents))
	saved := make([]bytes.Buffer, len(names))
	if err := app.ReceiveFiles(ctx, qroc.FileSink{
		Accept: func(got []qroc.File) error {
			if !slices.Equal(got, files) {
				return fmt.Errorf("unexpected offer %v", got)
			}
			return nil
		},
		Save: func(i int, _ qroc.File, write func(io.Writer) error) error { return write(&saved[i]) },
	}); err != nil {
		p.t.Fatal(err)
	}
	if !bytes.Equal(saved[0].Bytes(), contents) {
		p.t.Fatal("file contents differ")
	}
	for _, empty := range saved[1:] {
		if empty.Len() != 0 {
			p.t.Fatal("got contents for an empty file")
		}
	}
	screen := p.until("100%")
	if !strings.Contains(screen, "Transfer complete") || !strings.Contains(screen, "Enter/Q Quit") {
		p.t.Fatal("progress reached 100% before the completion screen")
	}
	p.resize(36, 12)
	p.until("Transfer complete")
	if len(names) == 1 {
		p.until("1 file saved on phone")
	} else {
		p.until(fmt.Sprintf("%d files saved on phone", len(names)))
	}
	p.until(strings.Repeat("█", 30))
	p.until("100%")
}

// A paired phone can send more scans after an upload.
func TestUpload(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := command(t)
	p := startOnRelay(t, cmd)
	app, live := pairApp(ctx, p)
	if app.Download() {
		t.Fatal("the computer does not receive")
	}
	p.until("Waiting for a scan")
	var written int64
	app.UploadProgress = func(index int, n int64) error {
		if index != 0 || n <= written || n > int64(len(largeFile)) {
			return fmt.Errorf("unexpected progress for file %d: %d bytes", index, n)
		}
		written = n
		return nil
	}
	files := []qroc.File{{Name: "a.bin", Size: int64(len(largeFile))}, {Name: "a.bin"}}
	if err := app.SendFiles(live, files, func(i int) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader([][]byte{largeFile, nil}[i])), nil
	}); err != nil {
		t.Fatal(err)
	}
	if written != int64(len(largeFile)) {
		t.Fatalf("only %d bytes acknowledged", written)
	}
	p.until("Verified file")
	p.until("a-2.bin")
	for name, want := range map[string][]byte{"a.bin": largeFile, "a-2.bin": nil} {
		paths, err := filepath.Glob(filepath.Join(cmd.Dir, "qroc-*", name))
		if err != nil || len(paths) != 1 {
			t.Fatalf("missing file %v, %v", paths, err)
		}
		contents, err := os.ReadFile(paths[0])
		if err != nil || !bytes.Equal(contents, want) {
			t.Fatalf("wrong contents for %s: %v", name, err)
		}
	}
	if err := app.Send(live, []byte("hello\x1b[2J")); err != nil {
		t.Fatal(err)
	}
	p.until("Verified text")
	p.until("hello\\u001b[2J")
	p.quit()
}

func TestDownload(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		names   []string
		review  []string
		suspend bool
	}{
		{"two files", []string{"a.bin", "empty.txt"}, []string{"2 files selected", "a.bin", "1.30 MB", "empty.txt", "0 bytes"}, false},
		{"one file", []string{"a.bin"}, []string{"1 file selected", "a.bin", "1.30 MB"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd := command(t, tt.names...)
			if tt.suspend {
				cmd.SysProcAttr = &unix.SysProcAttr{Setsid: true, Setctty: true}
			}
			writeFiles(t, cmd.Dir, "a.bin", "empty.txt")
			p := startOnRelay(t, cmd)
			p.continueReview(tt.review...)
			app, live := pairApp(ctx, p)
			download(live, p, app, largeFile, tt.names...)
			if tt.suspend {
				p.suspend()
				p.until("100%")
			}
			p.press("\r")
			p.until("\x1b[?1049l\x1b[?25h")
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
			pending, err := unix.IoctlGetInt(int(p.master.Fd()), unix.TIOCINQ)
			if err != nil {
				t.Fatal(err)
			}
			if pending != 0 || p.output.Len() != p.offset {
				t.Fatal("unexpected output after leaving the TUI")
			}
		})
	}
}

// Every session reviews the files again and opens them again.
func TestDownloadAgain(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := command(t, "--", "--help", "--version")
	writeFiles(t, cmd.Dir, "--help", "--version")
	p := startOnRelay(t, cmd)
	p.continueReview("2 files selected", "--help", "1.30 MB", "--version", "0 bytes")
	pairApp(ctx, p)
	contents := []byte("new version")
	replaceFile(t, filepath.Join(cmd.Dir, "--help"), contents)
	p.press("n")
	p.continueReview("2 files selected", "--help", "11 bytes", "--version", "0 bytes")
	app, live := pairApp(ctx, p)
	download(live, p, app, contents, "--help", "--version")
	p.press("n")
	p.until("Review files")
	p.quit()
}

func TestDecline(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := command(t, "a.bin", "empty.txt")
	writeFiles(t, cmd.Dir, "a.bin", "empty.txt")
	p := startOnRelay(t, cmd)
	p.continueReview("2 files selected", "a.bin", "1.30 MB", "empty.txt", "0 bytes")
	app, live := pairApp(ctx, p)
	if err := app.ReceiveFiles(live, qroc.FileSink{
		Accept: func([]qroc.File) error { return qroc.ErrDeclined },
		Save:   unexpectedSave,
	}); !errors.Is(err, qroc.ErrDeclined) {
		t.Fatal(err)
	}
	p.until("The phone declined the file offer.")
	contents := []byte("new version")
	replaceFile(t, filepath.Join(cmd.Dir, "a.bin"), contents)
	p.press("\r")
	p.continueReview("2 files selected", "a.bin", "11 bytes", "empty.txt", "0 bytes")
	app, live = pairApp(ctx, p)
	download(live, p, app, contents, "a.bin", "empty.txt")
	p.quit()
}

func mapFile(t *testing.T, path string) []byte {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	mapped, err := unix.Mmap(int(f.Fd()), 0, int(info.Size()), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Munmap(mapped) })
	return mapped
}

// Both devices leave when a file changes after the review. The computer reads
// it again only after the phone has accepted it. The terminal must still show
// the local error.
func TestChangeDuringDownload(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		change func(path string, mapped []byte) error
	}{
		{"truncate", func(path string, _ []byte) error { return os.Truncate(path, 0) }},
		{"edit", func(path string, _ []byte) error {
			before, err := os.Stat(path)
			if err != nil {
				return err
			}
			// Some programs put the old time back.
			return errors.Join(os.WriteFile(path, bytes.Repeat([]byte("edit"), len(largeFile)/4), 0o600),
				os.Chtimes(path, before.ModTime(), before.ModTime()))
		}},
		{"write to a mapping", func(_ string, mapped []byte) error {
			mapped[len(mapped)-1]++
			return nil
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd := command(t, "a.bin", "empty.txt")
			writeFiles(t, cmd.Dir, "a.bin", "empty.txt")
			path := filepath.Join(cmd.Dir, "a.bin")
			// Only the first write to a page changes the time of the file.
			mapped := mapFile(t, path)
			copy(mapped, largeFile)
			p := startOnRelay(t, cmd)
			p.continueReview("2 files selected", "a.bin", "1.30 MB", "empty.txt", "0 bytes")
			app, live := pairApp(ctx, p)
			if err := app.ReceiveFiles(live, qroc.FileSink{
				Accept: func([]qroc.File) error { return tt.change(path, mapped) },
				Save:   func(_ int, _ qroc.File, write func(io.Writer) error) error { return write(io.Discard) },
			}); err == nil {
				t.Fatal("received a damaged file")
			}
			if !errors.Is(context.Cause(live), qroc.ErrPeerClosed) {
				t.Fatalf("phone missed the computer's goodbye: %v", context.Cause(live))
			}
			p.until("a.bin): read file: contents changed after the review")
			p.quit()
		})
	}
}

// The file connection can close before the goodbye reaches the computer on the
// separate control connection. The phone can also find the file connection
// broken and report that.
func TestLeaveDuringDownload(t *testing.T) {
	t.Parallel()
	const left, lost = "The phone ended the session.", "Connection lost"
	for _, tt := range []struct {
		name string
		// accept is the phone's answer after its file connection has closed.
		accept func(p *terminal) error
		want   error
		shown  string
	}{
		{"goodbye", func(*terminal) error {
			time.Sleep(50 * time.Millisecond)
			return context.Canceled
		}, context.Canceled, left},
		{"no goodbye", func(p *terminal) error {
			p.until(lost)
			return context.Canceled
		}, context.Canceled, ""},
		{"broken connection", func(*terminal) error {
			time.Sleep(50 * time.Millisecond)
			return nil
		}, qroc.ErrConnectionLost, lost},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd := command(t, "a.bin", "empty.txt")
			writeFiles(t, cmd.Dir, "a.bin", "empty.txt")
			p := startOnRelay(t, cmd)
			p.continueReview("2 files selected", "a.bin", "1.30 MB", "empty.txt", "0 bytes")
			app, live := pairApp(ctx, p)
			dataCtx, closeData := context.WithCancel(live)
			defer closeData()
			if err := app.ReceiveFiles(dataCtx, qroc.FileSink{
				Accept: func([]qroc.File) error {
					closeData()
					return tt.accept(p)
				},
				Save: unexpectedSave,
			}); !errors.Is(err, tt.want) {
				t.Fatal(err)
			}
			if tt.shown != "" {
				p.until(tt.shown)
			}
			p.quit()
		})
	}
}

// The phone needs a receipt before it sends the next file. The terminal must
// not hold that back while it waits for a key.
func TestSmallFiles(t *testing.T) {
	t.Parallel()
	const count = 50
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	p := startOnRelay(t, command(t))
	app, live := pairApp(ctx, p)
	p.until("Waiting for a scan")
	var files []qroc.File
	for i := range count {
		files = append(files, qroc.File{Name: fmt.Sprintf("%d.txt", i), Size: 1})
	}
	app.UploadProgress = func(int, int64) error { return nil }
	sent := make(chan error, 1)
	start := time.Now()
	go func() {
		sent <- app.SendFiles(live, files, func(int) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("x")), nil
		})
	}()
	// Keep reading the screen as a terminal does.
	p.until(fmt.Sprintf("%d received", count))
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("sending %d small files took %v", count, elapsed)
	}
	p.quit()
}
