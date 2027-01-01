// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"

	"github.com/SukramJ/go-zendure2mqtt/internal/config"
)

// logBuffer is the daemon's log.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// freePort is an address nobody listens on.
func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().String()
}

// startDaemon runs the daemon against a unit that answers and a broker that does
// not, with the page on webBind.
func startDaemon(t *testing.T, webBind string) (logged *logBuffer) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("ZENDURE_DATA_DIR", dir)
	unit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"sn":"TEST1234","properties":{"electricLevel":55}}`)
	}))
	t.Cleanup(unit.Close)
	_, brokerPort, _ := net.SplitHostPort(freePort(t))
	file := filepath.Join(dir, "c.yaml")
	if err := os.WriteFile(file, fmt.Appendf(nil,
		"LOCAL_DEVICES: [{SN: TEST1234, HOST: \"%s\"}]\nREFRESH: 5\nMQTT_SERVER: 127.0.0.1\nMQTT_PORT: %s\nWEB_ENABLE: true\nWEB_BIND: %s\n",
		strings.TrimPrefix(unit.URL, "http://"), brokerPort, webBind), 0o600); err != nil {
		t.Fatal(err)
	}
	logged = &logBuffer{}
	capture := diagreport.NewCapture(slog.NewTextHandler(logged, nil), diagreport.CaptureOptions{Redactor: diagreport.NewRedactor()})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- run(ctx, file, "../../zendure.yaml", slog.New(capture), &slog.LevelVar{}, capture) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if fatalErr(err) {
				t.Errorf("run: %v", err)
			}
		case <-time.After(9 * time.Second):
			t.Error("the daemon takes longer to stop than systemd and docker wait")
		}
	})
	return logged
}

func waitUntil(t *testing.T, what string, logged *logBuffer, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s; log:\n%s", what, logged)
}

// Without its broker the bridge shows its page: the unit's values, and
// which connection is missing. The health check stays green, because starting
// the bridge again would not bring the broker back.
func TestThePageRunsWithoutABroker(t *testing.T) {
	bind := freePort(t)
	logged := startDaemon(t, bind)
	get := func(path string) (int, string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+bind+path, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, ""
		}
		defer func() { _ = resp.Body.Close() }()
		var raw json.RawMessage
		_ = json.NewDecoder(resp.Body).Decode(&raw)
		return resp.StatusCode, string(raw)
	}
	waitUntil(t, "the unit on the page", logged, func() bool {
		_, body := get("/api/snapshot")
		return strings.Contains(body, "TEST1234")
	})
	code, body := get("/api/health")
	if code != http.StatusOK {
		t.Errorf("health answers %d: %s", code, body)
	}
	if !strings.Contains(body, "val.disconnected") {
		t.Errorf("the page does not say that the broker is missing: %s", body)
	}
	if n := strings.Count(logged.String(), "level=WARN"); n > 15 {
		t.Errorf("%d warnings within seconds of a missing broker:\n%s", n, logged)
	}
}

// A taken web port costs the page, not the bridge.
func TestATakenWebPortDoesNotEndTheBridge(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	logged := startDaemon(t, ln.Addr().String())
	waitUntil(t, "the port in the log", logged, func() bool { return strings.Contains(logged.String(), "web.listen_failed") })
	// startDaemon fails the test when the daemon has ended with an error.
}

// Two instances with a name of their own do not end each other's connection.
func TestClientIDFollowsTheName(t *testing.T) {
	for name, want := range map[string]string{
		config.TopicRoot: "zendure2mqtt", "garage": "zendure2mqtt-garage", "home/zendure": "zendure2mqtt-home-zendure",
	} {
		if got := clientID(&config.Config{MQTTTopic: name}); got != want {
			t.Errorf("%s: client id %q, want %q", name, got, want)
		}
	}
}
