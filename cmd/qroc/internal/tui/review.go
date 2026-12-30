// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package tui

import (
	"context"
	"fmt"
	"math"
	"strings"

	"pxy.se/go/qroc"
)

// ReviewFiles waits for confirmation before the session contacts a relay.
// Set changed when the user has to review the files again because one was
// replaced or has another size.
func ReviewFiles(ctx context.Context, suspend func() error, files []qroc.File, changed bool) error {
	title := "Review files"
	if changed {
		title = "Files changed"
	}
	return loop(ctx, suspend, fileReview(title, files), controls{})
}

func fileSize(n float64) string {
	if n == 1 {
		return "1 byte"
	}
	// Android's Formatter.formatFileSize scales a float above 900
	// and rounds halves up. Match it on the review screen.
	units := [...]string{"bytes", "kB", "MB", "GB", "TB", "PB"}
	value := float32(n)
	i := 0
	for value > 900 && i < len(units)-1 {
		value /= 1000
		i++
	}
	if i == 0 || value >= 100 {
		return fmt.Sprintf("%.0f %s", math.Round(float64(value)), units[i])
	}
	return fmt.Sprintf("%.2f %s", math.Round(float64(value)*100)/100, units[i])
}

func fileReview(title string, files []qroc.File) draw {
	count := fmt.Sprintf("%d files selected", len(files))
	if len(files) == 1 {
		count = "1 file selected"
	}
	var total float64
	sizes := make([]string, len(files))
	column := 0
	for i, file := range files {
		total += float64(file.Size)
		sizes[i] = fileSize(float64(file.Size))
		column = max(column, len(sizes[i]))
	}
	sum := fileSize(total)
	var rows []string
	var width, offset int
	return func(f *frame) {
		f.width = min(112, f.w-2)
		f.left = (f.w - f.width) / 2
		if width != f.width-4 {
			width = f.width - 4
			rows = nil
			for i, file := range files {
				lines := wrap(safe(file.Name), width-column-2)
				padding := width - cells(lines[0]) - len(sizes[i])
				lines[0] += strings.Repeat(" ", padding) + sizes[i]
				rows = append(rows, lines...)
			}
		}

		f.height = min(f.h, max(19, len(rows)+12))
		f.top = (f.h - f.height) / 2
		top, end := 6, f.height-6
		if f.height < 17 {
			top, end = 4, f.height-5
		}
		page := end - top
		offset = min(offset, max(0, len(rows)-page))
		visible := rows[offset:min(len(rows), offset+page)]
		label := "━━ Files "
		footer := "Enter Continue   Q Cancel"
		if len(rows) > page {
			label += fmt.Sprintf(" ↑↓ %d/%d ", offset+page, len(rows))
			footer = "Enter Continue   ↑↓ Scroll   Q Cancel"
			if cells(footer) > width {
				footer = "Enter Continue  ↑↓  Q Cancel"
			}
		}
		f.panel(title, footer)
		f.line(top/2, accent, count+strings.Repeat(" ", width-len(count)-len(sum))+sum)
		f.put(f.left, f.top+top-1, accent, label+strings.Repeat("━", f.width-cells(label)))
		for i, line := range visible {
			f.line(top+i, ink, line)
		}
		f.put(f.left, f.top+top+len(visible), accent, strings.Repeat("━", f.width))
		if f.height >= 17 {
			f.line(f.height-4, dim, "QROC encrypts and signs files.")
		}
		f.key = func(k string) { offset = scroll(k, offset, page, len(rows)) }
	}
}
