// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package config

import (
	"errors"
	"net/netip"
	"strings"

	"gopkg.in/yaml.v3"
)

// StringList is a list of texts: a YAML list, or one text with commas, which
// is how an environment variable carries it.
type StringList []string

// UnmarshalYAML implements [yaml.Unmarshaler].
func (l *StringList) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		return n.Decode((*[]string)(l))
	}
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	*l = nil
	for p := range strings.SplitSeq(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			*l = append(*l, p)
		}
	}
	return nil
}

// WebTrustedProxyPrefixes are WEB_TRUSTED_PROXIES as prefixes.
func (c *Config) WebTrustedProxyPrefixes() []netip.Prefix { return prefixes(c.WebTrustedProxies) }

// WebAllowedPeerPrefixes are WEB_ALLOWED_PEERS as prefixes.
func (c *Config) WebAllowedPeerPrefixes() []netip.Prefix { return prefixes(c.WebAllowedPeers) }

// prefixes reads a list [Validate] accepted. An entry that does not
// parse becomes the zero prefix, which contains no address: a list of
// peers never turns into an empty one, which would mean every address.
func prefixes(list StringList) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		p, _ := parsePrefix(s)
		out = append(out, p)
	}
	return out
}

// parsePrefix reads an address or a CIDR prefix. A bare address is the
// prefix that holds it alone.
func parsePrefix(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if a, err := netip.ParseAddr(s); err == nil {
		a = a.Unmap().WithZone("")
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return netip.Prefix{}, errors.New("not an IP address or a CIDR prefix")
	}
	if p.Addr().Is4In6() {
		// The page compares an IPv4 peer as IPv4, so this would match nobody.
		return netip.Prefix{}, errors.New("write an IPv4 prefix as such, e.g. 192.0.2.0/24")
	}
	return p, nil
}

// validateWebAccess checks who may open the web UI.
func validateWebAccess(c *Config, add func(format string, args ...any)) {
	for _, h := range c.WebAllowedHosts {
		if !isHostName(h) {
			add("WEB_ALLOWED_HOSTS must hold host names without scheme, port or path, got %q", h)
		}
	}
	for _, l := range []struct {
		key   string
		items StringList
	}{
		{"WEB_TRUSTED_PROXIES", c.WebTrustedProxies},
		{"WEB_ALLOWED_PEERS", c.WebAllowedPeers},
	} {
		for _, s := range l.items {
			if _, err := parsePrefix(s); err != nil {
				add("%s must hold addresses or CIDR prefixes, got %q: %v", l.key, s, err)
			}
		}
	}
}

// isHostName reports whether s is a bare name or address, as the page
// compares it with the Host header.
func isHostName(s string) bool {
	if _, err := netip.ParseAddr(s); err == nil {
		return true
	}
	return s != "" && !strings.ContainsAny(s, " \t\r\n/\\:@?#*,[]")
}
