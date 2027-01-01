// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package coordinator

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"

	"github.com/SukramJ/go-zendure2mqtt/internal/catalog"
	"github.com/SukramJ/go-zendure2mqtt/internal/harender"
	"github.com/SukramJ/go-zendure2mqtt/internal/hass"
	"github.com/SukramJ/go-zendure2mqtt/internal/process"
	"github.com/SukramJ/go-zendure2mqtt/internal/source"
	"github.com/SukramJ/go-zendure2mqtt/internal/state"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/model"
)

// Onboarding offers the device actions of the diagnostics section: a
// unit's last report with what the bridge maps of each property, and a
// learn recording of what it reports while its user operates it. It
// satisfies go-bridgeui's Onboarding; the device is the unit's serial.
type Onboarding struct{ c *Coordinator }

// Onboarding returns the coordinator's device actions.
func (c *Coordinator) Onboarding() *Onboarding { return &Onboarding{c: c} }

// lastOf returns the unit's last report.
func (c *Coordinator) lastOf(sn string) (source.Device, *model.Report, error) {
	c.lastMu.Lock()
	lr, ok := c.last[sn]
	c.lastMu.Unlock()
	if !ok || lr.report == nil {
		if _, known := c.device(sn); !known {
			return source.Device{}, nil, fmt.Errorf("%w: %s", state.ErrUnknownDevice, sn)
		}
		return source.Device{}, nil, fmt.Errorf("%w: %s has not reported yet", state.ErrNotReady, sn)
	}
	return lr.dev, lr.report, nil
}

// DeviceProfile reads the unit's profile from its last report: every
// property and battery-pack value it reports, its value and what the
// bridge makes of it. The catalog (zendure.yaml) is the curation: a
// property with an entry and a platform becomes an entity, one with an
// entry but no platform only a state topic, and one without an entry is
// published raw under misc — unknown to the catalog.
func (o *Onboarding) DeviceProfile(ctx context.Context, device string) (string, diagreport.DeviceProfile, error) {
	dev, rep, err := o.c.lastOf(device)
	o.c.identify(diagreport.FromContext(ctx), dev)
	if err != nil {
		return "", diagreport.DeviceProfile{}, err
	}
	p := diagreport.DeviceProfile{Identity: []diagreport.Attr{
		{Key: "product", Value: rep.Product},
		{Key: "model", Value: dev.Model},
		{Key: "version", Value: strconv.Itoa(rep.Version)},
		{Key: "connection", Value: o.c.deps.Cfg.Connection},
		{Key: "packs", Value: strconv.Itoa(len(rep.PackData))},
	}}
	packs := packIndex(rep)
	for _, pt := range process.Resolve(rep, o.c.deps.Catalog) {
		capa := o.capability(dev, pt, packs)
		if capa.Coverage == diagreport.CoverageCurated {
			p.Known = true
		}
		p.Capabilities = append(p.Capabilities, capa)
	}
	return modelOf(dev, rep), p, nil
}

// modelOf names a unit's product type for the reports.
func modelOf(dev source.Device, rep *model.Report) string {
	if dev.Model != "" {
		return dev.Model
	}
	if rep != nil {
		return rep.Product
	}
	return ""
}

// packIndex numbers a report's battery packs in their report order, so
// a capability names a pack by position rather than by its serial.
func packIndex(rep *model.Report) map[string]int {
	out := map[string]int{}
	for i, pd := range rep.PackData {
		if sn, ok := pd["sn"].(string); ok {
			out[sn] = i + 1
		}
	}
	return out
}

// pointKey is a point's key in a profile and a recording.
func pointKey(p process.Point, packs map[string]int) string {
	key := p.Topic
	if p.Entry != nil {
		key = p.Entry.Property
	}
	if p.PackSN != "" {
		return "pack" + strconv.Itoa(packs[p.PackSN]) + "." + key
	}
	return key
}

// capability is one point of a device profile.
func (o *Onboarding) capability(dev source.Device, p process.Point, packs map[string]int) diagreport.Capability {
	c := diagreport.Capability{Key: pointKey(p, packs), Type: valueType(p.Value), Access: "read", Value: fmt.Sprint(p.Value)}
	if p.Entry == nil {
		c.Coverage = diagreport.CoverageUnknown
		c.Reason = "no catalog entry: published raw as " + p.Group + "/" + p.Topic + ", no entity"
		return c
	}
	e := p.Entry
	c.Name, c.Unit, c.Range = e.Name, e.Unit, rangeOf(*e)
	if e.Writable {
		c.Access = "readwrite"
	}
	for _, code := range slices.Sorted(maps.Keys(e.ValueMap)) {
		c.Values = append(c.Values, e.ValueMap[code])
	}
	switch {
	case p.Unmapped:
		c.Coverage, c.Reason = diagreport.CoverageUnknown, "value "+c.Value+" has no value_map entry"
		return c
	case e.Platform == "":
		c.Coverage, c.Reason = diagreport.CoverageSkipped, "catalog entry without a platform: state topic only"
		return c
	}
	c.Coverage, c.Mapping = diagreport.CoverageCurated, "zendure.yaml: "+e.Property
	if o.c.deps.HASS == nil {
		return c
	}
	r := harender.Renderer{Topics: o.c.topics, IdentityRoot: o.c.identity, Lang: o.c.deps.Cfg.Language}
	if ent, ok := r.Entity(dev, p); ok {
		c.Entities = []diagreport.Entity{{
			Platform:    string(ent.EntityPlatform),
			ObjectID:    hass.EntityObjectID(hass.DeviceName(dev, p.PackSN), p.Topic),
			DeviceClass: e.DeviceClass,
		}}
	}
	return c
}

// valueType names a JSON value's type.
func valueType(v any) string {
	switch v.(type) {
	case float64, int, int64:
		return "number"
	case bool:
		return "bool"
	case string:
		return "string"
	case nil:
		return ""
	default:
		return "object"
	}
}

// rangeOf renders a catalog entry's bounds as "min..max/step".
func rangeOf(e catalog.Entry) string {
	if e.Min == nil && e.Max == nil && e.Step == nil {
		return ""
	}
	num := func(v *float64) string {
		if v == nil {
			return ""
		}
		return strconv.FormatFloat(*v, 'g', -1, 64)
	}
	r := num(e.Min) + ".." + num(e.Max)
	if e.Step != nil {
		r += "/" + num(e.Step)
	}
	return r
}

// Watch feeds the unit's reports into a learn recording: every value
// that differs from the one before as a change. It only listens; it
// writes the unit nothing. The local backend polls every REFRESH; the
// cloud pushes each report, so its interval is zero.
func (o *Onboarding) Watch(_ context.Context, device string, rec *diagreport.Recorder) ([]diagreport.Attr, time.Duration, func(), error) {
	dev, rep, err := o.c.lastOf(device)
	if err != nil {
		return nil, 0, nil, err
	}
	rec.SetModel(modelOf(dev, rep))
	o.c.identify(rec, dev)
	packs := packIndex(rep)
	last := map[string]string{}
	var baseline []diagreport.Attr
	for _, p := range process.Resolve(rep, o.c.deps.Catalog) {
		k, v := pointKey(p, packs), fmt.Sprint(p.Value)
		last[k] = v
		baseline = append(baseline, diagreport.Attr{Key: k, Value: v})
	}
	// The poll and the read after a command report at the same time.
	var mu sync.Mutex
	stop := o.c.diag.watch(device, func(points []process.Point) {
		mu.Lock()
		defer mu.Unlock()
		for _, p := range points {
			k, v := pointKey(p, packs), fmt.Sprint(p.Value)
			if prev, seen := last[k]; !seen || prev != v {
				rec.Change(k, prev, v)
				last[k] = v
			}
		}
	})
	interval := o.c.deps.Cfg.RefreshDuration()
	if o.c.deps.Cfg.IsCloud() {
		interval = 0
	}
	return baseline, interval, stop, nil
}
