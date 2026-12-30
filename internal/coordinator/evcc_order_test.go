// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package coordinator

import (
	"testing"
	"time"

	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/model"
)

// These tests cover reports that the bridge asked for and that overtake each
// other: a poll and the read after a write run side by side.

// answer publishes a report the bridge asked for at the given time.
func (r *evccRig) answer(t *testing.T, props map[string]any, requested time.Time) {
	t.Helper()
	r.coord.publish(t.Context(), goldenUnit(), &model.Report{SN: goldenUnit().SN, Properties: props, Requested: requested})
}

// tick lets a second pass and returns the time before it.
func (r *evccRig) tick() time.Time {
	before := r.now
	r.now = r.now.Add(time.Second)
	return before
}

// A report asked for before normal was answered shows the charge. A later charge
// does not take that for the unit's own settings.
func TestEVCCLateReportAfterNormal(t *testing.T) {
	r := newEVCCRigIn(t, t.TempDir(), 0)
	r.answer(t, discharging(), r.tick())
	r.mode(t, "charge")
	poll := r.tick()
	r.mode(t, "normal")
	r.tick()
	r.answer(t, charging(), poll)
	r.wantMode(t, "normal")
	r.mode(t, "charge")
	r.backend.take()
	r.mode(t, "normal")
	r.wantWrites(t, "normal", own())
}

// The same after a hold whose settings a newer report has already shown.
func TestEVCCLateReportAfterAHoldWasReported(t *testing.T) {
	r := newEVCCRigIn(t, t.TempDir(), 0)
	r.answer(t, discharging(), r.tick())
	r.mode(t, "charge")
	poll := r.tick()
	r.mode(t, "hold")
	r.tick()
	r.answer(t, held(discharging()), r.now)
	r.answer(t, charging(), poll)
	r.backend.take()
	r.mode(t, "hold")
	r.wantWrites(t, "the repeated hold")
	r.mode(t, "charge")
	r.wantWrites(t, "charge", map[string]any{"acMode": 1, "inputLimit": 2400})
	r.mode(t, "normal")
	r.wantWrites(t, "normal", own())
}

// Only the settings a battery mode writes are left out of a late report, the
// values it has beside them are published. The next report counts in full.
func TestEVCCLateReportStillHasTheValues(t *testing.T) {
	r := newEVCCRigIn(t, t.TempDir(), 0)
	r.answer(t, discharging(), r.tick())
	poll := r.now // the same instant as the answer to the write
	r.mode(t, "charge")
	r.backend.take()
	late := with(discharging(), map[string]any{
		"packInputPower": float64(300), "electricLevel": float64(63), "chargeMaxLimit": float64(2000),
		"minSoc": float64(100), "solarInputPower": float64(50),
	})
	r.answer(t, late, poll)
	for item, want := range map[string]any{
		"battery/power": float64(300), "battery/soc": float64(63), "battery/maxchargepower": float64(2000),
		"battery/minsoc": float64(10), "pv/power": float64(50), "battery/batterymode": "charge",
	} {
		if got := r.status(t, item); got != want {
			t.Errorf("%s = %v, want %v", item, got, want)
		}
	}
	if late["acMode"] != float64(2) {
		t.Error("the report itself was changed")
	}
	r.answer(t, charging(), poll)
	r.mode(t, "charge")
	r.wantWrites(t, "the repeated mode")

	r.tick()
	r.answer(t, with(charging(), map[string]any{"outputLimit": float64(300)}), r.now)
	r.mode(t, "charge")
	r.wantWrites(t, "the mode after a drift", map[string]any{"outputLimit": 0})
}

// A write without an answer may have arrived at any time until the bridge gave
// up on it. A report asked for before that confirms nothing, the next one does.
func TestEVCCReportDuringAnUnansweredWrite(t *testing.T) {
	r := newEVCCRigIn(t, t.TempDir(), 0)
	r.answer(t, held(surplus()), r.tick())
	r.answer(t, surplus(), r.tick())
	r.mode(t, "charge")
	r.tick()
	r.backend.setFail(errNoAnswer)
	var during time.Time
	r.backend.onWrite = func() {
		during = r.now.Add(5 * time.Second)
		r.now = r.now.Add(10 * time.Second)
	}
	r.mode(t, "hold")
	r.backend.onWrite = nil
	r.backend.setFail(nil)
	r.answer(t, held(surplus()), during)
	r.wantMode(t, "unknown")
	r.tick()
	r.answer(t, held(surplus()), r.now)
	r.wantMode(t, "holddischarge")
}

// A setting changed through the bridge counts as well: a report asked for before
// that does not bring the earlier value back.
func TestEVCCLateReportAfterACommandByHand(t *testing.T) {
	r := newEVCCRigIn(t, t.TempDir(), 0)
	r.answer(t, discharging(), r.tick())
	poll := r.tick()
	r.set(t, "config/input_limit", "500")
	r.tick()
	r.answer(t, with(discharging(), map[string]any{"inputLimit": float64(500)}), r.now)
	r.answer(t, discharging(), poll)
	r.mode(t, "charge")
	r.backend.take()
	r.mode(t, "normal")
	r.wantWrites(t, "normal", with(own(), map[string]any{"inputLimit": 500}))
}
