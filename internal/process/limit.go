// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package process

import (
	"maps"
	"slices"
	"sync"

	"github.com/SukramJ/go-zendure2mqtt/internal/catalog"
	"github.com/SukramJ/go-zendure2mqtt/internal/zendure/model"
)

// What one unit may add to the topic tree in the life of the process. A
// property without a catalog entry and a battery pack are named by the unit,
// and every new name is a retained topic, every new pack a retained Home
// Assistant device besides.
//
// The numbers leave room over what this repository knows of a real unit. The
// shipped zendure.yaml maps 27 properties, the longest name has 15 bytes. The
// report of a SolarFlow 2400 AC the tests use (goldenReport in
// internal/coordinator) has one pack with 8 values, one of them without an
// entry, and only numbers as values. Two valid packs are the most any other
// test report has, apart from the tests of these limits. How many packs a unit
// can carry is not recorded here.
const (
	// MaxUnknownProperties is how many properties without a catalog entry a
	// unit may have.
	MaxUnknownProperties = 256
	// MaxPacks is how many battery packs a unit may have.
	MaxPacks = 16
	// MaxUnknownPackProperties is how many properties without a catalog
	// entry the packs of a unit may have, counted over all of them.
	MaxUnknownPackProperties = 64
	// MaxPropertyNameLen is the longest property name in bytes.
	MaxPropertyNameLen = 128
	// MaxValueLen is the longest value in bytes, text or the content of a
	// structured value.
	MaxValueLen = 4096
)

// Limiter keeps every unit's reports within the limits above. The first names
// a unit reports are the ones it keeps; a property with a catalog entry is
// always one of them.
type Limiter struct {
	mu    sync.Mutex
	units map[string]*unitNames
}

// unitNames is what a unit has been admitted with. It holds admitted names
// only, so it is bounded itself.
type unitNames struct {
	props, packs, packProps map[string]struct{}
	told                    map[string]bool
}

// Exceeded names a limit a unit has reached.
type Exceeded struct {
	What  string
	Limit int
}

// Limit returns rep without what is over a limit — rep itself when nothing is
// — and the limits the unit sn reached for the first time.
func (l *Limiter) Limit(sn string, rep *model.Report, cat *catalog.Catalog) (*model.Report, []Exceeded) {
	if rep == nil {
		return nil, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	u := l.units[sn]
	if u == nil {
		if l.units == nil {
			l.units = map[string]*unitNames{}
		}
		u = &unitNames{
			props: map[string]struct{}{}, packs: map[string]struct{}{}, packProps: map[string]struct{}{},
			told: map[string]bool{},
		}
		l.units[sn] = u
	}
	var reached []Exceeded
	over := func(what string, limit int) {
		if !u.told[what] {
			u.told[what] = true
			reached = append(reached, Exceeded{What: what, Limit: limit})
		}
	}

	out := *rep
	out.Properties = keepProperties(rep.Properties, cat, u.props, "unknown properties", MaxUnknownProperties, over)
	out.PackData = nil
	for _, pack := range rep.PackData {
		sn, ok := pack["sn"].(string)
		if !ok || !validPackSN(sn) {
			continue // Resolve publishes nothing of it
		}
		if !admit(u.packs, sn, MaxPacks) {
			over("battery packs", MaxPacks)
			continue
		}
		out.PackData = append(out.PackData, keepProperties(pack, cat, u.packProps, "unknown battery pack properties", MaxUnknownPackProperties, over))
	}
	return &out, reached
}

// keepProperties returns props without the names and values over a limit. New
// names are taken in sorted order, so which ones are kept does not depend on
// the order of a map.
func keepProperties(props map[string]any, cat *catalog.Catalog, known map[string]struct{}, what string, limit int, over func(string, int)) map[string]any {
	out := make(map[string]any, min(len(props), limit+len(cat.Entries())))
	for _, name := range slices.Sorted(maps.Keys(props)) {
		if _, ok := cat.ByProperty(name); !ok {
			if len(name) > MaxPropertyNameLen {
				over("bytes in a property name", MaxPropertyNameLen)
				continue
			}
			if name != "sn" && !admit(known, name, limit) {
				over(what, limit)
				continue
			}
		}
		if size(props[name]) > MaxValueLen {
			over("bytes in a value", MaxValueLen)
			continue
		}
		out[name] = props[name]
	}
	return out
}

// admit reports whether name is in set or could still be added to it.
func admit(set map[string]struct{}, name string, limit int) bool {
	if _, ok := set[name]; ok {
		return true
	}
	if len(set) >= limit {
		return false
	}
	set[name] = struct{}{}
	return true
}

// size is a JSON value's content in bytes: its text, and one for everything
// else.
func size(v any) int {
	n := 1
	switch v := v.(type) {
	case string:
		n = len(v)
	case []any:
		for _, e := range v {
			n += size(e)
		}
	case map[string]any:
		for k, e := range v {
			n += len(k) + size(e)
		}
	}
	return n
}
