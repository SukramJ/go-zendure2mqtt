// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package config

import "strings"

// Default values applied when the YAML omits a field. The MQTT server has
// no default and is caught by [Validate] when missing.
const (
	// DefaultConnection selects the local transport out of the box — it is
	// verifiable on the LAN without any cloud credentials.
	DefaultConnection = ConnectionLocal
	// DefaultRefresh is the local poll interval in seconds.
	DefaultRefresh = 15

	// DefaultMQTTPort / DefaultMQTTTLSPort are the IANA-registered MQTT
	// ports; the TLS one is the default while MQTT_TLS is on.
	DefaultMQTTPort    = 1883
	DefaultMQTTTLSPort = 8883

	DefaultHASSBaseTopic = "homeassistant"

	// DefaultMQTTMaintenance switches the maintenance topics on, as
	// mqtt-smarthome 2.0 §7 recommends.
	DefaultMQTTMaintenance = true
	// DefaultMQTTStatsInterval is the `<name>/maintenance/stats` period in
	// seconds.
	DefaultMQTTStatsInterval = 60

	// DefaultChargeActiveValue / DefaultDischargeActiveValue are the W limits
	// the virtual switches write when toggled on.
	DefaultChargeActiveValue    = 1200
	DefaultDischargeActiveValue = 1200

	// DefaultWebBind binds the optional UI to localhost only.
	DefaultWebBind = "127.0.0.1:8080"

	// DefaultLanguage is the fallback HA display language.
	DefaultLanguage = "en"
)

// applyDefaults fills in any field left at its zero value with the
// documented default. Connection parameters without a default are left at
// zero and caught by [Validate].
func applyDefaults(c *Config) {
	if c.Connection == "" {
		c.Connection = DefaultConnection
	}
	if c.Refresh == 0 {
		c.Refresh = DefaultRefresh
	}
	// Only an unset port is defaulted, so an explicit MQTT_PORT wins over
	// the TLS-dependent default.
	if c.MQTTPort == 0 {
		c.MQTTPort = DefaultMQTTPort
		if c.MQTTTLS {
			c.MQTTPort = DefaultMQTTTLSPort
		}
	}
	// The identity root is decided before the name is defaulted, because it
	// is the one place that has to know whether the key was set at all.
	if c.MQTTTopic == "" {
		c.identityRoot = LegacyTopicRoot
		c.MQTTTopic = TopicRoot
	} else {
		c.identityRoot = c.MQTTTopic
	}
	if c.MQTTMaintenance == nil {
		v := DefaultMQTTMaintenance
		c.MQTTMaintenance = &v
	}
	if c.MQTTStatsInterval == nil {
		v := DefaultMQTTStatsInterval
		c.MQTTStatsInterval = &v
	}
	if c.HASSBaseTopic == "" {
		c.HASSBaseTopic = DefaultHASSBaseTopic
	}
	// Compared byte for byte with what Home Assistant publishes; stray
	// spaces from YAML or an env var would never match. Empty stays empty:
	// the library's default applies.
	c.HASSBirthTopic = strings.TrimSpace(c.HASSBirthTopic)
	if c.ChargeActiveValue == nil {
		v := DefaultChargeActiveValue
		c.ChargeActiveValue = &v
	}
	if c.DischargeActiveValue == nil {
		v := DefaultDischargeActiveValue
		c.DischargeActiveValue = &v
	}
	if c.WebBind == "" {
		c.WebBind = DefaultWebBind
	}
	if c.Language == "" {
		c.Language = DefaultLanguage
	}
}
