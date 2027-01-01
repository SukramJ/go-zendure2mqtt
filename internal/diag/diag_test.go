// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package diag

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"
	"sukramj.dev/go-mqtt"
	"sukramj.dev/go-mqtt/protocol"

	"github.com/SukramJ/go-zendure2mqtt/internal/config"
	"github.com/SukramJ/go-zendure2mqtt/internal/source"
	"github.com/SukramJ/go-zendure2mqtt/internal/state"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/cloud"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/local"
)

func memReports(t *testing.T, secrets ...string) (*diagreport.Store, *slog.Logger) {
	t.Helper()
	red := diagreport.NewRedactor(secrets...)
	red.AddSecretKey(SecretKeys...)
	capture := diagreport.NewCapture(slog.DiscardHandler, diagreport.CaptureOptions{Redactor: red})
	st, err := diagreport.Open(diagreport.Options{
		Bridge: Bridge(), Capture: capture, Catalog: Catalog(),
		Classifiers: []diagreport.Classifier{Classifier(nil)}, Describe: Describe,
	})
	if err != nil {
		t.Fatal(err)
	}
	return st, slog.New(capture)
}

// waitReports waits until kind has n reports and returns them, newest
// first.
func waitReports(t *testing.T, st *diagreport.Store, kind diagreport.Kind, n int) []*diagreport.Report {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if l := st.List(kind); len(l) >= n {
			out := make([]*diagreport.Report, 0, len(l))
			for i := range l {
				r, err := st.Get(l[i].ID)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, r)
			}
			return out
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("fewer than %d %s reports: %d", n, kind, len(st.List(kind)))
	return nil
}

func dialErr() error {
	return fmt.Errorf("local: GET http://192.168.1.50/properties/report: %w",
		&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")})
}

func TestClassify(t *testing.T) {
	startup := func(step string) *diagreport.Report {
		return &diagreport.Report{Kind: diagreport.KindStartup, Steps: []diagreport.Step{
			{Name: StepConfig, Result: diagreport.StepSucceeded},
			{Name: step, Result: diagreport.StepFailed},
		}}
	}
	conn := &diagreport.Report{Kind: diagreport.KindConnection, Subject: "SN1"}
	cloudConn := &diagreport.Report{Kind: diagreport.KindConnection, Subject: cloud.Subject}
	cmd := &diagreport.Report{Kind: diagreport.KindCommand, Subject: "SN1"}
	_, _, tokenErr := cloud.DecodeToken("not base64 !!")
	for _, tc := range []struct {
		name string
		r    *diagreport.Report
		err  error
		want diagreport.Code
	}{
		{"config", startup(StepConfig), &config.ValidationError{Issues: []string{"MQTT_SERVER: required"}}, diagreport.CodeConfigInvalid},
		{"catalog", startup(StepCatalog), errors.New("catalog: open zendure.yaml: no such file"), CodeCatalogInvalid},
		{"mqtt auth", startup(StepMQTT), &mqtt.ReasonError{Code: protocol.NotAuthorized}, diagreport.CodeMQTTAuthRefused},
		{"mqtt net", startup(StepMQTT), &net.OpError{Op: "dial", Err: errors.New("refused")}, diagreport.CodeMQTTUnreachable},
		{"local dial", conn, dialErr(), CodeLocalUnreachable},
		{"local status", conn, &local.StatusError{Method: "GET", URL: "http://x/properties/report", Status: 404}, CodeLocalBadResponse},
		{"local parse", conn, fmt.Errorf("wrapped: %w", local.ErrBadResponse), CodeLocalBadResponse},
		{"token", cloudConn, tokenErr, CodeCloudTokenInvalid},
		{"login refused", cloudConn, &cloud.LoginError{Code: 401, Msg: "token expired"}, CodeCloudLoginRefused},
		{"cloud dial", cloudConn, fmt.Errorf("cloud: POST x: %w", &net.OpError{Op: "dial", Err: errors.New("no route")}), CodeCloudUnreachable},
		{"cloud broker", cloudConn, &mqtt.ReasonError{Code: protocol.NotAuthorized}, CodeCloudMQTTFailed},
		{"unknown device", cmd, fmt.Errorf("%w", state.ErrUnknownDevice), CodeDeviceUnknown},
		{"not writable", cmd, state.ErrNotWritable, CodePropertyNotWritable},
		{"invalid value", cmd, fmt.Errorf("%w: 9000", state.ErrInvalidValue), CodeValueInvalid},
		{"write status", cmd, &local.StatusError{Method: "POST", URL: "http://x/properties/write", Status: 500}, CodeWriteRefused},
		{"write offline", cmd, dialErr(), CodeLocalUnreachable},
		{"cloud write", cmd, cloud.ErrNotConnected, CodeCloudMQTTFailed},
	} {
		got, ev, ok := Classifier(nil)(tc.r, tc.err)
		if !ok || got != tc.want || len(ev) == 0 {
			t.Errorf("%s: got %q %v %v, want %q", tc.name, got, ev, ok, tc.want)
		}
	}
	if _, _, ok := Classifier(nil)(conn, errors.New("other")); ok {
		t.Error("an unknown error was classified")
	}
	// A command's network failure in cloud mode is the cloud's.
	got, _, _ := Classifier(func() bool { return true })(cmd, &net.OpError{Op: "write", Err: errors.New("reset")})
	if got != CodeCloudUnreachable {
		t.Errorf("cloud-mode command: %q", got)
	}
}

func TestErrorTextsUnchanged(t *testing.T) {
	_, _, err := cloud.DecodeToken("not base64 !!")
	if !strings.HasPrefix(err.Error(), "cloud: decode token: ") || !errors.Is(err, cloud.ErrTokenInvalid) {
		t.Errorf("decode error %q", err)
	}
	if s := (&cloud.LoginError{Code: 7, Msg: "x"}).Error(); s != `cloud: login failed: code=7 msg="x"` {
		t.Errorf("login error %q", s)
	}
	if s := (&local.StatusError{Method: "GET", URL: "http://h/p", Status: 404}).Error(); s != "local: GET http://h/p: status 404" {
		t.Errorf("status error %q", s)
	}
}

func TestDescribe(t *testing.T) {
	if se := Describe(&cloud.LoginError{Code: 401, Msg: "m"}); se == nil || se.Class != "LoginError" || se.Code != "401" {
		t.Errorf("login: %+v", se)
	}
	if se := Describe(&local.StatusError{Status: 503}); se == nil || se.Status != "503" {
		t.Errorf("status: %+v", se)
	}
	if se := Describe(fmt.Errorf("x: %w", state.ErrNotWritable)); se == nil || se.Class != "ErrNotWritable" {
		t.Errorf("sentinel: %+v", se)
	}
	if se := Describe(errors.New("plain")); se != nil {
		t.Errorf("plain: %+v", se)
	}
}

func TestCatalogComplete(t *testing.T) {
	for code, e := range Catalog() {
		if e.Code != code || e.Summary == "" || len(e.Steps) == 0 || e.Responsibility == "" {
			t.Errorf("%s: incomplete entry %+v", code, e)
		}
	}
}

func TestDir(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"ZENDURE_DATA_DIR": "data", "XDG_STATE_HOME": "x", "HOME": "h"}, filepath.Join("data", "diagreports")},
		{map[string]string{"XDG_STATE_HOME": "x", "HOME": "h"}, filepath.Join("x", "zendure2mqtt", "diagreports")},
		{map[string]string{"HOME": "h"}, filepath.Join("h", ".local", "state", "zendure2mqtt", "diagreports")},
		{map[string]string{}, ""},
	} {
		if got := Dir(func(k string) string { return tc.env[k] }); got != tc.want {
			t.Errorf("Dir(%v) = %q, want %q", tc.env, got, tc.want)
		}
	}
}

func TestInstall(t *testing.T) {
	none := func(string) bool { return false }
	if got := Install(func(k string) string { return map[string]string{"SUPERVISOR_TOKEN": "x"}[k] }, none); got != "addon" {
		t.Errorf("addon: %q", got)
	}
	if got := Install(func(string) string { return "" }, func(p string) bool { return p == "/.dockerenv" }); got != "container" {
		t.Errorf("container: %q", got)
	}
	if got := Install(func(string) string { return "" }, none); got != "binary" {
		t.Errorf("binary: %q", got)
	}
}

func TestEnvironmentKeepsSecrets(t *testing.T) {
	cfg := &config.Config{Connection: "cloud", CloudAppToken: "fixture-app-token", MQTTPassword: "mqtt-pass", WebPassword: "web-pass", MQTTServer: "mqtt://broker.lan"}
	for _, a := range Environment(func() *config.Config { return cfg })() {
		for _, s := range []string{cfg.CloudAppToken, "mqtt-pass", "web-pass", "broker.lan"} {
			if strings.Contains(a.Value, s) {
				t.Errorf("%s carries %q", a.Key, s)
			}
		}
	}
	if got := Environment(func() *config.Config { return nil })(); len(got) != 1 {
		t.Errorf("no config: %v", got)
	}
}

// The attempts become reports only at a subject's first outcome, when a
// run of failures reaches FailAfter, and after a drop.
func TestAttemptsReportRules(t *testing.T) {
	st, _ := memReports(t)
	a := &Attempts{Store: st, FailAfter: 2}
	poll := source.Attempt{Subject: "SN1", Model: "SolarFlow 800", Step: StepPoll, Identifiers: []string{"SN1", "", "192.168.1.50"}}
	count := func() int { return len(st.List(diagreport.KindConnection)) }

	a.Attempt(poll)(nil) // first: start report
	waitReports(t, st, diagreport.KindConnection, 1)
	a.Attempt(poll)(nil) // ordinary success: none
	a.Attempt(poll)(dialErr())
	if count() != 1 {
		t.Fatalf("one miss cut a report: %d", count())
	}
	a.Attempt(poll)(dialErr()) // the second miss: failure report
	rs := waitReports(t, st, diagreport.KindConnection, 2)
	var failure *diagreport.Report
	for _, r := range rs {
		if r.Trigger == "failure" {
			failure = r
		}
	}
	if failure == nil || failure.Diagnosis.Code != CodeLocalUnreachable || failure.Model != "SolarFlow 800" {
		t.Fatalf("no failure report with the code: %+v", rs)
	}
	a.Attempt(poll)(dialErr()) // still failing: none
	a.Attempt(poll)(nil)       // recovered: none
	if count() != 2 {
		t.Fatalf("retries or the recovery cut a report: %d", count())
	}

	cloudA := &Attempts{Store: st, FailAfter: 1}
	login := source.Attempt{Subject: cloud.Subject, Step: StepLogin}
	cloudA.Attempt(login)(&cloud.LoginError{Code: 401, Msg: "x"}) // first outcome, failed: start
	waitReports(t, st, diagreport.KindConnection, 3)
	cloudA.Attempt(login)(nil)
	cloudA.Dropped(cloud.Subject)
	cloudA.Attempt(source.Attempt{Subject: cloud.Subject, Step: StepConnect})(nil) // back after a drop
	rs = waitReports(t, st, diagreport.KindConnection, 4)
	triggers := map[string]int{}
	for _, r := range rs {
		if r.Subject == cloud.Subject {
			triggers[r.Trigger]++
		}
	}
	if triggers["start"] != 1 || triggers["drop"] != 1 {
		t.Fatalf("cloud triggers %v", triggers)
	}
}

// A session that ends all the time makes one report an hour.
func TestDropsAreReportedOnceAnHour(t *testing.T) {
	now := time.Now()
	a := &Attempts{FailAfter: 1, Now: func() time.Time { return now }}
	reports, silent := 0, 0
	for range 3 * 3600 {
		a.Dropped("cloud")
		if _, n, ok := a.settle("cloud", now, nil); ok {
			reports++
			silent = n
		}
		now = now.Add(time.Second)
	}
	if reports != 3 || silent != 3599 {
		t.Errorf("%d reports, the last after %d silent drops", reports, silent)
	}
}

// The issue text of a report holds no name of the installation, also where
// no pattern finds it: a host or a login in the middle of a sentence. Names
// every installation has stay readable.
func TestIssueHoldsNoNameOfTheInstallation(t *testing.T) {
	home := filepath.Join(t.TempDir(), "kim-doe")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg := &config.Config{
		MQTTServer: "brokerbox", MQTTLogin: "kimlogin", WebUser: "kimweb", WebAllowedHosts: config.StringList{"pagebox"},
		MQTTTopic:    config.TopicRoot,
		LocalDevices: []config.LocalDevice{{SN: "SNkim", Host: "solarbox", DeviceName: "Kims Battery"}},
	}
	host, _ := os.Hostname()
	names := append(particular(host),
		"brokerbox", "kimlogin", "kimweb", "pagebox", "SNkim", "solarbox", "Kims Battery", home, "kim-doe")
	cause := errors.New("zendure mqtt start failed with " + strings.Join(names, " and "))

	st, _ := memReports(t)
	rec := st.Begin(diagreport.KindStartup, diagreport.Begin{Trigger: "start", Global: true})
	IdentifyConfig(rec, cfg)
	rec.Step(StepMQTT).End(cause)
	startup := rec.Finish(cause)

	a := &Attempts{Store: st, Identify: func(r *diagreport.Recorder) { IdentifyConfig(r, cfg) }}
	a.Attempt(source.Attempt{Subject: cloud.Subject, Step: StepLogin})(cause)
	for kind, r := range map[string]*diagreport.Report{
		"startup": startup, "connection": waitReports(t, st, diagreport.KindConnection, 1)[0],
	} {
		full, err := r.JSON(diagreport.Full)
		if err != nil {
			t.Fatal(err)
		}
		issue := r.Issue()
		for _, n := range names {
			if !strings.Contains(string(full), n) {
				t.Errorf("%s: the full report lacks %q: the test proves nothing", kind, n)
			}
			if strings.Contains(issue, n) {
				t.Errorf("%s: the issue carries %q", kind, n)
			}
		}
		if !strings.Contains(issue, "zendure mqtt start failed") {
			t.Errorf("%s: a common name was hashed:\n%s", kind, issue)
		}
	}
}

// No rendering of a report carries a secret, and the public one no
// identifier of the unit.
func TestReportsKeepSecrets(t *testing.T) {
	const token, password, sn, host = "aHR0cHM6Ly9hcHAuemVuZHVyZS5jb20uc2VjcmV0YXBwa2V5", "mqtt-pass-123", "HOA1NAN9N123456", "192.168.1.77"
	_, appKey, err := cloud.DecodeToken(token)
	if err != nil {
		t.Fatal(err)
	}
	st, logger := memReports(t, token, appKey, password)
	a := &Attempts{Store: st, FailAfter: 1}
	done := a.Attempt(source.Attempt{Subject: sn, Model: "SolarFlow 800", Step: StepPoll, Identifiers: []string{sn, "garage", host}})
	logger.Warn("local.poll_failed", slog.String("sn", sn),
		slog.String("err", "local: GET http://"+host+"/properties/report: refused"),
		slog.String("note", "token "+token+" key "+appKey+" password="+password),
		slog.String("password", password))
	done(dialErr())
	r := waitReports(t, st, diagreport.KindConnection, 1)[0]
	full, err := r.JSON(diagreport.Full)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := r.JSON(diagreport.Public)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{string(full), string(pub), r.Markdown(diagreport.Full), r.Issue()} {
		for _, secret := range []string{token, appKey, password} {
			if strings.Contains(s, secret) {
				t.Fatalf("a rendering carries secret %q", secret)
			}
		}
	}
	if !strings.Contains(string(full), "local.poll_failed") {
		t.Fatal("the full report misses the log record")
	}
	for _, id := range []string{sn, host, "garage"} {
		if strings.Contains(string(pub), id) || strings.Contains(r.Issue(), id) {
			t.Fatalf("the public report carries identifier %q", id)
		}
	}
}
