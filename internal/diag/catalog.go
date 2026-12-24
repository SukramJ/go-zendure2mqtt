// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

// Package diag is this bridge's part of the diagnostic reports
// (go-bridgeui diagreport): its codes and their guided steps, the
// classifier that reads a report's error into a code, the typed error data
// of a step, the connection attempts that become reports, the environment
// every report carries, and where the reports are kept.
// notes/diagreport-facts.md names the signal behind every code.
package diag

import "github.com/SukramJ/go-bridgeui/diagreport"

// The codes of this bridge. A code once published keeps its meaning.
const (
	// CodeCatalogInvalid: the property catalog (zendure.yaml) could not
	// be read.
	CodeCatalogInvalid diagreport.Code = "catalog-invalid"
	// CodeLocalUnreachable: a unit's local API did not answer.
	CodeLocalUnreachable diagreport.Code = "local-unreachable"
	// CodeLocalBadResponse: a unit answered with an HTTP error or with
	// something that is not a report.
	CodeLocalBadResponse diagreport.Code = "local-bad-response"
	// CodeCloudTokenInvalid: the app token does not decode.
	CodeCloudTokenInvalid diagreport.Code = "cloud-token-invalid"
	// CodeCloudLoginRefused: the cloud refused the login.
	CodeCloudLoginRefused diagreport.Code = "cloud-login-refused"
	// CodeCloudUnreachable: the cloud API did not answer.
	CodeCloudUnreachable diagreport.Code = "cloud-unreachable"
	// CodeCloudMQTTFailed: the cloud broker refused or dropped the
	// session, or a write found it down.
	CodeCloudMQTTFailed diagreport.Code = "cloud-mqtt-failed"
	// CodeDeviceUnknown: a command names a serial the bridge does not
	// know.
	CodeDeviceUnknown diagreport.Code = "device-unknown"
	// CodePropertyNotWritable: a command names a property the catalog
	// does not mark writable.
	CodePropertyNotWritable diagreport.Code = "property-not-writable"
	// CodeValueInvalid: a command's value is outside the property's range
	// or map.
	CodeValueInvalid diagreport.Code = "value-invalid"
	// CodeWriteRefused: the unit answered a write with an HTTP error.
	CodeWriteRefused diagreport.Code = "write-refused"
)

// The guided step ids of this bridge's codes.
const (
	GuideCheckUnitPower = "check-unit-power"
	GuideCheckUnitHost  = "check-unit-host"
	GuideEnableLocalAPI = "enable-local-api"
	GuideRenewToken     = "renew-app-token" //nolint:gosec // a guide id, not a credential
	GuideCheckInternet  = "check-internet"
	GuideCheckCatalog   = "check-catalog"
	GuideWaitReconnect  = "wait-reconnect"
	GuideCheckSerial    = "check-serial"
	GuideCheckValue     = "check-value"
)

var (
	issue     = diagreport.Guide{ID: diagreport.GuideReportIssue, Text: "Open an issue with this report."}
	power     = diagreport.Guide{ID: GuideCheckUnitPower, Text: "Check that the unit is powered and on your Wi-Fi (Zendure app)."}
	host      = diagreport.Guide{ID: GuideCheckUnitHost, Text: "Check the unit's HOST in LOCAL_DEVICES: a fixed IP address (DHCP reservation) or a name your network resolves."}
	localAPI  = diagreport.Guide{ID: GuideEnableLocalAPI, Text: "Check that local control is enabled for the unit in the Zendure app."}
	token     = diagreport.Guide{ID: GuideRenewToken, Text: "Copy the app token from the Zendure app again and set CLOUD_APP_TOKEN to it unchanged (base64, no spaces or quotes)."}
	internet  = diagreport.Guide{ID: GuideCheckInternet, Text: "Check the bridge's internet connection and DNS; the Zendure cloud may also be down for a while."}
	catalogG  = diagreport.Guide{ID: GuideCheckCatalog, Text: "Check zendure.yaml: restore the shipped file if you changed it."}
	reconnect = diagreport.Guide{ID: GuideWaitReconnect, Text: "Wait for the bridge to reconnect; it retries on its own."}
	serial    = diagreport.Guide{ID: GuideCheckSerial, Text: "Check the serial number in the command topic against the bridge's devices."}
	value     = diagreport.Guide{ID: GuideCheckValue, Text: "Check the value against the entity's range or options."}
)

// Catalog returns this bridge's codes; they extend the common catalog.
func Catalog() diagreport.Catalog {
	c := diagreport.Catalog{}
	for _, e := range []diagreport.Entry{
		{Code: CodeCatalogInvalid, Responsibility: diagreport.ResponsibilityUser, Summary: "The property catalog (zendure.yaml) could not be read.", Steps: []diagreport.Guide{catalogG}},
		{Code: CodeLocalUnreachable, Responsibility: diagreport.ResponsibilityEnvironment, Summary: "The unit's local API could not be reached on the network.", Steps: []diagreport.Guide{power, host, localAPI}},
		{Code: CodeLocalBadResponse, Responsibility: diagreport.ResponsibilityDevice, Summary: "The unit answered, but not with a usable report.", Steps: []diagreport.Guide{host, localAPI, issue}},
		{Code: CodeCloudTokenInvalid, Responsibility: diagreport.ResponsibilityUser, Summary: "The app token is not valid: it does not decode.", Steps: []diagreport.Guide{token}},
		{Code: CodeCloudLoginRefused, Responsibility: diagreport.ResponsibilityUser, Summary: "The Zendure cloud refused the login with this app token.", Steps: []diagreport.Guide{token, issue}},
		{Code: CodeCloudUnreachable, Responsibility: diagreport.ResponsibilityEnvironment, Summary: "The Zendure cloud could not be reached.", Steps: []diagreport.Guide{internet, reconnect}},
		{Code: CodeCloudMQTTFailed, Responsibility: diagreport.ResponsibilityVendor, Summary: "The Zendure cloud broker refused or ended the session.", Steps: []diagreport.Guide{reconnect, internet, token}},
		{Code: CodeDeviceUnknown, Responsibility: diagreport.ResponsibilityUser, Summary: "The command names a unit the bridge does not know.", Steps: []diagreport.Guide{serial}},
		{Code: CodePropertyNotWritable, Responsibility: diagreport.ResponsibilityUser, Summary: "The command names a property that cannot be written.", Steps: []diagreport.Guide{issue}},
		{Code: CodeValueInvalid, Responsibility: diagreport.ResponsibilityUser, Summary: "The command's value is not valid for the property.", Steps: []diagreport.Guide{value}},
		{Code: CodeWriteRefused, Responsibility: diagreport.ResponsibilityDevice, Summary: "The unit refused the change.", Steps: []diagreport.Guide{localAPI, issue}},
	} {
		c[e.Code] = e
	}
	return c
}
