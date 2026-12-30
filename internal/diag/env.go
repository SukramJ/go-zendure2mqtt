// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package diag

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"

	"github.com/SukramJ/go-zendure2mqtt/internal/config"
	"github.com/SukramJ/go-zendure2mqtt/internal/version"
)

// Repository is where issues about this bridge go.
const Repository = "SukramJ/go-zendure2mqtt"

// appName names the bridge in reports and in the state directory.
const appName = "zendure2mqtt"

// DataDir is the directory the bridge keeps its files in: ZENDURE_DATA_DIR
// (the add-on sets /data), else its own directory in the XDG state directory.
// Empty when none can be found.
func DataDir(getenv func(string) string) string {
	if d := getenv(config.EnvPrefix + "DATA_DIR"); d != "" {
		return d
	}
	if d := getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, appName)
	}
	if home := getenv("HOME"); home != "" {
		return filepath.Join(home, ".local", "state", appName)
	}
	return ""
}

// Dir is the directory the reports are kept in, diagreports in [DataDir].
// Empty without one: the reports then stay in memory.
func Dir(getenv func(string) string) string {
	d := DataDir(getenv)
	if d == "" {
		return ""
	}
	return filepath.Join(d, "diagreports")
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

// IdentifyMachine names in rec the computer the bridge runs on and its user:
// the host name, the home directory and the name in it. A path in the log,
// --config among them, may have both.
func IdentifyMachine(rec *diagreport.Recorder) {
	host, _ := os.Hostname()
	rec.Identify("host", particular(host)...)
	if home, err := os.UserHomeDir(); err == nil && home != "/" && home != "/root" {
		rec.Identify("file", home)
		rec.Identify("name", particular(filepath.Base(home))...)
	}
}

// IdentifyConfig names in rec what the public variant has to hash and no
// pattern can find: this machine's names, and those the configuration holds.
func IdentifyConfig(rec *diagreport.Recorder, cfg *config.Config) {
	IdentifyMachine(rec)
	bind, _, _ := net.SplitHostPort(cfg.WebBind)
	rec.Identify("host", particular(cfg.MQTTServer, bind)...)
	rec.Identify("host", particular(cfg.WebAllowedHosts...)...)
	rec.Identify("name", particular(cfg.MQTTLogin, cfg.WebUser)...)
	rec.Identify("topic", particular(cfg.MQTTTopic)...)
	rec.Identify("file", particular(cfg.MQTTTLSCA)...)
	for _, d := range cfg.LocalDevices {
		rec.Identify("device", particular(d.SN, d.Host, d.DeviceName)...)
	}
}

// common are names every installation may have. They identify nobody, and
// hashing them would make the log's own names unreadable.
var common = map[string]bool{
	"": true, "localhost": true, "mqtt": true, "mosquitto": true, "core-mosquitto": true,
	"homeassistant": true, "nonroot": true, config.TopicRoot: true, appName: true,
}

// particular leaves out the common names.
func particular(names ...string) []string {
	var out []string
	for _, n := range names {
		if n = strings.TrimSpace(n); !common[strings.ToLower(n)] {
			out = append(out, n)
		}
	}
	return out
}

// SecretKeys are the attribute keys that carry a secret, beside the
// redactor's own list.
var SecretKeys = []string{"token", "app_token", "cloud_app_token", "appkey", "app_key", "password"}
