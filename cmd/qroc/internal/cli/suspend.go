// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"

	"golang.org/x/sys/unix"
)

// Landlock keeps the session from signalling the terminal owner. The
// session asks it to suspend the job and waits until it can draw again.
func requestStop(control *os.File) error {
	if _, err := control.Write([]byte{1}); err != nil {
		return fmt.Errorf("request suspension: %w", err)
	}
	var reply [1]byte
	if _, err := io.ReadFull(control, reply[:]); err != nil {
		return fmt.Errorf("wait for terminal: %w", err)
	}
	return nil
}

func supervise(cmd *exec.Cmd, suspend func() error, text string) error {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open terminal control socket: %w", err)
	}
	parent := os.NewFile(uintptr(fds[0]), "terminal owner")
	child := os.NewFile(uintptr(fds[1]), "session")
	cmd.ExtraFiles = append([]*os.File{child}, cmd.ExtraFiles...)
	err = cmd.Start()
	_ = child.Close()
	if err != nil {
		_ = parent.Close()
		return fmt.Errorf("start session: %w", err)
	}
	// Send editor contents directly to the session. They must never
	// become command arguments or reach the network process in plaintext.
	if text != "" {
		if writeErr := json.NewEncoder(parent).Encode(text); writeErr != nil {
			err = fmt.Errorf("pass text to session: %w", writeErr)
		}
	}
	if err == nil {
		err = serveStops(parent, suspend)
	}
	_ = parent.Close()
	return errors.Join(err, cmd.Wait())
}

func serveStops(control *os.File, suspend func() error) error {
	var request [1]byte
	for {
		if _, err := io.ReadFull(control, request[:]); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return fmt.Errorf("read suspension request: %w", err)
		}
		if request[0] != 1 {
			return errors.New("unknown terminal request")
		}
		if err := suspend(); err != nil {
			return err
		}
		if _, err := control.Write(request[:]); err != nil {
			return fmt.Errorf("resume session: %w", err)
		}
	}
}
