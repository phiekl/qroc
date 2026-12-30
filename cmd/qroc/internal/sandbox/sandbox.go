// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

// Package sandbox restricts this process with Landlock. What the kernel doesn't
// support is left out. Files that are open already stay usable.
package sandbox

import (
	"fmt"
	"os"

	"github.com/landlock-lsm/go-landlock/landlock"
	"github.com/landlock-lsm/go-landlock/landlock/syscall"
)

// Available tells if the kernel has Landlock and it isn't turned off.
func Available() bool {
	version, err := syscall.LandlockGetABIVersion()
	return err == nil && version >= 1
}

// Offline blocks network access, execution and file access except for
// writing scans in the optional session directory. The receiver can
// remove a partial file if a write fails.
func Offline(dir *os.File) error {
	config := landlock.V11.BestEffort()
	if dir == nil {
		return config.Restrict()
	}
	const rights = syscall.AccessFSMakeReg | syscall.AccessFSWriteFile | syscall.AccessFSRemoveFile
	path := fmt.Sprintf("/proc/self/fd/%d", dir.Fd())
	return config.Restrict(landlock.PathAccess(rights, path))
}

// Relay does what Offline does, but leaves TCP connections. They can go to any
// port, as the relay tells croc which ones to use.
func Relay() error {
	config := landlock.V11
	config.HandledAccessNet &^= syscall.AccessNetConnectTCP
	return config.BestEffort().Restrict()
}
