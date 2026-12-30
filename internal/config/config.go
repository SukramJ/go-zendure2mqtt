// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

// Package config holds the daemon's runtime settings.
//
// Values flow: YAML file → env overrides (ZENDURE_* prefix) → defaults →
// validation. The result is a single typed [Config] the rest of the
// daemon reads from.
//
// YAML keys are unprefixed (e.g. MQTT_SERVER, CONNECTION); the matching
// environment override prepends ZENDURE_ (ZENDURE_MQTT_SERVER). Keeping
// the YAML keys prefix-free avoids the awkward ZENDURE_ZENDURE_* doubling
// an in-YAML prefix would create.
package config

import (
	"net"
	"strconv"
	"time"
)

// Daemon-wide constants.
const (
	// MQTTClientID is the client id the bridge connects to the broker with.
	MQTTClientID = "zendure2mqtt"
	// TopicRoot is the default instance name, the first level of every topic
	// (overridable via MQTT_TOPIC). mqtt-smarthome 2.0 §3 asks for a short
	// adapter word, openccu-loom ADR 0083 names it.
	TopicRoot = "zendure"
	// LegacyTopicRoot is the default topic root of every release before
	// 0.10.0. It is still the Home Assistant identity root of an instance that
	// leaves MQTT_TOPIC unset — see [Config.IdentityRoot] — and the root the
	// migration sweep clears the old layout under.
	LegacyTopicRoot = "zendure2mqtt"
	// EnvPrefix is the environment-variable override prefix.
	EnvPrefix = "ZENDURE_"
	// AppDirName is the per-user config directory name under XDG.
	AppDirName = "zendure2mqtt"
	// ConfigFile is the default config file name searched by [Locate].
	ConfigFile = "config.yaml"

	// ConnectionLocal selects the local HTTP transport (zenSDK).
	ConnectionLocal = "local"
	// ConnectionCloud selects the Zendure cloud (REST login + cloud MQTT).
	ConnectionCloud = "cloud"
)

// LocalDevice is one statically configured local device.
type LocalDevice struct {
	SN   string `yaml:"SN"`
	Host string `yaml:"HOST"`
	// DeviceName is an optional human-friendly device name. When set it
	// replaces the serial number in the HA device name and (via slugify)
	// seeds the entity_ids, so entities read "<DeviceName> …" instead of
	// "Zendure <SN> …".
	DeviceName string `yaml:"DEVICE_NAME"`
	Model      string `yaml:"MODEL"`
}

// Config is the validated daemon configuration. Fields are flat to match
// the YAML keys 1:1.
type Config struct {
	// --- Transport selection ---
	// Connection picks the backend: "local" (HTTP polling of devices on the
	// LAN) or "cloud" (Zendure cloud login + cloud MQTT stream).
	Connection string `yaml:"CONNECTION"`

	// --- Local transport ---
	// Refresh is the local HTTP poll interval in seconds.
	Refresh int `yaml:"REFRESH"`
	// LocalDevices lists the devices to poll (SN + HOST). YAML-only — the
	// env-override path handles scalars, not lists.
	LocalDevices []LocalDevice `yaml:"LOCAL_DEVICES"`

	// --- Cloud transport ---
	// CloudAppToken is the base64 "app token" from the Zendure app. It
	// decodes to "<api_url>.<appKey>" and is required for cloud access; the
	// daemon still starts without it (and stays idle) so a fresh install
	// does not crash-loop.
	CloudAppToken string `yaml:"CLOUD_APP_TOKEN"`
	// CloudTLSVerify enforces standard TLS certificate verification for the
	// cloud broker. It defaults to false because the check failed when it was
	// measured (from Linux, 2026-12-30): the certificate the broker presents
	// does not prove whose it is. The connection is encrypted, but the bridge
	// cannot tell that it talks to Zendure. The local transport does not
	// depend on it.
	CloudTLSVerify bool `yaml:"CLOUD_TLS_VERIFY"`

	// --- MQTT (output broker) ---
	MQTTServer   string `yaml:"MQTT_SERVER"`
	MQTTPort     int    `yaml:"MQTT_PORT"`
	MQTTLogin    string `yaml:"MQTT_LOGIN"`
	MQTTPassword string `yaml:"MQTT_PASSWORD"`
	// MQTTTLS dials the broker over tls:// instead of tcp://. With TLS on,
	// an unset MQTT_PORT defaults to 8883 instead of 1883; an explicit
	// MQTT_PORT always wins.
	MQTTTLS bool `yaml:"MQTT_TLS"`
	// MQTTTLSInsecure skips verification of the broker's certificate. It
	// leaves the link open to an active man-in-the-middle, so it is an
	// explicit operator opt-in only, never a default, and the daemon warns
	// at startup while it is on.
	MQTTTLSInsecure bool `yaml:"MQTT_TLS_INSECURE"`
	// MQTTTLSCA is the path of a PEM bundle of the CA certificate(s) the
	// broker's certificate must chain to — for a broker signed by a private
	// CA. It replaces the system trust store for this connection. Empty uses
	// the system roots.
	MQTTTLSCA string `yaml:"MQTT_TLS_CA"`
	// MQTTTopic is the instance name, `<name>` in `<name>/status/…`. It is
	// the only thing that keeps two instances on one broker apart.
	MQTTTopic string `yaml:"MQTT_TOPIC"`
	// MQTTMaintenance enables the mqtt-smarthome maintenance topics
	// (`<name>/maintenance/…`: log level, restart, stats). A pointer so an
	// omitted key takes the default (on) while an explicit false is kept.
	MQTTMaintenance *bool `yaml:"MQTT_MAINTENANCE"`
	// MQTTStatsInterval is the period of `<name>/maintenance/stats` in
	// seconds; 0 switches the topic off. A pointer for the same reason as
	// MQTTMaintenance: an explicit 0 must not become the default.
	MQTTStatsInterval *int `yaml:"MQTT_STATS_INTERVAL"`

	// identityRoot is the root every Home Assistant unique_id and device
	// identifier is namespaced with. Not a config key: see [Config.IdentityRoot].
	identityRoot string

	// --- Home Assistant ---
	HASSEnable    bool   `yaml:"HASS_ENABLE"`
	HASSBaseTopic string `yaml:"HASS_BASE_TOPIC"`
	// HASSBirthTopic is where Home Assistant announces itself (its MQTT
	// birth message). Empty means go-hamqtt's default,
	// `homeassistant/status`, which is Home Assistant's default whatever
	// the discovery prefix; set it only when the birth topic was changed
	// in Home Assistant's MQTT integration options.
	HASSBirthTopic string `yaml:"HASS_BIRTH_TOPIC"`

	// --- Virtual charge/discharge switches ---
	// ChargeActiveValue / DischargeActiveValue are the AC power limits (W)
	// written when the corresponding virtual switch is turned on. Pointers so
	// an explicit 0 (an invalid no-op limit) is distinguishable from "unset"
	// (which takes the 1200 W default) instead of both collapsing to zero.
	ChargeActiveValue    *int `yaml:"CHARGE_ACTIVE_VALUE"`
	DischargeActiveValue *int `yaml:"DISCHARGE_ACTIVE_VALUE"`

	// --- evcc (the shared evcc profile, docs/evcc.md) ---
	// EVCCEnable publishes the `evcc` item group — battery (and PV) meter
	// values in evcc's units and signs — and routes its batterymode command.
	// Off by default: off publishes and subscribes nothing extra.
	EVCCEnable bool `yaml:"EVCC_ENABLE"`
	// EVCCBatteryModeTimeout is the time in seconds a batterymode other than
	// `normal` stands without evcc sending it again before the bridge
	// falls back to `normal`, so an evcc that stopped never leaves the
	// battery locked. 0 (the default) switches the fallback off.
	EVCCBatteryModeTimeout int `yaml:"EVCC_BATTERYMODE_TIMEOUT"`

	// --- Diagnostic web UI (optional) ---
	WebEnable   bool   `yaml:"WEB_ENABLE"`
	WebBind     string `yaml:"WEB_BIND"`
	WebUser     string `yaml:"WEB_USER"`
	WebPassword string `yaml:"WEB_PASSWORD"`
	// WebAllowedHosts are the names the page is opened by, without port;
	// without credentials it answers only these, its IP address,
	// localhost and the name in WEB_BIND.
	WebAllowedHosts StringList `yaml:"WEB_ALLOWED_HOSTS"`
	// WebTrustedProxies are the addresses or CIDR prefixes of proxies that
	// sign their users in and may name any host, such as Home Assistant's
	// Ingress.
	WebTrustedProxies StringList `yaml:"WEB_TRUSTED_PROXIES"`
	// WebAllowedPeers are the addresses or CIDR prefixes that may connect
	// at all; empty means every address.
	WebAllowedPeers StringList `yaml:"WEB_ALLOWED_PEERS"`

	// --- Localisation ---
	// Language selects the HA display language: "en" (default) or "de". It
	// localises friendly names; topics and entity_ids stay language-neutral.
	Language string `yaml:"LANGUAGE"`

	// --- Misc ---
	Debug bool `yaml:"DEBUG"`
}

// IdentityRoot is the root the Home Assistant identities — every unique_id,
// device identifier and discovery node id — are built from.
//
// It is the topic root every release before 0.10.0 used, which is what those
// identities were minted with: the configured MQTT_TOPIC, or
// [LegacyTopicRoot] when the key is unset. 0.10.0 changed the default *name*
// to [TopicRoot] and that moves topics only; Home Assistant has no migration
// for a unique_id, so an identity built from the new default would orphan
// every entity of every installation that never set the key.
//
// A config that did not come through [Load] falls back to MQTTTopic, which is
// the pre-0.10.0 rule.
func (c *Config) IdentityRoot() string {
	if c.identityRoot != "" {
		return c.identityRoot
	}
	return c.MQTTTopic
}

// MQTTBrokerURL is the URL the output-broker client dials: tls:// when
// MQTT_TLS is on, tcp:// otherwise.
func (c *Config) MQTTBrokerURL() string {
	scheme := "tcp"
	if c.MQTTTLS {
		scheme = "tls"
	}
	return scheme + "://" + net.JoinHostPort(c.MQTTServer, strconv.Itoa(c.MQTTPort))
}

// Warnings returns the config problems that are worth an operator's
// attention but do not stop the daemon: TLS options that have no effect
// because MQTT_TLS is off, and certificate verification switched off.
func (c *Config) Warnings() []string {
	var out []string
	if !c.MQTTTLS {
		if c.MQTTTLSInsecure {
			out = append(out, "MQTT_TLS_INSECURE has no effect while MQTT_TLS is false")
		}
		if c.MQTTTLSCA != "" {
			out = append(out, "MQTT_TLS_CA has no effect while MQTT_TLS is false")
		}
		return out
	}
	if c.MQTTTLSInsecure {
		out = append(out, "MQTT_TLS_INSECURE is on: the broker certificate is NOT verified, the connection is open to a man-in-the-middle")
	}
	return out
}

// MaintenanceEnabled reports whether the maintenance topics are on (the
// default).
func (c *Config) MaintenanceEnabled() bool {
	return c.MQTTMaintenance == nil || *c.MQTTMaintenance
}

// StatsIntervalSeconds returns MQTT_STATS_INTERVAL, or the default when unset.
// 0 means off.
func (c *Config) StatsIntervalSeconds() int {
	if c.MQTTStatsInterval == nil {
		return DefaultMQTTStatsInterval
	}
	return *c.MQTTStatsInterval
}

// IsCloud reports whether the cloud transport is selected.
func (c *Config) IsCloud() bool { return c.Connection == ConnectionCloud }

// CloudConfigured reports whether a cloud app token is present.
func (c *Config) CloudConfigured() bool { return c.CloudAppToken != "" }

// RefreshDuration returns the local poll interval as a duration.
func (c *Config) RefreshDuration() time.Duration {
	return time.Duration(c.Refresh) * time.Second
}

// EVCCBatteryModeTimeoutDuration returns EVCC_BATTERYMODE_TIMEOUT as a
// duration; 0 means the fallback is off.
func (c *Config) EVCCBatteryModeTimeoutDuration() time.Duration {
	return time.Duration(c.EVCCBatteryModeTimeout) * time.Second
}

// ChargeActiveW returns the charge power limit (W), or the default when unset.
func (c *Config) ChargeActiveW() int {
	if c.ChargeActiveValue == nil {
		return DefaultChargeActiveValue
	}
	return *c.ChargeActiveValue
}

// DischargeActiveW returns the discharge power limit (W), or the default when unset.
func (c *Config) DischargeActiveW() int {
	if c.DischargeActiveValue == nil {
		return DefaultDischargeActiveValue
	}
	return *c.DischargeActiveValue
}
