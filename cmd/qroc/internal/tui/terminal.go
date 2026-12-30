// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

// Package tui draws the receiver on a UTF-8 terminal.
package tui

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// ErrRestart ends this session and requests a new pairing.
var ErrRestart = errors.New("new session")

// ErrQuit ends the entire session.
var ErrQuit = errors.New("quit")

// Open owns the terminal while the session processes run.
func Open(run func(suspend func() error) error) (err error) {
	fd := int(os.Stdin.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return fmt.Errorf("enter raw mode: %w", err)
	}
	leave := func() error {
		_, err := io.WriteString(os.Stdout, "\x1b[0m\x1b[H\x1b[2J\x1b[?2004l\x1b[?1049l\x1b[?25h")
		return errors.Join(err, term.Restore(fd, state))
	}
	enter := func() error {
		if _, err := io.WriteString(os.Stdout, "\x1b[?1049h\x1b[?25l\x1b[?2004h"); err != nil {
			return fmt.Errorf("open screen: %w", err)
		}
		return nil
	}
	defer func() { err = errors.Join(err, leave()) }()
	if err := enter(); err != nil {
		return err
	}
	err = run(func() error {
		// Without job control we may share the shell's process group.
		if unix.Getpgrp() != os.Getpid() {
			return nil
		}
		if err := leave(); err != nil {
			return fmt.Errorf("release terminal: %w", err)
		}
		if err := stopJob(fd); err != nil {
			return err
		}
		if _, err := term.MakeRaw(fd); err != nil {
			return fmt.Errorf("resume raw mode: %w", err)
		}
		return enter()
	})
	if errors.Is(err, ErrQuit) {
		return nil
	}
	return err
}

func stopJob(fd int) error {
	cont := make(chan os.Signal, 1)
	signal.Notify(cont, unix.SIGCONT)
	defer signal.Stop(cont)
	for {
		if err := unix.Kill(0, unix.SIGSTOP); err != nil {
			return fmt.Errorf("stop terminal job: %w", err)
		}
		// Another thread may take the stop signal after Kill returns.
		<-cont
		// A background continuation must not take the shell's terminal.
		group, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
		if errors.Is(err, unix.ENOTTY) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("check foreground job: %w", err)
		}
		if group == unix.Getpgrp() {
			return nil
		}
	}
}

type draw func(*frame)

// An update runs once on the terminal goroutine, even when the window
// is too small to draw. The returned view may be drawn many times.
type update func() draw

type controls struct {
	updates <-chan update
	wake    *os.File // An eventfd that is readable after an update.
	enter   error
	editor  *editor
}

// Polling the size also works without a controlling terminal.
func loop(ctx context.Context, suspend func() error, show draw, keys controls) error {
	var width, height int
	var nextFrame time.Time
	dirty := true
	var key func(string)
	var pending string
	pasting := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case next, ok := <-keys.updates:
			if !ok {
				return nil
			}
			show, dirty = next(), true
		default:
		}
		w, h, err := term.GetSize(int(os.Stdout.Fd()))
		if err != nil {
			return fmt.Errorf("read terminal size: %w", err)
		}
		if w == 0 && h == 0 {
			w, h = 80, 24
		}
		dirty = dirty || w != width || h != height
		tooSmall := w < 36 || h < 12
		if dirty || !nextFrame.IsZero() && !time.Now().Before(nextFrame) {
			f := newFrame(w, h)
			// Overwrite each QR in place to avoid flashing a blank screen.
			if dirty {
				f.WriteString("\x1b[?25l\x1b[0m\x1b[H\x1b[2J")
			}
			width, height = w, h
			if tooSmall {
				f.center(h/2, accent, "Resize to 36 × 12 or larger")
			} else {
				show(f)
			}
			if _, err := io.WriteString(os.Stdout, f.String()); err != nil {
				return fmt.Errorf("draw screen: %w", err)
			}
			nextFrame = time.Time{}
			if f.animated {
				nextFrame = time.Now().Add(250 * time.Millisecond)
			}
			key = f.key
			dirty = false
		}
		fd := int(os.Stdin.Fd())
		poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		if keys.wake != nil {
			poll = append(poll, unix.PollFd{Fd: int32(keys.wake.Fd()), Events: unix.POLLIN})
		}
		timeout := 100
		if !nextFrame.IsZero() {
			timeout = min(timeout, max(0, int(time.Until(nextFrame).Milliseconds())+1))
		}
		_, err = unix.Poll(poll, timeout)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return fmt.Errorf("wait for a key: %w", err)
		}
		if len(poll) > 1 && poll[1].Revents != 0 {
			// Reading resets the counter. The next round takes the update.
			if _, err := keys.wake.Read(make([]byte, 8)); err != nil {
				return fmt.Errorf("wait for an update: %w", err)
			}
		}
		if poll[0].Revents != 0 {
			var buf [4096]byte
			count, err := unix.Read(fd, buf[:])
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if err != nil {
				return fmt.Errorf("read a key: %w", err)
			}
			if count == 0 {
				return io.EOF
			}
			pending += string(buf[:count])
		}
		for pending != "" {
			if pasting {
				// Keep the entire paste out of the key parser. An escape
				// sequence inside it must never be treated as a shortcut.
				const end = "\x1b[201~"
				part, rest, complete := strings.Cut(pending, end)
				if !complete {
					n := max(0, len(pending)-len(end)+1)
					part, rest = pending[:n], pending[n:]
				}
				if keys.editor != nil {
					keys.editor.paste(part, complete)
					dirty = complete || dirty
				}
				pending, pasting = rest, !complete
				if !complete {
					break
				}
				continue
			}
			k, size := parseKey(pending)
			if size == 0 {
				break
			}
			pending = pending[size:]
			switch k {
			case "\x1a":
				if err := suspend(); err != nil {
					return fmt.Errorf("suspend: %w", err)
				}
				dirty = true
			case "paste":
				pasting = true
			case "\x03":
				return ErrQuit
			default:
				if keys.editor != nil {
					if !tooSmall && keys.editor.key(k) {
						return nil
					}
					dirty = true
					continue
				}
				switch k {
				case "q", "Q":
					return ErrQuit
				case "n", "N":
					return ErrRestart
				case "\r":
					// Never confirm a review hidden by the resize notice.
					if keys.updates == nil && !tooSmall {
						return keys.enter
					}
				}
				if key != nil && k != "" {
					key(k)
					dirty = true
				}
			}
		}
	}
}

// parseKey returns no length until a sequence or a UTF-8 character is
// complete. Its bytes can arrive at any pace, and the letter that ends an
// arrow key must never be taken for a shortcut. Esc alone does nothing. Alt with
// a key is the same as the key, apart from the shortcuts for words. Unknown
// sequences are discarded.
func parseKey(s string) (string, int) {
	if s[0] != '\x1b' {
		if !utf8.FullRuneInString(s) {
			return "", 0
		}
		r, n := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && n == 1 {
			return "", 1
		}
		return s[:n], n
	}
	if len(s) > 1 {
		switch s[1] {
		case '[', 'O':
		case 'b', 'B':
			return "wordleft", 2
		case 'f', 'F':
			return "wordright", 2
		case 'd', 'D':
			return "deletewordright", 2
		case '\x7f', '\b':
			return "deletewordleft", 2
		default:
			return "", 1
		}
	}
	start := 2
	if strings.HasPrefix(s, "\x1b[[") {
		// The Linux console sends F1 to F5 as this and a letter.
		start = 3
	}
	for i := start; i < len(s); i++ {
		switch {
		case s[i] >= 0x40 && s[i] <= 0x7e:
			return sequences[s[2:i+1]], i + 1
		case s[i] < 0x20 || s[i] > 0x7e:
			// No sequence has this byte. It may be Ctrl-C or the next key.
			return "", i
		}
	}
	return "", 0
}

var sequences = map[string]string{
	"A": "up", "B": "down", "C": "right", "D": "left", "H": "home", "F": "end",
	"3~": "delete", "1~": "home", "4~": "end", "5~": "pgup", "6~": "pgdn", "200~": "paste",
}

// Task sends progress to the screen while the receiver waits for a phone.
type Task struct {
	ctx       context.Context
	updates   chan update
	wake      *os.File
	history   history
	receiving bool
}

func (t *Task) show(d draw) error {
	return t.post(func() draw { return d })
}

func (t *Task) post(d update) error {
	select {
	case t.updates <- d:
		return t.signal()
	case <-t.ctx.Done():
		return t.ctx.Err()
	}
}

// signal ends the wait for a key. The transfer can't post its next update
// before the terminal has taken this one.
func (t *Task) signal() error {
	if t.wake == nil {
		return nil
	}
	if _, err := t.wake.Write(binary.NativeEndian.AppendUint64(nil, 1)); err != nil {
		return fmt.Errorf("wake the terminal: %w", err)
	}
	return nil
}

// Wait keeps the screen responsive while a session receives scans. If the
// session fails after that, the reader can still browse and save them.
func Wait(ctx context.Context, suspend func() error, run func(context.Context, *Task) error) error {
	fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
	if err != nil {
		return fmt.Errorf("prepare screen updates: %w", err)
	}
	wake := os.NewFile(uintptr(fd), "updates")
	defer func() { _ = wake.Close() }()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	t := &Task{ctx: ctx, updates: make(chan update, 1), wake: wake}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			close(t.updates)
			_ = t.signal()
		}()
		err = run(ctx, t)
		// No other process has the scans.
		if err != nil && t.receiving && t.fail(err) == nil {
			<-ctx.Done()
		}
	}()
	// Avoid flashing a waiting screen on fast connections.
	select {
	case <-done:
		return err
	case <-time.After(50 * time.Millisecond):
	}
	screenErr := loop(ctx, suspend, joining, controls{updates: t.updates, wake: wake})
	cancel()
	<-done
	if screenErr != nil {
		return screenErr
	}
	return err
}

func joining(f *frame) {
	f.panel("Pair phone", "N New session    Q Quit")
	f.center(f.h/2, accent, "Joining the relay…")
}

// Joining goes back to the first screen after reading the files to send.
func (t *Task) Joining() error { return t.show(joining) }
