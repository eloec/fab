package adapter

import (
	"fmt"
	"strconv"
)

// Config carries adapter configuration injected from foundry.yaml at startup.
//
// elo_adapters.md §7 establishes the contract: adapters never read environment
// variables or call the secrets adapter directly. The runtime resolves any
// secret references (ssm://, vault://, ...) before constructing the adapter,
// then passes the dereferenced values via Config. Require() raises a clear
// startup error when a mandatory key is absent.
type Config map[string]any

// Get returns v[key] as a string, or fallback if absent.
func (c Config) Get(key, fallback string) string {
	if v, ok := c[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return fallback
}

// Require returns v[key] as a string, or an error if absent. Adapters should
// call Require() in their constructor for any field they cannot operate without.
func (c Config) Require(key string) (string, error) {
	v, ok := c[key]
	if !ok {
		return "", fmt.Errorf("adapter config: %q is required but not set", key)
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("adapter config: %q must be a string, got %T", key, v)
	}
	if s == "" {
		return "", fmt.Errorf("adapter config: %q must not be empty", key)
	}
	return s, nil
}

// GetInt returns v[key] as int, or fallback if missing or unparseable.
func (c Config) GetInt(key string, fallback int) int {
	switch v := c[key].(type) {
	case int:
		return v
	case float64:
		return int(v)
	case string:
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

// GetBool returns v[key] as bool, or fallback if missing.
func (c Config) GetBool(key string, fallback bool) bool {
	switch v := c[key].(type) {
	case bool:
		return v
	case string:
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return fallback
}
