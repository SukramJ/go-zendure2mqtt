// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

// Package installcheck_test runs the functions of install.sh without installing
// anything, and the tracked git hook.
package installcheck_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/SukramJ/go-zendure2mqtt/internal/config"
)

// sourced runs commands in a bash that has read install.sh, with input as the
// answers typed into the wizard, and returns what they print on stdout.
func sourced(t *testing.T, input, commands string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the installer is for Linux")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	// Go keeps a test's result until a file the test itself looked at changes;
	// it does not see what bash reads.
	for _, file := range []string{"../install.sh", "../../config-template.yaml"} {
		if _, err := os.Stat(file); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), bash, "-c", ". ../install.sh; TTY=/dev/stdin\n"+commands)
	cmd.Stdin = strings.NewReader(input)
	cmd.Env = append(os.Environ(), "PREFIX=/opt/z", "CONFIG_FILE=/etc/z/config.yaml", "REPO=owner/repo")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v\n%s", err, stderr.String())
	}
	return string(out)
}

// TestReleaseAddressHasTheTag: the tag of a release has a "v", the names of its
// files do not.
func TestReleaseAddressHasTheTag(t *testing.T) {
	got := strings.Fields(sourced(t, "", `
curl() {
	case "$*" in
		*api.github.com*) printf '{\n  "tag_name": "v1.2.3",\n  "name": "v1.2.3"\n}\n' ;;
		*) printf '%s\n' "${*: -1}" ;;
	esac
}
TAG="$(resolve_latest_tag)"
fetch_release_assets "$TAG" "go-zendure2mqtt-${TAG#v}-linux-amd64.tar.gz" /nowhere`))
	want := []string{
		"https://github.com/owner/repo/releases/download/v1.2.3/go-zendure2mqtt-1.2.3-linux-amd64.tar.gz",
		"https://github.com/owner/repo/releases/download/v1.2.3/SHA256SUMS",
	}
	if !slices.Equal(got, want) {
		t.Errorf("downloads\n%q, want\n%q", got, want)
	}
}

// TestWizardWritesAConfigurationTheDaemonReads gives the answers a user types
// and loads the file that comes out of them as the daemon does.
func TestWizardWritesAConfigurationTheDaemonReads(t *testing.T) {
	const token = `QUJD+/x==`
	tests := []struct {
		name       string
		answers    []string
		connection string
		devices    []config.LocalDevice
		token      string
		server     string
		hass       bool
	}{
		{
			name: "two local units",
			answers: []string{
				"local", "SN1", "192.0.2.10", `Bal"kon \ Süd`, "SN2", "zendure.local", "", "", "broker.local", "y",
			},
			connection: "local",
			devices: []config.LocalDevice{
				{SN: "SN1", Host: "192.0.2.10", DeviceName: `Bal"kon \ Süd`},
				{SN: "SN2", Host: "zendure.local"},
			},
			server: "broker.local", hass: true,
		},
		{
			name:       "a unit without an address is left out",
			answers:    []string{"", "SN1", "", "", "", "n"},
			connection: "local", server: "localhost",
		},
		{
			name:       "cloud",
			answers:    []string{"nonsense", "Cloud", token, "", "No"},
			connection: "cloud", token: token, server: "localhost",
		},
		{
			name:       "nothing answered",
			connection: "local", server: "localhost", hass: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			input := ""
			if len(tc.answers) > 0 {
				input = strings.Join(tc.answers, "\n") + "\n"
			}
			file := sourced(t, input, "ask_config; render_config ../../config-template.yaml")
			cfg, err := config.Load(strings.NewReader(file), nil)
			if err != nil {
				t.Fatalf("Load: %v\n%s", err, file)
			}
			if cfg.Connection != tc.connection || cfg.CloudAppToken != tc.token ||
				cfg.MQTTServer != tc.server || cfg.HASSEnable != tc.hass {
				t.Errorf("connection %q, token %q, server %q, hass %v; want %q, %q, %q, %v",
					cfg.Connection, cfg.CloudAppToken, cfg.MQTTServer, cfg.HASSEnable,
					tc.connection, tc.token, tc.server, tc.hass)
			}
			if !slices.Equal(cfg.LocalDevices, tc.devices) {
				t.Errorf("devices = %+v, want %+v", cfg.LocalDevices, tc.devices)
			}
		})
	}
}

// TestUnitNamesTheCatalogAndAPlaceForTheReports: a service starts in the root
// directory, where no catalog is, and its user has no home directory to keep
// the diagnostic reports in.
func TestUnitNamesTheCatalogAndAPlaceForTheReports(t *testing.T) {
	lines := strings.Split(sourced(t, "", "render_unit"), "\n")
	for _, want := range []string{
		"ExecStart=/opt/z/zendure2mqtt --config /etc/z/config.yaml --catalog /opt/z/zendure.yaml",
		"StateDirectory=go-zendure2mqtt",
		"StateDirectoryMode=0700",
		"Environment=XDG_STATE_HOME=/var/lib/go-zendure2mqtt",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("the unit lacks %q", want)
		}
	}
}

// TestUnitIsStartedAgain: the MQTT restart ends the daemon cleanly, after
// which only Restart=always starts it again, and the daemon learns of it by
// the variable.
func TestUnitIsStartedAgain(t *testing.T) {
	lines := strings.Split(sourced(t, "", "render_unit"), "\n")
	for _, want := range []string{"Restart=always", "Environment=ZENDURE_SUPERVISED=1"} {
		if !slices.Contains(lines, want) {
			t.Errorf("the unit lacks %q", want)
		}
	}
}

// TestHookRefusesACommitOnMain runs the hook "make hooks" turns on.
func TestHookRefusesACommitOnMain(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("git runs the hook with its own shell there")
	}
	hook, err := filepath.Abs(filepath.Join("..", "..", ".githooks", "pre-commit"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(hook); err != nil { // as in sourced: Go then sees a change of it
		t.Fatal(err)
	}
	for _, tc := range []struct {
		branch, allow string
		refused       bool
	}{
		{branch: "main", refused: true},
		{branch: "master", refused: true},
		{branch: "main", allow: "1"},
		{branch: "fix/x"},
	} {
		repo := t.TempDir()
		env := append(os.Environ(), "GIT_DIR="+filepath.Join(repo, ".git"), "ALLOW_MAIN_COMMIT="+tc.allow)
		git := exec.CommandContext(t.Context(), "git", "init", "-q", "-b", tc.branch, repo)
		git.Env = env
		if out, err := git.CombinedOutput(); err != nil {
			t.Fatalf("git init: %v\n%s", err, out)
		}
		run := exec.CommandContext(t.Context(), hook) //nolint:gosec // the hook of this repository
		run.Dir, run.Env = repo, env
		out, err := run.CombinedOutput()
		if (err != nil) != tc.refused {
			t.Errorf("branch %s, ALLOW_MAIN_COMMIT=%q: err %v, refused should be %v\n%s",
				tc.branch, tc.allow, err, tc.refused, out)
		}
	}
}
