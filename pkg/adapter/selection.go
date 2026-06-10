package adapter

import (
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/fab-oss/foundry/internal/foundry"
)

// This file implements adapter selection from foundry.yaml
// (elo_adapters.md §7):
//
//	adapters:
//	  queue: sqs
//	  queue_config:
//	    region: us-east-1
//	environments:
//	  dev:
//	    adapters:
//	      queue: localstack-sqs
//	      queue_config: { endpoint_url: "http://localhost:4566" }
//
// internal/foundry.Manifest parses adapters as a flat facade→name map and
// carries neither the `<facade>_config` blocks nor the environments section,
// so the full view re-reads foundry.yaml with a local parse (the manifest
// package stays untouched, per its read-only contract).

// Selection is one facade's resolved choice: adapter name + merged config.
type Selection struct {
	Facade Facade `json:"facade"`
	Name   string `json:"name"`
	Config Config `json:"config,omitempty"`
}

// AdaptersFile is the adapter-relevant view of one foundry.yaml.
type AdaptersFile struct {
	Names      map[string]string // facade → adapter name (base)
	Configs    map[string]Config // facade → base config
	EnvNames   map[string]map[string]string
	EnvConfigs map[string]map[string]Config
}

// rawFoundry tolerates both layouts seen in the plans: adapters/environments
// at the top level (elo_adapters.md §7) or under spec (internal/foundry).
type rawFoundry struct {
	Adapters     map[string]any    `yaml:"adapters"`
	Environments map[string]rawEnv `yaml:"environments"`
	Spec         struct {
		Adapters     map[string]any    `yaml:"adapters"`
		Environments map[string]rawEnv `yaml:"environments"`
	} `yaml:"spec"`
}

type rawEnv struct {
	Adapters map[string]any `yaml:"adapters"`
}

// ParseAdaptersFile parses raw foundry.yaml bytes into the adapter view.
func ParseAdaptersFile(raw []byte) (*AdaptersFile, error) {
	var doc rawFoundry
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse foundry.yaml: %w", err)
	}
	adapters := doc.Spec.Adapters
	if adapters == nil {
		adapters = doc.Adapters
	}
	envs := doc.Spec.Environments
	if envs == nil {
		envs = doc.Environments
	}
	out := &AdaptersFile{
		EnvNames:   map[string]map[string]string{},
		EnvConfigs: map[string]map[string]Config{},
	}
	var err error
	out.Names, out.Configs, err = splitAdapterBlock(adapters)
	if err != nil {
		return nil, err
	}
	for env, e := range envs {
		names, configs, err := splitAdapterBlock(e.Adapters)
		if err != nil {
			return nil, fmt.Errorf("environments.%s: %w", env, err)
		}
		out.EnvNames[env] = names
		out.EnvConfigs[env] = configs
	}
	return out, nil
}

// splitAdapterBlock separates `<facade>: name` selections from
// `<facade>_config: {...}` blocks within one adapters mapping.
func splitAdapterBlock(block map[string]any) (map[string]string, map[string]Config, error) {
	names := map[string]string{}
	configs := map[string]Config{}
	for key, v := range block {
		if facade, ok := strings.CutSuffix(key, "_config"); ok {
			m, isMap := v.(map[string]any)
			if !isMap {
				return nil, nil, fmt.Errorf("adapters.%s must be a mapping, got %T", key, v)
			}
			configs[facade] = Config(m)
			continue
		}
		s, isString := v.(string)
		if !isString {
			return nil, nil, fmt.Errorf("adapters.%s must be a string adapter name, got %T", key, v)
		}
		names[key] = s
	}
	return names, configs, nil
}

// Selection returns the merged facade→Selection map for env.
//
// Merge rules (elo_adapters.md §7):
//   - env may override the adapter name; when it picks a *different* adapter,
//     the base config is dropped (it belongs to the other provider) and only
//     the env config applies.
//   - when the adapter name is unchanged, env config keys merge over base
//     config keys (env wins per key).
//   - env="" returns the base selection untouched.
func (f *AdaptersFile) Selection(env string) map[Facade]Selection {
	out := map[Facade]Selection{}
	for facade, name := range f.Names {
		out[Facade(facade)] = Selection{Facade: Facade(facade), Name: name, Config: cloneConfig(f.Configs[facade])}
	}
	// Facades with only a config block still surface (name comes from env or
	// stays empty for the caller to flag).
	for facade, cfg := range f.Configs {
		if _, ok := out[Facade(facade)]; !ok {
			out[Facade(facade)] = Selection{Facade: Facade(facade), Config: cloneConfig(cfg)}
		}
	}
	if env == "" {
		return out
	}
	envNames := f.EnvNames[env]
	envConfigs := f.EnvConfigs[env]
	for facade, name := range envNames {
		sel := out[Facade(facade)]
		sel.Facade = Facade(facade)
		if name != sel.Name {
			sel.Config = nil // different provider — base config does not apply
		}
		sel.Name = name
		out[Facade(facade)] = sel
	}
	for facade, cfg := range envConfigs {
		sel := out[Facade(facade)]
		sel.Facade = Facade(facade)
		if sel.Config == nil {
			sel.Config = Config{}
		}
		for k, v := range cfg {
			sel.Config[k] = v
		}
		out[Facade(facade)] = sel
	}
	return out
}

// Environments returns the names of declared environment overrides.
func (f *AdaptersFile) Environments() []string {
	out := make([]string, 0, len(f.EnvNames))
	for env := range f.EnvNames {
		out = append(out, env)
	}
	for env := range f.EnvConfigs {
		if _, seen := f.EnvNames[env]; !seen {
			out = append(out, env)
		}
	}
	return out
}

// LoadAdaptersFile reads and parses foundry.yaml at path.
func LoadAdaptersFile(path string) (*AdaptersFile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return ParseAdaptersFile(b)
}

// LoadSelectionFile returns the merged selection for env from the
// foundry.yaml at path. This is the full-fidelity loader: base names,
// `<facade>_config` blocks, and environments.<env>.adapters overrides.
func LoadSelectionFile(path, env string) (map[Facade]Selection, error) {
	f, err := LoadAdaptersFile(path)
	if err != nil {
		return nil, err
	}
	return f.Selection(env), nil
}

// LoadSelection is the typed-manifest entry point. internal/foundry's
// Manifest only carries the flat facade→name map — yaml.v3 rejects
// `<facade>_config` mapping values inside a map[string]string, so config
// blocks and environments never reach the typed manifest. Selections
// returned here therefore have empty configs; env is accepted for signature
// parity and ignored. Use LoadSelectionFile when the foundry.yaml path is at
// hand — it carries configs and environment overrides.
func LoadSelection(manifest *foundry.Manifest, _ string) map[Facade]Selection {
	if manifest == nil {
		return map[Facade]Selection{}
	}
	out := map[Facade]Selection{}
	for facade, name := range manifest.Spec.Adapters {
		out[Facade(facade)] = Selection{Facade: Facade(facade), Name: name}
	}
	return out
}

func cloneConfig(c Config) Config {
	if c == nil {
		return nil
	}
	out := make(Config, len(c))
	for k, v := range c {
		out[k] = v
	}
	return out
}
