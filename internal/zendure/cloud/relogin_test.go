// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package cloud

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sukramj.dev/go-mqtt"
	"sukramj.dev/go-mqtt/protocol"

	"github.com/SukramJ/go-zendure2mqtt/internal/source"
)

// fakeCloud is the login and the broker.
type fakeCloud struct {
	mu       sync.Mutex
	password string
	units    []string
	refuse   string // a unit whose subscriptions are refused
	down     bool
	logins   atomic.Int32
	connects atomic.Int32
	live     *fakeSession
}

type fakeSession struct {
	c     *fakeCloud
	creds MQTTCredentials
	lost  chan struct{}
}

func (c *fakeCloud) set(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f()
}

func (c *fakeCloud) drop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.live.lost <- struct{}{}
}

func (s *fakeSession) Connect(context.Context) error {
	s.c.connects.Add(1)
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	if s.c.down {
		return errors.New("no route")
	}
	if s.creds.Password != s.c.password {
		return &mqtt.ReasonError{Packet: "CONNECT", Code: protocol.NotAuthorized}
	}
	s.c.live = s
	return nil
}
func (s *fakeSession) Disconnect(context.Context) error { return nil }
func (s *fakeSession) ConnectionLost() <-chan struct{}  { return s.lost }
func (s *fakeSession) Publish(context.Context, string, []byte, mqtt.QoS, bool, ...mqtt.PublishOption) error {
	return nil
}

func (s *fakeSession) Subscribe(_ context.Context, filter string, _ mqtt.QoS, _ mqtt.MessageHandler, _ ...mqtt.SubscribeOption) (mqtt.SubscribeResult, error) {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	if s.c.refuse != "" && strings.Contains(filter, s.c.refuse) {
		return mqtt.SubscribeResult{}, &mqtt.ReasonError{Packet: "SUBSCRIBE", Code: protocol.NotAuthorized}
	}
	return mqtt.SubscribeResult{}, nil
}

// lastSaid keeps the newest word about every unit.
type lastSaid struct {
	mu     sync.Mutex
	units  map[string]bool
	usable bool
}

func (l *lastSaid) UpstreamUsable(u bool) { l.mu.Lock(); defer l.mu.Unlock(); l.usable = u }
func (l *lastSaid) DeviceReachable(d source.Device, r bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.units[d.SN] = r
}

func (l *lastSaid) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return fmt.Sprint(l.usable, l.units)
}

func runCloud(t *testing.T, c *fakeCloud, tm timings) *lastSaid {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c.logins.Add(1)
		c.mu.Lock()
		defer c.mu.Unlock()
		devs := make([]string, len(c.units))
		for i, u := range c.units {
			devs[i] = fmt.Sprintf(`{"deviceKey":%q,"snNumber":%q,"productKey":"pk"}`, "key"+u, u)
		}
		_, _ = io.WriteString(w, `{"code":200,"data":{"mqtt":{"url":"mq.example:8883","password":"`+c.password+`"},"deviceList":[`+strings.Join(devs, ",")+`]}}`)
	}))
	b := New(base64.StdEncoding.EncodeToString([]byte(srv.URL+".APPKEY")), false, slog.New(slog.DiscardHandler))
	b.open = func(cr MQTTCredentials) session { return &fakeSession{c: c, creds: cr, lost: make(chan struct{}, 1)} }
	b.timings = tm
	said := &lastSaid{units: map[string]bool{}}
	b.Observe(said)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { _ = b.Run(ctx, func(source.Reading) {}); close(done) }()
	t.Cleanup(func() { cancel(); <-done; srv.Close() })
	return said
}

func wantSaid(t *testing.T, l *lastSaid, want string) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if l.String() == want {
			return
		}
	}
	t.Fatalf("said %s, want %s", l, want)
}

var quick = timings{connect: time.Millisecond, pause: time.Millisecond, daily: time.Hour, refused: 10 * time.Millisecond}

// Credentials the cloud has changed are fetched when the broker refuses the old.
func TestARefusedConnectLogsInAgain(t *testing.T) {
	c := &fakeCloud{password: "one", units: []string{"A"}}
	said := runCloud(t, c, quick)
	wantSaid(t, said, "true map[A:true]")
	c.set(func() { c.password = "two" })
	c.drop()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && c.logins.Load() < 2; time.Sleep(time.Millisecond) {
	}
	wantSaid(t, said, "true map[A:true]")
	if n := c.logins.Load(); n != 2 {
		t.Errorf("%d logins, want 2", n)
	}
}

// Logins keep their distance however often the connect fails.
func TestLoginsKeepTheirDistance(t *testing.T) {
	c := &fakeCloud{password: "one", units: []string{"A"}, down: true}
	tm := quick
	tm.pause = time.Hour
	runCloud(t, c, tm)
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && c.connects.Load() < 7; time.Sleep(time.Millisecond) {
	}
	if n := c.logins.Load(); n != 1 {
		t.Errorf("%d logins, want 1", n)
	}
}

// The daily login finds a device that was added and one that is gone, and an
// empty answer changes nothing.
func TestTheDailyLoginFollowsTheAccount(t *testing.T) {
	c := &fakeCloud{password: "one", units: []string{"A", "B"}}
	tm := quick
	tm.daily = 20 * time.Millisecond
	said := runCloud(t, c, tm)
	wantSaid(t, said, "true map[A:true B:true]")
	c.set(func() { c.units = []string{"B", "C"} })
	wantSaid(t, said, "true map[A:false B:true C:true]")
	connects := c.connects.Load()
	c.set(func() { c.units = nil })
	logins := c.logins.Load()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && c.logins.Load() < logins+3; time.Sleep(time.Millisecond) {
	}
	wantSaid(t, said, "true map[A:false B:true C:true]")
	if n := c.connects.Load(); n != connects {
		t.Error("an unchanged login opened a new session")
	}
}

// A device the broker refuses is not reachable, the others are, and it is tried
// again. With none accepted the session is of no use.
func TestARefusedDeviceIsNotReachable(t *testing.T) {
	c := &fakeCloud{password: "one", units: []string{"A", "B"}, refuse: "keyB"}
	said := runCloud(t, c, quick)
	wantSaid(t, said, "true map[A:true B:false]")
	c.set(func() { c.refuse = "" })
	wantSaid(t, said, "true map[A:true B:true]")
	c.set(func() { c.refuse = "key" })
	c.drop()
	wantSaid(t, said, "false map[A:true B:true]")
}
