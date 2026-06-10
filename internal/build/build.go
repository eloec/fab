// Package build orchestrates the steps in `fab build` from
// .claude/plans/genesis/elo_build.md §11. The order of operations is:
//
//  1. fab resolve --check       (validate lock is current)
//  2. buf generate              (proto → generated stubs, per layer)
//  3. fab schema compile        (YAML → snapshot)
//  4. uv build / go build / cargo build   (per language)
//  5. Generate assembly package + Dockerfile
//  6. (--push) docker buildx build --push
//
// In Go we only orchestrate and wire — actually invoking buf, atlas, uv, go,
// cargo, and docker is left to the toolchains themselves. This package
// captures the orchestration so the elo_build.md step ordering and sstate
// caching live in one place.
package build

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Step is one entry in the build pipeline. The orchestrator runs steps in
// order, short-circuiting on the first error unless ContinueOnError is true
// (CI uses that to surface every problem at once).
type Step struct {
	Name string
	Run  func() error
}

// Pipeline is an ordered list of Steps with shared options.
type Pipeline struct {
	Steps           []Step
	ContinueOnError bool
}

// Run executes each step in order. Returns the first error encountered, or
// nil. With ContinueOnError it returns a joined error.
func (p Pipeline) Run() error {
	var failures []error
	for _, s := range p.Steps {
		if err := s.Run(); err != nil {
			err = fmt.Errorf("%s: %w", s.Name, err)
			if !p.ContinueOnError {
				return err
			}
			failures = append(failures, err)
		}
	}
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	return nil
}

// SState (shared state) is the build cache from elo_layers.md §13.
//
// Key = layer_name + layer_version + content_hash. If the key matches a
// cached entry, the build pipeline reuses outputs without rerunning.
//
// We implement SState as a content-addressed directory under .fab/sstate/.
// Each entry stores the inputs' hash and the outputs by relative path.
type SState struct {
	Root string // foundry root; cache lives at <Root>/.fab/sstate/
}

// Key derives the cache key from layer name + version + content hash.
func Key(layerName, version string, inputs []string) string {
	h := sha256.New()
	h.Write([]byte(layerName + ":" + version + ":"))
	sort.Strings(inputs)
	for _, p := range inputs {
		h.Write([]byte(p + ";"))
		b, err := os.ReadFile(p)
		if err == nil {
			h.Write(b)
		}
		h.Write([]byte("\x00"))
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum)
}

// Hit reports whether key is present in the cache.
func (s SState) Hit(key string) bool {
	_, err := os.Stat(filepath.Join(s.dir(), key))
	return err == nil
}

// Store writes outputs into the cache under key. Subsequent Hit(key) returns
// true; Restore copies the outputs back to their declared destinations.
//
// Output names are root-relative paths (e.g. "gen/assemblies/core/main.go").
// The nested structure is preserved inside the per-key directory so Restore
// can hand back the exact same relative paths.
func (s SState) Store(key string, outputs map[string][]byte) error {
	dest := filepath.Join(s.dir(), key)
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	for name, body := range outputs {
		p, err := safeJoin(dest, name)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, body, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// Restore reads every cached output for key and returns it as path → bytes.
//
// The caller is responsible for writing the bytes to their final destinations
// — that decoupling lets the build pipeline place outputs under gen/, dist/,
// or wherever the language toolchain expects.
func (s SState) Restore(key string) (map[string][]byte, error) {
	dest := filepath.Join(s.dir(), key)
	out := map[string][]byte{}
	err := filepath.WalkDir(dest, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dest, p)
		out[rel] = body
		return nil
	})
	return out, err
}

// Purge removes the entire sstate cache. Used by `fab cache clear`.
func (s SState) Purge() error {
	return os.RemoveAll(s.dir())
}

func (s SState) dir() string { return filepath.Join(s.Root, ".fab", "sstate") }

// safeJoin joins a relative output name under dir, rejecting names that would
// escape the per-key cache directory (absolute paths or ".." traversal).
func safeJoin(dir, name string) (string, error) {
	if name == "" {
		return "", fmt.Errorf("sstate: empty output name")
	}
	p := filepath.Join(dir, filepath.FromSlash(name))
	rel, err := filepath.Rel(dir, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("sstate: output name %q escapes the cache directory", name)
	}
	return p, nil
}
