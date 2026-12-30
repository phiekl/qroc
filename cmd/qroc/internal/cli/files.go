// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
	"pxy.se/go/qroc"
	"pxy.se/go/qroc/cmd/qroc/internal/scanfile"
	"pxy.se/go/qroc/cmd/qroc/internal/tui"
)

type inputs struct {
	files []*os.File
	info  []qroc.File
	sums  [][]byte
}

func (in *inputs) close() {
	for _, file := range in.files {
		_ = file.Close()
	}
	*in = inputs{}
}

// Open only the selected inputs before Landlock blocks filesystem access.
// Nonblocking mode keeps a named pipe from holding up the terminal.
func (in *inputs) open(args []string) error {
	if len(args) > qroc.MaxFiles {
		return fmt.Errorf("select at most %d files", qroc.MaxFiles)
	}
	for _, arg := range args {
		f, err := os.OpenFile(arg, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
		if err != nil {
			return err
		}
		if err := in.add(f); err != nil {
			return err
		}
	}
	return nil
}

// The review shows where files with the same name came from. Only the
// terminal owner sees the paths. The offer still uses the base names.
func (in *inputs) review() []qroc.File {
	counts := make(map[string]int)
	for _, file := range in.info {
		counts[file.Name]++
	}
	files := slices.Clone(in.info)
	for i, file := range files {
		if counts[file.Name] > 1 {
			path := in.files[i].Name()
			if !filepath.IsAbs(path) {
				// Keep any .. after a symlink in the original path.
				if wd, err := os.Getwd(); err == nil {
					path = strings.TrimSuffix(wd, "/") + "/" + path
				}
			}
			files[i].Name = path
		}
	}
	return files
}

// replaced tells if a path no longer leads to the file that the review
// showed. Editors often save by renaming a new file over the old one.
func (in *inputs) replaced() bool {
	for _, file := range in.files {
		opened, err := file.Stat()
		if err != nil {
			return true
		}
		if current, err := os.Stat(file.Name()); err != nil || !os.SameFile(opened, current) {
			return true
		}
	}
	return false
}

var errChanged = errors.New("a file changed size after the review")

// arguments lists the reviewed size and the path of each file for the
// session.
func (in *inputs) arguments() []string {
	var args []string
	for i, file := range in.files {
		args = append(args, fmt.Sprintf("%d %s", in.info[i].Size, file.Name()))
	}
	return args
}

// Descriptor 3 is the control socket. The terminal owner passes the
// selected files starting at 4. Each session gets freshly opened files.
// It must only offer them with the sizes that the user has seen.
func inheritedInputs(args []string) (*inputs, error) {
	in := new(inputs)
	for i, arg := range args {
		fd := 4 + i
		unix.CloseOnExec(fd)
		size, path, _ := strings.Cut(arg, " ")
		f := os.NewFile(uintptr(fd), path)
		err := in.add(f)
		if err == nil && fmt.Sprint(in.info[i].Size) != size {
			err = errChanged
		}
		if err != nil {
			in.close()
			return nil, err
		}
	}
	return in, nil
}

func (in *inputs) add(f *os.File) error {
	in.files = append(in.files, f)
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s: select regular files only", f.Name())
	}
	meta := qroc.File{Name: filepath.Base(f.Name()), Size: info.Size()}
	if err := meta.Validate(); err != nil {
		return fmt.Errorf("%s: %w", f.Name(), err)
	}
	in.info = append(in.info, meta)
	return nil
}

// read computes the checksums that send compares with. It runs before pairing,
// as the phone gives up on a transfer after a minute without a block, and
// reading a large file again at the end could take longer than that.
func (in *inputs) read(t *tui.Task) error {
	// Don't show the progress for files that take no time. Many small files can
	// take long together, and the user can only quit when there is an update.
	last := time.Now()
	for i, file := range in.files {
		size := in.info[i].Size
		sum := sha256.New()
		meter := progress(t, "Reading files", in.info[i], i, len(in.files))
		meter.last = last
		n, err := io.Copy(io.MultiWriter(sum, meter), io.NewSectionReader(file, 0, size+1))
		if err != nil {
			return fmt.Errorf("read file: %w", err)
		}
		if n != size {
			return fmt.Errorf("%s changed size after the review", file.Name())
		}
		in.sums = append(in.sums, sum.Sum(nil))
		last = meter.last
	}
	return t.Joining()
}

func (in *inputs) send(ctx context.Context, c *qroc.Computer, t *tui.Task) error {
	first := in.info[0]
	if err := t.Progress("Waiting for phone", first.Name, 0, len(in.files), 0, first.Size); err != nil {
		return err
	}
	return c.SendFiles(ctx, in.info, func(i int) (io.ReadCloser, error) {
		sum := sha256.New()
		meter := progress(t, "Sending", in.info[i], i, len(in.files))
		reader := io.TeeReader(in.files[i], io.MultiWriter(sum, meter))
		return io.NopCloser(&source{reader, sum, in.sums[i]}), nil
	})
}

// source fails at the end of a file that doesn't have the same bytes as before
// pairing. The phone could otherwise save a mixture of two versions. The times
// of a file don't tell, as a program can write to it through a memory mapping.
// If both reads give the same bytes, the file had them all at once in between,
// unless a program changed some of them and then changed them back.
type source struct {
	io.Reader
	sum  hash.Hash
	want []byte
}

func (s *source) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	if err == io.EOF && !bytes.Equal(s.sum.Sum(nil), s.want) {
		return n, errors.New("contents changed after the review")
	}
	return n, err
}

func destination(dir *os.File, t *tui.Task) qroc.FileSink {
	var count int
	return qroc.FileSink{
		Accept: func(files []qroc.File) error {
			if dir == nil {
				return errors.New("cannot receive files without a temporary directory")
			}
			count = len(files)
			return nil
		},
		Save: func(i int, meta qroc.File, write func(io.Writer) error) error {
			meter := progress(t, "Receiving", meta, i, count)
			path, err := scanfile.Receive(dir, meta, func(w io.Writer) error {
				return write(io.MultiWriter(w, meter))
			})
			if err != nil {
				return err
			}
			return t.Saved(path, meter.total)
		},
	}
}

type meter struct {
	last   time.Time
	total  int64
	report func(int64) error
}

func progress(t *tui.Task, stage string, file qroc.File, i, count int) *meter {
	return &meter{report: func(n int64) error { return t.Progress(stage, file.Name, i, count, n, file.Size) }}
}

func (m *meter) Write(p []byte) (int, error) {
	m.total += int64(len(p))
	if time.Since(m.last) > 250*time.Millisecond {
		m.last = time.Now()
		if err := m.report(m.total); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}
