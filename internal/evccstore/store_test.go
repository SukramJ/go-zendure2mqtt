// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package evccstore_test

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/SukramJ/go-zendure2mqtt/internal/catalog"
	"github.com/SukramJ/go-zendure2mqtt/internal/evcc"
	"github.com/SukramJ/go-zendure2mqtt/internal/evccstore"
)

// shipped is the catalog the daemon ships.
func shipped(t *testing.T) *catalog.Catalog {
	t.Helper()
	cat, err := catalog.LoadFile(filepath.Join("..", "..", "zendure.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

func TestSaveAndLoad(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "data")
	s := evccstore.New(dir)
	if _, ok, err := s.Load("SN1", shipped(t)); ok || err != nil {
		t.Fatalf("Load without a file = %v, %v", ok, err)
	}
	want := evccstore.State{
		Wanted: evcc.ModeCharge, Applied: evcc.ModeCharge,
		Restore: map[string]int{"acMode": 2, "outputLimit": 800}, Sent: []string{"acMode"},
		LastCommand: time.Date(2026, 12, 30, 12, 0, 0, 5, time.UTC),
	}
	for _, sn := range []string{"SN1", "../a/b", ".."} {
		if err := s.Save(sn, want); err != nil {
			t.Fatal(err)
		}
		if got, ok, err := s.Load(sn, shipped(t)); err != nil || !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("Load(%q) = %+v, %v, %v", sn, got, ok, err)
		}
		if filepath.Dir(s.Path(sn)) != dir {
			t.Errorf("Path(%q) = %s, outside the directory", sn, s.Path(sn))
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 3 {
		t.Fatalf("%d files, %v; want one per unit and no temporary one", len(entries), err)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(s.Path("SN1")); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("mode = %v, %v, want 0600", fi.Mode(), err)
		}
	}
}

// A unit's own limit may be above what zendure.yaml lets a user set.
func TestLoadTakesALimitAboveTheMaximum(t *testing.T) {
	s := evccstore.New(t.TempDir())
	want := evccstore.State{Wanted: evcc.ModeCharge, Restore: map[string]int{"outputLimit": 3000}}
	if err := s.Save("SN1", want); err != nil {
		t.Fatal(err)
	}
	if st, ok, err := s.Load("SN1", shipped(t)); err != nil || !ok || st.Restore["outputLimit"] != 3000 {
		t.Errorf("Load = %+v, %v, %v", st, ok, err)
	}
}

// What a killed save left is removed, a save in progress is not.
func TestNewRemovesLeftovers(t *testing.T) {
	dir := t.TempDir()
	old, fresh := filepath.Join(dir, ".evcc-batterymode-1.tmp"), filepath.Join(dir, ".evcc-batterymode-2.tmp")
	for _, f := range []string{old, fresh} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before := time.Now().Add(-time.Hour)
	if err := os.Chtimes(old, before, before); err != nil {
		t.Fatal(err)
	}
	evccstore.New(dir)
	if _, err := os.Stat(old); err == nil {
		t.Error("the old file is still there")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("the fresh file is gone")
	}
}

func TestLoadRefusesWhatItCannotActOn(t *testing.T) {
	s := evccstore.New(t.TempDir())
	for name, doc := range map[string]string{
		"no JSON":              `{"version":`,
		"another version":      `{"version":2,"serial":"SN1","wanted":"normal"}`,
		"another unit":         `{"version":1,"serial":"SN2","wanted":"normal"}`,
		"an unknown mode":      `{"version":1,"serial":"SN1","wanted":"boost","restore":{"acMode":1}}`,
		"two modes":            `{"version":1,"serial":"SN1","wanted":"normal","applied":"charge","restore":{"acMode":1}}`,
		"nothing to restore":   `{"version":1,"serial":"SN1","wanted":"charge"}`,
		"sent without restore": `{"version":1,"serial":"SN1","wanted":"normal","sent":["acMode"]}`,
		"another property":     `{"version":1,"serial":"SN1","wanted":"charge","restore":{"inverseMaxPower":1}}`,
		"another one sent":     `{"version":1,"serial":"SN1","wanted":"charge","restore":{"acMode":1},"sent":["inverseMaxPower"]}`,
		"below the minimum":    `{"version":1,"serial":"SN1","wanted":"charge","restore":{"inputLimit":-1}}`,
		"an unknown code":      `{"version":1,"serial":"SN1","wanted":"charge","restore":{"acMode":3}}`,
		"text for a number":    `{"version":1,"serial":"SN1","wanted":"charge","restore":{"acMode":"1"}}`,
	} {
		if err := os.WriteFile(s.Path("SN1"), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := s.Load("SN1", shipped(t)); ok || err == nil || !strings.Contains(err.Error(), "evccstore") {
			t.Errorf("%s: Load = %v, %v; want an error", name, ok, err)
		}
	}
}
