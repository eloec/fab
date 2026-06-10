package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"gopkg.in/yaml.v3"
)

// Deployment is the parsed deployments/<env>.yaml — the "image recipe" from
// elo_apps.md §10. It composes apps and assemblies (with replica overrides)
// into one named, deployable environment state. `fab deploy --deployment`
// consumes it.
type Deployment struct {
	APIVersion string         `yaml:"apiVersion"`
	Kind       string         `yaml:"kind"`
	Metadata   DeploymentMeta `yaml:"metadata"`
	Spec       DeploymentSpec `yaml:"spec"`
}

// DeploymentMeta names the environment (dev, staging, prod).
type DeploymentMeta struct {
	Name string `yaml:"name"`
}

// DeploymentSpec is the body of a deployment manifest.
type DeploymentSpec struct {
	BSP        string              `yaml:"bsp,omitempty"`
	Region     string              `yaml:"region,omitempty"`
	Ontology   *OntologyBinding    `yaml:"ontology,omitempty"`
	Apps       []DeploymentTarget  `yaml:"apps,omitempty"`
	Assemblies []DeploymentTarget  `yaml:"assemblies,omitempty"`
	Excludes   []DeploymentExclude `yaml:"excludes,omitempty"`
}

// DeploymentTarget selects one app or assembly with an environment-specific
// replica override.
type DeploymentTarget struct {
	Name     string    `yaml:"name"`
	Replicas *Replicas `yaml:"replicas,omitempty"`
}

// DeploymentExclude drops a layer adapter from the shipped image set
// (elo_apps.md §10 — e.g. only ship the cognito adapter in prod).
type DeploymentExclude struct {
	Layer   string `yaml:"layer"`
	Adapter string `yaml:"adapter,omitempty"`
}

// LoadDeployment reads and parses one deployment manifest.
func LoadDeployment(path string) (*Deployment, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var d Deployment
	if err := yaml.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := d.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &d, nil
}

// LoadDeployments discovers every deployments/*.yaml under root, sorted by
// file name for deterministic output.
func LoadDeployments(root string) ([]*Deployment, error) {
	matches, err := filepath.Glob(filepath.Join(root, "deployments", "*.yaml"))
	if err != nil {
		return nil, err
	}
	sort.Strings(matches)
	out := make([]*Deployment, 0, len(matches))
	for _, p := range matches {
		d, err := LoadDeployment(p)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// Validate enforces the structural invariants of a deployment manifest.
// Target existence is CheckTargets's job — it needs the repo's app and
// assembly sets.
func (d *Deployment) Validate() error {
	if d.APIVersion != "fab/v1" {
		return fmt.Errorf("apiVersion must be fab/v1, got %q", d.APIVersion)
	}
	if d.Kind != "Deployment" {
		return fmt.Errorf("kind must be Deployment, got %q", d.Kind)
	}
	if d.Metadata.Name == "" {
		return errors.New("metadata.name is required")
	}
	for i, t := range d.Spec.Apps {
		if t.Name == "" {
			return fmt.Errorf("spec.apps[%d]: name is required", i)
		}
	}
	for i, t := range d.Spec.Assemblies {
		if t.Name == "" {
			return fmt.Errorf("spec.assemblies[%d]: name is required", i)
		}
	}
	return nil
}

// CheckTargets verifies every referenced app and assembly exists. apps and
// assemblies are the sets present in the repo (apps/<name>/app.yaml and
// assemblies/<name>.yaml). This is the §10 build-time validation — a typo in
// deployments/prod.yaml fails at `fab deploy`, not in the cluster.
func (d *Deployment) CheckTargets(apps, assemblies map[string]bool) []error {
	var errs []error
	for _, t := range d.Spec.Apps {
		if !apps[t.Name] {
			errs = append(errs, fmt.Errorf("deployment %s references app %q which does not exist under apps/", d.Metadata.Name, t.Name))
		}
	}
	for _, t := range d.Spec.Assemblies {
		if !assemblies[t.Name] {
			errs = append(errs, fmt.Errorf("deployment %s references assembly %q which does not exist under assemblies/", d.Metadata.Name, t.Name))
		}
	}
	return errs
}
