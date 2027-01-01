// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"
	"sukramj.dev/go-hamqtt/publisher"

	"github.com/SukramJ/go-zendure2mqtt/internal/evcc"
	"github.com/SukramJ/go-zendure2mqtt/internal/evccstore"
	"github.com/SukramJ/go-zendure2mqtt/internal/source"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/model"
)

// eventually waits for ok.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(6 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

const unitDocument = "homeassistant/device/" + testIdentity + "_SF2400AC0012345/config"

// documentHas reports whether the retained document names the topic leaf.
func documentHas(t *testing.T, b *fakeBroker, document, leaf string) bool {
	t.Helper()
	body, _ := b.retainedPayload(document)
	return strings.Contains(string(body), "/"+leaf+"\"")
}

// statusVal is the `val` retained for an item of the golden unit.
func statusVal(t *testing.T, b *fakeBroker, sn, item string) any {
	t.Helper()
	body, ok := b.retainedPayload(testName + "/status/" + sn + "/" + item)
	if !ok {
		return nil
	}
	var obj struct{ Val any }
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatal(err)
	}
	return obj.Val
}

// A report with only some of the unit's properties, as the cloud may send one,
// takes no entity and no switch state away.
func TestASmallReportKeepsTheEntities(t *testing.T) {
	r := newCommandRig(t)
	send := func(props map[string]any) {
		r.coord.publish(t.Context(), goldenUnit(), &model.Report{SN: goldenUnit().SN, Properties: props})
	}
	send(map[string]any{"electricLevel": float64(55), "acMode": float64(1), "inputLimit": float64(1200), "outputLimit": float64(0)})
	if statusVal(t, r.broker, goldenUnit().SN, "config/charge_active") != true {
		t.Fatal("the fixture's unit does not charge")
	}
	send(map[string]any{"rssi": float64(-58)})
	for _, leaf := range []string{"electric_level", "rssi"} {
		if !documentHas(t, r.broker, unitDocument, leaf) {
			t.Errorf("the document lacks %s after a smaller report", leaf)
		}
	}
	if statusVal(t, r.broker, goldenUnit().SN, "config/charge_active") != true {
		t.Error("a report without the settings switched charge_active off")
	}
	r.coord.PublishOnline(t.Context())
	if !documentHas(t, r.broker, unitDocument, "electric_level") {
		t.Error("the document lacks electric_level after a reconnect")
	}
}

// A unit that was removed or replaced while the bridge was stopped is shown as
// not reachable; the unit of another instance is left alone.
func TestAFormerUnitIsNotReachable(t *testing.T) {
	r := newBrokerRig(t, map[string][]byte{
		testName + "/status/OLD/online":             []byte(`{"val":true,"ts":1,"lc":1}`),
		testName + "/status/OLD/now/rssi":           []byte(`{"val":5,"ts":1,"lc":1}`),
		"another/status/OLD/online":                 []byte(`{"val":true,"ts":1,"lc":1}`),
		testName + "/status/SF2400AC0012345/online": []byte(`{"val":true,"ts":1,"lc":1}`),
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.coord.Run(ctx) }()
	defer func() { cancel(); <-done }()
	eventually(t, "the former unit to be marked", func() bool { return statusVal(t, r.broker, "OLD", "online") == false })
	if statusVal(t, r.broker, "OLD", "now/rssi") == nil {
		t.Error("the former unit's values are gone")
	}
	if b, _ := r.broker.retainedPayload("another/status/OLD/online"); !strings.Contains(string(b), "true") {
		t.Error("a unit of another instance was changed")
	}
	if statusVal(t, r.broker, goldenUnit().SN, "online") != true {
		t.Error("the present unit was changed")
	}
}

// A state file this version cannot use is kept beside the one that replaces it.
func TestAnUnusableStateIsKept(t *testing.T) {
	dir := t.TempDir()
	path := evccstore.New(dir).Path(goldenUnit().SN)
	newer := `{"version":2,"serial":"SF2400AC0012345","wanted":"charge","restore":{"outputLimit":700}}`
	if err := os.WriteFile(path, []byte(newer), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newEVCCRigIn(t, dir, 0)
	r.report(t, discharging())
	if b, err := os.ReadFile(path + ".unreadable"); err != nil || string(b) != newer {
		t.Errorf("kept %q, %v", b, err)
	}
	if b, err := os.ReadFile(path); err != nil || !strings.Contains(string(b), `"version": 1`) {
		t.Errorf("the file in use: %q, %v", b, err)
	}
}

// The unit's own limit may be above the catalog's highest value: the bridge
// saved it, so it takes it back.
func TestALimitAboveTheCatalogIsRestored(t *testing.T) {
	dir := t.TempDir()
	r := newEVCCRigIn(t, dir, 0)
	r.report(t, with(discharging(), map[string]any{"outputLimit": float64(3000)}))
	r.mode(t, "hold")
	r.backend.take()
	r = newEVCCRigIn(t, dir, 0)
	r.mode(t, "normal")
	r.wantWrites(t, "normal after a restart", map[string]any{"outputLimit": 3000, "smartMode": 0})
}

// fullStore is a data directory on a full disk: nothing new fits, files can go.
type fullStore struct{ *evccstore.Store }

func (fullStore) Save(string, evccstore.State) error { return errors.New("no space left on device") }

// On a full disk a file that says `normal` does not outlive the mode that
// could not be saved: after a crash the next start must not take the mode's
// settings for the unit's own.
func TestAnUnsavedModeLeavesNoOldFile(t *testing.T) {
	dir := t.TempDir()
	r := newEVCCRigIn(t, dir, 0)
	r.report(t, discharging())
	r.coord.store = fullStore{r.coord.deps.EVCCStore}
	r.mode(t, "charge")
	if len(r.backend.take()) == 0 {
		t.Fatal("the mode was not written")
	}
	r = newEVCCRigIn(t, dir, 0)
	r.report(t, charging())
	r.wantMode(t, "unknown")
	r.mode(t, "charge")
	r.wantWrites(t, "a unit left in a mode")
}

// A pack that is missing for a day while others report has no values any more;
// its document stays. One missing for an hour keeps them.
func TestAPackThatIsGone(t *testing.T) {
	r := newCommandRig(t)
	now := time.Now()
	r.coord.now = func() time.Time { return now }
	pack := func(sn string) map[string]any { return map[string]any{"sn": sn, "socLevel": float64(50)} }
	send := func(packs ...map[string]any) {
		r.coord.publish(t.Context(), goldenUnit(), &model.Report{SN: goldenUnit().SN, PackData: packs})
	}
	value := func() any { return statusVal(t, r.broker, goldenUnit().SN, "battery/P2/soc_level") }
	send(pack("P1"), pack("P2"))
	now = now.Add(time.Hour)
	send(pack("P1"))
	if value() == nil {
		t.Error("cleared after an hour")
	}
	now = now.Add(23 * time.Hour)
	send(pack("P1"))
	if value() != nil {
		t.Error("still there after a day")
	}
	if _, ok := r.broker.retainedPayload("homeassistant/device/" + testIdentity + "_SF2400AC0012345_pack_P2/config"); !ok {
		t.Error("the document is gone")
	}
	send(pack("P1"), pack("P2"))
	if value() == nil {
		t.Error("the pack is back without its values")
	}
}

// A mode is refused when neither it can be saved nor the old file removed.
func TestAModeThatCannotBeSavedAtAllIsRefused(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	dir := t.TempDir()
	r := newEVCCRigIn(t, dir, 0)
	r.report(t, discharging())
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // a directory needs x
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // a directory needs x
	r.mode(t, "charge")
	r.wantWrites(t, "a mode that cannot be saved")
	r.wantMode(t, "normal")
	_ = os.Chmod(dir, 0o700) //nolint:gosec // a directory needs x
	r.mode(t, "charge")
	if len(r.backend.take()) == 0 {
		t.Error("the mode is still refused once it can be saved")
	}
}

// A unit the cloud lists takes commands before its first report, and a mode
// held over the restart is followed.
func TestAListedUnitIsKnownBeforeItReports(t *testing.T) {
	dir := t.TempDir()
	r := newEVCCRigIn(t, dir, 0)
	r.report(t, discharging())
	r.mode(t, "charge")

	r = newEVCCRigIn(t, dir, time.Minute)
	r.coord.bySN = map[string]source.Device{} // as before the cloud's login
	r.coord.evcc.units = map[string]*evccUnit{}
	r.now = r.now.Add(time.Hour)
	r.coord.DeviceReachable(goldenUnit(), true)
	r.coord.evccFallback(t.Context(), time.Minute)
	r.wantWrites(t, "the timeout", own())
	if err := r.coord.applySet(t.Context(), goldenUnit().SN, "input_limit", publisher.SetValue{Text: "500"}, "test"); err != nil {
		t.Errorf("a command before the first report: %v", err)
	}
}

// An owed `normal` is sent when the session comes back, not at the next turn
// of a timer: a cloud session may last a second only.
func TestAnOwedNormalIsSentWithTheNextSession(t *testing.T) {
	r := newEVCCRigIn(t, t.TempDir(), 0)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.coord.Run(ctx) }()
	defer func() { cancel(); <-done }()
	eventually(t, "the start", r.coord.running.Load)
	r.coord.UpstreamUsable(true)
	r.report(t, discharging())
	r.mode(t, "charge")
	r.coord.UpstreamUsable(false)
	r.backend.setFail(errors.New("no session"))
	r.mode(t, "normal")
	r.backend.take()
	r.backend.setFail(nil)
	r.coord.UpstreamUsable(true)
	eventually(t, "the owed normal", func() bool { return len(r.backend.take()) > 0 })
}

// A link lost during the search for orphans does not count as a search.
func TestTheOrphanSweepIsRepeatedAfterAnOutage(t *testing.T) {
	r := newBrokerRig(t, nil)
	r.broker.setDown(true)
	r.coord.publish(t.Context(), r.dev, goldenReport())
	time.Sleep(100 * time.Millisecond)
	r.broker.setDown(false)
	orphan := "homeassistant/sensor/" + testIdentity + "_" + r.dev.SN + "_gone/config"
	_ = r.broker.Publish(t.Context(), orphan, []byte(fmt.Sprintf(
		`{"unique_id":"%s_%s_gone","state_topic":"%s/status/%s/now/gone"}`, testIdentity, r.dev.SN, testName, r.dev.SN)), 0, true)
	r.coord.PublishOnline(t.Context())
	r.coord.publish(t.Context(), r.dev, goldenReport())
	eventually(t, "the orphan to be cleared", func() bool { _, ok := r.broker.retainedPayload(orphan); return !ok })
}

// An item without a value is cleared once, not at every poll.
func TestAnItemWithoutAValueIsClearedOnce(t *testing.T) {
	r := newCommandRig(t)
	topic := testName + "/status/" + goldenUnit().SN + "/misc/note"
	send := func(v any) {
		r.coord.publish(t.Context(), goldenUnit(), &model.Report{SN: goldenUnit().SN, Properties: map[string]any{"note": v}})
	}
	count := func() (n int) {
		for _, p := range r.broker.publishes() {
			if p.Topic == topic && len(p.Payload) == 0 {
				n++
			}
		}
		return n
	}
	send("x")
	for range 3 {
		send("")
	}
	if n := count(); n != 1 {
		t.Errorf("cleared %d times, want once", n)
	}
	r.coord.PublishOnline(t.Context())
	send("")
	if n := count(); n != 2 {
		t.Errorf("cleared %d times with a new connection, want twice", n)
	}
	send("y")
	send("")
	if n := count(); n != 3 {
		t.Errorf("cleared %d times after another value, want three times", n)
	}
}

// slowWrites takes a while for every write and refuses one whose context ended.
type slowWrites struct {
	*runningBackend
	begun chan struct{}
	done  atomic.Int32
}

func (b *slowWrites) Write(ctx context.Context, dev source.Device, props map[string]any) error {
	select {
	case b.begun <- struct{}{}:
	default:
	}
	select {
	case <-time.After(150 * time.Millisecond):
	case <-ctx.Done():
	}
	if err := b.runningBackend.Write(ctx, dev, props); err != nil {
		return err
	}
	b.done.Add(1)
	return nil
}

// Commands the bridge has accepted are carried out before it stops.
func TestAStopFinishesTheAcceptedCommands(t *testing.T) {
	r := newCommandRig(t)
	backend := &slowWrites{
		runningBackend: &runningBackend{writeRecorder: r.backend, started: make(chan struct{})},
		begun:          make(chan struct{}, 1),
	}
	r.coord.deps.Backend = backend
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.coord.Run(ctx) }()
	<-backend.started
	eventually(t, "the subscription", func() bool { _, ok := r.broker.qosOf(CommandFilter(testName)); return ok })
	topic := testName + "/set/" + goldenUnit().SN + "/config/input_limit"
	r.broker.deliver(t, topic, []byte("500"))
	r.broker.deliver(t, topic, []byte("600"))
	<-backend.begun
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := backend.done.Load(); n != 2 {
		t.Errorf("%d of 2 commands carried out", n)
	}
	if backend.lateWrite {
		t.Error("a write after the backend had stopped")
	}
}

// A unit's reports come from its poll and from the read after a command, at
// the same time.
func TestARecordingWhileTheUnitIsOperated(t *testing.T) {
	r := newCommandRig(t)
	st := withReports(t, r)
	r.coord.publish(t.Context(), goldenUnit(), goldenReport())
	id, err := st.StartRecording(t.Context(), diagreport.Begin{Subject: goldenUnit().SN}, time.Minute,
		func(ctx context.Context, rec *diagreport.Recorder) ([]diagreport.Attr, time.Duration, func(), error) {
			return r.coord.Onboarding().Watch(ctx, goldenUnit().SN, rec)
		})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for g := range 2 {
		wg.Go(func() {
			for i := range 100 {
				rep := goldenReport()
				rep.Properties["electricLevel"] = float64(g*100 + i)
				r.coord.publish(t.Context(), goldenUnit(), rep)
			}
		})
	}
	wg.Wait()
	if _, err := st.StopRecording(id, "user"); err != nil {
		t.Fatal(err)
	}
}

// The log names a limited number of unknown values, each once.
func TestUnknownValuesDoNotFillTheLog(t *testing.T) {
	r := newCommandRig(t)
	for range 2 {
		for i := range 300 {
			r.coord.publish(t.Context(), goldenUnit(), &model.Report{
				SN: goldenUnit().SN, Properties: map[string]any{"acMode": float64(100 + i)},
			})
		}
	}
	if n := strings.Count(r.logs.String(), "coordinator.unmapped_value"); n > maxUnmappedWarnings+1 {
		t.Errorf("%d lines", n)
	}
}

// With EVCC_ENABLE off the profile's topics of the time before are cleared.
func TestTopicsOfASwitchedOffProfileAreCleared(t *testing.T) {
	topic := testName + "/status/" + goldenUnit().SN + "/evcc/battery/batterymode"
	r := newBrokerRig(t, map[string][]byte{topic: []byte(`{"val":"charge"}`)})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.coord.Run(ctx) }()
	defer func() { cancel(); <-done }()
	eventually(t, "the topic to be cleared", func() bool { _, ok := r.broker.retainedPayload(topic); return !ok })
}

// A broker that comes after the bridge gets the subscriptions with the
// connection and the old layout's topic is cleared then.
func TestABrokerThatComesLater(t *testing.T) {
	old := testIdentity + "/bridge/status"
	r := newBrokerRig(t, map[string][]byte{old: []byte("online")})
	r.broker.setDown(true)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.coord.Run(ctx) }()
	defer func() { cancel(); <-done }()
	time.Sleep(200 * time.Millisecond)
	r.broker.setDown(false)
	r.coord.PublishOnline(t.Context())
	if _, ok := r.broker.qosOf(CommandFilter(testName)); !ok {
		t.Error("the commands are not subscribed with the connection")
	}
	eventually(t, "the old topic to be cleared", func() bool { _, ok := r.broker.retainedPayload(old); return !ok })
}

// A mode of one unit that hangs does not hold up the values of another.
func TestAHangingUnitDoesNotHoldUpAnother(t *testing.T) {
	r := newEVCCRig(t)
	r.report(t, discharging())
	writing, release := make(chan struct{}), make(chan struct{})
	r.backend.onWrite = func() { close(writing); <-release }
	go func() { _ = r.coord.applyBatteryMode(t.Context(), goldenUnit(), evcc.ModeCharge) }()
	<-writing
	defer close(release)
	other := source.Device{SN: "OTHER", DeviceID: "OTHER"}
	done := make(chan struct{})
	go func() {
		r.coord.publish(t.Context(), other, &model.Report{SN: "OTHER", Properties: maps.Clone(discharging())})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Error("the other unit waits")
	}
}

// Commands for units nobody knows cost one report at a time, however many
// serial numbers they name.
func TestCommandsForUnknownUnitsAreBounded(t *testing.T) {
	r := newCommandRig(t)
	st := withReports(t, r)
	shortFollow(t, 50*time.Millisecond)
	for i := range 200 {
		r.coord.reportCommand(fmt.Sprint("X", i), "t", "1", "coordinator.set_unknown_device", errors.New("unknown"))
	}
	waitReport(t, st, diagreport.KindCommand, 1)
	time.Sleep(100 * time.Millisecond)
	if n := len(st.List(diagreport.KindCommand)); n > 2 {
		t.Errorf("%d reports", n)
	}
}
