// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package diag

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"

	"github.com/SukramJ/go-bridgeui/diagreport"
	"sukramj.dev/go-mqtt"
	"sukramj.dev/go-mqtt/protocol"

	"github.com/SukramJ/go-zendure2mqtt/internal/config"
	"github.com/SukramJ/go-zendure2mqtt/internal/state"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/cloud"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/local"
)

// The step names of the reports; Classify reads which one failed.
const (
	StepConfig  = "config"
	StepCatalog = "catalog"
	StepMQTT    = "mqtt"
	// StepPoll, StepLogin and StepConnect are the steps of a connection
	// report: a local poll, the cloud login and the cloud broker connect
	// (the backends' source.Attempt.Step).
	StepPoll    = "poll"
	StepLogin   = "login"
	StepConnect = "connect"
	// StepSet is the one step of a command report.
	StepSet = "set"
)

// Classifier reads this bridge's failures into its codes and the common
// ones: the start by its failed step, a connection by its step's error,
// a command by its refusal class or the backend's error. cloudMode tells
// whether the bridge runs on the cloud backend (CONNECTION: cloud); nil
// before the configuration is read.
func Classifier(cloudMode func() bool) diagreport.Classifier {
	return func(r *diagreport.Report, err error) (diagreport.Code, []string, bool) {
		viaCloud := r.Subject == cloud.Subject || (cloudMode != nil && cloudMode())
		return classify(r, err, viaCloud)
	}
}

func classify(r *diagreport.Report, err error, viaCloud bool) (diagreport.Code, []string, bool) {
	if err == nil {
		return "", nil, false
	}
	ev := []string{err.Error()}
	switch r.Kind {
	case diagreport.KindStartup:
		switch failedStep(r) {
		case StepConfig:
			return diagreport.CodeConfigInvalid, configEvidence(err), true
		case StepCatalog:
			return CodeCatalogInvalid, ev, true
		case StepMQTT:
			return mqttCode(err)
		}
	case diagreport.KindConnection:
		return upstreamCode(err, viaCloud)
	case diagreport.KindCommand:
		switch {
		case errors.Is(err, state.ErrUnknownDevice):
			return CodeDeviceUnknown, ev, true
		case errors.Is(err, state.ErrNotWritable):
			return CodePropertyNotWritable, ev, true
		case errors.Is(err, state.ErrInvalidValue):
			return CodeValueInvalid, ev, true
		}
		if _, ok := errors.AsType[*local.StatusError](err); ok {
			return CodeWriteRefused, ev, true
		}
		return upstreamCode(err, viaCloud)
	case diagreport.KindDiscovery, diagreport.KindDevice, diagreport.KindRecording:
		// The built-in rules'.
	}
	return "", nil, false
}

// upstreamCode classifies an error of a local unit or of the cloud.
func upstreamCode(err error, viaCloud bool) (diagreport.Code, []string, bool) {
	ev := []string{err.Error()}
	if le, ok := errors.AsType[*cloud.LoginError](err); ok {
		return CodeCloudLoginRefused, []string{"cloud code " + strconv.Itoa(le.Code) + ": " + le.Msg}, true
	}
	if re, ok := errors.AsType[*mqtt.ReasonError](err); ok {
		return CodeCloudMQTTFailed, []string{"broker reason code 0x" + strconv.FormatUint(uint64(re.Code), 16) + " " + re.Code.String()}, true
	}
	switch {
	case errors.Is(err, cloud.ErrTokenInvalid):
		return CodeCloudTokenInvalid, ev, true
	case errors.Is(err, cloud.ErrNotConnected):
		return CodeCloudMQTTFailed, ev, true
	case errors.Is(err, local.ErrBadResponse):
		return CodeLocalBadResponse, ev, true
	}
	if _, ok := errors.AsType[*local.StatusError](err); ok {
		return CodeLocalBadResponse, ev, true
	}
	if isNet(err) {
		if viaCloud {
			return CodeCloudUnreachable, ev, true
		}
		return CodeLocalUnreachable, ev, true
	}
	return "", nil, false
}

// failedStep names the last failed step of r, "" when none failed.
func failedStep(r *diagreport.Report) string {
	for i := len(r.Steps) - 1; i >= 0; i-- {
		if r.Steps[i].Result == diagreport.StepFailed {
			return r.Steps[i].Name
		}
	}
	return ""
}

func configEvidence(err error) []string {
	if ve, ok := errors.AsType[*config.ValidationError](err); ok {
		return append([]string(nil), ve.Issues...)
	}
	return []string{err.Error()}
}

func mqttCode(err error) (diagreport.Code, []string, bool) {
	if re, ok := errors.AsType[*mqtt.ReasonError](err); ok {
		ev := []string{"broker reason code 0x" + strconv.FormatUint(uint64(re.Code), 16) + " " + re.Code.String()}
		if re.Code == protocol.NotAuthorized || re.Code == protocol.BadUserNameOrPassword {
			return diagreport.CodeMQTTAuthRefused, ev, true
		}
		return diagreport.CodeInternal, ev, true
	}
	if isTLS(err) {
		return diagreport.CodeMQTTTLS, []string{err.Error()}, true
	}
	if isNet(err) {
		return diagreport.CodeMQTTUnreachable, []string{err.Error()}, true
	}
	return "", nil, false
}

func isTLS(err error) bool {
	if errors.Is(err, mqtt.ErrInvalidCAFile) {
		return true
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.HostnameError](err); ok {
		return true
	}
	if _, ok := errors.AsType[tls.AlertError](err); ok {
		return true
	}
	_, ok := errors.AsType[tls.RecordHeaderError](err)
	return ok
}

func isNet(err error) bool {
	if _, ok := errors.AsType[*net.OpError](err); ok {
		return true
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return true
	}
	if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
		return true
	}
	return errors.Is(err, os.ErrDeadlineExceeded)
}

// Describe adds the typed fields of this bridge's errors to a step's
// error: the cloud's login code, a unit's HTTP status, the broker's reason
// code, the network operation.
func Describe(err error) *diagreport.StepError {
	if le, ok := errors.AsType[*cloud.LoginError](err); ok {
		return &diagreport.StepError{Class: "LoginError", Code: strconv.Itoa(le.Code), Message: err.Error()}
	}
	if se, ok := errors.AsType[*local.StatusError](err); ok {
		return &diagreport.StepError{Class: "StatusError", Status: strconv.Itoa(se.Status), Message: err.Error()}
	}
	if re, ok := errors.AsType[*mqtt.ReasonError](err); ok {
		return &diagreport.StepError{
			Class: "ReasonError", Status: fmt.Sprintf("0x%02x %s", byte(re.Code), re.Code), Code: re.Packet, Message: err.Error(),
		}
	}
	for _, s := range []struct {
		err   error
		class string
	}{
		{cloud.ErrTokenInvalid, "ErrTokenInvalid"},
		{cloud.ErrNotConnected, "ErrNotConnected"},
		{local.ErrBadResponse, "ErrBadResponse"},
		{state.ErrUnknownDevice, "ErrUnknownDevice"},
		{state.ErrNotWritable, "ErrNotWritable"},
		{state.ErrInvalidValue, "ErrInvalidValue"},
	} {
		if errors.Is(err, s.err) {
			return &diagreport.StepError{Class: s.class, Message: err.Error()}
		}
	}
	if oe, ok := errors.AsType[*net.OpError](err); ok {
		return &diagreport.StepError{Class: "net.OpError", Code: oe.Op, Message: err.Error()}
	}
	return nil
}
