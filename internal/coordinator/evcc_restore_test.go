// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package coordinator

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SukramJ/go-zendure2mqtt/internal/evcc"
	"github.com/SukramJ/go-zendure2mqtt/internal/evccstore"
	"github.com/SukramJ/go-zendure2mqtt/internal/source"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/model"
)

// errNoAnswer is a write that arrived and whose answer did not.
var errNoAnswer = errors.New("no answer")

// own are the settings of [discharging], as `normal` writes them back.
func own() map[string]any {
	return map[string]any{"acMode": 2, "inputLimit": 0, "outputLimit": 800, "smartMode": 0}
}

// charging is the unit of [discharging] after a charge command.
func charging() map[string]any {
	props := discharging()
	props["acMode"], props["inputLimit"], props["outputLimit"], props["smartMode"] = float64(1), float64(2400), float64(0), float64(1)
	return props
}

func (r *evccRig) wantWrites(t *testing.T, what string, want ...map[string]any) {
	t.Helper()
	if got := r.backend.take(); !equalWrites(got, want) {
		t.Errorf("%s: wrote %v, want %v", what, got, want)
	}
}

func (r *evccRig) wantMode(t *testing.T, want any) {
	t.Helper()
	if got := r.status(t, "battery/batterymode"); got != want {
		t.Errorf("batterymode = %v, want %v", got, want)
	}
}

// A mode goes on over a restart: it is published as held, sending it again does
// not take its settings for the unit's own, and normal restores those.
func TestEVCCModeSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	r := newEVCCRigIn(t, dir, 0)
	r.report(t, discharging())
	r.mode(t, "charge")

	r = newEVCCRigIn(t, dir, 0)
	r.report(t, charging())
	r.wantMode(t, "charge")
	r.mode(t, "charge")
	r.wantWrites(t, "the repeated mode")
	r.mode(t, "normal")
	r.wantWrites(t, "normal", own())
	r.wantMode(t, "normal")

	r = newEVCCRigIn(t, dir, 0)
	r.report(t, discharging())
	r.wantMode(t, "normal")
	r.mode(t, "normal")
	r.wantWrites(t, "normal after it was restored")
}

// normal does not need a report of the new process.
func TestEVCCNormalRightAfterARestart(t *testing.T) {
	dir := t.TempDir()
	r := newEVCCRigIn(t, dir, 0)
	r.report(t, discharging())
	r.mode(t, "charge")

	r = newEVCCRigIn(t, dir, 0)
	r.mode(t, "normal")
	r.wantWrites(t, "normal", own())
}

// The timeout runs on over a restart from evcc's last command.
func TestEVCCTimeoutRunsOnOverARestart(t *testing.T) {
	const timeout = 2 * time.Minute
	dir := t.TempDir()
	r := newEVCCRigIn(t, dir, timeout)
	r.report(t, discharging())
	r.mode(t, "charge")
	r.now = r.now.Add(time.Minute)
	r.mode(t, "charge")
	last := r.now

	r = newEVCCRigIn(t, dir, timeout)
	r.now = last.Add(timeout - time.Second)
	r.coord.evccFallback(t.Context(), timeout)
	r.wantWrites(t, "before the timeout")
	r.now = last.Add(timeout)
	r.coord.evccFallback(t.Context(), timeout)
	r.wantWrites(t, "after the timeout", own())
	r.wantMode(t, "normal")
}

// With a timeout the time of evcc's last command is stored, but not for every
// repeat: once per quarter of the timeout is enough.
func TestEVCCRepeatedModeIsStoredNowAndThen(t *testing.T) {
	const timeout = 2 * time.Minute
	dir := t.TempDir()
	r := newEVCCRigIn(t, dir, timeout)
	r.report(t, discharging())
	r.mode(t, "charge")
	stored := func() time.Time {
		st, _, err := evccstore.New(dir).Load(goldenUnit().SN, goldenCatalog(t))
		if err != nil {
			t.Fatal(err)
		}
		return st.LastCommand
	}
	first := r.now
	for _, step := range []struct {
		after time.Duration
		want  time.Duration
	}{{10 * time.Second, 0}, {29 * time.Second, 0}, {30 * time.Second, 30 * time.Second}, {50 * time.Second, 30 * time.Second}} {
		r.now = first.Add(step.after)
		r.mode(t, "charge")
		if got := stored(); !got.Equal(first.Add(step.want)) {
			t.Errorf("after %s: stored %s, want %s", step.after, got.Sub(first), step.want)
		}
	}
}

// A clock that was set back does not hold the mode for longer than the timeout.
func TestEVCCTimeoutAfterTheClockWasSetBack(t *testing.T) {
	const timeout = time.Minute
	r := newEVCCRigIn(t, t.TempDir(), timeout)
	r.report(t, discharging())
	r.mode(t, "charge")
	r.backend.take()
	r.now = r.now.Add(-24 * time.Hour)
	r.coord.evccFallback(t.Context(), timeout)
	r.wantWrites(t, "right after the change")
	r.now = r.now.Add(timeout)
	r.coord.evccFallback(t.Context(), timeout)
	r.wantWrites(t, "after the timeout", own())
}

// A charge whose answer is lost may have arrived: the timeout undoes it.
func TestEVCCTimeoutCoversAnUnansweredMode(t *testing.T) {
	const timeout = time.Minute
	r := newEVCCRigIn(t, t.TempDir(), timeout)
	r.report(t, discharging())
	r.backend.setFail(errNoAnswer)
	r.mode(t, "charge")
	r.backend.take()
	r.backend.setFail(nil)
	r.wantMode(t, "unknown")
	if !strings.Contains(r.logs.String(), "coordinator.write_failed") {
		t.Error("the failed write is not in the log")
	}

	r.now = r.now.Add(timeout)
	r.coord.evccFallback(t.Context(), timeout)
	r.wantWrites(t, "after the timeout", own())
	r.wantMode(t, "normal")
}

// normal restores after an unanswered write although the last report still has
// the old values, and also when a report from before the write comes after it.
func TestEVCCNormalBeforeTheNextReport(t *testing.T) {
	for _, stale := range []bool{false, true} {
		for _, fail := range []error{errNoAnswer, nil} {
			r := newEVCCRigIn(t, t.TempDir(), 0)
			r.report(t, discharging())
			r.backend.setFail(fail)
			r.mode(t, "charge")
			r.backend.take()
			r.backend.setFail(nil)
			if stale {
				r.report(t, discharging())
			}
			r.mode(t, "normal")
			r.wantWrites(t, "normal", own())
		}
	}
}

// An unanswered normal stays open, over a restart too, and the bridge tries
// again without a timeout set and without evcc.
func TestEVCCUnansweredNormalIsRepeated(t *testing.T) {
	dir := t.TempDir()
	r := newEVCCRigIn(t, dir, 0)
	r.report(t, discharging())
	r.mode(t, "charge")
	r.backend.take()
	r.backend.setFail(errNoAnswer)
	r.mode(t, "normal")
	r.wantWrites(t, "normal", own())
	r.wantMode(t, "unknown")

	r.now = r.now.Add(evccRetry - time.Second)
	r.coord.evccFallback(t.Context(), 0)
	r.wantWrites(t, "before the retry")
	r.now = r.now.Add(time.Second)
	r.coord.evccFallback(t.Context(), 0)
	r.wantWrites(t, "the retry", own())
	r.wantMode(t, "unknown")

	r = newEVCCRigIn(t, dir, 0)
	r.coord.evccFallback(t.Context(), 0)
	r.wantWrites(t, "after the restart", own())
	r.wantMode(t, "normal")
	r.now = r.now.Add(time.Hour)
	r.coord.evccFallback(t.Context(), 0)
	r.wantWrites(t, "once it is restored")
}

// evcc's next mode ends an open normal.
func TestEVCCModeReplacesAnUnansweredNormal(t *testing.T) {
	r := newEVCCRigIn(t, t.TempDir(), 0)
	r.report(t, discharging())
	r.mode(t, "charge")
	r.backend.setFail(errNoAnswer)
	r.mode(t, "normal")
	r.backend.setFail(nil)
	r.mode(t, "charge")
	r.backend.take()
	r.now = r.now.Add(time.Hour)
	r.coord.evccFallback(t.Context(), 0)
	r.wantWrites(t, "the fallback")
	r.wantMode(t, "charge")
}

// A report that shows the mode confirms a write that had no answer, one that
// shows the old settings says nothing: it may be from before the write.
func TestEVCCReportConfirmsAnUnansweredMode(t *testing.T) {
	dir := t.TempDir()
	r := newEVCCRigIn(t, dir, 0)
	r.report(t, discharging())
	r.backend.setFail(errNoAnswer)
	r.mode(t, "charge")
	r.backend.setFail(nil)
	r.report(t, discharging())
	r.wantMode(t, "unknown")
	r.report(t, charging())
	r.wantMode(t, "charge")

	r = newEVCCRigIn(t, dir, 0)
	r.report(t, charging())
	r.wantMode(t, "charge")
}

// normal writes back what the bridge wrote. A setting changed by somebody else
// meanwhile stays, and a later mode starts from it.
func TestEVCCNormalKeepsWhatOthersChanged(t *testing.T) {
	r := newEVCCRigIn(t, t.TempDir(), 0)
	r.report(t, discharging())
	r.mode(t, "hold")
	held := discharging()
	held["outputLimit"], held["smartMode"], held["inputLimit"] = float64(0), float64(1), float64(500)
	r.report(t, held)
	r.backend.take()
	r.mode(t, "normal")
	r.wantWrites(t, "normal after hold", map[string]any{"outputLimit": 800, "smartMode": 0})

	r.mode(t, "hold")
	r.report(t, held)
	r.mode(t, "charge")
	r.backend.take()
	r.mode(t, "normal")
	want := own()
	want["inputLimit"] = 500
	r.wantWrites(t, "normal after charge", want)
}

// With EVCC_ENABLE switched off during a mode the next start returns the unit
// to its own settings, and publishes nothing of the profile.
func TestEVCCSwitchedOffDuringAMode(t *testing.T) {
	dir := t.TempDir()
	r := newEVCCRigIn(t, dir, 0)
	r.report(t, discharging())
	r.mode(t, "charge")

	off := newCommandRig(t)
	deps := off.coord.deps
	deps.EVCCStore = evccstore.New(dir)
	c := New(deps)
	c.runCtx = t.Context()
	c.publish(t.Context(), goldenUnit(), &model.Report{SN: goldenUnit().SN, Properties: charging()})
	c.evccFallback(t.Context(), 0)
	if got := off.backend.take(); !equalWrites(got, []map[string]any{own()}) {
		t.Errorf("wrote %v, want the unit's own settings", got)
	}
	c.evccFallback(t.Context(), 0)
	if got := off.backend.take(); len(got) != 0 {
		t.Errorf("wrote %v once it was restored", got)
	}
	for _, p := range off.broker.publishes() {
		if strings.Contains(p.Topic, "/evcc/") {
			t.Errorf("published %s with EVCC_ENABLE off", p.Topic)
		}
	}
	if _, ok := c.commands.Route(testName + "/set/" + goldenUnit().SN + "/evcc/battery/batterymode"); ok {
		t.Error("the evcc route is there with EVCC_ENABLE off")
	}
}

// A unit that does not answer its polls either is tried less often.
func TestEVCCRetryOfAnUnreachableUnit(t *testing.T) {
	r := newEVCCRigIn(t, t.TempDir(), 0)
	r.report(t, discharging())
	r.mode(t, "charge")
	r.backend.setFail(errNoAnswer)
	r.mode(t, "normal")
	r.backend.take()
	r.coord.DeviceReachable(goldenUnit(), false)
	r.now = r.now.Add(evccRetry)
	r.coord.evccFallback(t.Context(), 0)
	r.wantWrites(t, "while it is away")
	r.coord.DeviceReachable(goldenUnit(), true)
	r.coord.evccFallback(t.Context(), 0)
	r.wantWrites(t, "once it is back", own())
}

// The file has the mode before the unit is written to.
func TestEVCCStateIsSavedBeforeTheWrite(t *testing.T) {
	dir := t.TempDir()
	r := newEVCCRigIn(t, dir, 0)
	r.report(t, discharging())
	store := evccstore.New(dir)
	var states []evccstore.State
	r.backend.onWrite = func() {
		st, _, err := store.Load(goldenUnit().SN, goldenCatalog(t))
		if err != nil {
			t.Error(err)
		}
		states = append(states, st)
	}
	r.mode(t, "charge")
	r.mode(t, "normal")
	if len(states) != 2 || states[0].Wanted != evcc.ModeCharge || states[0].Applied != "" || states[0].Restore["outputLimit"] != 800 ||
		states[1].Wanted != evcc.ModeNormal || states[1].Applied != "" || len(states[1].Restore) != 4 {
		t.Errorf("states at the writes = %+v", states)
	}
}

// Without a file nobody knows what an earlier process left behind. The settings
// of a mode are then not taken for the unit's own, and no mode is claimed.
func TestEVCCRefusesALeftOverModeItDoesNotKnow(t *testing.T) {
	for _, dir := range []string{"", t.TempDir()} {
		r := newEVCCRigIn(t, dir, 0)
		r.report(t, charging())
		r.wantMode(t, "unknown")
		r.mode(t, "charge")
		r.mode(t, "discharge")
		r.mode(t, "normal")
		r.wantWrites(t, "a unit left in a mode")
		r.wantMode(t, "unknown")
		if !strings.Contains(r.logs.String(), "set its mode and limits once by hand") {
			t.Errorf("the log does not say what to do:\n%s", r.logs.String())
		}

		// Set by hand: the unit has settings of its own again.
		r.report(t, discharging())
		r.wantMode(t, "normal")
		r.mode(t, "charge")
		r.mode(t, "normal")
		if got := r.backend.take(); len(got) != 2 || !equalWrites(got[1:], []map[string]any{own()}) {
			t.Errorf("wrote %v, want the charge and the unit's own settings", got)
		}
	}
}

// A file that cannot be read is no state.
func TestEVCCUnreadableState(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(evccstore.New(dir).Path(goldenUnit().SN), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newEVCCRigIn(t, dir, 0)
	r.report(t, charging())
	r.mode(t, "charge")
	r.wantWrites(t, "a unit left in a mode")
	if !strings.Contains(r.logs.String(), "coordinator.evcc_state_unreadable") {
		t.Error("the unreadable file is not in the log")
	}
}

// A mode is refused while the unit has not reported a setting it overwrites.
func TestEVCCNeedsTheSettingsItOverwrites(t *testing.T) {
	r := newEVCCRig(t)
	r.report(t, map[string]any{"electricLevel": float64(50), "outputLimit": float64(800)})
	r.mode(t, "charge")
	r.wantWrites(t, "charge without acMode and inputLimit")
	r.wantMode(t, "normal")
	r.mode(t, "hold")
	r.wantWrites(t, "hold", map[string]any{"outputLimit": 0, "smartMode": 1})
	r.mode(t, "normal")
	r.wantWrites(t, "normal", map[string]any{"outputLimit": 800})
}

// stopped runs the rig's coordinator, sends charge and stops it.
func (r *evccRig) stopped(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	started := make(chan struct{})
	backend := &runningBackend{writeRecorder: r.backend, started: started}
	r.coord.deps.Backend = backend
	go func() { done <- r.coord.Run(ctx) }()
	<-started
	r.report(t, discharging())
	r.mode(t, "charge")
	r.backend.take()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if backend.lateWrite {
		t.Error("a write after the backend had stopped")
	}
}

// runningBackend refuses writes once its Run has ended, as the cloud backend
// does.
type runningBackend struct {
	*writeRecorder
	started   chan struct{}
	ended     bool
	lateWrite bool
}

func (b *runningBackend) Run(ctx context.Context, _ source.Handler) error {
	close(b.started)
	<-ctx.Done()
	b.mu.Lock()
	b.ended = true
	b.mu.Unlock()
	return nil
}

func (b *runningBackend) Write(ctx context.Context, dev source.Device, props map[string]any) error {
	b.mu.Lock()
	b.lateWrite = b.lateWrite || b.ended
	b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return b.writeRecorder.Write(ctx, dev, props)
}

// A stop restores the unit when the next start could not know of the mode, and
// leaves the mode alone when it can.
func TestEVCCStop(t *testing.T) {
	r := newEVCCRig(t)
	r.stopped(t)
	r.wantWrites(t, "a stop without a data directory", own())
	r.wantMode(t, "normal")
	r.mode(t, "charge")
	r.wantWrites(t, "a mode after the stop")

	r = newEVCCRigIn(t, t.TempDir(), 0)
	r.stopped(t)
	r.wantWrites(t, "a stop with a data directory")
	r.wantMode(t, "charge")
}

// A directory that cannot be written to is said once, tried again, and counts
// as none when the bridge stops.
func TestEVCCStateThatCannotBeSaved(t *testing.T) {
	dir := t.TempDir() + "/file"
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := newEVCCRigIn(t, dir, 0)
	r.stopped(t)
	r.wantWrites(t, "the stop", own())
	if n := strings.Count(r.logs.String(), "coordinator.evcc_state_not_saved"); n != 1 {
		t.Errorf("said %d times, want once", n)
	}

	r = newEVCCRigIn(t, dir, 0)
	r.report(t, discharging())
	r.mode(t, "charge")
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	r.coord.evccFallback(t.Context(), 0)
	if st, ok, err := evccstore.New(dir).Load(goldenUnit().SN, goldenCatalog(t)); err != nil || !ok || st.Applied != evcc.ModeCharge {
		t.Errorf("state after the directory is there = %+v, %v, %v", st, ok, err)
	}
}
