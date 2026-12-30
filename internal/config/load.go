// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Env abstracts process environment access so tests can inject a hermetic
// env without touching os.Environ.
type Env interface {
	LookupEnv(key string) (string, bool)
	Environ() []string
}

// OSEnv is the real-process implementation of [Env].
type OSEnv struct{}

// LookupEnv implements Env.
func (OSEnv) LookupEnv(key string) (string, bool) { return os.LookupEnv(key) }

// Environ implements Env.
func (OSEnv) Environ() []string { return os.Environ() }

// Load reads a config from r, applies ZENDURE_* overrides from env, fills
// defaults, and validates the result.
//
// A configuration that does not validate is returned with the error: the
// report of the failed start has to know its names and secrets. It is not to
// be run.
func Load(r io.Reader, env Env) (*Config, error) {
	var raw map[string]any
	if err := yaml.NewDecoder(r).Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			raw = map[string]any{} // empty file is allowed; defaults kick in
		} else {
			return nil, fmt.Errorf("config: parse yaml: %w", err)
		}
	}
	if raw == nil {
		raw = map[string]any{}
	}

	raw, err := canonicalKeys(raw)
	if err != nil {
		return nil, err
	}
	if env != nil {
		applyEnvOverrides(raw, env)
	}

	// Round-trip through yaml.v3 so the typed Config sees the merged view.
	bs, err := yaml.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("config: re-marshal merged config: %w", err)
	}
	var cfg Config
	if err := yaml.Unmarshal(bs, &cfg); err != nil {
		return nil, fmt.Errorf("config: decode merged config: %w", err)
	}

	applyDefaults(&cfg)
	if err := Validate(&cfg); err != nil {
		return &cfg, err
	}
	return &cfg, nil
}

// canonicalKeys returns raw with every key in upper case, those of the devices
// in LOCAL_DEVICES included. yaml.v3 compares a key with the field's tag
// exactly and drops one it does not know, so "refresh: 30" would have no effect
// and nobody would be told. A key given twice in different case is refused,
// because either choice would be a guess.
func canonicalKeys(raw map[string]any) (map[string]any, error) {
	var issues []string
	var walk func(path string, v any) any
	walk = func(path string, v any) any {
		switch v := v.(type) {
		case map[string]any:
			if path != "" {
				path += "."
			}
			out := make(map[string]any, len(v))
			for k, val := range v {
				key := strings.ToUpper(k)
				if _, dup := out[key]; dup {
					issues = append(issues, fmt.Sprintf("%s%s is set more than once (keys differ only in case)", path, key))
					continue
				}
				out[key] = walk(path+key, val)
			}
			return out
		case []any:
			out := make([]any, len(v))
			for i, val := range v {
				out[i] = walk(fmt.Sprintf("%s[%d]", path, i), val)
			}
			return out
		default:
			return v
		}
	}
	out, _ := walk("", raw).(map[string]any)
	if len(issues) > 0 {
		slices.Sort(issues)
		return nil, &ValidationError{Issues: issues}
	}
	return out, nil
}

// LoadFile is a convenience wrapper around [Load] that opens path itself.
func LoadFile(path string, env Env) (*Config, error) {
	f, err := os.Open(path) //nolint:gosec // operator-supplied config path
	if err != nil {
		return nil, fmt.Errorf("config: open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	return Load(f, env)
}

// Locate walks the standard search order (CWD → XDG/APPDATA → ~/.config)
// and returns the first config.yaml that exists.
func Locate(env Env) (string, bool) {
	if env == nil {
		env = OSEnv{}
	}
	for _, p := range configCandidates(env, ConfigFile) {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, true
		}
	}
	return "", false
}

// configCandidates returns the ordered lookup paths for file name.
func configCandidates(env Env, name string) []string {
	candidates := []string{}
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(cwd, name))
	}
	switch runtime.GOOS {
	case "windows":
		if v, ok := env.LookupEnv("APPDATA"); ok && v != "" {
			candidates = append(candidates, filepath.Join(v, AppDirName, name))
		}
	default:
		if v, ok := env.LookupEnv("XDG_CONFIG_HOME"); ok && v != "" {
			candidates = append(candidates, filepath.Join(v, AppDirName, name))
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".config", AppDirName, name))
	}
	return candidates
}

// applyEnvOverrides walks every ZENDURE_<KEY>=value pair and sets
// raw[KEY] = coerced(value), KEY in upper case like the keys of the file. The
// raw map is mutated in place.
//
// Coercion is per target field type: a value bound for a bool/int/float field
// is parsed accordingly, while a value bound for a string field (or an unknown
// key) is stored verbatim. Type-blind coercion would silently corrupt
// numeric-looking string credentials (e.g. MQTT_PASSWORD=0123 → 123).
func applyEnvOverrides(raw map[string]any, env Env) {
	kinds := configFieldKinds()
	for _, kv := range env.Environ() {
		before, after, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		key, val := before, after
		if !strings.HasPrefix(key, EnvPrefix) {
			continue
		}
		cfgKey := strings.ToUpper(key[len(EnvPrefix):])
		if cfgKey == "" {
			continue
		}
		raw[cfgKey] = coerceEnvValue(val, kinds[cfgKey])
	}
}

// configFieldKinds maps each scalar Config YAML key to its field kind (pointers
// dereferenced to their element). Composite fields (slices/structs) are omitted
// — they are not settable via the scalar env-override path.
func configFieldKinds() map[string]reflect.Kind {
	t := reflect.TypeFor[Config]()
	kinds := make(map[string]reflect.Kind, t.NumField())
	for f := range t.Fields() {
		tag := f.Tag.Get("yaml")
		if tag == "" || tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		ft := f.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		kinds[name] = ft.Kind()
	}
	return kinds
}

// coerceEnvValue converts an env string to the type expected by kind. String
// (and unknown) targets keep the raw value; bool/int/float targets are parsed,
// falling back to the raw string on a parse error so validation can report it.
func coerceEnvValue(s string, kind reflect.Kind) any {
	switch kind {
	case reflect.Bool:
		if b, err := strconv.ParseBool(strings.TrimSpace(s)); err == nil {
			return b
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		// Atoi parses straight into a platform-width int (no int64→int narrowing,
		// which CodeQL flags as go/incorrect-integer-conversion).
		if i, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return i
		}
	case reflect.Float32, reflect.Float64:
		if f, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
			return f
		}
	default:
		// Every other kind — reflect.String, the unsigned and complex
		// families, and the composite kinds configFieldKinds never records —
		// keeps the raw string. This switch is deliberately open: a new scalar
		// Config field of an unhandled kind must degrade to the raw value so
		// Validate can report it, not fail to compile a lint gate.
	}
	return s
}
