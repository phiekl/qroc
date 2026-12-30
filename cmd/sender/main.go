// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

// Command sender handles transfers for one QROC session on Android.
package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"

	"pxy.se/go/qroc"
	"pxy.se/go/qroc/cmd/sender/internal/helper"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := helper.Run(ctx, os.Stdin, os.Stdout)
	stop()
	// The app can watch for an idle disconnect without competing with
	// the transfer worker for replies on stdout.
	switch {
	case errors.Is(err, qroc.ErrPeerClosed):
		os.Exit(3)
	case errors.Is(err, qroc.ErrConnectionLost):
		os.Exit(4)
	case err != nil:
		os.Exit(1)
	}
}
