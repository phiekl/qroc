// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package relay

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

const defaultPort = "9009"

// Lookup returns the addresses of a relay, which is an IP address or a host name
// with an optional port. It has at most one address for IPv4 and one for IPv6.
func Lookup(ctx context.Context, relay string) ([]string, error) {
	return lookup(ctx, relay, false)
}

func lookup(ctx context.Context, relay string, public bool) ([]string, error) {
	host, port, err := splitRelay(relay)
	if err != nil {
		return nil, err
	}
	found, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("look up the relay: %w", err)
	}
	var v4, v6 []string
	for _, ip := range found {
		if public && !PublicIP(ip) {
			continue
		}
		address := net.JoinHostPort(ip.Unmap().String(), port)
		if ip.Unmap().Is4() {
			v4 = append(v4, address)
		} else {
			v6 = append(v6, address)
		}
	}
	if len(v4)+len(v6) == 0 {
		return nil, fmt.Errorf("no usable address for relay %q", relay)
	}
	return append(v4[:min(len(v4), 1)], v6[:min(len(v6), 1)]...), nil
}

func splitRelay(relay string) (host, port string, err error) {
	// An IPv6 address without brackets can't have a port.
	address := relay
	if strings.HasPrefix(relay, "[") && strings.HasSuffix(relay, "]") {
		address = relay[1 : len(relay)-1]
	}
	if _, err := netip.ParseAddr(address); err == nil {
		return address, defaultPort, nil
	}
	host, port, found := relay, defaultPort, false
	if i := strings.LastIndexByte(relay, ':'); i >= 0 {
		host, port, found = relay[:i], relay[i+1:], true
	}
	if found && strings.HasPrefix(host, "[") {
		inside, closed := strings.CutSuffix(host[1:], "]")
		if _, err := netip.ParseAddr(inside); !closed || err != nil {
			return "", "", fmt.Errorf("the relay %q is not a valid address", relay)
		}
		host = inside
	} else if host == "" || strings.ContainsAny(host, " \t/?#@\\[]:") {
		return "", "", fmt.Errorf("the relay %q is not a host with an optional port", relay)
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return "", "", fmt.Errorf("the relay %q has no valid port", relay)
	}
	return host, strings.TrimLeft(port, "0"), nil
}
