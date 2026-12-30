// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package config_test

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/SukramJ/go-zendure2mqtt/internal/config"
)

const webOn = "MQTT_SERVER: b\nWEB_ENABLE: true\n"

// Who may open the page comes from the file or, with commas, from the
// environment; a bare address is a prefix of its own.
func TestWebAccessLists(t *testing.T) {
	load := func(yaml string, env map[string]string) *config.Config {
		t.Helper()
		cfg, err := config.Load(strings.NewReader(webOn+yaml), fakeEnv{vals: env})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	pfx := netip.MustParsePrefix
	for name, cfg := range map[string]*config.Config{
		"file": load(`
WEB_ALLOWED_HOSTS: [nas.local, bridge]
WEB_TRUSTED_PROXIES: [172.30.32.2]
WEB_ALLOWED_PEERS: [192.0.2.0/24, "::1"]
`, nil),
		"env": load("", map[string]string{
			"ZENDURE_WEB_ALLOWED_HOSTS":   "nas.local, bridge",
			"ZENDURE_WEB_TRUSTED_PROXIES": "172.30.32.2/32",
			"ZENDURE_WEB_ALLOWED_PEERS":   "192.0.2.0/24,::1",
		}),
	} {
		if want := []string{"nas.local", "bridge"}; !slices.Equal(cfg.WebAllowedHosts, want) {
			t.Errorf("%s: hosts = %v, want %v", name, cfg.WebAllowedHosts, want)
		}
		if got, want := cfg.WebTrustedProxyPrefixes(), []netip.Prefix{pfx("172.30.32.2/32")}; !slices.Equal(got, want) {
			t.Errorf("%s: proxies = %v, want %v", name, got, want)
		}
		if got, want := cfg.WebAllowedPeerPrefixes(), []netip.Prefix{pfx("192.0.2.0/24"), pfx("::1/128")}; !slices.Equal(got, want) {
			t.Errorf("%s: peers = %v, want %v", name, got, want)
		}
	}
	for name, cfg := range map[string]*config.Config{
		"default":   load("", nil),
		"empty env": load("", map[string]string{"ZENDURE_WEB_ALLOWED_PEERS": ""}),
	} {
		if len(cfg.WebAllowedHosts)+len(cfg.WebTrustedProxyPrefixes())+len(cfg.WebAllowedPeerPrefixes()) != 0 {
			t.Errorf("%s: the lists are not empty: %+v", name, cfg)
		}
	}
}

func TestWebAccessIsValidated(t *testing.T) {
	for _, tt := range []struct {
		name, yaml string
		want       []string
	}{
		{"user without password", "WEB_USER: a\n", []string{"WEB_USER and WEB_PASSWORD"}},
		{"password without user", "WEB_PASSWORD: b\n", []string{"WEB_USER and WEB_PASSWORD"}},
		{"host with port", "WEB_ALLOWED_HOSTS: [\"nas.local:8080\"]\n", []string{"WEB_ALLOWED_HOSTS", "nas.local:8080"}},
		{"host as URL", "WEB_ALLOWED_HOSTS: [\"http://nas.local\"]\n", []string{"WEB_ALLOWED_HOSTS", "http://nas.local"}},
		{"empty host", "WEB_ALLOWED_HOSTS: [\"\"]\n", []string{"WEB_ALLOWED_HOSTS"}},
		{"proxy by name", "WEB_TRUSTED_PROXIES: [proxy.lan]\n", []string{"WEB_TRUSTED_PROXIES", "proxy.lan"}},
		{"peer with a bad length", "WEB_ALLOWED_PEERS: [192.0.2.0/33]\n", []string{"WEB_ALLOWED_PEERS", "192.0.2.0/33"}},
		{"IPv4 prefix in IPv6 form", "WEB_ALLOWED_PEERS: [\"::ffff:192.0.2.0/120\"]\n", []string{"WEB_ALLOWED_PEERS"}},
	} {
		_, err := config.Load(strings.NewReader(webOn+tt.yaml), nil)
		if _, ok := errors.AsType[*config.ValidationError](err); !ok {
			t.Errorf("%s: error = %v, want a ValidationError", tt.name, err)
			continue
		}
		for _, s := range tt.want {
			if !strings.Contains(err.Error(), s) {
				t.Errorf("%s: %v does not name %q", tt.name, err, s)
			}
		}
	}
}

// A list whose entries do not parse still admits nobody.
func TestUnreadablePeersAdmitNobody(t *testing.T) {
	got := (&config.Config{WebAllowedPeers: config.StringList{"x"}}).WebAllowedPeerPrefixes()
	if len(got) != 1 || got[0].Contains(netip.MustParseAddr("192.0.2.1")) {
		t.Errorf("peers = %v", got)
	}
}

// The report of a failed start names what the configuration holds, also
// when it was refused.
func TestRefusedConfigIsReturnedForTheReport(t *testing.T) {
	cfg, err := config.Load(strings.NewReader("MQTT_SERVER: b\nMQTT_LOGIN: bridge-login\nREFRESH: 1\n"), nil)
	if err == nil || cfg == nil || cfg.MQTTLogin != "bridge-login" {
		t.Errorf("cfg = %v, err = %v", cfg, err)
	}
}
