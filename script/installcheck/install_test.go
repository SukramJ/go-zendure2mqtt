// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

// Package installcheck_test runs the functions of install.sh without installing
// anything, and the tracked git hook.
package installcheck_test

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

// installed runs install_release in a directory that holds what setup makes,
// with systemctl and install replaced: the service is up while the installed
// program is not the text "broken", and a file named bad cannot be copied. It
// returns whether the script succeeded and a listing of what is left.
func installed(t *testing.T, setup string) (ok bool, left map[string]string) {
	t.Helper()
	root := t.TempDir()
	const stubs = `
PREFIX="$ROOT/app"; CONFIG_DIR="$ROOT/etc"; SYSTEMD_UNIT="$ROOT/d.service"; CONFIG_FILE="$ROOT/config.yaml"; WORK="$ROOT/work"
sleep() { :; }
sync() { :; }
running() { [ "$(cat "$ROOT/state" 2>/dev/null)" = up ]; }
systemctl() {
	case "$1" in
		restart) if [ "$(cat "$PREFIX/zendure2mqtt")" = broken ]; then echo down; else echo up; fi > "$ROOT/state" ;;
		stop) echo down > "$ROOT/state" ;;
		is-active) running ;;
	esac
}
install() {
	local args=() dir=0
	while [ $# -gt 0 ]; do
		case "$1" in
			-d) dir=1; shift ;;
			-m|-o|-g) shift 2 ;;
			*) args+=("$1"); shift ;;
		esac
	done
	if [ "$dir" = 1 ]; then mkdir -p "${args[0]}"; return; fi
	[ "$(cat "${args[0]}")" != bad ] || { echo "No space left on device" >&2; return 1; }
	cp "${args[0]}" "${args[1]}"
}
mkdir "$WORK" "$ROOT/stage"
for f in zendure2mqtt zendure2mqtt-util zendure.yaml config-template.yaml README.md LICENSE changelog.md; do echo new > "$ROOT/stage/$f"; done
old() { mkdir "$PREFIX"; echo old > "$PREFIX/zendure2mqtt"; echo old > "$SYSTEMD_UNIT"; echo up > "$ROOT/state"; }
trap on_exit EXIT
`
	bash, err := exec.LookPath("bash")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("no bash")
	}
	if _, err := os.Stat("../install.sh"); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), bash, "-c", ". ../install.sh\n"+stubs+setup+"\ninstall_release \"$ROOT/stage\"\n")
	cmd.Env = append(os.Environ(), "ROOT="+root, "SERVICE_NAME=d")
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	left = map[string]string{}
	entries, rerr := os.ReadDir(root)
	if rerr != nil {
		t.Fatal(rerr)
	}
	for _, e := range entries {
		file := filepath.Join(root, e.Name())
		if e.IsDir() {
			file = filepath.Join(file, "zendure2mqtt")
		}
		content, _ := os.ReadFile(file)
		name := regexp.MustCompile(`\d{14}$`).ReplaceAllStringFunc(e.Name(), func(s string) string {
			if strings.HasPrefix(s, "2020") {
				return s
			}
			return "NOW"
		})
		left[name] = strings.TrimSpace(string(content))
	}
	delete(left, "stage")
	return err == nil, left
}

// TestAnUpdateKeepsOneBackup: the version before is kept, older ones and
// nothing else are removed.
func TestAnUpdateKeepsOneBackup(t *testing.T) {
	ok, left := installed(t, `old; mkdir "$PREFIX.bak.20200101000000" "$PREFIX.bak.mine"`)
	if !ok {
		t.Error("the update failed")
	}
	if left["app"] != "new" || left["app.bak.NOW"] != "old" || left["state"] != "up" || left["d.service.bak"] != "old" {
		t.Errorf("left: %v", left)
	}
	if _, there := left["app.bak.20200101000000"]; there {
		t.Error("the backup of an earlier run is still there")
	}
	if _, there := left["app.bak.mine"]; !there {
		t.Error("a directory that is no backup of the installer was removed")
	}
}

// TestAFailedUpdateLeavesTheOldVersionRunning, whatever fails: the copy
// because the disk is full, or the new version because it does not start.
func TestAFailedUpdateLeavesTheOldVersionRunning(t *testing.T) {
	for name, setup := range map[string]string{
		"full disk":      `old; echo bad > "$ROOT/stage/README.md"`,
		"does not start": `old; echo broken > "$ROOT/stage/zendure2mqtt"`,
		"no swap":        `old; mv() { case "$1" in *.new) return 1;; *) command mv "$@";; esac; }`,
	} {
		t.Run(name, func(t *testing.T) {
			ok, left := installed(t, setup)
			if ok {
				t.Error("the script reports success")
			}
			want := map[string]string{"app": "old", "d.service": "old", "state": "up"}
			if name != "full disk" {
				want["d.service.bak"] = "old"
			}
			if !maps.Equal(left, want) {
				t.Errorf("left %v, want %v", left, want)
			}
		})
	}
}

// TestAFirstInstallationThatDoesNotStartStays: the user corrects the
// configuration and starts it.
func TestAFirstInstallationThatDoesNotStartStays(t *testing.T) {
	ok, left := installed(t, `echo broken > "$ROOT/stage/zendure2mqtt"`)
	if ok {
		t.Error("the script reports success")
	}
	if left["app"] != "broken" || left["d.service"] == "" {
		t.Errorf("left: %v", left)
	}
}

// TestAnUpdateKeepsAChangedList: the new version uses its own zendure.yaml, and one
// the user changed is kept for good, where no later update removes it.
func TestAnUpdateKeepsAChangedList(t *testing.T) {
	// kept is the content of every list saved beside the configuration.
	const kept = `; for f in "$CONFIG_DIR"/*; do [ -f "$f" ] && cat "$f" >> "$ROOT/kept"; done; cat "$PREFIX/zendure.yaml" > "$ROOT/used"`
	for name, tc := range map[string]struct{ setup, kept string }{
		"changed":              {`old; echo mine > "$PREFIX/zendure.yaml"; echo old > "$PREFIX/zendure.yaml.orig"`, "mine"},
		"not changed":          {`old; echo old > "$PREFIX/zendure.yaml"; echo old > "$PREFIX/zendure.yaml.orig"`, ""},
		"from before .orig":    {`old; echo mine > "$PREFIX/zendure.yaml"`, "mine"},
		"saved already":        {`old; echo mine > "$PREFIX/zendure.yaml"; mkdir "$CONFIG_DIR"; echo mine > "$CONFIG_DIR/zendure.kept.1.yaml"`, "mine"},
		"no room for the copy": {`old; echo bad > "$PREFIX/zendure.yaml"`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			ok, left := installed(t, tc.setup+"\ntrap 'on_exit_kept' EXIT\non_exit_kept() { local status=$?"+kept+"; (exit $status); on_exit; }")
			if ok != (name != "no room for the copy") {
				t.Errorf("the script's success: %v", ok)
			}
			used := "new"
			if !ok {
				used = "bad" // the version before, with its list
			}
			if left["kept"] != tc.kept || left["used"] != used {
				t.Errorf("kept %q and used %q, want %q and %q", left["kept"], left["used"], tc.kept, used)
			}
		})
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

// TestTheDocumentedContainerComesBack: Docker starts a container again after a
// power cut only with a restart policy, and --rm deletes one that has ended.
func TestTheDocumentedContainerComesBack(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for line := range strings.Lines(string(readme)) {
		if !strings.Contains(line, "docker run") || !strings.Contains(line, " -d") {
			continue
		}
		found++
		if !strings.Contains(line, "--restart unless-stopped") || strings.Contains(line, "--rm") {
			t.Errorf("%q does not survive a power cut", strings.TrimSpace(line))
		}
	}
	if found == 0 {
		t.Error("README.md shows no docker run")
	}
}
