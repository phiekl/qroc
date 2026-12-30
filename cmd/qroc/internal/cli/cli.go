// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

// Package cli runs a fresh QROC session in a terminal.
package cli

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
	"golang.org/x/term"

	"pxy.se/go/qroc"
	"pxy.se/go/qroc/cmd/qroc/internal/pretty"
	"pxy.se/go/qroc/cmd/qroc/internal/receive"
	"pxy.se/go/qroc/cmd/qroc/internal/tui"
)

// The terminal owner names the session process after what it passes on.
const (
	sessionChild = "qroc (session)"
	textChild    = "qroc (text session)"
	savingChild  = "qroc (session with scan directory)"
)

// The session process ends with these when it needs the terminal owner to act.
const (
	restart = 3
	quit    = 4
	changed = 5
)

const help = `usage: qroc [--] [files...]
       qroc --text [message]

Run qroc without arguments to receive QR scans, text and files from your phone.
Pass file paths to review and send files. Use -- before a name like --help.
Scan the pairing QR and the verification QR with QROC on your phone.

options:
      --text     edit and send text to your phone (Ctrl+S to pair)
                 omit the message to keep it out of shell history
  -h, --help     show this help and exit
      --version  show the QROC version and exit

environment:
  QROC_RELAY           private relay host and optional port (default 9009)
  QROC_RELAY_PASSWORD  password for the private relay
`

// Make sets version from the same Git tags as the Android app. A program that
// go install has built gets it from the module.
var version string

func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return strings.TrimPrefix(info.Main.Version, "v")
	}
	return "(devel)"
}

func printInfo(text string) int {
	if _, err := fmt.Print(text); err != nil {
		fmt.Fprintln(os.Stderr, "Write to standard output:", err)
		return 1
	}
	return 0
}

// Run does the work of this process. The program starts itself again under
// other names for each session and for the network.
func Run(ctx context.Context, args []string) int {
	switch os.Args[0] {
	case receive.ChildName:
		return receive.Child()
	case sessionChild, textChild, savingChild:
		return inTerminal(ctx, func(ctx context.Context) int { return runChild(ctx, args) })
	default:
		return runCommand(ctx, args)
	}
}

// inTerminal calls action with a context that ends when a signal arrives.
func inTerminal(ctx context.Context, action func(context.Context) int) int {
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		fmt.Fprintln(os.Stderr, "Run qroc in a terminal.")
		return 2
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGHUP, syscall.SIGTERM)
	defer stop()
	return action(ctx)
}

func exitCode(err error) int {
	if err != nil {
		fmt.Fprintln(os.Stderr, pretty.Error(err))
		return 1
	}
	return 0
}

// runCommand handles the options of the program that the user started.
func runCommand(ctx context.Context, args []string) int {
	var draft *string
	if len(args) > 0 {
		switch args[0] {
		case "--help", "-h":
			return printInfo(help)
		case "--version":
			return printInfo("QROC " + buildVersion() + "\n")
		case "--text":
			if len(args) > 2 {
				fmt.Fprintln(os.Stderr, "Usage: qroc --text [message]")
				return 2
			}
			draft = new(string)
			if len(args) == 2 {
				*draft = args[1]
				if !utf8.ValidString(*draft) || len(*draft) > qroc.MaxTextBytes {
					fmt.Fprintf(os.Stderr, "Use up to %d bytes of UTF-8 text.\n", qroc.MaxTextBytes)
					return 2
				}
			}
			args = nil
		case "--":
			args = args[1:]
		}
	}
	return inTerminal(ctx, func(ctx context.Context) int {
		// The shell may have left files open, which are none of the business
		// of the sessions and the croc process. Linux has this since 5.11.
		_ = unix.CloseRange(3, math.MaxInt32, unix.CLOSE_RANGE_CLOEXEC)
		var selected inputs
		defer selected.close()
		if err := selected.open(args); err != nil {
			return exitCode(err)
		}
		return exitCode(tui.Open(func(suspend func() error) error {
			return ownTerminal(ctx, suspend, args, &selected, draft)
		}))
	})
}

// ownTerminal starts one session after another until the user quits. It
// never receives the session keys or scan contents.
func ownTerminal(ctx context.Context, suspend func() error, args []string, selected *inputs, draft *string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find this program: %w", err)
	}
	filesChanged := false
	for first := true; ; first = false {
		// The first open happens before the terminal switches screens.
		// A later session must pick up files replaced by a rename.
		if !first {
			if err := selected.open(args); err != nil {
				return err
			}
		}
		var text string
		if draft != nil {
			if err := tui.EditText(ctx, suspend, draft); err != nil {
				return err
			}
			text = *draft
		}
		if len(args) > 0 {
			err := tui.ReviewFiles(ctx, suspend, selected.review(), filesChanged)
			filesChanged = false
			if err == nil && selected.replaced() {
				// Opening the paths again also reports a missing file.
				filesChanged, err = true, tui.ErrRestart
			}
			if err != nil {
				if errors.Is(err, tui.ErrRestart) {
					selected.close()
					continue
				}
				return err
			}
		}
		cmd := exec.CommandContext(ctx, self, selected.arguments()...)
		// Give the child a chance to notify the phone on terminal hangup.
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		cmd.WaitDelay = 3 * time.Second
		cmd.Args[0] = sessionChild
		cmd.ExtraFiles = selected.files
		cmd.Stdin, cmd.Stdout = os.Stdin, os.Stdout
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		var diag strings.Builder
		cmd.Stderr = &diag
		err := startSession(cmd, suspend, text)
		selected.close()
		if err == nil {
			if len(args) == 0 && draft == nil {
				return nil
			}
			if err := tui.Sent(ctx, suspend, len(args)); !errors.Is(err, tui.ErrRestart) {
				return err
			}
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if cmd.ProcessState == nil {
			return fmt.Errorf("start session: %w", err)
		}
		switch cmd.ProcessState.ExitCode() {
		case quit:
			return tui.ErrQuit
		case restart:
			continue
		case changed:
			filesChanged = true
			continue
		}
		message := strings.TrimSpace(diag.String())
		if message == "" {
			message = err.Error()
		}
		var title, hint string
		if failure := receive.ParseFailure(message); failure != nil {
			title, hint, message = failure.Title, failure.Hint, failure.Detail
		}
		if err := tui.Failed(ctx, suspend, title, hint, message); !errors.Is(err, tui.ErrRestart) {
			return err
		}
	}
}

// startSession runs the session process and waits for it to end. If the
// temporary directory is unavailable, the session can still receive scans.
func startSession(cmd *exec.Cmd, suspend func() error, text string) error {
	if text != "" {
		cmd.Args[0] = textChild
	} else if len(cmd.Args) == 1 {
		dir, remove := sessionDirectory()
		defer remove()
		if dir != nil {
			defer func() { _ = dir.Close() }()
			cmd.Args[0] = savingChild
			cmd.ExtraFiles = []*os.File{dir}
		}
	}
	return supervise(cmd, suspend, text)
}

// sessionDirectory makes a private directory for what the phone sends. It
// returns nil if that fails. Only the terminal owner needs access to the
// parent directory, which remove uses.
func sessionDirectory() (dir *os.File, remove func()) {
	name, err := os.MkdirTemp("", "qroc-")
	if err != nil {
		return nil, func() {}
	}
	remove = func() {
		// A single rmdir leaves saved files and their directory intact.
		if err := unix.Rmdir(name); err != nil && !errors.Is(err, unix.ENOTEMPTY) && !errors.Is(err, unix.ENOENT) {
			fmt.Fprintln(os.Stderr, "Could not remove the temporary directory:", pretty.Escape(err.Error()))
		}
	}
	fd, err := unix.Open(name, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, remove
	}
	dir = os.NewFile(uintptr(fd), name)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&0o077 != 0 {
		_ = dir.Close()
		return nil, remove
	}
	return dir, remove
}
