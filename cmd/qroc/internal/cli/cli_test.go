// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"filippo.io/age"
	"filippo.io/age/armor"
	"github.com/skip2/go-qrcode"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
	"pxy.se/go/croc-client/src/codephrase"
	"pxy.se/go/croc-client/src/comm"
	"pxy.se/go/croc-client/src/croc"
	"pxy.se/go/croc-client/src/relaytest"
	"pxy.se/go/croc-client/src/tcp"
	"pxy.se/go/ssh-sign/pkg/sshsig"

	"pxy.se/go/qroc"
	"pxy.se/go/qroc/cmd/qroc/internal/receive"
	"pxy.se/go/qroc/cmd/qroc/internal/tui"
	"pxy.se/go/qroc/internal/protocol"
	"pxy.se/go/qroc/internal/relay"
)

// TestMain lets the test binary stand in for qroc. Only this test
// binary reports the QR contents, substitutes a loopback relay list and
// gives up soon when it can't get back into a room.
func TestMain(m *testing.M) {
	if os.Args[0] == receive.ChildName || os.Getenv("QROC_TEST") != "" {
		if list := os.Getenv("QROC_TEST_PUBLIC"); list != "" {
			relay.PublicRelays = func(context.Context) ([]string, error) { return strings.Split(list, ","), nil }
			relay.LookupPublic = relay.Lookup
		}
		receive.RejoinLimit = 5 * time.Second
		showQR = func(task *tui.Task, qr qroc.QR) error {
			if _, err := fmt.Fprintf(os.Stdout, "test[%s]end", qr.Text); err != nil {
				return err
			}
			return task.ShowQR(qr)
		}
		os.Exit(Run(context.Background(), os.Args[1:]))
	}
	os.Exit(m.Run())
}

func command(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, self, args...)
	cmd.Dir = t.TempDir()
	// The race detector would otherwise sleep for a second before each exit.
	cmd.Env = []string{"QROC_TEST=1", "GORACE=atexit_sleep_ms=0", "HOME=" + cmd.Dir, "TMPDIR=" + cmd.Dir}
	return cmd
}

func TestInformation(t *testing.T) {
	t.Parallel()
	for _, arg := range []string{"--help", "-h", "--version"} {
		t.Run(arg, func(t *testing.T) {
			cmd := command(t, arg)
			cmd.Env = append(cmd.Env, "QROC_RELAY_PASSWORD=unused")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil || stderr.Len() != 0 {
				t.Fatalf("unexpected result: %v %s", err, stderr.String())
			}
			if arg == "--version" {
				if !regexp.MustCompile(`^QROC \S+\n$`).Match(out) {
					t.Fatalf("unexpected version: %q", out)
				}
				return
			}
			for _, want := range []string{"usage: qroc", "files", "--text", "--help", "--version", "QROC_RELAY_PASSWORD"} {
				if !strings.Contains(string(out), want) {
					t.Errorf("missing %q in help: %s", want, out)
				}
			}
		})
	}
}

func TestOnlyTerminal(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"pipe", "get", "pair", "config"} {
		t.Run(name, func(t *testing.T) {
			var args []string
			if name != "pipe" {
				args = []string{name}
			}
			cmd := command(t, args...)
			out, err := cmd.CombinedOutput()
			if err == nil || cmd.ProcessState.ExitCode() != 2 || !strings.Contains(string(out), "in a terminal") {
				t.Fatalf("unexpected result: %v %s", err, out)
			}
		})
	}
}

type phone struct {
	counter uint64
	shared  [32]byte
	ssh.Signer
	relay, password, code, confirm, challenge string
	key                                       *age.HybridRecipient
}

func scan(t *testing.T, p *terminal, relay, password string) *phone {
	t.Helper()
	p.until("test[")
	fields := strings.Fields(strings.TrimSuffix(p.until("]end"), "]end"))
	mode, encoded := "PUBLIC", "-"
	if password != "" {
		mode, encoded = "PRIVATE", fmt.Sprintf("%X", password)
	}
	if len(fields) != 8 || fields[0] != "QROC-SESSION1" || fields[1] != mode || fields[2] != strings.ToUpper(relay) || fields[6] != encoded {
		t.Fatal("wrong session invitation")
	}
	key, err := age.ParseHybridRecipient(strings.ToLower(fields[7]))
	if err != nil {
		t.Fatal(err)
	}
	private, err := ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA44Ed25519)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return &phone{
		Signer: signer, relay: relay, password: password, key: key,
		code: fields[3], confirm: fields[4], challenge: fields[5],
	}
}

func (f *phone) seal(t *testing.T, text, namespace string) string {
	t.Helper()
	var b bytes.Buffer
	armored := armor.NewWriter(&b)
	w, err := age.Encrypt(armored, f.key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, text); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(w.Close(), armored.Close()); err != nil {
		t.Fatal(err)
	}
	sig, err := sshsig.SignatureCreate(f.Signer, namespace, bytes.NewReader(b.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	return b.String() + string(sshsig.Armor(sig))
}

func (f *phone) send(t *testing.T, code, message string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := croc.Send(ctx, croc.Options{Relays: []string{f.relay}, Password: f.password, Code: code}, message); err != nil {
		t.Fatal(err)
	}
}

// leave joins the computer in its room as another receiver and hangs up. The
// computer meets itself there if the relay still has its old connection.
func (f *phone) leave(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	o := croc.Options{Relays: []string{f.relay}, Password: f.password, Code: f.code}
	if _, err := croc.Receive(ctx, o); !errors.Is(err, croc.ErrNoSender) {
		t.Fatalf("expected no sender, got %v", err)
	}
}

// fail joins the computer in its room and tries another code.
func (f *phone) fail(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	o := croc.Options{Relays: []string{f.relay}, Password: f.password, Code: f.code + "x"}
	if err := croc.Send(ctx, o, "text"); !errors.Is(err, croc.ErrCode) {
		t.Fatalf("expected different codes, got %v", err)
	}
}

func (f *phone) pair(t *testing.T, p *terminal) {
	t.Helper()
	f.send(t, f.code, f.seal(t, "qroc pairing v1 "+f.challenge, "pair@qroc.pxy.se"))
	p.until("test[")
	verification := strings.TrimSuffix(p.until("]end"), "]end")
	p.until("Scan the verification QR")
	data := append([]byte("qroc-pair-v1\x00"+f.key.String()+"\x00"), f.PublicKey().Marshal()...)
	sum := sha256.Sum256(data)
	digits := fmt.Sprintf("%060d", new(big.Int).SetBytes(sum[:]))
	challenge, ok := strings.CutPrefix(verification, "QROC1:"+digits[len(digits)-60:]+":")
	if !ok || !protocol.ValidChallenge(challenge) || challenge == f.challenge {
		t.Fatal("invalid second challenge")
	}
	qr, err := qrcode.New(verification, qrcode.Medium)
	if err != nil {
		t.Fatal(err)
	}
	for row := range strings.SplitSeq(strings.TrimSuffix(qr.ToSmallString(false), "\n"), "\n") {
		p.until(row)
	}
	p.until("and signs the confirmation.")
	rand.Read(f.shared[:])
	f.code = protocol.Code(f.shared[:], 0)
	f.send(t, f.confirm, f.seal(t, "qroc confirm v1 "+challenge+" "+base64.RawStdEncoding.EncodeToString(f.shared[:]), "pair@qroc.pxy.se"))
	p.until("Waiting for a scan")
}

// pairApp scans both QR codes with the library, as the app does.
func pairApp(ctx context.Context, p *terminal) (*qroc.Phone, context.Context) {
	p.t.Helper()
	return pairEdited(ctx, p, strings.NewReplacer())
}

// pairEdited does the same after changing the text of the QR codes.
func pairEdited(ctx context.Context, p *terminal, edit *strings.Replacer) (*qroc.Phone, context.Context) {
	p.t.Helper()
	app, err := qroc.NewPhone()
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { _ = app.Close() })
	if err := app.Pair(ctx, func(context.Context) (string, error) {
		p.until("test[")
		return edit.Replace(strings.TrimSuffix(p.until("]end"), "]end")), nil
	}); err != nil {
		p.t.Fatal(err)
	}
	live, err := app.Watch(ctx)
	if err != nil {
		p.t.Fatal(err)
	}
	return app, live
}

func (f *phone) transfer(t *testing.T, text string) string {
	t.Helper()
	message := f.seal(t, fmt.Sprintf("qroc scan v1 %d\n%s", f.counter, text), "message@qroc.pxy.se")
	f.send(t, f.code, message)
	f.counter++
	f.code = protocol.Code(f.shared[:], f.counter)
	return message
}

func TestSession(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"private", "public"} {
		t.Run(mode, func(t *testing.T) {
			cmd := command(t)
			password := ""
			if mode == "private" {
				password = "private password"
			}
			relayPassword := password
			if relayPassword == "" {
				relayPassword = croc.DefaultPassword
			}
			relay := relaytest.Start(t, relayPassword, 1)
			if mode == "private" {
				cmd.Env = append(cmd.Env, "QROC_RELAY="+relay, "QROC_RELAY_PASSWORD="+password)
			} else {
				bad := relaytest.Start(t, "wrong", 1)
				cmd.Env = append(cmd.Env, "QROC_TEST_PUBLIC="+bad+","+relay)
			}
			p := startTerminal(t, cmd)
			f := scan(t, p, relay, password)
			p.until("Frame 01/")
			p.until("Frame 02/")
			// An arrow key does nothing here even if its bytes arrive slowly.
			for _, b := range []string{"\x1b", "[", "A"} {
				p.press(b)
				p.until("Frame ")
				p.until("Frame ")
			}
			p.resize(220, 108)
			first := p.until("Keep this code private")
			p.resize(36, 12)
			p.until("Resize to show the pairing QR")
			p.resize(220, 108)
			second := p.until("Keep this code private")
			qr := regexp.MustCompile("[█▀▄ ][█▀▄ ]{100,}")
			a, b := qr.FindAllString(first, -1), qr.FindAllString(second, -1)
			if len(a) < 50 || strings.Join(a, "") != strings.Join(b, "") {
				t.Fatal("QR changed on resize")
			}
			p.resize(80, 24)
			f.pair(t, p)
			replay := f.transfer(t, "[\"start\","+strings.Repeat("123,", 40)+"\"last\"]")
			p.until("1 received")
			p.until("Verified JSON")
			p.until("start")
			p.press("G")
			p.until("last")
			p.press(" ")
			p.until("Waiting for a scan")
			f.transfer(t, "{\"message\":\"second scan\"}")
			p.until("2 received")
			p.until("second scan")
			p.press("\x1b[D")
			p.until("Scan 1")
			p.until("start")
			p.press("\x1b[C")
			p.until("Scan 2")
			p.until("second scan")
			f.send(t, f.code, replay)
			p.until("Session ended")
			p.until("wrong scan")
			p.press("n")
			another := scan(t, p, relay, password)
			if another.key.String() == f.key.String() || another.challenge == f.challenge {
				t.Fatal("reused session")
			}
			p.press("n")
			third := scan(t, p, relay, password)
			if third.key.String() == another.key.String() {
				t.Fatal("reused computer key")
			}
			p.quit()
			if files, err := os.ReadDir(cmd.Dir); err != nil || len(files) != 0 {
				t.Fatal("session left files behind")
			}
		})
	}
}

// The relay closes the computer's connection when a peer leaves the room,
// as it does with a room that has been open for too long. The computer comes
// back if the peer hasn't answered, and otherwise ends the session.
func TestLostConnection(t *testing.T) {
	t.Parallel()
	cmd := command(t)
	relay := relaytest.Start(t, croc.DefaultPassword, 1)
	cmd.Env = append(cmd.Env, "QROC_TEST_PUBLIC="+relay)
	p := startTerminal(t, cmd)
	f := scan(t, p, relay, "")
	f.leave(t)
	f.pair(t, p)
	f.transfer(t, "\"first\"")
	p.until("1 received")
	f.leave(t)
	f.transfer(t, "\"second\"")
	p.until("2 received")
	f.fail(t)
	p.until("Session ended")
	p.until("Connection lost")
	p.press("d")
	p.until("D Back")
	p.until("receive:")
	p.press("D")
	p.until("Scan 2")
	p.press(" ")
	p.until("Connection lost")
	p.press("\x1b[D")
	p.until("Scan 2")
	p.press("\x1b[D")
	p.until("Scan 1")
	p.until("Connection lost")
	p.press("A")
	p.until("Saved 2 items in ")
	if files, err := filepath.Glob(filepath.Join(cmd.Dir, "qroc-*", "*.json")); err != nil || len(files) != 2 {
		t.Fatalf("expected two saved scans, got %v: %v", files, err)
	}
	p.press("n")
	another := scan(t, p, relay, "")
	another.fail(t)
	p.until("Session ended")
	p.until("Connection lost")
	p.press("\r")
	scan(t, p, relay, "")
	p.quit()
}

type stoppableRelay struct {
	testing.TB
	ctx context.Context
}

func (r stoppableRelay) Context() context.Context { return r.ctx }

func TestDisconnect(t *testing.T) {
	t.Parallel()
	ctx, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	relay := relaytest.Start(stoppableRelay{t, ctx}, croc.DefaultPassword, 1)
	cmd := command(t)
	cmd.Env = append(cmd.Env, "QROC_TEST_PUBLIC="+relay)
	p := startTerminal(t, cmd)
	scan(t, p, relay, "")
	disconnect()
	p.until("Session ended")
	screen := p.until("press Enter to try again.")
	if !strings.Contains(screen, "Could not join the relay") || !strings.Contains(screen, "D Details") ||
		strings.Contains(screen, "refused") {
		t.Fatalf("unexpected disconnect screen: %q", screen)
	}
	p.press("d")
	p.until("receive:")
	p.press("D")
	p.until("D Details")
	p.quit()
}

func TestSaveScans(t *testing.T) {
	t.Parallel()
	cmd := command(t)
	relay := relaytest.Start(t, croc.DefaultPassword, 1)
	cmd.Env = append(cmd.Env, "QROC_TEST_PUBLIC="+relay)
	p := startTerminal(t, cmd)
	f := scan(t, p, relay, "")
	p.resize(120, 40)
	f.pair(t, p)
	dirs, err := os.ReadDir(cmd.Dir)
	if err != nil || len(dirs) != 1 || !strings.HasPrefix(dirs[0].Name(), "qroc-") {
		t.Fatalf("expected a session directory, got %v: %v", dirs, err)
	}
	dir := filepath.Join(cmd.Dir, dirs[0].Name())
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatal("expected a private directory")
	}
	first := "  { \"first\": 1.50, \"first\": \"\u202e\" }\n"
	second := " [\"second\"]"
	f.transfer(t, first)
	p.until("1 received")
	f.transfer(t, second)
	p.until("2 received")
	p.press("\x1b[D")
	p.until("Scan 1")
	check := func(want ...string) {
		t.Helper()
		files, err := os.ReadDir(dir)
		if err != nil || len(files) != len(want) {
			t.Fatalf("expected %d scans, got %v: %v", len(want), files, err)
		}
		for i, entry := range files {
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
				t.Fatal("expected a private regular file")
			}
			got, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil || string(got) != want[i] {
				t.Fatalf("wrong scan %d: %q, %v", i, got, err)
			}
		}
	}
	check()
	p.press("\x1b[200~sa\x1b[201~s")
	p.until("Saved " + dir + "/")
	p.until(".json")
	check(first)
	p.press("a")
	p.until("Saved 2 items in " + dir)
	check(first, second)
	p.press("A")
	p.until("Saved 2 items in " + dir)
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, files[0].Name())); err != nil {
		t.Fatal(err)
	}
	p.press("s")
	p.until("Saved " + dir + "/")
	check(first, second)
	// The user may move the directory to keep the scans.
	moved := filepath.Join(cmd.Dir, "kept")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	dir = moved
	p.press("s")
	p.until("Saved " + dir + "/")
	f.transfer(t, "third")
	p.until("3 received")
	p.press("A")
	p.until("Saved 3 items in " + dir)
	check(first, second, "third")
	p.press("n")
	scan(t, p, relay, "")
	p.quit()
	check(first, second, "third")
	if entries, err := os.ReadDir(cmd.Dir); err != nil || len(entries) != 1 {
		t.Fatalf("empty session directory left behind: %v: %v", entries, err)
	}
}

func TestSuspend(t *testing.T) {
	t.Parallel()
	cmd := command(t)
	cmd.SysProcAttr = &unix.SysProcAttr{Setsid: true, Setctty: true}
	relay := relaytest.Start(t, croc.DefaultPassword, 1)
	cmd.Env = append(cmd.Env, "QROC_TEST_PUBLIC="+relay)
	p := startTerminal(t, cmd)
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = unix.Kill(-cmd.Process.Pid, unix.SIGKILL)
		}
	})
	f := scan(t, p, relay, "")
	p.until("Frame 01/")
	p.suspend()
	p.until("Frame ")
	f.pair(t, p)
	replay := f.transfer(t, "\"before\"")
	p.until("before")
	p.suspend()
	p.until("before")
	f.transfer(t, "\"after\"")
	p.until("after")
	p.press("\x1b[D")
	p.until("before")
	f.send(t, f.code, replay)
	p.until("Session ended")
	p.suspend()
	p.until("Session ended")
	p.quit()
}

func TestMissingInput(t *testing.T) {
	t.Parallel()
	cmd := command(t, "missing.txt")
	p := startTerminal(t, cmd)
	if got := p.until("no such file or directory"); got != "open missing.txt: no such file or directory" {
		t.Fatalf("unexpected terminal output: %q", got)
	}
	if err := cmd.Wait(); err == nil || cmd.ProcessState.ExitCode() != 1 {
		t.Fatalf("expected a file error, got %v", err)
	}
}

// Descriptors that the shell leaves open must stay out of the session and the
// croc process.
func TestInheritedDescriptors(t *testing.T) {
	t.Parallel()
	cmd := command(t, "a.txt")
	path := filepath.Join(cmd.Dir, "a.txt")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	unrelated, err := os.Open(cmd.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unrelated.Close() }()
	// The session gets its own descriptors from 3 on.
	cmd.ExtraFiles = slices.Repeat([]*os.File{unrelated}, 8)
	cmd.Env = append(cmd.Env, "QROC_RELAY="+relaytest.Start(t, croc.DefaultPassword, 1))
	p := startTerminal(t, cmd)
	p.until("Review files")
	p.press("\r")
	p.until("]end")
	// Each process has the next one as its only child.
	pid := fmt.Sprint(cmd.Process.Pid)
	for _, want := range []int{1, 0} {
		var children []byte
		tasks, err := filepath.Glob("/proc/" + pid + "/task/*/children")
		if err != nil {
			t.Fatal(err)
		}
		for _, task := range tasks {
			data, err := os.ReadFile(task)
			if err != nil {
				t.Skipf("no list of child processes: %v", err)
			}
			children = append(children, data...)
		}
		pid = strings.TrimSpace(string(children))
		links, err := filepath.Glob("/proc/" + pid + "/fd/*")
		if err != nil || pid == "" || len(links) == 0 {
			t.Fatalf("no descriptors of process %q: %v", pid, err)
		}
		files := 0
		for _, link := range links {
			target, err := os.Readlink(link)
			if errors.Is(err, os.ErrNotExist) {
				continue // The process has closed it by now.
			}
			if err != nil {
				t.Fatal(err)
			}
			if target == cmd.Dir {
				t.Errorf("process %s has %s of the shell", pid, link)
			}
			if target == path {
				files++
			}
		}
		if files != want {
			t.Errorf("process %s has the file %d times, want %d", pid, files, want)
		}
	}
	p.quit()
}

func TestCancelReview(t *testing.T) {
	t.Parallel()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	cmd := command(t, "one/report", "two/report")
	cmd.SysProcAttr = &unix.SysProcAttr{Setsid: true, Setctty: true}
	cmd.Env = append(cmd.Env, "QROC_RELAY="+listener.Addr().String())
	for _, dir := range []string{"one", "two"} {
		if err := os.Mkdir(filepath.Join(cmd.Dir, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cmd.Dir, dir, "report"), []byte(dir), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := startTerminal(t, cmd)
	p.resize(180, 24)
	p.until("Review files")
	p.until("6 bytes")
	p.until(filepath.Join(cmd.Dir, "one", "report"))
	p.until(filepath.Join(cmd.Dir, "two", "report"))
	p.press("\x1b[200~\r\x1b[201~n")
	p.until("Review files")
	p.resize(32, 10)
	p.until("Resize to")
	p.press("\r")
	p.suspend()
	p.resize(80, 24)
	p.until("Review files")
	p.quit()
	if err := listener.SetDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.Accept()
	if err == nil {
		_ = conn.Close()
		t.Fatal("QROC connected to the relay without confirmation")
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal(err)
	}
}

// A file can change while the user reads the list. The computer must show the
// list again before it contacts the relay.
func TestChangedFile(t *testing.T) {
	t.Parallel()
	const size = 1_300_000
	for _, tt := range []struct {
		name   string
		change func(path string) error
		shown  string
	}{
		{"grow", func(path string) error { return os.Truncate(path, 2_300_000) }, "2.30 MB"},
		{"shrink", func(path string) error { return os.Truncate(path, 0) }, "0 bytes"},
		{"replace", func(path string) error {
			return errors.Join(os.WriteFile(path+"~", make([]byte, size), 0o600), os.Rename(path+"~", path))
		}, "1.30 MB"},
		{"remove", os.Remove, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = listener.Close() }()
			cmd := command(t, "same.txt", "a file.bin")
			cmd.Env = append(cmd.Env, "QROC_RELAY="+listener.Addr().String())
			for _, name := range cmd.Args[1:] {
				if err := os.WriteFile(filepath.Join(cmd.Dir, name), make([]byte, size), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			p := startTerminal(t, cmd)
			p.until("Review files")
			p.until("a file.bin")
			p.until("1.30 MB")
			if err := tt.change(filepath.Join(cmd.Dir, "a file.bin")); err != nil {
				t.Fatal(err)
			}
			p.press("\r")
			if tt.shown == "" {
				p.until("open a file.bin: no such file or directory")
			} else {
				p.until("Files changed")
				p.until("a file.bin")
				p.until(tt.shown)
			}
			if err := listener.SetDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			if _, err := listener.Accept(); !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("expected no connection before the second review, got %v", err)
			}
			if tt.shown == "" {
				if err := cmd.Wait(); err == nil || cmd.ProcessState.ExitCode() != 1 {
					t.Fatalf("expected a file error, got %v", err)
				}
				return
			}
			p.press("\r")
			if err := listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			conn, err := listener.Accept()
			if err != nil {
				t.Fatal(err)
			}
			_ = conn.Close()
			p.until("Session ended")
			p.press("\r")
			p.until("Review files")
			p.quit()
		})
	}
}

// Reading a large file or many small ones takes a while. The computer must show
// how far it is and let the user stop it.
func TestStopReading(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		count int
		size  int64
	}{
		{"one large file", 1, 8 << 30},
		{"many small files", 256, 32 << 20},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Each argument opens the file again.
			cmd := command(t, slices.Repeat([]string{"input.bin"}, tt.count)...)
			file, err := os.Create(filepath.Join(cmd.Dir, "input.bin"))
			if err != nil {
				t.Fatal(err)
			}
			// This takes no space, as it has no data.
			if err := errors.Join(file.Truncate(tt.size), file.Close()); err != nil {
				t.Fatal(err)
			}
			p := startTerminal(t, cmd)
			p.until("Review files")
			p.press("\r")
			p.until("Reading files")
			p.until("input.bin")
			p.quit()
		})
	}
}

// startRelayProcess starts the process that has the network, and returns when
// it has joined the room.
func startRelayProcess(t *testing.T, room qroc.Room) (cmd *exec.Cmd, in, out *os.File, diag *bytes.Buffer) {
	t.Helper()
	cmd = command(t)
	cmd.Args[0] = receive.ChildName
	stdin, in, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	out, stdout, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	diag = &bytes.Buffer{}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, diag
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(stdin.Close(), stdout.Close()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		_ = out.Close()
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	})
	if err := json.NewEncoder(in).Encode(room); err != nil {
		t.Fatal(err)
	}
	var joined [1]byte
	if _, err := io.ReadFull(out, joined[:]); err != nil {
		t.Fatal(err)
	}
	return cmd, in, out, diag
}

// The session can close its end of the pipe while the relay is
// delivering a reply. This must not replace the original error.
func TestClosedReplyPipe(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	room := qroc.Room{Relays: []string{relaytest.Start(t, croc.DefaultPassword, 1)}, Code: "closed-pipe"}
	cmd, _, out, diag := startRelayProcess(t, room)
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	if err := croc.Send(ctx, croc.Options{Relays: room.Relays, Code: room.Code}, "last reply"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil || diag.Len() != 0 {
		t.Fatalf("relay exit: %v, %s", err, diag.String())
	}
}

// The phone can leave during the key exchange for a file room. Its goodbye may
// come a moment later, and only this process can receive it.
func TestPhoneLeavesFileRoom(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	relay := relaytest.Start(t, croc.DefaultPassword, 1)
	cmd, in, out, diag := startRelayProcess(t, qroc.Room{Relays: []string{relay}, Code: "first-room"})
	const request = "request"
	if err := croc.Send(ctx, croc.Options{Relays: []string{relay}, Code: "first-room"}, request); err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(io.Discard, out, int64(4+len(request))); err != nil {
		t.Fatal(err)
	}
	const name, passphrase = "file-room", "secret-passphrase"
	if err := json.NewEncoder(in).Encode(map[string]string{"Room": name, "Passphrase": passphrase}); err != nil {
		t.Fatal(err)
	}
	conn, err := comm.Dial(ctx, relay, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tcp.Join(ctx, conn, croc.DefaultPassword, codephrase.RoomName(name)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Receive(100); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	start := time.Now()
	lost := make([]byte, 4)
	for range 2 {
		if _, err := io.ReadFull(out, lost); err != nil || !bytes.Equal(lost, make([]byte, 4)) {
			t.Fatalf("expected a lost connection, got %x: %v", lost, err)
		}
		// Every later command gets the same reply.
		if err := json.NewEncoder(in).Encode(map[string]bool{"End": true}); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(start); took < 500*time.Millisecond {
		t.Errorf("reported it after %v without waiting for a goodbye", took)
	}
	if err := in.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("the process didn't say why the connection was lost")
	}
	message := strings.TrimSpace(diag.String())
	if f := receive.ParseFailure(message); f == nil || f.Title != "Connection lost" {
		t.Errorf("unexpected error: %s", message)
	}
	if strings.Contains(message, name) || strings.Contains(message, passphrase) {
		t.Errorf("the error tells about the room: %s", message)
	}
}

// TestLostFileRoom checks that the phone doesn't go on waiting in the file room
// when qroc can't get there. Only the process that has lost its connection to
// the room can tell the phone.
func TestLostFileRoom(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, shown string
		// The relay closes the connection when it gets this, or anything if
		// it's empty.
		drop string
	}{
		{"broken", "Connection lost", "handshake"},
		{"refused", "Could not join the relay", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			relay := relaytest.Start(t, croc.DefaultPassword, 1)
			// This relay never lets qroc meet the phone.
			other := relaytest.Start(t, croc.DefaultPassword, 1)
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = l.Close() })
			var requested atomic.Bool
			waiting := make(chan struct{}, 10)
			go func() {
				for {
					in, err := l.Accept()
					if err != nil {
						return // The test has ended.
					}
					if requested.Load() {
						go forward(in, other, func(data []byte) bool { return !bytes.Contains(data, []byte(tt.drop)) })
						continue
					}
					go forward(in, relay, func(data []byte) bool {
						if bytes.Contains(data, []byte("handshake")) {
							waiting <- struct{}{}
						}
						return true
					})
				}
			}()
			cmd := command(t)
			address := l.Addr().String()
			cmd.Env = append(cmd.Env, "QROC_RELAY="+address)
			p := startTerminal(t, cmd)
			app, live := pairEdited(ctx, p, strings.NewReplacer(address, relay))
			p.until("Waiting for a scan")
			// Two rooms are for the pairing, one for the first message and one
			// for the connection that stays open. The next is for the files.
			for range 4 {
				select {
				case <-waiting:
				case <-ctx.Done():
					t.Fatal("qroc didn't join its rooms")
				}
			}
			requested.Store(true)
			sent := make(chan error, 1)
			go func() {
				sent <- app.SendFiles(live, []qroc.File{{Name: "a.txt", Size: 4}}, func(int) (io.ReadCloser, error) {
					return nil, errors.New("unexpected read")
				})
			}()
			p.until(tt.shown)
			if err := <-sent; err == nil || !errors.Is(context.Cause(live), qroc.ErrConnectionLost) {
				t.Errorf("the phone got %v and %v, want %v", err, context.Cause(live), qroc.ErrConnectionLost)
			}
			p.quit()
		})
	}
}

// forward passes a connection on to a relay until one of them closes it or keep
// returns false for what the relay is about to get.
func forward(in net.Conn, relay string, keep func([]byte) bool) {
	defer func() { _ = in.Close() }()
	out, err := net.Dial("tcp", relay)
	if err != nil {
		return
	}
	defer func() { _ = out.Close() }()
	go func() {
		_, _ = io.Copy(in, out)
		_ = in.Close()
	}()
	data := make([]byte, 64<<10)
	for {
		n, err := in.Read(data)
		if err != nil || !keep(data[:n]) {
			return
		}
		if _, err := out.Write(data[:n]); err != nil {
			return
		}
	}
}

func TestSendText(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		args       []string
		keys, want string
	}{
		{"blank", nil, "qn\r\x1b[200~hello\r界\x1b[201~", "qn\nhello\n界"},
		{"empty argument", []string{""}, "text", "text"},
		{"prefilled", []string{"hello"}, "\x1b[D\x7fLo\x04", "helLo"},
		{"literal option", []string{"--help"}, "", "--help"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			relay := relaytest.Start(t, croc.DefaultPassword, 1)
			cmd := command(t, append([]string{"--text"}, tt.args...)...)
			cmd.SysProcAttr = &unix.SysProcAttr{Setsid: true, Setctty: true}
			cmd.Env = append(cmd.Env, "QROC_RELAY="+relay)
			p := startTerminal(t, cmd)
			p.until("Send text")
			p.until("Ctrl+S Pair")
			if tt.name == "prefilled" {
				p.suspend()
				p.until("Send text")
			}
			if len(tt.args) == 0 || tt.args[0] == "" {
				p.press("\x13")
				p.until("Type or paste text first.")
			} else {
				p.until(tt.args[0])
			}
			p.press(tt.keys + "\x13")
			app, live := pairApp(ctx, p)
			var received string
			if err := app.ReceiveFiles(live, qroc.FileSink{Text: func(text string) error {
				received = text
				return nil
			}}); err != nil {
				t.Fatal(err)
			}
			if received != tt.want {
				t.Fatalf("received %q, want %q", received, tt.want)
			}
			p.until("Text received on phone")
			p.until("100%")
			p.press("n")
			p.until("Send text")
			p.until(strings.Split(tt.want, "\n")[0])
			p.press("\x03")
			p.until("\x1b[?1049l")
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestEndSession(t *testing.T) {
	t.Parallel()
	for _, act := range []string{"phone", "empty", "quit", "restart", "hangup", "terminate"} {
		t.Run(act, func(t *testing.T) {
			cmd := command(t)
			cmd.SysProcAttr = &unix.SysProcAttr{Setsid: true, Setctty: true}
			relay := relaytest.Start(t, croc.DefaultPassword, 1)
			cmd.Env = append(cmd.Env, "QROC_RELAY="+relay)
			p := startTerminal(t, cmd)
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			app, live := pairApp(ctx, p)
			p.until("Waiting for a scan")
			switch act {
			case "phone", "empty":
				if act == "phone" {
					if err := app.Send(live, []byte("first message")); err != nil {
						t.Fatal(err)
					}
					p.until("first message")
					p.suspend()
					p.until("first message")
					// Leave as soon as croc acknowledges the last scan.
					if err := app.Send(live, []byte("keep me")); err != nil {
						t.Fatal(err)
					}
				}
				if err := app.Close(); err != nil {
					t.Fatal(err)
				}
				p.until("Session ended")
				p.until("The phone ended the session.")
				p.until("No more transfers will arrive.")
				if act == "phone" {
					p.until("keep me")
					p.press("s")
					p.until("Saved ")
					files, err := filepath.Glob(filepath.Join(cmd.Dir, "qroc-*", "*.txt"))
					if err != nil || len(files) != 1 {
						t.Fatalf("saved %v, %v", files, err)
					}
					if data, err := os.ReadFile(files[0]); err != nil || string(data) != "keep me" {
						t.Fatalf("got %q, %v", data, err)
					}
					p.press("\x1b[D")
					p.until("first message")
				}
				p.quit()
			case "quit", "restart", "hangup", "terminate":
				if act == "hangup" || act == "terminate" {
					sig := unix.SIGHUP
					if act == "terminate" {
						sig = unix.SIGTERM
					}
					if err := unix.Kill(-cmd.Process.Pid, sig); err != nil {
						t.Fatal(err)
					}
					_ = cmd.Wait()
				} else if act == "quit" {
					p.quit()
				} else {
					p.press("n")
					p.until("test[")
					p.quit()
				}
				<-live.Done()
				if !errors.Is(context.Cause(live), qroc.ErrPeerClosed) {
					t.Fatal(context.Cause(live))
				}
			}
		})
	}
}
