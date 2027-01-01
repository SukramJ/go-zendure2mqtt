// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package local

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SukramJ/go-zendure2mqtt/internal/source"
)

type observed struct {
	mu        sync.Mutex
	usable    []bool
	reachable map[string][]bool
}

func (o *observed) UpstreamUsable(u bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.usable = append(o.usable, u)
}

func (o *observed) DeviceReachable(dev source.Device, r bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.reachable[dev.SN] = append(o.reachable[dev.SN], r)
}

// TestPollReportsReachability pins what feeds `<name>/connected` and
// `<name>/status/<sn>/online` in local mode: a successful poll reports its
// device reachable at once, a device becomes unreachable only at its second
// consecutive failed poll (a single miss reports nothing — 0.10.0 flapped on
// it), and the upstream is usable while at least one device is reachable.
func TestPollReportsReachability(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"sn":"UP","properties":{"electricLevel":55}}`))
	}))
	defer up.Close()
	var flaky atomic.Bool
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if flaky.Load() {
			_, _ = w.Write([]byte(`{"sn":"DOWN","properties":{"electricLevel":1}}`))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer down.Close()

	b := New([]DeviceConfig{
		{SN: "UP", Host: strings.TrimPrefix(up.URL, "http://")},
		{SN: "DOWN", Host: strings.TrimPrefix(down.URL, "http://")},
	}, 0, nil)
	o := &observed{reachable: map[string][]bool{}}
	b.Observe(o)

	readings := 0
	onReading := func(source.Reading) { readings++ }
	devs := b.Devices()

	b.pollOnce(t.Context(), devs[1], onReading) // DOWN, 1st miss: nothing reported
	b.pollOnce(t.Context(), devs[1], onReading) // DOWN, 2nd miss: unreachable, nothing usable
	b.pollOnce(t.Context(), devs[0], onReading) // UP: usable
	b.pollOnce(t.Context(), devs[1], onReading) // DOWN again: UP still answers
	b.pollOnce(t.Context(), devs[0], onReading) // UP
	flaky.Store(true)
	b.pollOnce(t.Context(), devs[1], onReading) // DOWN answers: reachable at once
	flaky.Store(false)
	b.pollOnce(t.Context(), devs[1], onReading) // one miss: no flap

	if readings != 3 {
		t.Errorf("readings = %d, want 3", readings)
	}
	if got, want := fmt.Sprint(o.usable), "[false true true true true]"; got != want {
		t.Errorf("UpstreamUsable = %s, want %s", got, want)
	}
	if got, want := fmt.Sprint(o.reachable["UP"]), "[true true]"; got != want {
		t.Errorf("UP reachable = %s, want %s", got, want)
	}
	if got, want := fmt.Sprint(o.reachable["DOWN"]), "[false false true]"; got != want {
		t.Errorf("DOWN reachable = %s, want %s", got, want)
	}
}

// A unit answers for itself: an answer that names another address ends the
// call, for a poll and for a write, and the other address is never asked.
func TestRedirectIsNotFollowed(t *testing.T) {
	for _, code := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		var asked atomic.Int32
		other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			asked.Add(1)
			_, _ = w.Write([]byte(`{"sn":"OTHER","properties":{"electricLevel":1}}`))
		}))
		unit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+"/elsewhere", code)
		}))

		b := New([]DeviceConfig{{SN: "SN1", Host: strings.TrimPrefix(unit.URL, "http://")}}, 0, nil)
		dev := b.Devices()[0]
		var status *StatusError
		if _, err := b.Read(t.Context(), dev); !errors.As(err, &status) || status.Status != code {
			t.Errorf("%d: Read error = %v, want the status", code, err)
		}
		if err := b.Write(t.Context(), dev, map[string]any{"acMode": 1}); !errors.As(err, &status) || status.Status != code {
			t.Errorf("%d: Write error = %v, want the status", code, err)
		}
		if n := asked.Load(); n != 0 {
			t.Errorf("%d: the other address got %d requests, want none", code, n)
		}
		unit.Close()
		other.Close()
	}
}

// A report says when the bridge asked for it, not when the answer came: a poll
// and a one-shot read both.
func TestReportsSayWhenTheyWereRequested(t *testing.T) {
	var asked time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked = time.Now()
		_, _ = w.Write([]byte(`{"sn":"UP","properties":{"acMode":1}}`))
	}))
	defer srv.Close()
	b := New([]DeviceConfig{{SN: "UP", Host: strings.TrimPrefix(srv.URL, "http://")}}, 0, nil)
	dev := b.Devices()[0]
	check := func(what string, start, requested time.Time) {
		t.Helper()
		if requested.Before(start) || requested.After(asked) {
			t.Errorf("%s: requested at %v, want between %v and %v", what, requested, start, asked)
		}
	}
	start := time.Now()
	b.pollOnce(t.Context(), dev, func(r source.Reading) { check("poll", start, r.Report.Requested) })
	start = time.Now()
	rep, err := b.Read(t.Context(), dev)
	if err != nil {
		t.Fatal(err)
	}
	check("read", start, rep.Requested)
}

// An address that now belongs to another device gives no values and gets no
// write; both serials are named, once.
func TestAnotherDeviceAtTheAddress(t *testing.T) {
	var body atomic.Value
	body.Store(`{"sn":"NEW","properties":{"electricLevel":55}}`)
	var written atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			written.Add(1)
		}
		_, _ = w.Write([]byte(body.Load().(string)))
	}))
	defer srv.Close()
	var log bytes.Buffer
	b := New([]DeviceConfig{{SN: "SN1", Host: strings.TrimPrefix(srv.URL, "http://")}}, 0, slog.New(slog.NewTextHandler(&log, nil)))
	o := &observed{reachable: map[string][]bool{}}
	b.Observe(o)
	dev, readings := b.Devices()[0], 0
	poll := func() { b.pollOnce(t.Context(), dev, func(source.Reading) { readings++ }) }
	poll()
	poll()
	poll()
	if readings != 0 || fmt.Sprint(o.reachable["SN1"]) != "[false false]" {
		t.Errorf("%d readings, reachable %v", readings, o.reachable["SN1"])
	}
	if s := log.String(); strings.Count(s, "level=ERROR") != 1 || !strings.Contains(s, "NEW") || !strings.Contains(s, "SN1") {
		t.Errorf("log: %s", s)
	}
	var wrong *WrongDeviceError
	if err := b.Write(t.Context(), dev, map[string]any{"acMode": 1}); !errors.As(err, &wrong) || written.Load() != 0 {
		t.Errorf("write: %v, %d requests", err, written.Load())
	}
	body.Store(`{"sn":" sn1 ","properties":{"electricLevel":55}}`)
	poll()
	if readings != 1 {
		t.Error("the same serial in other letters is refused")
	}
	if err := b.Write(t.Context(), dev, map[string]any{"acMode": 1}); err != nil || written.Load() != 1 {
		t.Errorf("write: %v, %d requests", err, written.Load())
	}
}

// An answer without values is no answer.
func TestAnAnswerWithoutValuesIsAMiss(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"sn":"SN1","properties":{}}`))
	}))
	defer srv.Close()
	b := New([]DeviceConfig{{SN: "SN1", Host: strings.TrimPrefix(srv.URL, "http://")}}, 0, nil)
	if _, err := b.Read(t.Context(), b.Devices()[0]); !errors.Is(err, ErrBadResponse) {
		t.Errorf("err = %v", err)
	}
}
