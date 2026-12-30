// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package coordinator

import (
	"fmt"
	"strings"
	"testing"

	"github.com/SukramJ/go-zendure2mqtt/internal/process"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/model"
)

// A unit whose every report has new property names and new packs stops adding
// topics and Home Assistant devices, before and after a reconnect, and its own
// values go on.
func TestReportsAddABoundedNumberOfTopics(t *testing.T) {
	rig := newCommandRig(t)
	const perReport = 20
	const reports = 2 * process.MaxUnknownProperties / perReport
	for i := range reports {
		props := map[string]any{"electricLevel": float64(i)}
		packs := make([]map[string]any, 0, perReport)
		for j := range perReport {
			props[fmt.Sprintf("p%d_%d", i, j)] = float64(1)
			packs = append(packs, map[string]any{
				"sn": fmt.Sprintf("P%d-%d", i, j), "socLevel": float64(50), fmt.Sprintf("q%d_%d", i, j): float64(1),
			})
		}
		rig.coord.publish(t.Context(), goldenUnit(), &model.Report{SN: goldenUnit().SN, Properties: props, PackData: packs})
	}
	rig.coord.PublishOnline(t.Context())

	misc, packTopics, documents := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, p := range rig.broker.publishes() {
		switch {
		case strings.Contains(p.Topic, "/misc/"):
			misc[p.Topic] = true
		case strings.Contains(p.Topic, "/battery/"):
			packTopics[p.Topic] = true
		case strings.HasPrefix(p.Topic, "homeassistant/device/"):
			documents[p.Topic] = true
		}
	}
	if len(misc) != process.MaxUnknownProperties {
		t.Errorf("%d misc topics, want %d", len(misc), process.MaxUnknownProperties)
	}
	if n, limit := len(packTopics), process.MaxPacks*(1+process.MaxUnknownPackProperties); n > limit {
		t.Errorf("%d pack topics, want at most %d", n, limit)
	}
	if len(documents) != process.MaxPacks+1 {
		t.Errorf("%d documents, want the unit's and %d packs'", len(documents), process.MaxPacks)
	}
	b, _ := rig.broker.retainedPayload(testName + "/status/" + goldenUnit().SN + "/now/electric_level")
	if !strings.Contains(string(b), fmt.Sprintf(`"val":%d`, reports-1)) {
		t.Errorf("electric_level = %s, want the last report's", b)
	}
	if n := strings.Count(rig.logs.String(), "coordinator.report_limit"); n != 2 {
		t.Errorf("%d lines about a limit, want one for the properties and one for the packs", n)
	}
}

// The evcc profile keeps the properties it reads and no others.
func TestEVCCKeepsItsOwnPropertiesOnly(t *testing.T) {
	r := newEVCCRig(t)
	props := discharging()
	for i := range 100 {
		props[fmt.Sprintf("p%d", i)] = float64(1)
	}
	r.report(t, props)
	if n := len(r.coord.evcc.units[goldenUnit().SN].props); n != len(discharging()) {
		t.Errorf("the profile keeps %d properties, want %d", n, len(discharging()))
	}
}
