// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package relay

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestLookup(t *testing.T) {
	tests := []struct {
		relay string
		want  string
	}{
		{"192.0.2.1", "192.0.2.1:9009"},
		{"192.0.2.1:80", "192.0.2.1:80"},
		{"2001:db8::1", "[2001:db8::1]:9009"},
		{"[2001:db8::1]", "[2001:db8::1]:9009"},
		{"[2001:db8::1]:80", "[2001:db8::1]:80"},
	}
	for _, tt := range tests {
		got, err := Lookup(t.Context(), tt.relay)
		if err != nil || !slices.Equal(got, []string{tt.want}) {
			t.Errorf("Lookup(%q) = %q, %v, want %q", tt.relay, got, err, tt.want)
		}
	}
	for _, relay := range []string{
		"", ":9009", "relay.example:", "relay.example:0", "relay.example:65536", "relay.example:x",
		"a:b:80", "[relay.example]:80", "user@relay.example", "http://relay.example", "a b",
	} {
		if got, err := Lookup(t.Context(), relay); err == nil {
			t.Errorf("Lookup(%q) = %q, want an error", relay, got)
		}
	}
}

func TestPublicList(t *testing.T) {
	const prefix = "v=croc1;relays="
	list := prefix + "One.example:9009, [2001:DB8::1]:1234"
	if got := parseRelays([]string{"v=spf1 -all", list}); !slices.Equal(got, []string{"one.example:9009", "[2001:db8::1]:1234"}) {
		t.Fatalf("unexpected public relays %v", got)
	}
	var entries []string
	for i := range 65 {
		entries = append(entries, fmt.Sprintf("relay%d.example:9009", i))
	}
	if len(parseRelays([]string{prefix + strings.Join(entries[:64], ",")})) != 64 {
		t.Fatal("refused 64 relays")
	}
	for _, tt := range []struct {
		name    string
		records []string
	}{
		{"missing", nil},
		{"two lists", []string{list, list}},
		{"duplicate", []string{list + ",ONE.EXAMPLE:9009"}},
		{"empty entry", []string{list + ","}},
		{"no port", []string{prefix + "relay.example"}},
		{"bad port", []string{list + ",test:09009"}},
		{"bad host", []string{list + ",test#1:9009"}},
		{"too many", []string{prefix + strings.Join(entries, ",")}},
		{"too long", []string{prefix + strings.Repeat("x", 16384) + ":9009"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseRelays(tt.records); got != nil {
				t.Fatalf("accepted invalid relay list %v", got)
			}
		})
	}
}

func TestPublicAddresses(t *testing.T) {
	for _, address := range []string{
		"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.0.1", "169.254.1.1",
		"100.64.0.1", "0.0.0.0", "224.0.0.1", "::ffff:127.0.0.1", "::", "::1",
		"fc00::1", "fe80::1", "ff01::1",
	} {
		t.Run(address, func(t *testing.T) {
			if _, err := LookupPublic(t.Context(), address); err == nil {
				t.Error("accepted a nonpublic address")
			}
			if _, err := Lookup(t.Context(), address); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, address := range []string{"192.0.2.1:9009", "[2001:db8::1]:1234"} {
		if got, err := LookupPublic(t.Context(), address); err != nil || !slices.Equal(got, []string{address}) {
			t.Errorf("public address %s gave %v, %v", address, got, err)
		}
	}
}
