// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package installcheck_test

import (
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Without a password the page serves Ingress alone, also on a mapped port;
// with one it asks for it, whoever connects. Half a login goes through as it
// is, and the daemon refuses it.
func TestRunScriptSaysWhoMayOpenThePage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the script is for Linux")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	raw, err := os.ReadFile("../run.sh")
	if err != nil {
		t.Fatal(err)
	}
	// What follows writes the unit list to /data and starts the daemon.
	script, _, ok := strings.Cut(string(raw), "# --- LOCAL_DEVICES")
	if !ok {
		t.Fatal("run.sh has no LOCAL_DEVICES section")
	}
	const stub = `
bashio::config() { local v="opt_$1"; printf '%s' "${!v}"; }
bashio::config.has_value() { local v="opt_$1"; [ -n "${!v}" ]; }
bashio::config.true() { local v="opt_$1"; [ "${!v}" = "true" ]; }
bashio::services.available() { true; }
bashio::services() { case "$2" in host) printf broker ;; port) printf 1883 ;; esac; }
bashio::log.info() { :; }
bashio::log.warning() { :; }
`
	const show = `
printf '%s' "user=${ZENDURE_WEB_USER-unset} password=${ZENDURE_WEB_PASSWORD-unset} ` +
		`proxies=${ZENDURE_WEB_TRUSTED_PROXIES-unset} peers=${ZENDURE_WEB_ALLOWED_PEERS-unset}"`
	for _, tt := range []struct {
		name string
		env  []string
		want string
	}{
		{"no login", nil, "user=unset password=unset proxies=172.30.32.2/32 peers=172.30.32.2/32"},
		{"login", []string{"opt_web_user=a", "opt_web_password=b"}, "user=a password=b proxies=172.30.32.2/32 peers=unset"},
		{"user alone", []string{"opt_web_user=a"}, "user=a password=unset proxies=172.30.32.2/32 peers=172.30.32.2/32"},
		{"password alone", []string{"opt_web_password=b"}, "user=unset password=b proxies=172.30.32.2/32 peers=unset"},
	} {
		cmd := exec.CommandContext(t.Context(), bash, "-c", stub+script+show) //nolint:gosec // the script of this repository
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, tt.env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", tt.name, err, out)
		}
		if got := string(out); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}

// TestAddonOptionsAgree: an option without a schema makes the Supervisor
// refuse the configuration, and one run.sh does not read has no effect.
func TestAddonOptionsAgree(t *testing.T) {
	raw, err := os.ReadFile("../../addon/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var addon struct {
		Options map[string]any `yaml:"options"`
		Schema  map[string]any `yaml:"schema"`
	}
	if err := yaml.Unmarshal(raw, &addon); err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("../run.sh")
	if err != nil {
		t.Fatal(err)
	}
	read := map[string]bool{}
	for _, m := range regexp.MustCompile(`bashio::config '([a-z_]+)`).FindAllStringSubmatch(string(script), -1) {
		read[m[1]] = true
		if _, ok := addon.Schema[m[1]]; !ok {
			t.Errorf("run.sh reads %q, which is no option", m[1])
		}
	}
	for k := range addon.Schema {
		if _, ok := addon.Options[k]; !ok || !read[k] {
			t.Errorf("option %q: default %v, read by run.sh %v", k, ok, read[k])
		}
	}
	for k := range addon.Options {
		if _, ok := addon.Schema[k]; !ok {
			t.Errorf("option %q has no schema", k)
		}
	}
}

// TestNoExportHidesAnError: in `export X="$(…)"` the shell drops the exit code of
// the command, so the add-on would start with an empty value when the Supervisor
// does not answer.
func TestNoExportHidesAnError(t *testing.T) {
	script, err := os.ReadFile("../run.sh")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(script)) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "export ") && strings.Contains(line, "$(") {
			t.Errorf("assign first, export after: %s", line)
		}
	}
}
