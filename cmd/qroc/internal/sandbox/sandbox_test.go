// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package sandbox

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	llsyscall "github.com/landlock-lsm/go-landlock/landlock/syscall"
)

// TestMain lets the test binary restrict itself in a process of its own, and
// report what it can still do.
func TestMain(m *testing.M) {
	dir := os.Getenv("QROC_TEST_DIR")
	switch os.Getenv("QROC_TEST_SANDBOX") {
	case "offline":
		report(dir, Offline(nil))
	case "session":
		file, err := os.Open(dir)
		if err != nil {
			panic(err)
		}
		report(dir, Offline(file))
	case "relay":
		report(dir, Relay())
	default:
		os.Exit(m.Run())
	}
}

func report(dir string, err error) {
	if err != nil {
		os.Stdout.WriteString(err.Error())
		os.Exit(1)
	}
	refused := func(err error) bool { return errors.Is(err, os.ErrPermission) }
	actions := []struct {
		name string
		do   func() error
	}{
		{"read", func() error { _, err := os.ReadFile("/etc/passwd"); return err }},
		{"list", func() error { _, err := os.ReadDir(filepath.Dir(dir)); return err }},
		{"write", func() error { return os.WriteFile(filepath.Join(dir, "file"), nil, 0o600) }},
		{"outside", func() error { return os.WriteFile(filepath.Join(dir, "..", "outside"), nil, 0o600) }},
		{"mkdir", func() error { return os.Mkdir(filepath.Join(dir, "subdir"), 0o700) }},
		{"read scan", func() error { _, err := os.ReadFile(filepath.Join(dir, "existing")); return err }},
		{"list scans", func() error { _, err := os.ReadDir(dir); return err }},
		{"remove", func() error { return os.Remove(filepath.Join(dir, "empty")) }},
		{"run", func() error { return exec.Command("/bin/true").Run() }},
		{"connect", func() error {
			conn, err := net.Dial("tcp", os.Getenv("QROC_TEST_ADDRESS"))
			if err == nil {
				_ = conn.Close()
			}
			return err
		}},
		{"signal", func() error { return syscall.Kill(os.Getppid(), 0) }},
	}
	var allowed []string
	for _, a := range actions {
		if err := a.do(); !refused(err) {
			allowed = append(allowed, a.name)
		}
	}
	os.Stdout.WriteString(strings.Join(allowed, ", "))
}

func TestRestrict(t *testing.T) {
	// Version 6 is the first that restricts all that the test looks at.
	if version, err := llsyscall.LandlockGetABIVersion(); err != nil || version < 6 {
		t.Skipf("Landlock has version %d: %v", version, err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for kind, want := range map[string]string{"offline": "", "relay": "connect", "session": "write"} {
		t.Run(kind, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "scans")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "existing"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(dir, "empty"), 0o700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), self)
			cmd.Env = append(os.Environ(), "QROC_TEST_SANDBOX="+kind,
				"QROC_TEST_DIR="+dir, "QROC_TEST_ADDRESS="+l.Addr().String())
			got, err := cmd.Output()
			if err != nil || string(got) != want {
				t.Errorf("the process can %q, want %q: %v", got, want, err)
			}
		})
	}
}
