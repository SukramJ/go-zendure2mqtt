// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package coordinator

import (
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"sukramj.dev/go-hamqtt/publisher"

	"github.com/SukramJ/go-zendure2mqtt/internal/evccstore"
	"github.com/SukramJ/go-zendure2mqtt/internal/source"
	"github.com/SukramJ/go-zendure2mqtt/internal/state"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/model"
)

// evccRig is a commandRig with EVCC_ENABLE on and a settable clock.
type evccRig struct {
	*commandRig
	now time.Time
}

// newEVCCRig is a rig without a data directory.
func newEVCCRig(t *testing.T) *evccRig {
	t.Helper()
	return newEVCCRigIn(t, "", 0)
}

// newEVCCRigIn is a rig that keeps its state in dir, "" for none. A second one
// in the same dir is the bridge after a restart.
func newEVCCRigIn(t *testing.T, dir string, timeout time.Duration) *evccRig {
	t.Helper()
	var store *evccstore.Store
	if dir != "" {
		store = evccstore.New(dir)
	}
	broker := newFakeBroker(nil)
	cfg := testConfig(t, "en")
	cfg.EVCCEnable = true
	cfg.EVCCBatteryModeTimeout = int(timeout / time.Second)
	backend := &writeRecorder{goldenBackend: goldenBackend{devices: []source.Device{goldenUnit()}}}
	logs := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	rt := newHARuntime(broker, cfg.MQTTTopic)
	c := New(Deps{
		Cfg:        cfg,
		Backend:    backend,
		MQTT:       broker,
		Catalog:    goldenCatalog(t),
		Logger:     logger,
		HARuntime:  rt,
		StatePlane: newStatePlane(broker, cfg.MQTTTopic),
		EVCCStore:  store,
	})
	c.runCtx = t.Context()
	t.Cleanup(rt.Close)
	r := &evccRig{commandRig: &commandRig{coord: c, broker: broker, backend: backend, logs: logs}, now: time.Unix(1_800_000_000, 0)}
	c.evcc.now = func() time.Time { return r.now }
	return r
}

// report publishes one report of the golden unit.
func (r *evccRig) report(t *testing.T, props map[string]any) {
	t.Helper()
	r.coord.publish(t.Context(), goldenUnit(), &model.Report{SN: goldenUnit().SN, Properties: props})
}

// mode sends one batterymode command through the router.
func (r *evccRig) mode(t *testing.T, payload string) {
	t.Helper()
	topic := testName + "/set/" + goldenUnit().SN + "/evcc/battery/batterymode"
	cmd, ok := r.coord.commands.Route(topic)
	if !ok {
		t.Fatalf("%s is not routed", topic)
	}
	cmd.Payload = []byte(payload)
	v, err := publisher.ParseSet(cmd.Payload)
	if err != nil {
		t.Fatalf("ParseSet(%q): %v", payload, err)
	}
	r.coord.handleEVCCSet(t.Context(), cmd, v)
}

// status returns the `val` of an evcc status item.
func (r *evccRig) status(t *testing.T, item string) any {
	t.Helper()
	b, ok := r.broker.retainedPayload(testName + "/status/" + goldenUnit().SN + "/evcc/" + item)
	if !ok {
		return nil
	}
	var obj struct{ Val any }
	if err := json.Unmarshal(b, &obj); err != nil {
		t.Fatalf("%s: %v", item, err)
	}
	return obj.Val
}

// discharging is a unit discharging 800 W under its own settings.
func discharging() map[string]any {
	return map[string]any{
		"packInputPower": float64(800), "outputPackPower": float64(0), "electricLevel": float64(64),
		"acMode": float64(2), "inputLimit": float64(0), "outputLimit": float64(800),
		"smartMode": float64(0), "chargeMaxLimit": float64(2400),
	}
}

func TestEVCCStatusItems(t *testing.T) {
	r := newEVCCRig(t)
	r.report(t, discharging())
	for item, want := range map[string]any{
		"battery/power": float64(800), "battery/soc": float64(64), "battery/batterymode": "normal",
	} {
		if got := r.status(t, item); got != want {
			t.Errorf("%s = %v, want %v", item, got, want)
		}
	}
	if got := r.status(t, "pv/power"); got != nil {
		t.Errorf("pv/power published without solarInputPower: %v", got)
	}
}

// holddischarge → hold → normal: the first holddischarge saves and writes, the re-send writes
// nothing, normal restores exactly what was there.
func TestEVCCBatteryModeRestores(t *testing.T) {
	r := newEVCCRig(t)
	r.report(t, discharging())

	r.mode(t, "2")
	writes := r.backend.take()
	if want := []map[string]any{{"smartMode": 1, "outputLimit": 0}}; !equalWrites(writes, want) {
		t.Fatalf("hold wrote %v, want %v", writes, want)
	}
	if got := r.status(t, "battery/batterymode"); got != "holddischarge" {
		t.Fatalf("batterymode = %v, want holddischarge", got)
	}

	// evcc's name before evcc-io/evcc#36103 is the same mode.
	r.mode(t, `{"val":"hold"}`)
	if writes := r.backend.take(); len(writes) != 0 {
		t.Fatalf("an unchanged hold wrote %v", writes)
	}

	r.mode(t, "3")
	if want := []map[string]any{{"acMode": 1, "inputLimit": 2400}}; !equalWrites(r.backend.take(), want) {
		t.Fatal("charge did not write acMode 1 at chargeMaxLimit")
	}

	r.mode(t, "1")
	want := []map[string]any{{"acMode": 2, "inputLimit": 0, "outputLimit": 800, "smartMode": 0}}
	if writes := r.backend.take(); !equalWrites(writes, want) {
		t.Fatalf("normal wrote %v, want %v", writes, want)
	}
	r.mode(t, "normal")
	if writes := r.backend.take(); len(writes) != 0 {
		t.Fatalf("an unchanged normal wrote %v", writes)
	}
}

// discharge feeds in at the unit's inverseMaxPower, and normal restores what
// was there before it.
func TestEVCCDischarge(t *testing.T) {
	r := newEVCCRig(t)
	props := discharging()
	props["inverseMaxPower"] = float64(1200)
	r.report(t, props)

	r.mode(t, "5")
	want := []map[string]any{{"smartMode": 1, "outputLimit": 1200}}
	if writes := r.backend.take(); !equalWrites(writes, want) {
		t.Fatalf("discharge wrote %v, want %v", writes, want)
	}
	if got := r.status(t, "battery/batterymode"); got != "discharge" {
		t.Fatalf("batterymode = %v, want discharge", got)
	}
	if got := r.status(t, "battery/maxdischargepower"); got != float64(1200) {
		t.Fatalf("maxdischargepower = %v, want 1200", got)
	}
	r.mode(t, "1")
	want = []map[string]any{{"outputLimit": 800, "smartMode": 0}}
	if writes := r.backend.take(); !equalWrites(writes, want) {
		t.Fatalf("normal wrote %v, want %v", writes, want)
	}
}

// Without an earlier mode there is nothing saved: normal writes nothing.
func TestEVCCNormalWithoutSavedStateWritesNothing(t *testing.T) {
	r := newEVCCRig(t)
	props := discharging()
	props["outputLimit"] = float64(0)
	r.report(t, props)
	r.mode(t, "1")
	if writes := r.backend.take(); len(writes) != 0 {
		t.Fatalf("normal without saved state wrote %v", writes)
	}
}

func TestEVCCRejects(t *testing.T) {
	r := newEVCCRig(t)
	r.mode(t, "2") // no report yet: nothing to save
	r.report(t, discharging())
	r.mode(t, "4")
	r.mode(t, "holdcharge")
	r.mode(t, "5") // the report carries no inverseMaxPower
	if writes := r.backend.take(); len(writes) != 0 {
		t.Fatalf("rejected commands wrote %v", writes)
	}
	logs := r.logs.String()
	if strings.Count(logs, "coordinator.set_rejected") != 3 || !strings.Contains(logs, "not reported yet") ||
		!strings.Contains(logs, "inverseMaxPower") {
		t.Fatalf("rejections not logged:\n%s", logs)
	}
	cmd, ok := r.coord.commands.Route(testName + "/set/" + goldenUnit().SN + "/evcc/battery/soc")
	if !ok {
		t.Fatal("the evcc route does not match a battery item")
	}
	r.coord.handleEVCCSet(t.Context(), cmd, publisher.SetValue{Text: "50"})
	if !strings.Contains(r.logs.String(), "coordinator.evcc_not_writable") {
		t.Fatal("a set on a status-only item was not refused")
	}
}

// EVCC_BATTERYMODE_TIMEOUT: a hold evcc stops re-sending falls back to normal.
func TestEVCCFallback(t *testing.T) {
	r := newEVCCRig(t)
	r.report(t, discharging())
	r.mode(t, "hold")
	r.backend.take()

	r.now = r.now.Add(90 * time.Second)
	r.coord.evccFallback(t.Context(), 2*time.Minute)
	if writes := r.backend.take(); len(writes) != 0 {
		t.Fatalf("fell back before the timeout: %v", writes)
	}
	r.now = r.now.Add(31 * time.Second)
	r.coord.evccFallback(t.Context(), 2*time.Minute)
	if writes := r.backend.take(); len(writes) != 1 || writes[0]["outputLimit"] != 800 {
		t.Fatalf("fallback wrote %v, want the saved settings", writes)
	}
	if got := r.status(t, "battery/batterymode"); got != "normal" {
		t.Fatalf("batterymode after fallback = %v", got)
	}
	if !strings.Contains(r.logs.String(), "coordinator.evcc_batterymode_timeout") {
		t.Fatal("fallback not logged")
	}
}

// Off by default: no route, no evcc items.
func TestEVCCOff(t *testing.T) {
	r := newCommandRig(t)
	if _, ok := r.coord.commands.Route(testName + "/set/" + goldenUnit().SN + "/evcc/battery/batterymode"); ok {
		t.Fatal("evcc route registered with EVCC_ENABLE off")
	}
	r.coord.publish(t.Context(), goldenUnit(), &model.Report{Properties: discharging()})
	for _, p := range r.broker.publishes() {
		if strings.Contains(p.Topic, "/evcc/") {
			t.Fatalf("published %s with EVCC_ENABLE off", p.Topic)
		}
	}
}

func equalWrites(got, want []map[string]any) bool {
	return slices.EqualFunc(got, want, maps.Equal)
}

// evccEntries returns the web UI's evcc entries of the golden unit by path.
func evccEntries(t *testing.T, st *state.Store) map[string]state.Entry {
	t.Helper()
	out := map[string]state.Entry{}
	for _, d := range st.Snapshot().Devices {
		if d.SN != goldenUnit().SN {
			continue
		}
		for _, e := range d.Entries {
			if e.Group == "evcc" {
				out[e.Topic] = e
			}
		}
	}
	return out
}

// The web UI shows the profile beside the unit's own values, labelled, and
// follows a battery mode change without waiting for the next report.
func TestEVCCMirroredToWebUI(t *testing.T) {
	r := newEVCCRig(t)
	st := state.New()
	r.coord.deps.State = st
	r.report(t, discharging())

	got := evccEntries(t, st)
	if e := got["evcc/battery/power"]; e.Value != float64(800) || e.Unit != "W" || e.Name != "Battery power" {
		t.Errorf("battery/power entry = %+v", e)
	}
	if e := got["evcc/battery/soc"]; e.Value != float64(64) || e.Unit != "%" {
		t.Errorf("battery/soc entry = %+v", e)
	}
	if e := got["evcc/battery/batterymode"]; e.Value != "normal" {
		t.Errorf("batterymode entry = %+v", e)
	}
	if _, ok := got["evcc/pv/power"]; ok {
		t.Error("pv/power shown without solarInputPower")
	}

	r.mode(t, "hold")
	if e := evccEntries(t, st)["evcc/battery/batterymode"]; e.Value != "holddischarge" {
		t.Errorf("batterymode after hold = %v, want holddischarge", e.Value)
	}
	// The unit's next report replaces its own entries; the profile stays
	// (power, soc, maxchargepower, batterymode).
	r.report(t, discharging())
	if n := len(evccEntries(t, st)); n != 4 {
		t.Errorf("evcc entries after a report = %d, want 4", n)
	}
}

func TestEVCCNotInWebUIWhenDisabled(t *testing.T) {
	r := newCommandRig(t)
	st := state.New()
	r.coord.deps.State = st
	r.coord.publish(t.Context(), goldenUnit(), &model.Report{SN: goldenUnit().SN, Properties: discharging()})
	if got := evccEntries(t, st); len(got) != 0 {
		t.Errorf("evcc entries with EVCC_ENABLE off: %v", got)
	}
}
