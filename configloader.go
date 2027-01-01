// configloader.go — dictionary-style config loader backed by a config table.
//
// Port of the python mirror `primebrick-v3-sdk-py/src/primebrick_sdk/
// config_loader.py` (itself the port of the fabric config-resolution TS
// contract). Load once at startup into an in-memory cache, Get on the hot
// path with zero DB hits, fail-closed vocabulary identical to the reference
// — the error strings ARE the contract. The repository port is injected:
// the loader never knows which DAL backs it.
//
// HOME NOTE (go-lane ledger): sdk territory in the reference topology —
// lives here provisionally with errormap.go and migrates mechanically when
// sdk-go is born (pure logic, zero dal dependencies).
package dal

import (
	"errors"
	"fmt"
)

// ConfigRow is one config table row as the port serves it. Value nil-able:
// a null-valued key is a fact of the row, never a missing key.
type ConfigRow struct {
	Key   string
	Value *string
}

// ConfigRepositoryPort is the minimal port for reading config rows — same
// shape as the reference contract.
type ConfigRepositoryPort interface {
	FindAll() ([]ConfigRow, error)
}

// ConfigLoader loads once at startup → caches in memory → Get on hot path.
type ConfigLoader struct {
	repo  ConfigRepositoryPort
	cache map[string]*string
	order []string // insertion order — getAll ordering is reference contract
	ready bool
}

func NewConfigLoader(repo ConfigRepositoryPort) *ConfigLoader {
	return &ConfigLoader{repo: repo}
}

// Load reads all config rows into the in-memory cache. Errors propagate —
// callers decide whether boot survives.
func (l *ConfigLoader) Load() (map[string]*string, error) {
	rows, err := l.repo.FindAll()
	if err != nil {
		return nil, err
	}
	l.cache = make(map[string]*string, len(rows))
	l.order = make([]string, 0, len(rows))
	for _, row := range rows {
		l.cache[row.Key] = row.Value
		l.order = append(l.order, row.Key)
	}
	l.ready = true
	out := make(map[string]*string, len(l.cache))
	for k, v := range l.cache {
		out[k] = v
	}
	return out, nil
}

var errLoadBeforeGet = errors.New("ConfigLoader.load() must be called before get()")

// Get returns the cached config value — nil if key missing or value null.
// Throws (error) if Load has not been called — the reference raise.
func (l *ConfigLoader) Get(key string) (*string, error) {
	if !l.ready {
		return nil, errLoadBeforeGet
	}
	return l.cache[key], nil
}

// Require returns the config value, erroring if missing, null or empty —
// the fail-closed vocabulary is contract.
func (l *ConfigLoader) Require(key string) (string, error) {
	value, err := l.Get(key)
	if err != nil {
		return "", err
	}
	if value == nil || *value == "" {
		//lint:ignore ST1005 reference parity — TS config-loader.ts capitalizes this operator-facing message
		return "", fmt.Errorf("Missing required config key: %s", key)
	}
	return *value, nil
}

// GetTyped converts the config value — nil (absent) when the key is missing.
func (l *ConfigLoader) GetTyped(key string, converter func(string) (any, error)) (any, error) {
	value, err := l.Get(key)
	if err != nil {
		return nil, err
	}
	if value == nil {
		return nil, nil
	}
	return converter(*value)
}

// RequireTyped converts the config value, erroring if missing.
func (l *ConfigLoader) RequireTyped(key string, converter func(string) (any, error)) (any, error) {
	v, err := l.Require(key)
	if err != nil {
		return nil, err
	}
	return converter(v)
}

// GetAll returns all cached config — null values preserved.
func (l *ConfigLoader) GetAll() (map[string]*string, error) {
	if !l.ready {
		return nil, errors.New("ConfigLoader.load() must be called before getAll()")
	}
	out := make(map[string]*string, len(l.cache))
	for k, v := range l.cache {
		out[k] = v
	}
	return out, nil
}

// Invalidate drops the cache — the next read errors until Load runs again.
func (l *ConfigLoader) Invalidate() {
	l.cache = nil
	l.order = nil
	l.ready = false
}

// OrderedEntries exposes the cache in row insertion order — the reference
// getAll ordering contract (python dict / JS object insertion order).
func (l *ConfigLoader) OrderedEntries() ([]string, map[string]*string, error) {
	if !l.ready {
		return nil, nil, errors.New("ConfigLoader.load() must be called before getAll()")
	}
	keys := make([]string, len(l.order))
	copy(keys, l.order)
	return keys, l.cache, nil
}
