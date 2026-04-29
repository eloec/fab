package foundry

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// Lock models foundry.lock — the reproducibility contract from elo_init.md §4.
//
// The bundle pin is one git_ref for the entire fab-oss/foundry bundle. All
// official layers move together. External layers are pinned separately. Local
// layers carry only a content digest (used by sstate caching, see elo_layers.md §13).
type Lock struct {
	Bundle   *BundlePin    `yaml:"bundle,omitempty"`
	External []ExternalPin `yaml:"external,omitempty"`
	Local    []LocalLayer  `yaml:"local,omitempty"`
}

// BundlePin pins the entire upstream layer bundle at a single SHA.
//
// Phase 1 carries URL+GitRef (clone). Phase 2 swaps to a tarball URL with a
// content digest. The shape is identical so the FDE workflow is unchanged
// across phases (elo_init.md §13).
type BundlePin struct {
	URL    string         `yaml:"url"`
	Ref    string         `yaml:"ref,omitempty"`     // tag (e.g. v1.2.0)
	GitRef string         `yaml:"git_ref,omitempty"` // exact SHA
	Digest string         `yaml:"digest,omitempty"`  // sha256 of the bundle archive
	Layers []BundleLayer  `yaml:"layers,omitempty"`  // layers active from this bundle
}

// BundleLayer is one entry in the bundle's layer list.
type BundleLayer struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
	Digest  string `yaml:"digest,omitempty"`
}

// ExternalPin pins one third-party layer at its own SHA.
type ExternalPin struct {
	Name   string `yaml:"name"`
	URL    string `yaml:"url"`
	GitRef string `yaml:"git_ref"`
	Digest string `yaml:"digest,omitempty"`
}

// LocalLayer carries a content hash for a layer that lives in this repo.
type LocalLayer struct {
	Name   string `yaml:"name"`
	Path   string `yaml:"path"`
	Digest string `yaml:"digest,omitempty"`
}

// LoadLock reads and parses foundry.lock at path.
func LoadLock(path string) (*Lock, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var l Lock
	if err := yaml.Unmarshal(b, &l); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &l, nil
}

// Save writes l to path. The lock is only ever written by `fab resolve` /
// `fab sync` / `fab upgrade` — never hand-edited (elo_layers.md §8).
func (l *Lock) Save(path string) error {
	b, err := yaml.Marshal(l)
	if err != nil {
		return fmt.Errorf("marshal lock: %w", err)
	}
	return os.WriteFile(path, b, 0o644)
}
