// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

// Package pretty shows JSON and other untrusted text in a terminal.
package pretty

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// The colours are among the 16 that follow the terminal's palette.
const (
	nameColor   = "34"
	stringColor = "32"
	numberColor = "36"
	wordColor   = "35"
)

// JSON lays out a JSON text with one value per line, and in colours if color is
// set. The values stay as they are, except that characters which could change
// how a terminal shows the text are escaped. It returns an error if the text
// isn't valid JSON.
func JSON(text []byte, color bool) (string, error) {
	if !utf8.Valid(text) || !json.Valid(text) {
		return "", errors.New("the text is not valid JSON")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, text); err != nil {
		return "", fmt.Errorf("lay out JSON: %w", err)
	}
	var b strings.Builder
	paint := func(sgr, s string) {
		if color {
			s = "\x1b[" + sgr + "m" + s + "\x1b[0m"
		}
		b.WriteString(s)
	}
	// Cap indentation to keep deeply nested scans readable and avoid
	// allocating a quadratic amount of whitespace.
	depth := 0
	newline := func() {
		b.WriteByte('\n')
		b.WriteString(strings.Repeat("  ", min(depth, 8)))
	}
	for rest := compact.String(); rest != ""; {
		var token string
		switch c := rest[0]; {
		case c == '"':
			token = rest[:stringEnd(rest)]
			sgr := stringColor
			if strings.HasPrefix(rest[len(token):], ":") {
				sgr = nameColor
			}
			paint(sgr, Escape(token))
		case c == '[' || c == '{':
			token = rest[:1]
			b.WriteByte(c)
			if rest[1] == ']' || rest[1] == '}' {
				token = rest[:2]
				b.WriteByte(rest[1])
			} else {
				depth++
				newline()
			}
		case c == ']' || c == '}':
			token = rest[:1]
			depth--
			newline()
			b.WriteByte(c)
		case c == ',':
			token = rest[:1]
			b.WriteByte(c)
			newline()
		case c == ':':
			token = rest[:1]
			b.WriteString(": ")
		default:
			// It's true, false, null or a number, and ends before a comma or
			// a closing bracket or brace.
			token = rest
			if end := strings.IndexAny(rest, ",]}"); end >= 0 {
				token = rest[:end]
			}
			sgr := wordColor
			if c == '-' || c >= '0' && c <= '9' {
				sgr = numberColor
			}
			paint(sgr, token)
		}
		rest = rest[len(token):]
	}
	return b.String(), nil
}

// stringEnd returns the length of the valid JSON string that s starts with.
func stringEnd(s string) int {
	for i := 1; ; i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
}

// Error returns the whole message of err on a single line.
func Error(err error) string {
	return Escape(strings.ReplaceAll(err.Error(), "\n", ". "))
}

// Escape writes control characters, invisible ones and those that change the
// direction of text as JSON does with \u. The app does the same in Json.kt.
func Escape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case !unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp,
			unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector):
			b.WriteRune(r)
		case r > 0xffff:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&b, `\u%04x\u%04x`, high, low)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	return b.String()
}

// Bytes writes an exact size.
func Bytes(n int64) string {
	if n == 1 {
		return "1 byte"
	}
	return fmt.Sprintf("%d bytes", n)
}

// Scan formats a message without treating any of its bytes as terminal input.
func Scan(data []byte) (kind, display string) {
	if text, err := JSON(data, true); err == nil {
		return "JSON", text
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return "binary", Bytes(int64(len(data))) + "\n" + hex.Dump(data)
	}
	text := string(data)
	kind = "text"
	switch {
	case strings.HasPrefix(text, "https://") || strings.HasPrefix(text, "http://"):
		return "URL", "\x1b[36m" + Escape(text) + "\x1b[0m"
	case strings.HasPrefix(text, "WIFI:"):
		kind = "Wi-Fi"
		text = wifi(text[5:])
	case strings.HasPrefix(text, "BEGIN:VCARD"):
		kind = "vCard"
		labels := map[string]string{
			"FN": "Name", "TEL": "Phone", "EMAIL": "Email", "ORG": "Organisation", "URL": "Website",
		}
		lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
		for i, line := range lines {
			field, value, ok := strings.Cut(line, ":")
			if ok {
				name, _, _ := strings.Cut(field, ";")
				if label := labels[name]; label != "" {
					lines[i] = label + strings.TrimPrefix(field, name) + ": " + value
				}
			}
		}
		text = strings.Join(lines, "\n")
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = Escape(line)
	}
	return kind, strings.Join(lines, "\n")
}

func wifi(text string) string {
	labels := map[string]string{"S": "Network", "T": "Security", "P": "Password", "H": "Hidden"}
	var fields []string
	escaped := false
	start := 0
	for i, r := range text {
		if r == ';' && !escaped {
			field, value, ok := strings.Cut(text[start:i], ":")
			if label := labels[field]; ok && label != "" {
				fields = append(fields, label+": "+value)
			} else if i != start {
				fields = append(fields, text[start:i])
			}
			start = i + 1
		}
		escaped = r == '\\' && !escaped
	}
	if start < len(text) {
		fields = append(fields, text[start:])
	}
	if len(fields) == 0 {
		return "WIFI:" + text
	}
	return strings.Join(fields, "\n")
}
