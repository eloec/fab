// Package layer parses layer.yaml manifests, resolves dependencies in
// topological order, and composes per-layer schema contributions into a single
// ontology snapshot. See .claude/plans/genesis/elo_layers.md.
//
// A layer is the unit of composition: it owns a vertical slice (schema, idl,
// services, adapters, pipelines, infra) and declares what it provides and
// what it depends on. The resolver in this package is what turns
// foundry.yaml's flat list of selected layers into a deterministic build order.
package layer

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// ManifestFile is the canonical name of the layer manifest.
const ManifestFile = "layer.yaml"

// Origin distinguishes upstream (FAB-provided, pulled from the bundle) from
// local (company-owned) layers. It changes whether `fab upgrade` touches the
// layer (elo_layers.md §15).
type Origin string

const (
	OriginUpstream Origin = "upstream"
	OriginLocal    Origin = "local"
)

// Manifest is the parsed layer.yaml.
type Manifest struct {
	APIVersion string         `yaml:"apiVersion"`
	Kind       string         `yaml:"kind"`
	Metadata   ManifestMeta   `yaml:"metadata"`
	Spec       ManifestSpec   `yaml:"spec"`
}

// ManifestMeta carries the layer's name, version, and origin.
type ManifestMeta struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version,omitempty"`
	Origin  Origin `yaml:"origin,omitempty"`
}

// ManifestSpec is the body of layer.yaml.
type ManifestSpec struct {
	Type     string         `yaml:"type,omitempty"` // schema | adapter | service
	DependsOn []Dep         `yaml:"dependsOn,omitempty"`
	Provides Provides       `yaml:"provides,omitempty"`
	Compat   []string       `yaml:"compat,omitempty"` // optional fab series compat (Yocto LAYERSERIES_COMPAT analog, §14)
}

// Dep declares a dependency on another layer with a semver range.
type Dep struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version,omitempty"`
}

// Provides enumerates the layer's contributions. The fields mirror the
// example in elo_layers.md §4.
type Provides struct {
	Schema    *ProvidesSchema    `yaml:"schema,omitempty"`
	Services  []ProvidesService  `yaml:"services,omitempty"`
	Events    *ProvidesEvents    `yaml:"events,omitempty"`
	Adapters  []ProvidesAdapter  `yaml:"adapters,omitempty"`
	Tasks     *ProvidesTasks     `yaml:"tasks,omitempty"`
	Functions []string           `yaml:"functions,omitempty"`
	Pipelines []string           `yaml:"pipelines,omitempty"`
}

// ProvidesSchema lists the named schema entities this layer adds.
type ProvidesSchema struct {
	Objects    []string `yaml:"objects,omitempty"`
	Links      []string `yaml:"links,omitempty"`
	Aspects    []string `yaml:"aspects,omitempty"`
	Interfaces []string `yaml:"interfaces,omitempty"`
	Actions    []string `yaml:"actions,omitempty"`
}

// ProvidesService declares one gRPC service.
type ProvidesService struct {
	Name     string `yaml:"name"`
	Proto    string `yaml:"proto"`
	Impl     string `yaml:"impl,omitempty"`
	Language string `yaml:"language,omitempty"`
}

// ProvidesEvents lists publishes/subscribes for the event bus.
type ProvidesEvents struct {
	Publishes  []EventRef `yaml:"publishes,omitempty"`
	Subscribes []EventRef `yaml:"subscribes,omitempty"`
}

// EventRef is one published or subscribed event schema reference.
type EventRef struct {
	Name   string `yaml:"name"`
	Schema string `yaml:"schema"`
}

// ProvidesAdapter is one facade implementation set offered by this layer.
type ProvidesAdapter struct {
	Facade           string   `yaml:"facade"`
	Implementations  []string `yaml:"implementations"`
}

// ProvidesTasks attaches a justfile to this layer (elo_tasks.md §6).
type ProvidesTasks struct {
	Justfile  string `yaml:"justfile"`
	Namespace string `yaml:"namespace,omitempty"`
}

// LoadManifest reads and parses a layer.yaml at path.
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
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &m, nil
}

// LoadFromLayerDir reads the manifest at <dir>/layer.yaml.
func LoadFromLayerDir(dir string) (*Manifest, error) {
	return LoadManifest(filepath.Join(dir, ManifestFile))
}

// Validate enforces the apiVersion + kind invariants and that a name is set.
func (m *Manifest) Validate() error {
	if m.APIVersion != "fab/v1" {
		return fmt.Errorf("apiVersion must be fab/v1, got %q", m.APIVersion)
	}
	if m.Kind != "Layer" {
		return fmt.Errorf("kind must be Layer, got %q", m.Kind)
	}
	if m.Metadata.Name == "" {
		return fmt.Errorf("metadata.name is required")
	}
	return nil
}
