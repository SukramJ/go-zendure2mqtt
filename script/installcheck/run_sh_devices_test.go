// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package installcheck_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestTheAddOnWritesItsDevices: the add-on writes the device list, and when it
// cannot, it starts with the one of the last start.
func TestTheAddOnWritesItsDevices(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	script, err := os.ReadFile("../run.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, block, ok := strings.Cut(string(script), "CONFIG=\"/data/config.yaml\"\n")
	block, _, ok2 := strings.Cut(block, "bashio::log.info \"Configuration prepared")
	if !ok || !ok2 {
		t.Fatal("run.sh has no device block")
	}
	const stub = `
set -e
bashio::config.has_value() { true; }
bashio::config() {
  case "$1" in
    *keys) echo 0; echo 1 ;;
    *'[0].sn') echo SN1 ;; *'[0].host') echo 192.0.2.1 ;; *'[0].device_name') echo Cellar ;;
    *'[1].sn') echo SN2 ;; *'[1].host') echo 192.0.2.2 ;;
    *) echo null ;;
  esac
}
bashio::log.error() { echo "error: $1"; }
`
	const want = `LOCAL_DEVICES:
  - SN: "SN1"
    HOST: "192.0.2.1"
    DEVICE_NAME: "Cellar"
  - SN: "SN2"
    HOST: "192.0.2.2"
`
	run := func(dir string) (string, error) {
		raw, err := exec.CommandContext(t.Context(), bash, "-c", stub+`CONFIG="$1"`+"\n"+block+"\necho started\n", "run.sh", filepath.Join(dir, "config.yaml")).CombinedOutput()
		return string(raw), err
	}
	for name, tc := range map[string]struct {
		before   string
		readOnly bool
		starts   bool
		after    string
	}{
		"first start":           {starts: true, after: want},
		"another list":          {before: "LOCAL_DEVICES: []\n", starts: true, after: want},
		"no room, same list":    {before: want, readOnly: true, starts: true, after: want},
		"no room, another list": {before: "LOCAL_DEVICES: []\n", readOnly: true, starts: true, after: "LOCAL_DEVICES: []\n"},
		"no room, first start":  {readOnly: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "config.yaml")
			if tc.before != "" {
				if err := os.WriteFile(file, []byte(tc.before), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.readOnly {
				if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // a directory needs x
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // a directory needs x
			}
			out, err := run(dir)
			if started := err == nil && strings.HasSuffix(out, "started\n"); started != tc.starts {
				t.Errorf("started %v:\n%s", started, out)
			}
			if got, _ := os.ReadFile(file); string(got) != tc.after {
				t.Errorf("the file has %q, want %q", got, tc.after)
			}
			if said := strings.Contains(out, "error: "); said != (tc.readOnly && tc.before != want) {
				t.Errorf("says an error: %v\n%s", said, out)
			}
		})
	}
}
