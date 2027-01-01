// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package coordinator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"sukramj.dev/go-hamqtt/publisher"

	"github.com/SukramJ/go-zendure2mqtt/internal/evcc"
	"github.com/SukramJ/go-zendure2mqtt/internal/evccstore"
	"github.com/SukramJ/go-zendure2mqtt/internal/source"
	"github.com/SukramJ/go-zendure2mqtt/internal/state"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/model"
)

// This file is the I/O half of the shared evcc profile (internal/evcc is the
// pure half, docs/evcc.md the contract): it publishes the `evcc` item group
// beside every report and turns a batterymode command into property writes.
//
// A battery mode is a state the bridge holds, not a property of the unit:
// `holddischarge`, `charge` and `discharge` overwrite the unit's acMode/
// inputLimit/outputLimit/smartMode, and `normal` writes back exactly what they
// were before the first of them. `holddischarge` is the unit's own settings with
// outputLimit 0 and smartMode 1, so after one of the other two it writes back the
// charging side.
//
// The bridge holds a mode from the moment it is about to write it until the
// unit has confirmed the write that restores the earlier settings. What
// confirms a write depends on the transport
// ([source.Controller.WritesConfirmed]): the unit's answer to it, or, where a
// write has none, a report that shows the settings. A write without a
// confirmation may have arrived, so it changes neither end of that. The
// state is on disk (internal/evccstore) before the unit is written to, so a
// restart goes on where the bridge stopped, the timeout included. Without a
// file the bridge restores the settings when it stops.

// evccPlane is the per-unit battery-mode state.
type evccPlane struct {
	// mu guards units, not what is in them; see evccUnit.mu.
	mu    sync.Mutex
	units map[string]*evccUnit
	now   func() time.Time
	// stopping refuses a new mode: [Coordinator.stopEVCC] would not see it.
	stopping atomic.Bool

	// written is when the last write to a unit was over, by serial: answered, or
	// given up on: the bridge waits no longer for it. In memory only, no request is
	// older than the process. It has a lock of its own, because a mode writes
	// under evccUnit.mu.
	writtenMu sync.Mutex
	written   map[string]time.Time
}

// evccUnit is one unit's profile state.
type evccUnit struct {
	// mu guards the rest. Every mode change runs under it, its write included,
	// so two commands for one unit can never interleave their writes. Another
	// unit is not held up by one that does not answer.
	mu sync.Mutex
	// props merges the profile's properties of every report, so a cloud
	// report that carries only the changed ones still leaves the full picture.
	// A property whose last write is not confirmed is missing until a report
	// has it. [Coordinator.inOrder] keeps out what a report may have from before
	// a write. One the unit sent on its own cannot be told apart: the code knows
	// neither whose clock its timestamp is nor what its message id refers to.
	props map[string]any
	// wanted is the battery mode last accepted, applied the same once the
	// unit has confirmed it and "" before.
	wanted, applied evcc.Mode
	// saved is the controlled properties as they were before the first
	// mode other than normal; nil while nothing is owed to the unit. With it,
	// a wanted `normal` is owed.
	saved map[string]any
	// sent are the properties the bridge has written, or tried to, since
	// saved was taken. `normal` writes them back whatever the unit reports —
	// a report may have been read before the write arrived — and no others: a
	// change to those is somebody else's choice. [Coordinator.settle] takes out
	// what reports have shown at its earlier value: where only reports confirm a
	// write, and the charging side that `holddischarge` gave back.
	sent map[string]bool
	// lastCmd is when evcc last sent a batterymode, for the fallback.
	lastCmd time.Time
	// lastTry is when the last write that restores saved was made.
	lastTry time.Time

	// known is false while nothing says whether an earlier process left the
	// unit in a mode: there is no file for it, and it has not reported settings
	// of its own yet.
	known bool
	// disk is what the unit's file says, unsaved whether it is behind.
	disk    evccstore.State
	unsaved bool
}

func newEVCCPlane() *evccPlane {
	return &evccPlane{units: map[string]*evccUnit{}, now: time.Now, written: map[string]time.Time{}}
}

// write is every write to a unit, from a battery mode or a `set`. It keeps the
// time for [Coordinator.inOrder].
func (c *Coordinator) write(ctx context.Context, dev source.Device, props map[string]any) error {
	err := c.deps.Backend.Write(ctx, dev, props)
	if p := c.evcc; p != nil {
		p.writtenMu.Lock()
		p.written[dev.SN] = p.now()
		p.writtenMu.Unlock()
	}
	return err
}

// inOrder is report, without the settings a battery mode writes when the bridge
// asked for it before the last write to the unit was over: they may be from
// before that write. Polls and the read after a write run side by side, so such
// a report can even come after a newer one. One nobody asked for stays as it is.
func (c *Coordinator) inOrder(sn string, report *model.Report) *model.Report {
	if report == nil || report.Requested.IsZero() {
		return report
	}
	p := c.evcc
	p.writtenMu.Lock()
	written, ok := p.written[sn]
	p.writtenMu.Unlock()
	if !ok || report.Requested.After(written) {
		return report
	}
	out := *report
	out.Properties = evcc.WithoutControlled(report.Properties)
	return &out
}

// evccUnit returns sn's state, read from its file the first time.
func (c *Coordinator) evccUnit(sn string) *evccUnit {
	c.evcc.mu.Lock()
	defer c.evcc.mu.Unlock()
	u, ok := c.evcc.units[sn]
	if ok {
		return u
	}
	u = &evccUnit{props: map[string]any{}, wanted: evcc.ModeNormal, applied: evcc.ModeNormal, sent: map[string]bool{}}
	c.evcc.units[sn] = u
	if c.store == nil {
		return u
	}
	st, found, err := c.store.Load(sn, c.deps.Catalog)
	if err != nil {
		kept, asideErr := c.store.SetAside(sn)
		attrs := []any{slog.String("sn", sn), slog.String("err", err.Error()), slog.String("kept_as", kept)}
		if asideErr != nil {
			attrs = append(attrs, slog.String("not_kept", asideErr.Error()))
		}
		c.logger.Warn("coordinator.evcc_state_unreadable", attrs...)
	}
	if !found {
		return u
	}
	u.known, u.disk = true, st
	u.wanted, u.applied, u.lastCmd = st.Wanted, st.Applied, st.LastCommand
	if len(st.Restore) == 0 {
		return u
	}
	u.saved = make(map[string]any, len(st.Restore))
	for k, v := range st.Restore {
		u.saved[k] = v
	}
	for _, k := range st.Sent {
		u.sent[k] = true
	}
	c.logger.Info("coordinator.evcc_batterymode_resumed", slog.String("sn", sn),
		slog.String("wanted", string(st.Wanted)), slog.String("applied", string(st.Applied)))
	if !c.deps.Cfg.EVCCEnable {
		c.logger.Info("coordinator.evcc_disabled_while_held", slog.String("sn", sn))
		u.wanted, u.applied = evcc.ModeNormal, "" // nobody is left to send it
	}
	return u
}

// persistEVCC brings u to its file. A failure is logged once and tried again
// by the fallback loop; the mode goes on without it, and is then undone when
// the bridge stops ([Coordinator.stopEVCC]). Callers hold u.mu.
func (c *Coordinator) persistEVCC(sn string, u *evccUnit) {
	st := evccstore.State{Wanted: u.wanted, Applied: u.applied}
	if u.saved != nil {
		st.LastCommand = u.lastCmd.UTC()
		st.Sent = slices.Sorted(maps.Keys(u.sent))
		st.Restore = make(map[string]int, len(u.saved))
		for k, v := range u.saved {
			if n, ok := v.(int); ok {
				st.Restore[k] = n
			}
		}
	}
	// Only the timeout reads the time of the last command, and only roughly, so
	// a repeated mode costs a write to the disk once per quarter of it.
	timeout := c.deps.Cfg.EVCCBatteryModeTimeoutDuration()
	same := u.disk.Wanted == st.Wanted && u.disk.Applied == st.Applied &&
		maps.Equal(u.disk.Restore, st.Restore) && slices.Equal(u.disk.Sent, st.Sent) &&
		(timeout == 0 || st.LastCommand.Sub(u.disk.LastCommand).Abs() < timeout/4)
	if same {
		u.unsaved = false
		return
	}
	if c.store == nil {
		u.unsaved = true // said once at the start
		return
	}
	err := c.store.Save(sn, st)
	if err != nil {
		if !u.unsaved {
			c.logger.Warn("coordinator.evcc_state_not_saved", slog.String("sn", sn), slog.String("err", err.Error()),
				slog.String("hint", "a crash while a battery mode other than normal is active would lose the settings normal restores"))
		}
		u.unsaved = true
		return
	}
	if u.unsaved {
		c.logger.Info("coordinator.evcc_state_saved", slog.String("sn", sn))
	}
	u.disk, u.unsaved = st, false
}

// mayForce reports whether the bridge may write a mode other than normal to u.
// What it could not save must not leave a file behind that says the unit runs on
// its own settings: after a crash the next start would take the mode's for them.
// So that file goes, and if it cannot, the mode is refused.
func (c *Coordinator) mayForce(sn string, u *evccUnit) error {
	if c.store == nil || !u.unsaved || len(u.disk.Restore) > 0 {
		return nil
	}
	if err := c.store.Remove(sn); err != nil {
		return fmt.Errorf("%w: %w", errNotSaved, err)
	}
	u.disk = evccstore.State{}
	return nil
}

// leftForced reports whether an earlier process may have left the unit in a
// mode: nothing is known of it, and its settings are those of a mode.
func (c *Coordinator) leftForced(u *evccUnit) bool {
	return !u.known && evcc.Forced(u.props, c.deps.Cfg.ChargeActiveW())
}

// modeTarget is what mode has to write to u: [evcc.Target], and for
// `holddischarge` the charging side the bridge still owes the unit.
func (c *Coordinator) modeTarget(u *evccUnit, mode evcc.Mode) (map[string]any, error) {
	target, err := evcc.Target(mode, u.props, c.deps.Cfg.ChargeActiveW())
	if err == nil && mode == evcc.ModeHoldDischarge {
		err = evcc.GiveBack(target, u.saved, u.sent)
	}
	return target, err
}

// unitHas is what u reports, without the settings of target whose report may be
// from before the bridge wrote them: on a change of mode those it has written and
// still owes. One that the mode before has set to the same value stays, provided
// that mode is confirmed; a unit that reports only changes would not report it
// again. While evcc repeats a mode the reports count: [Coordinator.writeMode]
// dropped what was known before the write, and a report since then is taken as
// newer.
func (c *Coordinator) unitHas(u *evccUnit, mode evcc.Mode, target map[string]any) map[string]any {
	if u.wanted == mode {
		return u.props
	}
	var before map[string]any
	if u.applied == u.wanted {
		// Without a target nothing counts as set, and all of it is written.
		before, _ = c.modeTarget(u, u.wanted)
	}
	has := maps.Clone(u.props)
	for k := range evcc.Diff(target, before) {
		if u.sent[k] {
			delete(has, k)
		}
	}
	return has
}

// settle draws from the unit's reports what they say about the settings owed to
// it.
//
// A setting that a report shows at its earlier value is no longer owed, so
// `normal` does not write it again. That matters for a unit that reports a
// setting only when it changes: it would never confirm the same value twice.
// Only while a mode other than normal is not confirmed yet do reports settle
// nothing, they may be from before it.
//
// On a transport whose writes have an answer that is needed only for the
// charging side during `holddischarge`, which is the unit's own again: a change
// somebody makes to it then stays. It takes a report that has the setting and not
// just the answer, because one read before the write arrived may still come, and
// its values must not pass for the unit's own.
func (c *Coordinator) settle(sn string, u *evccUnit, report *model.Report) {
	answered := c.deps.Backend.WritesConfirmed()
	shown := u.props
	if answered { // u.props has the answers too
		if report == nil {
			return
		}
		shown = report.Properties
	}
	if u.saved == nil || (u.applied == "" && u.wanted != evcc.ModeNormal) || (answered && u.applied != evcc.ModeHoldDischarge) {
		return
	}
	owed, changed := false, false
	for k := range u.sent {
		if answered && !evcc.ChargingSide(k) {
			continue
		}
		v, ok := u.saved[k]
		switch {
		case !ok: // never reported, so nothing to restore
		case evcc.Diff(map[string]any{k: v}, shown) == nil:
			delete(u.sent, k)
			changed = true
		default:
			owed = true
		}
	}
	switch {
	case !owed && u.wanted == evcc.ModeNormal:
		c.restored(sn, u)
	case changed:
		c.persistEVCC(sn, u)
	}
}

// restored ends the last mode: the unit has its own settings again.
func (c *Coordinator) restored(sn string, u *evccUnit) {
	u.applied, u.saved = evcc.ModeNormal, nil
	clear(u.sent)
	c.persistEVCC(sn, u)
}

// publishEVCC takes up a report: it confirms what was written, and publishes
// the profile values the report yields and the unit's battery mode. With
// EVCC_ENABLE off it only follows a unit that is still owed its settings.
func (c *Coordinator) publishEVCC(ctx context.Context, dev source.Device, report *model.Report) {
	u := c.evccUnit(dev.SN)
	u.mu.Lock()
	if !c.deps.Cfg.EVCCEnable && u.saved == nil {
		u.mu.Unlock()
		return
	}
	report = c.inOrder(dev.SN, report)
	if report != nil {
		evcc.Merge(u.props, report.Properties)
	}
	switch {
	case !u.known && evcc.Complete(u.props) && !c.leftForced(u):
		// The unit runs on settings of its own: from here on the file says
		// whether the bridge holds a mode.
		u.known = true
		c.persistEVCC(dev.SN, u)
	case u.applied == "" && u.wanted != evcc.ModeNormal:
		// The unconfirmed write has arrived if the unit reports it all.
		if target, err := c.modeTarget(u, u.wanted); err == nil && evcc.Diff(target, u.props) == nil {
			u.applied = u.wanted
			c.persistEVCC(dev.SN, u)
		}
	}
	c.settle(dev.SN, u, report)
	values := evcc.Derive(u.props)
	mode := c.shownMode(u)
	u.mu.Unlock()
	if !c.deps.Cfg.EVCCEnable {
		return
	}

	for _, v := range values {
		c.publishState(ctx, c.topics.EVCCStatus(dev.SN, v.Role, v.Key), v.Value)
	}
	c.showMode(ctx, dev.SN, values, mode)
}

// shownMode is the battery mode to publish: the one the unit is in, or
// [evcc.StatusUnknown] while the bridge cannot tell.
func (c *Coordinator) shownMode(u *evccUnit) evcc.Mode {
	if u.applied == "" || c.leftForced(u) {
		return evcc.StatusUnknown
	}
	return u.applied
}

// showMode publishes a unit's battery mode, and hands it with the values to
// the web UI. With EVCC_ENABLE off there is nothing to show: the bridge only
// ends a mode of the time before.
func (c *Coordinator) showMode(ctx context.Context, sn string, values []evcc.Value, mode evcc.Mode) {
	if !c.deps.Cfg.EVCCEnable {
		return
	}
	c.publishState(ctx, c.topics.EVCCStatus(sn, evcc.RoleBattery, evcc.KeyBatteryMode), string(mode))
	c.mirrorEVCC(sn, values, mode)
}

// mirrorEVCC hands a unit's profile values to the web UI store, labelled in
// the configured language.
func (c *Coordinator) mirrorEVCC(sn string, values []evcc.Value, mode evcc.Mode) {
	if c.deps.State == nil {
		return
	}
	values = append(slices.Clip(values), evcc.Value{
		Item: evcc.Item{Role: evcc.RoleBattery, Key: evcc.KeyBatteryMode}, Value: string(mode),
	})
	entries := make([]state.Entry, 0, len(values))
	for _, v := range values {
		entries = append(entries, state.Entry{
			Group: evcc.Group,
			Topic: evcc.Group + "/" + v.String(),
			Name:  v.Name(c.deps.Cfg.Language),
			Unit:  v.Unit(),
			Value: v.Value,
		})
	}
	c.deps.State.SetEVCC(sn, entries)
}

// clearProfile clears the profile's topics of the unit sn, for a bridge whose
// EVCC_ENABLE was switched off.
func (c *Coordinator) clearProfile(ctx context.Context, sn string) {
	for _, i := range evcc.StatusItems() {
		c.publishState(ctx, c.topics.EVCCStatus(sn, i.Role, i.Key), nil)
	}
}

// handleEVCCSet routes one evcc command. Route: `<name>/set/<sn>/evcc/<role>/<key>`,
// so the wildcards are the serial, the role and the key.
func (c *Coordinator) handleEVCCSet(ctx context.Context, cmd publisher.Command, v publisher.SetValue) {
	if len(cmd.Wildcards) != 3 {
		return
	}
	sn, role, key := cmd.Wildcards[0], cmd.Wildcards[1], cmd.Wildcards[2]
	if err := c.applyEVCCSet(ctx, sn, role, key, v); err != nil {
		c.rejectSet(ctx, sn, cmd.Topic, string(cmd.Payload), err)
	}
}

// applyEVCCSet applies one evcc profile command to the device sn, from MQTT
// ([Coordinator.handleEVCCSet]) or the web UI ([Coordinator.Write]).
func (c *Coordinator) applyEVCCSet(ctx context.Context, sn, role, key string, v publisher.SetValue) error {
	if role != evcc.RoleBattery || key != evcc.KeyBatteryMode {
		return &setError{event: "coordinator.evcc_not_writable", kind: state.ErrNotWritable}
	}
	c.snMu.RLock()
	dev, ok := c.bySN[sn]
	c.snMu.RUnlock()
	if !ok {
		return &setError{event: "coordinator.set_unknown_device", kind: state.ErrUnknownDevice, attrs: []slog.Attr{slog.String("sn", sn)}}
	}
	if v.Structured() {
		return &setError{event: "coordinator.set_rejected", kind: state.ErrInvalidValue, attrs: []slog.Attr{slog.String("evcc", key)}}
	}
	mode, err := evcc.ParseMode(v.Text)
	if err != nil {
		return &setError{event: "coordinator.set_rejected", kind: state.ErrInvalidValue, err: err, attrs: []slog.Attr{slog.String("evcc", key), slog.String("err", err.Error())}}
	}
	if err := c.applyBatteryMode(ctx, dev, mode); err != nil {
		se := &setError{event: "coordinator.write_failed", err: err, attrs: []slog.Attr{slog.String("sn", sn), slog.String("err", err.Error())}}
		switch {
		case errors.Is(err, evcc.ErrNotReported), errors.Is(err, errLeftForced), errors.Is(err, errStopping), errors.Is(err, errNotSaved):
			se.kind = state.ErrNotReady
		case errors.Is(err, evcc.ErrNoDischargePower):
			se.event, se.kind = "coordinator.set_rejected", state.ErrInvalidValue
		}
		return se
	}
	return nil
}

var (
	// errLeftForced refuses a command for a unit an earlier process may have
	// left in a mode. Its present settings are then that mode's, and taking
	// them for the ones to restore would make them permanent.
	errLeftForced = errors.New("evcc: the unit already runs on the settings of a battery mode, and the ones before it are not known; set its mode and limits once by hand")
	// errStopping refuses a mode the bridge would leave behind.
	errStopping = errors.New("evcc: the bridge is stopping")
	// errNotSaved refuses a mode a crash would make permanent.
	errNotSaved = errors.New("evcc: the data directory can neither take the unit's own settings nor give up the old file; free some space or make it writable")
)

// evccRetry is how long the bridge waits before it repeats an owed `normal`
// after a write without a good answer, and evccRetryAway the same for a unit
// that does not answer its polls either. There is no last try.
const (
	evccRetry     = 30 * time.Second
	evccRetryAway = time.Minute
)

// applyBatteryMode moves one unit to the mode evcc sent.
//
// The first mode out of `normal` saves the controlled properties. A mode other
// than `normal` writes only what the unit does not already report
// ([evcc.Diff]), so evcc re-sending a confirmed mode costs no write — and a unit
// that drifted (a change in the Zendure app) is put back on the next re-send. On
// a change of mode it also writes what the bridge still owes the unit, the
// charging side that `holddischarge` gives back included, whatever the unit
// reports ([Coordinator.unitHas]).
// `normal` writes back the properties the bridge has written, whatever the unit
// reports ([evccUnit.sent]), and forgets them once that is confirmed.
func (c *Coordinator) applyBatteryMode(ctx context.Context, dev source.Device, mode evcc.Mode) error {
	return c.changeMode(ctx, dev, func(u *evccUnit) (map[string]any, error) {
		u.lastCmd = c.evcc.now()
		if mode == evcc.ModeNormal {
			return c.restoreUnit(ctx, dev, u)
		}
		return c.forceUnit(ctx, dev, u, mode)
	})
}

// changeMode runs one change of dev's mode under the unit's lock, and
// publishes the mode it ends in — also after a failed write, which may leave
// the unit in the new mode.
func (c *Coordinator) changeMode(ctx context.Context, dev source.Device, change func(*evccUnit) (map[string]any, error)) error {
	u := c.evccUnit(dev.SN)
	u.mu.Lock()
	from := c.shownMode(u)
	write, err := change(u)
	mode, wanted, values := c.shownMode(u), u.wanted, evcc.Derive(u.props)
	confirmed := err == nil && u.applied == u.wanted
	u.mu.Unlock()

	if from != mode || write != nil {
		c.logger.Info("coordinator.evcc_batterymode",
			slog.String("sn", dev.SN), slog.String("from", string(from)), slog.String("to", string(wanted)),
			slog.Int("written", len(write)), slog.Bool("confirmed", confirmed))
	}
	c.showMode(ctx, dev.SN, values, mode)
	if write != nil && c.runCtx != nil {
		c.reReadSoon(dev) //nolint:contextcheck // the re-read outlives this request; it is bounded by the daemon's lifetime
	}
	return err
}

// forceUnit moves u to a mode other than normal and returns what it wrote.
func (c *Coordinator) forceUnit(ctx context.Context, dev source.Device, u *evccUnit, mode evcc.Mode) (map[string]any, error) {
	if c.evcc.stopping.Load() {
		return nil, errStopping
	}
	if len(u.props) == 0 {
		return nil, evcc.ErrNotReported
	}
	target, err := c.modeTarget(u, mode)
	if err != nil {
		return nil, err
	}
	if c.leftForced(u) {
		return nil, errLeftForced
	}
	saved, err := evcc.Remember(u.saved, u.sent, target, u.props)
	if err != nil {
		return nil, err
	}
	write := evcc.Diff(target, c.unitHas(u, mode, target))
	before := u.applied
	if write != nil || u.wanted != mode {
		u.applied = ""
	}
	if len(write) > 0 {
		// What a refusal puts back.
		undo := evccUnit{
			props: maps.Clone(u.props), wanted: u.wanted, applied: before, saved: u.saved, sent: maps.Clone(u.sent), known: u.known,
		}
		u.saved, u.wanted, u.known = saved, mode, true
		c.announceWrite(dev.SN, u, write)
		if err := c.mayForce(dev.SN, u); err != nil {
			u.props, u.wanted, u.applied, u.saved, u.sent, u.known = undo.props, undo.wanted, undo.applied, undo.saved, undo.sent, undo.known
			return nil, err
		}
	}
	u.saved, u.wanted, u.known = saved, mode, true
	write, err = c.writeMode(ctx, dev, u, write)
	if err != nil || (write != nil && !c.deps.Backend.WritesConfirmed()) {
		return write, err // publishEVCC confirms it
	}
	u.applied = mode
	c.persistEVCC(dev.SN, u)
	return write, nil
}

// restoreUnit writes back what u had before the first mode, and forgets it
// once the unit has confirmed, here or in [Coordinator.settle].
func (c *Coordinator) restoreUnit(ctx context.Context, dev source.Device, u *evccUnit) (map[string]any, error) {
	if u.saved == nil {
		if c.leftForced(u) {
			return nil, errLeftForced
		}
		return nil, nil
	}
	write := maps.Clone(u.saved)
	maps.DeleteFunc(write, func(k string, _ any) bool { return !u.sent[k] })
	u.wanted, u.applied, u.lastTry = evcc.ModeNormal, "", c.evcc.now()
	write, err := c.writeMode(ctx, dev, u, write)
	if err != nil || (write != nil && !c.deps.Backend.WritesConfirmed()) {
		return write, err
	}
	c.restored(dev.SN, u)
	return write, nil
}

// writeMode writes props to dev, with u on disk before that, and returns them;
// nil when there is nothing to write. Without a confirmation the unit may have
// either value, so u.props then has neither.
func (c *Coordinator) writeMode(ctx context.Context, dev source.Device, u *evccUnit, props map[string]any) (map[string]any, error) {
	if len(props) == 0 {
		return nil, nil
	}
	c.announceWrite(dev.SN, u, props)
	wctx, cancel := context.WithTimeout(ctx, setTimeout)
	defer cancel()
	if err := c.write(wctx, dev, props); err != nil {
		return props, err
	}
	if c.deps.Backend.WritesConfirmed() {
		// The unit's answer stands for a report until the re-read: a re-send
		// before it must not write again.
		maps.Copy(u.props, props)
	}
	return props, nil
}

// announceWrite notes that props are about to be written, in u and on disk.
func (c *Coordinator) announceWrite(sn string, u *evccUnit, props map[string]any) {
	for k := range props {
		u.sent[k] = true
		delete(u.props, k)
	}
	c.persistEVCC(sn, u)
}

// wakeEVCC makes the fallback loop send what is owed at once: the unit, or the
// cloud's session, is there again, and a session may be short.
func (c *Coordinator) wakeEVCC() {
	select {
	case c.evccWake <- struct{}{}:
	default: // it is about to
	}
}

// evccFallback restores every unit that is due: `normal` was asked for and is
// not confirmed, or, with a timeout (EVCC_BATTERYMODE_TIMEOUT), evcc has not
// sent a mode for that long — so an evcc that stopped never leaves a battery
// locked. It also brings a file up to date that could not be written before.
func (c *Coordinator) evccFallback(ctx context.Context, timeout time.Duration) {
	c.restoreDue(ctx, timeout, c.evccRetryAfter)
}

// restoreDue is [Coordinator.evccFallback] with the wait between two tries.
func (c *Coordinator) restoreDue(ctx context.Context, timeout time.Duration, wait func(sn string) time.Duration) {
	p := c.evcc
	now := p.now()
	var due []string
	expired := map[string]bool{}
	p.mu.Lock()
	units := maps.Clone(p.units)
	p.mu.Unlock()
	look := func(sn string, u *evccUnit) {
		if !u.mu.TryLock() {
			return // a write to it is under way; the next look is soon
		}
		defer u.mu.Unlock()
		if u.unsaved && c.store != nil {
			c.persistEVCC(sn, u)
		}
		if u.saved == nil {
			return
		}
		if u.lastCmd.After(now) {
			u.lastCmd = now // the clock was set back since
		}
		expired[sn] = timeout > 0 && u.wanted != evcc.ModeNormal && now.Sub(u.lastCmd) >= timeout
		if (u.wanted == evcc.ModeNormal || expired[sn]) && now.Sub(u.lastTry).Abs() >= wait(sn) {
			due = append(due, sn)
		}
	}
	for sn, u := range units {
		look(sn, u)
	}
	sort.Strings(due)
	for _, sn := range due {
		dev, ok := c.device(sn)
		if !ok {
			continue
		}
		if expired[sn] {
			c.logger.Warn("coordinator.evcc_batterymode_timeout",
				slog.String("sn", sn), slog.Duration("timeout", timeout))
		}
		c.restoreNow(ctx, dev, func(u *evccUnit) bool {
			// evcc may have sent a mode since the look above.
			return u.wanted == evcc.ModeNormal || (timeout > 0 && p.now().Sub(u.lastCmd) >= timeout)
		})
	}
}

// evccRetryAfter is the wait between two tries to restore the unit sn.
func (c *Coordinator) evccRetryAfter(sn string) time.Duration {
	c.lastMu.Lock()
	defer c.lastMu.Unlock()
	if reachable, known := c.reach[sn]; known && !reachable {
		return evccRetryAway
	}
	return evccRetry
}

// restoreNow restores dev without a command of evcc, if still says so.
func (c *Coordinator) restoreNow(ctx context.Context, dev source.Device, still func(*evccUnit) bool) {
	err := c.changeMode(ctx, dev, func(u *evccUnit) (map[string]any, error) {
		if u.saved == nil || !still(u) {
			return nil, nil
		}
		return c.restoreUnit(ctx, dev, u)
	})
	if err != nil {
		c.logger.Warn("coordinator.write_failed", slog.String("sn", dev.SN), slog.String("err", err.Error()))
	}
}

// evccStopTimeout bounds [Coordinator.stopEVCC], which runs inside the
// shutdown.
const evccStopTimeout = 3 * time.Second

// stopEVCC restores, when the bridge stops, every unit whose state is not on
// disk: the next start would not know that it has to. A unit whose file is up
// to date keeps its mode, the next start goes on with it.
func (c *Coordinator) stopEVCC(ctx context.Context) {
	if c.evcc == nil {
		return
	}
	c.evcc.stopping.Store(true)
	ctx, cancel := context.WithTimeout(ctx, evccStopTimeout)
	defer cancel()
	var lost []string
	c.evcc.mu.Lock()
	units := maps.Clone(c.evcc.units)
	c.evcc.mu.Unlock()
	for sn, u := range units {
		u.mu.Lock()
		if u.saved != nil && u.unsaved {
			lost = append(lost, sn)
		}
		u.mu.Unlock()
	}
	sort.Strings(lost)
	for _, sn := range lost {
		if dev, ok := c.device(sn); ok {
			c.restoreNow(ctx, dev, func(*evccUnit) bool { return true })
		}
	}
}

// runEVCCFallback checks [Coordinator.evccFallback] a few times per timeout
// until ctx ends.
func (c *Coordinator) runEVCCFallback(ctx context.Context, timeout time.Duration) {
	tick := 5 * time.Second
	if timeout > 0 {
		tick = min(max(timeout/4, time.Second), tick)
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.evccFallback(ctx, timeout)
		case <-c.evccWake:
			c.restoreDue(ctx, timeout, func(string) time.Duration { return 0 })
		}
	}
}
