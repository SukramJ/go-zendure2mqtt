// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package coordinator

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"

	"github.com/SukramJ/go-zendure2mqtt/internal/diag"
	"github.com/SukramJ/go-zendure2mqtt/internal/process"
	"github.com/SukramJ/go-zendure2mqtt/internal/source"
)

// commandFollow is how long a command report stays open after the
// refusal, so the unit's next report and the log reach it. A test
// shortens it.
var commandFollow = 3 * time.Second

// commandHistory is the log before the refusal a command report starts
// with: the dispatch of the command.
const commandHistory = 30 * time.Second

// diagState is the coordinator's part of the reports: the open command
// reports and the learn recordings' watchers.
type diagState struct {
	mu sync.Mutex
	// commandOpen holds the serials with an open command report, "" for
	// every one the bridge does not know; a
	// refusal in the meantime reaches that report through its log.
	commandOpen map[string]bool
	// watchers receive a unit's resolved points for learn recordings.
	watchers  map[string]map[int]func([]process.Point)
	nextWatch int
}

// device returns the unit sn names, if the coordinator knows it.
func (c *Coordinator) device(sn string) (source.Device, bool) {
	c.snMu.RLock()
	defer c.snMu.RUnlock()
	d, ok := c.bySN[sn]
	return d, ok
}

// identify names the configuration's identifiers, dev's and its battery
// packs' serials in rec.
func (c *Coordinator) identify(rec *diagreport.Recorder, dev source.Device) {
	diag.IdentifyConfig(rec, c.deps.Cfg)
	ids := make([]string, 0, 4)
	for _, id := range []string{dev.SN, dev.DeviceName, dev.DeviceID, dev.Address} {
		if id != "" {
			ids = append(ids, id)
		}
	}
	c.lastMu.Lock()
	lr := c.last[dev.SN]
	c.lastMu.Unlock()
	if lr.report != nil {
		ids = append(ids, slices.Collect(maps.Keys(packIndex(lr.report)))...)
	}
	rec.Identify("device", ids...)
}

// reportCommand records a refused or failed `set`: the request, the
// typed cause, the property as the unit reports it a moment later and the
// log in between. One report per unit at a time, and one for all the serials
// the bridge does not know: anyone who may publish can name as many as they like.
func (c *Coordinator) reportCommand(sn, topic, payload, event string, err error) {
	if c.deps.Reports == nil || err == nil {
		return
	}
	dev, known := c.device(sn)
	open := sn
	if !known {
		open = ""
	}
	c.diag.mu.Lock()
	if c.diag.commandOpen[open] {
		c.diag.mu.Unlock()
		return
	}
	if c.diag.commandOpen == nil {
		c.diag.commandOpen = map[string]bool{}
	}
	c.diag.commandOpen[open] = true
	c.diag.mu.Unlock()

	rec := c.deps.Reports.Begin(diagreport.KindCommand, diagreport.Begin{
		Subject: sn, Model: dev.Model, Trigger: "set", History: commandHistory, KeepLog: true,
	})
	if !known {
		dev.SN = sn
	}
	c.identify(rec, dev)
	st := rec.Step(diag.StepSet,
		diagreport.Attr{Key: "topic", Value: topic},
		diagreport.Attr{Key: "payload", Value: payload},
		diagreport.Attr{Key: "event", Value: event})
	st.End(err)
	leaf := topic[strings.LastIndex(topic, "/")+1:]
	go func() {
		time.Sleep(commandFollow)
		if s, ok := c.readback(sn, leaf); ok {
			rec.Section(s)
		}
		rec.Finish(err)
		c.diag.mu.Lock()
		delete(c.diag.commandOpen, open)
		c.diag.mu.Unlock()
	}()
}

// readback is the property a command named as the unit's last report has
// it: what the unit accepted, not what it physically did.
func (c *Coordinator) readback(sn, leaf string) (diagreport.Section, bool) {
	c.lastMu.Lock()
	lr, ok := c.last[sn]
	c.lastMu.Unlock()
	if !ok || lr.report == nil {
		return diagreport.Section{}, false
	}
	for _, p := range process.Resolve(lr.report, c.deps.Catalog) {
		if p.Topic != leaf || p.PackSN != "" {
			continue
		}
		attrs := []diagreport.Attr{{Key: "topic", Value: p.Topic}, {Key: "value", Value: fmt.Sprint(p.Value)}}
		if p.Entry != nil {
			attrs = append(attrs,
				diagreport.Attr{Key: "property", Value: p.Entry.Property},
				diagreport.Attr{Key: "writable", Value: fmt.Sprint(p.Entry.Writable)})
		}
		if lr.report.Timestamp > 0 {
			attrs = append(attrs, diagreport.Attr{Key: "report_timestamp", Value: fmt.Sprint(lr.report.Timestamp)})
		}
		return diagreport.Section{
			Source: "zendure", Title: "Property after the command", Attrs: attrs,
			Text: "The value of the unit's last report a few seconds after the command. It says what the unit reported, not what it physically did; the cloud backend has no read of its own and waits for the unit's next report.",
		}, true
	}
	return diagreport.Section{}, false
}

// watch registers fn for every resolved report of the unit sn and returns
// the func that removes it.
func (s *diagState) watch(sn string, fn func([]process.Point)) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.watchers == nil {
		s.watchers = map[string]map[int]func([]process.Point){}
	}
	if s.watchers[sn] == nil {
		s.watchers[sn] = map[int]func([]process.Point){}
	}
	s.nextWatch++
	id := s.nextWatch
	s.watchers[sn][id] = fn
	return func() {
		s.mu.Lock()
		delete(s.watchers[sn], id)
		s.mu.Unlock()
	}
}

// notify hands the unit's points to its watchers.
func (s *diagState) notify(sn string, points []process.Point) {
	s.mu.Lock()
	fns := make([]func([]process.Point), 0, len(s.watchers[sn]))
	for _, fn := range s.watchers[sn] {
		fns = append(fns, fn)
	}
	s.mu.Unlock()
	for _, fn := range fns {
		fn(points)
	}
}
