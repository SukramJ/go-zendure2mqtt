// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package local

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/SukramJ/go-zendure2mqtt/internal/source"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/model"
)

// DeviceConfig is one statically configured local device.
type DeviceConfig struct {
	SN         string
	Host       string
	DeviceName string
	Model      string
}

// Backend polls one or more local Zendure devices over HTTP and writes
// properties back via the same API. It satisfies [source.Backend].
type Backend struct {
	devices  []source.Device
	bySN     map[string]source.Device
	interval time.Duration
	http     *http.Client
	logger   *slog.Logger

	observer  source.Observer
	reachMu   sync.Mutex
	reachable map[string]bool // sn -> reported reachable (debounced, see observe)
	failures  map[string]int  // sn -> consecutive failed polls
	trouble   map[string]*trouble

	diagMu sync.RWMutex
	diag   source.Diagnostics
}

// SetDiagnostics implements [source.Diagnosable]: every poll is an attempt
// of the unit's serial.
func (b *Backend) SetDiagnostics(d source.Diagnostics) {
	b.diagMu.Lock()
	b.diag = d
	b.diagMu.Unlock()
}

func (b *Backend) diagnostics() source.Diagnostics {
	b.diagMu.RLock()
	defer b.diagMu.RUnlock()
	if b.diag == nil {
		return source.NoDiagnostics{}
	}
	return b.diag
}

// unreachableAfter is how many consecutive failed polls make a device
// unreachable. One missed poll — a slow answer, a dropped packet — does not:
// 0.9.0 had no per-device availability at all, so 0.10.0 turning a single
// miss into an unavailable device (and, for a single-device install,
// `<name>/connected` 1 and every entity unavailable) was a regression.
const unreachableAfter = 2

// New builds a local backend for the configured devices.
func New(cfgs []DeviceConfig, interval time.Duration, logger *slog.Logger) *Backend {
	if logger == nil {
		logger = slog.Default()
	}
	if interval <= 0 {
		interval = 15 * time.Second
	}
	b := &Backend{
		interval:  interval,
		http:      NewHTTPClient(),
		logger:    logger,
		bySN:      make(map[string]source.Device, len(cfgs)),
		reachable: make(map[string]bool, len(cfgs)),
		failures:  make(map[string]int, len(cfgs)),
		trouble:   make(map[string]*trouble, len(cfgs)),
	}
	for _, c := range cfgs {
		dev := source.Device{SN: c.SN, DeviceID: c.SN, DeviceName: c.DeviceName, Model: c.Model, Address: c.Host}
		b.devices = append(b.devices, dev)
		b.bySN[c.SN] = dev
	}
	return b
}

// Observe implements [source.Observable].
func (b *Backend) Observe(o source.Observer) { b.observer = o }

// observe records one poll outcome and tells the observer.
//
// What `online` means for this transport: the device answers its HTTP API. A
// successful poll makes it reachable at once; it becomes unreachable only at
// the [unreachableAfter]-th consecutive failed poll, and a failure short of
// that reports nothing, so the device keeps its state. The upstream of the
// local transport is the devices themselves, so it is usable while at least
// one of them is reachable in that same debounced sense.
func (b *Backend) observe(dev source.Device, ok bool) {
	if b.observer == nil {
		return
	}
	b.reachMu.Lock()
	if ok {
		b.failures[dev.SN] = 0
	} else {
		b.failures[dev.SN]++
		if b.failures[dev.SN] < unreachableAfter {
			b.reachMu.Unlock()
			return
		}
	}
	b.reachable[dev.SN] = ok
	usable := false
	for _, r := range b.reachable {
		usable = usable || r
	}
	b.reachMu.Unlock()
	b.observer.DeviceReachable(dev, ok)
	b.observer.UpstreamUsable(usable)
}

// Devices implements [source.Source].
func (b *Backend) Devices() []source.Device { return b.devices }

// Run polls every configured device on the interval until ctx is
// cancelled. Each device gets its own goroutine; a failed poll is logged
// and retried on the next tick (publish-what-you-can resilience).
func (b *Backend) Run(ctx context.Context, onReading source.Handler) error {
	if len(b.devices) == 0 {
		b.logger.Warn("local.no_devices",
			slog.String("hint", "configure LOCAL_DEVICES in config.yaml (SN + HOST)"))
		<-ctx.Done()
		return nil
	}
	var wg sync.WaitGroup
	for _, dev := range b.devices {
		wg.Add(1)
		go func(dev source.Device) {
			defer wg.Done()
			b.pollLoop(ctx, dev, onReading)
		}(dev)
	}
	wg.Wait()
	return nil
}

// pollLoop fetches one device immediately, then every interval.
func (b *Backend) pollLoop(ctx context.Context, dev source.Device, onReading source.Handler) {
	ticker := time.NewTicker(b.interval)
	defer ticker.Stop()
	b.pollOnce(ctx, dev, onReading)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b.pollOnce(ctx, dev, onReading)
		}
	}
}

// pollOnce fetches a single report and forwards it.
func (b *Backend) pollOnce(ctx context.Context, dev source.Device, onReading source.Handler) {
	done := b.diagnostics().Attempt(source.Attempt{
		Subject: dev.SN, Model: dev.Model, Step: "poll",
		Identifiers: []string{dev.SN, dev.DeviceName, dev.Address},
	})
	report, err := b.Read(ctx, dev)
	if err != nil {
		if ctx.Err() != nil {
			return // shutting down; not a statement about the device
		}
		b.observe(dev, false)
		done(err)
		return
	}
	b.observe(dev, true)
	done(nil)
	onReading(source.Reading{Device: dev, Report: report})
}

// WritesConfirmed implements [source.Controller]: a write succeeds with the
// device's own answer, HTTP status 200.
func (b *Backend) WritesConfirmed() bool { return true }

// Write implements [source.Controller]. Nothing is written to an address that
// last answered as another device.
func (b *Backend) Write(ctx context.Context, dev source.Device, props map[string]any) error {
	b.reachMu.Lock()
	var wrong *WrongDeviceError
	if t := b.trouble[dev.SN]; t != nil {
		wrong = t.wrong
	}
	b.reachMu.Unlock()
	if wrong != nil {
		return wrong
	}
	return WriteProperties(ctx, b.http, dev.Address, dev.SN, props)
}

// WrongDeviceError is an answer of another device than the one configured for
// the address: its values belong to none of the bridge's topics.
type WrongDeviceError struct{ Address, Want, Got string }

func (e *WrongDeviceError) Error() string {
	return fmt.Sprintf("local: the device at %s says its serial number is %q, LOCAL_DEVICES has %q there; correct SN or HOST", e.Address, e.Got, e.Want)
}

// Unwrap classes it as [ErrBadResponse].
func (e *WrongDeviceError) Unwrap() error { return ErrBadResponse }

// ErrNoValues is an answer without a single property.
var ErrNoValues = fmt.Errorf("%w: no properties", ErrBadResponse)

// Read implements [source.Source]: one HTTP fetch, for a poll and as write
// feedback.
func (b *Backend) Read(ctx context.Context, dev source.Device) (*model.Report, error) {
	report, err := FetchReport(ctx, b.http, dev.Address)
	switch {
	case err != nil:
	case report.SN != "" && !strings.EqualFold(strings.TrimSpace(report.SN), strings.TrimSpace(dev.SN)):
		err = &WrongDeviceError{Address: dev.Address, Want: dev.SN, Got: report.SN}
	case len(report.Properties) == 0:
		err = ErrNoValues
	default:
		report.SN = dev.SN
	}
	if ctx.Err() == nil {
		b.note(ctx, dev, err)
	}
	if err != nil {
		return nil, err
	}
	return report, nil
}

// trouble is what is known of a device whose reads fail.
type trouble struct {
	failed int // in a row
	logged time.Time
	wrong  *WrongDeviceError
}

// repeatLog is how often a failure that goes on is logged.
const repeatLog = time.Hour

// note keeps the outcome of a read and logs it when it changes, and once an
// hour while it goes on.
func (b *Backend) note(ctx context.Context, dev source.Device, err error) {
	b.reachMu.Lock()
	defer b.reachMu.Unlock()
	t := b.trouble[dev.SN]
	if err == nil {
		if t != nil {
			b.logger.Info("local.poll_recovered", slog.String("sn", dev.SN), slog.Int("failed", t.failed))
			delete(b.trouble, dev.SN)
		}
		return
	}
	if t == nil {
		t = &trouble{}
		b.trouble[dev.SN] = t
	}
	t.failed++
	wrong, _ := errors.AsType[*WrongDeviceError](err)
	changed := (wrong == nil) != (t.wrong == nil) || (wrong != nil && *wrong != *t.wrong)
	t.wrong = wrong
	if !changed && !t.logged.IsZero() && time.Since(t.logged) < repeatLog {
		return
	}
	t.logged = time.Now()
	level, event := slog.LevelWarn, "local.poll_failed"
	if wrong != nil {
		level, event = slog.LevelError, "local.wrong_device"
	}
	b.logger.Log(ctx, level, event, slog.String("sn", dev.SN), slog.String("err", err.Error()), slog.Int("failed", t.failed))
}
