// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

// Command qroc receives scans and exchanges text and files with a phone.
package main

import (
	"context"
	"os"

	"pxy.se/go/qroc/cmd/qroc/internal/cli"
)

func main() {
	os.Exit(cli.Run(context.Background(), os.Args[1:]))
}
