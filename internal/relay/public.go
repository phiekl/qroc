// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package relay

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"regexp"
	"strings"
)

// PublicRelays returns croc's public relay list in random order.
var PublicRelays = func(ctx context.Context) ([]string, error) {
	const domain = "relays.getcroc.com"
	records, err := net.DefaultResolver.LookupTXT(ctx, domain)
	if err != nil {
		return nil, fmt.Errorf("look up public relays at %s: %w", domain, err)
	}
	relays := parseRelays(records)
	if len(relays) == 0 {
		return nil, errors.New("expected one valid list of public relays at " + domain)
	}
	rand.Shuffle(len(relays), func(i, j int) { relays[i], relays[j] = relays[j], relays[i] })
	return relays, nil
}

func parseRelays(records []string) []string {
	const prefix = "v=croc1;relays="
	var relays []string
	for _, record := range records {
		record = strings.TrimSpace(record)
		list, ok := strings.CutPrefix(record, prefix)
		if !ok {
			continue
		}
		if relays != nil || len(record) > 16384 {
			return nil
		}
		relays = strings.Split(list, ",")
		if len(relays) > 64 {
			return nil
		}
		seen := make(map[string]bool)
		for i, entry := range relays {
			entry = strings.TrimSpace(entry)
			name, err := RelayName(entry)
			if err != nil || name != strings.ToLower(entry) || seen[name] {
				return nil
			}
			seen[name] = true
			relays[i] = name
		}
	}
	return relays
}

var hostname = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// RelayName returns the address used in session invitations.
// Host names are case insensitive. The port is always explicit.
func RelayName(relay string) (string, error) {
	host, port, err := splitRelay(relay)
	if err != nil {
		return "", err
	}
	ip, ipErr := netip.ParseAddr(host)
	if len(host) > 254 || (!hostname.MatchString(host) && (ipErr != nil || ip.Zone() != "")) {
		return "", errors.New("expected a relay host name or IP address")
	}
	return net.JoinHostPort(strings.ToLower(host), port), nil
}

// LookupPublic excludes local addresses even when the list or a relay's
// address has been changed in DNS. The child connects only to these IPs.
var LookupPublic = func(ctx context.Context, relay string) ([]string, error) {
	return lookup(ctx, relay, true)
}

var (
	shared      = netip.MustParsePrefix("100.64.0.0/10")
	thisNetwork = netip.MustParsePrefix("0.0.0.0/8")
)

// PublicIP reports whether an address can serve a public relay.
func PublicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() &&
		!shared.Contains(ip) && !thisNetwork.Contains(ip)
}
