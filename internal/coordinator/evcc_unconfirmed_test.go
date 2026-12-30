// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package coordinator

import (
	"maps"
	"testing"
	"time"

	"github.com/SukramJ/go-zendure2mqtt/internal/evccstore"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/model"
)

// These tests cover a transport whose writes have no answer, such as the
// cloud: a write without an error may be lost, and only a report shows that it
// arrived.

// newUnconfirmedRig is [newEVCCRigIn] over such a transport.
func newUnconfirmedRig(t *testing.T, dir string) *evccRig {
	t.Helper()
	r := newEVCCRigIn(t, dir, 0)
	r.backend.unconfirmed = true
	return r
}

// charged is a rig whose unit has reported the charge mode.
func charged(t *testing.T, dir string) *evccRig {
	t.Helper()
	r := newUnconfirmedRig(t, dir)
	r.report(t, discharging())
	r.mode(t, "charge")
	r.report(t, charging())
	r.wantMode(t, "charge")
	r.backend.take()
	return r
}

// retry lets the wait of an owed normal pass.
func (r *evccRig) retry(t *testing.T) {
	t.Helper()
	r.now = r.now.Add(evccRetry)
	r.coord.evccFallback(t.Context(), 0)
}

// A normal that is lost on the way is repeated until a report shows the unit's
// own settings, and those are not forgotten before.
func TestEVCCUnconfirmedNormalIsRepeated(t *testing.T) {
	dir := t.TempDir()
	r := charged(t, dir)
	r.mode(t, "normal")
	r.wantWrites(t, "normal", own())
	r.wantMode(t, "unknown")
	r.report(t, charging()) // the write was lost
	r.wantMode(t, "unknown")
	st, _, err := evccstore.New(dir).Load(goldenUnit().SN, goldenCatalog(t))
	if err != nil || st.Restore["outputLimit"] != 800 || len(st.Sent) != 4 {
		t.Errorf("stored state = %+v, %v; want the settings still owed", st, err)
	}
	r.retry(t)
	r.wantWrites(t, "the repeat", own())
	r.wantMode(t, "unknown")

	r.report(t, discharging())
	r.wantMode(t, "normal")
	r.retry(t)
	r.wantWrites(t, "once a report shows them")
}

// A mode sent while normal is owed does not take the settings of the mode
// before for the unit's own.
func TestEVCCModeDuringAnUnconfirmedNormal(t *testing.T) {
	r := charged(t, t.TempDir())
	r.mode(t, "normal")
	r.report(t, charging())
	r.mode(t, "hold")
	r.report(t, charging())
	r.backend.take()
	r.mode(t, "normal")
	r.wantWrites(t, "normal", own())
}

// A mode is shown once a report shows its settings, and is written again until
// then when evcc repeats it.
func TestEVCCUnconfirmedModeIsNotShown(t *testing.T) {
	r := newUnconfirmedRig(t, t.TempDir())
	r.report(t, discharging())
	want := map[string]any{"acMode": 1, "inputLimit": 2400, "outputLimit": 0, "smartMode": 1}
	for range 2 {
		r.mode(t, "charge")
		r.wantWrites(t, "charge", want)
		r.wantMode(t, "unknown")
	}
	r.report(t, discharging())
	r.wantMode(t, "unknown")
	r.report(t, charging())
	r.wantMode(t, "charge")
	r.mode(t, "charge")
	r.wantWrites(t, "the repeated mode")
	r.wantMode(t, "charge")
}

// A unit may report each setting once, when it changes. What it has shown is
// not written again, so it does not have to be reported again either.
func TestEVCCUnconfirmedNormalReportedPieceByPiece(t *testing.T) {
	r := charged(t, t.TempDir())
	r.mode(t, "normal")
	r.wantWrites(t, "normal", own())
	r.report(t, map[string]any{"acMode": float64(2), "inputLimit": float64(0)})
	r.report(t, map[string]any{"electricLevel": float64(63)})
	r.wantMode(t, "unknown")
	r.retry(t)
	r.wantWrites(t, "the repeat", map[string]any{"outputLimit": 800, "smartMode": 0})
	r.report(t, map[string]any{"outputLimit": float64(800)})
	r.wantMode(t, "unknown")
	r.report(t, map[string]any{"smartMode": float64(0)})
	r.wantMode(t, "normal")
}

// A setting that went back to its own value with a later mode is not reported
// again after normal, over a restart neither.
func TestEVCCUnconfirmedNormalAfterTwoModes(t *testing.T) {
	for _, restart := range []bool{false, true} {
		dir := t.TempDir()
		r := newUnconfirmedRig(t, dir)
		props := discharging()
		props["inverseMaxPower"] = float64(1200)
		r.report(t, props)
		r.mode(t, "charge")
		r.report(t, charging())
		r.mode(t, "discharge")
		r.report(t, map[string]any{"acMode": float64(2), "inputLimit": float64(0), "outputLimit": float64(1200)})
		r.wantMode(t, "discharge")
		r.backend.take()
		if restart {
			r = newUnconfirmedRig(t, dir)
		}
		r.mode(t, "normal")
		r.wantWrites(t, "normal", map[string]any{"outputLimit": 800, "smartMode": 0})
		r.report(t, map[string]any{"outputLimit": float64(800), "smartMode": float64(0)})
		r.wantMode(t, "normal")
	}
}

// A restart does not end an owed normal; the first report after it does when it
// shows the unit's own settings.
func TestEVCCUnconfirmedNormalOverARestart(t *testing.T) {
	for _, arrived := range []bool{false, true} {
		dir := t.TempDir()
		r := charged(t, dir)
		r.mode(t, "normal")

		r = newUnconfirmedRig(t, dir)
		if arrived {
			r.report(t, discharging())
			r.wantMode(t, "normal")
			r.retry(t)
			r.wantWrites(t, "a unit on its own settings")
			continue
		}
		r.report(t, charging())
		r.wantMode(t, "unknown")
		r.retry(t)
		r.wantWrites(t, "after the restart", own())
	}
}

// With EVCC_ENABLE off the reports still decide when the unit is restored.
func TestEVCCSwitchedOffOverAnUnconfirmedTransport(t *testing.T) {
	dir := t.TempDir()
	charged(t, dir)

	off := newCommandRig(t)
	off.backend.unconfirmed = true
	deps := off.coord.deps
	deps.EVCCStore = evccstore.New(dir)
	c := New(deps)
	c.runCtx = t.Context()
	now := c.evcc.now()
	c.evcc.now = func() time.Time { return now }
	report := func(props map[string]any) {
		c.publish(t.Context(), goldenUnit(), &model.Report{SN: goldenUnit().SN, Properties: maps.Clone(props)})
	}
	for range 2 {
		report(charging())
		c.evccFallback(t.Context(), 0)
		if got := off.backend.take(); !equalWrites(got, []map[string]any{own()}) {
			t.Errorf("wrote %v, want the unit's own settings", got)
		}
		now = now.Add(evccRetry)
	}
	report(discharging())
	c.evccFallback(t.Context(), 0)
	if got := off.backend.take(); len(got) != 0 {
		t.Errorf("wrote %v once it was restored", got)
	}
	if st, ok, err := evccstore.New(dir).Load(goldenUnit().SN, goldenCatalog(t)); err != nil || !ok || len(st.Restore) != 0 {
		t.Errorf("stored state = %+v, %v, %v; want nothing owed", st, ok, err)
	}
}
