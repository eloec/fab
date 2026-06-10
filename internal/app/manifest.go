// Package app parses app.yaml manifests and validates them against the
// active layer set, per .claude/plans/genesis/elo_apps.md.
//
// An app is a deployable service. app.yaml declares what it binds to
// (ontology types, actions) and the infrastructure resources it needs by
// semantic type (queue, cache, storage, database). The build pipeline turns
// those declarations into a generated OSDK + Terraform + Kubernetes manifests.
package app

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// ManifestFile is the canonical app manifest filename.
const ManifestFile = "app.yaml"

// Manifest is the parsed app.yaml.
type Manifest struct {
	APIVersion string       `yaml:"apiVersion"`
	Kind       string       `yaml:"kind"`
	Metadata   ManifestMeta `yaml:"metadata"`
	Spec       ManifestSpec `yaml:"spec"`
}

// ManifestMeta names the app — used for the generated package name and image
// tag.
type ManifestMeta struct {
	Name string `yaml:"name"`
}

// ManifestSpec is the body of app.yaml.
type ManifestSpec struct {
	Language  string              `yaml:"language,omitempty"`
	Ontology  *OntologyBinding    `yaml:"ontology,omitempty"`
	Binds     *Binds              `yaml:"binds,omitempty"`
	Resources map[string]Resource `yaml:"resources,omitempty"`
	Compute   *ComputeSpec        `yaml:"compute,omitempty"`
}

// OntologyBinding pins the app to a specific ontology version or tag.
type OntologyBinding struct {
	Name    string `yaml:"name" json:"name"`
	Tag     string `yaml:"tag,omitempty" json:"tag,omitempty"`
	Version string `yaml:"version,omitempty" json:"version,omitempty"`
}

// Binds enumerates the typed surface the OSDK exposes for this app.
//
// Reads, Writes, and Actions match the elo_apps.md §3 example. The OSDK
// generator produces a token-scoped package containing only these names —
// anything else is unreachable from app code (§11).
type Binds struct {
	Reads   []string `yaml:"reads,omitempty" json:"reads,omitempty"`
	Writes  []string `yaml:"writes,omitempty" json:"writes,omitempty"`
	Actions []string `yaml:"actions,omitempty" json:"actions,omitempty"`
	Queries []string `yaml:"queries,omitempty" json:"queries,omitempty"` // pre-compiled query modules (elo_osdk.md §3)
}

// Resource is one infrastructure resource the app needs by semantic type.
type Resource struct {
	Type   string         `yaml:"type" json:"type"` // queue | cache | storage | database | secrets
	Config map[string]any `yaml:"config,omitempty" json:"config,omitempty"`
}

// ComputeSpec describes runtime sizing for the app's pods.
type ComputeSpec struct {
	Replicas  *Replicas         `yaml:"replicas,omitempty" json:"replicas,omitempty"`
	Autoscale *AutoscaleSpec    `yaml:"autoscale,omitempty" json:"autoscale,omitempty"`
	Resources map[string]string `yaml:"resources,omitempty" json:"resources,omitempty"`
	Ports     []PortSpec        `yaml:"ports,omitempty" json:"ports,omitempty"`
}

// Replicas is the min/max pod count for this app.
type Replicas struct {
	Min int `yaml:"min" json:"min"`
	Max int `yaml:"max" json:"max"`
}

// AutoscaleSpec describes the autoscale signal.
type AutoscaleSpec struct {
	Metric string `yaml:"metric" json:"metric"`
	Target int    `yaml:"target" json:"target"`
}

// PortSpec is one named port the service exposes.
type PortSpec struct {
	Name string `yaml:"name" json:"name"`
	Port int    `yaml:"port" json:"port"`
}

// LoadManifest reads and parses an app.yaml at path.
func LoadManifest(path string) (*Manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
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

// LoadFromAppDir reads <dir>/app.yaml.
func LoadFromAppDir(dir string) (*Manifest, error) {
	return LoadManifest(filepath.Join(dir, ManifestFile))
}

// Validate enforces the apiVersion + kind invariants and that resources
// declare a valid type. It does NOT check layer dependencies — that is
// CheckLayerDependencies's job (it needs the active layer set).
func (m *Manifest) Validate() error {
	if m.APIVersion != "fab/v1" {
		return fmt.Errorf("apiVersion must be fab/v1, got %q", m.APIVersion)
	}
	if m.Kind != "App" {
		return fmt.Errorf("kind must be App, got %q", m.Kind)
	}
	if m.Metadata.Name == "" {
		return fmt.Errorf("metadata.name is required")
	}
	for name, r := range m.Spec.Resources {
		if r.Type == "" {
			return fmt.Errorf("resource %q: type is required", name)
		}
		if _, ok := KnownResourceTypes[r.Type]; !ok {
			return fmt.Errorf("resource %q: unknown type %q", name, r.Type)
		}
	}
	return nil
}

// KnownResourceTypes lists the resource types app.yaml may declare. The
// table mirrors elo_apps.md §6 — each resource type requires a specific
// backing layer to be active.
var KnownResourceTypes = map[string]LayerRequirement{
	"queue":    {Layer: "meta-events", Facade: "queue"},
	"cache":    {Layer: "meta-data", Facade: "cache"},
	"storage":  {Layer: "meta-storage", Facade: "storage"},
	"database": {Layer: "meta-data", Facade: "database"},
	"secrets":  {Layer: "meta-core", Facade: "secrets"},
	"compute":  {Layer: "meta-compute", Facade: "compute"},
	"registry": {Layer: "meta-compute", Facade: "registry"},
	"cdn":      {Layer: "meta-delivery", Facade: "cdn"},
}

// LayerRequirement records the layer + facade backing one resource type.
type LayerRequirement struct {
	Layer  string
	Facade string
}

// CheckLayerDependencies verifies every declared resource has its backing
// layer active. activeLayers is the set returned by foundry.LoadManifest.
//
// This is the build-time gate from A10 — `fab build` fails here, not the
// running pod (elo_apps.md §6).
func (m *Manifest) CheckLayerDependencies(activeLayers map[string]bool) []error {
	var errs []error
	for name, r := range m.Spec.Resources {
		req, ok := KnownResourceTypes[r.Type]
		if !ok {
			continue // already caught by Validate
		}
		if !activeLayers[req.Layer] {
			errs = append(errs, fmt.Errorf("resource %q (type %s) requires layer %s to be active in foundry.yaml", name, r.Type, req.Layer))
		}
	}
	return errs
}
