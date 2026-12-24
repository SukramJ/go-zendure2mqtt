// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package diag

import (
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"

	"github.com/SukramJ/go-zendure2mqtt/internal/config"
	"github.com/SukramJ/go-zendure2mqtt/internal/version"
)

// Repository is where issues about this bridge go.
const Repository = "SukramJ/go-zendure2mqtt"

// appName names the bridge in reports and in the state directory.
const appName = "zendure2mqtt"

// Dir is the directory the reports are kept in: <data>/diagreports, where
// data is ZENDURE_DATA_DIR (the add-on sets /data), else the XDG state
// directory. Empty when none can be found: the reports then stay in memory.
func Dir(getenv func(string) string) string {
	if d := getenv(config.EnvPrefix + "DATA_DIR"); d != "" {
		return filepath.Join(d, "diagreports")
	}
	if d := getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, appName, "diagreports")
	}
	if home := getenv("HOME"); home != "" {
		return filepath.Join(home, ".local", "state", appName, "diagreports")
	}
	return ""
}

// Install names how the bridge runs: the Home Assistant add-on (the
// Supervisor sets SUPERVISOR_TOKEN), a container, or a plain binary.
func Install(getenv func(string) string, exists func(string) bool) string {
	switch {
	case getenv("SUPERVISOR_TOKEN") != "":
		return "addon"
	case exists("/.dockerenv") || exists("/run/.containerenv"):
		return "container"
	default:
		return "binary"
	}
}

// Bridge names this build for the reports.
func Bridge() diagreport.Bridge {
	return diagreport.Bridge{
		Name:       appName,
		Version:    version.Version,
		Commit:     version.Commit,
		Install:    Install(os.Getenv, fileExists),
		Repository: Repository,
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// Environment is the configuration as a report shows it: its shape and
// the switches that change behaviour, never a password, a token or a host.
// cfg is read when a report begins; nil (no configuration yet) yields
// nothing but the uptime.
func Environment(cfg func() *config.Config) func() []diagreport.Attr {
	start := time.Now()
	return func() []diagreport.Attr {
		out := make([]diagreport.Attr, 0, 13)
		out = append(out, diagreport.Attr{Key: "uptime", Value: time.Since(start).Round(time.Second).String()})
		c := cfg()
		if c == nil {
			return out
		}
		return append(out,
			diagreport.Attr{Key: "connection", Value: c.Connection},
			diagreport.Attr{Key: "local_devices", Value: strconv.Itoa(len(c.LocalDevices))},
			diagreport.Attr{Key: "refresh", Value: c.RefreshDuration().String()},
			diagreport.Attr{Key: "cloud_token", Value: strconv.FormatBool(c.CloudConfigured())},
			diagreport.Attr{Key: "cloud_tls_verify", Value: strconv.FormatBool(c.CloudTLSVerify)},
			diagreport.Attr{Key: "mqtt_tls", Value: strconv.FormatBool(c.MQTTTLS)},
			diagreport.Attr{Key: "mqtt_login", Value: strconv.FormatBool(c.MQTTLogin != "")},
			diagreport.Attr{Key: "hass_enable", Value: strconv.FormatBool(c.HASSEnable)},
			diagreport.Attr{Key: "evcc_enable", Value: strconv.FormatBool(c.EVCCEnable)},
			diagreport.Attr{Key: "web_auth", Value: strconv.FormatBool(c.WebUser != "" || c.WebPassword != "")},
			diagreport.Attr{Key: "language", Value: c.Language},
			diagreport.Attr{Key: "debug", Value: strconv.FormatBool(c.Debug)},
		)
	}
}

// Secrets are the secret values of the running configuration the
// redactor must know: the app token, its app key and the two passwords.
func Secrets(cfg *config.Config, appKey string) []string {
	return []string{cfg.CloudAppToken, appKey, cfg.MQTTPassword, cfg.WebPassword}
}

// SecretKeys are the attribute keys that carry a secret, beside the
// redactor's own list.
var SecretKeys = []string{"token", "app_token", "cloud_app_token", "appkey", "app_key", "password"}
