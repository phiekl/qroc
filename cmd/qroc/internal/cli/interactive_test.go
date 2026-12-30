// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

type terminal struct {
	t             *testing.T
	master, slave *os.File
	original      *term.State
	cmd           *exec.Cmd
	output        strings.Builder
	offset        int
}

func startTerminal(t *testing.T, cmd *exec.Cmd) *terminal {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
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
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = slave.Close() })
	state, err := term.GetState(int(slave.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	p := &terminal{t: t, cmd: cmd, master: master, slave: slave, original: state}
	p.resize(80, 24)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return p
}

func (p *terminal) resize(w, h uint16) {
	p.t.Helper()
	if err := unix.IoctlSetWinsize(int(p.master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Col: w, Row: h}); err != nil {
		p.t.Fatal(err)
	}
}

func (p *terminal) press(keys string) {
	p.t.Helper()
	if _, err := p.master.WriteString(keys); err != nil {
		p.t.Fatal(err)
	}
}

func (p *terminal) until(want string) string {
	p.t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		out := p.output.String()[p.offset:]
		if i := strings.Index(out, want); i >= 0 {
			end := i + len(want)
			p.offset += end
			return out[:end]
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("did not see %q after %d bytes", want, p.offset)
		}
		fds := []unix.PollFd{{Fd: int32(p.master.Fd()), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, 100)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			p.t.Fatal(err)
		}
		if n == 0 {
			continue
		}
		var buf [8192]byte
		n, err = p.master.Read(buf[:])
		if err != nil {
			p.t.Fatal(err)
		}
		p.output.Write(buf[:n])
	}
}

func (p *terminal) quit() {
	p.t.Helper()
	p.press("q")
	p.until("\x1b[?1049l")
	if err := p.cmd.Wait(); err != nil {
		p.t.Fatal(err)
	}
	state, err := term.GetState(int(p.slave.Fd()))
	if err != nil || *state != *p.original {
		p.t.Fatal("terminal settings not restored")
	}
}

func (p *terminal) suspend() {
	p.t.Helper()
	p.press("\x1a")
	p.until("\x1b[?1049l")
	pid := p.cmd.Process.Pid
	deadline := time.Now().Add(3 * time.Second)
	for {
		var status unix.WaitStatus
		n, err := unix.Wait4(pid, &status, unix.WUNTRACED|unix.WNOHANG, nil)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			p.t.Fatal(err)
		}
		if n == pid && status.Stopped() {
			break
		}
		if n != 0 || time.Now().After(deadline) {
			p.t.Fatal("the terminal owner did not stop")
		}
		time.Sleep(10 * time.Millisecond)
	}
	state, err := term.GetState(int(p.slave.Fd()))
	if err != nil || *state != *p.original {
		p.t.Fatal("terminal settings not restored while suspended")
	}
	if err := unix.Kill(-pid, unix.SIGCONT); err != nil {
		p.t.Fatal(err)
	}
	p.until("\x1b[?1049h")
}
