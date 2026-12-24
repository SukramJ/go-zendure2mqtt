// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package config_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/SukramJ/go-zendure2mqtt/internal/config"
)

// fakeEnv is a hermetic [config.Env] for tests.
type fakeEnv struct{ vals map[string]string }

func (f fakeEnv) LookupEnv(k string) (string, bool) { v, ok := f.vals[k]; return v, ok }

func (f fakeEnv) Environ() []string {
	out := make([]string, 0, len(f.vals))
	for k, v := range f.vals {
		out = append(out, k+"="+v)
	}
	return out
}

func TestLoadDefaultsAndEnvOverride(t *testing.T) {
	env := fakeEnv{vals: map[string]string{
		"ZENDURE_MQTT_SERVER": "broker.local",
		"ZENDURE_DEBUG":       "true",
	}}
	cfg, err := config.Load(strings.NewReader("CONNECTION: local\nLANGUAGE: de\n"), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MQTTServer != "broker.local" {
		t.Errorf("MQTTServer = %q, want broker.local (env override)", cfg.MQTTServer)
	}
	if !cfg.Debug {
		t.Errorf("Debug = false, want true (env override coercion)")
	}
	if cfg.MQTTPort != config.DefaultMQTTPort {
		t.Errorf("MQTTPort = %d, want default %d", cfg.MQTTPort, config.DefaultMQTTPort)
	}
	if cfg.Refresh != config.DefaultRefresh {
		t.Errorf("Refresh = %d, want default %d", cfg.Refresh, config.DefaultRefresh)
	}
	if cfg.MQTTTopic != config.TopicRoot {
		t.Errorf("MQTTTopic = %q, want default %q", cfg.MQTTTopic, config.TopicRoot)
	}
	if cfg.Language != "de" {
		t.Errorf("Language = %q, want de", cfg.Language)
	}
}

func TestValidateRequiresMQTTServer(t *testing.T) {
	_, err := config.Load(strings.NewReader("CONNECTION: local\n"), fakeEnv{})
	if _, ok := errors.AsType[*config.ValidationError](err); !ok {
		t.Fatalf("expected *ValidationError, got %v", err)
	}
}

func TestValidateRejectsUnknownConnection(t *testing.T) {
	_, err := config.Load(strings.NewReader("CONNECTION: satellite\nMQTT_SERVER: x\n"), fakeEnv{})
	if err == nil {
		t.Fatal("expected validation error for unknown CONNECTION")
	}
}

// TestEnvCoercionPreservesStringCredentials guards against type-blind coercion
// rewriting numeric-looking passwords (0123456 → 123456, 1e5 → 100000).
func TestEnvCoercionPreservesStringCredentials(t *testing.T) {
	env := fakeEnv{vals: map[string]string{
		"ZENDURE_MQTT_SERVER":   "b",
		"ZENDURE_MQTT_PASSWORD": "0123456",
		"ZENDURE_WEB_PASSWORD":  "1e5",
	}}
	cfg, err := config.Load(strings.NewReader("CONNECTION: local\n"), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MQTTPassword != "0123456" {
		t.Errorf("MQTTPassword = %q, want 0123456 (not numerically coerced)", cfg.MQTTPassword)
	}
	if cfg.WebPassword != "1e5" {
		t.Errorf("WebPassword = %q, want 1e5 (not float-coerced)", cfg.WebPassword)
	}
}

// TestExplicitZeroActiveValueRejected ensures an explicit 0 W limit is a
// validation error rather than being silently rewritten to the 1200 default.
func TestExplicitZeroActiveValueRejected(t *testing.T) {
	env := fakeEnv{vals: map[string]string{"ZENDURE_MQTT_SERVER": "b"}}
	_, err := config.Load(strings.NewReader("CONNECTION: local\nCHARGE_ACTIVE_VALUE: 0\n"), env)
	if err == nil {
		t.Fatal("expected validation error for CHARGE_ACTIVE_VALUE: 0")
	}

	// Omitting the key must still take the default.
	cfg, err := config.Load(strings.NewReader("CONNECTION: local\n"), env)
	if err != nil {
		t.Fatalf("Load with default: %v", err)
	}
	if cfg.ChargeActiveW() != config.DefaultChargeActiveValue {
		t.Errorf("ChargeActiveW() = %d, want default %d", cfg.ChargeActiveW(), config.DefaultChargeActiveValue)
	}
}

// TestIdentityRootIsPinnedToThePre010Root pins openccu-loom ADR 0083's guard
// for this bridge: 0.10.0 changed the default topic name to "zendure", and the
// Home Assistant identities must not follow it. Unset, the identity root is
// the old default "zendure2mqtt"; configured, it is the configured value, as
// it always was.
func TestIdentityRootIsPinnedToThePre010Root(t *testing.T) {
	env := fakeEnv{vals: map[string]string{"ZENDURE_MQTT_SERVER": "b"}}

	cfg, err := config.Load(strings.NewReader("CONNECTION: local\n"), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MQTTTopic != "zendure" {
		t.Errorf("default name = %q, want zendure", cfg.MQTTTopic)
	}
	if got := cfg.IdentityRoot(); got != "zendure2mqtt" {
		t.Errorf("unset IdentityRoot = %q, want zendure2mqtt", got)
	}

	for _, name := range []string{"zendure2mqtt", "zendure", "garage"} {
		cfg, err := config.Load(strings.NewReader("MQTT_TOPIC: "+name+"\n"), env)
		if err != nil {
			t.Fatalf("Load(%s): %v", name, err)
		}
		if cfg.MQTTTopic != name || cfg.IdentityRoot() != name {
			t.Errorf("configured %q: name %q identity %q, want both %q", name, cfg.MQTTTopic, cfg.IdentityRoot(), name)
		}
	}

	// The env override counts as configured.
	env.vals["ZENDURE_MQTT_TOPIC"] = "keller"
	cfg, err = config.Load(strings.NewReader(""), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.IdentityRoot() != "keller" {
		t.Errorf("env-configured IdentityRoot = %q, want keller", cfg.IdentityRoot())
	}
}

func TestMQTTTopicRefusesWildcards(t *testing.T) {
	env := fakeEnv{vals: map[string]string{"ZENDURE_MQTT_SERVER": "b"}}
	for _, name := range []string{"zen+dure", "zen#", "$SYS", "a//b"} {
		if _, err := config.Load(strings.NewReader("MQTT_TOPIC: \""+name+"\"\n"), env); err == nil {
			t.Errorf("MQTT_TOPIC %q accepted", name)
		}
	}
	// A multi-level name is kept, as it always was.
	if _, err := config.Load(strings.NewReader("MQTT_TOPIC: home/zendure\n"), env); err != nil {
		t.Errorf("MQTT_TOPIC home/zendure refused: %v", err)
	}
}

func TestMaintenanceDefaultsAndOverrides(t *testing.T) {
	env := fakeEnv{vals: map[string]string{"ZENDURE_MQTT_SERVER": "b"}}
	cfg, err := config.Load(strings.NewReader(""), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.MaintenanceEnabled() || cfg.StatsIntervalSeconds() != config.DefaultMQTTStatsInterval {
		t.Errorf("defaults: maintenance %v interval %d, want true %d",
			cfg.MaintenanceEnabled(), cfg.StatsIntervalSeconds(), config.DefaultMQTTStatsInterval)
	}

	cfg, err = config.Load(strings.NewReader("MQTT_MAINTENANCE: false\nMQTT_STATS_INTERVAL: 0\n"), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MaintenanceEnabled() || cfg.StatsIntervalSeconds() != 0 {
		t.Errorf("file: maintenance %v interval %d, want false 0 (an explicit 0 is off, not the default)",
			cfg.MaintenanceEnabled(), cfg.StatsIntervalSeconds())
	}

	env.vals["ZENDURE_MQTT_MAINTENANCE"] = "false"
	env.vals["ZENDURE_MQTT_STATS_INTERVAL"] = "300"
	cfg, err = config.Load(strings.NewReader(""), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MaintenanceEnabled() || cfg.StatsIntervalSeconds() != 300 {
		t.Errorf("env: maintenance %v interval %d, want false 300", cfg.MaintenanceEnabled(), cfg.StatsIntervalSeconds())
	}

	if _, err := config.Load(strings.NewReader("MQTT_STATS_INTERVAL: -5\n"), fakeEnv{vals: map[string]string{"ZENDURE_MQTT_SERVER": "b"}}); err == nil {
		t.Error("a negative MQTT_STATS_INTERVAL was accepted")
	}
}

// The evcc keys: off by default, overridable per env like every scalar, and a
// negative fallback timeout refused.
func TestEVCCKeys(t *testing.T) {
	env := fakeEnv{vals: map[string]string{"ZENDURE_MQTT_SERVER": "b"}}
	cfg, err := config.Load(strings.NewReader("CONNECTION: local\n"), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.EVCCEnable || cfg.EVCCBatteryModeTimeoutDuration() != 0 {
		t.Errorf("evcc defaults: enable %v, timeout %v; want off", cfg.EVCCEnable, cfg.EVCCBatteryModeTimeoutDuration())
	}

	env.vals["ZENDURE_EVCC_ENABLE"] = "true"
	env.vals["ZENDURE_EVCC_BATTERYMODE_TIMEOUT"] = "120"
	cfg, err = config.Load(strings.NewReader("CONNECTION: local\n"), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.EVCCEnable || cfg.EVCCBatteryModeTimeoutDuration().Seconds() != 120 {
		t.Errorf("evcc env: enable %v, timeout %v", cfg.EVCCEnable, cfg.EVCCBatteryModeTimeoutDuration())
	}

	delete(env.vals, "ZENDURE_EVCC_BATTERYMODE_TIMEOUT")
	if _, err := config.Load(strings.NewReader("CONNECTION: local\nEVCC_BATTERYMODE_TIMEOUT: -1\n"), env); err == nil {
		t.Fatal("a negative EVCC_BATTERYMODE_TIMEOUT was accepted")
	}
}

// HASS_BIRTH_TOPIC is optional: unset it is empty (go-hamqtt's default,
// homeassistant/status, applies), set it is the trimmed value, and a
// value that is not an MQTT topic name is refused naming the key.
func TestHASSBirthTopic(t *testing.T) {
	const base = "CONNECTION: local\nMQTT_SERVER: broker\n"
	load := func(yaml string, env map[string]string) (*config.Config, error) {
		return config.Load(strings.NewReader(yaml), fakeEnv{vals: env})
	}
	cfg, err := load(base, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HASSBirthTopic != "" {
		t.Errorf("unset: HASS_BIRTH_TOPIC = %q, want empty", cfg.HASSBirthTopic)
	}
	cfg, err = load(base+"HASS_BIRTH_TOPIC: \" ha/birth \"\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HASSBirthTopic != "ha/birth" {
		t.Errorf("set: HASS_BIRTH_TOPIC = %q, want ha/birth", cfg.HASSBirthTopic)
	}
	cfg, err = load(base, map[string]string{"ZENDURE_HASS_BIRTH_TOPIC": "ha/birth"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HASSBirthTopic != "ha/birth" {
		t.Errorf("env: HASS_BIRTH_TOPIC = %q, want ha/birth", cfg.HASSBirthTopic)
	}
	for _, bad := range []string{"ha/#", "ha/+/status", "ha/\x00"} {
		_, err := load(base, map[string]string{"ZENDURE_HASS_BIRTH_TOPIC": bad})
		if err == nil || !strings.Contains(err.Error(), "HASS_BIRTH_TOPIC") {
			t.Errorf("HASS_BIRTH_TOPIC %q: err = %v, want a refusal naming the key", bad, err)
		}
	}
}

// TestKeysAreMatchedInAnyCase: yaml.v3 compares a key with the field's tag
// exactly, so without help a key in another case has no effect and nobody is
// told.
func TestKeysAreMatchedInAnyCase(t *testing.T) {
	env := fakeEnv{vals: map[string]string{"ZENDURE_web_enable": "true"}}
	cfg, err := config.Load(strings.NewReader(`
mqtt_server: broker.local
Refresh: 42
charge_active_value: 800
local_devices:
  - sn: SN1
    Host: 192.0.2.10
    device_name: Balkon
`), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MQTTServer != "broker.local" || cfg.Refresh != 42 || cfg.ChargeActiveW() != 800 {
		t.Errorf("server %q, refresh %d, charge %d; want broker.local, 42, 800",
			cfg.MQTTServer, cfg.Refresh, cfg.ChargeActiveW())
	}
	if !cfg.WebEnable {
		t.Error("ZENDURE_web_enable had no effect")
	}
	want := config.LocalDevice{SN: "SN1", Host: "192.0.2.10", DeviceName: "Balkon"}
	if len(cfg.LocalDevices) != 1 || cfg.LocalDevices[0] != want {
		t.Errorf("devices = %+v, want %+v", cfg.LocalDevices, want)
	}
}

// TestKeyGivenTwiceIsRefused: which of the two spellings the operator means is
// not knowable.
func TestKeyGivenTwiceIsRefused(t *testing.T) {
	_, err := config.Load(strings.NewReader(`
MQTT_SERVER: a
mqtt_server: b
LOCAL_DEVICES:
  - SN: SN1
    HOST: 192.0.2.10
    host: 192.0.2.11
`), fakeEnv{})
	verr, ok := errors.AsType[*config.ValidationError](err)
	if !ok {
		t.Fatalf("expected *ValidationError, got %v", err)
	}
	want := []string{
		"LOCAL_DEVICES[0].HOST is set more than once (keys differ only in case)",
		"MQTT_SERVER is set more than once (keys differ only in case)",
	}
	if !slices.Equal(verr.Issues, want) {
		t.Errorf("issues = %q, want %q", verr.Issues, want)
	}
}
