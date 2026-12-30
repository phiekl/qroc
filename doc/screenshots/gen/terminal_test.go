// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package screenshots

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type terminal struct {
	t       *testing.T
	master  *os.File
	pending []byte
}

func start(t *testing.T, relay, dir string, args ...string) *terminal {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = master.Close() })
	fd := int(master.Fd())
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Row: rows, Col: cols}); err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()
	cmd := exec.CommandContext(t.Context(), filepath.Join(*output, "qroc"), args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.Env = []string{"TMPDIR=" + dir, "QROC_RELAY=" + relay, "QROC_RELAY_PASSWORD=demo"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return &terminal{t: t, master: master}
}

func (p *terminal) press(key string) {
	if _, err := p.master.WriteString(key); err != nil {
		p.t.Fatal(err)
	}
}

// lastScreen leaves out what the terminal showed before it was last cleared.
func lastScreen(s string) string {
	return s[max(0, strings.LastIndex(s, "\x1b[2J")):]
}

// read waits for a complete draw. Animated frames can arrive together or
// split anywhere, even in the middle of a character. Keep the next frame
// for the next scan. Other screens start with a clear and settle on their own.
func (p *terminal) read(want string) string {
	p.t.Helper()
	deadline := time.Now().Add(25 * time.Second)
	fds := []unix.PollFd{{Fd: int32(p.master.Fd()), Events: unix.POLLIN}}
	var buf [8192]byte
	for time.Now().Before(deadline) {
		if want == "Keep private" {
			const end = "New   Q Quit\x1b[0m"
			if at := bytes.Index(p.pending, []byte(want)); at >= 0 {
				if n := bytes.Index(p.pending[at:], []byte(end)); n >= 0 {
					stop := at + n + len(end)
					s := string(p.pending[:stop])
					p.pending = p.pending[stop:]
					// A slow join shows a waiting screen before the first frame.
					return lastScreen(s)
				}
			}
		}
		n, err := unix.Poll(fds, 50)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			p.t.Fatal(err)
		}
		if n == 0 {
			if want == "Keep private" {
				continue
			}
			screen := lastScreen(string(p.pending))
			if strings.Contains(screen, want) {
				p.pending = nil
				return screen
			}
			if strings.Contains(screen, "Session ended") {
				p.t.Fatal("the terminal session ended while waiting for ", want)
			}
			continue
		}
		n, err = p.master.Read(buf[:])
		if err != nil {
			p.t.Fatalf("waiting for %q: %v", want, err)
		}
		p.pending = append(p.pending, buf[:n]...)
	}
	p.t.Fatalf("terminal did not show %q", want)
	return ""
}
