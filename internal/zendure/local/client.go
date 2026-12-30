// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

// Package local implements the local Zendure transport: the device's
// on-board HTTP API as documented by the zenSDK
// (GET /properties/report, POST /properties/write). No authentication is
// required on the LAN.
package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/model"
)

// DefaultHTTPTimeout bounds a single request to a device.
const DefaultHTTPTimeout = 10 * time.Second

// NewHTTPClient returns the client every request to a device goes through. It
// follows no redirect: the answer comes from an unauthenticated peer, and
// following it would send the request — a write with its body included — to an
// address the operator did not configure. The redirect is the answer then, and
// fails as a [StatusError].
func NewHTTPClient() *http.Client {
	return &http.Client{
		Timeout:       DefaultHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// maxBodyBytes caps a device HTTP response. Real reports are a few KB; the
// client Timeout bounds duration but not bytes, so without this a malfunctioning
// or spoofed LAN peer (the transport is unauthenticated plain HTTP) could stream
// gigabytes into memory and OOM the daemon.
const maxBodyBytes = 4 << 20 // 4 MiB

// FetchReport performs GET http://<host>/properties/report and parses it.
func FetchReport(ctx context.Context, hc *http.Client, host string) (*model.Report, error) {
	url := fmt.Sprintf("http://%s/properties/report", host)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("local: build request: %w", err)
	}
	requested := time.Now()
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("local: GET %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("local: read body: %w", err)
	}
	if len(body) > maxBodyBytes {
		return nil, badResponse{fmt.Errorf("local: GET %s: response exceeds %d bytes", url, maxBodyBytes)}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &StatusError{Method: http.MethodGet, URL: url, Status: resp.StatusCode}
	}
	rep, err := model.ParseReport(body)
	if err != nil {
		return nil, badResponse{err}
	}
	rep.Requested = requested
	return rep, nil
}

// WriteProperties performs POST http://<host>/properties/write with the
// {sn, properties} body the device expects.
func WriteProperties(ctx context.Context, hc *http.Client, host, sn string, props map[string]any) error {
	url := fmt.Sprintf("http://%s/properties/write", host)
	payload, err := json.Marshal(model.WriteRequest{SN: sn, Properties: props})
	if err != nil {
		return fmt.Errorf("local: marshal write: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("local: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("local: POST %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBodyBytes))
	if resp.StatusCode != http.StatusOK {
		return &StatusError{Method: http.MethodPost, URL: url, Status: resp.StatusCode}
	}
	return nil
}

// ErrBadResponse classes a device answer the bridge cannot use: too large
// or not a report.
var ErrBadResponse = errors.New("local: bad response")

// badResponse marks err as [ErrBadResponse] and keeps its text.
type badResponse struct{ err error }

func (e badResponse) Error() string   { return e.err.Error() }
func (e badResponse) Unwrap() []error { return []error{ErrBadResponse, e.err} }

// StatusError is a device's HTTP answer other than success.
type StatusError struct {
	Method string
	URL    string
	Status int
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("local: %s %s: status %d", e.Method, e.URL, e.Status)
}
