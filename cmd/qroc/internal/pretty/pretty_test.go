// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package pretty

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

func TestJSON(t *testing.T) {
	tests := []struct {
		name, text, want string
	}{
		{"object", ` {"b":1,"a":[true,null,{}],"a":"x"} `, `{
  <34>"b"<0>: <36>1<0>,
  <34>"a"<0>: [
    <35>true<0>,
    <35>null<0>,
    {}
  ],
  <34>"a"<0>: <32>"x"<0>
}`},
		{"numbers stay as they are", `[1.50,-0,12345678901234567890,1E+2]`, `[
  <36>1.50<0>,
  <36>-0<0>,
  <36>12345678901234567890<0>,
  <36>1E+2<0>
]`},
		{"single values", `false`, `<35>false<0>`},
		{"quotes and punctuation", `"a\"\\: ,{\u00e5"`, `<32>"a\"\\: ,{\u00e5"<0>`},
		{"looks like a name", `[":",1]`, "[\n  <32>\":\"<0>,\n  <36>1<0>\n]"},
		{"not ASCII", `"åäö 漢字 🐊"`, `<32>"åäö 漢字 🐊"<0>`},
		{"escaped", "\"\u202e\u009b\u007f\u200b\u2028\U000e0041\"",
			`<32>"\u202e\u009b\u007f\u200b\u2028\udb40\udc41"<0>`},
		{"nothing to see", "\"\u034f\u115f\u180b\u3164\ufe0f\uffa0\U000e0100\"",
			`<32>"\u034f\u115f\u180b\u3164\ufe0f\uffa0\udb40\udd00"<0>`},
	}
	sgr := regexp.MustCompile("\x1b\\[([0-9]+)m")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := JSON([]byte(tt.text), true)
			if err != nil {
				t.Fatal(err)
			}
			if got := sgr.ReplaceAllString(got, "<$1>"); got != tt.want {
				t.Errorf("got\n%s\nwant\n%s", got, tt.want)
			}
			plain, err := JSON([]byte(tt.text), false)
			if err != nil {
				t.Fatal(err)
			}
			if want := sgr.ReplaceAllString(got, ""); plain != want {
				t.Errorf("without colours\n%s\nwant\n%s", plain, want)
			}
		})
	}
}

func TestInvalidJSON(t *testing.T) {
	for _, text := range []string{"", "text", "{", `{"a":1,}`, "1 2", "'a'", "\"\x1b\"", "\"\xff\"", "NaN"} {
		if got, err := JSON([]byte(text), false); err == nil {
			t.Errorf("JSON(%q) = %q, want an error", text, got)
		}
	}
}

func TestDeepJSON(t *testing.T) {
	text := strings.Repeat("[", 500) + "0" + strings.Repeat("]", 500)
	out, err := JSON([]byte(text), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > 24*len(text) || strings.Join(strings.Fields(out), "") != text {
		t.Fatalf("deep JSON grew to %d bytes or changed contents", len(out))
	}
}

func TestScan(t *testing.T) {
	for _, tt := range []struct{ kind, raw, want string }{
		{"text", "abc\x1b[2J\nxyz", "abc\\u001b[2J\nxyz"},
		{"binary", "\xff\x00", "2 bytes\n00000000  ff 00"},
		{"binary", "\x00", "1 byte\n00000000  00"},
		{"URL", "https://example.org/\u202e", "example.org/\\u202e"},
		{"Wi-Fi", "WIFI:S:a\\;b;T:WPA;P:p;;", "Network: a\\;b\nSecurity: WPA\nPassword: p"},
		{"vCard", "BEGIN:VCARD\r\nFN:Alice\r\nEND:VCARD", "VCARD\nName: Alice\nEND"},
	} {
		t.Run(fmt.Sprintf("%s %q", tt.kind, tt.raw), func(t *testing.T) {
			kind, display := Scan([]byte(tt.raw))
			if kind != tt.kind || !strings.Contains(display, tt.want) {
				t.Fatalf("got %s %q", kind, display)
			}
		})
	}
}
