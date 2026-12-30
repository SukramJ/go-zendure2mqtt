// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package process_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/SukramJ/go-zendure2mqtt/internal/process"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/model"
)

func TestLimiterKeepsTheFirstNames(t *testing.T) {
	cat := loadCatalog(t)
	var l process.Limiter

	first := map[string]any{"sn": "x", "known": float64(1)}
	if _, reached := l.Limit("A", &model.Report{Properties: first}, cat); len(reached) != 0 {
		t.Fatalf("an ordinary report reached %v", reached)
	}
	many := map[string]any{"known": float64(2), "electricLevel": float64(3)}
	for i := range 2 * process.MaxUnknownProperties {
		many[fmt.Sprintf("extra%04d", i)] = float64(i)
	}
	rep, reached := l.Limit("A", &model.Report{SN: "A", Product: "p", Properties: many}, cat)
	if len(reached) != 1 || reached[0].Limit != process.MaxUnknownProperties {
		t.Errorf("reached = %v, want the one limit", reached)
	}
	// The catalogued property comes on top.
	if n := len(rep.Properties); n != process.MaxUnknownProperties+1 {
		t.Errorf("%d properties kept, want %d", n, process.MaxUnknownProperties+1)
	}
	if rep.Properties["known"] != float64(2) || rep.Properties["electricLevel"] != float64(3) {
		t.Error("a name of an earlier report or of the catalog was dropped")
	}
	if rep.SN != "A" || rep.Product != "p" || len(many) != 2*process.MaxUnknownProperties+2 {
		t.Error("the rest of the report, or the caller's report, changed")
	}
	if _, reached := l.Limit("A", &model.Report{Properties: many}, cat); len(reached) != 0 {
		t.Errorf("the limit was reported again: %v", reached)
	}
	// Every unit has limits of its own.
	if rep, _ := l.Limit("B", &model.Report{Properties: map[string]any{"other": float64(1)}}, cat); len(rep.Properties) != 1 {
		t.Error("one unit's names counted for another")
	}
}

func TestLimiterBoundsNamesAndValues(t *testing.T) {
	cat := loadCatalog(t)
	long := strings.Repeat("x", process.MaxValueLen+1)
	nested := make([]any, process.MaxValueLen+1)
	var l process.Limiter
	rep, reached := l.Limit("A", &model.Report{
		Properties: map[string]any{
			strings.Repeat("n", process.MaxPropertyNameLen+1): float64(1),
			strings.Repeat("n", process.MaxPropertyNameLen):   float64(1),
			"text": long, "list": nested, "object": map[string]any{"a": long},
			"electricLevel": long,
			"short":         strings.Repeat("x", process.MaxValueLen),
		},
	}, cat)
	if len(rep.Properties) != 2 || len(reached) != 2 {
		t.Errorf("kept %d properties, reached %v; want 2 and 2", len(rep.Properties), reached)
	}
}
