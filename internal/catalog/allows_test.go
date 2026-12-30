// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package catalog

import "testing"

func TestEntryAllows(t *testing.T) {
	low, high := 70.0, 100.0
	for _, tc := range []struct {
		name  string
		entry Entry
		raw   int
		want  bool
	}{
		{"a code", Entry{ValueMap: map[string]string{"1": "charge"}}, 1, true},
		{"another code", Entry{ValueMap: map[string]string{"1": "charge"}}, 0, false},
		{"the scaled maximum", Entry{Scale: 10, Min: &low, Max: &high}, 1000, true},
		{"above it", Entry{Scale: 10, Min: &low, Max: &high}, 1001, false},
		{"below the minimum", Entry{Scale: 10, Min: &low, Max: &high}, 699, false},
		{"with an offset", Entry{Offset: 10, Max: &high}, 110, true},
		{"no limits", Entry{}, -5, true},
	} {
		if got := tc.entry.Allows(tc.raw); got != tc.want {
			t.Errorf("%s: Allows(%d) = %v, want %v", tc.name, tc.raw, got, tc.want)
		}
	}
}
