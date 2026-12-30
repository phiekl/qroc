// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package cli

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"

	"pxy.se/go/qroc"
	"pxy.se/go/qroc/cmd/qroc/internal/receive"
	"pxy.se/go/qroc/cmd/qroc/internal/sandbox"
	"pxy.se/go/qroc/cmd/qroc/internal/tui"
)

// runChild is the session process. It gets only file sizes and paths as
// arguments, and its exit code tells the terminal owner what to do next.
func runChild(ctx context.Context, args []string) int {
	// Neither descriptor belongs to the relay.
	unix.CloseOnExec(3)
	control := os.NewFile(3, "terminal control")
	defer func() { _ = control.Close() }()
	var text string
	var dir *os.File
	switch os.Args[0] {
	case textChild:
		// Consume the entire line before reusing this socket for Ctrl+Z.
		line, err := bufio.NewReader(control).ReadBytes('\n')
		if err != nil || json.Unmarshal(line, &text) != nil || text == "" {
			fmt.Fprintln(os.Stderr, "Could not read the message.")
			return 1
		}
	case savingChild:
		unix.CloseOnExec(4)
		if name, err := os.Readlink("/proc/self/fd/4"); err == nil {
			dir = os.NewFile(4, name)
			defer func() { _ = dir.Close() }()
		}
	}
	err := tui.Wait(ctx, func() error { return requestStop(control) }, func(ctx context.Context, task *tui.Task) error {
		return session(ctx, task, dir, args, text)
	})
	switch {
	case errors.Is(err, qroc.ErrDeclined):
		fmt.Fprintln(os.Stderr, "The phone declined the file offer.")
		return 1
	case errors.Is(err, qroc.ErrPeerClosed):
		fmt.Fprintln(os.Stderr, "The phone ended the session.")
		return 1
	case errors.Is(err, qroc.ErrConnectionLost):
		fmt.Fprintln(os.Stderr, "Connection lost. Press Enter to start a new session, then scan the new pairing QR.")
		return 1
	case receive.ReportFailure(err):
		return 1
	case errors.Is(err, tui.ErrRestart):
		return restart
	case errors.Is(err, tui.ErrQuit):
		return quit
	case errors.Is(err, errChanged):
		return changed
	default:
		return exitCode(err)
	}
}

var showQR = (*tui.Task).ShowQR

func session(ctx context.Context, task *tui.Task, dir *os.File, args []string, text string) (err error) {
	inputs, err := inheritedInputs(args)
	if err != nil {
		return err
	}
	defer inputs.close()
	if len(args) > 0 {
		if err := inputs.read(task); err != nil {
			return err
		}
	}
	var transfer *receive.Transfer
	var live context.Context
	defer func() {
		if transfer != nil {
			// If croc has failed, only its process knows why.
			err = cmp.Or(transfer.Close(), err)
		}
		if live == nil || err == nil {
			return
		}
		switch cause := context.Cause(live); cause {
		case qroc.ErrPeerClosed, qroc.ErrConnectionLost:
			err = cause
		}
	}()
	transport := func(ctx context.Context, room qroc.Room, joined func() error) ([]byte, error) {
		if transfer == nil {
			t, err := receive.Start(ctx, room)
			if err != nil {
				return nil, err
			}
			// Load the local time zone before giving up file access. The
			// library generates the age key only after we call joined.
			_, _ = time.Now().Zone()
			if err := sandbox.Offline(dir); err != nil {
				return nil, errors.Join(fmt.Errorf("restrict the session: %w", err), t.Close())
			}
			transfer = t
		} else if err := transfer.Next(ctx, room.Code); err != nil {
			return nil, err
		}
		if err := joined(); err != nil {
			return nil, err
		}
		return transfer.Wait()
	}
	computer, err := qroc.NewComputer(qroc.Options{
		Relay: os.Getenv("QROC_RELAY"), Password: os.Getenv("QROC_RELAY_PASSWORD"), Transport: transport,
		Send: len(args) > 0 || text != "",
		OpenControl: func(ctx context.Context, room qroc.Room) (qroc.Stream, error) {
			return transfer.OpenControl(ctx, room)
		},
		OpenStream: func(ctx context.Context, room qroc.Room) (qroc.Stream, error) {
			return transfer.OpenStream(ctx, room)
		},
	})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, computer.Close()) }()
	if err := computer.Pair(ctx, func(qr qroc.QR) error {
		return showQR(task, qr)
	}); err != nil {
		return err
	}
	live, err = computer.Watch(ctx)
	if err != nil {
		return err
	}
	transfer.CancelOn(live)

	if text != "" {
		if err := task.SendingText(); err != nil {
			return err
		}
		return computer.SendText(live, text)
	}
	if len(args) > 0 {
		return inputs.send(live, computer, task)
	}
	if err := task.Session(computer.Relay(), dir); err != nil {
		return err
	}
	sink := destination(dir, task)
	for {
		text, err := computer.ReceiveItem(live, sink)
		if err != nil {
			return err
		}
		if text == nil {
			continue
		}
		if err := task.Scan(text, time.Now()); err != nil {
			return err
		}
	}
}
