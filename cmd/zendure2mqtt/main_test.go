// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SukramJ/go-bridgeui/diagreport"
	hagomqtt "sukramj.dev/go-hamqtt/publisher/gomqtt"
	"sukramj.dev/go-mqtt"
)

// failingPublisher always reports a lost connection so the breaker counts every
// publish against its threshold. ErrConnectionLost, not ErrNotConnected: since
// go-mqtt v1.9.0 a publish refused while the link is down is neutral to the
// breaker, while one the connection drop cut off still counts.
type failingPublisher struct{ calls int }

func (p *failingPublisher) Publish(context.Context, string, []byte, mqtt.QoS, bool, ...mqtt.PublishOption) error {
	p.calls++
	return mqtt.ErrConnectionLost
}

// notConnectedPublisher refuses every publish as a client whose link is
// down does.
type notConnectedPublisher struct{ calls int }

func (p *notConnectedPublisher) Publish(context.Context, string, []byte, mqtt.QoS, bool, ...mqtt.PublishOption) error {
	p.calls++
	return mqtt.ErrNotConnected
}

// recordingSubscriber captures Subscribe/Unsubscribe filters so the
// test can prove the split client delegates them to the raw client.
type recordingSubscriber struct {
	subscribed   []string
	unsubscribed []string
}

func (s *recordingSubscriber) Subscribe(_ context.Context, filter string, _ mqtt.QoS, _ mqtt.MessageHandler, _ ...mqtt.SubscribeOption) (mqtt.SubscribeResult, error) {
	s.subscribed = append(s.subscribed, filter)
	return mqtt.SubscribeResult{}, nil
}

func (s *recordingSubscriber) Unsubscribe(_ context.Context, filter string) error {
	s.unsubscribed = append(s.unsubscribed, filter)
	return nil
}

// TestMQTTSessionPublishIsCircuitGated proves the coordinator-facing
// session routes Publish through the breaker: once the failure
// threshold is reached, publishes fail fast with ErrCircuitOpen and no
// longer hit the underlying client.
//
// The session is an [mqtt.SplitClient], so what this pins is the wiring in
// main.go — that the breaker is on the publish half.
func TestMQTTSessionPublishIsCircuitGated(t *testing.T) {
	t.Parallel()

	pub := &failingPublisher{}
	session := mqtt.SplitClient(
		mqtt.NewBreaker(pub, mqtt.BreakerConfig{FailureThreshold: 1}),
		&recordingSubscriber{},
	)

	err := session.Publish(t.Context(), "t", nil, mqtt.QoS0, false)
	if !errors.Is(err, mqtt.ErrConnectionLost) {
		t.Fatalf("first publish: got %v, want ErrConnectionLost", err)
	}
	err = session.Publish(t.Context(), "t", nil, mqtt.QoS0, false)
	if !errors.Is(err, mqtt.ErrCircuitOpen) {
		t.Fatalf("second publish: got %v, want ErrCircuitOpen", err)
	}
	if pub.calls != 1 {
		t.Fatalf("underlying publisher saw %d calls, want 1 (open circuit must fail fast)", pub.calls)
	}
}

// TestMQTTSessionRidesOutADisconnectedLink pins the other half of go-mqtt
// v1.9.0's classification: publishes refused with ErrNotConnected while the
// link is down do not open the circuit, so the first publishes after a
// reconnect still reach the client.
func TestMQTTSessionRidesOutADisconnectedLink(t *testing.T) {
	t.Parallel()

	pub := &notConnectedPublisher{}
	session := mqtt.SplitClient(
		mqtt.NewBreaker(pub, mqtt.BreakerConfig{FailureThreshold: 1}),
		&recordingSubscriber{},
	)
	for i := range 3 {
		if err := session.Publish(t.Context(), "t", nil, mqtt.QoS0, false); !errors.Is(err, mqtt.ErrNotConnected) {
			t.Fatalf("publish %d: got %v, want ErrNotConnected", i+1, err)
		}
	}
	if pub.calls != 3 {
		t.Fatalf("underlying publisher saw %d calls, want 3 (a link that is down must not open the circuit)", pub.calls)
	}
}

// TestMQTTSessionSubscribeBypassesBreaker proves subscriptions are not
// affected by the publish-side circuit state.
func TestMQTTSessionSubscribeBypassesBreaker(t *testing.T) {
	t.Parallel()

	sub := &recordingSubscriber{}
	session := mqtt.SplitClient(
		mqtt.NewBreaker(&failingPublisher{}, mqtt.BreakerConfig{FailureThreshold: 1}),
		sub,
	)

	// Trip the circuit open on the publish side.
	_ = session.Publish(t.Context(), "t", nil, mqtt.QoS0, false)
	_ = session.Publish(t.Context(), "t", nil, mqtt.QoS0, false)

	if _, err := session.Subscribe(t.Context(), "zendure/set/+/+/+", mqtt.QoS0, func(*mqtt.Message) {}); err != nil {
		t.Fatalf("subscribe with open circuit: %v", err)
	}
	if err := session.Unsubscribe(t.Context(), "zendure/set/+/+/+"); err != nil {
		t.Fatalf("unsubscribe with open circuit: %v", err)
	}
	if len(sub.subscribed) != 1 || sub.subscribed[0] != "zendure/set/+/+/+" {
		t.Fatalf("subscriber saw %v, want [zendure/set/+/+/+]", sub.subscribed)
	}
	if len(sub.unsubscribed) != 1 || sub.unsubscribed[0] != "zendure/set/+/+/+" {
		t.Fatalf("unsubscriber saw %v, want [zendure/set/+/+/+]", sub.unsubscribed)
	}
}

// A start that fails leaves a report whose issue text names neither the
// broker nor the login, whether the configuration was refused or a later
// step failed.
func TestFailedStartNamesNobody(t *testing.T) {
	const base = "LOCAL_DEVICES: [{SN: SNkim, HOST: solarbox}]\nMQTT_LOGIN: kimlogin\nMQTT_PASSWORD: pw-1234567\n"
	for name, yaml := range map[string]string{
		"config refused": base + "MQTT_SERVER: brokerbox\nWEB_ENABLE: true\nWEB_ALLOWED_HOSTS: [\"brokerbox:8883\", kimlogin/]\n",
		"no CA file":     base + "MQTT_SERVER: brokerbox\nMQTT_TLS: true\nMQTT_TLS_CA: missing/brokerbox-kimlogin.pem\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("ZENDURE_DATA_DIR", dir)
			path := filepath.Join(dir, "config.yaml")
			if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			capture := diagreport.NewCapture(slog.DiscardHandler, diagreport.CaptureOptions{Redactor: diagreport.NewRedactor()})
			if err := run(t.Context(), path, "../../zendure.yaml", slog.New(capture), new(slog.LevelVar), capture); err == nil {
				t.Fatal("run succeeded")
			}
			st, err := diagreport.Open(diagreport.Options{Dir: filepath.Join(dir, "diagreports")})
			if err != nil {
				t.Fatal(err)
			}
			l := st.List(diagreport.KindStartup)
			if len(l) != 1 {
				t.Fatalf("%d start reports", len(l))
			}
			r, err := st.Get(l[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			full, err := r.JSON(diagreport.Full)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(full), "brokerbox") || strings.Contains(string(full), "pw-1234567") {
				t.Errorf("the full report lacks the broker or carries the password:\n%s", full)
			}
			for _, s := range []string{"brokerbox", "kimlogin", "solarbox", "SNkim"} {
				if strings.Contains(r.Issue(), s) {
					t.Errorf("the issue carries %q:\n%s", s, r.Issue())
				}
			}
		})
	}
}

// TestDeferredTransportRefusesUseBeforeWiring covers the one type this
// composition root owns.
//
// It exists for an ordering constraint that is real and not incidental: the
// Last Will is part of CONNECT, so the MQTT client has to be constructed with
// it, while the will itself is publisher.Runtime's answer — Will() returns
// `<name>/connected` with 0, the topic AnnounceOnline and AnnounceOffline
// write and every entity's availability reads, which is what keeps this
// bridge from configuring a will no published entity references. The runtime is therefore built first, over a transport
// whose client arrives a few lines later.
//
// What is not covered here: that run() actually uses Will()'s values rather
// than a literal of its own. run() is a composition root in a main package — it
// dials a broker and blocks — and no test can construct it. There is no
// will-payload literal and no status-topic literal in main.go, and the
// runtime's topic is pinned against harender.Layout.Bridge in
// TestConnectedTopicIsOneString.
func TestDeferredTransportRefusesUseBeforeWiring(t *testing.T) {
	t.Parallel()

	var link deferredTransport
	if err := link.Publish(t.Context(), "t", []byte("x"), 0, true); !errors.Is(err, errTransportNotWired) {
		t.Errorf("Publish before wiring = %v, want errTransportNotWired", err)
	}
	if err := link.Subscribe(t.Context(), "t", 0, func(string, []byte, bool) {}); !errors.Is(err, errTransportNotWired) {
		t.Errorf("Subscribe before wiring = %v, want errTransportNotWired", err)
	}
	if err := link.Unsubscribe(t.Context(), "t"); !errors.Is(err, errTransportNotWired) {
		t.Errorf("Unsubscribe before wiring = %v, want errTransportNotWired", err)
	}

	rec := &recordingSubscriber{}
	link.wire(hagomqtt.Split(&failingPublisher{}, rec))
	if err := link.Publish(t.Context(), "t", []byte("x"), 0, true); !errors.Is(err, mqtt.ErrConnectionLost) {
		t.Errorf("Publish after wiring = %v, want the wrapped client's error", err)
	}
	if err := link.Subscribe(t.Context(), "homeassistant/status", 0, func(string, []byte, bool) {}); err != nil {
		t.Errorf("Subscribe after wiring: %v", err)
	}
	if len(rec.subscribed) != 1 || rec.subscribed[0] != "homeassistant/status" {
		t.Errorf("subscriber saw %v, want [homeassistant/status]", rec.subscribed)
	}
	if err := link.Unsubscribe(t.Context(), "homeassistant/status"); err != nil {
		t.Errorf("Unsubscribe after wiring: %v", err)
	}
}
