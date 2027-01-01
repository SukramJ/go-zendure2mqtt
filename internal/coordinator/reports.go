// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package coordinator

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/SukramJ/go-zendure2mqtt/internal/process"
	"github.com/SukramJ/go-zendure2mqtt/internal/source"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/model"
)

// This file keeps what the units have reported. A report may have only some of
// a unit's properties. Everything that describes the unit as a whole, its
// device document above all, is made from what it has reported so far:
// Home Assistant removes an entity its document no longer names.

// packGone is how long a battery pack may be missing from reports that have
// other packs before its values are cleared.
const packGone = 24 * time.Hour

// packState is one battery pack of a unit.
type packState struct {
	seen time.Time
	// topics are the pack's status items the broker may hold.
	topics map[string]struct{}
}

// take adds report to what the unit has reported and returns that, with the
// topics of the packs that are gone. ok is false for a report the bridge asked
// for before the one it took last: polls and the read after a write run side by
// side, and its values are older.
func (c *Coordinator) take(dev source.Device, report *model.Report) (whole *model.Report, gone []string, ok bool) {
	now := c.now()
	c.lastMu.Lock()
	defer c.lastMu.Unlock()
	before := c.last[dev.SN]
	if !report.Requested.IsZero() && before.report != nil && report.Requested.Before(before.report.Requested) {
		return nil, nil, false
	}
	packs := c.packs[dev.SN]
	if packs == nil {
		packs = map[string]*packState{}
		c.packs[dev.SN] = packs
	}
	whole = merged(before.report, report)
	for _, p := range report.PackData {
		if sn, _ := p["sn"].(string); sn != "" {
			packOf(packs, sn).seen = now
		}
	}
	if len(report.PackData) > 0 {
		for sn, p := range packs {
			if now.Sub(p.seen) < packGone {
				continue
			}
			gone = slices.AppendSeq(gone, maps.Keys(p.topics))
			delete(packs, sn)
			whole.PackData = slices.DeleteFunc(whole.PackData, func(d map[string]any) bool { return d["sn"] == sn })
			c.logger.Info("coordinator.pack_gone", slog.String("sn", dev.SN), slog.String("pack", sn),
				slog.String("hint", "the unit has not reported it for a day; its values are cleared, its device stays in Home Assistant; deleted there, it can come back until the bridge has been restarted"))
		}
	}
	c.last[dev.SN] = lastReport{dev: dev, report: whole}
	return whole, gone, true
}

// packOf returns the state of the pack sn, made when it is new.
func packOf(packs map[string]*packState, sn string) *packState {
	p, ok := packs[sn]
	if !ok {
		p = &packState{topics: map[string]struct{}{}}
		packs[sn] = p
	}
	return p
}

// notePackTopics remembers the topics of the packs in points.
func (c *Coordinator) notePackTopics(sn string, points []process.Point) {
	c.lastMu.Lock()
	defer c.lastMu.Unlock()
	for _, p := range points {
		if p.PackSN != "" {
			packOf(c.packs[sn], p.PackSN).topics[c.topics.StateTopic(sn, p)] = struct{}{}
		}
	}
}

// merged is before with what report has, in maps of its own: readers hold on to
// both.
func merged(before, report *model.Report) *model.Report {
	out := *report
	if before == nil {
		out.PackData = slices.Clone(report.PackData)
		return &out
	}
	out.Properties = join(before.Properties, report.Properties)
	if out.Product == "" {
		out.Product = before.Product
	}
	out.PackData = slices.Clone(before.PackData)
	for _, p := range report.PackData {
		i := slices.IndexFunc(out.PackData, func(d map[string]any) bool { return d["sn"] == p["sn"] })
		if i < 0 {
			out.PackData = append(out.PackData, p)
			continue
		}
		out.PackData[i] = join(out.PackData[i], p)
	}
	return &out
}

// join is a with b over it.
func join(a, b map[string]any) map[string]any {
	out := make(map[string]any, max(len(a), len(b)))
	maps.Copy(out, a)
	maps.Copy(out, b)
	return out
}

// --- what an earlier run left on the broker ---------------------------------

// tidy brings the topics of an earlier run in order, once per process and with
// the connection up: `online` of a unit that is no longer there becomes false,
// the evcc profile's topics go while EVCC_ENABLE is off, and the packs the
// broker has values of are watched as if they had just reported. What fails is
// tried again with the next connection or session.
func (c *Coordinator) tidy() {
	if !c.running.Load() || c.brokerAway() {
		return
	}
	units := c.units()
	if len(units) == 0 || !c.tidying.CompareAndSwap(false, true) {
		return // the cloud has not said yet which units there are
	}
	go func() {
		defer c.tidying.Store(false)
		if !c.deps.Cfg.EVCCEnable {
			for _, sn := range units {
				c.clearProfile(c.runCtx, sn)
			}
		}
		if !c.retired.Load() && c.watchKnownPacks(c.runCtx, units) == nil && c.retireFormer(c.runCtx, units) == nil {
			c.retired.Store(true)
		}
	}()
}

// units are the serials of the units the bridge knows.
func (c *Coordinator) units() []string {
	c.snMu.RLock()
	defer c.snMu.RUnlock()
	return slices.Sorted(maps.Keys(c.bySN))
}

// statusRoot is `<name>/status/`.
func (c *Coordinator) statusRoot() string { return strings.TrimSuffix(c.topics.Status("x"), "x") }

// retireFormer sets the `online` item of every unit this instance served
// before and no longer does to false. Its last run ended with true, so it would
// show its last values as live. The user deletes the device.
func (c *Coordinator) retireFormer(ctx context.Context, units []string) error {
	online, err := c.collectRetained(ctx, c.statusRoot()+"+/online")
	if err != nil {
		return err
	}
	for topic, body := range online {
		sn := strings.Split(strings.TrimPrefix(topic, c.statusRoot()), "/")[0]
		if slices.Contains(units, sn) || !strings.Contains(string(body), "true") {
			continue
		}
		c.publishState(ctx, c.topics.Online(sn), false)
		c.logger.Info("coordinator.former_unit_offline", slog.String("sn", sn),
			slog.String("hint", "this unit is no longer configured or listed; delete its device in Home Assistant if it is gone"))
	}
	return nil
}

// watchKnownPacks starts the time of every pack the broker has values of.
func (c *Coordinator) watchKnownPacks(ctx context.Context, units []string) error {
	root := c.statusRoot()
	known, err := c.collectRetained(ctx, root+"+/battery/+/+")
	if err != nil {
		return err
	}
	now := c.now()
	c.lastMu.Lock()
	defer c.lastMu.Unlock()
	for topic := range known {
		levels := strings.Split(strings.TrimPrefix(topic, root), "/")
		if len(levels) != 4 || !slices.Contains(units, levels[0]) {
			continue
		}
		if c.packs[levels[0]] == nil {
			c.packs[levels[0]] = map[string]*packState{}
		}
		p := packOf(c.packs[levels[0]], levels[2])
		p.topics[topic] = struct{}{}
		if p.seen.IsZero() {
			p.seen = now
		}
	}
	return nil
}
