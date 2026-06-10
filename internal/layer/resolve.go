package layer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// Resolver discovers layer manifests under <root>/layers/ and produces a
// topologically sorted plan that satisfies all declared dependencies.
//
// The resolver is what backs `fab resolve` (elo_layers.md §8): it loads the
// manifest list, builds a DAG, errors on cycles or missing deps, validates
// version ranges, and returns the order in which layers should be processed
// by the schema merger and build pipeline.
type Resolver struct {
	Root string // foundry root directory (the parent of layers/)
}

// Plan is the resolver's output.
type Plan struct {
	Order  []*Manifest // topological order — dependencies come first
	ByName map[string]*Manifest
}

// Resolve loads every layer.yaml under <Root>/layers/ and returns a topologically
// sorted Plan. Returns an error if a dependency is missing, the graph has
// cycles, or any version range fails.
func (r Resolver) Resolve() (*Plan, error) {
	dir := filepath.Join(r.Root, "layers")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	manifests := map[string]*Manifest{}
	for _, e := range entries {
		if !e.IsDir() && (e.Type()&os.ModeSymlink == 0) {
			continue
		}
		layerDir := filepath.Join(dir, e.Name())
		// Follow symlinks (cached upstream layers) by resolving them.
		if e.Type()&os.ModeSymlink != 0 {
			real, err := filepath.EvalSymlinks(layerDir)
			if err != nil {
				return nil, fmt.Errorf("resolve symlink %s: %w", layerDir, err)
			}
			layerDir = real
		}
		manifestPath := filepath.Join(layerDir, ManifestFile)
		if _, err := os.Stat(manifestPath); err != nil {
			// Skip directories that aren't layers — keeps `fab resolve` resilient.
			continue
		}
		m, err := LoadManifest(manifestPath)
		if err != nil {
			return nil, err
		}
		manifests[m.Metadata.Name] = m
	}
	if err := validateDeps(manifests); err != nil {
		return nil, err
	}
	order, err := topoSort(manifests)
	if err != nil {
		return nil, err
	}
	return &Plan{Order: order, ByName: manifests}, nil
}

// validateDeps checks that every dependency exists and that its declared
// version satisfies the dependant's range.
func validateDeps(ms map[string]*Manifest) error {
	for _, m := range ms {
		for _, d := range m.Spec.DependsOn {
			dep, ok := ms[d.Name]
			if !ok {
				return fmt.Errorf("layer %s depends on %s which is not active", m.Metadata.Name, d.Name)
			}
			if d.Version == "" || dep.Metadata.Version == "" {
				continue // tolerate unspecified versions in scaffolds
			}
			rng, err := ParseRange(d.Version)
			if err != nil {
				return fmt.Errorf("layer %s: invalid version range for %s: %w", m.Metadata.Name, d.Name, err)
			}
			v, err := ParseSemVer(dep.Metadata.Version)
			if err != nil {
				return fmt.Errorf("layer %s: invalid version %q: %w", dep.Metadata.Name, dep.Metadata.Version, err)
			}
			if !rng.Matches(v) {
				return fmt.Errorf("layer %s requires %s %s, got %s", m.Metadata.Name, d.Name, d.Version, dep.Metadata.Version)
			}
		}
	}
	return nil
}

// topoSort returns layer manifests in topological order — Kahn's algorithm.
// Cycles produce an error naming the participants for `fab resolve` to surface.
func topoSort(ms map[string]*Manifest) ([]*Manifest, error) {
	inDegree := map[string]int{}
	graph := map[string][]string{}
	for name, m := range ms {
		if _, ok := inDegree[name]; !ok {
			inDegree[name] = 0
		}
		for _, d := range m.Spec.DependsOn {
			graph[d.Name] = append(graph[d.Name], name)
			inDegree[name]++
		}
	}

	// Stable order: sort initial zero-degree nodes by name so the output is
	// deterministic across runs.
	queue := []string{}
	for name, deg := range inDegree {
		if deg == 0 {
			queue = append(queue, name)
		}
	}
	sort.Strings(queue)

	var order []*Manifest
	processed := 0
	for len(queue) > 0 {
		head := queue[0]
		queue = queue[1:]
		order = append(order, ms[head])
		processed++

		// Process dependents in deterministic order too.
		dependents := append([]string(nil), graph[head]...)
		sort.Strings(dependents)
		for _, dep := range dependents {
			inDegree[dep]--
			if inDegree[dep] == 0 {
				queue = append(queue, dep)
				sort.Strings(queue)
			}
		}
	}
	if processed != len(ms) {
		var unresolved []string
		for name, deg := range inDegree {
			if deg > 0 {
				unresolved = append(unresolved, name)
			}
		}
		sort.Strings(unresolved)
		return nil, fmt.Errorf("circular dependency among layers: %v", unresolved)
	}
	return order, nil
}

// ErrNoLayers is returned when no layer.yaml files are found under <root>/layers.
var ErrNoLayers = errors.New("no layer manifests found under layers/")
