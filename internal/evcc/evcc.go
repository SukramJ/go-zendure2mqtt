// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

// Package evcc is this bridge's side of the shared evcc profile — the one
// MQTT surface go-keba2mqtt, go-mtec2mqtt and go-zendure2mqtt expose for
// evcc (https://evcc.io), so an evcc.yaml reads the same for each:
//
//	<name>/status/<sn>/evcc/<role>/<key>   {"val": …}  (evcc: `jq: .val`)
//	<name>/set/<sn>/evcc/<role>/<key>      plain value or {"val": …}
//
// A Zendure unit has two roles: `battery` (power, soc, the soc and power
// limits, batterymode) and `pv` (power, on units with solar inputs). Units and
// signs are evcc's: W and %, battery power positive while discharging, PV power
// positive while producing. The bridge knows no energy counter of a unit, so
// the profile's optional `energy` / `returnenergy` keys are not published.
//
// The package is pure: it derives the profile values from a unit's raw
// properties and plans the property writes of a battery mode. The
// coordinator owns the I/O.
package evcc

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Group is the item group of the profile, the level below the serial.
const Group = "evcc"

// Roles.
const (
	RoleBattery = "battery"
	RolePV      = "pv"
)

// Keys.
const (
	KeyPower             = "power"
	KeySoC               = "soc"
	KeyMinSoC            = "minsoc"
	KeyMaxSoC            = "maxsoc"
	KeyMaxChargePower    = "maxchargepower"
	KeyMaxDischargePower = "maxdischargepower"
	KeyBatteryMode       = "batterymode"
)

// Item is one profile item, `<role>/<key>`.
type Item struct {
	Role, Key string
}

// labels are the items' display names (English, German) and units, for the
// diagnostic web UI.
var labels = map[Item][3]string{
	{RoleBattery, KeyPower}:             {"Battery power", "Batterieleistung", "W"},
	{RoleBattery, KeySoC}:               {"Battery state of charge", "Batterie-Ladestand", "%"},
	{RoleBattery, KeyMinSoC}:            {"Battery minimum SoC", "Batterie-Mindestladestand", "%"},
	{RoleBattery, KeyMaxSoC}:            {"Battery maximum SoC", "Batterie-Höchstladestand", "%"},
	{RoleBattery, KeyMaxChargePower}:    {"Battery max charge power", "Batterie max. Ladeleistung", "W"},
	{RoleBattery, KeyMaxDischargePower}: {"Battery max discharge power", "Batterie max. Entladeleistung", "W"},
	{RoleBattery, KeyBatteryMode}:       {"Battery mode", "Batteriemodus", ""},
	{RolePV, KeyPower}:                  {"PV power", "PV-Leistung", "W"},
}

// String is the item's path below [Group], `<role>/<key>`.
func (i Item) String() string { return i.Role + "/" + i.Key }

// Name is the item's display name in lang ("de" or anything else →
// English); the path for an item without one.
func (i Item) Name(lang string) string {
	l, ok := labels[i]
	switch {
	case !ok:
		return i.String()
	case lang == "de":
		return l[1]
	}
	return l[0]
}

// Unit is the item's unit, "" for none.
func (i Item) Unit() string { return labels[i][2] }

// StatusItems lists every item the profile can publish, for the self-echo
// guard and the documentation contract test.
func StatusItems() []Item {
	return []Item{
		{RoleBattery, KeyPower},
		{RoleBattery, KeySoC},
		{RoleBattery, KeyMinSoC},
		{RoleBattery, KeyMaxSoC},
		{RoleBattery, KeyMaxChargePower},
		{RoleBattery, KeyMaxDischargePower},
		{RoleBattery, KeyBatteryMode},
		{RolePV, KeyPower},
	}
}

// Commands lists every routed command item.
func Commands() []Item {
	return []Item{{RoleBattery, KeyBatteryMode}}
}

// Raw property names the profile reads and writes.
const (
	propPackInput   = "packInputPower"  // battery → unit, W: discharging
	propOutputPack  = "outputPackPower" // unit → battery, W: charging
	propLevel       = "electricLevel"   // %
	propSolarInput  = "solarInputPower" // W
	propChargeLimit = "chargeMaxLimit"  // W
	propInverseMax  = "inverseMaxPower" // W, the output (discharge) ceiling
	propMinSoC      = "minSoc"          // deci-%
	propSocSet      = "socSet"          // deci-%
	propACMode      = "acMode"          // 1 input (charge), 2 output (discharge)
	propInputLimit  = "inputLimit"      // W
	propOutputLimit = "outputLimit"     // W
	propSmartMode   = "smartMode"       // 1: not persisted to flash
)

// properties are every raw property the profile reads.
var properties = []string{
	propPackInput, propOutputPack, propLevel, propSolarInput, propChargeLimit, propInverseMax,
	propMinSoC, propSocSet, propACMode, propInputLimit, propOutputLimit, propSmartMode,
}

// Merge copies the properties the profile reads from a report into props and
// leaves the others out.
func Merge(props, report map[string]any) {
	for _, k := range properties {
		if v, ok := report[k]; ok {
			props[k] = v
		}
	}
}

// Value is one derived profile value.
type Value struct {
	Item
	Value any
}

// Derive computes the profile values present in props, a unit's raw
// properties. A value is returned only when every input it needs is present,
// so a partial report never publishes a guess.
func Derive(props map[string]any) []Value {
	var out []Value
	in, okIn := number(props, propPackInput)
	charge, okCharge := number(props, propOutputPack)
	if okIn && okCharge {
		out = append(out, Value{Item{RoleBattery, KeyPower}, in - charge})
	}
	if v, ok := number(props, propLevel); ok {
		out = append(out, Value{Item{RoleBattery, KeySoC}, v})
	}
	// The limits evcc's own zendure-solarflow-battery template reads.
	if v, ok := number(props, propMinSoC); ok {
		out = append(out, Value{Item{RoleBattery, KeyMinSoC}, v / 10})
	}
	if v, ok := number(props, propSocSet); ok {
		out = append(out, Value{Item{RoleBattery, KeyMaxSoC}, v / 10})
	}
	if v, ok := number(props, propChargeLimit); ok {
		out = append(out, Value{Item{RoleBattery, KeyMaxChargePower}, v})
	}
	if v, ok := number(props, propInverseMax); ok {
		out = append(out, Value{Item{RoleBattery, KeyMaxDischargePower}, v})
	}
	if v, ok := number(props, propSolarInput); ok {
		out = append(out, Value{Item{RolePV, KeyPower}, v})
	}
	return out
}

// Mode is an evcc battery mode.
type Mode string

// The battery modes the profile supports, named as evcc names them (evcc
// renamed `hold` to `holddischarge`, evcc-io/evcc#36103).
const (
	ModeNormal        Mode = "normal"
	ModeHoldDischarge Mode = "holddischarge"
	ModeCharge        Mode = "charge"
	ModeDischarge     Mode = "discharge"
)

// StatusUnknown is published, never accepted, as the battery mode while the
// bridge cannot tell which one the unit is in.
const StatusUnknown Mode = "unknown"

// Modes lists the supported battery modes in evcc's order — what an
// evcc.yaml declares as `batterymodes`, since evcc cannot ask an MQTT setter.
func Modes() []Mode {
	return []Mode{ModeNormal, ModeHoldDischarge, ModeCharge, ModeDischarge}
}

// ErrMode is returned for a batterymode payload the profile does not take.
var ErrMode = errors.New("evcc: unsupported batterymode")

// ParseMode reads a batterymode command: evcc's own integers (1 normal,
// 2 holddischarge, 3 charge, 5 discharge — what its custom meter sends) or
// the names, in any case; `hold` is the name before evcc-io/evcc#36103. evcc's
// holdcharge (4) is refused.
func ParseMode(s string) (Mode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", string(ModeNormal):
		return ModeNormal, nil
	case "2", string(ModeHoldDischarge), "hold":
		return ModeHoldDischarge, nil
	case "3", string(ModeCharge):
		return ModeCharge, nil
	case "5", string(ModeDischarge):
		return ModeDischarge, nil
	}
	return "", fmt.Errorf("%w: %q (want 1/normal, 2/holddischarge, 3/charge or 5/discharge)", ErrMode, s)
}

// ErrNoDischargePower refuses `discharge` on a unit that reports no
// inverseMaxPower: there is no output ceiling to discharge at.
var ErrNoDischargePower = errors.New("evcc: discharge needs the unit's inverseMaxPower (max output power), which it does not report")

// controlled are the properties a battery mode may write; their values before
// the first mode other than normal are what `normal` restores.
var controlled = []string{propACMode, propInputLimit, propOutputLimit, propSmartMode}

// Controlled reports whether a battery mode may write the raw property name.
func Controlled(name string) bool { return slices.Contains(controlled, name) }

// WithoutControlled is props without the properties a battery mode may write.
func WithoutControlled(props map[string]any) map[string]any {
	out := maps.Clone(props)
	for _, k := range controlled {
		delete(out, k)
	}
	return out
}

// Forced reports whether props look like a mode other than normal: whether
// the unit reports everything one of them writes. chargeW is [Target]'s. It
// cannot tell the bridge's own write from the same settings made elsewhere.
func Forced(props map[string]any, chargeW int) bool {
	for _, m := range Modes() {
		target, err := Target(m, props, chargeW)
		if err == nil && target != nil && Diff(target, props) == nil {
			return true
		}
	}
	return false
}

// Remember returns the state `normal` restores after a mode wrote target over
// props: what props report, except for the properties in sent, which the bridge
// has written already and whose earlier value is in saved. Without a value for
// a property of target it returns [ErrNotReported]: the mode would overwrite a
// setting nobody could restore. smartMode is exempt, it only says where the
// unit keeps the limits.
func Remember(saved map[string]any, sent map[string]bool, target, props map[string]any) (map[string]any, error) {
	out := Snapshot(props)
	for k := range sent {
		delete(out, k)
		if v, ok := saved[k]; ok {
			out[k] = v
		}
	}
	for k := range target {
		if _, ok := out[k]; !ok && k != propSmartMode {
			return nil, fmt.Errorf("%w: %s", ErrNotReported, k)
		}
	}
	return out, nil
}

// ErrNotReported refuses a mode for a unit that has not reported a setting the
// mode would overwrite.
var ErrNotReported = errors.New("evcc: the unit has not reported yet what normal would have to restore")

// Target is the property set a mode asks for. chargeW is the input limit
// `charge` writes when the unit does not report chargeMaxLimit.
//
//   - holddischarge: outputLimit 0 — the battery no longer discharges,
//     charging from surplus stays as the unit has it set. After a mode that
//     wrote the charging side, [GiveBack] adds the unit's own settings of it.
//   - charge: acMode 1 (input) at the unit's chargeMaxLimit, outputLimit 0.
//   - discharge: acMode 2 (output) at the unit's inverseMaxPower,
//     inputLimit 0 — feeds the battery into the house and grid, as evcc's own
//     zendure-solarflow-battery template does; [ErrNoDischargePower] when the
//     unit reports no inverseMaxPower above 0.
//
// All write smartMode 1 so frequent evcc changes are not persisted to flash;
// `normal` has no target of its own, it restores what was saved.
func Target(m Mode, props map[string]any, chargeW int) (map[string]any, error) {
	switch m {
	case ModeHoldDischarge:
		return map[string]any{propSmartMode: 1, propOutputLimit: 0}, nil
	case ModeCharge:
		limit := chargeW
		if v, ok := number(props, propChargeLimit); ok && v > 0 {
			limit = int(math.Round(v))
		}
		return map[string]any{propSmartMode: 1, propACMode: 1, propInputLimit: limit, propOutputLimit: 0}, nil
	case ModeDischarge:
		v, ok := number(props, propInverseMax)
		if !ok || v <= 0 {
			return nil, ErrNoDischargePower
		}
		return map[string]any{propSmartMode: 1, propACMode: 2, propInputLimit: 0, propOutputLimit: int(math.Round(v))}, nil
	case ModeNormal, StatusUnknown:
	}
	return nil, nil
}

// chargingSide are the properties that say whether and with how much power the
// unit charges. holddischarge leaves them to the unit.
var chargingSide = []string{propACMode, propInputLimit}

// ChargingSide reports whether the raw property name belongs to the charging
// side.
func ChargingSide(name string) bool { return slices.Contains(chargingSide, name) }

// GiveBack adds to target, that of holddischarge, the charging side as it was
// before the bridge wrote it: the values in saved of the properties in sent.
// Without it the unit would keep the charging side of the mode before. A
// property the bridge has not written is left out, its value is the unit's own.
// For one that was written and has no value in saved it returns
// [ErrNotReported]: nobody knows what to give back.
func GiveBack(target, saved map[string]any, sent map[string]bool) error {
	for _, k := range chargingSide {
		if !sent[k] {
			continue
		}
		v, ok := saved[k]
		if !ok {
			return fmt.Errorf("%w: %s", ErrNotReported, k)
		}
		target[k] = v
	}
	return nil
}

// Snapshot returns the controlled properties as props reports them. A property
// the unit has not reported is left out: it cannot be restored to a value
// nobody saw.
func Snapshot(props map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range controlled {
		if v, ok := number(props, k); ok {
			out[k] = int(math.Round(v))
		}
	}
	return out
}

// Complete reports whether props have every property a battery mode may write.
func Complete(props map[string]any) bool { return len(Snapshot(props)) == len(controlled) }

// Diff returns the entries of want whose value props does not already
// report, so a value the unit already has costs no write. Nil when nothing
// differs.
func Diff(want, props map[string]any) map[string]any {
	var out map[string]any
	for _, k := range slices.Sorted(maps.Keys(want)) {
		w, okW := toFloat(want[k])
		have, okHave := number(props, k)
		if okW && okHave && w == have {
			continue
		}
		if out == nil {
			out = map[string]any{}
		}
		out[k] = want[k]
	}
	return out
}

// number reads a numeric property.
func number(props map[string]any, key string) (float64, bool) {
	v, ok := props[key]
	if !ok {
		return 0, false
	}
	return toFloat(v)
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case string:
		f, err := strconv.ParseFloat(x, 64)
		return f, err == nil
	}
	return 0, false
}
