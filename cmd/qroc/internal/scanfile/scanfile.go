// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

// Package scanfile saves original messages and files in a private session directory.
package scanfile

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"pxy.se/go/qroc"
)

// Path returns where an open directory is now, as the user may have moved it.
// This works without permission to read files.
func Path(dir *os.File) string {
	path, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", dir.Fd()))
	if err != nil {
		return dir.Name()
	}
	return path
}

// Exists tells if a saved file is still in the directory. Like Path, it works
// without permission to read files.
func Exists(dir *os.File, name string) bool {
	var st unix.Stat_t
	return unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil
}

func create(dir int, name string) (*os.File, error) {
	fd, err := unix.Openat(dir, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if errors.Is(err, unix.ENOENT) {
		return nil, errors.New("the session directory has been deleted")
	}
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// Write creates a new file under dir without following or replacing an
// existing entry. Equal receipt times get distinct names.
func Write(dir *os.File, received time.Time, text []byte) (string, error) {
	ext := ".txt"
	if !utf8.Valid(text) || bytes.IndexByte(text, 0) >= 0 {
		ext = ".bin"
	} else if json.Valid(text) {
		ext = ".json"
	}
	base := received.Format("20060102-150405.000000000")
	parent := int(dir.Fd())
	for i := 1; i <= 1000; i++ {
		name := base + ext
		if i > 1 {
			name = fmt.Sprintf("%s-%d%s", base, i, ext)
		}
		file, err := create(parent, name)
		if errors.Is(err, unix.EEXIST) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("create %s: %w", name, err)
		}
		_, err = file.Write(text)
		if err := errors.Join(err, file.Close()); err != nil {
			return "", fmt.Errorf("write %s: %w", name, errors.Join(err, unix.Unlinkat(parent, name, 0)))
		}
		return filepath.Join(Path(dir), name), nil
	}
	return "", errors.New("too many scans with the same timestamp")
}

// Receive publishes a complete file without following or replacing another
// directory entry. The temporary name is independent of the sender's name.
func Receive(dir *os.File, meta qroc.File, write func(io.Writer) error) (path string, err error) {
	if err := meta.Validate(); err != nil {
		return "", err
	}
	if dir == nil {
		return "", errors.New("no temporary directory")
	}
	parent := int(dir.Fd())
	defer func() { runtime.KeepAlive(dir) }()
	tmp := ".partial-" + rand.Text()
	f, err := create(parent, tmp)
	if err != nil {
		return "", fmt.Errorf("create temporary file: %w", err)
	}
	defer func() {
		if path == "" {
			err = errors.Join(err, unix.Unlinkat(parent, tmp, 0))
		}
	}()
	if err := errors.Join(write(f), f.Close()); err != nil {
		return "", err
	}
	name := meta.Name
	for i := 2; i <= 1001; i++ {
		err := unix.Renameat2(parent, tmp, parent, name, unix.RENAME_NOREPLACE)
		if err == nil {
			return filepath.Join(Path(dir), name), nil
		}
		if !errors.Is(err, unix.EEXIST) {
			return "", fmt.Errorf("publish file: %w", err)
		}
		name = numbered(meta.Name, i)
	}
	return "", errors.New("too many files with the same name")
}

// numbered puts a number before the extension. It shortens a long name to
// make room, and only gives up on it if the extension takes all the space.
func numbered(name string, i int) string {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	suffix := fmt.Sprintf("-%d%s", i, ext)
	short := stem
	for short != "" && len(short)+len(suffix) > 255 {
		_, n := utf8.DecodeLastRuneInString(short)
		short = short[:len(short)-n]
	}
	if len(suffix) > 255 || short == "" && stem != "" {
		return "file-" + rand.Text()
	}
	return short + suffix
}
