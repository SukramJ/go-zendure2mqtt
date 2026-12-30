// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package cloud

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"sukramj.dev/go-mqtt"

	"github.com/SukramJ/go-zendure2mqtt/internal/source"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/model"
)

// Errors returned by the cloud backend.
var (
	// ErrNotImplemented marks paths the cloud transport does not support
	// (the push-based stream has no one-shot read).
	ErrNotImplemented = errors.New("cloud: not implemented")
	// ErrNotConnected is returned by Write before the cloud MQTT session is up.
	ErrNotConnected = errors.New("cloud: not connected")
)

// reportSubtopic is the trailing topic segment carrying device telemetry.
const reportSubtopic = "properties/report"

// Backend is the Zendure cloud transport: a signed REST login discovers the
// devices and the cloud broker credentials, then an MQTT/TLS session streams
// telemetry (subscribe) and accepts control (publish). It satisfies
// [source.Backend].
type Backend struct {
	token     string
	tlsVerify bool
	http      *http.Client
	logger    *slog.Logger

	mu        sync.RWMutex
	devices   []source.Device
	byID      map[string]source.Device // deviceId → device (topic routing)
	creds     MQTTCredentials
	client    *mqtt.TCPClient
	onReading source.Handler
	msgID     atomic.Int64
	observer  source.Observer
	diag      source.Diagnostics
	onSecret  func(values ...string)
}

// OnSecret sets who receives the login of the cloud's broker when the cloud
// hands it out, before it is used or anything can log it. Set it before Run.
func (b *Backend) OnSecret(f func(values ...string)) { b.onSecret = f }

// Subject is the cloud session's name in the diagnostic reports and in its
// log records ("subject" attribute).
const Subject = "cloud"

// SetDiagnostics implements [source.Diagnosable]: every login and every
// connect of the cloud session is an attempt of [Subject]. Set it before
// Run.
func (b *Backend) SetDiagnostics(d source.Diagnostics) {
	b.mu.Lock()
	b.diag = d
	b.mu.Unlock()
}

func (b *Backend) attempt(step string) func(error) {
	b.mu.RLock()
	d := b.diag
	ids := make([]string, 0, 1+3*len(b.devices))
	ids = append(ids, b.creds.ClientID)
	for _, dev := range b.devices {
		ids = append(ids, dev.SN, dev.DeviceID, dev.Address)
	}
	b.mu.RUnlock()
	if d == nil {
		return func(error) {}
	}
	return d.Attempt(source.Attempt{Subject: Subject, Step: step, Identifiers: ids})
}

func (b *Backend) dropped() {
	b.mu.RLock()
	d := b.diag
	b.mu.RUnlock()
	if d != nil {
		d.Dropped(Subject)
	}
}

// New builds a cloud backend from the operator's app token. tlsVerify enables
// strict certificate verification for the cloud broker (off by default — see
// [config.Config.CloudTLSVerify]).
func New(token string, tlsVerify bool, logger *slog.Logger) *Backend {
	if logger == nil {
		logger = slog.Default()
	}
	return &Backend{
		token:     token,
		tlsVerify: tlsVerify,
		http:      &http.Client{Timeout: 20 * time.Second},
		// Every record of the cloud session names it, so the diagnostic
		// reports find the session's log, the MQTT client's included.
		logger: logger.With(slog.String("subject", Subject)),
		byID:   map[string]source.Device{},
	}
}

// Observe implements [source.Observable].
func (b *Backend) Observe(o source.Observer) { b.observer = o }

// sessionUp tells the observer the cloud session came up or went down.
//
// What `online` means for this transport: the device is reachable through
// the cloud. The session is the upstream and is expressed by
// `<name>/connected` alone (2 while it is up, 1 while it is down); neither the
// login's device list nor the report stream carries a per-device online flag
// this backend could read, so every device the login listed is reachable
// while the session is up. A drop therefore changes only the upstream level
// and leaves every device's `online` as it is, and a restored session
// re-reports every device at once rather than waiting for its next report.
// 0.10.0 latched every device offline on a drop until that device happened
// to report again, which under `availability_mode: all` left a quiet device
// unavailable long after the session was back.
func (b *Backend) sessionUp(up bool) {
	if b.observer == nil {
		return
	}
	if up {
		for _, dev := range b.Devices() {
			b.observer.DeviceReachable(dev, true)
		}
	}
	b.observer.UpstreamUsable(up)
}

// maxLoginBackoff caps the login retry backoff. Higher than maxReconnect
// because a permanently invalid token fails forever, and a tight cap would
// hammer the cloud API and spam logs.
const maxLoginBackoff = 5 * time.Minute

// loginWithRetry keeps attempting login until it succeeds or ctx is cancelled,
// backing off between attempts. A transient boot-time failure (DNS/uplink not
// yet up, a 5xx) must not idle the backend permanently the way a single attempt
// would; the MQTT session below already has its own reconnect loop. It returns
// a non-nil error only when ctx is cancelled before the first success.
func (b *Backend) loginWithRetry(ctx context.Context) error {
	backoff := minReconnect
	for {
		done := b.attempt("login")
		err := b.login(ctx)
		if err == nil {
			done(nil)
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		b.logger.Error("cloud.login_failed",
			slog.String("err", err.Error()), slog.Duration("retry_in", backoff))
		done(err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxLoginBackoff)
	}
}

// login decodes the token and fetches the device list + broker credentials.
func (b *Backend) login(ctx context.Context) error {
	apiURL, appKey, err := DecodeToken(b.token)
	if err != nil {
		return err
	}
	res, err := Login(ctx, b.http, apiURL, appKey)
	if err != nil {
		return err
	}
	if b.onSecret != nil {
		b.onSecret(res.MQTT.Password, res.MQTT.Username)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.creds = res.MQTT
	b.devices = b.devices[:0]
	b.byID = make(map[string]source.Device, len(res.DeviceList))
	for _, d := range res.DeviceList {
		dev := source.Device{SN: d.SnNumber, DeviceID: d.DeviceKey, ProductKey: d.ProductKey, Model: d.ProductModel, Address: d.IP}
		b.devices = append(b.devices, dev)
		b.byID[d.DeviceKey] = dev
	}
	return nil
}

// Devices implements [source.Source]. Populated by the login in Run.
func (b *Backend) Devices() []source.Device {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]source.Device, len(b.devices))
	copy(out, b.devices)
	return out
}

// Run logs in, opens the cloud MQTT/TLS session and streams telemetry to
// onReading until ctx is cancelled. A failed login or connect is logged and
// tried again; without a token the backend stays idle. Neither ends Run, so the
// output broker keeps running.
func (b *Backend) Run(ctx context.Context, onReading source.Handler) error {
	if b.token == "" {
		b.logger.Warn("cloud.token_missing",
			slog.String("hint", "set CLOUD_APP_TOKEN (from the Zendure app); the cloud backend stays idle until then"))
		<-ctx.Done()
		return nil
	}
	if err := b.loginWithRetry(ctx); err != nil {
		// Only ctx cancellation ends the retry loop, so this is a clean shutdown
		// before the first successful login. Every Run in this daemon returns
		// nil on a cancelled context (local.Backend, web.Server, and the
		// token-missing branch above): Run's error reaches errgroup and then
		// main's exit code, so surfacing ctx.Err() here would make an ordinary
		// SIGTERM exit non-zero.
		return nil //nolint:nilerr // ctx cancellation is a clean shutdown, not a failure; see above
	}
	b.onReading = onReading

	b.mu.RLock()
	creds := b.creds
	b.mu.RUnlock()
	host, port := creds.HostPort()

	tlsCfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: !b.tlsVerify} //nolint:gosec // the broker's certificate cannot be verified; said below and in the README
	if !b.tlsVerify {
		b.logger.Warn("cloud.tls_insecure",
			slog.String("hint", tlsUnverifiedHint))
	}
	client := mqtt.NewTCPClient(mqtt.TCPConfig{
		BrokerURL: fmt.Sprintf("tls://%s:%d", host, port),
		ClientID:  creds.ClientID,
		Username:  creds.Username,
		Password:  creds.Password,
		TLSConfig: tlsCfg,
		// Pinned to 3.1.1: this is the third-party mqtteu.zen-iot.com broker,
		// and its MQTT 5.0 support is unverified. The local output broker
		// deliberately stays on the go-mqtt v1.0.0 default (MQTT 5.0).
		ProtocolVersion: mqtt.ProtocolV311,
		CleanStart:      true,
		Logger:          b.logger,
	})
	b.mu.Lock()
	b.client = client
	b.mu.Unlock()

	b.logger.Info("cloud.connecting",
		slog.String("broker", host), slog.Int("port", port), slog.Int("devices", len(b.Devices())))
	b.connectLoop(ctx, client)
	return nil
}

// tlsUnverifiedHint is the warning of a session without certificate
// verification.
const tlsUnverifiedHint = "the connection is encrypted, but the broker's certificate does not prove whose it is: the bridge cannot check that it talks to Zendure. If you need that, use CONNECTION: local"

// Reconnect timings for the cloud session.
const (
	minReconnect    = 1 * time.Second
	maxReconnect    = 30 * time.Second
	sessionStableAt = 60 * time.Second
)

// connectLoop keeps the cloud MQTT session alive with a stability-aware,
// event-driven backoff: connect → subscribe → block on the connection-lost
// signal. On a drop it reconnects after a backoff that grows on rapid,
// repeated drops (a broker that keeps closing us) and resets to the minimum
// once a session stays up long enough to count as stable — so an occasional
// drop recovers within ~1 s while a flapping broker is throttled to ~30 s.
func (b *Backend) connectLoop(ctx context.Context, client *mqtt.TCPClient) {
	backoff := minReconnect
	for {
		if ctx.Err() != nil {
			return
		}
		done := b.attempt("connect")
		if err := client.Connect(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			b.logger.Warn("cloud.connect_failed", slog.String("err", err.Error()))
			done(err)
		} else {
			connectedAt := time.Now()
			b.subscribeAll(ctx)
			b.sessionUp(true)
			done(nil)
			select {
			case <-ctx.Done():
				// ctx is already cancelled here; detach from its cancellation
				// (keeping its values) so the graceful disconnect still gets
				// its own 3 s budget.
				stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
				_ = client.Disconnect(stopCtx)
				cancel()
				return
			case <-client.ConnectionLost():
				b.dropped()
				b.sessionUp(false)
				up := time.Since(connectedAt)
				b.logger.Warn("cloud.connection_lost", slog.Duration("up", up))
				if up >= sessionStableAt {
					backoff = minReconnect // stable session → reconnect promptly
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxReconnect)
	}
}

// subscribeAll (re)subscribes to every device's topic tree, in both forms
// [Backend.handleMessage] reads: with the `iot/` prefix and without.
func (b *Backend) subscribeAll(ctx context.Context) {
	b.mu.RLock()
	client := b.client
	b.mu.RUnlock()
	if client == nil {
		return
	}
	for _, dev := range b.Devices() {
		for _, filter := range []string{
			fmt.Sprintf("iot/%s/%s/#", dev.ProductKey, dev.DeviceID),
			fmt.Sprintf("/%s/%s/#", dev.ProductKey, dev.DeviceID),
		} {
			if _, err := client.Subscribe(ctx, filter, mqtt.QoS0, b.handleMessage); err != nil {
				b.logger.Warn("cloud.subscribe_failed", slog.String("filter", filter), slog.String("err", err.Error()))
			}
		}
	}
	b.logger.Info("cloud.subscribed", slog.Int("devices", len(b.Devices())))
}

// handleMessage routes an inbound cloud message: only telemetry reports are
// turned into readings.
func (b *Backend) handleMessage(msg *mqtt.Message) {
	deviceID, sub := deviceAndSub(msg.Topic)
	if sub != reportSubtopic {
		return
	}
	b.mu.RLock()
	dev, ok := b.byID[deviceID]
	handler := b.onReading
	b.mu.RUnlock()
	if !ok || handler == nil {
		return
	}
	report, err := model.ParseReport(msg.Payload)
	if err != nil {
		b.logger.Warn("cloud.parse_failed", slog.String("device", deviceID), slog.String("err", err.Error()))
		return
	}
	if report.SN == "" {
		report.SN = dev.SN
	}
	if b.observer != nil {
		b.observer.DeviceReachable(dev, true)
	}
	handler(source.Reading{Device: dev, Report: report})
}

// deviceAndSub extracts the deviceId and sub-topic from a Zendure cloud topic
// of the form (iot/|/)?{productKey}/{deviceId}/{sub...}.
func deviceAndSub(topic string) (deviceID, sub string) {
	t := strings.TrimPrefix(topic, "/")
	t = strings.TrimPrefix(t, "iot/")
	parts := strings.SplitN(t, "/", 3)
	if len(parts) < 3 {
		return "", ""
	}
	return parts[1], parts[2]
}

// WritesConfirmed implements [source.Controller]: a write is published with
// QoS 0, which nobody acknowledges.
func (b *Backend) WritesConfirmed() bool { return false }

// Write implements [source.Controller]: publishes a control message to the
// device's cloud write topic. No error means that it was sent, not that the
// device has it, see [Backend.WritesConfirmed].
func (b *Backend) Write(ctx context.Context, dev source.Device, props map[string]any) error {
	b.mu.RLock()
	client := b.client
	b.mu.RUnlock()
	if client == nil {
		return ErrNotConnected
	}
	payload, err := json.Marshal(model.WriteRequest{
		DeviceID:   dev.DeviceID,
		MessageID:  b.msgID.Add(1),
		Timestamp:  time.Now().Unix(),
		Properties: props,
	})
	if err != nil {
		return fmt.Errorf("cloud: marshal write: %w", err)
	}
	topic := fmt.Sprintf("iot/%s/%s/properties/write", dev.ProductKey, dev.DeviceID)
	return client.Publish(ctx, topic, payload, mqtt.QoS0, false)
}

// Read implements [source.Source]. The cloud transport is push-based (the
// device echoes changes over MQTT), so there is no one-shot read.
func (b *Backend) Read(_ context.Context, _ source.Device) (*model.Report, error) {
	return nil, ErrNotImplemented
}
