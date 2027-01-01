// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

// Command zendure2mqtt is the standalone daemon that bridges Zendure
// devices (locally via the on-board HTTP API / zenSDK, or via the Zendure
// cloud) to MQTT, including optional Home Assistant discovery.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/SukramJ/go-bridgeui"
	"github.com/SukramJ/go-bridgeui/diagreport"
	"golang.org/x/sync/errgroup"

	"sukramj.dev/go-hamqtt/publisher"
	hagomqtt "sukramj.dev/go-hamqtt/publisher/gomqtt"
	"sukramj.dev/go-mqtt"

	"github.com/SukramJ/go-zendure2mqtt/internal/catalog"
	"github.com/SukramJ/go-zendure2mqtt/internal/config"
	"github.com/SukramJ/go-zendure2mqtt/internal/coordinator"
	"github.com/SukramJ/go-zendure2mqtt/internal/diag"
	"github.com/SukramJ/go-zendure2mqtt/internal/evccstore"
	"github.com/SukramJ/go-zendure2mqtt/internal/harender"
	"github.com/SukramJ/go-zendure2mqtt/internal/hass"
	"github.com/SukramJ/go-zendure2mqtt/internal/source"
	"github.com/SukramJ/go-zendure2mqtt/internal/state"
	"github.com/SukramJ/go-zendure2mqtt/internal/version"
	"github.com/SukramJ/go-zendure2mqtt/internal/web"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/cloud"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/local"
)

func main() {
	configPath := flag.String("config", "", "path to config.yaml (default: search standard locations)")
	catalogPath := flag.String("catalog", catalog.Locate(), "path to the property catalog")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(version.String())
		return
	}

	// One level for the whole process, so DEBUG and the maintenance
	// topic's `loglevel` move the same handler. It governs the console
	// only: the capture keeps every debug record for the diagnostic
	// reports, whatever the level.
	level := new(slog.LevelVar)
	// The redactor masks attributes keyed like secrets and every known
	// secret value (the app token, its app key, the passwords) — on the
	// console and in the reports alike.
	redactor := diagreport.NewRedactor()
	redactor.AddSecretKey(diag.SecretKeys...)
	console := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level, ReplaceAttr: redactAttr(redactor)})
	capture := diagreport.NewCapture(console, diagreport.CaptureOptions{Redactor: redactor})
	logger := slog.New(capture)
	slog.SetDefault(logger)

	ctx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := run(ctx, *configPath, *catalogPath, logger, level, capture)
	stopSignals()
	if fatalErr(err) {
		logger.Error("zendure2mqtt.fatal", slog.String("err", err.Error()))
		os.Exit(1)
	}
}

// fatalErr reports whether err is a failure rather than the normal outcome of
// a cancelled run: a stop during the start surfaces as context.Canceled, and
// exit 1 for it would make systemd record a clean stop as a failure.
func fatalErr(err error) bool {
	return err != nil && !errors.Is(err, context.Canceled)
}

// mqttStarter is the subset of [*mqtt.Lifecycle] startMQTT drives.
type mqttStarter interface {
	Start(ctx context.Context) error
}

// startMQTT retries the first broker connect with bounded backoff: a broker
// that is still booting next to this daemon, as after a power cut, is not a
// configuration error. Lifecycle.Start makes one attempt and reconnects only
// after a first success. A broker URL nothing can dial is returned at once.
//
// firstFailure sees the first failed attempt.
func startMQTT(ctx context.Context, lc mqttStarter, backoff, maxBackoff time.Duration, logger *slog.Logger, firstFailure func(error)) error {
	for first := true; ; first = false {
		err := lc.Start(ctx)
		if err == nil || errors.Is(err, mqtt.ErrBadBrokerURL) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if first {
			firstFailure(err)
		}
		logger.Warn("zendure2mqtt.mqtt_start_retry",
			slog.String("err", err.Error()),
			slog.Duration("retry_in", backoff))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, maxBackoff)
	}
}

// supervisedEnv is this daemon's explicit answer to "does something restart
// me after a clean exit": 1/true or 0/false; unset leaves it to
// [publisher.DetectSupervised], which knows Kubernetes and a container. The
// systemd unit of script/install.sh, with Restart=always, sets it.
const supervisedEnv = config.EnvPrefix + "SUPERVISED"

// run wires dependencies and blocks until ctx is cancelled (SIGINT/SIGTERM), the
// maintenance restart ends it or a component fails.
//
// The web page and the backend start first and the broker connects beside them,
// so a missing broker is something the page can say.
func run(ctx context.Context, configPath, catalogPath string, logger *slog.Logger, level *slog.LevelVar, capture *diagreport.Capture) (err error) {
	logger.Info("zendure2mqtt.boot", slog.String("build", version.String()))

	var cfgRef atomic.Pointer[config.Config]
	// heads carries each kept report's head to `<name>/maintenance/report`
	// once the broker is up, without holding up the operation.
	heads := diagreport.NewHeads()
	heads.Logger = logger
	reports := openReports(logger, capture, &cfgRef, heads.Offer)
	startup := reports.Begin(diagreport.KindStartup, diagreport.Begin{Trigger: "start", Global: true})
	defer func() { startup.Finish(err) }()
	diag.IdentifyMachine(startup)

	step := startup.Step(diag.StepConfig)
	cfg, err := loadConfig(configPath, logger)
	if cfg != nil {
		// Also one that was refused: the error quotes its values.
		_, appKey, _ := cloud.DecodeToken(cfg.CloudAppToken)
		capture.Redactor().AddSecret(diag.Secrets(cfg, appKey)...)
		diag.IdentifyConfig(startup, cfg)
	}
	step.End(err)
	if err != nil {
		return err
	}
	cfgRef.Store(cfg)
	if cfg.Debug {
		level.Set(slog.LevelDebug)
	}

	step = startup.Step(diag.StepCatalog)
	cat, err := catalog.LoadFile(catalogPath)
	step.End(err)
	if err != nil {
		return err
	}
	logger.Info("zendure2mqtt.catalog_loaded",
		slog.String("path", catalogPath), slog.Int("entries", len(cat.Entries())))

	// The graceful shutdown path, reachable from a signal and from the
	// maintenance restart alike: cancelling it ends the errgroup, which
	// publishes `<name>/connected` 0 below and returns nil — exit 0.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// --- Backend (local HTTP polling or cloud) ---
	backend := buildBackend(cfg, logger, capture.Redactor())
	if d, ok := backend.(source.Diagnosable); ok {
		// A unit is unreachable after two missed polls; one cloud
		// failure is one.
		failAfter := 2
		if cfg.IsCloud() {
			failAfter = 1
		}
		d.SetDiagnostics(&diag.Attempts{
			Store: reports, FailAfter: failAfter,
			Identify: func(rec *diagreport.Recorder) { diag.IdentifyConfig(rec, cfg) },
		})
	}

	// --- Home Assistant runtime (Last Will, connected, retained configs, sweep) ---
	//
	// Built before the MQTT client, because the Last Will is part of CONNECT
	// and the will is this runtime's statement: Will() returns
	// `<name>/connected` with 0, the topic AnnounceOnline and AnnounceOffline
	// write and every entity's availability list reads. With a will no
	// published entity references, a hard crash would write where nothing reads
	// it and every entity would stay available, showing its last value. The
	// client it publishes through does not exist yet, so the transport is wired
	// in below, before anything connects.
	//
	// Every field of its config — the discovery prefix, this bridge's topic
	// layout, QoS 0, and the per-entity topic form the migration retracts — is
	// stated once, in coordinator.HARuntimeConfig, and the coordinator's
	// constructor refuses a runtime that was not built from it.
	haLink := &deferredTransport{}
	haRuntime := publisher.New(haLink, coordinator.HARuntimeConfig(cfg, logger))
	will, err := haRuntime.Will()
	if err != nil {
		return fmt.Errorf("mqtt: %w", err)
	}

	// --- MQTT (output broker) ---
	mqttCfg, err := outputBrokerConfig(cfg, &mqtt.Will{
		Topic:   will.Topic,
		Payload: will.Payload,
		QoS:     mqtt.QoS(will.QoS),
		Retain:  will.Retain,
	}, logger)
	if err != nil {
		return err
	}
	mqttClient := mqtt.NewTCPClient(mqttCfg)
	// Circuit breaker between the bridge and the output broker: during a
	// degraded-broker phase (TCP link up, acks missing) publishes fail
	// fast with mqtt.ErrCircuitOpen instead of each stalling on the ack
	// timeout, and bounded half-open probes test recovery. Defaults: 5
	// consecutive broker-side failures open the circuit, recovery is
	// probed after 30s. The lifecycle's reconnect loop stays in charge
	// of the link itself.
	breaker := mqtt.NewBreaker(mqttClient, mqtt.BreakerConfig{
		OnStateChange: func(from, to mqtt.BreakerState) {
			logger.Warn("zendure2mqtt.mqtt_breaker_state",
				slog.String("from", from.String()),
				slog.String("to", to.String()))
		},
	})
	lifecycle := newMQTTLifecycle(mqtt.LifecycleConfig{Logger: logger}, mqttClient, breaker)
	// The runtime publishes through the breaker and subscribes around it, for
	// the same reason the coordinator's client is split: breaking the
	// subscribe path would only delay resubscription after a reconnect.
	haLink.wire(hagomqtt.Split(breaker, mqttClient))

	// --- State plane ---
	//
	// Both QoS fields, the payload encoding and the command-collision filter
	// are stated once, in coordinator.HAStateConfig; see it for why each is a
	// statement and not a default.
	statePlane := publisher.NewStatePublisher(hagomqtt.Split(breaker, mqttClient),
		coordinator.HAStateConfig(cfg.MQTTTopic, logger))

	topics := coordinator.Layout(cfg.MQTTTopic)
	if !topics.Conformant() {
		logger.Warn("zendure2mqtt.name_not_conformant",
			slog.String("name", cfg.MQTTTopic),
			slog.String("hint", "MQTT_TOPIC spans several levels; mqtt-smarthome tools scanning +/info will not see this instance"))
	}

	// --- HA discovery (optional) ---
	var hassDiscovery *hass.Discovery
	if cfg.HASSEnable {
		// Through the runtime rather than straight to the client: the runtime
		// claims each config topic, and that claim is what the orphan sweep
		// compares against and what the birth resync replays. The identities
		// stay on the pre-0.10.0 root, the topics move to the name.
		hassDiscovery = hass.New(cfg.HASSBaseTopic, cfg.MQTTTopic, cfg.IdentityRoot(),
			harender.Renderer{Topics: topics, IdentityRoot: cfg.IdentityRoot(), Lang: cfg.Language}, haRuntime, logger)
	}

	// --- Diagnostic web UI state cache (only when the web UI is enabled) ---
	var store *state.Store
	if cfg.WebEnable {
		store = state.New()
	}

	// --- evcc battery modes over a restart ---
	var evccStore *evccstore.Store
	if dir := diag.DataDir(os.Getenv); dir != "" {
		evccStore = evccstore.New(dir)
	}

	// --- Coordinator ---
	coord := coordinator.New(coordinator.Deps{
		Cfg:        cfg,
		Backend:    backend,
		MQTT:       mqtt.SplitClient(breaker, mqttClient),
		Catalog:    cat,
		HASS:       hassDiscovery,
		State:      store,
		Logger:     logger,
		HARuntime:  haRuntime,
		StatePlane: statePlane,
		Reports:    reports,
		EVCCStore:  evccStore,

		MQTTConnected: mqttClient.IsConnected,
	})

	// --- mqtt-smarthome instance: <name>/info and <name>/maintenance/… ---
	deviceReports := &bridgeui.DeviceReports{Store: reports, Onboarding: coord.Onboarding(), Logger: logger}
	instance := publisher.NewInstance(hagomqtt.Split(breaker, mqttClient), publisher.InstanceConfig{
		Layout:  topics,
		Name:    "go-zendure2mqtt",
		Version: version.Version,
		Extra: map[string]any{
			"commit":     version.Commit,
			"build_date": version.BuildDate,
			"connection": cfg.Connection,
		},
		MaintenanceDisabled: !cfg.MaintenanceEnabled(),
		SetLogLevel:         publisher.LevelVarSetter(level),
		Supervised:          publisher.DetectSupervised(supervisedEnv),
		Shutdown:            cancel,
		StatsInterval:       publisher.StatsInterval(cfg.StatsIntervalSeconds()),
		Commands:            map[string]publisher.MaintenanceHandler{"report": reportCommand(ctx, deviceReports)},
		Logger:              logger,
	})
	if err := instance.Register(coord.Commands()); err != nil {
		return fmt.Errorf("mqtt: maintenance routes: %w", err)
	}

	// Registered before the first connect, so that one announces too.
	lifecycle.OnConnect(func(cctx context.Context) {
		coord.PublishOnline(cctx)
		if err := instance.AnnounceInfo(cctx); err != nil {
			logger.Warn("zendure2mqtt.info_failed", slog.String("err", err.Error()))
		}
	})

	logger.Info("zendure2mqtt.starting",
		slog.String("connection", cfg.Connection), slog.String("mqtt", cfg.MQTTServer),
		slog.Bool("hass", cfg.HASSEnable), slog.Bool("web", cfg.WebEnable), slog.String("lang", cfg.Language),
		slog.String("name", cfg.MQTTTopic), slog.Bool("maintenance", instance.Maintenance()))

	g, gctx := errgroup.WithContext(ctx)
	if cfg.WebEnable {
		srv := web.New(web.Config{
			Bind:     cfg.WebBind,
			User:     cfg.WebUser,
			Password: cfg.WebPassword,
			Language: cfg.Language,
			Logger:   logger,

			AllowedHosts:   cfg.WebAllowedHosts,
			TrustedProxies: cfg.WebTrustedProxyPrefixes(),
			AllowedPeers:   cfg.WebAllowedPeerPrefixes(),

			Reports:    reports,
			Onboarding: coord.Onboarding(),
		}, coord)
		g.Go(func() error { return srv.Run(gctx) })
	}

	// The first failure ends the start report, the retries go on: a broker
	// that never answers leaves a report that says why.
	step = startup.Step(diag.StepMQTT)
	g.Go(func() error {
		err := startMQTT(gctx, lifecycle, time.Second, 30*time.Second, logger, func(err error) {
			step.End(err)
			startup.Finish(err)
		})
		step.End(err)
		if err != nil {
			return fmt.Errorf("mqtt: %w", err)
		}
		startup.Finish(nil)
		go func() { _ = instance.RunStats(gctx) }() // ErrStatsOff when disabled; never fatal
		if instance.Maintenance() {
			go func() {
				_ = heads.Run(gctx, func(pctx context.Context, body []byte) error {
					return instance.PublishMaintenance(pctx, body, "report")
				})
			}()
		}
		return nil
	})
	g.Go(func() error { return coord.Run(gctx) })
	err = g.Wait()

	// Drain a birth-triggered config replay before announcing offline, so a
	// resync in flight cannot write "online"-era configs after the shutdown
	// marker.
	haRuntime.Close()

	// A clean disconnect suppresses the Last Will, so `<name>/connected` 0 is
	// written here — past an open breaker, which would keep back just this
	// message. All of it is bounded together: a broker that hangs must not
	// make the stop longer than systemd and Docker wait.
	stopCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	if mqttClient.IsConnected() {
		breaker.Reset()
		coord.PublishOffline(stopCtx)
	}
	_ = lifecycle.Stop(stopCtx)
	waitFor(stopCtx, deviceReports.Wait)
	return err
}

// waitFor runs wait, but no longer than ctx lasts.
func waitFor(ctx context.Context, wait func()) {
	done := make(chan struct{})
	go func() {
		wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// clientID is the MQTT client id. A broker ends the older one of two
// connections with the same id, so an instance with a name of its own carries
// it; the one with the default name keeps the id of earlier releases, which a
// broker's rules may name.
func clientID(cfg *config.Config) string {
	if cfg.MQTTTopic == config.TopicRoot {
		return config.MQTTClientID
	}
	return config.MQTTClientID + "-" + strings.ReplaceAll(cfg.MQTTTopic, "/", "-")
}

// buildBackend constructs the transport backend selected by CONNECTION. The
// cloud's hands the login it receives at run time to redactor.
func buildBackend(cfg *config.Config, logger *slog.Logger, redactor *diagreport.Redactor) source.Backend {
	if cfg.IsCloud() {
		if !cfg.CloudConfigured() {
			logger.Warn("zendure2mqtt.cloud_token_missing",
				slog.String("hint", "set CLOUD_APP_TOKEN (from the Zendure app); the bridge stays idle until then"))
		}
		b := cloud.New(cfg.CloudAppToken, cfg.CloudTLSVerify, logger)
		b.OnSecret(redactor.AddRotatingSecret)
		return b
	}
	devices := make([]local.DeviceConfig, 0, len(cfg.LocalDevices))
	for _, d := range cfg.LocalDevices {
		devices = append(devices, local.DeviceConfig{SN: d.SN, Host: d.Host, DeviceName: d.DeviceName, Model: d.Model})
	}
	return local.New(devices, cfg.RefreshDuration(), logger)
}

// loadConfig resolves the config path (explicit flag or standard search)
// and loads it with environment overrides applied.
// outputBrokerConfig builds the client config of the output broker link.
//
// The TLS config is built here, at startup, so a CA file that cannot be used
// stops the daemon with an error naming it instead of turning into a
// handshake failure on every reconnect. The server name is the broker
// hostname from MQTT_SERVER, never a URL. With MQTT_TLS off no TLS config is
// built at all (the client would ignore one on tcp:// anyway).
func outputBrokerConfig(cfg *config.Config, will *mqtt.Will, logger *slog.Logger) (mqtt.TCPConfig, error) {
	var tlsConfig *tls.Config
	if cfg.MQTTTLS {
		var err error
		tlsConfig, err = mqtt.NewClientTLSConfigWithCA(cfg.MQTTServer, cfg.MQTTTLSCA, cfg.MQTTTLSInsecure)
		if err != nil {
			return mqtt.TCPConfig{}, fmt.Errorf("mqtt: broker TLS: %w", err)
		}
	}
	return mqtt.TCPConfig{
		BrokerURL:  cfg.MQTTBrokerURL(),
		ClientID:   clientID(cfg),
		Username:   cfg.MQTTLogin,
		Password:   cfg.MQTTPassword,
		TLSConfig:  tlsConfig,
		Will:       will,
		CleanStart: true,
		Logger:     logger,
	}, nil
}

func loadConfig(configPath string, logger *slog.Logger) (*config.Config, error) {
	env := config.OSEnv{}
	path := configPath
	if path == "" {
		if located, ok := config.Locate(env); ok {
			path = located
		}
	}
	if path == "" {
		cfg, err := config.Load(strings.NewReader(""), env)
		if err != nil {
			return cfg, err
		}
		logger.Info("zendure2mqtt.config_loaded", slog.String("path", "(environment only)"))
		logConfigWarnings(cfg, logger)
		return cfg, nil
	}
	cfg, err := config.LoadFile(path, env)
	if err != nil {
		return cfg, err // refused, but its names are known; see config.Load
	}
	logger.Info("zendure2mqtt.config_loaded", slog.String("path", path))
	logConfigWarnings(cfg, logger)
	return cfg, nil
}

// logConfigWarnings logs every non-fatal config problem [config.Config.Warnings]
// reports.
func logConfigWarnings(cfg *config.Config, logger *slog.Logger) {
	for _, w := range cfg.Warnings() {
		logger.Warn("zendure2mqtt.config_warning", slog.String("warning", w))
	}
}

// errTransportNotWired is returned by a [deferredTransport] used before its
// client was supplied. A programming error, reported rather than panicked
// because the caller is a publish path and the daemon losing one config
// message is better than the daemon dying.
var errTransportNotWired = errors.New("mqtt: transport used before the client was wired")

// deferredTransport is a [publisher.Transport] whose client is supplied after
// construction.
//
// It exists for one ordering constraint, and it is a real one: the Last Will
// is part of CONNECT, so the MQTT client must be built with it — while the
// will itself is [publisher.Runtime.Will]'s answer, which is what makes the
// will's topic and the availability topic every entity references provably
// one string. One of the two has to be built first, and making it the runtime
// is what keeps the will a single statement instead of a literal here that
// has to agree with a literal in the library.
//
// wire is called before the lifecycle connects, so nothing can reach a method
// here beforehand. The field is guarded anyway: once connected it is read
// from the transport's read loop (the birth subscription) and from the poll
// path at the same time.
type deferredTransport struct {
	mu sync.RWMutex
	tr publisher.Transport
}

// wire supplies the transport. Calling it twice is a programming error and
// the last call wins; nothing in this daemon does.
func (d *deferredTransport) wire(tr publisher.Transport) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tr = tr
}

func (d *deferredTransport) target() (publisher.Transport, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.tr == nil {
		return nil, errTransportNotWired
	}
	return d.tr, nil
}

// Publish implements [publisher.Transport].
func (d *deferredTransport) Publish(ctx context.Context, topic string, payload []byte, qos byte, retain bool) error {
	tr, err := d.target()
	if err != nil {
		return err
	}
	return tr.Publish(ctx, topic, payload, qos, retain)
}

// Subscribe implements [publisher.Transport].
func (d *deferredTransport) Subscribe(ctx context.Context, filter string, qos byte, h publisher.Handler) error {
	tr, err := d.target()
	if err != nil {
		return err
	}
	return tr.Subscribe(ctx, filter, qos, h)
}

// Unsubscribe implements [publisher.Transport].
func (d *deferredTransport) Unsubscribe(ctx context.Context, filter string) error {
	tr, err := d.target()
	if err != nil {
		return err
	}
	return tr.Unsubscribe(ctx, filter)
}

// newMQTTLifecycle builds the client's reconnect lifecycle with the
// breaker's Reset as its first OnConnect callback, ahead of every
// announcement registered after it. A connection drop fails each QoS 1
// publish in flight with ErrConnectionLost, and each counts, so one drop
// can leave the circuit open although the link is back; go-mqtt v1.9.0
// recommends Breaker.Reset from Lifecycle.OnConnect for exactly this.
func newMQTTLifecycle(cfg mqtt.LifecycleConfig, client mqtt.Connector, breaker *mqtt.Breaker) *mqtt.Lifecycle {
	lc := mqtt.NewLifecycle(cfg, client)
	lc.OnConnect(func(context.Context) { breaker.Reset() })
	return lc
}

// reportCommand is `<name>/maintenance/set/report`: the payload names a
// unit by its serial number, as its topics do, and its device report is cut
// in the background under the daemon's ctx — the handler's own ends when it
// returns — one at a time.
func reportCommand(ctx context.Context, reports *bridgeui.DeviceReports) publisher.MaintenanceHandler {
	return func(_ context.Context, v publisher.SetValue) { reports.Request(ctx, v.Text) }
}

// openReports opens the diagnostic report store in diag.Dir; a directory
// that cannot be created is no reason not to run: the reports then stay in
// memory.
func openReports(logger *slog.Logger, capture *diagreport.Capture, cfg *atomic.Pointer[config.Config], onReport func(diagreport.Summary)) *diagreport.Store {
	opts := diagreport.Options{
		Dir:     diag.Dir(os.Getenv),
		Bridge:  diag.Bridge(),
		Capture: capture,
		Catalog: diag.Catalog(),
		Classifiers: []diagreport.Classifier{diag.Classifier(func() bool {
			c := cfg.Load()
			return c != nil && c.IsCloud()
		})},
		Describe:    diag.Describe,
		Environment: diag.Environment(cfg.Load),
		OnReport:    onReport,
		Logger:      logger,
	}
	reports, err := diagreport.Open(opts)
	if err != nil {
		// Open fails only on options a program gets wrong.
		panic("diagreport: " + err.Error())
	}
	return reports
}

// redactAttr masks a log attribute keyed like a secret and every known
// secret value in a string attribute, for the console.
func redactAttr(r *diagreport.Redactor) func([]string, slog.Attr) slog.Attr {
	return func(_ []string, a slog.Attr) slog.Attr {
		if r.SecretKey(a.Key) {
			return slog.String(a.Key, diagreport.Redacted)
		}
		if a.Value.Kind() == slog.KindString {
			if s := a.Value.String(); s != "" {
				if red := r.Text(s); red != s {
					return slog.String(a.Key, red)
				}
			}
		}
		return a
	}
}
