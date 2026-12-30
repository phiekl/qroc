// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"filippo.io/age"
	"filippo.io/age/armor"
	"pxy.se/go/croc-client/src/codephrase"
	"pxy.se/go/croc-client/src/comm"
	"pxy.se/go/croc-client/src/croc"
	"pxy.se/go/croc-client/src/relaytest"
	"pxy.se/go/croc-client/src/tcp"
	"pxy.se/go/qroc"
	"pxy.se/go/ssh-sign/pkg/sshsig"
)

const (
	relayPassword = "relay-password"
	timeout       = 30 * time.Second
)

// TestMain lets the test binary stand in for sender.
func TestMain(m *testing.M) {
	if os.Getenv("QROC_TEST_SENDER") != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

func startRelay(t *testing.T) string { return relaytest.Start(t, relayPassword, 1) }

func receive(t *testing.T, relay, code string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	return croc.Receive(ctx, croc.Options{Relays: []string{relay}, Password: relayPassword, Code: code})
}

// These are the fields exchanged with Android. Unexpected fields in a
// response could leak keys, relay passwords or room codes.
type request struct {
	Relays       []string    `json:"relays"`
	Invitation   string      `json:"invitation,omitempty"`
	Verification string      `json:"verification,omitempty"`
	Data         []byte      `json:"data,omitempty"`
	Upload       []qroc.File `json:"upload,omitempty"`
	Download     bool        `json:"download,omitempty"`
}

type event struct {
	Sent        bool   `json:"sent"`
	Error       string `json:"error"`
	RelayFailed bool   `json:"relay_failed"`
	TimedOut    bool   `json:"timed_out"`
	Mismatch    bool   `json:"mismatch"`
	Unsent      bool   `json:"unsent"`
}

const introCode = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"

// invitation lets tests join just the introduction room, for example to
// check what happens when the peer disconnects before the transfer.
func invitation(t *testing.T, addr string) (request, *age.HybridIdentity) {
	t.Helper()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return request{
		Relays: []string{addr},
		Invitation: fmt.Sprintf("QROC-SESSION1 PRIVATE %s %s ZYXWVUTSRQPONMLKJIHGFEDCBA %s %X %s",
			addr, introCode, introCode, relayPassword, strings.ToUpper(id.Recipient().String())),
	}, id
}

func checkIntroduction(t *testing.T, text string, id *age.HybridIdentity) {
	t.Helper()
	received := []byte(text)
	end := bytes.Index(received, []byte(armor.Footer+"\n"))
	if end < 0 {
		t.Fatal("expected an encrypted introduction")
	}
	end += len(armor.Footer) + 1
	sig, err := sshsig.SignatureRead(bytes.NewReader(received[end:]))
	if err != nil {
		t.Fatal(err)
	}
	if sig.Namespace != "pair@qroc.pxy.se" {
		t.Fatal("wrong namespace")
	}
	if err := sshsig.SignatureVerify(bytes.NewReader(received[:end]), sig); err != nil {
		t.Fatal(err)
	}
	plain, err := age.Decrypt(armor.NewReader(bytes.NewReader(received[:end])), id)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := io.ReadAll(plain)
	if err != nil || string(opened) != "qroc pairing v1 "+introCode {
		t.Fatalf("wrong introduction %q, %v", opened, err)
	}
}

// sender represents a running copy of the phone helper.
type sender struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	lines *bufio.Scanner
}

func startSender(t *testing.T) *sender {
	t.Helper()
	s := &sender{cmd: command(t)}
	stdin, err := s.cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	s.stdin = stdin
	stdout, err := s.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	s.lines = bufio.NewScanner(stdout)
	s.lines.Buffer(nil, 1<<20)
	s.cmd.Stderr = &failOnWrite{t: t}
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if s.cmd.ProcessState == nil {
			_ = s.cmd.Process.Kill()
			_ = s.cmd.Wait()
		}
	})
	return s
}

func (s *sender) write(t *testing.T, req request) {
	t.Helper()
	if err := json.NewEncoder(s.stdin).Encode(req); err != nil {
		t.Fatal(err)
	}
}

// failOnWrite fails the test if the helper writes anything, as only a user in a
// terminal would see it.
type failOnWrite struct{ t *testing.T }

func (w *failOnWrite) Write(p []byte) (int, error) {
	w.t.Errorf("unexpected output on stderr: %q", p)
	return len(p), nil
}

// command returns a command that runs the helper in a directory of its own,
// which is also the one for temporary files.
func command(t *testing.T) *exec.Cmd {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, self)
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "QROC_TEST_SENDER=1", "TMPDIR="+cmd.Dir)
	return cmd
}

// respond answers an event during a file transfer.
func (s *sender) respond(t *testing.T, field string, value any) {
	t.Helper()
	if err := json.NewEncoder(s.stdin).Encode(map[string]any{field: value}); err != nil {
		t.Fatal(err)
	}
}

// decode reads the next event, which can only have the fields of e.
func (s *sender) decode(t *testing.T, e any) {
	t.Helper()
	if !s.lines.Scan() {
		t.Fatalf("sender ended without another event: %v", s.lines.Err())
	}
	decoder := json.NewDecoder(bytes.NewReader(s.lines.Bytes()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(e); err != nil {
		t.Fatalf("read %.200q: %v", s.lines.Text(), err)
	}
}

func (s *sender) next(t *testing.T) (e event) {
	t.Helper()
	s.decode(t, &e)
	return e
}

func (s *sender) sent(t *testing.T) {
	t.Helper()
	if e := s.next(t); e != (event{Sent: true}) {
		t.Fatalf("expected sent, got %+v", e)
	}
}

func (s *sender) finish(t *testing.T, success bool) {
	t.Helper()
	if success {
		if err := s.stdin.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if s.lines.Scan() {
		t.Errorf("unexpected extra response: %q", s.lines.Text())
	}
	if err := s.lines.Err(); err != nil {
		t.Error(err)
	}
	if err := s.cmd.Wait(); (err == nil) != success || s.cmd.ProcessState.ExitCode() < 0 {
		t.Errorf("unexpected exit status: %v", err)
	}
	if entries, err := os.ReadDir(s.cmd.Dir); err != nil || len(entries) != 0 {
		t.Errorf("left %v behind: %v", entries, err)
	}
}

func (s *sender) failed(t *testing.T) event {
	t.Helper()
	e := s.next(t)
	if e.Sent || e.Error == "" {
		t.Fatalf("expected failure, got %+v", e)
	}
	s.finish(t, false)
	return e
}

// join takes the receiver's place at the relay without knowing the whole code.
func join(t *testing.T, relay, code string) *comm.Comm {
	t.Helper()
	parts, err := codephrase.Parse(code)
	if err != nil {
		t.Fatal(err)
	}
	c, err := comm.Dial(t.Context(), relay, timeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if _, err := tcp.Join(t.Context(), c, relayPassword, parts.RoomName); err != nil {
		t.Fatal(err)
	}
	return c
}

func pair(t *testing.T, ctx context.Context, relay string) (*sender, *qroc.Computer, []string) {
	t.Helper()
	return pairMode(t, ctx, relay, false)
}

func pairMode(t *testing.T, ctx context.Context, relay string, download bool) (*sender, *qroc.Computer, []string) {
	t.Helper()
	c, err := qroc.NewComputer(qroc.Options{Relay: relay, Password: relayPassword, Send: download})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	s := startSender(t)
	addresses := []string{relay}
	if err := c.Pair(ctx, func(qr qroc.QR) error {
		if qr.Verification {
			s.sent(t)
			s.write(t, request{Relays: addresses, Verification: qr.Text})
		} else {
			s.write(t, request{Relays: addresses, Invitation: qr.Text})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.sent(t)
	return s, c, addresses
}

// TestSend runs one helper process for both QR codes and multiple scans.
func TestSend(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	s, c, addresses := pair(t, ctx, startRelay(t))
	for _, text := range []string{
		" \t{\"url\":\"https://example.com/?code=1234&x=y\"}\r\n",
		`"åäö 漢字 🐊"`, `"--help"`, "true", "plain text", "qroc files v1 0\nnot an offer", strings.Repeat("1234567890", 708),
	} {
		s.write(t, request{Relays: addresses, Data: []byte(text)})
		got, err := c.Receive(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != text {
			t.Fatalf("received %q, want %q", got, text)
		}
		s.sent(t)
	}
	s.finish(t, true)
}

type forwarder struct {
	addr   string
	silent atomic.Bool
	// lost is the reply that the helper doesn't get when it joins a room.
	// The helper asks for the room after reply 1 and enters it with reply 3.
	// Nothing is lost when it is 0.
	lost atomic.Int32
}

// startForwarder lets a test interrupt the connection at different stages.
func startForwarder(t *testing.T, relay string) *forwarder {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	f := &forwarder{addr: l.Addr().String()}
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return // The test has ended.
			}
			context.AfterFunc(t.Context(), func() { _ = in.Close() })
			if f.silent.Load() {
				continue
			}
			out, err := net.Dial("tcp", relay)
			if err != nil {
				_ = in.Close()
				continue
			}
			if lost := f.lost.Load(); lost > 0 {
				go loseReply(t, in, out, lost)
				continue
			}
			for _, way := range [][2]net.Conn{{in, out}, {out, in}} {
				go func() {
					_, _ = io.Copy(way[0], way[1])
					_ = way[0].Close()
				}()
			}
		}
	}()
	return f
}

// loseReply answers a ping. When the helper joins a room, it passes on the
// replies before the lost one. It closes both connections at that point,
// which also stops the copy to the relay.
func loseReply(t *testing.T, in, out net.Conn, lost int32) {
	defer func() { _ = in.Close(); _ = out.Close() }()
	go func() { _, _ = io.Copy(out, in) }()
	from, to := comm.New(out), comm.New(in)
	for i := int32(1); ; i++ {
		b, err := from.ReceiveWithDeadlineLimit(time.Now().Add(5*time.Second), 64<<10)
		if err != nil {
			t.Errorf("read relay reply: %v", err)
			return
		}
		pong := string(b) == "pong"
		if i == lost && !pong {
			return
		}
		if err := to.Send(b); err != nil {
			t.Errorf("forward relay reply: %v", err)
			return
		}
		if pong {
			return
		}
	}
}

// TestRetryScan checks that the session goes on with any scan after the relay
// refused a connection, failed to answer a ping or closed the connection
// before the helper asked for a room. Losing the reply to that request ends
// the session.
func TestRetryScan(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	f := startForwarder(t, startRelay(t))
	relay := f.addr
	s, c, addresses := pair(t, ctx, relay)
	refused := strings.Replace(relay, "127.0.0.1", "127.0.0.2", 1)
	s.write(t, request{Relays: []string{refused}, Data: []byte("1")})
	if e := s.next(t); !e.Unsent || !e.RelayFailed || e.TimedOut || !strings.Contains(e.Error, "refused") {
		t.Fatalf("expected a refused connection, got %+v", e)
	}
	f.silent.Store(true)
	s.write(t, request{Relays: addresses, Data: []byte("2")})
	if e := s.next(t); !e.Unsent || !e.RelayFailed || !e.TimedOut {
		t.Fatalf("expected a timeout, got %+v", e)
	}
	f.silent.Store(false)
	f.lost.Store(1)
	s.write(t, request{Relays: addresses, Data: []byte("3")})
	if e := s.next(t); !e.Unsent || !e.RelayFailed || e.TimedOut {
		t.Fatalf("expected a retry before the room request, got %+v", e)
	}
	f.lost.Store(0)
	s.write(t, request{Relays: addresses, Data: []byte("4")})
	if got, err := c.Receive(ctx); err != nil || string(got) != "4" {
		t.Fatalf("received %q, %v", got, err)
	}
	s.sent(t)
	// The relay has admitted the helper, but the reply never arrives.
	f.lost.Store(3)
	s.write(t, request{Relays: addresses, Data: []byte("5")})
	if e := s.next(t); e.Unsent || e.Sent || !strings.Contains(e.Error, "pair again") || !e.RelayFailed {
		t.Fatalf("expected a lost reply to end the session, got %+v", e)
	}
	s.finish(t, false)
}

func TestEmptyScan(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	s, _, addresses := pair(t, ctx, startRelay(t))
	s.write(t, request{Relays: addresses})
	if e := s.failed(t); !strings.Contains(e.Error, "expected a scan") {
		t.Errorf("expected a scan error, got %+v", e)
	}
}

func TestWrongVerification(t *testing.T) {
	t.Parallel()
	relay := startRelay(t)
	req, id := invitation(t, relay)
	s := startSender(t)
	s.write(t, req)
	got, err := receive(t, relay, introCode)
	if err != nil {
		t.Fatal(err)
	}
	checkIntroduction(t, got, id)
	s.sent(t)
	s.write(t, request{Relays: req.Relays, Verification: "QROC1:" + strings.Repeat("0", 60)})
	if e := s.failed(t); !e.Mismatch || e.RelayFailed {
		t.Fatalf("expected a verification mismatch, got %+v", e)
	}
}

func TestSecondRelayAddress(t *testing.T) {
	t.Parallel()
	relay := startRelay(t)
	req, id := invitation(t, relay)
	req.Relays = []string{strings.Replace(relay, "127.0.0.1", "127.0.0.2", 1), relay}
	s := startSender(t)
	s.write(t, req)
	got, err := receive(t, relay, introCode)
	if err != nil {
		t.Fatal(err)
	}
	checkIntroduction(t, got, id)
	s.sent(t)
	s.write(t, request{Relays: req.Relays, Data: []byte("true")})
	if e := s.failed(t); !strings.Contains(e.Error, "verification") {
		t.Errorf("accepted a scan before verification: %+v", e)
	}
}

func TestWrongCode(t *testing.T) {
	t.Parallel()
	relay := startRelay(t)
	req, _ := invitation(t, relay)
	s := startSender(t)
	s.write(t, req)
	// The first four bytes must match for both sides to join the same room.
	got, err := receive(t, relay, introCode[:20]+"AAAAAA")
	if err == nil || got != "" {
		t.Errorf("received %q and %v with a wrong code", got, err)
	}
	if e := s.failed(t); !strings.Contains(e.Error, "different codes") || e.RelayFailed {
		t.Errorf("last event = %+v, want an error about the code", e)
	}
}

// TestPeerLeaves checks that the sender goes on waiting when the relay closes
// its connection, as the other one in the room has left before the transfer.
func TestPeerLeaves(t *testing.T) {
	t.Parallel()
	relay := startRelay(t)
	req, id := invitation(t, relay)
	s := startSender(t)
	s.write(t, req)
	waitForConnection(t, s.cmd.Process.Pid)
	join(t, relay, introCode).Close()

	// The relay refuses a receiver until it has noticed.
	var got string
	err := errors.New("not tried")
	for i := 0; i < 20 && err != nil; i++ {
		time.Sleep(250 * time.Millisecond)
		got, err = receive(t, relay, introCode)
	}
	if err != nil {
		t.Fatal(err)
	}
	checkIntroduction(t, got, id)
	s.sent(t)
	if err := s.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	s.failed(t)
}

func TestUnusableRelay(t *testing.T) {
	listen := func(t *testing.T, handle func(*comm.Comm)) string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		go func() {
			for {
				conn, err := l.Accept()
				if err != nil {
					return // The test has ended.
				}
				c := comm.New(conn)
				t.Cleanup(c.Close)
				go handle(c)
			}
		}()
		return l.Addr().String()
	}
	pong := func(c *comm.Comm) {
		// Closing with something unread would reset the connection.
		if message, _ := c.Receive(10_000); string(message) == "ping" {
			_ = c.Send([]byte("pong"))
		}
	}
	tests := []struct {
		name  string
		relay func(*testing.T) string
		want  string
	}{
		{"wrong password", startRelay, "did not accept its password"},
		{"closed port", closedPort, "refused"},
		{"silent port", func(t *testing.T) string {
			return listen(t, func(*comm.Comm) {})
		}, "did not answer in time"},
		{"silent after the ping", func(t *testing.T) string {
			return listen(t, pong)
		}, "did not answer in time"},
		{"hangs up after the ping", func(t *testing.T) string {
			return listen(t, func(c *comm.Comm) { pong(c); c.Close() })
		}, "EOF"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			req, _ := invitation(t, tt.relay(t))
			req.Invitation = strings.Replace(req.Invitation, fmt.Sprintf("%X", relayPassword), fmt.Sprintf("%X", "wrong"), 1)
			s := startSender(t)
			s.write(t, req)
			e := s.next(t)
			if !strings.Contains(e.Error, tt.want) || !e.RelayFailed {
				t.Errorf("last event = %+v, want an error with %q", e, tt.want)
			}
			if want := tt.name == "silent port"; e.TimedOut != want {
				t.Errorf("timed out = %t, want %t", e.TimedOut, want)
			}
			if e.TimedOut {
				// A permission retry must keep the original transfer.
				s.write(t, request{Relays: req.Relays, Data: []byte("true")})
				if e := s.failed(t); !strings.Contains(e.Error, "same transfer") {
					t.Errorf("unexpected retry error: %+v", e)
				}
			} else {
				s.finish(t, false)
			}
			if took := time.Since(start); took > 20*time.Second {
				t.Errorf("took %s", took)
			}
		})
	}
}

// TestTimeoutOfOneAddress checks that a timeout shows although the relay's other
// address has failed at once, as IPv6 does on a network without it.
func TestTimeoutOfOneAddress(t *testing.T) {
	t.Parallel()
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Close() })
	relay := silent.Addr().String()
	req, _ := invitation(t, relay)
	req.Relays = []string{strings.Replace(relay, "127.0.0.1", "127.0.0.2", 1), relay}
	s := startSender(t)
	s.write(t, req)
	if e := s.next(t); !e.RelayFailed || !e.TimedOut {
		t.Fatalf("event = %+v, want a timeout", e)
	}
	// The app resolved the relay again after asking for permission.
	// Only the address that refuses the connection remains.
	req.Relays = req.Relays[:1]
	s.write(t, req)
	if e := s.failed(t); !e.RelayFailed || e.TimedOut || !strings.Contains(e.Error, "refused") {
		t.Fatalf("expected a fresh ping to the remaining address, got %+v", e)
	}
}

func TestInvalidRequest(t *testing.T) {
	req, _ := invitation(t, "127.0.0.1:9009")
	public := strings.Replace(req.Invitation, "PRIVATE", "PUBLIC", 1)
	public = strings.Replace(public, fmt.Sprintf("%X", relayPassword), "-", 1)
	for _, tt := range []struct {
		name string
		req  request
	}{
		{"missing endpoints", request{Invitation: req.Invitation}},
		{"host name", request{Invitation: req.Invitation, Relays: []string{"example.org:9009"}}},
		{"wrong port", request{Invitation: req.Invitation, Relays: []string{"127.0.0.1:9010"}}},
		{"local address on public relay", request{Invitation: public, Relays: req.Relays}},
		{"two operations", request{Invitation: req.Invitation, Data: []byte("true"), Relays: req.Relays}},
		{"missing invitation", request{Data: []byte("true"), Relays: req.Relays}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := startSender(t)
			s.write(t, tt.req)
			if e := s.failed(t); e.RelayFailed {
				t.Errorf("attempted a transfer with invalid input: %+v", e)
			}
		})
	}
}

func TestOtherVersion(t *testing.T) {
	req, _ := invitation(t, "127.0.0.1:9009")
	req.Invitation = strings.Replace(req.Invitation, "1 ", "2 ", 1)
	s := startSender(t)
	s.write(t, req)
	if e := s.failed(t); e.RelayFailed || !strings.Contains(e.Error, qroc.ErrVersion.Error()) {
		t.Errorf("got %+v, want %q", e, qroc.ErrVersion)
	}
}

func TestCancel(t *testing.T) {
	tests := []struct {
		name   string
		cancel func(*sender) error
	}{
		{"closed stdin", func(s *sender) error { return s.stdin.Close() }},
		{"SIGTERM", func(s *sender) error { return s.cmd.Process.Signal(syscall.SIGTERM) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req, _ := invitation(t, startRelay(t))
			s := startSender(t)
			s.write(t, req)
			waitForConnection(t, s.cmd.Process.Pid)
			if err := tt.cancel(s); err != nil {
				t.Fatal(err)
			}
			s.failed(t)
		})
	}
}

// TestInterrupt stops the helper while it still waits for a complete line.
func TestInterrupt(t *testing.T) {
	t.Parallel()
	cmd := command(t)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// The unfinished request leaves the input reader waiting for more.
	if _, err := io.WriteString(stdin, strings.Repeat(" ", 32<<10)); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Error("sender succeeded, want it to be interrupted")
	}
}

// TestOnlyTalksToRelay looks at the sockets of the helper while it waits for
// a receiver, which is when the official croc would offer a local
// transfer.
func TestOnlyTalksToRelay(t *testing.T) {
	t.Parallel()
	relay := startRelay(t)
	req, _ := invitation(t, relay)
	s := startSender(t)
	s.write(t, req)
	pid := s.cmd.Process.Pid
	waitForConnection(t, pid)
	for range 20 {
		for _, socket := range sockets(t, pid) {
			if socket != "tcp "+relay {
				t.Fatalf("socket %q, want only the relay at %s", socket, relay)
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := s.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	s.failed(t)
}

func waitForConnection(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); {
		if len(sockets(t, pid)) > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("sender did not connect to the relay")
}

// sockets returns the protocol and remote address of each internet socket of
// a process. A listening socket has 0.0.0.0:0 as its remote address.
func sockets(t *testing.T, pid int) []string {
	t.Helper()
	fds, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	if err != nil {
		t.Fatal(err)
	}
	open := map[string]bool{}
	for _, fd := range fds {
		// A descriptor may have been closed since the directory was read.
		target, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%s", pid, fd.Name()))
		if err == nil {
			open[target] = true
		}
	}
	var found []string
	for _, protocol := range []string{"tcp", "tcp6", "udp", "udp6"} {
		table, err := os.ReadFile("/proc/net/" + protocol)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(table), "\n")[1:] {
			fields := strings.Fields(line)
			if len(fields) > 9 && open["socket:["+fields[9]+"]"] {
				found = append(found, protocol+" "+address(t, fields[2]))
			}
		}
	}
	return found
}

// address decodes an IPv4 address from /proc/net, which has it as a little
// endian hexadecimal number. Others are returned as they are.
func address(t *testing.T, s string) string {
	t.Helper()
	ip, port, _ := strings.Cut(s, ":")
	if len(ip) != 8 {
		return s
	}
	i, err := strconv.ParseUint(ip, 16, 32)
	if err != nil {
		t.Fatal(err)
	}
	p, err := strconv.ParseUint(port, 16, 16)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d.%d.%d.%d:%d", byte(i), byte(i>>8), byte(i>>16), byte(i>>24), p)
}

// closedPort returns an address that nothing listens on.
func closedPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

func TestRetryUpload(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	f := startForwarder(t, startRelay(t))
	s, c, addresses := pair(t, ctx, f.addr)
	upload := request{Relays: addresses, Upload: []qroc.File{{Name: "bad/name"}}}
	s.write(t, upload)
	if e := s.next(t); !e.Unsent || e.RelayFailed {
		t.Fatalf("invalid filename ended the session: %+v", e)
	}
	upload.Upload[0].Name = "photo"
	f.lost.Store(1)
	s.write(t, upload)
	if e := s.next(t); !e.Unsent || !e.RelayFailed {
		t.Fatalf("cannot retry an offline upload: %+v", e)
	}
	f.lost.Store(0)
	s.write(t, request{Relays: addresses, Data: []byte("still paired")})
	if got, err := c.Receive(ctx); err != nil || string(got) != "still paired" {
		t.Fatalf("received %q, %v", got, err)
	}
	s.sent(t)
	f.lost.Store(3)
	s.write(t, upload)
	if e := s.failed(t); e.Unsent || !e.RelayFailed {
		t.Fatalf("cannot retry after an uncertain admission: %+v", e)
	}
}

func TestHelperTextDownload(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	s, c, addresses := pairMode(t, ctx, startRelay(t), true)
	message := "Hello, 世界\n" + strings.Repeat("x", qroc.MaxTextBytes-len("Hello, 世界\n"))
	done := make(chan error, 1)
	go func() { done <- c.SendText(ctx, message) }()
	s.write(t, request{Relays: addresses, Download: true})
	var reply struct{ Text string }
	if s.decode(t, &reply); reply.Text != message {
		t.Fatal("expected the original text")
	}
	s.respond(t, "ok", true)
	s.sent(t)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s.finish(t, true)
}

func TestIdleSession(t *testing.T) {
	for _, leave := range []string{"computer", "phone"} {
		t.Run(leave, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			s, c, _ := pair(t, ctx, startRelay(t))
			live, err := c.Watch(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if leave == "computer" {
				if err := c.Close(); err != nil {
					t.Fatal(err)
				}
				if e := s.failed(t); e.Error != "The computer ended the session." || s.cmd.ProcessState.ExitCode() != 3 {
					t.Fatalf("unexpected idle notification: %+v, %v", e, s.cmd.ProcessState)
				}
			} else {
				s.finish(t, true)
				<-live.Done()
				if !errors.Is(context.Cause(live), qroc.ErrPeerClosed) {
					t.Fatal(context.Cause(live))
				}
			}
		})
	}
}

// A file offer can sit on the phone for a long time without an answer.
func TestEndDuringOffer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s, c, addresses := pairMode(t, ctx, startRelay(t), true)
	live, err := c.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- c.SendFiles(live, []qroc.File{{Name: "waiting"}}, func(int) (io.ReadCloser, error) {
			return nil, errors.New("unexpected read")
		})
	}()
	s.write(t, request{Relays: addresses, Download: true})
	if !s.lines.Scan() || !strings.Contains(s.lines.Text(), "waiting") {
		t.Fatal("missing offer")
	}
	cancel()
	if e := s.failed(t); e.Error != "The computer ended the session." || s.cmd.ProcessState.ExitCode() != 3 {
		t.Fatalf("unexpected offer notification: %+v, %v", e, s.cmd.ProcessState)
	}
	if err := <-done; err == nil {
		t.Fatal("sent a cancelled offer")
	}
}
