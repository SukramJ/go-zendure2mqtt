// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package coordinator

import (
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/SukramJ/go-zendure2mqtt/internal/evccstore"
)

// These tests cover holddischarge after a mode that wrote the charging side
// (acMode, inputLimit): the hold is the unit's own settings with outputLimit 0.

// surplus is a unit that charges with up to 600 W under its own settings, so
// both charge and discharge overwrite its charging side.
func surplus() map[string]any {
	props := discharging()
	props["acMode"], props["inputLimit"], props["inverseMaxPower"] = float64(1), float64(600), float64(1200)
	return props
}

// with is props with the settings in change.
func with(props, change map[string]any) map[string]any {
	out := maps.Clone(props)
	maps.Copy(out, change)
	return out
}

// held is the unit of props in holddischarge.
func held(props map[string]any) map[string]any {
	return with(props, map[string]any{"outputLimit": float64(0), "smartMode": float64(1)})
}

// holdCases are the modes that write the charging side: the unit before, what
// the mode reports, what holddischarge then writes, and all normal restores.
var holdCases = []struct {
	mode              string
	before, in        map[string]any
	holdWrites, owned map[string]any
}{
	{
		"charge", discharging(), charging(),
		map[string]any{"acMode": 2, "inputLimit": 0},
		own(),
	},
	{
		"discharge", surplus(),
		with(surplus(), map[string]any{"acMode": float64(2), "inputLimit": float64(0), "outputLimit": float64(1200), "smartMode": float64(1)}),
		map[string]any{"acMode": 1, "inputLimit": 600, "outputLimit": 0},
		map[string]any{"acMode": 1, "inputLimit": 600, "outputLimit": 800, "smartMode": 0},
	},
}

// restHold is what normal has to write once the charging side is given back.
func restHold() map[string]any { return map[string]any{"outputLimit": 800, "smartMode": 0} }

// The hold puts the charging side back, a repeat costs no write, and normal
// ends on the unit's own settings, with and without a report in between and
// over a restart at each step.
func TestEVCCHoldAfterAModeGivesTheChargingSideBack(t *testing.T) {
	for _, tc := range holdCases {
		for _, restart := range []bool{false, true} {
			dir := t.TempDir()
			r := newEVCCRigIn(t, dir, 0)
			again := func(props map[string]any) {
				if restart {
					r = newEVCCRigIn(t, dir, 0)
					r.report(t, props)
				}
			}
			r.report(t, tc.before)
			r.mode(t, tc.mode)
			r.backend.take()
			again(tc.in)

			r.mode(t, "holddischarge")
			r.wantWrites(t, "hold after "+tc.mode, tc.holdWrites)
			r.wantMode(t, "holddischarge")
			r.mode(t, "holddischarge")
			r.wantWrites(t, "the repeated hold")
			again(held(tc.before))
			r.wantMode(t, "holddischarge")
			r.mode(t, "holddischarge")
			r.wantWrites(t, "the hold repeated later")

			r.mode(t, "normal")
			if restart { // a report has shown the charging side
				r.wantWrites(t, "normal", restHold())
			} else {
				r.wantWrites(t, "normal", tc.owned)
			}
			r.wantMode(t, "normal")
		}
	}
}

// What the hold gave back belongs to the unit again: a change by hand stays,
// at a repeated hold and at normal, and is what a later mode restores.
func TestEVCCHoldAfterAModeKeepsWhatOthersChange(t *testing.T) {
	r := newEVCCRigIn(t, t.TempDir(), 0)
	r.report(t, discharging())
	r.mode(t, "charge")
	r.mode(t, "hold")
	r.report(t, held(discharging()))
	byHand := with(held(discharging()), map[string]any{"acMode": float64(1), "inputLimit": float64(500)})
	r.report(t, byHand)
	r.backend.take()
	r.mode(t, "hold")
	r.wantWrites(t, "the repeated hold")
	r.mode(t, "charge")
	r.wantWrites(t, "charge", map[string]any{"inputLimit": 2400})
	r.mode(t, "hold")
	r.wantWrites(t, "the second hold", map[string]any{"inputLimit": 500})
	r.report(t, byHand)
	r.mode(t, "normal")
	r.wantWrites(t, "normal", restHold())
}

// A hold right from normal writes only its own two settings and leaves the
// charging side to others, repeated too.
func TestEVCCHoldFromNormalLeavesTheChargingSide(t *testing.T) {
	r := newEVCCRigIn(t, t.TempDir(), 0)
	r.report(t, surplus())
	r.mode(t, "hold")
	r.wantWrites(t, "hold", map[string]any{"outputLimit": 0, "smartMode": 1})
	r.report(t, with(held(surplus()), map[string]any{"acMode": float64(2), "inputLimit": float64(300)}))
	r.mode(t, "hold")
	r.wantWrites(t, "the repeated hold")
	r.mode(t, "normal")
	r.wantWrites(t, "normal", restHold())
}

// A report read before the hold arrived does not make the settings of the
// charge the unit's own.
func TestEVCCHoldAfterChargeAndALateReport(t *testing.T) {
	r := newEVCCRigIn(t, t.TempDir(), 0)
	r.report(t, discharging())
	r.mode(t, "charge")
	r.mode(t, "hold")
	r.report(t, charging())
	r.mode(t, "charge")
	r.backend.take()
	r.mode(t, "normal")
	r.wantWrites(t, "normal", own())
}

// A hold whose answer is lost is written again when evcc repeats it, and a
// report confirms it only with the charging side back.
func TestEVCCHoldAfterChargeUnanswered(t *testing.T) {
	for _, restart := range []bool{false, true} {
		dir := t.TempDir()
		r := newEVCCRigIn(t, dir, 0)
		r.report(t, discharging())
		r.mode(t, "charge")
		r.backend.take()
		r.backend.setFail(errNoAnswer)
		r.mode(t, "hold")
		r.wantWrites(t, "hold", holdCases[0].holdWrites)
		r.wantMode(t, "unknown")
		r.backend.setFail(nil)
		if restart {
			r = newEVCCRigIn(t, dir, 0)
		}
		r.report(t, charging())
		r.wantMode(t, "unknown")
		r.mode(t, "hold")
		r.wantWrites(t, "the repeated hold", holdCases[0].holdWrites)
		r.wantMode(t, "holddischarge")

		r.mode(t, "charge")
		r.backend.setFail(errNoAnswer)
		r.mode(t, "hold")
		r.backend.setFail(nil)
		r.report(t, held(discharging()))
		r.wantMode(t, "holddischarge")
		r.backend.take()
		r.mode(t, "normal")
		r.wantWrites(t, "normal", restHold())
	}
}

// Where only reports confirm, the hold counts once one shows the charging side
// back too; that is then given back and normal does not write it again.
func TestEVCCUnconfirmedHoldAfterAMode(t *testing.T) {
	for _, tc := range holdCases {
		for _, restart := range []bool{false, true} {
			dir := t.TempDir()
			r := newUnconfirmedRig(t, dir)
			r.report(t, tc.before)
			r.mode(t, tc.mode)
			r.report(t, tc.in)
			r.wantMode(t, tc.mode)
			r.backend.take()

			r.mode(t, "hold")
			r.wantWrites(t, "hold after "+tc.mode, tc.holdWrites)
			r.wantMode(t, "unknown")
			if restart {
				r = newUnconfirmedRig(t, dir)
			}
			r.report(t, tc.in) // from before the write, or the write was lost
			r.wantMode(t, "unknown")
			r.mode(t, "hold")
			r.wantWrites(t, "the repeated hold", tc.holdWrites)
			r.report(t, map[string]any{"outputLimit": float64(0), "acMode": tc.before["acMode"]})
			r.wantMode(t, "unknown")
			r.report(t, map[string]any{"inputLimit": tc.before["inputLimit"]})
			r.wantMode(t, "holddischarge")
			r.mode(t, "hold")
			r.wantWrites(t, "the hold repeated once it is confirmed")

			st, _, err := evccstore.New(dir).Load(goldenUnit().SN, goldenCatalog(t))
			if err != nil || strings.Join(st.Sent, " ") != "outputLimit smartMode" {
				t.Errorf("stored state = %+v, %v; want the charging side given back", st, err)
			}
			if restart {
				r = newUnconfirmedRig(t, dir)
			}
			r.mode(t, "normal")
			r.wantWrites(t, "normal", restHold())
			r.report(t, map[string]any{"outputLimit": float64(800), "smartMode": float64(0)})
			r.wantMode(t, "normal")
		}
	}
}

// A stored state that lacks the earlier value of a setting the bridge wrote:
// the hold is refused, nothing is written in its place, and the mode shown
// stays the one the unit is in.
func TestEVCCHoldWithoutTheEarlierValue(t *testing.T) {
	dir := t.TempDir()
	state := `{"version":1,"serial":"` + goldenUnit().SN + `","wanted":"charge","applied":"charge",` +
		`"restore":{"acMode":2,"outputLimit":800,"smartMode":0},"sent":["acMode","inputLimit","outputLimit","smartMode"]}`
	if err := os.WriteFile(evccstore.New(dir).Path(goldenUnit().SN), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newEVCCRigIn(t, dir, 0)
	r.report(t, charging())
	r.mode(t, "hold")
	r.wantWrites(t, "hold")
	r.wantMode(t, "charge")
	if !strings.Contains(r.logs.String(), "not reported yet") || !strings.Contains(r.logs.String(), "inputLimit") {
		t.Errorf("the log does not name the missing setting:\n%s", r.logs.String())
	}
	r.mode(t, "normal")
	r.wantWrites(t, "normal", map[string]any{"acMode": 2, "outputLimit": 800, "smartMode": 0})
}

// knows makes props the unit's own settings, also when they look like those of a
// mode: the bridge has seen it on others before.
func (r *evccRig) knows(t *testing.T, props map[string]any) {
	t.Helper()
	r.report(t, discharging())
	r.report(t, props)
}

// feedIn is the unit of [surplus] whose own output limit is its ceiling.
func feedIn() map[string]any {
	return with(surplus(), map[string]any{"outputLimit": float64(1200)})
}

// A report from before a mode may come after it and show just what the next mode
// asks for. The bridge has written these settings since, so the next mode writes
// them whatever that report says; without an answer to the write the mode is
// unknown until a report shows it.
func TestEVCCModeAfterAReportFromBeforeTheLastOne(t *testing.T) {
	idle := with(held(discharging()), map[string]any{"inverseMaxPower": float64(1200)})
	for _, tc := range []struct {
		first, next string
		before      map[string]any
		want        map[string]any
	}{
		{"charge", "holddischarge", idle, map[string]any{"acMode": 2, "inputLimit": 0}},
		{"discharge", "holddischarge", held(surplus()), map[string]any{"acMode": 1, "inputLimit": 600, "outputLimit": 0}},
		{"discharge", "charge", held(surplus()), map[string]any{"acMode": 1, "inputLimit": 2400, "outputLimit": 0}},
		{"charge", "discharge", idle, map[string]any{"acMode": 2, "inputLimit": 0, "outputLimit": 1200}},
		{"holddischarge", "discharge", feedIn(), map[string]any{"acMode": 2, "inputLimit": 0, "outputLimit": 1200, "smartMode": 1}},
	} {
		for _, answered := range []bool{true, false} {
			for _, restart := range []bool{false, true} {
				dir := t.TempDir()
				start := func() *evccRig {
					r := newEVCCRigIn(t, dir, 0)
					r.backend.unconfirmed = !answered
					return r
				}
				r := start()
				r.knows(t, tc.before)
				r.mode(t, tc.first)
				if restart {
					r = start()
				}
				r.report(t, tc.before)
				r.backend.take()
				r.mode(t, tc.next)
				r.wantWrites(t, tc.first+" -> "+tc.next, tc.want)
				if answered {
					r.wantMode(t, tc.next)
				} else {
					r.wantMode(t, "unknown")
				}
			}
		}
	}
}

// The mode between the two was lost, so the unit may still be in the first one:
// what the lost one would have written does not count as written.
func TestEVCCHoldAfterALostModeAndALateReport(t *testing.T) {
	r := newEVCCRigIn(t, t.TempDir(), 0)
	r.knows(t, held(surplus()))
	r.mode(t, "discharge")
	r.backend.setFail(errNoAnswer)
	r.mode(t, "charge")
	r.backend.setFail(nil)
	r.report(t, held(surplus()))
	r.backend.take()
	r.mode(t, "hold")
	r.wantWrites(t, "hold", map[string]any{"acMode": 1, "inputLimit": 600, "outputLimit": 0})
}

// The charging side stays owed until a report after the hold shows it, so a
// charge that goes on is still ended, by a repeated hold and by normal.
func TestEVCCUnconfirmedHoldStillOwesAfterALateReport(t *testing.T) {
	for _, next := range []string{"holddischarge", "normal"} {
		r := newUnconfirmedRig(t, t.TempDir())
		r.knows(t, held(discharging()))
		r.mode(t, "charge")
		r.report(t, held(discharging()))
		r.mode(t, "hold")
		r.report(t, charging())
		r.wantMode(t, "unknown")
		r.backend.take()
		r.mode(t, next)
		r.wantWrites(t, next, map[string]any{"acMode": 2, "inputLimit": 0})
	}
}

// A hold that was written before a restart is written again while the unit still
// shows the charge, and costs nothing once a report has shown it.
func TestEVCCHoldRepeatedAfterARestart(t *testing.T) {
	for _, answered := range []bool{true, false} {
		dir := t.TempDir()
		r := newEVCCRigIn(t, dir, 0)
		r.backend.unconfirmed = !answered
		r.report(t, discharging())
		r.mode(t, "charge")
		r.report(t, charging())
		r.mode(t, "hold")

		r = newEVCCRigIn(t, dir, 0)
		r.backend.unconfirmed = !answered
		r.report(t, charging())
		r.mode(t, "hold")
		r.wantWrites(t, "the hold after the restart", map[string]any{"acMode": 2, "inputLimit": 0})
		r.report(t, held(discharging()))
		r.wantMode(t, "holddischarge")
		r.mode(t, "hold")
		r.wantWrites(t, "the hold once it was reported")
	}
}

// What a confirmed mode has set already is not written again by the next one: a
// unit that reports only changes would never confirm it.
func TestEVCCUnconfirmedModeLeavesOutWhatIsSet(t *testing.T) {
	r := newUnconfirmedRig(t, t.TempDir())
	r.report(t, discharging())
	r.mode(t, "hold")
	r.report(t, map[string]any{"outputLimit": float64(0), "smartMode": float64(1)})
	r.wantMode(t, "holddischarge")
	r.backend.take()
	r.mode(t, "charge")
	r.wantWrites(t, "charge", map[string]any{"acMode": 1, "inputLimit": 2400})
	r.report(t, map[string]any{"acMode": float64(1), "inputLimit": float64(2400)})
	r.wantMode(t, "charge")
}

// A report without the charging side gives nothing back: the values the bridge
// has for it are from the answer to its own write.
func TestEVCCHoldIsGivenBackByAReportThatHasIt(t *testing.T) {
	r := newEVCCRigIn(t, t.TempDir(), 0)
	r.report(t, discharging())
	r.mode(t, "charge")
	r.mode(t, "hold")
	r.backend.take()
	r.report(t, map[string]any{"electricLevel": float64(63)})
	r.mode(t, "normal")
	r.wantWrites(t, "normal", own())
}
