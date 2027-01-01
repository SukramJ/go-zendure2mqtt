// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

// Package evccstore keeps what the evcc battery mode of a unit needs over a
// restart: the mode, the settings `normal` restores and the time of evcc's
// last command. One small JSON file per unit, so two instances that share a
// data directory do not overwrite each other's units.
package evccstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/SukramJ/go-zendure2mqtt/internal/catalog"
	"github.com/SukramJ/go-zendure2mqtt/internal/evcc"
)

// Version is the schema version of the file.
const Version = 1

// State is one unit's battery mode as the file has it.
type State struct {
	// Wanted is the battery mode last accepted, from evcc or by the timeout.
	Wanted evcc.Mode `json:"wanted"`
	// Applied is Wanted once the unit has confirmed it, "" before.
	Applied evcc.Mode `json:"applied,omitempty"`
	// Restore is the unit's own settings from before the first mode other
	// than normal, by raw property name. It is there for as long as they are
	// owed to the unit.
	Restore map[string]int `json:"restore,omitempty"`
	// Sent names the properties the bridge has written since, or tried to.
	// They are what `normal` writes back.
	Sent []string `json:"sent,omitempty"`
	// LastCommand is when evcc last sent a battery mode.
	LastCommand time.Time `json:"last_command,omitzero"`
}

// file is the document on disk.
type file struct {
	Version int    `json:"version"`
	Serial  string `json:"serial"`
	State
}

// Store reads and writes the files in one directory.
type Store struct{ dir string }

// leftoverAge is how old a temporary file is before it counts as left behind by
// a save that was killed.
const leftoverAge = time.Minute

// New returns a store in dir, which is created when the first file is written,
// and removes what killed saves left there.
func New(dir string) *Store {
	files, _ := filepath.Glob(filepath.Join(dir, ".evcc-batterymode-*.tmp"))
	for _, f := range files {
		if st, err := os.Stat(f); err == nil && time.Since(st.ModTime()) > leftoverAge {
			_ = os.Remove(f)
		}
	}
	return &Store{dir: dir}
}

// Path is the file of the unit sn. The serial may come from outside, so it is
// escaped into one path element.
func (s *Store) Path(sn string) string {
	return filepath.Join(s.dir, "evcc-batterymode-"+url.PathEscape(sn)+".json")
}

// Load reads the state of the unit sn. ok is false when there is none. cat says
// which values the settings to restore may have.
func (s *Store) Load(sn string, cat *catalog.Catalog) (st State, ok bool, err error) {
	b, err := os.ReadFile(s.Path(sn))
	if errors.Is(err, fs.ErrNotExist) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, fmt.Errorf("evccstore: read: %w", err)
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return State{}, false, fmt.Errorf("evccstore: decode %s: %w", s.Path(sn), err)
	}
	if err := f.validate(sn, cat); err != nil {
		return State{}, false, fmt.Errorf("evccstore: %s: %w", s.Path(sn), err)
	}
	return f.State, true, nil
}

// validate refuses a file this version cannot act on, because what it says is
// written to the unit: only properties a battery mode writes, and as settings to
// restore only values cat allows for them ([catalog.Entry.Allows]). Above an
// entry's Max is allowed: that is the highest value a user may set here, and the
// unit has reported the one in the file itself. A property cat does not have has
// no known limits, so its value is taken as it is.
func (f *file) validate(sn string, cat *catalog.Catalog) error {
	switch {
	case f.Version != Version:
		return fmt.Errorf("version %d, want %d", f.Version, Version)
	case f.Serial != sn:
		return errors.New("it belongs to another unit")
	case !slices.Contains(evcc.Modes(), f.Wanted):
		return fmt.Errorf("unknown battery mode %q", f.Wanted)
	case f.Applied != "" && f.Applied != f.Wanted:
		return fmt.Errorf("battery mode %q applied, %q wanted", f.Applied, f.Wanted)
	case len(f.Restore) == 0 && (f.Wanted != evcc.ModeNormal || len(f.Sent) > 0):
		return fmt.Errorf("battery mode %q without settings to restore", f.Wanted)
	}
	for _, k := range slices.AppendSeq(slices.Clone(f.Sent), maps.Keys(f.Restore)) {
		if !evcc.Controlled(k) {
			return fmt.Errorf("%q is no setting of a battery mode", k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(f.Restore)) {
		e, ok := cat.ByProperty(k)
		e.Max = nil
		if ok && !e.Allows(f.Restore[k]) {
			return fmt.Errorf("zendure.yaml has no value %d for %s", f.Restore[k], k)
		}
	}
	return nil
}

// Save writes the state of the unit sn atomically (temporary file and rename)
// with mode 0600.
func (s *Store) Save(sn string, st State) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("evccstore: create directory: %w", err)
	}
	b, err := json.MarshalIndent(file{Version: Version, Serial: sn, State: st}, "", "  ")
	if err != nil {
		return fmt.Errorf("evccstore: encode: %w", err)
	}
	tmp, err := os.CreateTemp(s.dir, ".evcc-batterymode-*.tmp")
	if err != nil {
		return fmt.Errorf("evccstore: create temporary file: %w", err)
	}
	// Without effect once the rename has taken the file away.
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := write(tmp, append(b, '\n')); err != nil {
		return fmt.Errorf("evccstore: write temporary file: %w", err)
	}
	if err := os.Rename(tmp.Name(), s.Path(sn)); err != nil {
		return fmt.Errorf("evccstore: replace: %w", err)
	}
	s.sync()
	return nil
}

// Remove removes the file of the unit sn. None there is no error.
func (s *Store) Remove(sn string) error {
	err := os.Remove(s.Path(sn))
	if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
		return fmt.Errorf("evccstore: remove: %w", err)
	}
	s.sync()
	return nil
}

// SetAside renames the file of the unit sn, which [Store.Load] could not use, so
// that the next save does not destroy it, and returns its new name.
func (s *Store) SetAside(sn string) (string, error) {
	path := s.Path(sn) + ".unreadable"
	if err := os.Rename(s.Path(sn), path); err != nil {
		return "", fmt.Errorf("evccstore: set aside: %w", err)
	}
	s.sync()
	return path, nil
}

// sync brings a change of the directory itself to the disk, so that it survives
// a power cut. Some file systems cannot do that; the change is made all the same.
func (s *Store) sync() {
	if d, err := os.Open(s.dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

// write fills f, brings it to the disk and closes it.
func write(f *os.File, b []byte) error {
	err := f.Chmod(0o600)
	if err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}
