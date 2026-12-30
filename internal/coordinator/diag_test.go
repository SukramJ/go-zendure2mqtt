// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package coordinator

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"

	"github.com/SukramJ/go-zendure2mqtt/internal/diag"
	"github.com/SukramJ/go-zendure2mqtt/internal/source"
	"github.com/SukramJ/go-zendure2mqtt/internal/state"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/local"
)

// failWriter is a backend whose every write the unit refuses.
type failWriter struct {
	goldenBackend
	err error
}

func (f *failWriter) Write(context.Context, source.Device, map[string]any) error { return f.err }

// withReports gives the rig a report store; its log runs through the
// store's capture as well as into the rig's buffer.
func withReports(t *testing.T, r *commandRig) *diagreport.Store {
	t.Helper()
	red := diagreport.NewRedactor()
	red.AddSecretKey(diag.SecretKeys...)
	capture := diagreport.NewCapture(slog.NewTextHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelWarn}),
		diagreport.CaptureOptions{Redactor: red})
	st, err := diagreport.Open(diagreport.Options{
		Bridge: diag.Bridge(), Capture: capture, Catalog: diag.Catalog(),
		Classifiers: []diagreport.Classifier{diag.Classifier(nil)}, Describe: diag.Describe,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.coord.logger = slog.New(capture)
	r.coord.deps.Reports = st
	return st
}

func shortFollow(t *testing.T, d time.Duration) {
	t.Helper()
	old := commandFollow
	commandFollow = d
	t.Cleanup(func() { commandFollow = old })
}

// waitReport returns the newest report of kind once there are n.
func waitReport(t *testing.T, st *diagreport.Store, kind diagreport.Kind, n int) *diagreport.Report {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if l := st.List(kind); len(l) >= n {
			r, err := st.Get(l[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("fewer than %d %s reports", n, kind)
	return nil
}

func TestCommandReportCodes(t *testing.T) {
	shortFollow(t, time.Millisecond)
	for _, tc := range []struct {
		name, item, payload string
		writeErr            error
		want                diagreport.Code
	}{
		{"invalid value", "config/ac_mode", "sideways", nil, diag.CodeValueInvalid},
		{"not writable", "now/electric_level", "5", nil, diag.CodePropertyNotWritable},
		{"refused", "config/ac_mode", "charge", &local.StatusError{Method: "POST", URL: "http://192.168.1.50/properties/write", Status: 500}, diag.CodeWriteRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCommandRig(t)
			st := withReports(t, r)
			if tc.writeErr != nil {
				r.coord.deps.Backend = &failWriter{goldenBackend: r.backend.goldenBackend, err: tc.writeErr}
			}
			r.set(t, tc.item, tc.payload)
			rep := waitReport(t, st, diagreport.KindCommand, 1)
			if rep.Diagnosis.Code != tc.want {
				t.Fatalf("code %q, want %q (%+v)", rep.Diagnosis.Code, tc.want, rep.Diagnosis)
			}
			if rep.Subject != goldenUnit().SN || rep.Model != goldenUnit().Model {
				t.Fatalf("subject %q model %q", rep.Subject, rep.Model)
			}
			// The refusal's own log line, not only its event in the step.
			if !slices.ContainsFunc(rep.Log, func(l diagreport.LogRecord) bool {
				return l.Level == "WARN" && strings.HasPrefix(l.Message, "coordinator.")
			}) {
				t.Fatalf("the report misses the refusal's log line: %+v", rep.Log)
			}
		})
	}
	// An unknown unit is classed by its serial.
	r := newCommandRig(t)
	st := withReports(t, r)
	r.coord.rejectSet(t.Context(), "NOPE", testName+"/set/NOPE/config/ac_mode", "1",
		&setError{event: "coordinator.set_unknown_device", kind: state.ErrUnknownDevice})
	if rep := waitReport(t, st, diagreport.KindCommand, 1); rep.Diagnosis.Code != diag.CodeDeviceUnknown {
		t.Fatalf("unknown unit: %q", rep.Diagnosis.Code)
	}
}

// A command report names the broker, the login and the battery packs for the
// public variant.
func TestCommandReportNamesNobody(t *testing.T) {
	shortFollow(t, time.Millisecond)
	r := newCommandRig(t)
	st := withReports(t, r)
	r.coord.deps.Cfg.MQTTServer, r.coord.deps.Cfg.MQTTLogin = "brokerbox", "kimlogin"
	rep := goldenReport()
	names := append(slices.Collect(maps.Keys(packIndex(rep))), "brokerbox", "kimlogin")
	if len(names) < 3 {
		t.Fatal("the golden report has no pack")
	}
	r.coord.publish(t.Context(), goldenUnit(), rep)
	r.coord.deps.Backend = &failWriter{
		goldenBackend: r.backend.goldenBackend, err: errors.New("no way to " + strings.Join(names, " or ")),
	}
	r.set(t, "config/ac_mode", "discharge")
	issue := waitReport(t, st, diagreport.KindCommand, 1).Issue()
	for _, n := range names {
		if strings.Contains(issue, n) {
			t.Errorf("the issue carries %q", n)
		}
	}
	if !strings.Contains(issue, "no way to") {
		t.Errorf("the error is missing:\n%s", issue)
	}
}

// A command report carries the property as the unit's last report has it,
// and a unit has one command report open at a time.
func TestCommandReportReadbackAndOnePerUnit(t *testing.T) {
	shortFollow(t, 150*time.Millisecond)
	r := newCommandRig(t)
	st := withReports(t, r)
	r.coord.deps.Backend = &failWriter{goldenBackend: r.backend.goldenBackend, err: errors.New("boom")}
	r.coord.publish(t.Context(), goldenUnit(), goldenReport())
	r.set(t, "config/ac_mode", "discharge")
	r.set(t, "config/ac_mode", "discharge")
	rep := waitReport(t, st, diagreport.KindCommand, 1)
	deadline := time.Now().Add(5 * time.Second)
	for len(rep.Sections) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		rep = waitReport(t, st, diagreport.KindCommand, 1)
	}
	if len(st.List(diagreport.KindCommand)) != 1 {
		t.Fatalf("%d command reports, want 1", len(st.List(diagreport.KindCommand)))
	}
	if len(rep.Sections) != 1 || rep.Sections[0].Title != "Property after the command" {
		t.Fatalf("sections %+v", rep.Sections)
	}
	vals := map[string]string{}
	for _, a := range rep.Sections[0].Attrs {
		vals[a.Key] = a.Value
	}
	if vals["property"] != "acMode" || vals["value"] != "charge" {
		t.Fatalf("readback %v", vals)
	}
	// Closed again: the next refusal has its own report.
	r.set(t, "config/ac_mode", "discharge")
	waitReport(t, st, diagreport.KindCommand, 2)
}

func TestDeviceProfileCoverage(t *testing.T) {
	r := newCommandRig(t)
	o := r.coord.Onboarding()
	if _, _, err := o.DeviceProfile(t.Context(), "NOPE"); !errors.Is(err, state.ErrUnknownDevice) {
		t.Fatalf("unknown unit: %v", err)
	}
	if _, _, err := o.DeviceProfile(t.Context(), goldenUnit().SN); !errors.Is(err, state.ErrNotReady) {
		t.Fatalf("no report yet: %v", err)
	}
	rep := goldenReport()
	rep.Properties["acMode"] = float64(7) // no value_map entry
	rep.Properties["futureKey"] = float64(1)
	r.coord.publish(t.Context(), goldenUnit(), rep)
	m, p, err := o.DeviceProfile(t.Context(), goldenUnit().SN)
	if err != nil {
		t.Fatal(err)
	}
	if m != goldenUnit().Model || !p.Known {
		t.Fatalf("model %q known %v", m, p.Known)
	}
	byKey := map[string]diagreport.Capability{}
	for _, c := range p.Capabilities {
		byKey[c.Key] = c
	}
	if c := byKey["inputLimit"]; c.Coverage != diagreport.CoverageCurated || c.Access != "readwrite" || len(c.Entities) != 1 || c.Entities[0].Platform != "number" {
		t.Errorf("inputLimit %+v", c)
	}
	if c := byKey["acMode"]; c.Coverage != diagreport.CoverageUnknown || !strings.Contains(c.Reason, "value_map") || len(c.Values) == 0 {
		t.Errorf("acMode %+v", c)
	}
	if c := byKey["futureKey"]; c.Coverage != diagreport.CoverageUnknown || !strings.Contains(c.Reason, "misc/futureKey") {
		t.Errorf("futureKey %+v", c)
	}
	if c := byKey["pack1.softVersion"]; c.Coverage != diagreport.CoverageUnknown {
		t.Errorf("pack softVersion %+v (keys %v)", c, slicesKeys(byKey))
	}
	for k := range byKey {
		if strings.Contains(k, goldenPackSN()) {
			t.Errorf("a capability key names the pack serial: %q", k)
		}
	}
}

func slicesKeys(m map[string]diagreport.Capability) []string {
	return slices.Sorted(maps.Keys(m))
}

func goldenPackSN() string {
	sn, _ := goldenReport().PackData[0]["sn"].(string)
	return sn
}

func TestWatchFeedsChanges(t *testing.T) {
	r := newCommandRig(t)
	st := withReports(t, r)
	r.coord.publish(t.Context(), goldenUnit(), goldenReport())
	o := r.coord.Onboarding()
	id, err := st.StartRecording(t.Context(), diagreport.Begin{Subject: goldenUnit().SN}, time.Minute,
		func(ctx context.Context, rec *diagreport.Recorder) ([]diagreport.Attr, time.Duration, func(), error) {
			return o.Watch(ctx, goldenUnit().SN, rec)
		})
	if err != nil {
		t.Fatal(err)
	}
	next := goldenReport()
	next.Properties["electricLevel"] = float64(56)
	r.coord.publish(t.Context(), goldenUnit(), next)
	r.coord.publish(t.Context(), goldenUnit(), next) // unchanged: no change
	rep, err := st.StopRecording(id, "user")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Recording == nil || len(rep.Recording.Baseline) == 0 {
		t.Fatalf("no baseline: %+v", rep.Recording)
	}
	if got := rep.Recording.Changes; len(got) != 1 || got[0].Key != "electricLevel" || got[0].From != "55" || got[0].To != "56" {
		t.Fatalf("changes %+v", got)
	}
	if rep.Recording.IntervalMS != r.coord.deps.Cfg.RefreshDuration().Milliseconds() {
		t.Fatalf("interval %d", rep.Recording.IntervalMS)
	}
	if _, _, _, err := o.Watch(t.Context(), "NOPE", nil); !errors.Is(err, state.ErrUnknownDevice) {
		t.Fatalf("unknown unit: %v", err)
	}
}
