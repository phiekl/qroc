// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

// Package receive transfers signed messages and file frames through a relay.
// The network process has no access to the files or the session keys.
package receive

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"pxy.se/go/croc-client/src/croc"

	"pxy.se/go/qroc"
	"pxy.se/go/qroc/cmd/qroc/internal/pretty"
	"pxy.se/go/qroc/cmd/qroc/internal/sandbox"
)

// ChildName identifies the croc process in argv[0].
const ChildName = "qroc (croc)"

// rejoinPause keeps well below the 30 joins a minute that croc's relays allow.
const rejoinPause = 3 * time.Second

// RejoinLimit is how long the croc process tries to get back into a room. The
// tests don't wait that long.
var RejoinLimit = 2 * time.Minute

// Transfer owns the network process for one session.
type Transfer struct {
	cmd     *exec.Cmd
	stop    func() bool
	stdin   io.WriteCloser
	stdout  io.ReadCloser
	stderr  bytes.Buffer
	control *os.File
}

// Start waits until the relay accepts the first room. The caller can
// give up network and file access for the rest of the session.
func Start(ctx context.Context, r qroc.Room) (*Transfer, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("find this program: %w", err)
	}
	t := &Transfer{cmd: exec.Command(self)}
	// The variables of this process may have secrets.
	t.cmd.Args[0] = ChildName
	t.cmd.Env = []string{}
	t.cmd.Stderr = &t.stderr
	stdin, err := t.cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("start receiving: %w", err)
	}
	t.stdin = stdin
	if t.stdout, err = t.cmd.StdoutPipe(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("start receiving: %w", err)
	}
	local, remote, err := socketPair()
	if err != nil {
		_ = stdin.Close()
		_ = t.stdout.Close()
		return nil, err
	}
	defer func() { _ = remote.Close() }()
	t.control = local
	t.cmd.ExtraFiles = []*os.File{remote}
	if err := t.cmd.Start(); err != nil {
		_ = local.Close()
		return nil, fmt.Errorf("start receiving: %w", err)
	}
	if err := json.NewEncoder(stdin).Encode(r); err != nil {
		return nil, errors.Join(fmt.Errorf("start receiving: %w", err), t.Close())
	}
	// Closing the pipe cancels croc even while it is joining a relay.
	t.CancelOn(ctx)
	if err := t.joined(); err != nil {
		return nil, errors.Join(err, t.Close())
	}
	return t, nil
}

func (t *Transfer) joined() error {
	var marker [1]byte
	if _, err := io.ReadFull(t.stdout, marker[:]); err != nil {
		return fmt.Errorf("join relay: %w", err)
	}
	if marker[0] != 1 {
		return errors.New("invalid relay response")
	}
	return nil
}

// Next joins the next room using the same relay addresses and password.
func (t *Transfer) Next(ctx context.Context, code string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := json.NewEncoder(t.stdin).Encode(command{Code: code}); err != nil {
		return fmt.Errorf("send room code: %w", err)
	}
	return t.joined()
}

// CancelOn switches from the pairing context to the monitored session.
// This lets the relay deliver a goodbye before its pipes close.
func (t *Transfer) CancelOn(ctx context.Context) {
	if t.stop != nil {
		t.stop()
	}
	t.stop = context.AfterFunc(ctx, func() {
		_ = t.stdin.Close()
		// A goodbye can overtake a scan that croc has acknowledged.
		// Drain that reply before the network process exits.
		if !errors.Is(context.Cause(ctx), qroc.ErrPeerClosed) {
			_ = t.stdout.Close()
		}
	})
}

// Close cancels reception and reaps the network process.
func (t *Transfer) Close() error {
	if t.stop != nil {
		t.stop()
	}
	_ = t.control.Close()
	_ = t.stdin.Close()
	_ = t.stdout.Close()
	if err := t.cmd.Wait(); err != nil {
		if message := strings.TrimSpace(t.stderr.String()); message != "" {
			if failure := ParseFailure(message); failure != nil {
				return failure
			}
			return errors.New(message)
		}
		return fmt.Errorf("receive: %w", err)
	}
	return nil
}

// Wait reads one bounded message. Cancelling the session closes the pipe. The
// error is qroc.ErrConnectionLost if the file connection is gone.
func (t *Transfer) Wait() ([]byte, error) {
	var size uint32
	if err := binary.Read(t.stdout, binary.BigEndian, &size); err != nil {
		return nil, fmt.Errorf("read transfer size: %w", err)
	}
	if size == 0 {
		return nil, fmt.Errorf("transfer files: %w", qroc.ErrConnectionLost)
	}
	if size > croc.MaxTextSize {
		return nil, errors.New("invalid transfer size")
	}
	text := make([]byte, size)
	if _, err := io.ReadFull(t.stdout, text); err != nil {
		return nil, fmt.Errorf("read transfer: %w", err)
	}
	return text, nil
}

// Failure carries a short explanation and the original network diagnostic
// on a single line.
type Failure struct {
	Title, Hint, Detail string
}

// Error returns the diagnostic for troubleshooting.
func (f *Failure) Error() string { return f.Detail }

// ReportFailure writes a network failure to the parent process. The
// original network error explains why the transfer pipe closed.
func ReportFailure(err error) bool {
	f, ok := errors.AsType[*Failure](err)
	return ok && json.NewEncoder(os.Stderr).Encode(f) == nil
}

// ParseFailure recognizes a diagnostic from the relay or session process.
func ParseFailure(message string) *Failure {
	var f Failure
	if json.Unmarshal([]byte(message), &f) != nil || f.Title == "" {
		return nil
	}
	return &f
}

// Classify the error before it crosses the pipe and loses its type.
// A broken connection during key exchange can also carry croc.ErrCode.
func explain(err error) error {
	diagnostic := fmt.Errorf("receive: %w", err)
	f := &Failure{Detail: pretty.Error(diagnostic), Hint: "Press Enter to start a new session, then scan the new pairing QR."}
	network, _ := errors.AsType[net.Error](err)
	switch {
	case errors.Is(err, croc.ErrPassword):
		f.Title = "Relay password rejected"
		f.Hint = "Check QROC_RELAY_PASSWORD before restarting QROC."
	case errors.Is(err, croc.ErrRelay):
		f.Title = "Could not join the relay"
		f.Hint = "Check your connection and press Enter to try again."
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF),
		errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		f.Title = "Connection lost"
	case network != nil && network.Timeout():
		f.Title = "Connection timed out"
	case errors.Is(err, qroc.ErrConnectionLost), errors.Is(err, croc.ErrNoSender),
		errors.Is(err, croc.ErrCode) && err != croc.ErrCode:
		f.Title = "Connection lost"
	case err == croc.ErrCode:
		f.Title = "Transfer codes do not match"
	default:
		return diagnostic
	}
	return f
}

// waitForText receives one text and calls o.Joined once. Croc's relays close a
// room after three hours, and the network can fail. As long as no sender has
// answered, the code still applies and it joins the same room again. It can
// meet its own old connection there, which the relay closes when it leaves.
func waitForText(ctx context.Context, o croc.Options, receive func(context.Context, croc.Options) (string, error)) (string, error) {
	report := o.Joined
	var lost time.Time
	for {
		var joined time.Time
		o.Joined = func() {
			joined = time.Now()
			if lost.IsZero() {
				report()
			}
		}
		text, err := receive(ctx, o)
		switch {
		case errors.Is(err, croc.ErrNoSender):
			// The limit goes on if the relay has closed the room again at once.
			if lost.IsZero() || time.Since(joined) > rejoinPause {
				lost = time.Now()
			}
		case !lost.IsZero() && joined.IsZero() && errors.Is(err, croc.ErrRelay) && !errors.Is(err, croc.ErrPassword):
			// The relay may be back in a moment.
		default:
			return text, err
		}
		if time.Since(lost)+rejoinPause > RejoinLimit {
			return "", err
		}
		select {
		case <-time.After(rejoinPause):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// Child is the child process. It receives only the relay settings and
// one room code at a time. It never receives either private key.
func Child() int {
	if err := child(); err != nil {
		if !ReportFailure(err) {
			fmt.Fprintln(os.Stderr, err)
		}
		return 1
	}
	return 0
}

func child() error {
	in := json.NewDecoder(os.Stdin)
	var r qroc.Room
	if err := in.Decode(&r); err != nil {
		return fmt.Errorf("read request: %w", err)
	}
	if err := sandbox.Relay(); err != nil {
		return fmt.Errorf("restrict the process that receives: %w", err)
	}

	// The session process handles terminal signals. Keep its relay
	// available for a final control message until it closes the pipes.
	// The parent can also close stdout while we write a final reply.
	signal.Ignore(os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGPIPE)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go serveControl(ctx, r)
	// The parent closes stdin to cancel even while croc is waiting.
	codes := make(chan command)
	go func() {
		defer cancel()
		for {
			var code command
			if err := in.Decode(&code); err != nil {
				return
			}
			select {
			case codes <- code:
			case <-ctx.Done():
				return
			}
		}
	}()
	options := croc.Options{Relays: r.Relays, Password: r.Password, Code: r.Code}
	options.Joined = func() {
		if _, err := os.Stdout.Write([]byte{1}); err != nil {
			cancel()
		}
	}
	var stream qroc.Stream
	defer func() {
		if stream != nil {
			_ = stream.Close()
		}
	}()
	next := command{Code: r.Code}
	for {
		var data []byte
		var err error
		switch {
		case next.Room != "":
			stream, err = qroc.OpenStream(ctx, qroc.Room{
				Relays: r.Relays, Password: r.Password, Code: next.Room, Passphrase: next.Passphrase,
			})
		case next.Code != "":
			options.Code = next.Code
			var text string
			text, err = waitForText(ctx, options, croc.Receive)
			data = []byte(text)
		case stream == nil:
			return errors.New("no file room")
		case next.End:
			err = stream.Close()
			stream = nil
		case next.Read:
			data, err = stream.ReadFrame()
		default:
			err = stream.WriteFrame(next.Data)
		}
		// Croc can finish receiving a message while stdin closes.
		if ctx.Err() != nil && (next.Code == "" || err != nil) {
			return nil
		}
		if err != nil {
			if stream != nil || next.Room != "" {
				// The phone's goodbye can arrive just after the file
				// connection breaks. Keep forwarding control messages
				// until the parent closes stdin or the goodbye expires.
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(time.Second):
				}
				reportLost(ctx, codes)
			}
			return explain(err)
		}
		if err := writeReply(data); err != nil {
			if errors.Is(err, syscall.EPIPE) {
				return nil
			}
			return err
		}
		select {
		case next = <-codes:
		case <-ctx.Done():
			return nil
		}
	}
}

// reportLost tells the parent that the file connection is gone, also in reply
// to any later command. The parent tells the phone about it through the control
// connection, which has to work until the parent closes stdin.
func reportLost(ctx context.Context, codes <-chan command) {
	for {
		_ = binary.Write(os.Stdout, binary.BigEndian, uint32(0))
		select {
		case <-codes:
		case <-ctx.Done():
			return
		}
	}
}

func writeReply(data []byte) error {
	if data == nil {
		data = []byte{1}
	}
	if err := binary.Write(os.Stdout, binary.BigEndian, uint32(len(data))); err != nil {
		return fmt.Errorf("write transfer size: %w", err)
	}
	if _, err := os.Stdout.Write(data); err != nil {
		return fmt.Errorf("write transfer: %w", err)
	}
	return nil
}

// Each operation has one bounded response. The relay process gets only
// the room name, its passphrase, encrypted frames and receipts.
type command struct {
	Code, Room, Passphrase string
	Read, End              bool
	Data                   []byte
}

type stream struct{ t *Transfer }

// OpenStream asks the existing network process to join a file room. It returns
// when the phone is there too.
func (t *Transfer) OpenStream(ctx context.Context, room qroc.Room) (qroc.Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := stream{t}
	if err := s.do(command{Room: room.Code, Passphrase: room.Passphrase}); err != nil {
		return nil, err
	}
	return s, nil
}

func (s stream) do(cmd command) error {
	if err := json.NewEncoder(s.t.stdin).Encode(cmd); err != nil {
		return fmt.Errorf("send file command: %w", err)
	}
	data, err := s.t.Wait()
	if err != nil {
		return err
	}
	if !bytes.Equal(data, []byte{1}) {
		return errors.New("invalid file command reply")
	}
	return nil
}

func (s stream) WriteFrame(data []byte) error { return s.do(command{Data: data}) }
func (s stream) Close() error                 { return s.do(command{End: true}) }
func (s stream) ReadFrame() ([]byte, error) {
	if err := json.NewEncoder(s.t.stdin).Encode(command{Read: true}); err != nil {
		return nil, fmt.Errorf("read file command: %w", err)
	}
	return s.t.Wait()
}
