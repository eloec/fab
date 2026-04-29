// Package foundry models the consumer-facing artifacts described in
// .claude/plans/genesis/elo_init.md: foundry.yaml (layer + adapter selection)
// and foundry.lock (the reproducibility contract).
//
// These types are language-agnostic — they parse and write the YAML files
// every FAB consumer commits to their repo. The CLI commands in
// internal/cli/{init,sync,layer,upgrade}.go operate on them.
package foundry

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// ManifestFile is the canonical name for the consumer's manifest.
const ManifestFile = "foundry.yaml"

// LockFile is the canonical name for the resolved manifest. Always committed.
const LockFile = "foundry.lock"

// Manifest models foundry.yaml — what the FDE edits to choose layers and adapters.
//
// See elo_init.md §7. The Foundry kind, apiVersion, and metadata.name are
// validated by Validate(); spec fields below mirror the example in the doc.
type Manifest struct {
	APIVersion string           `yaml:"apiVersion"`
	Kind       string           `yaml:"kind"`
	Metadata   ManifestMetadata `yaml:"metadata"`
	Spec       ManifestSpec     `yaml:"spec"`
}

// ManifestMetadata holds the foundry name. The name is used by `fab init`
// to choose the directory and by `fab build` for image tag prefixes.
type ManifestMetadata struct {
	Name string `yaml:"name"`
}

// ManifestSpec is the body of foundry.yaml.
type ManifestSpec struct {
	BSP      string            `yaml:"bsp,omitempty"`       // aws | gcp | azure | local
	Layers   []LayerSelection  `yaml:"layers"`              // official bundle layers
	External []ExternalLayer   `yaml:"external,omitempty"`  // third-party layers
	Adapters map[string]string `yaml:"adapters,omitempty"`  // facade → implementation
	MCP      *MCPConfig        `yaml:"mcp,omitempty"`       // agent integration
}

// LayerSelection picks one layer from the official bundle by name + range.
type LayerSelection struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version,omitempty"` // semver range, e.g. ">=1.0.0, <2.0.0"
}

// ExternalLayer references a third-party layer by URL. Pinned individually in foundry.lock.
type ExternalLayer struct {
	Name    string `yaml:"name"`
	URL     string `yaml:"url"`
	Version string `yaml:"version,omitempty"`
}

// MCPConfig enables the Model Context Protocol server bundled with meta-elo.
type MCPConfig struct {
	Enabled bool `yaml:"enabled"`
	Port    int  `yaml:"port,omitempty"`
}

// Default is the manifest scaffolded by `fab init`.
//
// We include meta-elo (mandatory per elo_layers.md §11) and meta-core (the
// common base). Adapter selection is left empty so the FDE chooses providers
// before the first sync.
func Default(name string) Manifest {
	return Manifest{
		APIVersion: "fab/v1",
		Kind:       "Foundry",
		Metadata:   ManifestMetadata{Name: name},
		Spec: ManifestSpec{
			BSP: "local",
			Layers: []LayerSelection{
				{Name: "meta-elo", Version: ">=1.0.0, <2.0.0"},
				{Name: "meta-core", Version: ">=1.0.0, <2.0.0"},
			},
			Adapters: map[string]string{
				"secrets": "local-vault",
			},
			MCP: &MCPConfig{Enabled: true, Port: 7777},
		},
	}
}

// LoadManifest reads and parses foundry.yaml at path.
func LoadManifest(path string) (*Manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var m Manifest
	if err := yaml.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("validate %s: %w", path, err)
	}
	return &m, nil
}

// Save writes m to path with stable yaml.v3 formatting.
func (m *Manifest) Save(path string) error {
	b, err := yaml.Marshal(m)
	if err != nil {
		return fmt.Errorf("marshal manifest: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("ensure dir: %w", err)
	}
	return os.WriteFile(path, b, 0o644)
}

// Validate checks the manifest's invariants. Called by LoadManifest and
// directly by `fab resolve --check`.
func (m *Manifest) Validate() error {
	if m.APIVersion != "fab/v1" {
		return fmt.Errorf("apiVersion must be fab/v1, got %q", m.APIVersion)
	}
	if m.Kind != "Foundry" {
		return fmt.Errorf("kind must be Foundry, got %q", m.Kind)
	}
	if m.Metadata.Name == "" {
		return errors.New("metadata.name is required")
	}
	seen := map[string]bool{}
	hasElo := false
	for _, l := range m.Spec.Layers {
		if l.Name == "" {
			return errors.New("layer entry missing name")
		}
		if seen[l.Name] {
			return fmt.Errorf("duplicate layer %q in foundry.yaml", l.Name)
		}
		seen[l.Name] = true
		if l.Name == "meta-elo" {
			hasElo = true
		}
	}
	if !hasElo {
		// elo_layers.md §11: meta-elo is the only mandatory layer.
		return errors.New("meta-elo must be active (it is the foundation layer)")
	}
	return nil
}

// LayerNames returns active layer names, official + external, in declaration order.
func (m *Manifest) LayerNames() []string {
	names := make([]string, 0, len(m.Spec.Layers)+len(m.Spec.External))
	for _, l := range m.Spec.Layers {
		names = append(names, l.Name)
	}
	for _, e := range m.Spec.External {
		names = append(names, e.Name)
	}
	return names
}
