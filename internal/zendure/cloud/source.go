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
	"slices"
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
	client    session
	onReading source.Handler
	msgID     atomic.Int64
	observer  source.Observer
	diag      source.Diagnostics
	onSecret  func(values ...string)
	// lastLogin belongs to Run's goroutine.
	lastLogin time.Time

	// open makes the session of a login; tests replace it, and the timings.
	open    func(MQTTCredentials) session
	timings timings
}

// session is one connection to the cloud's broker, a [mqtt.TCPClient].
type session interface {
	Connect(ctx context.Context) error
	Disconnect(ctx context.Context) error
	ConnectionLost() <-chan struct{}
	Publish(ctx context.Context, topic string, payload []byte, qos mqtt.QoS, retain bool, opts ...mqtt.PublishOption) error
	Subscribe(ctx context.Context, filter string, qos mqtt.QoS, h mqtt.MessageHandler, opts ...mqtt.SubscribeOption) (mqtt.SubscribeResult, error)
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
	b := &Backend{
		token:     token,
		tlsVerify: tlsVerify,
		http:      &http.Client{Timeout: 20 * time.Second},
		// Every record of the cloud session names it, so the diagnostic
		// reports find the session's log, the MQTT client's included.
		logger:  logger.With(slog.String("subject", Subject)),
		byID:    map[string]source.Device{},
		timings: defaultTimings,
	}
	b.open = b.openTCP
	return b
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
// re-reports every device at once rather than waiting for its next report. Two
// devices are not reachable: one a later login no longer lists, and one the
// broker refused both subscriptions of (refused, by serial).
// 0.10.0 latched every device offline on a drop until that device happened
// to report again, which under `availability_mode: all` left a quiet device
// unavailable long after the session was back.
func (b *Backend) sessionUp(up bool, refused map[string]bool) {
	if b.observer == nil {
		return
	}
	if up {
		for _, dev := range b.Devices() {
			b.observer.DeviceReachable(dev, !refused[dev.SN])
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

// login decodes the token, fetches the device list and the broker's
// credentials, and takes them over.
func (b *Backend) login(ctx context.Context) error {
	res, err := b.fetch(ctx)
	if err != nil {
		return err
	}
	b.take(res)
	return nil
}

// fetch makes the login request.
func (b *Backend) fetch(ctx context.Context) (*LoginResult, error) {
	apiURL, appKey, err := DecodeToken(b.token)
	if err != nil {
		return nil, err
	}
	res, err := Login(ctx, b.http, apiURL, appKey)
	if err != nil {
		return nil, err
	}
	if b.onSecret != nil {
		b.onSecret(res.MQTT.Password, res.MQTT.Username)
	}
	return res, nil
}

// take makes res what the backend works with. It returns the devices that are
// no longer listed, and whether the session has to be opened anew.
func (b *Backend) take(res *LoginResult) (gone []source.Device, changed bool) {
	devices := make([]source.Device, 0, len(res.DeviceList))
	byID := make(map[string]source.Device, len(res.DeviceList))
	for _, d := range res.DeviceList {
		dev := source.Device{SN: d.SnNumber, DeviceID: d.DeviceKey, ProductKey: d.ProductKey, Model: d.ProductModel, Address: d.IP}
		devices = append(devices, dev)
		byID[d.DeviceKey] = dev
	}
	// What a session depends on, whatever order the cloud lists it in.
	topics := func(devs []source.Device) []string {
		out := make([]string, len(devs))
		for i, d := range devs {
			out[i] = d.ProductKey + "/" + d.DeviceID + "/" + d.SN
		}
		slices.Sort(out)
		return out
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, old := range b.devices {
		if !slices.ContainsFunc(devices, func(d source.Device) bool { return d.SN == old.SN }) {
			gone = append(gone, old)
		}
	}
	changed = b.creds != res.MQTT || !slices.Equal(topics(b.devices), topics(devices))
	b.creds, b.devices, b.byID = res.MQTT, devices, byID
	return gone, changed
}

// errEmptyLogin is a login answer that names no broker or none of the devices
// there were. The bridge goes on with what it has.
var errEmptyLogin = errors.New("cloud: the login answer names no broker or no device")

// relogin logs in again and takes over what has changed: the cloud may hand out
// other credentials, and the account may have got or lost a device. A login that
// fails changes nothing. It reports whether the session has to be opened anew.
func (b *Backend) relogin(ctx context.Context, reason string) bool {
	b.lastLogin = time.Now()
	done := b.attempt("login")
	res, err := b.fetch(ctx)
	if err == nil && (res.MQTT.URL == "" || (len(res.DeviceList) == 0 && len(b.Devices()) > 0)) {
		err = errEmptyLogin
	}
	if ctx.Err() != nil {
		return false
	}
	done(err)
	if err != nil {
		b.logger.Warn("cloud.relogin_failed", slog.String("reason", reason), slog.String("err", err.Error()))
		return false
	}
	gone, changed := b.take(res)
	b.logger.Info("cloud.relogin", slog.String("reason", reason), slog.Bool("changed", changed), slog.Int("devices", len(res.DeviceList)))
	for _, dev := range gone {
		b.logger.Warn("cloud.device_gone", slog.String("sn", dev.SN), slog.String("hint", "the account no longer lists this device"))
		if b.observer != nil {
			b.observer.DeviceReachable(dev, false)
		}
	}
	return changed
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
	b.mu.Lock()
	b.onReading = onReading
	b.mu.Unlock()
	if !b.tlsVerify {
		b.logger.Warn("cloud.tls_insecure",
			slog.String("hint", tlsUnverifiedHint))
	}
	b.connectLoop(ctx)
	return nil
}

// openTCP is the session of creds.
func (b *Backend) openTCP(creds MQTTCredentials) session {
	host, port := creds.HostPort()
	tlsCfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: !b.tlsVerify} //nolint:gosec // the broker's certificate cannot be verified; said in the log and in the README
	b.logger.Info("cloud.connecting",
		slog.String("broker", host), slog.Int("port", port), slog.Int("devices", len(b.Devices())))
	return mqtt.NewTCPClient(mqtt.TCPConfig{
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

// reloginAfter is how many connects in a row may fail before the bridge logs in
// again.
const reloginAfter = 5

// timings are the waits around a login while the bridge runs.
type timings struct {
	// connect is the first wait between two connects.
	connect time.Duration
	// pause is the shortest time between two logins, daily the longest.
	pause, daily time.Duration
	// refused is when a subscription the broker refused is tried again.
	refused time.Duration
}

var defaultTimings = timings{connect: minReconnect, pause: maxLoginBackoff, daily: 24 * time.Hour, refused: time.Minute}

// connectLoop keeps the cloud MQTT session alive with a stability-aware,
// event-driven backoff: connect → subscribe → block on the connection-lost
// signal. On a drop it reconnects after a backoff that grows on rapid,
// repeated drops (a broker that keeps closing us) and resets to the minimum
// once a session stays up long enough to count as stable — so an occasional
// drop recovers within ~1 s while a flapping broker is throttled to ~30 s.
//
// It logs in again once a day, when the broker refuses the connect, and after
// [reloginAfter] connects in a row that failed: credentials and the list of
// devices are the cloud's and may change.
func (b *Backend) connectLoop(ctx context.Context) {
	backoff := b.timings.connect
	b.lastLogin = time.Now()
	failed := 0
	client := b.start()
	defer func() { disconnect(ctx, client) }()
	for {
		done := b.attempt("connect")
		refused, err := b.connect(ctx, client)
		if ctx.Err() != nil {
			return
		}
		relogin := ""
		if err != nil {
			b.logger.Warn("cloud.connect_failed", slog.String("err", err.Error()))
			done(err)
			b.sessionUp(false, nil)
			failed++
			switch re, no := errors.AsType[*mqtt.ReasonError](err); {
			case no && re.Packet == "CONNECT":
				relogin = "the broker refused the connection"
			case failed >= reloginAfter:
				relogin = "the connection failed several times in a row"
			}
		} else {
			failed = 0
			connectedAt := time.Now()
			b.sessionUp(true, refused)
			done(nil)
			if b.hold(ctx, client, refused) {
				disconnect(ctx, client)
				client = b.start()
				continue
			}
			if ctx.Err() != nil {
				return
			}
			b.dropped()
			b.sessionUp(false, nil)
			up := time.Since(connectedAt)
			b.logger.Warn("cloud.connection_lost", slog.Duration("up", up))
			if up >= sessionStableAt {
				backoff = b.timings.connect // stable session → reconnect promptly
			}
			if time.Since(b.lastLogin) >= b.loginEvery() {
				relogin = "daily"
			}
		}
		if relogin != "" && time.Since(b.lastLogin) >= b.timings.pause {
			failed = 0
			if b.relogin(ctx, relogin) {
				disconnect(ctx, client)
				client = b.start()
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

// start opens the session of the login in use, not yet connected.
func (b *Backend) start() session {
	b.mu.RLock()
	creds := b.creds
	b.mu.RUnlock()
	client := b.open(creds)
	b.mu.Lock()
	b.client = client
	b.mu.Unlock()
	return client
}

// disconnect ends client, also when ctx has ended.
func disconnect(ctx context.Context, client session) {
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_ = client.Disconnect(stopCtx)
}

// loginEvery is the longest time between two logins: shorter while the account
// has no device the bridge could show.
func (b *Backend) loginEvery() time.Duration {
	if len(b.Devices()) == 0 {
		return b.timings.pause
	}
	return b.timings.daily
}

// hold waits for the end of the session. It reports whether it is to be opened
// anew because a login in the meantime brought other data.
func (b *Backend) hold(ctx context.Context, client session, refused map[string]bool) bool {
	login := time.NewTimer(b.loginEvery() - time.Since(b.lastLogin))
	defer login.Stop()
	again := time.NewTicker(b.timings.refused)
	defer again.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-client.ConnectionLost():
			return false
		case <-login.C:
			if b.relogin(ctx, "daily") {
				return true
			}
			login.Reset(b.loginEvery())
		case <-again.C:
			if len(refused) == 0 {
				continue
			}
			still, _ := b.subscribe(ctx, client, refused)
			if ctx.Err() == nil && len(still) < len(refused) {
				b.sessionUp(true, still)
			}
			refused = still
		}
	}
}

// connect opens the session and subscribes every device. Without a subscription
// for any of them it is of no use, and fails.
func (b *Backend) connect(ctx context.Context, client session) (refused map[string]bool, err error) {
	if err := client.Connect(ctx); err != nil {
		return nil, err
	}
	refused, err = b.subscribe(ctx, client, nil)
	if err != nil {
		disconnect(ctx, client)
		return nil, err
	}
	b.logger.Info("cloud.subscribed", slog.Int("devices", len(b.Devices())-len(refused)))
	return refused, nil
}

// subscribe subscribes every device's topic tree, or that of the devices in
// only, in both forms [Backend.handleMessage] reads: with the `iot/` prefix and
// without. It returns the serials the broker accepted neither of, and an error
// when that is every one.
func (b *Backend) subscribe(ctx context.Context, client session, only map[string]bool) (map[string]bool, error) {
	refused := map[string]bool{}
	var errs []error
	tried := 0
	for _, dev := range b.Devices() {
		if only != nil && !only[dev.SN] {
			continue
		}
		tried++
		accepted := false
		for _, filter := range []string{
			fmt.Sprintf("iot/%s/%s/#", dev.ProductKey, dev.DeviceID),
			fmt.Sprintf("/%s/%s/#", dev.ProductKey, dev.DeviceID),
		} {
			if _, err := client.Subscribe(ctx, filter, mqtt.QoS0, b.handleMessage); err != nil {
				b.logger.Warn("cloud.subscribe_failed", slog.String("filter", filter), slog.String("err", err.Error()))
				errs = append(errs, err)
				continue
			}
			accepted = true
		}
		if !accepted {
			refused[dev.SN] = true
		}
	}
	if tried > 0 && len(refused) == tried {
		return refused, fmt.Errorf("cloud: no device could be subscribed: %w", errors.Join(errs...))
	}
	return refused, nil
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
