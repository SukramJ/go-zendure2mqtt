// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package evcc_test

import (
	"errors"
	"maps"
	"testing"

	"github.com/SukramJ/go-zendure2mqtt/internal/evcc"
)

func values(vs []evcc.Value) map[evcc.Item]any {
	out := map[evcc.Item]any{}
	for _, v := range vs {
		out[v.Item] = v.Value
	}
	return out
}

// Battery power is evcc's: positive while discharging, negative while
// charging.
func TestDeriveSigns(t *testing.T) {
	t.Parallel()
	got := values(evcc.Derive(map[string]any{
		"packInputPower": float64(800), "outputPackPower": float64(0),
		"electricLevel": float64(57), "solarInputPower": float64(320),
	}))
	want := map[evcc.Item]any{
		{Role: evcc.RoleBattery, Key: evcc.KeyPower}: float64(800),
		{Role: evcc.RoleBattery, Key: evcc.KeySoC}:   float64(57),
		{Role: evcc.RolePV, Key: evcc.KeyPower}:      float64(320),
	}
	if !maps.Equal(got, want) {
		t.Fatalf("discharging: %v, want %v", got, want)
	}

	got = values(evcc.Derive(map[string]any{"packInputPower": float64(0), "outputPackPower": float64(1200)}))
	if p := got[evcc.Item{Role: evcc.RoleBattery, Key: evcc.KeyPower}]; p != float64(-1200) {
		t.Fatalf("charging: power %v, want -1200", p)
	}
}

// A partial report publishes nothing it would have to guess.
func TestDerivePartial(t *testing.T) {
	t.Parallel()
	got := values(evcc.Derive(map[string]any{"packInputPower": float64(100)}))
	if len(got) != 0 {
		t.Fatalf("partial report derived %v", got)
	}
}

func TestParseMode(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]evcc.Mode{
		"1": evcc.ModeNormal, "2": evcc.ModeHoldDischarge, "3": evcc.ModeCharge, "5": evcc.ModeDischarge,
		"normal": evcc.ModeNormal, "HOLD": evcc.ModeHoldDischarge, "holddischarge": evcc.ModeHoldDischarge,
		"\t2\n": evcc.ModeHoldDischarge, "Charge": evcc.ModeCharge, "discharge": evcc.ModeDischarge,
	} {
		if got, err := evcc.ParseMode(in); err != nil || got != want {
			t.Errorf("ParseMode(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"0", "4", "6", "holdcharge", "", "on"} {
		if _, err := evcc.ParseMode(in); !errors.Is(err, evcc.ErrMode) {
			t.Errorf("ParseMode(%q) err = %v, want ErrMode", in, err)
		}
	}
}

func TestTargets(t *testing.T) {
	t.Parallel()
	props := map[string]any{"chargeMaxLimit": float64(2400), "inverseMaxPower": float64(800)}
	target := func(m evcc.Mode, props map[string]any) map[string]any {
		t.Helper()
		got, err := evcc.Target(m, props, 1200)
		if err != nil {
			t.Fatalf("%s: %v", m, err)
		}
		return got
	}
	if got, want := target(evcc.ModeHoldDischarge, props), map[string]any{"smartMode": 1, "outputLimit": 0}; !maps.Equal(got, want) {
		t.Errorf("holddischarge = %v, want %v", got, want)
	}
	want := map[string]any{"smartMode": 1, "acMode": 1, "inputLimit": 2400, "outputLimit": 0}
	if got := target(evcc.ModeCharge, props); !maps.Equal(got, want) {
		t.Errorf("charge = %v, want %v", got, want)
	}
	// Without chargeMaxLimit, the configured charge power.
	if got := target(evcc.ModeCharge, nil); got["inputLimit"] != 1200 {
		t.Errorf("charge fallback inputLimit = %v, want 1200", got["inputLimit"])
	}
	want = map[string]any{"smartMode": 1, "acMode": 2, "inputLimit": 0, "outputLimit": 800}
	if got := target(evcc.ModeDischarge, props); !maps.Equal(got, want) {
		t.Errorf("discharge = %v, want %v", got, want)
	}
	// Without an output ceiling there is nothing to discharge at.
	for _, p := range []map[string]any{nil, {"inverseMaxPower": float64(0)}} {
		if _, err := evcc.Target(evcc.ModeDischarge, p, 1200); !errors.Is(err, evcc.ErrNoDischargePower) {
			t.Errorf("discharge with %v: err = %v, want ErrNoDischargePower", p, err)
		}
	}
	if got := target(evcc.ModeNormal, props); got != nil {
		t.Errorf("normal has a target: %v", got)
	}
}

// holddischarge gives back the charging side the bridge has written, and nothing
// else; without the earlier value it is refused.
func TestGiveBack(t *testing.T) {
	t.Parallel()
	saved := map[string]any{"acMode": 1, "inputLimit": 600, "outputLimit": 800, "smartMode": 0}
	for _, tc := range []struct {
		sent []string
		want map[string]any
	}{
		{nil, map[string]any{}},
		{[]string{"outputLimit", "smartMode"}, map[string]any{}},
		{[]string{"inputLimit"}, map[string]any{"inputLimit": 600}},
		{[]string{"acMode", "inputLimit", "outputLimit"}, map[string]any{"acMode": 1, "inputLimit": 600}},
	} {
		sent := map[string]bool{}
		for _, k := range tc.sent {
			sent[k] = true
		}
		got := map[string]any{}
		if err := evcc.GiveBack(got, saved, sent); err != nil || !maps.Equal(got, tc.want) {
			t.Errorf("sent %v: %v, %v; want %v", tc.sent, got, err, tc.want)
		}
	}
	err := evcc.GiveBack(map[string]any{}, map[string]any{"acMode": 1}, map[string]bool{"acMode": true, "inputLimit": true})
	if !errors.Is(err, evcc.ErrNotReported) {
		t.Errorf("without the earlier inputLimit: err = %v, want ErrNotReported", err)
	}
}

// The limits are evcc's units: deci-percent becomes percent.
func TestDeriveLimits(t *testing.T) {
	t.Parallel()
	got := values(evcc.Derive(map[string]any{
		"minSoc": float64(150), "socSet": float64(950),
		"chargeMaxLimit": float64(1200), "inverseMaxPower": float64(800),
	}))
	want := map[evcc.Item]any{
		{Role: evcc.RoleBattery, Key: evcc.KeyMinSoC}:            float64(15),
		{Role: evcc.RoleBattery, Key: evcc.KeyMaxSoC}:            float64(95),
		{Role: evcc.RoleBattery, Key: evcc.KeyMaxChargePower}:    float64(1200),
		{Role: evcc.RoleBattery, Key: evcc.KeyMaxDischargePower}: float64(800),
	}
	if !maps.Equal(got, want) {
		t.Fatalf("limits: %v, want %v", got, want)
	}
}

// Modes are evcc's names, and each parses back to itself.
func TestModes(t *testing.T) {
	t.Parallel()
	for _, m := range evcc.Modes() {
		if got, err := evcc.ParseMode(string(m)); err != nil || got != m {
			t.Errorf("ParseMode(%q) = %q, %v", m, got, err)
		}
	}
}

func TestSnapshotAndDiff(t *testing.T) {
	t.Parallel()
	props := map[string]any{
		"acMode": float64(2), "inputLimit": float64(0), "outputLimit": float64(800),
		"smartMode": float64(0), "electricLevel": float64(40),
	}
	snap := evcc.Snapshot(props)
	if want := map[string]any{"acMode": 2, "inputLimit": 0, "outputLimit": 800, "smartMode": 0}; !maps.Equal(snap, want) {
		t.Fatalf("snapshot %v, want %v", snap, want)
	}
	if d := evcc.Diff(snap, props); d != nil {
		t.Fatalf("diff of a state against itself = %v", d)
	}
	hold, err := evcc.Target(evcc.ModeHoldDischarge, props, 1200)
	if err != nil {
		t.Fatal(err)
	}
	if d, want := evcc.Diff(hold, props), map[string]any{"smartMode": 1, "outputLimit": 0}; !maps.Equal(d, want) {
		t.Fatalf("hold diff %v, want %v", d, want)
	}
	// A property the unit never reported is not part of the snapshot.
	if snap := evcc.Snapshot(map[string]any{"acMode": float64(1)}); len(snap) != 1 {
		t.Fatalf("snapshot of a partial report: %v", snap)
	}
}

// Every status item has a display name in both languages for the web UI.
func TestItemNames(t *testing.T) {
	for _, it := range evcc.StatusItems() {
		en, de := it.Name("en"), it.Name("de")
		if en == it.String() || de == it.String() || en == de {
			t.Errorf("%s: names en=%q de=%q", it, en, de)
		}
	}
	if got := (evcc.Item{Role: evcc.RoleBattery, Key: evcc.KeyPower}).Unit(); got != "W" {
		t.Errorf("battery/power unit = %q, want W", got)
	}
}
