// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

// Package coordinator is the transport-neutral core: it consumes readings
// from a [source.Backend], resolves them through the catalog, publishes
// status items (and Home Assistant discovery) to MQTT, and routes inbound
// `set` commands back to the backend as writes.
//
// The topics follow mqtt-smarthome 2.0 (openccu-loom ADR 0083):
// `<name>/status/<sn>/…` and `<name>/set/<sn>/…`, `<name>/connected` and
// `<name>/status/<sn>/online`, laid out by [harender.Layout].
package coordinator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"
	"sukramj.dev/go-hamqtt/discovery"
	"sukramj.dev/go-hamqtt/publisher"
	hagomqtt "sukramj.dev/go-hamqtt/publisher/gomqtt"
	"sukramj.dev/go-mqtt"

	"github.com/SukramJ/go-zendure2mqtt/internal/catalog"
	"github.com/SukramJ/go-zendure2mqtt/internal/config"
	"github.com/SukramJ/go-zendure2mqtt/internal/evccstore"
	"github.com/SukramJ/go-zendure2mqtt/internal/harender"
	"github.com/SukramJ/go-zendure2mqtt/internal/hass"
	"github.com/SukramJ/go-zendure2mqtt/internal/process"
	"github.com/SukramJ/go-zendure2mqtt/internal/source"
	"github.com/SukramJ/go-zendure2mqtt/internal/state"
	"github.com/SukramJ/go-zendure2mqtt/internal/virtual"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/model"
)

// Deps are the coordinator's collaborators.
type Deps struct {
	Cfg     *config.Config
	Backend source.Backend
	MQTT    mqtt.Client
	Catalog *catalog.Catalog
	HASS    *hass.Discovery // nil when HA discovery is disabled
	State   *state.Store    // nil when the diagnostic web UI is disabled
	Logger  *slog.Logger

	// EVCCStore keeps the evcc battery modes over a restart. nil keeps them in
	// memory only, and the units are restored when the coordinator stops.
	EVCCStore *evccstore.Store

	// Reports receives the command reports; nil records none.
	Reports *diagreport.Store

	// MQTTConnected reports the output broker link for the web UI's health;
	// nil reads as disconnected.
	MQTTConnected func() bool

	// HARuntime owns this daemon's Home Assistant plane: the retained
	// discovery configs it has published, the bridge availability marker
	// its Last Will clears, the Home Assistant birth subscription and the
	// orphan sweep. Required.
	//
	// Built at the composition root for the same reason as [Deps.StatePlane]
	// — it states QoS 0 — and additionally because [publisher.Runtime.Will]
	// has to be read before the MQTT client is constructed: the will is part
	// of CONNECT.
	HARuntime *publisher.Runtime

	// StatePlane writes every status item. Required.
	//
	// It is built at the composition root (cmd/zendure2mqtt) rather than
	// here, because what it has to be told — the quality of service and the
	// status-object encoding — is stated once, in [HAStateConfig], and the
	// composition root and the fixtures both build from that.
	StatePlane *publisher.StatePublisher
}

// Coordinator wires a backend to the MQTT broker.
type Coordinator struct {
	deps     Deps
	topics   harender.Layout
	identity string // config.Config.IdentityRoot: unique_ids, and the old layout's root
	logger   *slog.Logger
	tr       publisher.Transport
	commands *publisher.CommandRouter

	runCtx   context.Context //nolint:containedctx // captured for the subscription handler
	switches []virtual.Switch

	// running is set once Run has captured runCtx: the web UI's writes come
	// from HTTP handlers that may run before it, and every write path reads
	// runCtx.
	running atomic.Bool

	snMu sync.RWMutex // guards bySN (written by onReading, read by handleSet — different goroutines)
	bySN map[string]source.Device

	discMu      sync.Mutex        // guards lastDiscSig
	lastDiscSig map[string]string // sn -> signature of the last published config-topic set
	reconciling sync.Map          // sn -> struct{}; in-flight orphan-reconcile gate, one per device
	migrated    sync.Map          // sn -> struct{}; old-layout sweep done or in flight, see migrate.go
	// migrateWindow overrides the sweep's listening window; zero is
	// [migrateWindow]. Only tests set it.
	migrateWindow time.Duration

	// limiter bounds what a unit's reports may add to the topic tree.
	limiter process.Limiter

	unmappedMu   sync.Mutex
	unmappedSeen map[string]struct{} // see warnUnmapped

	// lastMu guards last and reach. last is each device's latest report, so
	// a broker (re)connect can republish the device documents at once; reach
	// is each device's latest reachability, so the same reconnect publishes
	// the current `online` rather than the cached one.
	lastMu sync.Mutex
	last   map[string]lastReport
	reach  map[string]bool

	// evcc is the shared evcc profile's battery-mode state, see evcc.go. nil
	// with EVCC_ENABLE off and no EVCCStore.
	evcc *evccPlane

	diag diagState
}

// lastReport is one device's latest report, kept for [Coordinator.PublishOnline].
type lastReport struct {
	dev    source.Device
	report *model.Report
}

// New constructs a Coordinator.
func New(deps Deps) *Coordinator {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	bySN := make(map[string]source.Device)
	for _, d := range deps.Backend.Devices() {
		bySN[d.SN] = d
	}
	// The runtime must state the per-entity topic form this fleet is on, and
	// it is checked here rather than trusted because getting it wrong is
	// total, silent and invisible from every direction: a runtime built
	// without publisher.Config.LegacyEntityTopics retracts the five-segment
	// form nothing in this fleet uses, so the device document goes out while
	// all 29 per-entity configs are still retained, Home Assistant refuses it
	// with a single WARNING in its own log, and the entities simply do not
	// appear. Nothing on the wire says so and, before this check, nothing
	// here would have either.
	//
	// A panic, because it is a composition-root mistake rather than a runtime
	// condition — the daemon cannot do its job and no operator input can make
	// it able to. [HARuntimeConfig] is the answer; this is what makes
	// bypassing it loud.
	if deps.HARuntime == nil {
		panic("coordinator: Deps.HARuntime is required; build it at the composition root with HARuntimeConfig so Will() can be read before CONNECT")
	}
	if want, got := wantLegacyForms(), deps.HARuntime.LegacyForms(); !slices.Equal(got, want) {
		panic("coordinator: Deps.HARuntime states legacy config topic forms " +
			fmt.Sprint(got) + ", want " + fmt.Sprint(want) +
			"; build it with HARuntimeConfig, or the device document is published " +
			"while the per-entity configs are still retained and Home Assistant " +
			"refuses it in silence")
	}
	if deps.StatePlane == nil {
		panic("coordinator: Deps.StatePlane is required; build it at the composition root so the state QoS is stated there")
	}
	tr := hagomqtt.Transport(deps.MQTT)
	c := &Coordinator{
		deps:        deps,
		topics:      Layout(deps.Cfg.MQTTTopic),
		identity:    deps.Cfg.IdentityRoot(),
		logger:      logger,
		tr:          tr,
		bySN:        bySN,
		switches:    virtual.Switches(deps.Cfg.ChargeActiveW(), deps.Cfg.DischargeActiveW()),
		lastDiscSig: map[string]string{},
	}
	// QoS 1 — the library's default, stated by leaving it unset — and
	// retained commands dropped, as openccu-loom ADR 0083 asks.
	// Every release before 0.10.0 subscribed at QoS 0 with a raw Subscribe
	// that ran a retained /set on every reconnect.
	c.commands = publisher.NewCommandRouter(tr, publisher.CommandConfig{
		// Run's shutdown drains the commands already accepted, bounded so a
		// device that does not answer cannot hold the shutdown. The bound is
		// the router's own budget, not Stop's context, so it is stated here, as
		// the library's default (5 s), and Run gives Stop the same.
		StopDrain: commandStopDrain,
		Logger:    logger,
	})
	if err := c.commands.HandleSet(c.topics.CommandFilter(), c.handleSet); err != nil {
		panic("coordinator: register the set route: " + err.Error())
	}
	if deps.Cfg.EVCCEnable {
		// One level deeper than the set route, so the two never overlap.
		if err := c.commands.HandleSet(c.topics.EVCCCommandFilter(), c.handleEVCCSet); err != nil {
			panic("coordinator: register the evcc route: " + err.Error())
		}
		if deps.EVCCStore == nil {
			logger.Warn("coordinator.evcc_state_in_memory",
				slog.String("hint", "no data directory (ZENDURE_DATA_DIR): a battery mode other than normal ends when the bridge stops, and a crash leaves the unit in it"))
		}
	}
	// With EVCC_ENABLE off a file may still say that a unit is in a mode of
	// the time before; the plane then only returns it to normal.
	if deps.Cfg.EVCCEnable || deps.EVCCStore != nil {
		c.evcc = newEVCCPlane()
		for sn := range bySN {
			c.evccUnit(sn) // a mode held over the restart, before the first report
		}
	}
	if o, ok := deps.Backend.(source.Observable); ok {
		o.Observe(c)
	}
	return c
}

// Layout is the topic layout for an instance name that [config.Validate]
// has accepted. It panics on any other, which is a composition-root mistake
// rather than operator input: the name was refused at load.
func Layout(name string) harender.Layout {
	l, err := harender.NewLayout(name)
	if err != nil {
		panic("coordinator: MQTT_TOPIC passed validation but is not a topic name: " + err.Error())
	}
	return l
}

// Commands is the command router every `set` item and the maintenance
// topics are routed through. The composition root registers the
// maintenance routes on it before [Coordinator.Run] starts it.
func (c *Coordinator) Commands() *publisher.CommandRouter { return c.commands }

// CommandFilter is the MQTT filter this bridge subscribes for inbound
// commands, `<name>/set/+/+/+` — [harender.Layout.CommandFilter].
//
// Exported because the composition root needs the same string for
// [publisher.StateConfig.CommandFilters], which refuses a state publish that
// would land inside this process's own command subscription and be echoed
// straight back into [Coordinator.handleSet].
//
// A six-level pack set item (`<name>/set/<sn>/battery/<packSN>/<leaf>`) does
// not match it, so a writable pack property would publish a command_topic
// nobody routes. None of the pack properties of zendure.yaml is writable.
func CommandFilter(name string) string { return Layout(name).CommandFilter() }

// EVCCCommandFilter is the MQTT filter of the evcc profile's commands,
// `<name>/set/+/evcc/+/+` — [harender.Layout.EVCCCommandFilter]. Subscribed
// only with EVCC_ENABLE, named to the state plane's guard always: a filter
// nobody subscribes only makes that guard stricter.
func EVCCCommandFilter(name string) string { return Layout(name).EVCCCommandFilter() }

// HARuntimeConfig is the [publisher.Config] this daemon's Home Assistant
// plane runs on, in ONE place.
//
// The composition root and the test fixtures both build their runtime from it,
// so a test cannot go on exercising a statement the daemon has lost,
// [publisher.Config.LegacyEntityTopics] above all.
//
// Omitting that field makes the library retract its default five-segment
// per-entity form, which this fleet has never used, so the retraction clears
// nothing; the device document is then published into a tree still holding all
// 29 per-entity configs, Home Assistant refuses it with a single `WARNING
// [mqtt.entity] Received a conflicting MQTT discovery message` line in its own
// log, and no entity appears. Nothing on the wire is an error and nothing in
// this daemon's log is either. [publisher.LegacyTopicByUniqueID] renders the
// topic of all 29 (TestLegacyTopicFormIsKeyedOnUniqueID).
//
// Stating a form *replaces* the library's default rather than adding to it,
// which is what makes the line sufficient and not merely helpful.
//
// QoS 0 is stated for the same reason it is stated on the state plane: the
// library's zero value means "unset" and resolves to QoS 1, and every release
// of this bridge has published its discovery plane at QoS 0.
//
// The layout is this bridge's mqtt-smarthome one, which makes the runtime's
// status topic `<name>/connected`: its Last Will writes 0, AnnounceOnline the
// current level (1 until [Coordinator.UpstreamUsable] says 2), and every
// entity's availability list names the same string, because both are
// rendered from [harender.Layout.Bridge].
//
// The logger is a parameter because the daemon and the fixtures want
// different ones; everything else is derived from the operator's config.
func HARuntimeConfig(cfg *config.Config, logger *slog.Logger) publisher.Config {
	return publisher.Config{
		Prefix: cfg.HASSBaseTopic,
		// Empty is go-hamqtt's default, homeassistant/status: Home Assistant's
		// default birth topic whatever the discovery prefix. HASS_BIRTH_TOPIC
		// only when the operator changed it in the MQTT integration. WatchBirth
		// listens on it.
		BirthTopic:         cfg.HASSBirthTopic,
		Layout:             Layout(cfg.MQTTTopic),
		QoS:                publisher.QoSAtMostOnce,
		LegacyEntityTopics: []publisher.LegacyTopicFunc{publisher.LegacyTopicByUniqueID},
		Logger:             logger,
	}
}

// wantLegacyForms is what [publisher.Runtime.LegacyForms] must report for a
// runtime this package will drive. The library exports that accessor "for a
// consumer's own assertion"; this is the consumer making it.
//
// Derived from [HARuntimeConfig] by building a throwaway runtime over a
// transport that does nothing, rather than written out as a literal, which
// would be a second statement free to drift from the first. That the form it
// resolves to is the one this fleet's 29 retained configs are actually on is
// asserted separately, against the pins.
func wantLegacyForms() []string {
	probe := publisher.New(nopTransport{}, HARuntimeConfig(&config.Config{MQTTTopic: config.TopicRoot}, slog.New(slog.DiscardHandler)))
	defer probe.Close()
	return probe.LegacyForms()
}

// nopTransport satisfies [publisher.Transport] for the probe above, which
// never publishes, subscribes or unsubscribes.
type nopTransport struct{}

func (nopTransport) Publish(context.Context, string, []byte, byte, bool) error { return nil }

func (nopTransport) Subscribe(context.Context, string, byte, publisher.Handler) error { return nil }

func (nopTransport) Unsubscribe(context.Context, string) error { return nil }

// HAStateConfig is the [publisher.StateConfig] this daemon's state plane runs
// on, in ONE place, for the same reason as [HARuntimeConfig].
//
// Both QoS fields are stated, and the second one is why this function exists
// rather than a literal at each site.
//
//   - QoS is [publisher.QoSAtMostOnce] — QoS 0 — which is what every release
//     of this bridge has published its whole state plane at and what
//     mqtt-smarthome 2.0 §4 asks status items to use. The library's zero
//     value means "unset" and resolves to QoS 1 under the raw encoding.
//   - PulseQoS is the one field in the package whose *default* is QoS 0
//     rather than QoS 1, so leaving it unset happens to resolve to the same
//     wire byte today. That coincidence is exactly why stating it is worth
//     the line: the two only differ once this bridge's state QoS is not 0, so
//     no single-configuration test would ever see the divergence. go-hamqtt
//     v0.34.0 says so out loud at construction —
//     `publisher.state.pulse_qos_unstated`, once per boot in every
//     operator's log — and this is that warning answered rather than
//     silenced.
//
// The encoding is mqtt-smarthome 2.0's status object, `{"val","ts","lc"}`
// with integer-millisecond timestamps, which every status item of every
// instance carries (ADR 0083: no plain opt-out). [publisher.StatePublisher.PublishStatus]
// deduplicates on `val`, so a value re-reported unchanged on every poll is
// one publish, not one per poll.
//
// CommandFilters is the one thing the library can check that this bridge
// could not: a state topic that fell inside this process's own `set`
// subscription would be echoed back into the command handler, and the filter
// is stated once ([CommandFilter]) and read by both the subscriber and the
// guard.
func HAStateConfig(name string, logger *slog.Logger) publisher.StateConfig {
	return publisher.StateConfig{
		QoS:            publisher.QoSAtMostOnce,
		PulseQoS:       publisher.QoSAtMostOnce,
		Encoding:       discovery.StatusObjectEncoding,
		CommandFilters: []string{CommandFilter(name), EVCCCommandFilter(name)},
		Logger:         logger,
	}
}

// Run starts the command router and drives the backend until ctx ends.
func (c *Coordinator) Run(ctx context.Context) error {
	c.runCtx = ctx
	c.running.Store(true)
	c.PublishOnline(ctx)

	if err := c.startCommands(ctx); err != nil {
		// A failed start leaves the router un-started and retriable (the
		// library rolls its subscriptions back), so without a retry every
		// `set` would be silently dropped until restart. Retry in the
		// background until it lands or the daemon stops.
		c.logger.Warn("coordinator.subscribe_failed", slog.String("filter", c.topics.CommandFilter()), slog.String("err", err.Error()))
		go c.retrySubscribe(ctx, "coordinator.subscribe", c.topics.CommandFilter(), c.startCommands)
	}
	defer func() {
		// Drain a write still in flight rather than abandoning it; bounded,
		// because a device that does not answer must not hold the shutdown.
		// The drain's bound is the router's StopDrain (commandStopDrain);
		// this context bounds the unsubscribes.
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commandStopDrain)
		defer cancel()
		_ = c.commands.Stop(stopCtx)
	}()

	// Home Assistant's own birth message. Discovery configs are retained, so an
	// HA restart is survived without this — but when a broker's retained store
	// is cleared, Home Assistant would have no entities after its next restart
	// until this daemon is restarted, and nothing in the logs would say so.
	//
	// WatchBirth replays the configs this runtime declared on the rising edge
	// of that message, off the read loop, which one blocking publish per config
	// must not hold up. Only with discovery enabled: there is nothing to replay
	// otherwise.
	if c.deps.HASS != nil {
		if err := c.watchBirth(ctx); err != nil {
			c.logger.Warn("coordinator.birth_subscribe_failed", slog.String("err", err.Error()))
			go c.retrySubscribe(ctx, "coordinator.birth_subscribe", c.deps.HARuntime.BirthTopic(), c.watchBirth)
		}
	}

	// The old layout's retained topics (ADR 0083, "The retained sweep"):
	// the bridge's own status topic now, every known device's tree now, and
	// a device first learned from a cloud report when it reports.
	go c.migrateBridge(ctx)
	if c.evcc != nil {
		go c.runEVCCFallback(ctx, c.deps.Cfg.EVCCBatteryModeTimeoutDuration())
	}
	for _, dev := range c.deps.Backend.Devices() {
		c.migrateDevice(ctx, dev.SN)
	}

	// The backend outlives ctx by what stopEVCC needs: the cloud backend writes
	// through the session it closes when it stops.
	bctx, stopBackend := context.WithCancel(context.WithoutCancel(ctx))
	defer stopBackend()
	defer context.AfterFunc(ctx, func() {
		defer stopBackend()
		c.stopEVCC(bctx)
	})()
	return c.deps.Backend.Run(bctx, func(r source.Reading) {
		c.onReading(ctx, r)
	})
}

// commandStopDrain bounds how long the shutdown keeps running the commands
// the router accepted before it discards the rest
// ([publisher.CommandConfig.StopDrain]).
const commandStopDrain = publisher.DefaultCommandStopDrain

// setSubscribeMaxBackoff caps the /set re-subscribe retry interval.
const setSubscribeMaxBackoff = 30 * time.Second

// retrySubscribe re-issues one subscription with capped backoff until it
// succeeds or ctx is cancelled. Once registered, go-mqtt replays it across
// all later reconnects.
//
// It takes the subscribe call rather than the filter because both of this
// daemon's subscriptions need it for the same reason and both go through the
// library: a failed initial subscribe is not replayed on a later reconnect,
// so without a retry the command plane would be silently dead — and the
// birth resync silently absent — until a restart.
func (c *Coordinator) retrySubscribe(ctx context.Context, event, filter string, subscribe func(context.Context) error) {
	backoff := time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if err := subscribe(ctx); err == nil {
			c.logger.Info(event+"_recovered", slog.String("filter", filter))
			return
		}
		backoff = min(backoff*2, setSubscribeMaxBackoff)
	}
}

// startCommands starts the command router: the `set` route and whatever the
// composition root registered beside it (the maintenance topics).
func (c *Coordinator) startCommands(ctx context.Context) error {
	return c.commands.Start(ctx)
}

// watchBirth registers the Home Assistant birth subscription.
func (c *Coordinator) watchBirth(ctx context.Context) error {
	return c.deps.HARuntime.WatchBirth(ctx)
}

// PublishOnline (re)announces the instance on a broker (re)connect. Wired to
// OnConnect.
//
// It writes `<name>/connected` at the current level — 1 until the backend
// reports its upstream usable, 2 while it is — then every known device's
// discovery documents and current `online`, and re-sends every cached status
// item unchanged, original `ts` included (spec §3.2: status is published
// again after every broker reconnect, so the retained state is complete even
// on a broker that came back without its store).
func (c *Coordinator) PublishOnline(ctx context.Context) {
	// The same reopening on the discovery plane, and it closes a window
	// whose only symptom is silence. publisher.Runtime memoises a superseded
	// per-entity config as cleared the moment Transport.Publish returns nil
	// — and this bridge publishes its discovery plane at QoS 0, where that
	// return means Write and Flush returned and says nothing about a broker.
	// The memo is per process; the success it records is per connection. So
	// a retraction written to a socket that is already going away is
	// recorded as done, the document that follows it fails and is correctly
	// withheld, and after the link comes back the retry skips every
	// memoised retraction and publishes the document into a tree that still
	// holds the old per-entity configs. Home Assistant answers that with one
	// `WARNING [mqtt.entity] Received a conflicting MQTT discovery message`
	// line and nothing else: no error on the wire, none in this log, and the
	// entities do not appear. Measured on this fleet at 22 of 29
	// (TestRetractionsAreReSentAfterAReconnect).
	//
	// Reset rather than a rebuilt Runtime, which is the shape the library
	// recommends, because Declared() is load-bearing here: sweepOrphans
	// subtracts it from what a window judged, and it is what keeps a second
	// device's documents, and this device's own while a report is transiently
	// shrunken, from being retracted as orphans. A rebuilt runtime starts with
	// that set empty. Reset clears exactly the per-connection half (the
	// superseded memo and the payload dedup gate) and keeps Declared and
	// Claimed, which are statements about the process rather than about a
	// connection.
	c.deps.HARuntime.Reset()

	if err := c.deps.HARuntime.AnnounceOnline(ctx); err != nil {
		c.logger.Warn("coordinator.online_failed", slog.String("err", err.Error()))
	}
	c.republishDiscovery(ctx)
	c.publishReachability(ctx)
	if _, err := c.deps.StatePlane.Republish(ctx); err != nil {
		c.logger.Warn("coordinator.republish_failed", slog.String("err", err.Error()))
	}
}

// republishDiscovery writes every known device's documents again on a broker
// (re)connect, from the device's latest report.
//
// The documents are retained, so a broker that kept its store needs none of
// this. One that did not — restarted without persistence, or its store
// cleared — comes back without them while Home Assistant, still running,
// keeps its entities and sends no birth message this daemon is guaranteed to
// see (its birth after its own reconnect races this daemon's resubscribe).
// Nothing was then wrong until Home Assistant's next restart, which found no
// document and left every entity of this bridge unavailable.
//
// It goes through hass.Discovery.Publish and therefore PublishBundle, never
// Runtime.Republish: the retractions of the superseded per-entity configs run
// first, again, on the new connection (Reset above forgot them), and only
// then is the document written — the ordering
// TestRetractionsAreReSentAfterAReconnect pins.
func (c *Coordinator) republishDiscovery(ctx context.Context) {
	if c.deps.HASS == nil {
		return
	}
	c.lastMu.Lock()
	snapshot := make([]lastReport, 0, len(c.last))
	for _, lr := range c.last {
		snapshot = append(snapshot, lr)
	}
	c.lastMu.Unlock()
	sort.Slice(snapshot, func(i, j int) bool { return snapshot[i].dev.SN < snapshot[j].dev.SN })

	c.deps.HASS.Reopen()
	for _, lr := range snapshot {
		points := process.Resolve(lr.report, c.deps.Catalog)
		points = append(points, c.switchPoints(lr.report)...)
		c.deps.HASS.Publish(ctx, lr.dev, lr.report, points)
	}
}

// publishReachability writes every device's current `online` before the
// state plane replays its cache.
//
// The cache holds the last value that reached the broker. A change during
// the outage — a device that stopped answering while the broker was gone —
// failed to publish and left the cache on the old value, so the replay alone
// would restore a stale `online` until the next change. Publishing the
// current value first updates the cache (only when it differs), and the
// replay then carries it.
func (c *Coordinator) publishReachability(ctx context.Context) {
	c.lastMu.Lock()
	sns := make([]string, 0, len(c.reach))
	for sn := range c.reach {
		sns = append(sns, sn)
	}
	sort.Strings(sns)
	current := make([]bool, len(sns))
	for i, sn := range sns {
		current[i] = c.reach[sn]
	}
	c.lastMu.Unlock()
	for i, sn := range sns {
		c.publishState(ctx, c.topics.Online(sn), current[i])
	}
}

// PublishOffline writes `<name>/connected` 0 on a graceful shutdown. The LWT
// only fires on an ungraceful disconnect (crash / network drop), so a clean
// stop must say it explicitly or the retained level stays at 1 or 2.
func (c *Coordinator) PublishOffline(ctx context.Context) {
	if err := c.deps.HARuntime.AnnounceOffline(ctx); err != nil {
		c.logger.Warn("coordinator.offline_failed", slog.String("err", err.Error()))
	}
}

// upstreamTimeout bounds one connected/online publish from a backend
// callback.
const upstreamTimeout = 5 * time.Second

// UpstreamUsable implements [source.Observer]: `<name>/connected` is 2 while
// the backend reaches what it bridges and 1 while it does not. The runtime
// publishes only a change, so a backend may report every poll.
func (c *Coordinator) UpstreamUsable(usable bool) {
	if c.deps.State != nil {
		c.deps.State.SetUpstream(usable)
	}
	level := discovery.ConnectedBroker
	if usable {
		level = discovery.ConnectedOperational
	}
	ctx, cancel := c.callbackContext()
	defer cancel()
	if _, err := c.deps.HARuntime.SetConnected(ctx, level); err != nil {
		c.logger.Warn("coordinator.connected_failed", slog.Int("level", level), slog.String("err", err.Error()))
	}
}

// DeviceReachable implements [source.Observer]: the unit's
// `<name>/status/<sn>/online` item, a boolean status object deduplicated on
// its value like every other.
func (c *Coordinator) DeviceReachable(dev source.Device, reachable bool) {
	c.lastMu.Lock()
	if c.reach == nil {
		c.reach = map[string]bool{}
	}
	c.reach[dev.SN] = reachable
	c.lastMu.Unlock()
	if c.deps.State != nil {
		c.deps.State.SetOnline(dev.SN, reachable)
	}
	ctx, cancel := c.callbackContext()
	defer cancel()
	c.publishState(ctx, c.topics.Online(dev.SN), reachable)
}

// callbackContext bounds a backend callback, under the daemon's lifetime once
// Run has started.
func (c *Coordinator) callbackContext() (context.Context, context.CancelFunc) {
	parent := c.runCtx
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, upstreamTimeout)
}

// onReading resolves a report and publishes every point (plus discovery).
func (c *Coordinator) onReading(ctx context.Context, r source.Reading) {
	c.snMu.Lock()
	if _, ok := c.bySN[r.Device.SN]; !ok {
		c.bySN[r.Device.SN] = r.Device // learn devices discovered at runtime (cloud)
	}
	c.snMu.Unlock()
	c.migrateDevice(ctx, r.Device.SN)
	c.publish(ctx, r.Device, r.Report)
}

// publish resolves a report (catalogued points + virtual switches) and emits
// each point's state plus, on first sight, the HA discovery configs.
//
// The report is brought within the limits of [process.Limiter] first, and only
// that one is kept: everything the coordinator derives from a report later —
// the documents on a reconnect, a device profile — is within them too.
func (c *Coordinator) publish(ctx context.Context, dev source.Device, report *model.Report) {
	report, reached := c.limiter.Limit(dev.SN, report, c.deps.Catalog)
	for _, e := range reached {
		c.logger.Warn("coordinator.report_limit",
			slog.String("sn", dev.SN), slog.String("what", e.What), slog.Int("limit", e.Limit),
			slog.String("hint", "the unit reports more than the bridge publishes; the rest is left out until the next restart"))
	}
	resolved := process.Resolve(report, c.deps.Catalog)
	points := slices.Concat(resolved, c.switchPoints(report))

	if c.deps.State != nil {
		c.deps.State.Update(dev, report, points, c.deps.Cfg.Language)
	}
	// The last report of every unit: the birth replay's input, and the
	// device profile's and a command report's readback.
	c.lastMu.Lock()
	if c.last == nil {
		c.last = map[string]lastReport{}
	}
	c.last[dev.SN] = lastReport{dev: dev, report: report}
	c.lastMu.Unlock()
	c.diag.notify(dev.SN, resolved)
	if c.deps.HASS != nil {
		published := c.deps.HASS.Publish(ctx, dev, report, points)
		// Clear any of our own retained discovery configs for this device
		// that we no longer publish, so they do not linger as unavailable
		// ghost entities in Home Assistant. Two kinds qualify since the
		// device-document migration: a document for a device that is gone,
		// and a per-entity config from a release before the migration whose
		// entity is no longer in the new document — PublishBundle retracts
		// the ones that are.
		c.reconcileOrphans(ctx, dev.SN, published)
	}
	written := 0
	for _, p := range points {
		if p.Unmapped {
			c.warnUnmapped(dev.SN, p)
		}
		if c.publishState(ctx, c.topics.StateTopic(dev.SN, p), p.Value) {
			written++
		}
	}
	switch {
	case c.deps.Cfg.EVCCEnable:
		c.publishEVCC(ctx, dev, report)
	case c.evcc != nil:
		c.evcc.mu.Lock()
		c.evccUnit(dev.SN) // a unit learned from the cloud reads its file here
		c.evcc.mu.Unlock()
	}
	// written is reported beside points because the gap between them is the
	// measurable effect of the dedup gate: this bridge polls every 15s and
	// re-reported nearly every value unchanged, so a steady-state device
	// should show written=0 and an operator should be able to see that.
	c.logger.Debug("coordinator.published",
		slog.String("sn", dev.SN), slog.Int("points", len(points)), slog.Int("written", written))
}

// maxUnmappedWarnings bounds the set of (device, key, value) triples
// [Coordinator.warnUnmapped] remembers, so a device reporting an endless
// stream of distinct junk values cannot grow it without limit.
const maxUnmappedWarnings = 256

// warnUnmapped logs, once per device, key and raw value, a value-mapped
// property whose value the catalog does not map. The item still carries the
// raw value and Home Assistant shows the entity as unknown; this line is what
// tells an operator which code to add to zendure.yaml.
func (c *Coordinator) warnUnmapped(sn string, p process.Point) {
	raw := fmt.Sprintf("%v", p.Value)
	key := sn + "\x00" + p.PackSN + "\x00" + p.Entry.Property + "\x00" + raw
	c.unmappedMu.Lock()
	if c.unmappedSeen == nil {
		c.unmappedSeen = map[string]struct{}{}
	}
	_, seen := c.unmappedSeen[key]
	if !seen && len(c.unmappedSeen) < maxUnmappedWarnings {
		c.unmappedSeen[key] = struct{}{}
	}
	c.unmappedMu.Unlock()
	if seen {
		return
	}
	c.logger.Warn("coordinator.unmapped_value",
		slog.String("sn", sn), slog.String("pack", p.PackSN),
		slog.String("property", p.Entry.Property), slog.String("raw", raw),
		slog.String("hint", "the catalog's value_map has no entry for this value; Home Assistant shows the entity as unknown"))
}

// publishState writes one status item through the state plane and reports
// whether it actually reached the broker.
//
// The value becomes the status object's `val` as it is: a float64 scaled to
// display units is a JSON number, an enum token a string, a switch state a
// boolean. [publisher.StatePublisher.PublishStatus] compares `val` only, so
// an unchanged value is not written again, whatever its observation time.
//
// No value — nil, or the empty string a device can report — is routed to
// Evict, the empty retained payload that clears the item, which is what this
// bridge has always done with an empty value. Evict also drops the topic from
// the dedup index so the next real value starts a new `lc`.
func (c *Coordinator) publishState(ctx context.Context, topic string, value any) bool {
	if value == nil || value == "" {
		if err := c.deps.StatePlane.Evict(ctx, topic); err != nil {
			c.logger.Warn("coordinator.state_evict_failed",
				slog.String("topic", topic), slog.String("err", err.Error()))
			return false
		}
		return true
	}
	written, err := c.deps.StatePlane.PublishStatus(ctx, topic, publisher.Observation{Value: value})
	if err != nil {
		c.logger.Warn("coordinator.publish_failed",
			slog.String("topic", topic), slog.String("err", err.Error()))
		return false
	}
	return written
}

// reconcileCollectWindow is how long the orphan reconcile collects retained
// discovery configs after subscribing; the broker delivers them right after.
const reconcileCollectWindow = 2 * time.Second

// reconcileOrphans clears this daemon's retained discovery configs for one
// device that are no longer in the just-published set — entities removed,
// renamed or re-platformed across versions — so they do not linger as
// unavailable entities in Home Assistant.
//
// It runs only when the device's config-topic set changed (configs are
// retained, so an unchanged poll need not reconcile), runs asynchronously, and
// is gated per device: a re-entrant reconcile for the same serial is skipped.
// The snapshot spans the whole discovery prefix because the serial is not its
// own MQTT level; ownership and device scoping are enforced in code, twice —
// on the topic by [hass.OwnsDeviceConfigTopic] and on the payload by
// [hass.Discovery.IsOwnConfig] — so other integrations' and other devices'
// configs are never touched.
func (c *Coordinator) reconcileOrphans(ctx context.Context, sn string, published map[string]bool) {
	if c.deps.HASS == nil {
		return
	}
	sig := discoverySignature(published)
	c.discMu.Lock()
	changed := c.lastDiscSig[sn] != sig
	c.lastDiscSig[sn] = sig
	c.discMu.Unlock()
	if !changed {
		return
	}
	if _, busy := c.reconciling.LoadOrStore(sn, struct{}{}); busy {
		return // a reconcile for this device is already in flight
	}

	// The reconcile outlives this publish call (it collects for a few seconds),
	// so detach from the caller's cancellation/deadline — a re-read's short-lived
	// context must not abort it — while keeping the request's values. The
	// daemon-lifetime runCtx still bounds it (the guard below, and the sweep's
	// own window).
	bgCtx := context.WithoutCancel(ctx)
	// The daemon-lifetime context is read here and handed to the goroutine
	// rather than read inside it: runCtx is written once, by Run, before the
	// backend that calls this exists, so a synchronous read is safe while a
	// concurrent one is a race waiting for someone to reassign it.
	runCtx := c.runCtx
	go func() {
		defer c.reconciling.Delete(sn)
		if runCtx.Err() != nil {
			return
		}
		c.sweepOrphans(bgCtx, sn, published)
	}()
}

// sweepOrphans runs one report-only snapshot of the discovery tree for a
// single device and retracts whatever it owns and no longer publishes.
//
// Report-only, and then retracted by this caller, deliberately. The library's
// retracting pass judges a topic on [publisher.SweepRequest.Owns] alone, which
// sees the parsed topic and nothing else — and this daemon's ownership rule is
// the stronger one: the retained *payload* must carry a unique_id in this
// bridge's namespace and a state topic under its MQTT root. A pass that
// retracted on the topic namespace alone would widen what this daemon is
// willing to delete from a shared discovery tree.
//
// What the library does own here is everything that was hard: one snapshot
// window at a time per runtime (two windows on one filter leave the second
// handler installed over the first and the first teardown unsubscribes for
// both, after which both report nothing), the parsing of all three config
// topic forms, and the claim check that keeps a config still inside its own
// publish call from being judged an orphan.
//
// [publisher.Runtime.Retract] also gives the Forget behaviour for free on the
// runtime's side: a retracted topic leaves the declared set, so a wrongly
// swept entity — a transiently shrunken report — is published again on the
// next report rather than staying deleted for the process lifetime. The
// matching half of internal/hass's own sent-set is still cleared by hand.
func (c *Coordinator) sweepOrphans(ctx context.Context, sn string, published map[string]bool) {
	prefix := c.deps.HARuntime.Prefix()
	var (
		mu    sync.Mutex
		owned []string
	)
	_, err := c.deps.HARuntime.Sweep(ctx, publisher.SweepRequest{
		ReportOnly: true,
		Window:     reconcileCollectWindow,
		Owns: func(t publisher.ConfigTopic) bool {
			return hass.OwnsDeviceConfigTopic(c.identity, sn, t)
		},
		Inspect: func(t publisher.ConfigTopic, body []byte) {
			// Called on the transport's read loop: cheap, and it publishes
			// nothing. The retraction happens after Sweep returns.
			if !c.deps.HASS.IsOwnConfig(body) {
				return // another writer's config in the same namespace
			}
			// Rendered back exactly as it was read, by the library
			// (ConfigTopic.Topic, go-hamqtt v0.42.0) rather than rebuilt
			// from the fields or by string concatenation: every form comes
			// back as the topic the broker retains. For the two forms this
			// daemon owns it is the topic BundleConfigTopic and
			// LegacyTopicByUniqueID render, the latter the function
			// PublishBundle retracts with.
			topic := t.Topic(prefix)
			if topic == "" {
				return
			}
			mu.Lock()
			owned = append(owned, topic)
			mu.Unlock()
		},
	})
	if err != nil {
		c.logger.Warn("coordinator.reconcile_sweep_failed",
			slog.String("sn", sn), slog.String("err", err.Error()))
		return
	}

	// Two claim sets, and both are needed. published is what this device's
	// current report minted, which is the question an orphan actually
	// answers. declared is what the runtime has written for the whole
	// process — a second device's configs, and this device's own while a
	// report is transiently shrunken — and subtracting it is the safety net
	// the library's own retracting pass applies and a report-only pass does
	// not: Owned lists every topic the window judged, claimed or not.
	claimed := make(map[string]bool, len(published))
	for topic := range published {
		claimed[topic] = true
	}
	for _, topic := range c.deps.HARuntime.Declared() {
		claimed[topic] = true
	}
	mu.Lock()
	orphans := make([]string, 0, len(owned))
	for _, topic := range owned {
		if !claimed[topic] {
			orphans = append(orphans, topic)
		}
	}
	mu.Unlock()
	if len(orphans) == 0 {
		return
	}

	if err := c.deps.HARuntime.Retract(ctx, orphans...); err != nil {
		c.logger.Warn("coordinator.reconcile_clear_failed",
			slog.String("sn", sn), slog.String("err", err.Error()))
	}
	// Invalidate the cleared configs in discovery so a still-live entity
	// wrongly cleared by a transiently shrunken report is republished on the
	// next report instead of staying deleted until restart. Unconditional,
	// including after a partial failure: republishing a config the broker
	// still holds costs one deduped write, while leaving it forgotten by
	// neither side costs the entity.
	c.deps.HASS.Forget(orphans)
	c.logger.Info("coordinator.discovery_orphans_cleared",
		slog.String("sn", sn), slog.Int("count", len(orphans)))
}

// discoverySignature is a stable fingerprint of a device's published config
// topic set, so a reconcile runs only when the set actually changes.
func discoverySignature(published map[string]bool) string {
	topics := make([]string, 0, len(published))
	for t := range published {
		topics = append(topics, t)
	}
	sort.Strings(topics)
	return strings.Join(topics, "\n")
}

// reReadDelay gives the device a moment to apply a write before the
// confirmation read.
const reReadDelay = 750 * time.Millisecond

// reReadSoon schedules a fresh read + republish shortly after a write so HA
// reflects the change immediately instead of waiting for the next poll. It
// runs in the background to keep the command handler responsive, and is
// best-effort: backends without a one-shot read (cloud) or a transient
// device error fall back to the periodic poll.
func (c *Coordinator) reReadSoon(dev source.Device) {
	go func() {
		timer := time.NewTimer(reReadDelay)
		defer timer.Stop()
		select {
		case <-c.runCtx.Done():
			return
		case <-timer.C:
		}
		ctx, cancel := context.WithTimeout(c.runCtx, 15*time.Second)
		defer cancel()
		report, err := c.deps.Backend.Read(ctx, dev)
		if err != nil || report == nil {
			c.logger.Debug("coordinator.reread_skipped", slog.String("sn", dev.SN))
			return
		}
		c.publish(ctx, dev, report)
	}()
}

// setTimeout bounds one backend write.
const setTimeout = 15 * time.Second

// handleSet routes one `set` item to a backend write. Route:
// `<name>/set/<sn>/<group>/<topic>`, so the wildcards are the serial, the
// group and the topic leaf.
//
// It runs on a command-router worker, never on the transport's read loop, so
// the write is made here rather than on a goroutine of its own. A rejected or
// failed request is logged at warn with its topic and payload (spec §3.3);
// a successful one is not echoed — the status follows from the re-read.
func (c *Coordinator) handleSet(ctx context.Context, cmd publisher.Command, v publisher.SetValue) {
	if len(cmd.Wildcards) != 3 {
		return
	}
	sn, leaf := cmd.Wildcards[0], cmd.Wildcards[2]
	if err := c.applySet(ctx, sn, leaf, v, cmd.Topic); err != nil {
		c.rejectSet(ctx, sn, cmd.Topic, string(cmd.Payload), err)
	}
}

// applySet writes one catalog property or virtual switch of the device sn —
// the one write path of a `set` item, whether it arrived over MQTT
// ([Coordinator.handleSet]) or from the web UI ([Coordinator.Write]). origin
// names the request in the success log line.
func (c *Coordinator) applySet(ctx context.Context, sn, leaf string, v publisher.SetValue, origin string) error {
	c.snMu.RLock()
	dev, ok := c.bySN[sn]
	c.snMu.RUnlock()
	if !ok {
		return &setError{event: "coordinator.set_unknown_device", kind: state.ErrUnknownDevice, attrs: []slog.Attr{slog.String("sn", sn)}}
	}

	props, ok := c.switchProps(leaf, v)
	if !ok {
		entry, known := c.deps.Catalog.ByTopic(leaf)
		if !known || !entry.Writable {
			return &setError{event: "coordinator.set_not_writable", kind: state.ErrNotWritable}
		}
		value, valid := decodeSet(entry, v)
		if !valid {
			return &setError{event: "coordinator.set_rejected", kind: state.ErrInvalidValue, attrs: []slog.Attr{slog.String("property", entry.Property)}}
		}
		props = map[string]any{entry.Property: value}
	} else if props == nil {
		return &setError{event: "coordinator.set_rejected", kind: state.ErrInvalidValue, attrs: []slog.Attr{slog.String("switch", leaf)}}
	}

	// Bounded, and cut short when the daemon stops: the router's handler
	// context outlives Run.
	wctx, cancel := context.WithTimeout(ctx, setTimeout)
	defer cancel()
	defer context.AfterFunc(c.runCtx, cancel)() //nolint:contextcheck // cancels the write on shutdown; it derives no context
	if err := c.deps.Backend.Write(wctx, dev, props); err != nil {
		return &setError{event: "coordinator.write_failed", err: err, attrs: []slog.Attr{slog.String("sn", sn), slog.String("err", err.Error())}}
	}
	c.logger.Info("coordinator.write", slog.String("sn", sn), slog.String("topic", origin))
	c.reReadSoon(dev) //nolint:contextcheck // the re-read outlives this request; it is bounded by the daemon's lifetime
	return nil
}

// setError is a refused or failed `set`: the log event it has always been
// reported under, the attributes that go with it, and its class for the web
// UI's status code.
type setError struct {
	event string
	attrs []slog.Attr
	// kind is one of the state.Err* classes, nil for a failed write.
	kind error
	// err is the backend's failure, nil for a refusal.
	err error
}

func (e *setError) Error() string {
	switch {
	case e.err != nil:
		return e.err.Error()
	case e.kind != nil:
		return e.kind.Error()
	}
	return e.event
}

func (e *setError) Unwrap() []error {
	var out []error
	if e.kind != nil {
		out = append(out, e.kind)
	}
	if e.err != nil {
		out = append(out, e.err)
	}
	return out
}

// rejectSet logs a refused or failed `set` at warn with what was asked
// (spec §3.3), and records it in the web UI's problem log.
func (c *Coordinator) rejectSet(ctx context.Context, sn, topic, payload string, err error) {
	event := "coordinator.write_failed"
	attrs := []slog.Attr{slog.String("topic", topic), slog.String("payload", payload)}
	var se *setError
	if errors.As(err, &se) {
		event = se.event
		attrs = append(attrs, se.attrs...)
	} else {
		attrs = append(attrs, slog.String("err", err.Error()))
	}
	// The unit's serial names the line's subject, so the command report
	// finds it.
	if !slices.ContainsFunc(attrs, func(a slog.Attr) bool { return a.Key == "sn" }) {
		attrs = append(attrs, slog.String("sn", sn))
	}
	// After the log line, so the report's log holds it.
	defer c.reportCommand(sn, topic, payload, event, err)
	c.logger.LogAttrs(ctx, slog.LevelWarn, event, attrs...)
	if c.deps.State != nil {
		c.deps.State.AddProblem(state.Problem{
			SN: sn, Event: event, Detail: topic + " = " + payload + ": " + err.Error(),
		})
	}
}

// switchPoints builds synthetic switch points so the virtual switches flow
// through the same publish + HA-discovery path as catalogued points.
func (c *Coordinator) switchPoints(report *model.Report) []process.Point {
	if len(c.switches) == 0 {
		return nil
	}
	pts := make([]process.Point, 0, len(c.switches))
	for i := range c.switches {
		sw := c.switches[i]
		entry := catalog.Entry{
			Property: sw.Topic, Topic: sw.Topic, Group: "config",
			Platform: "switch", Writable: true, Name: sw.Name, NameDE: sw.NameDE,
		}
		pts = append(pts, process.Point{
			Group: "config", Topic: sw.Topic, Value: sw.State(report), Entry: &entry,
		})
	}
	return pts
}

// switchProps resolves a virtual switch's `set`: ok reports whether leaf names
// a switch at all, and props is the property set to write — nil when the
// payload is not a boolean (§5.3: true/false, 1/0, on/off, yes/no).
func (c *Coordinator) switchProps(leaf string, v publisher.SetValue) (props map[string]any, ok bool) {
	for i := range c.switches {
		sw := c.switches[i]
		if sw.Topic != leaf {
			continue
		}
		on, err := v.Bool()
		if err != nil {
			return nil, true
		}
		return sw.WriteProps(on), true
	}
	return nil, false
}

// decodeSet turns a normalised `set` value into the value the device expects.
//
// An enum entry takes its token in any case, either language's label
// ([publisher.SetValue.Enum] over [harender.Enum]) or one of its raw codes,
// and writes that code. A value the catalog's map does not carry is rejected.
// Anything else goes through [decodeCommand]. A structured payload names no
// value this bridge could write.
func decodeSet(entry catalog.Entry, v publisher.SetValue) (any, bool) {
	if v.Structured() {
		return nil, false
	}
	if enum := harender.Enum(entry); enum != nil {
		token, err := v.Enum(enum, true)
		if err != nil {
			var known bool
			if token, known = tokenOfCode(entry, v); !known {
				return nil, false
			}
		}
		code, _ := entry.CodeForToken(token)
		if i, err := strconv.Atoi(code); err == nil {
			return i, true
		}
		return code, true
	}
	return decodeCommand(entry, v.Text)
}

// tokenOfCode reads a `set` value as a raw code of entry's value map: the
// code itself, or a number equal to it ("2.0" for "2").
func tokenOfCode(entry catalog.Entry, v publisher.SetValue) (string, bool) {
	if token, ok := entry.Token(v.Text); ok {
		return token, true
	}
	f, err := v.Number(math.MinInt32, math.MaxInt32, 0)
	if err != nil || f != math.Trunc(f) {
		return "", false
	}
	return entry.Token(strconv.Itoa(int(f)))
}

// decodeCommand turns a plain `set` value into the value the device expects,
// returning ok=false when it must be rejected. A numeric value is clamped to
// the catalog's advertised min/max (HA enforces those only in its own UI, not
// for other publishers), then converted to the device's raw units by
// inverting the read scaling (read is (raw-offset)/scale, so write is
// value*scale+offset) and rounded to an integer — Zendure properties are
// integer-valued. A number is a finite decimal ([publisher.SetValue.Number]);
// anything else is rejected, except text for an entry that declares nothing
// numeric ([isNumeric]).
func decodeCommand(entry catalog.Entry, payload string) (any, bool) {
	payload = strings.TrimSpace(payload)
	// Bounds are expressed in display units, so clamp before un-scaling.
	low, high := math.Inf(-1), math.Inf(1)
	if entry.Min != nil {
		low = *entry.Min
	}
	if entry.Max != nil {
		high = *entry.Max
	}
	f, err := publisher.SetValue{Text: payload}.Number(low, high, 0)
	if err != nil {
		// NaN, infinity and an overflowing number are no text either.
		x, perr := strconv.ParseFloat(payload, 64)
		if isNumeric(entry) || errors.Is(perr, strconv.ErrRange) || (perr == nil && (math.IsNaN(x) || math.IsInf(x, 0))) {
			return nil, false
		}
		return payload, true
	}
	if entry.Scale != 0 {
		f *= entry.Scale
	}
	f += entry.Offset
	if f < math.MinInt64 || f >= math.MaxInt64 {
		return nil, false
	}
	return int(math.Round(f)), true
}

// isNumeric reports whether the catalog declares entry as a number: by its
// platform, or by bounds or a scaling that only a number can have.
func isNumeric(entry catalog.Entry) bool {
	return entry.Platform == "number" || entry.Min != nil || entry.Max != nil || entry.Step != nil ||
		entry.Scale != 0 || entry.Offset != 0
}
